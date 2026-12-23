package extraction

import (
	"encoding/json"
	"strings"
	"unicode"
)

type playerJSONInspection int

const (
	playerJSONClean playerJSONInspection = iota
	playerJSONDRMDetected
	playerJSONUnbounded
)

const (
	scannerMaxDepth   = 64
	scannerMaxEntries = 65_536
)

var knownDRMKeys = []string{
	"contentprotection",
	"contentprotectionids",
	"drmfamilies",
	"drmfamily",
	"drmparameters",
	"drmparams",
	"drmtracktype",
	"fairplay",
	"licenseinfo",
	"licenseinfos",
	"licenseurl",
	"playready",
	"widevine",
}

type jsonScanner struct {
	payload   string
	pos       int
	depth     int
	entries   int
	unbounded bool
	malformed bool
}

type drmEntry struct {
	key    string
	truthy bool
}

func inspectPlayerJSON(payload string) playerJSONInspection {
	s := &jsonScanner{payload: payload}
	s.skipWS()
	var drm bool
	if s.pos >= len(s.payload) {
		s.malformed = true
	} else if s.payload[s.pos] == '{' {
		drm = s.scanRootObject()
	} else {
		s.scanIgnoredValue()
	}
	if !s.unbounded && !s.malformed {
		s.skipWS()
		if s.pos < len(s.payload) {
			s.malformed = true
		}
	}
	if s.unbounded {
		return playerJSONUnbounded
	}
	if s.malformed {
		if hasBoundedRawStructure(payload) {
			return playerJSONClean
		}
		return playerJSONUnbounded
	}
	if drm {
		return playerJSONDRMDetected
	}
	return playerJSONClean
}

func (s *jsonScanner) scanRootObject() bool {
	if !s.enterContainer('{') {
		return false
	}
	if s.payload[s.pos] == '}' {
		s.pos++
		s.depth--
		return false
	}
	streamingDRM := false
	for {
		ks, ke, esc := s.readObjectKey()
		if s.malformed || s.unbounded {
			return false
		}
		isSD := s.keyEqualsExact(ks, ke, esc, "streamingData")
		s.skipWS()
		if s.pos >= len(s.payload) {
			s.malformed = true
			return false
		}
		if isSD {
			if s.payload[s.pos] == '{' {
				streamingDRM = s.scanStreamingDataObject()
			} else {
				s.scanIgnoredValue()
			}
		} else {
			s.scanIgnoredValue()
		}
		if s.unbounded || s.malformed {
			return false
		}
		if !s.advanceObjSep() {
			return streamingDRM
		}
	}
}

func (s *jsonScanner) scanStreamingDataObject() bool {
	if !s.enterContainer('{') {
		return false
	}
	if s.payload[s.pos] == '}' {
		s.pos++
		s.depth--
		return false
	}
	var markers []drmEntry
	formatsDRM := false
	adaptiveDRM := false
	for {
		ks, ke, esc := s.readObjectKey()
		if s.malformed || s.unbounded {
			return false
		}
		s.skipWS()
		if s.pos >= len(s.payload) {
			s.malformed = true
			return false
		}
		switch {
		case s.keyEqualsExact(ks, ke, esc, "formats"):
			if s.payload[s.pos] == '[' {
				formatsDRM = s.scanFormatArray()
			} else {
				s.scanIgnoredValue()
			}
		case s.keyEqualsExact(ks, ke, esc, "adaptiveFormats"):
			if s.payload[s.pos] == '[' {
				adaptiveDRM = s.scanFormatArray()
			} else {
				s.scanIgnoredValue()
			}
		case s.matchesKnownDRMKey(ks, ke, esc):
			exact, ok := s.extractExactKey(ks, ke, esc)
			if !ok {
				return false
			}
			truthy := s.scanDRMValue()
			if s.unbounded || s.malformed {
				return false
			}
			markers = putDRMMarker(markers, exact, truthy)
		default:
			s.scanIgnoredValue()
		}
		if s.unbounded || s.malformed {
			return false
		}
		if !s.advanceObjSep() {
			return markersHaveDRM(markers) || formatsDRM || adaptiveDRM
		}
	}
}

func (s *jsonScanner) scanFormatArray() bool {
	if !s.enterContainer('[') {
		return false
	}
	if s.payload[s.pos] == ']' {
		s.pos++
		s.depth--
		return false
	}
	anyDRM := false
	for {
		s.skipWS()
		if s.pos >= len(s.payload) {
			s.malformed = true
			return false
		}
		if s.payload[s.pos] == '{' {
			if s.scanFormatObject() {
				anyDRM = true
			}
		} else {
			s.scanIgnoredValue()
		}
		if s.unbounded || s.malformed {
			return false
		}
		if !s.advanceArrSep() {
			return anyDRM
		}
	}
}

