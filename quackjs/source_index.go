package quackjs

import (
	"math"
	"strconv"
	"sync/atomic"
)

const (
	defAmbiguous = -1
	defMutated   = -2
)

type defKind uint8

const (
	defKindPrimitive defKind = iota
	defKindArray
	defKindUnknown
)

type scanBudget struct {
	tokens int
	units  int
}

func (b *scanBudget) next(lx *lexer, prev *string) token {
	if b.tokens >= 2_000_000 || b.units >= 16*1024*1024 {
		unsupported("Source scan limit exceeded")
	}
	start := lx.p
	tok := lx.next(prev)
	b.tokens++
	b.units += lx.p - start
	if b.units > 16*1024*1024 {
		unsupported("Source scan limit exceeded")
	}
	return tok
}

func (b *scanBudget) scan(lx *lexer, regexAllowed bool) {
	if b.tokens >= 2_000_000 || b.units >= 16*1024*1024 {
		unsupported("Source scan limit exceeded")
	}
	start := lx.p
	lx.scan(regexAllowed)
	b.tokens++
	b.units += lx.p - start
	if b.units > 16*1024*1024 {
		unsupported("Source scan limit exceeded")
	}
}

type srcAssignment struct {
	lhs    []token
	offset int
	braces int
	parens int
}

type srcCallSite struct {
	target    []token
	hasTarget bool
	offset    int
	braces    int
	statement bool
}

type srcReferences struct {
	names   map[string]struct{}
	lengths map[string]struct{}
	end     int
}

type srcReference struct {
	name      string
	projected bool
}

type srcCallEffects struct {
	receiver    string
	hasReceiver bool
	predicate   string
	hasPred     bool
	reversal    string
	hasReversal bool
	arguments   srcReferences
}

type funcScope struct {
	depth      int
	parameters int
	name       string
	hasName    bool
}

type classScope struct {
	depth         int
	parameters    []int
	bindings      []string
	functionScope bool
}

type nameDepth struct {
	name  string
	depth int
}

type parsedDefsCache struct {
	entries map[string]exprNode
	tokens  int
}

type sourceIndex struct {
	source            u16str
	compilationBudget *compilationBudget
	derivedHints      *PlayerHints
	assignments       []srcAssignment
	members           []srcAssignment
	parsedDefs        atomic.Pointer[parsedDefsCache]
	hasParsedCache    atomic.Bool
	definitions       map[string]int
	timestamps        []int
}

var (
	readOnlyPredicates = map[string]map[string]struct{}{
		"Array":  {"isArray": {}},
		"Number": {"isNaN": {}, "isFinite": {}},
		"String": {},
	}
	nonCallKeywords = map[string]struct{}{
		"function": {}, "if": {}, "while": {}, "for": {}, "switch": {},
		"catch": {}, "with": {}, "typeof": {}, "void": {}, "delete": {},
		"return": {}, "throw": {}, "new": {},
	}
	compoundWriteTags = map[int]struct{}{
		tagPlusAssign: {}, tagMinusAssign: {}, tagStarAssign: {}, tagSlashAssign: {},
		tagModAssign: {}, tagAmpAssign: {}, tagPipeAssign: {}, tagCaretAssign: {},
		tagShlAssign: {}, tagShrAssign: {}, tagUshrAssign: {}, tagPowAssign: {},
		tagAndAssign: {}, tagOrAssign: {}, tagNullAssign: {},
	}
	expressionEndTags = map[int]struct{}{
		tagSemi: {}, tagComma: {}, tagRParen: {}, tagRBrace: {},
	}
	primitiveTags = map[int]struct{}{
		tagTrue: {}, tagFalse: {}, tagNull: {}, tagUndefined: {}, tagNaN: {}, tagInfinity: {},
	}
	statementPrefixes = map[string]struct{}{
		";": {}, "{": {}, "}": {}, ")": {}, "else": {},
	}
	targetPrefixes = map[string]struct{}{
		"var": {}, "let": {}, "const": {}, ";": {}, ",": {}, "{": {}, "}": {}, "(": {}, ")": {},
	}
	callPrefixes = map[string]struct{}{
		"=": {}, "return": {}, "new": {}, "(": {}, "?": {}, ":": {},
	}
)

func isIdentifierASCII(name string) bool {
	if name == "" {
		return false
	}
	c0 := name[0]
	if !((c0 >= 'A' && c0 <= 'Z') || (c0 >= 'a' && c0 <= 'z') || c0 == '_' || c0 == '$') {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '$') {
			return false
		}
	}
	return true
}

func isClassTarget(tokens []token, name string) bool {
	return len(tokens) == 3 && tokens[0].text == "g" && tokens[1].text == "." && tokens[2].text == name
}

func targetEnd(tokens *scanWindow) int {
	end := tokens.lastIndex()
	for end >= 0 && tokens.kind(end) == 0 && tokens.isText(end, ")") {
		end--
	}
	return end
}

func assignmentTargetStart(tokens *scanWindow, end int, call bool) int {
	start := end
	if start < 0 {
		return -1
	}
	brackets := 0
	for start >= 0 {
		if tokens.kind(start) != 0 {
			if brackets == 0 {
				return -1
			}
			start--
			continue
		}
		if tokens.isText(start, "]") {
			brackets++
		}
		if tokens.isText(start, "[") {
			brackets--
		}
		if brackets == 0 && !tokens.isText(start, ".") && !tokens.isText(start, "[") && !tokens.isText(start, "]") {
			if !tokens.identifier(start) {
				return -1
			}
			if tokens.isText(start-1, ".") {
				start--
				continue
			}
			if start > 0 {
				_, inT := targetPrefixes[tokens.text(start-1)]
				_, inC := callPrefixes[tokens.text(start-1)]
				if !inT && !(call && inC) {
					return -1
				}
			}
			return start
		}
		start--
	}
	return -1
}

