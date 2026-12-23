package extraction

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/miukyo/innertubex/models"
)

type PlaybackTransportPreference string

const (
	TransportPrefAuto   PlaybackTransportPreference = "AUTO"
	TransportPrefDirect PlaybackTransportPreference = "DIRECT"
	TransportPrefSabr   PlaybackTransportPreference = "SABR"
	TransportPrefHLS    PlaybackTransportPreference = "HLS"
)

type ClientSelectionRequest struct {
	Hints                     ContentHints
	Authenticated             bool
	Premium                   bool
	AvailablePoTokenProviders map[PoTokenProviderKind]struct{}
	JavaScriptAvailable       bool
	WebViewAvailable          bool
	FastPathOnly              bool
	TransportPreference       PlaybackTransportPreference
	ExcludedClients           map[string]bool
}

type SelectedClient struct {
	Client   models.YouTubeClient
	Manifest *PlaybackClientManifest
	Score    int
	Reasons  []string
}

type RejectedClient struct {
	Manifest PlaybackClientManifest
	Reasons  []string
}

type ClientSelectionResult struct {
	Candidates []SelectedClient
	Rejected   []RejectedClient
}

type ClientFallbackStrategy interface {
	ResolveClients(hints ContentHints) []models.YouTubeClient
	SelectClients(req ClientSelectionRequest) ClientSelectionResult
}

const healthDemotionThreshold = -50

// ContentAwareFallbackStrategy scores and orders playback clients by content hints,
// authentication, token providers, transport capabilities, and health history.
type ContentAwareFallbackStrategy struct {
	health ClientHealthMonitor
}

func NewContentAwareFallbackStrategy(health ClientHealthMonitor) *ContentAwareFallbackStrategy {
	if health == nil {
		health = NopHealthMonitor
	}
	return &ContentAwareFallbackStrategy{health: health}
}

func (s *ContentAwareFallbackStrategy) ResolveClients(hints ContentHints) []models.YouTubeClient {
	res := s.SelectClients(ClientSelectionRequest{
		Hints:               hints.normalized(),
		Authenticated:       false,
		Premium:             hints.Premium,
		JavaScriptAvailable: false,
		WebViewAvailable:    false,
		TransportPreference: TransportPrefAuto,
	})
	out := make([]models.YouTubeClient, len(res.Candidates))
	for i, c := range res.Candidates {
		out[i] = c.Client
	}
	return out
}

func (s *ContentAwareFallbackStrategy) SelectClients(req ClientSelectionRequest) ClientSelectionResult {
	return s.selectClientsInternal(req, false, false)
}

func (s *ContentAwareFallbackStrategy) includesVisitorBackedLegacy(excluded map[string]bool) bool {
	opt := FindCatalogOption("VISIONOS_0_1")
	if opt == nil || opt.Manifest.SelectionMode != SelectionProbeOnly {
		return false
	}
	return !isManifestExcluded(opt.Manifest, excluded, nil, false)
}

