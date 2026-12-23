package models

// PoTokenBinding identifies which identifier a PO token is bound to.
type PoTokenBinding string

const (
	PoTokenBindingVideoID     PoTokenBinding = "VIDEO_ID"
	PoTokenBindingVisitorData PoTokenBinding = "VISITOR_DATA"
)

const (
	UserAgentWeb       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:140.0) Gecko/20100101 Firefox/140.0"
	OriginYouTubeMusic = "https://music.youtube.com"
	RefererYouTubeMusic = OriginYouTubeMusic + "/"
)

// YouTubeClient describes an InnerTube client identity and its protocol flags.
type YouTubeClient struct {
	ClientName                   string         `json:"clientName"`
	ClientVersion                string         `json:"clientVersion"`
	ClientID                     string         `json:"clientId"`
	UserAgent                    string         `json:"userAgent"`
	OSName                       string         `json:"osName,omitempty"`
	OSVersion                    string         `json:"osVersion,omitempty"`
	DeviceMake                   string         `json:"deviceMake,omitempty"`
	DeviceModel                  string         `json:"deviceModel,omitempty"`
	AndroidSDKVersion            string         `json:"androidSdkVersion,omitempty"`
	Platform                     string         `json:"platform,omitempty"`
	BuildID                      string         `json:"buildId,omitempty"`
	CronetVersion                string         `json:"cronetVersion,omitempty"`
	PackageName                  string         `json:"packageName,omitempty"`
	FriendlyName                 string         `json:"friendlyName,omitempty"`
	LoginSupported               bool           `json:"loginSupported"`
	LoginRequired                bool           `json:"loginRequired"`
	UseSignatureTimestamp        bool           `json:"useSignatureTimestamp"`
	IsEmbedded                   bool           `json:"isEmbedded"`
	UseWebPoTokens               bool           `json:"useWebPoTokens"`
	RequirePoToken               bool           `json:"requirePoToken"`
	PoTokenBinding               PoTokenBinding `json:"poTokenBinding"`
	IncludeUserAgentInContext    bool           `json:"includeUserAgentInContext"`
	UseSabr                      bool           `json:"useSabr"`
	UseMusicPlayerEndpoint       bool           `json:"useMusicPlayerEndpoint"`
	SkipPlayerResponseValidation bool           `json:"skipPlayerResponseValidation"`
}

// ToContext builds an InnerTube request Context for this client.
func (c YouTubeClient) ToContext(locale YouTubeLocale, visitorData, dataSyncID string) Context {
	var thirdParty *ThirdPartyContext
	if c.IsEmbedded {
		thirdParty = &ThirdPartyContext{EmbedURL: "https://www.reddit.com/"}
	}
	ua := ""
	if c.IncludeUserAgentInContext {
		ua = c.UserAgent
	}
	onBehalf := ""
	if c.LoginSupported {
		onBehalf = dataSyncID
	}
	return Context{
		ThirdParty: thirdParty,
		Client: ClientContext{
			ClientName:        c.ClientName,
			ClientVersion:     c.ClientVersion,
			UserAgent:         ua,
			OSName:            c.OSName,
			OSVersion:         c.OSVersion,
			DeviceMake:        c.DeviceMake,
			DeviceModel:       c.DeviceModel,
			AndroidSDKVersion: c.AndroidSDKVersion,
			Platform:          c.Platform,
			GL:                locale.GL,
			HL:                locale.HL,
			VisitorData:       visitorData,
		},
		Request: DefaultRequestContext(),
		User: UserContext{
			LockedSafetyMode: false,
			OnBehalfOfUser:   onBehalf,
		},
	}
}

func withDefaults(c YouTubeClient) YouTubeClient {
	if c.PoTokenBinding == "" {
		c.PoTokenBinding = PoTokenBindingVideoID
	}
	return c
}

