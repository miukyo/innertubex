package models

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLocaleAndAcceptLanguage(t *testing.T) {
	loc := YouTubeLocale{GL: "US", HL: "en"}
	if got := loc.AcceptLanguageHeader(); got != "en-US,en;q=0.9" {
		t.Fatalf("got %q", got)
	}
	if got := (YouTubeLocale{GL: "GB", HL: "en_GB"}).AcceptLanguageHeader(); got != "en-GB,en;q=0.9" {
		t.Fatalf("got %q", got)
	}
	if got := ParseLocaleTag("en_US.UTF-8"); got.GL != "US" || got.HL != "en-US" {
		t.Fatalf("ParseLocaleTag got %+v", got)
	}
}

func TestYouTubeClientContextOmitsBlankLocale(t *testing.T) {
	ctx := ClientWebRemix.ToContext(YouTubeLocale{}, "visitor", "sync")
	b, err := json.Marshal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, `"gl"`) || strings.Contains(s, `"hl"`) {
		t.Fatalf("blank gl/hl must be omitted: %s", s)
	}
	if !strings.Contains(s, `"onBehalfOfUser":"sync"`) {
		t.Fatalf("expected onBehalfOfUser: %s", s)
	}
	if !strings.Contains(s, `"internalExperimentFlags":[]`) {
		t.Fatalf("expected empty internalExperimentFlags array: %s", s)
	}
}

func TestRunsHelpers(t *testing.T) {
	runs := []Run{
		{Text: "Song"},
		{Text: " • "},
		{Text: "Artist A", NavigationEndpoint: &NavigationEndpoint{BrowseEndpoint: &BrowseEndpoint{BrowseID: "UC1"}}},
		{Text: " & "},
		{Text: "Artist B"},
		{Text: " • "},
		{Text: "3:42"},
	}
	groups := SplitBySeparator(runs)
	if len(groups) != 3 {
		t.Fatalf("expected 3 groups, got %d", len(groups))
	}
	cleaned := CleanRuns(groups)
	if len(cleaned) != 2 || cleaned[0][0].Text != "Artist A" {
		t.Fatalf("CleanRuns unexpected: %+v", cleaned)
	}
	odds := OddElements(groups[1])
	if len(odds) != 2 || odds[0].Text != "Artist A" || odds[1].Text != "Artist B" {
		t.Fatalf("OddElements unexpected: %+v", odds)
	}
}

func TestBoundedSliceLimit(t *testing.T) {
	if _, err := UnmarshalBoundedSlice[int]([]byte(`[1,2,3]`), 3); err != nil {
		t.Fatalf("exact limit failed: %v", err)
	}
	if _, err := UnmarshalBoundedSlice[int]([]byte(`[1,2,3,4]`), 3); err == nil {
		t.Fatal("expected limit error")
	}
}
