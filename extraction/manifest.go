package extraction

import (
	"slices"

	"github.com/miukyo/innertubex/models"
)

type ClientLifecycle string

const (
	LifecycleStable       ClientLifecycle = "STABLE"
	LifecycleCanary       ClientLifecycle = "CANARY"
	LifecycleExperimental ClientLifecycle = "EXPERIMENTAL"
	LifecycleUnreleased   ClientLifecycle = "UNRELEASED"
	LifecycleDeprecated   ClientLifecycle = "DEPRECATED"
	LifecycleBroken       ClientLifecycle = "BROKEN"
)

type ClientSelectionMode string

const (
	SelectionAutomatic  ClientSelectionMode = "AUTOMATIC"
	SelectionManualOnly ClientSelectionMode = "MANUAL_ONLY"
	SelectionProbeOnly  ClientSelectionMode = "PROBE_ONLY"
	SelectionAPIOnly    ClientSelectionMode = "API_ONLY"
	SelectionDisabled   ClientSelectionMode = "DISABLED"
)

type AuthenticationPolicy string

const (
	AuthUnsupported AuthenticationPolicy = "UNSUPPORTED"
	AuthOptional    AuthenticationPolicy = "OPTIONAL"
	AuthRequired    AuthenticationPolicy = "REQUIRED"
)

type PlaybackTransport string

const (
	TransportDirect      PlaybackTransport = "DIRECT"
	TransportSabr        PlaybackTransport = "SABR"
	TransportHLS         PlaybackTransport = "HLS"
	TransportDASH        PlaybackTransport = "DASH"
	TransportProgressive PlaybackTransport = "PROGRESSIVE"
)

type CapabilitySupport string

const (
	SupportSupported   CapabilitySupport = "SUPPORTED"
	SupportLimited     CapabilitySupport = "LIMITED"
	SupportUnknown     CapabilitySupport = "UNKNOWN"
	SupportUnsupported CapabilitySupport = "UNSUPPORTED"
)

type JavaScriptRequirement string

const (
	JSNever             JavaScriptRequirement = "NEVER"
	JSResponseDependent JavaScriptRequirement = "RESPONSE_DEPENDENT"
	JSRequired          JavaScriptRequirement = "REQUIRED"
)

type WebViewRequirement string

const (
	WebViewNone                 WebViewRequirement = "NONE"
	WebViewOptionalTokenMinting WebViewRequirement = "OPTIONAL_TOKEN_MINTING"
	WebViewRequiredTokenMinting WebViewRequirement = "REQUIRED_TOKEN_MINTING"
	WebViewFullPlayer           WebViewRequirement = "FULL_PLAYER"
)

type PoTokenRequirement string

const (
	PoTokenNone     PoTokenRequirement = "NONE"
	PoTokenOptional PoTokenRequirement = "OPTIONAL"
	PoTokenRequired PoTokenRequirement = "REQUIRED"
)

type PoTokenProviderKind string

const (
	ProviderWebBotGuard        PoTokenProviderKind = "WEB_BOTGUARD"
	ProviderWebPageAttestation PoTokenProviderKind = "WEBPAGE_ATTESTATION"
	ProviderAndroidDroidGuard  PoTokenProviderKind = "ANDROID_DROIDGUARD"
	ProviderIOSAttestation     PoTokenProviderKind = "IOS_ATTESTATION"
	ProviderExternal           PoTokenProviderKind = "EXTERNAL"
)

type PoTokenRule struct {
	Requirement      PoTokenRequirement
	Binding          models.PoTokenBinding
	Providers        []PoTokenProviderKind
	PremiumMayBypass bool
}

func (r PoTokenRule) effectiveRequirement() PoTokenRequirement {
	if r.Requirement == "" {
		return PoTokenNone
	}
	return r.Requirement
}

type ClientPoTokenCapabilities struct {
	Player    PoTokenRule
	GVS       PoTokenRule
	Subtitles PoTokenRule
}

type ClientContentCapabilities struct {
	Normal        CapabilitySupport
	Explicit      CapabilitySupport
	Kids          CapabilitySupport
	AgeRestricted CapabilitySupport
	Live          CapabilitySupport
	Uploads       CapabilitySupport
}

