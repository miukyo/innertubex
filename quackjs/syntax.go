package quackjs

import (
	"strconv"
	"strings"
)

type token struct {
	text            string
	raw             u16str
	kind            int // -1=eof, 0=punct/ident/kw, 1=string, 2=number, 3=regex, 4=template
	offset          int
	lineBreakBefore bool
}

func (t token) context() string {
	if t.kind == 0 {
		return t.text
	}
	return "<value>"
}

const (
	ctxClosingMask     = 255
	ctxToken           = 1
	ctxRegexAfter      = 1 << 8
	ctxFunctionExpr    = 1 << 9
	ctxFunctionDecl    = 1 << 10
	ctxSwitchBody      = 1 << 11
	ctxCaseHeader      = 1 << 12
)

var asciiCharFlags = func() [128]int {
	var arr [128]int
	for c := 'A'; c <= 'Z'; c++ {
		arr[c] = 1 | 2 | 4
	}
	for c := 'a'; c <= 'z'; c++ {
		arr[c] = 1 | 2 | 4
	}
	arr['_'] = 1 | 2
	arr['$'] = 1 | 2
	for c := '0'; c <= '9'; c++ {
		arr[c] = 2 | 4
	}
	return arr
}()

var contextFlags = func() [tagLength + 1]int {
	var f [tagLength + 1]int
	for _, tg := range []int{
		tagEqual, tagComma, tagReturn, tagCase, tagBang, tagAnd, tagOr,
		tagQuestion, tagPlus, tagMinus, tagStar, tagCaret, tagAmp, tagPipe, tagThrow,
		tagStrictEqual, tagStrictNotEqual, tagEq, tagNe, '<', '>', tagLe, tagGe,
		'%', '/', tagPow, tagShl, tagShr, tagUshr, tagNullish,
		tagPlusAssign, tagMinusAssign, tagStarAssign, tagSlashAssign, tagModAssign,
		tagAmpAssign, tagPipeAssign, tagCaretAssign, tagShlAssign, tagShrAssign,
		tagUshrAssign, tagPowAssign, tagAndAssign, tagOrAssign, tagNullAssign,
		tagArrow, tagTypeof, tagVoid, tagDelete, tagNew, '~',
	} {
		f[tg] = ctxRegexAfter
	}
	for _, tg := range []int{
		tagFunction, tagLParen, tagLBracket, tagLBrace,
		tagRParen, tagRBracket, tagRBrace, tagSemi, tagElse,
		tagCatch, tagQuestion, tagColon, tagIdentifier, tagCase,
	} {
		f[tg] |= ctxToken
	}
	return f
}()

var regexPrefixSet = map[string]struct{}{
	"=": {}, "(": {}, "[": {}, ",": {}, ":": {}, ";": {}, "return": {}, "case": {}, "else": {},
	"!": {}, "&&": {}, "||": {}, "?": {}, "{": {}, "}": {}, "+": {}, "-": {}, "*": {}, "^": {},
	"&": {}, "|": {}, "throw": {}, "==": {}, "!=": {}, "===": {}, "!==": {}, "<": {}, ">": {},
	"<=": {}, ">=": {}, "%": {}, "/": {}, "**": {}, "<<": {}, ">>": {}, ">>>": {}, "??": {},
	"typeof": {}, "void": {}, "delete": {}, "new": {}, "in": {}, "instanceof": {}, "~": {},
}

// lexer scans JavaScript tokens lazily from a UTF-16 source slice.
type lexer struct {
	source          u16str
	p               int
	contexts        []int
	questions       []int
	started         bool
	statementStart  bool
	previousTag     int
	pendingFunction int
	pendingBody     int
	pendingSwitch   bool
	statementName   bool

	kind            int
	offset          int
	end             int
	tag             int
	hasCachedText   bool
	cachedText      string
	cachedRaw       u16str
	regexAfter      bool
	lineBreakBefore bool
}

func newLexer(source u16str, p int) *lexer {
	return &lexer{
		source:         source,
		p:              p,
		statementStart: p == 0,
		previousTag:    -1,
		kind:           -1,
		offset:         p,
		end:            p,
		tag:            -1,
		regexAfter:     true,
	}
}

func (l *lexer) text() string {
	if !l.hasCachedText {
		switch l.kind {
		case -1:
			l.cachedText = "<eof>"
			l.cachedRaw = u16FromASCII("<eof>")
		case 1:
			raw := l.decodedString()
			l.cachedRaw = raw
			l.cachedText = u16ToKey(raw)
		default:
			raw := l.source[l.offset:l.end]
			l.cachedRaw = raw
			l.cachedText = u16ToKey(raw)
		}
		l.hasCachedText = true
	}
	return l.cachedText
}

func (l *lexer) raw() u16str {
	if !l.hasCachedText {
		_ = l.text()
	}
	return l.cachedRaw
}

func (l *lexer) materialize() token {
	return token{
		text:            l.text(),
		raw:             l.raw(),
		kind:            l.kind,
		offset:          l.offset,
		lineBreakBefore: l.lineBreakBefore,
	}
}

func (l *lexer) next(previous *string) token {
	var allowed bool
	if l.started {
		allowed = l.regexAfter
	} else if previous == nil {
		allowed = true
	} else {
		_, allowed = regexPrefixSet[*previous]
	}
	l.scan(allowed)
	return l.materialize()
}

func (l *lexer) tokens() []token {
	var out []token
	for {
		var prev *string
		if len(out) > 0 {
			c := out[len(out)-1].context()
			prev = &c
		}
		t := l.next(prev)
		out = append(out, t)
		if len(out) > 150_000 {
			unsupported("Transform definition exceeds token limit")
		}
		if t.kind == -1 {
			return out
		}
	}
}

