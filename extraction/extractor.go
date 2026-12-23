package extraction

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/models/response"
	"github.com/miukyo/innertubex/sabr"
	"github.com/miukyo/innertubex/utils"
)

const (
	extractorTag                  = "InnerTubeExtractor"
	defaultBoundedRangeChunkBytes = int64(1_048_576)
	playerConfigCacheTTL          = 3 * time.Hour
	prewarmVideoID                = "dQw4w9WgXcQ"
	webEmbeddedPlayerID           = "WEB_EMBEDDED_PLAYER"
	defaultTVBearerTimeout        = 8 * time.Second
	terminalCacheTTL              = 60 * time.Second
	terminalCacheMaxEntries       = 256
)

var (
	nParamRegexExtractor = regexp.MustCompile(`(?i)(?:[?&]|%26)n(?:=|%3[dD])`)
	codecsRegex          = regexp.MustCompile(`codecs="([^"]+)"`)
)

// ExtractorOption configures an InnerTubeExtractor.
type ExtractorOption func(*extractorConfig)

type extractorConfig struct {
	fallbackStrategy ClientFallbackStrategy
	tokenProvider    TokenProvider
	healthMonitor    ClientHealthMonitor
	logger           innertubex.Logger
	now              func() time.Time
	timeBudget       time.Duration
	tvBearerTimeout  time.Duration
}

func WithFallbackStrategy(s ClientFallbackStrategy) ExtractorOption {
	return func(c *extractorConfig) { c.fallbackStrategy = s }
}

func WithTokenProvider(tp TokenProvider) ExtractorOption {
	return func(c *extractorConfig) { c.tokenProvider = tp }
}

func WithClientHealthMonitor(h ClientHealthMonitor) ExtractorOption {
	return func(c *extractorConfig) { c.healthMonitor = h }
}

func WithLogger(l innertubex.Logger) ExtractorOption {
	return func(c *extractorConfig) { c.logger = l }
}

func WithClock(now func() time.Time) ExtractorOption {
	return func(c *extractorConfig) { c.now = now }
}

func WithTimeBudget(d time.Duration) ExtractorOption {
	return func(c *extractorConfig) { c.timeBudget = d }
}

func WithTVBearerProviderTimeout(d time.Duration) ExtractorOption {
	return func(c *extractorConfig) { c.tvBearerTimeout = d }
}

// InnerTubeExtractor resolves playable audio and video streams across InnerTube clients.
type InnerTubeExtractor struct {
	configParser      YtConfigParser
	clientDirector    *playerClientDirector
	cipherService     ExtractionCipherService
	innerTube         *innertubex.InnerTube
	tokenProvider     TokenProvider
	logger            innertubex.Logger
	tvBearerTimeout   time.Duration
	now               func() time.Time
	timeBudget        time.Duration
	maxPlayerRequests int

	cachedCookieFP atomic.Pointer[[2]string]

	configMu                 sync.Mutex
	playerConfigCache        map[bool]*cachedPlayerConfig
	readPlayerBootstrap      func(context.Context) (string, error)
	writePlayerBootstrap     func(context.Context, string) error
	playerBootstrapAttempted bool
	bootstrapStoreGen        int64
	bootstrapWriterRunning   bool
	pendingBootstrapWrite    *bootstrapWriteJob
	writtenBootstrapWrite    *bootstrapWriteJob
	bootstrapRestoreMu       sync.Mutex
	configFetchMu            [2]sync.Mutex

	terminalMu    sync.Mutex
	terminalCache map[terminalCacheKey]*list.Element
	terminalOrder *list.List
}

type bootstrapWriteJob struct {
	write   func(context.Context, string) error
	gen     int64
	payload string
}

type configIdentity struct {
	locale            models.YouTubeLocale
	cookieFingerprint string
}

type cachedPlayerConfig struct {
	config           PlayerConfig
	cachedAtMs       int64
	identity         configIdentity
	usedLoginCookies bool
}

type terminalCacheKey struct {
	videoID      string
	generation   int64
	hintsKey     string
	audioQuality AudioQuality
	excludedKey  string
}

func (k terminalCacheKey) String() string { return "TerminalCacheKey(redacted)" }

type terminalCacheEntry struct {
	key       terminalCacheKey
	reason    ResolveReason
	expiresAt time.Time
}

