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
	"github.com/miukyo/innertubex/utils"
)

func main() {
	mode := flag.String("mode", "home", "Mode: home|charts|moods|album|artist|playlist|podcast|queue|lyrics")
	rawID := flag.String("id", "", "Entity/video ID or YouTube/YouTube Music URL (required for album|artist|playlist|podcast|queue|lyrics)")
	gl := flag.String("gl", "", "Region code override (e.g. US)")
	hl := flag.String("hl", "", "Language code override (e.g. en)")
	cookieFile := flag.String("cookie-file", "", "Optional path to a Cookie header file")
	timeout := flag.Duration("timeout", 30*time.Second, "Request timeout")
	flag.Parse()

	m := strings.ToLower(strings.TrimSpace(*mode))
	id := resolveID(*rawID)

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	it := innertubex.New(&http.Client{})
	defer it.Close()
	if err := applySessionOpts(it, *gl, *hl, *cookieFile); err != nil {
		fmt.Fprintf(os.Stderr, "setup error: %v\n", err)
		os.Exit(2)
	}
	setLogin := *cookieFile != ""

	var err error
	switch m {
	case "home":
		var page pages.BrowsePage
		page, err = pages.Home(ctx, it, "")
		if err == nil {
			printBrowsePage(page)
		}
	case "charts":
		var page pages.BrowsePage
		page, err = pages.Charts(ctx, it, "")
		if err == nil {
			printBrowsePage(page)
		}
	case "moods":
		var page pages.BrowsePage
		page, err = pages.MoodsAndGenres(ctx, it)
		if err == nil {
			printBrowsePage(page)
		}
	case "album":
		if id == "" {
			failUsage("-id is required for mode=album (e.g. MPREb_...)")
		}
		var page *pages.AlbumPage
		page, err = pages.GetAlbumPage(ctx, it, id)
		if err == nil && page != nil {
			fmt.Printf("Album: %s (%s)\n", page.Album.Title, page.Album.ID)
			if page.Type != "" {
				fmt.Printf("Type:  %s\n", page.Type)
			}
			for i, s := range page.Songs {
				fmt.Printf("%2d. %s | %s%s\n", i+1, s.ID, s.Title, formatDuration(s.DurationSeconds))
			}
			printSections(page.Sections)
		}
	case "artist":
		if id == "" {
			failUsage("-id is required for mode=artist (e.g. UC...)")
		}
		var page *pages.ArtistPage
		page, err = pages.GetArtistPage(ctx, it, id)
		if err == nil && page != nil {
			fmt.Printf("Artist: %s (%s)\n", page.Artist.Title, page.Artist.ID)
			if page.SubscriberCountText != "" {
				fmt.Printf("Subscribers: %s\n", page.SubscriberCountText)
			}
			printSections(page.Sections)
		}
	case "playlist":
		if id == "" {
			failUsage("-id is required for mode=playlist (e.g. PL... or VL...)")
		}
		var page *pages.PlaylistPage
		page, err = pages.GetPlaylistPage(ctx, it, id, setLogin)
		if err == nil && page != nil {
			fmt.Printf("Playlist: %s (%s)\n", page.Playlist.Title, page.Playlist.PlaylistID())
			if page.CountText != "" {
				fmt.Printf("Count: %s\n", page.CountText)
			}
			for i, item := range page.Items.Items {
				fmt.Printf("%2d. %s\n", i+1, formatItem(item))
			}
			printSections(page.Sections)
		}
	case "podcast":
		if id == "" {
			failUsage("-id is required for mode=podcast")
		}
		var page *pages.PodcastPage
		page, err = pages.GetPodcastPage(ctx, it, id, setLogin)
		if err == nil && page != nil {
			fmt.Printf("Podcast: %s (%s)\n", page.Podcast.Title, page.Podcast.ID)
			for i, ep := range page.Episodes.Items {
				fmt.Printf("%2d. %s\n", i+1, formatItem(ep))
			}
		}
	case "queue":
		if id == "" {
			failUsage("-id is required for mode=queue (video ID or URL)")
		}
		var q pages.WatchQueue
		q, err = pages.GetWatchQueue(ctx, it, id, "", "")
		if err == nil {
			fmt.Printf("Queue (%d items, lyricsBrowseID=%q, relatedBrowseID=%q)\n", len(q.Items.Items), q.LyricsBrowseID, q.RelatedBrowseID)
			for i, s := range q.Items.Items {
				marker := "  "
				if q.CurrentIndex != nil && i == *q.CurrentIndex {
					marker = "> "
				}
				fmt.Printf("%s%2d. %s | %s%s\n", marker, i+1, s.ID, s.Title, formatDuration(s.DurationSeconds))
			}
		}
	case "lyrics":
		if id == "" {
			failUsage("-id is required for mode=lyrics (video ID or URL)")
		}
		var synced *pages.SyncedLyrics
		synced, err = pages.SyncedLyricsForVideo(ctx, it, id)
		if err == nil && synced != nil && len(synced.Lines) > 0 {
			fmt.Printf("Synced lyrics (%d lines):\n", len(synced.Lines))
			for _, ln := range synced.Lines {
				fmt.Printf("[%s] %s\n", formatMillis(ln.StartMillis), ln.Text)
			}
			break
		}
		var plain *pages.Lyrics
		plain, err = pages.LyricsForVideo(ctx, it, id)
		if err == nil {
			if plain == nil || strings.TrimSpace(plain.Text) == "" {
				fmt.Println("No lyrics available.")
			} else {
				fmt.Println(plain.Text)
			}
		}
	default:
		failUsage(fmt.Sprintf("unknown mode %q", *mode))
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "browse failed: %v\n", err)
		os.Exit(1)
	}
}

