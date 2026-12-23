package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/extraction"
	"github.com/miukyo/innertubex/sabr"
)

func TestParseOptionsAndValidateCases(t *testing.T) {
	opts, err := parseOptions([]string{"--id", "dQw4w9WgXcQ", "--id", "9bZkp7q19f0", "--client", "AUTO", "--premium-confirmed"})
	if err != nil {
		t.Fatalf("parseOptions failed: %v", err)
	}
	if len(opts["id"]) != 2 || opts["client"][0] != "AUTO" || opts["premium-confirmed"][0] != "true" {
		t.Fatalf("unexpected opts: %+v", opts)
	}
	if _, err := parseOptions([]string{"--client", "AUTO", "--client", "SABR_FIRST"}); err == nil {
		t.Fatalf("expected duplicate option error")
	}
	if _, err := parseOptions([]string{"--unknown"}); err == nil {
		t.Fatalf("expected unknown option error")
	}
	cases := []Case{{Alias: "normal_one", VideoID: "dQw4w9WgXcQ"}}
	if err := validateCases(cases); err != nil || cases[0].Hint != "normal" {
		t.Fatalf("expected valid default hint, got err=%v hint=%q", err, cases[0].Hint)
	}
	if err := validateCases([]Case{{Alias: "BadAlias", VideoID: "dQw4w9WgXcQ"}}); err == nil {
		t.Fatalf("expected uppercase alias to fail")
	}
	if err := validateCases([]Case{{Alias: "dup", VideoID: "dQw4w9WgXcQ"}, {Alias: "dup", VideoID: "9bZkp7q19f0"}}); err == nil {
		t.Fatalf("expected duplicate alias to fail")
	}
	if err := validateCases([]Case{{Alias: "a", VideoID: "short"}}); err == nil {
		t.Fatalf("expected invalid video ID to fail")
	}
}