// NewInnerTubeExtractor constructs a thread-safe InnerTubeExtractor.
func NewInnerTubeExtractor(
	configParser YtConfigParser,
	cipherService ExtractionCipherService,
	it *innertubex.InnerTube,
	opts ...ExtractorOption,
) *InnerTubeExtractor {
	cfg := extractorConfig{
		now:             time.Now,
		timeBudget:      defaultExtractionTimeBudget,
		tvBearerTimeout: defaultTVBearerTimeout,
		logger:          innertubex.NopLogger,
		tokenProvider:   unavailableTokenProvider{},
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.healthMonitor == nil {
		cfg.healthMonitor = NewInMemoryClientHealthMonitor(func() int64 { return it.SessionSnapshot().Generation }, nil)
	}
	if cfg.fallbackStrategy == nil {
		cfg.fallbackStrategy = NewContentAwareFallbackStrategy(cfg.healthMonitor)
	}
	if cfg.tokenProvider == nil {
		cfg.tokenProvider = unavailableTokenProvider{}
	}
	if cfg.logger == nil {
		cfg.logger = innertubex.NopLogger
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.timeBudget <= 0 {
		cfg.timeBudget = defaultExtractionTimeBudget
	}
	if cfg.tvBearerTimeout <= 0 {
		cfg.tvBearerTimeout = defaultTVBearerTimeout
	}
	dir := newPlayerClientDirector(it, cfg.fallbackStrategy, cfg.tokenProvider, cfg.healthMonitor, cfg.logger, cfg.now)
	return &InnerTubeExtractor{
		configParser:      configParser,
		clientDirector:    dir,
		cipherService:     cipherService,
		innerTube:         it,
		tokenProvider:     cfg.tokenProvider,
		logger:            cfg.logger,
		tvBearerTimeout:   cfg.tvBearerTimeout,
		now:               cfg.now,
		timeBudget:        cfg.timeBudget,
		maxPlayerRequests: len(AutomaticManifests())*4 + 2,
		playerConfigCache: make(map[bool]*cachedPlayerConfig),
		terminalCache:     make(map[terminalCacheKey]*list.Element),
		terminalOrder:     list.New(),
	}
}

// SabrTokenSupplier adapts TokenProvider to sabr.TokenSupplier for late streaming PO tokens.
func SabrTokenSupplier(tp TokenProvider, videoID, visitorData, cookie string) sabr.TokenSupplier {
	if tp == nil || strings.TrimSpace(visitorData) == "" {
		return nil
	}
	return func(ctx context.Context) ([]byte, error) {
		res, err := tp.GetPoToken(ctx, videoID, visitorData, cookie)
		if err != nil || res == nil || strings.TrimSpace(res.StreamingDataToken) == "" {
			return nil, err
		}
		return []byte(res.StreamingDataToken), nil
	}
}

func (e *InnerTubeExtractor) cookieFingerprint(cookie string) string {
	if prev := e.cachedCookieFP.Load(); prev != nil && prev[0] == cookie {
		return prev[1]
	}
	sum := sha256.Sum256([]byte(cookie))
	h := hex.EncodeToString(sum[:])
	pair := [2]string{cookie, h}
	e.cachedCookieFP.Store(&pair)
	return h
}

func (e *InnerTubeExtractor) configIdentity(useLoginCookies bool) configIdentity {
	s := e.innerTube.SessionSnapshot()
	fp := ""
	if useLoginCookies && s.Cookie != "" {
		fp = e.cookieFingerprint(s.Cookie)
	}
	return configIdentity{locale: s.Locale, cookieFingerprint: fp}
}

// SetPlayerBootstrapCache installs optional host storage for public signed-out
// watch bootstrap metadata (player URL, STS, client version).
func (e *InnerTubeExtractor) SetPlayerBootstrapCache(
	read func(context.Context) (string, error),
	write func(context.Context, string) error,
) {
	e.configMu.Lock()
	e.readPlayerBootstrap = read
	e.writePlayerBootstrap = write
	e.playerBootstrapAttempted = false
	e.bootstrapStoreGen++
	e.pendingBootstrapWrite = nil
	e.writtenBootstrapWrite = nil
	e.configMu.Unlock()
}

func (e *InnerTubeExtractor) restorePlayerBootstrap(ctx context.Context, nowMs int64) *cachedPlayerConfig {
	e.bootstrapRestoreMu.Lock()
	defer e.bootstrapRestoreMu.Unlock()

	e.configMu.Lock()
	if c := e.getCachedConfigLocked(false, nowMs); c != nil {
		e.configMu.Unlock()
		return c
	}
	if e.playerBootstrapAttempted || e.readPlayerBootstrap == nil || strings.TrimSpace(e.innerTube.SessionSnapshot().VisitorData) == "" {
		e.configMu.Unlock()
		return nil
	}
	e.playerBootstrapAttempted = true
	readFn := e.readPlayerBootstrap
	gen := e.bootstrapStoreGen
	ident := e.configIdentity(false)
	e.configMu.Unlock()

	rCtx, cancel := context.WithTimeout(ctx, time.Second)
	raw, err := readFn(rCtx)
	cancel()
	if err != nil {
		return nil
	}
	snap := decodeBootstrapSnapshot(raw)
	if snap == nil {
		return nil
	}
	cfg := snap.toPlayerConfig(ident.locale, nowMs, playerConfigCacheTTL.Milliseconds())
	if cfg == nil {
		return nil
	}
	e.configMu.Lock()
	defer e.configMu.Unlock()
	if gen != e.bootstrapStoreGen || ident != e.configIdentity(false) {
		return nil
	}
	if existing := e.getCachedConfigLocked(false, nowMs); existing != nil {
		return existing
	}
	cached := &cachedPlayerConfig{
		config:     *cfg,
		cachedAtMs: snap.SavedAtMs,
		identity:   ident,
	}
	e.playerConfigCache[false] = cached
	return cached
}

func (e *InnerTubeExtractor) persistPlayerBootstrapLocked(cfg PlayerConfig, ident configIdentity) {
	if e.writePlayerBootstrap == nil {
		return
	}
	snap := snapshotFromConfig(cfg, ident.locale, e.now().UnixMilli())
	if snap == nil {
		return
	}
	encoded := snap.encode()
	if encoded == "" {
		return
	}
	e.pendingBootstrapWrite = &bootstrapWriteJob{
		write:   e.writePlayerBootstrap,
		gen:     e.bootstrapStoreGen,
		payload: encoded,
	}
	if e.bootstrapWriterRunning {
		return
	}
	e.bootstrapWriterRunning = true
	go func() {
		for {
			e.configMu.Lock()
			job := e.pendingBootstrapWrite
			e.pendingBootstrapWrite = nil
			if job == nil || (e.writtenBootstrapWrite != nil && e.writtenBootstrapWrite.gen == job.gen && e.writtenBootstrapWrite.payload == job.payload) {
				e.bootstrapWriterRunning = false
				e.configMu.Unlock()
				return
			}
			e.configMu.Unlock()

			if err := job.write(context.Background(), job.payload); err == nil {
				e.configMu.Lock()
				e.writtenBootstrapWrite = job
				e.configMu.Unlock()
			}
		}
	}()
}

func (e *InnerTubeExtractor) getCachedConfigLocked(useLoginCookies bool, nowMs int64) *cachedPlayerConfig {
	c, ok := e.playerConfigCache[useLoginCookies]
	if !ok || c == nil {
		return nil
	}
	if c.identity != e.configIdentity(useLoginCookies) || nowMs-c.cachedAtMs > playerConfigCacheTTL.Milliseconds() {
		delete(e.playerConfigCache, useLoginCookies)
		return nil
	}
	return c
}

func (e *InnerTubeExtractor) getCachedConfig(ctx context.Context, useLoginCookies bool, nowMs int64) *cachedPlayerConfig {
	e.configMu.Lock()
	c := e.getCachedConfigLocked(useLoginCookies, nowMs)
	e.configMu.Unlock()
	if c != nil {
		return c
	}
	if !useLoginCookies {
		return e.restorePlayerBootstrap(ctx, nowMs)
	}
	return nil
}

func (e *InnerTubeExtractor) fetchPlayerConfig(
	ctx context.Context,
	videoID string,
	useLoginCookies bool,
	unusable *cachedPlayerConfig,
	reqSession innertubex.SessionSnapshot,
) (*cachedPlayerConfig, error) {
	slot := 0
	if useLoginCookies {
		slot = 1
	}
	e.configFetchMu[slot].Lock()
	defer e.configFetchMu[slot].Unlock()

	if _, err := e.currentExtractionSession(reqSession); err != nil {
		return nil, err
	}
	e.configMu.Lock()
	if unusable != nil && e.playerConfigCache[useLoginCookies] == unusable {
		delete(e.playerConfigCache, useLoginCookies)
	}
	if existing := e.getCachedConfigLocked(useLoginCookies, e.now().UnixMilli()); existing != nil {
		e.configMu.Unlock()
		return existing, nil
	}
	expectedIdent := e.configIdentity(useLoginCookies)
	e.configMu.Unlock()

	cfg, err := e.configParser.FetchConfig(ctx, videoID, useLoginCookies)
	if err != nil {
		return nil, err
	}
	if _, err := e.currentExtractionSession(reqSession); err != nil {
		return nil, err
	}
	e.configMu.Lock()
	defer e.configMu.Unlock()
	if e.configIdentity(useLoginCookies) != expectedIdent {
		return nil, innertubex.ErrSessionChanged
	}
	if !useLoginCookies {
		e.persistPlayerBootstrapLocked(*cfg, expectedIdent)
	}
	cached := &cachedPlayerConfig{
		config:           *cfg,
		cachedAtMs:       e.now().UnixMilli(),
		identity:         expectedIdent,
		usedLoginCookies: useLoginCookies,
	}
	e.playerConfigCache[useLoginCookies] = cached
	return cached, nil
}

func makeTerminalCacheKey(videoID string, gen int64, hints ContentHints, q AudioQuality, excluded map[string]bool) terminalCacheKey {
	var keys []string
	for k, v := range excluded {
		if v {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return terminalCacheKey{
		videoID:      videoID,
		generation:   gen,
		hintsKey:     hints.normalized().String(),
		audioQuality: q,
		excludedKey:  strings.Join(keys, "\x00"),
	}
}

func (e *InnerTubeExtractor) cachedTerminalVerdict(key terminalCacheKey) (ResolveReason, bool) {
	e.terminalMu.Lock()
	defer e.terminalMu.Unlock()
	now := e.now()
	for el := e.terminalOrder.Front(); el != nil; {
		nxt := el.Next()
		ent := el.Value.(*terminalCacheEntry)
		if ent.key.generation != key.generation || !ent.expiresAt.After(now) {
			delete(e.terminalCache, ent.key)
			e.terminalOrder.Remove(el)
		}
		el = nxt
	}
	if el, ok := e.terminalCache[key]; ok {
		e.terminalOrder.MoveToBack(el)
		return el.Value.(*terminalCacheEntry).reason, true
	}
	return "", false
}

func (e *InnerTubeExtractor) cacheTerminalVerdict(key terminalCacheKey, diag *extractionDiagnostics, reason ResolveReason) {
	if e.innerTube.SessionSnapshot().Generation != key.generation || diag.sawPlayableResponse ||
		(reason == ReasonUnavailable && !diag.unavailable) ||
		len(diag.requestFailures) > 0 || diag.configFailure != nil ||
		diag.requestBudget.terminalFailureReason() != reason {
		return
	}
	for _, a := range diag.attempts {
		if !strings.HasPrefix(a.Outcome, "selection:") && !strings.HasPrefix(a.Outcome, "playability:") {
			return
		}
	}
	e.terminalMu.Lock()
	defer e.terminalMu.Unlock()
	if el, ok := e.terminalCache[key]; ok {
		e.terminalOrder.Remove(el)
		delete(e.terminalCache, key)
	}
	ent := &terminalCacheEntry{key: key, reason: reason, expiresAt: e.now().Add(terminalCacheTTL)}
	e.terminalCache[key] = e.terminalOrder.PushBack(ent)
	for e.terminalOrder.Len() > terminalCacheMaxEntries {
		front := e.terminalOrder.Front()
		e.terminalOrder.Remove(front)
		delete(e.terminalCache, front.Value.(*terminalCacheEntry).key)
	}
}

func (e *InnerTubeExtractor) ensureSessionGeneration(gen int64) error {
	if e.innerTube.SessionSnapshot().Generation != gen {
		return innertubex.ErrSessionChanged
	}
	return nil
}

func (e *InnerTubeExtractor) currentExtractionSession(expected innertubex.SessionSnapshot) (innertubex.SessionSnapshot, error) {
	cur := e.innerTube.SessionSnapshot()
	if cur.Generation == expected.Generation {
		return expected, nil
	}
	if strings.TrimSpace(cur.VisitorData) != "" {
		if updated, ok := e.innerTube.SessionSnapshotWithVisitorData(expected, cur.VisitorData); ok {
			return updated, nil
		}
	}
	return innertubex.SessionSnapshot{}, innertubex.ErrSessionChanged
}

type extractionDiagnostics struct {
	extractor                    *InnerTubeExtractor
	requestBudget                *playerRequestBudget
	session                      innertubex.SessionSnapshot
	failures                     []playabilityFailure
	requestFailures              []error
	configFailure                error
	attempts                     []StreamAttemptDiagnostic
	nonGatePasses                int
	unavailable                  bool
	sawPlayableResponse          bool
	usedAuthenticatedWatchPage   bool
	triedPublicConfigBeforeLogin bool
}

func newExtractionDiagnostics(e *InnerTubeExtractor, maxReqs int, budget time.Duration, existing *playerRequestBudget, sess innertubex.SessionSnapshot) *extractionDiagnostics {
	if existing == nil {
		existing = newPlayerRequestBudget(maxReqs, budget)
	}
	return &extractionDiagnostics{
		extractor:     e,
		requestBudget: existing,
		session:       sess,
	}
}

func (d *extractionDiagnostics) ensureSessionCurrent() error {
	updated, err := d.extractor.currentExtractionSession(d.session)
	if err != nil {
		return err
	}
	d.session = updated
	return nil
}

func (d *extractionDiagnostics) recordStageFailure(clientName, stage string, err error, profileID, userAgent string) {
	d.attempts = append(d.attempts, StreamAttemptDiagnostic{
		ClientName: clientName,
		ProfileID:  profileID,
		UserAgent:  userAgent,
		Outcome:    fmt.Sprintf("%s:%T", stage, err),
	})
}

func (d *extractionDiagnostics) snapshot() *StreamDiagnostics {
	attempts := d.attempts
	if len(attempts) > 32 {
		attempts = attempts[len(attempts)-32:]
	}
	cp := make([]StreamAttemptDiagnostic, len(attempts))
	copy(cp, attempts)
	return &StreamDiagnostics{
		Attempts:                   cp,
		UsedAuthenticatedWatchPage: d.usedAuthenticatedWatchPage,
	}
}

// Prewarm primes cipher state, watch configs, player script, visitor data, and PO tokens.
func (e *InnerTubeExtractor) Prewarm(ctx context.Context) error {
	start := e.now()
	session := e.innerTube.SessionSnapshot()
	hasProviders := len(e.tokenProvider.Capabilities().Providers) > 0

	var wg sync.WaitGroup
	var defaultCfgMu, authCfgMu sync.Mutex
	var defaultCfg, authCfg *PlayerConfig
	var cipherInitOK atomic.Bool
	cipherInitDone := make(chan struct{})

	if e.cipherService != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(cipherInitDone)
			if err := e.cipherService.Initialize(); err != nil {
				e.logger.Log(innertubex.LogEvent{
					Level:   innertubex.LogLevelWarn,
					Tag:     extractorTag,
					Message: fmt.Sprintf("cipher initialization failed errType=%T", err),
				})
				_ = e.cipherService.PrewarmEjs()
				return
			}
			cipherInitOK.Store(true)
		}()
	} else {
		close(cipherInitDone)
	}

	warmToken := func(vd string) {
		if strings.TrimSpace(vd) == "" || !hasProviders {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.currentExtractionSession(session); err != nil {
				return
			}
			tCtx, cancel := context.WithTimeout(ctx, poTokenFetchTimeout)
			_, _ = e.tokenProvider.GetPoToken(tCtx, prewarmVideoID, vd, session.Cookie)
			cancel()
		}()
	}

	if strings.TrimSpace(session.VisitorData) != "" {
		warmToken(session.VisitorData)
	}

	defaultDone := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(defaultDone)
		if c := e.getCachedConfig(ctx, false, e.now().UnixMilli()); c != nil {
			cfg := c.config
			defaultCfgMu.Lock()
			defaultCfg = &cfg
			defaultCfgMu.Unlock()
		} else if c, err := e.fetchPlayerConfig(ctx, prewarmVideoID, false, nil, session); err == nil && c != nil {
			cfg := c.config
			defaultCfgMu.Lock()
			defaultCfg = &cfg
			defaultCfgMu.Unlock()
		}
	}()

	authDone := make(chan struct{})
	if strings.TrimSpace(session.Sapisid) != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(authDone)
			if c, err := e.fetchPlayerConfig(ctx, prewarmVideoID, true, nil, session); err == nil && c != nil {
				cfg := c.config
				authCfgMu.Lock()
				authCfg = &cfg
				authCfgMu.Unlock()
			}
		}()
	} else {
		close(authDone)
	}

	preloadFrom := func(done <-chan struct{}, get func() *PlayerConfig) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-done
			<-cipherInitDone
			if !cipherInitOK.Load() || e.cipherService == nil {
				return
			}
			if _, err := e.currentExtractionSession(session); err != nil {
				return
			}
			if cfg := get(); cfg != nil && cfg.PlayerURL != "" {
				_ = e.cipherService.PreloadPlayerCode(ctx, cfg.PlayerURL)
			}
		}()
	}
	preloadFrom(defaultDone, func() *PlayerConfig {
		defaultCfgMu.Lock()
		defer defaultCfgMu.Unlock()
		return defaultCfg
	})
	preloadFrom(authDone, func() *PlayerConfig {
		authCfgMu.Lock()
		defer authCfgMu.Unlock()
		return authCfg
	})

	if strings.TrimSpace(session.VisitorData) == "" && hasProviders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			vd, err := e.innerTube.FetchFreshVisitorDataForSession(ctx, session, false)
			if err == nil && strings.TrimSpace(vd) != "" {
				warmToken(vd)
				return
			}
			<-defaultDone
			<-authDone
			defaultCfgMu.Lock()
			d := defaultCfg
			defaultCfgMu.Unlock()
			if d != nil && strings.TrimSpace(d.VisitorData) != "" {
				warmToken(d.VisitorData)
				return
			}
			authCfgMu.Lock()
			a := authCfg
			authCfgMu.Unlock()
			if a != nil && strings.TrimSpace(a.VisitorData) != "" {
				warmToken(a.VisitorData)
			}
		}()
	}

	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, err := e.currentExtractionSession(session); err != nil {
		return err
	}
	e.logger.Log(innertubex.LogEvent{
		Level:   innertubex.LogLevelDebug,
		Tag:     extractorTag,
		Message: fmt.Sprintf("prewarm completed elapsedMs=%d", e.now().Sub(start).Milliseconds()),
	})
	return nil
}

