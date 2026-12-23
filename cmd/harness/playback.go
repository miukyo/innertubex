package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miukyo/innertubex/extraction"
	"github.com/miukyo/innertubex/sabr"
)

type Stage struct {
	Name       string `json:"name"`
	TargetMs   int64  `json:"targetMs"`
	ObservedMs *int64 `json:"observedMs,omitempty"`
	AdvancedMs int64  `json:"advancedMs"`
	PCMBytes   int64  `json:"pcmBytes"`
	MediaBytes int64  `json:"mediaBytes"`
	SettleMs   *int64 `json:"settleMs,omitempty"`
	ElapsedMs  int64  `json:"elapsedMs"`
	Status     string `json:"status"`
	Reason     string `json:"reason,omitempty"`
}

type playbackPlan struct {
	initialMs int64
	backMs    int64
	afterMs   int64
	forwardMs int64
}

func defaultPlaybackPlan() playbackPlan {
	return playbackPlan{initialMs: 70_000, backMs: 20_000, afterMs: 10_000, forwardMs: 30_000}
}

func forwardSeekMs(plan playbackPlan, durationSeconds *int64) (int64, error) {
	backwardEnd := plan.initialMs - plan.backMs + plan.afterMs
	requested := backwardEnd + plan.forwardMs
	if durationSeconds != nil && *durationSeconds >= 1 && *durationSeconds <= 86_400 {
		latest := *durationSeconds*1_000 - plan.afterMs - 1_000
		if latest < requested {
			requested = latest
		}
	}
	if requested <= backwardEnd {
		return 0, errors.New("Seek outside media")
	}
	return requested, nil
}

type MediaBudget struct {
	mu    sync.Mutex
	max   int64
	bytes int64
}

func newMediaBudget(maxBytes int64) *MediaBudget { return &MediaBudget{max: maxBytes} }

func (b *MediaBudget) Bytes() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bytes
}

func (b *MediaBudget) Add(count int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if count < 0 || count > b.max-b.bytes {
		return errors.New("Media byte limit")
	}
	b.bytes += count
	return nil
}

func sabrPrerollMs(target int64, firstMedia sabr.Chunk) (int64, error) {
	if firstMedia.StartMs == nil || firstMedia.DurationMs == nil || firstMedia.IsInitialization {
		return 0, errors.New("SABR seek position")
	}
	start, length := *firstMedia.StartMs, *firstMedia.DurationMs
	if start < 0 || start > target || length <= 0 || target-start >= length {
		return 0, errors.New("SABR seek position")
	}
	return target - start, nil
}

func pcmDeadlineNanos(prev, now, byteCount int64, underrun bool) int64 {
	base := prev
	if underrun && now > base {
		base = now
	}
	return base + byteCount*1_000_000/16
}

var ptsTimeRe = regexp.MustCompile(`pts_time:([-+0-9.eE]+)`)

type decoderProc struct {
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stdout     io.ReadCloser
	stderr     io.ReadCloser
	pipeSeekMs *int64
	firstPtsMs atomic.Int64
	hasPts     atomic.Bool
	readerDone chan struct{}
}

