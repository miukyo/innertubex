package innertubex

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/miukyo/innertubex/models"
)

func TestTranscriptCueRedactionAndParsing(t *testing.T) {
	cue := TranscriptCue{Text: "sensitive lyrics line", StartMs: 1200, DurationMs: 500}
	s := cue.String()
	if strings.Contains(s, "sensitive") || !strings.Contains(s, "text=present") {
		t.Fatalf("TranscriptCue.String() leaked text or bad format: %q", s)
	}

	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return makeResponse(200, `{
			"actions": [{
				"updateEngagementPanelAction": {
					"content": {
						"transcriptRenderer": {
							"body": {
								"transcriptBodyRenderer": {
									"cueGroups": [{
										"transcriptCueGroupRenderer": {
											"cues": [
												{"transcriptCueRenderer": {"cue": {"simpleText": "♪ Hello world ♪"}, "startOffsetMs": "1000", "durationMs": "2000"}},
												{"transcriptCueRenderer": {"cue": {"simpleText": "bad"}, "startOffsetMs": "-5", "durationMs": "10"}}
											]
										}
									}]
								}
							}
						}
					}
				}
			}]
		}`, nil), nil
	})})
	defer it.Close()

	cues, err := it.TranscriptCues(context.Background(), models.ClientWebRemix, "dQw4w9WgXcQ")
	if err != nil {
		t.Fatalf("TranscriptCues: %v", err)
	}
	if len(cues) != 1 || cues[0].Text != "Hello world" || cues[0].StartMs != 1000 || cues[0].DurationMs != 2000 {
		t.Fatalf("unexpected cues: %+v", cues)
	}
	if _, err := it.TranscriptCues(context.Background(), models.ClientWebRemix, "../evil"); err == nil {
		t.Fatal("expected invalid video ID error")
	}
}

func TestFetchCaptionTextValidationAndRedaction(t *testing.T) {
	var sawCookie string
	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		sawCookie = req.Header.Get("Cookie")
		return makeResponse(200, "<transcript><text>ok</text></transcript>", nil), nil
	})})
	defer it.Close()
	_ = it.ReplaceSession("SAPISID=should-not-leak", "vd", "", "0", true, "")

	for _, bad := range []string{
		"http://www.youtube.com/api/timedtext?v=1",
		"https://evil.example/api/timedtext?v=1",
		"https://www.youtube.com:8443/api/timedtext?v=1",
		"https://user:pass@www.youtube.com/api/timedtext?v=1",
		"https://www.youtube.com/watch?v=1",
	} {
		if _, err := it.FetchCaptionText(context.Background(), bad); err == nil {
			t.Fatalf("expected rejection for %q", bad)
		}
	}

	got, err := it.FetchCaptionText(context.Background(), "https://video.google.com/timedtext?v=dQw4w9WgXcQ&signature=secret")
	if err != nil {
		t.Fatalf("FetchCaptionText: %v", err)
	}
	if sawCookie != "" || !strings.Contains(got, "<text>ok</text>") {
		t.Fatalf("unexpected cookie=%q body=%q", sawCookie, got)
	}

	// Redirect and transport error redaction
	itRedir := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		h := make(http.Header)
		h.Set("Location", "https://evil.example/x")
		return makeResponse(302, "", h), nil
	})})
	defer itRedir.Close()
	if _, err := itRedir.FetchCaptionText(context.Background(), "https://music.youtube.com/api/timedtext?sig=sec"); err == nil {
		t.Fatal("expected HTTPStatusError on 302 redirect")
	}

	itErr := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Get", URL: "https://www.youtube.com/api/timedtext?sig=topsecret", Err: io.EOF}
	})})
	defer itErr.Close()
	_, err = itErr.FetchCaptionText(context.Background(), "https://www.youtube.com/api/timedtext?sig=topsecret")
	if err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("expected redacted caption error, got %v", err)
	}
}