func (s *ContentAwareFallbackStrategy) selectClientsInternal(req ClientSelectionRequest, premiumHighQuality, visitorDataAvailable bool) ClientSelectionResult {
	req.Hints = req.Hints.normalized()
	if req.TransportPreference == "" {
		req.TransportPreference = TransportPrefAuto
	}
	if req.Hints.PlaybackClientOverrideID != "" {
		opt := FindCatalogOption(req.Hints.PlaybackClientOverrideID)
		if opt == nil {
			return ClientSelectionResult{}
		}
		reasons := hardRejectionReasons(opt.Manifest, req, false)
		prem := manifestHasUsablePremium(opt.Manifest, req)
		if !isManifestExcluded(opt.Manifest, req.ExcludedClients, req.AvailablePoTokenProviders, prem) {
			r := []string{"manual override"}
			for _, rej := range reasons {
				r = append(r, "ignored: "+rej)
			}
			mCopy := opt.Manifest
			return ClientSelectionResult{
				Candidates: []SelectedClient{{
					Client:   opt.Client,
					Manifest: &mCopy,
					Score:    math.MaxInt,
					Reasons:  r,
				}},
			}
		}
		if len(reasons) == 0 {
			reasons = []string{"manual override recently failed"}
		}
		return ClientSelectionResult{
			Rejected: []RejectedClient{{Manifest: opt.Manifest, Reasons: reasons}},
		}
	}

	var rejected []RejectedClient
	var candidates []SelectedClient
	healthDemoted := make(map[string]bool)

	pool := AutomaticManifests()
	if visitorDataAvailable {
		if opt := FindCatalogOption("VISIONOS_0_1"); opt != nil && opt.Manifest.SelectionMode == SelectionProbeOnly {
			pool = append(pool, opt.Manifest)
		}
	}

	for _, m := range pool {
		prem := manifestHasUsablePremium(m, req)
		if isManifestExcluded(m, req.ExcludedClients, req.AvailablePoTokenProviders, prem) {
			continue
		}
		if reasons := hardRejectionReasons(m, req, true); len(reasons) > 0 {
			rejected = append(rejected, RejectedClient{Manifest: m, Reasons: reasons})
			continue
		}
		sc, reasons, healthAdj := s.scoreManifest(m, req)
		if healthAdj <= healthDemotionThreshold {
			healthDemoted[m.ID] = true
		}
		mCopy := m
		candidates = append(candidates, SelectedClient{Client: m.Client, Manifest: &mCopy, Score: sc, Reasons: reasons})
	}

	isKids := req.Hints.IsKidsContent != nil && *req.Hints.IsKidsContent
	tierOf := func(sc SelectedClient) int {
		switch req.TransportPreference {
		case TransportPrefAuto:
			switch {
			case sc.Manifest != nil && healthDemoted[sc.Manifest.ID]:
				return 4
			case sc.Manifest != nil && sc.Manifest.IsProgressiveOnly():
				return 3
			case sc.Client.UseSabr:
				return 2
			case isKids && (sc.Client == models.ClientAndroidKids || sc.Client == models.ClientWebKids):
				return 0
			default:
				return 1
			}
		case TransportPrefSabr:
			switch {
			case sc.Client.UseSabr:
				return 0
			case sc.Manifest != nil && sc.Manifest.IsProgressiveOnly():
				return 2
			default:
				return 1
			}
		default:
			return 0
		}
	}
	premTier := func(sc SelectedClient) int {
		if req.Authenticated && req.Premium && (premiumHighQuality || req.Hints.WantVideo) && !isKids &&
			sc.Manifest != nil && sc.Manifest.Authentication == AuthUnsupported {
			return 1
		}
		return 0
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		ti, tj := tierOf(candidates[i]), tierOf(candidates[j])
		if ti != tj {
			return ti < tj
		}
		pi, pj := premTier(candidates[i]), premTier(candidates[j])
		if pi != pj {
			return pi < pj
		}
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		idI, idJ := "", ""
		if candidates[i].Manifest != nil {
			idI = candidates[i].Manifest.ID
		}
		if candidates[j].Manifest != nil {
			idJ = candidates[j].Manifest.ID
		}
		return idI < idJ
	})

	sort.Slice(rejected, func(i, j int) bool { return rejected[i].Manifest.ID < rejected[j].Manifest.ID })
	return ClientSelectionResult{Candidates: candidates, Rejected: rejected}
}

func manifestHasUsablePremium(m PlaybackClientManifest, req ClientSelectionRequest) bool {
	return req.Premium && req.Authenticated && m.Client.LoginSupported
}

func isManifestExcluded(m PlaybackClientManifest, excluded map[string]bool, providers map[PoTokenProviderKind]struct{}, premiumEntitlement bool) bool {
	if len(excluded) == 0 {
		return false
	}
	if excluded[m.Client.ClientName] || excluded[m.ID] {
		return true
	}
	anyMatch := func(ids map[string]struct{}) bool {
		for id := range ids {
			if excluded[id] {
				return true
			}
		}
		return false
	}
	noPoExcluded := anyMatch(ProfileIDs(m, false))
	poExcluded := anyMatch(ProfileIDs(m, true))
	canUse := false
	requires := false
	for _, rule := range []PoTokenRule{m.PoTokens.Player, m.PoTokens.GVS} {
		if rule.effectiveRequirement() != PoTokenNone {
			for _, p := range rule.Providers {
				if _, ok := providers[p]; ok {
					canUse = true
					break
				}
			}
		}
		if rule.effectiveRequirement() == PoTokenRequired && !(premiumEntitlement && rule.PremiumMayBypass) {
			requires = true
		}
	}
	return (noPoExcluded && poExcluded) || (!canUse && noPoExcluded) || (requires && poExcluded)
}

