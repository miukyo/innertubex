package innertubex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/miukyo/innertubex/models"
)

func TestEncodeCreateCommentParamsAndComments(t *testing.T) {
	got, err := EncodeCreateCommentParams("dQw4w9WgXcQ")
	if err != nil {
		t.Fatalf("EncodeCreateCommentParams: %v", err)
	}
	if got == "" || strings.ContainsAny(got, "+/=") {
		t.Fatalf("unexpected encoded params: %q", got)
	}
	if _, err := EncodeCreateCommentParams("   "); err == nil {
		t.Fatal("expected error for blank video ID")
	}

	var seenPaths []string
	var seenPageID string
	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seenPaths = append(seenPaths, req.URL.Path)
		seenPageID = req.Header.Get("X-Goog-PageId")
		return makeResponse(200, `{"actionResults":[{"status":"STATUS_SUCCEEDED"}]}`, nil), nil
	})})
	defer it.Close()
	_ = it.ReplaceSession("SAPISID=s1", "vd", "ds", "0", true, "brand-1")

	resp, err := it.CreateComment(context.Background(), models.ClientWeb, "dQw4w9WgXcQ", "nice")
	if err != nil {
		t.Fatalf("CreateComment: %v", err)
	}
	_ = resp.Body.Close()
	if seenPageID != "brand-1" || seenPaths[0] != "/youtubei/v1/comment/create_comment" {
		t.Fatalf("unexpected path=%v pageId=%q", seenPaths, seenPageID)
	}
	if _, err := it.CreateComment(context.Background(), models.ClientWeb, "bad-id", "nice"); err == nil {
		t.Fatal("expected invalid video ID rejection")
	}
	resp, err = it.LikeVideo(context.Background(), models.ClientWebRemix, "dQw4w9WgXcQ")
	if err != nil {
		t.Fatalf("LikeVideo: %v", err)
	}
	_ = resp.Body.Close()
	resp, err = it.SubscribeChannel(context.Background(), models.ClientWebRemix, "UC1234", "")
	if err != nil {
		t.Fatalf("SubscribeChannel: %v", err)
	}
	_ = resp.Body.Close()
}

func TestPlaylistEditsAndSetThumbnail(t *testing.T) {
	var bodyLog []map[string]any
	step := 0
	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		step++
		switch {
		case strings.HasPrefix(req.URL.Path, "/playlist_image_upload/"):
			if req.Header.Get("X-Goog-Upload-Command") == "start" {
				h := make(http.Header)
				h.Set("X-Goog-Upload-Id", "up-42")
				return makeResponse(200, "", h), nil
			}
			if !strings.Contains(req.URL.RawQuery, "upload_id=up-42") {
				t.Errorf("missing upload_id query: %s", req.URL)
			}
			return makeResponse(200, `{"encryptedBlobId":"blob-99"}`, nil), nil
		default:
			raw, _ := io.ReadAll(req.Body)
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			bodyLog = append(bodyLog, m)
			return makeResponse(200, `{"status":"STATUS_SUCCEEDED"}`, nil), nil
		}
	})})
	defer it.Close()
	_ = it.ReplaceSession("SAPISID=s1", "vd", "ds", "0", true, "")

	resp, err := it.MovePlaylistSong(context.Background(), models.ClientWebRemix, "VLPL123", "setA", nil)
	if err != nil {
		t.Fatalf("MovePlaylistSong: %v", err)
	}
	_ = resp.Body.Close()
	if bodyLog[0]["playlistId"] != "PL123" {
		t.Fatalf("VL prefix not stripped: %v", bodyLog[0])
	}
	actions := bodyLog[0]["actions"].([]any)
	moveAction := actions[0].(map[string]any)
	if val, present := moveAction["movedSetVideoIdSuccessor"]; !present || val != nil {
		t.Fatalf("expected explicit null movedSetVideoIdSuccessor, got present=%t val=%v", present, val)
	}

	resp, err = it.SetPlaylistThumbnail(context.Background(), models.ClientWebRemix, "VLPL123", []byte("pngbytes"))
	if err != nil {
		t.Fatalf("SetPlaylistThumbnail: %v", err)
	}
	_ = resp.Body.Close()
	if step != 4 {
		t.Fatalf("expected 4 total HTTP calls (1 move + 3 thumb), got %d", step)
	}
}

func TestUploadSongStreamAndURLValidation(t *testing.T) {
	if _, err := validatedUploadURL("https://upload.youtube.com/upload/%2e%2e/evil"); err == nil {
		t.Fatal("expected percent-encoded dot-segment rejection")
	}
	if _, err := validatedUploadURL("https://evil.example/upload/usermusic/http"); err == nil {
		t.Fatal("expected untrusted host rejection")
	}

	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("X-Goog-Upload-Command") == "start" {
			h := make(http.Header)
			h.Set("X-Goog-Upload-URL", "https://upload.youtube.com/upload/usermusic/http?upload_id=abc")
			return makeResponse(200, "", h), nil
		}
		b, _ := io.ReadAll(req.Body)
		if !bytes.Equal(b, []byte("audio-data")) {
			t.Errorf("unexpected upload bytes: %q", b)
		}
		return makeResponse(200, `{"ok":true}`, nil), nil
	})})
	defer it.Close()
	_ = it.ReplaceSession("SAPISID=s1", "vd", "ds", "0", true, "")

	// >= 300 MiB rejected
	if _, err := it.UploadSongStream(context.Background(), "big.mp3", maxUploadBytes, nil, func() io.Reader { return nil }); err == nil {
		t.Fatal("expected >= 300 MiB upload rejection")
	}
	var lastProgress float32
	resp, err := it.UploadSong(context.Background(), "song.mp3", []byte("audio-data"), func(p float32) { lastProgress = p })
	if err != nil {
		t.Fatalf("UploadSong: %v", err)
	}
	_ = resp.Body.Close()
	if lastProgress != 1.0 {
		t.Fatalf("expected final progress 1.0, got %v", lastProgress)
	}

	// Transport error redaction on upload start
	itErr := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Post", URL: "https://upload.youtube.com/upload/usermusic/http?secret=leak", Err: io.EOF}
	})})
	defer itErr.Close()
	_, err = itErr.UploadSong(context.Background(), "song.mp3", []byte("x"), nil)
	if err == nil || strings.Contains(err.Error(), "leak") {
		t.Fatalf("expected redacted upload error, got %v", err)
	}
}
