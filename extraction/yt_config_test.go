package extraction

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/miukyo/innertubex"
)

func TestYtConfigURLAndRedirectAllowlists(t *testing.T) {
	uOK, _ := url.Parse("https://www.youtube.com/watch?v=dQw4w9WgXcQ")
	if !approvedYouTubeConfigURL(uOK) {
		t.Fatalf("expected youtube watch URL to be approved")
	}
	for _, bad := range []string{
		"http://www.youtube.com/watch?v=dQw4w9WgXcQ",
		"https://www.youtube.com:8443/watch?v=dQw4w9WgXcQ",
		"https://evil.example/watch?v=dQw4w9WgXcQ",
		"https://user@www.youtube.com/watch?v=dQw4w9WgXcQ",
		"https://www.youtube.com/s/player/abcd/../base.js",
		"https://www.youtube.com/s/player/abcd/%2e%2e/base.js",
	} {
		u, _ := url.Parse(bad)
		if approvedYouTubeConfigURL(u) {
			t.Fatalf("expected %s to be rejected", bad)
		}
	}

	// Redirect to untrusted host must be blocked.
	hcEvil := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"https://attacker.example/watch?v=dQw4w9WgXcQ"}},
			Body:       io.NopCloser(strings.NewReader("")),
		}, nil
	})}
	pEvil := NewYtConfigParser(hcEvil, innertubex.New(hcEvil), nil, nil, nil)
	if _, err := pEvil.FetchConfig(context.Background(), "dQw4w9WgXcQ", false); err == nil {
		t.Fatalf("expected redirect to attacker host to fail")
	}

	// Allowed redirect succeeds and parses player URL, STS, visitorData, clientVersion.
	hits := 0
	hcOK := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		if hits == 1 {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://m.youtube.com/watch?v=dQw4w9WgXcQ"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		}
		html := `<html><script>ytcfg.set({"VISITOR_DATA":"VD_123","INNERTUBE_CLIENT_VERSION":"2.20250101.00.00","PLAYER_JS_URL":"/s/player/abcd1234/player_ias.vflset/en_GB/base.js","STS":20123});</script></html>`
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/html"}},
			Body:       io.NopCloser(strings.NewReader(html)),
		}, nil
	})}
	pOK := NewYtConfigParser(hcOK, innertubex.New(hcOK), nil, nil, nil)
	cfg, err := pOK.FetchConfig(context.Background(), "dQw4w9WgXcQ", false)
	if err != nil {
		t.Fatalf("FetchConfig failed: %v", err)
	}
	if cfg.PlayerURL != "https://www.youtube.com/s/player/abcd1234/player_ias.vflset/en_GB/base.js" {
		t.Fatalf("unexpected PlayerURL: %s", cfg.PlayerURL)
	}
	if cfg.SignatureTimestamp == nil || *cfg.SignatureTimestamp != 20123 {
		t.Fatalf("unexpected STS: %v", cfg.SignatureTimestamp)
	}
	if cfg.VisitorData != "VD_123" || cfg.ClientVersion != "2.20250101.00.00" {
		t.Fatalf("unexpected visitor/version: %q %q", cfg.VisitorData, cfg.ClientVersion)
	}

	// Too many redirects fail.
	hcLoop := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"https://www.youtube.com/watch?v=dQw4w9WgXcQ"}},
			Body:       io.NopCloser(strings.NewReader("")),
		}, nil
	})}
	pLoop := NewYtConfigParser(hcLoop, innertubex.New(hcLoop), nil, nil, nil)
	if _, err := pLoop.FetchConfig(context.Background(), "dQw4w9WgXcQ", false); err == nil {
		t.Fatalf("expected redirect loop to fail after max redirects")
	}
}

func TestSigTimestampScanEdgeCases(t *testing.T) {
	html := `<html><script>
	// sts: 11111
	/* signatureTimestamp: 22222 */
	var re = /sts: 33333/;
	var bad = {sts: 4444};
	var bad2 = {sts: 555556};
	var good = {"signatureTimestamp": 20999};
	</script></html>`
	ts := extractSignatureTimestamp(html)
	if ts == nil || *ts != 20999 {
		t.Fatalf("expected 20999 ignoring comments/regex/non-5-digit values, got %v", ts)
	}
	// Streaming prefix scan stops once 5-digit STS has delimiter.
	sc := &sigTimestampScan{bodyStart: -1}
	if got := sc.scanPrefix(`<html><script>{"STS":2012`); got != nil {
		t.Fatalf("expected nil on incomplete number, got %v", *got)
	}
	if got := sc.scanPrefix(`<html><script>{"STS":20123}`); got == nil || *got != 20123 {
		t.Fatalf("expected 20123 on complete prefix, got %v", got)
	}
}