func makeClassScope(depth int, scopes []funcScope) classScope {
	params := make([]int, len(scopes))
	var bindings []string
	for i, s := range scopes {
		params[i] = s.parameters
		if s.hasName {
			bindings = append(bindings, s.name)
		}
	}
	fs := len(scopes) > 0 && scopes[len(scopes)-1].depth == depth
	return classScope{depth: depth, parameters: params, bindings: bindings, functionScope: fs}
}

func discardNestedTargets(found *[]srcAssignment, nestedWrites *[]nameDepth, calls *[]srcCallSite, depth int, name string) {
	keptCalls := (*calls)[:0]
	for _, c := range *calls {
		if c.braces <= depth {
			keptCalls = append(keptCalls, c)
		}
	}
	*calls = keptCalls

	keptFound := (*found)[:0]
	for _, a := range *found {
		if a.braces > depth && !isClassTarget(a.lhs, name) {
			*nestedWrites = append(*nestedWrites, nameDepth{name: a.lhs[0].text, depth: a.braces})
		} else {
			keptFound = append(keptFound, a)
		}
	}
	*found = keptFound
}

func newSourceIndex(source u16str, className string, hasClassName bool) *sourceIndex {
	if len(source) > 8*1024*1024 {
		unsupported("Player source limit exceeded")
	}
	if hasClassName && (len(className) > 128 || !isIdentifierASCII(className)) {
		unsupported("Invalid n class hint")
	}
	si := &sourceIndex{
		source:            source,
		compilationBudget: &compilationBudget{},
	}
	var landmarks *playerLandmarks
	if !hasClassName {
		landmarks = newPlayerLandmarks(source)
	}
	lx := newLexer(source, 0)
	scans := &scanBudget{}
	recent := newScanWindow(source)
	var found []srcAssignment
	var nestedWrites []nameDepth
	var calls []srcCallSite
	var updates []nameDepth
	stampSet := make(map[int]struct{})
	hasPendingStamp := false
	pendingStamp := 0
	braces := 0
	parens := 0
	count := 0
	callCount := 0
	assignmentCount := 0
	previous := true
	prefixUpdate := false
	type headerInfo struct {
		offset  int
		name    string
		hasName bool
	}
	headers := make(map[int]headerInfo)
	var bodyParams *headerInfo
	var activeScopes []funcScope
	classDepth := math.MaxInt
	classScopes := make(map[string]classScope)

	recordUpdate := func(name string) {
		if len(updates) >= 100_000 {
			unsupported("Source mutation limit exceeded")
		}
		updates = append(updates, nameDepth{name: name, depth: braces})
	}

	for {
		lx.scan(previous)
		if lx.kind == -1 {
			break
		}
		count++
		if count > 2_000_000 {
			unsupported("Source token limit exceeded")
		}
		if landmarks != nil {
			landmarks.observe(lx)
		}
		if !hasClassName && classDepth == math.MaxInt && landmarks.selectedClass != "" {
			if scope, ok := classScopes[landmarks.selectedClass]; ok {
				classDepth = scope.depth
				discardNestedTargets(&found, &nestedWrites, &calls, classDepth, landmarks.selectedClass)
			}
		}
		tg := lx.tag
		if bodyParams != nil {
			if tg == tagLBrace {
				activeScopes = append(activeScopes, funcScope{depth: braces + 1, parameters: bodyParams.offset, name: bodyParams.name, hasName: bodyParams.hasName})
			}
			bodyParams = nil
		}
		if hasPendingStamp && (tg == tagComma || tg == tagRBrace) {
			stampSet[pendingStamp] = struct{}{}
		}
		hasPendingStamp = false
		if lx.kind == 2 && lx.end-lx.offset >= 4 && lx.end-lx.offset <= 6 &&
			recent.isText(recent.lastIndex(), ":") && recent.isText(recent.lastIndex()-1, "signatureTimestamp") {
			if v, err := strconv.Atoi(lx.text()); err == nil {
				pendingStamp = v
				hasPendingStamp = true
			}
		}
		if prefixUpdate {
			if lx.kind == 0 && scanIdentifier(source, lx.offset, lx.end) {
				recordUpdate(lx.text())
				prefixUpdate = false
			} else if tg != tagLParen {
				prefixUpdate = false
			}
		}
		if tg == tagDelete {
			prefixUpdate = true
		}
		_, isCompWrite := compoundWriteTags[tg]
		if isCompWrite || tg == tagInc || tg == tagDec {
			start := assignmentTargetStart(recent, targetEnd(recent), true)
			if start >= 0 {
				recordUpdate(recent.text(start))
			}
			prefixUpdate = tg == tagInc || tg == tagDec
		}
		if tg == tagEqual {
			end := targetEnd(recent)
			start := assignmentTargetStart(recent, end, false)
			if start >= 0 {
				assignmentCount++
				if assignmentCount > 100_000 {
					unsupported("Source definition limit exceeded")
				}
				isClass := end-start == 2 && recent.isText(start, "g") && recent.isText(start+1, ".")
				if isClass {
					if hasClassName {
						isClass = recent.isText(end, className)
					} else {
						_, isClass = landmarks.classNames[recent.text(end)]
					}
				}
				if isClass {
					cname := recent.text(end)
					if prev, ok := classScopes[cname]; !ok || braces <= prev.depth {
						classScopes[cname] = makeClassScope(braces, activeScopes)
					}
					if braces < classDepth && (hasClassName || cname == landmarks.selectedClass) {
						classDepth = braces
						discardNestedTargets(&found, &nestedWrites, &calls, classDepth, cname)
					}
				}
				if braces <= classDepth || isClass {
					found = append(found, srcAssignment{lhs: recent.retain(start, end+1), offset: lx.offset + 1, braces: braces, parens: parens})
				} else {
					nestedWrites = append(nestedWrites, nameDepth{name: recent.text(start), depth: braces})
				}
			}
		}
		if tg == tagLParen {
			start := assignmentTargetStart(recent, recent.lastIndex(), true)
			if start >= 0 && start == recent.lastIndex() && recent.isText(start, "function") {
				headers[parens] = headerInfo{offset: lx.offset + 1}
			} else if recent.lastIndex() >= 1 && recent.kind(recent.lastIndex()-1) == 0 && recent.isText(recent.lastIndex()-1, "function") {
				headers[parens] = headerInfo{offset: lx.offset + 1, name: recent.text(recent.lastIndex()), hasName: true}
			}
			isNonCall := false
			if start >= 0 {
				_, isNonCall = nonCallKeywords[recent.text(start)]
			}
			if (start >= 0 && !isNonCall) || (start < 0 && (recent.isText(recent.lastIndex(), ")") || recent.isText(recent.lastIndex(), "?."))) {
				callCount++
				if callCount > 100_000 {
					unsupported("Source call limit exceeded")
				}
				if braces <= classDepth {
					stmt := false
					if start >= 0 {
						if start == 0 {
							stmt = true
						} else if recent.kind(start-1) == 0 {
							_, stmt = statementPrefixes[recent.text(start-1)]
						}
					}
					var target []token
					hasTarget := false
					if start >= 0 {
						target = recent.retain(start, recent.size)
						hasTarget = true
					}
					calls = append(calls, srcCallSite{target: target, hasTarget: hasTarget, offset: lx.offset + 1, braces: braces, statement: stmt})
				}
			}
		}
		switch tg {
		case tagLBrace:
			braces++
		case tagRBrace:
			if len(activeScopes) > 0 && activeScopes[len(activeScopes)-1].depth == braces {
				activeScopes = activeScopes[:len(activeScopes)-1]
			}
			braces--
		case tagLParen:
			parens++
		case tagRParen:
			parens--
			if h, ok := headers[parens]; ok {
				delete(headers, parens)
				hc := h
				bodyParams = &hc
			}
		}
		if braces < 0 || parens < 0 || braces > 512 || parens > 512 {
			unsupported("Source nesting limit exceeded")
		}
		recent.add(lx)
		previous = lx.regexAfter
	}
	if braces != 0 || parens != 0 {
		unsupported("Unbalanced player source")
	}
	if landmarks != nil {
		h := landmarks.hints()
		si.derivedHints = &h
	}
	indexedClass := className
	if !hasClassName {
		indexedClass = si.derivedHints.NClass
	}
	if len(indexedClass) > 128 || !isIdentifierASCII(indexedClass) {
		unsupported("Invalid n class hint")
	}
	var classes []srcAssignment
	depth := math.MaxInt
	for _, a := range found {
		if isClassTarget(a.lhs, indexedClass) {
			classes = append(classes, a)
			if a.braces < depth {
				depth = a.braces
			}
		}
	}
	if len(classes) == 0 {
		unsupported("Missing n class '" + indexedClass + "'")
	}
	var classAssigns []srcAssignment
	for _, c := range classes {
		if c.braces == depth {
			classAssigns = append(classAssigns, c)
		}
	}
	if len(classAssigns) != 1 {
		unsupported("Ambiguous n class '" + indexedClass + "'")
	}
	rootBraces := classAssigns[0].braces
	rootParens := classAssigns[0].parens
	scope := classScopes[indexedClass]

	for _, a := range found {
		if a.braces == rootBraces && a.parens == rootParens {
			si.assignments = append(si.assignments, a)
			if len(a.lhs) > 3 && a.lhs[0].text == "g" && a.lhs[1].text == "." && a.lhs[2].text == indexedClass {
				si.members = append(si.members, a)
			}
		}
	}
	names := make(map[string][]srcAssignment)
	for _, a := range si.assignments {
		if len(a.lhs) == 1 {
			n := a.lhs[0].text
			names[n] = append(names[n], a)
		}
	}
	var writes []srcAssignment
	writeCounts := make(map[string]int)
	for _, a := range found {
		if a.braces == rootBraces {
			writes = append(writes, a)
			if len(a.lhs) == 1 {
				writeCounts[a.lhs[0].text]++
			}
		}
	}

	kinds := make(map[string]defKind)
	nativeSplit := true
	canMutate := func(name string) bool {
		return si.definitionKind(name, kinds, scans, nativeSplit, names, writeCounts, nil) != defKindPrimitive
	}
	arrayLength := func(name string) bool {
		return si.definitionKind(name, kinds, scans, nativeSplit, names, writeCounts, nil) == defKindArray
	}

	addSet := func(m map[string]map[string]struct{}, k, v string) {
		s := m[k]
		if s == nil {
			s = make(map[string]struct{})
			m[k] = s
		}
		s[v] = struct{}{}
	}
	aliases := make(map[string]map[string]struct{})
	contents := make(map[string]map[string]struct{})
	lengthContents := make(map[string]map[string]struct{})
	origins := make(map[string]map[string]struct{})
	arrays := make(map[string]struct{})

	for _, w := range writes {
		owner := w.lhs[0].text
		direct := si.referenceBase(w.offset, scans)
		var first *lexer
		if direct == nil {
			first = newLexer(source, w.offset)
			scans.scan(first, true)
		}
		if direct != nil {
			if len(w.lhs) > 1 {
				addSet(contents, owner, direct.name)
			} else if direct.projected {
				addSet(origins, owner, direct.name)
			} else {
				addSet(aliases, owner, direct.name)
				addSet(aliases, direct.name, owner)
			}
		} else if first != nil && (first.tag == tagLBracket || first.tag == tagLBrace) {
			closing, opening := "}", "{"
			if first.tag == tagLBracket {
				closing, opening = "]", "["
			}
			refs := si.argumentReferences(first.offset+1, scans, closing, opening)
			for n := range refs.names {
				addSet(contents, owner, n)
			}
			for n := range refs.lengths {
				addSet(lengthContents, owner, n)
			}
			after := newLexer(source, refs.end)
			scans.scan(after, true)
			if _, isEnd := expressionEndTags[after.tag]; len(w.lhs) == 1 && first.tag == tagLBracket && isEnd {
				arrays[owner] = struct{}{}
			}
		}
	}
	var arrQueue []string
	for k := range arrays {
		arrQueue = append(arrQueue, k)
	}
	for len(arrQueue) > 0 {
		cur := arrQueue[0]
		arrQueue = arrQueue[1:]
		for al := range aliases[cur] {
			if _, ok := arrays[al]; !ok {
				arrays[al] = struct{}{}
				arrQueue = append(arrQueue, al)
			}
		}
	}

	parameters := make(map[string]struct{})
	for _, off := range scope.parameters {
		refs := si.argumentReferences(off, scans, ")", "(")
		for n := range refs.names {
			parameters[n] = struct{}{}
		}
		for n := range refs.lengths {
			parameters[n] = struct{}{}
		}
	}
	unknownScope := rootBraces > 0 && !scope.functionScope
	shadowed := make(map[string]struct{})
	for k := range names {
		shadowed[k] = struct{}{}
	}
	for k := range parameters {
		shadowed[k] = struct{}{}
	}
	for _, b := range scope.bindings {
		shadowed[b] = struct{}{}
	}
	if unknownScope {
		for k := range readOnlyPredicates {
			shadowed[k] = struct{}{}
		}
	}
	builtins := make(map[string]string)
	for root := range readOnlyPredicates {
		if _, sh := shadowed[root]; sh {
			continue
		}
		q := []string{root}
		for len(q) > 0 {
			name := q[0]
			q = q[1:]
			if _, ok := builtins[name]; !ok {
				builtins[name] = root
				for al := range aliases[name] {
					q = append(q, al)
				}
			}
		}
	}

	var effects []srcCallEffects
	for _, call := range calls {
		if call.braces != rootBraces {
			continue
		}
		refs := si.argumentReferences(call.offset, scans, ")", "(")
		var target exprNode
		if call.hasTarget {
			target = si.targetExpression(call.target)
		}
		pred := target
		if mem, ok := pred.(*memberExpr); ok {
			if lit, ok := mem.key.(*litExpr); ok {
				if s, ok := lit.value.(jsString); ok && (u16EqualASCII(s.val, "call") || u16EqualASCII(s.val, "apply")) {
					pred = mem.target
				}
			}
		}
		predName := ""
		hasPred := false
		if mem, ok := pred.(*memberExpr); ok {
			if id, ok := mem.target.(*idExpr); ok {
				if b, ok := builtins[id.name]; ok {
					if lit, ok := mem.key.(*litExpr); ok {
						if s, ok := lit.value.(jsString); ok {
							if _, ok := readOnlyPredicates[b][u16ToKey(s.val)]; ok {
								predName = b
								hasPred = true
							}
						}
					}
				}
			}
		}
		revName := ""
		hasRev := false
		if mem, ok := target.(*memberExpr); ok && call.statement {
			if id, ok := mem.target.(*idExpr); ok {
				if lit, ok := mem.key.(*litExpr); ok {
					if s, ok := lit.value.(jsString); ok && u16EqualASCII(s.val, "reverse") {
						after := newLexer(source, refs.end)
						scans.scan(after, false)
						if after.tag == tagSemi || after.tag == tagRBrace {
							revName = id.name
							hasRev = true
						}
					}
				}
			}
		}
		recv := ""
		hasRecv := false
		if call.hasTarget && len(call.target) > 1 {
			recv = call.target[0].text
			hasRecv = true
		}
		effects = append(effects, srcCallEffects{
			receiver:    recv,
			hasReceiver: hasRecv,
			predicate:   predName,
			hasPred:     hasPred,
			reversal:    revName,
			hasReversal: hasRev,
			arguments:   refs,
		})
	}

	type memWrite struct {
		a    srcAssignment
		expr exprNode
	}
	var memberWrites []memWrite
	for _, w := range writes {
		if len(w.lhs) > 1 {
			memberWrites = append(memberWrites, memWrite{a: w, expr: si.targetExpression(w.lhs)})
		}
	}
	var updated []string
	for _, u := range updates {
		if u.depth == rootBraces {
			updated = append(updated, u.name)
		}
	}
	explicit := make(map[string]struct{})
	for _, mw := range memberWrites {
		explicit[mw.a.lhs[0].text] = struct{}{}
	}
	for _, u := range updated {
		explicit[u] = struct{}{}
	}
	for k, c := range writeCounts {
		if c > 1 {
			explicit[k] = struct{}{}
		}
	}
	ownSlot := func(expr exprNode) bool {
		mem, ok := expr.(*memberExpr)
		if !ok {
			return false
		}
		if _, ok := mem.target.(*idExpr); !ok {
			return false
		}
		lit, ok := mem.key.(*litExpr)
		if !ok {
			return false
		}
		switch v := lit.value.(type) {
		case jsNullType, jsNumber, jsBoolean:
			return true
		case jsString:
			return !u16EqualASCII(v.val, "length")
		default:
			return false
		}
	}
	var deepWrites []string
	changedLookups := make(map[string]struct{})
	for _, u := range updated {
		changedLookups[u] = struct{}{}
	}
	for k, c := range writeCounts {
		if c > 1 {
			changedLookups[k] = struct{}{}
		}
	}
	for _, mw := range memberWrites {
		if !ownSlot(mw.expr) {
			deepWrites = append(deepWrites, mw.a.lhs[0].text)
			changedLookups[mw.a.lhs[0].text] = struct{}{}
		} else if mem, ok := mw.expr.(*memberExpr); ok {
			if lit, ok := mem.key.(*litExpr); ok {
				if s, ok := lit.value.(jsString); ok && (u16EqualASCII(s.val, "reverse") || u16EqualASCII(s.val, "__proto__")) {
					changedLookups[mw.a.lhs[0].text] = struct{}{}
				}
			}
		}
	}
	var changedQ []string
	for k := range changedLookups {
		changedQ = append(changedQ, k)
	}
	for len(changedQ) > 0 {
		cur := changedQ[0]
		changedQ = changedQ[1:]
		for al := range aliases[cur] {
			if _, ok := changedLookups[al]; !ok {
				changedLookups[al] = struct{}{}
				changedQ = append(changedQ, al)
			}
		}
	}

	mutations := func(blocked map[string]struct{}) map[string]struct{} {
		_, bStr := blocked["String"]
		_, sStr := shadowed["String"]
		stableSplit := !bStr && !sStr
		if nativeSplit != stableSplit {
			nativeSplit = stableSplit
			clear(kinds)
		}
		own := make(map[string]struct{})
		escaped := make(map[string]struct{})
		type item struct {
			name   string
			escape bool
		}
		var q []item
		add := func(name string, esc bool) {
			if canMutate(name) {
				q = append(q, item{name: name, escape: esc})
			}
		}
		for n := range explicit {
			add(n, false)
		}
		for _, n := range deepWrites {
			add(n, true)
		}
		for _, n := range updated {
			add(n, true)
		}
		for _, eff := range effects {
			if eff.hasPred {
				if _, b := blocked[eff.predicate]; !b {
					continue
				}
			}
			_, isArr := arrays[eff.reversal]
			_, isChanged := changedLookups[eff.reversal]
			_, bArr := blocked["Array"]
			_, sArr := shadowed["Array"]
			if eff.hasReversal && isArr && !isChanged && !bArr && !sArr {
				add(eff.reversal, false)
			} else {
				if eff.hasReceiver {
					add(eff.receiver, true)
				}
				for n := range eff.arguments.names {
					add(n, true)
				}
				for n := range eff.arguments.lengths {
					if !arrayLength(n) {
						add(n, true)
					}
				}
			}
		}
		for len(q) > 0 {
			cur := q[0]
			q = q[1:]
			if _, ok := own[cur.name]; !ok {
				own[cur.name] = struct{}{}
				for al := range aliases[cur.name] {
					add(al, false)
				}
				for or := range origins[cur.name] {
					add(or, true)
				}
			}
			if cur.escape {
				if _, ok := escaped[cur.name]; !ok {
					escaped[cur.name] = struct{}{}
					for al := range aliases[cur.name] {
						add(al, true)
					}
					for ct := range contents[cur.name] {
						add(ct, true)
					}
					for lc := range lengthContents[cur.name] {
						if !arrayLength(lc) {
							add(lc, true)
						}
					}
				}
			}
		}
		return own
	}

	blocked := make(map[string]struct{})
	for _, f := range found {
		if len(f.lhs) > 1 || f.braces != rootBraces || writeCounts[f.lhs[0].text] > 1 {
			if b, ok := builtins[f.lhs[0].text]; ok {
				blocked[b] = struct{}{}
			}
		}
	}
	for _, nw := range nestedWrites {
		if b, ok := builtins[nw.name]; ok {
			blocked[b] = struct{}{}
		}
	}
	for _, u := range updates {
		if b, ok := builtins[u.name]; ok {
			blocked[b] = struct{}{}
		}
	}
	affected := mutations(blocked)
	for {
		var changed []string
		for k := range readOnlyPredicates {
			if _, inA := affected[k]; inA {
				if _, inB := blocked[k]; !inB {
					changed = append(changed, k)
				}
			}
		}
		if len(changed) == 0 {
			break
		}
		for _, k := range changed {
			blocked[k] = struct{}{}
		}
		affected = mutations(blocked)
	}
	mutatedObjects := make(map[string]struct{}, len(affected)+len(updated))
	for k := range affected {
		mutatedObjects[k] = struct{}{}
	}
	for _, u := range updated {
		mutatedObjects[u] = struct{}{}
	}

	si.definitions = make(map[string]int, len(names))
	for name, entries := range names {
		_, mut := mutatedObjects[name]
		switch {
		case len(entries) != 1:
			si.definitions[name] = defAmbiguous
		case mut || writeCounts[name] != 1:
			si.definitions[name] = defMutated
		default:
			si.definitions[name] = entries[0].offset
		}
	}
	si.timestamps = make([]int, 0, len(stampSet))
	for st := range stampSet {
		si.timestamps = append(si.timestamps, st)
	}
	if landmarks != nil {
		landmarks.requireGlobalCalls(si)
	}
	return si
}

