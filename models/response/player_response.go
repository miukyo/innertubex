package response

import (
	"encoding/json"
	"regexp"
	"strconv"

	"github.com/miukyo/innertubex/models"
)

const (
	MaxPlayerFormats = 2048
	MaxPreRollWaitMs = int64(35_000)
)

var adLengthSecondsRegex = regexp.MustCompile(`(?:^|&)length_seconds=(-?\d+)(?:&|$)`)

type PlayerResponse struct {
	PlayabilityStatus PlayabilityStatus `json:"playabilityStatus"`
	StreamingData     *StreamingData    `json:"streamingData,omitempty"`
	VideoDetails      *VideoDetails     `json:"videoDetails,omitempty"`
	PlaybackTracking  *PlaybackTracking `json:"playbackTracking,omitempty"`
	PlayerConfig      *PlayerConfig     `json:"playerConfig,omitempty"`
	AdPlacements      []AdPlacement     `json:"adPlacements,omitempty"`
}

// PreRollWaitMs computes the pre-roll ad holdback duration (capped at 35 seconds).
func (p *PlayerResponse) PreRollWaitMs() int64 {
	if p == nil {
		return 0
	}
	var total int64
	for _, placement := range p.AdPlacements {
		r := placement.AdPlacementRenderer
		if r == nil || r.Config == nil || r.Config.AdPlacementConfig == nil {
			continue
		}
		if r.Config.AdPlacementConfig.Kind != "AD_PLACEMENT_KIND_START" {
			continue
		}
		if r.Renderer == nil || r.Renderer.InstreamVideoAdRenderer == nil {
			continue
		}
		ad := r.Renderer.InstreamVideoAdRenderer
		var dur int64
		if ad.SkipOffsetMilliseconds != nil && *ad.SkipOffsetMilliseconds >= 0 {
			dur = *ad.SkipOffsetMilliseconds
		} else if m := adLengthSecondsRegex.FindStringSubmatch(ad.PlayerVars); len(m) == 2 {
			if m[1] != "" && m[1][0] != '-' {
				sec, err := strconv.ParseInt(m[1], 10, 64)
				if err != nil || sec > MaxPreRollWaitMs/1000 {
					sec = MaxPreRollWaitMs / 1000
				}
				dur = sec * 1000
			}
		}
		if dur > MaxPreRollWaitMs {
			dur = MaxPreRollWaitMs
		}
		total += dur
		if total > MaxPreRollWaitMs {
			total = MaxPreRollWaitMs
		}
	}
	return total
}

type AdPlacement struct {
	AdPlacementRenderer *AdPlacementRenderer `json:"adPlacementRenderer,omitempty"`
}

type AdPlacementRenderer struct {
	Config   *AdPlacementConfigWrapper `json:"config,omitempty"`
	Renderer *AdPlacementContent       `json:"renderer,omitempty"`
}

type AdPlacementConfigWrapper struct {
	AdPlacementConfig *AdPlacementConfig `json:"adPlacementConfig,omitempty"`
}

type AdPlacementConfig struct {
	Kind string `json:"kind,omitempty"`
}

type AdPlacementContent struct {
	InstreamVideoAdRenderer *InstreamVideoAdRenderer `json:"instreamVideoAdRenderer,omitempty"`
}

type InstreamVideoAdRenderer struct {
	PlayerVars             string `json:"playerVars,omitempty"`
	SkipOffsetMilliseconds *int64 `json:"skipOffsetMilliseconds,omitempty"`
}

type PlayabilityStatus struct {
	Status                    string `json:"status"`
	Reason                    string `json:"reason,omitempty"`
	DesktopLegacyAgeGateReason *int  `json:"desktopLegacyAgeGateReason,omitempty"`
}

type StreamingData struct {
	Formats               []Format `json:"formats,omitempty"`
	AdaptiveFormats       []Format `json:"adaptiveFormats,omitempty"`
	ExpiresInSeconds      *int     `json:"expiresInSeconds,omitempty"`
	HLSManifestURL        string   `json:"hlsManifestUrl,omitempty"`
	DASHManifestURL       string   `json:"dashManifestUrl,omitempty"`
	ServerAbrStreamingURL string   `json:"serverAbrStreamingUrl,omitempty"`
}

