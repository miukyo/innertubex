package extraction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/models/response"
	"github.com/miukyo/innertubex/sabr"
)

const (
	directorTag                    = "PlayerClientDirector"
	poTokenFetchTimeout            = 18 * time.Second
	defaultPlayerRequestTimeout    = 8 * time.Second
	defaultVisitorDataFetchTimeout = 8 * time.Second
	maxPlayerResponseBytes         = 4 * 1024 * 1024
	defaultExtractionTimeBudget    = 30 * time.Second
)

var (
	errPlayerRequestBudgetExhausted = errors.New("player request budget exhausted")
	nParamRegexDirector             = regexp.MustCompile(`(?i)[?&]n=[^&]+`)
	dynamicWebVersionClientNames    = map[string]struct{}{
		"WEB":                 {},
		"WEB_EMBEDDED_PLAYER": {},
	}
	transportProbeClientNames = map[string]struct{}{
		"IOS_MUSIC":              {},
		"ANDROID_KIDS":           {},
		"ANDROID_PRODUCER":       {},
		"MEDIA_CONNECT_FRONTEND": {},
	}
)

type playerRequestTimeoutError struct {
	clientName string
	timeout    time.Duration
	cause      error
}

func (e *playerRequestTimeoutError) Error() string {
	return fmt.Sprintf("player request for %s exceeded %dms", e.clientName, e.timeout.Milliseconds())
}
func (e *playerRequestTimeoutError) Unwrap() error { return e.cause }

type playerClientDirector struct {
	innerTube               *innertubex.InnerTube
	fallbackStrategy        ClientFallbackStrategy
	tokenProvider           TokenProvider
	clientHealthMonitor     ClientHealthMonitor
	logger                  innertubex.Logger
	playerRequestTimeout    time.Duration
	visitorDataFetchTimeout time.Duration
	maxPlayerRequests       int
	now                     func() time.Time
	usesAutomaticCatalog    bool
}

func newPlayerClientDirector(
	it *innertubex.InnerTube,
	strategy ClientFallbackStrategy,
	tp TokenProvider,
	health ClientHealthMonitor,
	logger innertubex.Logger,
	now func() time.Time,
) *playerClientDirector {
	if strategy == nil {
		if health == nil {
			health = NopHealthMonitor
		}
		strategy = NewContentAwareFallbackStrategy(health)
	}
	if tp == nil {
		tp = unavailableTokenProvider{}
	}
	if health == nil {
		health = NopHealthMonitor
	}
	if logger == nil {
		logger = innertubex.NopLogger
	}
	if now == nil {
		now = time.Now
	}
	_, usesAuto := strategy.(*ContentAwareFallbackStrategy)
	return &playerClientDirector{
		innerTube:               it,
		fallbackStrategy:        strategy,
		tokenProvider:           tp,
		clientHealthMonitor:     health,
		logger:                  logger,
		playerRequestTimeout:    defaultPlayerRequestTimeout,
		visitorDataFetchTimeout: defaultVisitorDataFetchTimeout,
		maxPlayerRequests:       len(AutomaticManifests()) * 2,
		now:                     now,
		usesAutomaticCatalog:    usesAuto,
	}
}

func (d *playerClientDirector) includesVisitorBackedLegacy(excluded map[string]bool) bool {
	if cs, ok := d.fallbackStrategy.(*ContentAwareFallbackStrategy); ok {
		return cs.includesVisitorBackedLegacy(excluded)
	}
	return false
}

type playerResponseBatch struct {
	playableResponses                []clientResult
	failures                         []playabilityFailure
	requestFailures                  []error
	attempts                         []StreamAttemptDiagnostic
	onlyAccountGateFailures          bool
	onlyUnavailableFailures          bool
	onlyBootstrapIndependentFailures bool
}

type playerResponseReceipt struct {
	response               *response.PlayerResponse
	visitorData            string
	receivedAtEpochSeconds int64
	clockAheadSeconds      int64
}

func (r playerResponseReceipt) String() string {
	return fmt.Sprintf("PlayerResponseReceipt(receivedAtEpochSeconds=%d)", r.receivedAtEpochSeconds)
}

type playerRequestKey struct {
	client             models.YouTubeClient
	videoID            string
	hasSTS             bool
	sts                int
	poToken            string
	requestSession     innertubex.SessionSnapshot
	encryptedHostFlags string
}

func (k playerRequestKey) String() string {
	return fmt.Sprintf("PlayerRequestKey(client=%s)", k.client.ClientName)
}

type poTokenRequestKey struct {
	videoID     string
	visitorData string
	cookie      string
}

func (k poTokenRequestKey) String() string { return "PoTokenRequestKey(redacted)" }

type poTokenPrefetch struct {
	key  poTokenRequestKey
	done chan struct{}
	val  *PoTokenResult
}

func (p *poTokenPrefetch) await(ctx context.Context) (*PoTokenResult, error) {
	select {
	case <-p.done:
		return p.val, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type playerRequestBudget struct {
	mu                 sync.Mutex
	deadline           time.Time
	remainingCount     int
	ageRestricted      bool
	visitorUnavailable bool
	responses          map[playerRequestKey]*playerResponseReceipt
	failedRequests     map[playerRequestKey]error
	healthReports      map[string]struct{}
	unavailableTokens  map[poTokenRequestKey]struct{}
	mintedTokens       map[poTokenRequestKey]*PoTokenResult
	tokenCtx           context.Context
	tokenCancel        context.CancelFunc
	inFlightTokens     map[poTokenRequestKey]*poTokenPrefetch
	tokenWG            sync.WaitGroup
}

func newPlayerRequestBudget(initial int, totalTime time.Duration) *playerRequestBudget {
	if initial <= 0 {
		initial = 1
	}
	if totalTime <= 0 {
		totalTime = defaultExtractionTimeBudget
	}
	return &playerRequestBudget{
		deadline:          time.Now().Add(totalTime),
		remainingCount:    initial,
		responses:         make(map[playerRequestKey]*playerResponseReceipt),
		failedRequests:    make(map[playerRequestKey]error),
		healthReports:     make(map[string]struct{}),
		unavailableTokens: make(map[poTokenRequestKey]struct{}),
		mintedTokens:      make(map[poTokenRequestKey]*PoTokenResult),
		inFlightTokens:    make(map[poTokenRequestKey]*poTokenPrefetch),
	}
}

func (b *playerRequestBudget) timeLeft(limit time.Duration) (time.Duration, error) {
	left, ok := b.timeLeftOrNull(limit)
	if !ok {
		return 0, errPlayerRequestBudgetExhausted
	}
	return left, nil
}

func (b *playerRequestBudget) timeLeftOrNull(limit time.Duration) (time.Duration, bool) {
	left := time.Until(b.deadline)
	if left <= 0 {
		return 0, false
	}
	if limit > 0 && limit < left {
		return limit, true
	}
	return left, true
}

func (b *playerRequestBudget) remaining() int {
	if time.Until(b.deadline) <= 0 {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.remainingCount
}

func (b *playerRequestBudget) limitRemainingTo(limit int) {
	if limit < 0 {
		limit = 0
	}
	b.mu.Lock()
	if b.remainingCount > limit {
		b.remainingCount = limit
	}
	b.mu.Unlock()
}

func (b *playerRequestBudget) consume() error {
	if _, err := b.timeLeft(0); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.remainingCount <= 0 {
		return errPlayerRequestBudgetExhausted
	}
	b.remainingCount--
	return nil
}

func (b *playerRequestBudget) withTokenScope(parent context.Context, fn func(context.Context) error) error {
	b.mu.Lock()
	alreadyScoped := b.tokenCtx != nil
	b.mu.Unlock()
	if alreadyScoped {
		return fn(parent)
	}
	tCtx, tCancel := context.WithCancel(parent)
	b.mu.Lock()
	b.tokenCtx = tCtx
	b.tokenCancel = tCancel
	b.mu.Unlock()
	defer func() {
		tCancel()
		b.tokenWG.Wait()
		b.mu.Lock()
		clear(b.inFlightTokens)
		b.tokenCtx = nil
		b.tokenCancel = nil
		b.mu.Unlock()
	}()
	return fn(tCtx)
}

func (b *playerRequestBudget) prefetchToken(key poTokenRequestKey, mint func(context.Context) (*PoTokenResult, error)) *poTokenPrefetch {
	b.mu.Lock()
	if existing, ok := b.inFlightTokens[key]; ok {
		b.mu.Unlock()
		return existing
	}
	parentCtx := b.tokenCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	p := &poTokenPrefetch{key: key, done: make(chan struct{})}
	b.inFlightTokens[key] = p
	b.tokenWG.Add(1)
	b.mu.Unlock()

	go func() {
		defer b.tokenWG.Done()
		defer close(p.done)
		limit, err := b.timeLeft(poTokenFetchTimeout)
		if err != nil {
			return
		}
		mCtx, cancel := context.WithTimeout(parentCtx, limit)
		defer cancel()
		res, err := mint(mCtx)
		if err == nil && res != nil {
			p.val = res
		}
	}()
	return p
}

func (b *playerRequestBudget) isAgeRestricted() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ageRestricted
}

func (b *playerRequestBudget) setAgeRestricted() {
	b.mu.Lock()
	b.ageRestricted = true
	b.mu.Unlock()
}

func (b *playerRequestBudget) withKnownAge(hints ContentHints) ContentHints {
	if b.isAgeRestricted() {
		v := true
		hints.IsAgeRestricted = &v
	}
	return hints
}

func (b *playerRequestBudget) isVisitorUnavailable() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.visitorUnavailable
}

func (b *playerRequestBudget) setVisitorUnavailable() {
	b.mu.Lock()
	b.visitorUnavailable = true
	b.mu.Unlock()
}

func (b *playerRequestBudget) isTokenUnavailable(key poTokenRequestKey) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.unavailableTokens[key]
	return ok
}

