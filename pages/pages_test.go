package pages

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/models"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func okJSON(body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode:    200,
		Status:        "200 OK",
		Header:        h,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func mustObj(t *testing.T, raw string) *jObj {
	t.Helper()
	o, err := decodeOrderedObject(raw)
	if err != nil {
		t.Fatalf("decodeOrderedObject: %v", err)
	}
	return o
}

func TestPageContinuationRedaction(t *testing.T) {
	c := PageContinuation{Token: "private-token", VisitorData: "private-visitor"}
	s := c.String()
	if strings.Contains(s, "private-token") || strings.Contains(s, "private-visitor") {
		t.Fatalf("PageContinuation.String() leaked values: %q", s)
	}
}

func TestParseClock(t *testing.T) {
	if d := parseClock("3:45"); d == nil || *d != 225 {
		t.Fatalf("3:45 => %v, want 225", d)
	}
	if d := parseClock("1:02:03"); d == nil || *d != 3723 {
		t.Fatalf("1:02:03 => %v, want 3723", d)
	}
	if parseClock("52 min") != nil || parseClock("2021") != nil {
		t.Fatal("non-clock duration should return nil")
	}
}

func TestParseBrowseArtistAlbumPlaylistPodcastSearchQueueLyrics(t *testing.T) {
	homeJSON := `{
		"contents":{"sectionListRenderer":{
			"contents":[{"musicCarouselShelfRenderer":{
				"header":{"musicCarouselShelfBasicHeaderRenderer":{
					"title":{"runs":[{"text":"Quick picks"}]},
					"moreContentButton":{"buttonRenderer":{"navigationEndpoint":{"browseEndpoint":{"browseId":"FEmusic_more"}}}}
				}},
				"contents":[
					{"musicResponsiveListItemRenderer":{
						"flexColumns":[
							{"musicResponsiveListItemFlexColumnRenderer":{"text":{"runs":[{"text":"Song 1","navigationEndpoint":{"watchEndpoint":{"videoId":"vid1","watchEndpointMusicSupportedConfigs":{"watchEndpointMusicConfig":{"musicVideoType":"MUSIC_VIDEO_TYPE_ATV"}}}}}]}}},
							{"musicResponsiveListItemFlexColumnRenderer":{"text":{"runs":[{"text":"Artist One","navigationEndpoint":{"browseEndpoint":{"browseId":"UCartist1","browseEndpointContextSupportedConfigs":{"browseEndpointContextMusicConfig":{"pageType":"MUSIC_PAGE_TYPE_ARTIST"}}}}},{"text":" • "},{"text":"Album One","navigationEndpoint":{"browseEndpoint":{"browseId":"MPREbalbum1","browseEndpointContextSupportedConfigs":{"browseEndpointContextMusicConfig":{"pageType":"MUSIC_PAGE_TYPE_ALBUM"}}}}},{"text":" • "},{"text":"3:45"}]}}}
						],
						"badges":[{"musicInlineBadgeRenderer":{"icon":{"iconType":"MUSIC_EXPLICIT_BADGE"}}}],
						"thumbnail":{"musicThumbnailRenderer":{"thumbnail":{"thumbnails":[{"url":"https://example.invalid/s.jpg"},{"url":"https://example.invalid/l.jpg"}]}}}
					}},
					{"musicTwoRowItemRenderer":{
						"title":{"runs":[{"text":"Album One"}]},
						"subtitle":{"runs":[{"text":"Artist One","navigationEndpoint":{"browseEndpoint":{"browseId":"UCartist1"}}},{"text":" • "},{"text":"2021"}]},
						"navigationEndpoint":{"browseEndpoint":{"browseId":"MPREbalbum1"}},
						"thumbnailOverlay":{"musicItemThumbnailOverlayRenderer":{"content":{"musicPlayButtonRenderer":{"playNavigationEndpoint":{"watchPlaylistEndpoint":{"playlistId":"OLAK5uy_a1"}}}}}}
					}}
				]
			}}],
			"continuations":[{"nextContinuationData":{"continuation":"sec-next"}}]
		}},
		"header":{"chipCloudRenderer":{"chips":[{"chipCloudChipRenderer":{"text":{"runs":[{"text":"Relax"}]},"navigationEndpoint":{"browseEndpoint":{"browseId":"FEmusic_home","params":"chip-p"}}}}]}}
	}`
	bp := parseBrowsePage(mustObj(t, homeJSON))
	if len(bp.Chips) != 1 || bp.Chips[0].Params != "chip-p" {
		t.Fatalf("unexpected chips: %+v", bp.Chips)
	}
	if bp.Continuation == nil || bp.Continuation.Token != "sec-next" {
		t.Fatalf("unexpected cont: %+v", bp.Continuation)
	}
	sec := bp.Sections[0]
	song, ok := sec.Items[0].(SongItem)
	if !ok || song.ID != "vid1" || !song.Explicit || song.DurationSeconds == nil || *song.DurationSeconds != 225 || song.Thumbnail != "https://example.invalid/l.jpg" {
		t.Fatalf("unexpected song: %+v", sec.Items[0])
	}
	alb, ok := sec.Items[1].(AlbumItem)
	if !ok || alb.Year == nil || *alb.Year != 2021 || alb.PlaylistID != "OLAK5uy_a1" {
		t.Fatalf("unexpected album: %+v", sec.Items[1])
	}

	// Mood with leftStripeColor
	moodJSON := `{"contents":{"gridRenderer":{"items":[{"musicNavigationButtonRenderer":{"buttonText":{"simpleText":"Chill"},"solid":{"leftStripeColor":4283453520},"clickCommand":{"browseEndpoint":{"browseId":"FEmusic_moods_and_genres_category","params":"mp"}}}}]}}}`
	mood := parseBrowsePage(mustObj(t, moodJSON)).Sections[0].Items[0].(BrowseLink)
	if mood.Color == nil || *mood.Color != 4283453520 {
		t.Fatalf("unexpected mood color: %+v", mood)
	}

	// Artist fills its own albums
	artistJSON := `{"header":{"musicImmersiveHeaderRenderer":{"title":{"simpleText":"Artist One"},"subscriptionButton":{"subscribeButtonRenderer":{"subscriberCountText":{"simpleText":"1M"}}}}},"contents":{"musicCarouselShelfRenderer":{"contents":[{"musicTwoRowItemRenderer":{"title":{"simpleText":"Self Album"},"subtitle":{"runs":[{"text":"2022"}]},"navigationEndpoint":{"browseEndpoint":{"browseId":"MPREb2"}}}}]}}}`
	ap := parseArtistPage(mustObj(t, artistJSON), "UCartist1")
	if ap == nil || ap.SubscriberCountText != "1M" || len(ap.Sections[0].Items[0].(AlbumItem).Artists) != 1 {
		t.Fatalf("unexpected artist page: %+v", ap)
	}

	// Album fills track metadata
	albumJSON := `{"header":{"musicResponsiveHeaderRenderer":{"title":{"simpleText":"Album One"},"straplineTextOne":{"runs":[{"text":"Artist One","navigationEndpoint":{"browseEndpoint":{"browseId":"UCartist1"}}}]},"subtitle":{"runs":[{"text":"Album"},{"text":" • "},{"text":"2021"}]},"description":{"musicDescriptionShelfRenderer":{"description":{"simpleText":"About"}}},"thumbnail":{"musicThumbnailRenderer":{"thumbnail":{"thumbnails":[{"url":"https://example.invalid/a.jpg"}]}}}}},"contents":{"musicShelfRenderer":{"contents":[{"musicResponsiveListItemRenderer":{"flexColumns":[{"musicResponsiveListItemFlexColumnRenderer":{"text":{"simpleText":"Track 1"}}}],"playlistItemData":{"videoId":"t1"},"fixedColumns":[{"musicResponsiveListItemFixedColumnRenderer":{"text":{"simpleText":"3:10"}}}]}}]}}}`
	albp := parseAlbumPage(mustObj(t, albumJSON), "MPREb1")
	if albp == nil || albp.Type != "Album" || len(albp.Songs) != 1 || albp.Songs[0].Album.ID != "MPREb1" || albp.Songs[0].Thumbnail != "https://example.invalid/a.jpg" {
		t.Fatalf("unexpected album page: %+v", albp)
	}

	// Playlist, podcast, search, items, queue, lyrics, synced lyrics
	if parseAlbumPage(mustObj(t, `{}`), "MPREbx") != nil || parsePlaylistPage(mustObj(t, `{}`), "VLx") != nil {
		t.Fatal("missing header should return nil")
	}
	podJSON := `{"header":{"musicResponsiveHeaderRenderer":{"title":{"simpleText":"Show"},"straplineTextOne":{"runs":[{"text":"Host","navigationEndpoint":{"browseEndpoint":{"browseId":"UChost"}}}]}}},"contents":{"musicShelfRenderer":{"contents":[{"musicMultiRowListItemRenderer":{"title":{"simpleText":"Ep 1"},"subtitle":{"simpleText":"3 days ago"},"onTap":{"watchEndpoint":{"videoId":"ep1","playlistSetVideoId":"set-ep"}},"playbackProgress":{"musicPlaybackProgressRenderer":{"durationText":{"simpleText":" • 52 min"}}}}}],"continuations":[{"nextContinuationData":{"continuation":"ep-next"}}]}}}`
	pod := parsePodcastPage(mustObj(t, podJSON), "MPSP1")
	if pod == nil || len(pod.Episodes.Items) != 1 || pod.Episodes.Items[0].DurationText != "52 min" || pod.Episodes.Items[0].DurationSeconds != nil {
		t.Fatalf("unexpected podcast page: %+v", pod)
	}

	searchJSON := `{"contents":{"itemSectionRenderer":{"contents":[{"musicResponsiveListItemRenderer":{"flexColumns":[{"musicResponsiveListItemFlexColumnRenderer":{"text":{"simpleText":"Hit"}}},{"musicResponsiveListItemFlexColumnRenderer":{"text":{"runs":[{"text":"Song"},{"text":" • "},{"text":"3:00"}]}}}],"playlistItemData":{"videoId":"sv1"}}}]}}}`
	sp := parseSearchPage(mustObj(t, searchJSON))
	if len(sp.Items()) != 1 || len(sp.Items()[0].(SongItem).Artists) != 0 {
		t.Fatalf("unlinked type label should be dropped in unfiltered search: %+v", sp.Items())
	}

	appendJSON := `{"onResponseReceivedActions":[{"appendContinuationItemsAction":{"continuationItems":[{"musicResponsiveListItemRenderer":{"title":{"simpleText":"Next Song"},"playlistItemData":{"videoId":"ns1"}}},{"continuationItemRenderer":{"continuationEndpoint":{"continuationCommand":{"token":"app-next"}}}}]}}]}`
	ip := parseItemsPage(mustObj(t, appendJSON))
	if len(ip.Items) != 1 || ip.Continuation == nil || ip.Continuation.Token != "app-next" {
		t.Fatalf("unexpected appended items page: %+v", ip)
	}

	qJSON := `{"playlistPanelRenderer":{"contents":[{"playlistPanelVideoRenderer":{"title":{"simpleText":"Q1"},"videoId":"qv1","selected":true}}],"continuations":[{"nextRadioContinuationData":{"continuation":"q-next"}}]},"tabs":[{"tabRenderer":{"endpoint":{"browseEndpoint":{"browseId":"MPLYt1"}}}},{"tabRenderer":{"unselectable":true,"endpoint":{"browseEndpoint":{"browseId":"MPLYbad"}}}}]}`
	q := parseWatchQueue(mustObj(t, qJSON))
	if q.CurrentIndex == nil || *q.CurrentIndex != 0 || q.LyricsBrowseID != "MPLYt1" || q.Items.Continuation.Token != "q-next" {
		t.Fatalf("unexpected watch queue: %+v", q)
	}

	if l := parseLyrics(mustObj(t, `{"musicDescriptionShelfRenderer":{"description":{"simpleText":"line1\nline2"}}}`)); l == nil || l.Text != "line1\nline2" {
		t.Fatalf("unexpected lyrics: %+v", l)
	}
	sl := parseSyncedLyrics(mustObj(t, `{"timedLyricsModel":{"lyricsData":{"timedLyricsData":[{"lyricLine":"hello","cueRange":{"startTimeMilliseconds":"100","endTimeMilliseconds":"500"}}]}}}`))
	if sl == nil || len(sl.Lines) != 1 || sl.Lines[0].EndMillis != 500 {
		t.Fatalf("unexpected synced lyrics: %+v", sl)
	}
}

