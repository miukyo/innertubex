package sabr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/internal/httpx"
)

const (
	contentTypeProtobuf = "application/x-protobuf"
	contentTypeUMP      = "application/vnd.yt-ump"

	keepExistingContextPolicy     = 2
	protectionAttestationAccepted = 1
	protectionAttestationPending  = 2
	protectionAttestationRequired = 3
	maxOmittedProtectionPending   = 5

	lateTokenMediaLimitMs   = int64(80_000)
	lateTokenTimeout        = 30 * time.Second
	maxRequestCount         = 10_000
	maxBackoffMs            = int64(30_000)
	maxResponseMediaBytes   = int64(64) * 1024 * 1024
	maxHeaderDiagnostics    = 128
	maxPendingSegments      = 1_024
	maxContextCount         = 64
	maxContextBytes         = int64(256) * 1024
	maxPlaybackCookieBytes  = 64 * 1024
	startTimeToleranceMs    = int64(1)
	trackEndDrainDuration   = 100 * time.Millisecond
	openingReorderWait      = 250 * time.Millisecond
	minDurationToleranceMs  = int64(2_000)
	starvationToleranceMs   = int64(2_000)
	playbackPollInterval    = 250 * time.Millisecond
	maxReadaheadPoll        = 1_000 * time.Millisecond
	defaultHeartbeatMs      = int64(60_000)
	maxHeartbeatMs          = int64(60_000)
	maxTransientRetries     = 5
	maxConsecutiveRedirects = 5
	retryBaseDelayMs        = int64(250)
	retryMaxDelayMs         = int64(5_000)
)

var transientHTTPStatuses = map[int]struct{}{
	408: {}, 425: {}, 429: {}, 500: {}, 502: {}, 503: {}, 504: {},
}

// StreamOption configures AudioStream or VideoStream.
type StreamOption func(*streamConfig)

type streamConfig struct {
	maxRequestsWithoutProgress int
	playbackPositionMs         func() int64
	onResponse                 func(ResponseDiagnostics)
	retryDelay                 func(context.Context, time.Duration) error
	now                        func() time.Time
	initialPlayerTimeMs        int64
	logger                     innertubex.Logger
	tokenSupplier              TokenSupplier
}

func WithMaxRequestsWithoutProgress(n int) StreamOption {
	return func(c *streamConfig) {
		if n > 0 {
			c.maxRequestsWithoutProgress = n
		}
	}
}

func WithPlaybackPosition(fn func() int64) StreamOption {
	return func(c *streamConfig) { c.playbackPositionMs = fn }
}

func WithOnResponse(fn func(ResponseDiagnostics)) StreamOption {
	return func(c *streamConfig) { c.onResponse = fn }
}

func WithRetryDelay(fn func(context.Context, time.Duration) error) StreamOption {
	return func(c *streamConfig) {
		if fn != nil {
			c.retryDelay = fn
		}
	}
}

func WithClock(now func() time.Time) StreamOption {
	return func(c *streamConfig) {
		if now != nil {
			c.now = now
		}
	}
}

func WithInitialPlayerTimeMs(ms int64) StreamOption {
	return func(c *streamConfig) { c.initialPlayerTimeMs = ms }
}

func WithLogger(l innertubex.Logger) StreamOption {
	return func(c *streamConfig) {
		if l != nil {
			c.logger = l
		}
	}
}

func WithTokenSupplier(fn TokenSupplier) StreamOption {
	return func(c *streamConfig) { c.tokenSupplier = fn }
}

// AudioStream streams fixed-format audio over YouTube's SABR/UMP protocol.
type AudioStream struct {
	delegate *mediaStream
}

// NewAudioStream creates an audio-only SABR stream.
func NewAudioStream(httpClient *http.Client, bootstrap Bootstrap, opts ...StreamOption) *AudioStream {
	return &AudioStream{delegate: newMediaStream(httpClient, bootstrap, mediaTypeAudio, opts...)}
}

func (s *AudioStream) Chunks(ctx context.Context) iter.Seq2[Chunk, error] {
	return s.delegate.chunks(ctx)
}

func (s *AudioStream) Reader(ctx context.Context) io.ReadCloser {
	return s.delegate.reader(ctx)
}

// VideoStream streams fixed-format video over YouTube's SABR/UMP protocol.
type VideoStream struct {
	delegate *mediaStream
}

// NewVideoStream creates a video SABR stream (requires bootstrap.SelectedVideoFormat).
func NewVideoStream(httpClient *http.Client, bootstrap Bootstrap, opts ...StreamOption) *VideoStream {
	return &VideoStream{delegate: newMediaStream(httpClient, bootstrap, mediaTypeVideo, opts...)}
}

func (s *VideoStream) Chunks(ctx context.Context) iter.Seq2[Chunk, error] {
	return s.delegate.chunks(ctx)
}

func (s *VideoStream) Reader(ctx context.Context) io.ReadCloser {
	return s.delegate.reader(ctx)
}

type mediaStream struct {
	client    *http.Client
	bootstrap Bootstrap
	mt        mediaType
	cfg       streamConfig
}