func (l *lexer) finish(start, tokenKind int, name bool, tokenTag int) {
	l.offset = start
	l.end = l.p
	l.kind = tokenKind
	l.tag = tokenTag
	l.hasCachedText = false
	l.updateContext(name)
}

func (l *lexer) decodedString() u16str {
	saved := l.p
	l.p = l.offset + 1
	defer func() { l.p = saved }()
	return l.quoted(l.source[l.offset], true)
}

func (l *lexer) isText(value string) bool {
	return l.end-l.offset == len(value) && u16RegionMatchesASCII(l.source, l.offset, value)
}

func (l *lexer) updateContext(name bool) {
	wasStatementStart := l.statementStart
	memberName := name && (l.previousTag == tagDot || l.previousTag == tagOptional)
	if l.tag != tagFunction && l.tag != tagLParen && l.tag != tagStar && !name {
		l.pendingFunction = 0
	}
	if l.kind != 0 || memberName {
		l.pendingBody = 0
		l.pendingSwitch = false
		l.regexAfter = false
		l.statementStart = false
	} else {
		flags := 0
		if l.tag >= 0 && l.tag < len(contextFlags) {
			flags = contextFlags[l.tag]
		}
		if flags&ctxToken != 0 {
			l.updateSpecialContext()
		} else {
			l.pendingBody = 0
			l.pendingSwitch = false
			l.regexAfter = flags&ctxRegexAfter != 0
			l.statementStart = false
		}
	}
	if len(l.contexts) > 1024 {
		unsupported("Source nesting limit exceeded")
	}
	l.statementName = wasStatementStart && name
	if memberName {
		l.previousTag = tagIdentifier
	} else {
		l.previousTag = l.tag
	}
	l.started = true
}

func (l *lexer) updateSpecialContext() {
	body := l.pendingBody
	switchBody := l.pendingSwitch
	l.pendingBody = 0
	l.pendingSwitch = false
	switch l.tag {
	case tagFunction:
		if l.statementStart || (l.lineBreakBefore && !l.regexAfter) {
			l.pendingFunction = ctxFunctionDecl
		} else {
			l.pendingFunction = ctxFunctionExpr
		}
		l.regexAfter = false
		l.statementStart = false
	case tagLParen:
		control := 0
		switch l.previousTag {
		case tagIf, tagWhile, tagFor, tagSwitch, tagCatch, tagWith:
			control = ctxRegexAfter
		}
		sw := 0
		if l.previousTag == tagSwitch {
			sw = ctxSwitchBody
		}
		l.contexts = append(l.contexts, tagRParen|control|l.pendingFunction|sw)
		l.pendingFunction = 0
		l.regexAfter = true
		l.statementStart = false
	case tagLBracket:
		l.contexts = append(l.contexts, tagRBracket)
		l.regexAfter = true
		l.statementStart = false
	case tagLBrace:
		block := body != 0 || l.statementStart || (l.lineBreakBefore && !l.regexAfter) ||
			l.previousTag == tagArrow || (l.previousTag == tagReturn && l.lineBreakBefore)
		var after bool
		if body != 0 {
			after = body == ctxFunctionDecl
		} else {
			after = block && l.previousTag != tagArrow
		}
		flag := tagRBrace
		if after {
			flag |= ctxRegexAfter
		}
		if switchBody {
			flag |= ctxSwitchBody
		}
		l.contexts = append(l.contexts, flag)
		l.regexAfter = true
		l.statementStart = block
	case tagRParen, tagRBracket, tagRBrace:
		top := 0
		if len(l.contexts) > 0 {
			top = l.contexts[len(l.contexts)-1]
		}
		ctx := 0
		if top&ctxClosingMask == l.tag {
			l.contexts = l.contexts[:len(l.contexts)-1]
			ctx = top
		}
		for len(l.questions) > 0 && l.questions[len(l.questions)-1] > len(l.contexts) {
			l.questions = l.questions[:len(l.questions)-1]
		}
		if ctx != 0 {
			l.regexAfter = ctx&ctxRegexAfter != 0
		} else {
			l.regexAfter = l.tag == tagRBrace
		}
		l.pendingBody = ctx & (ctxFunctionExpr | ctxFunctionDecl)
		l.pendingSwitch = ctx&ctxSwitchBody != 0 && l.tag == tagRParen
		l.statementStart = l.regexAfter
	case tagSemi, tagElse, tagCatch:
		l.regexAfter = true
		l.statementStart = true
	case tagQuestion:
		l.questions = append(l.questions, len(l.contexts))
		l.regexAfter = true
		l.statementStart = false
	case tagColon:
		conditional := len(l.questions) > 0 && l.questions[len(l.questions)-1] == len(l.contexts)
		if conditional {
			l.questions = l.questions[:len(l.questions)-1]
		}
		caseHeader := !conditional && len(l.contexts) > 0 && l.contexts[len(l.contexts)-1]&ctxCaseHeader != 0
		if caseHeader {
			l.contexts[len(l.contexts)-1] &^= ctxCaseHeader
		}
		l.regexAfter = true
		l.statementStart = !conditional && (l.statementName || caseHeader)
	default:
		if l.tag == tagIdentifier && (l.isText("do") || l.isText("try") || l.isText("finally")) {
			l.regexAfter = true
			l.statementStart = true
		} else if len(l.contexts) > 0 && l.contexts[len(l.contexts)-1]&ctxSwitchBody != 0 &&
			(l.tag == tagCase || (l.tag == tagIdentifier && l.isText("default"))) {
			l.contexts[len(l.contexts)-1] |= ctxCaseHeader
			l.regexAfter = true
			l.statementStart = false
		} else {
			flags := 0
			if l.tag >= 0 && l.tag < len(contextFlags) {
				flags = contextFlags[l.tag]
			}
			l.regexAfter = flags&ctxRegexAfter != 0 || (l.tag == tagIdentifier && (l.isText("in") || l.isText("instanceof")))
			l.statementStart = false
		}
	}
}

