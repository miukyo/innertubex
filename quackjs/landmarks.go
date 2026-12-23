package quackjs

import (
	"sort"
	"strings"
)

type landmarkLoc struct {
	offset int
	text   string
}

type landmarkCandidate struct {
	signature       string
	nClass          string
	signatureOffset int
	locations       []landmarkLoc
	identifiers     map[int]struct{}
}

type playerLandmarks struct {
	source        u16str
	candidates    []landmarkCandidate
	locations     []landmarkLoc
	actual        map[landmarkLoc]struct{}
	qualified     map[int]struct{}
	previousTag   int
	cursor        int
	classNames    map[string]struct{}
	selectedClass string
}

func isASCIILandmarkIdent(c uint16) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '$'
}

func isASCIIDigitU16(c uint16) bool {
	return c >= '0' && c <= '9'
}

type ctorMatch struct {
	start    int
	recv     string
	newOff   int
	nClass   string
}

// findConstructorMatches matches: ([A-Za-z0-9_$]+)\s*=\s*(new\s+g\.([A-Za-z0-9_$]+)\s*\([^,()]+,\s*!0\s*\))
// directly on UTF-16 code units with linear scanning (no regexp backtracking).
func findConstructorMatches(buf u16str, recvFilter string) []ctorMatch {
	var out []ctorMatch
	n := len(buf)
	for i := 0; i < n; {
		if !isASCIILandmarkIdent(buf[i]) {
			i++
			continue
		}
		start := i
		for i < n && isASCIILandmarkIdent(buf[i]) {
			i++
		}
		lhsEnd := i
		if lhsEnd-start != len(recvFilter) || !u16RegionMatchesASCII(buf, start, recvFilter) {
			continue
		}
		p := i
		for p < n && jsWhitespace(buf[p]) {
			p++
		}
		if p >= n || buf[p] != '=' {
			continue
		}
		p++
		for p < n && jsWhitespace(buf[p]) {
			p++
		}
		if !u16RegionMatchesASCII(buf, p, "new") {
			continue
		}
		newOff := p
		p += 3
		wsStart := p
		for p < n && jsWhitespace(buf[p]) {
			p++
		}
		if p == wsStart {
			continue
		}
		if !u16RegionMatchesASCII(buf, p, "g.") {
			continue
		}
		p += 2
		clsStart := p
		for p < n && isASCIILandmarkIdent(buf[p]) {
			p++
		}
		if p == clsStart {
			continue
		}
		clsName := u16ToKey(buf[clsStart:p])
		for p < n && jsWhitespace(buf[p]) {
			p++
		}
		if p >= n || buf[p] != '(' {
			continue
		}
		p++
		argStart := p
		for p < n && buf[p] != ',' && buf[p] != '(' && buf[p] != ')' {
			p++
		}
		if p == argStart || p >= n || buf[p] != ',' {
			continue
		}
		p++
		for p < n && jsWhitespace(buf[p]) {
			p++
		}
		if !u16RegionMatchesASCII(buf, p, "!0") {
			continue
		}
		p += 2
		for p < n && jsWhitespace(buf[p]) {
			p++
		}
		if p >= n || buf[p] != ')' {
			continue
		}
		out = append(out, ctorMatch{start: start, recv: recvFilter, newOff: newOff, nClass: clsName})
	}
	return out
}

type sigMatch struct {
	start int
	fn    string
	d1    string
	d2    string
}

// findSigMatches matches: ([A-Za-z0-9_$]+)\((\d+),(\d+),\s*[A-Za-z0-9_$]+\(\d+,\d+,
func findSigMatches(buf u16str) []sigMatch {
	var out []sigMatch
	n := len(buf)
	for i := 0; i < n; i++ {
		if buf[i] != '(' {
			continue
		}
		// Walk backward for fn name.
		fnEnd := i
		fnStart := i
		for fnStart > 0 && isASCIILandmarkIdent(buf[fnStart-1]) {
			fnStart--
		}
		if fnStart == fnEnd {
			continue
		}
		p := i + 1
		d1Start := p
		for p < n && isASCIIDigitU16(buf[p]) {
			p++
		}
		if p == d1Start || p >= n || buf[p] != ',' {
			continue
		}
		d1End := p
		p++
		d2Start := p
		for p < n && isASCIIDigitU16(buf[p]) {
			p++
		}
		if p == d2Start || p >= n || buf[p] != ',' {
			continue
		}
		d2End := p
		p++
		for p < n && jsWhitespace(buf[p]) {
			p++
		}
		decStart := p
		for p < n && isASCIILandmarkIdent(buf[p]) {
			p++
		}
		if p == decStart || p >= n || buf[p] != '(' {
			continue
		}
		p++
		d3Start := p
		for p < n && isASCIIDigitU16(buf[p]) {
			p++
		}
		if p == d3Start || p >= n || buf[p] != ',' {
			continue
		}
		p++
		d4Start := p
		for p < n && isASCIIDigitU16(buf[p]) {
			p++
		}
		if p == d4Start || p >= n || buf[p] != ',' {
			continue
		}
		out = append(out, sigMatch{
			start: fnStart,
			fn:    u16ToKey(buf[fnStart:fnEnd]),
			d1:    u16ToKey(buf[d1Start:d1End]),
			d2:    u16ToKey(buf[d2Start:d2End]),
		})
	}
	return out
}

