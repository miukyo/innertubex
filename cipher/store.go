package cipher

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/internal/httpx"
)

const (
	storeTag = "RemotePlayerConfigStore"

	refreshTTLMs                   = int64(6 * 60 * 60 * 1000)
	failureRetryMs                 = int64(60 * 1000)
	failureRefreshCooldownMs       = int64(5 * 60 * 1000)
	configRequestTimeout           = 5 * time.Second
	maxLegacyTimestampCacheEntries = 16
	maxConfigResponseBytes         = 4 * 1024 * 1024
	legacyFaradayConfigURL         = "https://github.com/MetrolistGroup/faraday/releases/download/{playerTag}/{playerHash}.json"
	okhttpUserAgent                = "okhttp/5.4.0"
)

type legacyCacheKey struct {
	url  string
	hash string
}

type cachedLegacyTimestamp struct {
	key         legacyCacheKey
	value       *int
	fetchedAtMs int64
}

type legacyFlight struct {
	done  chan struct{}
	value *int
	err   error
}

type configSnapshot struct {
	config *HardcodedPlayerConfig
	epoch  int64
}

type refreshResult struct {
	changed          bool
	requestAttempted bool
}

// StoreOption configures a RemotePlayerConfigStore.
type StoreOption func(*RemotePlayerConfigStore)

func WithStoreLogger(l innertubex.Logger) StoreOption {
	return func(s *RemotePlayerConfigStore) {
		if l != nil {
			s.logger = l
		}
	}
}

func WithStoreClocks(nowMs, cooldownNowMs func() int64) StoreOption {
	return func(s *RemotePlayerConfigStore) {
		if nowMs != nil {
			s.nowMs = nowMs
		}
		if cooldownNowMs != nil {
			s.cooldownNowMs = cooldownNowMs
		}
	}
}

// RemotePlayerConfigStore manages Faraday player configs with ETag/304 support,
// 6h wall TTL, 60s failure retry, dual 5m monotonic cooldowns, and single-flight
// stale-while-revalidate refresh.
type RemotePlayerConfigStore struct {
	httpClient    *http.Client
	repo          PlayerConfigRepository
	logger        innertubex.Logger
	nowMs         func() int64
	cooldownNowMs func() int64

	bgCtx    context.Context
	bgCancel context.CancelFunc

	mu           sync.Mutex
	refreshMu    sync.Mutex
	bgRefreshing atomic.Bool

	configs         map[string]HardcodedPlayerConfig
	configSourceURL string
	configEpoch     int64

	lastRefreshAttemptSourceURL    string
	lastRefreshAttemptAtMs         int64
	lastUnknownHashRefreshURL      string
	lastUnknownHashRefreshAtMs     int64
	lastStreamRejectionRefreshURL  string
	lastStreamRejectionRefreshAtMs int64

	legacyList    *list.List
	legacyMap     map[legacyCacheKey]*list.Element
	legacyFlights map[legacyCacheKey]*legacyFlight
}