func (l *lexer) scan(regexAllowed bool) {
	l.lineBreakBefore = false
	src := l.source
	n := len(src)
	for l.p < n {
		cur := src[l.p]
		if jsWhitespace(cur) {
			if jsLineTerminator(cur) {
				l.lineBreakBefore = true
			}
			l.p++
			continue
		}
		if cur == '/' && l.p+1 < n {
			if src[l.p+1] == '/' {
				for l.p < n && !jsLineTerminator(src[l.p]) {
					l.p++
				}
				continue
			}
			if src[l.p+1] == '*' {
				end := u16IndexASCII(src, "*/", l.p+2)
				if end < 0 {
					unsupported("Unclosed comment")
				}
				for i := l.p + 2; i < end; i++ {
					if jsLineTerminator(src[i]) {
						l.lineBreakBefore = true
					}
				}
				l.p = end + 2
				continue
			}
		}
		break
	}
	start := l.p
	if l.p == n {
		l.finish(l.p, -1, false, 0)
		return
	}
	c := src[l.p]
	l.p++
	if c == '`' {
		for l.p < n {
			ch := src[l.p]
			l.p++
			if ch == '\\' {
				if l.p < n {
					l.p++
				}
				continue
			}
			if ch == '`' {
				l.finish(start, 4, false, -5)
				return
			}
			if ch == '$' && l.p < n && src[l.p] == '{' {
				unsupported("Template interpolation is unsupported")
			}
		}
		unsupported("Unclosed template literal")
	}
	if c == '\'' || c == '"' {
		_ = l.quoted(c, false)
		l.finish(start, 1, false, -2)
		return
	}
	if c == '\\' {
		unsupported("Escaped identifiers are unsupported")
	}
	if isIdentStart(c) {
		for l.p < n && isIdentPart(src[l.p]) {
			l.p++
		}
		tg := tagIdentifier
		if l.p-start == 1 {
			if c < 128 {
				tg = int(c)
			}
		} else {
			tg = scanTagCode(src, start, l.p)
		}
		l.finish(start, 0, true, tg)
		return
	}
	if isDecDigit(c) || (c == '.' && l.p < n && isDecDigit(src[l.p])) {
		if c == '0' && l.p < n && (src[l.p] == 'x' || src[l.p] == 'X' || src[l.p] == 'b' || src[l.p] == 'B' || src[l.p] == 'o' || src[l.p] == 'O') {
			l.p++
			for l.p < n && isLetterOrDigit(src[l.p]) {
				l.p++
			}
		} else {
			for l.p < n && isDecDigit(src[l.p]) {
				l.p++
			}
			if c != '.' && l.p < n && src[l.p] == '.' {
				l.p++
				for l.p < n && isDecDigit(src[l.p]) {
					l.p++
				}
			}
			if l.p < n && (src[l.p] == 'e' || src[l.p] == 'E') {
				l.p++
				if l.p < n && (src[l.p] == '+' || src[l.p] == '-') {
					l.p++
				}
				for l.p < n && isDecDigit(src[l.p]) {
					l.p++
				}
			}
			for l.p < n && isLetterOrDigit(src[l.p]) {
				l.p++
			}
		}
		l.finish(start, 2, false, -3)
		return
	}
	if c == '/' && regexAllowed {
		bracket := false
		for l.p < n {
			ch := src[l.p]
			l.p++
			if ch == '\\' {
				l.p++
				continue
			}
			if ch == '[' {
				bracket = true
			}
			if ch == ']' {
				bracket = false
			}
			if ch == '/' && !bracket {
				for l.p < n && isUnicodeLetter(src[l.p]) {
					l.p++
				}
				l.finish(start, 3, false, -4)
				return
			}
			if jsLineTerminator(ch) {
				unsupported("Unclosed regex")
			}
		}
		unsupported("Unclosed regex")
	}
	l.finish(start, 0, false, l.operatorTag(c))
}

func (l *lexer) operatorChar(c uint16) bool {
	if l.p == len(l.source) || l.source[l.p] != c {
		return false
	}
	l.p++
	return true
}

func (l *lexer) operatorTag(c uint16) int {
	switch c {
	case '=':
		if l.operatorChar('=') {
			if l.operatorChar('=') {
				return tagStrictEqual
			}
			return tagEq
		}
		if l.operatorChar('>') {
			return tagArrow
		}
	case '!':
		if l.operatorChar('=') {
			if l.operatorChar('=') {
				return tagStrictNotEqual
			}
			return tagNe
		}
	case '<':
		if l.operatorChar('<') {
			if l.operatorChar('=') {
				return tagShlAssign
			}
			return tagShl
		}
		if l.operatorChar('=') {
			return tagLe
		}
	case '>':
		if l.operatorChar('>') {
			if l.operatorChar('>') {
				if l.operatorChar('=') {
					return tagUshrAssign
				}
				return tagUshr
			}
			if l.operatorChar('=') {
				return tagShrAssign
			}
			return tagShr
		}
		if l.operatorChar('=') {
			return tagGe
		}
	case '&':
		if l.operatorChar('&') {
			if l.operatorChar('=') {
				return tagAndAssign
			}
			return tagAnd
		}
		if l.operatorChar('=') {
			return tagAmpAssign
		}
	case '|':
		if l.operatorChar('|') {
			if l.operatorChar('=') {
				return tagOrAssign
			}
			return tagOr
		}
		if l.operatorChar('=') {
			return tagPipeAssign
		}
	case '?':
		if l.operatorChar('?') {
			if l.operatorChar('=') {
				return tagNullAssign
			}
			return tagNullish
		}
		if l.operatorChar('.') {
			return tagOptional
		}
	case '+':
		if l.operatorChar('+') {
			return tagInc
		}
		if l.operatorChar('=') {
			return tagPlusAssign
		}
	case '-':
		if l.operatorChar('-') {
			return tagDec
		}
		if l.operatorChar('=') {
			return tagMinusAssign
		}
	case '*':
		if l.operatorChar('*') {
			if l.operatorChar('=') {
				return tagPowAssign
			}
			return tagPow
		}
		if l.operatorChar('=') {
			return tagStarAssign
		}
	case '/':
		if l.operatorChar('=') {
			return tagSlashAssign
		}
	case '%':
		if l.operatorChar('=') {
			return tagModAssign
		}
	case '^':
		if l.operatorChar('=') {
			return tagCaretAssign
		}
	case '.':
		if l.p+1 < len(l.source) && l.source[l.p] == '.' && l.source[l.p+1] == '.' {
			l.p += 2
			return tagSpread
		}
	}
	if c < 128 {
		return int(c)
	}
	return tagIdentifier
}

