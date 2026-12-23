package response

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestPlayerResponseFormatBoundsAndAliases(t *testing.T) {
	raw := `{
		"playabilityStatus": {"status": "OK", "desktopLegacyAgeGateReason": 1},
		"streamingData": {
			"expiresInSeconds": "21540",
			"adaptiveFormats": [{
				"mimeType": "audio/webm; codecs=\"opus\"",
				"bitrate": 128000,
				"contentLength": "4096",
				"audioSampleRate": "48000",
				"signature_cipher": "s=abc&url=https://example.com"
			}]
		}
	}`
	var pr PlayerResponse
	if err := json.Unmarshal([]byte(raw), &pr); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if pr.PlayabilityStatus.DesktopLegacyAgeGateReason == nil || *pr.PlayabilityStatus.DesktopLegacyAgeGateReason != 1 {
		t.Fatalf("missing age gate reason")
	}
	if pr.StreamingData.ExpiresInSeconds == nil || *pr.StreamingData.ExpiresInSeconds != 21540 {
		t.Fatalf("bad expiresInSeconds: %v", pr.StreamingData.ExpiresInSeconds)
	}
	f := pr.StreamingData.AdaptiveFormats[0]
	if f.Itag != -1 {
		t.Fatalf("expected default itag -1, got %d", f.Itag)
	}
	if f.SignatureCipher != "s=abc&url=https://example.com" {
		t.Fatalf("signature_cipher alias failed: %q", f.SignatureCipher)
	}
	if f.ContentLength == nil || *f.ContentLength != 4096 || f.AudioSampleRate == nil || *f.AudioSampleRate != 48000 {
		t.Fatalf("flex fields failed: %+v", f)
	}

	// Reject > 2048 formats.
	big := `{"playabilityStatus":{"status":"OK"},"streamingData":{"adaptiveFormats":[` + strings.Repeat("{},", MaxPlayerFormats) + `{}]}}`
	if err := json.Unmarshal([]byte(big), &pr); err == nil {
		t.Fatal("expected format count bound error")
	}
}

func TestPreRollWaitMs(t *testing.T) {
	skip := int64(6000)
	pr := PlayerResponse{
		AdPlacements: []AdPlacement{
			{AdPlacementRenderer: &AdPlacementRenderer{
				Config:   &AdPlacementConfigWrapper{AdPlacementConfig: &AdPlacementConfig{Kind: "AD_PLACEMENT_KIND_START"}},
				Renderer: &AdPlacementContent{InstreamVideoAdRenderer: &InstreamVideoAdRenderer{SkipOffsetMilliseconds: &skip}},
			}},
			{AdPlacementRenderer: &AdPlacementRenderer{
				Config:   &AdPlacementConfigWrapper{AdPlacementConfig: &AdPlacementConfig{Kind: "AD_PLACEMENT_KIND_START"}},
				Renderer: &AdPlacementContent{InstreamVideoAdRenderer: &InstreamVideoAdRenderer{PlayerVars: "foo=1&length_seconds=40"}},
			}},
		},
	}
	if got := pr.PreRollWaitMs(); got != MaxPreRollWaitMs {
		t.Fatalf("got %d want %d", got, MaxPreRollWaitMs)
	}
}

func TestAccountsListExtractBothShapes(t *testing.T) {
	raw := `{
		"actions": [
			{"getMultiPageMenuAction":{"menu":{"multiPageMenuRenderer":{"sections":[{"accountSectionListRenderer":{"contents":[{"accountItemSectionRenderer":{"contents":[{"accountItem":{"accountName":{"runs":[{"text":"Main"}]},"serviceEndpoint":{"selectActiveIdentityEndpoint":{"supportedTokens":[{"pageIdToken":{"pageId":"P1"}},{"datasyncIdToken":{"datasyncIdToken":"D1"}}]}}}}]}}]}}]}}}},
			{"updateChannelSwitcherPageAction":{"page":{"channelSwitcherPageRenderer":{"contents":[{"accountItemRenderer":{"channelHandle":{"runs":[{"text":"@brand"}]},"isSelected":true}}]}}}}
		]
	}`
	var al AccountsListResponse
	if err := json.Unmarshal([]byte(raw), &al); err != nil {
		t.Fatal(err)
	}
	accts := al.ExtractAccounts()
	if len(accts) != 2 {
		t.Fatalf("got %d accounts", len(accts))
	}
	if accts[0].Name != "Main" || accts[0].PageID != "P1" || accts[0].DataSyncID != "D1" {
		t.Fatalf("popup account mismatch: %+v", accts[0])
	}
	if accts[1].DisplayName() != "@brand" || !accts[1].IsSelected {
		t.Fatalf("page account mismatch: %+v", accts[1])
	}
}

func TestTranscriptBoundedUnmarshal(t *testing.T) {
	raw := fmt.Sprintf(`{"actions":[%s{}]}`, strings.Repeat("{},", MaxTranscriptActions))
	var tr GetTranscriptResponse
	if err := json.Unmarshal([]byte(raw), &tr); err == nil {
		t.Fatal("expected MaxTranscriptActions bound error")
	}
}
