package cipher

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	SupportedSchemaVersion = 1
	maxConfigBytes         = 4 * 1024 * 1024
	maxConfigDepth         = 16
	maxConfigTokens        = 16 * 1024
)

var (
	sigRe              = regexp.MustCompile(`^[A-Za-z0-9$_]{1,8}\(\d+,\d+,INPUT\)$`)
	nClassRe           = regexp.MustCompile(`^[A-Za-z0-9$_]{1,8}$`)
	hashRe             = regexp.MustCompile(`^[a-f0-9]{8}$`)
	playerVariantPath  = regexp.MustCompile(`/s/player/[a-f0-9]{8}/[^/]+\.vflset/`)
	playerHashPatterns = []*regexp.Regexp{
		regexp.MustCompile(`/player/([a-f0-9]{8})/`),
		regexp.MustCompile(`player_ias\.vflset/[^/]+/([a-f0-9]{8})/`),
		regexp.MustCompile(`/s/player/([a-f0-9]{8})/`),
	}
)

// HardcodedPlayerConfig describes Faraday landmarks for one player build.
type HardcodedPlayerConfig struct {
	SignatureExpression string
	NClass              string
	SignatureTimestamp  int
}

// ParseResult holds either parsed player configs or a rejection reason.
type ParseResult struct {
	Configs        map[string]HardcodedPlayerConfig
	SkippedEntries []string
	FailureReason  string
}

func (r ParseResult) OK() bool { return r.FailureReason == "" }

// ParseRemotePlayerConfig validates size, depth, token count, schema version,
// entry regexes, and duplicate hash/alias invariants before accepting configs.
func ParseRemotePlayerConfig(jsonText string) ParseResult {
	if !withinJSONLimits(jsonText) {
		return ParseResult{FailureReason: "config JSON exceeded supported limits"}
	}
	dec := json.NewDecoder(bytes.NewBufferString(jsonText))
	dec.UseNumber()
	var root map[string]json.RawMessage
	if err := dec.Decode(&root); err != nil || root == nil {
		return ParseResult{FailureReason: "malformed JSON"}
	}
	rawSchema, ok := root["schemaVersion"]
	if !ok {
		return ParseResult{FailureReason: "schemaVersion missing or not an int"}
	}
	schemaVersion, ok := parseStrictInt(rawSchema)
	if !ok {
		return ParseResult{FailureReason: "schemaVersion missing or not an int"}
	}
	if schemaVersion <= 0 {
		return ParseResult{FailureReason: "schemaVersion must be positive"}
	}
	if schemaVersion > SupportedSchemaVersion {
		return ParseResult{FailureReason: fmt.Sprintf("unsupported schemaVersion %d (supported: %d)", schemaVersion, SupportedSchemaVersion)}
	}
	rawPlayers, ok := root["players"]
	if !ok {
		return ParseResult{FailureReason: "players missing or not an object"}
	}
	var players map[string]json.RawMessage
	if err := json.Unmarshal(rawPlayers, &players); err != nil || players == nil {
		return ParseResult{FailureReason: "players missing or not an object"}
	}
	configs := make(map[string]HardcodedPlayerConfig)
	var skipped []string
	for hash, entryRaw := range players {
		cfg, aliases, valid := parseEntry(hash, entryRaw)
		if !valid {
			skipped = append(skipped, hash)
			continue
		}
		keys := make([]string, 0, 1+len(aliases))
		keys = append(keys, hash)
		keys = append(keys, aliases...)
		seenLocal := make(map[string]struct{}, len(keys))
		for _, k := range keys {
			if _, exists := configs[k]; exists {
				return ParseResult{FailureReason: fmt.Sprintf("duplicate hash/alias '%s' (entry %s)", k, hash)}
			}
			if _, dup := seenLocal[k]; dup {
				return ParseResult{FailureReason: fmt.Sprintf("duplicate hash/alias '%s' (entry %s)", k, hash)}
			}
			seenLocal[k] = struct{}{}
		}
		for _, k := range keys {
			configs[k] = cfg
		}
	}
	return ParseResult{Configs: configs, SkippedEntries: skipped}
}

func parseStrictInt(raw json.RawMessage) (int, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed[0] == '"' {
		return 0, false
	}
	v, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, false
	}
	return v, true
}

func parseStrictString(raw json.RawMessage) (string, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) < 2 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal([]byte(trimmed), &s); err != nil {
		return "", false
	}
	return s, true
}

