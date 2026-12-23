package extraction

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/miukyo/innertubex/internal/formatselect"
	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/models/response"
	"github.com/miukyo/innertubex/sabr"
)

// AudioQuality is re-exported from internal/formatselect.
type AudioQuality = formatselect.AudioQuality

const (
	AudioQualityAuto AudioQuality = formatselect.AudioQualityAuto
	AudioQualityLow  AudioQuality = formatselect.AudioQualityLow
	AudioQualityHigh AudioQuality = formatselect.AudioQualityHigh
	AudioQualityMP4  AudioQuality = formatselect.AudioQualityMP4
)

const tvBearerMinimumLifetime = 8 * time.Second

// TokenProviderCapabilities advertises supported PO token provider kinds.
type TokenProviderCapabilities struct {
	Providers   map[PoTokenProviderKind]struct{}
	UsesWebView bool
}

func (c TokenProviderCapabilities) HasProvider(kind PoTokenProviderKind) bool {
	if c.Providers == nil {
		return false
	}
	_, ok := c.Providers[kind]
	return ok
}

// PoTokenResult holds sensitive PO tokens and visitor binding. String() redacts values.
type PoTokenResult struct {
	PlayerRequestToken string
	StreamingDataToken string
	VisitorData        string
}

func presence(s string) string {
	if strings.TrimSpace(s) == "" {
		return "missing"
	}
	return "present"
}

func (p PoTokenResult) String() string {
	return fmt.Sprintf("PoTokenResult(playerRequestToken=%s, streamingDataToken=%s, visitorData=%s)",
		presence(p.PlayerRequestToken), presence(p.StreamingDataToken), presence(p.VisitorData))
}

func (p PoTokenResult) tokenFor(binding models.PoTokenBinding) string {
	if binding == models.PoTokenBindingVisitorData {
		return p.PlayerRequestToken
	}
	return p.StreamingDataToken
}

// TokenProvider mints sensitive PO tokens. Implementations must never log cookies or tokens.
type TokenProvider interface {
	Capabilities() TokenProviderCapabilities
	GetPoToken(ctx context.Context, videoID, visitorData, cookie string) (*PoTokenResult, error)
	PeekCachedPoToken(videoID, visitorData, cookie string) *PoTokenResult
	Prewarm(ctx context.Context, cookie string) error
	InvalidateAttestation(ctx context.Context) error
	Close() error
}

type unavailableTokenProvider struct{}

func (unavailableTokenProvider) Capabilities() TokenProviderCapabilities {
	return TokenProviderCapabilities{}
}
func (unavailableTokenProvider) GetPoToken(context.Context, string, string, string) (*PoTokenResult, error) {
	return nil, nil
}
func (unavailableTokenProvider) PeekCachedPoToken(string, string, string) *PoTokenResult { return nil }
func (unavailableTokenProvider) Prewarm(context.Context, string) error                   { return nil }
func (unavailableTokenProvider) InvalidateAttestation(context.Context) error             { return nil }
func (unavailableTokenProvider) Close() error                                            { return nil }

var approvedTVBearerProfiles = map[string]struct{}{
	"TVHTML5":            {},
	"TVHTML5_DOWNGRADED": {},
}

// TVBearerCredential holds a short-lived host-acquired TV bearer token.
// String() redacts the bearer value and visitor data.
type TVBearerCredential struct {
	value             string
	ProfileID         string
	ExpiresAt         time.Time
	SessionGeneration int64
	VisitorData       string
}

