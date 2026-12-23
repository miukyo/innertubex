package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/utils"
)

func main() {
	rawID := flag.String("id", "dQw4w9WgXcQ", "YouTube video ID or URL")
	clientName := flag.String("client", "web", "Client: web|web_remix|mweb")
	limit := flag.Int("limit", 30, "Maximum cues to print (0 = all)")
	gl := flag.String("gl", "", "Region code override (e.g. US)")
	hl := flag.String("hl", "", "Language code override (e.g. en)")
	timeout := flag.Duration("timeout", 30*time.Second, "Request timeout")
	flag.Parse()

	videoID := strings.TrimSpace(*rawID)
	if extracted, ok := utils.ExtractVideoID(videoID); ok {
		videoID = extracted
	}
	if videoID == "" {
		fmt.Fprintln(os.Stderr, "-id is required")
		os.Exit(2)
	}
	client, ok := parseClient(*clientName)
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown client %q (expected web|web_remix|mweb)\n", *clientName)
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	it := innertubex.New(&http.Client{})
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

	cues, err := it.TranscriptCues(ctx, client, videoID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "transcript failed: %v\n", err)
		os.Exit(1)
	}
	if len(cues) == 0 {
		fmt.Println("No transcript cues returned.")
		return
	}
	n := len(cues)
	if *limit > 0 && *limit < n {
		n = *limit
	}
	for i := 0; i < n; i++ {
		c := cues[i]
		fmt.Printf("[%s] %s\n", formatMillis(c.StartMs), c.Text)
	}
	if n < len(cues) {
		fmt.Printf("... (%d more cues; pass -limit 0 for all)\n", len(cues)-n)
	}
}

func parseClient(name string) (models.YouTubeClient, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "web":
		return models.ClientWeb, true
	case "web_remix":
		return models.ClientWebRemix, true
	case "mweb":
		return models.ClientMWeb, true
	default:
		return models.YouTubeClient{}, false
	}
}

func formatMillis(ms int64) string {
	totalSec := ms / 1000
	return fmt.Sprintf("%02d:%02d.%03d", totalSec/60, totalSec%60, ms%1000)
}
