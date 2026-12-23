package extraction

import (
	"regexp"
	"strings"

	"github.com/miukyo/innertubex/models"
)

const (
	AutomaticClientID = "AUTO"
	SabrFirstClientID = "SABR_FIRST"
)

// PlaybackClientOption represents a selectable playback client entry.
type PlaybackClientOption struct {
	ID          string
	DisplayName string
	Client      models.YouTubeClient
	Manifest    PlaybackClientManifest
}

var (
	unsafeProfileChars = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

	webProviders     = []PoTokenProviderKind{ProviderWebBotGuard, ProviderWebPageAttestation, ProviderExternal}
	webSabrProviders = []PoTokenProviderKind{ProviderWebPageAttestation, ProviderExternal}
	androidProviders = []PoTokenProviderKind{ProviderAndroidDroidGuard, ProviderExternal}
	iosProviders     = []PoTokenProviderKind{ProviderIOSAttestation, ProviderExternal}

	webPlayerNotRequired        = PoTokenRule{}
	webSessionPlayerRequired    = PoTokenRule{Requirement: PoTokenRequired, Binding: models.PoTokenBindingVisitorData, Providers: webProviders}
	webGvsRequired              = PoTokenRule{Requirement: PoTokenRequired, Binding: models.PoTokenBindingVideoID, Providers: webProviders, PremiumMayBypass: true}
	webGvsOptional              = PoTokenRule{Requirement: PoTokenOptional, Binding: models.PoTokenBindingVideoID, Providers: webProviders}
	webSabrSessionPlayerReq     = PoTokenRule{Requirement: PoTokenRequired, Binding: models.PoTokenBindingVisitorData, Providers: webSabrProviders}
	pageBoundGvsRequired        = PoTokenRule{Requirement: PoTokenRequired, Binding: models.PoTokenBindingVideoID, Providers: webSabrProviders}
	webSabrGvsOptional          = PoTokenRule{Requirement: PoTokenOptional, Binding: models.PoTokenBindingVideoID, Providers: webSabrProviders}
	androidPlayerOptional       = PoTokenRule{Requirement: PoTokenOptional, Binding: models.PoTokenBindingVisitorData, Providers: androidProviders}
	androidGvsOptional          = PoTokenRule{Requirement: PoTokenOptional, Binding: models.PoTokenBindingVideoID, Providers: androidProviders}
	androidPlayerRequired       = PoTokenRule{Requirement: PoTokenRequired, Binding: models.PoTokenBindingVisitorData, Providers: androidProviders}
	androidGvsRequired          = PoTokenRule{Requirement: PoTokenRequired, Binding: models.PoTokenBindingVideoID, Providers: androidProviders}
	iosPlayerOptional           = PoTokenRule{Requirement: PoTokenOptional, Binding: models.PoTokenBindingVisitorData, Providers: iosProviders}
	iosGvsRequired              = PoTokenRule{Requirement: PoTokenRequired, Binding: models.PoTokenBindingVideoID, Providers: iosProviders}

	webRequestCaps = ClientRequestCapabilities{
		SignatureTimestamp: true,
		SignatureCipher:    JSResponseDependent,
		NTransform:         JSResponseDependent,
		WebView:            WebViewOptionalTokenMinting,
		Cookies:            true,
	}

	normalWebContent = ClientContentCapabilities{
		Normal: SupportSupported, Explicit: SupportSupported, Kids: SupportSupported,
		AgeRestricted: SupportLimited, Live: SupportSupported, Uploads: SupportSupported,
	}
	validatedRestrictedWebContent = ClientContentCapabilities{
		Normal: SupportSupported, Explicit: SupportSupported, Kids: SupportSupported,
		AgeRestricted: SupportSupported, Live: SupportSupported, Uploads: SupportSupported,
	}
	validatedProbeWebContent = ClientContentCapabilities{
		Normal: SupportSupported, Explicit: SupportSupported, Kids: SupportSupported,
		AgeRestricted: SupportSupported, Live: SupportUnknown, Uploads: SupportSupported,
	}
)

