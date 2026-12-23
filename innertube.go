package innertubex

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/miukyo/innertubex/internal/httpx"
	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/models/body"
	"github.com/miukyo/innertubex/models/response"
	"github.com/miukyo/innertubex/utils"
)

const (
	innerTubeTag = "InnerTube"

	originWWW    = "https://www.youtube.com"
	refererWWW   = originWWW + "/"
	apiBaseWWW   = originWWW + "/youtubei/v1"
	originMWeb   = "https://m.youtube.com"
	refererMWeb  = originMWeb + "/"
	apiBaseMWeb  = originMWeb + "/youtubei/v1"
	originMusic  = "https://music.youtube.com"
	refererMusic = originMusic + "/"
	apiBaseMusic = originMusic + "/youtubei/v1"
	originStudio = "https://studio.youtube.com"
	refererStudio = originStudio + "/"
	apiBaseStudio = originStudio + "/youtubei/v1"

	visitorDataURL         = originWWW + "/sw.js_data"
	transcriptAPIKey       = "AIzaSyC9XL3ZjWddXya6X74dJoCTL-WEYFDNX30"
	tvBearerPlayerEndpoint = apiBaseWWW + "/player"
	tvBearerTimeout        = 8 * time.Second

	maxAPIResponseBytes        = 4 * 1024 * 1024
	maxResolveURLResponseBytes = 256 * 1024
	maxTVBearerResponseBytes   = 4 * 1024 * 1024
	maxRetryAfterMs            = int64(5_000)
	maxStatsResponseBytes      = 64 * 1024
	maxUploadStartRespBytes    = 64 * 1024
	maxImageUploadRespBytes    = 64 * 1024
	maxUploadBytes             = int64(300) * 1024 * 1024
	maxVisitorResponseBytes    = 4 * 1024 * 1024

	visitorFetchTimeout         = 15 * time.Second
	serviceWorkerVisitorTimeout = 4 * time.Second
	visitorFailureCooldown      = 30 * time.Second
	fieldMaskHeader             = "X-Goog-FieldMask"

	playerFormatFields = "itag,url,mimeType,bitrate,averageBitrate,width,height,contentLength,quality,audioQuality," +
		"approxDurationMs,audioSampleRate,audioChannels,loudnessDb,lastModified,xtags,audioTrack,isDrc,signatureCipher," +
		"drmFamilies,drmTrackType"

	PlayerResponseFieldMask = "playabilityStatus(status,reason,desktopLegacyAgeGateReason)," +
		"streamingData(formats(" + playerFormatFields + "),adaptiveFormats(" + playerFormatFields + ")," +
		"expiresInSeconds,hlsManifestUrl,dashManifestUrl,serverAbrStreamingUrl,drmParams,licenseInfos)," +
		"videoDetails(videoId,title,author,channelId,lengthSeconds,musicVideoType,viewCount,thumbnail,isLiveContent)," +
		"playbackTracking(videostatsPlaybackUrl,videostatsWatchtimeUrl,atrUrl," +
		"videostatsScheduledFlushWalltimeSeconds,videostatsDefaultFlushIntervalSeconds)," +
		"playerConfig(audioConfig(loudnessDb,perceptualLoudnessDb)," +
		"mediaCommonConfig(mediaUstreamerRequestConfig(videoPlaybackUstreamerConfig)))"

	PlayerResponseTVFieldMask = PlayerResponseFieldMask + "," +
		"adPlacements(adPlacementRenderer(config(adPlacementConfig(kind))," +
		"renderer(instreamVideoAdRenderer(playerVars,skipOffsetMilliseconds))))"
)

var (
	videoIDRegex         = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	transientStatusCodes = map[int]struct{}{
		408: {}, 425: {}, 429: {}, 500: {}, 502: {}, 503: {}, 504: {},
	}
	statsHosts = map[string]struct{}{
		"s.youtube.com": {}, "www.youtube.com": {}, "music.youtube.com": {},
	}
	statsPaths = map[string]struct{}{
		"/api/stats/playback": {}, "/api/stats/watchtime": {},
	}
	mediaRequestHeaders = map[string]struct{}{
		"accept": {}, "accept-language": {}, "range": {}, "user-agent": {},
	}
)

// Option configures an InnerTube client instance.
type Option func(*InnerTube)

// WithLogger sets the diagnostic logger.
func WithLogger(l Logger) Option {
	return func(c *InnerTube) {
		if l != nil {
			c.logger = l
		}
	}
}

// WithRetryDelay overrides the sleep function used between transient retries.
func WithRetryDelay(fn func(context.Context, time.Duration) error) Option {
	return func(c *InnerTube) {
		if fn != nil {
			c.retryDelay = fn
		}
	}
}

// WithClock overrides the clock used for SAPISIDHASH, Retry-After dates, and cooldowns.
func WithClock(now func() time.Time) Option {
	return func(c *InnerTube) {
		if now != nil {
			c.now = now
		}
	}
}

// InnerTube is a thread-safe, session-isolated YouTube / YouTube Music API client.
// The caller retains ownership of the supplied *http.Client.
type InnerTube struct {
	httpClient              *http.Client
	authenticatedPostClient *http.Client
	anonymousClient         *http.Client
	noRedirectClientPtr     atomic.Pointer[http.Client]
	closed                  atomic.Bool

	logger     Logger
	retryDelay func(context.Context, time.Duration) error
	now        func() time.Time

	sess                  *sessionManager
	visitor               visitorManager
	visitorCtx            context.Context
	visitorCancel         context.CancelFunc
	playerFieldMaskOn     atomic.Bool
	cachedPrefCookie      atomic.Pointer[prefCookieCache]
}

// New constructs a new InnerTube client sharing httpClient's Transport without
// taking ownership of httpClient.
func New(httpClient *http.Client, opts ...Option) *InnerTube {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	authPost := *httpClient
	authPost.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	anon := httpx.NewNoRedirectClient(httpClient)
	vCtx, vCancel := context.WithCancel(context.Background())
	c := &InnerTube{
		httpClient:              httpClient,
		authenticatedPostClient: &authPost,
		anonymousClient:         anon,
		logger:                  NopLogger,
		retryDelay:              sleepContext,
		now:                     time.Now,
		sess:                    newSessionManager(),
		visitorCtx:              vCtx,
		visitorCancel:           vCancel,
	}
	c.playerFieldMaskOn.Store(true)
	for _, opt := range opts {
		opt(c)
	}
	return c
}

func sleepContext(ctx context.Context, d time.Duration) error {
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

// HTTPClient returns the caller-supplied *http.Client.
func (c *InnerTube) HTTPClient() *http.Client {
	return c.httpClient
}

// NoRedirectClient returns a lazily initialized no-redirect client sharing
// the caller's Transport, or ErrClosed after Close().
func (c *InnerTube) NoRedirectClient() (*http.Client, error) {
	if c.closed.Load() {
		return nil, ErrClosed
	}
	if cl := c.noRedirectClientPtr.Load(); cl != nil {
		return cl, nil
	}
	created := httpx.NewNoRedirectClient(c.httpClient)
	if c.noRedirectClientPtr.CompareAndSwap(nil, created) {
		if c.closed.Load() {
			return nil, ErrClosed
		}
		return created, nil
	}
	return c.noRedirectClientPtr.Load(), nil
}

// Close cancels library-owned visitor fetches and active session-bound requests.
// The caller retains ownership of httpClient.
func (c *InnerTube) Close() {
	c.closed.Store(true)
	c.visitorCancel()
	c.sess.closeAll()
}

func (c *InnerTube) postClient(client models.YouTubeClient, reqSession SessionSnapshot, includeAccountCookies bool) *http.Client {
	if includeAccountCookies && client.LoginSupported && strings.TrimSpace(reqSession.Cookie) != "" {
		return c.authenticatedPostClient
	}
	return c.anonymousClient
}

func (c *InnerTube) doRaw(hc *http.Client, req *http.Request) (*http.Response, error) {
	if c.closed.Load() {
		return nil, ErrClosed
	}
	if req.Header.Get("Accept-Encoding") == "" {
		req.Header.Set("Accept-Encoding", "gzip")
	}
	return hc.Do(req)
}

func (c *InnerTube) postJSONBounded(
	ctx context.Context,
	hc *http.Client,
	endpoint string,
	maxBytes int,
	keepErrorBody bool,
	payload any,
	configure func(*http.Request) error,
) (*http.Response, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.ContentLength = int64(len(raw))
	if configure != nil {
		if err := configure(req); err != nil {
			return nil, err
		}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.doRaw(hc, req)
	if err != nil {
		return nil, err
	}
	return c.boundResponse(resp, maxBytes, keepErrorBody)
}

func (c *InnerTube) boundResponse(resp *http.Response, maxBytes int, keepErrorBody bool) (*http.Response, error) {
	if !keepErrorBody && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		_ = resp.Body.Close()
		cloned := *resp
		cloned.Body = io.NopCloser(bytes.NewReader(nil))
		cloned.ContentLength = 0
		return &cloned, nil
	}
	unpacked, err := httpx.WrapGzipBody(resp)
	if err != nil {
		return nil, err
	}
	text, err := httpx.ReadTextLimited(unpacked, maxBytes)
	if err != nil {
		return nil, err
	}
	b := []byte(text)
	cloned := *resp
	cloned.Header = resp.Header.Clone()
	cloned.Header.Del("Content-Encoding")
	cloned.Body = io.NopCloser(bytes.NewReader(b))
	cloned.ContentLength = int64(len(b))
	cloned.Uncompressed = true
	return &cloned, nil
}

func parseServerEpochSeconds(resp *http.Response) (int64, bool) {
	d := resp.Header.Get("Date")
	if d == "" {
		return 0, false
	}
	t, err := http.ParseTime(d)
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}

func (c *InnerTube) retryAfterMillis(resp *http.Response) *int64 {
	if resp.StatusCode != 429 && resp.StatusCode != 503 {
		return nil
	}
	v := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if v == "" {
		return nil
	}
	allDigits := true
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		sec, err := strconv.ParseInt(v, 10, 64)
		if err != nil || sec > maxRetryAfterMs/1000+1 {
			ms := maxRetryAfterMs + 1
			return &ms
		}
		ms := sec * 1000
		return &ms
	}
	t, err := http.ParseTime(v)
	if err != nil {
		return nil
	}
	ms := t.Sub(c.now()).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	return &ms
}

func isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrSessionChanged) || errors.Is(err, ErrClosed) {
		return false
	}
	var tooLarge *ResponseTooLargeError
	if errors.As(err, &tooLarge) {
		return false
	}
	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		return false
	}
	return true
}

func (c *InnerTube) executeRequest(
	ctx context.Context,
	operation string,
	retryTransient bool,
	requireSuccess bool,
	maxAttempts int,
	initialDelay time.Duration,
	factor float64,
	call func() (*http.Response, error),
) (*http.Response, error) {
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	delay := initialDelay
	attempt := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resp, err := call()
		if err != nil {
			attempt++
			if !retryTransient || !isRetryableError(err) || attempt >= maxAttempts {
				c.logW(innerTubeTag, fmt.Sprintf("%s failed after %d attempts", operation, attempt))
				return nil, err
			}
			c.logW(innerTubeTag, fmt.Sprintf("%s failed on attempt %d/%d, retrying in %dms", operation, attempt, maxAttempts, delay.Milliseconds()))
			if err := c.retryDelay(ctx, delay); err != nil {
				return nil, err
			}
			delay = time.Duration(float64(delay) * factor)
			continue
		}
		ra := c.retryAfterMillis(resp)
		_, isTransient := transientStatusCodes[resp.StatusCode]
		retryableStatus := isTransient &&
			(resp.StatusCode != 429 || ra != nil) &&
			(ra == nil || *ra <= maxRetryAfterMs)
		if !retryTransient || !retryableStatus || attempt+1 >= maxAttempts {
			if attempt > 0 && resp.StatusCode >= 200 && resp.StatusCode < 300 {
				c.logW(innerTubeTag, fmt.Sprintf("%s succeeded on retry %d/%d", operation, attempt+1, maxAttempts))
			}
			if requireSuccess && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
				_ = resp.Body.Close()
				return nil, &HTTPStatusError{Operation: operation, StatusCode: resp.StatusCode}
			}
			return resp, nil
		}
		_ = resp.Body.Close()
		attempt++
		wait := delay
		if ra != nil {
			wait = time.Duration(*ra) * time.Millisecond
		}
		c.logW(innerTubeTag, fmt.Sprintf("%s returned HTTP %d on attempt %d/%d, retrying in %dms", operation, resp.StatusCode, attempt, maxAttempts, wait.Milliseconds()))
		if err := c.retryDelay(ctx, wait); err != nil {
			return nil, err
		}
		delay = time.Duration(float64(delay) * factor)
	}
}

func unwrapBoundErr(bCtx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if bCtx != nil {
		if cause := context.Cause(bCtx); errors.Is(cause, ErrSessionChanged) || errors.Is(cause, ErrClosed) {
			return cause
		}
	}
	return err
}

func redactTransportErr(bCtx context.Context, err error, fallbackMsg string) error {
	if err == nil {
		return nil
	}
	err = unwrapBoundErr(bCtx, err)
	if errors.Is(err, ErrSessionChanged) {
		return ErrSessionChanged
	}
	if errors.Is(err, ErrClosed) {
		return ErrClosed
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if urlErr.Err != nil {
			if errors.Is(urlErr.Err, context.Canceled) {
				return context.Canceled
			}
			if errors.Is(urlErr.Err, context.DeadlineExceeded) {
				return context.DeadlineExceeded
			}
		}
		return errors.New(fallbackMsg)
	}
	return err
}

func (c *InnerTube) executeSessionBound(
	ctx context.Context,
	operation string,
	reqSession SessionSnapshot,
	retryTransient bool,
	requireSuccess bool,
	fn func(context.Context) (*http.Response, error),
) (*http.Response, error) {
	bCtx, done, err := c.sess.beginBound(ctx, reqSession)
	if err != nil {
		return nil, err
	}
	defer done()
	resp, err := c.executeRequest(bCtx, operation, retryTransient, requireSuccess, 3, 500*time.Millisecond, 2.0, func() (*http.Response, error) {
		return fn(bCtx)
	})
	if err != nil {
		return nil, unwrapBoundErr(bCtx, err)
	}
	if err := c.sess.checkCompatible(reqSession); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

func (c *InnerTube) executeMutation(
	ctx context.Context,
	operation string,
	reqSession SessionSnapshot,
	fn func(context.Context, SessionSnapshot) (*http.Response, error),
) (*http.Response, error) {
	return c.executeSessionBound(ctx, operation, reqSession, false, false, func(bCtx context.Context) (*http.Response, error) {
		return fn(bCtx, reqSession)
	})
}

func withLanguage(client models.YouTubeClient, hl string) models.YouTubeClient {
	if strings.Contains(client.UserAgent, "{language}") {
		client.UserAgent = strings.ReplaceAll(client.UserAgent, "{language}", hl)
	}
	return client
}

func buildPlayerBody(
	client models.YouTubeClient,
	contextEnv models.Context,
	videoID string,
	signatureTimestamp *int,
	playlistID string,
	poToken string,
	encryptedHostFlags string,
	thirdParty *body.PlayerThirdParty,
) body.PlayerBody {
	var pbCtx *body.PlaybackContext
	if client.UseSignatureTimestamp || client.IsEmbedded {
		cpc := body.ContentPlaybackContext{}
		if !client.UseMusicPlayerEndpoint {
			cpc.HTML5Preference = "HTML5_PREF_WANTS"
		}
		if client.UseSignatureTimestamp {
			cpc.SignatureTimestamp = signatureTimestamp
		}
		if client.IsEmbedded {
			cpc.EncryptedHostFlags = encryptedHostFlags
		}
		pbCtx = &body.PlaybackContext{ContentPlaybackContext: cpc}
	}
	var sid *body.ServiceIntegrityDimensions
	if poToken != "" {
		sid = &body.ServiceIntegrityDimensions{PoToken: poToken}
	}
	var videoCheckOK *bool
	if !client.UseMusicPlayerEndpoint {
		t := true
		videoCheckOK = &t
	}
	return body.PlayerBody{
		Context:                    contextEnv,
		VideoID:                    videoID,
		PlaylistID:                 playlistID,
		PlaybackContext:            pbCtx,
		ThirdParty:                 thirdParty,
		ServiceIntegrityDimensions: sid,
		ContentCheckOK:             true,
		RacyCheckOK:                true,
		VideoCheckOK:               videoCheckOK,
	}
}

func (c *InnerTube) configurePlayerRequest(
	req *http.Request,
	client models.YouTubeClient,
	reqSession SessionSnapshot,
	visitorOverride string,
) (models.YouTubeClient, string, error) {
	vd := reqSession.VisitorData
	if visitorOverride != "" {
		vd = visitorOverride
	}
	reqClient := withLanguage(client, reqSession.Locale.HL)
	c.logD(innerTubeTag, fmt.Sprintf(
		"player request client=%s version=%s loginSupported=%t loginRequired=%t hasCookie=%t hasSapisid=%t hasDataSync=%t",
		reqClient.ClientName, reqClient.ClientVersion,
		reqClient.LoginSupported, reqClient.LoginRequired,
		strings.TrimSpace(reqSession.Cookie) != "",
		strings.TrimSpace(reqSession.Sapisid) != "",
		strings.TrimSpace(reqSession.DataSyncID) != "",
	))
	if err := c.configureYTClient(req, "player", reqClient, reqSession, true, vd, true); err != nil {
		return reqClient, vd, err
	}
	if client.LoginSupported && strings.TrimSpace(reqSession.Cookie) != "" {
		appendDelegatedSession(req.Header, reqSession)
	}
	req.Header.Set("User-Agent", reqClient.UserAgent)
	return reqClient, vd, nil
}

// Browse fetches an InnerTube browse endpoint.
func (c *InnerTube) Browse(ctx context.Context, client models.YouTubeClient, browseID, params, continuation string, setLogin bool) (*http.Response, error) {
	return c.BrowseWithVisitor(ctx, client, browseID, params, continuation, setLogin, "")
}

// BrowseWithVisitor behaves like Browse, sending requestVisitorData even during
// region overrides without mutating the session.
func (c *InnerTube) BrowseWithVisitor(ctx context.Context, client models.YouTubeClient, browseID, params, continuation string, setLogin bool, requestVisitorData string) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	setLoginForReq := setLogin || reqSession.UseLoginForBrowse
	vd := ""
	if requestVisitorData != "" {
		vd = utils.SanitizeVisitorData(requestVisitorData)
	} else if !reqSession.RegionOverrideActive {
		vd = reqSession.VisitorData
	}
	dataSync := ""
	if setLoginForReq {
		dataSync = reqSession.DataSyncID
	}
	doCall := func(callCtx context.Context) (*http.Response, error) {
		payload := body.BrowseBody{
			Context:      client.ToContext(reqSession.Locale, vd, dataSync),
			BrowseID:     browseID,
			Params:       params,
			Continuation: continuation,
		}
		return c.postJSONBounded(callCtx, c.postClient(client, reqSession, setLoginForReq), apiBaseWWW+"/browse", maxAPIResponseBytes, false, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "browse", client, reqSession, setLoginForReq, vd, setLoginForReq)
		})
	}
	if setLoginForReq && client.LoginSupported {
		return c.executeSessionBound(ctx, "browse", reqSession, true, true, doCall)
	}
	return c.executeRequest(ctx, "browse", true, true, 3, 500*time.Millisecond, 2.0, func() (*http.Response, error) { return doCall(ctx) })
}

