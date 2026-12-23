package quackjs

const (
	tagIdentifier         = 256
	tagEqual              = 61
	tagLParen             = 40
	tagRParen             = 41
	tagLBracket           = 91
	tagRBracket           = 93
	tagComma              = 44
	tagColon              = 58
	tagSemi               = 59
	tagBang               = 33
	tagQuestion           = 63
	tagLBrace             = 123
	tagRBrace             = 125
	tagPlus               = 43
	tagMinus              = 45
	tagStar               = 42
	tagCaret              = 94
	tagAmp                = 38
	tagPipe               = 124
	tagDot                = 46
	tagG                  = 103
	tagUshrAssign         = 257
	tagAndAssign          = 258
	tagOrAssign           = 259
	tagNullAssign         = 260
	tagStrictEqual        = 261
	tagStrictNotEqual     = 262
	tagUshr               = 263
	tagShlAssign          = 264
	tagShrAssign          = 265
	tagPowAssign          = 266
	tagArrow              = 267
	tagEq                 = 268
	tagNe                 = 269
	tagLe                 = 270
	tagGe                 = 271
	tagInc                = 272
	tagDec                = 273
	tagAnd                = 274
	tagOr                 = 275
	tagNullish            = 276
	tagShl                = 277
	tagShr                = 278
	tagPlusAssign         = 279
	tagMinusAssign        = 280
	tagStarAssign         = 281
	tagSlashAssign        = 282
	tagModAssign          = 283
	tagAmpAssign          = 284
	tagPipeAssign         = 285
	tagCaretAssign        = 286
	tagPow                = 287
	tagOptional           = 288
	tagSpread             = 289
	tagFunction           = 290
	tagIf                 = 291
	tagWhile              = 292
	tagFor                = 293
	tagSwitch             = 294
	tagCatch              = 295
	tagWith               = 296
	tagTypeof             = 297
	tagVoid               = 298
	tagDelete             = 299
	tagReturn             = 300
	tagThrow              = 301
	tagNew                = 302
	tagVar                = 303
	tagLet                = 304
	tagConst              = 305
	tagElse               = 306
	tagCase               = 307
	tagTrue               = 308
	tagFalse              = 309
	tagNull               = 310
	tagUndefined          = 311
	tagNaN                = 312
	tagInfinity           = 313
	tagSignatureTimestamp = 314
	tagLength             = 315
)

func scanTagCode(src u16str, start, end int) int {
	length := end - start
	if length == 1 {
		c := src[start]
		if c < 128 {
			return int(c)
		}
		return tagIdentifier
	}
	switch src[start] {
	case '!':
		if length == 3 && u16RegionMatchesASCII(src, start, "!==") {
			return tagStrictNotEqual
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "!=") {
			return tagNe
		}
	case '%':
		if length == 2 && u16RegionMatchesASCII(src, start, "%=") {
			return tagModAssign
		}
	case '&':
		if length == 3 && u16RegionMatchesASCII(src, start, "&&=") {
			return tagAndAssign
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "&&") {
			return tagAnd
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "&=") {
			return tagAmpAssign
		}
	case '*':
		if length == 3 && u16RegionMatchesASCII(src, start, "**=") {
			return tagPowAssign
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "*=") {
			return tagStarAssign
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "**") {
			return tagPow
		}
	case '+':
		if length == 2 && u16RegionMatchesASCII(src, start, "++") {
			return tagInc
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "+=") {
			return tagPlusAssign
		}
	case '-':
		if length == 2 && u16RegionMatchesASCII(src, start, "--") {
			return tagDec
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "-=") {
			return tagMinusAssign
		}
	case '.':
		if length == 3 && u16RegionMatchesASCII(src, start, "...") {
			return tagSpread
		}
	case '/':
		if length == 2 && u16RegionMatchesASCII(src, start, "/=") {
			return tagSlashAssign
		}
	case '<':
		if length == 3 && u16RegionMatchesASCII(src, start, "<<=") {
			return tagShlAssign
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "<=") {
			return tagLe
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "<<") {
			return tagShl
		}
	case '=':
		if length == 3 && u16RegionMatchesASCII(src, start, "===") {
			return tagStrictEqual
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "=>") {
			return tagArrow
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "==") {
			return tagEq
		}
	case '>':
		if length == 4 && u16RegionMatchesASCII(src, start, ">>>=") {
			return tagUshrAssign
		}
		if length == 3 && u16RegionMatchesASCII(src, start, ">>>") {
			return tagUshr
		}
		if length == 3 && u16RegionMatchesASCII(src, start, ">>=") {
			return tagShrAssign
		}
		if length == 2 && u16RegionMatchesASCII(src, start, ">=") {
			return tagGe
		}
		if length == 2 && u16RegionMatchesASCII(src, start, ">>") {
			return tagShr
		}
	case '?':
		if length == 3 && u16RegionMatchesASCII(src, start, "??=") {
			return tagNullAssign
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "??") {
			return tagNullish
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "?.") {
			return tagOptional
		}
	case 'I':
		if length == 8 && u16RegionMatchesASCII(src, start, "Infinity") {
			return tagInfinity
		}
	case 'N':
		if length == 3 && u16RegionMatchesASCII(src, start, "NaN") {
			return tagNaN
		}
	case '^':
		if length == 2 && u16RegionMatchesASCII(src, start, "^=") {
			return tagCaretAssign
		}
	case 'c':
		if length == 5 && u16RegionMatchesASCII(src, start, "catch") {
			return tagCatch
		}
		if length == 5 && u16RegionMatchesASCII(src, start, "const") {
			return tagConst
		}
		if length == 4 && u16RegionMatchesASCII(src, start, "case") {
			return tagCase
		}
	case 'd':
		if length == 6 && u16RegionMatchesASCII(src, start, "delete") {
			return tagDelete
		}
	case 'e':
		if length == 4 && u16RegionMatchesASCII(src, start, "else") {
			return tagElse
		}
	case 'f':
		if length == 8 && u16RegionMatchesASCII(src, start, "function") {
			return tagFunction
		}
		if length == 3 && u16RegionMatchesASCII(src, start, "for") {
			return tagFor
		}
		if length == 5 && u16RegionMatchesASCII(src, start, "false") {
			return tagFalse
		}
	case 'i':
		if length == 2 && u16RegionMatchesASCII(src, start, "if") {
			return tagIf
		}
	case 'l':
		if length == 3 && u16RegionMatchesASCII(src, start, "let") {
			return tagLet
		}
		if length == 6 && u16RegionMatchesASCII(src, start, "length") {
			return tagLength
		}
	case 'n':
		if length == 3 && u16RegionMatchesASCII(src, start, "new") {
			return tagNew
		}
		if length == 4 && u16RegionMatchesASCII(src, start, "null") {
			return tagNull
		}
	case 'r':
		if length == 6 && u16RegionMatchesASCII(src, start, "return") {
			return tagReturn
		}
	case 's':
		if length == 6 && u16RegionMatchesASCII(src, start, "switch") {
			return tagSwitch
		}
		if length == 18 && u16RegionMatchesASCII(src, start, "signatureTimestamp") {
			return tagSignatureTimestamp
		}
	case 't':
		if length == 6 && u16RegionMatchesASCII(src, start, "typeof") {
			return tagTypeof
		}
		if length == 5 && u16RegionMatchesASCII(src, start, "throw") {
			return tagThrow
		}
		if length == 4 && u16RegionMatchesASCII(src, start, "true") {
			return tagTrue
		}
	case 'u':
		if length == 9 && u16RegionMatchesASCII(src, start, "undefined") {
			return tagUndefined
		}
	case 'v':
		if length == 4 && u16RegionMatchesASCII(src, start, "void") {
			return tagVoid
		}
		if length == 3 && u16RegionMatchesASCII(src, start, "var") {
			return tagVar
		}
	case 'w':
		if length == 5 && u16RegionMatchesASCII(src, start, "while") {
			return tagWhile
		}
		if length == 4 && u16RegionMatchesASCII(src, start, "with") {
			return tagWith
		}
	case '|':
		if length == 3 && u16RegionMatchesASCII(src, start, "||=") {
			return tagOrAssign
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "||") {
			return tagOr
		}
		if length == 2 && u16RegionMatchesASCII(src, start, "|=") {
			return tagPipeAssign
		}
	}
	return tagIdentifier
}

