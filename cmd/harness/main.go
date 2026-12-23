package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/cipher"
	"github.com/miukyo/innertubex/extraction"
)

const helpText = `InnerTubeX playback harness (no network for help/list-clients)
go run ./cmd/harness --cases /path/to/cases.json --client AUTO,WEB_REMIX_SABR
Default: paced decoded PCM initial 0..70s, seek back 20s to 50..60s,
seek forward up to 30s for final 10s (short clips stop before EOF); 90s total audio, 3 real transport stages.
--seconds N instead runs legacy offline decode/download smoke (no seeks, not benchmark).
Options: --id VIDEO_ID (repeatable), --cases FILE, --client AUTO|SABR_FIRST|ALL|comma-separated IDs,
--quality AUTO|LOW|HIGH|MP4, --repetitions 1..10, --seconds 1..120 (smoke only),
--max-bytes 2..64 (MiB), --deadline 5..300 (default 240s per attempt), --pace-ms 0..10000,
--auth anonymous|cookie, --cookie-file FILE (only with cookie mode), --premium-confirmed (cookie mode only),
--tokens browser|off (default browser, lazy Linux Chromium minting), --chromium /absolute/executable,
--proxy http://host:port (or HTTPS_PROXY environment), --list-clients, --help.
Artifacts: build/harness/<unique timestamp>/; only sanitized data, no media retained.
`

var (
	videoIDRe           = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	aliasRe             = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
	automaticSelections = map[string]struct{}{"AUTO": {}, "SABR_FIRST": {}}
)

type Case struct {
	Alias           string `json:"alias"`
	VideoID         string `json:"videoId"`
	Hint            string `json:"hint,omitempty"`
	ExpectedOutcome string `json:"expectedOutcome,omitempty"`
	ExpectedItag    *int   `json:"expectedItag,omitempty"`
	MinBitrate      *int   `json:"minBitrate,omitempty"`
}

type Manifest struct {
	Cases []Case `json:"cases"`
}

type Attempt struct {
	Alias            string           `json:"alias"`
	Requested        string           `json:"requested"`
	Phase            string           `json:"phase"`
	Iteration        int              `json:"iteration"`
	Status           string           `json:"status"`
	Reason           string           `json:"reason,omitempty"`
	Actual           string           `json:"actual,omitempty"`
	Profile          string           `json:"profile,omitempty"`
	Transport        string           `json:"transport,omitempty"`
	Itag             *int             `json:"itag,omitempty"`
	Bitrate          *int             `json:"bitrate,omitempty"`
	Codec            string           `json:"codec,omitempty"`
	ExtractionMs     *int64           `json:"extractionMs,omitempty"`
	StartupMs        *int64           `json:"startupMs,omitempty"`
	DownloadMs       *int64           `json:"downloadMs,omitempty"`
	DecodeMs         *int64           `json:"decodeMs,omitempty"`
	FirstMediaByteMs *int64           `json:"firstMediaByteMs,omitempty"`
	MediaBytes       *int64           `json:"mediaBytes,omitempty"`
	PCMSeconds       *float64         `json:"pcmSeconds,omitempty"`
	Attempts         []string         `json:"attempts"`
	HTTP             []map[string]any `json:"http"`
	HTTPDropped      int              `json:"httpDropped"`
	Events           []string         `json:"events"`
	Sabr             []string         `json:"sabr"`
	Stages           []Stage          `json:"stages"`
	HLSRendition     string           `json:"hlsRendition,omitempty"`
	SabrLastModified *int64           `json:"sabrLastModified,omitempty"`
}

func shouldFail(results []Attempt) bool {
	anyPass := false
	for _, r := range results {
		if r.Status == "pass" {
			anyPass = true
		}
		if r.Status == "fail" {
			return true
		}
	}
	return !anyPass
}

func terminalMedia4xx(entries []map[string]any, transport, status string) bool {
	if status != "pass" {
		return false
	}
	matchEndpoint := func(ep string) bool {
		switch transport {
		case "HLS":
			return ep == "media" || ep == "hls_playlist"
		case "SABR":
			return ep == "sabr"
		default:
			return ep == "media"
		}
	}
	for _, e := range entries {
		ep, _ := e["endpoint"].(string)
		code, ok := e["status"].(int)
		if !ok {
			if f, ok2 := e["status"].(float64); ok2 {
				code = int(f)
				ok = true
			}
		}
		if ok && matchEndpoint(ep) && code >= 400 && code <= 499 {
			if transport == "SABR" && (code == 408 || code == 425 || code == 429) {
				continue
			}
			return true
		}
	}
	return false
}

