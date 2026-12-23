package extraction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/cipher"
	"github.com/miukyo/innertubex/internal/httpx"
	"github.com/miukyo/innertubex/models"
)

const (
	ytConfigTag            = "YtConfigParser"
	ytConfigPageTimeout    = 10 * time.Second
	ytConfigPlayerTimeout  = 8 * time.Second
	ytConfigPageMaxBytes   = 4 * 1024 * 1024
	ytConfigPlayerMaxBytes = 8 * 1024 * 1024
	ytConfigIframeMaxBytes = 1 * 1024 * 1024
	ytConfigMaxRedirects   = 3
	maxConfigStringLen     = 64 * 1024
	playerPathPrefix       = "/s/player/"
	playerHashChars        = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-"
	playerURLBoundaryChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789:/"
)

var (
	safeVideoIDRe         = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	embedPathRe           = regexp.MustCompile(`^/embed/[A-Za-z0-9_-]{1,64}$`)
	playerPathRe          = regexp.MustCompile(`^/s/player/[A-Za-z0-9_-]+/.+\.js$`)
	playerIDRe            = regexp.MustCompile(`/s/player/([A-Za-z0-9_-]+)/`)
	playerURLKeys         = []string{`"PLAYER_JS_URL":"`, `"jsUrl":"`}
	clientVersionKeys     = []string{`"INNERTUBE_CLIENT_VERSION"`}
	encryptedHostFlagKeys = []string{`"encryptedHostFlags"`}
	visitorDataKeys       = []string{`"VISITOR_DATA"`, `"visitorData"`}
)

// YtConfigParserImpl fetches YouTube watch and embed pages without automatic
// redirects, validating every redirect target against the YouTube HTTPS allowlist.
type YtConfigParserImpl struct {
	httpClient *http.Client
	innerTube  *innertubex.InnerTube
	store      *cipher.RemotePlayerConfigStore
	cipherSvc  *cipher.Service
	logger     innertubex.Logger
}

func NewYtConfigParser(httpClient *http.Client, it *innertubex.InnerTube, store *cipher.RemotePlayerConfigStore, cipherSvc *cipher.Service, logger innertubex.Logger) *YtConfigParserImpl {
	if logger == nil {
		logger = innertubex.NopLogger
	}
	return &YtConfigParserImpl{
		httpClient: httpClient,
		innerTube:  it,
		store:      store,
		cipherSvc:  cipherSvc,
		logger:     logger,
	}
}

func (p *YtConfigParserImpl) FetchConfig(ctx context.Context, videoID string, useLoginCookies bool) (*PlayerConfig, error) {
	if !safeVideoIDRe.MatchString(videoID) {
		return nil, errors.New("invalid video ID")
	}
	return p.fetchConfigPage(ctx, videoID, useLoginCookies, "https://www.youtube.com/watch?v="+videoID+"&bpctr=9999999999&has_verified=1", "watch", "")
}

func (p *YtConfigParserImpl) FetchEmbeddedConfig(ctx context.Context, videoID string, useLoginCookies bool) (*PlayerConfig, error) {
	if !safeVideoIDRe.MatchString(videoID) {
		return nil, errors.New("invalid video ID")
	}
	return p.fetchConfigPage(ctx, videoID, useLoginCookies, "https://www.youtube.com/embed/"+videoID+"?html5=1", "embed", "https://www.reddit.com/")
}

