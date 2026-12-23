package sabr

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func umpPartBytes(typ int, payload []byte) []byte {
	var b bytes.Buffer
	b.Write(writeUmpVarint(typ))
	b.Write(writeUmpVarint(len(payload)))
	b.Write(payload)
	return b.Bytes()
}

func mediaHeaderBytes(headerID int, videoID string, fid FormatID, isInit bool, seq int, startMs, durMs, contentLen int64) []byte {
	w := &protoWriter{}
	w.int32(1, headerID)
	if videoID != "" {
		w.string(2, videoID)
	}
	w.int32(3, fid.Itag)
	if fid.LastModified > 0 {
		w.int64(4, fid.LastModified)
	}
	w.bool(8, isInit)
	w.int32(9, seq)
	w.int64(11, startMs)
	w.int64(12, durMs)
	w.int64(14, contentLen)
	return w.toBytes()
}

func TestUmpVarintAndPart21Streaming(t *testing.T) {
	for _, v := range []int{0, 1, 127, 128, 16383, 16384, 2097151, 2097152, 268435455, 268435456} {
		enc := writeUmpVarint(v)
		got, next, ok, err := readUmpVarint(enc, 0, len(enc))
		if err != nil || !ok || got != v || next != len(enc) {
			t.Fatalf("varint %d => got=%d next=%d ok=%t err=%v", v, got, next, ok, err)
		}
	}

	// Verify byte-by-byte streaming of UMP part 21
	var wire bytes.Buffer
	wire.Write(umpPartBytes(umpPartMedia, []byte{7, 'h', 'e', 'l', 'l', 'o'}))
	var streamed []byte
	var ends int
	r := newUmpReader(1024, nil)
	for _, b := range wire.Bytes() {
		err := r.feedStreaming([]byte{b}, 0, 1, umpPartMedia,
			func(typ, size int) (bool, error) { return true, nil },
			func(data []byte) (bool, error) { streamed = append(streamed, data...); return true, nil },
			func() (bool, error) { ends++; return true, nil },
			func(int, []byte) (bool, error) { return true, nil },
		)
		if err != nil {
			t.Fatalf("feedStreaming: %v", err)
		}
	}
	if err := r.finish(); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if !bytes.Equal(streamed, []byte{7, 'h', 'e', 'l', 'l', 'o'}) || ends != 1 {
		t.Fatalf("streamed=%q ends=%d", streamed, ends)
	}
}

func TestProtoCodecField19_6AndProtectionStatus(t *testing.T) {
	bs := Bootstrap{
		VideoID:                      "vid1",
		ServerAbrStreamingURL:        "https://rr1.googlevideo.com/videoplayback?sig=secret",
		VideoPlaybackUstreamerConfig: []byte{1, 2, 3},
		ClientName:                   1,
		ClientVersion:                "2.20260708.00.00",
		AudioFormat:                  FormatID{Itag: 251, LastModified: 100},
		DiscardVideoFormat:           FormatID{Itag: 160, LastModified: 200},
		DiscardVideoHeight:           144,
		DurationMs:                   10000,
	}
	// Verify redaction on String()
	if strings.Contains(bs.String(), "secret") || strings.Contains(bs.String(), "googlevideo") {
		t.Fatalf("Bootstrap.String() leaked URL: %q", bs.String())
	}
	if strings.Contains((RedirectEvent{URL: "https://secret.example"}).String(), "secret") {
		t.Fatal("RedirectEvent.String() leaked URL")
	}
	if strings.Contains((Context{Type: 1, Value: []byte("topsecret")}).String(), "topsecret") {
		t.Fatal("Context.String() leaked value")
	}
	if strings.Contains((NextRequestPolicyEvent{PlaybackCookie: []byte("cookie")}).String(), "cookie") {
		t.Fatal("NextRequestPolicyEvent.String() leaked cookie")
	}

	reqBytes, err := encodeRequest(bs, 0, false, nil, nil, nil, nil, mediaTypeAudio, nil, nil)
	if err != nil {
		t.Fatalf("encodeRequest: %v", err)
	}
	// Verify field 19 contains empty packed field 6 (tag 0x32, len 0x00)
	pr := newProtoReader(reqBytes)
	found19_6 := false
	for pr.hasRemaining() {
		tag, err := pr.tag()
		if err != nil {
			t.Fatal(err)
		}
		if tag.field() == 19 {
			sub, err := pr.slice(1024)
			if err != nil {
				t.Fatal(err)
			}
			for sub.hasRemaining() {
				st, err := sub.tag()
				if err != nil {
					t.Fatal(err)
				}
				if st.field() == 6 && st.wireType() == 2 {
					b, err := sub.bytesVal(1024)
					if err != nil || len(b) != 0 {
						t.Fatalf("expected empty field 19.6, got len=%d err=%v", len(b), err)
					}
					found19_6 = true
				} else {
					_ = sub.skip(st)
				}
			}
		} else {
			_ = pr.skip(tag)
		}
	}
	if !found19_6 {
		t.Fatal("encodeRequest omitted empty field 19.6")
	}

	// StreamProtectionStatus omitted maxRetries == -1 vs explicit 0
	w := &protoWriter{}
	w.int32(1, 2)
	spOmitted, err := decodeStreamProtectionStatus(w.toBytes())
	if err != nil || spOmitted.Status != 2 || spOmitted.MaxRetries != -1 {
		t.Fatalf("omitted maxRetries: %+v err=%v", spOmitted, err)
	}
	w.int32(2, 0)
	spZero, err := decodeStreamProtectionStatus(w.toBytes())
	if err != nil || spZero.MaxRetries != 0 {
		t.Fatalf("explicit 0 maxRetries: %+v err=%v", spZero, err)
	}
}

