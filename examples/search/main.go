package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/pages"
)

func main() {
	query := flag.String("query", "never gonna give you up", "Search query")
	filterName := flag.String("filter", "songs", "Filter: all|songs|videos|albums|artists|playlists|community-playlists|podcasts|episodes|profiles")
	maxPages := flag.Int("pages", 1, "Maximum pages to fetch")
	gl := flag.String("gl", "", "Region code override (e.g. US)")
	hl := flag.String("hl", "", "Language code override (e.g. en)")
	cookieFile := flag.String("cookie-file", "", "Optional path to a Cookie header file")
	timeout := flag.Duration("timeout", 30*time.Second, "Request timeout")
	flag.Parse()

	filter, ok := parseFilter(*filterName)
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown filter %q\n", *filterName)
		os.Exit(2)
	}
	if *maxPages < 1 {
		fmt.Fprintln(os.Stderr, "-pages must be >= 1")
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	it := innertubex.New(&http.Client{})
	defer it.Close()
	if err := applySessionOpts(it, *gl, *hl, *cookieFile); err != nil {
		fmt.Fprintf(os.Stderr, "setup error: %v\n", err)
		os.Exit(2)
	}

	first, err := pages.GetSearchPage(ctx, it, *query, filter)
	if err != nil {
		fmt.Fprintf(os.Stderr, "search failed: %v\n", err)
		os.Exit(1)
	}

	firstItems := pages.ItemsPage[pages.YTItem]{
		Items:        first.Items(),
		Continuation: first.Continuation,
	}
	pageNum := 0
	total := 0
	for items, err := range pages.ContinuationSeq(firstItems, *maxPages, func(c pages.PageContinuation) (pages.ItemsPage[pages.YTItem], error) {
		return pages.MoreSearchResults(ctx, it, c)
	}) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "continuation failed: %v\n", err)
			os.Exit(1)
		}
		pageNum++
		fmt.Printf("=== Page %d (%d items) ===\n", pageNum, len(items))
		for _, item := range items {
			total++
			fmt.Printf("%2d. %s\n", total, formatItem(item))
		}
	}
	if total == 0 {
		fmt.Println("No items found.")
	}
}

func parseFilter(name string) (pages.SearchFilter, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "all":
		return "", true
	case "songs":
		return pages.SearchFilterSongs, true
	case "videos":
		return pages.SearchFilterVideos, true
	case "albums":
		return pages.SearchFilterAlbums, true
	case "artists":
		return pages.SearchFilterArtists, true
	case "playlists", "featured-playlists":
		return pages.SearchFilterFeaturedPlaylists, true
	case "community-playlists":
		return pages.SearchFilterCommunityPlaylists, true
	case "podcasts":
		return pages.SearchFilterPodcasts, true
	case "episodes":
		return pages.SearchFilterEpisodes, true
	case "profiles":
		return pages.SearchFilterProfiles, true
	default:
		return "", false
	}
}

func applySessionOpts(it *innertubex.InnerTube, gl, hl, cookieFile string) error {
	if gl != "" || hl != "" {
		loc := it.Locale()
		if gl != "" {
			loc.GL = strings.ToUpper(gl)
		}
		if hl != "" {
			loc.HL = hl
		}
		it.SetLocale(loc)
	}
	if cookieFile != "" {
		raw, err := os.ReadFile(cookieFile)
		if err != nil {
			return err
		}
		if err := it.SetCookie(strings.TrimSpace(string(raw))); err != nil {
			return err
		}
	}
	return nil
}

func formatArtists(refs []pages.ArtistRef) string {
	names := make([]string, 0, len(refs))
	for _, a := range refs {
		if a.Name != "" {
			names = append(names, a.Name)
		}
	}
	return strings.Join(names, ", ")
}

func formatDuration(sec *int) string {
	if sec == nil {
		return ""
	}
	return fmt.Sprintf(" [%d:%02d]", *sec/60, *sec%60)
}

func formatItem(it pages.YTItem) string {
	switch x := it.(type) {
	case pages.SongItem:
		line := fmt.Sprintf("[song] %s | %s", x.ID, x.Title)
		if by := formatArtists(x.Artists); by != "" {
			line += " — " + by
		}
		if x.Album != nil && x.Album.Name != "" {
			line += " (" + x.Album.Name + ")"
		}
		if x.Explicit {
			line += " [E]"
		}
		return line + formatDuration(x.DurationSeconds)
	case pages.EpisodeItem:
		line := fmt.Sprintf("[episode] %s | %s", x.ID, x.Title)
		if x.Author != nil && x.Author.Name != "" {
			line += " — " + x.Author.Name
		}
		if x.DurationSeconds != nil {
			line += formatDuration(x.DurationSeconds)
		} else if x.DurationText != "" {
			line += " [" + x.DurationText + "]"
		}
		return line
	case pages.AlbumItem:
		line := fmt.Sprintf("[album] %s | %s", x.ID, x.Title)
		if by := formatArtists(x.Artists); by != "" {
			line += " — " + by
		}
		if x.Year != nil {
			line += fmt.Sprintf(" (%d)", *x.Year)
		}
		if x.Explicit {
			line += " [E]"
		}
		return line
	case pages.ArtistItem:
		line := fmt.Sprintf("[artist] %s | %s", x.ID, x.Title)
		if x.Subtitle != "" {
			line += " — " + x.Subtitle
		}
		return line
	case pages.PlaylistItem:
		line := fmt.Sprintf("[playlist] %s | %s", x.PlaylistID(), x.Title)
		if x.Author != nil && x.Author.Name != "" {
			line += " — " + x.Author.Name
		}
		if x.Subtitle != "" {
			line += " (" + x.Subtitle + ")"
		}
		return line
	case pages.PodcastItem:
		line := fmt.Sprintf("[podcast] %s | %s", x.ID, x.Title)
		if x.Author != nil && x.Author.Name != "" {
			line += " — " + x.Author.Name
		}
		return line
	case pages.BrowseLink:
		return fmt.Sprintf("[link] %s | %s", x.ID, x.Title)
	default:
		return fmt.Sprintf("%s | %s", it.ItemID(), it.ItemTitle())
	}
}
