package pages

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"strings"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/models"
)

const maxPageBytes = 4 * 1024 * 1024

func parsePage[T any](
	ctx context.Context,
	it *innertubex.InnerTube,
	continuation *PageContinuation,
	reqFn func() (*http.Response, error),
	parseFn func(*jObj) T,
) (T, error) {
	var zero T
	if continuation == nil {
		_, _ = it.FetchFreshVisitorDataForSession(ctx, it.SessionSnapshot(), false)
	}
	resp, err := reqFn()
	if err != nil {
		return zero, err
	}
	raw, err := innertubex.ReadTextLimited(resp, maxPageBytes)
	if err != nil {
		return zero, err
	}
	root, err := decodeOrderedObject(raw)
	if err != nil {
		return zero, err
	}
	rc := getObj(root, "responseContext")
	visitor := getStrOrEmpty(rc, "visitorData")
	if strings.TrimSpace(visitor) == "" && continuation != nil {
		visitor = continuation.VisitorData
	}
	if visitor != "" {
		if rc == nil {
			rc = &jObj{}
		} else {
			rc = rc.cloneWith("visitorData", visitor)
		}
		rc.set("visitorData", visitor)
		root = root.cloneWith("responseContext", rc)
	}
	return parseFn(root), nil
}

func GetBrowsePage(ctx context.Context, it *innertubex.InnerTube, browseID, params string, setLogin bool) (BrowsePage, error) {
	return parsePage(ctx, it, nil, func() (*http.Response, error) {
		return it.Browse(ctx, models.ClientWebRemix, browseID, params, "", setLogin)
	}, parseBrowsePage)
}

func Home(ctx context.Context, it *innertubex.InnerTube, params string) (BrowsePage, error) {
	return GetBrowsePage(ctx, it, "FEmusic_home", params, false)
}

func Charts(ctx context.Context, it *innertubex.InnerTube, params string) (BrowsePage, error) {
	return GetBrowsePage(ctx, it, "FEmusic_charts", params, false)
}

func MoodsAndGenres(ctx context.Context, it *innertubex.InnerTube) (BrowsePage, error) {
	return GetBrowsePage(ctx, it, "FEmusic_moods_and_genres", "", false)
}

func MoreSections(ctx context.Context, it *innertubex.InnerTube, cont PageContinuation, setLogin bool) (BrowsePage, error) {
	return parsePage(ctx, it, &cont, func() (*http.Response, error) {
		return it.BrowseWithVisitor(ctx, models.ClientWebRemix, "", "", cont.Token, setLogin, cont.VisitorData)
	}, parseBrowsePage)
}

func GetArtistPage(ctx context.Context, it *innertubex.InnerTube, browseID string) (*ArtistPage, error) {
	return parsePage(ctx, it, nil, func() (*http.Response, error) {
		return it.Browse(ctx, models.ClientWebRemix, browseID, "", "", false)
	}, func(root *jObj) *ArtistPage { return parseArtistPage(root, browseID) })
}

func GetAlbumPage(ctx context.Context, it *innertubex.InnerTube, browseID string) (*AlbumPage, error) {
	return parsePage(ctx, it, nil, func() (*http.Response, error) {
		return it.Browse(ctx, models.ClientWebRemix, browseID, "", "", false)
	}, func(root *jObj) *AlbumPage { return parseAlbumPage(root, browseID) })
}

func GetPlaylistPage(ctx context.Context, it *innertubex.InnerTube, playlistID string, setLogin bool) (*PlaylistPage, error) {
	browseID := playlistID
	if !strings.HasPrefix(browseID, "VL") {
		browseID = "VL" + browseID
	}
	return parsePage(ctx, it, nil, func() (*http.Response, error) {
		return it.Browse(ctx, models.ClientWebRemix, browseID, "", "", setLogin)
	}, func(root *jObj) *PlaylistPage { return parsePlaylistPage(root, browseID) })
}

func GetPodcastPage(ctx context.Context, it *innertubex.InnerTube, browseID string, setLogin bool) (*PodcastPage, error) {
	return parsePage(ctx, it, nil, func() (*http.Response, error) {
		return it.Browse(ctx, models.ClientWebRemix, browseID, "", "", setLogin)
	}, func(root *jObj) *PodcastPage { return parsePodcastPage(root, browseID) })
}

func MoreItems(ctx context.Context, it *innertubex.InnerTube, cont PageContinuation, setLogin bool) (ItemsPage[YTItem], error) {
	return parsePage(ctx, it, &cont, func() (*http.Response, error) {
		return it.BrowseWithVisitor(ctx, models.ClientWebRemix, "", "", cont.Token, setLogin, cont.VisitorData)
	}, parseItemsPage)
}