func (si *sourceIndex) signatureTimestamp() *int {
	if len(si.timestamps) > 1 {
		unsupported("Conflicting signature timestamps")
	}
	if len(si.timestamps) == 0 {
		return nil
	}
	v := si.timestamps[0]
	return &v
}

func (si *sourceIndex) targetExpression(tokens []token) (res exprNode) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(*UnsupportedPlayerError); ok {
				res = nil
			} else {
				panic(r)
			}
		}
	}()
	toks := make([]token, len(tokens)+1)
	copy(toks, tokens)
	toks[len(tokens)] = token{text: "<eof>", kind: -1}
	return newParser(toks, si.source, si.compilationBudget).completeExpression()
}

func (si *sourceIndex) definitionKind(
	name string,
	known map[string]defKind,
	scans *scanBudget,
	nativeSplit bool,
	names map[string][]srcAssignment,
	writeCounts map[string]int,
	resolving map[string]struct{},
) defKind {
	if k, ok := known[name]; ok {
		return k
	}
	if resolving == nil {
		resolving = make(map[string]struct{})
	}
	if len(resolving) >= 64 {
		return defKindUnknown
	}
	if _, dup := resolving[name]; dup {
		return defKindUnknown
	}
	resolving[name] = struct{}{}
	defer delete(resolving, name)

	var kindOf func(exprNode) defKind
	kindOf = func(expr exprNode) defKind {
		switch e := expr.(type) {
		case *litExpr:
			switch e.value.(type) {
			case jsNullType, jsString, jsNumber, jsBoolean:
				return defKindPrimitive
			default:
				return defKindUnknown
			}
		case *idExpr:
			return si.definitionKind(e.name, known, scans, nativeSplit, names, writeCounts, resolving)
		case *arrayExpr:
			return defKindArray
		case *unaryExpr:
			switch e.op {
			case "!", "~", "+", "-", "typeof", "void", "delete":
				return defKindPrimitive
			default:
				return defKindUnknown
			}
		case *binaryExpr:
			switch e.op {
			case "=", ",":
				return kindOf(e.right)
			case "&&", "||", "??":
				lk := kindOf(e.left)
				if lk == kindOf(e.right) {
					return lk
				}
				return defKindUnknown
			default:
				return defKindPrimitive
			}
		case *conditionalExpr:
			yk := kindOf(e.yes)
			if yk == kindOf(e.no) {
				return yk
			}
			return defKindUnknown
		case *memberExpr:
			if lit, ok := e.key.(*litExpr); ok {
				if s, ok := lit.value.(jsString); ok && u16EqualASCII(s.val, "length") && kindOf(e.target) == defKindArray {
					return defKindPrimitive
				}
			}
			return defKindUnknown
		case *callExpr:
			if nativeSplit && !e.construct {
				if mem, ok := e.fn.(*memberExpr); ok {
					if tl, ok := mem.target.(*litExpr); ok {
						if _, isStr := tl.value.(jsString); isStr {
							if kl, ok := mem.key.(*litExpr); ok {
								if ks, ok := kl.value.(jsString); ok && u16EqualASCII(ks.val, "split") {
									allLit := true
									for _, a := range e.args {
										if _, ok := a.(*litExpr); !ok {
											allLit = false
											break
										}
									}
									if allLit {
										return defKindArray
									}
								}
							}
						}
					}
				}
			}
			return defKindUnknown
		default:
			return defKindUnknown
		}
	}

	entries, has := names[name]
	result := defKindUnknown
	if !has {
		if name == "undefined" || name == "NaN" || name == "Infinity" {
			result = defKindPrimitive
		}
	} else if len(entries) == 1 && writeCounts[name] == 1 {
		offset := entries[0].offset
		first := newLexer(si.source, offset)
		scans.scan(first, true)
		if first.tag != tagFunction && first.tag != tagLBrace {
			tokens := si.slice(offset, scans)
			expr := func() (res exprNode) {
				defer func() {
					if r := recover(); r != nil {
						if _, ok := r.(*UnsupportedPlayerError); ok {
							res = nil
						} else {
							panic(r)
						}
					}
				}()
				return newParser(tokens, si.source, si.compilationBudget).completeExpression()
			}()
			if expr != nil {
				result = kindOf(expr)
			}
		}
	}
	if result != defKindUnknown || len(resolving) == 1 {
		known[name] = result
	}
	return result
}

