package sabr

import (
	"context"
	"errors"
	"fmt"
)

// FormatID uniquely identifies one adaptive rendition in SABR.
type FormatID struct {
	Itag         int
	LastModified int64
	Xtags        string
}

func (f FormatID) matches(other FormatID) bool {
	return f.Itag == other.Itag &&
		(other.LastModified == 0 || f.LastModified == other.LastModified) &&
		(other.Xtags == "" || f.Xtags == other.Xtags)
}

// VideoVariant describes one selectable video rendition inside a SABR session.
type VideoVariant struct {
	Format             FormatID
	Width              *int
	Height             int
	Bitrate            int
	MimeType           string
	ContentLengthBytes *int64
}

// Bootstrap holds session parameters required to stream audio or video over SABR.
// String() redacts URLs, cookies, ustreamer configs, PO tokens, and visitor data.
type Bootstrap struct {
	VideoID                         string
	ServerAbrStreamingURL           string
	VideoPlaybackUstreamerConfig    []byte
	ClientName                      int
	ClientVersion                   string
	AudioFormat                     FormatID
	DiscardVideoFormat              FormatID
	DiscardVideoHeight              int
	SelectedVideoFormat             *FormatID
	SelectedVideoWidth              *int
	SelectedVideoHeight             *int
	SelectedVideoContentLengthBytes *int64
	SelectedVideoMimeType           string
	SelectedVideoBitrate            *int
	DurationMs                      int64
	ContentLengthBytes              *int64
	MimeType                        string
	AudioTrackID                    string
	IsDRC                           bool
	PoToken                         []byte
	RequestUserAgent                string
	RequestOrigin                   string
	VideoVariants                   []VideoVariant
	TokenVisitorData                string
}

func (b Bootstrap) String() string {
	var videoItag any = nil
	if b.SelectedVideoFormat != nil {
		videoItag = b.SelectedVideoFormat.Itag
	}
	return fmt.Sprintf(
		"SabrBootstrap(audioItag=%d, videoItag=%v, streamingUrlPresent=%t, ustreamerConfigSize=%d, poTokenSize=%d)",
		b.AudioFormat.Itag, videoItag, b.ServerAbrStreamingURL != "", len(b.VideoPlaybackUstreamerConfig), len(b.PoToken),
	)
}

// WithVideoVariant returns a copy of Bootstrap retargeted to variant.
func (b Bootstrap) WithVideoVariant(variant VideoVariant) (Bootstrap, error) {
	found := false
	for _, v := range b.VideoVariants {
		if v.Format == variant.Format && v.Height == variant.Height && v.Bitrate == variant.Bitrate && v.MimeType == variant.MimeType {
			found = true
			break
		}
	}
	if !found {
		return Bootstrap{}, errors.New("video variant is not part of this SABR session")
	}
	cp := b
	fmtCopy := variant.Format
	cp.SelectedVideoFormat = &fmtCopy
	cp.SelectedVideoWidth = variant.Width
	h := variant.Height
	cp.SelectedVideoHeight = &h
	cp.SelectedVideoContentLengthBytes = variant.ContentLengthBytes
	cp.SelectedVideoMimeType = variant.MimeType
	br := variant.Bitrate
	cp.SelectedVideoBitrate = &br
	return cp, nil
}

type mediaType int

const (
	mediaTypeAudio mediaType = iota
	mediaTypeVideo
)

func (m mediaType) label() string {
	if m == mediaTypeVideo {
		return "video"
	}
	return "audio"
}

// MediaHeader describes a single UMP media segment header.
type MediaHeader struct {
	HeaderID             int
	VideoID              string
	FormatID             FormatID
	StartRange           int64
	CompressionAlgorithm int
	IsInitSegment        bool
	SequenceNumber       int
	StartMs              int64
	DurationMs           int64
	ContentLength        int64
}

type FormatInitialization struct {
	FormatID         FormatID
	EndTimeMs        *int64
	EndSegmentNumber *int
	DurationMs       *int64
}

type Segment struct {
	Header MediaHeader
	Data   []byte
}

// Chunk represents one ordered initialization or media payload emitted by a stream.
type Chunk struct {
	Data             []byte
	StartRange       int64
	IsInitialization bool
	SequenceNumber   *int
	StartMs          *int64
	DurationMs       *int64
}

func (c Chunk) EndRangeExclusive() int64 {
	return c.StartRange + int64(len(c.Data))
}

type BufferedRange struct {
	FormatID          FormatID
	StartTimeMs       int64
	DurationMs        int64
	StartSegmentIndex int
	EndSegmentIndex   int
}

