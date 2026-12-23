package pages

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// Ordered JSON AST preserving document key order (matching Kotlin LinkedHashMap).
type jKV struct {
	key string
	val any
}

type jObj struct {
	entries []jKV
	byKey   map[string]int
}

func (o *jObj) get(key string) any {
	if o == nil {
		return nil
	}
	idx, ok := o.byKey[key]
	if !ok {
		return nil
	}
	return o.entries[idx].val
}

func (o *jObj) set(key string, val any) {
	if o.byKey == nil {
		o.byKey = make(map[string]int)
	}
	if idx, ok := o.byKey[key]; ok {
		o.entries[idx].val = val
		return
	}
	o.byKey[key] = len(o.entries)
	o.entries = append(o.entries, jKV{key: key, val: val})
}

func (o *jObj) cloneWith(key string, val any) *jObj {
	cp := &jObj{
		entries: make([]jKV, len(o.entries), len(o.entries)+1),
		byKey:   make(map[string]int, len(o.byKey)+1),
	}
	copy(cp.entries, o.entries)
	for k, v := range o.byKey {
		cp.byKey[k] = v
	}
	cp.set(key, val)
	return cp
}

func decodeOrderedObject(raw string) (*jObj, error) {
	dec := json.NewDecoder(bytes.NewBufferString(raw))
	dec.UseNumber()
	val, err := readOrderedValue(dec)
	if err != nil {
		return nil, errors.New("invalid response JSON")
	}
	obj, ok := val.(*jObj)
	if !ok || obj == nil {
		return nil, errors.New("invalid response JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("invalid response JSON")
	}
	return obj, nil
}

func readOrderedValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := &jObj{byKey: make(map[string]int)}
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := kTok.(string)
			if !ok {
				return nil, errors.New("expected string key")
			}
			v, err := readOrderedValue(dec)
			if err != nil {
				return nil, err
			}
			obj.set(key, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return obj, nil
	case '[':
		var arr []any
		for dec.More() {
			v, err := readOrderedValue(dec)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return arr, nil
	default:
		return nil, errors.New("unexpected delimiter")
	}
}

var (
	shelfKeys = map[string]struct{}{
		"musicCarouselShelfRenderer":          {},
		"musicImmersiveCarouselShelfRenderer": {},
		"musicShelfRenderer":                  {},
		"musicPlaylistShelfRenderer":          {},
		"musicCardShelfRenderer":              {},
		"gridRenderer":                        {},
		"musicShelfContinuation":              {},
		"musicPlaylistShelfContinuation":      {},
		"gridContinuation":                    {},
	}
	listShelfKeys = map[string]struct{}{
		"musicPlaylistShelfRenderer": {},
		"musicShelfRenderer":         {},
	}
	skippedKeys = map[string]struct{}{
		"responseContext":  {},
		"frameworkUpdates": {},
		"microformat":      {},
		"menu":             {},
		"trackingParams":   {},
	}
	headerKeys = map[string]struct{}{
		"musicImmersiveHeaderRenderer":  {},
		"musicVisualHeaderRenderer":     {},
		"musicDetailHeaderRenderer":     {},
		"musicResponsiveHeaderRenderer": {},
		"musicHeaderRenderer":           {},
	}
	playlistPrefixes = []string{"VL", "PL", "RD", "OLAK5uy_"}
	yearRegex        = regexp.MustCompile(`^\d{4}$`)
	clockRegex       = regexp.MustCompile(`^\d{1,3}(?::\d{2}){1,2}$`)
	separatorRun     = func() *jObj {
		o := &jObj{}
		o.set("text", " • ")
		return o
	}()
)

func parseClock(text string) *int {
	trimmed := strings.TrimSpace(text)
	if !clockRegex.MatchString(trimmed) {
		return nil
	}
	total := 0
	for _, part := range strings.Split(trimmed, ":") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil
		}
		total = total*60 + n
	}
	return &total
}

func asObj(v any) *jObj {
	o, _ := v.(*jObj)
	return o
}

func asArr(v any) []any {
	a, _ := v.([]any)
	return a
}

func getObj(v any, key string) *jObj {
	return asObj(asObj(v).get(key))
}

func getStr(v any, key string) (string, bool) {
	s, ok := asObj(v).get(key).(string)
	return s, ok
}

func getStrOrEmpty(v any, key string) string {
	s, _ := getStr(v, key)
	return s
}

func getBool(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}