// Extract resolves a playable stream for videoID.
func (e *InnerTubeExtractor) Extract(
	ctx context.Context,
	videoID string,
	hints ContentHints,
	excludedClients map[string]bool,
	audioQuality AudioQuality,
	clientPlaybackNonce string,
) (*ExtractedStream, error) {
	hints = hints.normalized()
	if clientPlaybackNonce == "" {
		clientPlaybackNonce = GenerateClientPlaybackNonce()
	}
	maxReqs := e.maxPlayerRequests
	budget := e.timeBudget
	if hints.PlaybackClientOverrideID != "" {
		maxReqs = 1
	}
	if hints.PlaybackClientOverrideID == "TVHTML5_SAMSUNG" {
		budget += time.Duration(response.MaxPreRollWaitMs) * time.Millisecond
	}
	diag := newExtractionDiagnostics(e, maxReqs, budget, nil, e.innerTube.SessionSnapshot())
	dCtx, cancel := context.WithDeadline(ctx, diag.requestBudget.deadline)
	defer cancel()

	var stream *ExtractedStream
	err := diag.requestBudget.withTokenScope(dCtx, func(scopedCtx context.Context) error {
		var callErr error
		stream, callErr = e.extractVideo(scopedCtx, videoID, hints, excludedClients, audioQuality, clientPlaybackNonce, diag)
		var resolveErr *StreamResolveError
		if errors.As(callErr, &resolveErr) && resolveErr.Reason == ReasonUnavailable && hints.PlaybackClientOverrideID == "" {
			if sErr := diag.ensureSessionCurrent(); sErr != nil {
				return sErr
			}
			currentID, lookupErr := e.innerTube.CurrentMusicVideoID(scopedCtx, videoID)
			if lookupErr != nil || currentID == "" {
				if isAbortErr(ctx, lookupErr) {
					return lookupErr
				}
				return callErr
			}
			if sErr := diag.ensureSessionCurrent(); sErr != nil {
				return sErr
			}
			e.logger.Log(innertubex.LogEvent{
				Level:   innertubex.LogLevelInfo,
				Tag:     extractorTag,
				Message: "unavailable video replaced by its current YouTube Music ID",
			})
			diag.requestBudget.limitRemainingTo(1)
			diag = newExtractionDiagnostics(e, 1, budget, diag.requestBudget, diag.session)
			stream, callErr = e.extractVideo(scopedCtx, currentID, hints, excludedClients, audioQuality, clientPlaybackNonce, diag)
		}
		if callErr != nil {
			return callErr
		}
		return diag.ensureSessionCurrent()
	})
	if err != nil {
		if errors.Is(err, errPlayerRequestBudgetExhausted) || (ctx.Err() == nil && errors.Is(dCtx.Err(), context.DeadlineExceeded)) {
			return nil, &StreamResolveError{
				Reason:      ReasonNoPlayableStream,
				Message:     "Extraction time budget exhausted.",
				Cause:       err,
				Diagnostics: diag.snapshot(),
			}
		}
		return nil, err
	}
	if stream != nil && e.isExpired(stream.ExpiresAt) {
		return nil, &StreamResolveError{
			Reason:      ReasonNoPlayableStream,
			Message:     "The resolved stream has expired.",
			Diagnostics: diag.snapshot(),
		}
	}
	return stream, nil
}

// ExtractWithAuthenticatedTVDiscovery compares a fresh host-authorized TV bearer
// response against normal playback discovery (experimental, audio-only).
func (e *InnerTubeExtractor) ExtractWithAuthenticatedTVDiscovery(
	ctx context.Context,
	videoID string,
	confirmedPremium bool,
	provider TVBearerCredentialProvider,
	hints ContentHints,
	excludedClients map[string]bool,
	audioQuality AudioQuality,
	clientPlaybackNonce string,
) (*ExtractedStream, error) {
	hints = hints.normalized()
	if clientPlaybackNonce == "" {
		clientPlaybackNonce = GenerateClientPlaybackNonce()
	}
	if !confirmedPremium || provider == nil || audioQuality != AudioQualityHigh ||
		hints.PlaybackClientOverrideID != "" || hints.WantVideo ||
		(hints.IsUploaded != nil && *hints.IsUploaded) || (hints.IsLive != nil && *hints.IsLive) {
		return e.Extract(ctx, videoID, hints, excludedClients, audioQuality, clientPlaybackNonce)
	}
	baselineHints := hints.WithPremium(true)
	baselineSession := e.innerTube.SessionSnapshot()
	baseline, baselineErr := e.Extract(ctx, videoID, baselineHints, excludedClients, audioQuality, clientPlaybackNonce)
	if baselineErr != nil && isAbortErr(ctx, baselineErr) {
		return nil, baselineErr
	}
	curSess, err := e.currentExtractionSession(baselineSession)
	if err != nil {
		return nil, err
	}
	gen := curSess.Generation

	credCtx, cancel := context.WithTimeout(ctx, e.tvBearerTimeout)
	cred, cErr := provider.GetCredential(credCtx, videoID, gen)
	cancel()
	if cErr != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err := e.ensureSessionGeneration(gen); err != nil {
		return nil, err
	}
	if cred == nil || !cred.IsUsableFor(gen, tvBearerMinimumLifetime, e.now()) {
		return e.baselineOrErr(baseline, baselineErr)
	}
	if !e.isCredentialCurrent(ctx, provider, cred) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err := e.ensureSessionGeneration(gen); err != nil {
			return nil, err
		}
		return e.baselineOrErr(baseline, baselineErr)
	}
	if err := e.ensureSessionGeneration(gen); err != nil {
		return nil, err
	}

	candDiag := newExtractionDiagnostics(e, 1, e.timeBudget, nil, e.innerTube.SessionSnapshot())
	dCtx, dCancel := context.WithDeadline(ctx, candDiag.requestBudget.deadline)
	cand, candErr := e.extractWithCachedConfig(dCtx, videoID, baselineHints, excludedClients, clientPlaybackNonce, false, e.now(), audioQuality, candDiag, cred)
	dCancel()
	if candErr != nil {
		if isAbortErr(ctx, candErr) {
			return nil, candErr
		}
		cand = nil
	}
	if err := e.ensureSessionGeneration(gen); err != nil {
		return nil, err
	}
	if cand != nil {
		if !e.isCredentialCurrent(ctx, provider, cred) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err := e.ensureSessionGeneration(gen); err != nil {
				return nil, err
			}
			return e.baselineOrErr(baseline, baselineErr)
		}
		if err := e.ensureSessionGeneration(gen); err != nil {
			return nil, err
		}
		if !cred.IsUsableFor(gen, tvBearerMinimumLifetime, e.now()) {
			return e.baselineOrErr(baseline, baselineErr)
		}
		liveBaseline := baseline
		if liveBaseline != nil && e.isExpired(liveBaseline.ExpiresAt) {
			liveBaseline = nil
		}
		if !e.isExpired(cand.ExpiresAt) && isStrictlyHigherAudioQuality(cand, liveBaseline) {
			return cand, nil
		}
	}
	return e.baselineOrErr(baseline, baselineErr)
}

func (e *InnerTubeExtractor) baselineOrErr(baseline *ExtractedStream, err error) (*ExtractedStream, error) {
	if baseline != nil && !e.isExpired(baseline.ExpiresAt) {
		return baseline, nil
	}
	if err != nil {
		return nil, err
	}
	if baseline != nil {
		return nil, &StreamResolveError{Reason: ReasonNoPlayableStream, Message: "The resolved stream has expired."}
	}
	return nil, nil
}

func (e *InnerTubeExtractor) isCredentialCurrent(ctx context.Context, p TVBearerCredentialProvider, c *TVBearerCredential) bool {
	tCtx, cancel := context.WithTimeout(ctx, e.tvBearerTimeout)
	ok, err := p.IsCredentialCurrent(tCtx, c)
	cancel()
	return err == nil && ok
}

func isStrictlyHigherAudioQuality(cand, baseline *ExtractedStream) bool {
	if baseline == nil {
		return true
	}
	if cand.Bitrate == nil || *cand.Bitrate <= 0 || baseline.Bitrate == nil || *baseline.Bitrate <= 0 {
		return false
	}
	return *cand.Bitrate > *baseline.Bitrate
}