// All 38 upstream YouTubeClient presets, matching YouTubeClient.kt verbatim.
var (
	ClientWebRemix = withDefaults(YouTubeClient{
		ClientName:            "WEB_REMIX",
		ClientVersion:         "1.20260707.12.00",
		ClientID:              "67",
		UserAgent:             UserAgentWeb,
		LoginSupported:        true,
		UseSignatureTimestamp: true,
		UseWebPoTokens:        true,
	})

	ClientWebCreator = withDefaults(YouTubeClient{
		ClientName:            "WEB_CREATOR",
		ClientVersion:         "1.20260708.06.00",
		ClientID:              "62",
		UserAgent:             UserAgentWeb,
		LoginSupported:        true,
		LoginRequired:         true,
		UseSignatureTimestamp: true,
		UseWebPoTokens:        true,
	})

	ClientTVHTML5 = withDefaults(YouTubeClient{
		ClientName:                "TVHTML5",
		ClientVersion:             "7.20260707.07.00",
		ClientID:                  "7",
		UserAgent:                 "Mozilla/5.0 (ChromiumStylePlatform) Cobalt/25.lts.30.1034943-gold (unlike Gecko), Unknown_TV_Unknown_0/Unknown (Unknown, Unknown)",
		LoginSupported:            true,
		UseSignatureTimestamp:     true,
		UseWebPoTokens:            true,
		IncludeUserAgentInContext: true,
	})

	ClientVisionOS = withDefaults(YouTubeClient{
		ClientName:             "VISIONOS",
		ClientVersion:          "1.02",
		ClientID:               "101",
		UserAgent:              "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_7_3) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Safari/605.1.15",
		OSName:                 "visionOS",
		OSVersion:              "26.5.23O471",
		DeviceMake:             "Apple",
		DeviceModel:            "RealityDevice17,1",
		FriendlyName:           "visionOS",
		UseMusicPlayerEndpoint: true,
	})

	ClientVisionOS01 = withDefaults(YouTubeClient{
		ClientName:                   "VISIONOS",
		ClientVersion:                "0.1",
		ClientID:                     "101",
		UserAgent:                    "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_6) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15",
		OSName:                       "VISION_OS",
		OSVersion:                    "1.3",
		DeviceMake:                   "Apple",
		DeviceModel:                  "RealityDevice14,1",
		Platform:                     "MOBILE",
		FriendlyName:                 "visionOS 0.1",
		UseMusicPlayerEndpoint:       true,
		SkipPlayerResponseValidation: true,
	})

	ClientAndroidVR16510 = withDefaults(YouTubeClient{
		ClientName:                "ANDROID_VR",
		ClientVersion:             "1.65.10",
		ClientID:                  "28",
		UserAgent:                 "com.google.android.apps.youtube.vr.oculus/1.65.10 (Linux; U; Android 12L; eureka-user Build/SQ3A.220605.009.A1) gzip",
		OSName:                    "Android",
		OSVersion:                 "12L",
		DeviceMake:                "Oculus",
		DeviceModel:               "Quest 3",
		AndroidSDKVersion:         "32",
		FriendlyName:              "Android VR 1.65",
		IncludeUserAgentInContext: true,
		UseMusicPlayerEndpoint:    true,
	})

	ClientAndroidVRNoAuth = withDefaults(YouTubeClient{
		ClientName:                "ANDROID_VR",
		ClientVersion:             "1.61.48",
		ClientID:                  "28",
		UserAgent:                 "com.google.android.apps.youtube.vr.oculus/1.61.48 (Linux; U; Android 12; en_US; Oculus Quest 3; Build/SQ3A.220605.009.A1; Cronet/132.0.6808.3)",
		IncludeUserAgentInContext: true,
		UseMusicPlayerEndpoint:    true,
	})

	ClientAndroidVR16148 = withDefaults(YouTubeClient{
		ClientName:                "ANDROID_VR",
		ClientVersion:             "1.61.48",
		ClientID:                  "28",
		UserAgent:                 "com.google.android.apps.youtube.vr.oculus/1.61.48 (Linux; U; Android 12; en_US; Quest 3; Build/SQ3A.220605.009.A1; Cronet/132.0.6808.3)",
		OSName:                    "Android",
		OSVersion:                 "12",
		DeviceMake:                "Oculus",
		DeviceModel:               "Quest 3",
		AndroidSDKVersion:         "32",
		BuildID:                   "SQ3A.220605.009.A1",
		CronetVersion:             "132.0.6808.3",
		PackageName:               "com.google.android.apps.youtube.vr.oculus",
		FriendlyName:              "Android VR 1.61",
		IncludeUserAgentInContext: true,
		UseMusicPlayerEndpoint:    true,
	})

	ClientAndroidVR14332 = withDefaults(YouTubeClient{
		ClientName:                "ANDROID_VR",
		ClientVersion:             "1.43.32",
		ClientID:                  "28",
		UserAgent:                 "com.google.android.apps.youtube.vr.oculus/1.43.32 (Linux; U; Android 12; en_US; Quest 3; Build/SQ3A.220605.009.A1; Cronet/107.0.5284.2)",
		OSName:                    "Android",
		OSVersion:                 "12",
		DeviceMake:                "Oculus",
		DeviceModel:               "Quest 3",
		AndroidSDKVersion:         "32",
		BuildID:                   "SQ3A.220605.009.A1",
		CronetVersion:             "107.0.5284.2",
		PackageName:               "com.google.android.apps.youtube.vr.oculus",
		FriendlyName:              "Android VR 1.43",
		IncludeUserAgentInContext: true,
		UseMusicPlayerEndpoint:    true,
	})

	ClientTVHTML5Simply = withDefaults(YouTubeClient{
		ClientName:             "TVHTML5_SIMPLY",
		ClientVersion:          "1.0",
		ClientID:               "75",
		UserAgent:              ClientTVHTML5.UserAgent,
		UseSignatureTimestamp:  true,
		UseWebPoTokens:         true,
		RequirePoToken:         true,
		PoTokenBinding:         PoTokenBindingVisitorData,
		UseMusicPlayerEndpoint: true,
	})

	ClientTVHTML5SimplyEmbeddedPlayer = withDefaults(YouTubeClient{
		ClientName:            "TVHTML5_SIMPLY_EMBEDDED_PLAYER",
		ClientVersion:         "2.0",
		ClientID:              "85",
		UserAgent:             ClientTVHTML5.UserAgent,
		UseSignatureTimestamp: true,
		IsEmbedded:            true,
		UseWebPoTokens:        true,
		RequirePoToken:        true,
		PoTokenBinding:        PoTokenBindingVisitorData,
		FriendlyName:          "TVHTML5 Simply Embedded",
	})

	ClientWeb = withDefaults(YouTubeClient{
		ClientName:            "WEB",
		ClientVersion:         "2.20260708.00.00",
		ClientID:              "1",
		UserAgent:             UserAgentWeb,
		LoginSupported:        true,
		UseSignatureTimestamp: true,
		UseWebPoTokens:        true,
	})

	ClientWebSafari = func() YouTubeClient {
		c := ClientWeb
		c.UserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/15.5 Safari/605.1.15,gzip(gfe)"
		c.FriendlyName = "Web Safari"
		return c
	}()

	ClientMWeb = withDefaults(YouTubeClient{
		ClientName:                "MWEB",
		ClientVersion:             "2.20260708.05.00",
		ClientID:                  "2",
		UserAgent:                 "Mozilla/5.0 (iPad; CPU OS 16_7_10 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.6 Mobile/15E148 Safari/604.1,gzip(gfe)",
		FriendlyName:              "Mobile Web",
		LoginSupported:            true,
		UseSignatureTimestamp:     true,
		UseWebPoTokens:            true,
		IncludeUserAgentInContext: true,
	})

	ClientWebEmbeddedPlayer = withDefaults(YouTubeClient{
		ClientName:            "WEB_EMBEDDED_PLAYER",
		ClientVersion:         "2.20260708.00.00",
		ClientID:              "56",
		UserAgent:             UserAgentWeb,
		FriendlyName:          "Web Embedded",
		LoginSupported:        true,
		UseSignatureTimestamp: true,
		IsEmbedded:            true,
	})

	ClientIOS = withDefaults(YouTubeClient{
		ClientName:                "IOS",
		ClientVersion:             "21.26.4",
		ClientID:                  "5",
		UserAgent:                 "com.google.ios.youtube/21.26.4 (iPhone16,2; U; CPU iOS 18_3_2 like Mac OS X;)",
		OSName:                    "iPhone",
		OSVersion:                 "18.3.2.22D82",
		DeviceMake:                "Apple",
		DeviceModel:               "iPhone16,2",
		FriendlyName:              "iOS",
		IncludeUserAgentInContext: true,
	})

	ClientIPadOS = func() YouTubeClient {
		c := ClientIOS
		c.UserAgent = "com.google.ios.youtube/21.26.4 (iPad7,6; U; CPU iPadOS 17_7_10 like Mac OS X; en-US)"
		c.OSName = "iPadOS"
		c.OSVersion = "17.7.10.21H450"
		c.DeviceModel = "iPad7,6"
		c.FriendlyName = "iPadOS"
		return c
	}()

	ClientWebKids = withDefaults(YouTubeClient{
		ClientName:            "WEB_KIDS",
		ClientVersion:         "2.20260205.00.00",
		ClientID:              "76",
		UserAgent:             UserAgentWeb,
		FriendlyName:          "Web Kids",
		UseSignatureTimestamp: true,
	})

	ClientAndroidMusic = withDefaults(YouTubeClient{
		ClientName:                "ANDROID_MUSIC",
		ClientVersion:             "5.34.51",
		ClientID:                  "21",
		UserAgent:                 "com.google.android.apps.youtube.music/5.34.51 (Linux; U; Android 11) gzip",
		OSName:                    "Android",
		OSVersion:                 "11",
		AndroidSDKVersion:         "30",
		FriendlyName:              "Android Music",
		IncludeUserAgentInContext: true,
	})

	ClientAndroidCreator = withDefaults(YouTubeClient{
		ClientName:                "ANDROID_CREATOR",
		ClientVersion:             "25.03.101",
		ClientID:                  "14",
		UserAgent:                 "com.google.android.apps.youtube.creator/25.03.101 (Linux; U; Android 15; en_US; Pixel 9 Pro Fold; Build/AP3A.241005.015.A2; Cronet/132.0.6779.0)",
		OSName:                    "Android",
		OSVersion:                 "15",
		DeviceMake:                "Google",
		DeviceModel:               "Pixel 9 Pro Fold",
		AndroidSDKVersion:         "35",
		BuildID:                   "AP3A.241005.015.A2",
		CronetVersion:             "132.0.6779.0",
		PackageName:               "com.google.android.apps.youtube.creator",
		FriendlyName:              "Android Studio",
		LoginSupported:            true,
		LoginRequired:             true,
		UseSignatureTimestamp:     true,
		IncludeUserAgentInContext: true,
	})

	ClientAndroid = withDefaults(YouTubeClient{
		ClientName:                "ANDROID",
		ClientVersion:             "21.26.364",
		ClientID:                  "3",
		UserAgent:                 "com.google.android.youtube/21.26.364 (Linux; U; Android 11) gzip",
		OSName:                    "Android",
		OSVersion:                 "11",
		AndroidSDKVersion:         "30",
		FriendlyName:              "Android",
		IncludeUserAgentInContext: true,
	})

	ClientAndroidSabr = func() YouTubeClient {
		c := ClientAndroid
		c.FriendlyName = "Android SABR"
		c.UseSabr = true
		return c
	}()

	ClientWebRemixSabr = func() YouTubeClient {
		c := ClientWebRemix
		c.FriendlyName = "Web Remix SABR"
		c.RequirePoToken = true
		c.PoTokenBinding = PoTokenBindingVisitorData
		c.UseSabr = true
		return c
	}()

	ClientAndroidVRSabr = func() YouTubeClient {
		c := ClientAndroidVR16510
		c.FriendlyName = "Android VR SABR"
		c.UseSabr = true
		return c
	}()

	ClientVisionOSSabr = func() YouTubeClient {
		c := ClientVisionOS
		c.FriendlyName = "visionOS SABR"
		c.UseSabr = true
		return c
	}()

	ClientTVHTML5SimplySabr = func() YouTubeClient {
		c := ClientTVHTML5Simply
		c.FriendlyName = "TV HTML5 Simply SABR"
		c.UseSabr = true
		return c
	}()

	ClientWebSabr = func() YouTubeClient {
		c := ClientWeb
		c.FriendlyName = "Web SABR"
		c.PoTokenBinding = PoTokenBindingVideoID
		c.UseSabr = true
		return c
	}()

	ClientWebSafariSabr = func() YouTubeClient {
		c := ClientWebSafari
		c.FriendlyName = "Web Safari SABR"
		c.PoTokenBinding = PoTokenBindingVideoID
		c.UseSabr = true
		return c
	}()

	ClientMWebSabr = func() YouTubeClient {
		c := ClientMWeb
		c.FriendlyName = "Mobile Web SABR"
		c.PoTokenBinding = PoTokenBindingVideoID
		c.UseSabr = true
		return c
	}()

	ClientTVHTML5Sabr = func() YouTubeClient {
		c := ClientTVHTML5
		c.FriendlyName = "TV HTML5 SABR"
		c.UseSabr = true
		return c
	}()

	ClientIOSSabr = func() YouTubeClient {
		c := ClientIOS
		c.FriendlyName = "iOS SABR"
		c.UseSabr = true
		return c
	}()

	ClientTVHTML5Downgraded = withDefaults(YouTubeClient{
		ClientName:                "TVHTML5",
		ClientVersion:             "5.20260707",
		ClientID:                  "7",
		UserAgent:                 "Mozilla/5.0 (ChromiumStylePlatform) Cobalt/Version",
		FriendlyName:              "TV HTML5 Downgraded",
		LoginSupported:            true,
		UseSignatureTimestamp:     true,
		IncludeUserAgentInContext: true,
	})

	ClientTVHTML5Samsung = func() YouTubeClient {
		c := ClientTVHTML5Downgraded
		c.UserAgent = "Mozilla/5.0 (SMART-TV; Linux; Tizen 2.4.0) AppleWebKit/538.1 (KHTML, like Gecko) Version/2.4.0 TV Safari/538.1"
		c.OSName = "Tizen"
		c.OSVersion = "2.4.0"
		c.DeviceMake = "Samsung"
		c.DeviceModel = "UKS9800"
		c.FriendlyName = "TV HTML5 Samsung"
		return c
	}()

	ClientIOSMusic = withDefaults(YouTubeClient{
		ClientName:    "IOS_MUSIC",
		ClientVersion: "7.27.0",
		ClientID:      "26",
		UserAgent:     "com.google.ios.youtubemusic/7.27.0 (iPhone16,2; U; CPU iOS 18_1_0 like Mac OS X;)",
		OSName:        "iPhone",
		OSVersion:     "18.1.0.22B83",
		DeviceMake:    "Apple",
		DeviceModel:   "iPhone16,2",
		Platform:      "MOBILE",
		FriendlyName:  "iOS Music probe",
	})

	ClientAndroidKids = withDefaults(YouTubeClient{
		ClientName:        "ANDROID_KIDS",
		ClientVersion:     "7.36.1",
		ClientID:          "18",
		UserAgent:         "com.google.android.apps.youtube.kids/7.36.1 (Linux; U; Android 11) gzip",
		OSName:            "Android",
		OSVersion:         "11",
		AndroidSDKVersion: "30",
		FriendlyName:      "Android Kids probe",
	})

	ClientAndroidProducer = withDefaults(YouTubeClient{
		ClientName:        "ANDROID_PRODUCER",
		ClientVersion:     "0.111.1",
		ClientID:          "91",
		UserAgent:         "com.google.android.apps.youtube.producer/0.111.1 (Linux; U; Android 11) gzip",
		OSName:            "Android",
		OSVersion:         "11",
		AndroidSDKVersion: "30",
		FriendlyName:      "Android Producer probe",
	})

	ClientIOSProducer = withDefaults(YouTubeClient{
		ClientName:    "IOS_PRODUCER",
		ClientVersion: "0.10",
		ClientID:      "92",
		UserAgent:     "com.google.ios.youtubeproducer/0.10 (iPhone16,2; U; CPU iOS 18_6_2 like Mac OS X;)",
		OSName:        "iPhone",
		OSVersion:     "18.6.2.22G100",
		DeviceMake:    "Apple",
		DeviceModel:   "iPhone16,2",
		FriendlyName:  "iOS Producer progressive",
	})

	ClientMediaConnectFrontend = withDefaults(YouTubeClient{
		ClientName:    "MEDIA_CONNECT_FRONTEND",
		ClientVersion: "0.1",
		ClientID:      "95",
		UserAgent:     "Mozilla/5.0",
		FriendlyName:  "Media Connect probe",
	})
)