func (p *YtConfigParserImpl) fetchConfigPage(ctx context.Context, videoID string, useLoginCookies bool, pageURL, pageKind, referer string) (*PlayerConfig, error) {
	_ = videoID
	var cookie string
	if useLoginCookies && p.innerTube != nil {
		raw := p.innerTube.Cookie()
		var kept []string
		for _, part := range strings.Split(raw, ";") {
			t := strings.TrimSpace(part)
			if t == "" || (len(t) >= 5 && strings.EqualFold(t[:5], "PREF=")) {
				continue
			}
			kept = append(kept, t)
		}
		cookie = strings.Join(kept, "; ")
	}

	type fetchedPage struct {
		html               string
		timestamp          *int
		playerURL          string
		visitorData        string
		clientVersion      string
		encryptedHostFlags string
		stoppedEarly       bool
	}

	fetchHTML := func(reqCookie string) (fetchedPage, error) {
		tsScan := &sigTimestampScan{bodyStart: -1}
		var playerURL, visitorData, clientVersion, encFlags, storeSTSURL string
		var storeSTS *int
		var prefixTS *int
		stoppedEarly := false

		stopWhen := func(html string) bool {
			if visitorData == "" {
				visitorData = extractVisitorData(html)
			}
			if clientVersion == "" {
				clientVersion = extractClientVersion(html)
			}
			if visitorData == "" || clientVersion == "" {
				return false
			}
			if pageKind == "embed" {
				if encFlags == "" {
					encFlags = extractEncryptedHostFlags(html)
				}
				if encFlags == "" {
					return false
				}
			}
			u := extractPlayerURL(html)
			if u == "" {
				return false
			}
			playerURL = u
			prefixTS = tsScan.scanPrefix(html)
			if prefixTS != nil {
				stoppedEarly = true
				return true
			}
			if storeSTSURL != u {
				storeSTSURL = u
				storeSTS = nil
				if p.store != nil {
					if sts, ok := p.store.GetSignatureTimestamp(ctx, u); ok {
						v := sts
						storeSTS = &v
					}
				}
			}
			if storeSTS != nil {
				stoppedEarly = true
				return true
			}
			return false
		}

		parsed, err := url.Parse(pageURL)
		if err != nil {
			return fetchedPage{}, err
		}
		html, err := p.getText(ctx, parsed, ytConfigPageMaxBytes, ytConfigPageTimeout, stopWhen, func(req *http.Request) {
			req.Header.Set("User-Agent", models.UserAgentWeb)
			req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
			if referer != "" {
				req.Header.Set("Referer", referer)
			}
			if reqCookie != "" {
				req.Header.Set("Cookie", reqCookie)
			}
			if p.innerTube != nil {
				req.Header.Set("Accept-Language", p.innerTube.Locale().AcceptLanguageHeader())
			}
		})
		if err != nil {
			return fetchedPage{}, err
		}
		ts := prefixTS
		if !stoppedEarly {
			ts = tsScan.scan(html, true)
		}
		return fetchedPage{
			html:               html,
			timestamp:          ts,
			playerURL:          playerURL,
			visitorData:        visitorData,
			clientVersion:      clientVersion,
			encryptedHostFlags: encFlags,
			stoppedEarly:       stoppedEarly,
		}, nil
	}

	fetched, err := fetchHTML(cookie)
	if err != nil {
		if ctx.Err() != nil || cookie == "" {
			return nil, err
		}
		p.logger.Log(innertubex.LogEvent{
			Level:   innertubex.LogLevelWarn,
			Tag:     ytConfigTag,
			Message: "authenticated config page unavailable; retrying without cookies",
		})
		fetched, err = fetchHTML("")
		if err != nil {
			return nil, err
		}
	}

	playerURL := ""
	if fetched.stoppedEarly {
		playerURL = fetched.playerURL
	}
	if playerURL == "" {
		playerURL = extractPlayerURL(fetched.html)
	}
	if playerURL == "" {
		playerURL = p.fetchIframePlayerURL(ctx)
	}
	if playerURL == "" {
		return nil, errors.New("unable to parse YouTube player JavaScript URL")
	}

	resolvedSTS := fetched.timestamp
	if resolvedSTS == nil && p.store != nil {
		if sts, ok := p.store.GetSignatureTimestamp(ctx, playerURL); ok {
			v := sts
			resolvedSTS = &v
		}
	}
	if resolvedSTS == nil {
		resolvedSTS = p.fetchPlayerSignatureTimestamp(ctx, playerURL)
	}
	vd := fetched.visitorData
	if vd == "" {
		vd = extractVisitorData(fetched.html)
	}
	cv := fetched.clientVersion
	if cv == "" {
		cv = extractClientVersion(fetched.html)
	}
	encFlags := ""
	if pageKind == "embed" {
		encFlags = fetched.encryptedHostFlags
		if encFlags == "" {
			encFlags = extractEncryptedHostFlags(fetched.html)
		}
	}
	p.logger.Log(innertubex.LogEvent{
		Level: innertubex.LogLevelDebug,
		Tag:   ytConfigTag,
		Message: fmt.Sprintf("fetchConfig parsed page=%s htmlSize=%d hasSts=%t hasVisitorData=%t hasEncryptedHostFlags=%t",
			pageKind, len(fetched.html), resolvedSTS != nil, vd != "", encFlags != ""),
	})
	return &PlayerConfig{
		PlayerURL:          playerURL,
		SignatureTimestamp: resolvedSTS,
		VisitorData:        vd,
		ClientVersion:      cv,
		EncryptedHostFlags: encFlags,
	}, nil
}