func TestContinuationVisitorPreservationAndSeqCycleGuard(t *testing.T) {
	for _, regionOverride := range []bool{false, true} {
		var initialPages, contIdx int
		it := innertubex.New(&http.Client{Transport: rtFunc(func(req *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(req.Body)
			var payload map[string]any
			_ = json.Unmarshal(raw, &payload)
			tok, _ := payload["continuation"].(string)
			cl := payload["context"].(map[string]any)["client"].(map[string]any)
			gotVD, _ := cl["visitorData"].(string)
			gotHdr := req.Header.Get("X-Goog-Visitor-Id")
			var wantVD string
			if tok == "" {
				if !regionOverride {
					wantVD = "session-visitor"
				}
			} else {
				wantVD = []string{"page-1", "page-2", "page-2"}[contIdx]
				contIdx++
			}
			if gotVD != wantVD || gotHdr != wantVD {
				t.Errorf("regionOverride=%t tok=%q: got vd=%q hdr=%q, want %q", regionOverride, tok, gotVD, gotHdr, wantVD)
			}
			var rc string
			var next string
			switch tok {
			case "":
				initialPages++
				rc = `"responseContext":{"visitorData":"page-` + string(rune('0'+initialPages)) + `"},`
				next = "first"
			case "first":
				rc = ""
				next = "second"
			default:
				rc = `"responseContext":{"visitorData":"rotated-visitor"},`
				next = "second"
			}
			body := `{` + rc + `"contents":{"sectionListRenderer":{"contents":[{"musicShelfRenderer":{"contents":[{"musicResponsiveListItemRenderer":{"title":{"simpleText":"S"},"playlistItemData":{"videoId":"v1"}}}],"continuations":[{"nextContinuationData":{"continuation":"` + next + `"}}]}}],"continuations":[{"nextContinuationData":{"continuation":"` + next + `"}}]}}}`
			return okJSON(body), nil
		})})
		it.SetLocale(models.YouTubeLocale{GL: "FR", HL: "fr-FR"})
		it.SetVisitorData("session-visitor")
		it.SetRegionOverrideActive(regionOverride)
		orig := it.SessionSnapshot()

		p1, err := Home(context.Background(), it, "")
		if err != nil {
			t.Fatal(err)
		}
		p2, err := Home(context.Background(), it, "")
		if err != nil {
			t.Fatal(err)
		}
		if p1.Continuation.VisitorData != "page-1" || p2.Continuation.VisitorData != "page-2" {
			t.Fatalf("unexpected initial cursors")
		}
		m1, err := MoreSections(context.Background(), it, *p1.Continuation, false)
		if err != nil || m1.Continuation.VisitorData != "page-1" {
			t.Fatalf("expected omitted visitorData preserved as page-1, got %+v err=%v", m1.Continuation, err)
		}
		m2, err := MoreSections(context.Background(), it, *p2.Continuation, false)
		if err != nil || m2.Continuation.VisitorData != "page-2" {
			t.Fatalf("expected page-2 preserved, got %+v err=%v", m2.Continuation, err)
		}
		m3, err := MoreSections(context.Background(), it, *m2.Continuation, false)
		if err != nil || m3.Continuation.VisitorData != "rotated-visitor" {
			t.Fatalf("expected rotated-visitor, got %+v err=%v", m3.Continuation, err)
		}
		if it.SessionSnapshot() != orig {
			t.Fatal("continuation calls mutated InnerTube session")
		}
		it.Close()
	}

	// ContinuationSeq cycle guard & maxPages cap
	var calls int
	var collected [][]int
	seq := ContinuationSeq(ItemsPage[int]{Items: []int{1}, Continuation: &PageContinuation{Token: "a"}}, 10, func(c PageContinuation) (ItemsPage[int], error) {
		calls++
		if c.Token == "a" {
			return ItemsPage[int]{Items: []int{2}, Continuation: &PageContinuation{Token: "b"}}, nil
		}
		return ItemsPage[int]{Items: []int{3}, Continuation: &PageContinuation{Token: "a"}}, nil
	})
	for items, err := range seq {
		if err != nil {
			t.Fatal(err)
		}
		collected = append(collected, items)
	}
	if calls != 2 || len(collected) != 3 {
		t.Fatalf("cycle guard failed: calls=%d collected=%v", calls, collected)
	}

	// maxPages=2 stops after 2 emitted pages
	calls = 0
	collected = nil
	seq2 := ContinuationSeq(ItemsPage[int]{Items: []int{1}, Continuation: &PageContinuation{Token: "t1"}}, 2, func(c PageContinuation) (ItemsPage[int], error) {
		calls++
		return ItemsPage[int]{Items: []int{calls + 1}, Continuation: &PageContinuation{Token: c.Token + "x"}}, nil
	})
	for items, err := range seq2 {
		if err != nil {
			t.Fatal(err)
		}
		collected = append(collected, items)
	}
	if calls != 1 || len(collected) != 2 {
		t.Fatalf("maxPages=2 failed: calls=%d collected=%v", calls, collected)
	}
}