func (e *InnerTubeExtractor) extractVideo(
	ctx context.Context,
	videoID string,
	hints ContentHints,
	excludedClients map[string]bool,
	audioQuality AudioQuality,
	clientPlaybackNonce string,
	diag *extractionDiagnostics,
) (*ExtractedStream, error) {
	var tKey *terminalCacheKey
	if hints.PlaybackClientOverrideID == "" {
		k := makeTerminalCacheKey(videoID, e.innerTube.SessionSnapshot().Generation, hints, audioQuality, excludedClients)
		tKey = &k
		if reason, ok := e.cachedTerminalVerdict(k); ok {
			if err := e.ensureSessionGeneration(k.generation); err != nil {
				return nil, err
			}
			msg := "This track is unavailable."
			if reason == ReasonAgeRestricted {
				msg = "This track is age-restricted."
			}
			return nil, &StreamResolveError{Reason: reason, Message: msg}
		}
	}
	totalStart := e.now()
	stream, err := e.extractWithDiagnostics(ctx, videoID, hints, excludedClients, audioQuality, clientPlaybackNonce, totalStart, diag)
	if err == nil {
		if sErr := diag.ensureSessionCurrent(); sErr != nil {
			return nil, sErr
		}
		return stream, nil
	}
	if isAbortErr(ctx, err) {
		return nil, err
	}
	if errors.Is(err, errPlayerRequestBudgetExhausted) {
		return nil, &StreamResolveError{
			Reason:      ReasonNoPlayableStream,
			Message:     "Extraction time budget exhausted.",
			Cause:       err,
			Diagnostics: diag.snapshot(),
		}
	}
	var resolveErr *StreamResolveError
	if errors.As(err, &resolveErr) {
		if tKey != nil {
			e.cacheTerminalVerdict(*tKey, diag, resolveErr.Reason)
		}
		if resolveErr.Diagnostics != nil {
			return nil, resolveErr
		}
		return nil, &StreamResolveError{
			Reason:      resolveErr.Reason,
			Message:     "Unable to resolve stream data.",
			Cause:       resolveErr,
			Diagnostics: diag.snapshot(),
		}
	}
	return nil, &StreamResolveError{
		Reason:      ReasonNetwork,
		Message:     "Unable to fetch stream data from YouTube.",
		Cause:       err,
		Diagnostics: diag.snapshot(),
	}
}

func (e *InnerTubeExtractor) extractWithDiagnostics(
	ctx context.Context,
	videoID string,
	hints ContentHints,
	excludedClients map[string]bool,
	audioQuality AudioQuality,
	clientPlaybackNonce string,
	totalStart time.Time,
	diag *extractionDiagnostics,
) (*ExtractedStream, error) {
	if hints.PlaybackClientOverrideID != "" {
		if m := FindManifestByID(hints.PlaybackClientOverrideID); m != nil && m.Request.Embedded {
			s, err := e.extractWithEmbeddedConfig(ctx, videoID, hints, excludedClients, clientPlaybackNonce, totalStart, audioQuality, diag)
			if err != nil {
				return nil, err
			}
			if s != nil {
				return s, nil
			}
			return nil, e.extractionFailure(diag)
		}
	}

	authPremiumHQ := hints.Premium && audioQuality == AudioQualityHigh && e.innerTube.HasSapCookieAuth()
	sessVD := e.innerTube.SessionSnapshot().VisitorData
	configFreeEligible := hints.PlaybackClientOverrideID == "" &&
		(!hints.WantVideo || strings.TrimSpace(sessVD) != "") &&
		(hints.IsAgeRestricted == nil || !*hints.IsAgeRestricted) &&
		(hints.IsUploaded == nil || !*hints.IsUploaded) &&
		(hints.IsLive == nil || !*hints.IsLive) &&
		!authPremiumHQ
	deferConfigFree := configFreeEligible && (hints.IsKidsContent == nil || !*hints.IsKidsContent) &&
		!hints.SabrFirst && strings.TrimSpace(sessVD) == "" &&
		e.clientDirector.includesVisitorBackedLegacy(excludedClients)

	runConfigFree := func() (*ExtractedStream, error) {
		return e.extractWithConfig(ctx, videoID, hints, excludedClients, clientPlaybackNonce,
			PlayerConfig{VisitorData: e.innerTube.SessionSnapshot().VisitorData},
			totalStart, false, audioQuality, diag, nil)
	}
	if configFreeEligible && !deferConfigFree {
		s, err := runConfigFree()
		if err != nil {
			return nil, err
		}
		if s != nil {
			return s, nil
		}
	}
	if diag.unavailable {
		return nil, e.extractionFailure(diag)
	}

	runWatch := func(useLogin bool) (*ExtractedStream, error) {
		s, err := e.extractWithCachedConfig(ctx, videoID, hints, excludedClients, clientPlaybackNonce, useLogin, totalStart, audioQuality, diag, nil)
		if err != nil {
			if isAbortErr(ctx, err) || errors.Is(err, errPlayerRequestBudgetExhausted) {
				return nil, err
			}
			diag.configFailure = err
			stage := "WATCH_PAGE"
			if useLogin {
				stage = "WATCH_PAGE_AUTH"
			}
			diag.recordStageFailure(stage, "config", err, "", "")
			return nil, nil
		}
		return s, nil
	}

	cookieFirst := hints.PlaybackClientOverrideID == "" && e.innerTube.HasSapCookieAuth() &&
		(authPremiumHQ || (hints.IsExplicit != nil && *hints.IsExplicit) ||
			(hints.IsAgeRestricted != nil && *hints.IsAgeRestricted) ||
			(hints.IsUploaded != nil && *hints.IsUploaded) || hints.WantVideo)

	s, err := runWatch(cookieFirst)
	if err != nil {
		return nil, err
	}
	if s != nil {
		return s, nil
	}
	if diag.unavailable {
		return nil, e.extractionFailure(diag)
	}
	if deferConfigFree {
		s, err = runConfigFree()
		if err != nil {
			return nil, err
		}
		if s != nil {
			return s, nil
		}
	}
	if diag.unavailable {
		return nil, e.extractionFailure(diag)
	}
	if cookieFirst && !diag.triedPublicConfigBeforeLogin {
		s, err = runWatch(false)
		if err != nil {
			return nil, err
		}
		if s != nil {
			return s, nil
		}
	} else if !cookieFirst && e.innerTube.HasSapCookieAuth() {
		s, err = runWatch(true)
		if err != nil {
			return nil, err
		}
		if s != nil {
			return s, nil
		}
	}
	if diag.unavailable {
		return nil, e.extractionFailure(diag)
	}
	if hints.PlaybackClientOverrideID == "" && (hints.IsUploaded == nil || !*hints.IsUploaded) {
		s, err = e.extractWithEmbeddedConfig(ctx, videoID, hints, excludedClients, clientPlaybackNonce, totalStart, audioQuality, diag)
		if err != nil {
			return nil, err
		}
		if s != nil {
			return s, nil
		}
	}
	if diag.unavailable {
		return nil, e.extractionFailure(diag)
	}
	classified := classifyPlayabilityFailures(diag.failures)
	if shouldTryUnknownKidsFallback(diag.requestBudget.withKnownAge(hints), classified) {
		if cfg := e.getCachedConfig(ctx, false, e.now().UnixMilli()); cfg != nil {
			kids := true
			fbHints := hints
			fbHints.IsKidsContent = &kids
			s, err = e.extractWithConfig(ctx, videoID, fbHints, excludedClients, clientPlaybackNonce, cfg.config, totalStart, true, audioQuality, diag, nil)
			if err != nil {
				return nil, err
			}
			if s != nil {
				return s, nil
			}
		}
	}
	return nil, e.extractionFailure(diag)
}

func shouldTryUnknownKidsFallback(hints ContentHints, classified ResolveReason) bool {
	return hints.PlaybackClientOverrideID == "" && hints.IsKidsContent == nil &&
		(hints.IsExplicit == nil || !*hints.IsExplicit) &&
		(hints.IsAgeRestricted == nil || !*hints.IsAgeRestricted) &&
		(hints.IsLive == nil || !*hints.IsLive) &&
		(hints.IsUploaded == nil || !*hints.IsUploaded) &&
		!hints.WantVideo && classified != ReasonAgeRestricted
}

func (e *InnerTubeExtractor) extractWithEmbeddedConfig(
	ctx context.Context,
	videoID string,
	hints ContentHints,
	excludedClients map[string]bool,
	clientPlaybackNonce string,
	totalStart time.Time,
	audioQuality AudioQuality,
	diag *extractionDiagnostics,
) (*ExtractedStream, error) {
	if err := diag.ensureSessionCurrent(); err != nil {
		return nil, err
	}
	if diag.requestBudget.remaining() <= 0 {
		return nil, nil
	}
	if hints.PlaybackClientOverrideID == "" && ((hints.IsAgeRestricted != nil && *hints.IsAgeRestricted) || diag.requestBudget.isAgeRestricted()) {
		return nil, nil
	}
	cfg, err := e.configParser.FetchEmbeddedConfig(ctx, videoID, false)
	if err != nil {
		if isAbortErr(ctx, err) {
			return nil, err
		}
		diag.configFailure = err
		diag.recordStageFailure("EMBED_PAGE", "config", err, "", "")
		return nil, nil
	}
	if err := diag.ensureSessionCurrent(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.EncryptedHostFlags) == "" || cfg.SignatureTimestamp == nil {
		return nil, nil
	}
	override := webEmbeddedPlayerID
	if hints.PlaybackClientOverrideID != "" {
		if m := FindManifestByID(hints.PlaybackClientOverrideID); m != nil && m.Request.Embedded {
			override = hints.PlaybackClientOverrideID
		}
	}
	fbHints := hints
	fbHints.PlaybackClientOverrideID = override
	return e.extractWithConfig(ctx, videoID, fbHints, excludedClients, clientPlaybackNonce, *cfg, totalStart, true, audioQuality, diag, nil)
}

func (e *InnerTubeExtractor) extractionFailure(diag *extractionDiagnostics) error {
	if _, err := diag.requestBudget.timeLeft(0); err != nil {
		return err
	}
	if !diag.sawPlayableResponse {
		if reason := classifyPlayabilityFailures(diag.failures); reason != "" {
			msg := "This track is unavailable."
			if reason == ReasonAgeRestricted {
				msg = "This track is age-restricted."
			}
			return &StreamResolveError{Reason: reason, Message: msg, Diagnostics: diag.snapshot()}
		}
	}
	var reqFail error
	if len(diag.requestFailures) > 0 {
		reqFail = diag.requestFailures[len(diag.requestFailures)-1]
	} else if !diag.sawPlayableResponse {
		reqFail = diag.configFailure
	}
	if reqFail != nil {
		return &StreamResolveError{
			Reason:      ReasonNetwork,
			Message:     "Unable to fetch stream data from YouTube.",
			Cause:       reqFail,
			Diagnostics: diag.snapshot(),
		}
	}
	return &StreamResolveError{
		Reason:      ReasonNoPlayableStream,
		Message:     "No playable stream found for this track.",
		Diagnostics: diag.snapshot(),
	}
}