func NewTVBearerCredential(value, profileID string, expiresAt time.Time, sessionGeneration int64, visitorData string) (*TVBearerCredential, error) {
	if len(value) == 0 || len(value) > 4096 || !allHeaderSafe(value) {
		return nil, errors.New("TV bearer credential must be a bounded header-safe value")
	}
	if _, ok := approvedTVBearerProfiles[profileID]; !ok {
		return nil, errors.New("invalid TV bearer profile ID")
	}
	if sessionGeneration < 0 {
		return nil, errors.New("TV bearer session generation must be non-negative")
	}
	if visitorData != "" && (len(visitorData) > 4096 || !allHeaderSafe(visitorData)) {
		return nil, errors.New("TV bearer visitor data is not header-safe")
	}
	return &TVBearerCredential{
		value:             value,
		ProfileID:         profileID,
		ExpiresAt:         expiresAt,
		SessionGeneration: sessionGeneration,
		VisitorData:       visitorData,
	}, nil
}

func allHeaderSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func (c TVBearerCredential) String() string {
	return fmt.Sprintf("TvBearerCredential(value=present, profileId=%s, expiresAt=%s, sessionGeneration=%d, visitorData=%s)",
		c.ProfileID, c.ExpiresAt.UTC().Format(time.RFC3339), c.SessionGeneration, presence(c.VisitorData))
}

func (c *TVBearerCredential) bearerValue() string {
	if c == nil {
		return ""
	}
	return c.value
}

func (c *TVBearerCredential) IsUsableFor(generation int64, minLifetime time.Duration, now time.Time) bool {
	return c != nil && c.SessionGeneration == generation && c.ExpiresAt.After(now.Add(minLifetime))
}

// TVBearerCredentialProvider supplies host-authorized TV bearer credentials.
type TVBearerCredentialProvider interface {
	GetCredential(ctx context.Context, videoID string, sessionGeneration int64) (*TVBearerCredential, error)
	IsCredentialCurrent(ctx context.Context, credential *TVBearerCredential) (bool, error)
}

// ExtractionCipherService decouples extraction from cipher.Service.
type ExtractionCipherService interface {
	Initialize() error
	PrewarmEjs() error
	PreloadPlayerCode(ctx context.Context, playerURL string) error
	ProcessFormats(ctx context.Context, playerURL string, formats []response.Format) ([]response.Format, error)
}

// YtConfigParser fetches and parses YouTube watch/embed bootstrap configs.
type YtConfigParser interface {
	FetchConfig(ctx context.Context, videoID string, useLoginCookies bool) (*PlayerConfig, error)
	FetchEmbeddedConfig(ctx context.Context, videoID string, useLoginCookies bool) (*PlayerConfig, error)
}

// StreamExtractor resolves playable audio/video streams for a YouTube video ID.
type StreamExtractor interface {
	Prewarm(ctx context.Context) error
	Extract(ctx context.Context, videoID string, hints ContentHints, excludedClients map[string]bool, audioQuality AudioQuality, clientPlaybackNonce string) (*ExtractedStream, error)
}

// ContentHints describes content classification and transport capabilities.
type ContentHints struct {
	IsExplicit               *bool
	IsKidsContent            *bool
	IsAgeRestricted          *bool
	IsLive                   *bool
	IsUploaded               *bool
	IsLocal                  *bool
	EndpointParams           string
	WantVideo                bool
	PlaybackClientOverrideID string
	SabrFirst                bool
	MaxVideoHeight           *int

	Premium          bool
	AllowHLS         bool
	AllowSabr        bool
	AllowBoundedRange bool
	AllowProgressive bool
	AllowWebmVideo   bool
	capsSet          bool
}

// DefaultContentHints returns ContentHints with upstream defaults enabled.
func DefaultContentHints() ContentHints {
	return ContentHints{
		AllowHLS:          true,
		AllowSabr:         true,
		AllowBoundedRange: true,
		AllowWebmVideo:    true,
		capsSet:           true,
	}
}

func (h ContentHints) normalized() ContentHints {
	if !h.capsSet && !h.AllowHLS && !h.AllowSabr && !h.AllowBoundedRange && !h.AllowProgressive && !h.AllowWebmVideo {
		h.AllowHLS = true
		h.AllowSabr = true
		h.AllowBoundedRange = true
		h.AllowWebmVideo = true
		h.capsSet = true
	}
	return h
}