func parseEntry(hash string, raw json.RawMessage) (HardcodedPlayerConfig, []string, bool) {
	if !hashRe.MatchString(hash) {
		return HardcodedPlayerConfig{}, nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return HardcodedPlayerConfig{}, nil, false
	}
	sig, ok := parseStrictString(obj["sig"])
	if !ok || !sigRe.MatchString(sig) {
		return HardcodedPlayerConfig{}, nil, false
	}
	nClass, ok := parseStrictString(obj["nClass"])
	if !ok || !nClassRe.MatchString(nClass) {
		return HardcodedPlayerConfig{}, nil, false
	}
	sts, ok := parseStrictInt(obj["sts"])
	if !ok || sts <= 0 {
		return HardcodedPlayerConfig{}, nil, false
	}
	var aliases []string
	if rawAliases, present := obj["aliases"]; present {
		var arr []json.RawMessage
		if err := json.Unmarshal(rawAliases, &arr); err != nil || arr == nil {
			return HardcodedPlayerConfig{}, nil, false
		}
		aliases = make([]string, 0, len(arr))
		for _, el := range arr {
			alias, ok := parseStrictString(el)
			if !ok || !hashRe.MatchString(alias) {
				return HardcodedPlayerConfig{}, nil, false
			}
			aliases = append(aliases, alias)
		}
	}
	return HardcodedPlayerConfig{
		SignatureExpression: sig,
		NClass:              nClass,
		SignatureTimestamp:  sts,
	}, aliases, true
}

// ParseLegacySignatureTimestamp parses a legacy per-player Faraday JSON config.
func ParseLegacySignatureTimestamp(jsonText, expectedPlayerHash string) (int, bool) {
	if !withinJSONLimits(jsonText) {
		return 0, false
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(jsonText), &root); err != nil || root == nil {
		return 0, false
	}
	if ph, ok := root["playerHash"].(string); ok && ph != expectedPlayerHash {
		return 0, false
	}
	player, _ := root["player"].(map[string]any)
	for _, src := range []map[string]any{root, player} {
		if src == nil {
			continue
		}
		for _, k := range []string{"signatureTimestamp", "sts"} {
			if n, ok := positiveIntAny(src[k]); ok {
				return n, true
			}
		}
	}
	return 0, false
}

func positiveIntAny(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		n := int(x)
		if float64(n) == x && n > 0 {
			return n, true
		}
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		if err == nil && n > 0 {
			return n, true
		}
	}
	return 0, false
}

// withinJSONLimits scans UTF-8 bytes, nesting depth, and token count before decoding.
func withinJSONLimits(text string) bool {
	if len(text) > maxConfigBytes {
		return false
	}
	depth := 0
	tokens := 0
	inString := false
	escaped := false
	inPrimitive := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			tokens++
			inString = true
			inPrimitive = false
		case '{', '[':
			tokens++
			depth++
			inPrimitive = false
			if depth > maxConfigDepth {
				return false
			}
		case '}', ']':
			depth--
			inPrimitive = false
		case ',', ':', ' ', '\t', '\r', '\n':
			inPrimitive = false
		default:
			if !inPrimitive {
				tokens++
			}
			inPrimitive = true
		}
		if tokens > maxConfigTokens {
			return false
		}
	}
	return true
}

// ExtractPlayerHash extracts the 8-hex player build hash from a YouTube player URL.
func ExtractPlayerHash(playerURL string) string {
	for _, pat := range playerHashPatterns {
		if m := pat.FindStringSubmatch(playerURL); len(m) == 2 {
			return m[1]
		}
	}
	return ""
}

// FaradayCipherPlayerURL returns the canonical en_GB player_ias URL for a player build.
func FaradayCipherPlayerURL(playerURL string) string {
	hash := ExtractPlayerHash(playerURL)
	if hash == "" {
		return ""
	}
	return "https://www.youtube.com/s/player/" + hash + "/player_ias.vflset/en_GB/base.js"
}

// CanonicalPlayerURL maps locale/es6/embed/TV variants to player_ias en_GB.
func CanonicalPlayerURL(playerURL string) string {
	if playerVariantPath.MatchString(playerURL) {
		if canon := FaradayCipherPlayerURL(playerURL); canon != "" {
			return canon
		}
	}
	return playerURL
}