func newMediaStream(httpClient *http.Client, bootstrap Bootstrap, mt mediaType, opts ...StreamOption) *mediaStream {
	cfg := streamConfig{
		maxRequestsWithoutProgress: 3,
		retryDelay:                 sleepCtx,
		now:                        time.Now,
		logger:                     innertubex.NopLogger,
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	return &mediaStream{
		client:    httpx.NewNoRedirectClient(httpClient),
		bootstrap: bootstrap,
		mt:        mt,
		cfg:       cfg,
	}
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

func (m *mediaStream) chunks(ctx context.Context) iter.Seq2[Chunk, error] {
	return func(yield func(Chunk, error) bool) {
		if m.mt == mediaTypeVideo && m.bootstrap.SelectedVideoFormat == nil {
			yield(Chunk{}, &SabrError{Message: "SABR video format is not selected"})
			return
		}
		sess := m.newSession()
		stopped := false
		emit := func(ch Chunk) bool {
			if !yield(ch, nil) {
				stopped = true
				return false
			}
			return true
		}
		err := sess.run(ctx, emit)
		if stopped || err == nil {
			return
		}
		if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			yield(Chunk{}, err)
			return
		}
		outErr := sanitizeSabrError(err)
		if m.cfg.onResponse != nil {
			cat := string(outErr.EffectiveKind())
			m.cfg.onResponse(ResponseDiagnostics{
				RequestNumber:              sess.requestNumber,
				RequestPlayerTimeMs:        sess.lastRequestPlayerTimeMs,
				ObservedPlaybackPositionMs: sess.lastObservedPlaybackPosMs,
				ResponseBytes:              sess.lastResponseBytes,
				HTTPStatus:                 sess.lastResponseStatus,
				ContentType:                sess.lastResponseContentType,
				FailureCategory:            cat,
				FailureMessage:             "SABR stream failed",
			})
		}
		if m.cfg.logger != nil {
			m.cfg.logger.Log(innertubex.LogEvent{
				Level:   innertubex.LogLevelError,
				Tag:     sess.tag,
				Message: fmt.Sprintf("SABR %s stream failed", m.mt.label()),
				MediaID: m.bootstrap.VideoID,
				Details: map[string]string{
					"sabrKind": string(outErr.EffectiveKind()),
				},
			})
		}
		yield(Chunk{}, outErr)
	}
}

func (m *mediaStream) reader(ctx context.Context) io.ReadCloser {
	pr, pw := io.Pipe()
	rCtx, cancel := context.WithCancel(ctx)
	go func() {
		var closeErr error
		for ch, err := range m.chunks(rCtx) {
			if err != nil {
				closeErr = err
				break
			}
			if _, wErr := pw.Write(ch.Data); wErr != nil {
				closeErr = wErr
				break
			}
		}
		cancel()
		_ = pw.CloseWithError(closeErr)
	}()
	return &cancelingPipeReader{pr: pr, cancel: cancel}
}

type cancelingPipeReader struct {
	pr     *io.PipeReader
	cancel context.CancelFunc
}

func (r *cancelingPipeReader) Read(p []byte) (int, error) { return r.pr.Read(p) }
func (r *cancelingPipeReader) Close() error {
	r.cancel()
	return r.pr.Close()
}

func sanitizeSabrError(err error) *SabrError {
	if se := FindSabrError(err); se != nil {
		return se
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return &SabrError{Message: "SABR transport failed"}
	}
	return &SabrError{Message: fmt.Sprintf("SABR transport failed: %T", err)}
}

type lateTokenResult struct {
	token []byte
	done  chan struct{}
}

type streamSession struct {
	m              *mediaStream
	selectedFormat FormatID
	expectedLen    *int64
	tag            string

	requestNumber             int
	lastResponseStatus        *int
	lastResponseContentType   string
	lastResponseBytes         int64
	lastRequestPlayerTimeMs   int64
	lastObservedPlaybackPosMs *int64

	poToken                   []byte
	retryWithToken            bool
	streamingURL              string
	clampedInitialMs          int64
	playerTimeMs              int64
	initialized               bool
	initialization            *FormatInitialization
	initSegmentEmitted        bool
	playbackCookie            []byte
	targetAudioReadaheadMs    int64
	maxTimeSinceLastRequestMs int64
	lastRequestStarted        time.Time
	minAudioReadaheadMs       int64
	bufferedRanges            []BufferedRange
	firstBufferedSegment      *MediaHeader
	backoffTimeMs             int64
	requestsWithoutProgress   int
	ended                     bool
	firstSeq                  *int
	lastSeq                   *int
	seekStartEstablished      bool
	consecutiveTransientFails int
	transientRetryCount       int
	consecutiveRedirects      int
	cumulativeMediaBytes      int64
	cumulativeStreamBytes     int64
	cumulativeSegmentCount    int
	protectionPending         bool
	protectionRetryCount      int
	protectionRetryLimit      *int
	omittedAllowancePending   bool
	omittedPendingCount       int
	contexts                  map[int]Context
	activeContextTypes        map[int]struct{}
	retainedContextBytes      int64
	writer                    *protoWriter
	processor                 *umpProcessor
}

func (m *mediaStream) newSession() *streamSession {
	sel := m.bootstrap.AudioFormat
	expLen := m.bootstrap.ContentLengthBytes
	tag := "SabrAudioStream"
	if m.mt == mediaTypeVideo {
		sel = *m.bootstrap.SelectedVideoFormat
		expLen = m.bootstrap.SelectedVideoContentLengthBytes
		tag = "SabrVideoStream"
	}
	maxInit := max(m.bootstrap.DurationMs-1, 0)
	clamped := min(max(m.cfg.initialPlayerTimeMs, 0), maxInit)
	s := &streamSession{
		m:                  m,
		selectedFormat:     sel,
		expectedLen:        expLen,
		tag:                tag,
		poToken:            m.bootstrap.PoToken,
		clampedInitialMs:   clamped,
		playerTimeMs:       clamped,
		lastRequestStarted: m.cfg.now(),
		contexts:           make(map[int]Context),
		activeContextTypes: make(map[int]struct{}),
		writer:             &protoWriter{buf: make([]byte, 0, 256)},
	}
	s.processor = newUmpProcessor(
		func(h MediaHeader) bool {
			return h.FormatID.matches(sel) && (h.VideoID == "" || h.VideoID == m.bootstrap.VideoID)
		},
		func(h MediaHeader) bool {
			return !h.IsInitSegment && s.isAlreadyEmitted(h.SequenceNumber)
		},
		maxResponseMediaBytes,
	)
	return s
}

func (s *streamSession) hasReachedFinalSequence() bool {
	return s.initialization != nil && s.initialization.EndSegmentNumber != nil &&
		s.lastSeq != nil && *s.lastSeq >= *s.initialization.EndSegmentNumber
}

func (s *streamSession) isAlreadyEmitted(seq int) bool {
	if s.seekStartEstablished && s.firstSeq != nil && seq < *s.firstSeq {
		return true
	}
	return s.lastSeq != nil && s.firstSeq != nil && seq >= *s.firstSeq && seq <= *s.lastSeq
}

func (s *streamSession) expectedDurationMs() int64 {
	if s.initialization != nil && s.initialization.DurationMs != nil && *s.initialization.DurationMs > 0 {
		return *s.initialization.DurationMs
	}
	return s.m.bootstrap.DurationMs
}

func (s *streamSession) run(ctx context.Context, emit func(Chunk) bool) error {
	allowed, err := RequireAllowedURL(s.m.bootstrap.ServerAbrStreamingURL)
	if err != nil {
		return err
	}
	s.streamingURL = allowed

	var pendingTok *lateTokenResult
	tokCtx, tokCancel := context.WithCancel(ctx)
	defer tokCancel()
	if s.m.cfg.tokenSupplier != nil && s.m.bootstrap.PoToken == nil {
		pendingTok = &lateTokenResult{done: make(chan struct{})}
		go func() {
			defer close(pendingTok.done)
			tCtx, tCancel := context.WithTimeout(tokCtx, lateTokenTimeout)
			defer tCancel()
			tok, tErr := s.m.cfg.tokenSupplier(tCtx)
			if tErr == nil && len(tok) > 0 && len(tok) <= maxPoTokenBytes {
				pendingTok.token = tok
			}
		}()
	}

	for s.retryWithToken || (!s.ended && !s.hasReachedFinalSequence() &&
		((s.initialization != nil && s.initialization.EndSegmentNumber != nil) || s.playerTimeMs < s.expectedDurationMs())) {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.retryWithToken = false
		if s.poToken == nil && pendingTok != nil {
			ready := isClosed(pendingTok.done)
			needLate := s.requestNumber > 0 && s.playerTimeMs-s.clampedInitialMs >= lateTokenMediaLimitMs
			if ready || needLate {
				select {
				case <-pendingTok.done:
					s.poToken = pendingTok.token
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		if s.requestNumber >= maxRequestCount {
			return &SabrError{Message: fmt.Sprintf("SABR exceeded %d requests", maxRequestCount)}
		}
		if s.m.cfg.playbackPositionMs != nil && s.targetAudioReadaheadMs > 0 && s.playerTimeMs > 0 {
			if err := s.awaitReadaheadCapacity(ctx); err != nil {
				return err
			}
		}
		if s.backoffTimeMs > 0 {
			backoff := min(s.backoffTimeMs, maxBackoffMs)
			s.backoffTimeMs = 0
			wait := time.Duration(backoff) * time.Millisecond
			if s.maxTimeSinceLastRequestMs > 0 {
				if rem := s.remainingHeartbeatWait(); rem < wait {
					wait = rem
				}
			}
			if err := s.m.cfg.retryDelay(ctx, wait); err != nil {
				return err
			}
		}
		cont, stopped, err := s.executeNextRequest(ctx, pendingTok, emit)
		if err != nil {
			return err
		}
		if stopped {
			return nil
		}
		if cont {
			continue
		}
	}

	if s.protectionPending {
		return &SabrError{Message: "SABR stream protection remains pending", Kind: FailureAttestationRequired}
	}
	return s.validateCompleteStream()
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (s *streamSession) heartbeatDeadline() time.Time {
	interval := defaultHeartbeatMs
	if s.maxTimeSinceLastRequestMs > 0 {
		interval = min(s.maxTimeSinceLastRequestMs, maxHeartbeatMs)
	}
	return s.lastRequestStarted.Add(time.Duration(interval) * time.Millisecond)
}

func (s *streamSession) remainingHeartbeatWait() time.Duration {
	rem := s.heartbeatDeadline().Sub(s.m.cfg.now())
	if rem < 0 {
		return 0
	}
	return rem
}

func (s *streamSession) awaitReadaheadCapacity(ctx context.Context) error {
	for {
		pos := max(s.m.cfg.playbackPositionMs(), 0)
		excess := s.playerTimeMs - pos - s.targetAudioReadaheadMs
		if excess <= 0 {
			return nil
		}
		rem := s.remainingHeartbeatWait()
		if rem == 0 {
			return nil
		}
		poll := min(max(time.Duration(excess)*time.Millisecond, playbackPollInterval), maxReadaheadPoll)
		if poll > rem {
			poll = rem
		}
		if err := s.m.cfg.retryDelay(ctx, poll); err != nil {
			return err
		}
	}
}

func (s *streamSession) awaitPlaybackProgress(ctx context.Context, prevPos int64) error {
	for max(s.m.cfg.playbackPositionMs(), 0) == prevPos {
		rem := s.remainingHeartbeatWait()
		if rem == 0 {
			return nil
		}
		wait := min(playbackPollInterval, rem)
		if err := s.m.cfg.retryDelay(ctx, wait); err != nil {
			return err
		}
	}
	return nil
}

func (s *streamSession) executeNextRequest(ctx context.Context, pendingTok *lateTokenResult, emit func(Chunk) bool) (cont bool, stopped bool, err error) {
	reqNum := s.requestNumber
	var obsPos *int64
	if s.m.cfg.playbackPositionMs != nil {
		p := max(s.m.cfg.playbackPositionMs(), 0)
		obsPos = &p
	}
	reqPlayerTime := s.playerTimeMs
	s.lastRequestPlayerTimeMs = reqPlayerTime
	s.lastObservedPlaybackPosMs = obsPos
	if s.poToken == nil && pendingTok != nil && isClosed(pendingTok.done) {
		s.poToken = pendingTok.token
	}
	ctxs := make([]Context, 0, len(s.contexts))
	for _, c := range s.contexts {
		ctxs = append(ctxs, c)
	}
	bodyBytes, err := encodeRequest(
		s.m.bootstrap, reqPlayerTime, s.initialized, s.bufferedRanges,
		s.playbackCookie, ctxs, s.activeContextTypes, s.m.mt, s.writer, s.poToken,
	)
	if err != nil {
		return false, false, err
	}
	s.lastRequestStarted = s.m.cfg.now()
	targetURL := withRequestNumber(s.streamingURL, s.requestNumber)
	s.requestNumber++

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return false, false, &SabrError{Message: "invalid SABR request URL"}
	}
	req.ContentLength = int64(len(bodyBytes))
	req.Header.Set("Content-Type", contentTypeProtobuf)
	req.Header.Set("Accept", contentTypeUMP)
	req.Header.Set("Accept-Encoding", "identity")
	if s.m.bootstrap.RequestUserAgent != "" {
		req.Header.Set("User-Agent", s.m.bootstrap.RequestUserAgent)
	}
	if s.m.bootstrap.RequestOrigin != "" {
		req.Header.Set("Origin", s.m.bootstrap.RequestOrigin)
		req.Header.Set("Referer", s.m.bootstrap.RequestOrigin+"/")
	}

	resp, err := s.m.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, false, ctx.Err()
		}
		retried, rErr := s.handleTransportFailure(ctx, err)
		return retried, false, rErr
	}
	defer resp.Body.Close()
	return s.handleResponse(ctx, resp, reqNum, reqPlayerTime, obsPos, pendingTok, emit)
}

func (s *streamSession) handleTransportFailure(ctx context.Context, err error) (bool, error) {
	if s.ended || s.hasReachedFinalSequence() ||
		((s.initialization == nil || s.initialization.EndSegmentNumber == nil) && s.playerTimeMs >= s.expectedDurationMs()) ||
		s.consecutiveTransientFails >= maxTransientRetries {
		return false, sanitizeSabrError(err)
	}
	s.consecutiveTransientFails++
	s.transientRetryCount++
	delayMs := min(retryBaseDelayMs<<(s.consecutiveTransientFails-1), retryMaxDelayMs)
	if dErr := s.m.cfg.retryDelay(ctx, time.Duration(delayMs)*time.Millisecond); dErr != nil {
		return false, dErr
	}
	return true, nil
}

type responseState struct {
	requestPlayerTimeMs     int64
	responseBytes           int64
	networkReadMs           int64
	responseInitReceived    bool
	responseInitSegCount    int
	responseRedirected      bool
	selectedHeaderSeqs      []int
	selectedHeaderStarts    []int64
	selectedHeaderLengths   []int64
	unselectedHeaderCount   int
	responseProtection      *int
	terminalProtection      bool
	responseProtMaxRetries  *int
	pendingMediaBySeq       map[int]*Segment
	pendingOrder            []int
	firstNewSegHeader       *MediaHeader
	lastNewSegHeader        *MediaHeader
	newSegmentsBytes        int64
	newSegmentCount         int
	openingDeadline         *time.Time
	trackEndDeadline        *time.Time
	stopped                 bool
}

func (s *streamSession) handleResponse(
	ctx context.Context,
	resp *http.Response,
	reqNum int,
	reqPlayerTime int64,
	obsPos *int64,
	pendingTok *lateTokenResult,
	emit func(Chunk) bool,
) (bool, bool, error) {
	stCode := resp.StatusCode
	s.lastResponseStatus = &stCode
	s.lastResponseContentType = resp.Header.Get("Content-Type")
	s.lastResponseBytes = 0

	if stCode >= 300 && stCode < 400 {
		return false, false, &SabrError{Message: "SABR HTTP redirects are not allowed", HTTPStatusCode: stCode}
	}
	if stCode < 200 || stCode >= 300 {
		retried, err := s.handleHTTPFailure(ctx, resp)
		return retried, false, err
	}
	if !strings.HasPrefix(s.lastResponseContentType, contentTypeUMP) {
		return false, false, &SabrError{Message: "unexpected SABR content type"}
	}

	s.processor.resetForNextResponse()
	st := &responseState{
		requestPlayerTimeMs: reqPlayerTime,
		pendingMediaBySeq:   make(map[int]*Segment),
	}
	bodyErr := s.readResponseBody(ctx, resp.Body, st, emit)
	if st.stopped {
		return false, true, nil
	}
	if bodyErr != nil {
		if ctx.Err() != nil && (errors.Is(bodyErr, context.Canceled) || errors.Is(bodyErr, context.DeadlineExceeded)) {
			return false, false, bodyErr
		}
		if FindSabrError(bodyErr) != nil {
			s.recordEmittedSegments(st)
			s.updateProtectionState(st)
			s.emitDiagnostics(stCode, reqNum, reqPlayerTime, obsPos, st)
			return false, false, bodyErr
		}
	} else {
		s.consecutiveTransientFails = 0
		if !st.responseRedirected {
			s.consecutiveRedirects = 0
		}
	}
	s.recordEmittedSegments(st)
	s.updateProtectionState(st)
	s.emitDiagnostics(stCode, reqNum, reqPlayerTime, obsPos, st)

	if s.poToken == nil && pendingTok != nil {
		protStopping := s.isProtectionStopping(st)
		noProgRetry := st.newSegmentCount == 0 && !s.ended && !st.responseRedirected
		shouldRetry := protStopping || noProgRetry
		if isClosed(pendingTok.done) || shouldRetry {
			select {
			case <-pendingTok.done:
			case <-ctx.Done():
				return false, false, ctx.Err()
			}
			if pendingTok.token != nil {
				s.poToken = pendingTok.token
				s.protectionRetryCount = 0
				s.protectionRetryLimit = nil
				s.omittedPendingCount = 0
				if shouldRetry {
					s.ended = false
					s.retryWithToken = true
					return true, false, nil
				}
			}
		}
	}
	if err := s.validateProtectionAfterResponse(st); err != nil {
		return false, false, err
	}
	if bodyErr != nil {
		retried, err := s.handleTransportFailure(ctx, bodyErr)
		return retried, false, err
	}
	if st.newSegmentCount == 0 && !s.ended {
		if err := s.handleNoProgressResponse(ctx, st); err != nil {
			return false, false, err
		}
	}
	return false, false, nil
}

func (s *streamSession) handleHTTPFailure(ctx context.Context, resp *http.Response) (bool, error) {
	if _, ok := transientHTTPStatuses[resp.StatusCode]; ok && s.consecutiveTransientFails < maxTransientRetries {
		s.consecutiveTransientFails++
		s.transientRetryCount++
		delayMs := min(retryBaseDelayMs<<(s.consecutiveTransientFails-1), retryMaxDelayMs)
		if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
			var sec int64
			if _, err := fmt.Sscanf(ra, "%d", &sec); err == nil && sec >= 0 {
				delayMs = min(max(sec*1000, retryBaseDelayMs), retryMaxDelayMs)
			}
		}
		if err := s.m.cfg.retryDelay(ctx, time.Duration(delayMs)*time.Millisecond); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, &SabrError{
		Message:        fmt.Sprintf("SABR request failed with HTTP %d", resp.StatusCode),
		HTTPStatusCode: resp.StatusCode,
	}
}

type readMsg struct {
	data []byte
	err  error
}

func (s *streamSession) readResponseBody(ctx context.Context, body io.ReadCloser, st *responseState, emit func(Chunk) bool) error {
	rCtx, rCancel := context.WithCancel(ctx)
	defer rCancel()
	ch := make(chan readMsg, 1)
	go func() {
		defer close(ch)
		tmp := make([]byte, 64*1024)
		for {
			n, err := body.Read(tmp)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, tmp[:n])
				select {
				case ch <- readMsg{data: cp, err: err}:
				case <-rCtx.Done():
					return
				}
			}
			if err != nil {
				if n == 0 {
					select {
					case ch <- readMsg{err: err}:
					case <-rCtx.Done():
					}
				}
				return
			}
		}
	}()

	drainTimedOut := false
	for !st.terminalProtection {
		readStart := s.m.cfg.now()
		var timerCh <-chan time.Time
		var timer *time.Timer
		waitingEnd := s.ended || (st.newSegmentCount > 0 && s.hasReachedFinalSequence())
		waitingOpen := s.hasPendingOpening(st)
		if waitingEnd {
			if st.trackEndDeadline == nil {
				dl := readStart.Add(trackEndDrainDuration)
				st.trackEndDeadline = &dl
			}
			left := st.trackEndDeadline.Sub(readStart)
			if left <= 0 {
				drainTimedOut = true
				break
			}
			timer = time.NewTimer(left)
			timerCh = timer.C
		} else if waitingOpen {
			if st.openingDeadline == nil {
				dl := readStart.Add(openingReorderWait)
				st.openingDeadline = &dl
			}
			left := st.openingDeadline.Sub(readStart)
			if left <= 0 {
				if err := s.emitReadyMediaSegments(st, nil, true, emit); err != nil {
					return err
				}
				if st.stopped {
					return nil
				}
				continue
			}
			timer = time.NewTimer(left)
			timerCh = timer.C
		}

		var msg readMsg
		var ok bool
		select {
		case msg, ok = <-ch:
		case <-timerCh:
			st.networkReadMs += s.m.cfg.now().Sub(readStart).Milliseconds()
			if waitingEnd {
				drainTimedOut = true
				goto done
			}
			if err := s.emitReadyMediaSegments(st, nil, true, emit); err != nil {
				return err
			}
			if st.stopped {
				return nil
			}
			continue
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			_ = body.Close()
			return ctx.Err()
		}
		if timer != nil {
			timer.Stop()
		}
		st.networkReadMs += s.m.cfg.now().Sub(readStart).Milliseconds()
		if !ok {
			break
		}
		if len(msg.data) > 0 {
			st.responseBytes += int64(len(msg.data))
			s.lastResponseBytes = st.responseBytes
			if err := s.processor.feed(msg.data, func(ev umpEvent) error {
				return s.processEvent(ev, st, emit)
			}); err != nil {
				_ = body.Close()
				return err
			}
			if st.stopped {
				_ = body.Close()
				return nil
			}
		}
		if msg.err != nil {
			if errors.Is(msg.err, io.EOF) {
				break
			}
			return msg.err
		}
	}

done:
	if st.terminalProtection || s.ended || drainTimedOut {
		_ = body.Close()
	}
	if !st.terminalProtection {
		if !drainTimedOut {
			if err := s.processor.finish(); err != nil {
				return err
			}
		}
		if err := s.emitReadyMediaSegments(st, nil, true, emit); err != nil {
			return err
		}
		if st.stopped {
			return nil
		}
	}
	if !st.terminalProtection && len(st.pendingMediaBySeq) > 0 {
		minSeq := -1
		for k := range st.pendingMediaBySeq {
			if minSeq < 0 || k < minSeq {
				minSeq = k
			}
		}
		expected := 0
		if s.lastSeq != nil {
			expected = *s.lastSeq + 1
		}
		return &SabrError{Message: fmt.Sprintf("SABR segment sequence gap: expected %d, received %d", expected, minSeq)}
	}
	return nil
}

