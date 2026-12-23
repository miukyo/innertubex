package cipher

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/internal/httpx"
	"github.com/miukyo/innertubex/models/response"
	"github.com/miukyo/innertubex/quackjs"
	"github.com/miukyo/innertubex/utils"
)

const (
	serviceTag = "YouTubeCipherService"

	maxPlayerCacheEntries      = 4
	compileFailureCooldown     = 60 * time.Second
	playerCodeFailureCooldown  = 15 * time.Second
	playerStallTimeout         = 5 * time.Second
	maxPlayerScriptBytes       = 8 * 1024 * 1024
	maxMediaURLLength          = 16 * 1024
	maxChallengeLength         = 16 * 1024
	maxSolverOutputLength      = 65_536
	defaultPlayerBudget        = 15 * time.Second
	defaultPlayerAttemptTimout = 12 * time.Second
)

var (
	retryableHTTPStatuses = map[int]struct{}{
		408: {}, 425: {}, 429: {}, 500: {}, 502: {}, 503: {}, 504: {},
	}
	nParameterRegex         = regexp.MustCompile(`[&?](?:n|%6[eE])=([^&#]+)`)
	queryParameterNameRegex = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._~-]*$`)
	logURLRegex             = regexp.MustCompile(`(?i)https?://\S+`)
)

type playerScriptHTTPError struct {
	status    int
	retryable bool
}

func (e *playerScriptHTTPError) Error() string {
	return fmt.Sprintf("Player script request failed with HTTP %d", e.status)
}

type programKey struct {
	playerURL string
	hasHints  bool
	hints     quackjs.PlayerHints
}

type cachedProgram struct {
	key     programKey
	program *quackjs.PlayerProgram
}

type failedProgram struct {
	key      programKey
	epoch    int64
	failedAt time.Time
	err      *quackjs.UnsupportedPlayerError
}

type codeFlight struct {
	done chan struct{}
	code string
	err  error
}

type failedCode struct {
	url      string
	failedAt time.Time
}

// ServiceOption configures a Service instance.
type ServiceOption func(*Service)

func WithServiceLogger(l innertubex.Logger) ServiceOption {
	return func(s *Service) {
		if l != nil {
			s.logger = l
		}
	}
}

func WithServiceBudgets(budget, attempt time.Duration) ServiceOption {
	return func(s *Service) {
		if budget > 0 {
			s.playerDownloadBudget = budget
		}
		if attempt > 0 {
			s.playerAttemptTimeout = attempt
		}
	}
}