func (b *playerRequestBudget) markTokenUnavailable(key poTokenRequestKey) {
	b.mu.Lock()
	b.unavailableTokens[key] = struct{}{}
	b.mu.Unlock()
}

func (b *playerRequestBudget) mintedToken(key poTokenRequestKey) *PoTokenResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.mintedTokens[key]
}

func (b *playerRequestBudget) rememberToken(key poTokenRequestKey, token *PoTokenResult) {
	if token == nil {
		return
	}
	b.mu.Lock()
	b.mintedTokens[key] = token
	b.mu.Unlock()
}

func (b *playerRequestBudget) response(key playerRequestKey) (*playerResponseReceipt, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.responses[key]
	return v, ok
}

func (b *playerRequestBudget) remember(key playerRequestKey, resp *playerResponseReceipt) {
	b.mu.Lock()
	b.responses[key] = resp
	b.mu.Unlock()
}

func (b *playerRequestBudget) failedRequest(key playerRequestKey) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.failedRequests[key]
}

func (b *playerRequestBudget) rememberFailure(key playerRequestKey, err error) {
	b.mu.Lock()
	b.failedRequests[key] = err
	b.mu.Unlock()
}

func (b *playerRequestBudget) firstHealthReport(manifestID, outcome string) bool {
	key := manifestID + "\x00" + outcome
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, exists := b.healthReports[key]; exists {
		return false
	}
	b.healthReports[key] = struct{}{}
	return true
}

func (b *playerRequestBudget) hasFailedRequests() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.failedRequests) > 0
}

func (b *playerRequestBudget) terminalFailureReason() ResolveReason {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.failedRequests) > 0 || len(b.responses) == 0 {
		return ""
	}
	var common ResolveReason
	first := true
	for _, r := range b.responses {
		var reason ResolveReason
		if r != nil && r.response != nil {
			reason = toPlayabilityFailure(r.response.PlayabilityStatus).terminalReason()
		}
		if reason == "" {
			return ""
		}
		if first {
			common = reason
			first = false
		} else if reason != common {
			return ""
		}
	}
	return common
}

func wireIdentity(c models.YouTubeClient) models.YouTubeClient {
	c.FriendlyName = ""
	c.RequirePoToken = false
	c.PoTokenBinding = models.PoTokenBindingVideoID
	c.UseWebPoTokens = false
	c.UseSabr = false
	c.SkipPlayerResponseValidation = false
	return c
}

type tokenPlan struct {
	playerBinding  *models.PoTokenBinding
	gvsBinding     *models.PoTokenBinding
	playerRequired bool
	gvsRequired    bool
}

func (p tokenPlan) canMint() bool {
	return p.playerBinding != nil || p.gvsBinding != nil
}

func (p tokenPlan) tokenRequired() bool {
	return p.playerRequired || p.gvsRequired
}

type clientAttempt struct {
	receipt              *playerResponseReceipt
	usedPoToken          bool
	streamingDataPoToken string
}

type clientAttemptResult struct {
	attempt          *clientAttempt
	failure          *playabilityFailure
	requestFailure   error
	budgetExhausted  bool
	tokenUnavailable bool
	observedResponse *response.PlayerResponse
}

func (d *playerClientDirector) fetchPlayerResponses(
	ctx context.Context,
	videoID string,
	playerConfig PlayerConfig,
	hints ContentHints,
	excludedClients map[string]bool,
	acceptCipherOnlyResponse bool,
	directAudioOnlyClients bool,
	wantVideo bool,
	premiumHighQuality bool,
	requestBudget *playerRequestBudget,
	prefetchedPoToken *poTokenPrefetch,
	tvBearerCredential *TVBearerCredential,
	prepareCipher func(),
) (playerResponseBatch, error) {
	if requestBudget == nil {
		limit := d.maxPlayerRequests
		if hints.PlaybackClientOverrideID != "" {
			limit = 1
		}
		requestBudget = newPlayerRequestBudget(limit, defaultExtractionTimeBudget)
	}
	var out playerResponseBatch
	err := requestBudget.withTokenScope(ctx, func(scopedCtx context.Context) error {
		var callErr error
		out, callErr = d.fetchPlayerResponsesInScope(
			scopedCtx,
			videoID,
			playerConfig,
			hints,
			excludedClients,
			acceptCipherOnlyResponse,
			directAudioOnlyClients,
			wantVideo,
			premiumHighQuality,
			requestBudget,
			prefetchedPoToken,
			tvBearerCredential,
			prepareCipher,
		)
		return callErr
	})
	return out, err
}