func isIdentStart(c uint16) bool {
	if c < 128 {
		return asciiCharFlags[c]&1 != 0
	}
	return isUnicodeLetter(c)
}

func isIdentPart(c uint16) bool {
	if c < 128 {
		return asciiCharFlags[c]&2 != 0
	}
	return isUnicodeLetterOrDigit(c)
}

func isDecDigit(c uint16) bool {
	if c < 128 {
		return c >= '0' && c <= '9'
	}
	return isUnicodeDigit(c)
}

func isLetterOrDigit(c uint16) bool {
	if c < 128 {
		return asciiCharFlags[c]&4 != 0
	}
	return isUnicodeLetterOrDigit(c)
}

func (l *lexer) quoted(quote uint16, decode bool) u16str {
	var result u16str
	src := l.source
	n := len(src)
	for l.p < n {
		ch := src[l.p]
		l.p++
		if ch == quote {
			return result
		}
		if ch == '\\' {
			if l.p == n {
				unsupported("Unclosed string escape")
			}
			ch = src[l.p]
			l.p++
			switch ch {
			case 'n':
				if decode {
					result = append(result, '\n')
				}
			case 'r':
				if decode {
					result = append(result, '\r')
				}
			case 't':
				if decode {
					result = append(result, '\t')
				}
			case 'b':
				if decode {
					result = append(result, '\b')
				}
			case 'f':
				if decode {
					result = append(result, 0x000C)
				}
			case 'v':
				if decode {
					result = append(result, 0x000B)
				}
			case '\n':
			case '\r':
				if l.p < n && src[l.p] == '\n' {
					l.p++
				}
			case 'x', 'u':
				length := 4
				if ch == 'x' {
					length = 2
				}
				if l.p+length > n {
					unsupported("Invalid string escape")
				}
				val := uint16(0)
				for i := 0; i < length; i++ {
					h := src[l.p+i]
					var d uint16
					switch {
					case h >= '0' && h <= '9':
						d = h - '0'
					case h >= 'a' && h <= 'f':
						d = h - 'a' + 10
					case h >= 'A' && h <= 'F':
						d = h - 'A' + 10
					default:
						unsupported("Invalid string escape")
					}
					val = val*16 + d
				}
				if decode {
					result = append(result, val)
				}
				l.p += length
			case '0':
				if l.p < n && isDecDigit(src[l.p]) {
					unsupported("Legacy octal string escape")
				}
				if decode {
					result = append(result, 0)
				}
			default:
				if ch >= '1' && ch <= '7' {
					unsupported("Legacy octal string escape")
				}
				if decode {
					result = append(result, ch)
				}
			}
		} else {
			if ch == '\n' || ch == '\r' {
				unsupported("Unclosed string")
			}
			if decode {
				result = append(result, ch)
			}
		}
	}
	unsupported("Unclosed string")
	return nil
}

// AST nodes
type syntaxNode interface {
	isSyntaxNode()
}

type exprNode interface {
	syntaxNode
	isExprNode()
}

type stmtNode interface {
	syntaxNode
	isStmtNode()
}

type litExpr struct{ value jsValue }

func (*litExpr) isSyntaxNode() {}
func (*litExpr) isExprNode()   {}

func litStrASCII(s string) *litExpr { return &litExpr{value: jsStrASCII(s)} }
func litNum(v float64) *litExpr     { return &litExpr{value: jsNumber{val: v}} }
func litBool(v bool) *litExpr       { return &litExpr{value: jsBoolean{val: v}} }

type idExpr struct {
	name       string
	slot       int // -1 initially
	free       bool
	globalSlot int // -1 initially
}

func newID(name string) *idExpr {
	return &idExpr{name: name, slot: -1, globalSlot: -1}
}
func (*idExpr) isSyntaxNode() {}
func (*idExpr) isExprNode()   {}

type unaryExpr struct {
	op   string
	expr exprNode
}

func (*unaryExpr) isSyntaxNode() {}
func (*unaryExpr) isExprNode()   {}

type binaryExpr struct {
	op    string
	left  exprNode
	right exprNode
}

func (*binaryExpr) isSyntaxNode() {}
func (*binaryExpr) isExprNode()   {}

var assignmentOperators = map[string]struct{}{
	"=": {}, "+=": {}, "-=": {}, "*=": {}, "/=": {}, "%=": {},
	"&=": {}, "|=": {}, "^=": {}, "<<=": {}, ">>=": {}, ">>>=": {},
}

type conditionalExpr struct {
	test exprNode
	yes  exprNode
	no   exprNode
}

func (*conditionalExpr) isSyntaxNode() {}
func (*conditionalExpr) isExprNode()   {}

type memberExpr struct {
	target exprNode
	key    exprNode
}

