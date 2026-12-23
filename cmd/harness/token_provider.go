package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/miukyo/innertubex/extraction"
	"github.com/miukyo/innertubex/extraction/potoken"
	"github.com/miukyo/innertubex/internal/httpx"
)

const harnessUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36"

var safeTokenVidRe = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

type harnessTokenProvider struct {
	http        *http.Client
	proxyURL    *url.URL
	executable  string
	onEvent     func(string)
	mu          sync.Mutex
	browser     *browserRuntime
	visitor     string
	cookieValue string
	playerToken string
	expiresAtMs int64
	closed      bool
}

func newHarnessTokenProvider(base *http.Client, proxyURL *url.URL, executable string, onEvent func(string)) *harnessTokenProvider {
	if onEvent == nil {
		onEvent = func(string) {}
	}
	return &harnessTokenProvider{
		http:       httpx.NewNoRedirectClient(base),
		proxyURL:   proxyURL,
		executable: executable,
		onEvent:    onEvent,
	}
}

func (p *harnessTokenProvider) Capabilities() extraction.TokenProviderCapabilities {
	return extraction.TokenProviderCapabilities{
		Providers:   map[extraction.PoTokenProviderKind]struct{}{extraction.ProviderWebPageAttestation: {}},
		UsesWebView: true,
	}
}

func (p *harnessTokenProvider) PeekCachedPoToken(_, _, _ string) *extraction.PoTokenResult {
	return nil
}

func (p *harnessTokenProvider) GetPoToken(ctx context.Context, videoID, visitorData, cookie string) (*extraction.PoTokenResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errors.New("Token provider is closed")
	}
	if !safeTokenVidRe.MatchString(videoID) || !isValidVisitor(visitorData) || len(cookie) > 16_384 || strings.ContainsAny(cookie, "\r\n") {
		return nil, errors.New("Invalid token request inputs")
	}
	started := time.Now()
	stage := "bootstrap"
	fail := func(err error) (*extraction.PoTokenResult, error) {
		p.resetLocked()
		p.onEvent(fmt.Sprintf("token failed stage=%s elapsedMs=%d type=%T", stage, time.Since(started).Milliseconds(), err))
		if strings.HasPrefix(err.Error(), "Chromium unavailable") {
			return nil, err
		}
		return nil, fmt.Errorf("PO token minting failed at %s", stage)
	}

	if (p.visitor != "" && (p.visitor != visitorData || p.cookieValue != cookie)) || (p.expiresAtMs > 0 && time.Now().UnixMilli() >= p.expiresAtMs) {
		p.resetLocked()
	}
	if p.browser == nil {
		p.browser = newBrowserRuntime(p.executable, p.proxyURL)
	}
	cachedPlayer := p.playerToken != ""
	if !cachedPlayer {
		stage = "watch"
		watchURL := "https://www.youtube.com/watch?v=" + url.QueryEscape(videoID)
		cVal := "SOCS=CAI"
		if cookie != "" {
			cVal = cookie + "; SOCS=CAI"
		}
		page, err := p.getBounded(ctx, watchURL, 4*1024*1024, map[string]string{
			"User-Agent":        harnessUserAgent,
			"Accept":            "text/html",
			"X-Goog-Visitor-Id": visitorData,
			"Cookie":            cVal,
		})
		if err != nil {
			return fail(err)
		}
		att, err := potoken.ParseWebPageAttestationContext(page)
		if err != nil {
			return fail(err)
		}
		stage = "interpreter"
		rawInterp, err := potoken.ParseAttestationInterpreterURL(att.Challenge)
		if err != nil {
			return fail(err)
		}
		interpURL, err := potoken.RequireTrustedAttestationInterpreterURL(rawInterp)
		if err != nil {
			return fail(err)
		}
		interpJS, err := p.getBounded(ctx, interpURL, 8*1024*1024, map[string]string{"User-Agent": harnessUserAgent})
		if err != nil {
			return fail(err)
		}
		challengeData, err := potoken.ParseAttestationChallengeData(att.Challenge, interpJS)
		if err != nil {
			return fail(err)
		}
		stage = "browser"
		evJSON, _ := json.Marshal(att.EventID)
		script := fmt.Sprintf(`globalThis.yt = {config_: {EVENT_ID: %s}};
window.yt = globalThis.yt;
globalThis.__po = {state:'running'};
runBotGuard(%s).then(r => {
  globalThis.__signal = r.webPoSignalOutput;
  globalThis.__po = {state:'ready', value:r.botguardResponse};
}).catch(() => {globalThis.__po = {state:'error'}});
'started';`, string(evJSON), challengeData)
		if _, err := p.browser.evaluate(ctx, script); err != nil {
			return fail(err)
		}
		snapshot, err := p.awaitBrowser(ctx)
		if err != nil {
			return fail(err)
		}
		stage = "integrity"
		snapJSON, _ := json.Marshal(snapshot)
		body := `["O43z0dpjhgX20SCx4KAo",` + string(snapJSON) + `]`
		respBody, err := p.postBounded(ctx, "https://www.youtube.com/api/jnn/v1/GenerateIT", body, 1024*1024)
		if err != nil {
			return fail(err)
		}
		integ, err := potoken.ParseIntegrityTokenData(respBody)
		if err != nil {
			return fail(err)
		}
		stage = "minter"
		minterScript := fmt.Sprintf(`globalThis.__po = {state:'running'};
createPoTokenMinter(globalThis.__signal, %s).then(() => {
  globalThis.__po = {state:'ready', value:'ready'};
}).catch(() => {globalThis.__po = {state:'error'}});
'started';`, integ.TokenJavaScript)
		if _, err := p.browser.evaluate(ctx, minterScript); err != nil {
			return fail(err)
		}
		if _, err := p.awaitBrowser(ctx); err != nil {
			return fail(err)
		}
		exp, err := tokenExpiry(time.Now().UnixMilli(), integ.LifetimeSeconds)
		if err != nil {
			return fail(err)
		}
		p.expiresAtMs = exp
		stage = "player"
		pTok, err := p.mint(ctx, visitorData)
		if err != nil {
			return fail(err)
		}
		p.playerToken = pTok
		p.visitor = visitorData
		p.cookieValue = cookie
	}
	stage = "video"
	gvs, err := p.mint(ctx, videoID)
	if err != nil {
		return fail(err)
	}
	if time.Now().UnixMilli() >= p.expiresAtMs {
		return fail(errors.New("Token integrity expired"))
	}
	cnt := 2
	if cachedPlayer {
		cnt = 1
	}
	p.onEvent(fmt.Sprintf("token minted stage=visitor+video elapsedMs=%d count=%d", time.Since(started).Milliseconds(), cnt))
	return &extraction.PoTokenResult{
		PlayerRequestToken: p.playerToken,
		StreamingDataToken: gvs,
		VisitorData:        visitorData,
	}, nil
}