func (d *playerClientDirector) fetchPlayerResponsesInScope(
	ctx context.Context,
	videoID string,
	playerConfig PlayerConfig,
	hints ContentHints,
	excludedClients map[string]bool,
	acceptCipherOnlyResponse bool,
	directAudioOnlyClients bool,
	wantVideo bool,
	premiumHighQuality bool,
	requestBudget *playerRequestBudget,
	prefetchedPoToken *poTokenPrefetch,
	tvBearerCredential *TVBearerCredential,
	prepareCipher func(),
) (playerResponseBatch, error) {
	startTime := d.now()
	initialSession := d.innerTube.SessionSnapshot()
	var requestVisitorData string
	if strings.TrimSpace(playerConfig.VisitorData) != "" && strings.TrimSpace(playerConfig.EncryptedHostFlags) != "" {
		requestVisitorData = playerConfig.VisitorData
	} else if strings.TrimSpace(initialSession.VisitorData) != "" {
		requestVisitorData = initialSession.VisitorData
	} else if strings.TrimSpace(playerConfig.VisitorData) != "" {
		requestVisitorData = playerConfig.VisitorData
	}
	requestSession := initialSession
	requestSession.VisitorData = requestVisitorData
	authenticated := strings.TrimSpace(requestSession.Sapisid) != ""
	if hints.IsAgeRestricted != nil && *hints.IsAgeRestricted {
		requestBudget.setAgeRestricted()
	}
	routingHints := requestBudget.withKnownAge(hints)
	transportPref := TransportPrefAuto
	switch {
	case hints.IsLive != nil && *hints.IsLive:
		transportPref = TransportPrefHLS
	case hints.SabrFirst || hints.WantVideo:
		transportPref = TransportPrefSabr
	}
	selReq := ClientSelectionRequest{
		Hints:                     routingHints,
		Authenticated:             authenticated,
		Premium:                   hints.Premium,
		AvailablePoTokenProviders: d.tokenProvider.Capabilities().Providers,
		JavaScriptAvailable:       strings.TrimSpace(playerConfig.PlayerURL) != "",
		WebViewAvailable:          d.tokenProvider.Capabilities().UsesWebView,
		FastPathOnly:              directAudioOnlyClients,
		TransportPreference:       transportPref,
		ExcludedClients:           excludedClients,
	}
	var selection ClientSelectionResult
	if cs, ok := d.fallbackStrategy.(*ContentAwareFallbackStrategy); ok {
		selection = cs.selectClientsInternal(selReq, premiumHighQuality, requestVisitorData != "")
	} else {
		selection = d.fallbackStrategy.SelectClients(selReq)
	}
	var attempts []StreamAttemptDiagnostic
	for _, rej := range selection.Rejected {
		attempts = append(attempts, StreamAttemptDiagnostic{
			ClientName: rej.Manifest.Client.ClientName,
			ProfileID:  rej.Manifest.ID,
			UserAgent:  rej.Manifest.Client.UserAgent,
			Outcome:    "selection:" + strings.Join(rej.Reasons, "+"),
		})
	}
	var clients []SelectedClient
	for _, sel := range selection.Candidates {
		prem := d.hasUsablePremium(sel, authenticated, hints.Premium)
		if d.isSelectedExcluded(sel, excludedClients, prem) {
			continue
		}
		if directAudioOnlyClients && wantVideo {
			tp := d.tokenPlanFor(sel, prem)
			if sel.Client.UseSignatureTimestamp || tp.tokenRequired() {
				continue
			}
			if sel.Manifest != nil && (sel.Manifest.Request.SignatureCipher == JSRequired || sel.Manifest.Request.NTransform == JSRequired) {
				continue
			}
		}
		clients = append(clients, sel)
	}
	d.logger.Log(innertubex.LogEvent{
		Level:   innertubex.LogLevelDebug,
		Tag:     directorTag,
		Message: fmt.Sprintf("player client selection candidates=%d rejected=%d wantVideo=%t", len(clients), len(selection.Rejected), hints.WantVideo),
	})

	var playableResults []clientResult
	var failures []playabilityFailure
	var requestFailures []error
	if tvBearerCredential != nil {
		return d.fetchTvBearerResponse(
			ctx, videoID, playerConfig, hints, excludedClients, wantVideo,
			requestBudget, requestSession, tvBearerCredential, attempts, failures, requestFailures,
		)
	}

	requestsConsumedInBatch := 0
	forceTokenizedTvHtml5 := false
	onlyAccountGateFailures := true
	anyLoginSupported := false
	for _, sc := range clients {
		if sc.Client.LoginSupported {
			anyLoginSupported = true
			break
		}
	}
	onlyUnavailableFailures := !directAudioOnlyClients && strings.TrimSpace(playerConfig.PlayerURL) != "" && (!authenticated || anyLoginSupported)
	onlyBootstrapIndependentFailures := true

	for _, declaredClient := range clients {
		if requestsConsumedInBatch >= d.maxPlayerRequests || requestBudget.remaining() <= 0 {
			break
		}
		if hints.PlaybackClientOverrideID == "" && requestBudget.isAgeRestricted() &&
			declaredClient.Manifest != nil && declaredClient.Manifest.Content.AgeRestricted == SupportUnsupported {
			continue
		}
		curSnap := d.innerTube.SessionSnapshot()
		if curSnap.Generation != requestSession.Generation && strings.TrimSpace(curSnap.VisitorData) != "" {
			if updated, ok := d.innerTube.SessionSnapshotWithVisitorData(requestSession, curSnap.VisitorData); ok {
				requestSession = updated
			}
		}
		selectedClient := d.withPlayerConfigVersion(declaredClient, playerConfig)
		client := selectedClient.Client
		if d.usesAutomaticCatalog && selectedClient.Manifest != nil && selectedClient.Manifest.ID == "VISIONOS_0_1" &&
			strings.TrimSpace(requestVisitorData) == "" && hints.PlaybackClientOverrideID == "" {
			continue
		}
		if prepareCipher != nil {
			needPrep := client.UseSignatureTimestamp
			if selectedClient.Manifest != nil {
				req := selectedClient.Manifest.Request.norm()
				needPrep = req.SignatureCipher != JSNever || req.NTransform != JSNever
			}
			if needPrep {
				prepareCipher()
			}
		}
		prem := d.hasUsablePremium(selectedClient, authenticated, hints.Premium)
		tp := d.tokenPlanFor(selectedClient, prem)
		var cachedPoToken *PoTokenResult
		if strings.TrimSpace(requestSession.VisitorData) != "" && d.canUsePoTokens(selectedClient) && tp.canMint() && !prem &&
			!anyInSet(d.profileIDs(selectedClient, true), excludedClients) {
			cookie := ""
			if selectedClient.Manifest == nil || selectedClient.Manifest.Request.Cookies {
				cookie = requestSession.Cookie
			}
			key := poTokenRequestKey{videoID: videoID, visitorData: requestSession.VisitorData, cookie: cookie}
			cand := requestBudget.mintedToken(key)
			if cand == nil {
				if peeked := d.tokenProvider.PeekCachedPoToken(videoID, requestSession.VisitorData, cookie); peeked != nil {
					requestBudget.rememberToken(key, peeked)
					cand = peeked
				}
			}
			if cand != nil && isTokenUsable(*cand, requestSession.VisitorData, tp) {
				cachedPoToken = cand
			}
		}
		untokenizedProfileFailed := d.canUsePoTokens(selectedClient) && anyInSet(d.profileIDs(selectedClient, false), excludedClients)
		forcePoToken := (hints.PlaybackClientOverrideID != "" && d.canUsePoTokens(selectedClient) && !prem) ||
			untokenizedProfileFailed ||
			(forceTokenizedTvHtml5 && client.ClientName == models.ClientTVHTML5.ClientName)
		preferPoToken := selectedClient.Manifest != nil && selectedClient.Manifest.ID == "WEB_REMIX_SABR" &&
			!hints.WantVideo && hints.PlaybackClientOverrideID == "" && !prem &&
			!anyInSet(d.profileIDs(selectedClient, true), excludedClients)

		remainingBefore := requestBudget.remaining()
		attemptResult, fatalErr := d.tryPlayer(
			ctx, selectedClient, videoID, playerConfig, hints,
			d.allowsUntokenizedPlayback(selectedClient, authenticated, prem),
			prem, forcePoToken, cachedPoToken != nil, preferPoToken,
			requestSession, requestBudget, prefetchedPoToken,
		)
		if fatalErr != nil {
			return playerResponseBatch{}, fatalErr
		}
		requestsConsumedInBatch += remainingBefore - requestBudget.remaining()
		attempt := attemptResult.attempt
		failStatus := ""
		if attemptResult.failure != nil {
			failStatus = attemptResult.failure.status
		}
		onlyAccountGateFailures = onlyAccountGateFailures && isAccountGateStatus(failStatus) && attemptResult.requestFailure == nil
		onlyUnavailableFailures = onlyUnavailableFailures && failStatus == "ERROR" && attemptResult.requestFailure == nil &&
			(!client.IsEmbedded || strings.TrimSpace(playerConfig.EncryptedHostFlags) != "")
		onlyBootstrapIndependentFailures = onlyBootstrapIndependentFailures &&
			(isAccountGateStatus(failStatus) || failStatus == "ERROR") && attemptResult.requestFailure == nil

		healthScope := HealthScopeFrom(requestBudget.withKnownAge(hints), authenticated)
		capabilityRestricted := !hints.AllowHLS && attemptResult.observedResponse != nil && isPlayableResponse(attemptResult.observedResponse, client, true)
		if selectedClient.Manifest != nil && selectedClient.Manifest.ID != "" &&
			!(client == models.ClientVisionOS01 && strings.TrimSpace(requestVisitorData) == "") {
			manifestID := selectedClient.Manifest.ID
			switch {
			case attemptResult.requestFailure != nil:
				if requestBudget.firstHealthReport(manifestID, "request") {
					d.recordFailure(manifestID, FailureKindPlayerRequest, healthScope, requestSession.Generation)
				}
			case attempt == nil && !capabilityRestricted && !attemptResult.tokenUnavailable && !attemptResult.budgetExhausted &&
				!isAccountGateStatus(failStatus) && failStatus != "ERROR" && failStatus != "UNPLAYABLE" &&
				failStatus != "VIDEO_UNAVAILABLE" && failStatus != "LIVE_STREAM_OFFLINE":
				if requestBudget.firstHealthReport(manifestID, "playability") {
					d.recordFailure(manifestID, FailureKindPlayability, healthScope, requestSession.Generation)
				}
			}
		}

		profileID := ""
		if attempt != nil {
			profileID = profileIDFor(selectedClient, attempt.usedPoToken)
		}
		outcome := "no_playable_response"
		_, isProbe := transportProbeClientNames[client.ClientName]
		switch {
		case attempt != nil && isProbe:
			outcome = responseTransportOutcome(attempt.receipt.response)
		case attempt != nil:
			outcome = "playable_response"
		case attemptResult.observedResponse != nil && isProbe:
			outcome = responseTransportOutcome(attemptResult.observedResponse)
		case attemptResult.budgetExhausted:
			outcome = "request_budget_exhausted"
		case attemptResult.tokenUnavailable:
			outcome = "po_token_unavailable"
		case failStatus != "":
			outcome = "playability:" + failStatus
		case attemptResult.requestFailure != nil:
			outcome = fmt.Sprintf("request:%T", attemptResult.requestFailure)
		}
		attempts = append(attempts, StreamAttemptDiagnostic{
			ClientName: client.ClientName,
			ProfileID:  profileID,
			UserAgent:  client.UserAgent,
			Outcome:    outcome,
		})

		if attempt != nil {
			cid, _ := strconv.Atoi(client.ClientID)
			res := clientResult{
				clientName:                     client.ClientName,
				profileID:                      profileIDFor(selectedClient, attempt.usedPoToken),
				userAgent:                      client.UserAgent,
				response:                       attempt.receipt.response,
				usedPoToken:                    attempt.usedPoToken,
				streamingDataPoToken:           attempt.streamingDataPoToken,
				clientID:                       cid,
				clientVersion:                  client.ClientVersion,
				useSabr:                        client.UseSabr,
				visitorData:                    attempt.receipt.visitorData,
				responseReceivedAtEpochSeconds: &attempt.receipt.receivedAtEpochSeconds,
				clockAheadSeconds:              attempt.receipt.clockAheadSeconds,
			}
			if excludedClients[res.profileID] {
				continue
			}
			playableResults = append(playableResults, res)
			if acceptCipherOnlyResponse && (!wantVideo || hasUsableVideoTransport(attempt.receipt.response, client.UseSabr, hints)) {
				return playerResponseBatch{
					playableResponses: []clientResult{res},
					failures:          failures,
					requestFailures:   requestFailures,
					attempts:          attempts,
				}, nil
			}
			yieldsDirect := (client.UseSabr && hasUsableSabrAudio(attempt.receipt.response) && (!wantVideo || hasUsableSabrVideo(attempt.receipt.response, hints.AllowWebmVideo))) ||
				(!client.UseSabr && hasPlaybackReadyDirectAudioURL(attempt.receipt.response) && (!wantVideo || hasPlaybackReadyDirectVideoURL(attempt.receipt.response, hints.AllowWebmVideo)))
			if yieldsDirect {
				anyUsedPo := false
				for _, r := range playableResults {
					if r.usedPoToken {
						anyUsedPo = true
						break
					}
				}
				if !wantVideo || attempt.usedPoToken || !anyUsedPo {
					d.logger.Log(innertubex.LogEvent{
						Level: innertubex.LogLevelInfo,
						Tag:   directorTag,
						Message: fmt.Sprintf("playback-ready client response client=%s profile=%s sabr=%t tokenPresent=%t",
							client.ClientName, res.profileID, client.UseSabr, attempt.usedPoToken),
					})
					selected := []clientResult{res}
					if acceptCipherOnlyResponse {
						selected = make([]clientResult, len(playableResults))
						copy(selected, playableResults)
						if wantVideo {
							sort.SliceStable(selected, func(i, j int) bool {
								return selected[i].usedPoToken && !selected[j].usedPoToken
							})
						}
					}
					return playerResponseBatch{
						playableResponses: selected,
						failures:          failures,
						requestFailures:   requestFailures,
						attempts:          attempts,
					}, nil
				}
			}
		} else {
			if attemptResult.failure != nil {
				failures = append(failures, *attemptResult.failure)
			}
			if attemptResult.requestFailure != nil {
				requestFailures = append(requestFailures, attemptResult.requestFailure)
			}
			d.logger.Log(innertubex.LogEvent{
				Level: innertubex.LogLevelWarn,
				Tag:   directorTag,
				Message: fmt.Sprintf("client response unavailable client=%s tokenUnavailable=%t requestFailure=%t failurePresent=%t",
					client.ClientName, attemptResult.tokenUnavailable, attemptResult.requestFailure != nil, attemptResult.failure != nil),
			})
			if client == models.ClientAndroidVR14332 && failStatus == "UNPLAYABLE" {
				forceTokenizedTvHtml5 = true
			}
		}
	}

	_ = startTime
	if len(playableResults) > 0 {
		if wantVideo {
			sort.SliceStable(playableResults, func(i, j int) bool {
				return playableResults[i].usedPoToken && !playableResults[j].usedPoToken
			})
		}
		return playerResponseBatch{
			playableResponses: playableResults,
			failures:          failures,
			requestFailures:   requestFailures,
			attempts:          attempts,
		}, nil
	}
	return playerResponseBatch{
		failures:                         failures,
		requestFailures:                  requestFailures,
		attempts:                         attempts,
		onlyAccountGateFailures:          onlyAccountGateFailures && len(failures) > 0,
		onlyUnavailableFailures:          onlyUnavailableFailures && len(failures) > 0,
		onlyBootstrapIndependentFailures: onlyBootstrapIndependentFailures && len(failures) > 0,
	}, nil
}