func getLong(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := strconv.ParseInt(string(x), 10, 64)
		return n, err == nil
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func getRuns(v any) []*jObj {
	arr := asArr(asObj(v).get("runs"))
	if len(arr) == 0 {
		return nil
	}
	out := make([]*jObj, 0, len(arr))
	for _, el := range arr {
		if o := asObj(el); o != nil {
			out = append(out, o)
		}
	}
	return out
}

func getText(v any) string {
	o := asObj(v)
	if o == nil {
		return ""
	}
	if s, ok := getStr(o, "simpleText"); ok && strings.TrimSpace(s) != "" {
		return s
	}
	var b strings.Builder
	for _, el := range asArr(o.get("runs")) {
		b.WriteString(getStrOrEmpty(el, "text"))
	}
	res := b.String()
	if strings.TrimSpace(res) == "" {
		return ""
	}
	return res
}

func watchObj(o *jObj) *jObj       { return getObj(o, "watchEndpoint") }
func browseIDOf(o *jObj) string    { return getStrOrEmpty(getObj(o, "browseEndpoint"), "browseId") }
func browseParamsOf(o *jObj) string { return getStrOrEmpty(getObj(o, "browseEndpoint"), "params") }
func pageTypeOf(o *jObj) string    { return findString(getObj(o, "browseEndpoint"), "pageType", nil) }

func findElement(root any, match func(*jObj) any) any {
	switch x := root.(type) {
	case *jObj:
		if x == nil {
			return nil
		}
		if res := match(x); res != nil {
			return res
		}
		for _, kv := range x.entries {
			if res := findElement(kv.val, match); res != nil {
				return res
			}
		}
	case []any:
		for _, el := range x {
			if res := findElement(el, match); res != nil {
				return res
			}
		}
	}
	return nil
}

func findElementByKey(root any, key string) any {
	return findElement(root, func(o *jObj) any { return o.get(key) })
}

func findObject(root any, key string) *jObj {
	return asObj(findElement(root, func(o *jObj) any {
		if sub := getObj(o, key); sub != nil {
			return sub
		}
		return nil
	}))
}

func findObjectInSet(root any, keys map[string]struct{}) *jObj {
	return asObj(findElement(root, func(o *jObj) any {
		for _, kv := range o.entries {
			if _, ok := keys[kv.key]; ok {
				if sub := asObj(kv.val); sub != nil {
					return sub
				}
			}
		}
		return nil
	}))
}

type namedObj struct {
	key string
	obj *jObj
}

func findObjects(root any, keys map[string]struct{}, skipped map[string]struct{}) []namedObj {
	var out []namedObj
	var walk func(any)
	walk = func(el any) {
		switch x := el.(type) {
		case *jObj:
			if x == nil {
				return
			}
			for _, kv := range x.entries {
				if _, skip := skipped[kv.key]; skip {
					continue
				}
				if _, match := keys[kv.key]; match {
					if sub := asObj(kv.val); sub != nil {
						out = append(out, namedObj{key: kv.key, obj: sub})
						continue
					}
				}
				walk(kv.val)
			}
		case []any:
			for _, item := range x {
				walk(item)
			}
		}
	}
	walk(root)
	return out
}

func findObjectsByKey(root any, key string) []*jObj {
	found := findObjects(root, map[string]struct{}{key: {}}, nil)
	out := make([]*jObj, len(found))
	for i, f := range found {
		out[i] = f.obj
	}
	return out
}

func findString(root any, key string, accept func(string) bool) string {
	res := findElement(root, func(o *jObj) any {
		s, ok := getStr(o, key)
		if !ok {
			return nil
		}
		if accept != nil && !accept(s) {
			return nil
		}
		return s
	})
	s, _ := res.(string)
	return s
}

func findHeader(root *jObj) *jObj { return findObjectInSet(root, headerKeys) }

func descriptionOf(header *jObj) string {
	desc := header.get("description")
	if shelf := findObject(desc, "musicDescriptionShelfRenderer"); shelf != nil {
		return getText(shelf.get("description"))
	}
	return getText(desc)
}

func thumbnailOf(renderer *jObj) string {
	if renderer == nil {
		return ""
	}
	src := renderer.get("thumbnail")
	if src == nil {
		src = renderer.get("thumbnailRenderer")
	}
	if src == nil {
		src = renderer.get("foregroundThumbnail")
	}
	arr := asArr(findElementByKey(src, "thumbnails"))
	if len(arr) == 0 {
		return ""
	}
	return getStrOrEmpty(arr[len(arr)-1], "url")
}

func hasExplicitBadge(renderer *jObj) bool {
	for _, key := range []string{"badges", "subtitleBadges", "subtitleBadge"} {
		if findString(renderer.get(key), "iconType", func(s string) bool { return s == "MUSIC_EXPLICIT_BADGE" }) != "" {
			return true
		}
	}
	return false
}

func isAlbumID(browseID, pageType string) bool {
	return pageType == "MUSIC_PAGE_TYPE_ALBUM" || pageType == "MUSIC_PAGE_TYPE_AUDIOBOOK" ||
		(pageType == "" && browseID != "" && (strings.HasPrefix(browseID, "MPREb") || strings.HasPrefix(browseID, "FEmusic_release_detail")))
}

func isArtistID(browseID, pageType string) bool {
	return pageType == "MUSIC_PAGE_TYPE_ARTIST" || pageType == "MUSIC_PAGE_TYPE_LIBRARY_ARTIST" ||
		pageType == "MUSIC_PAGE_TYPE_USER_CHANNEL" || (pageType == "" && strings.HasPrefix(browseID, "UC"))
}

func isPodcastShowID(browseID, pageType string) bool {
	return pageType == "MUSIC_PAGE_TYPE_PODCAST_SHOW_DETAIL_PAGE" || strings.HasPrefix(browseID, "MPSP")
}

func isEpisodeID(browseID, pageType string) bool {
	return strings.HasPrefix(browseID, "MPED") || pageType == "MUSIC_PAGE_TYPE_NON_MUSIC_AUDIO_TRACK_PAGE" ||
		strings.Contains(pageType, "PODCAST_EPISODE")
}

func isPlaylistID(browseID, pageType string) bool {
	if pageType == "MUSIC_PAGE_TYPE_PLAYLIST" {
		return true
	}
	if pageType == "" {
		for _, p := range playlistPrefixes {
			if strings.HasPrefix(browseID, p) {
				return true
			}
		}
	}
	return false
}

func splitRunsBySeparator(runs []*jObj) [][]*jObj {
	parts := [][]*jObj{{}}
	for _, run := range runs {
		if strings.TrimSpace(getStrOrEmpty(run, "text")) == "•" {
			parts = append(parts, nil)
		} else {
			parts[len(parts)-1] = append(parts[len(parts)-1], run)
		}
	}
	return parts
}

type parsedMetadata struct {
	artists  []ArtistRef
	album    *AlbumRef
	podcast  *ArtistRef
	year     *int
	duration *int
}

func parseMetadata(runs []*jObj, artistFallback bool) parsedMetadata {
	var m parsedMetadata
	var unlinked []string
	for _, part := range splitRunsBySeparator(runs) {
		linked := false
		for _, run := range part {
			ep := getObj(run, "navigationEndpoint")
			if ep == nil {
				continue
			}
			id := browseIDOf(ep)
			name := strings.TrimSpace(getStrOrEmpty(run, "text"))
			if id == "" || name == "" {
				continue
			}
			pt := pageTypeOf(ep)
			switch {
			case isAlbumID(id, pt):
				m.album = &AlbumRef{Name: name, ID: id}
				linked = true
			case isPodcastShowID(id, pt):
				m.podcast = &ArtistRef{Name: name, ID: id}
				linked = true
			case isArtistID(id, pt):
				m.artists = append(m.artists, ArtistRef{Name: name, ID: id})
				linked = true
			}
		}
		if linked {
			continue
		}
		var b strings.Builder
		for _, run := range part {
			b.WriteString(getStrOrEmpty(run, "text"))
		}
		text := strings.TrimSpace(b.String())
		if text == "" {
			continue
		}
		if d := parseClock(text); d != nil {
			if m.duration == nil {
				m.duration = d
			}
		} else if yearRegex.MatchString(text) {
			if m.year == nil {
				if y, err := strconv.Atoi(text); err == nil {
					m.year = &y
				}
			}
		} else {
			unlinked = append(unlinked, text)
		}
	}
	if artistFallback && len(m.artists) == 0 && len(unlinked) > 0 {
		m.artists = append(m.artists, ArtistRef{Name: unlinked[0]})
	}
	return m
}

func linkedRefs(runs []*jObj) []ArtistRef {
	var out []ArtistRef
	for _, run := range runs {
		id := browseIDOf(getObj(run, "navigationEndpoint"))
		if id == "" {
			continue
		}
		name, ok := getStr(run, "text")
		if !ok {
			continue
		}
		out = append(out, ArtistRef{Name: strings.TrimSpace(name), ID: id})
	}
	return out
}

func fixedColumnDuration(renderer *jObj) *int {
	arr := asArr(renderer.get("fixedColumns"))
	if len(arr) == 0 {
		return nil
	}
	return parseClock(getText(getObj(arr[0], "musicResponsiveListItemFixedColumnRenderer").get("text")))
}

func continuationAtEnd(items []any) string {
	if len(items) == 0 {
		return ""
	}
	tok := findString(getObj(items[len(items)-1], "continuationItemRenderer"), "token", nil)
	if strings.TrimSpace(tok) == "" {
		return ""
	}
	return tok
}

func continuationIn(container *jObj) string {
	if container == nil {
		return ""
	}
	for _, entry := range asArr(container.get("continuations")) {
		data := getObj(entry, "nextContinuationData")
		if data == nil {
			data = getObj(entry, "nextRadioContinuationData")
		}
		if tok := getStrOrEmpty(data, "continuation"); strings.TrimSpace(tok) != "" {
			return tok
		}
	}
	items := container.get("contents")
	if items == nil {
		items = container.get("items")
	}
	return continuationAtEnd(asArr(items))
}

func cursorFrom(token string, root *jObj) *PageContinuation {
	if token == "" {
		return nil
	}
	vd := getStrOrEmpty(getObj(root, "responseContext"), "visitorData")
	if strings.TrimSpace(vd) == "" {
		vd = ""
	}
	return &PageContinuation{Token: token, VisitorData: vd}
}

func parseBrowseLink(renderer *jObj) *BrowseLink {
	titleEl := renderer.get("buttonText")
	if titleEl == nil {
		titleEl = renderer.get("text")
	}
	title := getText(titleEl)
	if title == "" {
		return nil
	}
	ep := getObj(renderer, "clickCommand")
	if ep == nil {
		ep = getObj(renderer, "navigationEndpoint")
	}
	id := browseIDOf(ep)
	if id == "" {
		return nil
	}
	var color *int64
	if c, ok := getLong(getObj(renderer, "solid").get("leftStripeColor")); ok {
		color = &c
	}
	return &BrowseLink{ID: id, Title: title, Params: browseParamsOf(ep), Color: color}
}

func parseEpisode(renderer *jObj) *EpisodeItem {
	title := getText(renderer.get("title"))
	if title == "" {
		return nil
	}
	ep := getObj(renderer, "onTap")
	if ep == nil {
		ep = getObj(renderer, "navigationEndpoint")
	}
	videoID := getStrOrEmpty(watchObj(ep), "videoId")
	if videoID == "" {
		videoID = getStrOrEmpty(watchObj(findObject(renderer.get("overlay"), "playNavigationEndpoint")), "videoId")
	}
	if videoID == "" {
		return nil
	}
	showRuns := append(append([]*jObj(nil), getRuns(renderer.get("secondTitle"))...), getRuns(renderer.get("subtitle"))...)
	var podcast *ArtistRef
	for _, ref := range linkedRefs(showRuns) {
		if strings.HasPrefix(ref.ID, "MPSP") {
			cp := ref
			podcast = &cp
			break
		}
	}
	durRaw := getText(getObj(getObj(renderer, "playbackProgress"), "musicPlaybackProgressRenderer").get("durationText"))
	durText := strings.Trim(durRaw, " •·")
	if strings.TrimSpace(durText) == "" {
		durText = ""
	}
	author := podcast
	if author == nil {
		if t := getText(renderer.get("secondTitle")); t != "" {
			author = &ArtistRef{Name: t}
		}
	}
	podcastID := ""
	if podcast != nil {
		podcastID = podcast.ID
	}
	var durSec *int
	if durText != "" {
		durSec = parseClock(durText)
	}
	return &EpisodeItem{
		ID:                 videoID,
		Title:              title,
		Thumbnail:          thumbnailOf(renderer),
		Author:             author,
		PodcastID:          podcastID,
		DurationSeconds:    durSec,
		DurationText:       durText,
		Subtitle:           getText(renderer.get("subtitle")),
		Description:        getText(renderer.get("description")),
		PlaylistSetVideoID: getStrOrEmpty(watchObj(ep), "playlistSetVideoId"),
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func parseListItem(renderer *jObj, queue bool) YTItem {
	flexArr := asArr(renderer.get("flexColumns"))
	var columns []any
	for _, fc := range flexArr {
		columns = append(columns, getObj(fc, "musicResponsiveListItemFlexColumnRenderer").get("text"))
	}
	var titleEl any
	if len(columns) > 0 {
		titleEl = columns[0]
	} else {
		titleEl = renderer.get("title")
	}
	title := getText(titleEl)
	if title == "" {
		return nil
	}
	var titleEP *jObj
	if tr := getRuns(titleEl); len(tr) > 0 {
		titleEP = getObj(tr[0], "navigationEndpoint")
	}
	ep := getObj(renderer, "navigationEndpoint")
	if ep == nil {
		ep = getObj(renderer, "onTap")
	}
	if ep == nil {
		ep = titleEP
	}
	overlaySrc := renderer.get("overlay")
	if overlaySrc == nil {
		overlaySrc = renderer.get("thumbnailOverlay")
	}
	playEP := findObject(overlaySrc, "playNavigationEndpoint")

	var metaRuns []*jObj
	if len(columns) > 1 {
		for i, col := range columns[1:] {
			if i > 0 {
				metaRuns = append(metaRuns, separatorRun)
			}
			metaRuns = append(metaRuns, getRuns(col)...)
		}
	} else {
		metaRuns = getRuns(renderer.get("longBylineText"))
		if len(metaRuns) == 0 {
			metaRuns = getRuns(renderer.get("shortBylineText"))
		}
		if len(metaRuns) == 0 {
			metaRuns = getRuns(renderer.get("subtitle"))
		}
	}

	thumb := thumbnailOf(renderer)
	browseID := browseIDOf(ep)
	pageType := pageTypeOf(ep)
	mvType := firstNonEmpty(
		findString(ep, "musicVideoType", nil),
		findString(titleEP, "musicVideoType", nil),
		findString(playEP, "musicVideoType", nil),
	)
	videoID := firstNonEmpty(
		getStrOrEmpty(renderer, "videoId"),
		getStrOrEmpty(getObj(renderer, "playlistItemData"), "videoId"),
		getStrOrEmpty(watchObj(ep), "videoId"),
		getStrOrEmpty(watchObj(titleEP), "videoId"),
		getStrOrEmpty(watchObj(playEP), "videoId"),
	)

	if videoID != "" && (queue || !isAlbumID(browseID, pageType)) {
		meta := parseMetadata(metaRuns, true)
		var duration *int
		if lt := getText(renderer.get("lengthText")); lt != "" {
			duration = parseClock(lt)
		}
		if duration == nil {
			duration = meta.duration
		}
		if duration == nil {
			duration = fixedColumnDuration(renderer)
		}
		setVideoID := firstNonEmpty(
			getStrOrEmpty(getObj(renderer, "playlistItemData"), "playlistSetVideoId"),
			getStrOrEmpty(renderer, "playlistSetVideoId"),
			getStrOrEmpty(watchObj(ep), "playlistSetVideoId"),
		)
		if !queue && (mvType == "MUSIC_VIDEO_TYPE_PODCAST_EPISODE" || isEpisodeID(browseID, pageType) || meta.podcast != nil) {
			var author *ArtistRef
			if meta.podcast != nil {
				author = meta.podcast
			} else if len(meta.artists) > 0 {
				cp := meta.artists[0]
				author = &cp
			}
			podcastID := ""
			if meta.podcast != nil {
				podcastID = meta.podcast.ID
			}
			return EpisodeItem{
				ID:                 videoID,
				Title:              title,
				Thumbnail:          thumb,
				Author:             author,
				PodcastID:          podcastID,
				DurationSeconds:    duration,
				PlaylistSetVideoID: setVideoID,
			}
		}
		return SongItem{
			ID:                 videoID,
			Title:              title,
			Thumbnail:          thumb,
			Artists:            meta.artists,
			Album:              meta.album,
			DurationSeconds:    duration,
			Explicit:           hasExplicitBadge(renderer),
			PlaylistSetVideoID: setVideoID,
			MusicVideoType:     mvType,
		}
	}

	if browseID == "" {
		return nil
	}
	meta := parseMetadata(metaRuns, false)
	var subB strings.Builder
	for _, run := range metaRuns {
		subB.WriteString(getStrOrEmpty(run, "text"))
	}
	subtitle := subB.String()
	if strings.TrimSpace(subtitle) == "" {
		subtitle = ""
	}
	firstArtist := func() *ArtistRef {
		if len(meta.artists) == 0 {
			return nil
		}
		cp := meta.artists[0]
		return &cp
	}
	switch {
	case isEpisodeID(browseID, pageType):
		var author *ArtistRef
		if meta.podcast != nil {
			author = meta.podcast
		} else {
			author = firstArtist()
		}
		podcastID := ""
		if meta.podcast != nil {
			podcastID = meta.podcast.ID
		}
		return EpisodeItem{
			ID:        strings.TrimPrefix(browseID, "MPED"),
			Title:     title,
			Thumbnail: thumb,
			Author:    author,
			PodcastID: podcastID,
		}
	case isPodcastShowID(browseID, pageType):
		return PodcastItem{ID: browseID, Title: title, Thumbnail: thumb, Author: firstArtist()}
	case isArtistID(browseID, pageType):
		return ArtistItem{ID: browseID, Title: title, Thumbnail: thumb, Subtitle: subtitle}
	case isAlbumID(browseID, pageType):
		return AlbumItem{
			ID:         browseID,
			Title:      title,
			Thumbnail:  thumb,
			Artists:    meta.artists,
			Year:       meta.year,
			PlaylistID: findString(playEP, "playlistId", nil),
			Explicit:   hasExplicitBadge(renderer),
		}
	case isPlaylistID(browseID, pageType):
		return PlaylistItem{ID: browseID, Title: title, Thumbnail: thumb, Author: firstArtist(), Subtitle: subtitle}
	default:
		return BrowseLink{ID: browseID, Title: title, Thumbnail: thumb, Params: browseParamsOf(ep)}
	}
}

func parseItem(raw *jObj) YTItem {
	if raw == nil {
		return nil
	}
	if r := getObj(raw, "musicNavigationButtonRenderer"); r != nil {
		if link := parseBrowseLink(r); link != nil {
			return *link
		}
		return nil
	}
	if r := getObj(raw, "musicMultiRowListItemRenderer"); r != nil {
		if ep := parseEpisode(r); ep != nil {
			return *ep
		}
		return nil
	}
	if r := getObj(raw, "playlistPanelVideoRenderer"); r != nil {
		return parseListItem(r, true)
	}
	if r := getObj(getObj(getObj(raw, "playlistPanelVideoWrapperRenderer"), "primaryRenderer"), "playlistPanelVideoRenderer"); r != nil {
		return parseListItem(r, true)
	}
	renderer := getObj(raw, "musicResponsiveListItemRenderer")
	if renderer == nil {
		renderer = getObj(raw, "musicTwoRowItemRenderer")
	}
	if renderer == nil {
		return nil
	}
	return parseListItem(renderer, false)
}

func parseSection(shelf namedObj, root *jObj) Section {
	header := getObj(shelf.obj, "header")
	var titleEl any
	if header != nil {
		titleEl = findElementByKey(header, "title")
	}
	if titleEl == nil {
		titleEl = shelf.obj.get("title")
	}
	title := getText(titleEl)
	var moreEP *jObj
	if header != nil {
		moreEP = findObject(findObject(header, "moreContentButton"), "navigationEndpoint")
	}
	if moreEP == nil {
		moreEP = getObj(shelf.obj, "bottomEndpoint")
	}
	if moreEP == nil {
		if runs := getRuns(titleEl); len(runs) > 0 {
			moreEP = getObj(runs[0], "navigationEndpoint")
		}
	}
	var more *BrowseLink
	if id := browseIDOf(moreEP); id != "" {
		more = &BrowseLink{ID: id, Title: title, Params: browseParamsOf(moreEP)}
	}
	contents := shelf.obj.get("contents")
	if contents == nil {
		contents = shelf.obj.get("items")
	}
	var items []YTItem
	if shelf.key == "musicCardShelfRenderer" {
		if top := parseListItem(shelf.obj, false); top != nil {
			items = append(items, top)
		}
	}
	for _, el := range asArr(contents) {
		if it := parseItem(asObj(el)); it != nil {
			items = append(items, it)
		}
	}
	return Section{
		Title:        title,
		Items:        items,
		More:         more,
		Continuation: cursorFrom(continuationIn(shelf.obj), root),
	}
}

func parseShelves(root any) []namedObj {
	return findObjects(root, shelfKeys, skippedKeys)
}

func parseSections(root *jObj) []Section {
	var out []Section
	for _, sh := range parseShelves(root) {
		sec := parseSection(sh, root)
		if len(sec.Items) > 0 || sec.Continuation != nil {
			out = append(out, sec)
		}
	}
	return out
}

func linkedArtistsOnly(sec Section) Section {
	items := make([]YTItem, len(sec.Items))
	for i, it := range sec.Items {
		if song, ok := it.(SongItem); ok {
			allUnlinked := true
			for _, a := range song.Artists {
				if a.ID != "" {
					allUnlinked = false
					break
				}
			}
			if allUnlinked {
				song.Artists = nil
			}
			items[i] = song
		} else {
			items[i] = it
		}
	}
	sec.Items = items
	return sec
}

func isListShelf(name string) bool {
	_, ok := listShelfKeys[name]
	return ok
}

func parseBrowsePage(root *jObj) BrowsePage {
	secList := getObj(getObj(root, "continuationContents"), "sectionListContinuation")
	if secList == nil {
		secList = findObject(root, "sectionListRenderer")
	}
	var chips []BrowseLink
	for _, chip := range findObjectsByKey(root, "chipCloudChipRenderer") {
		if link := parseBrowseLink(chip); link != nil {
			chips = append(chips, *link)
		}
	}
	return BrowsePage{
		Title:        getText(findHeader(root).get("title")),
		Chips:        chips,
		Sections:     parseSections(root),
		Continuation: cursorFrom(continuationIn(secList), root),
	}
}

func parseArtistPage(root *jObj, browseID string) *ArtistPage {
	hdr := findHeader(root)
	if hdr == nil {
		return nil
	}
	title := getText(hdr.get("title"))
	if title == "" {
		return nil
	}
	self := []ArtistRef{{Name: title, ID: browseID}}
	desc := descriptionOf(hdr)
	if desc == "" {
		desc = getText(findObject(root, "musicDescriptionShelfRenderer").get("description"))
	}
	subs := getText(findObject(hdr, "subscribeButtonRenderer").get("subscriberCountText"))
	if subs == "" {
		subs = getText(hdr.get("monthlyListenerCount"))
	}
	sections := parseSections(root)
	for i := range sections {
		for j, it := range sections[i].Items {
			if alb, ok := it.(AlbumItem); ok && len(alb.Artists) == 0 {
				alb.Artists = self
				sections[i].Items[j] = alb
			}
		}
	}
	return &ArtistPage{
		Artist:              ArtistItem{ID: browseID, Title: title, Thumbnail: thumbnailOf(hdr)},
		Description:         desc,
		SubscriberCountText: subs,
		Sections:            sections,
	}
}

func parseAlbumPage(root *jObj, browseID string) *AlbumPage {
	hdr := findHeader(root)
	if hdr == nil {
		return nil
	}
	title := getText(hdr.get("title"))
	if title == "" {
		return nil
	}
	artists := parseMetadata(getRuns(hdr.get("straplineTextOne")), true).artists
	subtitleRuns := getRuns(hdr.get("subtitle"))
	playlistID := findString(findObject(hdr, "playNavigationEndpoint"), "playlistId", nil)
	if playlistID == "" {
		playlistID = getStrOrEmpty(findObject(hdr, "watchPlaylistEndpoint"), "playlistId")
	}
	if playlistID == "" {
		if canon := findString(root.get("microformat"), "urlCanonical", nil); canon != "" {
			if _, after, ok := strings.Cut(canon, "list="); ok && strings.TrimSpace(after) != "" {
				playlistID = after
			}
		}
	}
	album := AlbumItem{
		ID:         browseID,
		Title:      title,
		Thumbnail:  thumbnailOf(hdr),
		Artists:    artists,
		Year:       parseMetadata(subtitleRuns, false).year,
		PlaylistID: playlistID,
		Explicit:   hasExplicitBadge(hdr),
	}
	shelves := parseShelves(root)
	mainIdx := -1
	for i, sh := range shelves {
		if isListShelf(sh.key) {
			mainIdx = i
			break
		}
	}
	var songs []SongItem
	var songsCont *PageContinuation
	if mainIdx >= 0 {
		mainSec := parseSection(shelves[mainIdx], root)
		songsCont = mainSec.Continuation
		for _, it := range mainSec.Items {
			song, ok := it.(SongItem)
			if !ok {
				continue
			}
			if song.Thumbnail == "" {
				song.Thumbnail = album.Thumbnail
			}
			if len(song.Artists) == 0 {
				song.Artists = artists
			}
			if song.Album == nil {
				song.Album = &AlbumRef{Name: title, ID: browseID}
			}
			songs = append(songs, song)
		}
	}
	var extraSections []Section
	for i, sh := range shelves {
		if i == mainIdx {
			continue
		}
		sec := parseSection(sh, root)
		if len(sec.Items) > 0 || sec.Continuation != nil {
			extraSections = append(extraSections, sec)
		}
	}
	albumType := ""
	if len(subtitleRuns) > 0 {
		albumType = strings.TrimSpace(getStrOrEmpty(subtitleRuns[0], "text"))
	}
	return &AlbumPage{
		Album:             album,
		Type:              albumType,
		Description:       descriptionOf(hdr),
		Songs:             songs,
		Sections:          extraSections,
		SongsContinuation: songsCont,
	}
}

func parsePlaylistPage(root *jObj, browseID string) *PlaylistPage {
	hdr := findHeader(root)
	if hdr == nil {
		return nil
	}
	title := getText(hdr.get("title"))
	if title == "" {
		return nil
	}
	shelves := parseShelves(root)
	mainIdx := -1
	for i, sh := range shelves {
		if isListShelf(sh.key) {
			mainIdx = i
			break
		}
	}
	var items ItemsPage[YTItem]
	if mainIdx >= 0 {
		main := parseSection(shelves[mainIdx], root)
		items = ItemsPage[YTItem]{Items: main.Items, Continuation: main.Continuation}
	}
	var extra []Section
	for i, sh := range shelves {
		if i == mainIdx {
			continue
		}
		sec := parseSection(sh, root)
		if len(sec.Items) > 0 || sec.Continuation != nil {
			extra = append(extra, sec)
		}
	}
	var author *ArtistRef
	if a := parseMetadata(getRuns(hdr.get("straplineTextOne")), true).artists; len(a) > 0 {
		cp := a[0]
		author = &cp
	}
	return &PlaylistPage{
		Playlist: PlaylistItem{
			ID:        browseID,
			Title:     title,
			Thumbnail: thumbnailOf(hdr),
			Author:    author,
			Subtitle:  getText(hdr.get("subtitle")),
		},
		Description: descriptionOf(hdr),
		CountText:   getText(hdr.get("secondSubtitle")),
		Items:       items,
		Sections:    extra,
	}
}

func parsePodcastPage(root *jObj, browseID string) *PodcastPage {
	hdr := findHeader(root)
	if hdr == nil {
		return nil
	}
	title := getText(hdr.get("title"))
	if title == "" {
		return nil
	}
	var author *ArtistRef
	if refs := linkedRefs(getRuns(hdr.get("straplineTextOne"))); len(refs) > 0 {
		cp := refs[0]
		author = &cp
	} else if t := getText(hdr.get("straplineTextOne")); t != "" {
		author = &ArtistRef{Name: t}
	}
	var episodes ItemsPage[EpisodeItem]
	for _, sh := range parseShelves(root) {
		if !isListShelf(sh.key) {
			continue
		}
		main := parseSection(sh, root)
		var eps []EpisodeItem
		for _, it := range main.Items {
			ep, ok := it.(EpisodeItem)
			if !ok {
				continue
			}
			if ep.PodcastID == "" {
				ep.PodcastID = browseID
			}
			if ep.Author == nil {
				ep.Author = author
			}
			eps = append(eps, ep)
		}
		episodes = ItemsPage[EpisodeItem]{Items: eps, Continuation: main.Continuation}
		break
	}
	return &PodcastPage{
		Podcast:     PodcastItem{ID: browseID, Title: title, Thumbnail: thumbnailOf(hdr), Author: author},
		Description: descriptionOf(hdr),
		Episodes:    episodes,
	}
}

func parseSearchPage(root *jObj) SearchPage {
	rawShelves := parseShelves(root)
	parsedShelves := make([]Section, 0, len(rawShelves))
	for _, sh := range rawShelves {
		sec := parseSection(sh, root)
		if sh.key == "musicCardShelfRenderer" {
			sec = linkedArtistsOnly(sec)
		}
		parsedShelves = append(parsedShelves, sec)
	}
	var rows []YTItem
	for _, r := range findObjectsByKey(root, "itemSectionRenderer") {
		for _, el := range asArr(r.get("contents")) {
			if it := parseItem(asObj(el)); it != nil {
				rows = append(rows, it)
			}
		}
	}
	var sections []Section
	for _, sec := range parsedShelves {
		if len(sec.Items) > 0 {
			sections = append(sections, sec)
		}
	}
	if len(rows) > 0 {
		sections = append(sections, linkedArtistsOnly(Section{Items: rows}))
	}
	var cont *PageContinuation
	if len(rows) == 0 && len(parsedShelves) == 1 {
		cont = parsedShelves[0].Continuation
	}
	return SearchPage{Sections: sections, Continuation: cont}
}

func parseItemsPage(root *jObj) ItemsPage[YTItem] {
	if act := findObject(root.get("onResponseReceivedActions"), "appendContinuationItemsAction"); act != nil {
		if arr := asArr(act.get("continuationItems")); arr != nil {
			var items []YTItem
			for _, el := range arr {
				if it := parseItem(asObj(el)); it != nil {
					items = append(items, it)
				}
			}
			return ItemsPage[YTItem]{Items: items, Continuation: cursorFrom(continuationAtEnd(arr), root)}
		}
	}
	shelves := parseShelves(root)
	if len(shelves) == 0 {
		return ItemsPage[YTItem]{}
	}
	sec := parseSection(shelves[0], root)
	return ItemsPage[YTItem]{Items: sec.Items, Continuation: sec.Continuation}
}

func tabBrowseID(root *jObj, prefix string) string {
	for _, tab := range findObjectsByKey(root, "tabRenderer") {
		if unsel, ok := getBool(tab.get("unselectable")); ok && unsel {
			continue
		}
		if id := browseIDOf(getObj(tab, "endpoint")); strings.HasPrefix(id, prefix) {
			return id
		}
	}
	return ""
}

func parseWatchQueue(root *jObj) WatchQueue {
	panel := getObj(getObj(root, "continuationContents"), "playlistPanelContinuation")
	if panel == nil {
		panel = findObject(root, "playlistPanelRenderer")
	}
	var currentIndex *int
	var songs []SongItem
	for _, raw := range asArr(panel.get("contents")) {
		it := parseItem(asObj(raw))
		song, ok := it.(SongItem)
		if !ok {
			continue
		}
		if currentIndex == nil {
			if sel, ok := getBool(findObject(raw, "playlistPanelVideoRenderer").get("selected")); ok && sel {
				idx := len(songs)
				currentIndex = &idx
			}
		}
		songs = append(songs, song)
	}
	return WatchQueue{
		Items:           ItemsPage[SongItem]{Items: songs, Continuation: cursorFrom(continuationIn(panel), root)},
		CurrentIndex:    currentIndex,
		LyricsBrowseID:  tabBrowseID(root, "MPLY"),
		RelatedBrowseID: tabBrowseID(root, "MPTR"),
	}
}

func parseLyrics(root *jObj) *Lyrics {
	shelf := findObject(root, "musicDescriptionShelfRenderer")
	if shelf == nil {
		return nil
	}
	text := getText(shelf.get("description"))
	if text == "" {
		return nil
	}
	return &Lyrics{Text: text}
}

func parseSyncedLyrics(root *jObj) *SyncedLyrics {
	data := getObj(findObject(root, "timedLyricsModel"), "lyricsData")
	if data == nil {
		return nil
	}
	var lines []LyricLine
	for _, el := range asArr(data.get("timedLyricsData")) {
		lineObj := asObj(el)
		text, ok := getStr(lineObj, "lyricLine")
		if !ok {
			continue
		}
		cue := getObj(lineObj, "cueRange")
		startStr, ok1 := getStr(cue, "startTimeMilliseconds")
		endStr, ok2 := getStr(cue, "endTimeMilliseconds")
		if !ok1 || !ok2 {
			continue
		}
		start, err1 := strconv.ParseInt(startStr, 10, 64)
		end, err2 := strconv.ParseInt(endStr, 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		lines = append(lines, LyricLine{Text: text, StartMillis: start, EndMillis: end})
	}
	if len(lines) == 0 {
		return nil
	}
	return &SyncedLyrics{Lines: lines}
}