func (p *harnessTokenProvider) Prewarm(ctx context.Context, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("Token provider is closed")
	}
	if p.browser == nil {
		rt := newBrowserRuntime(p.executable, p.proxyURL)
		if _, err := rt.evaluate(ctx, "'ready'"); err != nil {
			_ = rt.Close()
			return err
		}
		p.browser = rt
		p.onEvent("token browser ready")
	}
	return nil
}

func (p *harnessTokenProvider) InvalidateAttestation(_ context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resetLocked()
	return nil
}

func (p *harnessTokenProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.resetLocked()
	return nil
}

func (p *harnessTokenProvider) resetLocked() {
	if p.browser != nil {
		_ = p.browser.Close()
		p.browser = nil
	}
	p.visitor = ""
	p.cookieValue = ""
	p.playerToken = ""
	p.expiresAtMs = 0
}

func (p *harnessTokenProvider) mint(ctx context.Context, id string) (string, error) {
	u8, err := potoken.StringToU8(id)
	if err != nil {
		return "", err
	}
	script := fmt.Sprintf(`globalThis.__po = {state:'running'};
obtainPoToken(%s).then(t => {
  globalThis.__po = {state:'ready', value:Array.from(t).join(',')};
}).catch(() => {globalThis.__po = {state:'error'}});
'started';`, u8)
	if _, err := p.browser.evaluate(ctx, script); err != nil {
		return "", err
	}
	raw, err := p.awaitBrowser(ctx)
	if err != nil {
		return "", err
	}
	return potoken.U8ToBase64(raw)
}

func (p *harnessTokenProvider) awaitBrowser(ctx context.Context) (string, error) {
	tCtx, cancel := context.WithTimeout(ctx, 17*time.Second)
	defer cancel()
	for {
		raw, err := p.browser.evaluate(tCtx, "JSON.stringify(globalThis.__po || null)")
		if err != nil {
			return "", err
		}
		var state struct {
			State string `json:"state"`
			Value string `json:"value"`
		}
		if json.Unmarshal([]byte(raw), &state) == nil {
			switch state.State {
			case "ready":
				return state.Value, nil
			case "error":
				return "", errors.New("Browser token computation failed")
			}
		}
		t := time.NewTimer(25 * time.Millisecond)
		select {
		case <-t.C:
		case <-tCtx.Done():
			t.Stop()
			return "", tCtx.Err()
		}
	}
}

func (p *harnessTokenProvider) getBounded(ctx context.Context, target string, limit int, headers map[string]string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("Token endpoint HTTP %d", resp.StatusCode)
	}
	return httpx.ReadTextLimited(resp, limit)
}

func (p *harnessTokenProvider) postBounded(ctx context.Context, target, body string, limit int) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewBufferString(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json+protobuf")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", harnessUserAgent)
	req.Header.Set("x-goog-api-key", "AIzaSyDyT5W0Jh49F30Pqqtyfdf7pDLFKLJoAnw")
	req.Header.Set("x-user-agent", "grpc-web-javascript/0.1")
	resp, err := p.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("Token endpoint HTTP %d", resp.StatusCode)
	}
	return httpx.ReadTextLimited(resp, limit)
}

func tokenExpiry(nowMs, lifetimeSeconds int64) (int64, error) {
	if lifetimeSeconds <= 1 {
		return 0, errors.New("Token integrity expired")
	}
	life := min(lifetimeSeconds, int64(6*3600))
	margin := min(int64(600), max(int64(1), life/10))
	return nowMs + (life-margin)*1000, nil
}

func isValidVisitor(vd string) bool {
	if len(vd) == 0 || len(vd) > 4096 {
		return false
	}
	for i := 0; i < len(vd); i++ {
		if vd[i] < 0x21 || vd[i] > 0x7e {
			return false
		}
	}
	return true
}