func (s *streamSession) processEvent(ev umpEvent, st *responseState, emit func(Chunk) bool) error {
	switch {
	case ev.mediaHeader != nil:
		h := *ev.mediaHeader
		if !h.IsInitSegment && h.FormatID.matches(s.selectedFormat) && (h.VideoID == "" || h.VideoID == s.m.bootstrap.VideoID) {
			if len(st.selectedHeaderSeqs) < maxHeaderDiagnostics {
				st.selectedHeaderSeqs = append(st.selectedHeaderSeqs, h.SequenceNumber)
				st.selectedHeaderStarts = append(st.selectedHeaderStarts, h.StartRange)
				st.selectedHeaderLengths = append(st.selectedHeaderLengths, h.ContentLength)
			}
		} else if !h.IsInitSegment {
			st.unselectedHeaderCount++
		}
	case ev.segment != nil:
		seg := ev.segment
		if seg.Header.IsInitSegment {
			st.responseInitReceived = true
			st.responseInitSegCount++
			if st.responseInitSegCount > 1 {
				return &SabrError{Message: "SABR returned duplicate initialization segments"}
			}
			if !s.initSegmentEmitted {
				if !emit(segmentToChunk(seg)) {
					st.stopped = true
					return nil
				}
				s.initSegmentEmitted = true
				s.cumulativeStreamBytes += int64(len(seg.Data))
				return s.emitAvailableMediaSegments(st, emit)
			}
		} else {
			seq := seg.Header.SequenceNumber
			if !s.isAlreadyEmitted(seq) {
				if len(st.pendingMediaBySeq) >= maxPendingSegments {
					return &SabrError{Message: "SABR pending segment count exceeded the memory limit"}
				}
				if _, dup := st.pendingMediaBySeq[seq]; dup {
					return &SabrError{Message: fmt.Sprintf("SABR returned duplicate segment %d", seq)}
				}
				st.pendingMediaBySeq[seq] = seg
				st.pendingOrder = append(st.pendingOrder, seq)
				if s.initSegmentEmitted {
					return s.emitAvailableMediaSegments(st, emit)
				}
			}
		}
	case ev.hasFormatInit:
		if ev.formatInit != nil && ev.formatInit.FormatID.matches(s.selectedFormat) {
			s.initialized = true
			s.initialization = ev.formatInit
		}
	case ev.nextPolicy != nil:
		p := *ev.nextPolicy
		s.targetAudioReadaheadMs = p.TargetAudioReadaheadMs
		s.maxTimeSinceLastRequestMs = p.MaxTimeSinceLastRequestMs
		s.backoffTimeMs = p.BackoffTimeMs
		s.minAudioReadaheadMs = p.MinAudioReadaheadMs
		if len(p.PlaybackCookie) > maxPlaybackCookieBytes {
			return &SabrError{Message: "SABR playback cookie exceeded the memory limit"}
		}
		s.playbackCookie = p.PlaybackCookie
	case ev.redirect != nil:
		nextURL, err := RequireAllowedURL(ev.redirect.URL)
		if err != nil {
			return err
		}
		if nextURL != s.streamingURL {
			st.responseRedirected = true
		}
		s.streamingURL = nextURL
	case ev.contextUpdate != nil:
		c := *ev.contextUpdate
		existing, exists := s.contexts[c.Type]
		if c.WritePolicy != keepExistingContextPolicy || !exists {
			if len(c.Value) > maxControlValueBytes {
				return &SabrError{Message: "SABR context value exceeded the memory limit"}
			}
			if !exists && len(s.contexts) >= maxContextCount {
				return &SabrError{Message: "SABR context count exceeded the memory limit"}
			}
			updatedBytes := s.retainedContextBytes - int64(len(existing.Value)) + int64(len(c.Value))
			if updatedBytes > maxContextBytes {
				return &SabrError{Message: "SABR contexts exceeded the memory limit"}
			}
			s.contexts[c.Type] = c
			s.retainedContextBytes = updatedBytes
			if c.SendByDefault {
				s.activeContextTypes[c.Type] = struct{}{}
			}
		}
	case ev.contextPolicy != nil:
		cp := *ev.contextPolicy
		if len(cp.Start) > maxContextCount || len(cp.Stop) > maxContextCount || len(cp.Discard) > maxContextCount {
			return &SabrError{Message: "SABR context policy exceeded the type limit"}
		}
		for _, t := range cp.Start {
			s.activeContextTypes[t] = struct{}{}
		}
		for _, t := range cp.Stop {
			delete(s.activeContextTypes, t)
		}
		for _, t := range cp.Discard {
			delete(s.activeContextTypes, t)
			if old, ok := s.contexts[t]; ok {
				s.retainedContextBytes -= int64(len(old.Value))
				delete(s.contexts, t)
			}
		}
		if len(s.activeContextTypes) > maxContextCount {
			return &SabrError{Message: "SABR active context count exceeded the memory limit"}
		}
	case ev.protection != nil:
		status := ev.protection.Status
		st.responseProtection = &status
		if ev.protection.MaxRetries >= 0 {
			mr := ev.protection.MaxRetries
			st.responseProtMaxRetries = &mr
		} else {
			st.responseProtMaxRetries = nil
		}
		if status >= protectionAttestationRequired {
			st.terminalProtection = true
		}
	case ev.sabrError != nil:
		return &SabrError{Message: fmt.Sprintf("SABR error %s (%d)", ev.sabrError.Type, ev.sabrError.Code)}
	case ev.reloadPlayer:
		return &SabrError{Message: "SABR requested a fresh player response", Kind: FailureReloadPlayer}
	case ev.endOfTrack:
		s.ended = true
	}
	return nil
}