func (e *InnerTubeExtractor) extractWithCachedConfig(
	ctx context.Context,
	videoID string,
	hints ContentHints,
	excludedClients map[string]bool,
	clientPlaybackNonce string,
	useLoginCookies bool,
	totalStart time.Time,
	audioQuality AudioQuality,
	diag *extractionDiagnostics,
	tvBearer *TVBearerCredential,
) (*ExtractedStream, error) {
	if err := diag.ensureSessionCurrent(); err != nil {
		return nil, err
	}
	nowMs := e.now().UnixMilli()
	cached := e.getCachedConfig(ctx, useLoginCookies, nowMs)
	if cached == nil && useLoginCookies && strings.TrimSpace(diag.session.VisitorData) != "" {
		if pub := e.getCachedConfig(ctx, false, nowMs); pub != nil {
			cached = pub
			diag.triedPublicConfigBeforeLogin = true
		}
	}
	if cached != nil {
		diag.usedAuthenticatedWatchPage = diag.usedAuthenticatedWatchPage || cached.usedLoginCookies
		nonGateBefore := diag.nonGatePasses
		failuresBefore := len(diag.failures)
		s, err := e.extractWithConfig(ctx, videoID, hints, excludedClients, clientPlaybackNonce, cached.config, totalStart, true, audioQuality, diag, tvBearer)
		if err != nil {
			if isAbortErr(ctx, err) || errors.Is(err, errPlayerRequestBudgetExhausted) || !useLoginCookies || cached.usedLoginCookies {
				return nil, err
			}
			diag.requestFailures = append(diag.requestFailures, err)
		} else if s != nil {
			return s, nil
		}
		if len(diag.failures) > failuresBefore && diag.nonGatePasses == nonGateBefore {
			return nil, nil
		}
	}
	if diag.requestBudget.remaining() <= 0 {
		return nil, nil
	}
	if err := diag.ensureSessionCurrent(); err != nil {
		return nil, err
	}
	fresh, err := e.fetchPlayerConfig(ctx, videoID, useLoginCookies, cached, diag.session)
	if err != nil {
		return nil, err
	}
	if err := diag.ensureSessionCurrent(); err != nil {
		return nil, err
	}
	diag.usedAuthenticatedWatchPage = diag.usedAuthenticatedWatchPage || fresh.usedLoginCookies
	return e.extractWithConfig(ctx, videoID, hints, excludedClients, clientPlaybackNonce, fresh.config, totalStart, true, audioQuality, diag, tvBearer)
}

func (e *InnerTubeExtractor) extractWithConfig(
	ctx context.Context,
	videoID string,
	hints ContentHints,
	excludedClients map[string]bool,
	clientPlaybackNonce string,
	playerConfig PlayerConfig,
	totalStart time.Time,
	allowCipher bool,
	audioQuality AudioQuality,
	diag *extractionDiagnostics,
	tvBearer *TVBearerCredential,
) (*ExtractedStream, error) {
	var prepOnce sync.Once
	prepCtx, prepCancel := context.WithCancel(ctx)
	var prepWG sync.WaitGroup
	defer func() {
		prepCancel()
		prepWG.Wait()
	}()
	prepareCipher := func() {
		if !allowCipher || strings.TrimSpace(playerConfig.PlayerURL) == "" || e.cipherService == nil {
			return
		}
		prepOnce.Do(func() {
			prepWG.Add(1)
			go func() {
				defer prepWG.Done()
				_ = e.cipherService.PreloadPlayerCode(prepCtx, playerConfig.PlayerURL)
			}()
		})
	}
	return e.extractWithPreparedCipher(ctx, videoID, hints, excludedClients, clientPlaybackNonce, playerConfig, totalStart, allowCipher, audioQuality, diag, tvBearer, prepareCipher)
}

