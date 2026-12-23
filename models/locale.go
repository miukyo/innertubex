package models

import "strings"

// YouTubeLocale holds region (gl) and language tag (hl) values.
type YouTubeLocale struct {
	GL string `json:"gl"`
	HL string `json:"hl"`
}

// AcceptLanguageHeader formats the Accept-Language header from HL and GL.
func (l YouTubeLocale) AcceptLanguageHeader() string {
	language := strings.ReplaceAll(strings.TrimSpace(l.HL), "_", "-")
	if language == "" {
		return ""
	}
	if !strings.Contains(language, "-") && strings.TrimSpace(l.GL) != "" {
		language = language + "-" + strings.ToUpper(strings.TrimSpace(l.GL))
	}
	primary, _, _ := strings.Cut(language, "-")
	if primary == "" || strings.EqualFold(primary, language) {
		return language
	}
	return language + "," + primary + ";q=0.9"
}

// ParseLocaleTag converts a BCP-47 or POSIX locale identifier (e.g. "en-US",
// "en_US.UTF-8") into a YouTubeLocale without adding hardcoded fallback values.
func ParseLocaleTag(raw string) YouTubeLocale {
	s := strings.TrimSpace(raw)
	if s == "" {
		return YouTubeLocale{}
	}
	// Strip encoding/modifier suffixes like ".UTF-8" or "@euro".
	if i := strings.IndexAny(s, ".@"); i >= 0 {
		s = s[:i]
	}
	s = strings.ReplaceAll(s, "_", "-")
	parts := strings.Split(s, "-")
	gl := ""
	for i := 1; i < len(parts); i++ {
		if len(parts[i]) == 2 && isASCIIAlpha(parts[i]) {
			gl = strings.ToUpper(parts[i])
			break
		}
	}
	return YouTubeLocale{GL: gl, HL: s}
}

func isASCIIAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
			return false
		}
	}
	return len(s) > 0
}
