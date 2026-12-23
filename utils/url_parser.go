package utils

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// WatchEndpoint represents a YouTube watch navigation endpoint.
// It is re-exported as models.WatchEndpoint.
type WatchEndpoint struct {
	VideoID    string `json:"videoId"`
	PlaylistID string `json:"playlistId,omitempty"`
	Index      *int   `json:"index,omitempty"`
	Params     string `json:"params,omitempty"`
}

// ParsedURLKind identifies the entity type encoded in a YouTube URL.
type ParsedURLKind int

const (
	KindVideo ParsedURLKind = iota + 1
	KindPlaylist
	KindAlbum
	KindArtist
)

// ParsedURL holds the parsed kind and identifier from a YouTube URL.
type ParsedURL struct {
	Kind ParsedURLKind
	ID   string
}

var (
	youtubeHosts = map[string]struct{}{
		"youtube.com":           {},
		"www.youtube.com":       {},
		"m.youtube.com":         {},
		"music.youtube.com":     {},
		"www.music.youtube.com": {},
	}
	musicHosts = map[string]struct{}{
		"music.youtube.com":     {},
		"www.music.youtube.com": {},
	}
	videoIDRegex    = regexp.MustCompile(`^[a-zA-Z0-9_-]{11}$`)
	playlistIDRegex = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	artistIDRegex   = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
)

// IsYouTubeURL reports whether text parses as a supported YouTube entity URL.
func IsYouTubeURL(text string) bool {
	_, ok := ParseYouTubeURL(text)
	return ok
}

// ParseYouTubeURL parses a YouTube or YouTube Music URL into a video, playlist,
// album, or artist identifier.
func ParseYouTubeURL(raw string) (ParsedURL, bool) {
	parsed := parseCandidateURL(raw)
	if parsed == nil {
		return ParsedURL{}, false
	}
	path := parsed.EscapedPath()
	host := strings.ToLower(parsed.Hostname())

	if host == "youtu.be" {
		id := strings.TrimPrefix(path, "/")
		if videoIDRegex.MatchString(id) {
			return ParsedURL{Kind: KindVideo, ID: id}, true
		}
		return ParsedURL{}, false
	}
	if _, ok := youtubeHosts[host]; !ok {
		return ParsedURL{}, false
	}
	if path == "/watch" {
		v := parsed.Query().Get("v")
		if videoIDRegex.MatchString(v) {
			return ParsedURL{Kind: KindVideo, ID: v}, true
		}
		return ParsedURL{}, false
	}
	if strings.HasPrefix(path, "/shorts/") {
		id := strings.TrimPrefix(path, "/shorts/")
		if videoIDRegex.MatchString(id) {
			return ParsedURL{Kind: KindVideo, ID: id}, true
		}
		return ParsedURL{}, false
	}
	if path == "/playlist" {
		id := parsed.Query().Get("list")
		if !playlistIDRegex.MatchString(id) {
			return ParsedURL{}, false
		}
		if _, isMusic := musicHosts[host]; isMusic && isAlbumLikeID(id) {
			return ParsedURL{Kind: KindAlbum, ID: id}, true
		}
		return ParsedURL{Kind: KindPlaylist, ID: id}, true
	}
	if _, isMusic := musicHosts[host]; !isMusic {
		return ParsedURL{}, false
	}
	if strings.HasPrefix(path, "/browse/") {
		id := strings.TrimPrefix(path, "/browse/")
		if strings.HasPrefix(id, "MPRE") && playlistIDRegex.MatchString(id) {
			return ParsedURL{Kind: KindAlbum, ID: id}, true
		}
		return ParsedURL{}, false
	}
	if strings.HasPrefix(path, "/channel/") {
		id := strings.TrimPrefix(path, "/channel/")
		if artistIDRegex.MatchString(id) {
			return ParsedURL{Kind: KindArtist, ID: id}, true
		}
		return ParsedURL{}, false
	}
	return ParsedURL{}, false
}

// ExtractVideoID returns the video ID if raw parses as a Video URL.
func ExtractVideoID(raw string) (string, bool) {
	parsed, ok := ParseYouTubeURL(raw)
	if !ok || parsed.Kind != KindVideo {
		return "", false
	}
	return parsed.ID, true
}

// ExtractPlaylistID returns the playlist or album ID if raw parses as either.
func ExtractPlaylistID(raw string) (string, bool) {
	parsed, ok := ParseYouTubeURL(raw)
	if !ok || (parsed.Kind != KindPlaylist && parsed.Kind != KindAlbum) {
		return "", false
	}
	return parsed.ID, true
}

// CreateWatchEndpoint returns a WatchEndpoint if raw parses as a Video URL.
func CreateWatchEndpoint(raw string) (*WatchEndpoint, bool) {
	id, ok := ExtractVideoID(raw)
	if !ok {
		return nil, false
	}
	return &WatchEndpoint{VideoID: id}, true
}

func parseCandidateURL(value string) *url.URL {
	input := strings.TrimSpace(value)
	if input == "" {
		return nil
	}
	for _, r := range input {
		if unicode.IsSpace(r) {
			return nil
		}
	}
	lower := strings.ToLower(input)
	candidate := input
	if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
		candidate = "https://" + input
	}
	u, err := url.Parse(candidate)
	if err != nil {
		return nil
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.User != nil {
		return nil
	}
	return u
}

func isAlbumLikeID(id string) bool {
	return strings.HasPrefix(id, "OLAK5uy_") || strings.HasPrefix(id, "MPRE")
}