// CurrentMusicVideoID resolves re-released catalogue track replacements via
// navigation/resolve_url. Returns empty string if unchanged or unknown.
func (c *InnerTube) CurrentMusicVideoID(ctx context.Context, videoID string) (string, error) {
	if !videoIDRegex.MatchString(videoID) {
		return "", nil
	}
	reqSession := c.SessionSnapshot()
	resp, err := c.executeRequest(ctx, "resolve_url", false, true, 1, 500*time.Millisecond, 2.0, func() (*http.Response, error) {
		payload := body.ResolveURLBody{
			Context: models.ClientWebRemix.ToContext(reqSession.Locale, reqSession.VisitorData, ""),
			URL:     "https://music.youtube.com/watch?v=" + videoID,
		}
		return c.postJSONBounded(ctx, c.anonymousClient, apiBaseMusic+"/navigation/resolve_url", maxResolveURLResponseBytes, false, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "navigation/resolve_url", models.ClientWebRemix, reqSession, false, reqSession.VisitorData, false)
		})
	})
	if err != nil {
		return "", err
	}
	text, err := httpx.ReadTextLimited(resp, maxResolveURLResponseBytes)
	if err != nil {
		return "", err
	}
	var parsed struct {
		Endpoint struct {
			WatchEndpoint struct {
				VideoID string `json:"videoId"`
			} `json:"watchEndpoint"`
		} `json:"endpoint"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return "", nil
	}
	resolved := parsed.Endpoint.WatchEndpoint.VideoID
	if resolved != "" && resolved != videoID && videoIDRegex.MatchString(resolved) {
		return resolved, nil
	}
	return "", nil
}

// Player fetches /youtubei/v1/player using the current session snapshot.
func (c *InnerTube) Player(ctx context.Context, client models.YouTubeClient, videoID, playlistID string, sts *int, poToken, requestVisitorData, encryptedHostFlags string) (*http.Response, error) {
	return c.PlayerWithSessionBound(ctx, client, videoID, playlistID, sts, poToken, requestVisitorData, c.SessionSnapshot(), encryptedHostFlags, true)
}

// PlayerWithSessionBound fetches /youtubei/v1/player bound to requestSession.
func (c *InnerTube) PlayerWithSessionBound(
	ctx context.Context,
	client models.YouTubeClient,
	videoID, playlistID string,
	sts *int,
	poToken, requestVisitorData string,
	reqSession SessionSnapshot,
	encryptedHostFlags string,
	retryTransient bool,
) (*http.Response, error) {
	return c.executeSessionBound(ctx, "player:"+client.ClientName, reqSession, retryTransient, true, func(bCtx context.Context) (*http.Response, error) {
		start := c.now()
		resp, err := c.postPlayer(bCtx, client, videoID, playlistID, sts, poToken, requestVisitorData, reqSession, encryptedHostFlags)
		c.logD(innerTubeTag, fmt.Sprintf("player response client=%s elapsed=%dms", client.ClientName, c.now().Sub(start).Milliseconds()))
		return resp, err
	})
}

func (c *InnerTube) postPlayer(
	ctx context.Context,
	client models.YouTubeClient,
	videoID, playlistID string,
	sts *int,
	poToken, requestVisitorData string,
	reqSession SessionSnapshot,
	encryptedHostFlags string,
) (*http.Response, error) {
	reqClient := withLanguage(client, reqSession.Locale.HL)
	vd := reqSession.VisitorData
	if requestVisitorData != "" {
		vd = requestVisitorData
	}
	dataSync := ""
	if client.LoginSupported {
		dataSync = reqSession.DataSyncID
	}
	var tp *body.PlayerThirdParty
	if client.IsEmbedded {
		tp = &body.PlayerThirdParty{EmbedURL: "https://www.youtube.com/embed/" + videoID}
	}
	payload := buildPlayerBody(reqClient, reqClient.ToContext(reqSession.Locale, vd, dataSync), videoID, sts, playlistID, poToken, encryptedHostFlags, tp)
	return c.postJSONBounded(ctx, c.postClient(client, reqSession, true), apiBaseWWW+"/player", maxAPIResponseBytes, false, payload, func(req *http.Request) error {
		_, _, err := c.configurePlayerRequest(req, client, reqSession, requestVisitorData)
		return err
	})
}

// PlayerTextWithSessionBound executes an extraction-only player call with no
// retries and X-Goog-FieldMask (automatically disabling the mask on HTTP 400).
func (c *InnerTube) PlayerTextWithSessionBound(
	ctx context.Context,
	client models.YouTubeClient,
	videoID string,
	sts *int,
	poToken string,
	reqSession SessionSnapshot,
	encryptedHostFlags string,
	maxBytes int,
	onServerTime func(epochSeconds int64),
) (string, error) {
	bCtx, done, err := c.sess.beginBound(ctx, reqSession)
	if err != nil {
		return "", err
	}
	defer done()

	start := c.now()
	masked := c.playerFieldMaskOn.Load()
	text, err := c.extractionPlayerText(bCtx, client, videoID, sts, poToken, reqSession, encryptedHostFlags, maxBytes, masked, onServerTime)
	if err != nil {
		var statusErr *HTTPStatusError
		if masked && errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusBadRequest {
			text, err = c.extractionPlayerText(bCtx, client, videoID, sts, poToken, reqSession, encryptedHostFlags, maxBytes, false, onServerTime)
			if err == nil {
				c.playerFieldMaskOn.Store(false)
				c.logW(innerTubeTag, "player field mask rejected, disabled for this instance")
			}
		}
	}
	c.logD(innerTubeTag, fmt.Sprintf("player response client=%s elapsed=%dms", client.ClientName, c.now().Sub(start).Milliseconds()))
	if err != nil {
		return "", unwrapBoundErr(bCtx, err)
	}
	if err := c.sess.checkCompatible(reqSession); err != nil {
		return "", err
	}
	return text, nil
}

func (c *InnerTube) extractionPlayerText(
	ctx context.Context,
	client models.YouTubeClient,
	videoID string,
	sts *int,
	poToken string,
	reqSession SessionSnapshot,
	encryptedHostFlags string,
	maxBytes int,
	fieldMask bool,
	onServerTime func(epochSeconds int64),
) (string, error) {
	reqClient := withLanguage(client, reqSession.Locale.HL)
	dataSync := ""
	if client.LoginSupported {
		dataSync = reqSession.DataSyncID
	}
	var tp *body.PlayerThirdParty
	if client.IsEmbedded {
		tp = &body.PlayerThirdParty{EmbedURL: "https://www.youtube.com/embed/" + videoID}
	}
	payload := buildPlayerBody(reqClient, reqClient.ToContext(reqSession.Locale, reqSession.VisitorData, dataSync), videoID, sts, "", poToken, encryptedHostFlags, tp)
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiBaseWWW+"/player", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.ContentLength = int64(len(raw))
	if _, _, err := c.configurePlayerRequest(req, client, reqSession, ""); err != nil {
		return "", err
	}
	if fieldMask {
		if client.ClientName == "TVHTML5" {
			req.Header.Set(fieldMaskHeader, PlayerResponseTVFieldMask)
		} else {
			req.Header.Set(fieldMaskHeader, PlayerResponseFieldMask)
		}
	}
	resp, err := c.doRaw(c.postClient(client, reqSession, true), req)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return "", &HTTPStatusError{Operation: "player:" + client.ClientName, StatusCode: resp.StatusCode}
	}
	if onServerTime != nil {
		if sec, ok := parseServerEpochSeconds(resp); ok {
			onServerTime(sec)
		}
	}
	unpacked, err := httpx.WrapGzipBody(resp)
	if err != nil {
		return "", err
	}
	return httpx.ReadTextLimited(unpacked, maxBytes)
}

// PlayerWithTVBearerSessionBound sends a single cookie-free bearer-authenticated
// TV player request without redirects or retries.
func (c *InnerTube) PlayerWithTVBearerSessionBound(
	ctx context.Context,
	client models.YouTubeClient,
	videoID string,
	sts *int,
	reqSession SessionSnapshot,
	bearerToken string,
	onServerTime func(epochSeconds int64),
) (string, bool, error) {
	if len(bearerToken) == 0 || len(bearerToken) > 4096 || !allPrintableHeaderSafe(bearerToken) {
		return "", false, errors.New("TV bearer credential is not header-safe")
	}
	bCtx, done, err := c.sess.beginBound(ctx, reqSession)
	if err != nil {
		return "", false, err
	}
	defer done()
	tCtx, cancel := context.WithTimeout(bCtx, tvBearerTimeout)
	defer cancel()

	reqClient := withLanguage(client, reqSession.Locale.HL)
	payload := buildPlayerBody(reqClient, reqClient.ToContext(reqSession.Locale, reqSession.VisitorData, ""), videoID, sts, "", "", "", nil)
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", false, err
	}
	req, err := http.NewRequestWithContext(tCtx, http.MethodPost, tvBearerPlayerEndpoint+"?prettyPrint=false", bytes.NewReader(raw))
	if err != nil {
		return "", false, err
	}
	req.ContentLength = int64(len(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", reqClient.UserAgent)
	req.Header.Set("X-Goog-Api-Format-Version", "1")
	req.Header.Set("X-YouTube-Client-Name", reqClient.ClientID)
	req.Header.Set("X-YouTube-Client-Version", reqClient.ClientVersion)
	req.Header.Set("Origin", originWWW)
	req.Header.Set("X-Origin", originWWW)
	req.Header.Set("Referer", refererWWW)
	req.Header.Set("Accept-Language", reqSession.Locale.AcceptLanguageHeader())
	if strings.TrimSpace(reqSession.VisitorData) != "" {
		req.Header.Set("X-Goog-Visitor-Id", reqSession.VisitorData)
	}
	req.Header.Set("Authorization", "Bearer "+bearerToken)

	dc, err := c.NoRedirectClient()
	if err != nil {
		return "", false, err
	}
	resp, err := c.doRaw(dc, req)
	if err != nil {
		return "", false, redactTransportErr(bCtx, err, "TV bearer player request failed")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return "", false, nil
	}
	if onServerTime != nil {
		if sec, ok := parseServerEpochSeconds(resp); ok {
			onServerTime(sec)
		}
	}
	unpacked, err := httpx.WrapGzipBody(resp)
	if err != nil {
		return "", false, err
	}
	text, err := httpx.ReadTextLimited(unpacked, maxTVBearerResponseBytes)
	if err != nil {
		return "", false, err
	}
	if err := c.sess.checkCompatible(reqSession); err != nil {
		return "", false, err
	}
	return text, true, nil
}

func allPrintableHeaderSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7E {
			return false
		}
	}
	return true
}

// MediaContentLength probes a GoogleVideo URL with HEAD on the isolated
// no-redirect client, forwarding only allowlisted headers.
func (c *InnerTube) MediaContentLength(ctx context.Context, rawURL string, requestHeaders map[string]string) (*int64, error) {
	mediaURL, err := validatedMediaURL(rawURL)
	if err != nil {
		return nil, nil
	}
	dc, err := c.NoRedirectClient()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, mediaURL.String(), nil)
	if err != nil {
		return nil, nil
	}
	req.Header.Set("Accept-Encoding", "identity")
	for k, v := range requestHeaders {
		if _, ok := mediaRequestHeaders[strings.ToLower(k)]; ok {
			req.Header.Set(k, v)
		}
	}
	resp, err := dc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if resp.ContentLength > 0 {
			v := resp.ContentLength
			return &v, nil
		}
		if rawLen := strings.TrimSpace(resp.Header.Get("Content-Length")); rawLen != "" {
			if n, pErr := strconv.ParseInt(rawLen, 10, 64); pErr == nil && n > 0 {
				return &n, nil
			}
		}
	}
	return nil, nil
}

func validatedMediaURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	isHost := host == "googlevideo.com" || strings.HasSuffix(host, ".googlevideo.com")
	if strings.ToLower(u.Scheme) != "https" || (port != "" && port != "443") || !isHost || u.EscapedPath() != "/videoplayback" || u.User != nil {
		return nil, errors.New("media URL must use an approved Google Video HTTPS endpoint")
	}
	return u, nil
}

func validatedStatsURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	_, okHost := statsHosts[host]
	_, okPath := statsPaths[u.EscapedPath()]
	if strings.ToLower(u.Scheme) != "https" || (port != "" && port != "443") || !okHost || !okPath || u.User != nil {
		return nil, errors.New("playback statistics URL must use an approved YouTube HTTPS endpoint")
	}
	return u, nil
}

func validatedUploadURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	p := u.EscapedPath()
	for _, rawSeg := range strings.Split(p, "/") {
		seg, err := url.PathUnescape(rawSeg)
		if err != nil || seg == "." || seg == ".." {
			return nil, errors.New("upload session URL must use the approved YouTube HTTPS endpoint")
		}
	}
	if strings.ToLower(u.Scheme) != "https" || (port != "" && port != "443") || host != "upload.youtube.com" ||
		(p != "/" && !strings.HasPrefix(p, "/upload/")) || u.User != nil {
		return nil, errors.New("upload session URL must use the approved YouTube HTTPS endpoint")
	}
	return u, nil
}

// Next fetches /youtubei/v1/next.
func (c *InnerTube) Next(ctx context.Context, client models.YouTubeClient, videoID, playlistID, playlistSetVideoID string, index *int, params, continuation, requestVisitorData string) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	setLoginForReq := reqSession.UseLoginForBrowse
	vd := reqSession.VisitorData
	if requestVisitorData != "" {
		vd = utils.SanitizeVisitorData(requestVisitorData)
	}
	dataSync := ""
	if setLoginForReq {
		dataSync = reqSession.DataSyncID
	}
	doCall := func(callCtx context.Context) (*http.Response, error) {
		payload := body.NextBody{
			Context:            client.ToContext(reqSession.Locale, vd, dataSync),
			VideoID:            videoID,
			PlaylistID:         playlistID,
			PlaylistSetVideoID: playlistSetVideoID,
			Index:              index,
			Params:             params,
			Continuation:       continuation,
			ContentCheckOK:     true,
			RacyCheckOK:        true,
		}
		return c.postJSONBounded(callCtx, c.postClient(client, reqSession, setLoginForReq), apiBaseWWW+"/next", maxAPIResponseBytes, false, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "next", client, reqSession, setLoginForReq, vd, setLoginForReq)
		})
	}
	if setLoginForReq && client.LoginSupported {
		return c.executeSessionBound(ctx, "next", reqSession, true, true, doCall)
	}
	return c.executeRequest(ctx, "next", true, true, 3, 500*time.Millisecond, 2.0, func() (*http.Response, error) { return doCall(ctx) })
}

// RegisterPlayback pings a playback statistics URL without following redirects.
func (c *InnerTube) RegisterPlayback(ctx context.Context, client models.YouTubeClient, rawURL, cpn, playlistID, currentMediaTime string, final *bool, format *int) (*http.Response, error) {
	return c.RegisterPlaybackWithSession(ctx, client, rawURL, cpn, playlistID, c.SessionSnapshot(), currentMediaTime, final, format)
}

func (c *InnerTube) RegisterPlaybackWithSession(ctx context.Context, client models.YouTubeClient, rawURL, cpn, playlistID string, reqSession SessionSnapshot, currentMediaTime string, final *bool, format *int) (*http.Response, error) {
	return c.registerStats(ctx, "registerPlayback", client, rawURL, cpn, reqSession, playlistID, "", "", currentMediaTime, "", final, format)
}

func (c *InnerTube) RegisterWatchtimeWithSession(ctx context.Context, client models.YouTubeClient, rawURL, cpn, startTimes, endTimes, currentMediaTime, realTime string, final bool, format *int, reqSession SessionSnapshot) (*http.Response, error) {
	return c.registerStats(ctx, "registerWatchtime", client, rawURL, cpn, reqSession, "", startTimes, endTimes, currentMediaTime, realTime, &final, format)
}

func (c *InnerTube) registerStats(
	ctx context.Context,
	operation string,
	client models.YouTubeClient,
	rawURL, cpn string,
	reqSession SessionSnapshot,
	playlistID, startTimes, endTimes, currentMediaTime, realTime string,
	final *bool,
	format *int,
) (*http.Response, error) {
	statsURL, err := validatedStatsURL(rawURL)
	if err != nil {
		return nil, err
	}
	origin := originWWW
	ref := refererWWW
	if client.ClientName == "WEB_REMIX" {
		origin = originMusic
		ref = refererMusic
	}
	q := statsURL.Query()
	q.Set("prettyPrint", "false")
	q.Set("ver", "2")
	q.Set("c", client.ClientName)
	q.Set("cpn", cpn)
	if startTimes != "" {
		q.Set("st", startTimes)
	}
	if endTimes != "" {
		q.Set("et", endTimes)
	}
	if currentMediaTime != "" {
		q.Set("cmt", currentMediaTime)
	}
	if realTime != "" {
		q.Set("rt", realTime)
	}
	if final != nil {
		if *final {
			q.Set("final", "1")
		} else {
			q.Set("final", "0")
		}
	}
	if format != nil {
		q.Set("fmt", strconv.Itoa(*format))
	}
	if playlistID != "" {
		q.Set("list", playlistID)
	}
	statsURL.RawQuery = q.Encode()

	return c.executeSessionBound(ctx, operation, reqSession, false, false, func(bCtx context.Context) (*http.Response, error) {
		dc, err := c.NoRedirectClient()
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(bCtx, http.MethodGet, statsURL.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", client.UserAgent)
		req.Header.Set("X-Goog-Api-Format-Version", "1")
		req.Header.Set("X-YouTube-Client-Name", client.ClientID)
		req.Header.Set("X-YouTube-Client-Version", client.ClientVersion)
		req.Header.Set("Origin", origin)
		req.Header.Set("X-Origin", origin)
		req.Header.Set("Referer", ref)
		req.Header.Set("Accept-Language", reqSession.Locale.AcceptLanguageHeader())
		req.Header.Set("Cache-Control", "no-cache")
		req.Header.Set("Content-Type", "application/json")
		if reqSession.VisitorData != "" {
			req.Header.Set("X-Goog-Visitor-Id", reqSession.VisitorData)
		}
		if client.LoginSupported && reqSession.Cookie != "" {
			req.Header.Set("Cookie", reqSession.Cookie)
			req.Header.Set("X-Goog-AuthUser", reqSession.AuthUser)
			appendDelegatedSession(req.Header, reqSession)
			if strings.TrimSpace(reqSession.Sapisid) != "" {
				if auth := c.sapisidAuthHeader(origin, reqSession.Sapisid); auth != "" {
					req.Header.Set("Authorization", auth)
				}
			}
		}
		resp, err := c.doRaw(dc, req)
		if err != nil {
			return nil, redactTransportErr(bCtx, err, operation+" request failed")
		}
		return c.boundResponse(resp, maxStatsResponseBytes, true)
	})
}

// Search queries /youtubei/v1/search (setLogin defaults to true when nil).
func (c *InnerTube) Search(ctx context.Context, client models.YouTubeClient, query, params, continuation string, setLogin *bool) (*http.Response, error) {
	return c.SearchWithVisitor(ctx, client, query, params, continuation, setLogin, "")
}

func (c *InnerTube) SearchWithVisitor(ctx context.Context, client models.YouTubeClient, query, params, continuation string, setLogin *bool, requestVisitorData string) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	setLoginForReq := true
	if setLogin != nil {
		setLoginForReq = *setLogin
	}
	vd := ""
	if requestVisitorData != "" {
		vd = utils.SanitizeVisitorData(requestVisitorData)
	} else if !reqSession.RegionOverrideActive {
		vd = reqSession.VisitorData
	}
	dataSync := ""
	if setLoginForReq {
		dataSync = reqSession.DataSyncID
	}
	doCall := func(callCtx context.Context) (*http.Response, error) {
		payload := body.SearchBody{
			Context: client.ToContext(reqSession.Locale, vd, dataSync),
			Query:   query,
			Params:  params,
		}
		return c.postJSONBounded(callCtx, c.postClient(client, reqSession, setLoginForReq), apiBaseWWW+"/search", maxAPIResponseBytes, false, payload, func(req *http.Request) error {
			if err := c.configureYTClient(req, "search", client, reqSession, setLoginForReq, vd, setLoginForReq); err != nil {
				return err
			}
			if continuation != "" {
				q := req.URL.Query()
				q.Set("continuation", continuation)
				q.Set("ctoken", continuation)
				req.URL.RawQuery = q.Encode()
			}
			return nil
		})
	}
	if setLoginForReq && client.LoginSupported {
		return c.executeSessionBound(ctx, "search", reqSession, true, true, doCall)
	}
	return c.executeRequest(ctx, "search", true, true, 3, 500*time.Millisecond, 2.0, func() (*http.Response, error) { return doCall(ctx) })
}

func (c *InnerTube) GetSearchSuggestions(ctx context.Context, client models.YouTubeClient, input string, setLogin bool) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	dataSync := ""
	if setLogin {
		dataSync = reqSession.DataSyncID
	}
	doCall := func(callCtx context.Context) (*http.Response, error) {
		payload := body.GetSearchSuggestionsBody{
			Context: client.ToContext(reqSession.Locale, reqSession.VisitorData, dataSync),
			Input:   input,
		}
		return c.postJSONBounded(callCtx, c.postClient(client, reqSession, setLogin), apiBaseWWW+"/music/get_search_suggestions", maxAPIResponseBytes, false, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "music/get_search_suggestions", client, reqSession, setLogin, reqSession.VisitorData, setLogin)
		})
	}
	if setLogin && client.LoginSupported {
		return c.executeSessionBound(ctx, "getSearchSuggestions", reqSession, true, true, doCall)
	}
	return c.executeRequest(ctx, "getSearchSuggestions", true, true, 3, 500*time.Millisecond, 2.0, func() (*http.Response, error) { return doCall(ctx) })
}

func (c *InnerTube) Feedback(ctx context.Context, client models.YouTubeClient, tokens []string) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	return c.executeMutation(ctx, "feedback", reqSession, func(bCtx context.Context, s SessionSnapshot) (*http.Response, error) {
		payload := body.FeedbackBody{
			Context:        client.ToContext(s.Locale, s.VisitorData, s.DataSyncID),
			FeedbackTokens: tokens,
		}
		return c.postJSONBounded(bCtx, c.postClient(client, s, true), apiBaseWWW+"/feedback", maxAPIResponseBytes, true, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "feedback", client, s, true, s.VisitorData, true)
		})
	})
}

func (c *InnerTube) GetQueue(ctx context.Context, client models.YouTubeClient, videoIDs []string, playlistID string) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	setLoginForReq := reqSession.UseLoginForBrowse
	dataSync := ""
	if setLoginForReq {
		dataSync = reqSession.DataSyncID
	}
	doCall := func(callCtx context.Context) (*http.Response, error) {
		payload := body.GetQueueBody{
			Context:    client.ToContext(reqSession.Locale, reqSession.VisitorData, dataSync),
			VideoIDs:   videoIDs,
			PlaylistID: playlistID,
		}
		return c.postJSONBounded(callCtx, c.postClient(client, reqSession, setLoginForReq), apiBaseWWW+"/music/get_queue", maxAPIResponseBytes, false, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "music/get_queue", client, reqSession, setLoginForReq, reqSession.VisitorData, setLoginForReq)
		})
	}
	if setLoginForReq && client.LoginSupported {
		return c.executeSessionBound(ctx, "getQueue", reqSession, true, true, doCall)
	}
	return c.executeRequest(ctx, "getQueue", true, true, 3, 500*time.Millisecond, 2.0, func() (*http.Response, error) { return doCall(ctx) })
}

func (c *InnerTube) GetTranscript(ctx context.Context, client models.YouTubeClient, videoID string) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	return c.executeRequest(ctx, "getTranscript", true, true, 3, 500*time.Millisecond, 2.0, func() (*http.Response, error) {
		params := base64.StdEncoding.EncodeToString([]byte("\n\x0b" + videoID))
		payload := body.GetTranscriptBody{
			Context: client.ToContext(reqSession.Locale, "", ""),
			Params:  params,
		}
		endpoint := apiBaseMusic + "/get_transcript?key=" + url.QueryEscape(transcriptAPIKey)
		return c.postJSONBounded(ctx, c.anonymousClient, endpoint, maxAPIResponseBytes, false, payload, nil)
	})
}

func (c *InnerTube) GetTranscriptText(ctx context.Context, client models.YouTubeClient, videoID string, maxBytes int) (string, error) {
	reqSession := c.SessionSnapshot()
	resp, err := c.executeRequest(ctx, "getTranscript", true, true, 3, 500*time.Millisecond, 2.0, func() (*http.Response, error) {
		params := base64.StdEncoding.EncodeToString([]byte("\n\x0b" + videoID))
		payload := body.GetTranscriptBody{
			Context: client.ToContext(reqSession.Locale, "", ""),
			Params:  params,
		}
		endpoint := apiBaseMusic + "/get_transcript?key=" + url.QueryEscape(transcriptAPIKey)
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.ContentLength = int64(len(raw))
		req.Header.Set("Content-Type", "application/json")
		return c.doRaw(c.anonymousClient, req)
	})
	if err != nil {
		return "", err
	}
	unpacked, err := httpx.WrapGzipBody(resp)
	if err != nil {
		return "", err
	}
	return httpx.ReadTextLimited(unpacked, maxBytes)
}

func (c *InnerTube) AccountMenu(ctx context.Context, client models.YouTubeClient) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	return c.executeSessionBound(ctx, "accountMenu", reqSession, true, false, func(bCtx context.Context) (*http.Response, error) {
		payload := body.AccountMenuBody{
			Context: client.ToContext(reqSession.Locale, reqSession.VisitorData, reqSession.DataSyncID),
		}
		return c.postJSONBounded(bCtx, c.postClient(client, reqSession, true), apiBaseWWW+"/account/account_menu", maxAPIResponseBytes, true, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "account/account_menu", client, reqSession, true, reqSession.VisitorData, true)
		})
	})
}

func (c *InnerTube) AccountsList(ctx context.Context, client models.YouTubeClient) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	return c.executeSessionBound(ctx, "accountsList", reqSession, true, false, func(bCtx context.Context) (*http.Response, error) {
		payload := body.AccountsListBody{
			Context:          client.ToContext(reqSession.Locale, reqSession.VisitorData, ""),
			RequestType:      "ACCOUNTS_LIST_REQUEST_TYPE_CHANNEL_SWITCHER",
			CallCircumstance: "SWITCHING_USERS_FULL",
		}
		return c.postJSONBounded(bCtx, c.postClient(client, reqSession, true), apiBaseWWW+"/account/accounts_list", maxAPIResponseBytes, true, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "account/accounts_list", client, reqSession, true, reqSession.VisitorData, true)
		})
	})
}

type progressReader struct {
	r        io.Reader
	total    int64
	sent     int64
	callback func(float32)
}

func (p *progressReader) Read(buf []byte) (int, error) {
	n, err := p.r.Read(buf)
	if n > 0 && p.callback != nil && p.total > 0 {
		p.sent += int64(n)
		p.callback(float32(p.sent) / float32(p.total))
	}
	return n, err
}

// UploadSong uploads audio bytes to YouTube Music using the 2-step resumable upload protocol.
func (c *InnerTube) UploadSong(ctx context.Context, fileName string, data []byte, onProgress func(float32)) (*http.Response, error) {
	return c.UploadSongStream(ctx, fileName, int64(len(data)), onProgress, func() io.Reader {
		return bytes.NewReader(data)
	})
}

// UploadSongStream streams a known-length audio upload (< 300 MiB) without
// materializing the file in memory.
func (c *InnerTube) UploadSongStream(ctx context.Context, fileName string, contentLength int64, onProgress func(float32), openContent func() io.Reader) (*http.Response, error) {
	if contentLength <= 0 {
		return nil, errors.New("upload content must not be empty")
	}
	if contentLength >= maxUploadBytes {
		return nil, errors.New("upload content must be smaller than 300 MiB")
	}
	reqSession := c.SessionSnapshot()
	bCtx, done, err := c.sess.beginBound(ctx, reqSession)
	if err != nil {
		return nil, err
	}
	defer done()

	startURL := "https://upload.youtube.com/upload/usermusic/http?authuser=" + url.QueryEscape(reqSession.AuthUser)
	formBody := url.Values{"filename": {fileName}}.Encode()
	startResp, err := c.executeRequest(bCtx, "uploadSong:start", false, false, 1, 0, 1.0, func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(bCtx, http.MethodPost, startURL, strings.NewReader(formBody))
		if err != nil {
			return nil, err
		}
		req.ContentLength = int64(len(formBody))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		c.applyUploadAuthHeaders(req, reqSession)
		req.Header.Set("X-Goog-Upload-Command", "start")
		req.Header.Set("X-Goog-Upload-Header-Content-Length", strconv.FormatInt(contentLength, 10))
		req.Header.Set("X-Goog-Upload-Protocol", "resumable")
		resp, err := c.doRaw(c.postClient(models.ClientWebRemix, reqSession, true), req)
		if err != nil {
			return nil, redactTransportErr(bCtx, err, "upload session start failed")
		}
		return c.boundResponse(resp, maxUploadStartRespBytes, true)
	})
	if err != nil {
		return nil, unwrapBoundErr(bCtx, err)
	}
	uploadURLStr := startResp.Header.Get("X-Goog-Upload-URL")
	_, _ = httpx.ReadTextLimited(startResp, maxUploadStartRespBytes)
	if startResp.StatusCode < 200 || startResp.StatusCode >= 300 {
		return nil, fmt.Errorf("upload session start failed with HTTP %d", startResp.StatusCode)
	}
	if uploadURLStr == "" {
		return nil, errors.New("missing upload session URL")
	}
	uploadURL, err := validatedUploadURL(uploadURLStr)
	if err != nil {
		return nil, err
	}

	fCtx, cancel := context.WithTimeout(bCtx, 600*time.Second)
	defer cancel()
	resp, err := c.executeRequest(fCtx, "uploadSong:finalize", false, false, 1, 0, 1.0, func() (*http.Response, error) {
		reader := openContent()
		if onProgress != nil {
			reader = &progressReader{r: reader, total: contentLength, callback: onProgress}
		}
		req, err := http.NewRequestWithContext(fCtx, http.MethodPost, uploadURL.String(), reader)
		if err != nil {
			return nil, err
		}
		req.ContentLength = contentLength
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		c.applyUploadAuthHeaders(req, reqSession)
		req.Header.Set("X-Goog-Upload-Command", "upload, finalize")
		req.Header.Set("X-Goog-Upload-Offset", "0")
		resp, err := c.doRaw(c.postClient(models.ClientWebRemix, reqSession, true), req)
		if err != nil {
			return nil, redactTransportErr(bCtx, err, "upload finalize request failed")
		}
		return c.boundResponse(resp, maxUploadStartRespBytes, true)
	})
	if err != nil {
		return nil, unwrapBoundErr(bCtx, err)
	}
	if err := c.sess.checkCompatible(reqSession); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

func (c *InnerTube) likeAction(ctx context.Context, op, path string, client models.YouTubeClient, target body.LikeTarget, reqSession SessionSnapshot) (*http.Response, error) {
	return c.executeMutation(ctx, op, reqSession, func(bCtx context.Context, s SessionSnapshot) (*http.Response, error) {
		payload := body.LikeBody{
			Context: client.ToContext(s.Locale, s.VisitorData, s.DataSyncID),
			Target:  target,
		}
		return c.postJSONBounded(bCtx, c.postClient(client, s, true), apiBaseWWW+"/"+path, maxAPIResponseBytes, true, payload, func(req *http.Request) error {
			return c.configureYTClient(req, path, client, s, true, s.VisitorData, true)
		})
	})
}

func (c *InnerTube) LikeVideo(ctx context.Context, client models.YouTubeClient, videoID string) (*http.Response, error) {
	return c.LikeVideoWithSession(ctx, client, videoID, c.SessionSnapshot())
}
func (c *InnerTube) LikeVideoWithSession(ctx context.Context, client models.YouTubeClient, videoID string, reqSession SessionSnapshot) (*http.Response, error) {
	return c.likeAction(ctx, "likeVideo", "like/like", client, body.VideoLikeTarget(videoID), reqSession)
}

func (c *InnerTube) UnlikeVideo(ctx context.Context, client models.YouTubeClient, videoID string) (*http.Response, error) {
	return c.UnlikeVideoWithSession(ctx, client, videoID, c.SessionSnapshot())
}
func (c *InnerTube) UnlikeVideoWithSession(ctx context.Context, client models.YouTubeClient, videoID string, reqSession SessionSnapshot) (*http.Response, error) {
	return c.likeAction(ctx, "unlikeVideo", "like/removelike", client, body.VideoLikeTarget(videoID), reqSession)
}

func (c *InnerTube) DislikeVideo(ctx context.Context, client models.YouTubeClient, videoID string) (*http.Response, error) {
	return c.DislikeVideoWithSession(ctx, client, videoID, c.SessionSnapshot())
}
func (c *InnerTube) DislikeVideoWithSession(ctx context.Context, client models.YouTubeClient, videoID string, reqSession SessionSnapshot) (*http.Response, error) {
	return c.likeAction(ctx, "dislikeVideo", "like/dislike", client, body.VideoLikeTarget(videoID), reqSession)
}

func (c *InnerTube) LikePlaylist(ctx context.Context, client models.YouTubeClient, playlistID string) (*http.Response, error) {
	return c.likeAction(ctx, "likePlaylist", "like/like", client, body.PlaylistLikeTarget(playlistID), c.SessionSnapshot())
}

func (c *InnerTube) UnlikePlaylist(ctx context.Context, client models.YouTubeClient, playlistID string) (*http.Response, error) {
	return c.UnlikePlaylistWithSession(ctx, client, playlistID, c.SessionSnapshot())
}
func (c *InnerTube) UnlikePlaylistWithSession(ctx context.Context, client models.YouTubeClient, playlistID string, reqSession SessionSnapshot) (*http.Response, error) {
	return c.likeAction(ctx, "unlikePlaylist", "like/removelike", client, body.PlaylistLikeTarget(playlistID), reqSession)
}

func (c *InnerTube) commentMutation(ctx context.Context, op, path string, client models.YouTubeClient, reqSession SessionSnapshot, build func(SessionSnapshot) any) (*http.Response, error) {
	return c.executeMutation(ctx, op, reqSession, func(bCtx context.Context, s SessionSnapshot) (*http.Response, error) {
		return c.postJSONBounded(bCtx, c.postClient(client, s, true), apiBaseWWW+"/"+path, maxAPIResponseBytes, true, build(s), func(req *http.Request) error {
			if err := c.configureYTClient(req, path, client, s, true, s.VisitorData, true); err != nil {
				return err
			}
			if client.LoginSupported && strings.TrimSpace(s.Cookie) != "" {
				appendDelegatedSession(req.Header, s)
			}
			return nil
		})
	})
}

func (c *InnerTube) PerformCommentAction(ctx context.Context, client models.YouTubeClient, action string) (*http.Response, error) {
	return c.PerformCommentActionWithSession(ctx, client, action, c.SessionSnapshot())
}
func (c *InnerTube) PerformCommentActionWithSession(ctx context.Context, client models.YouTubeClient, action string, reqSession SessionSnapshot) (*http.Response, error) {
	return c.commentMutation(ctx, "performCommentAction", "comment/perform_comment_action", client, reqSession, func(s SessionSnapshot) any {
		return body.PerformCommentActionBody{
			Context: client.ToContext(s.Locale, s.VisitorData, s.DataSyncID),
			Actions: []string{action},
		}
	})
}

func (c *InnerTube) CreateComment(ctx context.Context, client models.YouTubeClient, videoID, commentText string) (*http.Response, error) {
	return c.CreateCommentWithSession(ctx, client, videoID, commentText, c.SessionSnapshot())
}
func (c *InnerTube) CreateCommentWithSession(ctx context.Context, client models.YouTubeClient, videoID, commentText string, reqSession SessionSnapshot) (*http.Response, error) {
	if !videoIDRegex.MatchString(videoID) {
		return nil, errors.New("invalid video ID")
	}
	params, err := EncodeCreateCommentParams(videoID)
	if err != nil {
		return nil, err
	}
	return c.commentMutation(ctx, "createComment", "comment/create_comment", client, reqSession, func(s SessionSnapshot) any {
		return body.CreateCommentBody{
			Context:             client.ToContext(s.Locale, s.VisitorData, s.DataSyncID),
			CommentText:         commentText,
			CreateCommentParams: params,
		}
	})
}

func (c *InnerTube) CreateCommentReply(ctx context.Context, client models.YouTubeClient, createReplyParams, commentText string) (*http.Response, error) {
	return c.CreateCommentReplyWithSession(ctx, client, createReplyParams, commentText, c.SessionSnapshot())
}
func (c *InnerTube) CreateCommentReplyWithSession(ctx context.Context, client models.YouTubeClient, createReplyParams, commentText string, reqSession SessionSnapshot) (*http.Response, error) {
	return c.commentMutation(ctx, "createCommentReply", "comment/create_comment_reply", client, reqSession, func(s SessionSnapshot) any {
		return body.CreateCommentReplyBody{
			Context:           client.ToContext(s.Locale, s.VisitorData, s.DataSyncID),
			CommentText:       commentText,
			CreateReplyParams: createReplyParams,
		}
	})
}

// EncodeCreateCommentParams encodes videoId as protobuf field 2 (tag 0x12),
// base64url without padding, then RFC 3986 query-encodes it.
func EncodeCreateCommentParams(videoID string) (string, error) {
	if strings.TrimSpace(videoID) == "" {
		return "", errors.New("videoId must not be blank")
	}
	vb := []byte(videoID)
	msg := make([]byte, 0, 1+5+len(vb))
	msg = append(msg, 0x12)
	rem := len(vb)
	for {
		b := byte(rem & 0x7F)
		rem >>= 7
		if rem != 0 {
			b |= 0x80
		}
		msg = append(msg, b)
		if rem == 0 {
			break
		}
	}
	msg = append(msg, vb...)
	return utils.EncodeQueryComponent(base64.RawURLEncoding.EncodeToString(msg)), nil
}

func (c *InnerTube) SubscribeChannel(ctx context.Context, client models.YouTubeClient, channelID, params string) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	return c.executeMutation(ctx, "subscribeChannel", reqSession, func(bCtx context.Context, s SessionSnapshot) (*http.Response, error) {
		payload := body.SubscribeBody{
			Context:    client.ToContext(s.Locale, s.VisitorData, s.DataSyncID),
			ChannelIDs: []string{channelID},
			Params:     params,
		}
		return c.postJSONBounded(bCtx, c.postClient(client, s, true), apiBaseWWW+"/subscription/subscribe", maxAPIResponseBytes, true, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "subscription/subscribe", client, s, true, s.VisitorData, true)
		})
	})
}

func (c *InnerTube) UnsubscribeChannel(ctx context.Context, client models.YouTubeClient, channelID, params string) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	return c.executeMutation(ctx, "unsubscribeChannel", reqSession, func(bCtx context.Context, s SessionSnapshot) (*http.Response, error) {
		payload := body.SubscribeBody{
			Context:    client.ToContext(s.Locale, s.VisitorData, s.DataSyncID),
			ChannelIDs: []string{channelID},
			Params:     params,
		}
		return c.postJSONBounded(bCtx, c.postClient(client, s, true), apiBaseWWW+"/subscription/unsubscribe", maxAPIResponseBytes, true, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "subscription/unsubscribe", client, s, true, s.VisitorData, true)
		})
	})
}

func (c *InnerTube) editPlaylist(ctx context.Context, op string, client models.YouTubeClient, reqSession SessionSnapshot, playlistID string, actions []map[string]any) (*http.Response, error) {
	return c.executeMutation(ctx, op, reqSession, func(bCtx context.Context, s SessionSnapshot) (*http.Response, error) {
		payload := body.EditPlaylistBody{
			Context:    client.ToContext(s.Locale, s.VisitorData, s.DataSyncID),
			PlaylistID: strings.TrimPrefix(playlistID, "VL"),
			Actions:    actions,
		}
		return c.postJSONBounded(bCtx, c.postClient(client, s, true), apiBaseWWW+"/browse/edit_playlist", maxAPIResponseBytes, true, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "browse/edit_playlist", client, s, true, s.VisitorData, true)
		})
	})
}

func (c *InnerTube) AddToPlaylist(ctx context.Context, client models.YouTubeClient, playlistID string, videoIDs ...string) (*http.Response, error) {
	if len(videoIDs) == 0 {
		return nil, errors.New("video IDs must not be empty")
	}
	actions := make([]map[string]any, len(videoIDs))
	for i, id := range videoIDs {
		actions[i] = body.AddVideoAction(id)
	}
	return c.editPlaylist(ctx, "addToPlaylist", client, c.SessionSnapshot(), playlistID, actions)
}

func (c *InnerTube) AddPlaylistToPlaylist(ctx context.Context, client models.YouTubeClient, playlistID, addedPlaylistID string) (*http.Response, error) {
	return c.editPlaylist(ctx, "addPlaylistToPlaylist", client, c.SessionSnapshot(), playlistID, []map[string]any{
		body.AddPlaylistAction(strings.TrimPrefix(addedPlaylistID, "VL")),
	})
}

func (c *InnerTube) MovePlaylistSong(ctx context.Context, client models.YouTubeClient, playlistID, setVideoID string, successorSetVideoID *string) (*http.Response, error) {
	return c.editPlaylist(ctx, "movePlaylistSong", client, c.SessionSnapshot(), playlistID, []map[string]any{
		body.MoveVideoAction(setVideoID, successorSetVideoID),
	})
}

func (c *InnerTube) RemovePlaylistSong(ctx context.Context, client models.YouTubeClient, playlistID, setVideoID, videoID string) (*http.Response, error) {
	return c.editPlaylist(ctx, "removePlaylistSong", client, c.SessionSnapshot(), playlistID, []map[string]any{
		body.RemoveVideoAction(setVideoID, videoID),
	})
}

// PlaylistSongRef identifies one playlist item to remove.
type PlaylistSongRef struct {
	SetVideoID string
	VideoID    string
}

func (c *InnerTube) RemovePlaylistSongs(ctx context.Context, client models.YouTubeClient, playlistID string, songs []PlaylistSongRef) (*http.Response, error) {
	actions := make([]map[string]any, len(songs))
	for i, s := range songs {
		actions[i] = body.RemoveVideoAction(s.SetVideoID, s.VideoID)
	}
	return c.editPlaylist(ctx, "removePlaylistSongs", client, c.SessionSnapshot(), playlistID, actions)
}

func (c *InnerTube) CreatePlaylist(ctx context.Context, client models.YouTubeClient, title string) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	return c.executeMutation(ctx, "createPlaylist", reqSession, func(bCtx context.Context, s SessionSnapshot) (*http.Response, error) {
		payload := body.CreatePlaylistBody{
			Context:       client.ToContext(s.Locale, s.VisitorData, s.DataSyncID),
			Title:         title,
			PrivacyStatus: "PRIVATE",
		}
		return c.postJSONBounded(bCtx, c.postClient(client, s, true), apiBaseWWW+"/playlist/create", maxAPIResponseBytes, true, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "playlist/create", client, s, true, s.VisitorData, true)
		})
	})
}

func (c *InnerTube) RenamePlaylist(ctx context.Context, client models.YouTubeClient, playlistID, title string) (*http.Response, error) {
	return c.editPlaylist(ctx, "renamePlaylist", client, c.SessionSnapshot(), playlistID, []map[string]any{
		body.RenamePlaylistAction(title),
	})
}

func (c *InnerTube) SetPlaylistDescription(ctx context.Context, client models.YouTubeClient, playlistID, description string) (*http.Response, error) {
	return c.editPlaylist(ctx, "setPlaylistDescription", client, c.SessionSnapshot(), playlistID, []map[string]any{
		body.SetPlaylistDescriptionAction(description),
	})
}

func (c *InnerTube) SetPlaylistThumbnail(ctx context.Context, client models.YouTubeClient, playlistID string, image []byte) (*http.Response, error) {
	if len(image) == 0 {
		return nil, errors.New("playlist thumbnail must not be empty")
	}
	reqSession := c.SessionSnapshot()
	const thumbURL = originMusic + "/playlist_image_upload/playlist_custom_thumbnail"

	startResp, err := c.executeMutation(ctx, "setPlaylistThumbnail:start", reqSession, func(bCtx context.Context, s SessionSnapshot) (*http.Response, error) {
		req, err := http.NewRequestWithContext(bCtx, http.MethodPost, thumbURL, nil)
		if err != nil {
			return nil, err
		}
		c.applyUploadAuthHeaders(req, s)
		req.Header.Set("X-Goog-Upload-Command", "start")
		req.Header.Set("X-Goog-Upload-Protocol", "resumable")
		req.Header.Set("X-Goog-Upload-Header-Content-Length", strconv.Itoa(len(image)))
		resp, err := c.doRaw(c.postClient(models.ClientWebRemix, s, true), req)
		if err != nil {
			return nil, redactTransportErr(bCtx, err, "playlist thumbnail upload start failed")
		}
		return c.boundResponse(resp, maxImageUploadRespBytes, true)
	})
	if err != nil {
		return nil, err
	}
	uploadID := startResp.Header.Get("X-Goog-Upload-Id")
	if uploadID == "" {
		uploadID = startResp.Header.Get("X-Guploader-Uploadid")
	}
	_, _ = httpx.ReadTextLimited(startResp, maxUploadStartRespBytes)
	if startResp.StatusCode < 200 || startResp.StatusCode >= 300 {
		return nil, fmt.Errorf("playlist thumbnail upload session start failed with HTTP %d", startResp.StatusCode)
	}
	if strings.TrimSpace(uploadID) == "" {
		return nil, errors.New("missing playlist thumbnail upload ID")
	}

	uploadResp, err := c.executeMutation(ctx, "setPlaylistThumbnail:upload", reqSession, func(bCtx context.Context, s SessionSnapshot) (*http.Response, error) {
		u := thumbURL + "?upload_id=" + url.QueryEscape(uploadID) + "&upload_protocol=resumable"
		req, err := http.NewRequestWithContext(bCtx, http.MethodPost, u, bytes.NewReader(image))
		if err != nil {
			return nil, err
		}
		req.ContentLength = int64(len(image))
		c.applyUploadAuthHeaders(req, s)
		req.Header.Set("X-Goog-Upload-Command", "upload, finalize")
		req.Header.Set("X-Goog-Upload-Offset", "0")
		resp, err := c.doRaw(c.postClient(models.ClientWebRemix, s, true), req)
		if err != nil {
			return nil, redactTransportErr(bCtx, err, "playlist thumbnail upload failed")
		}
		return c.boundResponse(resp, maxImageUploadRespBytes, true)
	})
	if err != nil {
		return nil, err
	}
	uploadBody, err := httpx.ReadTextLimited(uploadResp, maxImageUploadRespBytes)
	if err != nil {
		return nil, err
	}
	if uploadResp.StatusCode < 200 || uploadResp.StatusCode >= 300 {
		return nil, fmt.Errorf("playlist thumbnail upload failed with HTTP %d", uploadResp.StatusCode)
	}
	var imgResp response.ImageUploadResponse
	if err := json.Unmarshal([]byte(uploadBody), &imgResp); err != nil {
		return nil, errors.New("invalid response JSON")
	}
	return c.editPlaylist(ctx, "setPlaylistThumbnail:apply", client, reqSession, playlistID, []map[string]any{
		body.SetCustomThumbnailAction(imgResp.EncryptedBlobID),
	})
}

func (c *InnerTube) RemovePlaylistThumbnail(ctx context.Context, client models.YouTubeClient, playlistID string) (*http.Response, error) {
	return c.editPlaylist(ctx, "removePlaylistThumbnail", client, c.SessionSnapshot(), playlistID, []map[string]any{
		body.RemoveCustomThumbnailAction(),
	})
}

func (c *InnerTube) DeletePlaylist(ctx context.Context, client models.YouTubeClient, playlistID string) (*http.Response, error) {
	return c.DeletePlaylistWithSession(ctx, client, playlistID, c.SessionSnapshot())
}
func (c *InnerTube) DeletePlaylistWithSession(ctx context.Context, client models.YouTubeClient, playlistID string, reqSession SessionSnapshot) (*http.Response, error) {
	return c.executeMutation(ctx, "deletePlaylist", reqSession, func(bCtx context.Context, s SessionSnapshot) (*http.Response, error) {
		payload := body.PlaylistDeleteBody{
			Context:    client.ToContext(s.Locale, s.VisitorData, s.DataSyncID),
			PlaylistID: strings.TrimPrefix(playlistID, "VL"),
		}
		return c.postJSONBounded(bCtx, c.postClient(client, s, true), apiBaseWWW+"/playlist/delete", maxAPIResponseBytes, true, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "playlist/delete", client, s, true, s.VisitorData, true)
		})
	})
}

func (c *InnerTube) DeletePrivatelyOwnedEntity(ctx context.Context, client models.YouTubeClient, entityID string) (*http.Response, error) {
	reqSession := c.SessionSnapshot()
	return c.executeMutation(ctx, "deletePrivatelyOwnedEntity", reqSession, func(bCtx context.Context, s SessionSnapshot) (*http.Response, error) {
		payload := body.DeletePrivatelyOwnedEntityBody{
			Context:  client.ToContext(s.Locale, s.VisitorData, s.DataSyncID),
			EntityID: entityID,
		}
		return c.postJSONBounded(bCtx, c.postClient(client, s, true), apiBaseWWW+"/music/delete_privately_owned_entity", maxAPIResponseBytes, true, payload, func(req *http.Request) error {
			return c.configureYTClient(req, "music/delete_privately_owned_entity", client, s, true, s.VisitorData, true)
		})
	})
}
