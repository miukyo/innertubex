package pages

import "strings"

// PageContinuation holds the next-page token and its response visitor data.
// Pass it back using the same InnerTube session. String() redacts both fields.
type PageContinuation struct {
	Token       string
	VisitorData string
}

// String returns a redacted representation hiding Token and VisitorData.
func (PageContinuation) String() string {
	return "PageContinuation(token=<redacted>, visitorData=<redacted>)"
}

// ItemsPage holds one page of parsed items and an optional continuation cursor.
type ItemsPage[T any] struct {
	Items        []T
	Continuation *PageContinuation
}

// ArtistRef links an artist name to its browse ID when present.
type ArtistRef struct {
	Name string
	ID   string
}

// AlbumRef links an album name to its browse ID.
type AlbumRef struct {
	Name string
	ID   string
}

// YTItem is the sealed interface implemented by all parsed YouTube Music items.
// ItemID is the video ID for songs and episodes, otherwise the browse ID.
type YTItem interface {
	ItemID() string
	ItemTitle() string
	ItemThumbnail() string
	isYTItem()
}

type SongItem struct {
	ID                 string
	Title              string
	Thumbnail          string
	Artists            []ArtistRef
	Album              *AlbumRef
	DurationSeconds    *int
	Explicit           bool
	PlaylistSetVideoID string
	MusicVideoType     string
}

func (s SongItem) ItemID() string        { return s.ID }
func (s SongItem) ItemTitle() string     { return s.Title }
func (s SongItem) ItemThumbnail() string { return s.Thumbnail }
func (SongItem) isYTItem()               {}

type EpisodeItem struct {
	ID                 string
	Title              string
	Thumbnail          string
	Author             *ArtistRef
	PodcastID          string
	DurationSeconds    *int
	DurationText       string
	Subtitle           string
	Description        string
	PlaylistSetVideoID string
}

func (e EpisodeItem) ItemID() string        { return e.ID }
func (e EpisodeItem) ItemTitle() string     { return e.Title }
func (e EpisodeItem) ItemThumbnail() string { return e.Thumbnail }
func (EpisodeItem) isYTItem()               {}

type AlbumItem struct {
	ID         string
	Title      string
	Thumbnail  string
	Artists    []ArtistRef
	Year       *int
	PlaylistID string
	Explicit   bool
}

func (a AlbumItem) ItemID() string        { return a.ID }
func (a AlbumItem) ItemTitle() string     { return a.Title }
func (a AlbumItem) ItemThumbnail() string { return a.Thumbnail }
func (AlbumItem) isYTItem()               {}

type ArtistItem struct {
	ID        string
	Title     string
	Thumbnail string
	Subtitle  string
}

func (a ArtistItem) ItemID() string        { return a.ID }
func (a ArtistItem) ItemTitle() string     { return a.Title }
func (a ArtistItem) ItemThumbnail() string { return a.Thumbnail }
func (ArtistItem) isYTItem()               {}

type PlaylistItem struct {
	ID        string
	Title     string
	Thumbnail string
	Author    *ArtistRef
	Subtitle  string
}

func (p PlaylistItem) ItemID() string        { return p.ID }
func (p PlaylistItem) ItemTitle() string     { return p.Title }
func (p PlaylistItem) ItemThumbnail() string { return p.Thumbnail }
func (p PlaylistItem) PlaylistID() string    { return strings.TrimPrefix(p.ID, "VL") }
func (PlaylistItem) isYTItem()               {}

type PodcastItem struct {
	ID        string
	Title     string
	Thumbnail string
	Author    *ArtistRef
}

func (p PodcastItem) ItemID() string        { return p.ID }
func (p PodcastItem) ItemTitle() string     { return p.Title }
func (p PodcastItem) ItemThumbnail() string { return p.Thumbnail }
func (PodcastItem) isYTItem()               {}

// BrowseLink represents a mood/genre tile, home chip, or section "more" button.
type BrowseLink struct {
	ID        string
	Title     string
	Thumbnail string
	Params    string
	Color     *int64
}

func (b BrowseLink) ItemID() string        { return b.ID }
func (b BrowseLink) ItemTitle() string     { return b.Title }
func (b BrowseLink) ItemThumbnail() string { return b.Thumbnail }
func (BrowseLink) isYTItem()               {}

type Section struct {
	Title        string
	Items        []YTItem
	More         *BrowseLink
	Continuation *PageContinuation
}

type BrowsePage struct {
	Title        string
	Chips        []BrowseLink
	Sections     []Section
	Continuation *PageContinuation
}

type ArtistPage struct {
	Artist              ArtistItem
	Description         string
	SubscriberCountText string
	Sections            []Section
}

type AlbumPage struct {
	Album             AlbumItem
	Type              string
	Description       string
	Songs             []SongItem
	Sections          []Section
	SongsContinuation *PageContinuation
}

type PlaylistPage struct {
	Playlist    PlaylistItem
	Description string
	CountText   string
	Items       ItemsPage[YTItem]
	Sections    []Section
}

type PodcastPage struct {
	Podcast     PodcastItem
	Description string
	Episodes    ItemsPage[EpisodeItem]
}

type SearchPage struct {
	Sections     []Section
	Continuation *PageContinuation
}

// Items flattens all section items in document order.
func (s SearchPage) Items() []YTItem {
	var out []YTItem
	for _, sec := range s.Sections {
		out = append(out, sec.Items...)
	}
	return out
}

// Lyrics holds plain lyrics from YouTube Music.
type Lyrics struct {
	Text string
}

// SyncedLyrics holds time-synced lyrics lines ("♪" marks instrumental parts).
type SyncedLyrics struct {
	Lines []LyricLine
}

type LyricLine struct {
	Text        string
	StartMillis int64
	EndMillis   int64
}

type WatchQueue struct {
	Items          ItemsPage[SongItem]
	CurrentIndex   *int
	LyricsBrowseID string
	RelatedBrowseID string
}

// SearchFilter selects the YouTube Music search params filter.
type SearchFilter string

const (
	SearchFilterSongs              SearchFilter = "EgWKAQIIAWoKEAkQBRAKEAMQBA%3D%3D"
	SearchFilterVideos             SearchFilter = "EgWKAQIQAWoKEAkQChAFEAMQBA%3D%3D"
	SearchFilterAlbums             SearchFilter = "EgWKAQIYAWoKEAkQChAFEAMQBA%3D%3D"
	SearchFilterArtists            SearchFilter = "EgWKAQIgAWoKEAkQChAFEAMQBA%3D%3D"
	SearchFilterFeaturedPlaylists  SearchFilter = "EgeKAQQoADgBagwQDhAKEAMQBRAJEAQ%3D"
	SearchFilterCommunityPlaylists SearchFilter = "EgeKAQQoAEABagoQAxAEEAoQCRAF"
	SearchFilterPodcasts           SearchFilter = "EgWKAQJQAWoKEAkQChAFEAMQBA%3D%3D"
	SearchFilterEpisodes           SearchFilter = "EgWKAQJIAWoKEAkQChAFEAMQBA%3D%3D"
	SearchFilterProfiles           SearchFilter = "EgWKAQJYAWoSEAUQCRADEAQQEBAVEAoQDhAR"
)
