package extraction

import (
	"github.com/miukyo/innertubex/internal/formatselect"
	"github.com/miukyo/innertubex/models/response"
)

// SelectBestAudioFormat selects the best matching audio format from formats.
func SelectBestAudioFormat(formats []response.Format, quality AudioQuality, requireURL bool) *response.Format {
	return formatselect.SelectBestAudioFormat(formats, quality, requireURL)
}

// SelectBestVideoFormat selects the best matching video format up to maxHeight.
func SelectBestVideoFormat(formats []response.Format, requireURL bool, maxHeight int) *response.Format {
	return formatselect.SelectBestVideoFormat(formats, requireURL, maxHeight)
}
