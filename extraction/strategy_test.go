package extraction

import (
	"testing"

	"github.com/miukyo/innertubex/models"
)

func boolPtr(b bool) *bool { return &b }

func TestContentAwareFallbackStrategyOrderingAndFilters(t *testing.T) {
	s := NewContentAwareFallbackStrategy(nil)

	// Normal signed-out audio without JS/tokens excludes JS-required & token-required clients.
	res := s.SelectClients(ClientSelectionRequest{
		Hints:               DefaultContentHints(),
		TransportPreference: TransportPrefAuto,
	})
	if len(res.Candidates) == 0 {
		t.Fatalf("expected at least one automatic candidate")
	}
	for _, c := range res.Candidates {
		if c.Manifest.Authentication == AuthRequired {
			t.Fatalf("signed-out request selected auth-required client %s", c.Manifest.ID)
		}
		if c.Manifest.Request.SignatureCipher == JSRequired || c.Manifest.Request.NTransform == JSRequired {
			t.Fatalf("no-JS request selected JS-required client %s", c.Manifest.ID)
		}
	}

	// FastPathOnly excludes watch-config, progressive-only, and token/JS-required clients.
	fp := s.SelectClients(ClientSelectionRequest{
		Hints:               DefaultContentHints().WithStreamCapabilities(true, true, true, true, true),
		FastPathOnly:        true,
		TransportPreference: TransportPrefAuto,
	})
	for _, c := range fp.Candidates {
		if c.Manifest.IsProgressiveOnly() || c.Manifest.Request.SignatureTimestamp {
			t.Fatalf("fast-path unexpectedly included %s", c.Manifest.ID)
		}
	}

	// Kids content prioritizes AndroidKids / WebKids in tier 0.
	kidsHints := DefaultContentHints()
	kidsHints.IsKidsContent = boolPtr(true)
	kidsRes := s.SelectClients(ClientSelectionRequest{
		Hints:               kidsHints,
		JavaScriptAvailable: true,
		TransportPreference: TransportPrefAuto,
	})
	if len(kidsRes.Candidates) == 0 {
		t.Fatalf("expected kids candidates")
	}
	if kidsRes.Candidates[0].Client != models.ClientAndroidKids && kidsRes.Candidates[0].Client != models.ClientWebKids {
		t.Fatalf("expected kids client first, got %s", kidsRes.Candidates[0].Manifest.ID)
	}

	// SABR preference puts SABR clients in tier 0.
	sabrRes := s.SelectClients(ClientSelectionRequest{
		Hints:               DefaultContentHints(),
		JavaScriptAvailable: true,
		AvailablePoTokenProviders: map[PoTokenProviderKind]struct{}{
			ProviderWebPageAttestation: {},
		},
		TransportPreference: TransportPrefSabr,
	})
	if len(sabrRes.Candidates) == 0 || !sabrRes.Candidates[0].Client.UseSabr {
		t.Fatalf("expected SABR client first under TransportPrefSabr")
	}

	// Uploads require login.
	upHints := DefaultContentHints()
	upHints.IsUploaded = boolPtr(true)
	upRes := s.SelectClients(ClientSelectionRequest{
		Hints:               upHints,
		Authenticated:       false,
		TransportPreference: TransportPrefAuto,
	})
	if len(upRes.Candidates) != 0 {
		t.Fatalf("expected 0 candidates for signed-out upload, got %d", len(upRes.Candidates))
	}
}