func WithServiceClock(now func() time.Time) ServiceOption {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

func WithServiceRetryDelay(fn func(context.Context, time.Duration) error) ServiceOption {
	return func(s *Service) {
		if fn != nil {
			s.retryDelay = fn
		}
	}
}

// Service provides bounded pure-Go YouTube player signature and n-parameter
// deobfuscation backed by quackjs and optional Faraday remote landmarks.
type Service struct {
	httpClient           *http.Client
	store                *RemotePlayerConfigStore
	logger               innertubex.Logger
	now                  func() time.Time
	retryDelay           func(context.Context, time.Duration) error
	playerDownloadBudget time.Duration
	playerAttemptTimeout time.Duration

	opMu      sync.Mutex
	mu        sync.Mutex
	disposeGn int64

	directClient *http.Client

	programsList *list.List
	programsMap  map[programKey]*list.Element
	failuresList *list.List
	failuresMap  map[programKey]*list.Element

	codeCacheURL  string
	codeCacheBody string
	codeFlights   map[string]*codeFlight
	codeFailList  *list.List
	codeFailMap   map[string]*list.Element
}

// NewService creates a new pure-Go cipher Service.
func NewService(httpClient *http.Client, store *RemotePlayerConfigStore, opts ...ServiceOption) *Service {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	s := &Service{
		httpClient:           httpClient,
		store:                store,
		logger:               innertubex.NopLogger,
		now:                  time.Now,
		retryDelay:           sleepCtx,
		playerDownloadBudget: defaultPlayerBudget,
		playerAttemptTimeout: defaultPlayerAttemptTimout,
		programsList:         list.New(),
		programsMap:          make(map[programKey]*list.Element),
		failuresList:         list.New(),
		failuresMap:          make(map[programKey]*list.Element),
		codeFlights:          make(map[string]*codeFlight),
		codeFailList:         list.New(),
		codeFailMap:          make(map[string]*list.Element),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func sleepCtx(ctx context.Context, d time.Duration) error {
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

func (s *Service) logW(msg string) {
	if s.logger != nil {
		s.logger.Log(innertubex.LogEvent{Level: innertubex.LogLevelWarn, Tag: serviceTag, Message: msg})
	}
}

// Initialize is a no-op retained for parity with the extraction cipher interface.
func (s *Service) Initialize() error { return nil }

// PrewarmEjs is a no-op; use PreloadPlayerCode to compile a specific player.
func (s *Service) PrewarmEjs() error { return nil }

// ConfigStore returns the optional Faraday config store backing this service.
func (s *Service) ConfigStore() *RemotePlayerConfigStore { return s.store }

// RefreshAfterStreamRejection refreshes remote landmarks after CDN rejection.
func (s *Service) RefreshAfterStreamRejection(ctx context.Context) bool {
	if s.store == nil {
		return false
	}
	return s.store.refreshAfterStreamRejection(ctx)
}

// RefreshForUnknownPlayer refreshes remote landmarks for a missing player hash.
func (s *Service) RefreshForUnknownPlayer(ctx context.Context, playerURL string) bool {
	hash := ExtractPlayerHash(playerURL)
	if hash == "" || s.store == nil {
		return false
	}
	return s.store.forceRefresh(ctx, hash)
}

// PlayerCode returns the bounded, single-flight downloaded player script source.
func (s *Service) PlayerCode(ctx context.Context, playerURL string) (string, error) {
	if _, err := ValidatedPlayerScriptURL(playerURL); err != nil {
		return "", err
	}
	s.mu.Lock()
	gen := s.disposeGn
	s.mu.Unlock()
	preferred := CanonicalPlayerURL(playerURL)
	code, err := s.getOrDownloadPlayerCode(ctx, preferred, gen)
	if err == nil {
		return code, nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	var tooLarge *httpx.ResponseTooLargeError
	if preferred == playerURL || errors.As(err, &tooLarge) {
		return "", err
	}
	return s.getOrDownloadPlayerCode(ctx, playerURL, gen)
}

// PreloadPlayerCode compiles and caches the player program for playerURL.
func (s *Service) PreloadPlayerCode(ctx context.Context, playerURL string) error {
	_ = s.availableProgram(ctx, playerURL)
	return nil
}

// ProcessFormats deciphers signatureCipher/cipher fields and transforms n query
// parameters on approved media URLs.
func (s *Service) ProcessFormats(ctx context.Context, playerURL string, formats []response.Format) ([]response.Format, error) {
	approvedURLs := make(map[string]bool)
	approved := func(raw string) bool {
		if v, ok := approvedURLs[raw]; ok {
			return v
		}
		v := isApprovedMediaURL(raw)
		approvedURLs[raw] = v
		return v
	}
	nMatch := func(raw string) (int, int, string, bool) {
		if !approved(raw) {
			return 0, 0, "", false
		}
		return findNParameterInQuery(raw)
	}
	needsWork := false
	for _, f := range formats {
		if strings.TrimSpace(f.SignatureCipher) != "" || strings.TrimSpace(f.Cipher) != "" {
			needsWork = true
			break
		}
		if f.URL != "" {
			if _, _, _, ok := nMatch(f.URL); ok {
				needsWork = true
				break
			}
		}
	}
	if !needsWork {
		return formats, nil
	}
	prog := s.availableProgram(ctx, playerURL)
	signatures := make(map[string]string)
	sigValid := make(map[string]bool)
	nValues := make(map[string]string)
	nValid := make(map[string]bool)

	out := make([]response.Format, len(formats))
	for i, f := range formats {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sigField := strings.TrimSpace(f.SignatureCipher) != ""
		cipherStr := f.Cipher
		if sigField {
			cipherStr = f.SignatureCipher
		}
		cur := f
		if strings.TrimSpace(cipherStr) != "" {
			params, ok := parseCipherParams(cipherStr)
			if !ok {
				cur.URL = ""
				out[i] = cur
				continue
			}
			rawURL, hasURL := params["url"]
			sig, hasSig := params["s"]
			if !hasURL || !approved(rawURL) || !hasSig || !hasValidSignatureParameter(params) {
				cur.URL = ""
				out[i] = cur
				continue
			}
			if _, seen := sigValid[sig]; !seen {
				res, ok := s.transform(ctx, playerURL, prog, sig, false)
				sigValid[sig] = ok
				signatures[sig] = res
			}
			if !sigValid[sig] {
				cur.URL = ""
				out[i] = cur
				continue
			}
			sp := params["sp"]
			if sp == "" {
				sp = "signature"
			}
			newURL, ok := appendQueryParameterToApprovedURL(rawURL, sp, signatures[sig])
			if !ok {
				cur.URL = ""
				out[i] = cur
				continue
			}
			cur.URL = newURL
			if sigField {
				cur.SignatureCipher = ""
			} else {
				cur.Cipher = ""
			}
		}
		if cur.URL == "" {
			out[i] = cur
			continue
		}
		vStart, vEnd, encoded, ok := nMatch(cur.URL)
		if !ok {
			out[i] = cur
			continue
		}
		challenge, err := utils.DecodeQueryComponent(encoded)
		if err != nil {
			cur.URL = ""
			out[i] = cur
			continue
		}
		if _, seen := nValid[challenge]; !seen {
			res, ok := s.transform(ctx, playerURL, prog, challenge, true)
			nValid[challenge] = ok
			nValues[challenge] = res
		}
		if !nValid[challenge] {
			cur.URL = ""
			out[i] = cur
			continue
		}
		replaced, ok := replaceQueryParameterInApprovedURL(cur.URL, vStart, vEnd, nValues[challenge])
		if !ok {
			cur.URL = ""
		} else {
			cur.URL = replaced
		}
		out[i] = cur
	}
	return out, nil
}

// DeobfuscateSignatureCipher deciphers one signatureCipher string.
func (s *Service) DeobfuscateSignatureCipher(ctx context.Context, playerURL, cipherStr string) (string, bool) {
	params, ok := parseCipherParams(cipherStr)
	if !ok {
		return "", false
	}
	rawURL, hasURL := params["url"]
	sig, hasSig := params["s"]
	if !hasURL || !isApprovedMediaURL(rawURL) || !hasSig || !hasValidSignatureParameter(params) {
		return "", false
	}
	prog := s.availableProgram(ctx, playerURL)
	out, ok := s.transform(ctx, playerURL, prog, sig, false)
	if !ok {
		return "", false
	}
	sp := params["sp"]
	if sp == "" {
		sp = "signature"
	}
	return appendQueryParameterToApprovedURL(rawURL, sp, out)
}

// ProcessNParameter transforms the n query parameter on an approved media URL.
func (s *Service) ProcessNParameter(ctx context.Context, playerURL, rawURL string) (string, bool) {
	if !isApprovedMediaURL(rawURL) {
		return "", false
	}
	vStart, vEnd, encoded, ok := findNParameterInQuery(rawURL)
	if !ok {
		return "", false
	}
	challenge, err := utils.DecodeQueryComponent(encoded)
	if err != nil {
		return "", false
	}
	prog := s.availableProgram(ctx, playerURL)
	out, ok := s.transform(ctx, playerURL, prog, challenge, true)
	if !ok {
		return "", false
	}
	return replaceQueryParameterInApprovedURL(rawURL, vStart, vEnd, out)
}

func (s *Service) transform(ctx context.Context, playerURL string, prog *quackjs.PlayerProgram, input string, isN bool) (string, bool) {
	if ctx.Err() != nil || prog == nil || len(input) > maxChallengeLength {
		return "", false
	}
	var output string
	var err error
	if isN {
		output, err = prog.TransformN(input)
	} else {
		output, err = prog.DecipherSignature(input)
	}
	if err != nil {
		category := "ExecutionError"
		var unsup *quackjs.UnsupportedPlayerError
		if errors.As(err, &unsup) {
			category = "UnsupportedPlayerError"
		}
		hash := ExtractPlayerHash(playerURL)
		if hash == "" {
			hash = "unknown"
		}
		kind := "signature"
		if isN {
			kind = "n"
		}
		s.logW(fmt.Sprintf("Go player transform failed player=%s transform=%s type=%s", hash, kind, category))
		return "", false
	}
	if strings.TrimSpace(output) == "" || len(output) > maxSolverOutputLength {
		return "", false
	}
	if isN && (output == input || strings.HasPrefix(output, "enhanced_except_")) {
		return "", false
	}
	return output, true
}

func (s *Service) availableProgram(ctx context.Context, playerURL string) *quackjs.PlayerProgram {
	prog, err := s.programFor(ctx, playerURL)
	if err != nil {
		if ctx.Err() == nil {
			s.logFailure(playerURL, err)
		}
		return nil
	}
	return prog
}

func sanitizeDiagnostic(msg string) string {
	redacted := logURLRegex.ReplaceAllString(msg, "<redacted>")
	redacted = strings.ReplaceAll(redacted, "\n", " ")
	redacted = strings.ReplaceAll(redacted, "\r", " ")
	if len(redacted) > 240 {
		redacted = redacted[:240]
	}
	return redacted
}

func (s *Service) logFailure(playerURL string, err error) {
	hash := ExtractPlayerHash(playerURL)
	if hash == "" {
		hash = "unknown"
	}
	var reason string
	var unsup *quackjs.UnsupportedPlayerError
	if errors.As(err, &unsup) && unsup.Message != "" {
		reason = " reason=" + sanitizeDiagnostic(unsup.Message)
	}
	s.logW(fmt.Sprintf("Go player unavailable player=%s type=%T%s", hash, err, reason))
}

func (s *Service) programFor(ctx context.Context, playerURL string) (*quackjs.PlayerProgram, error) {
	if _, err := ValidatedPlayerScriptURL(playerURL); err != nil {
		return nil, err
	}
	s.mu.Lock()
	gen := s.disposeGn
	s.mu.Unlock()

	var cached *configSnapshot
	if s.store != nil {
		snap := s.store.cachedConfigSnapshot(playerURL)
		cached = &snap
	}
	var cachedCfg *HardcodedPlayerConfig
	if cached != nil {
		cachedCfg = cached.config
	}
	cKey := buildProgramKey(playerURL, cachedCfg)

	s.mu.Lock()
	if gen != s.disposeGn {
		s.mu.Unlock()
		return nil, nil
	}
	if el, ok := s.programsMap[cKey]; ok {
		s.programsList.MoveToBack(el)
		prog := el.Value.(*cachedProgram).program
		s.mu.Unlock()
		if s.store != nil {
			missing := ""
			if cachedCfg == nil {
				missing = ExtractPlayerHash(playerURL)
			}
			s.store.refreshInBackground(missing)
		}
		return prog, nil
	}
	if cachedCfg == nil {
		alt := programKey{playerURL: playerURL}
		if el, ok := s.programsMap[alt]; ok {
			s.programsList.MoveToBack(el)
			prog := el.Value.(*cachedProgram).program
			s.mu.Unlock()
			if s.store != nil {
				s.store.refreshInBackground(ExtractPlayerHash(playerURL))
			}
			return prog, nil
		}
	}
	canonicalURL := CanonicalPlayerURL(playerURL)
	shouldOverlap := false
	if s.store != nil && cachedCfg == nil && FaradayCipherPlayerURL(playerURL) == canonicalURL {
		shouldOverlap = s.codeCacheURL != canonicalURL
		if shouldOverlap {
			now := s.now()
			for el := s.failuresList.Front(); el != nil; el = el.Next() {
				fp := el.Value.(*failedProgram)
				if fp.key.playerURL == canonicalURL && now.Sub(fp.failedAt) < compileFailureCooldown {
					shouldOverlap = false
					break
				}
			}
		}
	}
	s.mu.Unlock()

	if shouldOverlap {
		pCtx, pCancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = s.getOrDownloadPlayerCode(pCtx, canonicalURL, gen)
		}()
		s.refreshStoreConfig(ctx, playerURL)
		prog, err := s.resolveProgramAfterStoreRefresh(ctx, playerURL, gen)
		pCancel()
		<-done
		return prog, err
	}
	if s.store != nil {
		s.refreshStoreConfig(ctx, playerURL)
	}
	return s.resolveProgramAfterStoreRefresh(ctx, playerURL, gen)
}

func (s *Service) refreshStoreConfig(ctx context.Context, playerURL string) {
	if _, ok := s.store.getConfig(ctx, playerURL); !ok {
		s.store.forceRefresh(ctx, ExtractPlayerHash(playerURL))
	}
}

func (s *Service) resolveProgramAfterStoreRefresh(ctx context.Context, playerURL string, gen int64) (*quackjs.PlayerProgram, error) {
	var cfg *HardcodedPlayerConfig
	var epoch int64
	if s.store != nil {
		snap := s.store.cachedConfigSnapshot(playerURL)
		cfg = snap.config
		epoch = snap.epoch
	}
	key := buildProgramKey(playerURL, cfg)
	prog, err := s.programAt(ctx, key, epoch, gen)
	if err == nil && prog != nil {
		return prog, nil
	}
	if err != nil {
		if ctx.Err() != nil || key.playerURL == playerURL {
			return nil, err
		}
		s.logFailure(key.playerURL, err)
	}
	if key.playerURL == playerURL {
		return nil, err
	}
	return s.programAt(ctx, programKey{playerURL: playerURL}, epoch, gen)
}

func buildProgramKey(playerURL string, cfg *HardcodedPlayerConfig) programKey {
	if cfg != nil {
		preferred := FaradayCipherPlayerURL(playerURL)
		if preferred == "" {
			preferred = CanonicalPlayerURL(playerURL)
		}
		return programKey{
			playerURL: preferred,
			hasHints:  true,
			hints: quackjs.PlayerHints{
				SignatureExpression: cfg.SignatureExpression,
				NClass:              cfg.NClass,
				SignatureTimestamp:  cfg.SignatureTimestamp,
			},
		}
	}
	return programKey{playerURL: CanonicalPlayerURL(playerURL)}
}

func (s *Service) cachedFailureLocked(key programKey, epoch int64) *quackjs.UnsupportedPlayerError {
	el, ok := s.failuresMap[key]
	if !ok {
		return nil
	}
	fp := el.Value.(*failedProgram)
	if fp.epoch == epoch && s.now().Sub(fp.failedAt) < compileFailureCooldown {
		return fp.err
	}
	return nil
}

func (s *Service) programAt(ctx context.Context, key programKey, epoch, gen int64) (*quackjs.PlayerProgram, error) {
	s.mu.Lock()
	if gen != s.disposeGn {
		s.mu.Unlock()
		return nil, nil
	}
	if el, ok := s.programsMap[key]; ok {
		s.programsList.MoveToBack(el)
		prog := el.Value.(*cachedProgram).program
		s.mu.Unlock()
		return prog, nil
	}
	if prevErr := s.cachedFailureLocked(key, epoch); prevErr != nil {
		s.mu.Unlock()
		return nil, prevErr
	}
	s.mu.Unlock()

	code, err := s.getOrDownloadPlayerCode(ctx, key.playerURL, gen)
	if err != nil {
		return nil, err
	}

	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if gen != s.disposeGn {
		s.mu.Unlock()
		return nil, nil
	}
	if el, ok := s.programsMap[key]; ok {
		s.programsList.MoveToBack(el)
		prog := el.Value.(*cachedProgram).program
		s.mu.Unlock()
		return prog, nil
	}
	if prevErr := s.cachedFailureLocked(key, epoch); prevErr != nil {
		s.mu.Unlock()
		return nil, prevErr
	}
	s.mu.Unlock()

	var prog *quackjs.PlayerProgram
	if key.hasHints {
		hintsCopy := key.hints
		prog, err = quackjs.Compile(code, &hintsCopy)
		var unsup *quackjs.UnsupportedPlayerError
		if err != nil && errors.As(err, &unsup) {
			prog, err = quackjs.Compile(code, nil)
		}
	} else {
		prog, err = quackjs.Compile(code, nil)
	}
	if err != nil {
		var unsup *quackjs.UnsupportedPlayerError
		if errors.As(err, &unsup) {
			s.mu.Lock()
			if el, ok := s.failuresMap[key]; ok {
				s.failuresList.Remove(el)
			}
			el := s.failuresList.PushBack(&failedProgram{key: key, epoch: epoch, failedAt: s.now(), err: unsup})
			s.failuresMap[key] = el
			for s.failuresList.Len() > maxPlayerCacheEntries {
				front := s.failuresList.Front()
				s.failuresList.Remove(front)
				delete(s.failuresMap, front.Value.(*failedProgram).key)
			}
			s.mu.Unlock()
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if gen == s.disposeGn {
		if el, ok := s.programsMap[key]; ok {
			s.programsList.Remove(el)
		}
		el := s.programsList.PushBack(&cachedProgram{key: key, program: prog})
		s.programsMap[key] = el
		for s.programsList.Len() > maxPlayerCacheEntries {
			front := s.programsList.Front()
			s.programsList.Remove(front)
			delete(s.programsMap, front.Value.(*cachedProgram).key)
		}
		if el, ok := s.failuresMap[key]; ok {
			s.failuresList.Remove(el)
			delete(s.failuresMap, key)
		}
	}
	s.mu.Unlock()
	return prog, nil
}

func (s *Service) getOrDownloadPlayerCode(ctx context.Context, playerURL string, gen int64) (string, error) {
	for {
		s.mu.Lock()
		if gen != s.disposeGn {
			s.mu.Unlock()
			return "", errors.New("player operation disposed")
		}
		if s.codeCacheURL == playerURL && s.codeCacheBody != "" {
			body := s.codeCacheBody
			s.mu.Unlock()
			return body, nil
		}
		if el, ok := s.codeFailMap[playerURL]; ok {
			if s.now().Sub(el.Value.(*failedCode).failedAt) < playerCodeFailureCooldown {
				s.mu.Unlock()
				return "", errors.New("player script download recently failed")
			}
			s.codeFailList.Remove(el)
			delete(s.codeFailMap, playerURL)
		}
		flight, exists := s.codeFlights[playerURL]
		owns := false
		if !exists {
			flight = &codeFlight{done: make(chan struct{})}
			s.codeFlights[playerURL] = flight
			owns = true
		}
		s.mu.Unlock()

		if !owns {
			select {
			case <-flight.done:
				if flight.err != nil {
					if errors.Is(flight.err, context.Canceled) && ctx.Err() == nil {
						s.mu.Lock()
						if s.codeFlights[playerURL] == flight {
							delete(s.codeFlights, playerURL)
						}
						s.mu.Unlock()
						continue
					}
					return "", flight.err
				}
				return flight.code, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}

		code, err := s.downloadPlayerScript(ctx, playerURL, gen)
		if err == nil {
			s.mu.Lock()
			if gen == s.disposeGn && s.codeFlights[playerURL] == flight {
				s.codeCacheURL = playerURL
				s.codeCacheBody = code
				if el, ok := s.codeFailMap[playerURL]; ok {
					s.codeFailList.Remove(el)
					delete(s.codeFailMap, playerURL)
				}
				delete(s.codeFlights, playerURL)
			}
			s.mu.Unlock()
			flight.code = code
			close(flight.done)
			return code, nil
		}

		flight.err = err
		s.mu.Lock()
		if gen == s.disposeGn && s.codeFlights[playerURL] == flight {
			delete(s.codeFlights, playerURL)
			if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				if el, ok := s.codeFailMap[playerURL]; ok {
					s.codeFailList.Remove(el)
				}
				el := s.codeFailList.PushBack(&failedCode{url: playerURL, failedAt: s.now()})
				s.codeFailMap[playerURL] = el
				for s.codeFailList.Len() > maxPlayerCacheEntries {
					front := s.codeFailList.Front()
					s.codeFailList.Remove(front)
					delete(s.codeFailMap, front.Value.(*failedCode).url)
				}
			}
		}
		s.mu.Unlock()
		close(flight.done)
		return "", err
	}
}

func (s *Service) getOrCreateDirectClient(gen int64) (*http.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen != s.disposeGn {
		return nil, errors.New("player operation disposed")
	}
	if s.directClient == nil {
		s.directClient = httpx.NewNoRedirectClient(s.httpClient)
	}
	return s.directClient, nil
}

func (s *Service) downloadPlayerScript(ctx context.Context, playerURL string, gen int64) (string, error) {
	validated, err := ValidatedPlayerScriptURL(playerURL)
	if err != nil {
		return "", err
	}
	bCtx, cancel := context.WithTimeout(ctx, s.playerDownloadBudget)
	defer cancel()

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := bCtx.Err(); err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", errors.New("player script download budget exhausted")
		}
		dc, err := s.getOrCreateDirectClient(gen)
		if err != nil {
			return "", err
		}
		aCtx, aCancel := context.WithTimeout(bCtx, s.playerAttemptTimeout)
		resp, reqErr := httpx.GetTextOnDirectClient(aCtx, dc, validated, maxPlayerScriptBytes, nil, func(req *http.Request) {
			req.Header.Set("User-Agent", okhttpUserAgent)
			req.Header.Set("Accept", "*/*")
			req.Header.Set("Referer", "https://www.youtube.com/")
		})
		aCancel()
		if reqErr == nil && resp.Body != nil {
			return *resp.Body, nil
		}
		if reqErr == nil {
			_, retryable := retryableHTTPStatuses[resp.StatusCode]
			httpErr := &playerScriptHTTPError{status: resp.StatusCode, retryable: retryable}
			lastErr = httpErr
			if !retryable || attempt == 2 {
				return "", httpErr
			}
		} else {
			lastErr = reqErr
			var tooLarge *httpx.ResponseTooLargeError
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if errors.As(reqErr, &tooLarge) || attempt == 2 {
				if bCtx.Err() != nil {
					return "", errors.New("player script download budget exhausted")
				}
				return "", errors.New("player script download failed")
			}
		}
		s.mu.Lock()
		disposed := gen != s.disposeGn
		s.mu.Unlock()
		if disposed {
			return "", errors.New("player operation disposed")
		}
		backoff := time.Duration(250<<attempt) * time.Millisecond
		if err := s.retryDelay(bCtx, backoff); err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", errors.New("player script download budget exhausted")
		}
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", errors.New("player script request failed")
}

// Dispose invalidates caches and prevents in-flight downloads from repopulating them.
func (s *Service) Dispose() {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	s.disposeGn++
	s.programsList.Init()
	clear(s.programsMap)
	s.failuresList.Init()
	clear(s.failuresMap)
	s.codeCacheURL = ""
	s.codeCacheBody = ""
	clear(s.codeFlights)
	s.codeFailList.Init()
	clear(s.codeFailMap)
	s.directClient = nil
	s.mu.Unlock()
}

func parseCipherParams(cipher string) (map[string]string, bool) {
	if len(cipher) > maxMediaURLLength*4 {
		return nil, false
	}
	params := make(map[string]string)
	for _, pair := range strings.Split(cipher, "&") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		decoded, err := utils.DecodeQueryComponent(v)
		if err != nil {
			return nil, false
		}
		params[k] = decoded
	}
	return params, true
}

func hasValidSignatureParameter(params map[string]string) bool {
	sp, present := params["sp"]
	if !present {
		return true
	}
	return queryParameterNameRegex.MatchString(sp)
}

func isApprovedMediaURL(raw string) bool {
	if len(raw) == 0 || len(raw) > maxMediaURLLength {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	isHost := host == "googlevideo.com" || strings.HasSuffix(host, ".googlevideo.com") ||
		host == "youtube.com" || strings.HasSuffix(host, ".youtube.com")
	return strings.ToLower(u.Scheme) == "https" && (port == "" || port == "443") && isHost &&
		u.EscapedPath() == "/videoplayback" && u.User == nil
}

func appendQueryParameterToApprovedURL(rawURL, name, value string) (string, bool) {
	if !queryParameterNameRegex.MatchString(name) || strings.TrimSpace(value) == "" || len(value) > maxSolverOutputLength {
		return "", false
	}
	fragStart := strings.IndexByte(rawURL, '#')
	if fragStart < 0 {
		fragStart = len(rawURL)
	}
	qIdx := strings.IndexByte(rawURL, '?')
	hasQuery := qIdx >= 0 && qIdx < fragStart
	sep := "&"
	if !hasQuery {
		sep = "?"
	} else if fragStart > 0 && (rawURL[fragStart-1] == '?' || rawURL[fragStart-1] == '&') {
		sep = ""
	}
	res := rawURL[:fragStart] + sep + name + "=" + utils.EncodeQueryComponent(value) + rawURL[fragStart:]
	if len(res) > maxMediaURLLength {
		return "", false
	}
	return res, true
}

func findNParameterInQuery(rawURL string) (valStart, valEnd int, encodedVal string, ok bool) {
	fragStart := strings.IndexByte(rawURL, '#')
	if fragStart < 0 {
		fragStart = len(rawURL)
	}
	qIdx := strings.IndexByte(rawURL, '?')
	if qIdx < 0 || qIdx >= fragStart {
		return 0, 0, "", false
	}
	searchFrom := qIdx
	for searchFrom < fragStart {
		loc := nParameterRegex.FindStringSubmatchIndex(rawURL[searchFrom:fragStart])
		if loc == nil {
			return 0, 0, "", false
		}
		matchStart := searchFrom + loc[0]
		if matchStart == qIdx || rawURL[matchStart] == '&' {
			vs := searchFrom + loc[2]
			ve := searchFrom + loc[3]
			return vs, ve, rawURL[vs:ve], true
		}
		searchFrom = matchStart + 1
	}
	return 0, 0, "", false
}

func replaceQueryParameterInApprovedURL(rawURL string, valStart, valEnd int, value string) (string, bool) {
	fragStart := strings.IndexByte(rawURL, '#')
	if fragStart < 0 {
		fragStart = len(rawURL)
	}
	if valEnd > fragStart || strings.TrimSpace(value) == "" || len(value) > maxSolverOutputLength {
		return "", false
	}
	res := rawURL[:valStart] + utils.EncodeQueryComponent(value) + rawURL[valEnd:]
	if len(res) > maxMediaURLLength {
		return "", false
	}
	return res, true
}

// ValidatedPlayerScriptURL enforces HTTPS:443, no userinfo, no dot-segments,
// and an approved YouTube /s/player/*.js endpoint.
func ValidatedPlayerScriptURL(value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil {
		return nil, errors.New("player script URL must use an approved YouTube HTTPS endpoint")
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	p := u.EscapedPath()
	for _, rawSeg := range strings.Split(p, "/") {
		seg, err := url.PathUnescape(rawSeg)
		if err != nil || seg == "." || seg == ".." {
			return nil, errors.New("player script URL must use an approved YouTube HTTPS endpoint")
		}
	}
	isHost := host == "youtube.com" || strings.HasSuffix(host, ".youtube.com") ||
		host == "youtube-nocookie.com" || strings.HasSuffix(host, ".youtube-nocookie.com")
	if strings.ToLower(u.Scheme) != "https" || (port != "" && port != "443") || u.User != nil ||
		!isHost || !strings.HasPrefix(p, "/s/player/") || !strings.HasSuffix(p, ".js") {
		return nil, errors.New("player script URL must use an approved YouTube HTTPS endpoint")
	}
	return u, nil
}