func (d *playerClientDirector) fetchTvBearerResponse(
	ctx context.Context,
	videoID string,
	playerConfig PlayerConfig,
	hints ContentHints,
	excludedClients map[string]bool,
	wantVideo bool,
	requestBudget *playerRequestBudget,
	initialSession innertubex.SessionSnapshot,
	credential *TVBearerCredential,
	attempts []StreamAttemptDiagnostic,
	failures []playabilityFailure,
	requestFailures []error,
) (playerResponseBatch, error) {
	manifest := FindManifestByID(credential.ProfileID)
	if manifest == nil || manifest.Client.ClientName != "TVHTML5" || !manifest.Client.LoginSupported {
		return playerResponseBatch{failures: failures, requestFailures: requestFailures, attempts: attempts}, nil
	}
	bearerProfileID := manifest.ID + "__bearer"
	if excludedClients[credential.ProfileID] || excludedClients[manifest.Client.ClientName] || excludedClients[bearerProfileID] ||
		!credential.IsUsableFor(initialSession.Generation, tvBearerMinimumLifetime, d.now()) || requestBudget.remaining() <= 0 {
		return playerResponseBatch{failures: failures, requestFailures: requestFailures, attempts: attempts}, nil
	}
	bearerSession := initialSession
	bearerSession.VisitorData = credential.VisitorData
	bearerSession.DataSyncID = ""
	bearerSession.AuthUser = "0"
	bearerSession.Cookie = ""
	bearerSession.Sapisid = ""
	bearerSession.UseLoginForBrowse = false

	receipt, err := d.requestPlayer(ctx, manifest.Client, videoID, playerConfig.SignatureTimestamp, "", bearerSession, "", requestBudget, credential.bearerValue())
	var res clientAttemptResult
	if err != nil {
		if isAbortErr(ctx, err) {
			return playerResponseBatch{}, err
		}
		if errors.Is(err, errPlayerRequestBudgetExhausted) {
			res.budgetExhausted = true
		} else {
			res.requestFailure = err
		}
	} else if receipt != nil {
		if isPlayableResponse(receipt.response, manifest.Client, hints.AllowHLS) {
			res.attempt = &clientAttempt{receipt: receipt}
		} else {
			f := toPlayabilityFailure(receipt.response.PlayabilityStatus)
			res.failure = &f
		}
	}
	outcome := "no_playable_response"
	switch {
	case res.attempt != nil:
		outcome = "playable_response"
	case res.budgetExhausted:
		outcome = "request_budget_exhausted"
	case res.requestFailure != nil:
		outcome = fmt.Sprintf("request:%T", res.requestFailure)
	}
	attempts = append(attempts, StreamAttemptDiagnostic{
		ClientName: manifest.Client.ClientName,
		ProfileID:  bearerProfileID,
		UserAgent:  manifest.Client.UserAgent,
		Outcome:    outcome,
	})
	if res.attempt == nil {
		if res.failure != nil {
			failures = append(failures, *res.failure)
		}
		if res.requestFailure != nil {
			requestFailures = append(requestFailures, res.requestFailure)
		}
		return playerResponseBatch{failures: failures, requestFailures: requestFailures, attempts: attempts}, nil
	}
	if wantVideo && !hasUsableVideoTransport(res.attempt.receipt.response, manifest.Client.UseSabr, hints) {
		return playerResponseBatch{failures: failures, requestFailures: requestFailures, attempts: attempts}, nil
	}
	cid, _ := strconv.Atoi(manifest.Client.ClientID)
	return playerResponseBatch{
		playableResponses: []clientResult{{
			clientName:                     manifest.Client.ClientName,
			profileID:                      bearerProfileID,
			userAgent:                      manifest.Client.UserAgent,
			response:                       res.attempt.receipt.response,
			clientID:                       cid,
			clientVersion:                  manifest.Client.ClientVersion,
			bearerAuthenticated:            true,
			visitorData:                    res.attempt.receipt.visitorData,
			responseReceivedAtEpochSeconds: &res.attempt.receipt.receivedAtEpochSeconds,
			clockAheadSeconds:              res.attempt.receipt.clockAheadSeconds,
		}},
		failures:        failures,
		requestFailures: requestFailures,
		attempts:        attempts,
	}, nil
}