func (e *InnerTubeExtractor) extractWithPreparedCipher(
	ctx context.Context,
	videoID string,
	hints ContentHints,
	excludedClients map[string]bool,
	clientPlaybackNonce string,
	playerConfig PlayerConfig,
	totalStart time.Time,
	allowCipher bool,
	audioQuality AudioQuality,
	diag *extractionDiagnostics,
	tvBearer *TVBearerCredential,
	prepareCipher func(),
) (*ExtractedStream, error) {
	if err := diag.ensureSessionCurrent(); err != nil {
		return nil, err
	}
	if diag.requestBudget.remaining() <= 0 {
		return nil, nil
	}
	batch, err := e.clientDirector.fetchPlayerResponses(
		ctx, videoID, playerConfig, hints, excludedClients,
		allowCipher, !allowCipher, hints.WantVideo,
		hints.Premium && audioQuality == AudioQualityHigh,
		diag.requestBudget, nil, tvBearer, prepareCipher,
	)
	if err != nil {
		return nil, err
	}
	if err := diag.ensureSessionCurrent(); err != nil {
		return nil, err
	}
	if !batch.onlyBootstrapIndependentFailures {
		diag.nonGatePasses++
	}
	if batch.onlyUnavailableFailures {
		diag.unavailable = true
	}
	diag.failures = append(diag.failures, batch.failures...)
	diag.requestFailures = append(diag.requestFailures, batch.requestFailures...)
	diag.attempts = append(diag.attempts, batch.attempts...)
	results := batch.playableResponses
	if len(results) > 0 {
		diag.sawPlayableResponse = true
	} else {
		return nil, nil
	}

	pending := make([]clientResult, len(results))
	copy(pending, results)
	preRollWaited := make(map[string]bool)

	for len(pending) > 0 {
		result := pending[0]
		pending = pending[1:]
		resp := result.response
		requireBounded := requiresBoundedMediaRange(result.clientName)
		sd := resp.StreamingData
		if sd == nil {
			continue
		}
		var tracking *PlaybackTrackingData
		if !result.bearerAuthenticated {
			tracking = e.toPlaybackTrackingData(resp.PlaybackTracking, clientPlaybackNonce)
		}
		allFormats := make([]response.Format, 0, len(sd.Formats)+len(sd.AdaptiveFormats))
		allFormats = append(allFormats, sd.Formats...)
		allFormats = append(allFormats, sd.AdaptiveFormats...)
		heightSet := make(map[int]struct{})
		for _, f := range allFormats {
			if (hints.AllowWebmVideo || !isWebmFormat(f)) && f.Width != nil && f.Height != nil && *f.Height > 0 {
				heightSet[*f.Height] = struct{}{}
			}
		}
		var availHeights []int
		for h := range heightSet {
			availHeights = append(availHeights, h)
		}
		sort.Ints(availHeights)
		isLive := resp.VideoDetails != nil && resp.VideoDetails.IsLiveContent != nil && *resp.VideoDetails.IsLiveContent

		if result.useSabr {
			if !hints.AllowSabr {
				continue
			}
			var sabrAudioCands []response.Format
			for _, f := range allFormats {
				if sabr.IsAudioCandidate(resp, f) {
					sabrAudioCands = append(sabrAudioCands, f)
				}
			}
			audioFmt := SelectBestAudioFormat(sabrAudioCands, audioQuality, false)
			if audioFmt == nil {
				continue
			}
			var videoFmt *response.Format
			if hints.WantVideo {
				var vCands []response.Format
				for _, f := range e.preferredVideoFormats(result, hints, false, false) {
					if f.Itag > 0 {
						if lm, pErr := strconv.ParseInt(f.LastModified, 10, 64); pErr == nil && lm > 0 {
							vCands = append(vCands, f)
						}
					}
				}
				videoFmt = SelectBestVideoFormat(vCands, false, maxVideoHeightOf(hints))
				if videoFmt == nil {
					continue
				}
			}
			rawSabrURL := sd.ServerAbrStreamingURL
			untransformed, bErr := sabr.BootstrapFromParams(
				resp, result.clientID, result.clientVersion, *audioFmt,
				result.streamingDataPoToken, result.userAgent, sabr.RequestOrigin(result.clientName),
				"", videoFmt, hints.AllowWebmVideo,
			)
			if bErr != nil {
				continue
			}
			untransformed.TokenVisitorData = result.visitorData
			hasN := hasNParam(rawSabrURL)
			if hasN && !allowCipher {
				continue
			}
			processedSabrURL := rawSabrURL
			if hasN {
				tmp := *audioFmt
				tmp.URL = rawSabrURL
				tmp.SignatureCipher = ""
				tmp.Cipher = ""
				proc, pErr := e.processFormats(ctx, playerConfig.PlayerURL, []response.Format{tmp}, diag, result)
				if pErr != nil {
					return nil, pErr
				}
				if len(proc) == 0 || proc[0].URL == "" {
					continue
				}
				processedSabrURL = proc[0].URL
			}
			trackedURL, uErr := sabr.RequireAllowedURL(AppendClientPlaybackNonce(processedSabrURL, clientPlaybackNonce))
			if uErr != nil {
				continue
			}
			bootstrap := untransformed
			bootstrap.ServerAbrStreamingURL = trackedURL
			expiresAt := e.streamExpiry(result, trackedURL)
			if e.isExpired(expiresAt) {
				continue
			}
			out := &ExtractedStream{
				VideoID:              videoID,
				AudioURL:             "sabr://" + videoID,
				Headers:              map[string]string{},
				LoudnessDB:           loudnessOf(resp, *audioFmt),
				ExpiresAt:            expiresAt,
				ContentLengthBytes:   audioFmt.ContentLength,
				Itag:                 audioFmt.Itag,
				MimeType:             baseMimeType(audioFmt.MimeType),
				Codecs:               extractCodecs(audioFmt.MimeType),
				Bitrate:              intPtr(audioFmt.Bitrate),
				SampleRate:           audioFmt.AudioSampleRate,
				ClientName:           result.clientName,
				ProfileID:            result.profileID,
				RequireBoundedRange:  false,
				RangeChunkSizeBytes:  defaultBoundedRangeChunkBytes,
				PlaybackTracking:     tracking,
				StreamDiagnostics:    diag.snapshot(),
				SabrBootstrap:        &bootstrap,
				AvailableVideoHeights: availHeights,
			}
			if videoFmt != nil {
				vCopy := bootstrap
				out.VideoURL = "sabr-video://" + videoID
				out.VideoWidth = videoFmt.Width
				out.VideoHeight = videoFmt.Height
				out.VideoMimeType = baseMimeType(videoFmt.MimeType)
				out.VideoCodecs = extractCodecs(videoFmt.MimeType)
				out.VideoBitrate = intPtr(videoFmt.Bitrate)
				vi := videoFmt.Itag
				out.VideoItag = &vi
				out.VideoContentLengthBytes = videoFmt.ContentLength
				out.SabrVideoBootstrap = &vCopy
			}
			applyResponseMetadata(out, resp)
			if err := diag.ensureSessionCurrent(); err != nil {
				return nil, err
			}
			return out, nil
		}

		hlsURL := appendHlsClientPlaybackNonce(withPoTokenParam(sd.HLSManifestURL, result.streamingDataPoToken), clientPlaybackNonce)
		hasAnyVideo := false
		for _, f := range allFormats {
			if f.Width != nil {
				hasAnyVideo = true
				break
			}
		}
		needsVideoButNone := hints.WantVideo && !hasAnyVideo
		if hlsURL != "" && hints.AllowHLS && isAllowedHlsURL(hlsURL) && !e.isExpired(e.streamExpiry(result, hlsURL)) &&
			(isLive || len(allFormats) == 0 || needsVideoButNone || result.clientName == "TVHTML5_SIMPLY" || (requireBounded && !hints.AllowBoundedRange)) {
			hdrs, hErr := e.buildHeaders(diag, result.clientName, result.userAgent, hlsURL, hints.IsUploaded != nil && *hints.IsUploaded && !result.bearerAuthenticated)
			if hErr != nil {
				return nil, hErr
			}
			var lDB *float64
			if resp.PlayerConfig != nil && resp.PlayerConfig.AudioConfig != nil {
				lDB = resp.PlayerConfig.AudioConfig.LoudnessDB
			}
			out := &ExtractedStream{
				VideoID:             videoID,
				AudioURL:            hlsURL,
				VideoURL:            hlsURL,
				Headers:             hdrs,
				LoudnessDB:          lDB,
				ExpiresAt:           e.streamExpiry(result, hlsURL),
				Itag:                96,
				MimeType:            "application/x-mpegURL",
				ClientName:          result.clientName,
				ProfileID:           result.profileID,
				RangeChunkSizeBytes: mediaRangeChunkSize(result.clientName),
				PlaybackTracking:    tracking,
				StreamDiagnostics:   diag.snapshot(),
			}
			applyResponseMetadata(out, resp)
			if err := diag.ensureSessionCurrent(); err != nil {
				return nil, err
			}
			return out, nil
		}

		if requireBounded && !hints.AllowBoundedRange {
			continue
		}

		if mid := ManifestIDFromProfileID(result.profileID); mid != "" {
			if m := FindManifestByID(mid); m != nil && m.IsProgressiveOnly() {
				var bestProg *response.Format
				for i := range sd.Formats {
					f := sd.Formats[i]
					if carriesProgressiveAudio(f) && e.hasUsableMediaURL(f, result) && !hasNParam(f.URL) {
						if bestProg == nil || f.Bitrate > bestProg.Bitrate {
							cp := f
							bestProg = &cp
						}
					}
				}
				if !hints.AllowProgressive || hints.WantVideo || bestProg == nil {
					continue
				}
				progURL := AppendClientPlaybackNonce(bestProg.URL, clientPlaybackNonce)
				expiresAt := e.streamExpiry(result, progURL)
				if e.isExpired(expiresAt) {
					continue
				}
				hdrs, hErr := e.buildHeaders(diag, result.clientName, result.userAgent, progURL, hints.IsUploaded != nil && *hints.IsUploaded && !result.bearerAuthenticated)
				if hErr != nil {
					return nil, hErr
				}
				out := &ExtractedStream{
					VideoID:               videoID,
					AudioURL:              progURL,
					Headers:               hdrs,
					LoudnessDB:            loudnessOf(resp, *bestProg),
					ExpiresAt:             expiresAt,
					ContentLengthBytes:    bestProg.ContentLength,
					Itag:                  bestProg.Itag,
					MimeType:              baseMimeType(bestProg.MimeType),
					Codecs:                extractCodecs(bestProg.MimeType),
					Bitrate:               intPtr(bestProg.Bitrate),
					SampleRate:            bestProg.AudioSampleRate,
					ClientName:            result.clientName,
					ProfileID:             result.profileID,
					RangeChunkSizeBytes:   mediaRangeChunkSize(result.clientName),
					PlaybackTracking:      tracking,
					StreamDiagnostics:     diag.snapshot(),
					AvailableVideoHeights: availHeights,
				}
				applyResponseMetadata(out, resp)
				if err := diag.ensureSessionCurrent(); err != nil {
					return nil, err
				}
				return out, nil
			}
		}

		var selectable []response.Format
		directAudioItags := make(map[int]struct{})
		var directAudio []response.Format
		var availAudio []response.Format
		for _, f := range allFormats {
			if strings.TrimSpace(f.URL) != "" && !e.hasUsableMediaURL(f, result) {
				continue
			}
			selectable = append(selectable, f)
			if f.Width == nil && strings.TrimSpace(f.URL) != "" {
				directAudioItags[f.Itag] = struct{}{}
				directAudio = append(directAudio, f)
			}
			if f.IsAudio() && (strings.TrimSpace(f.URL) != "" || strings.TrimSpace(f.SignatureCipher) != "" || strings.TrimSpace(f.Cipher) != "") {
				availAudio = append(availAudio, f)
			}
		}
		directFastCand := SelectBestAudioFormat(directAudio, audioQuality, true)
		bestAvailAudio := SelectBestAudioFormat(availAudio, audioQuality, false)
		directAudioIsBest := sameFormat(directFastCand, bestAvailAudio)
		maxH := maxVideoHeightOf(hints)
		var directVideoFormats []response.Format
		if hints.WantVideo {
			directVideoFormats = e.preferredVideoFormats(result, hints, true, true)
		}
		prefDirectVideo := SelectBestVideoFormat(directVideoFormats, true, maxH)
		var directFastVideo *response.Format
		if prefDirectVideo != nil && hasReadyVideoURL(*prefDirectVideo) {
			directFastVideo = prefDirectVideo
		} else if prefDirectVideo != nil {
			var readySameH []response.Format
			for _, f := range directVideoFormats {
				if f.Height != nil && prefDirectVideo.Height != nil && *f.Height == *prefDirectVideo.Height && hasReadyVideoURL(f) {
					readySameH = append(readySameH, f)
				}
			}
			if r := SelectBestVideoFormat(readySameH, true, maxH); r != nil {
				directFastVideo = r
			} else {
				directFastVideo = prefDirectVideo
			}
		}
		var prefAvailVideo *response.Format
		if hints.WantVideo {
			prefAvailVideo = SelectBestVideoFormat(e.preferredVideoFormats(result, hints, false, true), false, maxH)
		}
		directVideoIsBest := sameOptHeight(directFastVideo, prefAvailVideo)

		if directFastCand != nil && directAudioIsBest && (!hints.WantVideo || (directFastVideo != nil && directVideoIsBest)) {
			directURL := AppendClientPlaybackNonce(withPoTokenParam(directFastCand.URL, result.streamingDataPoToken), clientPlaybackNonce)
			directVideoURL := ""
			if directFastVideo != nil {
				directVideoURL = AppendClientPlaybackNonce(withPoTokenParam(directFastVideo.URL, result.streamingDataPoToken), clientPlaybackNonce)
			}
			if isAllowedMediaURL(directURL) && (!hints.WantVideo || (directVideoURL != "" && isAllowedMediaURL(directVideoURL))) &&
				!hasNParam(directURL) && !hasNParam(directVideoURL) {
				expiresAt := e.streamExpiry(result, directURL, directVideoURL)
				if e.isExpired(expiresAt) {
					continue
				}
				directHeaders, hErr := e.buildHeaders(diag, result.clientName, result.userAgent, directURL, hints.IsUploaded != nil && *hints.IsUploaded && !result.bearerAuthenticated)
				if hErr != nil {
					return nil, hErr
				}
				var vLen *int64
				vURL := ""
				if hints.WantVideo {
					vLen = directFastVideo.ContentLength
					vURL = directVideoURL
				}
				audioLen, videoLen := e.resolveAudioAndVideoContentLengths(ctx, directFastCand.ContentLength, directURL, vLen, vURL, directHeaders, requireBounded, diag.requestBudget)
				if requireBounded && (audioLen == nil || (hints.WantVideo && videoLen == nil)) {
					continue
				}
				if strings.SplitN(result.profileID, "__", 2)[0] == "TVHTML5_SAMSUNG" && !preRollWaited[result.profileID] {
					preRollWaited[result.profileID] = true
					if wErr := waitContext(ctx, time.Duration(resp.PreRollWaitMs())*time.Millisecond); wErr != nil {
						return nil, wErr
					}
				}
				if e.isExpired(expiresAt) {
					pending = append([]clientResult{result}, pending...)
					continue
				}
				out := e.buildDirectOrCipherStream(videoID, directURL, directHeaders, resp, *directFastCand, expiresAt, audioLen, result, requireBounded, tracking, diag, directVideoURL, directFastVideo, videoLen, availHeights)
				applyResponseMetadata(out, resp)
				if err := diag.ensureSessionCurrent(); err != nil {
					return nil, err
				}
				return out, nil
			}
		}

		if !allowCipher {
			continue
		}

		var rawAudio []response.Format
		for _, f := range selectable {
			if f.Width == nil {
				rawAudio = append(rawAudio, f)
			}
		}
		prefRawAudio := SelectBestAudioFormat(rawAudio, audioQuality, false)
		audioForCipher := rawAudio
		if prefRawAudio != nil {
			audioForCipher = []response.Format{*prefRawAudio}
		}
		var rawVideo []response.Format
		if hints.WantVideo {
			rawVideo = e.preferredVideoFormats(result, hints, false, true)
		}
		prefRawVideo := SelectBestVideoFormat(rawVideo, false, maxH)
		var rawVideoFallback *response.Format
		if prefRawVideo != nil && !hasReadyVideoURL(*prefRawVideo) {
			var cands []response.Format
			for _, f := range rawVideo {
				if f.Itag != prefRawVideo.Itag && f.Height != nil && *f.Height <= maxH && hasReadyVideoURL(f) {
					cands = append(cands, f)
				}
			}
			rawVideoFallback = SelectBestVideoFormat(cands, true, maxH)
		}
		var rawVideoCands []response.Format
		if prefRawVideo != nil {
			rawVideoCands = append(rawVideoCands, *prefRawVideo)
		}
		if rawVideoFallback != nil {
			rawVideoCands = append(rawVideoCands, *rawVideoFallback)
		}
		formatsForCipher := make([]response.Format, 0, len(audioForCipher)+len(rawVideoCands))
		formatsForCipher = append(formatsForCipher, audioForCipher...)
		formatsForCipher = append(formatsForCipher, rawVideoCands...)
		processed, pErr := e.processFormats(ctx, playerConfig.PlayerURL, formatsForCipher, diag, result)
		if pErr != nil {
			return nil, pErr
		}
		var procVideo []response.Format
		for _, f := range processed {
			if f.Width != nil {
				procVideo = append(procVideo, f)
			}
		}
		var selectedVideo *response.Format
		for _, cand := range rawVideoCands {
			for i := range procVideo {
				if procVideo[i].Itag == cand.Itag && e.hasUsableMediaURL(procVideo[i], result) {
					cp := procVideo[i]
					selectedVideo = &cp
					break
				}
			}
			if selectedVideo != nil {
				break
			}
		}
		if hints.WantVideo && selectedVideo == nil && len(rawVideoCands) != len(rawVideo) {
			pv, pvErr := e.processFormats(ctx, playerConfig.PlayerURL, rawVideo, diag, result)
			if pvErr != nil {
				return nil, pvErr
			}
			procVideo = nil
			for _, f := range pv {
				if f.Width != nil && e.hasUsableMediaURL(f, result) {
					procVideo = append(procVideo, f)
				}
			}
			selectedVideo = SelectBestVideoFormat(procVideo, true, maxH)
		}
		var procAudio, usableAudio []response.Format
		for _, f := range processed {
			if f.IsAudio() {
				procAudio = append(procAudio, f)
				if e.hasUsableMediaURL(f, result) {
					usableAudio = append(usableAudio, f)
				}
			}
		}
		audioFmt := SelectBestAudioFormat(usableAudio, audioQuality, true)
		if audioFmt == nil && len(audioForCipher) != len(rawAudio) {
			fallbackProc, fbErr := e.processFormats(ctx, playerConfig.PlayerURL, rawAudio, diag, result)
			if fbErr != nil {
				return nil, fbErr
			}
			usableAudio = nil
			for _, f := range fallbackProc {
				if e.hasUsableMediaURL(f, result) {
					usableAudio = append(usableAudio, f)
				}
			}
			audioFmt = SelectBestAudioFormat(usableAudio, audioQuality, true)
		}
		if selectedVideo != nil && !e.hasUsableMediaURL(*selectedVideo, result) {
			var usableV []response.Format
			for _, f := range procVideo {
				if e.hasUsableMediaURL(f, result) {
					usableV = append(usableV, f)
				}
			}
			selectedVideo = SelectBestVideoFormat(usableV, true, maxH)
		}
		if audioFmt == nil {
			continue
		}
		finalURL := AppendClientPlaybackNonce(withPoTokenParam(audioFmt.URL, result.streamingDataPoToken), clientPlaybackNonce)
		if finalURL == "" || !isAllowedMediaURL(finalURL) {
			continue
		}
		finalVideoURL := ""
		if selectedVideo != nil {
			finalVideoURL = AppendClientPlaybackNonce(withPoTokenParam(selectedVideo.URL, result.streamingDataPoToken), clientPlaybackNonce)
		}
		if hints.WantVideo && (finalVideoURL == "" || !isAllowedMediaURL(finalVideoURL)) {
			continue
		}
		expiresAt := e.streamExpiry(result, finalURL, finalVideoURL)
		if e.isExpired(expiresAt) {
			continue
		}
		hdrs, hErr := e.buildHeaders(diag, result.clientName, result.userAgent, finalURL, hints.IsUploaded != nil && *hints.IsUploaded && !result.bearerAuthenticated)
		if hErr != nil {
			return nil, hErr
		}
		var vLen *int64
		vURL := ""
		if hints.WantVideo && selectedVideo != nil {
			vLen = selectedVideo.ContentLength
			vURL = finalVideoURL
		}
		audioLen, videoLen := e.resolveAudioAndVideoContentLengths(ctx, audioFmt.ContentLength, finalURL, vLen, vURL, hdrs, requireBounded, diag.requestBudget)
		if requireBounded && (audioLen == nil || (hints.WantVideo && videoLen == nil)) {
			continue
		}
		if strings.SplitN(result.profileID, "__", 2)[0] == "TVHTML5_SAMSUNG" && !preRollWaited[result.profileID] {
			preRollWaited[result.profileID] = true
			if wErr := waitContext(ctx, time.Duration(resp.PreRollWaitMs())*time.Millisecond); wErr != nil {
				return nil, wErr
			}
		}
		if e.isExpired(expiresAt) {
			pending = append([]clientResult{result}, pending...)
			continue
		}
		_ = directAudioItags
		_ = totalStart
		_ = procAudio
		out := e.buildDirectOrCipherStream(videoID, finalURL, hdrs, resp, *audioFmt, expiresAt, audioLen, result, requireBounded, tracking, diag, finalVideoURL, selectedVideo, videoLen, availHeights)
		applyResponseMetadata(out, resp)
		if err := diag.ensureSessionCurrent(); err != nil {
			return nil, err
		}
		return out, nil
	}

	if hints.AllowHLS {
		for _, fb := range results {
			if fb.response.StreamingData == nil || fb.response.StreamingData.HLSManifestURL == "" {
				continue
			}
			hlsURL := appendHlsClientPlaybackNonce(withPoTokenParam(fb.response.StreamingData.HLSManifestURL, fb.streamingDataPoToken), clientPlaybackNonce)
			if hlsURL != "" && isAllowedHlsURL(hlsURL) {
				expiresAt := e.streamExpiry(fb, hlsURL)
				if e.isExpired(expiresAt) {
					continue
				}
				hdrs, hErr := e.buildHeaders(diag, fb.clientName, fb.userAgent, "", false)
				if hErr != nil {
					return nil, hErr
				}
				var tracking *PlaybackTrackingData
				if !fb.bearerAuthenticated {
					tracking = e.toPlaybackTrackingData(fb.response.PlaybackTracking, clientPlaybackNonce)
				}
				out := &ExtractedStream{
					VideoID:             videoID,
					AudioURL:            hlsURL,
					VideoURL:            hlsURL,
					Headers:             hdrs,
					ExpiresAt:           expiresAt,
					Itag:                96,
					MimeType:            "application/x-mpegURL",
					ClientName:          fb.clientName,
					ProfileID:           fb.profileID,
					RangeChunkSizeBytes: mediaRangeChunkSize(fb.clientName),
					PlaybackTracking:    tracking,
					StreamDiagnostics:   diag.snapshot(),
				}
				applyResponseMetadata(out, fb.response)
				if err := diag.ensureSessionCurrent(); err != nil {
					return nil, err
				}
				return out, nil
			}
		}
	}

	nextExcluded := make(map[string]bool, len(excludedClients)+len(results))
	for k, v := range excludedClients {
		nextExcluded[k] = v
	}
	for _, r := range results {
		if r.profileID != "" {
			nextExcluded[r.profileID] = true
		}
	}
	if len(nextExcluded) == len(excludedClients) {
		return nil, nil
	}
	return e.extractWithConfig(ctx, videoID, hints, nextExcluded, clientPlaybackNonce, playerConfig, totalStart, allowCipher, audioQuality, diag, tvBearer)
}

