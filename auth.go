package innertubex

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/utils"
)

type prefCookieCache struct {
	cookie string
	hl     string
	gl     string
	value  string
}

func (c *InnerTube) effectivePrefCookie(cookie, hl, gl string) string {
	if cached := c.cachedPrefCookie.Load(); cached != nil && cached.cookie == cookie && cached.hl == hl && cached.gl == gl {
		return cached.value
	}
	built := InjectPrefCookie(cookie, hl, gl)
	c.cachedPrefCookie.Store(&prefCookieCache{cookie: cookie, hl: hl, gl: gl, value: built})
	return built
}

// InjectPrefCookie updates or appends PREF=hl=<hl>&gl=<gl> in cookie.
func InjectPrefCookie(cookie, hl, gl string) string {
	if strings.TrimSpace(cookie) == "" {
		return "PREF=hl=" + hl + "&gl=" + gl
	}
	parts := strings.Split(cookie, ";")
	var prefParts []string
	var otherParts []string
	for _, raw := range parts {
		part := strings.TrimSpace(raw)
		if part == "" {
			continue
		}
		if len(part) >= 5 && strings.EqualFold(part[:5], "PREF=") {
			prefVal := part[5:]
			for _, kv := range strings.Split(prefVal, "&") {
				if !strings.HasPrefix(kv, "hl=") && !strings.HasPrefix(kv, "gl=") {
					prefParts = append(prefParts, kv)
				}
			}
		} else {
			otherParts = append(otherParts, part)
		}
	}
	merged := make([]string, 0, len(prefParts)+2)
	merged = append(merged, "hl="+hl, "gl="+gl)
	merged = append(merged, prefParts...)
	newPref := "PREF=" + strings.Join(merged, "&")
	otherParts = append(otherParts, newPref)
	return strings.Join(otherParts, "; ")
}

// ResolveSapisidValue extracts SAPISID, __Secure-3PAPISID, or __Secure-1PAPISID
// (in priority order) from cookie.
func ResolveSapisidValue(cookie string) string {
	if cookie == "" {
		return ""
	}
	m, err := utils.ParseCookieString(cookie)
	if err != nil {
		return ""
	}
	for _, key := range []string{"SAPISID", "__Secure-3PAPISID", "__Secure-1PAPISID"} {
		if v := strings.TrimSpace(m[key]); v != "" {
			return v
		}
	}
	return ""
}

// SapisidAuthHeader computes "SAPISIDHASH <unix>_<sha1(unix sapisid origin)>".
func (c *InnerTube) sapisidAuthHeader(origin, sapisid string) string {
	if sapisid == "" {
		return ""
	}
	ts := c.now().Unix()
	hash := utils.SHA1Hex(fmt.Sprintf("%d %s %s", ts, sapisid, origin))
	return fmt.Sprintf("SAPISIDHASH %d_%s", ts, hash)
}

func appendDelegatedSession(h http.Header, session SessionSnapshot) {
	if session.DelegatedSessionID != "" {
		h.Set("X-Goog-PageId", session.DelegatedSessionID)
	}
}

func (c *InnerTube) applyUploadAuthHeaders(req *http.Request, session SessionSnapshot) {
	req.Header.Set("User-Agent", models.ClientWebRemix.UserAgent)
	req.Header.Set("X-Goog-Api-Format-Version", "1")
	req.Header.Set("X-YouTube-Client-Name", models.ClientWebRemix.ClientID)
	req.Header.Set("X-YouTube-Client-Version", models.ClientWebRemix.ClientVersion)
	req.Header.Set("Origin", originMusic)
	req.Header.Set("X-Origin", originMusic)
	req.Header.Set("Referer", refererMusic)
	req.Header.Set("X-Goog-AuthUser", session.AuthUser)
	req.Header.Set("Accept-Language", session.Locale.AcceptLanguageHeader())
	if session.VisitorData != "" {
		req.Header.Set("X-Goog-Visitor-Id", session.VisitorData)
	}
	req.Header.Set("Cookie", c.effectivePrefCookie(session.Cookie, session.Locale.HL, session.Locale.GL))
	if auth := c.sapisidAuthHeader(originMusic, session.Sapisid); auth != "" {
		req.Header.Set("Authorization", auth)
	}
}

func resolveEndpointBase(endpoint string, client models.YouTubeClient) (apiBase, origin, referer string) {
	switch {
	case endpoint == "player" && client.UseMusicPlayerEndpoint:
		return apiBaseMusic, originMusic, refererMusic
	case client.ClientName == "WEB_REMIX":
		return apiBaseMusic, originMusic, refererMusic
	case client.ClientName == "WEB_CREATOR":
		return apiBaseStudio, originStudio, refererStudio
	case client.ClientName == "MWEB":
		return apiBaseMWeb, originMWeb, refererMWeb
	default:
		return apiBaseWWW, originWWW, refererWWW
	}
}

func (c *InnerTube) configureYTClient(
	req *http.Request,
	endpoint string,
	client models.YouTubeClient,
	session SessionSnapshot,
	setLogin bool,
	visitorData string,
	includeAccountCookies bool,
) error {
	endpoint = strings.TrimPrefix(endpoint, "/")
	apiBase, origin, referer := resolveEndpointBase(endpoint, client)
	reqReferer := referer
	if client.IsEmbedded {
		reqReferer = "https://www.reddit.com/"
	}
	target, err := url.Parse(apiBase + "/" + endpoint)
	if err != nil {
		return err
	}
	q := target.Query()
	q.Set("prettyPrint", "false")
	target.RawQuery = q.Encode()
	req.URL = target
	req.Host = target.Host

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", client.UserAgent)
	req.Header.Set("X-Goog-Api-Format-Version", "1")
	req.Header.Set("X-YouTube-Client-Name", client.ClientID)
	req.Header.Set("X-YouTube-Client-Version", client.ClientVersion)
	req.Header.Set("Origin", origin)
	req.Header.Set("X-Origin", origin)
	req.Header.Set("Referer", reqReferer)
	req.Header.Set("Accept-Language", session.Locale.AcceptLanguageHeader())
	if visitorData != "" {
		req.Header.Set("X-Goog-Visitor-Id", visitorData)
	}
	if client.LoginSupported && includeAccountCookies {
		req.Header.Set("Cookie", c.effectivePrefCookie(session.Cookie, session.Locale.HL, session.Locale.GL))
	}
	if setLogin && client.LoginSupported && strings.TrimSpace(session.Cookie) != "" {
		req.Header.Set("X-Goog-AuthUser", session.AuthUser)
		if strings.TrimSpace(session.Sapisid) != "" {
			if auth := c.sapisidAuthHeader(origin, session.Sapisid); auth != "" {
				req.Header.Set("Authorization", auth)
			}
		}
	}
	return nil
}
