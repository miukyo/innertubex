package extraction

import (
	"crypto/rand"
	"net/url"
	"regexp"
	"strings"
)

const cpnAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"

var cpnRegex = regexp.MustCompile(`([?&])cpn=[^&#]*`)

// GenerateClientPlaybackNonce creates a 16-character URL-safe playback nonce using crypto/rand.
func GenerateClientPlaybackNonce() string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	var out [16]byte
	for i, b := range raw {
		out[i] = cpnAlphabet[int(b)%len(cpnAlphabet)]
	}
	return string(out[:])
}

func validNonce(v string) bool {
	if len(v) != 16 {
		return false
	}
	for i := 0; i < 16; i++ {
		if strings.IndexByte(cpnAlphabet, v[i]) < 0 {
			return false
		}
	}
	return true
}

func approvedMediaURLForCPN(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if strings.ToLower(u.Scheme) != "https" || (port != "" && port != "443") ||
		(host != "googlevideo.com" && !strings.HasSuffix(host, ".googlevideo.com")) ||
		u.EscapedPath() != "/videoplayback" || u.User != nil {
		return nil
	}
	return u
}

func isAllowedHlsURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	p := u.EscapedPath()
	isHost := host == "googlevideo.com" || strings.HasSuffix(host, ".googlevideo.com") ||
		host == "youtube.com" || strings.HasSuffix(host, ".youtube.com")
	return strings.ToLower(u.Scheme) == "https" && (port == "" || port == "443") && u.User == nil &&
		isHost && (strings.HasPrefix(p, "/manifest/") || strings.HasPrefix(p, "/api/manifest/"))
}

func addQueryBeforeFragment(rawURL, param string) string {
	frag := strings.IndexByte(rawURL, '#')
	before, after := rawURL, ""
	if frag >= 0 {
		before = rawURL[:frag]
		after = rawURL[frag:]
	}
	sep := "?"
	if strings.ContainsRune(before, '?') {
		sep = "&"
	}
	return before + sep + param + after
}

// AppendClientPlaybackNonce appends cpn to an approved googlevideo /videoplayback URL if absent.
func AppendClientPlaybackNonce(rawURL, cpn string) string {
	if !validNonce(cpn) {
		return rawURL
	}
	u := approvedMediaURLForCPN(rawURL)
	if u == nil || u.Query().Has("cpn") {
		return rawURL
	}
	return addQueryBeforeFragment(rawURL, "cpn="+cpn)
}

func appendHlsClientPlaybackNonce(rawURL, cpn string) string {
	if !validNonce(cpn) || !isAllowedHlsURL(rawURL) {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Query().Has("cpn") {
		return rawURL
	}
	return addQueryBeforeFragment(rawURL, "cpn="+cpn)
}

// ReplaceClientPlaybackNonce replaces or appends cpn on an approved googlevideo URL.
func ReplaceClientPlaybackNonce(rawURL, cpn string) string {
	if !validNonce(cpn) || approvedMediaURLForCPN(rawURL) == nil {
		return rawURL
	}
	before, _, _ := strings.Cut(rawURL, "#")
	loc := cpnRegex.FindStringSubmatchIndex(before)
	if loc == nil {
		return AppendClientPlaybackNonce(rawURL, cpn)
	}
	delim := before[loc[2]:loc[3]]
	return rawURL[:loc[0]] + delim + "cpn=" + cpn + rawURL[loc[1]:]
}
