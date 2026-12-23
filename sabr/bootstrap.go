package sabr

import (
	"encoding/base64"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/miukyo/innertubex/internal/formatselect"
	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/models/response"
)

const (
	maxUstreamerConfigBytes = 64 * 1024
	maxPoTokenBytes         = 16 * 1024
)

// BootstrapFromClient builds a Bootstrap from a PlayerResponse and SABR YouTubeClient.
func BootstrapFromClient(pr *response.PlayerResponse, client models.YouTubeClient, audioFormat response.Format, poToken string, videoFormat *response.Format) (Bootstrap, error) {
	if !client.UseSabr {
		return Bootstrap{}, &SabrError{Message: "selected player client is not configured for SABR"}
	}
	clientID, err := strconv.Atoi(client.ClientID)
	if err != nil || clientID <= 0 {
		return Bootstrap{}, &SabrError{Message: "SABR client ID must be positive"}
	}
	return BootstrapFromParams(pr, clientID, client.ClientVersion, audioFormat, poToken, client.UserAgent, RequestOrigin(client.ClientName), "", videoFormat, true)
}

// BootstrapFromParams constructs a validated SABR Bootstrap.
func BootstrapFromParams(
	pr *response.PlayerResponse,
	clientID int,
	clientVersion string,
	audioFormat response.Format,
	poToken string,
	requestUserAgent string,
	requestOrigin string,
	serverURLOverride string,
	videoFormat *response.Format,
	allowWebmVideo bool,
) (Bootstrap, error) {
	if clientID <= 0 {
		return Bootstrap{}, &SabrError{Message: "SABR client ID must be positive"}
	}
	if pr == nil || pr.StreamingData == nil {
		return Bootstrap{}, &SabrError{Message: "player response has no streamingData"}
	}
	streaming := pr.StreamingData
	serverURL := serverURLOverride
	if serverURL == "" {
		serverURL = streaming.ServerAbrStreamingURL
	}
	if serverURL == "" {
		return Bootstrap{}, &SabrError{Message: "player response has no serverAbrStreamingUrl"}
	}
	if _, err := RequireAllowedURL(serverURL); err != nil {
		return Bootstrap{}, err
	}
	ustreamerRaw := ""
	if pr.PlayerConfig != nil && pr.PlayerConfig.MediaCommonConfig != nil && pr.PlayerConfig.MediaCommonConfig.MediaUstreamerRequestConfig != nil {
		ustreamerRaw = pr.PlayerConfig.MediaCommonConfig.MediaUstreamerRequestConfig.VideoPlaybackUstreamerConfig
	}
	if ustreamerRaw == "" {
		return Bootstrap{}, &SabrError{Message: "player response has no videoPlaybackUstreamerConfig"}
	}
	discardVideo, ok := sabrDiscardVideoFormat(streaming)
	if !ok {
		return Bootstrap{}, &SabrError{Message: "player response has no SABR video format to discard"}
	}
	durationMs := parseDurationMs(audioFormat, pr)
	if durationMs <= 0 {
		return Bootstrap{}, &SabrError{Message: "player response has an invalid duration"}
	}
	audioFID := formatToID(audioFormat)
	discardFID := formatToID(discardVideo)
	if audioFID.LastModified <= 0 {
		return Bootstrap{}, &SabrError{Message: "SABR audio format has no last-modified identity"}
	}
	if discardFID.LastModified <= 0 {
		return Bootstrap{}, &SabrError{Message: "SABR video format has no last-modified identity"}
	}
	var selVideoFID *FormatID
	var selWidth, selHeight, selBitrate *int
	var selLen *int64
	var selMime string
	if videoFormat != nil {
		fid := formatToID(*videoFormat)
		if fid.LastModified <= 0 {
			return Bootstrap{}, &SabrError{Message: "selected SABR video format has no last-modified identity"}
		}
		selVideoFID = &fid
		selWidth = videoFormat.Width
		selHeight = videoFormat.Height
		selLen = videoFormat.ContentLength
		selMime = baseMime(videoFormat.MimeType)
		br := videoFormat.Bitrate
		selBitrate = &br
	}
	videoID := ""
	if pr.VideoDetails != nil {
		videoID = pr.VideoDetails.VideoID
	}
	if strings.TrimSpace(videoID) == "" {
		return Bootstrap{}, &SabrError{Message: "player response has no video ID"}
	}
	ustreamerBytes, err := decodeBase64URL(ustreamerRaw, "videoPlaybackUstreamerConfig", maxUstreamerConfigBytes)
	if err != nil {
		return Bootstrap{}, err
	}
	var poBytes []byte
	if strings.TrimSpace(poToken) != "" {
		poBytes, err = decodeBase64URL(poToken, "poToken", maxPoTokenBytes)
		if err != nil {
			return Bootstrap{}, err
		}
	}
	var variants []VideoVariant
	if videoFormat != nil {
		byHeight := make(map[int][]response.Format)
		for _, f := range streaming.AdaptiveFormats {
			if f.IsAudio() || f.Height == nil || *f.Height <= 0 {
				continue
			}
			if lm, err := strconv.ParseInt(f.LastModified, 10, 64); err != nil || lm <= 0 {
				continue
			}
			if !allowWebmVideo && strings.Contains(strings.ToLower(f.MimeType), "webm") {
				continue
			}
			byHeight[*f.Height] = append(byHeight[*f.Height], f)
		}
		for h, group := range byHeight {
			best := formatselect.SelectBestVideoFormat(group, false, h)
			if best == nil {
				continue
			}
			br := best.Bitrate
			if best.AverageBitrate != nil && *best.AverageBitrate > 0 {
				br = *best.AverageBitrate
			}
			variants = append(variants, VideoVariant{
				Format:             formatToID(*best),
				Width:              best.Width,
				Height:             h,
				Bitrate:            br,
				MimeType:           baseMime(best.MimeType),
				ContentLengthBytes: best.ContentLength,
			})
		}
		sort.Slice(variants, func(i, j int) bool { return variants[i].Height < variants[j].Height })
	}
	discardHeight := 144
	if discardVideo.Height != nil {
		discardHeight = *discardVideo.Height
	}
	trackID := ""
	if audioFormat.AudioTrack != nil {
		trackID = audioFormat.AudioTrack.ID
	}
	return Bootstrap{
		VideoID:                         videoID,
		ServerAbrStreamingURL:           serverURL,
		VideoPlaybackUstreamerConfig:    ustreamerBytes,
		ClientName:                      clientID,
		ClientVersion:                   clientVersion,
		AudioFormat:                     audioFID,
		DiscardVideoFormat:              discardFID,
		DiscardVideoHeight:              discardHeight,
		SelectedVideoFormat:             selVideoFID,
		SelectedVideoWidth:              selWidth,
		SelectedVideoHeight:             selHeight,
		SelectedVideoContentLengthBytes: selLen,
		SelectedVideoMimeType:           selMime,
		SelectedVideoBitrate:            selBitrate,
		DurationMs:                      durationMs,
		ContentLengthBytes:              audioFormat.ContentLength,
		MimeType:                        baseMime(audioFormat.MimeType),
		AudioTrackID:                    trackID,
		IsDRC:                           audioFormat.IsDRC,
		PoToken:                         poBytes,
		RequestUserAgent:                requestUserAgent,
		RequestOrigin:                   requestOrigin,
		VideoVariants:                   variants,
	}, nil
}