func archiveEvent(mu *sync.Mutex, events *[]string, ev string) {
	mu.Lock()
	if len(*events) == 128 {
		*events = (*events)[1:]
	}
	*events = append(*events, ev)
	mu.Unlock()
}

func safeAttempt(outcome string) string {
	switch {
	case outcome == "playable_response" || outcome == "no_playable_response" || outcome == "po_token_unavailable":
		return outcome
	case strings.HasPrefix(outcome, "selection:"):
		return "selection"
	case strings.HasPrefix(outcome, "playability:"):
		return "playability"
	case strings.HasPrefix(outcome, "request:"):
		return "request_failure"
	case strings.HasPrefix(outcome, "transport:"):
		return "transport"
	default:
		return "other"
	}
}

func validateCases(cases []Case) error {
	if len(cases) == 0 || len(cases) > 100 {
		return errors.New("Expected 1..100 unique cases")
	}
	seen := make(map[string]struct{}, len(cases))
	for i := range cases {
		c := &cases[i]
		if c.Hint == "" {
			c.Hint = "normal"
		}
		if _, dup := seen[c.Alias]; dup || !aliasRe.MatchString(c.Alias) || !videoIDRe.MatchString(c.VideoID) {
			return errors.New("Invalid alias or video ID")
		}
		seen[c.Alias] = struct{}{}
		switch c.Hint {
		case "normal", "kids", "explicit", "age", "live", "uploads":
		default:
			return errors.New("Invalid hint")
		}
		switch c.ExpectedOutcome {
		case "", "pass", "unsupported", "fail":
		default:
			return errors.New("Invalid expectedOutcome")
		}
		if c.ExpectedItag != nil && (*c.ExpectedItag < 1 || *c.ExpectedItag > 9999) {
			return errors.New("Invalid itag")
		}
		if c.MinBitrate != nil && (*c.MinBitrate < 1 || *c.MinBitrate > 10_000_000) {
			return errors.New("Invalid bitrate")
		}
	}
	return nil
}

func parseOptions(args []string) (map[string][]string, error) {
	allowed := map[string]bool{
		"id": true, "cases": true, "client": true, "quality": true, "repetitions": true,
		"seconds": true, "max-bytes": true, "deadline": true, "pace-ms": true,
		"auth": true, "cookie-file": true, "premium-confirmed": true, "proxy": true,
		"tokens": true, "chromium": true, "help": true, "list-clients": true,
	}
	flags := map[string]bool{"premium-confirmed": true, "help": true, "list-clients": true}
	res := make(map[string][]string)
	for i := 0; i < len(args); {
		raw := args[i]
		i++
		if !strings.HasPrefix(raw, "--") {
			return nil, errors.New("Unknown option")
		}
		name := strings.TrimPrefix(raw, "--")
		if !allowed[name] {
			return nil, errors.New("Unknown option")
		}
		val := "true"
		if !flags[name] {
			if i >= len(args) || strings.HasPrefix(args[i], "--") {
				return nil, errors.New("Missing option value")
			}
			val = args[i]
			i++
		}
		if name != "id" && len(res[name]) > 0 {
			return nil, errors.New("Duplicate option")
		}
		res[name] = append(res[name], val)
	}
	return res, nil
}

func optNumber(opts map[string][]string, name string, def, lo, hi int) (int, error) {
	vals, ok := opts[name]
	if !ok {
		return def, nil
	}
	if len(vals) != 1 {
		return 0, fmt.Errorf("Invalid %s", name)
	}
	n, err := strconv.Atoi(vals[0])
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("Invalid %s", name)
	}
	return n, nil
}

func makeHints(c Case, client string, premium bool) extraction.ContentHints {
	h := extraction.DefaultContentHints().WithPremium(premium).WithStreamCapabilities(true, true, true, true, true)
	bt := true
	switch c.Hint {
	case "kids":
		h.IsKidsContent = &bt
	case "explicit":
		h.IsExplicit = &bt
	case "age":
		h.IsAgeRestricted = &bt
	case "live":
		h.IsLive = &bt
	case "uploads":
		h.IsUploaded = &bt
	}
	if _, isAuto := automaticSelections[client]; !isAuto {
		h.PlaybackClientOverrideID = client
	}
	h.SabrFirst = client == "SABR_FIRST"
	return h
}