func startDecoder(input string, seekMs int64, extra []string) (*decoderProc, error) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return nil, errors.New("ffmpeg_missing")
	}
	isPipe := strings.HasPrefix(input, "pipe:")
	whitelist := "pipe,http,tcp"
	if isPipe {
		whitelist = "pipe"
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "info", "-protocol_whitelist", whitelist}
	if !isPipe {
		args = append(args, "-copyts", "-ss", fmt.Sprintf("%.3f", float64(seekMs)/1000.0))
	}
	args = append(args, extra...)
	for _, e := range extra {
		if e == "mp4" {
			args = append(args, "-enable_drefs", "0")
			break
		}
	}
	args = append(args, "-i", input)
	af := "ashowinfo"
	if isPipe {
		af = fmt.Sprintf("atrim=start=%.3f,ashowinfo", float64(seekMs)/1000.0)
	}
	args = append(args, "-af", af, "-vn", "-ac", "1", "-ar", "8000", "-f", "s16le", "pipe:1")

	cmd := exec.Command("ffmpeg", args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, errors.New("ffmpeg_missing")
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.New("ffmpeg_missing")
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, errors.New("ffmpeg_missing")
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.New("ffmpeg_missing")
	}
	d := &decoderProc{
		cmd:        cmd,
		stdin:      stdin,
		stdout:     stdout,
		stderr:     stderr,
		readerDone: make(chan struct{}),
	}
	if isPipe {
		v := seekMs
		d.pipeSeekMs = &v
	}
	go func() {
		defer close(d.readerDone)
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 4096), 4096)
		for sc.Scan() {
			if d.hasPts.Load() {
				continue
			}
			line := sc.Text()
			if strings.Contains(line, "Parsed_ashowinfo") {
				if m := ptsTimeRe.FindStringSubmatch(line); len(m) == 2 {
					if v, err := strconv.ParseFloat(m[1], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= -60 && v <= 86_400 {
						d.firstPtsMs.Store(int64(v * 1000))
						d.hasPts.Store(true)
					}
				}
			}
		}
	}()
	return d, nil
}

func stopDecoder(d *decoderProc) {
	if d == nil {
		return
	}
	_ = d.stdin.Close()
	_ = d.stdout.Close()
	if d.cmd.Process != nil {
		_ = d.cmd.Process.Kill()
	}
	_ = d.cmd.Wait()
	select {
	case <-d.readerDone:
	case <-time.After(2 * time.Second):
	}
}

func consumePcm(
	ctx context.Context,
	d *decoderProc,
	targetMs, durationMs, shortToleranceMs int64,
	checkSource func() error,
	onSample func(pos, bytes, first int64) error,
) (int64, int64, error) {
	started := time.Now()
	wanted := durationMs * 16
	var bytes int64
	first := int64(-1)
	paceAt := time.Now().UnixNano()
	underrun := true
	firstPos := targetMs

	type pcmChunk struct {
		data []byte
		err  error
	}
	chunks := make(chan pcmChunk, 8)
	doneCh := make(chan struct{})
	defer close(doneCh)
	go func() {
		defer close(chunks)
		tmp := make([]byte, 1600)
		for {
			n, err := d.stdout.Read(tmp)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, tmp[:n])
				select {
				case chunks <- pcmChunk{data: cp}:
				case <-doneCh:
					return
				}
			}
			if err != nil {
				select {
				case chunks <- pcmChunk{err: err}:
				case <-doneCh:
				}
				return
			}
		}
	}()

	stallTimer := time.NewTimer(15 * time.Second)
	defer stallTimer.Stop()
	resetStall := func() {
		if !stallTimer.Stop() {
			select {
			case <-stallTimer.C:
			default:
			}
		}
		stallTimer.Reset(15 * time.Second)
	}

	var pending []byte
	for bytes < wanted {
		if ctx.Err() != nil {
			return 0, 0, ctx.Err()
		}
		if checkSource != nil {
			if err := checkSource(); err != nil {
				return 0, 0, err
			}
		}
		var chunk []byte
		if len(pending) > 0 {
			take := min(int64(len(pending)), wanted-bytes)
			chunk = pending[:take]
			pending = pending[take:]
		} else {
			select {
			case <-ctx.Done():
				return 0, 0, ctx.Err()
			case <-stallTimer.C:
				return 0, 0, errors.New("Decoder stalled")
			case c, ok := <-chunks:
				if !ok {
					goto done
				}
				if len(c.data) > 0 {
					resetStall()
					take := min(int64(len(c.data)), wanted-bytes)
					chunk = c.data[:take]
					if take < int64(len(c.data)) {
						pending = c.data[take:]
					}
				} else if c.err == io.EOF {
					goto done
				} else if c.err != nil {
					return 0, 0, c.err
				} else {
					continue
				}
			}
		}
		if len(chunk) > 0 {
			if first < 0 {
				deadline := time.Now().Add(time.Second)
				for !d.hasPts.Load() && time.Now().Before(deadline) {
					time.Sleep(5 * time.Millisecond)
				}
				if !d.hasPts.Load() {
					return 0, 0, errors.New("Decoder timestamp missing")
				}
				pts := d.firstPtsMs.Load()
				if d.pipeSeekMs != nil {
					firstPos = targetMs + pts - *d.pipeSeekMs
				} else {
					firstPos = pts
				}
				diff := firstPos - targetMs
				if diff < 0 {
					diff = -diff
				}
				if diff > 1000 {
					return 0, 0, errors.New("Decoder seek mismatch")
				}
				first = time.Since(started).Milliseconds()
			}
			bytes += int64(len(chunk))
			nowNs := time.Now().UnixNano()
			paceAt = pcmDeadlineNanos(paceAt, nowNs, int64(len(chunk)), underrun)
			underrun = false
			if onSample != nil {
				if sErr := onSample(firstPos+bytes/16, bytes, first); sErr != nil {
					return 0, 0, sErr
				}
			}
			if waitNs := paceAt - time.Now().UnixNano(); waitNs > 0 {
				t := time.NewTimer(time.Duration(waitNs))
				select {
				case <-t.C:
				case <-ctx.Done():
					t.Stop()
					return 0, 0, ctx.Err()
				}
			}
		}
	}
