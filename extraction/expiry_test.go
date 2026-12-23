package extraction

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/models/response"
)

type fakeCipherSvc struct {
	calls atomic.Int32
	fn    func(playerURL string, formats []response.Format) ([]response.Format, error)
}

func (f *fakeCipherSvc) Initialize() error                         { return nil }
func (f *fakeCipherSvc) PrewarmEjs() error                         { return nil }
func (f *fakeCipherSvc) PreloadPlayerCode(context.Context, string) error { return nil }
func (f *fakeCipherSvc) ProcessFormats(_ context.Context, playerURL string, formats []response.Format) ([]response.Format, error) {
	f.calls.Add(1)
	if f.fn != nil {
		return f.fn(playerURL, formats)
	}
	return formats, nil
}

func TestStreamExpiryClockSkewAndSources(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	ext := NewInnerTubeExtractor(&fakeConfigParser{}, nil, innertubex.New(&http.Client{}), WithClock(func() time.Time { return now }))

	// Device clock is 3600s ahead of server: URL expire=1_699_996_500 (+3600 => 1_700_000_100, still valid).
	recv := now.Unix()
	ttl := 1000
	res := clientResult{
		response: &response.PlayerResponse{
			StreamingData: &response.StreamingData{ExpiresInSeconds: &ttl},
		},
		responseReceivedAtEpochSeconds: &recv,
		clockAheadSeconds:              3600,
	}
	exp := ext.streamExpiry(res, "https://rr1.googlevideo.com/videoplayback/expire/1699996500?itag=251")
	if exp == nil || exp.Unix() != 1_700_000_100 {
		t.Fatalf("expected clock-skew adjusted expiry 1700000100, got %v", exp)
	}
	if ext.isExpired(exp) {
		t.Fatalf("adjusted expiry should not be expired")
	}

	// Query expire earlier than expiresInSeconds wins.
	res.clockAheadSeconds = 0
	exp2 := ext.streamExpiry(res, "https://rr1.googlevideo.com/videoplayback?expire=1700000050")
	if exp2 == nil || exp2.Unix() != 1_700_000_050 {
		t.Fatalf("expected earliest query expire 1700000050, got %v", exp2)
	}
}

func TestExtractorHeadersBoundedRangeProbeAndBootstrapCache(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	var probeHits atomic.Int32
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/videoplayback" {
			probeHits.Add(1)
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: 4096,
				Header:        http.Header{"Content-Length": []string{"4096"}},
				Body:          io.NopCloser(strings.NewReader("")),
			}, nil
		}
		return jsonResponse(http.StatusOK, `{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"dQw4w9WgXcQ","lengthSeconds":"120"},"streamingData":{"adaptiveFormats":[{"itag":251,"mimeType":"audio/webm; codecs=\"opus\"","bitrate":128000,"url":"https://rr1.googlevideo.com/videoplayback?itag=251&expire=1700003600"}]}}`, nil), nil
	})}
	it := innertubex.New(hc)
	defer it.Close()
	it.SetVisitorData("VD_INIT")

	sts := 20123
	var stored string
	cfgParser := &fakeConfigParser{
		watchCfg: &PlayerConfig{PlayerURL: "https://www.youtube.com/s/player/abcd1234/base.js", SignatureTimestamp: &sts, ClientVersion: "2.20250101.00.00"},
	}
	ext := NewInnerTubeExtractor(cfgParser, nil, it, WithClock(func() time.Time { return now }))

	// Install bootstrap cache with pre-populated snapshot -> skips FetchConfig.
	snap := snapshotFromConfig(*cfgParser.watchCfg, models.DefaultYouTubeLocale(), now.UnixMilli())
	stored = snap.encode()
	ext.SetPlayerBootstrapCache(
		func(context.Context) (string, error) { return stored, nil },
		func(_ context.Context, s string) error { stored = s; return nil },
	)

	hints := DefaultContentHints()
	hints.PlaybackClientOverrideID = "ANDROID_VR_1_65_10"
	stream, err := ext.Extract(context.Background(), "dQw4w9WgXcQ", hints, nil, AudioQualityHigh, "")
	if err != nil {
		t.Fatalf("Extract ANDROID_VR failed: %v", err)
	}
	if stream.ContentLengthBytes == nil || *stream.ContentLengthBytes != 4096 || probeHits.Load() != 1 {
		t.Fatalf("expected bounded-range probe to resolve length 4096, got %v hits=%d", stream.ContentLengthBytes, probeHits.Load())
	}
	if len(stream.Headers) != 0 {
		t.Fatalf("ANDROID_VR must not include UA/Origin/Referer headers, got %v", stream.Headers)
	}
	if cfgParser.watchCalls.Load() != 0 {
		t.Fatalf("expected restored bootstrap snapshot to skip watch FetchConfig, got %d", cfgParser.watchCalls.Load())
	}
	if !stream.RequireBoundedRange || !stream.UseRangeChunks || stream.RangeChunkSizeBytes != 512*1024 {
		t.Fatalf("unexpected bounded range flags: req=%t chunks=%t size=%d", stream.RequireBoundedRange, stream.UseRangeChunks, stream.RangeChunkSizeBytes)
	}
}

