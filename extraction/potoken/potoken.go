package potoken

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	webPageLimit     = 4 * 1024 * 1024
	identifierLimit  = 1024
	jsonFieldLimit   = 256
	attestationLimit = 4 * 1024 * 1024
	interpreterLimit = 8 * 1024 * 1024
	integrityLimit   = 1024 * 1024
	decodedLimit     = 64 * 1024
	listCountLimit   = 64 * 1024
)

var (
	ytConfigSetRegex    = regexp.MustCompile(`ytcfg\s*\.\s*set`)
	ytAtNRegex          = regexp.MustCompile(`window\s*\.\s*ytAtN`)
	challengeKeyRegex   = regexp.MustCompile(`(?:["']R["']|\bR)\s*:`)
	ytAtRRegex          = regexp.MustCompile(`window\s*\.\s*ytAtR`)
	googleJSPathRegex   = regexp.MustCompile(`^/js/th/[A-Za-z0-9_-]{20,256}\.js$`)
	trustedInterpHosts  = map[string]struct{}{"www.google.com": {}, "www.gstatic.com": {}}
)

// PoTokenError represents a controlled failure while parsing or preparing a
// page-bound PO token request.
type PoTokenError struct {
	Message string
}

func (e *PoTokenError) Error() string { return e.Message }

// WebPageAttestationContext holds sensitive BotGuard page data.
// String() intentionally omits both fields.
type WebPageAttestationContext struct {
	Challenge string
	EventID   string
}

func (c WebPageAttestationContext) String() string {
	return fmt.Sprintf("WebPageAttestationContext(challenge=%d chars, eventId=%d chars)", len(c.Challenge), len(c.EventID))
}

// IntegrityTokenData holds sensitive integrity token JS and its server lifetime.
// String() intentionally omits TokenJavaScript.
type IntegrityTokenData struct {
	TokenJavaScript string
	LifetimeSeconds int64
}

func (d IntegrityTokenData) String() string {
	return fmt.Sprintf("IntegrityTokenData(tokenJavaScript=%d chars, lifetimeSeconds=%d)", len(d.TokenJavaScript), d.LifetimeSeconds)
}

func requireSize(val string, limit int, name string) error {
	if len(val) > limit {
		return &PoTokenError{Message: name + " exceeds its size limit"}
	}
	return nil
}

func requireFieldCount(obj map[string]json.RawMessage) error {
	if len(obj) > jsonFieldLimit {
		return &PoTokenError{Message: "JSON object has too many fields"}
	}
	return nil
}

// ExtractWebPageAttestationContext returns the paired page challenge and event ID,
// or nil, nil when the page is not usable.
func ExtractWebPageAttestationContext(webPage string) (*WebPageAttestationContext, error) {
	if err := requireSize(webPage, webPageLimit, "web page"); err != nil {
		return nil, err
	}
	challenge, err := ExtractWebPageAttestationChallenge(webPage)
	if err != nil || challenge == "" {
		return nil, err
	}
	eventID := extractYtConfigEventID(webPage)
	if eventID == "" {
		return nil, nil
	}
	return &WebPageAttestationContext{Challenge: challenge, EventID: eventID}, nil
}

// ParseWebPageAttestationContext returns the paired context or a PoTokenError.
func ParseWebPageAttestationContext(webPage string) (*WebPageAttestationContext, error) {
	ctx, err := ExtractWebPageAttestationContext(webPage)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, &PoTokenError{Message: "web page has no paired BotGuard challenge and event ID"}
	}
	return ctx, nil
}

// ExtractWebPageAttestationChallenge returns the BotGuard challenge or empty string.
func ExtractWebPageAttestationChallenge(webPage string) (string, error) {
	if err := requireSize(webPage, webPageLimit, "web page"); err != nil {
		return "", err
	}
	if ch := extractYtAtN(webPage); ch != "" {
		return ch, nil
	}
	if raw := extractYtAtR(webPage); raw != "" {
		return validatedChallenge(raw), nil
	}
	return "", nil
}

func validatedChallenge(rawChallengeData string) string {
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(rawChallengeData), &root); err != nil || root == nil {
		return ""
	}
	if err := requireFieldCount(root); err != nil {
		return ""
	}
	bg, ok := root["bgChallenge"]
	if !ok || len(bg) == 0 {
		return ""
	}
	wrapped := map[string]json.RawMessage{"bgChallenge": bg}
	b, err := json.Marshal(wrapped)
	if err != nil {
		return ""
	}
	return string(b)
}

