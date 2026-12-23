package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/extraction"
	"github.com/miukyo/innertubex/sabr"
)

const captureLimit = 256 * 1024

var (
	rangeHeaderRe  = regexp.MustCompile(`^bytes=[0-9]{1,12}-[0-9]{1,12}$`)
	contentRangeRe = regexp.MustCompile(`^bytes [0-9]{1,12}-[0-9]{1,12}/[0-9]{1,12}$`)
	allowedTypes   = map[string]struct{}{
		"application/json":              {},
		"application/vnd.yt-ump":        {},
		"application/octet-stream":      {},
		"text/html":                     {},
		"audio/webm":                    {},
		"audio/mp4":                     {},
		"application/vnd.apple.mpegurl": {},
		"application/x-mpegurl":         {},
		"video/mp2t":                    {},
	}
	allowedKeys = map[string]struct{}{
		"context": {}, "client": {}, "clientName": {}, "clientVersion": {}, "videoId": {},
		"playabilityStatus": {}, "status": {}, "streamingData": {}, "adaptiveFormats": {}, "formats": {},
		"itag": {}, "bitrate": {}, "mimeType": {}, "contentLength": {}, "audioSampleRate": {},
		"serverAbrStreamingUrl": {}, "url": {}, "signatureCipher": {}, "poToken": {},
		"serviceIntegrityDimensions": {}, "playbackContext": {}, "contentPlaybackContext": {},
		"signatureTimestamp": {}, "racyCheckOk": {}, "contentCheckOk": {},
	}
	allowedNumberKeys = map[string]struct{}{"itag": {}, "bitrate": {}, "audioSampleRate": {}}
	allowedStatuses   = map[string]struct{}{
		"OK": {}, "UNPLAYABLE": {}, "LOGIN_REQUIRED": {}, "ERROR": {},
		"LIVE_STREAM_OFFLINE": {}, "CONTENT_CHECK_REQUIRED": {}, "AGE_CHECK_REQUIRED": {},
	}
	knownClientNames    map[string]struct{}
	knownClientIDs      map[string]struct{}
	knownClientVersions map[string]struct{}
)

func init() {
	knownClientNames = make(map[string]struct{}, len(extraction.AllManifests))
	knownClientIDs = make(map[string]struct{}, len(extraction.AllManifests))
	knownClientVersions = make(map[string]struct{}, len(extraction.AllManifests))
	for _, m := range extraction.AllManifests {
		knownClientNames[m.Client.ClientName] = struct{}{}
		knownClientIDs[m.Client.ClientID] = struct{}{}
		knownClientVersions[m.Client.ClientVersion] = struct{}{}
	}
}

// Capture is an allowlist-only http.RoundTripper recording sanitized HTTP metadata.
type Capture struct {
	base         http.RoundTripper
	mu           sync.Mutex
	entries      []map[string]any
	requestCount atomic.Int64
	sabrBudget   atomic.Pointer[MediaBudget]
}

func NewCapture(base http.RoundTripper) *Capture {
	if base == nil {
		base = http.DefaultTransport
	}
	return &Capture{base: base}
}

func (c *Capture) SetSabrBudget(b *MediaBudget) { c.sabrBudget.Store(b) }

func (c *Capture) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *Capture) SliceFrom(from int) []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if from < 0 {
		from = 0
	}
	if from >= len(c.entries) {
		return nil
	}
	out := make([]map[string]any, len(c.entries)-from)
	copy(out, c.entries[from:])
	return out
}

func (c *Capture) add(entry map[string]any) {
	c.mu.Lock()
	c.entries = append(c.entries, entry)
	c.mu.Unlock()
}