func (*memberExpr) isSyntaxNode() {}
func (*memberExpr) isExprNode()   {}

type callExpr struct {
	fn        exprNode
	args      []exprNode
	construct bool
}

func (*callExpr) isSyntaxNode() {}
func (*callExpr) isExprNode()   {}

type updateExpr struct {
	op     string
	target exprNode
	prefix bool
}

func (*updateExpr) isSyntaxNode() {}
func (*updateExpr) isExprNode()   {}

type arrayExpr struct {
	items []exprNode
}

func (*arrayExpr) isSyntaxNode() {}
func (*arrayExpr) isExprNode()   {}

type objProp struct {
	key string
	val exprNode
}

type objectExpr struct {
	items []objProp
}

func (*objectExpr) isSyntaxNode() {}
func (*objectExpr) isExprNode()   {}

type functionExpr struct {
	params      []string
	body        *blockStmt
	name        string
	hasName     bool
	source      u16str
	sourceStart int
	sourceEnd   int

	slots          map[string]int
	parameterSlots []int
	thisSlot       int
	argumentsSlot  int
	nameSlot       int
	usesArguments  bool
	hasClosures    bool
	hotCharPlan    *hotCharacterPlan
}

func (*functionExpr) isSyntaxNode() {}
func (*functionExpr) isExprNode()   {}

func newFunctionExpr(params []string, body *blockStmt, name string, hasName bool, source u16str, sourceStart, sourceEnd int) *functionExpr {
	fn := &functionExpr{
		params:      params,
		body:        body,
		name:        name,
		hasName:     hasName,
		source:      source,
		sourceStart: sourceStart,
		sourceEnd:   sourceEnd,
		nameSlot:    -1,
	}
	var names []string
	nameSet := map[string]struct{}{}
	var ids []*idExpr
	catches := map[string]struct{}{}
	arguments := false
	closures := false

	pending := []syntaxNode{body}
	for len(pending) > 0 {
		node := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		switch n := node.(type) {
		case *idExpr:
			ids = append(ids, n)
			if n.name == "arguments" {
				arguments = true
			}
		case *varsStmt:
			for _, it := range n.items {
				if _, ok := nameSet[it.name]; !ok {
					nameSet[it.name] = struct{}{}
					names = append(names, it.name)
				}
			}
		case *tryStmt:
			if n.hasCatch {
				catches[n.catchName] = struct{}{}
			}
		case *functionExpr:
			closures = true
			continue // do not descend into nested functions
		}
		syntaxChildren(node, func(ch syntaxNode) {
			pending = append(pending, ch)
		})
	}

	slots := make(map[string]int, len(params)+len(names)+3)
	addSlot := func(s string) {
		if _, ok := slots[s]; !ok {
			slots[s] = len(slots)
		}
	}
	for _, p := range params {
		addSlot(p)
	}
	addSlot("this")
	addSlot("arguments")
	if hasName {
		addSlot(name)
	}
	for _, v := range names {
		addSlot(v)
	}
	fn.slots = slots
	fn.parameterSlots = make([]int, len(params))
	for i, p := range params {
		fn.parameterSlots[i] = slots[p]
	}
	fn.thisSlot = slots["this"]
	fn.argumentsSlot = slots["arguments"]
	paramSet := make(map[string]struct{}, len(params))
	for _, p := range params {
		paramSet[p] = struct{}{}
	}
	if hasName {
		_, inP := paramSet[name]
		_, inN := nameSet[name]
		if !inP && !inN && name != "arguments" {
			fn.nameSlot = slots[name]
		}
	}
	for _, id := range ids {
		if _, shadowed := catches[id.name]; !shadowed {
			if s, ok := slots[id.name]; ok {
				id.slot = s
				id.free = false
			} else {
				id.slot = -1
				id.free = true
			}
		}
	}
	_, argsInParams := paramSet["arguments"]
	fn.usesArguments = arguments && !argsInParams
	fn.hasClosures = closures
	fn.hotCharPlan = compileHotCharacterPlan(fn)
	return fn
}

func (f *functionExpr) sourceText() (u16str, bool) {
	if f.source == nil || f.sourceStart < 0 || f.sourceEnd < f.sourceStart || f.sourceEnd > len(f.source) {
		return nil, false
	}
	if f.sourceEnd-f.sourceStart > 65_536 {
		unsupported("Function string size limit exceeded")
	}
	return f.source[f.sourceStart:f.sourceEnd], true
}

// Statements
type blockStmt struct{ statements []stmtNode }

func (*blockStmt) isSyntaxNode() {}
func (*blockStmt) isStmtNode()   {}

type expressionStmt struct{ expr exprNode }

func (*expressionStmt) isSyntaxNode() {}
func (*expressionStmt) isStmtNode()   {}

type varDecl struct {
	name string
	init exprNode
}

type varsStmt struct{ items []varDecl }

func (*varsStmt) isSyntaxNode() {}
func (*varsStmt) isStmtNode()   {}

type ifStmt struct {
	test exprNode
	yes  stmtNode
	no   stmtNode
}

func (*ifStmt) isSyntaxNode() {}
func (*ifStmt) isStmtNode()   {}

type returnStmt struct{ expr exprNode }

func (*returnStmt) isSyntaxNode() {}
func (*returnStmt) isStmtNode()   {}

type throwStmt struct{ expr exprNode }

func (*throwStmt) isSyntaxNode() {}
func (*throwStmt) isStmtNode()   {}

type loopStmt struct {
	init    stmtNode
	test    exprNode
	update  exprNode
	body    stmtNode
	doFirst bool
}

func (*loopStmt) isSyntaxNode() {}
func (*loopStmt) isStmtNode()   {}

type jumpStmt struct {
	isContinue bool
	label      string
	hasLabel   bool
}

