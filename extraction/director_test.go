package extraction

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/models"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(status int, body string, headers map[string]string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

type fakeTokenProvider struct {
	caps   TokenProviderCapabilities
	result *PoTokenResult
	calls  atomic.Int32
}

func (f *fakeTokenProvider) Capabilities() TokenProviderCapabilities { return f.caps }
func (f *fakeTokenProvider) GetPoToken(_ context.Context, _, _, _ string) (*PoTokenResult, error) {
	f.calls.Add(1)
	return f.result, nil
}
func (f *fakeTokenProvider) PeekCachedPoToken(_, _, _ string) *PoTokenResult { return nil }
func (f *fakeTokenProvider) Prewarm(context.Context, string) error           { return nil }
func (f *fakeTokenProvider) InvalidateAttestation(context.Context) error     { return nil }
func (f *fakeTokenProvider) Close() error                                    { return nil }

type staticStrategy struct {
	candidates []SelectedClient
}

func (s staticStrategy) ResolveClients(ContentHints) []models.YouTubeClient { return nil }
func (s staticStrategy) SelectClients(ClientSelectionRequest) ClientSelectionResult {
	return ClientSelectionResult{Candidates: s.candidates}
}

func TestPlayerJSONScannerDRMAndLimits(t *testing.T) {
	clean := `{"playabilityStatus":{"status":"OK"},"streamingData":{"adaptiveFormats":[{"itag":251,"drmFamilies":[],"widevine":false,"licenseUrl":""}]}}`
	if got := inspectPlayerJSON(clean); got != playerJSONClean {
		t.Fatalf("expected clean for falsy DRM keys, got %v", got)
	}

	drm := `{"playabilityStatus":{"status":"OK"},"streamingData":{"adaptiveFormats":[{"itag":251,"wi\u0064evine":true}]}}`
	if got := inspectPlayerJSON(drm); got != playerJSONDRMDetected {
		t.Fatalf("expected DRM detected for escaped key, got %v", got)
	}

	overrideFalse := `{"streamingData":{"drmParams":"abc","drmParams":""}}`
	if got := inspectPlayerJSON(overrideFalse); got != playerJSONClean {
		t.Fatalf("expected last key override to falsy to be clean, got %v", got)
	}

	deep := strings.Repeat(`{"a":`, scannerMaxDepth+5) + `1` + strings.Repeat(`}`, scannerMaxDepth+5)
	if got := inspectPlayerJSON(deep); got != playerJSONUnbounded {
		t.Fatalf("expected unbounded for excessive nesting depth, got %v", got)
	}

	var manyEntries strings.Builder
	manyEntries.WriteByte('[')
	for i := 0; i <= scannerMaxEntries+10; i++ {
		if i > 0 {
			manyEntries.WriteByte(',')
		}
		manyEntries.WriteByte('1')
	}
	manyEntries.WriteByte(']')
	if got := inspectPlayerJSON(manyEntries.String()); got != playerJSONUnbounded {
		t.Fatalf("expected unbounded for excessive entries, got %v", got)
	}
}

func TestDirectorWireIdentitySharesUntokenizedResponse(t *testing.T) {
	var hits atomic.Int32
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hits.Add(1)
		body := `{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"dQw4w9WgXcQ","lengthSeconds":"120"},"streamingData":{"adaptiveFormats":[{"itag":251,"mimeType":"audio/webm; codecs=\"opus\"","bitrate":128000,"lastModified":"123","url":"https://rr1.googlevideo.com/videoplayback?itag=251&n=abc&expire=1900000000"}]}}`
		return jsonResponse(http.StatusOK, body, nil), nil
	})}
	it := innertubex.New(hc)
	defer it.Close()

	m1 := FindManifestByID("WEB_REMIX")
	m2 := FindManifestByID("WEB_REMIX_SABR")
	dir := newPlayerClientDirector(it, staticStrategy{
		candidates: []SelectedClient{
			{Client: m1.Client, Manifest: m1},
			{Client: m2.Client, Manifest: m2},
		},
	}, unavailableTokenProvider{}, NopHealthMonitor, innertubex.NopLogger, time.Now)

	sts := 20000
	cfg := PlayerConfig{PlayerURL: "https://www.youtube.com/s/player/abcd1234/base.js", SignatureTimestamp: &sts}
	_, err := dir.fetchPlayerResponses(context.Background(), "dQw4w9WgXcQ", cfg, DefaultContentHints(), nil, false, false, false, false, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("fetchPlayerResponses failed: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected WEB_REMIX and WEB_REMIX_SABR to share 1 untokenized request via wireIdentity, got %d", got)
	}
}