func (s *streamSession) recordEmittedSegments(st *responseState) {
	if st.newSegmentCount <= 0 {
		return
	}
	s.requestsWithoutProgress = 0
	s.consecutiveRedirects = 0
	if s.firstBufferedSegment == nil {
		s.firstBufferedSegment = st.firstNewSegHeader
	}
	first := *s.firstBufferedSegment
	last := *st.lastNewSegHeader
	s.bufferedRanges = []BufferedRange{{
		FormatID:          s.selectedFormat,
		StartTimeMs:       first.StartMs,
		DurationMs:        max(last.StartMs+last.DurationMs-first.StartMs, 0),
		StartSegmentIndex: first.SequenceNumber,
		EndSegmentIndex:   last.SequenceNumber,
	}}
}

func (s *streamSession) emitMediaSegment(st *responseState, seg *Segment, emit func(Chunk) bool) error {
	if s.firstSeq == nil {
		gap := seg.Header.StartMs - st.requestPlayerTimeMs
		if gap > startTimeToleranceMs || seg.Header.StartMs+seg.Header.DurationMs <= st.requestPlayerTimeMs {
			return &SabrError{Message: "SABR first media segment does not cover the requested start"}
		}
	}
	if !emit(segmentToChunk(seg)) {
		st.stopped = true
		return nil
	}
	seq := seg.Header.SequenceNumber
	if s.firstSeq == nil {
		s.firstSeq = &seq
	}
	s.lastSeq = &seq
	s.playerTimeMs = max(s.playerTimeMs, seg.Header.StartMs+seg.Header.DurationMs)
	s.cumulativeMediaBytes += int64(len(seg.Data))
	s.cumulativeStreamBytes += int64(len(seg.Data))
	s.cumulativeSegmentCount++
	hc := seg.Header
	if st.firstNewSegHeader == nil {
		st.firstNewSegHeader = &hc
	}
	st.lastNewSegHeader = &hc
	st.newSegmentsBytes += int64(len(seg.Data))
	st.newSegmentCount++
	return nil
}