// HasBootstrapPrerequisites cheaply checks whether pr has enough data to build a Bootstrap.
func HasBootstrapPrerequisites(pr *response.PlayerResponse) bool {
	if pr == nil || pr.StreamingData == nil {
		return false
	}
	st := pr.StreamingData
	if strings.TrimSpace(st.ServerAbrStreamingURL) == "" {
		return false
	}
	if pr.PlayerConfig == nil || pr.PlayerConfig.MediaCommonConfig == nil ||
		pr.PlayerConfig.MediaCommonConfig.MediaUstreamerRequestConfig == nil ||
		strings.TrimSpace(pr.PlayerConfig.MediaCommonConfig.MediaUstreamerRequestConfig.VideoPlaybackUstreamerConfig) == "" {
		return false
	}
	if pr.VideoDetails == nil || strings.TrimSpace(pr.VideoDetails.VideoID) == "" {
		return false
	}
	if _, ok := sabrDiscardVideoFormat(st); !ok {
		return false
	}
	for _, f := range st.AdaptiveFormats {
		if IsAudioCandidate(pr, f) {
			return true
		}
	}
	return false
}

// IsAudioCandidate reports whether f has valid SABR audio identity and duration.
func IsAudioCandidate(pr *response.PlayerResponse, f response.Format) bool {
	if !f.IsAudio() || f.Itag <= 0 {
		return false
	}
	if lm, err := strconv.ParseInt(f.LastModified, 10, 64); err != nil || lm <= 0 {
		return false
	}
	return parseDurationMs(f, pr) > 0
}