func extractYtConfigEventID(webPage string) string {
	pos := 0
	for pos < len(webPage) {
		loc := ytConfigSetRegex.FindStringIndex(webPage[pos:])
		if loc == nil {
			break
		}
		openIdx := strings.IndexByte(webPage[pos+loc[1]:], '(')
		if openIdx < 0 {
			break
		}
		val, end := extractJSObject(webPage, pos+loc[1]+openIdx+1)
		pos = end
		if val == "" {
			continue
		}
		var cfg map[string]json.RawMessage
		if err := json.Unmarshal([]byte(val), &cfg); err != nil || cfg == nil {
			continue
		}
		if err := requireFieldCount(cfg); err != nil {
			continue
		}
		if rawEv, ok := cfg["EVENT_ID"]; ok {
			var ev string
			if err := json.Unmarshal(rawEv, &ev); err == nil && strings.TrimSpace(ev) != "" && len(ev) <= identifierLimit {
				return ev
			}
		}
	}
	return ""
}

func extractYtAtN(webPage string) string {
	pos := 0
	for pos < len(webPage) {
		loc := ytAtNRegex.FindStringIndex(webPage[pos:])
		if loc == nil {
			break
		}
		val, end := extractYtAtNCall(webPage, pos+loc[1])
		if val != "" {
			if ch := validatedChallenge(val); ch != "" {
				return ch
			}
		}
		if end <= pos {
			break
		}
		pos = end
	}
	return ""
}

func extractYtAtNCall(webPage string, callEnd int) (string, int) {
	openRel := strings.IndexByte(webPage[callEnd:], '(')
	if openRel < 0 {
		return "", len(webPage)
	}
	pos := callEnd + openRel + 1
	var quote byte
	escaped := false
	for pos < len(webPage) {
		c := webPage[pos]
		if quote != 0 {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
		} else {
			if c == '\'' || c == '"' {
				quote = c
			} else if c == '{' {
				break
			} else if c == ')' {
				return "", pos + 1
			}
		}
		pos++
	}
	if pos >= len(webPage) {
		return "", len(webPage)
	}
	obj, end := extractJSObject(webPage, pos)
	if obj == "" {
		return "", end
	}
	return extractYtAtNRawChallenge(obj), end
}

func extractJSObject(src string, start int) (string, int) {
	pos := start
	for pos < len(src) && unicode.IsSpace(rune(src[pos])) {
		pos++
	}
	if pos >= len(src) || src[pos] != '{' {
		return "", pos
	}
	objStart := pos
	depth := 0
	var quote byte
	escaped := false
	for pos < len(src) {
		c := src[pos]
		pos++
		if quote != 0 {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[objStart:pos], pos
			}
		}
	}
	return "", len(src)
}

func extractYtAtNRawChallenge(wrapper string) string {
	loc := challengeKeyRegex.FindStringIndex(wrapper)
	if loc == nil {
		return ""
	}
	pos := loc[1]
	for pos < len(wrapper) && unicode.IsSpace(rune(wrapper[pos])) {
		pos++
	}
	if pos >= len(wrapper) {
		return ""
	}
	switch wrapper[pos] {
	case '\'', '"':
		s, _ := decodeJSString(wrapper, pos)
		return s
	case '{':
		obj, _ := extractJSObject(wrapper, pos)
		return obj
	default:
		return ""
	}
}

func extractYtAtR(webPage string) string {
	loc := ytAtRRegex.FindStringIndex(webPage)
	if loc == nil {
		return ""
	}
	eqRel := strings.IndexByte(webPage[loc[1]:], '=')
	if eqRel < 0 {
		return ""
	}
	pos := loc[1] + eqRel + 1
	for pos < len(webPage) && unicode.IsSpace(rune(webPage[pos])) {
		pos++
	}
	s, _ := decodeJSString(webPage, pos)
	return s
}

func decodeJSString(src string, start int) (string, bool) {
	pos := start
	if pos >= len(src) || (src[pos] != '\'' && src[pos] != '"') {
		return "", false
	}
	quote := src[pos]
	pos++
	var b strings.Builder
	for pos < len(src) {
		c := src[pos]
		pos++
		if c == quote {
			return b.String(), true
		}
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		if pos >= len(src) {
			return "", false
		}
		esc := src[pos]
		pos++
		switch esc {
		case '\'', '"', '\\', '/':
			b.WriteByte(esc)
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'u', 'x':
			digits := 2
			if esc == 'u' {
				digits = 4
			}
			if pos+digits > len(src) {
				return "", false
			}
			cp, err := strconv.ParseUint(src[pos:pos+digits], 16, 32)
			if err != nil {
				return "", false
			}
			b.WriteRune(rune(cp))
			pos += digits
		case '\n':
		default:
			b.WriteByte(esc)
		}
	}
	return "", false
}