func vrContent() ClientContentCapabilities {
	return ClientContentCapabilities{
		Normal: SupportSupported, Explicit: SupportUnsupported, Kids: SupportUnsupported,
		AgeRestricted: SupportUnsupported, Live: SupportLimited, Uploads: SupportUnsupported,
	}
}

func restrictedFallbackVrContent() ClientContentCapabilities {
	return ClientContentCapabilities{
		Normal: SupportSupported, Explicit: SupportUnknown, Kids: SupportUnsupported,
		AgeRestricted: SupportUnknown, Live: SupportLimited, Uploads: SupportUnknown,
	}
}

func normalSongsOnlyContent() ClientContentCapabilities {
	return ClientContentCapabilities{
		Normal: SupportSupported, Explicit: SupportUnsupported, Kids: SupportUnsupported,
		AgeRestricted: SupportUnsupported, Live: SupportUnsupported, Uploads: SupportUnsupported,
	}
}

func nativeDirectUnusableContent() ClientContentCapabilities {
	return ClientContentCapabilities{
		Normal: SupportUnsupported, Explicit: SupportUnknown, Kids: SupportUnsupported,
		AgeRestricted: SupportUnsupported, Live: SupportUnknown, Uploads: SupportUnknown,
	}
}

func unverifiedProbeContent() ClientContentCapabilities {
	return ClientContentCapabilities{
		Normal: SupportUnknown, Explicit: SupportUnknown, Kids: SupportUnknown,
		AgeRestricted: SupportUnknown, Live: SupportUnknown, Uploads: SupportUnknown,
	}
}

func globallyUnusableContent() ClientContentCapabilities {
	return ClientContentCapabilities{
		Normal: SupportUnsupported, Explicit: SupportUnsupported, Kids: SupportUnsupported,
		AgeRestricted: SupportUnsupported, Live: SupportUnsupported, Uploads: SupportUnsupported,
	}
}

func mkManifest(m PlaybackClientManifest) PlaybackClientManifest {
	if m.Authentication == "" {
		m.Authentication = AuthUnsupported
	}
	if !m.Request.SignatureTimestamp && m.Request.SignatureCipher == "" && m.Request.NTransform == "" && m.Request.WebView == "" && !m.Request.Cookies && !m.Request.Embedded {
		m.Request = ClientRequestCapabilities{
			SignatureTimestamp: m.Client.UseSignatureTimestamp,
			Embedded:           m.Client.IsEmbedded,
		}
	}
	m.Request = m.Request.norm()
	m.Content = m.Content.norm()
	if m.BenchmarkContent == (ClientContentCapabilities{}) {
		if m.Lifecycle == LifecycleBroken {
			m.BenchmarkContent = globallyUnusableContent()
		} else {
			m.BenchmarkContent = m.Content
		}
	} else {
		m.BenchmarkContent = m.BenchmarkContent.norm()
	}
	return m
}