done:
	if bytes < wanted-shortToleranceMs*16 {
		return 0, 0, errors.New("Insufficient decoded audio")
	}
	return bytes, first, nil
}

var bridgeRangeRe = regexp.MustCompile(`^bytes=(\d{1,12})-$`)

type rangeBridge struct {
	server *http.Server
	url    string
	ranged atomic.Bool
}

func startRangeBridge(ctx context.Context, hc *http.Client, stream *extraction.ExtractedStream, budget *MediaBudget, onErr func(error)) (*rangeBridge, error) {
	if !allowedMedia(stream.AudioURL) {
		return nil, errors.New("Invalid media endpoint")
	}
	var length int64
	if stream.ContentLengthBytes != nil {
		length = *stream.ContentLengthBytes
	} else {
		_, total, err := fetchRange(ctx, hc, stream, 0, 0, budget, nil)
		if err != nil {
			return nil, err
		}
		length = total
	}
	if length < 1 || length > 8*1024*1024*1024 {
		return nil, errors.New("Unknown media length")
	}
	var tok [16]byte
	_, _ = rand.Read(tok[:])
	route := "/" + hex.EncodeToString(tok[:])
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	rb := &rangeBridge{url: "http://" + ln.Addr().String() + route}
	mux := http.NewServeMux()
	mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RawQuery != "" {
			onErr(errors.New("Invalid bridge request"))
			http.Error(w, "bad request", http.StatusBadGateway)
			return
		}
		start := int64(0)
		if rh := r.Header.Get("Range"); rh != "" {
			m := bridgeRangeRe.FindStringSubmatch(rh)
			if len(m) != 2 {
				onErr(errors.New("Invalid bridge range"))
				http.Error(w, "bad range", http.StatusBadGateway)
				return
			}
			v, _ := strconv.ParseInt(m[1], 10, 64)
			start = v
		}
		if start < 0 || start >= length {
			onErr(errors.New("Invalid bridge range"))
			http.Error(w, "bad range", http.StatusBadGateway)
			return
		}
		if start > 0 {
			rb.ranged.Store(true)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, length-1, length))
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(length-start, 10))
		w.WriteHeader(http.StatusPartialContent)
		pos := start
		for pos < length {
			end := min(length-1, pos+262143)
			data, _, fErr := fetchRange(r.Context(), hc, stream, pos, end, budget, &length)
			if fErr != nil {
				onErr(fErr)
				return
			}
			if _, wErr := w.Write(data); wErr != nil {
				return
			}
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			pos = end + 1
		}
	})
	rb.server = &http.Server{Handler: mux}
	go func() { _ = rb.server.Serve(ln) }()
	return rb, nil
}