func (si *sourceIndex) argumentReferences(offset int, scans *scanBudget, closing, opening string) srcReferences {
	lx := newLexer(si.source, offset)
	references := make(map[string]struct{})
	lengths := make(map[string]struct{})
	previous := true
	prevTag := scanTagCode(u16FromASCII(opening), 0, len(opening))
	closingTag := scanTagCode(u16FromASCII(closing), 0, len(closing))
	depth := 0
	count := 0
	functionDepth := -1
	functionBody := false
	paramsClosed := false
	refName := ""
	hasRef := false
	beforeRef := -1

	for {
		scans.scan(lx, previous)
		count++
		if count > 150_000 {
			unsupported("Initialization call limit exceeded")
		}
		if lx.kind == -1 {
			unsupported("Unclosed initialization call")
		}
		tg := lx.tag
		if hasRef {
			proj := newLexer(si.source, lx.p)
			isLen := false
			if tg == tagDot {
				scans.scan(proj, false)
				isLen = proj.tag == tagLength
			} else if tg == tagLBracket {
				scans.scan(proj, true)
				if proj.kind == 1 && proj.text() == "length" {
					scans.scan(proj, false)
					isLen = proj.tag == tagRBracket
				}
			}
			if !(tg == tagColon && (beforeRef == tagLBrace || beforeRef == tagComma)) {
				if isLen {
					lengths[refName] = struct{}{}
				} else {
					references[refName] = struct{}{}
				}
			}
			hasRef = false
		}
		if tg == tagFunction && functionDepth < 0 {
			functionDepth = depth
		}
		if lx.kind == 0 && functionDepth < 0 && prevTag != tagDot && scanIdentifier(si.source, lx.offset, lx.end) {
			refName = lx.text()
			hasRef = true
			beforeRef = prevTag
		}
		if lx.kind == 0 {
			if functionDepth >= 0 {
				if !functionBody && tg == tagRParen && depth == functionDepth+1 {
					paramsClosed = true
				}
				if !functionBody && paramsClosed && tg == tagLBrace && depth == functionDepth {
					functionBody = true
				} else if functionBody && tg == tagRBrace && depth == functionDepth+1 {
					functionDepth = -1
					functionBody = false
					paramsClosed = false
				}
			}
			if depth == 0 && tg == closingTag {
				return srcReferences{names: references, lengths: lengths, end: lx.p}
			}
			switch tg {
			case tagLParen, tagLBracket, tagLBrace:
				depth++
			case tagRParen, tagRBracket, tagRBrace:
				depth--
			}
		}
		previous = lx.regexAfter
		prevTag = tg
	}
}