// AllManifests contains all 38 upstream PlaybackClientManifest entries verbatim.
var AllManifests = []PlaybackClientManifest{
	mkManifest(PlaybackClientManifest{
		ID: "VISIONOS", DisplayName: "visionOS 1.02", Client: models.ClientVisionOS,
		Lifecycle: LifecycleUnreleased, SelectionMode: SelectionProbeOnly, Priority: 100,
		Transports: []PlaybackTransport{TransportDirect},
		Content: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportLimited, Kids: SupportUnsupported,
			AgeRestricted: SupportUnsupported, Live: SupportUnknown, Uploads: SupportUnsupported,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "VISIONOS_0_1", DisplayName: "visionOS 0.1", Client: models.ClientVisionOS01,
		Lifecycle: LifecycleDeprecated, SelectionMode: SelectionProbeOnly, Priority: 100,
		Transports: []PlaybackTransport{TransportDirect},
		Content: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportSupported, Kids: SupportUnsupported,
			AgeRestricted: SupportUnsupported, Live: SupportUnsupported, Uploads: SupportUnsupported,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "ANDROID_VR_1_65_10", DisplayName: "Android VR 1.65.10", Client: models.ClientAndroidVR16510,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 40,
		Transports: []PlaybackTransport{TransportDirect}, Content: vrContent(), BenchmarkContent: globallyUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "ANDROID_VR_1_43_32", DisplayName: "Android VR 1.43.32", Client: models.ClientAndroidVR14332,
		Lifecycle: LifecycleDeprecated, SelectionMode: SelectionProbeOnly, Priority: 82,
		Transports: []PlaybackTransport{TransportDirect}, Content: vrContent(), BenchmarkContent: globallyUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "ANDROID_VR_NO_AUTH", DisplayName: "Android VR 1.61.48 (minimal)", Client: models.ClientAndroidVRNoAuth,
		Lifecycle: LifecycleDeprecated, SelectionMode: SelectionProbeOnly, Priority: 60,
		Transports: []PlaybackTransport{TransportDirect}, Content: restrictedFallbackVrContent(), BenchmarkContent: globallyUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "ANDROID_VR_1_61_48", DisplayName: "Android VR 1.61.48", Client: models.ClientAndroidVR16148,
		Lifecycle: LifecycleDeprecated, SelectionMode: SelectionProbeOnly, Priority: 64,
		Transports: []PlaybackTransport{TransportDirect}, Content: restrictedFallbackVrContent(), BenchmarkContent: globallyUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "TVHTML5_DOWNGRADED", DisplayName: "TV HTML5 Downgraded", Client: models.ClientTVHTML5Downgraded,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionProbeOnly, Priority: 70,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportDirect, TransportHLS},
		Request:        ClientRequestCapabilities{SignatureTimestamp: true, Cookies: true, NTransform: JSResponseDependent},
		Content: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportUnknown, Kids: SupportSupported, AgeRestricted: SupportSupported,
		},
		BenchmarkContent: globallyUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "TVHTML5_SAMSUNG", DisplayName: "TV HTML5 Samsung", Client: models.ClientTVHTML5Samsung,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionManualOnly, Priority: 72,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportDirect},
		Request:        ClientRequestCapabilities{SignatureTimestamp: true, SignatureCipher: JSResponseDependent, NTransform: JSResponseDependent, Cookies: true},
		Content: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportUnknown, Kids: SupportSupported,
			AgeRestricted: SupportUnknown, Live: SupportUnknown, Uploads: SupportUnknown,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "WEB_REMIX", DisplayName: "Web Remix", Client: models.ClientWebRemix,
		Lifecycle: LifecycleStable, SelectionMode: SelectionAutomatic, Priority: 70,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportDirect, TransportHLS},
		PoTokens:       ClientPoTokenCapabilities{Player: webPlayerNotRequired, GVS: webGvsRequired},
		Request:        webRequestCaps,
		Content:        validatedRestrictedWebContent,
	}),
	mkManifest(PlaybackClientManifest{
		ID: "WEB_CREATOR", DisplayName: "Web Creator", Client: models.ClientWebCreator,
		Lifecycle: LifecycleStable, SelectionMode: SelectionAutomatic, Priority: 55,
		Authentication: AuthRequired,
		Transports:     []PlaybackTransport{TransportDirect, TransportHLS},
		PoTokens:       ClientPoTokenCapabilities{Player: webPlayerNotRequired, GVS: webGvsRequired},
		Request:        webRequestCaps,
		Content:        validatedRestrictedWebContent,
	}),
	mkManifest(PlaybackClientManifest{
		ID: "TVHTML5_SIMPLY", DisplayName: "TV HTML5 Simply", Client: models.ClientTVHTML5Simply,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionAutomatic, Priority: 42,
		Transports: []PlaybackTransport{TransportDirect, TransportHLS},
		PoTokens:   ClientPoTokenCapabilities{Player: webSessionPlayerRequired, GVS: webGvsRequired},
		Request: ClientRequestCapabilities{
			SignatureTimestamp: true, SignatureCipher: JSResponseDependent, NTransform: JSResponseDependent,
			WebView: WebViewRequiredTokenMinting, Cookies: false,
		},
		Content: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportUnsupported, Kids: SupportSupported,
			AgeRestricted: SupportUnsupported, Live: SupportUnknown, Uploads: SupportUnsupported,
		},
		BenchmarkContent: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportLimited, Kids: SupportSupported,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "WEB_EMBEDDED_PLAYER", DisplayName: "Web Embedded", Client: models.ClientWebEmbeddedPlayer,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 65,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportDirect, TransportHLS},
		Request: ClientRequestCapabilities{
			SignatureTimestamp: true, SignatureCipher: JSResponseDependent, NTransform: JSResponseDependent,
			WebView: WebViewNone, Cookies: true, Embedded: true, EncryptedHostFlags: true,
		},
		Content: ClientContentCapabilities{
			Normal: SupportUnsupported, Explicit: SupportUnknown, Kids: SupportUnsupported,
			AgeRestricted: SupportUnsupported, Live: SupportUnsupported, Uploads: SupportUnsupported,
		},
		BenchmarkContent: ClientContentCapabilities{
			Normal: SupportUnsupported, Explicit: SupportUnsupported, Kids: SupportUnsupported,
			AgeRestricted: SupportUnsupported, Live: SupportUnsupported, Uploads: SupportUnsupported,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "ANDROID_VR_SABR", DisplayName: "Android VR 1.65.10 (SABR)", Client: models.ClientAndroidVRSabr,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionProbeOnly, Priority: 68,
		Transports:       []PlaybackTransport{TransportSabr},
		PoTokens:         ClientPoTokenCapabilities{Player: androidPlayerOptional, GVS: androidGvsRequired},
		Content:          normalSongsOnlyContent(),
		BenchmarkContent: globallyUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "WEB_REMIX_SABR", DisplayName: "Web Remix (SABR)", Client: models.ClientWebRemixSabr,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionAutomatic, Priority: 52,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportSabr},
		PoTokens:       ClientPoTokenCapabilities{Player: webPlayerNotRequired, GVS: webSabrGvsOptional},
		Request:        webRequestCaps,
		Content: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportUnknown, Kids: SupportSupported,
			AgeRestricted: SupportSupported, Uploads: SupportSupported,
		},
		BenchmarkContent: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportSupported, Kids: SupportSupported,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "WEB_SABR", DisplayName: "Web (SABR)", Client: models.ClientWebSabr,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionAutomatic, Priority: 44,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportSabr},
		PoTokens:       ClientPoTokenCapabilities{Player: webPlayerNotRequired, GVS: pageBoundGvsRequired},
		Request: ClientRequestCapabilities{
			SignatureTimestamp: true, SignatureCipher: JSResponseDependent, NTransform: JSResponseDependent,
			WebView: WebViewRequiredTokenMinting, Cookies: true,
		},
		Content: validatedProbeWebContent,
	}),
	mkManifest(PlaybackClientManifest{
		ID: "TVHTML5_SIMPLY_SABR", DisplayName: "TV HTML5 Simply (SABR)", Client: models.ClientTVHTML5SimplySabr,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionAutomatic, Priority: 36,
		Transports: []PlaybackTransport{TransportSabr},
		PoTokens:   ClientPoTokenCapabilities{Player: webSabrSessionPlayerReq, GVS: pageBoundGvsRequired},
		Request: ClientRequestCapabilities{
			SignatureTimestamp: true, SignatureCipher: JSResponseDependent, NTransform: JSResponseDependent,
			WebView: WebViewRequiredTokenMinting, Cookies: false,
		},
		Content: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportUnsupported, Kids: SupportSupported,
			AgeRestricted: SupportUnsupported, Uploads: SupportUnsupported,
		},
		BenchmarkContent: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportLimited, Kids: SupportSupported,
			AgeRestricted: SupportUnsupported, Uploads: SupportUnsupported,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "MWEB", DisplayName: "Mobile Web", Client: models.ClientMWeb,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionProbeOnly, Priority: 38,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportDirect, TransportHLS},
		PoTokens:       ClientPoTokenCapabilities{Player: webPlayerNotRequired, GVS: pageBoundGvsRequired},
		Request:        webRequestCaps,
		Content:        validatedProbeWebContent,
	}),
	mkManifest(PlaybackClientManifest{
		ID: "MWEB_SABR", DisplayName: "Mobile Web (SABR)", Client: models.ClientMWebSabr,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionProbeOnly, Priority: 32,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportSabr},
		PoTokens:       ClientPoTokenCapabilities{Player: webPlayerNotRequired, GVS: pageBoundGvsRequired},
		Request: ClientRequestCapabilities{
			SignatureTimestamp: true, SignatureCipher: JSResponseDependent, NTransform: JSResponseDependent,
			WebView: WebViewRequiredTokenMinting, Cookies: true,
		},
		Content: validatedProbeWebContent,
		BenchmarkContent: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportLimited, Kids: SupportSupported,
			AgeRestricted: SupportSupported, Live: SupportUnknown, Uploads: SupportSupported,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "WEB_SAFARI_SABR", DisplayName: "Web Safari (SABR)", Client: models.ClientWebSafariSabr,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionProbeOnly, Priority: 28,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportSabr},
		PoTokens:       ClientPoTokenCapabilities{Player: webPlayerNotRequired, GVS: pageBoundGvsRequired},
		Request: ClientRequestCapabilities{
			SignatureTimestamp: true, SignatureCipher: JSResponseDependent, NTransform: JSResponseDependent,
			WebView: WebViewRequiredTokenMinting, Cookies: true,
		},
		Content: validatedProbeWebContent,
	}),
	mkManifest(PlaybackClientManifest{
		ID: "WEB_KIDS", DisplayName: "Web Kids", Client: models.ClientWebKids,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionAutomatic, Priority: 55,
		Transports: []PlaybackTransport{TransportDirect},
		Request: ClientRequestCapabilities{
			SignatureTimestamp: true, SignatureCipher: JSResponseDependent, NTransform: JSResponseDependent,
			WebView: WebViewOptionalTokenMinting, Cookies: false,
		},
		Content: ClientContentCapabilities{
			Normal: SupportUnsupported, Explicit: SupportUnsupported, Kids: SupportSupported,
			AgeRestricted: SupportUnsupported, Live: SupportUnsupported, Uploads: SupportUnsupported,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "TVHTML5", DisplayName: "TV HTML5", Client: models.ClientTVHTML5,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 0,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportDirect, TransportHLS},
		PoTokens:       ClientPoTokenCapabilities{Player: webPlayerNotRequired, GVS: webGvsOptional},
		Request:        webRequestCaps,
		Content:        normalWebContent,
	}),
	mkManifest(PlaybackClientManifest{
		ID: "WEB_SAFARI", DisplayName: "Web Safari", Client: models.ClientWebSafari,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 0,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportDirect, TransportHLS},
		PoTokens:       ClientPoTokenCapabilities{Player: webPlayerNotRequired, GVS: webGvsRequired},
		Request:        webRequestCaps,
		Content:        globallyUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "VISIONOS_SABR", DisplayName: "visionOS 1.02 (SABR)", Client: models.ClientVisionOSSabr,
		Lifecycle: LifecycleUnreleased, SelectionMode: SelectionAutomatic, Priority: 0,
		Transports: []PlaybackTransport{TransportSabr},
		Content: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportSupported, Kids: SupportUnsupported,
			AgeRestricted: SupportUnsupported, Live: SupportUnsupported, Uploads: SupportUnsupported,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "TVHTML5_SABR", DisplayName: "TV HTML5 (SABR)", Client: models.ClientTVHTML5Sabr,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 0,
		Authentication: AuthOptional,
		Transports:     []PlaybackTransport{TransportSabr},
		PoTokens:       ClientPoTokenCapabilities{Player: webPlayerNotRequired, GVS: webGvsOptional},
		Request:        webRequestCaps,
		Content:        normalWebContent,
	}),
	mkManifest(PlaybackClientManifest{
		ID: "ANDROID", DisplayName: "Android 21.26.364", Client: models.ClientAndroid,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 0,
		Transports: []PlaybackTransport{TransportDirect, TransportHLS},
		PoTokens:   ClientPoTokenCapabilities{Player: androidPlayerOptional, GVS: androidGvsRequired},
		Content:    nativeDirectUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "ANDROID_SABR", DisplayName: "Android 21.26.364 (SABR)", Client: models.ClientAndroidSabr,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 0,
		Transports: []PlaybackTransport{TransportSabr},
		PoTokens:   ClientPoTokenCapabilities{Player: androidPlayerOptional, GVS: androidGvsRequired},
		Content:    ClientContentCapabilities{Normal: SupportSupported, Explicit: SupportUnknown, Kids: SupportUnknown},
		BenchmarkContent: ClientContentCapabilities{
			Normal: SupportLimited, Explicit: SupportUnsupported, Kids: SupportUnsupported,
			AgeRestricted: SupportUnsupported, Live: SupportUnsupported, Uploads: SupportUnsupported,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "IOS", DisplayName: "iOS 21.26.4", Client: models.ClientIOS,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 0,
		Transports: []PlaybackTransport{TransportDirect, TransportHLS},
		PoTokens:   ClientPoTokenCapabilities{Player: iosPlayerOptional, GVS: iosGvsRequired},
		Content:    nativeDirectUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "IOS_SABR", DisplayName: "iOS 21.26.4 (SABR)", Client: models.ClientIOSSabr,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 0,
		Transports: []PlaybackTransport{TransportSabr},
		PoTokens:   ClientPoTokenCapabilities{Player: iosPlayerOptional, GVS: iosGvsRequired},
		Content:    defaultContentCaps(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "IPADOS", DisplayName: "iPadOS 17.7.10", Client: models.ClientIPadOS,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 0,
		Transports: []PlaybackTransport{TransportDirect, TransportHLS},
		PoTokens:   ClientPoTokenCapabilities{Player: iosPlayerOptional, GVS: iosGvsRequired},
		Content:    nativeDirectUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "TVHTML5_SIMPLY_EMBEDDED_PLAYER", DisplayName: "TV HTML5 Simply Embedded", Client: models.ClientTVHTML5SimplyEmbeddedPlayer,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 0,
		Transports: []PlaybackTransport{TransportDirect},
		PoTokens:   ClientPoTokenCapabilities{Player: webSessionPlayerRequired, GVS: webGvsRequired},
		Request: ClientRequestCapabilities{
			SignatureTimestamp: true, SignatureCipher: JSResponseDependent, NTransform: JSResponseDependent,
			WebView: WebViewRequiredTokenMinting, Cookies: false, Embedded: true,
		},
		Content: globallyUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "ANDROID_MUSIC", DisplayName: "Android Music 5.34.51", Client: models.ClientAndroidMusic,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 0,
		Transports: []PlaybackTransport{TransportDirect},
		PoTokens:   ClientPoTokenCapabilities{Player: androidPlayerRequired, GVS: androidGvsRequired},
		Content:    globallyUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "ANDROID_CREATOR", DisplayName: "Android Studio 25.03.101", Client: models.ClientAndroidCreator,
		Lifecycle: LifecycleBroken, SelectionMode: SelectionProbeOnly, Priority: 0,
		Authentication: AuthRequired,
		Transports:     []PlaybackTransport{TransportDirect},
		Content:        globallyUnusableContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "IOS_MUSIC", DisplayName: "iOS Music probe", Client: models.ClientIOSMusic,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionProbeOnly, Priority: 0,
		Transports: []PlaybackTransport{TransportDirect},
		Content:    unverifiedProbeContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "ANDROID_KIDS", DisplayName: "Android Kids", Client: models.ClientAndroidKids,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionAutomatic, Priority: 60,
		Transports: []PlaybackTransport{TransportDirect},
		Content: ClientContentCapabilities{
			Normal: SupportUnsupported, Explicit: SupportUnsupported, Kids: SupportSupported,
			AgeRestricted: SupportUnsupported, Live: SupportUnsupported, Uploads: SupportUnsupported,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "ANDROID_PRODUCER", DisplayName: "Android Producer probe", Client: models.ClientAndroidProducer,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionProbeOnly, Priority: 0,
		Transports: []PlaybackTransport{TransportDirect},
		Content:    unverifiedProbeContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "MEDIA_CONNECT_FRONTEND", DisplayName: "Media Connect Frontend probe", Client: models.ClientMediaConnectFrontend,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionProbeOnly, Priority: 0,
		Transports: []PlaybackTransport{TransportDirect},
		Content:    unverifiedProbeContent(),
	}),
	mkManifest(PlaybackClientManifest{
		ID: "IOS_PRODUCER", DisplayName: "iOS Producer progressive", Client: models.ClientIOSProducer,
		Lifecycle: LifecycleExperimental, SelectionMode: SelectionAutomatic, Priority: 0,
		Transports: []PlaybackTransport{TransportProgressive},
		Content: ClientContentCapabilities{
			Normal: SupportSupported, Explicit: SupportSupported, Kids: SupportSupported,
			AgeRestricted: SupportUnknown, Live: SupportUnsupported, Uploads: SupportUnknown,
		},
	}),
	mkManifest(PlaybackClientManifest{
		ID: "WEB", DisplayName: "Web API", Client: models.ClientWeb,
		Lifecycle: LifecycleStable, SelectionMode: SelectionAPIOnly, Priority: 0,
		Authentication: AuthOptional,
		PoTokens:       ClientPoTokenCapabilities{Player: webPlayerNotRequired, GVS: webGvsRequired},
		Request:        webRequestCaps,
		Content:        normalWebContent,
	}),
}

func CatalogOptions() []PlaybackClientOption {
	var out []PlaybackClientOption
	for _, m := range AllManifests {
		if m.SelectionMode != SelectionDisabled && m.SelectionMode != SelectionAPIOnly {
			out = append(out, PlaybackClientOption{ID: m.ID, DisplayName: m.DisplayName, Client: m.Client, Manifest: m})
		}
	}
	return out
}

func BenchmarkOptions() []PlaybackClientOption {
	var out []PlaybackClientOption
	for _, m := range AllManifests {
		if m.SelectionMode != SelectionAPIOnly {
			out = append(out, PlaybackClientOption{ID: m.ID, DisplayName: m.DisplayName, Client: m.Client, Manifest: m})
		}
	}
	return out
}

func AutomaticManifests() []PlaybackClientManifest {
	var out []PlaybackClientManifest
	for _, m := range AllManifests {
		if m.IsAutomatic() {
			out = append(out, m)
		}
	}
	return out
}

func FindCatalogOption(id string) *PlaybackClientOption {
	for _, opt := range CatalogOptions() {
		if opt.ID == id {
			cp := opt
			return &cp
		}
	}
	return nil
}

func FindBenchmarkOption(id string) *PlaybackClientOption {
	for _, opt := range BenchmarkOptions() {
		if opt.ID == id {
			cp := opt
			return &cp
		}
	}
	return nil
}

func FindManifestByID(id string) *PlaybackClientManifest {
	for i := range AllManifests {
		if AllManifests[i].ID == id {
			cp := AllManifests[i]
			return &cp
		}
	}
	return nil
}

func FindManifestByClient(c models.YouTubeClient) *PlaybackClientManifest {
	for i := range AllManifests {
		if AllManifests[i].Client == c {
			cp := AllManifests[i]
			return &cp
		}
	}
	return nil
}

func ManifestIDFromProfileID(profileID string) string {
	base, _, _ := strings.Cut(profileID, "__")
	if FindManifestByID(base) != nil {
		return base
	}
	return ""
}

func ProfileIDs(m PlaybackClientManifest, usedPoToken bool) map[string]struct{} {
	suffix := "nopo"
	if usedPoToken {
		suffix = "po"
	}
	return map[string]struct{}{
		m.ID + "__" + suffix:            {},
		legacyProfileID(m.Client, usedPoToken): {},
	}
}

func legacyProfileID(c models.YouTubeClient, usedPoToken bool) string {
	name := c.FriendlyName
	if name == "" {
		name = c.ClientVersion
	}
	base := c.ClientName + "_" + name
	if c.IsEmbedded {
		base += "_embedded"
	}
	suffix := "nopo"
	if usedPoToken {
		suffix = "po"
	}
	return unsafeProfileChars.ReplaceAllString(base, "_") + "_" + suffix
}

// Unused var check guard for androidGvsOptional.
var _ = androidGvsOptional