func (s *StreamingData) UnmarshalJSON(data []byte) error {
	var raw struct {
		Formats               json.RawMessage `json:"formats"`
		AdaptiveFormats       json.RawMessage `json:"adaptiveFormats"`
		ExpiresInSeconds      *models.FlexInt `json:"expiresInSeconds"`
		HLSManifestURL        string          `json:"hlsManifestUrl"`
		DASHManifestURL       string          `json:"dashManifestUrl"`
		ServerAbrStreamingURL string          `json:"serverAbrStreamingUrl"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw.Formats) > 0 {
		fmts, err := models.UnmarshalBoundedSlice[Format](raw.Formats, MaxPlayerFormats)
		if err != nil {
			return err
		}
		s.Formats = fmts
	}
	if len(raw.AdaptiveFormats) > 0 {
		fmts, err := models.UnmarshalBoundedSlice[Format](raw.AdaptiveFormats, MaxPlayerFormats)
		if err != nil {
			return err
		}
		s.AdaptiveFormats = fmts
	}
	if raw.ExpiresInSeconds != nil {
		v := int(*raw.ExpiresInSeconds)
		s.ExpiresInSeconds = &v
	}
	s.HLSManifestURL = raw.HLSManifestURL
	s.DASHManifestURL = raw.DASHManifestURL
	s.ServerAbrStreamingURL = raw.ServerAbrStreamingURL
	return nil
}

type AudioTrack struct {
	ID             string `json:"id,omitempty"`
	DisplayName    string `json:"displayName,omitempty"`
	AudioIsDefault *bool  `json:"audioIsDefault,omitempty"`
}

type Format struct {
	Itag             int         `json:"itag"`
	URL              string      `json:"url,omitempty"`
	MimeType         string      `json:"mimeType"`
	Bitrate          int         `json:"bitrate"`
	AverageBitrate   *int        `json:"averageBitrate,omitempty"`
	Width            *int        `json:"width,omitempty"`
	Height           *int        `json:"height,omitempty"`
	ContentLength    *int64      `json:"contentLength,omitempty"`
	Quality          string      `json:"quality,omitempty"`
	AudioQuality     string      `json:"audioQuality,omitempty"`
	ApproxDurationMs string      `json:"approxDurationMs,omitempty"`
	AudioSampleRate  *int        `json:"audioSampleRate,omitempty"`
	AudioChannels    *int        `json:"audioChannels,omitempty"`
	LoudnessDB       *float64    `json:"loudnessDb,omitempty"`
	LastModified     string      `json:"lastModified,omitempty"`
	Xtags            string      `json:"xtags,omitempty"`
	AudioTrack       *AudioTrack `json:"audioTrack,omitempty"`
	IsDRC            bool        `json:"isDrc"`
	SignatureCipher  string      `json:"signatureCipher,omitempty"`
	Cipher           string      `json:"cipher,omitempty"`
}

// IsAudio reports whether this format carries no video dimensions.
func (f Format) IsAudio() bool {
	return f.Width == nil
}

func (f *Format) UnmarshalJSON(data []byte) error {
	type rawFormat struct {
		Itag             *int               `json:"itag"`
		URL              string             `json:"url"`
		MimeType         string             `json:"mimeType"`
		Bitrate          int                `json:"bitrate"`
		AverageBitrate   *int               `json:"averageBitrate"`
		Width            *int               `json:"width"`
		Height           *int               `json:"height"`
		ContentLength    *models.FlexInt64  `json:"contentLength"`
		Quality          string             `json:"quality"`
		AudioQuality     string             `json:"audioQuality"`
		ApproxDurationMs string             `json:"approxDurationMs"`
		AudioSampleRate  *models.FlexInt    `json:"audioSampleRate"`
		AudioChannels    *models.FlexInt    `json:"audioChannels"`
		LoudnessDB       *models.FlexFloat64 `json:"loudnessDb"`
		LastModified     string             `json:"lastModified"`
		Xtags            string             `json:"xtags"`
		AudioTrack       *AudioTrack        `json:"audioTrack"`
		IsDRC            bool               `json:"isDrc"`
		SignatureCipher  string             `json:"signatureCipher"`
		SignatureCipher2 string             `json:"signature_cipher"`
		Cipher           string             `json:"cipher"`
	}
	var rf rawFormat
	if err := json.Unmarshal(data, &rf); err != nil {
		return err
	}
	f.Itag = -1
	if rf.Itag != nil {
		f.Itag = *rf.Itag
	}
	f.URL = rf.URL
	f.MimeType = rf.MimeType
	f.Bitrate = rf.Bitrate
	f.AverageBitrate = rf.AverageBitrate
	f.Width = rf.Width
	f.Height = rf.Height
	if rf.ContentLength != nil {
		v := int64(*rf.ContentLength)
		f.ContentLength = &v
	}
	f.Quality = rf.Quality
	f.AudioQuality = rf.AudioQuality
	f.ApproxDurationMs = rf.ApproxDurationMs
	if rf.AudioSampleRate != nil {
		v := int(*rf.AudioSampleRate)
		f.AudioSampleRate = &v
	}
	if rf.AudioChannels != nil {
		v := int(*rf.AudioChannels)
		f.AudioChannels = &v
	}
	if rf.LoudnessDB != nil {
		v := float64(*rf.LoudnessDB)
		f.LoudnessDB = &v
	}
	f.LastModified = rf.LastModified
	f.Xtags = rf.Xtags
	f.AudioTrack = rf.AudioTrack
	f.IsDRC = rf.IsDRC
	if rf.SignatureCipher != "" {
		f.SignatureCipher = rf.SignatureCipher
	} else {
		f.SignatureCipher = rf.SignatureCipher2
	}
	f.Cipher = rf.Cipher
	return nil
}

type PlayerConfig struct {
	MediaCommonConfig *MediaCommonConfig `json:"mediaCommonConfig,omitempty"`
	AudioConfig       *AudioConfig       `json:"audioConfig,omitempty"`
}

type AudioConfig struct {
	LoudnessDB           *float64 `json:"loudnessDb,omitempty"`
	PerceptualLoudnessDB *float64 `json:"perceptualLoudnessDb,omitempty"`
}

type MediaCommonConfig struct {
	MediaUstreamerRequestConfig *MediaUstreamerRequestConfig `json:"mediaUstreamerRequestConfig,omitempty"`
}

type MediaUstreamerRequestConfig struct {
	VideoPlaybackUstreamerConfig string `json:"videoPlaybackUstreamerConfig,omitempty"`
}

type VideoDetails struct {
	VideoID        string             `json:"videoId"`
	Title          string             `json:"title,omitempty"`
	Author         string             `json:"author,omitempty"`
	ChannelID      string             `json:"channelId,omitempty"`
	LengthSeconds  string             `json:"lengthSeconds,omitempty"`
	MusicVideoType string             `json:"musicVideoType,omitempty"`
	ViewCount      string             `json:"viewCount,omitempty"`
	Thumbnail      *models.Thumbnails `json:"thumbnail,omitempty"`
	IsLiveContent  *bool              `json:"isLiveContent,omitempty"`
}

type PlaybackTracking struct {
	VideostatsPlaybackURL                 *VideostatsURL `json:"videostatsPlaybackUrl,omitempty"`
	VideostatsWatchtimeURL                *VideostatsURL `json:"videostatsWatchtimeUrl,omitempty"`
	AtrURL                                *VideostatsURL `json:"atrUrl,omitempty"`
	VideostatsScheduledFlushWalltimeSecs  []int          `json:"videostatsScheduledFlushWalltimeSeconds,omitempty"`
	VideostatsDefaultFlushIntervalSeconds *int           `json:"videostatsDefaultFlushIntervalSeconds,omitempty"`
}

type VideostatsURL struct {
	BaseURL string `json:"baseUrl"`
}