func (si *sourceIndex) referenceBase(offset int, scans *scanBudget) *srcReference {
	lx := newLexer(si.source, offset)
	previous := true
	count := 0
	next := func() bool {
		count++
		if count > 1024 {
			return false
		}
		scans.scan(lx, previous)
		previous = lx.regexAfter
		return true
	}
	if !next() {
		return nil
	}
	groups := 0
	for lx.tag == tagLParen {
		groups++
		if !next() {
			return nil
		}
	}
	_, isPrim := primitiveTags[lx.tag]
	if lx.kind != 0 || !scanIdentifier(si.source, lx.offset, lx.end) || isPrim {
		return nil
	}
	base := lx.text()
	projected := false
	if !next() {
		return &srcReference{name: base, projected: projected}
	}
	for lx.tag == tagDot || lx.tag == tagLBracket {
		projected = true
		if lx.tag == tagDot {
			if !next() {
				return &srcReference{name: base, projected: projected}
			}
			if lx.kind != 0 || !scanIdentifier(si.source, lx.offset, lx.end) {
				return nil
			}
		} else {
			depth := 1
			for depth > 0 {
				if !next() {
					return &srcReference{name: base, projected: projected}
				}
				if lx.kind == -1 {
					return nil
				}
				if lx.tag == tagLBracket {
					depth++
				}
				if lx.tag == tagRBracket {
					depth--
				}
			}
		}
		if !next() {
			return &srcReference{name: base, projected: projected}
		}
	}
	for groups > 0 {
		if lx.tag != tagRParen {
			return nil
		}
		groups--
		if !next() {
			return &srcReference{name: base, projected: projected}
		}
	}
	_, isEnd := expressionEndTags[lx.tag]
	if lx.kind == -1 || isEnd {
		return &srcReference{name: base, projected: projected}
	}
	return nil
}

