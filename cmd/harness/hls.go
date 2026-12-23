package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/miukyo/innertubex/extraction"
)

var (
	hlsBadEscapeRe = regexp.MustCompile(`(?i)%(2e|2f|5c|00|25|3f|23)`)
	hlsAttrRe      = regexp.MustCompile(`([A-Z0-9-]+)=("[^"]*"|[^,]*)`)
	hlsIVRe        = regexp.MustCompile(`^0x[0-9a-fA-F]{32}$`)
)

func allowedHls(raw string, localFixture bool) bool {
	if len(raw) == 0 || len(raw) > 8192 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	p := u.EscapedPath()
	isYT := strings.ToLower(u.Scheme) == "https" && (port == "" || port == "443") &&
		(host == "googlevideo.com" || strings.HasSuffix(host, ".googlevideo.com") ||
			host == "youtube.com" || strings.HasSuffix(host, ".youtube.com"))
	portNum, _ := strconv.Atoi(port)
	isLocal := localFixture && strings.ToLower(u.Scheme) == "http" && host == "127.0.0.1" && portNum >= 1 && portNum <= 65535
	if !isYT && !isLocal {
		return false
	}
	if u.User != nil || u.Fragment != "" || strings.Contains(p, "..") || hlsBadEscapeRe.MatchString(p) || strings.Contains(p, `\`) {
		return false
	}
	return p == "/videoplayback" || strings.HasPrefix(p, "/videoplayback/") ||
		strings.HasPrefix(p, "/api/manifest/") || strings.HasPrefix(p, "/manifest/") ||
		(localFixture && strings.HasPrefix(p, "/fixture/"))
}

type hlsPart struct {
	uri           string
	start         int64
	length        int64
	key           string
	iv            []byte
	initMap       string
	mapRange      string
	byteRange     string
	discontinuity int
}

type hlsList struct {
	parts    []hlsPart
	end      bool
	sequence int64
	target   int64
}

func hlsAttrs(text string) map[string]string {
	out := make(map[string]string)
	for _, m := range hlsAttrRe.FindAllStringSubmatch(text, -1) {
		out[m[1]] = strings.Trim(m[2], `"`)
	}
	return out
}

func hlsRange(value string, previousEnd int64) (string, int64, error) {
	parts := strings.Split(value, "@")
	if len(parts) < 1 || len(parts) > 2 {
		return "", 0, errors.New("Invalid HLS range")
	}
	size, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || size < 1 || size > 8_388_608 {
		return "", 0, errors.New("Invalid HLS range")
	}
	offset := previousEnd
	if len(parts) == 2 {
		offset, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return "", 0, errors.New("Invalid HLS range")
		}
	}
	if offset < 0 || offset >= math.MaxInt64-size {
		return "", 0, errors.New("Invalid HLS range")
	}
	return fmt.Sprintf("bytes=%d-%d", offset, offset+size-1), offset + size, nil
}