func TestReadCookieFileAndParseProxy(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "cookie.txt")
	if err := os.WriteFile(good, []byte("SAPISID=abc\nSID=xyz\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readCookieFile(good)
	if err != nil || got != "SAPISID=abc; SID=xyz" {
		t.Fatalf("unexpected cookie read: %q err=%v", got, err)
	}
	bad := filepath.Join(dir, "bad.txt")
	if err := os.WriteFile(bad, []byte("noequals\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readCookieFile(bad); err == nil {
		t.Fatalf("expected invalid cookie line to fail")
	}
	if u, err := parseProxy("http://127.0.0.1:8080"); err != nil || u == nil || u.Host != "127.0.0.1:8080" {
		t.Fatalf("expected valid proxy, got %v err=%v", u, err)
	}
	for _, p := range []string{"https://127.0.0.1:8080", "http://user:pass@127.0.0.1:8080", "http://127.0.0.1:8080/path", "http://127.0.0.1"} {
		if _, err := parseProxy(p); err == nil {
			t.Fatalf("expected proxy %q to be rejected", p)
		}
	}
}

func TestShouldFailTerminal4xxAndSafeAttempt(t *testing.T) {
	if !shouldFail(nil) {
		t.Fatalf("empty results should fail")
	}
	if shouldFail([]Attempt{{Status: "pass"}, {Status: "unsupported"}}) {
		t.Fatalf("pass+unsupported should succeed")
	}
	if !shouldFail([]Attempt{{Status: "pass"}, {Status: "fail"}}) {
		t.Fatalf("any fail should fail")
	}
	sabr429 := []map[string]any{{"endpoint": "sabr", "status": 429}}
	if terminalMedia4xx(sabr429, "SABR", "pass") {
		t.Fatalf("SABR 429 should not be terminal")
	}
	media403 := []map[string]any{{"endpoint": "media", "status": 403}}
	if !terminalMedia4xx(media403, "DIRECT", "pass") {
		t.Fatalf("media 403 should be terminal")
	}
	if safeAttempt("selection:login") != "selection" || safeAttempt("playability:OK") != "playability" || safeAttempt("request:Err") != "request_failure" || safeAttempt("playable_response") != "playable_response" {
		t.Fatalf("unexpected safeAttempt mappings")
	}
}

func TestCaptureRedactionHeadersEventsAndErrors(t *testing.T) {
	raw := `{"videoId":"SECRET_VID","context":{"client":{"clientName":"WEB_REMIX","clientVersion":"1.20250101.00.00","visitorData":"SECRET_VD"}},"playabilityStatus":{"status":"OK","reason":"SECRET"},"streamingData":{"adaptiveFormats":[{"itag":251,"bitrate":128000,"url":"https://rr1.googlevideo.com/videoplayback?sig=SECRET"}]},"unknownSecretKey":"VAL"}`
	san := safeJSON(raw)
	enc, err := json.Marshal(san)
	if err != nil {
		t.Fatal(err)
	}
	s := string(enc)
	for _, secret := range []string{"SECRET_VID", "SECRET_VD", "SECRET", "unknownSecretKey", "VAL"} {
		if strings.Contains(s, secret) {
			t.Fatalf("safeJSON leaked %q in %s", secret, s)
		}
	}
	if !strings.Contains(s, `"WEB_REMIX"`) || !strings.Contains(s, `"OK"`) || !strings.Contains(s, `251`) || !strings.Contains(s, `128000`) {
		t.Fatalf("safeJSON dropped allowlisted fields: %s", s)
	}

	h := make(http.Header)
	h.Set("Content-Type", "audio/webm; codecs=opus")
	h.Set("Content-Length", "1234")
	h.Set("Content-Range", "bytes 0-10/1234")
	h.Set("Cookie", "SAPISID=SECRET")
	h.Set("X-Youtube-Client-Name", "67")
	sh := safeHeaders(h)
	if _, leaked := sh["Cookie"]; leaked {
		t.Fatalf("safeHeaders leaked Cookie")
	}
	if sh["Content-Type"] != "audio/webm" || sh["Content-Length"] != int64(1234) || sh["Content-Range"] != "bytes 0-10/1234" || sh["X-Youtube-Client-Name"] != "67" {
		t.Fatalf("unexpected safeHeaders: %+v", sh)
	}

	ev := safeEvent(innertubex.LogEvent{Level: innertubex.LogLevelWarn, Tag: "SecretTag", Message: "secret cookie message"})
	if ev != "WARN:other:event" {
		t.Fatalf("expected redacted safeEvent, got %q", ev)
	}
	if safeError(&net.DNSError{}) != "dns" {
		t.Fatalf("expected dns safeError")
	}
	if safeError(&sabr.SabrError{Kind: sabr.FailureAttestationRequired, Message: "secret"}) != "ATTESTATION_REQUIRED" {
		t.Fatalf("expected ATTESTATION_REQUIRED safeError")
	}
	if safeError(errors.New("secret error with https://example.com")) != "failure" {
		t.Fatalf("expected generic failure safeError")
	}
}

func TestAllowedMediaAndHlsAndPlaylistParsing(t *testing.T) {
	if !allowedMedia("https://rr1.googlevideo.com/videoplayback?itag=251") {
		t.Fatalf("expected valid googlevideo URL")
	}
	for _, bad := range []string{
		"http://rr1.googlevideo.com/videoplayback",
		"https://rr1.googlevideo.com:8443/videoplayback",
		"https://user@rr1.googlevideo.com/videoplayback",
		"https://evil.example/videoplayback",
		"https://rr1.googlevideo.com/other",
	} {
		if allowedMedia(bad) {
			t.Fatalf("expected allowedMedia(%q) false", bad)
		}
	}

	if !allowedHls("https://manifest.googlevideo.com/api/manifest/hls_variant/index.m3u8", false) {
		t.Fatalf("expected valid HLS URL")
	}
	for _, bad := range []string{
		"https://manifest.googlevideo.com/api/manifest/../secret",
		"https://manifest.googlevideo.com/api/manifest/%2e%2e/secret",
		"https://user@manifest.googlevideo.com/api/manifest/a.m3u8",
		"https://manifest.googlevideo.com/api/manifest/a.m3u8#frag",
		"https://manifest.googlevideo.com:8443/api/manifest/a.m3u8",
	} {
		if allowedHls(bad, false) {
			t.Fatalf("expected allowedHls(%q) false", bad)
		}
	}

	rng, end, err := hlsRange("1024@512", 0)
	if err != nil || rng != "bytes=512-1535" || end != 1536 {
		t.Fatalf("unexpected hlsRange: %q end=%d err=%v", rng, end, err)
	}
	if _, _, err := hlsRange("0@0", 0); err == nil {
		t.Fatalf("expected zero-size hlsRange error")
	}

	master := "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",DEFAULT=YES,URI=\"audio.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=500000,AUDIO=\"aud\"\nvideo.m3u8\n"
	sel, label, ok, err := hlsSelection(master, "https://manifest.googlevideo.com/api/manifest/master.m3u8", false, nil, extraction.AudioQualityHigh)
	if err != nil || !ok || !strings.HasSuffix(sel, "/audio.m3u8") || label != "AUDIO_0" {
		t.Fatalf("unexpected hlsSelection: %q %q ok=%t err=%v", sel, label, ok, err)
	}

	media := "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:5.0,\nseg1.ts\n#EXTINF:4.5,\nseg2.ts\n#EXT-X-ENDLIST\n"
	pl, err := parseHls(media, "https://manifest.googlevideo.com/api/manifest/index.m3u8", false)
	if err != nil || !pl.end || len(pl.parts) != 2 || pl.parts[1].start != 5000 {
		t.Fatalf("unexpected parseHls: %+v err=%v", pl, err)
	}
	drm := "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"k\"\n#EXTINF:5.0,\nseg.ts\n"
	if _, err := parseHls(drm, "https://manifest.googlevideo.com/api/manifest/index.m3u8", false); err == nil {
		t.Fatalf("expected DRM HLS playlist to be rejected")
	}
}

func TestPlaybackMathTokenExpiryAndWriteReport(t *testing.T) {
	plan := defaultPlaybackPlan()
	dur := int64(200)
	fwd, err := forwardSeekMs(plan, &dur)
	if err != nil || fwd != 90_000 {
		t.Fatalf("expected forward seek 90000, got %d err=%v", fwd, err)
	}
	short := int64(40)
	if _, err := forwardSeekMs(plan, &short); err == nil {
		t.Fatalf("expected short clip forward seek error")
	}

	sm, dm := int64(10_000), int64(5_000)
	pre, err := sabrPrerollMs(12_000, sabr.Chunk{StartMs: &sm, DurationMs: &dm})
	if err != nil || pre != 2_000 {
		t.Fatalf("expected preroll 2000, got %d err=%v", pre, err)
	}
	if _, err := sabrPrerollMs(12_000, sabr.Chunk{IsInitialization: true, StartMs: &sm, DurationMs: &dm}); err == nil {
		t.Fatalf("expected init chunk to fail sabrPrerollMs")
	}
	if got := pcmDeadlineNanos(1000, 5000, 1600, true); got != 5000+100_000_000 {
		t.Fatalf("expected underrun rebase deadline, got %d", got)
	}
	exp, err := tokenExpiry(1_000_000, 3600)
	if err != nil || exp != 1_000_000+(3600-360)*1000 {
		t.Fatalf("unexpected tokenExpiry: %d err=%v", exp, err)
	}
	if _, err := tokenExpiry(1_000_000, 1); err == nil {
		t.Fatalf("expected <=1s lifetime to fail tokenExpiry")
	}

	dir := t.TempDir()
	ex, st := int64(120), int64(250)
	itag := 251
	if err := writeReport(dir, []Attempt{{
		Alias: "track1", Requested: "AUTO", Phase: "cold", Iteration: 1, Status: "pass",
		Actual: "WEB_REMIX", Itag: &itag, ExtractionMs: &ex, StartupMs: &st,
		Stages: []Stage{{Name: "initial", TargetMs: 0, AdvancedMs: 70000, PCMBytes: 1120000, MediaBytes: 500000, Status: "pass"}},
	}}); err != nil {
		t.Fatalf("writeReport failed: %v", err)
	}
	sum, err := os.ReadFile(filepath.Join(dir, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sum), "Passed 1, failed 0, unsupported 0") || !strings.Contains(string(sum), "| track1 | AUTO |") || !strings.Contains(string(sum), "| initial |") {
		t.Fatalf("unexpected summary.md:\n%s", string(sum))
	}
}

func TestFFmpegOptionalSmoke(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	// Verify decodeFile rejects invalid format string even when ffmpeg is installed.
	if _, err := decodeFile(t.Context(), "nonexistent", 1, 5, "avi"); err == nil {
		t.Fatalf("expected unsupported format error")
	}
}