func readCookieFile(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil || fi.Size() < 1 || fi.Size() > 16_384 {
		return "", errors.New("Invalid cookie file size")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("Invalid cookie file")
	}
	var lines []string
	for _, l := range strings.Split(string(raw), "\n") {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if !strings.Contains(t, "=") || strings.ContainsAny(t, "\r\t\x00") {
			return "", errors.New("Invalid cookie file")
		}
		lines = append(lines, t)
	}
	if len(lines) == 0 {
		return "", errors.New("Invalid cookie file")
	}
	joined := strings.Join(lines, "; ")
	if len(joined) < 1 || len(joined) > 16_384 {
		return "", errors.New("Invalid cookie file")
	}
	return joined, nil
}

func parseProxy(raw string) (*url.URL, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("Proxy must be http://host:port without credentials")
	}
	port, pErr := strconv.Atoi(u.Port())
	if u.Scheme != "http" || u.User != nil || u.Hostname() == "" || pErr != nil || port < 1 || port > 65535 ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("Proxy must be http://host:port without credentials")
	}
	return u, nil
}

func newHTTPClient(proxyURL *url.URL) (*http.Client, *Capture) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxyURL != nil {
		tr.Proxy = http.ProxyURL(proxyURL)
	}
	tr.ResponseHeaderTimeout = 15 * time.Second
	cap := NewCapture(tr)
	return &http.Client{
		Timeout:   60 * time.Second,
		Transport: &mediaRedirectTransport{base: cap},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, cap
}

func writeReport(dir string, results []Attempt) error {
	raw, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), raw, 0o644); err != nil {
		return err
	}
	pct := func(vals []int64, p float64) string {
		if len(vals) == 0 {
			return "n/a"
		}
		cp := make([]int64, len(vals))
		copy(cp, vals)
		sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
		idx := int(math.Ceil(float64(len(cp))*p)) - 1
		idx = max(0, min(len(cp)-1, idx))
		return strconv.FormatInt(cp[idx], 10)
	}
	var sb strings.Builder
	var passed, failed, unsup int
	for _, r := range results {
		switch r.Status {
		case "pass":
			passed++
		case "fail":
			failed++
		case "unsupported":
			unsup++
		}
	}
	sb.WriteString("# Playback results\n")
	fmt.Fprintf(&sb, "Passed %d, failed %d, unsupported %d\n", passed, failed, unsup)
	sb.WriteString("Timing percentiles use passed attempts only; cold and warm samples remain separate. No playback stats or watch history are sent.\n")
	sb.WriteString("| Requested | Phase | Pass/total | Extraction p50 ms | Startup p50 ms | Startup p95 ms |\n")
	sb.WriteString("| --- | --- | ---: | ---: | ---: | ---: |\n")
	type gKey struct{ req, phase string }
	var order []gKey
	groups := make(map[gKey][]Attempt)
	for _, r := range results {
		k := gKey{r.Requested, r.Phase}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	for _, k := range order {
		g := groups[k]
		var ex, st []int64
		pCnt := 0
		for _, r := range g {
			if r.Status == "pass" {
				pCnt++
				if r.ExtractionMs != nil {
					ex = append(ex, *r.ExtractionMs)
				}
				if r.StartupMs != nil {
					st = append(st, *r.StartupMs)
				}
			}
		}
		fmt.Fprintf(&sb, "| %s | %s | %d/%d | %s | %s | %s |\n", k.req, k.phase, pCnt, len(g), pct(ex, 0.5), pct(st, 0.5), pct(st, 0.95))
	}
	sb.WriteString("\n| Case | Requested | Actual | Itag | HLS rendition | SABR lastModified | Phase | Status | Reason | Extraction ms | Startup ms (PCM in benchmark) | Download ms | Decode ms |\n")
	sb.WriteString("| --- | --- | --- | ---: | --- | ---: | --- | --- | --- | ---: | ---: | ---: | ---: |\n")
	optI64 := func(p *int64) string {
		if p == nil {
			return ""
		}
		return strconv.FormatInt(*p, 10)
	}
	optInt := func(p *int) string {
		if p == nil {
			return ""
		}
		return strconv.Itoa(*p)
	}
	for _, r := range results {
		fmt.Fprintf(&sb, "| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n",
			r.Alias, r.Requested, r.Actual, optInt(r.Itag), r.HLSRendition, optI64(r.SabrLastModified),
			r.Phase, r.Status, r.Reason, optI64(r.ExtractionMs), optI64(r.StartupMs), optI64(r.DownloadMs), optI64(r.DecodeMs))
	}
	sb.WriteString("\n| Case | Client | Phase | Stage | Target ms | Observed ms | Audio ms | PCM bytes | Media bytes | Settle ms | Elapsed ms | Status | Reason |\n")
	sb.WriteString("| --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- | --- |\n")
	for _, r := range results {
		for _, stg := range r.Stages {
			fmt.Fprintf(&sb, "| %s | %s | %s | %s | %d | %s | %d | %d | %d | %s | %d | %s | %s |\n",
				r.Alias, r.Requested, r.Phase, stg.Name, stg.TargetMs, optI64(stg.ObservedMs),
				stg.AdvancedMs, stg.PCMBytes, stg.MediaBytes, optI64(stg.SettleMs), stg.ElapsedMs, stg.Status, stg.Reason)
		}
	}
	return os.WriteFile(filepath.Join(dir, "summary.md"), []byte(sb.String()), 0o644)
}