func (si *sourceIndex) releaseCompileState() {
	si.assignments = nil
	si.members = nil
	if si.hasParsedCache.CompareAndSwap(false, true) {
		si.parsedDefs.Store(&parsedDefsCache{entries: make(map[string]exprNode)})
	}
}

func (si *sourceIndex) hasDefinition(name string) bool {
	_, ok := si.definitions[name]
	return ok
}

func (si *sourceIndex) requireGlobalCall(offset int, name string) {
	bestOff := -1
	for _, a := range si.assignments {
		if a.offset <= offset && a.offset > bestOff {
			bestOff = a.offset
		}
	}
	if bestOff < 0 {
		unsupported("Cannot establish signature callee binding")
	}
	tokens := si.slice(bestOff, nil)
	if tokens[len(tokens)-1].offset <= offset {
		unsupported("Cannot establish signature callee binding")
	}
	for _, tok := range tokens {
		if tok.offset >= offset {
			break
		}
		if tok.kind != 0 || tok.text != "function" {
			continue
		}
		enc := si.slice(tok.offset, nil)
		if enc[len(enc)-1].offset <= offset {
			continue
		}
		fn, ok := newParser(enc, si.source, si.compilationBudget).completeExpression().(*functionExpr)
		if !ok {
			unsupported("Cannot establish signature callee binding")
		}
		if _, sh := fn.slots[name]; sh {
			unsupported("Shadowed signature callee")
		}
		pending := []syntaxNode{fn.body}
		for len(pending) > 0 {
			node := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if ts, ok := node.(*tryStmt); ok && ts.hasCatch && ts.catchName == name {
				unsupported("Shadowed signature callee")
			}
			if _, isFn := node.(*functionExpr); !isFn {
				syntaxChildren(node, func(ch syntaxNode) {
					pending = append(pending, ch)
				})
			}
		}
	}
}