func (p *YtConfigParserImpl) fetchPlayerSignatureTimestamp(ctx context.Context, playerURL string) *int {
	var js string
	var err error
	if p.cipherSvc != nil {
		js, err = p.cipherSvc.PlayerCode(ctx, playerURL)
	} else {
		parsed, pErr := url.Parse(playerURL)
		if pErr != nil {
			return nil
		}
		js, err = p.getText(ctx, parsed, ytConfigPlayerMaxBytes, ytConfigPlayerTimeout, nil, func(req *http.Request) {
			req.Header.Set("User-Agent", models.UserAgentWeb)
		})
	}
	if err != nil {
		return nil
	}
	return extractSignatureTimestamp(js)
}

func (p *YtConfigParserImpl) fetchIframePlayerURL(ctx context.Context) string {
	u, _ := url.Parse("https://www.youtube.com/iframe_api")
	api, err := p.getText(ctx, u, ytConfigIframeMaxBytes, ytConfigPlayerTimeout, nil, func(req *http.Request) {
		req.Header.Set("User-Agent", models.UserAgentWeb)
	})
	if err != nil {
		return ""
	}
	id := extractPlayerID(api)
	if id == "" {
		return ""
	}
	return validatePlayerURL("https://www.youtube.com/s/player/" + id + "/player_ias.vflset/en_GB/base.js")
}

func (p *YtConfigParserImpl) getText(
	ctx context.Context,
	startURL *url.URL,
	maxBytes int,
	timeout time.Duration,
	stopWhen func(string) bool,
	configure func(*http.Request),
) (string, error) {
	cur := startURL
	for i := 0; i <= ytConfigMaxRedirects; i++ {
		rCtx, cancel := context.WithTimeout(ctx, timeout)
		var resp httpx.RestrictedTextResponse
		var err error
		if p.innerTube != nil && p.httpClient == p.innerTube.HTTPClient() {
			dc, dErr := p.innerTube.NoRedirectClient()
			if dErr != nil {
				cancel()
				return "", dErr
			}
			resp, err = httpx.GetTextOnDirectClient(rCtx, dc, cur, maxBytes, stopWhen, configure)
		} else {
			resp, err = httpx.GetTextWithoutRedirects(rCtx, p.httpClient, cur, maxBytes, stopWhen, configure)
		}
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", errors.New("config page request failed")
		}
		if resp.IsSuccess() && resp.Body != nil {
			return *resp.Body, nil
		}
		if i < ytConfigMaxRedirects && isRedirectStatus(resp.StatusCode) && resp.Headers != nil {
			loc := resp.Headers.Get("Location")
			if loc != "" {
				rel, pErr := url.Parse(loc)
				if pErr == nil {
					next := cur.ResolveReference(rel)
					if approvedYouTubeConfigURL(next) {
						cur = next
						continue
					}
				}
			}
		}
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return "", errors.New("too many redirects")
}

func isRedirectStatus(code int) bool {
	return code == 301 || code == 302 || code == 303 || code == 307 || code == 308
}

func approvedYouTubeHost(host string) bool {
	h := strings.ToLower(host)
	return h == "youtube.com" || strings.HasSuffix(h, ".youtube.com") ||
		h == "youtube-nocookie.com" || strings.HasSuffix(h, ".youtube-nocookie.com")
}

func hasNoDotSegments(escapedPath string) bool {
	for _, raw := range strings.Split(escapedPath, "/") {
		seg, err := url.PathUnescape(raw)
		if err != nil || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func approvedYouTubeConfigURL(u *url.URL) bool {
	port := u.Port()
	p := u.EscapedPath()
	return strings.ToLower(u.Scheme) == "https" && (port == "" || port == "443") &&
		approvedYouTubeHost(u.Hostname()) && u.User == nil && hasNoDotSegments(p) &&
		(p == "/watch" || p == "/iframe_api" || embedPathRe.MatchString(p) || playerPathRe.MatchString(p))
}

func validatePlayerURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	port := u.Port()
	p := u.EscapedPath()
	if strings.ToLower(u.Scheme) != "https" || (port != "" && port != "443") ||
		!approvedYouTubeHost(u.Hostname()) || u.User != nil || !hasNoDotSegments(p) || !playerPathRe.MatchString(p) {
		return ""
	}
	return u.String()
}

func unescapeJS(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, `\/`, `/`), `\u0026`, `&`)
}

