package models

import (
	"strings"

	"github.com/miukyo/innertubex/utils"
)

// WatchEndpoint is an alias to utils.WatchEndpoint so URL parsing and models share one type.
type WatchEndpoint = utils.WatchEndpoint

// AccountInfo holds signed-in Google account metadata returned by account_menu.
type AccountInfo struct {
	Name          string `json:"name"`
	Email         string `json:"email,omitempty"`
	ChannelHandle string `json:"channelHandle,omitempty"`
	ThumbnailURL  string `json:"thumbnailUrl,omitempty"`
}

// Thumbnails wraps a list of Thumbnail entries.
type Thumbnails struct {
	Thumbnails []Thumbnail `json:"thumbnails"`
}

// Thumbnail represents a single image variant.
type Thumbnail struct {
	URL    string `json:"url"`
	Width  *int   `json:"width,omitempty"`
	Height *int   `json:"height,omitempty"`
}

// ThumbnailRenderer wraps a MusicThumbnailRenderer.
type ThumbnailRenderer struct {
	MusicThumbnailRenderer *MusicThumbnailRenderer `json:"musicThumbnailRenderer,omitempty"`
}

// MusicThumbnailRenderer wraps Thumbnails.
type MusicThumbnailRenderer struct {
	Thumbnail Thumbnails `json:"thumbnail"`
}

// Runs holds a slice of styled/linked text fragments.
type Runs struct {
	Runs []Run `json:"runs,omitempty"`
}

// Run represents a single text fragment with optional navigation endpoint.
type Run struct {
	Text               string              `json:"text"`
	NavigationEndpoint *NavigationEndpoint `json:"navigationEndpoint,omitempty"`
	Bold               *bool               `json:"bold,omitempty"`
	Italics            *bool               `json:"italics,omitempty"`
}

// NavigationEndpoint wraps browse, watch, or watchPlaylist navigation targets.
type NavigationEndpoint struct {
	BrowseEndpoint        *BrowseEndpoint        `json:"browseEndpoint,omitempty"`
	WatchEndpoint         *WatchEndpoint         `json:"watchEndpoint,omitempty"`
	WatchPlaylistEndpoint *WatchPlaylistEndpoint `json:"watchPlaylistEndpoint,omitempty"`
}

// BrowseEndpoint identifies a YouTube browse destination.
type BrowseEndpoint struct {
	BrowseID string `json:"browseId"`
	Params   string `json:"params,omitempty"`
}

// WatchPlaylistEndpoint identifies a playlist watch destination.
type WatchPlaylistEndpoint struct {
	PlaylistID string `json:"playlistId"`
	Params     string `json:"params,omitempty"`
}

// SplitBySeparator splits runs on exact " • " separator tokens.
func SplitBySeparator(runs []Run) [][]Run {
	var res [][]Run
	var tmp []Run
	for _, run := range runs {
		if run.Text == " • " {
			res = append(res, tmp)
			tmp = nil
		} else {
			tmp = append(tmp, run)
		}
	}
	res = append(res, tmp)
	return res
}

// CleanRuns drops the leading segment unless its first run has a navigation endpoint
// or its text contains '&' or ','.
func CleanRuns(groups [][]Run) [][]Run {
	if len(groups) > 0 && len(groups[0]) > 0 {
		first := groups[0][0]
		if first.NavigationEndpoint != nil || strings.ContainsAny(first.Text, "&,") {
			return groups
		}
	}
	if len(groups) == 0 {
		return nil
	}
	return groups[1:]
}

// OddElements returns even-indexed elements (index % 2 == 0), matching upstream Runs.kt.
func OddElements(runs []Run) []Run {
	out := make([]Run, 0, (len(runs)+1)/2)
	for i, r := range runs {
		if i%2 == 0 {
			out = append(out, r)
		}
	}
	return out
}

// MusicResponsiveListItemRenderer represents a row in YouTube Music lists.
type MusicResponsiveListItemRenderer struct {
	FlexColumns        []FlexColumn        `json:"flexColumns"`
	Thumbnail          *ThumbnailRenderer  `json:"thumbnail,omitempty"`
	PlaylistItemData   *PlaylistItemData   `json:"playlistItemData,omitempty"`
	NavigationEndpoint *NavigationEndpoint `json:"navigationEndpoint,omitempty"`
}

// FlexColumn wraps a single flex column renderer.
type FlexColumn struct {
	MusicResponsiveListItemFlexColumnRenderer MusicResponsiveListItemFlexColumnRenderer `json:"musicResponsiveListItemFlexColumnRenderer"`
}

// MusicResponsiveListItemFlexColumnRenderer holds text runs for a flex column.
type MusicResponsiveListItemFlexColumnRenderer struct {
	Text *Runs `json:"text,omitempty"`
}

// PlaylistItemData holds video and playlist set IDs on a list row.
type PlaylistItemData struct {
	VideoID            string `json:"videoId"`
	PlaylistSetVideoID string `json:"playlistSetVideoId,omitempty"`
}

// MusicShelfRenderer represents a shelf of MusicResponsiveListItemRenderer items.
type MusicShelfRenderer struct {
	Title    *Runs                `json:"title,omitempty"`
	Contents []MusicShelfContent  `json:"contents,omitempty"`
}

// MusicShelfContent wraps a single shelf entry.
type MusicShelfContent struct {
	MusicResponsiveListItemRenderer *MusicResponsiveListItemRenderer `json:"musicResponsiveListItemRenderer,omitempty"`
}

// YouTubeDataPage is a generic paginated result container.
type YouTubeDataPage[T any] struct {
	Items        []T
	Continuation string
}