func MoreEpisodes(ctx context.Context, it *innertubex.InnerTube, cont PageContinuation, setLogin bool) (ItemsPage[EpisodeItem], error) {
	page, err := MoreItems(ctx, it, cont, setLogin)
	if err != nil {
		return ItemsPage[EpisodeItem]{}, err
	}
	var eps []EpisodeItem
	for _, it := range page.Items {
		if ep, ok := it.(EpisodeItem); ok {
			eps = append(eps, ep)
		}
	}
	return ItemsPage[EpisodeItem]{Items: eps, Continuation: page.Continuation}, nil
}

func GetSearchPage(ctx context.Context, it *innertubex.InnerTube, query string, filter SearchFilter) (SearchPage, error) {
	return parsePage(ctx, it, nil, func() (*http.Response, error) {
		return it.SearchWithVisitor(ctx, models.ClientWebRemix, query, string(filter), "", nil, "")
	}, parseSearchPage)
}

func MoreSearchResults(ctx context.Context, it *innertubex.InnerTube, cont PageContinuation) (ItemsPage[YTItem], error) {
	return parsePage(ctx, it, &cont, func() (*http.Response, error) {
		return it.SearchWithVisitor(ctx, models.ClientWebRemix, "", "", cont.Token, nil, cont.VisitorData)
	}, parseItemsPage)
}

func GetWatchQueue(ctx context.Context, it *innertubex.InnerTube, videoID, playlistID, params string) (WatchQueue, error) {
	if videoID == "" && playlistID == "" {
		return WatchQueue{}, errors.New("a video or playlist ID is required")
	}
	return parsePage(ctx, it, nil, func() (*http.Response, error) {
		return it.Next(ctx, models.ClientWebRemix, videoID, playlistID, "", nil, params, "", "")
	}, parseWatchQueue)
}

func MoreQueue(ctx context.Context, it *innertubex.InnerTube, cont PageContinuation, playlistID string) (ItemsPage[SongItem], error) {
	q, err := parsePage(ctx, it, &cont, func() (*http.Response, error) {
		return it.Next(ctx, models.ClientWebRemix, "", playlistID, "", nil, "", cont.Token, cont.VisitorData)
	}, parseWatchQueue)
	if err != nil {
		return ItemsPage[SongItem]{}, err
	}
	return q.Items, nil
}

func GetLyrics(ctx context.Context, it *innertubex.InnerTube, browseID string) (*Lyrics, error) {
	return parsePage(ctx, it, nil, func() (*http.Response, error) {
		return it.Browse(ctx, models.ClientWebRemix, browseID, "", "", false)
	}, parseLyrics)
}

func LyricsForVideo(ctx context.Context, it *innertubex.InnerTube, videoID string) (*Lyrics, error) {
	q, err := GetWatchQueue(ctx, it, videoID, "", "")
	if err != nil || q.LyricsBrowseID == "" {
		return nil, err
	}
	return GetLyrics(ctx, it, q.LyricsBrowseID)
}

func GetSyncedLyrics(ctx context.Context, it *innertubex.InnerTube, browseID string) (*SyncedLyrics, error) {
	return parsePage(ctx, it, nil, func() (*http.Response, error) {
		return it.Browse(ctx, models.ClientIOSMusic, browseID, "", "", false)
	}, parseSyncedLyrics)
}

func SyncedLyricsForVideo(ctx context.Context, it *innertubex.InnerTube, videoID string) (*SyncedLyrics, error) {
	q, err := GetWatchQueue(ctx, it, videoID, "", "")
	if err != nil || q.LyricsBrowseID == "" {
		return nil, err
	}
	return GetSyncedLyrics(ctx, it, q.LyricsBrowseID)
}

// ContinuationSeq yields items page-by-page until continuation ends, a token
// repeats, or maxPages (defaulting to 100 when <= 0) is reached.
func ContinuationSeq[T any](
	first ItemsPage[T],
	maxPages int,
	next func(PageContinuation) (ItemsPage[T], error),
) iter.Seq2[[]T, error] {
	if maxPages <= 0 {
		maxPages = 100
	}
	return func(yield func([]T, error) bool) {
		seen := make(map[string]struct{})
		page := first
		pages := 1
		for {
			if !yield(page.Items, nil) {
				return
			}
			if page.Continuation == nil {
				return
			}
			tok := page.Continuation.Token
			if _, dup := seen[tok]; dup || pages >= maxPages {
				return
			}
			seen[tok] = struct{}{}
			nextPage, err := next(*page.Continuation)
			if err != nil {
				yield(nil, err)
				return
			}
			page = nextPage
			pages++
		}
	}
}