func hardRejectionReasons(m PlaybackClientManifest, req ClientSelectionRequest, checkContent bool) []string {
	var reasons []string
	if m.Lifecycle == LifecycleBroken {
		reasons = append(reasons, "client marked broken")
	}
	if m.Authentication == AuthRequired && !req.Authenticated {
		reasons = append(reasons, "login required")
	}
	if req.Hints.IsUploaded != nil && *req.Hints.IsUploaded && !req.Authenticated {
		reasons = append(reasons, "uploads require login")
	}
	cs := m.Content.SupportFor(req.Hints)
	if checkContent && cs == SupportUnsupported {
		reasons = append(reasons, "content type unsupported")
	}
	if checkContent && m.ID == "VISIONOS_0_1" && (req.Hints.WantVideo || cs != SupportSupported) {
		reasons = append(reasons, "legacy direct playback verified for normal and explicit audio only")
	}
	if req.Hints.WantVideo && !m.HasTransport(TransportDirect) && !m.HasTransport(TransportSabr) {
		reasons = append(reasons, "transport cannot satisfy video request")
	}
	anyTransport := false
	for _, tr := range m.Transports {
		switch tr {
		case TransportSabr:
			if req.Hints.AllowSabr {
				anyTransport = true
			}
		case TransportHLS:
			if req.Hints.AllowHLS {
				anyTransport = true
			}
		case TransportDirect, TransportDASH:
			if req.Hints.AllowBoundedRange || !requiresBoundedMediaRange(m.Client.ClientName) {
				anyTransport = true
			}
		case TransportProgressive:
			if req.Hints.AllowProgressive && !req.Hints.WantVideo {
				anyTransport = true
			}
		}
	}
	if !anyTransport {
		reasons = append(reasons, "available transports disabled")
	}
	if !req.JavaScriptAvailable && m.Request.SignatureCipher == JSRequired {
		reasons = append(reasons, "signature transform unavailable")
	}
	if !req.JavaScriptAvailable && m.Request.NTransform == JSRequired {
		reasons = append(reasons, "n-transform unavailable")
	}
	if m.Request.WebView == WebViewFullPlayer && !req.WebViewAvailable {
		reasons = append(reasons, "full WebView runtime unavailable")
	}
	prem := manifestHasUsablePremium(m, req)
	var missingTokens []string
	for _, pair := range []struct {
		name string
		rule PoTokenRule
	}{{"player", m.PoTokens.Player}, {"GVS", m.PoTokens.GVS}} {
		if pair.rule.effectiveRequirement() != PoTokenRequired {
			continue
		}
		if prem && pair.rule.PremiumMayBypass {
			continue
		}
		matched := false
		for _, p := range pair.rule.Providers {
			if _, ok := req.AvailablePoTokenProviders[p]; ok {
				matched = true
				break
			}
		}
		if !matched {
			missingTokens = append(missingTokens, pair.name)
		}
	}
	if len(missingTokens) > 0 {
		reasons = append(reasons, strings.Join(missingTokens, "+")+" PO-token provider unavailable")
	}
	if req.FastPathOnly {
		if m.IsProgressiveOnly() {
			reasons = append(reasons, "progressive fallback excluded from fast path")
		}
		if m.Request.SignatureTimestamp {
			reasons = append(reasons, "watch config excluded from fast path")
		}
		for _, rule := range []PoTokenRule{m.PoTokens.Player, m.PoTokens.GVS} {
			if rule.effectiveRequirement() == PoTokenRequired && !(prem && rule.PremiumMayBypass) {
				reasons = append(reasons, "token generation excluded from fast path")
				break
			}
		}
		if m.Request.SignatureCipher == JSRequired {
			reasons = append(reasons, "signature transform excluded from fast path")
		}
		if m.Request.NTransform == JSRequired {
			reasons = append(reasons, "n-transform excluded from fast path")
		}
	}
	return reasons
}