func playerURLFromPath(path string) string {
	if strings.HasPrefix(path, "http") {
		return validatePlayerURL(path)
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return validatePlayerURL("https://www.youtube.com" + path)
}

func extractPlayerURL(html string) string {
	for _, key := range playerURLKeys {
		pos := 0
		for {
			rel := strings.Index(html[pos:], key)
			if rel < 0 {
				break
			}
			start := pos + rel + len(key)
			endRel := strings.IndexByte(html[start:], '"')
			if endRel < 0 {
				break
			}
			if endRel > 0 {
				if u := playerURLFromPath(unescapeJS(html[start : start+endRel])); u != "" {
					return u
				}
			}
			pos = start + endRel
		}
	}
	unesc := unescapeJS(html)
	pos := 0
	for {
		rel := strings.Index(unesc[pos:], playerPathPrefix)
		if rel < 0 {
			return ""
		}
		start := pos + rel
		if start > 0 && strings.IndexByte(playerURLBoundaryChars, unesc[start-1]) >= 0 {
			pos = start + 1
			continue
		}
		end := start
		lastJS := -1
		for end < len(unesc) && unesc[end] != '"' && unesc[end] != '\'' && unesc[end] != '\\' {
			if strings.HasPrefix(unesc[end:], ".js") {
				lastJS = end
			}
			end++
		}
		cand := start
		for cand >= 0 && cand < end {
			hashStart := cand + len(playerPathPrefix)
			hashEnd := hashStart
			for hashEnd < end && strings.IndexByte(playerHashChars, unesc[hashEnd]) >= 0 {
				hashEnd++
			}
			if hashEnd > hashStart && hashEnd < len(unesc) && unesc[hashEnd] == '/' &&
				(cand == start || strings.IndexByte(playerURLBoundaryChars, unesc[cand-1]) < 0) {
				if lastJS > hashEnd {
					if u := playerURLFromPath(unesc[cand:end]); u != "" {
						return u
					}
				}
				break
			}
			next := max(cand+len(playerPathPrefix), hashEnd)
			if next >= end {
				break
			}
			nRel := strings.Index(unesc[next:end], playerPathPrefix)
			if nRel < 0 {
				break
			}
			cand = next + nRel
		}
		if end > start {
			pos = end
		} else {
			pos = start + 1
		}
	}
}

func extractPlayerID(script string) string {
	m := playerIDRe.FindStringSubmatch(strings.ReplaceAll(script, `\/`, `/`))
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

func extractClientVersion(html string) string     { return extractConfigString(html, clientVersionKeys) }
func extractEncryptedHostFlags(html string) string { return extractConfigString(html, encryptedHostFlagKeys) }
func extractVisitorData(html string) string       { return extractConfigString(html, visitorDataKeys) }

func extractConfigString(html string, keys []string) string {
	next := make([]int, len(keys))
	for i, k := range keys {
		next[i] = strings.Index(html, k)
	}
	for {
		bestIdx, bestKey := -1, -1
		for i, pos := range next {
			if pos >= 0 && (bestIdx < 0 || pos < bestIdx) {
				bestIdx = pos
				bestKey = i
			}
		}
		if bestIdx < 0 {
			return ""
		}
		start := bestIdx + len(keys[bestKey])
		if rel := strings.Index(html[start:], keys[bestKey]); rel >= 0 {
			next[bestKey] = start + rel
		} else {
			next[bestKey] = -1
		}
		for start < len(html) && isJSWS(html[start]) {
			start++
		}
		if start >= len(html) || html[start] != ':' {
			continue
		}
		start++
		for start < len(html) && isJSWS(html[start]) {
			start++
		}
		if start >= len(html) || html[start] != '"' {
			continue
		}
		pos := start + 1
		limit := min(len(html), start+maxConfigStringLen)
		for pos < limit {
			c := html[pos]
			pos++
			if c == '\\' {
				pos++
			} else if c == '"' {
				var v string
				if err := json.Unmarshal([]byte(html[start:pos]), &v); err == nil && v != "" {
					return v
				}
				break
			}
		}
	}
}

func isJSWS(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\v' || c == '\f'
}

func extractSignatureTimestamp(html string) *int {
	s := &sigTimestampScan{bodyStart: -1}
	return s.scan(html, true)
}

type sigTimestampScan struct {
	pos       int
	bodyStart int
	closePos  int
	timestamp *int
}

func (s *sigTimestampScan) scanPrefix(html string) *int {
	if ts := s.scan(html, false); ts != nil {
		return ts
	}
	if s.bodyStart >= 0 {
		return scanSignatureTimestamp(html[s.bodyStart:], false)
	}
	return nil
}

func (s *sigTimestampScan) scan(html string, final bool) *int {
	if s.timestamp != nil {
		return s.timestamp
	}
	if !strings.HasPrefix(strings.TrimLeftFunc(html, unicode.IsSpace), "<") {
		return scanSignatureTimestamp(html, final)
	}
	for {
		if s.bodyStart < 0 {
			rel := indexFold(html[s.pos:], "<script")
			if rel < 0 {
				s.pos = max(s.pos, len(html)-6)
				return nil
			}
			start := s.pos + rel
			if start+7 >= len(html) {
				return nil
			}
			b := html[start+7]
			if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' {
				s.pos = start + 7
				continue
			}
			endRel := strings.IndexByte(html[start+7:], '>')
			if endRel < 0 {
				s.pos = start
				return nil
			}
			s.bodyStart = start + 7 + endRel + 1
			s.closePos = s.bodyStart
		}
		closeIdx := indexFold(html[s.closePos:], "</script")
		if closeIdx >= 0 {
			closeIdx += s.closePos
		}
		end := -1
		for closeIdx >= 0 {
			end = closeIdx + 8
			for end < len(html) && isJSWS(html[end]) {
				end++
			}
			if end < len(html) && html[end] == '>' {
				break
			}
			if end == len(html) {
				s.closePos = closeIdx
				if !final {
					return nil
				}
				closeIdx = -1
				break
			}
			nextRel := indexFold(html[closeIdx+8:], "</script")
			if nextRel < 0 {
				closeIdx = -1
			} else {
				closeIdx = closeIdx + 8 + nextRel
			}
		}
		if closeIdx < 0 && !final {
			s.closePos = max(s.closePos, len(html)-8)
			return nil
		}
		limit := len(html)
		if closeIdx >= 0 {
			limit = closeIdx
		}
		s.timestamp = scanSignatureTimestamp(html[s.bodyStart:limit], true)
		if s.timestamp != nil || closeIdx < 0 {
			return s.timestamp
		}
		s.pos = end + 1
		s.bodyStart = -1
	}
}

func indexFold(haystack, needle string) int {
	n := len(needle)
	if n == 0 {
		return 0
	}
	if len(haystack) < n {
		return -1
	}
	for i := 0; i <= len(haystack)-n; i++ {
		if strings.EqualFold(haystack[i:i+n], needle) {
			return i
		}
	}
	return -1
}

func scanSignatureTimestamp(html string, allowEOF bool) *int {
	pos := 0
	n := len(html)
	for pos < n {
		start := pos
		c := html[pos]
		pos++
		var ks, ke int
		switch {
		case c == '/' && pos < n && html[pos] == '/':
			if nl := strings.IndexByte(html[pos+1:], '\n'); nl >= 0 {
				pos = pos + 1 + nl
			} else {
				pos = n
			}
			continue
		case c == '/' && pos < n && html[pos] == '*':
			if cl := strings.Index(html[pos+1:], "*/"); cl >= 0 {
				pos = pos + 1 + cl + 2
			} else {
				pos = n
			}
			continue
		case c == '/':
			prev := start - 1
			for prev >= 0 && isJSWS(html[prev]) {
				prev--
			}
			if prev < 0 || strings.IndexByte("=(:,[!&|?;{}", html[prev]) >= 0 {
				inClass := false
				for pos < n && html[pos] != '\n' && html[pos] != '\r' {
					ch := html[pos]
					pos++
					if ch == '\\' {
						pos++
					} else if ch == '[' {
						inClass = true
					} else if ch == ']' {
						inClass = false
					} else if ch == '/' && !inClass {
						break
					}
				}
			}
			continue
		case c == '"' || c == '\'' || c == '`':
			for pos < n && html[pos] != c {
				if html[pos] == '\\' {
					pos++
				}
				pos++
			}
			if pos >= n {
				return nil
			}
			ks = start + 1
			ke = pos
			pos++
		case isIdentStart(c):
			for pos < n && isIdentPart(html[pos]) {
				pos++
			}
			ks = start
			ke = pos
		default:
			continue
		}
		key := html[ks:ke]
		if key != "sts" && key != "STS" && key != "signatureTimestamp" {
			continue
		}
		for pos < n && isJSWS(html[pos]) {
			pos++
		}
		if pos >= n || html[pos] != ':' {
			continue
		}
		pos++
		for pos < n && isJSWS(html[pos]) {
			pos++
		}
		numStart := pos
		for pos < n && html[pos] >= '0' && html[pos] <= '9' {
			pos++
		}
		if pos-numStart != 5 {
			continue
		}
		hasBoundary := false
		if pos >= n {
			hasBoundary = allowEOF
		} else {
			nxt := html[pos]
			if nxt == '$' || (nxt >= 0xef && strings.HasPrefix(html[pos:], "\uFFFD")) {
				hasBoundary = allowEOF
			} else if !isIdentPart(nxt) && nxt != '.' {
				hasBoundary = true
			}
		}
		if hasBoundary {
			v := 0
			for i := numStart; i < pos; i++ {
				v = v*10 + int(html[i]-'0')
			}
			return &v
		}
	}
	return nil
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$'
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}