func isTokenUsable(tok PoTokenResult, visitorData string, tp tokenPlan) bool {
	if tok.VisitorData != visitorData {
		return false
	}
	playerTok := ""
	if tp.playerBinding != nil {
		playerTok = tok.tokenFor(*tp.playerBinding)
	}
	gvsTok := ""
	if tp.gvsBinding != nil {
		gvsTok = tok.tokenFor(*tp.gvsBinding)
	}
	missingReq := (tp.playerRequired && strings.TrimSpace(playerTok) == "") ||
		(tp.gvsRequired && strings.TrimSpace(gvsTok) == "")
	noUsable := strings.TrimSpace(playerTok) == "" && strings.TrimSpace(gvsTok) == ""
	return !missingReq && !noUsable
}

func (d *playerClientDirector) tryPlayer(
	ctx context.Context,
	selectedClient SelectedClient,
	videoID string,
	playerConfig PlayerConfig,
	hints ContentHints,
	allowUntokenizedWebPoClient bool,
	premiumEntitlement bool,
	forcePoToken bool,
	useCachedPoToken bool,
	preferPoToken bool,
	requestSession innertubex.SessionSnapshot,
	requestBudget *playerRequestBudget,
	prefetchedPoToken *poTokenPrefetch,
) (clientAttemptResult, error) {
	client := selectedClient.Client
	tp := d.tokenPlanFor(selectedClient, premiumEntitlement)
	cookie := ""
	if selectedClient.Manifest == nil || selectedClient.Manifest.Request.Cookies {
		cookie = requestSession.Cookie
	}
	var knownKey *poTokenRequestKey
	if strings.TrimSpace(requestSession.VisitorData) != "" {
		k := poTokenRequestKey{videoID: videoID, visitorData: requestSession.VisitorData, cookie: cookie}
		knownKey = &k
	}
	if tp.tokenRequired() && !allowUntokenizedWebPoClient && knownKey != nil && requestBudget.isTokenUnavailable(*knownKey) {
		return clientAttemptResult{tokenUnavailable: true}, nil
	}
	forceTokenized := useCachedPoToken || (forcePoToken && (tp.playerBinding != nil || knownKey == nil || !tp.gvsRequired))
	var res clientAttemptResult
	var err error
	if (forceTokenized || tp.playerRequired) && tp.canMint() {
		res, err = d.tryTokenizedPlayer(
			ctx, selectedClient, tp, videoID, playerConfig, hints.AllowHLS,
			requestSession, nil, nil, requestBudget, prefetchedPoToken,
		)
	} else {
		var prefetch *poTokenPrefetch = prefetchedPoToken
		if knownKey != nil && tp.canMint() && tp.gvsRequired && !tp.playerRequired && !allowUntokenizedWebPoClient &&
			!requestBudget.isTokenUnavailable(*knownKey) &&
			(prefetchedPoToken == nil || prefetchedPoToken.key != *knownKey) &&
			requestBudget.mintedToken(*knownKey) == nil {
			k := *knownKey
			prefetch = requestBudget.prefetchToken(k, func(mCtx context.Context) (*PoTokenResult, error) {
				return d.tokenProvider.GetPoToken(mCtx, videoID, k.visitorData, k.cookie)
			})
		}
		res, err = d.tryUntokenizedFirst(
			ctx, selectedClient, tp, videoID, playerConfig, hints,
			allowUntokenizedWebPoClient, requestSession, requestBudget, prefetch, preferPoToken,
		)
	}
	if err != nil {
		if isAbortErr(ctx, err) {
			return clientAttemptResult{}, err
		}
		if errors.Is(err, errPlayerRequestBudgetExhausted) {
			return clientAttemptResult{budgetExhausted: true}, nil
		}
		d.logger.Log(innertubex.LogEvent{
			Level:   innertubex.LogLevelWarn,
			Tag:     directorTag,
			Message: fmt.Sprintf("player request failed client=%s errType=%T", client.ClientName, err),
		})
		return clientAttemptResult{requestFailure: err}, nil
	}
	return res, nil
}

func (d *playerClientDirector) tryUntokenizedFirst(
	ctx context.Context,
	selectedClient SelectedClient,
	tp tokenPlan,
	videoID string,
	playerConfig PlayerConfig,
	hints ContentHints,
	allowUntokenizedWebPoClient bool,
	requestSession innertubex.SessionSnapshot,
	requestBudget *playerRequestBudget,
	prefetchedPoToken *poTokenPrefetch,
	preferPoToken bool,
) (clientAttemptResult, error) {
	client := selectedClient.Client
	initialReceipt, err := d.requestPlayer(ctx, client, videoID, playerConfig.SignatureTimestamp, "", requestSession, playerConfig.EncryptedHostFlags, requestBudget, "")
	if err != nil {
		return clientAttemptResult{}, err
	}
	if initialReceipt == nil {
		return clientAttemptResult{}, nil
	}
	initialResp := initialReceipt.response
	initialPlayable := isPlayableResponse(initialResp, client, hints.AllowHLS)
	initialFailure := toPlayabilityFailure(initialResp.PlayabilityStatus)
	if initialPlayable {
		if !tp.tokenRequired() || allowUntokenizedWebPoClient {
			if preferPoToken && tp.canMint() {
				tokRes, tokErr := d.tryTokenizedPlayer(
					ctx, selectedClient, tp, videoID, playerConfig, hints.AllowHLS,
					requestSession, nil, initialReceipt, requestBudget, prefetchedPoToken,
				)
				if tokErr != nil && isAbortErr(ctx, tokErr) {
					return clientAttemptResult{}, tokErr
				}
				if tokErr == nil && tokRes.attempt != nil {
					return tokRes, nil
				}
			}
			return clientAttemptResult{attempt: &clientAttempt{receipt: initialReceipt, usedPoToken: false}}, nil
		}
	}
	if !tp.canMint() {
		var fail *playabilityFailure
		if !initialPlayable {
			fail = &initialFailure
		}
		return clientAttemptResult{
			failure:          fail,
			tokenUnavailable: initialPlayable,
			observedResponse: initialResp,
		}, nil
	}
	tokenCanChangeRequest := tp.playerBinding != nil || strings.TrimSpace(requestSession.VisitorData) == ""
	known := requestBudget.withKnownAge(hints)
	retryRestricted := !initialPlayable && tokenCanChangeRequest &&
		((hints.IsUploaded != nil && *hints.IsUploaded) || (known.IsAgeRestricted != nil && *known.IsAgeRestricted))
	if !initialPlayable && !retryRestricted {
		return clientAttemptResult{failure: &initialFailure, observedResponse: initialResp}, nil
	}
	var fallbackFail *playabilityFailure
	var existingPlayable *playerResponseReceipt
	if initialPlayable {
		existingPlayable = initialReceipt
	} else {
		fallbackFail = &initialFailure
	}
	return d.tryTokenizedPlayer(
		ctx, selectedClient, tp, videoID, playerConfig, hints.AllowHLS,
		requestSession, fallbackFail, existingPlayable, requestBudget, prefetchedPoToken,
	)
}