func (h ContentHints) WithPremium(premium bool) ContentHints {
	h = h.normalized()
	h.Premium = premium
	return h
}

func (h ContentHints) WithStreamCapabilities(allowHLS, allowSabr, allowBoundedRange, allowProgressive, allowWebmVideo bool) ContentHints {
	h.AllowHLS = allowHLS
	h.AllowSabr = allowSabr
	h.AllowBoundedRange = allowBoundedRange
	h.AllowProgressive = allowProgressive
	h.AllowWebmVideo = allowWebmVideo
	h.capsSet = true
	return h
}

func (h ContentHints) String() string {
	h = h.normalized()
	return fmt.Sprintf(
		"{explicit=%v, kids=%v, ageRestricted=%v, live=%v, uploaded=%v, local=%v, endpointParamsPresent=%t, wantVideo=%t, clientOverride=%s, sabrFirst=%t, maxVideoHeight=%v, premium=%t, allowHls=%t, allowSabr=%t, allowBoundedRange=%t, allowProgressive=%t, allowWebmVideo=%t}",
		h.IsExplicit, h.IsKidsContent, h.IsAgeRestricted, h.IsLive, h.IsUploaded, h.IsLocal,
		h.EndpointParams != "", h.WantVideo, h.PlaybackClientOverrideID, h.SabrFirst, h.MaxVideoHeight,
		h.Premium, h.AllowHLS, h.AllowSabr, h.AllowBoundedRange, h.AllowProgressive, h.AllowWebmVideo,
	)
}

// PlayerConfig holds parsed watch or embed player bootstrap data.
// String() redacts all field values.
type PlayerConfig struct {
	PlayerURL          string
	SignatureTimestamp *int
	VisitorData        string
	ClientVersion      string
	EncryptedHostFlags string
}

func (c PlayerConfig) String() string {
	return fmt.Sprintf("PlayerConfig(playerUrl=%s, signatureTimestamp=%t, visitorData=%s, clientVersion=%s, encryptedHostFlags=%s)",
		presence(c.PlayerURL), c.SignatureTimestamp != nil, presence(c.VisitorData), presence(c.ClientVersion), presence(c.EncryptedHostFlags))
}

type clientResult struct {
	clientName                     string
	profileID                      string
	userAgent                      string
	response                       *response.PlayerResponse
	usedPoToken                    bool
	streamingDataPoToken           string
	clientID                       int
	clientVersion                  string
	useSabr                        bool
	bearerAuthenticated            bool
	visitorData                    string
	responseReceivedAtEpochSeconds *int64
	clockAheadSeconds              int64
}

func (r clientResult) String() string {
	return fmt.Sprintf("ClientResult(clientName=%s, profileId=%s, usedPoToken=%t, streamingDataPoToken=%s, clientId=%d, clientVersion=%s, useSabr=%t, bearerAuthenticated=%t)",
		r.clientName, r.profileID, r.usedPoToken, presence(r.streamingDataPoToken), r.clientID, presence(r.clientVersion), r.useSabr, r.bearerAuthenticated)
}

// PlaybackTrackingData holds stats URLs. String() redacts URLs and nonce.
type PlaybackTrackingData struct {
	ClientPlaybackNonce           string
	PlaybackURL                   string
	WatchtimeURL                  string
	ScheduledFlushWalltimeSeconds []int
	DefaultFlushIntervalSeconds   *int
	ResolvedAtEpochMs             int64
}

func (p PlaybackTrackingData) String() string {
	return fmt.Sprintf("PlaybackTrackingData(clientPlaybackNonce=%s, playbackUrl=%s, watchtimeUrl=%s, scheduledFlushWalltimeSeconds=%d, defaultFlushIntervalSeconds=%v, resolvedAtEpochMs=%d)",
		presence(p.ClientPlaybackNonce), presence(p.PlaybackURL), presence(p.WatchtimeURL), len(p.ScheduledFlushWalltimeSeconds), p.DefaultFlushIntervalSeconds, p.ResolvedAtEpochMs)
}