func TestDirectorTVBearerSingleShotClearsCookies(t *testing.T) {
	var seenCookie, seenAuth string
	var hits atomic.Int32
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hits.Add(1)
		seenCookie = r.Header.Get("Cookie")
		seenAuth = r.Header.Get("Authorization")
		body := `{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"dQw4w9WgXcQ","lengthSeconds":"120"},"streamingData":{"adaptiveFormats":[{"itag":251,"mimeType":"audio/webm; codecs=\"opus\"","bitrate":160000,"url":"https://rr1.googlevideo.com/videoplayback?itag=251&expire=1900000000"}]}}`
		return jsonResponse(http.StatusOK, body, nil), nil
	})}
	it := innertubex.New(hc)
	defer it.Close()
	if err := it.SetCookie("SAPISID=secret_sap; SID=secret_sid"); err != nil {
		t.Fatalf("SetCookie failed: %v", err)
	}
	snap := it.SessionSnapshot()
	cred, err := NewTVBearerCredential("tv_bearer_tok", "TVHTML5", time.Now().Add(time.Minute), snap.Generation, "tv_visitor")
	if err != nil {
		t.Fatalf("NewTVBearerCredential failed: %v", err)
	}
	dir := newPlayerClientDirector(it, NewContentAwareFallbackStrategy(nil), unavailableTokenProvider{}, NopHealthMonitor, innertubex.NopLogger, time.Now)
	budget := newPlayerRequestBudget(2, 10*time.Second)
	batch, err := dir.fetchPlayerResponses(context.Background(), "dQw4w9WgXcQ", PlayerConfig{}, DefaultContentHints(), nil, true, false, false, false, budget, nil, cred, nil)
	if err != nil {
		t.Fatalf("fetchPlayerResponses failed: %v", err)
	}
	if len(batch.playableResponses) != 1 || !batch.playableResponses[0].bearerAuthenticated || batch.playableResponses[0].profileID != "TVHTML5__bearer" {
		t.Fatalf("unexpected bearer batch: %+v", batch.playableResponses)
	}
	if seenCookie != "" {
		t.Fatalf("TV bearer request leaked Cookie header: %q", seenCookie)
	}
	if seenAuth != "Bearer tv_bearer_tok" {
		t.Fatalf("expected Bearer auth header, got %q", seenAuth)
	}
	// Bearer responses must never be cached in budget.
	if len(budget.responses) != 0 {
		t.Fatalf("expected bearer response not to be cached, got %d", len(budget.responses))
	}
	// Stale generation credential must be rejected without network call.
	staleCred, _ := NewTVBearerCredential("tv_bearer_tok", "TVHTML5", time.Now().Add(time.Minute), snap.Generation+5, "")
	batch2, _ := dir.fetchPlayerResponses(context.Background(), "dQw4w9WgXcQ", PlayerConfig{}, DefaultContentHints(), nil, true, false, false, false, newPlayerRequestBudget(1, 5*time.Second), nil, staleCred, nil)
	if len(batch2.playableResponses) != 0 || hits.Load() != 1 {
		t.Fatalf("expected stale credential to make no request, got hits=%d", hits.Load())
	}
}