func (c *Capture) RoundTrip(req *http.Request) (*http.Response, error) {
	if c.requestCount.Add(1) > 1024 {
		return nil, errors.New("HTTP request limit")
	}
	p := req.URL.EscapedPath()
	kind := "other"
	switch {
	case p == "/youtubei/v1/player":
		kind = "player"
	case p == "/watch":
		kind = "watch"
	case strings.HasPrefix(p, "/embed/"):
		kind = "embed"
	case strings.HasPrefix(p, "/api/manifest/") || strings.HasPrefix(p, "/manifest/"):
		kind = "hls_playlist"
	case strings.Contains(p, "/sabr") || (req.Method == http.MethodPost && (p == "/videoplayback" || strings.HasPrefix(p, "/videoplayback/"))):
		kind = "sabr"
	case p == "/videoplayback" || strings.HasPrefix(p, "/videoplayback/"):
		kind = "media"
	}

	var payload any
	if kind == "player" && req.GetBody != nil && req.ContentLength > 0 && req.ContentLength <= captureLimit {
		if rc, err := req.GetBody(); err == nil {
			b, rErr := io.ReadAll(io.LimitReader(rc, captureLimit+1))
			_ = rc.Close()
			if rErr == nil && len(b) <= captureLimit {
				payload = safeJSON(string(b))
			}
		}
	}

	start := time.Now()
	resp, err := c.base.RoundTrip(req)
	headersMs := time.Since(start).Milliseconds()
	if err != nil {
		if payload == nil {
			payload = omittedPayload(req.ContentLength)
		}
		c.add(map[string]any{
			"endpoint":  kind,
			"method":    req.Method,
			"elapsedMs": headersMs,
			"errorType": safeError(err),
			"payload":   payload,
		})
		return nil, err
	}

	capStart := time.Now()
	var respJSON any
	if kind == "player" && resp.StatusCode >= 200 && resp.StatusCode < 300 && resp.ContentLength <= captureLimit &&
		strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") && resp.Body != nil {
		buf, rErr := io.ReadAll(io.LimitReader(resp.Body, captureLimit+1))
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(buf))
		if rErr == nil {
			if len(buf) > captureLimit {
				respJSON = omittedPayload(resp.ContentLength)
			} else {
				respJSON = safeJSON(string(buf))
			}
		}
	}
	if payload == nil {
		payload = omittedPayload(req.ContentLength)
	}
	if respJSON == nil {
		respJSON = omittedPayload(resp.ContentLength)
	}
	rng := "omitted"
	if r := req.Header.Get("Range"); rangeHeaderRe.MatchString(r) {
		rng = r
	}
	ct, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	if _, ok := allowedTypes[ct]; !ok {
		ct = "other"
	}
	c.add(map[string]any{
		"endpoint":          kind,
		"method":            req.Method,
		"status":            resp.StatusCode,
		"elapsedMs":         headersMs,
		"responseCaptureMs": time.Since(capStart).Milliseconds(),
		"contentType":       ct,
		"payload":           payload,
		"response":          respJSON,
		"range":             rng,
		"requestHeaders":    safeHeaders(req.Header),
		"responseHeaders":   safeHeaders(resp.Header),
	})

	if budget := c.sabrBudget.Load(); kind == "sabr" && budget != nil && resp.Body != nil {
		resp.Body = &budgetReadCloser{rc: resp.Body, budget: budget}
	}
	return resp, nil
}

type budgetReadCloser struct {
	rc     io.ReadCloser
	budget *MediaBudget
}

func (b *budgetReadCloser) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 {
		if bErr := b.budget.Add(int64(n)); bErr != nil {
			return 0, bErr
		}
	}
	return n, err
}

func (b *budgetReadCloser) Close() error { return b.rc.Close() }

func safeHeaders(h http.Header) map[string]any {
	out := make(map[string]any)
	if v := h.Get("Content-Type"); v != "" {
		base, _, _ := strings.Cut(v, ";")
		if _, ok := allowedTypes[base]; ok {
			out["Content-Type"] = base
		} else {
			out["Content-Type"] = "other"
		}
	}
	if v := h.Get("Content-Length"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			out["Content-Length"] = n
		}
	}
	if v := h.Get("Content-Range"); v != "" {
		if contentRangeRe.MatchString(v) {
			out["Content-Range"] = v
		} else {
			out["Content-Range"] = "omitted"
		}
	}
	if v := h.Get("X-Youtube-Client-Name"); v != "" {
		if _, ok := knownClientIDs[v]; ok {
			out["X-Youtube-Client-Name"] = v
		}
	}
	if v := h.Get("X-Youtube-Client-Version"); v != "" {
		if _, ok := knownClientVersions[v]; ok {
			out["X-Youtube-Client-Version"] = v
		}
	}
	return out
}

func omittedPayload(size int64) map[string]any {
	var decl any
	if size >= 0 {
		decl = size
	}
	return map[string]any{
		"omitted":       true,
		"declaredBytes": decl,
		"limitBytes":    captureLimit,
	}
}

func safeJSON(text string) any {
	if len(text) > captureLimit {
		return omittedPayload(int64(len(text)))
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return omittedPayload(int64(len(text)))
	}
	return sanitizeJSON(root, 0, "")
}

