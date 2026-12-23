package models

// Context is the InnerTube request context envelope sent on every youtubei/v1 call.
type Context struct {
	Client     ClientContext      `json:"client"`
	ThirdParty *ThirdPartyContext `json:"thirdParty,omitempty"`
	Request    RequestContext     `json:"request"`
	User       UserContext        `json:"user"`
}

// ClientContext identifies the client, locale, device metadata, and visitor ID.
type ClientContext struct {
	ClientName        string `json:"clientName"`
	ClientVersion     string `json:"clientVersion"`
	UserAgent         string `json:"userAgent,omitempty"`
	OSName            string `json:"osName,omitempty"`
	OSVersion         string `json:"osVersion,omitempty"`
	DeviceMake        string `json:"deviceMake,omitempty"`
	DeviceModel       string `json:"deviceModel,omitempty"`
	AndroidSDKVersion string `json:"androidSdkVersion,omitempty"`
	Platform          string `json:"platform,omitempty"`
	GL                string `json:"gl,omitempty"`
	HL                string `json:"hl,omitempty"`
	VisitorData       string `json:"visitorData,omitempty"`
}

// ThirdPartyContext holds the embed referrer URL for embedded player clients.
type ThirdPartyContext struct {
	EmbedURL string `json:"embedUrl"`
}

// RequestContext holds request-level InnerTube flags.
type RequestContext struct {
	InternalExperimentFlags []string `json:"internalExperimentFlags"`
	UseSSL                  bool     `json:"useSsl"`
}

// UserContext holds safety mode and optional delegated brand account ID.
type UserContext struct {
	LockedSafetyMode bool   `json:"lockedSafetyMode"`
	OnBehalfOfUser   string `json:"onBehalfOfUser,omitempty"`
}

// DefaultRequestContext returns RequestContext matching upstream defaults.
func DefaultRequestContext() RequestContext {
	return RequestContext{
		InternalExperimentFlags: []string{},
		UseSSL:                  true,
	}
}