// ExtractedMediaMetadata is sensitive and intentionally redacted from String().
type ExtractedMediaMetadata struct {
	Title           string
	Author          string
	ChannelID       string
	DurationSeconds *int64
	MusicVideoType  string
	ViewCount       string
	Thumbnails      []models.Thumbnail
	IsLive          bool
}

func (m ExtractedMediaMetadata) String() string {
	return fmt.Sprintf("ExtractedMediaMetadata(title=%s, author=%s, channelId=%s, durationSeconds=%v, musicVideoType=%s, viewCount=%s, thumbnailCount=%d, isLive=%t)",
		presence(m.Title), presence(m.Author), presence(m.ChannelID), m.DurationSeconds, m.MusicVideoType, presence(m.ViewCount), len(m.Thumbnails), m.IsLive)
}

// ExtractedStream carries resolved stream information. String() redacts signed URLs and headers.
type ExtractedStream struct {
	VideoID                 string
	AudioURL                string
	Headers                 map[string]string
	LoudnessDB              *float64
	PerceptualLoudnessDB    *float64
	ExpiresAt               *time.Time
	ContentLengthBytes      *int64
	Itag                    int
	MimeType                string
	Codecs                  string
	Bitrate                 *int
	SampleRate              *int
	ClientName              string
	ProfileID               string
	RequireBoundedRange     bool
	RangeChunkSizeBytes     int64
	UseRangeChunks          bool
	PlaybackTracking        *PlaybackTrackingData
	StreamDiagnostics       *StreamDiagnostics
	MediaMetadata           *ExtractedMediaMetadata
	VideoURL                string
	VideoWidth              *int
	VideoHeight             *int
	VideoMimeType           string
	VideoCodecs             string
	VideoBitrate            *int
	VideoItag               *int
	VideoContentLengthBytes *int64
	SabrBootstrap           *sabr.Bootstrap
	SabrVideoBootstrap      *sabr.Bootstrap
	AvailableVideoHeights   []int
}

func (s ExtractedStream) String() string {
	return fmt.Sprintf("ExtractedStream(videoId=%s, audioUrl=%s, headerCount=%d, contentLengthBytes=%v, itag=%d, mimeType=%s, clientName=%s, profileId=%s, mediaMetadata=%t, videoUrl=%s, videoItag=%v, sabr=%t, sabrVideo=%t)",
		presence(s.VideoID), presence(s.AudioURL), len(s.Headers), s.ContentLengthBytes, s.Itag, s.MimeType, s.ClientName, s.ProfileID,
		s.MediaMetadata != nil, presence(s.VideoURL), s.VideoItag, s.SabrBootstrap != nil, s.SabrVideoBootstrap != nil)
}

type StreamAttemptDiagnostic struct {
	ClientName string
	ProfileID  string
	UserAgent  string
	Outcome    string
}

type StreamDiagnostics struct {
	Attempts                   []StreamAttemptDiagnostic
	UsedAuthenticatedWatchPage bool
}

type ResolveReason string

const (
	ReasonNoPlayableStream    ResolveReason = "NO_PLAYABLE_STREAM"
	ReasonExplicitUnsupported ResolveReason = "EXPLICIT_UNSUPPORTED"
	ReasonUnavailable         ResolveReason = "UNAVAILABLE"
	ReasonAgeRestricted       ResolveReason = "AGE_RESTRICTED"
	ReasonNoMusicVideo        ResolveReason = "NO_MUSIC_VIDEO"
	ReasonNetwork             ResolveReason = "NETWORK"
	ReasonUnknown             ResolveReason = "UNKNOWN"
)

// StreamResolveError reports a terminal stream extraction failure.
type StreamResolveError struct {
	Reason      ResolveReason
	Message     string
	Cause       error
	Diagnostics *StreamDiagnostics
}

func (e *StreamResolveError) Error() string { return e.Message }
func (e *StreamResolveError) Unwrap() error { return e.Cause }