func sanitizeJSON(v any, depth int, path string) any {
	if depth > 8 {
		return "[omitted]"
	}
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any)
		n := 0
		for k, child := range x {
			if n >= 64 {
				break
			}
			n++
			if _, ok := allowedKeys[k]; !ok {
				out["other"] = "[redacted]"
				continue
			}
			childPath := k
			if path != "" {
				childPath = path + "/" + k
			}
			if num, ok := child.(json.Number); ok {
				_, isNumKey := allowedNumberKeys[k]
				if ((path == "streamingData/formats" || path == "streamingData/adaptiveFormats") && isNumKey) ||
					(path == "playbackContext/contentPlaybackContext" && k == "signatureTimestamp") {
					if iv, err := num.Int64(); err == nil && iv >= 0 && iv <= 1_000_000_000 {
						out[k] = iv
					} else {
						out[k] = "[redacted]"
					}
					continue
				}
			}
			if s, ok := child.(string); ok {
				if path == "playabilityStatus" && k == "status" {
					if _, ok := allowedStatuses[s]; ok {
						out[k] = s
						continue
					}
				}
				if path == "context/client" {
					if k == "clientName" {
						if _, ok := knownClientNames[s]; ok {
							out[k] = s
							continue
						}
					}
					if k == "clientVersion" {
						if _, ok := knownClientVersions[s]; ok {
							out[k] = s
							continue
						}
					}
				}
			}
			out[k] = sanitizeJSON(child, depth+1, childPath)
		}
		return out
	case []any:
		limit := min(len(x), 24)
		out := make([]any, limit)
		for i := 0; i < limit; i++ {
			out[i] = sanitizeJSON(x[i], depth+1, path)
		}
		return out
	default:
		return "[redacted]"
	}
}

func safeEvent(ev innertubex.LogEvent) string {
	tag := "other"
	switch ev.Tag {
	case "InnerTubeExtractor", "PlayerClientDirector", "SabrAudioStream", "YtConfigParser", "YouTubeCipher":
		tag = ev.Tag
	}
	msg := "event"
	switch ev.Message {
	case "player response selected", "player response rejected", "player response decode failed",
		"invalid player response", "player response missing status", "tokenized fallback required",
		"token binding rejected", "token required for playback stability", "watch page cache unusable",
		"authenticated watch page retry", "player response batch completed", "prewarm completed":
		msg = ev.Message
	}
	return fmt.Sprintf("%s:%s:%s", ev.Level, tag, msg)
}

func safeError(err error) string {
	if err == nil {
		return "none"
	}
	if se := sabr.FindSabrError(err); se != nil {
		return string(se.EffectiveKind())
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "socket_timeout"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Timeout() {
		return "socket_timeout"
	}
	switch err.Error() {
	case "Media HTTP status":
		return "media_http_status"
	case "Invalid content range":
		return "content_range"
	case "Non-media response":
		return "non_media_response"
	case "Incomplete range":
		return "incomplete_range"
	case "Later range not verified":
		return "later_range_unverified"
	case "Media ended before required duration":
		return "short_media"
	case "Media byte limit":
		return "media_byte_limit"
	case "SABR media gap":
		return "sabr_media_gap"
	case "Insufficient SABR media":
		return "short_sabr_media"
	case "Decode failed":
		return "decode_failed"
	case "Decoder deadline":
		return "decoder_deadline"
	case "Decoder cleanup deadline":
		return "decoder_cleanup"
	case "Range bridge cleanup deadline":
		return "range_bridge_cleanup"
	case "Insufficient decoded audio":
		return "short_decoded_audio"
	case "HTTP request limit":
		return "http_request_limit"
	case "ffmpeg_missing":
		return "ffmpeg_missing"
	case "Decoder stalled":
		return "decoder_stalled"
	case "Decoder seek mismatch":
		return "decoder_seek_mismatch"
	case "Decoder timestamp missing":
		return "decoder_timestamp_missing"
	case "Seek settle deadline":
		return "seek_settle_deadline"
	case "Seek did not use network range":
		return "network_seek_missing"
	case "Seek outside media", "Seek outside HLS window":
		return "seek_unavailable"
	case "SABR seek position":
		return "sabr_seek_position"
	case "HLS DRM unsupported", "Encrypted HLS init unsupported":
		return "hls_drm"
	case "HLS MP4 unavailable":
		return "hls_quality_unavailable"
	case "Invalid HLS endpoint":
		return "hls_endpoint"
	case "Invalid HLS playlist", "HLS playlist limit", "Empty HLS playlist":
		return "hls_playlist"
	case "HLS body limit":
		return "hls_body_limit"
	case "HLS window advanced without timebase":
		return "hls_window_advanced"
	case "HLS refresh limit":
		return "hls_refresh_limit"
	case "HLS discontinuity":
		return "hls_discontinuity"
	case "Invalid HLS key", "Invalid HLS IV":
		return "hls_key"
	case "Invalid HLS range":
		return "hls_range"
	case "HLS media failure", "SABR media failure":
		return "media_failure"
	case "capture_cleanup":
		return "capture_cleanup"
	default:
		if strings.Contains(strings.ToLower(err.Error()), "deadline exceeded") {
			return "deadline"
		}
		if strings.Contains(strings.ToLower(err.Error()), "connection refused") {
			return "connect"
		}
		return "failure"
	}
}
