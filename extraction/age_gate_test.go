package extraction

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miukyo/innertubex"
)

type fakeConfigParser struct {
	watchCfg      *PlayerConfig
	embedCfg      *PlayerConfig
	watchCalls    atomic.Int32
	embedCalls    atomic.Int32
}

func (f *fakeConfigParser) FetchConfig(context.Context, string, bool) (*PlayerConfig, error) {
	f.watchCalls.Add(1)
	if f.watchCfg == nil {
		return nil, errors.New("no watch config")
	}
	return f.watchCfg, nil
}
func (f *fakeConfigParser) FetchEmbeddedConfig(context.Context, string, bool) (*PlayerConfig, error) {
	f.embedCalls.Add(1)
	if f.embedCfg == nil {
		return nil, errors.New("no embed config")
	}
	return f.embedCfg, nil
}

func TestAgeGateAndClassificationHelpers(t *testing.T) {
	one := 1
	if !isConfirmedAgeGate("AGE_CHECK_REQUIRED", nil) || !isConfirmedAgeGate("AGE_VERIFICATION_REQUIRED", nil) {
		t.Fatalf("expected AGE_CHECK/AGE_VERIFICATION to be confirmed age gates")
	}
	if !isConfirmedAgeGate("LOGIN_REQUIRED", &one) {
		t.Fatalf("expected LOGIN_REQUIRED with desktopLegacyAgeGateReason>0 to be confirmed age gate")
	}
	if isConfirmedAgeGate("LOGIN_REQUIRED", nil) {
		t.Fatalf("LOGIN_REQUIRED without legacy reason is not a confirmed age gate")
	}
	f := []playabilityFailure{
		{status: "UNPLAYABLE", reason: "video unavailable"},
		{status: "CONTENT_CHECK_REQUIRED", reason: "confirm your age"},
	}
	if got := classifyPlayabilityFailures(f); got != ReasonAgeRestricted {
		t.Fatalf("expected AGE_RESTRICTED precedence, got %s", got)
	}
}

func TestExtractorSkipsEmbeddedForUploadsAndAgeGatedAndCachesTerminal(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	sts := 20123
	ageReason := 1

	var playerHits atomic.Int32
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		playerHits.Add(1)
		body, _ := json.Marshal(map[string]any{
			"playabilityStatus": map[string]any{
				"status":                     "LOGIN_REQUIRED",
				"reason":                     "Sign in to confirm your age",
				"desktopLegacyAgeGateReason": ageReason,
			},
			"videoDetails": map[string]any{"videoId": "dQw4w9WgXcQ"},
		})
		return jsonResponse(http.StatusOK, string(body), nil), nil
	})}
	it := innertubex.New(hc)
	defer it.Close()
	cfgParser := &fakeConfigParser{
		watchCfg: &PlayerConfig{PlayerURL: "https://www.youtube.com/s/player/abcd/base.js", SignatureTimestamp: &sts},
		embedCfg: &PlayerConfig{PlayerURL: "https://www.youtube.com/s/player/abcd/base.js", SignatureTimestamp: &sts, EncryptedHostFlags: "flags"},
	}
	ext := NewInnerTubeExtractor(cfgParser, nil, it, WithClock(func() time.Time { return now }))

	// Age-gated skips embedded fallback.
	_, err := ext.Extract(context.Background(), "dQw4w9WgXcQ", DefaultContentHints(), nil, AudioQualityHigh, "")
	var rErr *StreamResolveError
	if !errors.As(err, &rErr) || rErr.Reason != ReasonAgeRestricted {
		t.Fatalf("expected AGE_RESTRICTED error, got %v", err)
	}
	if cfgParser.embedCalls.Load() != 0 {
		t.Fatalf("expected embedded fallback to be skipped for age-gated video, got %d calls", cfgParser.embedCalls.Load())
	}

	// Second call hits terminal cache within 60s without extra HTTP calls.
	hitsBefore := playerHits.Load()
	_, err2 := ext.Extract(context.Background(), "dQw4w9WgXcQ", DefaultContentHints(), nil, AudioQualityHigh, "")
	if !errors.As(err2, &rErr) || rErr.Reason != ReasonAgeRestricted {
		t.Fatalf("expected cached AGE_RESTRICTED error, got %v", err2)
	}
	if playerHits.Load() != hitsBefore {
		t.Fatalf("expected terminal cache hit with 0 new player calls, delta=%d", playerHits.Load()-hitsBefore)
	}

	// Uploads skip embedded fallback too.
	if err := it.SetCookie("SAPISID=sap; SID=sid"); err != nil {
		t.Fatalf("SetCookie failed: %v", err)
	}
	upHints := DefaultContentHints()
	upHints.IsUploaded = boolPtr(true)
	_, _ = ext.Extract(context.Background(), "dQw4w9WgXcQ", upHints, nil, AudioQualityHigh, "")
	if cfgParser.embedCalls.Load() != 0 {
		t.Fatalf("expected embedded fallback to be skipped for uploads, got %d calls", cfgParser.embedCalls.Load())
	}
}

func TestExtractorUnavailableReplacementAndKidsFallback(t *testing.T) {
	sts := 20123
	var currentLookupHits atomic.Int32
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var payload map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &payload)
		if strings.HasSuffix(r.URL.Path, "/navigation/resolve_url") {
			currentLookupHits.Add(1)
			return jsonResponse(http.StatusOK, `{"endpoint":{"watchEndpoint":{"videoId":"newVidId123"}}}`, nil), nil
		}
		vid, _ := payload["videoId"].(string)
		if vid == "oldVidId123" {
			return jsonResponse(http.StatusOK, `{"playabilityStatus":{"status":"ERROR","reason":"Video unavailable"},"videoDetails":{"videoId":"oldVidId123"}}`, nil), nil
		}
		return jsonResponse(http.StatusOK, `{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"newVidId123","lengthSeconds":"120"},"streamingData":{"adaptiveFormats":[{"itag":251,"mimeType":"audio/webm; codecs=\"opus\"","bitrate":128000,"contentLength":"1000","url":"https://rr1.googlevideo.com/videoplayback?itag=251&expire=1900000000"}]}}`, nil), nil
	})}
	it := innertubex.New(hc)
	defer it.Close()
	it.SetVisitorData("VD_TEST")
	cfgParser := &fakeConfigParser{
		watchCfg: &PlayerConfig{PlayerURL: "https://www.youtube.com/s/player/abcd/base.js", SignatureTimestamp: &sts},
	}
	ext := NewInnerTubeExtractor(cfgParser, nil, it)
	hints := DefaultContentHints().WithStreamCapabilities(true, false, true, false, true)
	stream, err := ext.Extract(context.Background(), "oldVidId123", hints, nil, AudioQualityHigh, "")
	if err != nil {
		t.Fatalf("expected replacement extraction to succeed, got %v", err)
	}
	if stream.VideoID != "newVidId123" {
		t.Fatalf("expected replacement videoID newVidId123, got %s", stream.VideoID)
	}
	if currentLookupHits.Load() == 0 {
		t.Fatalf("expected CurrentMusicVideoID lookup on UNAVAILABLE")
	}

	// Kids fallback eligibility check.
	if !shouldTryUnknownKidsFallback(DefaultContentHints(), ReasonNoPlayableStream) {
		t.Fatalf("expected unknown kids fallback eligible for plain audio request")
	}
	if shouldTryUnknownKidsFallback(DefaultContentHints(), ReasonAgeRestricted) {
		t.Fatalf("must not attempt kids fallback for age-restricted video")
	}
}