func (s *ContentAwareFallbackStrategy) scoreManifest(m PlaybackClientManifest, req ClientSelectionRequest) (int, []string, int) {
	sc := m.Priority
	reasons := []string{fmt.Sprintf("base=%d", m.Priority)}
	adjust := func(delta int, label string) {
		sc += delta
		if delta >= 0 {
			reasons = append(reasons, fmt.Sprintf("%s=+%d", label, delta))
		} else {
			reasons = append(reasons, fmt.Sprintf("%s=%d", label, delta))
		}
	}
	switch m.Content.SupportFor(req.Hints) {
	case SupportSupported:
		adjust(25, "content")
	case SupportLimited:
		adjust(-12, "content-limited")
	case SupportUnknown:
		adjust(-4, "content-unknown")
	}
	if m.ID == "VISIONOS_SABR" && !req.Hints.WantVideo {
		adjust(80, "sabr-audio-playback")
	}
	if m.ID == "WEB_REMIX_SABR" && !req.Hints.WantVideo {
		adjust(30, "remix-sabr-audio-playback")
	}
	restricted := (req.Hints.IsExplicit != nil && *req.Hints.IsExplicit) ||
		(req.Hints.IsKidsContent != nil && *req.Hints.IsKidsContent) ||
		(req.Hints.IsAgeRestricted != nil && *req.Hints.IsAgeRestricted) ||
		(req.Hints.IsUploaded != nil && *req.Hints.IsUploaded)
	if restricted && m.Authentication == AuthOptional {
		if req.Authenticated {
			adjust(18, "authenticated")
		} else {
			adjust(-18, "signed-out")
		}
	}
	if m.Authentication == AuthRequired {
		adjust(8, "auth-specialist")
	}
	switch req.TransportPreference {
	case TransportPrefAuto:
		if slices.Contains(m.Transports, TransportDirect) {
			adjust(10, "direct-fast-path")
		}
	case TransportPrefDirect:
		if slices.Contains(m.Transports, TransportDirect) {
			adjust(30, "direct-preference")
		} else {
			adjust(-30, "direct-preference")
		}
	case TransportPrefSabr:
		if slices.Contains(m.Transports, TransportSabr) {
			adjust(30, "sabr-preference")
		} else {
			adjust(-30, "sabr-preference")
		}
	case TransportPrefHLS:
		if slices.Contains(m.Transports, TransportHLS) {
			adjust(30, "hls-preference")
		} else {
			adjust(-30, "hls-preference")
		}
	}
	if req.Hints.WantVideo {
		if !m.Client.UseSabr && (m.Client.ClientName == "WEB_REMIX" || m.Client.ClientName == "WEB_CREATOR") {
			adjust(-40, "web-remix-or-creator-video-demoted")
		} else if m.ID == "WEB_REMIX_SABR" && req.Hints.IsExplicit != nil && *req.Hints.IsExplicit {
			adjust(10, "remix-sabr-explicit-video")
		} else if strings.HasPrefix(m.Client.ClientName, "TVHTML5") ||
			strings.HasPrefix(m.Client.ClientName, "VISIONOS") ||
			strings.HasPrefix(m.Client.ClientName, "ANDROID_VR") ||
			strings.HasPrefix(m.Client.ClientName, "IOS") {
			adjust(35, "video-dedicated-client-preferred")
		}
	}
	switch m.Lifecycle {
	case LifecycleCanary:
		adjust(-15, "canary")
	case LifecycleExperimental:
		adjust(-10, "experimental")
	case LifecycleUnreleased:
		adjust(-5, "unreleased")
	case LifecycleDeprecated:
		adjust(-20, "deprecated")
	case LifecycleBroken:
		adjust(-100, "broken")
	}
	reqTok, optTok := 0, 0
	for _, r := range []PoTokenRule{m.PoTokens.Player, m.PoTokens.GVS} {
		switch r.effectiveRequirement() {
		case PoTokenRequired:
			reqTok++
		case PoTokenOptional:
			optTok++
		}
	}
	if reqTok > 0 {
		adjust(-12*reqTok, "required-token")
	}
	if optTok > 0 {
		adjust(-4*optTok, "optional-token")
	}
	if m.Request.NTransform == JSResponseDependent {
		adjust(-4, "possible-n-transform")
	}
	if m.Request.SignatureCipher == JSResponseDependent {
		adjust(-3, "possible-cipher")
	}
	switch m.Request.WebView {
	case WebViewOptionalTokenMinting:
		adjust(-2, "optional-web-runtime")
	case WebViewRequiredTokenMinting:
		adjust(-8, "token-web-runtime")
	case WebViewFullPlayer:
		adjust(-25, "full-webview")
	}
	scope := HealthScopeFrom(req.Hints, req.Authenticated)
	healthAdj := s.health.ScoreAdjustment(m.ID, &scope)
	if healthAdj != 0 {
		adjust(healthAdj, "runtime-health")
	}
	return sc, reasons, healthAdj
}
