package innertubex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/utils"
)

func TestAuthHeadersAndEndpointRouting(t *testing.T) {
	fixedNow := time.Unix(1_700_000_000, 0)
	var lastReq *http.Request
	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		lastReq = req.Clone(context.Background())
		return makeResponse(200, `{}`, nil), nil
	})}, WithClock(func() time.Time { return fixedNow }))
	defer it.Close()

	it.SetLocale(models.YouTubeLocale{GL: "DE", HL: "de"})
	if err := it.ReplaceSession("SID=1; PREF=f1=50000000&hl=en&gl=US; __Secure-3PAPISID=tok3", "vd-1", "ds-1", "1", true, "pg-1"); err != nil {
		t.Fatal(err)
	}

	resp, err := it.Player(context.Background(), models.ClientWebRemix, "dQw4w9WgXcQ", "", nil, "", "", "")
	if err != nil {
		t.Fatalf("Player: %v", err)
	}
	_ = resp.Body.Close()

	if lastReq.URL.String() != "https://music.youtube.com/youtubei/v1/player?prettyPrint=false" {
		t.Fatalf("unexpected URL: %s", lastReq.URL)
	}
	if lastReq.Header.Get("Origin") != originMusic || lastReq.Header.Get("Referer") != refererMusic {
		t.Fatalf("unexpected origin/referer: %q / %q", lastReq.Header.Get("Origin"), lastReq.Header.Get("Referer"))
	}
	if got := lastReq.Header.Get("X-Goog-PageId"); got != "pg-1" {
		t.Fatalf("X-Goog-PageId = %q, want pg-1", got)
	}
	if got := lastReq.Header.Get("X-Goog-AuthUser"); got != "1" {
		t.Fatalf("X-Goog-AuthUser = %q, want 1", got)
	}
	wantHash := fmt.Sprintf("SAPISIDHASH %d_%s", fixedNow.Unix(), utils.SHA1Hex(fmt.Sprintf("%d tok3 %s", fixedNow.Unix(), originMusic)))
	if got := lastReq.Header.Get("Authorization"); got != wantHash {
		t.Fatalf("Authorization = %q, want %q", got, wantHash)
	}
	cookie := lastReq.Header.Get("Cookie")
	if !strings.Contains(cookie, "PREF=hl=de&gl=DE&f1=50000000") {
		t.Fatalf("PREF cookie not updated properly: %q", cookie)
	}

	// Verify routing for embedded client and WEB_CREATOR / MWEB
	api, origin, _ := resolveEndpointBase("browse", models.ClientWebCreator)
	if api != apiBaseStudio || origin != originStudio {
		t.Fatalf("WEB_CREATOR routing wrong: %s %s", api, origin)
	}
	api, origin, _ = resolveEndpointBase("browse", models.ClientMWeb)
	if api != apiBaseMWeb || origin != originMWeb {
		t.Fatalf("MWEB routing wrong: %s %s", api, origin)
	}
	if _, err := it.Player(context.Background(), models.ClientTVHTML5SimplyEmbeddedPlayer, "dQw4w9WgXcQ", "", nil, "", "", ""); err != nil {
		t.Fatalf("embedded Player: %v", err)
	}
	if lastReq.Header.Get("Referer") != "https://www.reddit.com/" {
		t.Fatalf("embedded referer = %q, want https://www.reddit.com/", lastReq.Header.Get("Referer"))
	}
}

func TestNoRedirectOnAuthenticatedPostAndStats(t *testing.T) {
	var hits atomic.Int32
	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		hits.Add(1)
		h := make(http.Header)
		h.Set("Location", "https://evil.example/steal")
		return makeResponse(302, "", h), nil
	})})
	defer it.Close()
	_ = it.ReplaceSession("SAPISID=secret", "vd", "", "0", true, "")

	resp, err := it.AccountMenu(context.Background(), models.ClientWebRemix)
	if err != nil {
		t.Fatalf("AccountMenu: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 302 || hits.Load() != 1 {
		t.Fatalf("expected redirect stopped at 302 with 1 hit, got status=%d hits=%d", resp.StatusCode, hits.Load())
	}

	// RegisterPlayback must send raw cookie (not PREF-injected) and block redirects
	var sawCookie string
	it2 := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		sawCookie = req.Header.Get("Cookie")
		return makeResponse(204, "", nil), nil
	})})
	defer it2.Close()
	_ = it2.ReplaceSession("SAPISID=rawonly", "vd", "", "0", true, "")
	sResp, err := it2.RegisterPlayback(context.Background(), models.ClientWebRemix, "https://s.youtube.com/api/stats/playback?secret=1", "cpn1", "", "0", nil, nil)
	if err != nil {
		t.Fatalf("RegisterPlayback: %v", err)
	}
	_ = sResp.Body.Close()
	if sawCookie != "SAPISID=rawonly" {
		t.Fatalf("RegisterPlayback cookie = %q, want raw SAPISID=rawonly", sawCookie)
	}
	if _, err := it2.RegisterPlayback(context.Background(), models.ClientWebRemix, "https://evil.example/api/stats/playback", "cpn1", "", "0", nil, nil); err == nil {
		t.Fatal("expected unapproved stats host to be rejected")
	}
}