type ResponseDiagnostics struct {
	RequestNumber              int
	RequestPlayerTimeMs        int64
	ObservedPlaybackPositionMs *int64
	BufferedRanges             []BufferedRange
	ReceivedSequences          []int
	ReceivedStartRanges        []int64
	ReceivedContentLengths     []int64
	InitializationReceived     bool
	PlaybackCookieSize         int
	ContextTypes               []int
	ActiveContextTypes         []int
	TargetAudioReadaheadMs     int64
	MinAudioReadaheadMs        int64
	MaxTimeSinceLastRequestMs  int64
	BackoffTimeMs              int64
	ResponseBytes              int64
	NetworkReadMs              int64
	SelectedMediaBytes         int64
	CumulativeMediaBytes       int64
	SelectedSegmentCount       int
	CumulativeSegmentCount     int
	TransientRetryCount        int
	NoProgressRequestCount     int
	ProtectionStatus           *int
	ProtectionMaxRetries       *int
	HTTPStatus                 *int
	ContentType                string
	FailureCategory            string
	FailureMessage             string
}

// Context carries opaque server-issued SABR context bytes. String() redacts Value.
type Context struct {
	Type          int
	Value         []byte
	SendByDefault bool
	WritePolicy   int
}

func (c Context) String() string {
	return fmt.Sprintf("SabrContext(type=%d, valueSize=%d, sendByDefault=%t, writePolicy=%d)",
		c.Type, len(c.Value), c.SendByDefault, c.WritePolicy)
}

// NextRequestPolicyEvent instructs backoff, readahead, and playback cookie updates.
type NextRequestPolicyEvent struct {
	TargetAudioReadaheadMs    int64
	MaxTimeSinceLastRequestMs int64
	BackoffTimeMs             int64
	MinAudioReadaheadMs       int64
	PlaybackCookie            []byte
}

func (e NextRequestPolicyEvent) String() string {
	return fmt.Sprintf("NextRequestPolicy(targetAudioReadaheadMs=%d, maxTimeSinceLastRequestMs=%d, backoffTimeMs=%d, minAudioReadaheadMs=%d, playbackCookieSize=%d)",
		e.TargetAudioReadaheadMs, e.MaxTimeSinceLastRequestMs, e.BackoffTimeMs, e.MinAudioReadaheadMs, len(e.PlaybackCookie))
}

// RedirectEvent carries a new SABR streaming URL. String() redacts URL.
type RedirectEvent struct {
	URL string
}

func (e RedirectEvent) String() string {
	return fmt.Sprintf("Redirect(urlPresent=%t)", e.URL != "")
}

type ContextSendingPolicyEvent struct {
	Start   []int
	Stop    []int
	Discard []int
}

// StreamProtectionStatusEvent reports attestation state.
// MaxRetries == -1 indicates field 2 was omitted (distinct from explicit 0).
type StreamProtectionStatusEvent struct {
	Status     int
	MaxRetries int
}

type ErrorEvent struct {
	Type string
	Code int
}

type FailureKind string

const (
	FailureProtocol            FailureKind = "PROTOCOL"
	FailureAttestationRequired FailureKind = "ATTESTATION_REQUIRED"
	FailureReloadPlayer        FailureKind = "RELOAD_PLAYER"
)

type RecoveryAction string

const (
	RecoveryRefreshAttestation RecoveryAction = "REFRESH_ATTESTATION"
	RecoveryExcludeProfile     RecoveryAction = "EXCLUDE_PROFILE"
)

func DetermineRecoveryAction(kind FailureKind, attestationRefreshAttempted bool) RecoveryAction {
	if kind == FailureAttestationRequired && !attestationRefreshAttempted {
		return RecoveryRefreshAttestation
	}
	return RecoveryExcludeProfile
}

// SabrError represents a protocol, attestation, or transport failure in SABR.
type SabrError struct {
	Message        string
	Kind           FailureKind
	HTTPStatusCode int
}

func (e *SabrError) Error() string {
	return e.Message
}

func (e *SabrError) EffectiveKind() FailureKind {
	if e.Kind == "" {
		return FailureProtocol
	}
	return e.Kind
}

func FindSabrError(err error) *SabrError {
	var se *SabrError
	if errors.As(err, &se) {
		return se
	}
	return nil
}

// TokenSupplier asynchronously provides a late streaming PO token when nil initially.
type TokenSupplier func(ctx context.Context) ([]byte, error)