func (*jumpStmt) isSyntaxNode() {}
func (*jumpStmt) isStmtNode()   {}

type labelStmt struct {
	name string
	body stmtNode
}

func (*labelStmt) isSyntaxNode() {}
func (*labelStmt) isStmtNode()   {}

type tryStmt struct {
	body      stmtNode
	catchName string
	hasCatch  bool
	handler   stmtNode
	finalizer stmtNode
}

func (*tryStmt) isSyntaxNode() {}
func (*tryStmt) isStmtNode()   {}

type switchCase struct {
	key        exprNode
	statements []stmtNode
}

type switchStmt struct {
	expr  exprNode
	cases []switchCase
}

func (*switchStmt) isSyntaxNode() {}
func (*switchStmt) isStmtNode()   {}

type emptyStmtType struct{}

func (emptyStmtType) isSyntaxNode() {}
func (emptyStmtType) isStmtNode()   {}

var emptyStmt stmtNode = emptyStmtType{}

func jsLitEqual(a, b jsValue) bool {
	switch x := a.(type) {
	case jsString:
		y, ok := b.(jsString)
		return ok && u16Equal(x.val, y.val)
	case jsNumber:
		y, ok := b.(jsNumber)
		return ok && x.val == y.val
	case jsBoolean:
		y, ok := b.(jsBoolean)
		return ok && x.val == y.val
	case jsNullType:
		_, ok := b.(jsNullType)
		return ok
	case jsUndefinedType:
		_, ok := b.(jsUndefinedType)
		return ok
	case jsHoleType:
		_, ok := b.(jsHoleType)
		return ok
	default:
		if isUnsafelyComparable(a) || isUnsafelyComparable(b) {
			return false
		}
		return a == b
	}
}

func exprEqual(a, b exprNode) bool {
	if a == nil || b == nil {
		return a == b
	}
	switch x := a.(type) {
	case *litExpr:
		y, ok := b.(*litExpr)
		return ok && jsLitEqual(x.value, y.value)
	case *idExpr:
		y, ok := b.(*idExpr)
		return ok && x.name == y.name
	case *unaryExpr:
		y, ok := b.(*unaryExpr)
		return ok && x.op == y.op && exprEqual(x.expr, y.expr)
	case *binaryExpr:
		y, ok := b.(*binaryExpr)
		return ok && x.op == y.op && exprEqual(x.left, y.left) && exprEqual(x.right, y.right)
	case *conditionalExpr:
		y, ok := b.(*conditionalExpr)
		return ok && exprEqual(x.test, y.test) && exprEqual(x.yes, y.yes) && exprEqual(x.no, y.no)
	case *memberExpr:
		y, ok := b.(*memberExpr)
		return ok && exprEqual(x.target, y.target) && exprEqual(x.key, y.key)
	case *callExpr:
		y, ok := b.(*callExpr)
		if !ok || x.construct != y.construct || len(x.args) != len(y.args) || !exprEqual(x.fn, y.fn) {
			return false
		}
		for i := range x.args {
			if !exprEqual(x.args[i], y.args[i]) {
				return false
			}
		}
		return true
	case *updateExpr:
		y, ok := b.(*updateExpr)
		return ok && x.op == y.op && x.prefix == y.prefix && exprEqual(x.target, y.target)
	default:
		return false
	}
}

// Parser
var operatorPrecedence = map[string]int{
	",": 0, "=": 1, "+=": 1, "-=": 1, "*=": 1, "/=": 1, "%=": 1, "&=": 1, "|=": 1, "^=": 1,
	"<<=": 1, ">>=": 1, ">>>=": 1,
	"||": 3, "??": 3, "&&": 4, "|": 5, "^": 6, "&": 7,
	"==": 8, "!=": 8, "===": 8, "!==": 8,
	"<": 9, ">": 9, "<=": 9, ">=": 9, "in": 9, "instanceof": 9,
	"<<": 10, ">>": 10, ">>>": 10,
	"+": 11, "-": 11, "*": 12, "/": 12, "%": 12, "**": 13,
}

type parser struct {
	tokens []token
	source u16str
	budget *compilationBudget
	p      int
	depth  int
}

func newParser(tokens []token, source u16str, budget *compilationBudget) *parser {
	if budget == nil {
		budget = &compilationBudget{}
	}
	budget.reserveSyntax(len(tokens))
	return &parser{tokens: tokens, source: source, budget: budget}
}

func (p *parser) cur() string { return p.tokens[p.p].text }

func (p *parser) take() token {
	if p.tokens[p.p].kind == -1 {
		unsupported("Unexpected end of transform definition")
	}
	tok := p.tokens[p.p]
	p.p++
	return tok
}

func (p *parser) accept(s string) bool {
	if p.tokens[p.p].kind == 0 && p.tokens[p.p].text == s {
		p.p++
		return true
	}
	return false
}

func (p *parser) expect(s string) {
	if !p.accept(s) {
		unsupported("Expected '" + s + "' at " + strconv.Itoa(p.tokens[p.p].offset) + ", got '" + p.cur() + "'")
	}
}

func isFirstIdentChar(u u16str) bool {
	if len(u) == 0 {
		return false
	}
	c := u[0]
	return isUnicodeLetter(c) || c == '_' || c == '$'
}

func (p *parser) identifier() string {
	if p.tokens[p.p].kind != 0 || !isFirstIdentChar(p.tokens[p.p].raw) {
		unsupported("Expected identifier, got '" + p.cur() + "'")
	}
	return p.take().text
}

func (p *parser) enterDepth() {
	p.depth++
	if p.depth > 128 {
		unsupported("Parsing depth limit exceeded")
	}
}

func (p *parser) leaveDepth() { p.depth-- }

func (p *parser) completeExpression() exprNode {
	e := p.expression(0)
	if p.tokens[p.p].kind != -1 {
		unsupported("Unexpected token '" + p.cur() + "'")
	}
	validateDepth(e, p.budget)
	return e
}

