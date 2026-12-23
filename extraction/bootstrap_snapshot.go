package extraction

import (
	"encoding/json"
	"regexp"

	"github.com/miukyo/innertubex/cipher"
	"github.com/miukyo/innertubex/models"
)

const (
	bootstrapSnapshotVersion   = 1
	maxBootstrapSnapshotLength = 4 * 1024
)

var clientVersionRegex = regexp.MustCompile(`^[0-9][0-9.]{0,31}$`)

// playerBootstrapSnapshot persists only public signed-out watch metadata.
type playerBootstrapSnapshot struct {
	Version            int    `json:"version"`
	PlayerURL          string `json:"playerUrl"`
	SignatureTimestamp *int   `json:"signatureTimestamp,omitempty"`
	ClientVersion      string `json:"clientVersion,omitempty"`
	HL                 string `json:"hl"`
	GL                 string `json:"gl"`
	SavedAtMs          int64  `json:"savedAtMs"`
}

func snapshotFromConfig(cfg PlayerConfig, locale models.YouTubeLocale, nowMs int64) *playerBootstrapSnapshot {
	if cfg.PlayerURL == "" {
		return nil
	}
	return &playerBootstrapSnapshot{
		Version:            bootstrapSnapshotVersion,
		PlayerURL:          cfg.PlayerURL,
		SignatureTimestamp: cfg.SignatureTimestamp,
		ClientVersion:      cfg.ClientVersion,
		HL:                 locale.HL,
		GL:                 locale.GL,
		SavedAtMs:          nowMs,
	}
}

func (s *playerBootstrapSnapshot) encode() string {
	b, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return string(b)
}

func decodeBootstrapSnapshot(raw string) *playerBootstrapSnapshot {
	if raw == "" || len(raw) > maxBootstrapSnapshotLength {
		return nil
	}
	var s playerBootstrapSnapshot
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil
	}
	return &s
}

func (s *playerBootstrapSnapshot) toPlayerConfig(locale models.YouTubeLocale, nowMs, maxAgeMs int64) *PlayerConfig {
	if s == nil || s.Version != bootstrapSnapshotVersion || s.HL != locale.HL || s.GL != locale.GL {
		return nil
	}
	if s.SavedAtMs > nowMs || nowMs-s.SavedAtMs > maxAgeMs {
		return nil
	}
	if s.SignatureTimestamp != nil && *s.SignatureTimestamp <= 0 {
		return nil
	}
	if s.ClientVersion != "" && !clientVersionRegex.MatchString(s.ClientVersion) {
		return nil
	}
	if _, err := cipher.ValidatedPlayerScriptURL(s.PlayerURL); err != nil {
		return nil
	}
	return &PlayerConfig{
		PlayerURL:          s.PlayerURL,
		SignatureTimestamp: s.SignatureTimestamp,
		ClientVersion:      s.ClientVersion,
	}
}
