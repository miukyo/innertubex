package utils

import (
	"testing"
)

func TestSanitizeCookieString(t *testing.T) {
	got, err := SanitizeCookieString("  Cookie:  SID=abc;\r\n\tSAPISID=def  ")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got != "SID=abc;SAPISID=def" {
		t.Fatalf("got %q", got)
	}

	got, err = SanitizeCookieString("cookie: a=1; b=2")
	if err != nil || got != "a=1; b=2" {
		t.Fatalf("got %q, err=%v", got, err)
	}

	if _, err := SanitizeCookieString("SID=abc\x00def"); err == nil {
		t.Fatal("expected error for NUL control character")
	}
}

func TestParseCookieString(t *testing.T) {
	m, err := ParseCookieString("Cookie: SAPISID=xyz; foo=bar=baz; ; empty=")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if m["SAPISID"] != "xyz" || m["foo"] != "bar=baz" || m["empty"] != "" {
		t.Fatalf("unexpected map: %#v", m)
	}
}

func TestSanitizeVisitorData(t *testing.T) {
	if got := SanitizeVisitorData("  Cg t\r\n123  "); got != "Cgt123" {
		t.Fatalf("got %q", got)
	}
	if got := SanitizeVisitorData("   "); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
	if got := SanitizeVisitorData("abc\u20acdef"); got != "" {
		t.Fatalf("expected empty for non-ASCII, got %q", got)
	}
}

func TestEncodeAndDecodeQueryComponent(t *testing.T) {
	raw := "hello world~-._!*'()&=/é"
	enc := EncodeQueryComponent(raw)
	if enc != "hello%20world~-._%21%2A%27%28%29%26%3D%2F%C3%A9" {
		t.Fatalf("got %q", enc)
	}
	dec, err := DecodeQueryComponent(enc)
	if err != nil || dec != raw {
		t.Fatalf("roundtrip failed: %q err=%v", dec, err)
	}
	decPlus, err := DecodeQueryComponent("a+b%20c")
	if err != nil || decPlus != "a b c" {
		t.Fatalf("plus decode failed: %q err=%v", decPlus, err)
	}
	if _, err := DecodeQueryComponent("%ZZ"); err == nil {
		t.Fatal("expected error on invalid percent encoding")
	}
}

func TestSHA1Hex(t *testing.T) {
	// Known SHA-1 vector for "abc"
	if got := SHA1Hex("abc"); got != "a9993e364706816aba3e25717850c26c9cd0d89d" {
		t.Fatalf("got %q", got)
	}
}

func TestYouTubeURLParser(t *testing.T) {
	tests := []struct {
		input string
		ok    bool
		kind  ParsedURLKind
		id    string
	}{
		{"https://youtu.be/dQw4w9WgXcQ", true, KindVideo, "dQw4w9WgXcQ"},
		{"youtu.be/dQw4w9WgXcQ", true, KindVideo, "dQw4w9WgXcQ"},
		{"https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=10s", true, KindVideo, "dQw4w9WgXcQ"},
		{"https://www.youtube.com/shorts/dQw4w9WgXcQ", true, KindVideo, "dQw4w9WgXcQ"},
		{"https://www.youtube.com/playlist?list=PL12345", true, KindPlaylist, "PL12345"},
		{"https://music.youtube.com/playlist?list=OLAK5uy_abc", true, KindAlbum, "OLAK5uy_abc"},
		{"https://music.youtube.com/playlist?list=MPREb_abc", true, KindAlbum, "MPREb_abc"},
		{"https://music.youtube.com/playlist?list=PL12345", true, KindPlaylist, "PL12345"},
		{"https://music.youtube.com/browse/MPREb_xyz", true, KindAlbum, "MPREb_xyz"},
		{"https://www.youtube.com/browse/MPREb_xyz", false, 0, ""},
		{"https://music.youtube.com/channel/UC_1234", true, KindArtist, "UC_1234"},
		{"https://user:pass@www.youtube.com/watch?v=dQw4w9WgXcQ", false, 0, ""},
		{"https://evil.example.com/watch?v=dQw4w9WgXcQ", false, 0, ""},
		{"https://www.youtube.com/watch?v=short", false, 0, ""},
		{"https://www.youtube.com/watch?v=dQw4w9WgXcQ extra", false, 0, ""},
		{"   ", false, 0, ""},
	}
	for _, tc := range tests {
		got, ok := ParseYouTubeURL(tc.input)
		if ok != tc.ok || got.Kind != tc.kind || got.ID != tc.id {
			t.Errorf("ParseYouTubeURL(%q) = (%+v, %v), want (%v/%q, %v)", tc.input, got, ok, tc.kind, tc.id, tc.ok)
		}
	}
	if !IsYouTubeURL("https://youtu.be/dQw4w9WgXcQ") {
		t.Fatal("expected IsYouTubeURL true")
	}
	if id, ok := ExtractPlaylistID("https://music.youtube.com/browse/MPREb_xyz"); !ok || id != "MPREb_xyz" {
		t.Fatalf("ExtractPlaylistID album failed: %q %v", id, ok)
	}
	if ep, ok := CreateWatchEndpoint("https://youtu.be/dQw4w9WgXcQ"); !ok || ep.VideoID != "dQw4w9WgXcQ" {
		t.Fatalf("CreateWatchEndpoint failed: %+v %v", ep, ok)
	}
}