func TestDirectorTokenMintingVisitorBindingAndRestrictedRetry(t *testing.T) {
	var seenPoTokens []string
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		po := ""
		if sid, ok := req["serviceIntegrityDimensions"].(map[string]any); ok {
			if p, ok := sid["poToken"].(string); ok {
				po = p
			}
		}
		seenPoTokens = append(seenPoTokens, po)
		if po == "" {
			return jsonResponse(http.StatusOK, `{"playabilityStatus":{"status":"LOGIN_REQUIRED","reason":"Sign in to confirm your age","desktopLegacyAgeGateReason":1},"videoDetails":{"videoId":"dQw4w9WgXcQ"}}`, nil), nil
		}
		return jsonResponse(http.StatusOK, `{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"dQw4w9WgXcQ","lengthSeconds":"120"},"streamingData":{"adaptiveFormats":[{"itag":251,"mimeType":"audio/webm; codecs=\"opus\"","bitrate":128000,"url":"https://rr1.googlevideo.com/videoplayback?itag=251&expire=1900000000"}]}}`, nil), nil
	})}
	it := innertubex.New(hc)
	defer it.Close()
	it.SetVisitorData("VD_MATCH")

	// Reject mismatched visitorData token first.
	badTP := &fakeTokenProvider{
		caps:   TokenProviderCapabilities{Providers: map[PoTokenProviderKind]struct{}{ProviderWebPageAttestation: {}}},
		result: &PoTokenResult{PlayerRequestToken: "P_TOK", StreamingDataToken: "GVS_TOK", VisitorData: "VD_WRONG"},
	}
	m := FindManifestByID("WEB_REMIX")
	// Use a client with optional player token binding to exercise untokenized-first -> age-gate retry.
	optM := *m
	optM.PoTokens.Player = PoTokenRule{Requirement: PoTokenOptional, Binding: models.PoTokenBindingVisitorData, Providers: []PoTokenProviderKind{ProviderWebPageAttestation}}
	optM.PoTokens.GVS = PoTokenRule{Requirement: PoTokenOptional, Binding: models.PoTokenBindingVideoID, Providers: []PoTokenProviderKind{ProviderWebPageAttestation}}

	dirBad := newPlayerClientDirector(it, staticStrategy{candidates: []SelectedClient{{Client: optM.Client, Manifest: &optM}}}, badTP, NopHealthMonitor, innertubex.NopLogger, time.Now)
	bBad, _ := dirBad.fetchPlayerResponses(context.Background(), "dQw4w9WgXcQ", PlayerConfig{PlayerURL: "https://www.youtube.com/s/player/abcd/base.js"}, DefaultContentHints(), nil, true, false, false, false, nil, nil, nil, nil)
	if len(bBad.playableResponses) != 0 {
		t.Fatalf("expected mismatched visitorData token to be rejected")
	}

	// Matching token succeeds on restricted retry.
	seenPoTokens = nil
	goodTP := &fakeTokenProvider{
		caps:   TokenProviderCapabilities{Providers: map[PoTokenProviderKind]struct{}{ProviderWebPageAttestation: {}}},
		result: &PoTokenResult{PlayerRequestToken: "P_TOK", StreamingDataToken: "GVS_TOK", VisitorData: "VD_MATCH"},
	}
	dirGood := newPlayerClientDirector(it, staticStrategy{candidates: []SelectedClient{{Client: optM.Client, Manifest: &optM}}}, goodTP, NopHealthMonitor, innertubex.NopLogger, time.Now)
	bGood, err := dirGood.fetchPlayerResponses(context.Background(), "dQw4w9WgXcQ", PlayerConfig{PlayerURL: "https://www.youtube.com/s/player/abcd/base.js"}, DefaultContentHints(), nil, true, false, false, false, nil, nil, nil, nil)
	if err != nil || len(bGood.playableResponses) != 1 || !bGood.playableResponses[0].usedPoToken || bGood.playableResponses[0].streamingDataPoToken != "GVS_TOK" {
		t.Fatalf("expected successful restricted retry with PO token, got batch=%+v err=%v", bGood.playableResponses, err)
	}
	if len(seenPoTokens) != 2 || seenPoTokens[0] != "" || seenPoTokens[1] != "P_TOK" {
		t.Fatalf("expected untokenized then P_TOK request sequence, got %v", seenPoTokens)
	}
}
