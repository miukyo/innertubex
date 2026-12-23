package formatselect

import (
	"encoding/base64"
	"math"
	"strings"

	"github.com/miukyo/innertubex/models/response"
)

// AudioQuality controls audio format selection preferences.
type AudioQuality string

const (
	AudioQualityAuto AudioQuality = "AUTO"
	AudioQualityLow  AudioQuality = "LOW"
	AudioQualityHigh AudioQuality = "HIGH"
	AudioQualityMP4  AudioQuality = "MP4"
)

const maxXtagsLength = 1024

// SelectBestAudioFormat selects the best matching audio format from formats.
// Multi-language uploads prioritize acont=original (from xtags) then audioIsDefault=true.
func SelectBestAudioFormat(formats []response.Format, quality AudioQuality, requireURL bool) *response.Format {
	var filtered []response.Format
	for _, f := range formats {
		if !f.IsAudio() {
			continue
		}
		if !hasPrefixFold(f.MimeType, "audio/") {
			continue
		}
		if requireURL && strings.TrimSpace(f.URL) == "" {
			continue
		}
		filtered = append(filtered, f)
	}
	valid := originalAudioTrack(filtered)
	if len(valid) == 0 {
		return nil
	}
	switch quality {
	case AudioQualityLow:
		if best := minBitrate(valid, "audio/mp4"); best != nil {
			return best
		}
		return minBitrate(valid, "")
	case AudioQualityAuto:
		if best := maxAudioScore(valid, "audio/webm"); best != nil {
			return best
		}
		return maxAudioScore(valid, "")
	case AudioQualityHigh:
		best := valid[0]
		for _, f := range valid[1:] {
			if compareHighAudio(f, best) > 0 {
				best = f
			}
		}
		return &best
	case AudioQualityMP4:
		return maxAudioScore(valid, "audio/mp4")
	default:
		if best := maxAudioScore(valid, "audio/webm"); best != nil {
			return best
		}
		return maxAudioScore(valid, "")
	}
}

// SelectBestVideoFormat chooses the highest-resolution video format up to maxHeight
// (falling back to the smallest available height group when all exceed maxHeight),
// preferring AVC/VP9 over AV1 and lower positive bitrate at equal resolution.
func SelectBestVideoFormat(formats []response.Format, requireURL bool, maxHeight int) *response.Format {
	var videoFormats []response.Format
	for _, f := range formats {
		if requireURL && strings.TrimSpace(f.URL) == "" {
			continue
		}
		if f.Width == nil || f.Height == nil || *f.Height <= 0 {
			continue
		}
		videoFormats = append(videoFormats, f)
	}
	if len(videoFormats) == 0 {
		return nil
	}
	var within []response.Format
	for _, f := range videoFormats {
		if *f.Height <= maxHeight {
			within = append(within, f)
		}
	}
	if len(within) > 0 {
		best := within[0]
		for _, f := range within[1:] {
			if compareVideo(f, best) > 0 {
				best = f
			}
		}
		return &best
	}
	minH := *videoFormats[0].Height
	for _, f := range videoFormats[1:] {
		if *f.Height < minH {
			minH = *f.Height
		}
	}
	var smallest []response.Format
	for _, f := range videoFormats {
		if *f.Height == minH {
			smallest = append(smallest, f)
		}
	}
	best := smallest[0]
	for _, f := range smallest[1:] {
		if compareVideo(f, best) > 0 {
			best = f
		}
	}
	return &best
}

func originalAudioTrack(formats []response.Format) []response.Format {
	var orig []response.Format
	for _, f := range formats {
		if readXtagsAudioContent(f.Xtags) == "original" {
			orig = append(orig, f)
		}
	}
	if len(orig) > 0 {
		return orig
	}
	var def []response.Format
	for _, f := range formats {
		if f.AudioTrack != nil && f.AudioTrack.AudioIsDefault != nil && *f.AudioTrack.AudioIsDefault {
			def = append(def, f)
		}
	}
	if len(def) > 0 {
		return def
	}
	return formats
}

func minBitrate(formats []response.Format, mimeFilter string) *response.Format {
	var best *response.Format
	for i := range formats {
		f := &formats[i]
		if mimeFilter != "" && !containsFold(f.MimeType, mimeFilter) {
			continue
		}
		if best == nil || f.Bitrate < best.Bitrate {
			cp := *f
			best = &cp
		}
	}
	return best
}

func maxAudioScore(formats []response.Format, mimeFilter string) *response.Format {
	var best *response.Format
	var bestScore int64
	for i := range formats {
		f := &formats[i]
		if mimeFilter != "" && !containsFold(f.MimeType, mimeFilter) {
			continue
		}
		sc := audioFormatScore(*f)
		if best == nil || sc > bestScore {
			cp := *f
			best = &cp
			bestScore = sc
		}
	}
	return best
}

func audioFormatScore(f response.Format) int64 {
	var codecRank int64
	switch {
	case containsFold(f.MimeType, "audio/webm"):
		codecRank = 100
	case containsFold(f.MimeType, "audio/mp4"):
		codecRank = 50
	}
	var channelBonus int64 = 25_000
	if f.AudioChannels != nil {
		switch *f.AudioChannels {
		case 2:
			channelBonus = 50_000
		case 1:
			channelBonus = 0
		}
	}
	sr := 0
	if f.AudioSampleRate != nil {
		sr = *f.AudioSampleRate
	}
	if sr < 0 {
		sr = 0
	}
	if sr > 48_000 {
		sr = 48_000
	}
	return codecRank*1_000_000 + channelBonus + int64(f.Bitrate) + int64(sr/10)
}