func (s *jsonScanner) scanFormatObject() bool {
	if !s.enterContainer('{') {
		return false
	}
	if s.payload[s.pos] == '}' {
		s.pos++
		s.depth--
		return false
	}
	var markers []drmEntry
	for {
		ks, ke, esc := s.readObjectKey()
		if s.malformed || s.unbounded {
			return false
		}
		s.skipWS()
		if s.pos >= len(s.payload) {
			s.malformed = true
			return false
		}
		if s.matchesKnownDRMKey(ks, ke, esc) {
			exact, ok := s.extractExactKey(ks, ke, esc)
			if !ok {
				return false
			}
			truthy := s.scanDRMValue()
			if s.unbounded || s.malformed {
				return false
			}
			markers = putDRMMarker(markers, exact, truthy)
		} else {
			s.scanIgnoredValue()
		}
		if s.unbounded || s.malformed {
			return false
		}
		if !s.advanceObjSep() {
			return markersHaveDRM(markers)
		}
	}
}

func putDRMMarker(markers []drmEntry, key string, truthy bool) []drmEntry {
	for i := range markers {
		if markers[i].key == key {
			markers[i].truthy = truthy
			return markers
		}
	}
	return append(markers, drmEntry{key: key, truthy: truthy})
}

func markersHaveDRM(markers []drmEntry) bool {
	if len(markers) == 0 {
		return false
	}
	for _, known := range knownDRMKeys {
		for _, m := range markers {
			if strings.EqualFold(m.key, known) {
				if m.truthy {
					return true
				}
				break
			}
		}
	}
	return false
}

func (s *jsonScanner) scanDRMValue() bool {
	s.skipWS()
	if s.pos >= len(s.payload) {
		s.malformed = true
		return false
	}
	switch s.payload[s.pos] {
	case '{':
		if !s.enterContainer('{') {
			return false
		}
		if s.payload[s.pos] == '}' {
			s.pos++
			s.depth--
			return false
		}
		for {
			s.readObjectKey()
			if s.malformed || s.unbounded {
				return false
			}
			s.scanIgnoredValue()
			if s.unbounded || s.malformed {
				return false
			}
			if !s.advanceObjSep() {
				return true
			}
		}
	case '[':
		if !s.enterContainer('[') {
			return false
		}
		if s.payload[s.pos] == ']' {
			s.pos++
			s.depth--
			return false
		}
		anyTruthy := false
		for {
			s.skipWS()
			if s.pos >= len(s.payload) {
				s.malformed = true
				return false
			}
			switch s.payload[s.pos] {
			case '{', '[':
				anyTruthy = true
				s.scanIgnoredValue()
			case '"':
				if s.scanStringValue(true) {
					anyTruthy = true
				}
			default:
				if s.scanPrimitiveValue(true) {
					anyTruthy = true
				}
			}
			if s.unbounded || s.malformed {
				return false
			}
			if !s.advanceArrSep() {
				return anyTruthy
			}
		}
	case '"':
		return s.scanStringValue(true)
	default:
		return s.scanPrimitiveValue(true)
	}
}

func (s *jsonScanner) scanIgnoredValue() {
	s.skipWS()
	if s.pos >= len(s.payload) {
		s.malformed = true
		return
	}
	switch s.payload[s.pos] {
	case '{':
		if !s.enterContainer('{') {
			return
		}
		if s.payload[s.pos] == '}' {
			s.pos++
			s.depth--
			return
		}
		for {
			s.readObjectKey()
			if s.malformed || s.unbounded {
				return
			}
			s.scanIgnoredValue()
			if s.unbounded || s.malformed {
				return
			}
			if !s.advanceObjSep() {
				return
			}
		}
	case '[':
		if !s.enterContainer('[') {
			return
		}
		if s.payload[s.pos] == ']' {
			s.pos++
			s.depth--
			return
		}
		for {
			s.scanIgnoredValue()
			if s.unbounded || s.malformed {
				return
			}
			if !s.advanceArrSep() {
				return
			}
		}
	case '"':
		s.scanStringValue(false)
	default:
		s.scanPrimitiveValue(false)
	}
}

func (s *jsonScanner) enterContainer(open byte) bool {
	if s.payload[s.pos] != open {
		s.malformed = true
		return false
	}
	s.depth++
	s.entries++
	if s.depth > scannerMaxDepth || s.entries > scannerMaxEntries {
		s.unbounded = true
		return false
	}
	s.pos++
	s.skipWS()
	if s.pos >= len(s.payload) {
		s.malformed = true
		return false
	}
	return true
}

func (s *jsonScanner) advanceObjSep() bool {
	s.skipWS()
	if s.pos >= len(s.payload) {
		s.malformed = true
		return false
	}
	switch s.payload[s.pos] {
	case ',':
		s.entries++
		if s.entries > scannerMaxEntries {
			s.unbounded = true
			return false
		}
		s.pos++
		return true
	case '}':
		s.pos++
		s.depth--
		return false
	default:
		s.malformed = true
		return false
	}
}

