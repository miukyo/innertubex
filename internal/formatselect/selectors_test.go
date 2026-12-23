package formatselect

import (
	"encoding/base64"
	"testing"

	"github.com/miukyo/innertubex/models/response"
)

func intPtr(v int) *int { return &v }

func makeXtags(key, val string) string {
	entry := append([]byte{0x0A, byte(len(key))}, key...)
	entry = append(entry, 0x12, byte(len(val)))
	entry = append(entry, val...)
	msg := append([]byte{0x0A, byte(len(entry))}, entry...)
	return base64.RawURLEncoding.EncodeToString(msg)
}

func TestSelectBestAudioOriginalAndQualities(t *testing.T) {
	formats := []response.Format{
		{Itag: 251, MimeType: `audio/webm; codecs="opus"`, Bitrate: 256000, AudioChannels: intPtr(2), AudioSampleRate: intPtr(48000), URL: "https://a/dub", Xtags: makeXtags("acont", "dubbed")},
		{Itag: 250, MimeType: `audio/webm; codecs="opus"`, Bitrate: 128000, AudioChannels: intPtr(2), AudioSampleRate: intPtr(48000), URL: "https://a/orig", Xtags: makeXtags("acont", "original")},
		{Itag: 140, MimeType: `audio/mp4; codecs="mp4a.40.2"`, Bitrate: 130000, AudioChannels: intPtr(2), AudioSampleRate: intPtr(44100), URL: "https://a/mp4", Xtags: makeXtags("acont", "original")},
		{Itag: 18, MimeType: `video/mp4`, Width: intPtr(640), Height: intPtr(360), Bitrate: 999999, URL: "https://a/vid"},
	}
	if f := SelectBestAudioFormat(formats, AudioQualityHigh, true); f == nil || f.Itag != 140 {
		t.Fatalf("HIGH got %+v, want original 140", f)
	}
	if f := SelectBestAudioFormat(formats, AudioQualityAuto, true); f == nil || f.Itag != 250 {
		t.Fatalf("AUTO got %+v, want original webm 250", f)
	}
	if f := SelectBestAudioFormat(formats, AudioQualityLow, true); f == nil || f.Itag != 140 {
		t.Fatalf("LOW got %+v, want mp4 140", f)
	}
	if f := SelectBestAudioFormat(formats, AudioQualityMP4, true); f == nil || f.Itag != 140 {
		t.Fatalf("MP4 got %+v, want 140", f)
	}
}

func TestSelectBestVideoFormat(t *testing.T) {
	formats := []response.Format{
		{Itag: 137, MimeType: `video/mp4; codecs="avc1"`, Width: intPtr(1920), Height: intPtr(1080), Bitrate: 4000000, URL: "https://v/1080"},
		{Itag: 247, MimeType: `video/webm; codecs="vp9"`, Width: intPtr(1280), Height: intPtr(720), Bitrate: 1200000, URL: "https://v/720-vp9"},
		{Itag: 398, MimeType: `video/mp4; codecs="av01"`, Width: intPtr(1280), Height: intPtr(720), Bitrate: 900000, URL: "https://v/720-av1"},
		{Itag: 136, MimeType: `video/mp4; codecs="avc1"`, Width: intPtr(1280), Height: intPtr(720), Bitrate: 2000000, URL: "https://v/720-avc-hi"},
	}
	if f := SelectBestVideoFormat(formats, true, 720); f == nil || f.Itag != 247 {
		t.Fatalf("720 cap got %+v, want 247 (vp9 lower bitrate over avc/av1)", f)
	}
	if f := SelectBestVideoFormat(formats, true, 480); f == nil || f.Itag != 247 {
		t.Fatalf("480 cap fallback got %+v, want smallest height best 247", f)
	}
}
