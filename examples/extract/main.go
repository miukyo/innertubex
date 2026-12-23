package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/cipher"
	"github.com/miukyo/innertubex/extraction"
	"github.com/miukyo/innertubex/sabr"
	"github.com/miukyo/innertubex/utils"
)

func main() {
	rawID := flag.String("id", "dQw4w9WgXcQ", "YouTube video ID or URL")
	qualityFlag := flag.String("quality", "HIGH", "Audio quality: AUTO|LOW|HIGH|MP4")
	wantVideo := flag.Bool("video", false, "Also resolve a video stream")
	maxHeight := flag.Int("max-height", 1080, "Maximum video height when -video is set")
	clientOverride := flag.String("client", "", "Optional playback client override ID (e.g. WEB_REMIX_SABR)")
	sabrFirst := flag.Bool("sabr-first", false, "Prefer SABR clients")
	outPath := flag.String("out", "", "Optional output file path to download audio bytes")
	maxBytes := flag.Int64("max-bytes", 0, "Optional byte limit when downloading with -out (0 = full stream)")
	printURL := flag.Bool("print-url", false, "Print resolved signed media URL (sensitive)")
	cookieFile := flag.String("cookie-file", "", "Optional path to a Cookie header file")
	premium := flag.Bool("premium", false, "Hint confirmed Premium account (requires -cookie-file)")
	gl := flag.String("gl", "", "Region code override (e.g. US)")
	hl := flag.String("hl", "", "Language code override (e.g. en)")
	timeout := flag.Duration("timeout", 60*time.Second, "Extraction/download timeout")
	flag.Parse()

	videoID := strings.TrimSpace(*rawID)
	if extracted, ok := utils.ExtractVideoID(videoID); ok {
		videoID = extracted
	}
	if videoID == "" {
		fmt.Fprintln(os.Stderr, "-id is required")
		os.Exit(2)
	}
	quality, ok := parseQuality(*qualityFlag)
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown quality %q (expected AUTO|LOW|HIGH|MP4)\n", *qualityFlag)
		os.Exit(2)
	}
	if *premium && *cookieFile == "" {
		fmt.Fprintln(os.Stderr, "-premium requires -cookie-file")
		os.Exit(2)
	}
	if *maxBytes < 0 {
		fmt.Fprintln(os.Stderr, "-max-bytes must be >= 0")
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	hc := &http.Client{}
	it := innertubex.New(hc)
	defer it.Close()
	if *gl != "" || *hl != "" {
		loc := it.Locale()
		if *gl != "" {
			loc.GL = strings.ToUpper(*gl)
		}
		if *hl != "" {
			loc.HL = *hl
		}
		it.SetLocale(loc)
	}
	if *cookieFile != "" {
		raw, err := os.ReadFile(*cookieFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cannot read cookie file: %v\n", err)
			os.Exit(2)
		}
		if err := it.SetCookie(strings.TrimSpace(string(raw))); err != nil {
			fmt.Fprintf(os.Stderr, "invalid cookie: %v\n", err)
			os.Exit(2)
		}
	}

	store := cipher.NewRemotePlayerConfigStore(hc, nil)
	cipherSvc := cipher.NewService(hc, store)
	defer cipherSvc.Dispose()

	ext := extraction.NewInnerTubeExtractor(
		extraction.NewYtConfigParser(hc, it, store, cipherSvc, nil),
		cipherSvc,
		it,
	)

	hints := extraction.DefaultContentHints()
	hints.WantVideo = *wantVideo
	hints.SabrFirst = *sabrFirst
	hints.PlaybackClientOverrideID = strings.TrimSpace(*clientOverride)
	hints.Premium = *premium
	if *wantVideo && *maxHeight > 0 {
		h := *maxHeight
		hints.MaxVideoHeight = &h
	}

	stream, err := ext.Extract(ctx, videoID, hints, nil, quality, "")
	if err != nil {
		var re *extraction.StreamResolveError
		if errors.As(err, &re) {
			fmt.Fprintf(os.Stderr, "extract failed (%s): %s\n", re.Reason, re.Message)
		} else {
			fmt.Fprintf(os.Stderr, "extract failed: %v\n", err)
		}
		os.Exit(1)
	}
	if stream == nil {
		fmt.Fprintln(os.Stderr, "no stream returned")
		os.Exit(1)
	}

	transport := "DIRECT"
	if stream.SabrBootstrap != nil {
		transport = "SABR"
	} else if stream.MimeType == "application/x-mpegURL" {
		transport = "HLS"
	}

	if stream.MediaMetadata != nil {
		m := stream.MediaMetadata
		fmt.Printf("Title:     %s\n", m.Title)
		fmt.Printf("Author:    %s\n", m.Author)
		if m.DurationSeconds != nil {
			fmt.Printf("Duration:  %ds\n", *m.DurationSeconds)
		}
		fmt.Printf("Live:      %t\n", m.IsLive)
	}
	fmt.Printf("VideoID:   %s\n", stream.VideoID)
	fmt.Printf("Client:    %s (profile=%s)\n", stream.ClientName, stream.ProfileID)
	fmt.Printf("Transport: %s\n", transport)
	fmt.Printf("Audio:     itag=%d mime=%s codecs=%q", stream.Itag, stream.MimeType, stream.Codecs)
	if stream.Bitrate != nil {
		fmt.Printf(" bitrate=%d", *stream.Bitrate)
	}
	if stream.SampleRate != nil {
		fmt.Printf(" sampleRate=%d", *stream.SampleRate)
	}
	if stream.ContentLengthBytes != nil {
		fmt.Printf(" contentLength=%d", *stream.ContentLengthBytes)
	}
	fmt.Println()
	if stream.ExpiresAt != nil {
		fmt.Printf("ExpiresAt: %s\n", stream.ExpiresAt.UTC().Format(time.RFC3339))
	}
	if stream.VideoItag != nil {
		fmt.Printf("Video:     itag=%d mime=%s codecs=%q", *stream.VideoItag, stream.VideoMimeType, stream.VideoCodecs)
		if stream.VideoWidth != nil && stream.VideoHeight != nil {
			fmt.Printf(" %dx%d", *stream.VideoWidth, *stream.VideoHeight)
		}
		if stream.VideoBitrate != nil {
			fmt.Printf(" bitrate=%d", *stream.VideoBitrate)
		}
		fmt.Println()
	}
	if len(stream.AvailableVideoHeights) > 0 {
		fmt.Printf("Heights:   %v\n", stream.AvailableVideoHeights)
	}
	if *printURL {
		fmt.Printf("AudioURL:  %s\n", stream.AudioURL)
		if stream.VideoURL != "" {
			fmt.Printf("VideoURL:  %s\n", stream.VideoURL)
		}
	}

	if *outPath != "" {
		if transport == "HLS" {
			fmt.Fprintln(os.Stderr, "download skipped: HLS playlists are not directly downloaded by this example")
			os.Exit(1)
		}
		n, err := downloadAudio(ctx, hc, stream, *outPath, *maxBytes)
		if err != nil {
			fmt.Fprintf(os.Stderr, "download failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Saved %d bytes to %s\n", n, *outPath)
	}
}

func parseQuality(v string) (extraction.AudioQuality, bool) {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "AUTO":
		return extraction.AudioQualityAuto, true
	case "LOW":
		return extraction.AudioQualityLow, true
	case "HIGH":
		return extraction.AudioQualityHigh, true
	case "MP4":
		return extraction.AudioQualityMP4, true
	default:
		return "", false
	}
}

func isAllowedMediaURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	isHost := host == "googlevideo.com" || strings.HasSuffix(host, ".googlevideo.com") ||
		host == "youtube.com" || strings.HasSuffix(host, ".youtube.com")
	return strings.ToLower(u.Scheme) == "https" && (port == "" || port == "443") &&
		u.User == nil && isHost && u.EscapedPath() == "/videoplayback"
}

func downloadAudio(ctx context.Context, hc *http.Client, stream *extraction.ExtractedStream, outPath string, maxBytes int64) (int64, error) {
	f, err := os.Create(outPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	var src io.ReadCloser
	if stream.SabrBootstrap != nil {
		src = sabr.NewAudioStream(hc, *stream.SabrBootstrap).Reader(ctx)
	} else {
		resp, err := doDirectGet(ctx, hc, stream)
		if err != nil {
			return 0, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		src = resp.Body
	}
	defer src.Close()

	var r io.Reader = src
	if maxBytes > 0 {
		r = io.LimitReader(src, maxBytes)
	}
	return io.Copy(f, r)
}

func doDirectGet(ctx context.Context, hc *http.Client, stream *extraction.ExtractedStream) (*http.Response, error) {
	noRedir := *hc
	noRedir.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	cur := stream.AudioURL
	for i := 0; i < 6; i++ {
		if !isAllowedMediaURL(cur) {
			return nil, errors.New("disallowed media URL")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cur, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range stream.Headers {
			req.Header.Set(k, v)
		}
		resp, err := noRedir.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 300 || resp.StatusCode >= 400 {
			return resp, nil
		}
		loc := resp.Header.Get("Location")
		_ = resp.Body.Close()
		if loc == "" {
			return nil, errors.New("redirect missing Location")
		}
		base, _ := url.Parse(cur)
		rel, err := url.Parse(loc)
		if err != nil {
			return nil, err
		}
		cur = base.ResolveReference(rel).String()
	}
	return nil, errors.New("too many media redirects")
}