func newPlayerLandmarks(source u16str) *playerLandmarks {
	pl := &playerLandmarks{
		source:      source,
		actual:      make(map[landmarkLoc]struct{}),
		qualified:   make(map[int]struct{}),
		previousTag: -1,
		classNames:  make(map[string]struct{}),
	}
	from := 0
	for {
		alr := u16IndexASCII(source, `.set("alr","yes")`, from)
		if alr < 0 {
			break
		}
		from = alr + 1
		beforeStart := alr - 160
		if beforeStart < 0 {
			beforeStart = 0
		}
		before := source[beforeStart:alr]
		afterEnd := alr + 260
		if afterEnd > len(source) {
			afterEnd = len(source)
		}
		after := source[alr:afterEnd]

		recvEnd := len(before)
		recvStart := recvEnd
		for recvStart > 0 && isASCIILandmarkIdent(before[recvStart-1]) {
			recvStart--
		}
		if recvStart == recvEnd {
			continue
		}
		recvName := u16ToKey(before[recvStart:recvEnd])
		ctors := findConstructorMatches(before, recvName)
		if len(ctors) != 1 {
			continue
		}
		cm := ctors[0]
		sigs := findSigMatches(after)
		for _, sm := range sigs {
			if len(pl.candidates) >= 1024 {
				unsupported("Player landmark limit exceeded")
			}
			sigOffset := alr + sm.start
			ctorOffset := beforeStart + cm.start
			recvOffset := beforeStart + recvStart
			newOffset := beforeStart + cm.newOff
			locs := []landmarkLoc{
				{offset: alr, text: "."},
				{offset: ctorOffset, text: recvName},
				{offset: newOffset, text: "new"},
				{offset: recvOffset, text: recvName},
				{offset: sigOffset, text: sm.fn},
			}
			ids := map[int]struct{}{
				ctorOffset: {},
				recvOffset: {},
				sigOffset:  {},
			}
			pl.candidates = append(pl.candidates, landmarkCandidate{
				signature:       sm.fn + "(" + sm.d1 + "," + sm.d2 + ",INPUT)",
				nClass:          cm.nClass,
				signatureOffset: sigOffset,
				locations:       locs,
				identifiers:     ids,
			})
		}
	}
	if len(pl.candidates) == 0 {
		unsupported("Missing or ambiguous signature/n landmarks; supply PlayerHints")
	}
	locSet := make(map[landmarkLoc]struct{})
	for _, c := range pl.candidates {
		pl.classNames[c.nClass] = struct{}{}
		for _, l := range c.locations {
			locSet[l] = struct{}{}
		}
	}
	pl.locations = make([]landmarkLoc, 0, len(locSet))
	for l := range locSet {
		pl.locations = append(pl.locations, l)
	}
	sort.Slice(pl.locations, func(i, j int) bool {
		if pl.locations[i].offset != pl.locations[j].offset {
			return pl.locations[i].offset < pl.locations[j].offset
		}
		return pl.locations[i].text < pl.locations[j].text
	})
	return pl
}

func (pl *playerLandmarks) containsAll(locs []landmarkLoc) bool {
	for _, l := range locs {
		if _, ok := pl.actual[l]; !ok {
			return false
		}
	}
	return true
}

func (pl *playerLandmarks) observe(lx *lexer) {
	for pl.cursor < len(pl.locations) && pl.locations[pl.cursor].offset < lx.offset {
		pl.cursor++
	}
	matched := false
	for pl.cursor < len(pl.locations) && pl.locations[pl.cursor].offset == lx.offset {
		loc := pl.locations[pl.cursor]
		pl.cursor++
		if pl.previousTag == tagDot || pl.previousTag == tagOptional || pl.previousTag == tagNew {
			pl.qualified[lx.offset] = struct{}{}
		}
		if lx.kind == 0 && lx.end-lx.offset == len(loc.text) && u16RegionMatchesASCII(pl.source, lx.offset, loc.text) {
			pl.actual[loc] = struct{}{}
			matched = true
		}
	}
	pl.previousTag = lx.tag
	if matched && pl.selectedClass == "" {
		for _, c := range pl.candidates {
			if pl.containsAll(c.locations) {
				pl.selectedClass = c.nClass
				break
			}
		}
	}
}

func (pl *playerLandmarks) hints() PlayerHints {
	type pair struct{ sig, cls string }
	valid := make(map[pair]struct{})
	for _, c := range pl.candidates {
		if !pl.containsAll(c.locations) {
			continue
		}
		for idOff := range c.identifiers {
			if _, q := pl.qualified[idOff]; q {
				unsupported("Unsupported qualified signature/n landmark")
			}
		}
		valid[pair{c.signature, c.nClass}] = struct{}{}
	}
	if len(valid) != 1 {
		unsupported("Missing or ambiguous signature/n landmarks; supply PlayerHints")
	}
	for k := range valid {
		return PlayerHints{SignatureExpression: k.sig, NClass: k.cls, SignatureTimestamp: 0}
	}
	panic("unreachable")
}

func (pl *playerLandmarks) requireGlobalCalls(index *sourceIndex) {
	seen := make(map[int]struct{})
	for _, c := range pl.candidates {
		if !pl.containsAll(c.locations) {
			continue
		}
		if _, dup := seen[c.signatureOffset]; dup {
			continue
		}
		seen[c.signatureOffset] = struct{}{}
		fnName, _, _ := strings.Cut(c.signature, "(")
		index.requireGlobalCall(c.signatureOffset, fnName)
	}
}