func TestAudioStreamEndToEndRetryAndRedaction(t *testing.T) {
	bs := Bootstrap{
		VideoID:                      "vid1",
		ServerAbrStreamingURL:        "https://rr1---sn.googlevideo.com/videoplayback?sig=TOPSECRET",
		VideoPlaybackUstreamerConfig: []byte{1, 2, 3},
		ClientName:                   1,
		ClientVersion:                "2.20260708.00.00",
		AudioFormat:                  FormatID{Itag: 251, LastModified: 100},
		DiscardVideoFormat:           FormatID{Itag: 160, LastModified: 200},
		DiscardVideoHeight:           144,
		DurationMs:                   2000,
	}

	var calls atomic.Int32
	buildUMP := func() []byte {
		var b bytes.Buffer
		initHdr := mediaHeaderBytes(0, "vid1", bs.AudioFormat, true, 0, 0, 0, 4)
		b.Write(umpPartBytes(umpPartMediaHeader, initHdr))
		b.Write(umpPartBytes(umpPartMedia, append([]byte{0}, []byte("INIT")...)))
		b.Write(umpPartBytes(umpPartMediaEnd, []byte{0}))
		segHdr := mediaHeaderBytes(1, "vid1", bs.AudioFormat, false, 0, 0, 2000, 4)
		b.Write(umpPartBytes(umpPartMediaHeader, segHdr))
		b.Write(umpPartBytes(umpPartMedia, append([]byte{1}, []byte("DATA")...)))
		b.Write(umpPartBytes(umpPartMediaEnd, []byte{1}))
		b.Write(umpPartBytes(umpPartEndOfTrack, nil))
		return b.Bytes()
	}

	hc := &http.Client{Transport: rtFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("expected Accept-Encoding: identity, got %q", req.Header.Get("Accept-Encoding"))
		}
		if calls.Add(1) == 1 {
			return &http.Response{StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		h := make(http.Header)
		h.Set("Content-Type", contentTypeUMP)
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(bytes.NewReader(buildUMP()))}, nil
	})}
	stream := NewAudioStream(hc, bs, WithRetryDelay(func(context.Context, time.Duration) error { return nil }))
	var got []byte
	for ch, err := range stream.Chunks(context.Background()) {
		if err != nil {
			t.Fatalf("unexpected stream error: %v", err)
		}
		got = append(got, ch.Data...)
	}
	if string(got) != "INITDATA" || calls.Load() != 2 {
		t.Fatalf("got=%q calls=%d", got, calls.Load())
	}

	// Redirect rejected + transport URL error redacted
	hcRedir := &http.Client{Transport: rtFunc(func(req *http.Request) (*http.Response, error) {
		h := make(http.Header)
		h.Set("Location", "https://evil.example/x")
		return &http.Response{StatusCode: 302, Header: h, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	for _, err := range NewAudioStream(hcRedir, bs).Chunks(context.Background()) {
		if err == nil || strings.Contains(err.Error(), "TOPSECRET") {
			t.Fatalf("expected redacted redirect error, got %v", err)
		}
	}

	hcErr := &http.Client{Transport: rtFunc(func(req *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Post", URL: bs.ServerAbrStreamingURL, Err: io.EOF}
	})}
	for _, err := range NewAudioStream(hcErr, bs, WithRetryDelay(func(context.Context, time.Duration) error { return nil })).Chunks(context.Background()) {
		if err == nil || strings.Contains(err.Error(), "TOPSECRET") {
			t.Fatalf("expected redacted transport error, got %v", err)
		}
	}
}
