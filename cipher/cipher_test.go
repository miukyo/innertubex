package cipher

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mkResp(status int, body string, hdr http.Header) *http.Response {
	h := make(http.Header)
	for k, v := range hdr {
		h[k] = append([]string(nil), v...)
	}
	return &http.Response{
		StatusCode:    status,
		Status:        http.StatusText(status),
		Header:        h,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func TestRemotePlayerConfigParser(t *testing.T) {
	valid := `{"schemaVersion":1,"players":{
		"1234abcd":{"sig":"ab(1,2,INPUT)","nClass":"xy","sts":20123,"aliases":["deadbeef"]},
		"bad_hash":{"sig":"ab(1,2,INPUT)","nClass":"xy","sts":20123}
	}}`
	res := ParseRemotePlayerConfig(valid)
	if !res.OK() || len(res.Configs) != 2 || len(res.SkippedEntries) != 1 {
		t.Fatalf("unexpected parse result: %+v", res)
	}
	if res.Configs["deadbeef"].SignatureTimestamp != 20123 {
		t.Fatalf("alias missing: %+v", res.Configs)
	}

	// Reject string schemaVersion, string sts, unsupported schema, duplicates, depth > 16, tokens > 16384
	for _, bad := range []string{
		`{"schemaVersion":"1","players":{}}`,
		`{"schemaVersion":2,"players":{}}`,
		`{"schemaVersion":1,"players":{"1234abcd":{"sig":"ab(1,2,INPUT)","nClass":"xy","sts":1},"deadbeef":{"sig":"ab(1,2,INPUT)","nClass":"xy","sts":1,"aliases":["1234abcd"]}}}`,
		strings.Repeat("[", 17) + strings.Repeat("]", 17),
		`[` + strings.Repeat("1,", 17000) + `1]`,
	} {
		if ParseRemotePlayerConfig(bad).OK() {
			t.Fatalf("expected failure for %q", bad[:min(40, len(bad))])
		}
	}

	// Legacy STS
	if sts, ok := ParseLegacySignatureTimestamp(`{"playerHash":"1234abcd","player":{"sts":19999}}`, "1234abcd"); !ok || sts != 19999 {
		t.Fatalf("unexpected legacy sts: %d %t", sts, ok)
	}
	if _, ok := ParseLegacySignatureTimestamp(`{"playerHash":"other","sts":19999}`, "1234abcd"); ok {
		t.Fatal("mismatched playerHash should be rejected")
	}

	// URL helpers
	u := "https://www.youtube.com/s/player/abcdef12/player_es6.vflset/fr_FR/base.js"
	if got := ExtractPlayerHash(u); got != "abcdef12" {
		t.Fatalf("hash = %q", got)
	}
	if got := CanonicalPlayerURL(u); got != "https://www.youtube.com/s/player/abcdef12/player_ias.vflset/en_GB/base.js" {
		t.Fatalf("canonical = %q", got)
	}
}

func TestRemotePlayerConfigStoreValidationAndLifecycle(t *testing.T) {
	for _, bad := range []string{
		"http://raw.githubusercontent.com/MetrolistGroup/faraday/main/player_configs.json",
		"https://raw.githubusercontent.com/other/faraday/main/player_configs.json",
		"https://raw.githubusercontent.com/MetrolistGroup/faraday/%2e%2e/secret/player_configs.json",
		"https://user:pw@cdn.jsdelivr.net/gh/MetrolistGroup/faraday@main/player_configs.json",
	} {
		if _, err := ValidatedSourceURL(bad); err == nil {
			t.Fatalf("expected rejection for %q", bad)
		}
	}

	const srcURL = "https://raw.githubusercontent.com/MetrolistGroup/faraday/main/player_configs.json"
	const payload = `{"schemaVersion":1,"players":{"1111aaaa":{"sig":"ab(1,2,INPUT)","nClass":"xy","sts":20200}}}`
	var nowMs, monoMs atomic.Int64
	nowMs.Store(1_000_000)
	monoMs.Store(100_000)
	var hits atomic.Int32
	var etagHit atomic.Bool
	hc := &http.Client{Transport: rtFunc(func(req *http.Request) (*http.Response, error) {
		hits.Add(1)
		if req.Header.Get("If-None-Match") == `"v1"` {
			etagHit.Store(true)
			return mkResp(304, "", nil), nil
		}
		h := make(http.Header)
		h.Set("ETag", `"v1"`)
		return mkResp(200, payload, h), nil
	})}
	repo := NewMemoryPlayerConfigRepository(true, srcURL, srcURL)
	store := NewRemotePlayerConfigStore(hc, repo, WithStoreClocks(nowMs.Load, monoMs.Load))
	defer store.Close()

	playerURL := "https://www.youtube.com/s/player/1111aaaa/player_ias.vflset/en_GB/base.js"
	sts, ok := store.GetSignatureTimestamp(context.Background(), playerURL)
	if !ok || sts != 20200 || hits.Load() != 1 {
		t.Fatalf("initial fetch: sts=%d ok=%t hits=%d", sts, ok, hits.Load())
	}
	// Cached within 6h TTL
	if sts, ok = store.GetSignatureTimestamp(context.Background(), playerURL); !ok || sts != 20200 || hits.Load() != 1 {
		t.Fatalf("expected cache hit, hits=%d", hits.Load())
	}
	// Advance past 60s failureRetryMs; unknown hash triggers refresh with ETag 304, then 5m cooldown blocks repeat
	monoMs.Add(61_000)
	if store.forceRefresh(context.Background(), "2222bbbb") {
		t.Fatal("unchanged table should return false")
	}
	if !etagHit.Load() || hits.Load() != 2 {
		t.Fatalf("expected ETag 304 on forceRefresh, etag=%t hits=%d", etagHit.Load(), hits.Load())
	}
	monoMs.Add(10_000)
	_ = store.forceRefresh(context.Background(), "2222bbbb")
	if hits.Load() != 2 {
		t.Fatalf("unknown-hash cooldown failed, hits=%d", hits.Load())
	}
	// Stream rejection uses separate cooldown
	_ = store.refreshAfterStreamRejection(context.Background())
	if hits.Load() != 3 {
		t.Fatalf("stream-rejection refresh should bypass unknown-hash cooldown, hits=%d", hits.Load())
	}
}

func TestCipherServiceURLsAndDiagnostics(t *testing.T) {
	for _, bad := range []string{
		"http://www.youtube.com/s/player/1234abcd/player_ias.vflset/en_GB/base.js",
		"https://evil.example/s/player/1234abcd/base.js",
		"https://www.youtube.com/s/player/%2e%2e/base.js",
		"https://www.youtube.com/s/player/1234abcd/notjs.txt",
	} {
		if _, err := ValidatedPlayerScriptURL(bad); err == nil {
			t.Fatalf("expected player URL rejection for %q", bad)
		}
	}
	if _, err := ValidatedPlayerScriptURL("https://www.youtube.com/s/player/1234abcd/player_ias.vflset/en_GB/base.js"); err != nil {
		t.Fatalf("valid player URL rejected: %v", err)
	}

	diag := sanitizeDiagnostic("boom at https://rr1.googlevideo.com/videoplayback?sig=TOPSECRET\nline2 " + strings.Repeat("a", 300))
	if strings.Contains(diag, "TOPSECRET") || strings.Contains(diag, "\n") || len(diag) > 240 {
		t.Fatalf("diagnostic not properly sanitized: %q", diag)
	}

	// Single-flight player download coalescing + redirect refusal + Dispose
	var hits atomic.Int32
	hc := &http.Client{Transport: rtFunc(func(req *http.Request) (*http.Response, error) {
		n := hits.Add(1)
		if req.URL.Path == "/s/player/deadbeef/player_ias.vflset/en_GB/base.js" {
			h := make(http.Header)
			h.Set("Location", "https://evil.example/x")
			return mkResp(302, "", h), nil
		}
		if n == 1 {
			return mkResp(503, "", nil), nil
		}
		return mkResp(200, "// player script", nil), nil
	})}
	svc := NewService(hc, nil, WithServiceRetryDelay(func(context.Context, time.Duration) error { return nil }))
	defer svc.Dispose()

	code, err := svc.PlayerCode(context.Background(), "https://www.youtube.com/s/player/1234abcd/player_ias.vflset/en_GB/base.js")
	if err != nil || code != "// player script" || hits.Load() != 2 {
		t.Fatalf("PlayerCode retry failed: code=%q err=%v hits=%d", code, err, hits.Load())
	}
	if _, err := svc.PlayerCode(context.Background(), "https://www.youtube.com/s/player/deadbeef/player_ias.vflset/en_GB/base.js"); err == nil {
		t.Fatal("expected redirect refusal")
	}

	// URL parameter helper sanity
	u := "https://rr1---sn.googlevideo.com/videoplayback?itag=251&n=abc%2B1#frag"
	vs, ve, enc, ok := findNParameterInQuery(u)
	if !ok || enc != "abc%2B1" {
		t.Fatalf("findNParameterInQuery: %d %d %q %t", vs, ve, enc, ok)
	}
	rep, ok := replaceQueryParameterInApprovedURL(u, vs, ve, "xyz+2")
	if !ok || !strings.Contains(rep, "n=xyz%2B2#frag") {
		t.Fatalf("replaceQueryParameterInApprovedURL: %q %t", rep, ok)
	}
	app, ok := appendQueryParameterToApprovedURL("https://rr1---sn.googlevideo.com/videoplayback?itag=251", "sig", "a b")
	if !ok || !strings.HasSuffix(app, "&sig=a%20b") {
		t.Fatalf("appendQueryParameterToApprovedURL: %q %t", app, ok)
	}
}
