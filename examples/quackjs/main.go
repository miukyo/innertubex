package main

import (
	"compress/gzip"
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/cipher"
	"github.com/miukyo/innertubex/extraction"
	"github.com/miukyo/innertubex/quackjs"
)

const maxPlayerJSBytes = 16 * 1024 * 1024

func main() {
	playerPath := flag.String("player-js", "", "Optional path to local player JS (.js or .js.gz); fetches live base.js if omitted")
	sig := flag.String("sig", "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.", "Sample signature to decipher")
	nVal := flag.String("n", "abc123XYZ_-01234", "Sample n parameter to transform")
	videoID := flag.String("video-id", "dQw4w9WgXcQ", "Video ID used to discover live player JS when -player-js is omitted")
	timeout := flag.Duration("timeout", 30*time.Second, "Request timeout when fetching live player JS")
	flag.Parse()

	var playerJS string
	var source string
	var err error
	if *playerPath != "" {
		playerJS, err = readPlayerFile(*playerPath)
		source = *playerPath
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), *timeout)
		defer cancel()
		playerJS, source, err = fetchLivePlayerJS(ctx, *videoID)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "load player JS failed: %v\n", err)
		os.Exit(1)
	}

	start := time.Now()
	prog, err := quackjs.Compile(playerJS, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "compile failed: %v\n", err)
		os.Exit(1)
	}
	compileElapsed := time.Since(start)

	decSig, err := prog.DecipherSignature(*sig)
	if err != nil {
		fmt.Fprintf(os.Stderr, "DecipherSignature failed: %v\n", err)
		os.Exit(1)
	}
	transformedN, err := prog.TransformN(*nVal)
	if err != nil {
		fmt.Fprintf(os.Stderr, "TransformN failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("Source:     %s (%d bytes)\n", source, len(playerJS))
	fmt.Printf("Compile:    %s\n", compileElapsed.Round(time.Millisecond))
	if sts := prog.SignatureTimestamp(); sts != nil {
		fmt.Printf("STS:        %d\n", *sts)
	} else {
		fmt.Println("STS:        (none)")
	}
	fmt.Printf("Sig input:  %s\n", *sig)
	fmt.Printf("Sig output: %s\n", decSig)
	fmt.Printf("n input:    %s\n", *nVal)
	fmt.Printf("n output:   %s\n", transformedN)
}

func readPlayerFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var r io.Reader = f
	if strings.HasSuffix(strings.ToLower(path), ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return "", err
		}
		defer gz.Close()
		r = gz
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxPlayerJSBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxPlayerJSBytes {
		return "", fmt.Errorf("player JS exceeds %d bytes", maxPlayerJSBytes)
	}
	return string(raw), nil
}

func fetchLivePlayerJS(ctx context.Context, videoID string) (string, string, error) {
	hc := &http.Client{}
	it := innertubex.New(hc)
	defer it.Close()
	store := cipher.NewRemotePlayerConfigStore(hc, nil)
	cipherSvc := cipher.NewService(hc, store)
	defer cipherSvc.Dispose()

	parser := extraction.NewYtConfigParser(hc, it, store, cipherSvc, nil)
	cfg, err := parser.FetchConfig(ctx, videoID, false)
	if err != nil {
		return "", "", err
	}
	js, err := cipherSvc.PlayerCode(ctx, cfg.PlayerURL)
	if err != nil {
		return "", "", err
	}
	return js, cfg.PlayerURL, nil
}