func TestExtractorSabrAndCipherFallback(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	sts := 20123
	ustreamer := base64.RawURLEncoding.EncodeToString([]byte("ustreamer-config"))
	cipherSvc := &fakeCipherSvc{
		fn: func(_ string, formats []response.Format) ([]response.Format, error) {
			out := make([]response.Format, len(formats))
			copy(out, formats)
			for i := range out {
				out[i].URL = strings.ReplaceAll(out[i].URL, "n=raw", "n=solved")
				if out[i].SignatureCipher != "" {
					out[i].URL = "https://rr1.googlevideo.com/videoplayback?itag=251&expire=1700003600&sig=ok"
				}
			}
			return out, nil
		},
	}

	// SABR path validates bootstrap and runs n-transform on serverAbrStreamingUrl.
	hcSabr := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := json.Marshal(map[string]any{
			"playabilityStatus": map[string]any{"status": "OK"},
			"videoDetails":      map[string]any{"videoId": "dQw4w9WgXcQ", "lengthSeconds": "120"},
			"playerConfig": map[string]any{
				"mediaCommonConfig": map[string]any{
					"mediaUstreamerRequestConfig": map[string]any{"videoPlaybackUstreamerConfig": ustreamer},
				},
			},
			"streamingData": map[string]any{
				"serverAbrStreamingUrl": "https://rr1.googlevideo.com/videoplayback?n=raw&expire=1700003600",
				"adaptiveFormats": []map[string]any{
					{"itag": 251, "mimeType": `audio/webm; codecs="opus"`, "bitrate": 128000, "lastModified": "1000", "approxDurationMs": "120000"},
					{"itag": 160, "mimeType": `video/mp4; codecs="avc1"`, "bitrate": 200000, "width": 256, "height": 144, "lastModified": "1000"},
				},
			},
		})
		return jsonResponse(http.StatusOK, string(body), nil), nil
	})}
	itSabr := innertubex.New(hcSabr)
	defer itSabr.Close()
	extSabr := NewInnerTubeExtractor(&fakeConfigParser{
		watchCfg: &PlayerConfig{PlayerURL: "https://www.youtube.com/s/player/abcd/base.js", SignatureTimestamp: &sts},
	}, cipherSvc, itSabr, WithClock(func() time.Time { return now }))

	hSabr := DefaultContentHints()
	hSabr.PlaybackClientOverrideID = "ANDROID_VR_SABR"
	sabrStream, err := extSabr.Extract(context.Background(), "dQw4w9WgXcQ", hSabr, nil, AudioQualityHigh, "")
	if err != nil {
		t.Fatalf("SABR extraction failed: %v", err)
	}
	if sabrStream.AudioURL != "sabr://dQw4w9WgXcQ" || sabrStream.SabrBootstrap == nil {
		t.Fatalf("expected sabr:// URL and bootstrap, got %s %v", sabrStream.AudioURL, sabrStream.SabrBootstrap)
	}
	if !strings.Contains(sabrStream.SabrBootstrap.ServerAbrStreamingURL, "n=solved") {
		t.Fatalf("expected n-transformed SABR URL, got %s", sabrStream.SabrBootstrap.ServerAbrStreamingURL)
	}
	if cipherSvc.calls.Load() != 1 {
		t.Fatalf("expected 1 cipher call for SABR n-transform, got %d", cipherSvc.calls.Load())
	}

	// Cipher path resolves signatureCipher URLs cleanly.
	hcCipher := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"dQw4w9WgXcQ","lengthSeconds":"120"},"streamingData":{"adaptiveFormats":[{"itag":251,"mimeType":"audio/webm; codecs=\"opus\"","bitrate":128000,"signatureCipher":"s=abc&url=https://rr1.googlevideo.com/videoplayback"}]}}`
		return jsonResponse(http.StatusOK, body, nil), nil
	})}
	itCipher := innertubex.New(hcCipher)
	defer itCipher.Close()
	extCipher := NewInnerTubeExtractor(&fakeConfigParser{
		watchCfg: &PlayerConfig{PlayerURL: "https://www.youtube.com/s/player/abcd/base.js", SignatureTimestamp: &sts},
	}, cipherSvc, itCipher, WithClock(func() time.Time { return now }))
	hCipher := DefaultContentHints()
	hCipher.PlaybackClientOverrideID = "WEB_REMIX"
	cipherStream, err := extCipher.Extract(context.Background(), "dQw4w9WgXcQ", hCipher, nil, AudioQualityHigh, "")
	if err != nil {
		t.Fatalf("cipher extraction failed: %v", err)
	}
	if !strings.Contains(cipherStream.AudioURL, "sig=ok") {
		t.Fatalf("expected deciphered URL, got %s", cipherStream.AudioURL)
	}
}

func TestBootstrapSnapshotTTLAndValidation(t *testing.T) {
	sts := 20123
	loc := models.DefaultYouTubeLocale()
	snap := snapshotFromConfig(PlayerConfig{
		PlayerURL:          "https://www.youtube.com/s/player/abcd1234/base.js",
		SignatureTimestamp: &sts,
		ClientVersion:      "2.20250101.00.00",
	}, loc, 10_000)
	if cfg := snap.toPlayerConfig(loc, 20_000, 60_000); cfg == nil {
		t.Fatalf("expected valid bootstrap snapshot within TTL")
	}
	if cfg := snap.toPlayerConfig(loc, 100_000, 60_000); cfg != nil {
		t.Fatalf("expected expired bootstrap snapshot to be rejected")
	}
	if cfg := snap.toPlayerConfig(models.YouTubeLocale{GL: "DE", HL: "de"}, 20_000, 60_000); cfg != nil {
		t.Fatalf("expected mismatched locale snapshot to be rejected")
	}
	snap.PlayerURL = "https://evil.example/s/player/abcd/base.js"
	if cfg := snap.toPlayerConfig(loc, 20_000, 60_000); cfg != nil {
		t.Fatalf("expected untrusted player URL snapshot to be rejected")
	}
}