type scanWindow struct {
	source   u16str
	starts   [96]int
	ends     [96]int
	kinds    [96]int
	retained [96]*token
	head     int
	size     int
}

func newScanWindow(source u16str) *scanWindow {
	return &scanWindow{source: source}
}

func (w *scanWindow) lastIndex() int { return w.size - 1 }

func (w *scanWindow) slot(index int) int { return (w.head + index) % 96 }

func (w *scanWindow) kind(index int) int { return w.kinds[w.slot(index)] }

func (w *scanWindow) tokenAt(index int) token {
	i := w.slot(index)
	if w.retained[i] == nil {
		var txt string
		var raw u16str
		if w.kinds[i] == 1 {
			lx := newLexer(w.source, w.starts[i])
			tok := lx.next(nil)
			txt = tok.text
			raw = tok.raw
		} else {
			raw = w.source[w.starts[i]:w.ends[i]]
			txt = u16ToKey(raw)
		}
		tok := token{text: txt, raw: raw, kind: w.kinds[i], offset: w.starts[i]}
		w.retained[i] = &tok
	}
	return *w.retained[i]
}

func (w *scanWindow) text(index int) string {
	return w.tokenAt(index).text
}

func (w *scanWindow) isText(index int, value string) bool {
	if index < 0 || index >= w.size {
		return false
	}
	i := w.slot(index)
	if w.kinds[i] == 1 {
		return w.text(index) == value
	}
	return w.ends[i]-w.starts[i] == len(value) && u16RegionMatchesASCII(w.source, w.starts[i], value)
}

func (w *scanWindow) identifier(index int) bool {
	i := w.slot(index)
	return w.kinds[i] == 0 && scanIdentifier(w.source, w.starts[i], w.ends[i])
}

func (w *scanWindow) retain(start, end int) []token {
	out := make([]token, end-start)
	for i := range out {
		out[i] = w.tokenAt(start + i)
	}
	return out
}

func (w *scanWindow) add(lx *lexer) {
	if w.size == 96 {
		w.head = (w.head + 1) % 96
	} else {
		w.size++
	}
	i := w.slot(w.size - 1)
	w.starts[i] = lx.offset
	w.ends[i] = lx.end
	w.kinds[i] = lx.kind
	w.retained[i] = nil
}

func scanIdentifier(src u16str, start, end int) bool {
	if start == end {
		return false
	}
	for i := start; i < end; i++ {
		c := src[i]
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || c == '$'
		isDigit := i > start && c >= '0' && c <= '9'
		if !isAlpha && !isDigit {
			return false
		}
	}
	return true
}