func (d *playerClientDirector) tryTokenizedPlayer(
	ctx context.Context,
	selectedClient SelectedClient,
	tp tokenPlan,
	videoID string,
	playerConfig PlayerConfig,
	allowHLS bool,
	requestSession innertubex.SessionSnapshot,
	fallbackFailure *playabilityFailure,
	existingPlayable *playerResponseReceipt,
	requestBudget *playerRequestBudget,
	prefetchedPoToken *poTokenPrefetch,
) (clientAttemptResult, error) {
	tokenSession := requestSession
	if strings.TrimSpace(tokenSession.VisitorData) == "" {
		if requestBudget.isVisitorUnavailable() {
			return clientAttemptResult{failure: fallbackFailure, tokenUnavailable: true}, nil
		}
		limit, err := requestBudget.timeLeft(d.visitorDataFetchTimeout)
		if err != nil {
			return clientAttemptResult{}, err
		}
		vCtx, cancel := context.WithTimeout(ctx, limit)
		vd, vErr := d.innerTube.FetchFreshVisitorDataForSession(vCtx, requestSession, false)
		cancel()
		if vErr != nil {
			if isAbortErr(ctx, vErr) {
				return clientAttemptResult{}, vErr
			}
			vd = ""
		}
		if strings.TrimSpace(vd) == "" {
			requestBudget.setVisitorUnavailable()
			return clientAttemptResult{failure: fallbackFailure, tokenUnavailable: true}, nil
		}
		updated, ok := d.innerTube.SessionSnapshotWithVisitorData(requestSession, vd)
		if !ok {
			return clientAttemptResult{failure: fallbackFailure, tokenUnavailable: true}, nil
		}
		tokenSession = updated
	}
	vd := tokenSession.VisitorData
	cookie := ""
	if selectedClient.Manifest == nil || selectedClient.Manifest.Request.Cookies {
		cookie = tokenSession.Cookie
	}
	key := poTokenRequestKey{videoID: videoID, visitorData: vd, cookie: cookie}
	if requestBudget.isTokenUnavailable(key) {
		return clientAttemptResult{failure: fallbackFailure, tokenUnavailable: true}, nil
	}
	tok := requestBudget.mintedToken(key)
	if tok == nil {
		limit, err := requestBudget.timeLeft(poTokenFetchTimeout)
		if err != nil {
			return clientAttemptResult{}, err
		}
		tCtx, cancel := context.WithTimeout(ctx, limit)
		var pf *poTokenPrefetch
		if prefetchedPoToken != nil && prefetchedPoToken.key == key {
			pf = prefetchedPoToken
		} else {
			pf = requestBudget.prefetchToken(key, func(mCtx context.Context) (*PoTokenResult, error) {
				return d.tokenProvider.GetPoToken(mCtx, videoID, vd, cookie)
			})
		}
		awaited, aErr := pf.await(tCtx)
		cancel()
		if aErr != nil && ctx.Err() != nil {
			return clientAttemptResult{}, ctx.Err()
		}
		if awaited != nil {
			requestBudget.rememberToken(key, awaited)
			tok = awaited
		}
	}
	if d.innerTube.SessionSnapshot().Generation != tokenSession.Generation {
		return clientAttemptResult{}, innertubex.ErrSessionChanged
	}
	if tok == nil {
		requestBudget.markTokenUnavailable(key)
		return clientAttemptResult{failure: fallbackFailure, tokenUnavailable: true}, nil
	}
	playerTok := ""
	if tp.playerBinding != nil {
		playerTok = tok.tokenFor(*tp.playerBinding)
	}
	gvsTok := ""
	if tp.gvsBinding != nil {
		gvsTok = tok.tokenFor(*tp.gvsBinding)
	}
	missingReq := (tp.playerRequired && strings.TrimSpace(playerTok) == "") ||
		(tp.gvsRequired && strings.TrimSpace(gvsTok) == "")
	noUsable := strings.TrimSpace(playerTok) == "" && strings.TrimSpace(gvsTok) == ""
	if tok.VisitorData != vd || missingReq || noUsable {
		d.logger.Log(innertubex.LogEvent{
			Level:   innertubex.LogLevelWarn,
			Tag:     directorTag,
			Message: fmt.Sprintf("token binding rejected client=%s", selectedClient.Client.ClientName),
		})
		return clientAttemptResult{failure: fallbackFailure, tokenUnavailable: true}, nil
	}
	if existingPlayable != nil && strings.TrimSpace(playerTok) == "" && existingPlayable.visitorData == tokenSession.VisitorData {
		return clientAttemptResult{
			attempt: &clientAttempt{
				receipt:              existingPlayable,
				usedPoToken:          true,
				streamingDataPoToken: gvsTok,
			},
		}, nil
	}
	tokenizedReceipt, err := d.requestPlayer(ctx, selectedClient.Client, videoID, playerConfig.SignatureTimestamp, playerTok, tokenSession, playerConfig.EncryptedHostFlags, requestBudget, "")
	if err != nil {
		return clientAttemptResult{}, err
	}
	if tokenizedReceipt == nil {
		return clientAttemptResult{failure: fallbackFailure}, nil
	}
	tokResp := tokenizedReceipt.response
	if isPlayableResponse(tokResp, selectedClient.Client, allowHLS) {
		return clientAttemptResult{
			attempt: &clientAttempt{
				receipt:              tokenizedReceipt,
				usedPoToken:          strings.TrimSpace(playerTok) != "" || strings.TrimSpace(gvsTok) != "",
				streamingDataPoToken: gvsTok,
			},
		}, nil
	}
	f := toPlayabilityFailure(tokResp.PlayabilityStatus)
	return clientAttemptResult{failure: &f, observedResponse: tokResp}, nil
}

func (d *playerClientDirector) requestPlayer(
	ctx context.Context,
	client models.YouTubeClient,
	videoID string,
	signatureTimestamp *int,
	poToken string,
	requestSession innertubex.SessionSnapshot,
	encryptedHostFlags string,
	requestBudget *playerRequestBudget,
	bearerToken string,
) (*playerResponseReceipt, error) {
	var key *playerRequestKey
	if bearerToken == "" {
		k := playerRequestKey{
			client:         wireIdentity(client),
			videoID:        videoID,
			poToken:        poToken,
			requestSession: requestSession,
		}
		if client.UseSignatureTimestamp && signatureTimestamp != nil {
			k.hasSTS = true
			k.sts = *signatureTimestamp
		}
		if client.IsEmbedded {
			k.encryptedHostFlags = encryptedHostFlags
		}
		key = &k
		if cached, ok := requestBudget.response(*key); ok {
			return cached, nil
		}
		if prevErr := requestBudget.failedRequest(*key); prevErr != nil {
			return nil, prevErr
		}
	}
	if err := requestBudget.consume(); err != nil {
		return nil, err
	}
	timeout, err := requestBudget.timeLeft(d.playerRequestTimeout)
	if err != nil {
		return nil, err
	}
	rCtx, cancel := context.WithTimeout(ctx, timeout)
	receipt, err := d.requestPlayerWithoutTimeout(rCtx, client, videoID, signatureTimestamp, poToken, requestSession, encryptedHostFlags, bearerToken)
	rCtxErr := rCtx.Err()
	cancel()
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, innertubex.ErrSessionChanged) || errors.Is(err, innertubex.ErrClosed) {
			return nil, err
		}
		if errors.Is(rCtxErr, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			if timeout < d.playerRequestTimeout {
				return nil, errPlayerRequestBudgetExhausted
			}
			tErr := &playerRequestTimeoutError{clientName: client.ClientName, timeout: d.playerRequestTimeout, cause: err}
			if key != nil {
				requestBudget.rememberFailure(*key, tErr)
			}
			return nil, tErr
		}
		if key != nil {
			requestBudget.rememberFailure(*key, err)
		}
		return nil, err
	}
	if receipt != nil && receipt.response != nil {
		ps := receipt.response.PlayabilityStatus
		if isConfirmedAgeGate(ps.Status, ps.DesktopLegacyAgeGateReason) {
			requestBudget.setAgeRestricted()
		}
	}
	if key != nil {
		requestBudget.remember(*key, receipt)
	}
	return receipt, nil
}