func (s *streamSession) emitReadyMediaSegments(st *responseState, initialSeekSeq *int, establishFromMin bool, emit func(Chunk) bool) error {
	if !s.initSegmentEmitted && len(st.pendingMediaBySeq) > 0 {
		return &SabrError{Message: "SABR media arrived without initialization"}
	}
	if s.lastSeq == nil {
		if st.requestPlayerTimeMs > 0 {
			for k, seg := range st.pendingMediaBySeq {
				if seg.Header.StartMs+seg.Header.DurationMs <= st.requestPlayerTimeMs {
					delete(st.pendingMediaBySeq, k)
				}
			}
		}
		if initialSeekSeq != nil {
			for k := range st.pendingMediaBySeq {
				if k < *initialSeekSeq {
					delete(st.pendingMediaBySeq, k)
				}
			}
		}
		var firstSeq *int
		switch {
		case initialSeekSeq != nil:
			firstSeq = initialSeekSeq
		case st.pendingMediaBySeq[0] != nil && (st.requestPlayerTimeMs <= 0 || establishFromMin):
			z := 0
			firstSeq = &z
		case establishFromMin && len(st.pendingMediaBySeq) > 0:
			minK := -1
			for k := range st.pendingMediaBySeq {
				if minK < 0 || k < minK {
					minK = k
				}
			}
			firstSeq = &minK
		default:
			return nil
		}
		seg := st.pendingMediaBySeq[*firstSeq]
		if seg == nil {
			return nil
		}
		delete(st.pendingMediaBySeq, *firstSeq)
		if err := s.emitMediaSegment(st, seg, emit); err != nil || st.stopped {
			return err
		}
	}
	for {
		expected := *s.lastSeq + 1
		seg, ok := st.pendingMediaBySeq[expected]
		if !ok {
			return nil
		}
		delete(st.pendingMediaBySeq, expected)
		if err := s.emitMediaSegment(st, seg, emit); err != nil || st.stopped {
			return err
		}
	}
}

