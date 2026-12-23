package utils

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"unicode"
)

// SanitizeCookieString normalizes a Cookie header value without exposing or
// parsing its sensitive contents.
func SanitizeCookieString(cookie string) (string, error) {
	var b strings.Builder
	b.Grow(len(cookie))
	for _, r := range cookie {
		if r == '\r' || r == '\n' || r == '\t' {
			continue
		}
		if unicode.IsControl(r) {
			return "", errors.New("cookie must not contain control characters")
		}
		b.WriteRune(r)
	}
	s := strings.TrimSpace(b.String())
	if len(s) >= len("Cookie:") && strings.EqualFold(s[:len("Cookie:")], "Cookie:") {
		s = s[len("Cookie:"):]
	}
	return strings.TrimSpace(s), nil
}

// SanitizeVisitorData joins line-wrapped visitor data; returns empty string when
// the result cannot be sent as a single header token.
func SanitizeVisitorData(visitorData string) string {
	var b strings.Builder
	b.Grow(len(visitorData))
	for _, r := range visitorData {
		if unicode.IsSpace(r) {
			continue
		}
		if r < '!' || r > '~' {
			return ""
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ParseCookieString parses a normalized Cookie header value.
// Returned names and values remain sensitive.
func ParseCookieString(cookie string) (map[string]string, error) {
	normalized, err := SanitizeCookieString(cookie)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string)
	for _, part := range strings.Split(normalized, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		k = strings.TrimSpace(k)
		k = strings.TrimPrefix(k, "Cookie:")
		k = strings.TrimPrefix(k, "cookie:")
		k = strings.TrimSpace(k)
		out[k] = strings.TrimSpace(v)
	}
	return out, nil
}

const upperHex = "0123456789ABCDEF"

// EncodeQueryComponent performs strict RFC 3986 percent-encoding of UTF-8 bytes:
// unreserved characters [A-Za-z0-9-._~] pass verbatim; all others encode as %XX
// with uppercase hex (spaces become %20, not +).
func EncodeQueryComponent(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= '0' && c <= '9') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(upperHex[c>>4])
			b.WriteByte(upperHex[c&0x0F])
		}
	}
	return b.String()
}

// DecodeQueryComponent decodes a percent-encoded query component with '+' treated
// as space, matching Ktor's decodeURLQueryComponent(plusIsSpace = true).
func DecodeQueryComponent(encoded string) (string, error) {
	return url.QueryUnescape(encoded)
}

// SHA1Hex returns the lowercase hexadecimal SHA-1 digest of input (UTF-8).
// Compatibility hash only (e.g., SAPISIDHASH); do not use for passwords or signatures.
func SHA1Hex(input string) string {
	sum := sha1.Sum([]byte(input))
	return hex.EncodeToString(sum[:])
}