func (d *playerClientDirector) requestPlayerWithoutTimeout(
	ctx context.Context,
	client models.YouTubeClient,
	videoID string,
	signatureTimestamp *int,
	poToken string,
	requestSession innertubex.SessionSnapshot,
	encryptedHostFlags string,
	bearerToken string,
) (*playerResponseReceipt, error) {
	startTime := d.now()
	var serverEpoch *int64
	onServerTime := func(sec int64) {
		v := sec
		serverEpoch = &v
	}
	var payload string
	var err error
	if bearerToken != "" {
		var ok bool
		payload, ok, err = d.innerTube.PlayerWithTVBearerSessionBound(ctx, client, videoID, signatureTimestamp, requestSession, bearerToken, onServerTime)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
	} else {
		payload, err = d.innerTube.PlayerTextWithSessionBound(ctx, client, videoID, signatureTimestamp, poToken, requestSession, encryptedHostFlags, maxPlayerResponseBytes, onServerTime)
		if err != nil {
			return nil, err
		}
	}
	receivedAt := d.now().Unix()
	resp := d.parsePlayerResponse(payload, videoID, client, startTime)
	if resp == nil {
		return nil, nil
	}
	ahead := int64(0)
	if serverEpoch != nil {
		ahead = receivedAt - *serverEpoch
	}
	return &playerResponseReceipt{
		response:               resp,
		visitorData:            requestSession.VisitorData,
		receivedAtEpochSeconds: receivedAt,
		clockAheadSeconds:      ahead,
	}, nil
}

func (d *playerClientDirector) parsePlayerResponse(payload, videoID string, client models.YouTubeClient, startTime time.Time) *response.PlayerResponse {
	switch inspectPlayerJSON(payload) {
	case playerJSONUnbounded:
		return nil
	case playerJSONDRMDetected:
		d.logger.Log(innertubex.LogEvent{
			Level:   innertubex.LogLevelWarn,
			Tag:     directorTag,
			Message: fmt.Sprintf("player response rejected client=%s reason=drm", client.ClientName),
		})
		return nil
	}
	var resp response.PlayerResponse
	if err := json.Unmarshal([]byte(payload), &resp); err != nil {
		d.logger.Log(innertubex.LogEvent{
			Level:   innertubex.LogLevelWarn,
			Tag:     directorTag,
			Message: fmt.Sprintf("player response decode failed client=%s elapsedMs=%d", client.ClientName, d.now().Sub(startTime).Milliseconds()),
		})
		return nil
	}
	if resp.PlayabilityStatus.Status == "" {
		d.logger.Log(innertubex.LogEvent{
			Level:   innertubex.LogLevelDebug,
			Tag:     directorTag,
			Message: fmt.Sprintf("player response missing status client=%s httpStatus=200 elapsedMs=%d", client.ClientName, d.now().Sub(startTime).Milliseconds()),
		})
		return nil
	}
	if !matchesRequestedVideo(&resp, videoID) {
		d.logger.Log(innertubex.LogEvent{
			Level:   innertubex.LogLevelWarn,
			Tag:     directorTag,
			Message: fmt.Sprintf("player response rejected client=%s reason=video_identity", client.ClientName),
		})
		return nil
	}
	formatCount := 0
	if resp.StreamingData != nil {
		formatCount = len(resp.StreamingData.Formats) + len(resp.StreamingData.AdaptiveFormats)
	}
	if formatCount > response.MaxPlayerFormats {
		return nil
	}
	return &resp
}

func (d *playerClientDirector) recordFailure(clientID string, kind ClientFailureKind, scope ClientHealthScope, generation int64) {
	if mem, ok := d.clientHealthMonitor.(*InMemoryClientHealthMonitor); ok {
		mem.recordFailureForGen(clientID, kind, &scope, generation)
	} else if d.innerTube.SessionSnapshot().Generation == generation {
		d.clientHealthMonitor.RecordFailure(clientID, kind, &scope)
	}
}

func matchesRequestedVideo(resp *response.PlayerResponse, videoID string) bool {
	if resp.VideoDetails == nil || strings.TrimSpace(resp.VideoDetails.VideoID) == "" {
		return true
	}
	return resp.VideoDetails.VideoID == videoID
}

func isPlayableResponse(resp *response.PlayerResponse, client models.YouTubeClient, allowHLS bool) bool {
	if resp == nil {
		return false
	}
	if resp.PlayabilityStatus.Status != "OK" && !client.SkipPlayerResponseValidation {
		return false
	}
	if client.UseSabr {
		return hasUsableSabrAudio(resp)
	}
	if m := FindManifestByClient(client); m != nil && m.IsProgressiveOnly() {
		return hasPlaybackReadyProgressiveAudio(resp)
	}
	return hasUsableAudioFormat(resp) || (allowHLS && resp.StreamingData != nil && strings.TrimSpace(resp.StreamingData.HLSManifestURL) != "")
}

func hasUsableSabrAudio(resp *response.PlayerResponse) bool {
	return sabr.HasBootstrapPrerequisites(resp)
}

func hasUsableSabrVideo(resp *response.PlayerResponse, allowWebmVideo bool) bool {
	if resp == nil || resp.StreamingData == nil {
		return false
	}
	check := func(list []response.Format) bool {
		for _, f := range list {
			if f.Width == nil || f.Height == nil || *f.Height <= 0 || f.Itag <= 0 {
				continue
			}
			lm, err := strconv.ParseInt(f.LastModified, 10, 64)
			if err != nil || lm <= 0 {
				continue
			}
			if !allowWebmVideo && strings.Contains(strings.ToLower(f.MimeType), "webm") {
				continue
			}
			return true
		}
		return false
	}
	return check(resp.StreamingData.Formats) || check(resp.StreamingData.AdaptiveFormats)
}

func hasUsableAudioFormat(resp *response.PlayerResponse) bool {
	if resp == nil || resp.StreamingData == nil {
		return false
	}
	check := func(list []response.Format) bool {
		for _, f := range list {
			if f.IsAudio() && (strings.TrimSpace(f.URL) != "" || strings.TrimSpace(f.SignatureCipher) != "" || strings.TrimSpace(f.Cipher) != "") {
				return true
			}
		}
		return false
	}
	return check(resp.StreamingData.Formats) || check(resp.StreamingData.AdaptiveFormats)
}

func carriesProgressiveAudio(f response.Format) bool {
	return f.Width != nil && f.AudioSampleRate != nil
}

func hasPlaybackReadyProgressiveAudio(resp *response.PlayerResponse) bool {
	if resp == nil || resp.StreamingData == nil {
		return false
	}
	for _, f := range resp.StreamingData.Formats {
		if carriesProgressiveAudio(f) && f.URL != "" && !nParamRegexDirector.MatchString(f.URL) {
			return true
		}
	}
	return false
}