func (s *streamSession) hasPendingOpening(st *responseState) bool {
	if !s.initSegmentEmitted || s.firstSeq != nil || st.requestPlayerTimeMs > 0 || len(st.pendingMediaBySeq) == 0 {
		return false
	}
	minSeq := -1
	for k := range st.pendingMediaBySeq {
		if minSeq < 0 || k < minSeq {
			minSeq = k
		}
	}
	seg := st.pendingMediaBySeq[minSeq]
	return seg.Header.StartMs <= startTimeToleranceMs && seg.Header.StartMs+seg.Header.DurationMs > 0
}

func (s *streamSession) initialSeekSequence(st *responseState) *int {
	if s.firstSeq != nil || st.requestPlayerTimeMs <= 0 {
		return nil
	}
	for _, seq := range st.pendingOrder {
		seg, ok := st.pendingMediaBySeq[seq]
		if !ok {
			continue
		}
		if seg.Header.StartMs-st.requestPlayerTimeMs <= startTimeToleranceMs && st.requestPlayerTimeMs < seg.Header.StartMs+seg.Header.DurationMs {
			v := seq
			return &v
		}
	}
	return nil
}

func (s *streamSession) emitAvailableMediaSegments(st *responseState, emit func(Chunk) bool) error {
	seekSeq := s.initialSeekSequence(st)
	if seekSeq != nil {
		s.seekStartEstablished = true
	}
	return s.emitReadyMediaSegments(st, seekSeq, false, emit)
}