func defaultContentCaps() ClientContentCapabilities {
	return ClientContentCapabilities{
		Normal:        SupportSupported,
		Explicit:      SupportUnknown,
		Kids:          SupportUnknown,
		AgeRestricted: SupportUnknown,
		Live:          SupportUnknown,
		Uploads:       SupportUnknown,
	}
}

func (c ClientContentCapabilities) norm() ClientContentCapabilities {
	if c.Normal == "" {
		c.Normal = SupportSupported
	}
	if c.Explicit == "" {
		c.Explicit = SupportUnknown
	}
	if c.Kids == "" {
		c.Kids = SupportUnknown
	}
	if c.AgeRestricted == "" {
		c.AgeRestricted = SupportUnknown
	}
	if c.Live == "" {
		c.Live = SupportUnknown
	}
	if c.Uploads == "" {
		c.Uploads = SupportUnknown
	}
	return c
}

func (c ClientContentCapabilities) SupportFor(hints ContentHints) CapabilitySupport {
	c = c.norm()
	switch {
	case (hints.IsUploaded != nil && *hints.IsUploaded && c.Uploads == SupportUnsupported) ||
		(hints.IsLive != nil && *hints.IsLive && c.Live == SupportUnsupported) ||
		(hints.IsAgeRestricted != nil && *hints.IsAgeRestricted && c.AgeRestricted == SupportUnsupported) ||
		(hints.IsKidsContent != nil && *hints.IsKidsContent && c.Kids == SupportUnsupported) ||
		(hints.IsExplicit != nil && *hints.IsExplicit && c.Explicit == SupportUnsupported):
		return SupportUnsupported
	case hints.IsUploaded != nil && *hints.IsUploaded:
		return c.Uploads
	case hints.IsLive != nil && *hints.IsLive:
		return c.Live
	case hints.IsAgeRestricted != nil && *hints.IsAgeRestricted:
		return c.AgeRestricted
	case hints.IsKidsContent != nil && *hints.IsKidsContent:
		return c.Kids
	case hints.IsExplicit != nil && *hints.IsExplicit:
		return c.Explicit
	default:
		return c.Normal
	}
}

type ClientRequestCapabilities struct {
	SignatureTimestamp bool
	SignatureCipher    JavaScriptRequirement
	NTransform         JavaScriptRequirement
	WebView            WebViewRequirement
	Cookies            bool
	Embedded           bool
	EncryptedHostFlags bool
}

func (r ClientRequestCapabilities) norm() ClientRequestCapabilities {
	if r.SignatureCipher == "" {
		r.SignatureCipher = JSNever
	}
	if r.NTransform == "" {
		r.NTransform = JSNever
	}
	if r.WebView == "" {
		r.WebView = WebViewNone
	}
	return r
}

type PlaybackClientManifest struct {
	ID               string
	DisplayName      string
	Client           models.YouTubeClient
	Lifecycle        ClientLifecycle
	SelectionMode    ClientSelectionMode
	Authentication   AuthenticationPolicy
	Transports       []PlaybackTransport
	PoTokens         ClientPoTokenCapabilities
	Request          ClientRequestCapabilities
	Content          ClientContentCapabilities
	BenchmarkContent ClientContentCapabilities
	Priority         int
	Evidence         []string
	Notes            string
}

func (m PlaybackClientManifest) IsAutomatic() bool {
	return m.SelectionMode == SelectionAutomatic
}

func (m PlaybackClientManifest) IsProgressiveOnly() bool {
	return len(m.Transports) == 1 && m.Transports[0] == TransportProgressive
}

func (m PlaybackClientManifest) HasTransport(t PlaybackTransport) bool {
	return slices.Contains(m.Transports, t)
}

func (m PlaybackClientManifest) SupportsProvider(providers map[PoTokenProviderKind]struct{}) bool {
	for _, rule := range []PoTokenRule{m.PoTokens.Player, m.PoTokens.GVS} {
		if rule.effectiveRequirement() != PoTokenRequired {
			continue
		}
		matched := false
		for _, p := range rule.Providers {
			if _, ok := providers[p]; ok {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}