func (p *parser) expression(min int) exprNode {
	p.enterDepth()
	defer p.leaveDepth()
	left := p.prefix()
	for {
		if p.tokens[p.p].kind == 0 && p.cur() == "?" && min <= 2 {
			p.take()
			yes := p.expression(1)
			p.expect(":")
			left = &conditionalExpr{test: left, yes: yes, no: p.expression(2)}
			continue
		}
		if p.tokens[p.p].kind != 0 {
			break
		}
		prec, ok := operatorPrecedence[p.cur()]
		if !ok || prec < min {
			break
		}
		op := p.take().text
		nextMin := prec + 1
		if prec == 1 || op == "**" {
			nextMin = prec
		}
		left = &binaryExpr{op: op, left: left, right: p.expression(nextMin)}
	}
	return left
}

func (p *parser) prefix() exprNode {
	tok := p.take()
	text := tok.text
	if tok.kind == 1 {
		return p.postfix(&litExpr{value: jsString{val: tok.raw}})
	}
	if tok.kind == 2 {
		return p.postfix(litNum(parseNumberLiteral(text)))
	}
	if tok.kind == 3 {
		return p.postfix(&litExpr{value: &jsRegexValue{source: tok.raw}})
	}
	var base exprNode
	if tok.kind == 0 {
		switch text {
		case "!", "~", "+", "-", "typeof", "void", "delete":
			return &unaryExpr{op: text, expr: p.expression(14)}
		case "++", "--":
			return &updateExpr{op: text, target: p.expression(14), prefix: true}
		case "new":
			fn := p.prefixNew()
			var args []exprNode
			if p.accept("(") {
				args = p.arguments()
			}
			return p.postfix(&callExpr{fn: fn, args: args, construct: true})
		case "(":
			e := p.expression(0)
			p.expect(")")
			base = e
		case "[":
			var items []exprNode
			for !p.accept("]") {
				if p.accept(",") {
					items = append(items, &litExpr{value: jsHole})
					continue
				}
				items = append(items, p.expression(1))
				if !p.accept(",") {
					p.expect("]")
					break
				}
			}
			base = &arrayExpr{items: items}
		case "{":
			var items []objProp
			for !p.accept("}") {
				keyTok := p.take()
				key := keyTok.text
				if keyTok.kind == 2 {
					key = u16ToKey(jsValueText(jsNumber{val: parseNumberLiteral(keyTok.text)}))
				}
				p.expect(":")
				items = append(items, objProp{key: key, val: p.expression(1)})
				if !p.accept(",") {
					p.expect("}")
					break
				}
			}
			base = &objectExpr{items: items}
		case "function":
			start := tok.offset
			name := ""
			hasName := false
			if p.cur() != "(" {
				name = p.identifier()
				hasName = true
			}
			p.expect("(")
			var params []string
			for !p.accept(")") {
				params = append(params, p.identifier())
				if !p.accept(",") {
					p.expect(")")
					break
				}
			}
			body := p.block()
			endTok := p.tokens[p.p-1]
			end := endTok.offset + len(endTok.raw)
			base = newFunctionExpr(params, body, name, hasName, p.source, start, end)
		case "true":
			base = litBool(true)
		case "false":
			base = litBool(false)
		case "null":
			base = &litExpr{value: jsNull}
		default:
			if !isFirstIdentChar(tok.raw) {
				unsupported("Unsupported expression '" + text + "' at " + strconv.Itoa(tok.offset))
			}
			base = newID(text)
		}
	} else {
		unsupported("Unsupported expression '" + text + "' at " + strconv.Itoa(tok.offset))
	}
	return p.postfix(base)
}

func (p *parser) prefixNew() exprNode {
	var e exprNode = newID(p.identifier())
	for {
		if p.accept(".") {
			e = &memberExpr{target: e, key: litStrASCII(p.identifier())}
		} else if p.accept("[") {
			key := p.expression(0)
			p.expect("]")
			e = &memberExpr{target: e, key: key}
		} else {
			return e
		}
	}
}

func (p *parser) postfix(initial exprNode) exprNode {
	e := initial
	for {
		if p.accept(".") {
			e = &memberExpr{target: e, key: litStrASCII(p.identifier())}
		} else if p.accept("[") {
			key := p.expression(0)
			p.expect("]")
			e = &memberExpr{target: e, key: key}
		} else if p.accept("(") {
			e = &callExpr{fn: e, args: p.arguments()}
		} else if !p.tokens[p.p].lineBreakBefore && p.accept("++") {
			e = &updateExpr{op: "++", target: e, prefix: false}
		} else if !p.tokens[p.p].lineBreakBefore && p.accept("--") {
			e = &updateExpr{op: "--", target: e, prefix: false}
		} else {
			return e
		}
	}
}

func (p *parser) arguments() []exprNode {
	var args []exprNode
	for !p.accept(")") {
		args = append(args, p.expression(1))
		if !p.accept(",") {
			p.expect(")")
			break
		}
	}
	return args
}

func (p *parser) block() *blockStmt {
	p.enterDepth()
	defer p.leaveDepth()
	p.expect("{")
	var list []stmtNode
	for !p.accept("}") {
		if p.tokens[p.p].kind == -1 {
			unsupported("Unclosed block")
		}
		list = append(list, p.statement())
	}
	return &blockStmt{statements: list}
}

func (p *parser) vars() *varsStmt {
	var list []varDecl
	for {
		name := p.identifier()
		var init exprNode
		if p.accept("=") {
			init = p.expression(1)
		}
		list = append(list, varDecl{name: name, init: init})
		if !p.accept(",") {
			break
		}
	}
	return &varsStmt{items: list}
}

