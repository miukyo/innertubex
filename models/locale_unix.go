//go:build !windows

package models

import "os"

// DefaultYouTubeLocale reads the system locale from LC_ALL, LC_MESSAGES, or LANG.
func DefaultYouTubeLocale() YouTubeLocale {
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(key); v != "" && v != "C" && v != "POSIX" {
			return ParseLocaleTag(v)
		}
	}
	return YouTubeLocale{}
}