func resolveID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if parsed, ok := utils.ParseYouTubeURL(trimmed); ok {
		return parsed.ID
	}
	return trimmed
}

func failUsage(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(2)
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

func printBrowsePage(page pages.BrowsePage) {
	if page.Title != "" {
		fmt.Printf("Title: %s\n", page.Title)
	}
	if len(page.Chips) > 0 {
		names := make([]string, 0, len(page.Chips))
		for _, c := range page.Chips {
			names = append(names, c.Title)
		}
		fmt.Printf("Chips: %s\n", strings.Join(names, ", "))
	}
	printSections(page.Sections)
}

func printSections(sections []pages.Section) {
	for _, sec := range sections {
		title := sec.Title
		if title == "" {
			title = "(untitled)"
		}
		fmt.Printf("\n=== %s (%d items) ===\n", title, len(sec.Items))
		limit := min(len(sec.Items), 10)
		for i := 0; i < limit; i++ {
			fmt.Printf("  - %s\n", formatItem(sec.Items[i]))
		}
		if len(sec.Items) > limit {
			fmt.Printf("  ... (%d more)\n", len(sec.Items)-limit)
		}
	}
}

func formatMillis(ms int64) string {
	totalSec := ms / 1000
	return fmt.Sprintf("%02d:%02d.%03d", totalSec/60, totalSec%60, ms%1000)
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
		return fmt.Sprintf("[song] %s | %s%s", x.ID, x.Title, formatDuration(x.DurationSeconds))
	case pages.EpisodeItem:
		return fmt.Sprintf("[episode] %s | %s%s", x.ID, x.Title, formatDuration(x.DurationSeconds))
	case pages.AlbumItem:
		return fmt.Sprintf("[album] %s | %s", x.ID, x.Title)
	case pages.ArtistItem:
		return fmt.Sprintf("[artist] %s | %s", x.ID, x.Title)
	case pages.PlaylistItem:
		return fmt.Sprintf("[playlist] %s | %s", x.PlaylistID(), x.Title)
	case pages.PodcastItem:
		return fmt.Sprintf("[podcast] %s | %s", x.ID, x.Title)
	case pages.BrowseLink:
		return fmt.Sprintf("[link] %s | %s", x.ID, x.Title)
	default:
		return fmt.Sprintf("%s | %s", it.ItemID(), it.ItemTitle())
	}
}