func (s *streamSession) updateProtectionState(st *responseState) {
	if st.responseProtection != nil {
		p := *st.responseProtection
		switch {
		case p >= protectionAttestationRequired:
			s.protectionPending = true
		case p == protectionAttestationPending:
			s.protectionPending = true
			s.omittedAllowancePending = st.responseProtMaxRetries == nil
			if st.responseProtMaxRetries != nil {
				mr := *st.responseProtMaxRetries
				s.protectionRetryLimit = &mr
			}
		case p == protectionAttestationAccepted:
			s.protectionPending = false
			s.protectionRetryCount = 0
			s.protectionRetryLimit = nil
			s.omittedAllowancePending = false
		}
	}
	if s.protectionPending && (st.responseProtection == nil || *st.responseProtection < protectionAttestationRequired) {
		s.protectionRetryCount++
		if s.omittedAllowancePending {
			s.omittedPendingCount++
		}
	}
}

func (s *streamSession) isProtectionStopping(st *responseState) bool {
	exhausted := (s.protectionRetryLimit != nil && s.protectionRetryCount > *s.protectionRetryLimit) ||
		s.omittedPendingCount > maxOmittedProtectionPending
	required := st.responseProtection != nil && *st.responseProtection >= protectionAttestationRequired
	return s.protectionPending && (required || st.newSegmentCount == 0 || exhausted)
}

func (s *streamSession) validateProtectionAfterResponse(st *responseState) error {
	if s.isProtectionStopping(st) {
		status := protectionAttestationPending
		if st.responseProtection != nil {
			status = *st.responseProtection
		}
		limit := "unspecified"
		if s.protectionRetryLimit != nil {
			limit = fmt.Sprintf("%d", *s.protectionRetryLimit)
		}
		return &SabrError{
			Message: fmt.Sprintf("SABR stream protection requires attestation (status %d, retry=%d/%s)",
				status, s.protectionRetryCount, limit),
			Kind: FailureAttestationRequired,
		}
	}
	return nil
}

func (s *streamSession) handleNoProgressResponse(ctx context.Context, st *responseState) error {
	if st.responseRedirected {
		s.consecutiveRedirects++
		if s.consecutiveRedirects > maxConsecutiveRedirects {
			return &SabrError{Message: fmt.Sprintf("SABR exceeded %d consecutive redirects", maxConsecutiveRedirects)}
		}
		return nil
	}
	if s.m.cfg.playbackPositionMs != nil {
		pos := max(s.m.cfg.playbackPositionMs(), 0)
		if s.playerTimeMs-pos > starvationToleranceMs {
			s.requestsWithoutProgress = 0
			return s.awaitPlaybackProgress(ctx, pos)
		}
	}
	s.requestsWithoutProgress++
	if s.requestsWithoutProgress >= s.m.cfg.maxRequestsWithoutProgress {
		return &SabrError{
			Message: fmt.Sprintf("SABR made no %s progress for %d requests", s.m.mt.label(), s.requestsWithoutProgress),
		}
	}
	return nil
}