func TestRetryPolicyAndFieldMaskFallback(t *testing.T) {
	var attempts atomic.Int32
	var waits []time.Duration
	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		n := attempts.Add(1)
		if n == 1 {
			h := make(http.Header)
			h.Set("Retry-After", "1")
			return makeResponse(429, "slow", h), nil
		}
		return makeResponse(200, `{"ok":true}`, nil), nil
	})}, WithRetryDelay(func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}))
	defer it.Close()

	resp, err := it.Browse(context.Background(), models.ClientWebRemix, "FEmusic_home", "", "", false)
	if err != nil {
		t.Fatalf("Browse with retryable 429: %v", err)
	}
	_ = resp.Body.Close()
	if attempts.Load() != 2 || len(waits) != 1 || waits[0] != time.Second {
		t.Fatalf("attempts=%d waits=%v, want 2 attempts and 1s wait", attempts.Load(), waits)
	}

	// 429 without Retry-After must NOT retry
	attempts.Store(0)
	itNoRA := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		attempts.Add(1)
		return makeResponse(429, "", nil), nil
	})}, WithRetryDelay(func(context.Context, time.Duration) error { return nil }))
	defer itNoRA.Close()
	if _, err := itNoRA.Browse(context.Background(), models.ClientWebRemix, "FEmusic_home", "", "", false); err == nil {
		t.Fatal("expected HTTPStatusError for 429 without Retry-After")
	}
	if attempts.Load() != 1 {
		t.Fatalf("429 without Retry-After retried: attempts=%d", attempts.Load())
	}

	// 429 with Retry-After > 5s must NOT retry
	attempts.Store(0)
	itHighRA := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		attempts.Add(1)
		h := make(http.Header)
		h.Set("Retry-After", "10")
		return makeResponse(429, "", h), nil
	})}, WithRetryDelay(func(context.Context, time.Duration) error { return nil }))
	defer itHighRA.Close()
	if _, err := itHighRA.Browse(context.Background(), models.ClientWebRemix, "FEmusic_home", "", "", false); err == nil {
		t.Fatal("expected HTTPStatusError for 429 with Retry-After 10s")
	}
	if attempts.Load() != 1 {
		t.Fatalf("429 with Retry-After=10s retried: attempts=%d", attempts.Load())
	}

	// PlayerTextWithSessionBound disables field mask permanently after HTTP 400 fallback succeeds
	var masks []string
	itMask := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		m := req.Header.Get(fieldMaskHeader)
		masks = append(masks, m)
		if m != "" {
			return makeResponse(400, "bad mask", nil), nil
		}
		h := make(http.Header)
		h.Set("Date", "Tue, 14 Nov 2023 22:13:20 GMT")
		return makeResponse(200, `{"playabilityStatus":{"status":"OK"}}`, h), nil
	})})
	defer itMask.Close()
	var serverTime int64
	snap := itMask.SessionSnapshot()
	text, err := itMask.PlayerTextWithSessionBound(context.Background(), models.ClientTVHTML5, "dQw4w9WgXcQ", nil, "", snap, "", 1024*1024, func(sec int64) { serverTime = sec })
	if err != nil {
		t.Fatalf("PlayerTextWithSessionBound: %v", err)
	}
	if !strings.Contains(text, `"OK"`) || serverTime != 1700000000 {
		t.Fatalf("unexpected text=%q serverTime=%d", text, serverTime)
	}
	if len(masks) != 2 || masks[0] != PlayerResponseTVFieldMask || masks[1] != "" {
		t.Fatalf("unexpected masks: %v", masks)
	}
	if _, err := itMask.PlayerTextWithSessionBound(context.Background(), models.ClientWebRemix, "dQw4w9WgXcQ", nil, "", snap, "", 1024*1024, nil); err != nil {
		t.Fatalf("second PlayerTextWithSessionBound: %v", err)
	}
	if len(masks) != 3 || masks[2] != "" {
		t.Fatalf("expected mask to stay disabled, got %v", masks)
	}
}