func (si *sourceIndex) definition(name string, budget *compilationBudget) exprNode {
	if budget == nil {
		budget = &compilationBudget{}
	}
	if cache := si.parsedDefs.Load(); cache != nil {
		if expr, ok := cache.entries[name]; ok {
			return expr
		}
	}
	offset, ok := si.definitions[name]
	if !ok {
		unsupported("Missing dependency '" + name + "'")
	}
	if offset == defAmbiguous {
		unsupported("Ambiguous dependency '" + name + "'")
	}
	if offset == defMutated {
		unsupported("Externally mutated dependency '" + name + "'")
	}
	tokens := si.slice(offset, nil)
	expr := newParser(tokens, si.source, budget).completeExpression()
	if si.hasParsedCache.Load() {
		for {
			prev := si.parsedDefs.Load()
			if prev == nil {
				break
			}
			if existing, ok := prev.entries[name]; ok {
				return existing
			}
			if len(prev.entries) >= 512 || len(tokens) > 500_000-prev.tokens {
				break
			}
			nextEntries := make(map[string]exprNode, len(prev.entries)+1)
			for k, v := range prev.entries {
				nextEntries[k] = v
			}
			nextEntries[name] = expr
			next := &parsedDefsCache{entries: nextEntries, tokens: prev.tokens + len(tokens)}
			if si.parsedDefs.CompareAndSwap(prev, next) {
				break
			}
		}
	}
	return expr
}