func (p *parser) condition() exprNode {
	p.expect("(")
	e := p.expression(0)
	p.expect(")")
	return e
}

func (p *parser) statement() stmtNode {
	p.enterDepth()
	defer p.leaveDepth()
	switch {
	case p.tokens[p.p].kind == 0 && p.cur() == "{":
		return p.block()
	case p.accept(";"):
		return emptyStmt
	case p.accept("var"):
		v := p.vars()
		p.accept(";")
		return v
	case p.accept("let") || p.accept("const"):
		unsupported("Block-scoped declarations are unsupported")
	case p.accept("if"):
		e := p.condition()
		yes := p.statement()
		var no stmtNode
		if p.accept("else") {
			no = p.statement()
		}
		return &ifStmt{test: e, yes: yes, no: no}
	case p.accept("return"):
		var e exprNode
		if !p.tokens[p.p].lineBreakBefore && p.tokens[p.p].kind != -1 && p.cur() != ";" && p.cur() != "}" {
			e = p.expression(0)
		}
		p.accept(";")
		return &returnStmt{expr: e}
	case p.accept("throw"):
		if p.tokens[p.p].lineBreakBefore {
			unsupported("Line terminator after throw")
		}
		e := p.expression(0)
		p.accept(";")
		return &throwStmt{expr: e}
	case p.accept("while"):
		return &loopStmt{test: p.condition(), body: p.statement()}
	case p.accept("do"):
		body := p.statement()
		p.expect("while")
		test := p.condition()
		p.accept(";")
		return &loopStmt{test: test, body: body, doFirst: true}
	case p.accept("for"):
		p.expect("(")
		var init stmtNode
		switch {
		case p.tokens[p.p].kind == 0 && p.cur() == ";":
		case p.accept("let") || p.accept("const"):
			unsupported("Block-scoped declarations are unsupported")
		case p.accept("var"):
			init = p.vars()
		default:
			init = &expressionStmt{expr: p.expression(0)}
		}
		p.expect(";")
		var test exprNode
		if !(p.tokens[p.p].kind == 0 && p.cur() == ";") {
			test = p.expression(0)
		}
		p.expect(";")
		var update exprNode
		if !(p.tokens[p.p].kind == 0 && p.cur() == ")") {
			update = p.expression(0)
		}
		p.expect(")")
		return &loopStmt{init: init, test: test, update: update, body: p.statement()}
	case p.accept("break"):
		hasLabel := false
		label := ""
		if !p.tokens[p.p].lineBreakBefore && p.tokens[p.p].kind != -1 && p.cur() != ";" && p.cur() != "}" {
			label = p.identifier()
			hasLabel = true
		}
		p.accept(";")
		return &jumpStmt{isContinue: false, label: label, hasLabel: hasLabel}
	case p.accept("continue"):
		hasLabel := false
		label := ""
		if !p.tokens[p.p].lineBreakBefore && p.tokens[p.p].kind != -1 && p.cur() != ";" && p.cur() != "}" {
			label = p.identifier()
			hasLabel = true
		}
		p.accept(";")
		return &jumpStmt{isContinue: true, label: label, hasLabel: hasLabel}
	case p.accept("try"):
		body := p.block()
		catchName := ""
		hasCatch := false
		var handler stmtNode
		if p.accept("catch") {
			p.expect("(")
			catchName = p.identifier()
			hasCatch = true
			p.expect(")")
			handler = p.block()
		}
		var finalizer stmtNode
		if p.accept("finally") {
			finalizer = p.block()
		}
		if handler == nil && finalizer == nil {
			unsupported("Invalid try statement")
		}
		return &tryStmt{body: body, catchName: catchName, hasCatch: hasCatch, handler: handler, finalizer: finalizer}
	case p.accept("switch"):
		expr := p.condition()
		p.expect("{")
		var cases []switchCase
		for !p.accept("}") {
			var key exprNode
			if p.accept("case") {
				key = p.expression(1)
			} else {
				p.expect("default")
			}
			p.expect(":")
			var stmts []stmtNode
			for p.cur() != "case" && p.cur() != "default" && p.cur() != "}" {
				stmts = append(stmts, p.statement())
			}
			cases = append(cases, switchCase{key: key, statements: stmts})
		}
		return &switchStmt{expr: expr, cases: cases}
	case p.accept("function"):
		unsupported("Function declarations are unsupported")
	case p.p+1 < len(p.tokens) && p.tokens[p.p+1].kind == 0 && p.tokens[p.p+1].text == ":":
		name := p.identifier()
		p.expect(":")
		return &labelStmt{name: name, body: p.statement()}
	default:
		e := p.expression(0)
		p.accept(";")
		return &expressionStmt{expr: e}
	}
	return emptyStmt
}

func parseNumberLiteral(text string) float64 {
	if len(text) > 1 && text[0] == '0' && text[1] >= '0' && text[1] <= '9' {
		unsupported("Legacy octal number literal")
	}
	if len(text) >= 2 && text[0] == '0' {
		lower := strings.ToLower(text[:2])
		if lower == "0x" || lower == "0b" || lower == "0o" {
			base := 16
			if lower == "0b" {
				base = 2
			} else if lower == "0o" {
				base = 8
			}
			v, err := strconv.ParseInt(text[2:], base, 64)
			if err != nil {
				unsupported("Unsupported number '" + text + "'")
			}
			return float64(v)
		}
	}
	// Reject Go's ParseFloat extensions (underscores, NaN, Inf, hex floats) for strict JS parity.
	if !isDecimalNumberU16(u16FromASCII(text)) {
		unsupported("Unsupported number '" + text + "'")
	}
	v, err := strconv.ParseFloat(text, 64)
	if err != nil && v == 0 {
		unsupported("Unsupported number '" + text + "'")
	}
	return v
}