func (rb *rangeBridge) Close() {
	if rb.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = rb.server.Shutdown(ctx)
		cancel()
	}
}

func fetchRange(ctx context.Context, hc *http.Client, stream *extraction.ExtractedStream, start, end int64, budget *MediaBudget, expectedTotal *int64) ([]byte, int64, error) {
	if !allowedMedia(stream.AudioURL) {
		return nil, 0, errors.New("Invalid media endpoint")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, stream.AudioURL, nil)
	if err != nil {
		return nil, 0, err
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
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return nil, 0, errors.New("Media HTTP status")
	}
	crPat := regexp.MustCompile(fmt.Sprintf(`^bytes %d-%d/([0-9]{1,12})$`, start, end))
	m := crPat.FindStringSubmatch(resp.Header.Get("Content-Range"))
	if len(m) != 2 {
		return nil, 0, errors.New("Invalid content range")
	}
	total, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || total < 1 || total > 8*1024*1024*1024 || end >= total || (expectedTotal != nil && *expectedTotal != total) {
		return nil, 0, errors.New("Invalid content range")
	}
	expected := int(end - start + 1)
	buf := make([]byte, expected)
	n, rErr := io.ReadFull(resp.Body, buf)
	if n > 0 {
		if bErr := budget.Add(int64(n)); bErr != nil {
			return nil, 0, bErr
		}
	}
	if rErr != nil || n != expected {
		return nil, 0, errors.New("Incomplete range")
	}
	return buf, total, nil
}