// ParseAttestationInterpreterURL extracts and validates the BotGuard interpreter URL.
func ParseAttestationInterpreterURL(rawAttestation string) (string, error) {
	if err := requireSize(rawAttestation, attestationLimit, "attestation response"); err != nil {
		return "", err
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(rawAttestation), &root); err != nil || root == nil {
		return "", &PoTokenError{Message: "invalid BotGuard attestation response"}
	}
	if err := requireFieldCount(root); err != nil {
		return "", err
	}
	rawCh, ok := root["bgChallenge"]
	if !ok {
		return "", &PoTokenError{Message: "attestation response has no BotGuard challenge"}
	}
	var ch map[string]json.RawMessage
	if err := json.Unmarshal(rawCh, &ch); err != nil || ch == nil {
		return "", &PoTokenError{Message: "invalid BotGuard attestation response"}
	}
	if err := requireFieldCount(ch); err != nil {
		return "", err
	}
	return attestationInterpreterURL(ch)
}

func attestationInterpreterURL(ch map[string]json.RawMessage) (string, error) {
	rawURLObj, ok := ch["interpreterUrl"]
	if !ok {
		return "", &PoTokenError{Message: "attestation response has no BotGuard interpreter URL"}
	}
	var urlObj map[string]json.RawMessage
	if err := json.Unmarshal(rawURLObj, &urlObj); err != nil || urlObj == nil {
		return "", &PoTokenError{Message: "invalid BotGuard attestation response"}
	}
	if err := requireFieldCount(urlObj); err != nil {
		return "", err
	}
	rawVal, ok := urlObj["privateDoNotAccessOrElseTrustedResourceUrlWrappedValue"]
	if !ok {
		return "", &PoTokenError{Message: "attestation response has no BotGuard interpreter URL"}
	}
	var val string
	if err := json.Unmarshal(rawVal, &val); err != nil {
		return "", &PoTokenError{Message: "invalid BotGuard attestation response"}
	}
	if err := requireSize(val, interpreterLimit, "interpreter URL"); err != nil {
		return "", err
	}
	if _, err := RequireTrustedAttestationInterpreterURL(val); err != nil {
		return "", err
	}
	return val, nil
}

// RequireTrustedAttestationInterpreterURL validates that value is an approved
// Google HTTPS:443 BotGuard interpreter URL without userinfo or dot-segments.
func RequireTrustedAttestationInterpreterURL(value string) (string, error) {
	if err := requireSize(value, 2048, "interpreter URL"); err != nil {
		return "", err
	}
	raw := value
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", &PoTokenError{Message: "BotGuard returned an invalid interpreter URL"}
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	p := u.EscapedPath()
	_, okHost := trustedInterpHosts[host]
	isPath := p == "/botguard.js" || (host == "www.google.com" && googleJSPathRegex.MatchString(p))
	for _, seg := range strings.Split(p, "/") {
		dec, dErr := url.PathUnescape(seg)
		if dErr != nil || dec == "." || dec == ".." {
			isPath = false
			break
		}
	}
	if strings.ToLower(u.Scheme) != "https" || (port != "" && port != "443") || !okHost || u.User != nil || !isPath {
		return "", &PoTokenError{Message: "BotGuard returned an untrusted interpreter URL"}
	}
	return u.String(), nil
}