func runCLI(args []string) int {
	opts, err := parseOptions(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Harness setup failed: %v\n", err)
		return 2
	}
	if len(opts["help"]) > 0 {
		fmt.Print(helpText)
		return 0
	}
	if len(opts["list-clients"]) > 0 {
		fmt.Println("AUTO")
		fmt.Println("SABR_FIRST")
		for _, opt := range extraction.BenchmarkOptions() {
			fmt.Printf("%s %v %s\n", opt.ID, opt.Manifest.Transports, opt.Manifest.SelectionMode)
		}
		return 0
	}

	var cases []Case
	if cf := opts["cases"]; len(cf) == 1 {
		fi, sErr := os.Stat(cf[0])
		if sErr != nil || fi.Size() < 1 || fi.Size() > 65_536 {
			fmt.Fprintln(os.Stderr, "Harness setup failed: Invalid case file size")
			return 2
		}
		raw, rErr := os.ReadFile(cf[0])
		if rErr != nil {
			fmt.Fprintln(os.Stderr, "Harness setup failed: cannot read cases file")
			return 2
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			fmt.Fprintln(os.Stderr, "Harness setup failed: invalid cases JSON")
			return 2
		}
		cases = append(cases, m.Cases...)
	}
	for i, id := range opts["id"] {
		cases = append(cases, Case{Alias: fmt.Sprintf("smoke%d", i+1), VideoID: id, Hint: "normal"})
	}
	if err := validateCases(cases); err != nil {
		fmt.Fprintf(os.Stderr, "Harness setup failed: %v\n", err)
		return 2
	}

	var clients []string
	if cv := opts["client"]; len(cv) == 1 {
		if cv[0] == "ALL" {
			clients = append(clients, "AUTO", "SABR_FIRST")
			for _, opt := range extraction.BenchmarkOptions() {
				clients = append(clients, opt.ID)
			}
		} else {
			clients = strings.Split(cv[0], ",")
		}
	} else {
		clients = []string{"AUTO"}
	}
	seenCli := make(map[string]struct{}, len(clients))
	for _, cl := range clients {
		if _, dup := seenCli[cl]; dup {
			fmt.Fprintln(os.Stderr, "Harness setup failed: duplicate client")
			return 2
		}
		seenCli[cl] = struct{}{}
		_, isAuto := automaticSelections[cl]
		if !isAuto && extraction.FindBenchmarkOption(cl) == nil {
			fmt.Fprintln(os.Stderr, "Harness setup failed: unknown client")
			return 2
		}
	}

	quality := extraction.AudioQualityHigh
	if qv := opts["quality"]; len(qv) == 1 {
		switch strings.ToUpper(qv[0]) {
		case "AUTO":
			quality = extraction.AudioQualityAuto
		case "LOW":
			quality = extraction.AudioQualityLow
		case "HIGH":
			quality = extraction.AudioQualityHigh
		case "MP4":
			quality = extraction.AudioQualityMP4
		default:
			fmt.Fprintln(os.Stderr, "Harness setup failed: Invalid quality")
			return 2
		}
	}
	reps, err := optNumber(opts, "repetitions", 1, 1, 10)
	if err != nil || len(cases)*len(clients)*reps*2 > 500 {
		fmt.Fprintln(os.Stderr, "Harness setup failed: invalid repetitions or matrix exceeds 500 attempts")
		return 2
	}
	hasSeconds := len(opts["seconds"]) > 0
	seconds := 30
	if hasSeconds {
		seconds, err = optNumber(opts, "seconds", 30, 1, 120)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Harness setup failed: %v\n", err)
			return 2
		}
	}
	maxMiB, err := optNumber(opts, "max-bytes", 16, 2, 64)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Harness setup failed: %v\n", err)
		return 2
	}
	maxBytes := int64(maxMiB) * 1024 * 1024
	defDeadline := 240
	if hasSeconds {
		defDeadline = 90
	}
	deadline, err := optNumber(opts, "deadline", defDeadline, 5, 300)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Harness setup failed: %v\n", err)
		return 2
	}
	paceMs, err := optNumber(opts, "pace-ms", 500, 0, 10_000)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Harness setup failed: %v\n", err)
		return 2
	}
	auth := "anonymous"
	if av := opts["auth"]; len(av) == 1 {
		auth = av[0]
	}
	if auth != "anonymous" && auth != "cookie" {
		fmt.Fprintln(os.Stderr, "Harness setup failed: Invalid auth mode")
		return 2
	}
	hasCookieFile := len(opts["cookie-file"]) > 0
	premium := len(opts["premium-confirmed"]) > 0
	if (auth == "cookie") != hasCookieFile || (auth != "cookie" && premium) {
		fmt.Fprintln(os.Stderr, "Harness setup failed: cookie-file required only for cookie mode; premium requires cookie mode")
		return 2
	}
	cookie := ""
	if hasCookieFile {
		cookie, err = readCookieFile(opts["cookie-file"][0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "Harness setup failed: %v\n", err)
			return 2
		}
	}
	rawProxy := os.Getenv("HTTPS_PROXY")
	if pv := opts["proxy"]; len(pv) == 1 {
		rawProxy = pv[0]
	}
	proxyURL, err := parseProxy(rawProxy)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Harness setup failed: %v\n", err)
		return 2
	}
	tokenMode := "browser"
	if tv := opts["tokens"]; len(tv) == 1 {
		tokenMode = tv[0]
	}
	if tokenMode != "browser" && tokenMode != "off" {
		fmt.Fprintln(os.Stderr, "Harness setup failed: Invalid token mode")
		return 2
	}
	browserExec := ""
	if cv := opts["chromium"]; len(cv) == 1 {
		if tokenMode != "browser" || !filepath.IsAbs(cv[0]) {
			fmt.Fprintln(os.Stderr, "Harness setup failed: Chromium requires browser mode and an absolute path")
			return 2
		}
		browserExec = cv[0]
	}

	if err := os.MkdirAll(filepath.Join("build", "harness"), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "Harness setup failed: %v\n", err)
		return 2
	}
	dir, err := os.MkdirTemp(filepath.Join("build", "harness"), time.Now().UTC().Format("20060102-150405-"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Harness setup failed: %v\n", err)
		return 2
	}
	modeStr := "paced-70-back20-play10-forward-up-to30-play10"
	secStr := "90"
	if hasSeconds {
		modeStr = "decode-smoke"
		secStr = strconv.Itoa(seconds)
	}
	manifestMap := map[string]string{
		"cases":            strconv.Itoa(len(cases)),
		"clients":          strings.Join(clients, ","),
		"quality":          string(quality),
		"auth":             auth,
		"mode":             modeStr,
		"seconds":          secStr,
		"repetitions":      strconv.Itoa(reps),
		"maxBytes":         strconv.FormatInt(maxBytes, 10),
		"deadlineSeconds":  strconv.Itoa(deadline),
		"paceMs":           strconv.Itoa(paceMs),
		"premiumConfirmed": strconv.FormatBool(premium),
		"proxyConfigured":  strconv.FormatBool(proxyURL != nil),
		"tokens":           tokenMode,
	}
	if mBytes, mErr := json.MarshalIndent(manifestMap, "", "  "); mErr == nil {
		_ = os.WriteFile(filepath.Join(dir, "manifest.json"), mBytes, 0o644)
	}
	fmt.Printf("Reports: %s\n", dir)

	var results []Attempt
	for _, c := range cases {
		for _, requested := range clients {
			for iter := 1; iter <= reps; iter++ {
				hc, cap := newHTTPClient(proxyURL)
				var evMu sync.Mutex
				var events []string
				logger := innertubex.LoggerFunc(func(ev innertubex.LogEvent) {
					archiveEvent(&evMu, &events, safeEvent(ev))
				})
				tube := innertubex.New(hc, innertubex.WithLogger(logger))
				store := cipher.NewRemotePlayerConfigStore(hc, nil, cipher.WithStoreLogger(logger))
				cipherSvc := cipher.NewService(hc, store, cipher.WithServiceLogger(logger))
				var tokens extraction.TokenProvider
				if tokenMode == "browser" {
					tokens = newHarnessTokenProvider(hc, proxyURL, browserExec, func(s string) {
						archiveEvent(&evMu, &events, s)
					})
				}
				if cookie != "" {
					if err := tube.SetCookie(cookie); err != nil {
						fmt.Fprintf(os.Stderr, "Harness setup failed: invalid cookie\n")
						return 2
					}
				}
				ext := extraction.NewInnerTubeExtractor(
					extraction.NewYtConfigParser(hc, tube, store, cipherSvc, logger),
					cipherSvc,
					tube,
					extraction.WithTokenProvider(tokens),
					extraction.WithLogger(logger),
				)
				for _, phase := range []string{"cold", "warm"} {
					from := cap.Len()
					evMu.Lock()
					events = nil
					evMu.Unlock()
					budget := newMediaBudget(maxBytes)
					cap.SetSabrBudget(budget)
					caps := extraction.TokenProviderCapabilities{}
					if tokens != nil {
						caps = tokens.Capabilities()
					}
					aCtx, cancel := context.WithTimeout(context.Background(), time.Duration(deadline)*time.Second)
					start := time.Now()
					var res Attempt
					var aErr error
					if hasSeconds {
						res, aErr = probe(aCtx, c, requested, phase, iter, ext, hc, quality, seconds, maxBytes, premium, tube.HasSapCookieAuth(), caps, nil)
					} else {
						res, aErr = playbackProbe(aCtx, c, requested, phase, iter, ext, hc, quality, maxBytes, premium, tube.HasSapCookieAuth(), caps, budget, nil)
					}
					cancel()
					if aErr != nil {
						exMs := time.Since(start).Milliseconds()
						status := "fail"
						reason := safeError(aErr)
						var re *extraction.StreamResolveError
						if errors.As(aErr, &re) {
							reason = string(re.Reason)
						} else if reason == "ffmpeg_missing" {
							status = "unsupported"
						}
						res = Attempt{
							Alias: c.Alias, Requested: requested, Phase: phase, Iteration: iter,
							Status: status, Reason: reason, ExtractionMs: &exMs,
						}
					}
					httpEntries := cap.SliceFrom(from)
					if terminalMedia4xx(httpEntries, res.Transport, res.Status) {
						res.Status = "fail"
						res.Reason = "media_http_status"
					}
					if (c.ExpectedOutcome != "" && c.ExpectedOutcome != res.Status) ||
						(c.ExpectedItag != nil && res.Status == "pass" && (res.Itag == nil || *res.Itag != *c.ExpectedItag)) ||
						(c.MinBitrate != nil && res.Status == "pass" && (res.Bitrate == nil || *res.Bitrate < *c.MinBitrate)) {
						res.Status = "fail"
						res.Reason = "expectation"
					}
					if len(httpEntries) > 64 {
						res.HTTPDropped = len(httpEntries) - 64
						httpEntries = httpEntries[len(httpEntries)-64:]
					}
					res.HTTP = httpEntries
					evMu.Lock()
					res.Events = append([]string(nil), events...)
					evMu.Unlock()
					results = append(results, res)
					_ = writeReport(dir, results)
					fmt.Printf("%s %s %s %s %s\n", c.Alias, requested, phase, res.Status, res.Reason)
					time.Sleep(time.Duration(paceMs) * time.Millisecond)
				}
				if tokens != nil {
					_ = tokens.Close()
				}
				cipherSvc.Dispose()
				tube.Close()
			}
		}
	}
	fmt.Printf("Reports: %s\n", dir)
	if shouldFail(results) {
		return 1
	}
	return 0
}

func main() {
	os.Exit(runCLI(os.Args[1:]))
}