func (s *jsonScanner) advanceArrSep() bool {
	s.skipWS()
	if s.pos >= len(s.payload) {
		s.malformed = true
		return false
	}
	switch s.payload[s.pos] {
	case ',':
		s.entries++
		if s.entries > scannerMaxEntries {
			s.unbounded = true
			return false
		}
		s.pos++
		return true
	case ']':
		s.pos++
		s.depth--
		return false
	default:
		s.malformed = true
		return false
	}
}

func (s *jsonScanner) readObjectKey() (int, int, bool) {
	s.skipWS()
	if s.pos >= len(s.payload) || s.payload[s.pos] != '"' {
		s.malformed = true
		return 0, 0, false
	}
	ks := s.pos
	esc := s.scanStringEnd()
	if s.malformed {
		return 0, 0, false
	}
	ke := s.pos
	s.skipWS()
	if s.pos >= len(s.payload) || s.payload[s.pos] != ':' {
		s.malformed = true
		return 0, 0, false
	}
	s.entries++
	if s.entries > scannerMaxEntries {
		s.unbounded = true
		return 0, 0, false
	}
	s.pos++
	return ks, ke, esc
}

func (s *jsonScanner) scanStringValue(checkDRM bool) bool {
	start := s.pos
	esc := s.scanStringEnd()
	if s.malformed {
		return false
	}
	return checkDRM && s.isDRMTruthyString(start, s.pos, esc)
}

func (s *jsonScanner) scanPrimitiveValue(checkDRM bool) bool {
	start := s.pos
	for s.pos < len(s.payload) {
		switch s.payload[s.pos] {
		case ' ', '\t', '\r', '\n', ',', '}', ']':
			goto done
		default:
			s.pos++
		}
	}
done:
	tok := s.payload[start:s.pos]
	if len(tok) == 0 {
		s.malformed = true
		return false
	}
	first := tok[0]
	valid := tok == "true" || tok == "false" || tok == "null" || first == '-' || (first >= '0' && first <= '9')
	if !valid {
		s.malformed = true
		return false
	}
	if !checkDRM {
		return false
	}
	return first != 'n' && first != 'f' && tok != "0"
}

func (s *jsonScanner) scanStringEnd() bool {
	s.pos++
	hasEsc := false
	for s.pos < len(s.payload) {
		c := s.payload[s.pos]
		s.pos++
		if c == '\\' {
			hasEsc = true
			if s.pos >= len(s.payload) {
				s.malformed = true
				return true
			}
			s.pos++
		} else if c == '"' {
			return hasEsc
		}
	}
	s.malformed = true
	return hasEsc
}

func (s *jsonScanner) keyEqualsExact(qs, qe int, esc bool, expected string) bool {
	if !esc {
		return s.payload[qs+1:qe-1] == expected
	}
	dec, ok := s.decodeJSONString(qs, qe)
	return ok && dec == expected
}

func (s *jsonScanner) matchesKnownDRMKey(qs, qe int, esc bool) bool {
	var raw string
	if !esc {
		raw = s.payload[qs+1 : qe-1]
	} else {
		var ok bool
		raw, ok = s.decodeJSONString(qs, qe)
		if !ok {
			return false
		}
	}
	if len(raw) < 8 || len(raw) > 20 {
		return false
	}
	for _, k := range knownDRMKeys {
		if strings.EqualFold(raw, k) {
			return true
		}
	}
	return false
}

func (s *jsonScanner) extractExactKey(qs, qe int, esc bool) (string, bool) {
	if !esc {
		return s.payload[qs+1 : qe-1], true
	}
	return s.decodeJSONString(qs, qe)
}

func (s *jsonScanner) isDRMTruthyString(qs, qe int, esc bool) bool {
	var content string
	if !esc {
		content = s.payload[qs+1 : qe-1]
	} else {
		var ok bool
		content, ok = s.decodeJSONString(qs, qe)
		if !ok {
			return false
		}
	}
	if content == "" || content == "0" || content == "false" {
		return false
	}
	for _, r := range content {
		if !unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func (s *jsonScanner) decodeJSONString(qs, qe int) (string, bool) {
	var out string
	if err := json.Unmarshal([]byte(s.payload[qs:qe]), &out); err != nil {
		s.malformed = true
		return "", false
	}
	return out, true
}

func (s *jsonScanner) skipWS() {
	for s.pos < len(s.payload) {
		switch s.payload[s.pos] {
		case ' ', '\t', '\r', '\n':
			s.pos++
		default:
			return
		}
	}
}

func hasBoundedRawStructure(payload string) bool {
	depth := 0
	entries := 0
	quoted := false
	escaped := false
	for i := 0; i < len(payload); i++ {
		c := payload[i]
		if quoted {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				quoted = false
			}
			continue
		}
		switch c {
		case '"':
			quoted = true
		case '{', '[':
			depth++
			entries++
			if depth > scannerMaxDepth || entries > scannerMaxEntries {
				return false
			}
		case '}', ']':
			depth--
		case ',', ':':
			entries++
			if entries > scannerMaxEntries {
				return false
			}
		}
	}
	return true
}