func hasUsableVideoTransport(resp *response.PlayerResponse, useSabr bool, hints ContentHints) bool {
	if useSabr {
		return hasUsableSabrVideo(resp, hints.AllowWebmVideo)
	}
	if resp == nil || resp.StreamingData == nil {
		return false
	}
	if hints.AllowHLS && strings.TrimSpace(resp.StreamingData.HLSManifestURL) != "" {
		return true
	}
	check := func(list []response.Format) bool {
		for _, f := range list {
			if f.Width == nil || f.Height == nil || *f.Height <= 0 {
				continue
			}
			if !hints.AllowWebmVideo && strings.Contains(strings.ToLower(f.MimeType), "webm") {
				continue
			}
			if strings.TrimSpace(f.URL) != "" || strings.TrimSpace(f.SignatureCipher) != "" || strings.TrimSpace(f.Cipher) != "" {
				return true
			}
		}
		return false
	}
	return check(resp.StreamingData.Formats) || check(resp.StreamingData.AdaptiveFormats)
}

func hasPlaybackReadyDirectAudioURL(resp *response.PlayerResponse) bool {
	if resp == nil || resp.StreamingData == nil {
		return false
	}
	check := func(list []response.Format) bool {
		for _, f := range list {
			if f.IsAudio() && strings.TrimSpace(f.URL) != "" && !nParamRegexDirector.MatchString(f.URL) {
				return true
			}
		}
		return false
	}
	return check(resp.StreamingData.Formats) || check(resp.StreamingData.AdaptiveFormats)
}

func hasPlaybackReadyDirectVideoURL(resp *response.PlayerResponse, allowWebmVideo bool) bool {
	if resp == nil || resp.StreamingData == nil {
		return false
	}
	check := func(list []response.Format) bool {
		for _, f := range list {
			if f.Width == nil || f.Height == nil || *f.Height <= 0 {
				continue
			}
			if !allowWebmVideo && strings.Contains(strings.ToLower(f.MimeType), "webm") {
				continue
			}
			if strings.TrimSpace(f.URL) != "" && !nParamRegexDirector.MatchString(f.URL) {
				return true
			}
		}
		return false
	}
	return check(resp.StreamingData.Formats) || check(resp.StreamingData.AdaptiveFormats)
}

func (d *playerClientDirector) withPlayerConfigVersion(sc SelectedClient, cfg PlayerConfig) SelectedClient {
	if strings.TrimSpace(cfg.ClientVersion) == "" {
		return sc
	}
	if _, ok := dynamicWebVersionClientNames[sc.Client.ClientName]; !ok {
		return sc
	}
	if sc.Client.ClientVersion == cfg.ClientVersion {
		return sc
	}
	sc.Client.ClientVersion = cfg.ClientVersion
	return sc
}

func (d *playerClientDirector) isSelectedExcluded(sc SelectedClient, excluded map[string]bool, prem bool) bool {
	if len(excluded) == 0 {
		return false
	}
	if excluded[sc.Client.ClientName] {
		return true
	}
	noPo := anyInSet(d.profileIDs(sc, false), excluded)
	po := anyInSet(d.profileIDs(sc, true), excluded)
	return (noPo && po) || (!d.canUsePoTokens(sc) && noPo) || (d.tokenPlanFor(sc, prem).tokenRequired() && po)
}

func (d *playerClientDirector) profileIDs(sc SelectedClient, usedPo bool) map[string]struct{} {
	if sc.Manifest != nil {
		return ProfileIDs(*sc.Manifest, usedPo)
	}
	return map[string]struct{}{legacyProfileID(sc.Client, usedPo): {}}
}

func profileIDFor(sc SelectedClient, usedPo bool) string {
	if sc.Manifest != nil {
		if usedPo {
			return sc.Manifest.ID + "__po"
		}
		return sc.Manifest.ID + "__nopo"
	}
	return legacyProfileID(sc.Client, usedPo)
}

func (d *playerClientDirector) canUsePoTokens(sc SelectedClient) bool {
	return d.tokenPlanFor(sc, false).canMint()
}

func (d *playerClientDirector) hasUsablePremium(sc SelectedClient, authenticated, premium bool) bool {
	return premium && authenticated && sc.Client.LoginSupported
}

func (d *playerClientDirector) allowsUntokenizedPlayback(sc SelectedClient, authenticated, prem bool) bool {
	for _, r := range sc.Reasons {
		if r == "manual override" && !d.canUsePoTokens(sc) {
			return true
		}
	}
	if sc.Manifest != nil {
		return isRuleSatisfiedByPremium(sc.Manifest.PoTokens.Player, prem) &&
			isRuleSatisfiedByPremium(sc.Manifest.PoTokens.GVS, prem)
	}
	return !sc.Client.UseWebPoTokens || authenticated
}

func isRuleSatisfiedByPremium(rule PoTokenRule, prem bool) bool {
	return rule.effectiveRequirement() != PoTokenRequired || (prem && rule.PremiumMayBypass)
}

func (d *playerClientDirector) tokenPlanFor(sc SelectedClient, prem bool) tokenPlan {
	if sc.Manifest == nil {
		var pb, gb *models.PoTokenBinding
		if sc.Client.UseWebPoTokens {
			b := sc.Client.PoTokenBinding
			if b == "" {
				b = models.PoTokenBindingVideoID
			}
			pb = &b
			vb := models.PoTokenBindingVideoID
			gb = &vb
		}
		return tokenPlan{
			playerBinding:  pb,
			gvsBinding:     gb,
			playerRequired: sc.Client.RequirePoToken,
			gvsRequired:    sc.Client.UseWebPoTokens,
		}
	}
	avail := d.tokenProvider.Capabilities().Providers
	compat := func(rule PoTokenRule) *models.PoTokenBinding {
		if rule.effectiveRequirement() == PoTokenNone {
			return nil
		}
		for _, p := range rule.Providers {
			if _, ok := avail[p]; ok {
				b := rule.Binding
				if b == "" {
					b = models.PoTokenBindingVideoID
				}
				return &b
			}
		}
		return nil
	}
	return tokenPlan{
		playerBinding:  compat(sc.Manifest.PoTokens.Player),
		gvsBinding:     compat(sc.Manifest.PoTokens.GVS),
		playerRequired: !isRuleSatisfiedByPremium(sc.Manifest.PoTokens.Player, prem),
		gvsRequired:    !isRuleSatisfiedByPremium(sc.Manifest.PoTokens.GVS, prem),
	}
}

func responseTransportOutcome(resp *response.PlayerResponse) string {
	if resp == nil || resp.StreamingData == nil {
		return "response_shape:adaptive_direct=absent,adaptive_cipher=absent,progressive_direct=absent,progressive_cipher=absent,hls=absent,dash=absent,sabr=absent"
	}
	st := resp.StreamingData
	has := func(b bool) string {
		if b {
			return "present"
		}
		return "absent"
	}
	adDirect, adCipher := false, false
	for _, f := range st.AdaptiveFormats {
		if strings.TrimSpace(f.URL) != "" {
			adDirect = true
		}
		if strings.TrimSpace(f.SignatureCipher) != "" || strings.TrimSpace(f.Cipher) != "" {
			adCipher = true
		}
	}
	prDirect, prCipher := false, false
	for _, f := range st.Formats {
		if strings.TrimSpace(f.URL) != "" {
			prDirect = true
		}
		if strings.TrimSpace(f.SignatureCipher) != "" || strings.TrimSpace(f.Cipher) != "" {
			prCipher = true
		}
	}
	return "response_shape:adaptive_direct=" + has(adDirect) +
		",adaptive_cipher=" + has(adCipher) +
		",progressive_direct=" + has(prDirect) +
		",progressive_cipher=" + has(prCipher) +
		",hls=" + has(strings.TrimSpace(st.HLSManifestURL) != "") +
		",dash=" + has(strings.TrimSpace(st.DASHManifestURL) != "") +
		",sabr=" + has(strings.TrimSpace(st.ServerAbrStreamingURL) != "")
}

func anyInSet(ids map[string]struct{}, excluded map[string]bool) bool {
	for id := range ids {
		if excluded[id] {
			return true
		}
	}
	return false
}

func isAbortErr(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	return errors.Is(err, innertubex.ErrSessionChanged) || errors.Is(err, innertubex.ErrClosed)
}