func TestTVBearerAndMediaContentLength(t *testing.T) {
	var sawAuth, sawCookie string
	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodHead {
			if req.Header.Get("Cookie") != "" || req.Header.Get("Authorization") != "" || req.Header.Get("Accept-Encoding") != "identity" {
				t.Errorf("MediaContentLength leaked headers or wrong encoding: %v", req.Header)
			}
			resp := makeResponse(200, "", nil)
			resp.ContentLength = 4200
			return resp, nil
		}
		sawAuth = req.Header.Get("Authorization")
		sawCookie = req.Header.Get("Cookie")
		return makeResponse(200, `{"ok":true}`, nil), nil
	})})
	defer it.Close()
	_ = it.ReplaceSession("SAPISID=do-not-send", "vd", "", "0", true, "")
	snap := it.SessionSnapshot()

	if _, _, err := it.PlayerWithTVBearerSessionBound(context.Background(), models.ClientTVHTML5, "dQw4w9WgXcQ", nil, snap, "bad token\r\n", nil); err == nil {
		t.Fatal("expected non-header-safe bearer token to fail")
	}
	body, ok, err := it.PlayerWithTVBearerSessionBound(context.Background(), models.ClientTVHTML5, "dQw4w9WgXcQ", nil, snap, "valid-bearer-123", nil)
	if err != nil || !ok || body != `{"ok":true}` {
		t.Fatalf("TVBearer got body=%q ok=%t err=%v", body, ok, err)
	}
	if sawAuth != "Bearer valid-bearer-123" || sawCookie != "" {
		t.Fatalf("unexpected TVBearer headers auth=%q cookie=%q", sawAuth, sawCookie)
	}

	// MediaContentLength rejects non-googlevideo or non-/videoplayback
	cl, err := it.MediaContentLength(context.Background(), "https://evil.example/videoplayback", map[string]string{"Cookie": "x", "Range": "bytes=0-1"})
	if err != nil || cl != nil {
		t.Fatalf("expected nil for unapproved media URL, got cl=%v err=%v", cl, err)
	}
	cl, err = it.MediaContentLength(context.Background(), "https://rr1---sn.googlevideo.com/videoplayback?id=1", map[string]string{"Cookie": "x", "Range": "bytes=0-1"})
	if err != nil || cl == nil || *cl != 4200 {
		t.Fatalf("expected 4200, got cl=%v err=%v", cl, err)
	}
}

func TestVisitorSingleFlightFallbackAndCooldown(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var mu sync.Mutex
	var swCalls, hpCalls int
	failBoth := false
	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		if req.URL.Path == "/sw.js_data" {
			swCalls++
			return makeResponse(500, "", nil), nil
		}
		hpCalls++
		if failBoth {
			return makeResponse(200, "<html>no visitor here</html>", nil), nil
		}
		// Large trailing payload after visitorData to verify early stop reads it
		return &http.Response{
			StatusCode: 200,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`<html><script>{"VISITOR_DATA":"CgtFALLBACK"}</script>` + strings.Repeat("x", 1024))),
		}, nil
	})}, WithClock(func() time.Time { return now }), WithRetryDelay(func(context.Context, time.Duration) error { return nil }))
	defer it.Close()

	snap := it.SessionSnapshot()
	var wg sync.WaitGroup
	results := make([]string, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			vd, err := it.FetchFreshVisitorDataForSession(context.Background(), snap, false)
			if err != nil {
				t.Errorf("fetch %d: %v", idx, err)
			}
			results[idx] = vd
		}(i)
	}
	wg.Wait()
	for i, vd := range results {
		if vd != "CgtFALLBACK" {
			t.Fatalf("result %d = %q, want CgtFALLBACK", i, vd)
		}
	}
	if swCalls != 1 || hpCalls != 1 {
		t.Fatalf("expected single-flight (1 sw, 1 hp), got sw=%d hp=%d", swCalls, hpCalls)
	}

	// Verify 30s failure cooldown
	it2 := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		if req.URL.Path == "/sw.js_data" {
			swCalls++
			return makeResponse(200, ")]}'\n[invalid]", nil), nil
		}
		hpCalls++
		return makeResponse(200, "<html>none</html>", nil), nil
	})}, WithClock(func() time.Time { return now }), WithRetryDelay(func(context.Context, time.Duration) error { return nil }))
	defer it2.Close()

	swCalls, hpCalls = 0, 0
	snap2 := it2.SessionSnapshot()
	if vd, err := it2.FetchFreshVisitorDataForSession(context.Background(), snap2, false); err != nil || vd != "" {
		t.Fatalf("expected empty visitor data, got %q err=%v", vd, err)
	}
	if vd, err := it2.FetchFreshVisitorDataForSession(context.Background(), snap2, false); err != nil || vd != "" {
		t.Fatalf("expected cooldown empty visitor data, got %q err=%v", vd, err)
	}
	if swCalls != 1 || hpCalls != 1 {
		t.Fatalf("cooldown failed to suppress repeat fetch: sw=%d hp=%d", swCalls, hpCalls)
	}
	_ = errors.New
}