func (e *InnerTubeExtractor) buildDirectOrCipherStream(
	videoID, audioURL string,
	headers map[string]string,
	resp *response.PlayerResponse,
	audioFmt response.Format,
	expiresAt *time.Time,
	contentLen *int64,
	result clientResult,
	requireBounded bool,
	tracking *PlaybackTrackingData,
	diag *extractionDiagnostics,
	videoURL string,
	videoFmt *response.Format,
	videoLen *int64,
	availHeights []int,
) *ExtractedStream {
	out := &ExtractedStream{
		VideoID:               videoID,
		AudioURL:              audioURL,
		Headers:               headers,
		LoudnessDB:            loudnessOf(resp, audioFmt),
		ExpiresAt:             expiresAt,
		ContentLengthBytes:    contentLen,
		Itag:                  audioFmt.Itag,
		MimeType:              baseMimeType(audioFmt.MimeType),
		Codecs:                extractCodecs(audioFmt.MimeType),
		Bitrate:               intPtr(audioFmt.Bitrate),
		SampleRate:            audioFmt.AudioSampleRate,
		ClientName:            result.clientName,
		ProfileID:             result.profileID,
		RequireBoundedRange:   requireBounded,
		UseRangeChunks:        usesChunkedMediaRanges(result.clientName),
		RangeChunkSizeBytes:   mediaRangeChunkSize(result.clientName),
		PlaybackTracking:      tracking,
		StreamDiagnostics:     diag.snapshot(),
		VideoURL:              videoURL,
		VideoContentLengthBytes: videoLen,
		AvailableVideoHeights: availHeights,
	}
	if videoFmt != nil {
		out.VideoWidth = videoFmt.Width
		out.VideoHeight = videoFmt.Height
		out.VideoMimeType = baseMimeType(videoFmt.MimeType)
		out.VideoCodecs = extractCodecs(videoFmt.MimeType)
		out.VideoBitrate = intPtr(videoFmt.Bitrate)
		vi := videoFmt.Itag
		out.VideoItag = &vi
	}
	return out
}

func (e *InnerTubeExtractor) processFormats(
	ctx context.Context,
	playerURL string,
	formats []response.Format,
	diag *extractionDiagnostics,
	result clientResult,
) ([]response.Format, error) {
	if e.cipherService == nil {
		var clean []response.Format
		for _, f := range formats {
			if f.URL != "" && isAllowedMediaURL(f.URL) && !hasNParam(f.URL) {
				clean = append(clean, f)
			}
		}
		return clean, nil
	}
	proc, err := e.cipherService.ProcessFormats(ctx, playerURL, formats)
	if err != nil {
		if isAbortErr(ctx, err) {
			return nil, err
		}
		diag.requestFailures = append(diag.requestFailures, err)
		diag.recordStageFailure(result.clientName, "cipher", err, result.profileID, result.userAgent)
		var clean []response.Format
		for _, f := range formats {
			if f.URL != "" && isAllowedMediaURL(f.URL) && !hasNParam(f.URL) {
				clean = append(clean, f)
			}
		}
		proc = clean
	}
	if sErr := diag.ensureSessionCurrent(); sErr != nil {
		return nil, sErr
	}
	return proc, nil
}

func (e *InnerTubeExtractor) streamExpiry(result clientResult, urls ...string) *time.Time {
	var earliest *time.Time
	consider := func(t time.Time) {
		if earliest == nil || t.Before(*earliest) {
			cp := t
			earliest = &cp
		}
	}
	for _, raw := range urls {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		for _, v := range u.Query()["expire"] {
			if sec, pErr := strconv.ParseInt(v, 10, 64); pErr == nil && sec > 0 {
				consider(time.Unix(sec+result.clockAheadSeconds, 0).UTC())
			}
		}
		segs := strings.Split(u.EscapedPath(), "/")
		for i := 0; i+1 < len(segs); i++ {
			if segs[i] == "expire" {
				if sec, pErr := strconv.ParseInt(segs[i+1], 10, 64); pErr == nil && sec > 0 {
					consider(time.Unix(sec+result.clockAheadSeconds, 0).UTC())
				}
			}
		}
	}
	if result.response != nil && result.response.StreamingData != nil && result.response.StreamingData.ExpiresInSeconds != nil && *result.response.StreamingData.ExpiresInSeconds > 0 {
		base := e.now()
		if result.responseReceivedAtEpochSeconds != nil {
			base = time.Unix(*result.responseReceivedAtEpochSeconds, 0).UTC()
		}
		consider(base.Add(time.Duration(*result.response.StreamingData.ExpiresInSeconds) * time.Second))
	}
	return earliest
}