func TestStrategyExclusionsManualOverrideAndHealthDemotion(t *testing.T) {
	now := int64(1_000_000)
	gen := int64(1)
	health := NewInMemoryClientHealthMonitor(func() int64 { return gen }, func() int64 { return now })
	s := NewContentAwareFallbackStrategy(health)

	// Manual override returns only requested client even when normally rejected.
	ovHints := DefaultContentHints()
	ovHints.PlaybackClientOverrideID = "ANDROID_VR_1_65_10"
	ovRes := s.SelectClients(ClientSelectionRequest{Hints: ovHints})
	if len(ovRes.Candidates) != 1 || ovRes.Candidates[0].Manifest.ID != "ANDROID_VR_1_65_10" {
		t.Fatalf("expected manual override ANDROID_VR_1_65_10, got %+v", ovRes.Candidates)
	}

	// Excluding the override rejects it.
	ovExcl := s.SelectClients(ClientSelectionRequest{
		Hints:           ovHints,
		ExcludedClients: map[string]bool{"ANDROID_VR_1_65_10": true},
	})
	if len(ovExcl.Candidates) != 0 || len(ovExcl.Rejected) != 1 {
		t.Fatalf("expected excluded override to be rejected, got cand=%d rej=%d", len(ovExcl.Candidates), len(ovExcl.Rejected))
	}

	// Health demotion drops a failing client below healthy ones (and clears auth-scoped failures on generation change).
	base := s.SelectClients(ClientSelectionRequest{
		Hints:               DefaultContentHints(),
		Authenticated:       true,
		TransportPreference: TransportPrefAuto,
	})
	if len(base.Candidates) < 2 {
		t.Fatalf("need at least 2 candidates for health demotion test")
	}
	firstID := base.Candidates[0].Manifest.ID
	scope := HealthScopeFrom(DefaultContentHints(), true)
	health.RecordFailure(firstID, FailureKindMediaForbidden, &scope)
	demoted := s.SelectClients(ClientSelectionRequest{
		Hints:               DefaultContentHints(),
		Authenticated:       true,
		TransportPreference: TransportPrefAuto,
	})
	if demoted.Candidates[0].Manifest.ID == firstID {
		t.Fatalf("expected demoted client %s to move behind healthy clients", firstID)
	}

	// Session generation change clears authenticated failure records.
	gen++
	recovered := s.SelectClients(ClientSelectionRequest{
		Hints:               DefaultContentHints(),
		Authenticated:       true,
		TransportPreference: TransportPrefAuto,
	})
	if recovered.Candidates[0].Manifest.ID != firstID {
		t.Fatalf("expected client %s to recover after session generation bump, got %s", firstID, recovered.Candidates[0].Manifest.ID)
	}

	// Premium bypass allows WEB_REMIX when authenticated + premium + provider missing.
	noTok := s.SelectClients(ClientSelectionRequest{
		Hints:               DefaultContentHints().WithPremium(true),
		Authenticated:       true,
		Premium:             true,
		JavaScriptAvailable: true,
		TransportPreference: TransportPrefAuto,
	})
	foundWebRemix := false
	for _, c := range noTok.Candidates {
		if c.Manifest.ID == "WEB_REMIX" {
			foundWebRemix = true
		}
	}
	if !foundWebRemix {
		t.Fatalf("expected premium bypass to keep WEB_REMIX eligible without PO token provider")
	}

	// Video mode demotes non-SABR WEB_REMIX/WEB_CREATOR below dedicated video clients when not premium-boosted.
	vidHints := DefaultContentHints()
	vidHints.WantVideo = true
	vidRes := s.SelectClients(ClientSelectionRequest{
		Hints:               vidHints,
		Authenticated:       true,
		Premium:             false,
		JavaScriptAvailable: true,
		AvailablePoTokenProviders: map[PoTokenProviderKind]struct{}{
			ProviderWebBotGuard:        {},
			ProviderWebPageAttestation: {},
		},
		TransportPreference: TransportPrefAuto,
	})
	if len(vidRes.Candidates) == 0 {
		t.Fatalf("expected video candidates")
	}
	remixIdx, tvSimplyIdx := -1, -1
	remixDemoted := false
	for i, c := range vidRes.Candidates {
		if c.Manifest.ID == "WEB_REMIX" {
			remixIdx = i
			for _, r := range c.Reasons {
				if r == "web-remix-or-creator-video-demoted=-40" {
					remixDemoted = true
				}
			}
		}
		if c.Manifest.ID == "TVHTML5_SIMPLY" {
			tvSimplyIdx = i
		}
	}
	if !remixDemoted {
		t.Fatalf("expected WEB_REMIX video demotion reason in non-premium video selection")
	}
	if remixIdx < 0 || tvSimplyIdx < 0 || remixIdx < tvSimplyIdx {
		t.Fatalf("expected non-SABR WEB_REMIX (idx=%d) to rank behind TVHTML5_SIMPLY (idx=%d)", remixIdx, tvSimplyIdx)
	}
	// Premium boosts authenticated AuthOptional WEB_REMIX ahead of AuthUnsupported clients via premTier.
	vidPremRes := s.SelectClients(ClientSelectionRequest{
		Hints:               vidHints,
		Authenticated:       true,
		Premium:             true,
		JavaScriptAvailable: true,
		AvailablePoTokenProviders: map[PoTokenProviderKind]struct{}{
			ProviderWebBotGuard:        {},
			ProviderWebPageAttestation: {},
		},
		TransportPreference: TransportPrefAuto,
	})
	premRemixIdx, premTVSimplyIdx := -1, -1
	for i, c := range vidPremRes.Candidates {
		if c.Manifest.ID == "WEB_REMIX" {
			premRemixIdx = i
		}
		if c.Manifest.ID == "TVHTML5_SIMPLY" {
			premTVSimplyIdx = i
		}
	}
	if premRemixIdx < 0 || premTVSimplyIdx < 0 || premRemixIdx > premTVSimplyIdx {
		t.Fatalf("expected premium authenticated WEB_REMIX (idx=%d) ahead of AuthUnsupported TVHTML5_SIMPLY (idx=%d)", premRemixIdx, premTVSimplyIdx)
	}

	// Excluding only nopo profile excludes client when no PO token provider is available.
	exclNoPo := s.SelectClients(ClientSelectionRequest{
		Hints:           DefaultContentHints(),
		ExcludedClients: map[string]bool{firstID + "__nopo": true},
	})
	for _, c := range exclNoPo.Candidates {
		if c.Manifest.ID == firstID {
			t.Fatalf("expected %s to be excluded via __nopo when no token provider exists", firstID)
		}
	}
}