func (s *streamSession) validateCompleteStream() error {
	if !s.initSegmentEmitted {
		return &SabrError{Message: "SABR stream has no initialization segment"}
	}
	if s.lastSeq == nil {
		return &SabrError{Message: "SABR stream has no media segments"}
	}
	if s.initialization != nil && s.initialization.EndSegmentNumber != nil && *s.lastSeq != *s.initialization.EndSegmentNumber {
		return &SabrError{Message: fmt.Sprintf("incomplete SABR stream: last segment is %d, expected %d", *s.lastSeq, *s.initialization.EndSegmentNumber)}
	}
	expDur := s.expectedDurationMs()
	tol := max(minDurationToleranceMs, expDur/100)
	diff := s.playerTimeMs - expDur
	if diff < 0 {
		diff = -diff
	}
	if diff > tol {
		return &SabrError{Message: fmt.Sprintf("incomplete SABR stream duration: downloaded %dms, expected %dms", s.playerTimeMs, expDur)}
	}
	if s.m.cfg.initialPlayerTimeMs == 0 && s.expectedLen != nil && *s.expectedLen > 0 && s.cumulativeStreamBytes != *s.expectedLen {
		return &SabrError{Message: fmt.Sprintf("incomplete SABR stream bytes: emitted %d, expected %d", s.cumulativeStreamBytes, *s.expectedLen)}
	}
	return nil
}

func (s *streamSession) emitDiagnostics(status, reqNum int, reqPlayerTime int64, obsPos *int64, st *responseState) {
	if s.m.cfg.onResponse == nil {
		return
	}
	ctxTypes := make([]int, 0, len(s.contexts))
	for k := range s.contexts {
		ctxTypes = append(ctxTypes, k)
	}
	slices.Sort(ctxTypes)
	actTypes := make([]int, 0, len(s.activeContextTypes))
	for k := range s.activeContextTypes {
		actTypes = append(actTypes, k)
	}
	slices.Sort(actTypes)
	s.m.cfg.onResponse(ResponseDiagnostics{
		RequestNumber:              reqNum,
		RequestPlayerTimeMs:        reqPlayerTime,
		ObservedPlaybackPositionMs: obsPos,
		BufferedRanges:             slices.Clone(s.bufferedRanges),
		ReceivedSequences:          st.selectedHeaderSeqs,
		ReceivedStartRanges:        st.selectedHeaderStarts,
		ReceivedContentLengths:     st.selectedHeaderLengths,
		InitializationReceived:     st.responseInitReceived,
		PlaybackCookieSize:         len(s.playbackCookie),
		ContextTypes:               ctxTypes,
		ActiveContextTypes:         actTypes,
		TargetAudioReadaheadMs:     s.targetAudioReadaheadMs,
		MinAudioReadaheadMs:        s.minAudioReadaheadMs,
		MaxTimeSinceLastRequestMs:  s.maxTimeSinceLastRequestMs,
		BackoffTimeMs:              s.backoffTimeMs,
		ResponseBytes:              st.responseBytes,
		NetworkReadMs:              st.networkReadMs,
		SelectedMediaBytes:         st.newSegmentsBytes,
		CumulativeMediaBytes:       s.cumulativeMediaBytes,
		SelectedSegmentCount:       st.newSegmentCount,
		CumulativeSegmentCount:     s.cumulativeSegmentCount,
		TransientRetryCount:        s.transientRetryCount,
		NoProgressRequestCount:     s.requestsWithoutProgress,
		ProtectionStatus:           st.responseProtection,
		ProtectionMaxRetries:       st.responseProtMaxRetries,
		HTTPStatus:                 &status,
		ContentType:                s.lastResponseContentType,
	})
}

func withRequestNumber(rawURL string, rn int) string {
	fragStart := strings.IndexByte(rawURL, '#')
	if fragStart < 0 {
		fragStart = len(rawURL)
	}
	qIdx := strings.IndexByte(rawURL, '?')
	if qIdx < 0 || qIdx >= fragStart {
		return fmt.Sprintf("%s?rn=%d%s", rawURL[:fragStart], rn, rawURL[fragStart:])
	}
	cursor := qIdx + 1
	foundStart, foundEnd := -1, -1
	for cursor < fragStart {
		amp := strings.IndexByte(rawURL[cursor:fragStart], '&')
		end := fragStart
		if amp >= 0 {
			end = cursor + amp
		}
		seg := rawURL[cursor:end]
		if seg == "rn" || strings.HasPrefix(seg, "rn=") {
			if foundStart >= 0 {
				u, err := url.Parse(rawURL)
				if err == nil {
					q := u.Query()
					q.Set("rn", fmt.Sprintf("%d", rn))
					u.RawQuery = q.Encode()
					return u.String()
				}
			}
			foundStart, foundEnd = cursor, end
		}
		cursor = end + 1
	}
	if foundStart >= 0 {
		return fmt.Sprintf("%srn=%d%s", rawURL[:foundStart], rn, rawURL[foundEnd:])
	}
	sep := "&"
	if fragStart > 0 && (rawURL[fragStart-1] == '?' || rawURL[fragStart-1] == '&') {
		sep = ""
	}
	return fmt.Sprintf("%s%srn=%d%s", rawURL[:fragStart], sep, rn, rawURL[fragStart:])
}

func segmentToChunk(seg *Segment) Chunk {
	var seq *int
	var startMs, durMs *int64
	if !seg.Header.IsInitSegment {
		v := seg.Header.SequenceNumber
		seq = &v
		sm := seg.Header.StartMs
		startMs = &sm
		dm := seg.Header.DurationMs
		durMs = &dm
	}
	return Chunk{
		Data:             seg.Data,
		StartRange:       seg.Header.StartRange,
		IsInitialization: seg.Header.IsInitSegment,
		SequenceNumber:   seq,
		StartMs:          startMs,
		DurationMs:       durMs,
	}
}