func hlsURI(base, rel string, localFixture bool) (string, error) {
	if len(rel) < 1 || len(rel) > 8192 || strings.Contains(rel, `\`) {
		return "", errors.New("Invalid HLS endpoint")
	}
	bu, err := url.Parse(base)
	if err != nil {
		return "", errors.New("Invalid HLS endpoint")
	}
	ru, err := url.Parse(rel)
	if err != nil {
		return "", errors.New("Invalid HLS endpoint")
	}
	resolved := bu.ResolveReference(ru).String()
	if !allowedHls(resolved, localFixture) {
		return "", errors.New("Invalid HLS endpoint")
	}
	return resolved, nil
}

func hlsSelection(body, base string, localFixture bool, bitrate *int, quality extraction.AudioQuality) (string, string, bool, error) {
	var lines []string
	for _, l := range strings.Split(body, "\n") {
		t := strings.TrimSpace(l)
		if t != "" {
			lines = append(lines, t)
		}
	}
	if len(lines) == 0 || len(lines) > 8192 || lines[0] != "#EXTM3U" {
		return "", "", false, errors.New("Invalid HLS playlist")
	}
	type variant struct {
		bw    int64
		uri   string
		audio string
		idx   int
	}
	var variants []variant
	audioUris := make(map[string]struct{})
	for i, line := range lines {
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF:") && i+1 < len(lines) {
			_, after, _ := strings.Cut(line, ":")
			attrs := hlsAttrs(after)
			bw, err := strconv.ParseInt(attrs["BANDWIDTH"], 10, 64)
			if err == nil {
				variants = append(variants, variant{bw: bw, uri: lines[i+1], audio: attrs["AUDIO"], idx: len(variants)})
			}
			if _, hasRes := attrs["RESOLUTION"]; !hasRes && attrs["CODECS"] != "" {
				allAudio := true
				for _, c := range strings.Split(attrs["CODECS"], ",") {
					ct := strings.TrimSpace(c)
					if !(strings.HasPrefix(ct, "mp4a.") || ct == "opus" || ct == "flac" || ct == "ac-3" || ct == "ec-3") {
						allAudio = false
						break
					}
				}
				if allAudio {
					audioUris[lines[i+1]] = struct{}{}
				}
			}
		}
	}
	var audio []map[string]string
	for _, line := range lines {
		if strings.HasPrefix(line, "#EXT-X-MEDIA:") {
			_, after, _ := strings.Cut(line, ":")
			attrs := hlsAttrs(after)
			if attrs["TYPE"] == "AUDIO" && attrs["URI"] != "" {
				audio = append(audio, attrs)
			}
		}
	}
	var separate, audioOnly []variant
	for _, v := range variants {
		for _, a := range audio {
			if a["GROUP-ID"] == v.audio {
				separate = append(separate, v)
				break
			}
		}
		if _, ok := audioUris[v.uri]; ok {
			audioOnly = append(audioOnly, v)
		}
	}
	pool := separate
	if len(pool) == 0 {
		pool = audioOnly
	}
	if len(pool) == 0 {
		pool = variants
	}
	if len(pool) == 0 {
		return "", "", false, nil
	}
	selected := pool[0]
	for _, v := range pool[1:] {
		switch {
		case len(separate) > 0 || len(audioOnly) == 0:
			if v.bw < selected.bw {
				selected = v
			}
		case bitrate != nil:
			dV := v.bw - int64(*bitrate)
			if dV < 0 {
				dV = -dV
			}
			dS := selected.bw - int64(*bitrate)
			if dS < 0 {
				dS = -dS
			}
			if dV < dS {
				selected = v
			}
		case quality == extraction.AudioQualityHigh || quality == extraction.AudioQualityMP4:
			if v.bw > selected.bw {
				selected = v
			}
		default:
			if v.bw < selected.bw {
				selected = v
			}
		}
	}
	var renditionIdx = -1
	if selected.audio != "" {
		for i, a := range audio {
			if a["GROUP-ID"] == selected.audio && a["DEFAULT"] == "YES" {
				renditionIdx = i
				break
			}
		}
		if renditionIdx < 0 {
			for i, a := range audio {
				if a["GROUP-ID"] == selected.audio {
					renditionIdx = i
					break
				}
			}
		}
	}
	rawURI := selected.uri
	label := fmt.Sprintf("VARIANT_%d", selected.idx)
	if renditionIdx >= 0 {
		rawURI = audio[renditionIdx]["URI"]
		label = fmt.Sprintf("AUDIO_%d", renditionIdx)
	}
	u, err := hlsURI(base, rawURI, localFixture)
	if err != nil {
		return "", "", false, err
	}
	return u, label, true, nil
}

func parseHls(body, base string, localFixture bool) (hlsList, error) {
	var lines []string
	endList := false
	sequence := int64(0)
	discSeq := 0
	target := int64(6)
	for _, l := range strings.Split(body, "\n") {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		lines = append(lines, t)
		if t == "#EXT-X-ENDLIST" {
			endList = true
		}
	}
	if len(lines) == 0 || len(lines) > 8192 || lines[0] != "#EXTM3U" {
		return hlsList{}, errors.New("Invalid HLS playlist")
	}
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "#EXT-X-MEDIA-SEQUENCE:"):
			_, after, _ := strings.Cut(l, ":")
			v, err := strconv.ParseInt(after, 10, 64)
			if err != nil {
				return hlsList{}, errors.New("Invalid HLS playlist")
			}
			sequence = v
		case strings.HasPrefix(l, "#EXT-X-DISCONTINUITY-SEQUENCE:"):
			_, after, _ := strings.Cut(l, ":")
			v, err := strconv.Atoi(after)
			if err != nil {
				return hlsList{}, errors.New("Invalid HLS playlist")
			}
			discSeq = v
		case strings.HasPrefix(l, "#EXT-X-TARGETDURATION:"):
			_, after, _ := strings.Cut(l, ":")
			v, err := strconv.ParseInt(after, 10, 64)
			if err != nil {
				return hlsList{}, errors.New("Invalid HLS playlist")
			}
			target = v
		}
	}
	if sequence < 0 || discSeq < 0 || target < 1 || target > 60 {
		return hlsList{}, errors.New("Invalid HLS playlist")
	}
	var parts []hlsPart
	var start, lastEnd int64
	var hasDur bool
	var dur int64
	var key, initMap, mapRange, byteRange, lastURI string
	var iv []byte
	disc := discSeq
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			_, after, _ := strings.Cut(line, ":")
			numStr, _, _ := strings.Cut(after, ",")
			sec, err := strconv.ParseFloat(numStr, 64)
			if err != nil || sec <= 0 || sec > 60 {
				return hlsList{}, errors.New("Invalid HLS duration")
			}
			dur = int64(sec * 1000)
			hasDur = true
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			_, after, _ := strings.Cut(line, ":")
			attrs := hlsAttrs(after)
			switch attrs["METHOD"] {
			case "NONE":
				key = ""
				iv = nil
			case "AES-128":
				kURI, err := hlsURI(base, attrs["URI"], localFixture)
				if err != nil {
					return hlsList{}, err
				}
				key = kURI
				iv = nil
				if rawIV := attrs["IV"]; rawIV != "" {
					if !hlsIVRe.MatchString(rawIV) {
						return hlsList{}, errors.New("Invalid HLS IV")
					}
					decoded, err := hex.DecodeString(rawIV[2:])
					if err != nil {
						return hlsList{}, errors.New("Invalid HLS IV")
					}
					iv = decoded
				}
			default:
				return hlsList{}, errors.New("HLS DRM unsupported")
			}
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			if key != "" {
				return hlsList{}, errors.New("Encrypted HLS init unsupported")
			}
			_, after, _ := strings.Cut(line, ":")
			attrs := hlsAttrs(after)
			mURI, err := hlsURI(base, attrs["URI"], localFixture)
			if err != nil {
				return hlsList{}, err
			}
			initMap = mURI
			mapRange = ""
			if br := attrs["BYTERANGE"]; br != "" {
				if !strings.Contains(br, "@") {
					return hlsList{}, errors.New("Invalid HLS range")
				}
				rng, _, err := hlsRange(br, 0)
				if err != nil {
					return hlsList{}, err
				}
				mapRange = rng
			}
		case strings.HasPrefix(line, "#EXT-X-BYTERANGE:"):
			_, byteRange, _ = strings.Cut(line, ":")
		case line == "#EXT-X-DISCONTINUITY":
			if disc >= math.MaxInt32 {
				return hlsList{}, errors.New("Invalid HLS playlist")
			}
			disc++
		case !strings.HasPrefix(line, "#"):
			if !hasDur {
				return hlsList{}, errors.New("HLS segment without duration")
			}
			if len(parts) >= 4096 || start > math.MaxInt64-dur {
				return hlsList{}, errors.New("HLS playlist limit")
			}
			u, err := hlsURI(base, line, localFixture)
			if err != nil {
				return hlsList{}, err
			}
			normRange := ""
			if byteRange != "" {
				if !strings.Contains(byteRange, "@") && u != lastURI {
					return hlsList{}, errors.New("Invalid HLS range")
				}
				rng, nextEnd, err := hlsRange(byteRange, lastEnd)
				if err != nil {
					return hlsList{}, err
				}
				normRange = rng
				lastEnd = nextEnd
			}
			parts = append(parts, hlsPart{
				uri: u, start: start, length: dur, key: key, iv: iv,
				initMap: initMap, mapRange: mapRange, byteRange: normRange, discontinuity: disc,
			})
			lastURI = u
			start += dur
			hasDur = false
			byteRange = ""
		}
	}
	if len(parts) == 0 || hasDur {
		return hlsList{}, errors.New("Empty HLS playlist")
	}
	return hlsList{parts: parts, end: endList, sequence: sequence, target: target}, nil
}

type hlsSession struct {
	http           *http.Client
	stream         *extraction.ExtractedStream
	budget         *MediaBudget
	localFixture   bool
	quality        extraction.AudioQuality
	representation string
	selected       string
	firstStart     int64
	last           *hlsList
}

func newHlsSession(hc *http.Client, s *extraction.ExtractedStream, b *MediaBudget, localFixture bool, q extraction.AudioQuality) *hlsSession {
	return &hlsSession{http: hc, stream: s, budget: b, localFixture: localFixture, quality: q, representation: "MEDIA_0"}
}

func (s *hlsSession) load(ctx context.Context) (hlsList, error) {
	if s.selected == "" {
		raw, err := s.fetch(ctx, s.stream.AudioURL, "", 262_144)
		if err != nil {
			return hlsList{}, err
		}
		text := string(raw)
		u, label, ok, err := hlsSelection(text, s.stream.AudioURL, s.localFixture, s.stream.Bitrate, s.quality)
		if err != nil {
			return hlsList{}, err
		}
		if ok {
			s.selected = u
			s.representation = label
		} else {
			s.selected = s.stream.AudioURL
			s.representation = "MEDIA_0"
		}
		if s.selected == s.stream.AudioURL {
			parsed, err := parseHls(text, s.stream.AudioURL, s.localFixture)
			if err != nil {
				return hlsList{}, err
			}
			s.last = &parsed
		}
	}
	if s.last != nil && s.last.end {
		return *s.last, nil
	}
	raw, err := s.fetch(ctx, s.selected, "", 262_144)
	if err != nil {
		return hlsList{}, err
	}
	pl, err := parseHls(string(raw), s.selected, s.localFixture)
	if err != nil {
		return hlsList{}, err
	}
	if s.last != nil {
		skipped := pl.sequence - s.last.sequence
		if skipped < 0 || skipped > int64(len(s.last.parts)) {
			return hlsList{}, errors.New("HLS window advanced without timebase")
		}
		for i := int64(0); i < skipped; i++ {
			s.firstStart += s.last.parts[i].length
		}
	}
	s.last = &pl
	return pl, nil
}

func (s *hlsSession) fetch(ctx context.Context, rawURL, rng string, limit int) ([]byte, error) {
	if !allowedHls(rawURL, s.localFixture) {
		return nil, errors.New("Invalid HLS endpoint")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("Invalid HLS endpoint")
	}
	targetU, _ := url.Parse(rawURL)
	baseU, _ := url.Parse(s.stream.AudioURL)
	if targetU != nil && baseU != nil && strings.EqualFold(targetU.Hostname(), baseU.Hostname()) {
		for k, v := range s.stream.Headers {
			if !strings.EqualFold(k, "Range") {
				req.Header.Set(k, v)
			}
		}
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	wantStatus := http.StatusOK
	if rng != "" {
		wantStatus = http.StatusPartialContent
	}
	if resp.StatusCode != wantStatus {
		return nil, errors.New("Media HTTP status")
	}
	if rng != "" {
		pat := regexp.MustCompile("^" + regexp.QuoteMeta(strings.Replace(rng, "bytes=", "bytes ", 1)) + `/[0-9]+$`)
		if !pat.MatchString(resp.Header.Get("Content-Range")) {
			return nil, errors.New("Invalid content range")
		}
	}
	var out []byte
	buf := make([]byte, 32*1024)
	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if len(out)+n > limit {
				return nil, errors.New("HLS body limit")
			}
			if err := s.budget.Add(int64(n)); err != nil {
				return nil, err
			}
			out = append(out, buf[:n]...)
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return nil, rErr
		}
	}
	if rng != "" {
		_, span, _ := strings.Cut(rng, "=")
		loS, hiS, _ := strings.Cut(span, "-")
		lo, _ := strconv.ParseInt(loS, 10, 64)
		hi, _ := strconv.ParseInt(hiS, 10, 64)
		if int64(len(out)) != hi-lo+1 {
			return nil, errors.New("Incomplete range")
		}
	}
	return out, nil
}

func (s *hlsSession) initialTarget(ctx context.Context, initialMs, backMs int64) (int64, error) {
	pl, err := s.load(ctx)
	if err != nil {
		return 0, err
	}
	if pl.end {
		return 0, nil
	}
	last := pl.parts[len(pl.parts)-1]
	windowMs := last.start + last.length
	if windowMs < initialMs+backMs {
		return 0, errors.New("Seek outside HLS window")
	}
	return s.firstStart + windowMs - initialMs, nil
}

func (s *hlsSession) play(ctx context.Context, target, duration int64, allowBoundaryShort bool, sample func(pos, bytes, first int64) error) (int64, int64, error) {
	list, err := s.load(ctx)
	if err != nil {
		return 0, 0, err
	}
	if s.quality == extraction.AudioQualityMP4 {
		for _, p := range list.parts {
			if p.initMap == "" {
				return 0, 0, errors.New("HLS MP4 unavailable")
			}
		}
	}
	rel := target - s.firstStart
	index := -1
	for i, p := range list.parts {
		if p.start <= rel {
			index = i
		}
	}
	last := list.parts[len(list.parts)-1]
	if index < 0 || rel >= last.start+last.length {
		return 0, 0, errors.New("Seek outside HLS window")
	}
	if list.end && rel+duration > last.start+last.length+1000 {
		return 0, 0, errors.New("Seek outside HLS window")
	}
	part := list.parts[index]
	for i := index + 1; i < len(list.parts); i++ {
		if list.parts[i].discontinuity != part.discontinuity {
			boundary := s.firstStart + list.parts[i].start
			if boundary < target+duration {
				bBytes, bFirst, bErr := s.play(ctx, target, boundary-target, true, sample)
				if bErr != nil {
					return 0, 0, bErr
				}
				rem := duration*16 - bBytes
				aBytes, _, aErr := s.play(ctx, boundary, (rem+15)/16, false, func(_, bytes, _ int64) error {
					played := min(duration*16, bBytes+bytes)
					return sample(target+played/16, played, bFirst)
				})
				if aErr != nil {
					return 0, 0, aErr
				}
				return min(duration*16, bBytes+aBytes), bFirst, nil
			}
			break
		}
	}
	var extra []string
	if part.initMap != "" {
		extra = []string{"-f", "mp4"}
	}
	dec, err := startDecoder("pipe:0", rel-part.start, extra)
	if err != nil {
		return 0, 0, err
	}
	defer stopDecoder(dec)

	wCtx, wCancel := context.WithCancel(ctx)
	writerErr := make(chan error, 1)
	go func() {
		defer func() {
			if dec.stdin != nil {
				_ = dec.stdin.Close()
			}
		}()
		prevMap := ""
		active := list
		nextSeq := list.sequence + int64(index)
		refreshes := 0
		for {
			if wCtx.Err() != nil {
				writerErr <- wCtx.Err()
				return
			}
			at := nextSeq - active.sequence
			if at < 0 {
				writerErr <- errors.New("Seek outside HLS window")
				return
			}
			if at >= int64(len(active.parts)) {
				if active.end {
					writerErr <- nil
					return
				}
				refreshes++
				if refreshes > 128 {
					writerErr <- errors.New("HLS refresh limit")
					return
				}
				wait := time.Duration(active.target*500) * time.Millisecond
				wait = max(500*time.Millisecond, min(2*time.Second, wait))
				t := time.NewTimer(wait)
				select {
				case <-t.C:
				case <-wCtx.Done():
					t.Stop()
					writerErr <- wCtx.Err()
					return
				}
				var lErr error
				active, lErr = s.load(wCtx)
				if lErr != nil {
					writerErr <- lErr
					return
				}
				continue
			}
			item := active.parts[at]
			if s.firstStart+item.start >= target+duration+2000 || item.discontinuity != part.discontinuity {
				writerErr <- nil
				return
			}
			if item.initMap != "" {
				mapKey := item.initMap + "\x00" + item.mapRange
				if mapKey != prevMap {
					b, fErr := s.fetch(wCtx, item.initMap, item.mapRange, 8_388_608)
					if fErr != nil {
						writerErr <- fErr
						return
					}
					if _, wErr := dec.stdin.Write(b); wErr != nil {
						writerErr <- wErr
						return
					}
					prevMap = mapKey
				}
			}
			enc, fErr := s.fetch(wCtx, item.uri, item.byteRange, 8_388_608)
			if fErr != nil {
				writerErr <- fErr
				return
			}
			plain := enc
			if item.key != "" {
				keyBytes, kErr := s.fetch(wCtx, item.key, "", 16)
				if kErr != nil || len(keyBytes) != 16 {
					writerErr <- errors.New("Invalid HLS key")
					return
				}
				iv := item.iv
				if len(iv) == 0 {
					iv = make([]byte, 16)
					binary.BigEndian.PutUint64(iv[8:], uint64(nextSeq))
				}
				plain, kErr = decryptAES128CBC(enc, keyBytes, iv)
				if kErr != nil {
					writerErr <- kErr
					return
				}
			}
			if _, wErr := dec.stdin.Write(plain); wErr != nil {
				writerErr <- wErr
				return
			}
			nextSeq++
			if s.firstStart+item.start+item.length >= target+duration+2000 {
				writerErr <- nil
				return
			}
		}
	}()
	shortTol := int64(0)
	if allowBoundaryShort {
		shortTol = 50
	}
	checkSrc := func() error {
		select {
		case err := <-writerErr:
			if err != nil {
				return err
			}
			return nil
		default:
			return nil
		}
	}
	bytes, first, err := consumePcm(ctx, dec, target, duration, shortTol, checkSrc, sample)
	wCancel()
	stopDecoder(dec)
	<-writerErr
	if err != nil {
		return 0, 0, err
	}
	return bytes, first, nil
}

func decryptAES128CBC(ciphertext, key, iv []byte) ([]byte, error) {
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("Invalid HLS key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("Invalid HLS key")
	}
	out := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, ciphertext)
	pad := int(out[len(out)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(out) {
		return nil, errors.New("Invalid HLS key")
	}
	for i := len(out) - pad; i < len(out); i++ {
		if out[i] != byte(pad) {
			return nil, errors.New("Invalid HLS key")
		}
	}
	return out[:len(out)-pad], nil
}
