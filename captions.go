package innertubex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strings"

	"github.com/miukyo/innertubex/internal/httpx"
	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/models/response"
)

const (
	maxTranscriptBytes         = 4 * 1024 * 1024
	maxTranscriptCues          = 20_000
	maxTranscriptCueTextLength = 16 * 1024
	maxCaptionBytes            = 4 * 1024 * 1024
)

var safeVideoIDRegex = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// TranscriptCue represents a timed transcript line. String() redacts Text.
type TranscriptCue struct {
	Text       string
	StartMs    int64
	DurationMs int64
}

func (c TranscriptCue) String() string {
	return fmt.Sprintf("TranscriptCue(text=%s, startMs=%d, durationMs=%d)", presence(c.Text), c.StartMs, c.DurationMs)
}

// TranscriptCues requests and parses transcript cues with bounded response,
// cue-count, and cue-text allocations.
func (c *InnerTube) TranscriptCues(ctx context.Context, client models.YouTubeClient, videoID string) ([]TranscriptCue, error) {
	if !safeVideoIDRegex.MatchString(videoID) {
		return nil, errors.New("invalid video ID")
	}
	raw, err := c.GetTranscriptText(ctx, client, videoID, maxTranscriptBytes)
	if err != nil {
		return nil, err
	}
	return parseTranscriptCues(raw)
}

func parseTranscriptCues(raw string) ([]TranscriptCue, error) {
	var tr response.GetTranscriptResponse
	if err := json.Unmarshal([]byte(raw), &tr); err != nil {
		return nil, errors.New("invalid response JSON")
	}
	var groups []response.TranscriptCueGroup
	for _, action := range tr.Actions {
		if action.UpdateEngagementPanelAction != nil &&
			action.UpdateEngagementPanelAction.Content != nil &&
			action.UpdateEngagementPanelAction.Content.TranscriptRenderer != nil &&
			action.UpdateEngagementPanelAction.Content.TranscriptRenderer.Body != nil &&
			action.UpdateEngagementPanelAction.Content.TranscriptRenderer.Body.TranscriptBodyRenderer != nil {
			groups = action.UpdateEngagementPanelAction.Content.TranscriptRenderer.Body.TranscriptBodyRenderer.CueGroups
			break
		}
	}
	if len(groups) > maxTranscriptCues {
		return nil, errors.New("transcript cue count exceeded the supported limit")
	}
	var cues []TranscriptCue
	for _, g := range groups {
		if g.TranscriptCueGroupRenderer == nil {
			continue
		}
		for _, entry := range g.TranscriptCueGroupRenderer.Cues {
			cue := entry.TranscriptCueRenderer
			if cue == nil || cue.Cue == nil || cue.StartOffsetMs == nil {
				continue
			}
			text := strings.TrimSpace(strings.Trim(cue.Cue.SimpleText, "\u266a"))
			if text == "" || len(text) > maxTranscriptCueTextLength {
				continue
			}
			startMs := *cue.StartOffsetMs
			durMs := int64(0)
			if cue.DurationMs != nil {
				durMs = *cue.DurationMs
			}
			if startMs < 0 || durMs < 0 || startMs > math.MaxInt64-durMs {
				continue
			}
			if len(cues) >= maxTranscriptCues {
				return nil, errors.New("transcript cue count exceeded the supported limit")
			}
			cues = append(cues, TranscriptCue{Text: text, StartMs: startMs, DurationMs: durMs})
		}
	}
	return cues, nil
}

// FetchCaptionText fetches a public YouTube caption track without redirects,
// cookies, or account headers, redacting transport error strings.
func (c *InnerTube) FetchCaptionText(ctx context.Context, rawURL string) (string, error) {
	captionURL, err := validatedCaptionURL(rawURL)
	if err != nil {
		return "", err
	}
	dc, err := c.NoRedirectClient()
	if err != nil {
		return "", err
	}
	resp, err := httpx.GetTextOnDirectClient(ctx, dc, captionURL, maxCaptionBytes, nil, nil)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("caption request failed")
	}
	if !resp.IsSuccess() {
		return "", &HTTPStatusError{Operation: "fetchCaptionText", StatusCode: resp.StatusCode}
	}
	if resp.Body == nil {
		return "", nil
	}
	return *resp.Body, nil
}

func validatedCaptionURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	path := u.EscapedPath()
	valid := false
	switch host {
	case "youtube.com", "www.youtube.com", "music.youtube.com", "m.youtube.com":
		valid = path == "/api/timedtext"
	case "video.google.com":
		valid = path == "/timedtext"
	}
	if strings.ToLower(u.Scheme) != "https" || (port != "" && port != "443") || !valid || u.User != nil {
		return nil, errors.New("caption URL must use an approved YouTube HTTPS endpoint")
	}
	return u, nil
}