// ParseAttestationChallengeData packages the BotGuard challenge + interpreter JS.
func ParseAttestationChallengeData(rawAttestation, interpreterJS string) (string, error) {
	if err := requireSize(rawAttestation, attestationLimit, "attestation response"); err != nil {
		return "", err
	}
	if err := requireSize(interpreterJS, interpreterLimit, "interpreter"); err != nil {
		return "", err
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(rawAttestation), &root); err != nil || root == nil {
		return "", &PoTokenError{Message: "invalid BotGuard attestation response"}
	}
	if err := requireFieldCount(root); err != nil {
		return "", err
	}
	rawCh, ok := root["bgChallenge"]
	if !ok {
		return "", &PoTokenError{Message: "attestation response has no BotGuard challenge"}
	}
	var ch map[string]json.RawMessage
	if err := json.Unmarshal(rawCh, &ch); err != nil || ch == nil {
		return "", &PoTokenError{Message: "invalid BotGuard attestation response"}
	}
	if err := requireFieldCount(ch); err != nil {
		return "", err
	}
	interpURL, err := attestationInterpreterURL(ch)
	if err != nil {
		return "", err
	}
	hashVal, ok := ch["interpreterHash"]
	if !ok {
		return "", &PoTokenError{Message: "challenge is missing interpreter hash"}
	}
	progVal, ok := ch["program"]
	if !ok {
		return "", &PoTokenError{Message: "challenge is missing program"}
	}
	globVal, ok := ch["globalName"]
	if !ok {
		return "", &PoTokenError{Message: "challenge is missing global name"}
	}
	result := map[string]any{
		"interpreterJavascript": map[string]string{
			"privateDoNotAccessOrElseSafeScriptWrappedValue":       interpreterJS,
			"privateDoNotAccessOrElseTrustedResourceUrlWrappedValue": interpURL,
		},
		"interpreterHash": hashVal,
		"program":         progVal,
		"globalName":      globVal,
	}
	b, err := json.Marshal(result)
	if err != nil {
		return "", &PoTokenError{Message: "invalid BotGuard attestation response"}
	}
	return string(b), nil
}

// ParseIntegrityTokenData decodes a BotGuard integrity token JSON array.
func ParseIntegrityTokenData(raw string) (*IntegrityTokenData, error) {
	if err := requireSize(raw, integrityLimit, "integrity response"); err != nil {
		return nil, err
	}
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &arr); err != nil || len(arr) < 2 || len(arr) > 3 {
		return nil, &PoTokenError{Message: "invalid BotGuard integrity response"}
	}
	var b64 string
	if err := json.Unmarshal(arr[0], &b64); err != nil {
		return nil, &PoTokenError{Message: "invalid BotGuard integrity response"}
	}
	var lifetime int64
	if err := json.Unmarshal(arr[1], &lifetime); err != nil {
		return nil, &PoTokenError{Message: "invalid BotGuard integrity response"}
	}
	u8, err := base64ToU8(b64)
	if err != nil {
		return nil, err
	}
	return &IntegrityTokenData{TokenJavaScript: u8, LifetimeSeconds: lifetime}, nil
}

// StringToU8 encodes a bounded identifier as a JavaScript Uint8Array literal.
func StringToU8(identifier string) (string, error) {
	if err := requireSize(identifier, 1024, "identifier"); err != nil {
		return "", err
	}
	return newUint8Array([]byte(identifier)), nil
}

// U8ToBase64 encodes a comma-separated byte list into URL-safe base64.
func U8ToBase64(poToken string) (string, error) {
	if err := requireSize(poToken, decodedLimit, "token byte list"); err != nil {
		return "", err
	}
	parts := strings.Split(poToken, ",")
	if len(parts) > listCountLimit {
		return "", &PoTokenError{Message: "invalid BotGuard token byte list"}
	}
	out := make([]byte, len(parts))
	for i, p := range parts {
		if len(p) == 0 || len(p) > 3 {
			return "", &PoTokenError{Message: "invalid BotGuard token byte list"}
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 {
			return "", &PoTokenError{Message: "BotGuard token byte is out of range"}
		}
		out[i] = byte(n)
	}
	return base64.URLEncoding.EncodeToString(out), nil
}

func base64ToU8(b64 string) (string, error) {
	if err := requireSize(b64, decodedLimit, "integrity token"); err != nil {
		return "", err
	}
	norm := strings.NewReplacer("+", "-", "/", "_", ".", "=").Replace(b64)
	if len(norm)%4 == 1 || strings.Contains(strings.TrimRight(norm, "="), "=") {
		return "", &PoTokenError{Message: "cannot decode BotGuard base64 payload"}
	}
	if rem := len(norm) % 4; rem != 0 {
		norm += strings.Repeat("=", 4-rem)
	}
	raw, err := base64.URLEncoding.DecodeString(norm)
	if err != nil {
		return "", &PoTokenError{Message: "cannot decode BotGuard base64 payload"}
	}
	if len(raw) > decodedLimit {
		return "", &PoTokenError{Message: "BotGuard integrity token is too large"}
	}
	return newUint8Array(raw), nil
}

func newUint8Array(contents []byte) string {
	var b strings.Builder
	b.WriteString("new Uint8Array([")
	for i, c := range contents {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(int(c)))
	}
	b.WriteString("])")
	return b.String()
}