func (si *sourceIndex) parseAt(offset int, budget *compilationBudget) exprNode {
	return newParser(si.slice(offset, nil), si.source, budget).completeExpression()
}

func (si *sourceIndex) slice(offset int, scans *scanBudget) []token {
	lx := newLexer(si.source, offset)
	var tokens []token
	depth := 0
	for {
		var prev *string
		if len(tokens) > 0 {
			c := tokens[len(tokens)-1].context()
			prev = &c
		}
		var tok token
		if scans != nil {
			tok = scans.next(lx, prev)
		} else {
			tok = lx.next(prev)
		}
		if tok.kind == -1 || (tok.kind == 0 && depth == 0 && (tok.text == "," || tok.text == ";" || tok.text == ")" || tok.text == "}")) {
			tokens = append(tokens, token{text: "<eof>", kind: -1, offset: tok.offset})
			return tokens
		}
		if tok.kind == 0 {
			switch tok.text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			}
		}
		if depth > 128 {
			unsupported("Source nesting limit exceeded")
		}
		if len(tokens) >= 150_000 {
			unsupported("Definition token limit exceeded")
		}
		tokens = append(tokens, tok)
	}
}

func (si *sourceIndex) classFunction(name string, budget *compilationBudget) *functionExpr {
	var match *srcAssignment
	for i := range si.assignments {
		if isClassTarget(si.assignments[i].lhs, name) {
			if match != nil {
				unsupported("Missing or ambiguous n class '" + name + "'")
			}
			match = &si.assignments[i]
		}
	}
	if match == nil {
		unsupported("Missing or ambiguous n class '" + name + "'")
	}
	fn, ok := si.parseAt(match.offset, budget).(*functionExpr)
	if !ok {
		unsupported("Unsupported n class")
	}
	return fn
}

func (si *sourceIndex) method(name, methodName string, rt *jsRuntime) *functionExpr {
	var methods []*functionExpr
	for _, entry := range si.members {
		target, ok := si.targetExpression(entry.lhs).(*memberExpr)
		if !ok {
			continue
		}
		parent, ok := target.target.(*memberExpr)
		if !ok {
			continue
		}
		root, ok := parent.target.(*memberExpr)
		if !ok {
			continue
		}
		if !exprEqual(root.target, newID("g")) || !exprEqual(root.key, litStrASCII(name)) {
			continue
		}
		pKey, ok1 := rt.expression(parent.key, nil).(jsString)
		mKey, ok2 := rt.expression(target.key, nil).(jsString)
		if ok1 && ok2 && u16EqualASCII(pKey.val, "prototype") && u16EqualASCII(mKey.val, methodName) {
			fn, ok := si.parseAt(entry.offset, rt.compilationBudget).(*functionExpr)
			if !ok {
				unsupported("Invalid n method")
			}
			methods = append(methods, fn)
		}
	}
	if len(methods) != 1 {
		unsupported("Missing or ambiguous n " + methodName + " method for '" + name + "'")
	}
	return methods[0]
}