// NewRemotePlayerConfigStore creates a RemotePlayerConfigStore sharing httpClient's Transport.
func NewRemotePlayerConfigStore(httpClient *http.Client, repo PlayerConfigRepository, opts ...StoreOption) *RemotePlayerConfigStore {
	if repo == nil {
		repo = DisabledPlayerConfigRepository()
	}
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	monoOrigin := time.Now()
	bgCtx, bgCancel := context.WithCancel(context.Background())
	s := &RemotePlayerConfigStore{
		httpClient:    httpClient,
		repo:          repo,
		logger:        innertubex.NopLogger,
		nowMs:         func() int64 { return time.Now().UnixMilli() },
		cooldownNowMs: func() int64 { return time.Since(monoOrigin).Milliseconds() },
		bgCtx:         bgCtx,
		bgCancel:      bgCancel,
		configs:       make(map[string]HardcodedPlayerConfig),
		legacyList:    list.New(),
		legacyMap:     make(map[legacyCacheKey]*list.Element),
		legacyFlights: make(map[legacyCacheKey]*legacyFlight),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Close cancels background refresh operations owned by the store.
func (s *RemotePlayerConfigStore) Close() {
	s.bgCancel()
}

func (s *RemotePlayerConfigStore) logD(msg string) {
	if s.logger != nil {
		s.logger.Log(innertubex.LogEvent{Level: innertubex.LogLevelDebug, Tag: storeTag, Message: msg})
	}
}

func (s *RemotePlayerConfigStore) logW(msg string) {
	if s.logger != nil {
		s.logger.Log(innertubex.LogEvent{Level: innertubex.LogLevelWarn, Tag: storeTag, Message: msg})
	}
}

func (s *RemotePlayerConfigStore) refreshIfStale(ctx context.Context) {
	if !s.repo.Enabled() {
		return
	}
	sourceURL := s.configuredURL()
	if sourceURL == "" {
		return
	}
	if s.hasFreshCache(sourceURL, s.nowMs()) {
		return
	}
	if s.hasRecentRefreshAttempt(sourceURL, s.cooldownNowMs()) {
		s.mu.Lock()
		s.ensureLoadedFromCacheLocked(sourceURL)
		s.mu.Unlock()
		return
	}
	s.refresh(ctx, sourceURL, false, false)
}

func (s *RemotePlayerConfigStore) forceRefresh(ctx context.Context, missingHash string) bool {
	if !s.repo.Enabled() {
		return false
	}
	sourceURL := s.configuredURL()
	if sourceURL == "" {
		return false
	}
	if missingHash != "" && s.isKnownHash(missingHash, sourceURL) {
		return false
	}
	res, ok := s.reserveUnknownHashRefresh(sourceURL)
	if !ok {
		return false
	}
	result, err := s.refresh(ctx, sourceURL, true, missingHash != "")
	if err != nil || !result.requestAttempted {
		s.releaseUnknownHashRefresh(sourceURL, res)
		return false
	}
	return result.changed
}

func (s *RemotePlayerConfigStore) refreshAfterStreamRejection(ctx context.Context) bool {
	if !s.repo.Enabled() {
		return false
	}
	sourceURL := s.configuredURL()
	if sourceURL == "" {
		return false
	}
	res, ok := s.reserveStreamRejectionRefresh(sourceURL)
	if !ok {
		return false
	}
	result, err := s.refresh(ctx, sourceURL, true, false)
	if err != nil || !result.requestAttempted {
		s.releaseStreamRejectionRefresh(sourceURL, res)
		return false
	}
	return result.changed
}

func (s *RemotePlayerConfigStore) reserveUnknownHashRefresh(sourceURL string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.cooldownNowMs()
	if withinCooldown(s.lastUnknownHashRefreshURL, s.lastUnknownHashRefreshAtMs, sourceURL, now) {
		return 0, false
	}
	s.lastUnknownHashRefreshURL = sourceURL
	s.lastUnknownHashRefreshAtMs = now
	return now, true
}

func (s *RemotePlayerConfigStore) releaseUnknownHashRefresh(sourceURL string, reservedAt int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastUnknownHashRefreshURL == sourceURL && s.lastUnknownHashRefreshAtMs == reservedAt {
		s.lastUnknownHashRefreshURL = ""
		s.lastUnknownHashRefreshAtMs = 0
	}
}

func (s *RemotePlayerConfigStore) reserveStreamRejectionRefresh(sourceURL string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.cooldownNowMs()
	if withinCooldown(s.lastStreamRejectionRefreshURL, s.lastStreamRejectionRefreshAtMs, sourceURL, now) {
		return 0, false
	}
	s.lastStreamRejectionRefreshURL = sourceURL
	s.lastStreamRejectionRefreshAtMs = now
	return now, true
}

func (s *RemotePlayerConfigStore) releaseStreamRejectionRefresh(sourceURL string, reservedAt int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastStreamRejectionRefreshURL == sourceURL && s.lastStreamRejectionRefreshAtMs == reservedAt {
		s.lastStreamRejectionRefreshURL = ""
		s.lastStreamRejectionRefreshAtMs = 0
	}
}

func (s *RemotePlayerConfigStore) refresh(ctx context.Context, sourceURL string, force, skipRecentAttempt bool) (refreshResult, error) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	if err := ctx.Err(); err != nil {
		return refreshResult{}, err
	}
	if s.configuredURL() != sourceURL {
		return refreshResult{}, nil
	}
	if !force && s.hasFreshCache(sourceURL, s.nowMs()) {
		return refreshResult{}, nil
	}
	if (!force || skipRecentAttempt) && s.hasRecentRefreshAttempt(sourceURL, s.cooldownNowMs()) {
		s.mu.Lock()
		s.ensureLoadedFromCacheLocked(sourceURL)
		s.mu.Unlock()
		return refreshResult{}, nil
	}

	s.mu.Lock()
	s.ensureLoadedFromCacheLocked(sourceURL)
	cachedEtag := ""
	if s.configSourceURL == sourceURL && s.repo.CachedSourceURL() == sourceURL {
		cachedEtag = strings.TrimSpace(s.repo.CachedEtag())
	}
	s.mu.Unlock()

	validated, err := ValidatedSourceURL(sourceURL)
	if err != nil {
		return refreshResult{}, nil
	}

	fetch := func(etag string) (httpx.RestrictedTextResponse, error) {
		rCtx, cancel := context.WithTimeout(ctx, configRequestTimeout)
		defer cancel()
		return httpx.GetTextOnDirectClient(rCtx, s.httpClient, validated, maxConfigResponseBytes, nil, func(req *http.Request) {
			req.Header.Set("User-Agent", okhttpUserAgent)
			req.Header.Set("Accept", "application/json")
			if etag != "" {
				req.Header.Set("If-None-Match", etag)
			}
		})
	}

	var resp *httpx.RestrictedTextResponse
	first, fetchErr := fetch(cachedEtag)
	if fetchErr != nil {
		if ctx.Err() != nil {
			return refreshResult{}, ctx.Err()
		}
		s.logW(fmt.Sprintf("Remote player config refresh failed (%T)", fetchErr))
	} else {
		s.mu.Lock()
		usable := s.configSourceURL == sourceURL
		s.mu.Unlock()
		if first.StatusCode == http.StatusNotModified && !usable {
			second, err2 := fetch("")
			if err2 != nil {
				if ctx.Err() != nil {
					return refreshResult{}, ctx.Err()
				}
				s.logW(fmt.Sprintf("Remote player config refresh failed (%T)", err2))
			} else {
				resp = &second
			}
		} else {
			resp = &first
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastRefreshAttemptSourceURL = sourceURL
	s.lastRefreshAttemptAtMs = s.cooldownNowMs()

	if s.configuredURL() != sourceURL {
		return refreshResult{requestAttempted: true}, nil
	}
	if resp == nil {
		s.ensureLoadedFromCacheLocked(sourceURL)
		return refreshResult{requestAttempted: true}, nil
	}
	status := resp.StatusCode
	responseEtag := ""
	if resp.Headers != nil {
		responseEtag = resp.Headers.Get("ETag")
	}
	if status == http.StatusNotModified {
		if s.configSourceURL != sourceURL {
			return refreshResult{requestAttempted: true}, nil
		}
		s.repo.SetCachedAtMs(s.nowMs())
		if strings.TrimSpace(responseEtag) != "" {
			s.repo.SetCachedEtag(responseEtag)
		}
		s.ensureLoadedFromCacheLocked(sourceURL)
		s.logD("Remote player configs unchanged (304)")
		return refreshResult{requestAttempted: true}, nil
	}
	if status < 200 || status >= 300 {
		s.logW(fmt.Sprintf("Remote player configs HTTP %d", status))
		s.ensureLoadedFromCacheLocked(sourceURL)
		return refreshResult{requestAttempted: true}, nil
	}
	if resp.Body == nil {
		return refreshResult{requestAttempted: true}, nil
	}
	parsed := ParseRemotePlayerConfig(*resp.Body)
	if !parsed.OK() {
		s.logW("Remote player configs rejected: " + parsed.FailureReason)
		s.ensureLoadedFromCacheLocked(sourceURL)
		return refreshResult{requestAttempted: true}, nil
	}
	changed := s.applyConfigsLocked(sourceURL, parsed.Configs)
	s.repo.SetCachedJSON(*resp.Body)
	s.repo.SetCachedAtMs(s.nowMs())
	s.repo.SetCachedSourceURL(sourceURL)
	s.repo.SetCachedEtag(responseEtag)
	s.logD(fmt.Sprintf("Remote player configs applied (%d entries) changed=%t epoch=%d", len(parsed.Configs), changed, s.configEpoch))
	return refreshResult{changed: changed, requestAttempted: true}, nil
}

// GetSignatureTimestamp returns the player's STS from Faraday or legacy release config.
func (s *RemotePlayerConfigStore) GetSignatureTimestamp(ctx context.Context, playerURL string) (int, bool) {
	if cfg, ok := s.getConfig(ctx, playerURL); ok {
		return cfg.SignatureTimestamp, true
	}
	return s.getLegacySignatureTimestamp(ctx, playerURL)
}

func (s *RemotePlayerConfigStore) getCachedSignatureTimestamp(playerURL string) (int, bool) {
	if !s.repo.Enabled() {
		return 0, false
	}
	hash := ExtractPlayerHash(playerURL)
	if hash == "" {
		return 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sourceURL := s.configuredURL(); sourceURL != "" {
		s.ensureLoadedFromCacheLocked(sourceURL)
		if s.configSourceURL == sourceURL {
			if cfg, ok := s.configs[hash]; ok {
				return cfg.SignatureTimestamp, true
			}
		}
	}
	if legacyURL := s.legacyConfigURL(hash); legacyURL != "" {
		key := legacyCacheKey{url: legacyURL, hash: hash}
		if el, ok := s.legacyMap[key]; ok {
			entry := el.Value.(*cachedLegacyTimestamp)
			if hasFreshAge(entry.fetchedAtMs, s.nowMs()) && entry.value != nil {
				return *entry.value, true
			}
		}
	}
	return 0, false
}

func (s *RemotePlayerConfigStore) cachedConfigSnapshot(playerURL string) configSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	sourceURL := ""
	if s.repo.Enabled() {
		sourceURL = s.configuredURL()
	}
	if sourceURL != "" {
		s.ensureLoadedFromCacheLocked(sourceURL)
	}
	hash := ExtractPlayerHash(playerURL)
	var cfg *HardcodedPlayerConfig
	if sourceURL != "" && s.configSourceURL == sourceURL && hash != "" {
		if found, ok := s.configs[hash]; ok {
			cp := found
			cfg = &cp
		}
	}
	return configSnapshot{config: cfg, epoch: s.configEpoch}
}

func (s *RemotePlayerConfigStore) getConfig(ctx context.Context, playerURL string) (HardcodedPlayerConfig, bool) {
	if !s.repo.Enabled() {
		return HardcodedPlayerConfig{}, false
	}
	hash := ExtractPlayerHash(playerURL)
	if hash == "" {
		return HardcodedPlayerConfig{}, false
	}
	sourceURL := s.configuredURL()
	if sourceURL == "" {
		return HardcodedPlayerConfig{}, false
	}
	fresh := s.hasFreshCache(sourceURL, s.nowMs())
	if !fresh {
		s.mu.Lock()
		known, ok := HardcodedPlayerConfig{}, false
		if s.configSourceURL == sourceURL {
			known, ok = s.configs[hash]
		}
		s.mu.Unlock()
		if ok {
			s.refreshInBackground("")
			return known, true
		}
		s.refreshIfStale(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.configSourceURL != sourceURL {
		return HardcodedPlayerConfig{}, false
	}
	cfg, ok := s.configs[hash]
	return cfg, ok
}

func (s *RemotePlayerConfigStore) refreshInBackground(missingHash string) {
	if !s.bgRefreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.bgRefreshing.Store(false)
		s.refreshIfStale(s.bgCtx)
		if missingHash != "" && s.bgCtx.Err() == nil {
			s.forceRefresh(s.bgCtx, missingHash)
		}
	}()
}

func (s *RemotePlayerConfigStore) isKnownHash(hash, sourceURL string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedFromCacheLocked(sourceURL)
	if s.configSourceURL != sourceURL {
		return false
	}
	_, ok := s.configs[hash]
	return ok
}

func configsEqual(a, b map[string]HardcodedPlayerConfig) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func (s *RemotePlayerConfigStore) applyConfigsLocked(sourceURL string, next map[string]HardcodedPlayerConfig) bool {
	changed := s.configSourceURL != sourceURL || !configsEqual(s.configs, next)
	s.configs = next
	s.configSourceURL = sourceURL
	if changed {
		s.configEpoch++
	}
	return changed
}

func (s *RemotePlayerConfigStore) hasFreshCache(sourceURL string, now int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedFromCacheLocked(sourceURL)
	return s.configSourceURL == sourceURL &&
		s.repo.CachedSourceURL() == sourceURL &&
		hasFreshAge(s.repo.CachedAtMs(), now)
}

func hasFreshAge(fetchedAtMs, now int64) bool {
	return now >= fetchedAtMs && now-fetchedAtMs < refreshTTLMs
}

func (s *RemotePlayerConfigStore) hasRecentRefreshAttempt(sourceURL string, now int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastRefreshAttemptSourceURL == sourceURL &&
		now >= s.lastRefreshAttemptAtMs &&
		now-s.lastRefreshAttemptAtMs < failureRetryMs
}

func withinCooldown(prevURL string, prevAt int64, sourceURL string, now int64) bool {
	return prevURL == sourceURL && now >= prevAt && now-prevAt < failureRefreshCooldownMs
}

func (s *RemotePlayerConfigStore) ensureLoadedFromCacheLocked(sourceURL string) {
	if s.configSourceURL == sourceURL || s.repo.CachedSourceURL() != sourceURL {
		return
	}
	cached := s.repo.CachedJSON()
	if strings.TrimSpace(cached) == "" {
		s.repo.SetCachedEtag("")
		s.repo.SetCachedAtMs(0)
		return
	}
	parsed := ParseRemotePlayerConfig(cached)
	if !parsed.OK() {
		s.repo.SetCachedEtag("")
		s.repo.SetCachedAtMs(0)
		s.repo.SetCachedJSON("")
		s.logW("Cached remote player configs rejected: " + parsed.FailureReason)
		return
	}
	s.applyConfigsLocked(sourceURL, parsed.Configs)
}

func (s *RemotePlayerConfigStore) getLegacySignatureTimestamp(ctx context.Context, playerURL string) (int, bool) {
	if !s.repo.Enabled() {
		return 0, false
	}
	playerHash := ExtractPlayerHash(playerURL)
	if playerHash == "" {
		return 0, false
	}
	legacyURL := s.legacyConfigURL(playerHash)
	if legacyURL == "" {
		return 0, false
	}
	key := legacyCacheKey{url: legacyURL, hash: playerHash}
	for {
		s.mu.Lock()
		if el, ok := s.legacyMap[key]; ok {
			entry := el.Value.(*cachedLegacyTimestamp)
			if hasFreshAge(entry.fetchedAtMs, s.nowMs()) {
				s.legacyList.MoveToBack(el)
				val := entry.value
				s.mu.Unlock()
				if val == nil {
					return 0, false
				}
				return *val, true
			}
			s.legacyList.Remove(el)
			delete(s.legacyMap, key)
		}
		flight, exists := s.legacyFlights[key]
		owns := false
		if !exists {
			flight = &legacyFlight{done: make(chan struct{})}
			s.legacyFlights[key] = flight
			owns = true
		}
		s.mu.Unlock()

		if !owns {
			select {
			case <-flight.done:
				if flight.err != nil {
					if ctx.Err() != nil {
						return 0, false
					}
					continue
				}
				if flight.value == nil {
					return 0, false
				}
				return *flight.value, true
			case <-ctx.Done():
				return 0, false
			}
		}

		parsedURL, err := ValidatedSourceURL(legacyURL)
		var val *int
		if err == nil {
			rCtx, cancel := context.WithTimeout(ctx, configRequestTimeout)
			resp, reqErr := httpx.GetTextWithoutRedirects(rCtx, s.httpClient, parsedURL, maxConfigResponseBytes, nil, func(req *http.Request) {
				req.Header.Set("User-Agent", okhttpUserAgent)
				req.Header.Set("Accept", "application/json")
			})
			cancel()
			if reqErr != nil {
				if ctx.Err() != nil {
					flight.err = ctx.Err()
					s.mu.Lock()
					if s.legacyFlights[key] == flight {
						delete(s.legacyFlights, key)
					}
					s.mu.Unlock()
					close(flight.done)
					return 0, false
				}
				s.logD(fmt.Sprintf("Legacy player config timestamp unavailable hash=%s type=%T", playerHash, reqErr))
			} else if resp.Body != nil {
				if sts, ok := ParseLegacySignatureTimestamp(*resp.Body, playerHash); ok {
					v := sts
					val = &v
				}
			}
		}

		s.mu.Lock()
		entry := &cachedLegacyTimestamp{key: key, value: val, fetchedAtMs: s.nowMs()}
		if el, ok := s.legacyMap[key]; ok {
			s.legacyList.Remove(el)
			delete(s.legacyMap, key)
		}
		el := s.legacyList.PushBack(entry)
		s.legacyMap[key] = el
		for s.legacyList.Len() > maxLegacyTimestampCacheEntries {
			front := s.legacyList.Front()
			if front == nil {
				break
			}
			s.legacyList.Remove(front)
			delete(s.legacyMap, front.Value.(*cachedLegacyTimestamp).key)
		}
		if s.legacyFlights[key] == flight {
			delete(s.legacyFlights, key)
		}
		s.mu.Unlock()
		flight.value = val
		close(flight.done)
		if val == nil {
			return 0, false
		}
		return *val, true
	}
}

func (s *RemotePlayerConfigStore) legacyConfigURL(playerHash string) string {
	configured := strings.TrimSpace(s.repo.SourceURL())
	if configured == "" || configured == legacyFaradayConfigURL {
		return ""
	}
	base, _, _ := strings.Cut(configured, "?")
	if strings.HasSuffix(base, "/player_configs.json") {
		return ""
	}
	replaced := strings.ReplaceAll(configured, "{playerHash}", playerHash)
	replaced = strings.ReplaceAll(replaced, "{playerTag}", "player-"+playerHash)
	if _, err := ValidatedSourceURL(replaced); err != nil {
		return ""
	}
	return replaced
}

func (s *RemotePlayerConfigStore) configuredURL() string {
	configured := strings.TrimSpace(s.repo.SourceURL())
	if configured == "" {
		return ""
	}
	var candidate string
	base, _, _ := strings.Cut(configured, "?")
	switch {
	case configured == legacyFaradayConfigURL:
		candidate = s.repo.DefaultSourceURL()
	case strings.HasSuffix(base, "/player_configs.json"):
		candidate = configured
	default:
		return ""
	}
	if _, err := ValidatedSourceURL(candidate); err != nil {
		return ""
	}
	return candidate
}

// ValidatedSourceURL enforces HTTPS:443, no userinfo, no dot-segments, and the
// Faraday host/path allowlist.
func ValidatedSourceURL(value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil {
		return nil, err
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	p := u.EscapedPath()
	for _, rawSeg := range strings.Split(p, "/") {
		seg, err := url.PathUnescape(rawSeg)
		if err != nil || seg == "." || seg == ".." {
			return nil, errors.New("player config source URL is not allowed")
		}
	}
	allowed := false
	switch host {
	case "raw.githubusercontent.com":
		allowed = strings.HasPrefix(p, "/MetrolistGroup/faraday/")
	case "cdn.jsdelivr.net":
		allowed = strings.HasPrefix(p, "/gh/MetrolistGroup/faraday@")
	case "github.com":
		allowed = strings.HasPrefix(p, "/MetrolistGroup/faraday/releases/download/")
	}
	if strings.ToLower(u.Scheme) != "https" || (port != "" && port != "443") || u.User != nil || !allowed {
		return nil, errors.New("player config source URL is not allowed")
	}
	return u, nil
}