func parseDurationMs(f response.Format, pr *response.PlayerResponse) int64 {
	if d, err := strconv.ParseInt(f.ApproxDurationMs, 10, 64); err == nil && d > 0 {
		return d
	}
	if pr != nil && pr.VideoDetails != nil {
		if sec, err := strconv.ParseInt(pr.VideoDetails.LengthSeconds, 10, 64); err == nil && sec > 0 {
			return sec * 1000
		}
	}
	return 0
}

func sabrDiscardVideoFormat(st *response.StreamingData) (response.Format, bool) {
	found := false
	var best response.Format
	for _, f := range st.AdaptiveFormats {
		if f.IsAudio() || f.Height == nil || *f.Height <= 0 {
			continue
		}
		if lm, err := strconv.ParseInt(f.LastModified, 10, 64); err != nil || lm <= 0 {
			continue
		}
		if !found || *f.Height < *best.Height || (*f.Height == *best.Height && f.Bitrate < best.Bitrate) {
			best = f
			found = true
		}
	}
	return best, found
}

func RequestOrigin(clientName string) string {
	switch clientName {
	case "WEB_REMIX":
		return "https://music.youtube.com"
	case "MWEB":
		return "https://m.youtube.com"
	case "WEB":
		return "https://www.youtube.com"
	default:
		return ""
	}
}

// RequireAllowedURL validates that raw is an HTTPS:443 googlevideo.com /videoplayback URL.
func RequireAllowedURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", &SabrError{Message: "invalid SABR streaming URL"}
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	isHost := host == "googlevideo.com" || strings.HasSuffix(host, ".googlevideo.com")
	if strings.ToLower(u.Scheme) != "https" || (port != "" && port != "443") || !isHost || u.EscapedPath() != "/videoplayback" || u.User != nil {
		return "", &SabrError{Message: "SABR streaming URL is not an HTTPS googlevideo endpoint"}
	}
	return raw, nil
}

func formatToID(f response.Format) FormatID {
	lm, _ := strconv.ParseInt(f.LastModified, 10, 64)
	return FormatID{Itag: f.Itag, LastModified: lm, Xtags: f.Xtags}
}

func baseMime(mime string) string {
	base, _, _ := strings.Cut(mime, ";")
	return strings.TrimSpace(base)
}

func decodeBase64URL(value, fieldName string, maxDecodedBytes int) ([]byte, error) {
	maxEnc := ((maxDecodedBytes + 2) / 3) * 4
	if len(value) > maxEnc {
		return nil, &SabrError{Message: "player response " + fieldName + " exceeded the size limit"}
	}
	std := strings.NewReplacer("-", "+", "_", "/").Replace(value)
	if rem := len(std) % 4; rem != 0 {
		std += strings.Repeat("=", 4-rem)
	}
	decoded, err := base64.StdEncoding.DecodeString(std)
	if err != nil {
		return nil, &SabrError{Message: "player response has an invalid " + fieldName}
	}
	if len(decoded) > maxDecodedBytes {
		return nil, &SabrError{Message: "player response " + fieldName + " exceeded the size limit"}
	}
	return decoded, nil
}