func (e *InnerTubeExtractor) isExpired(expiresAt *time.Time) bool {
	return expiresAt != nil && !expiresAt.After(e.now())
}

func (e *InnerTubeExtractor) hasUsableMediaURL(f response.Format, result clientResult) bool {
	return f.URL != "" && isAllowedMediaURL(f.URL) && !e.isExpired(e.streamExpiry(result, f.URL))
}

func (e *InnerTubeExtractor) resolveAudioAndVideoContentLengths(
	ctx context.Context,
	audioContentLength *int64,
	audioURL string,
	videoContentLength *int64,
	videoURL string,
	headers map[string]string,
	requireBounded bool,
	budget *playerRequestBudget,
) (*int64, *int64) {
	var knownAudio, knownVideo *int64
	if audioContentLength != nil && *audioContentLength > 0 {
		knownAudio = audioContentLength
	}
	if videoContentLength != nil && *videoContentLength > 0 {
		knownVideo = videoContentLength
	}
	if !requireBounded {
		return knownAudio, knownVideo
	}
	needAudio := knownAudio == nil
	needVideo := videoURL != "" && knownVideo == nil
	if needAudio && needVideo {
		pCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		audioCh := make(chan *int64, 1)
		videoCh := make(chan *int64, 1)
		go func() { audioCh <- e.probeContentLength(pCtx, audioURL, headers, budget) }()
		go func() { videoCh <- e.probeContentLength(pCtx, videoURL, headers, budget) }()
		select {
		case a := <-audioCh:
			if a == nil {
				cancel()
				return nil, nil
			}
			v := <-videoCh
			return a, v
		case v := <-videoCh:
			if v == nil {
				cancel()
				return nil, nil
			}
			a := <-audioCh
			return a, v
		}
	}
	a := knownAudio
	if needAudio {
		a = e.probeContentLength(ctx, audioURL, headers, budget)
	}
	if a == nil {
		return nil, knownVideo
	}
	v := knownVideo
	if needVideo {
		v = e.probeContentLength(ctx, videoURL, headers, budget)
	}
	return a, v
}

func (e *InnerTubeExtractor) probeContentLength(ctx context.Context, rawURL string, headers map[string]string, budget *playerRequestBudget) *int64 {
	timeout, ok := budget.timeLeftOrNull(8 * time.Second)
	if !ok {
		return nil
	}
	pCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	n, err := e.innerTube.MediaContentLength(pCtx, rawURL, headers)
	if err != nil {
		return nil
	}
	return n
}

func (e *InnerTubeExtractor) buildHeaders(
	diag *extractionDiagnostics,
	clientName, userAgent, mediaURL string,
	includeLoginCookies bool,
) (map[string]string, error) {
	if err := diag.ensureSessionCurrent(); err != nil {
		return nil, err
	}
	sess := diag.session
	headers := make(map[string]string)
	if clientName != "ANDROID_VR" && clientName != "VISIONOS" && clientName != "TVHTML5_SIMPLY" {
		headers["User-Agent"] = userAgent
		headers["Accept"] = "*/*"
		headers["Accept-Language"] = sess.Locale.AcceptLanguageHeader()
		switch clientName {
		case "WEB_REMIX":
			headers["Referer"] = "https://music.youtube.com/"
			headers["Origin"] = "https://music.youtube.com"
		case "MWEB":
			headers["Referer"] = "https://m.youtube.com/"
			headers["Origin"] = "https://m.youtube.com"
		case "WEB_CREATOR":
			headers["Referer"] = "https://studio.youtube.com/"
			headers["Origin"] = "https://studio.youtube.com"
		case "WEB", "WEB_EMBEDDED_PLAYER":
			headers["Referer"] = "https://www.youtube.com/"
			headers["Origin"] = "https://www.youtube.com"
		}
	}
	if includeLoginCookies && mediaURL != "" && isAllowedMediaURL(mediaURL) && strings.TrimSpace(sess.Cookie) != "" {
		headers["Cookie"] = sess.Cookie
	}
	return headers, nil
}

func (e *InnerTubeExtractor) toPlaybackTrackingData(pt *response.PlaybackTracking, cpn string) *PlaybackTrackingData {
	out := &PlaybackTrackingData{
		ClientPlaybackNonce: cpn,
		ResolvedAtEpochMs:   e.now().UnixMilli(),
	}
	if pt != nil {
		if pt.VideostatsPlaybackURL != nil {
			out.PlaybackURL = pt.VideostatsPlaybackURL.BaseURL
		}
		if pt.VideostatsWatchtimeURL != nil {
			out.WatchtimeURL = pt.VideostatsWatchtimeURL.BaseURL
		}
		out.ScheduledFlushWalltimeSeconds = pt.VideostatsScheduledFlushWalltimeSecs
		out.DefaultFlushIntervalSeconds = pt.VideostatsDefaultFlushIntervalSeconds
	}
	return out
}

func (e *InnerTubeExtractor) preferredVideoFormats(result clientResult, hints ContentHints, requireURL, validateURLs bool) []response.Format {
	if result.response == nil || result.response.StreamingData == nil {
		return nil
	}
	sd := result.response.StreamingData
	isCand := func(f response.Format) bool {
		if f.Width == nil {
			return false
		}
		if !hints.AllowWebmVideo && isWebmFormat(f) {
			return false
		}
		if validateURLs && strings.TrimSpace(f.URL) != "" && !e.hasUsableMediaURL(f, result) {
			return false
		}
		if requireURL && strings.TrimSpace(f.URL) == "" {
			return false
		}
		return true
	}
	var adaptive []response.Format
	adaptiveHeights := make(map[int]struct{})
	for _, f := range sd.AdaptiveFormats {
		if !isCand(f) {
			continue
		}
		adaptive = append(adaptive, f)
		if hasReadyVideoURL(f) && f.Height != nil {
			adaptiveHeights[*f.Height] = struct{}{}
		}
	}
	out := make([]response.Format, len(adaptive))
	copy(out, adaptive)
	for _, f := range sd.Formats {
		if !isCand(f) {
			continue
		}
		if f.Height != nil {
			if _, ok := adaptiveHeights[*f.Height]; ok {
				continue
			}
		}
		out = append(out, f)
	}
	return out
}

func withPoTokenParam(rawURL, poToken string) string {
	if rawURL == "" || strings.TrimSpace(poToken) == "" {
		return rawURL
	}
	before, _, _ := strings.Cut(rawURL, "#")
	if _, q, ok := strings.Cut(before, "?"); ok {
		for _, part := range strings.Split(q, "&") {
			k, _, _ := strings.Cut(part, "=")
			if k == "pot" {
				return rawURL
			}
		}
	}
	return addQueryBeforeFragment(rawURL, "pot="+utils.EncodeQueryComponent(poToken))
}

func applyResponseMetadata(out *ExtractedStream, resp *response.PlayerResponse) {
	if resp == nil {
		return
	}
	if resp.PlayerConfig != nil && resp.PlayerConfig.AudioConfig != nil {
		out.PerceptualLoudnessDB = resp.PlayerConfig.AudioConfig.PerceptualLoudnessDB
	}
	if resp.VideoDetails != nil {
		d := resp.VideoDetails
		var dur *int64
		if sec, err := strconv.ParseInt(d.LengthSeconds, 10, 64); err == nil {
			dur = &sec
		}
		var thumbs []models.Thumbnail
		if d.Thumbnail != nil {
			thumbs = d.Thumbnail.Thumbnails
		}
		out.MediaMetadata = &ExtractedMediaMetadata{
			Title:           d.Title,
			Author:          d.Author,
			ChannelID:       d.ChannelID,
			DurationSeconds: dur,
			MusicVideoType:  d.MusicVideoType,
			ViewCount:       d.ViewCount,
			Thumbnails:      thumbs,
			IsLive:          d.IsLiveContent != nil && *d.IsLiveContent,
		}
	}
}

func loudnessOf(resp *response.PlayerResponse, f response.Format) *float64 {
	if resp != nil && resp.PlayerConfig != nil && resp.PlayerConfig.AudioConfig != nil && resp.PlayerConfig.AudioConfig.LoudnessDB != nil {
		return resp.PlayerConfig.AudioConfig.LoudnessDB
	}
	return f.LoudnessDB
}

func baseMimeType(mime string) string {
	base, _, _ := strings.Cut(mime, ";")
	return strings.TrimSpace(base)
}

func extractCodecs(mime string) string {
	m := codecsRegex.FindStringSubmatch(mime)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

func isWebmFormat(f response.Format) bool {
	return strings.Contains(strings.ToLower(f.MimeType), "webm")
}

func hasNParam(raw string) bool {
	return nParamRegexExtractor.MatchString(raw)
}

func hasReadyVideoURL(f response.Format) bool {
	return f.URL != "" && !hasNParam(f.URL) && isAllowedMediaURL(f.URL)
}

func isAllowedMediaURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	isHost := host == "googlevideo.com" || strings.HasSuffix(host, ".googlevideo.com") ||
		host == "youtube.com" || strings.HasSuffix(host, ".youtube.com")
	return strings.ToLower(u.Scheme) == "https" && (port == "" || port == "443") &&
		isHost && u.EscapedPath() == "/videoplayback" && u.User == nil && hasNoDotSegments(u.EscapedPath())
}

func maxVideoHeightOf(h ContentHints) int {
	if h.MaxVideoHeight != nil {
		return *h.MaxVideoHeight
	}
	return 2160
}

func intPtr(v int) *int { return &v }

func sameFormat(a, b *response.Format) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Itag == b.Itag && a.URL == b.URL && a.MimeType == b.MimeType && a.Bitrate == b.Bitrate
}

func sameOptHeight(a, b *response.Format) bool {
	var ha, hb int
	var oka, okb bool
	if a != nil && a.Height != nil {
		ha, oka = *a.Height, true
	}
	if b != nil && b.Height != nil {
		hb, okb = *b.Height, true
	}
	return oka == okb && ha == hb
}

func waitContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func requiresBoundedMediaRange(clientName string) bool {
	return clientName == "ANDROID_VR" || clientName == "IOS" || clientName == "TVHTML5_SIMPLY"
}

func usesChunkedMediaRanges(clientName string) bool {
	return clientName == "ANDROID_VR" || clientName == "TVHTML5_SIMPLY"
}

func mediaRangeChunkSize(clientName string) int64 {
	if usesChunkedMediaRanges(clientName) {
		return 512 * 1024
	}
	return 1024 * 1024
}
