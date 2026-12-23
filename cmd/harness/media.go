package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/miukyo/innertubex/extraction"
	"github.com/miukyo/innertubex/sabr"
)

func matchesProfile(requested string, s *extraction.ExtractedStream) bool {
	if _, isAuto := automaticSelections[requested]; isAuto {
		all := extraction.AutomaticManifests()
		if opt := extraction.FindCatalogOption("VISIONOS_0_1"); opt != nil {
			all = append(all, opt.Manifest)
		}
		usedPo := strings.HasSuffix(s.ProfileID, "__po")
		for _, m := range all {
			ids := extraction.ProfileIDs(m, usedPo)
			if _, ok := ids[s.ProfileID]; ok {
				return true
			}
		}
		return false
	}
	if extraction.ManifestIDFromProfileID(s.ProfileID) != requested {
		return false
	}
	opt := extraction.FindBenchmarkOption(requested)
	if opt == nil {
		return false
	}
	ids := extraction.ProfileIDs(opt.Manifest, strings.HasSuffix(s.ProfileID, "__po"))
	_, ok := ids[s.ProfileID]
	return ok
}

func allowedMedia(raw string) bool {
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

type mediaRedirectTransport struct {
	base http.RoundTripper
}

func (t *mediaRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !allowedMedia(req.URL.String()) {
		return t.base.RoundTrip(req)
	}
	cur := req
	for i := 0; i < 6; i++ {
		resp, err := t.base.RoundTrip(cur)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 300 || resp.StatusCode >= 400 {
			return resp, nil
		}
		loc := resp.Header.Get("Location")
		if loc == "" {
			return resp, nil
		}
		rel, pErr := url.Parse(loc)
		if pErr != nil {
			return resp, nil
		}
		target := cur.URL.ResolveReference(rel)
		if !allowedMedia(target.String()) {
			return resp, nil
		}
		_ = resp.Body.Close()
		next := cur.Clone(cur.Context())
		next.URL = target
		next.Host = target.Host
		cur = next
	}
	return nil, errors.New("Media exceeded the redirect limit")
}

func sabrHTTPStatus(status *int) string {
	if status == nil {
		return "unknown"
	}
	return fmt.Sprintf("%d", *status)
}

func safeSabrFailure(cat string) string {
	switch cat {
	case "":
		return "none"
	case "ATTESTATION_REQUIRED", "RELOAD_PLAYER", "PROTOCOL":
		return cat
	default:
		return "other"
	}
}

func deleteCapture(p string) error {
	if err := os.RemoveAll(p); err != nil {
		return errors.New("capture_cleanup")
	}
	return nil
}

type sabrProgress struct {
	received         int64
	media            int64
	durationMs       int64
	firstMediaByteMs int64
	initialized      bool
}

func newSabrProgress() *sabrProgress {
	return &sabrProgress{firstMediaByteMs: -1}
}

func (p *sabrProgress) record(chunk sabr.Chunk, elapsedMs, limit int64) error {
	if p.received+int64(len(chunk.Data)) > limit {
		return errors.New("Media byte limit")
	}
	p.received += int64(len(chunk.Data))
	if chunk.IsInitialization {
		p.initialized = true
		return nil
	}
	if !p.initialized {
		return errors.New("SABR media without init")
	}
	if chunk.StartMs == nil || chunk.DurationMs == nil {
		return errors.New("SABR media gap")
	}
	start, length := *chunk.StartMs, *chunk.DurationMs
	if start < 0 || length <= 0 || start > math.MaxInt64-length || start > p.durationMs+1000 {
		return errors.New("SABR media gap")
	}
	if p.firstMediaByteMs < 0 && len(chunk.Data) > 0 {
		p.firstMediaByteMs = elapsedMs
	}
	p.media += int64(len(chunk.Data))
	if start+length > p.durationMs {
		p.durationMs = start + length
	}
	return nil
}

type directResult struct {
	bytes       int64
	firstByteMs int64
	decodeMs    int64
}

func directDownload(
	ctx context.Context,
	hc *http.Client,
	stream *extraction.ExtractedStream,
	filePath string,
	maxBytes int64,
	duration int,
	format string,
	onDecodeTime func(int64),
	onProgress func(int64, int64),
) (directResult, error) {
	if !allowedMedia(stream.AudioURL) {
		return directResult{}, errors.New("Invalid media endpoint")
	}
	f, err := os.Create(filePath)
	if err != nil {
		return directResult{}, err
	}
	defer f.Close()
	chunk := max(int64(64*1024), min(int64(1_048_576), stream.RangeChunkSizeBytes))
	var received, decodeMs int64
	first := int64(-1)
	started := time.Now()
	for received < maxBytes {
		start := received
		end := min(received+chunk-1, maxBytes-1)
		if stream.ContentLengthBytes != nil {
			end = min(end, *stream.ContentLengthBytes-1)
		}
		if end < start {
			return directResult{}, errors.New("Media ended before required duration")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, stream.AudioURL, nil)
		if err != nil {
			return directResult{}, err
		}
		for k, v := range stream.Headers {
			if !strings.EqualFold(k, "Range") && !strings.EqualFold(k, "Accept-Encoding") {
				req.Header.Set(k, v)
			}
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := hc.Do(req)
		if err != nil {
			return directResult{}, err
		}
		if resp.StatusCode != http.StatusPartialContent {
			_ = resp.Body.Close()
			return directResult{}, errors.New("Media HTTP status")
		}
		crPat := regexp.MustCompile(fmt.Sprintf(`^bytes %d-%d/[0-9]+$`, start, end))
		if !crPat.MatchString(resp.Header.Get("Content-Range")) {
			_ = resp.Body.Close()
			return directResult{}, errors.New("Invalid content range")
		}
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/") {
			_ = resp.Body.Close()
			return directResult{}, errors.New("Non-media response")
		}
		buf := make([]byte, 32*1024)
		var forRange int64
		for received <= end {
			want := min(int64(len(buf)), end-received+1)
			n, rErr := resp.Body.Read(buf[:want])
			if n > 0 {
				if first < 0 {
					first = time.Since(started).Milliseconds()
				}
				if _, wErr := f.Write(buf[:n]); wErr != nil {
					_ = resp.Body.Close()
					return directResult{}, wErr
				}
				received += int64(n)
				forRange += int64(n)
				if onProgress != nil {
					onProgress(received, first)
				}
			}
			if rErr == io.EOF {
				break
			}
			if rErr != nil {
				_ = resp.Body.Close()
				return directResult{}, rErr
			}
		}
		_ = resp.Body.Close()
		if forRange != end-start+1 {
			return directResult{}, errors.New("Incomplete range")
		}
		if received >= 1_048_577 {
			dStart := time.Now()
			decoded, dErr := decodeFile(ctx, filePath, duration, 15, format)
			decodeMs += time.Since(dStart).Milliseconds()
			if onDecodeTime != nil {
				onDecodeTime(decodeMs)
			}
			if dErr != nil && dErr.Error() != "Decode failed" {
				return directResult{}, dErr
			}
			if dErr == nil && decoded >= float64(duration)-0.05 {
				break
			}
		}
		if stream.ContentLengthBytes != nil && received >= *stream.ContentLengthBytes {
			break
		}
	}
	if !(received > 1_048_576 || (received > 0 && stream.ContentLengthBytes != nil && received == *stream.ContentLengthBytes)) {
		return directResult{}, errors.New("Later range not verified")
	}
	return directResult{bytes: received, firstByteMs: first, decodeMs: decodeMs}, nil
}

func decodeFile(ctx context.Context, filePath string, seconds, deadlineSeconds int, format string) (float64, error) {
	if format != "matroska" && format != "mp4" {
		return 0, errors.New("Invalid format")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return 0, errors.New("ffmpeg_missing")
	}
	dir, err := os.MkdirTemp("", "harness-decoder-*")
	if err != nil {
		return 0, err
	}
	defer func() { _ = deleteCapture(dir) }()
	pcm := filepath.Join(dir, "pcm.raw")
	dCtx, cancel := context.WithTimeout(ctx, time.Duration(deadlineSeconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(dCtx, "ffmpeg",
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-f", format, "-i", filePath,
		"-t", fmt.Sprintf("%d", seconds),
		"-vn", "-ac", "1", "-ar", "8000", "-f", "s16le", "-y", pcm,
	)
	if err := cmd.Run(); err != nil {
		if dCtx.Err() == context.DeadlineExceeded {
			return 0, errors.New("Decoder deadline")
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errors.New("Decode failed")
	}
	fi, err := os.Stat(pcm)
	if err != nil {
		return 0, errors.New("Decode failed")
	}
	return float64(fi.Size()) / 16000.0, nil
}

func knownProfile(id string) string {
	for _, m := range extraction.AllManifests {
		for _, usedPo := range []bool{false, true} {
			if _, ok := extraction.ProfileIDs(m, usedPo)[id]; ok {
				return id
			}
		}
	}
	return ""
}

func knownCodec(c string) string {
	switch c {
	case "opus", "mp4a.40.2", "mp4a.40.5", "vorbis", "flac":
		return c
	default:
		return ""
	}
}

func probe(
	ctx context.Context,
	c Case,
	requested, phase string,
	iteration int,
	ext *extraction.InnerTubeExtractor,
	hc *http.Client,
	quality extraction.AudioQuality,
	seconds int,
	maxBytes int64,
	premium, authenticated bool,
	caps extraction.TokenProviderCapabilities,
	onProgress func(Attempt),
) (Attempt, error) {
	if _, isAuto := automaticSelections[requested]; !isAuto {
		if opt := extraction.FindBenchmarkOption(requested); opt != nil {
			if !authenticated && (c.Hint == "uploads" || opt.Manifest.Authentication == extraction.AuthRequired) {
				return Attempt{Alias: c.Alias, Requested: requested, Phase: phase, Iteration: iteration, Status: "unsupported", Reason: "login_required"}, nil
			}
			if opt.Manifest.PoTokens.Player.Requirement == extraction.PoTokenRequired {
				ok := false
				for _, p := range opt.Manifest.PoTokens.Player.Providers {
					if caps.HasProvider(p) {
						ok = true
						break
					}
				}
				if !ok {
					return Attempt{Alias: c.Alias, Requested: requested, Phase: phase, Iteration: iteration, Status: "unsupported", Reason: "token_provider_missing"}, nil
				}
			}
		}
	} else if !authenticated && c.Hint == "uploads" {
		return Attempt{Alias: c.Alias, Requested: requested, Phase: phase, Iteration: iteration, Status: "unsupported", Reason: "login_required"}, nil
	}

	started := time.Now()
	stream, err := ext.Extract(ctx, c.VideoID, makeHints(c, requested, premium), nil, quality, "")
	if err != nil {
		return Attempt{}, err
	}
	if stream == nil {
		return Attempt{Alias: c.Alias, Requested: requested, Phase: phase, Iteration: iteration, Status: "fail", Reason: "no_stream"}, nil
	}
	extractionMs := time.Since(started).Milliseconds()
	var chain []string
	if stream.StreamDiagnostics != nil {
		for _, a := range stream.StreamDiagnostics.Attempts {
			if len(chain) >= 100 {
				break
			}
			mid := extraction.ManifestIDFromProfileID(a.ProfileID)
			if mid == "" {
				mid = "unknown"
			}
			chain = append(chain, mid+":"+safeAttempt(a.Outcome))
		}
	}
	base := Attempt{
		Alias:        c.Alias,
		Requested:    requested,
		Phase:        phase,
		Iteration:    iteration,
		Status:       "fail",
		Actual:       extraction.ManifestIDFromProfileID(stream.ProfileID),
		Profile:      knownProfile(stream.ProfileID),
		Itag:         &stream.Itag,
		Bitrate:      stream.Bitrate,
		Codec:        knownCodec(stream.Codecs),
		ExtractionMs: &extractionMs,
		Attempts:     chain,
	}
	if onProgress != nil {
		onProgress(base)
	}
	if !matchesProfile(requested, stream) {
		base.Reason = "profile_mismatch"
		return base, nil
	}
	if stream.MimeType == "application/x-mpegURL" {
		budget := newMediaBudget(maxBytes)
		sess := newHlsSession(hc, stream, budget, false, quality)
		var decoded int64
		var startup *int64
		target, err := sess.initialTarget(ctx, int64(seconds)*1000, 0)
		if err == nil {
			_, _, err = sess.play(ctx, target, int64(seconds)*1000, false, func(_, bytes, _ int64) error {
				decoded = bytes
				if startup == nil {
					ms := time.Since(started).Milliseconds()
					startup = &ms
				}
				return nil
			})
		}
		mb := budget.Bytes()
		pcmSec := float64(decoded) / 16000.0
		base.Transport = "HLS"
		base.StartupMs = startup
		base.MediaBytes = &mb
		base.PCMSeconds = &pcmSec
		base.HLSRendition = sess.representation
		if err != nil {
			if ctx.Err() != nil {
				return base, ctx.Err()
			}
			base.Reason = safeError(err)
			return base, nil
		}
		base.Status = "pass"
		return base, nil
	}

	format := ""
	switch stream.MimeType {
	case "audio/webm":
		format = "matroska"
	case "audio/mp4", "video/mp4":
		format = "mp4"
	default:
		base.Status = "unsupported"
		base.Reason = "decoder_format"
		return base, nil
	}

	tmp, err := os.CreateTemp("", "harness-audio-*.bin")
	if err != nil {
		return base, err
	}
	filePath := tmp.Name()
	_ = tmp.Close()
	defer func() { _ = deleteCapture(filePath) }()

	transport := "DIRECT"
	if stream.SabrBootstrap != nil {
		transport = "SABR"
	} else if stream.RequireBoundedRange {
		transport = "BOUNDED"
	}
	dlStart := time.Now()
	firstByte := int64(-1)
	var bytes, incDecodeMs int64
	sabrProg := newSabrProgress()
	var sabrLog []string
	var dlErr error
	if stream.SabrBootstrap != nil {
		f, oErr := os.Create(filePath)
		if oErr != nil {
			return base, oErr
		}
		sStream := sabr.NewAudioStream(hc, *stream.SabrBootstrap, sabr.WithOnResponse(func(d sabr.ResponseDiagnostics) {
			if len(sabrLog) < 128 {
				sabrLog = append(sabrLog, fmt.Sprintf(
					"request=%d,http=%s,bytes=%d,media=%d,segments=%d,init=%t,failure=%s",
					d.RequestNumber, sabrHTTPStatus(d.HTTPStatus), d.ResponseBytes, d.SelectedMediaBytes,
					d.SelectedSegmentCount, d.InitializationReceived, safeSabrFailure(d.FailureCategory),
				))
			}
		}))
		for chunk, cErr := range sStream.Chunks(ctx) {
			if cErr != nil {
				dlErr = cErr
				break
			}
			if rErr := sabrProg.record(chunk, time.Since(started).Milliseconds(), maxBytes); rErr != nil {
				dlErr = rErr
				break
			}
			firstByte = sabrProg.firstMediaByteMs
			if _, wErr := f.Write(chunk.Data); wErr != nil {
				dlErr = wErr
				break
			}
			if sabrProg.durationMs >= int64(seconds)*1000 {
				break
			}
		}
		_ = f.Close()
		if dlErr == nil && (sabrProg.durationMs < int64(seconds)*1000 || sabrProg.firstMediaByteMs < 0) {
			dlErr = errors.New("Insufficient SABR media")
		}
		bytes = sabrProg.media
		firstByte = sabrProg.firstMediaByteMs
	} else {
		res, rErr := directDownload(ctx, hc, stream, filePath, maxBytes, seconds, format,
			func(ms int64) { incDecodeMs = ms },
			func(cnt, fb int64) { bytes = cnt; firstByte = extractionMs + fb })
		dlErr = rErr
		bytes = res.bytes
		incDecodeMs = res.decodeMs
		if res.firstByteMs < 0 {
			firstByte = -1
		} else {
			firstByte = extractionMs + res.firstByteMs
		}
	}
	dlMs := time.Since(dlStart).Milliseconds() - incDecodeMs
	base.Transport = transport
	base.DownloadMs = &dlMs
	base.Sabr = sabrLog
	if firstByte >= 0 {
		fb := firstByte
		base.FirstMediaByteMs = &fb
		base.StartupMs = &fb
	}
	if dlErr != nil {
		if ctx.Err() != nil {
			return base, ctx.Err()
		}
		base.MediaBytes = &bytes
		base.Reason = safeError(dlErr)
		if base.Reason == "ffmpeg_missing" {
			base.Status = "unsupported"
		}
		return base, nil
	}
	dStart := time.Now()
	pcmSec, dErr := decodeFile(ctx, filePath, seconds, 20, format)
	totalDec := incDecodeMs + time.Since(dStart).Milliseconds()
	base.DecodeMs = &totalDec
	base.MediaBytes = &bytes
	if dErr != nil {
		if ctx.Err() != nil {
			return base, ctx.Err()
		}
		base.Reason = safeError(dErr)
		if base.Reason == "ffmpeg_missing" {
			base.Status = "unsupported"
		}
		return base, nil
	}
	if pcmSec < float64(seconds)-0.05 {
		base.Reason = "short_decoded_audio"
		return base, nil
	}
	base.Status = "pass"
	base.PCMSeconds = &pcmSec
	return base, nil
}