func playbackProbe(
	ctx context.Context,
	c Case,
	requested, phase string,
	iteration int,
	ext *extraction.InnerTubeExtractor,
	hc *http.Client,
	quality extraction.AudioQuality,
	maxBytes int64,
	premium, authenticated bool,
	caps extraction.TokenProviderCapabilities,
	budget *MediaBudget,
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
	var filtered []extraction.StreamAttemptDiagnostic
	if stream.StreamDiagnostics != nil {
		for _, a := range stream.StreamDiagnostics.Attempts {
			if !strings.HasPrefix(a.Outcome, "selection:") {
				filtered = append(filtered, a)
			}
		}
	}
	transport := "DIRECT"
	if stream.SabrBootstrap != nil {
		transport = "SABR"
	} else if stream.MimeType == "application/x-mpegURL" {
		transport = "HLS"
	}
	var chain []string
	for i := 0; i < len(filtered) && i < 100; i++ {
		mid := extraction.ManifestIDFromProfileID(filtered[i].ProfileID)
		if mid == "" {
			mid = "unknown"
		}
		chain = append(chain, mid+":"+safeAttempt(filtered[i].Outcome))
	}
	var sabrLM *int64
	if stream.SabrBootstrap != nil {
		v := stream.SabrBootstrap.AudioFormat.LastModified
		sabrLM = &v
	}
	base := Attempt{
		Alias:            c.Alias,
		Requested:        requested,
		Phase:            phase,
		Iteration:        iteration,
		Status:           "fail",
		Actual:           extraction.ManifestIDFromProfileID(stream.ProfileID),
		Profile:          knownProfile(stream.ProfileID),
		Transport:        transport,
		Itag:             &stream.Itag,
		SabrLastModified: sabrLM,
		Bitrate:          stream.Bitrate,
		Codec:            knownCodec(stream.Codecs),
		ExtractionMs:     &extractionMs,
		Attempts:         chain,
	}
	if onProgress != nil {
		onProgress(base)
	}
	if !matchesProfile(requested, stream) {
		base.Reason = "profile_mismatch"
		return base, nil
	}
	if transport != "HLS" && stream.MimeType != "audio/webm" && stream.MimeType != "audio/mp4" && stream.MimeType != "video/mp4" {
		base.Reason = "decoder_format"
		return base, nil
	}
	if _, isAuto := automaticSelections[requested]; !isAuto {
		if len(filtered) != 1 || extraction.ManifestIDFromProfileID(filtered[0].ProfileID) != requested {
			base.Reason = "profile_attempts"
			return base, nil
		}
	}

	plan := defaultPlaybackPlan()
	var durSec *int64
	if stream.MediaMetadata != nil {
		durSec = stream.MediaMetadata.DurationSeconds
	}
	fwd, fwdErr := forwardSeekMs(plan, durSec)
	if fwdErr != nil {
		base.Reason = safeError(fwdErr)
		return base, nil
	}
	var hls *hlsSession
	var hlsAnchor int64
	var stages []Stage
	var sabrLog []string
	var sabrLogMu sync.Mutex
	var firstPcm *int64
	var currentPos atomic.Int64
	var stageFail error

	stageSpecs := []struct {
		name   string
		offset int64
		dur    int64
	}{
		{"initial", 0, plan.initialMs},
		{"backward", plan.initialMs - plan.backMs, plan.afterMs},
		{"forward", fwd, plan.afterMs},
	}

	for _, sp := range stageSpecs {
		stStart := time.Now()
		target := hlsAnchor + sp.offset
		before := budget.Bytes()
		var pcm int64
		var observed *int64
		var settle *int64
		snap := func(status, reason string) Stage {
			return Stage{
				Name: sp.name, TargetMs: target, ObservedMs: observed,
				AdvancedMs: pcm / 16, PCMBytes: pcm, MediaBytes: budget.Bytes() - before,
				SettleMs: settle, ElapsedMs: time.Since(stStart).Milliseconds(),
				Status: status, Reason: reason,
			}
		}
		stages = append(stages, snap("pending", ""))
		if sp.name == "initial" && transport == "HLS" {
			hls = newHlsSession(hc, stream, budget, false, quality)
			anchor, aErr := hls.initialTarget(ctx, plan.initialMs, plan.backMs)
			if aErr != nil {
				stageFail = aErr
				stages[len(stages)-1] = snap("fail", safeError(aErr))
				break
			}
			hlsAnchor = anchor
			target = hlsAnchor
		}
		currentPos.Store(target)
		sample := func(pos, bytes, _ int64) error {
			if settle == nil {
				el := time.Since(stStart).Milliseconds()
				if el > 10_000 {
					return errors.New("Seek settle deadline")
				}
				settle = &el
			}
			pcm = bytes
			p := pos
			observed = &p
			currentPos.Store(pos)
			if firstPcm == nil {
				fp := extractionMs + time.Since(stStart).Milliseconds()
				firstPcm = &fp
			}
			return nil
		}

		var decoded int64
		var runErr error
		switch transport {
		case "SABR":
			boot := *stream.SabrBootstrap
			if target >= boot.DurationMs {
				runErr = errors.New("Seek outside media")
			} else {
				sStream := sabr.NewAudioStream(hc, boot, sabr.WithInitialPlayerTimeMs(target), sabr.WithPlaybackPosition(currentPos.Load), sabr.WithOnResponse(func(d sabr.ResponseDiagnostics) {
					sabrLogMu.Lock()
					if len(sabrLog) < 128 {
						sabrLog = append(sabrLog, fmt.Sprintf("request=%d,http=%s,bytes=%d,media=%d,segments=%d,failure=%s",
							d.RequestNumber, sabrHTTPStatus(d.HTTPStatus), d.ResponseBytes, d.SelectedMediaBytes, d.SelectedSegmentCount, safeSabrFailure(d.FailureCategory)))
					}
					sabrLogMu.Unlock()
				}))
				sCtx, sCancel := context.WithCancel(ctx)
				var dec *decoderProc
				var initBytes []byte
				firstMedia := make(chan sabr.Chunk, 1)
				decReady := make(chan *decoderProc, 1)
				wErr := make(chan error, 1)
				go func() {
					defer close(wErr)
					for ch, cErr := range sStream.Chunks(sCtx) {
						if cErr != nil {
							wErr <- cErr
							return
						}
						if ch.IsInitialization {
							initBytes = ch.Data
							continue
						}
						if initBytes == nil {
							wErr <- errors.New("SABR media without init")
							return
						}
						if dec == nil {
							firstMedia <- ch
							var ok bool
							dec, ok = <-decReady
							if !ok || dec == nil {
								return
							}
							if _, err := dec.stdin.Write(initBytes); err != nil {
								wErr <- err
								return
							}
						}
						if _, err := dec.stdin.Write(ch.Data); err != nil {
							wErr <- err
							return
						}
					}
					if dec != nil {
						_ = dec.stdin.Close()
					} else {
						wErr <- errors.New("Insufficient SABR media")
					}
				}()
				select {
				case fm := <-firstMedia:
					preroll, pErr := sabrPrerollMs(target, fm)
					if pErr != nil {
						runErr = pErr
						close(decReady)
					} else {
						fmtName := "mp4"
						if stream.MimeType == "audio/webm" {
							fmtName = "matroska"
						}
						d, dErr := startDecoder("pipe:0", preroll, []string{"-f", fmtName})
						if dErr != nil {
							runErr = dErr
							close(decReady)
						} else {
							decReady <- d
							decoded, _, runErr = consumePcm(sCtx, d, target, sp.dur, 0, nil, sample)
							stopDecoder(d)
						}
					}
				case e := <-wErr:
					runErr = e
					close(decReady)
				case <-sCtx.Done():
					runErr = sCtx.Err()
					close(decReady)
				}
				sCancel()
			}
		case "HLS":
			if hls == nil {
				hls = newHlsSession(hc, stream, budget, false, quality)
			}
			decoded, _, runErr = hls.play(ctx, target, sp.dur, false, sample)
		default:
			var bErr error
			var bMu sync.Mutex
			setErr := func(e error) {
				bMu.Lock()
				if bErr == nil {
					bErr = e
				}
				bMu.Unlock()
			}
			rb, rbErr := startRangeBridge(ctx, hc, stream, budget, setErr)
			if rbErr != nil {
				runErr = rbErr
			} else {
				fmtName := "mp4"
				if stream.MimeType == "audio/webm" {
					fmtName = "matroska"
				}
				dec, dErr := startDecoder(rb.url, target, []string{"-f", fmtName, "-rw_timeout", "15000000"})
				if dErr != nil {
					runErr = dErr
				} else {
					decoded, _, runErr = consumePcm(ctx, dec, target, sp.dur, 0, func() error {
						bMu.Lock()
						defer bMu.Unlock()
						return bErr
					}, sample)
					stopDecoder(dec)
					if runErr == nil && target > 0 && !rb.ranged.Load() {
						runErr = errors.New("Seek did not use network range")
					}
				}
				rb.Close()
			}
		}
		if runErr == nil && (settle == nil || *settle > 10_000) {
			runErr = errors.New("Seek settle deadline")
		}
		if runErr == nil && decoded < sp.dur*16 {
			runErr = errors.New("Insufficient decoded audio")
		}
		if runErr != nil {
			stageFail = runErr
			stages[len(stages)-1] = snap("fail", safeError(runErr))
			if ctx.Err() != nil {
				return base, ctx.Err()
			}
			break
		}
		stages[len(stages)-1] = snap("pass", "")
	}

	var totalAdv int64
	allPass := len(stages) == 3
	for _, s := range stages {
		totalAdv += s.AdvancedMs
		if s.Status != "pass" {
			allPass = false
		}
	}
	mb := budget.Bytes()
	pcmSec := float64(totalAdv) / 1000.0
	base.Stages = stages
	base.MediaBytes = &mb
	base.PCMSeconds = &pcmSec
	base.StartupMs = firstPcm
	base.Sabr = sabrLog
	if hls != nil {
		base.HLSRendition = hls.representation
	}
	if stageFail == nil && allPass {
		base.Status = "pass"
	} else {
		base.Status = "fail"
		if stageFail != nil {
			base.Reason = safeError(stageFail)
		}
	}
	return base, nil
}