func compareHighAudio(a, b response.Format) int {
	if a.Bitrate != b.Bitrate {
		if a.Bitrate < b.Bitrate {
			return -1
		}
		return 1
	}
	ra, rb := audioChannelRank(a), audioChannelRank(b)
	if ra != rb {
		return ra - rb
	}
	sa, sb := clampedSampleRate(a), clampedSampleRate(b)
	if sa != sb {
		return sa - sb
	}
	return audioContainerRank(a) - audioContainerRank(b)
}

func audioChannelRank(f response.Format) int {
	if f.AudioChannels == nil {
		return 1
	}
	if *f.AudioChannels == 2 {
		return 2
	}
	return 0
}

func clampedSampleRate(f response.Format) int {
	if f.AudioSampleRate == nil || *f.AudioSampleRate < 0 {
		return 0
	}
	if *f.AudioSampleRate > 48_000 {
		return 48_000
	}
	return *f.AudioSampleRate
}

func audioContainerRank(f response.Format) int {
	switch {
	case containsFold(f.MimeType, "audio/webm"):
		return 2
	case containsFold(f.MimeType, "audio/mp4"):
		return 1
	default:
		return 0
	}
}

func compareVideo(a, b response.Format) int {
	ha, hb := 0, 0
	if a.Height != nil {
		ha = *a.Height
	}
	if b.Height != nil {
		hb = *b.Height
	}
	if ha != hb {
		if ha < hb {
			return -1
		}
		return 1
	}
	ca, cb := videoCodecRank(a.MimeType), videoCodecRank(b.MimeType)
	if ca != cb {
		return ca - cb
	}
	// Prefer lower positive bitrate at equal height & codec rank.
	ba, bb := math.MaxInt, math.MaxInt
	if a.Bitrate > 0 {
		ba = a.Bitrate
	}
	if b.Bitrate > 0 {
		bb = b.Bitrate
	}
	if ba != bb {
		if ba > bb {
			return -1
		}
		return 1
	}
	return 0
}

func videoCodecRank(mime string) int {
	lower := strings.ToLower(mime)
	switch {
	case strings.Contains(lower, "av01"):
		return 1
	case strings.Contains(lower, "avc1"),
		strings.Contains(lower, "vp09"),
		strings.Contains(lower, "vp9"),
		strings.Contains(lower, "video/mp4"),
		strings.Contains(lower, "video/webm"):
		return 2
	default:
		return 0
	}
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// readXtagsAudioContent decodes a base64url protobuf repeated {1: key, 2: value}
// entry map from xtags and returns the value for key "acont".
func readXtagsAudioContent(encoded string) string {
	if encoded == "" || len(encoded) > maxXtagsLength {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil {
		return ""
	}
	pos := 0
	for pos < len(raw) {
		tag, n := readProtoVarint(raw[pos:])
		if n <= 0 {
			return ""
		}
		pos += n
		field := tag >> 3
		wire := tag & 7
		if field != 1 || wire != 2 {
			next, ok := skipProtoField(raw, pos, wire)
			if !ok {
				return ""
			}
			pos = next
			continue
		}
		length, n := readProtoVarint(raw[pos:])
		if n <= 0 || length > uint64(len(raw)-pos-n) {
			return ""
		}
		pos += n
		entry := raw[pos : pos+int(length)]
		pos += int(length)
		var key, val string
		hasVal := false
		ep := 0
		for ep < len(entry) {
			et, en := readProtoVarint(entry[ep:])
			if en <= 0 {
				return ""
			}
			ep += en
			ef := et >> 3
			ew := et & 7
			if (ef == 1 || ef == 2) && ew == 2 {
				el, en2 := readProtoVarint(entry[ep:])
				if en2 <= 0 || el > uint64(len(entry)-ep-en2) {
					return ""
				}
				ep += en2
				chunk := entry[ep : ep+int(el)]
				ep += int(el)
				if ef == 1 {
					key = string(chunk)
				} else {
					val = string(chunk)
					hasVal = true
				}
			} else {
				next, ok := skipProtoField(entry, ep, ew)
				if !ok {
					return ""
				}
				ep = next
			}
		}
		if key == "acont" && hasVal {
			return val
		}
	}
	return ""
}

func readProtoVarint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		c := b[i]
		if i == 9 && (c&0xFE) != 0 {
			return 0, -1
		}
		v |= uint64(c&0x7F) << (7 * i)
		if c&0x80 == 0 {
			return v, i + 1
		}
	}
	return 0, -1
}

func skipProtoField(b []byte, pos int, wire uint64) (int, bool) {
	switch wire {
	case 0:
		_, n := readProtoVarint(b[pos:])
		if n <= 0 {
			return 0, false
		}
		return pos + n, true
	case 1:
		if pos+8 > len(b) {
			return 0, false
		}
		return pos + 8, true
	case 2:
		l, n := readProtoVarint(b[pos:])
		if n <= 0 || l > uint64(len(b)-pos-n) {
			return 0, false
		}
		return pos + n + int(l), true
	case 5:
		if pos+4 > len(b) {
			return 0, false
		}
		return pos + 4, true
	default:
		return 0, false
	}
}
