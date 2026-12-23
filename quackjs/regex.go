package quackjs

type regexOpKind uint8

const (
	opPass regexOpKind = iota
	opChar
	opSave
	opAnchor
	opOptional
)

type regexOp struct {
	kind    regexOpKind
	test    func(uint16) bool
	min     int
	max     int
	lazy    bool
	slot    int
	isStart bool
	skip    int
}

type classPart struct {
	hasChar bool
	ch      uint16
	test    func(uint16) bool
}

type replaceMatch struct {
	start    int
	end      int
	captures []int
}

// boundedRegex implements the non-Unicode JS UTF-16 code-unit regex subset
// without calling Go's regexp engine.
type boundedRegex struct {
	runtime    *jsRuntime
	global     bool
	ignoreCase bool
	multiline  bool
	dotAll     bool
	ops        []regexOp
	groups     int
	repeats    int
	p          int
	end        int
	source     u16str
}

func newBoundedRegex(rt *jsRuntime, raw u16str) *boundedRegex {
	if len(raw) > 518 {
		unsupported("Regular expression size limit exceeded")
	}
	rt.tick(len(raw) * 2)
	rt.allocate(len(raw))
	for _, ch := range raw {
		if jsLineTerminator(ch) {
			unsupported("Raw line terminator in regular expression literal")
		}
	}
	end := u16LastIndexUnit(raw, '/', len(raw)-1)
	if len(raw) == 0 || raw[0] != '/' || end < 1 || end-1 > 512 {
		unsupported("Invalid regular expression literal")
	}
	r := &boundedRegex{
		runtime: rt,
		p:       1,
		end:     end,
		source:  raw,
	}
	for i := end + 1; i < len(raw); i++ {
		switch raw[i] {
		case 'g':
			if r.global {
				unsupported("Unsupported regular expression flags")
			}
			r.global = true
		case 'i':
			if r.ignoreCase {
				unsupported("Unsupported regular expression flags")
			}
			r.ignoreCase = true
		case 'm':
			if r.multiline {
				unsupported("Unsupported regular expression flags")
			}
			r.multiline = true
		case 's':
			if r.dotAll {
				unsupported("Unsupported regular expression flags")
			}
			r.dotAll = true
		default:
			unsupported("Unsupported regular expression flags")
		}
	}
	r.sequence(0)
	if r.p != r.end {
		unsupported("Invalid regular expression group")
	}
	return r
}

func (r *boundedRegex) emit(op regexOp) {
	if len(r.ops) >= 128 {
		unsupported("Regular expression instruction limit exceeded")
	}
	r.runtime.tick(1)
	r.runtime.allocate(1)
	r.ops = append(r.ops, op)
}

func (r *boundedRegex) next() uint16 {
	r.runtime.tick(1)
	if r.p >= r.end {
		unsupported("Incomplete regular expression")
	}
	ch := r.source[r.p]
	r.p++
	return ch
}

func (r *boundedRegex) sequence(depth int) {
	if depth > 16 {
		unsupported("Regular expression group depth limit exceeded")
	}
	for r.p < r.end && r.source[r.p] != ')' {
		c := r.next()
		switch c {
		case '(':
			begin := len(r.ops)
			r.emit(regexOp{kind: opPass})
			capture := -1
			if r.p < r.end && r.source[r.p] == '?' {
				r.p++
				if r.next() != ':' {
					unsupported("Unsupported regular expression special group")
				}
			} else {
				r.groups++
				if r.groups > 16 {
					unsupported("Regular expression capture limit exceeded")
				}
				capture = r.groups - 1
			}
			if capture >= 0 {
				r.emit(regexOp{kind: opSave, slot: capture * 2})
			}
			r.sequence(depth + 1)
			if r.next() != ')' {
				unsupported("Unclosed regular expression group")
			}
			if capture >= 0 {
				r.emit(regexOp{kind: opSave, slot: capture*2 + 1})
			}
			if r.p < r.end && (r.source[r.p] == '*' || r.source[r.p] == '+' || r.source[r.p] == '?' || r.source[r.p] == '{') {
				if r.next() != '?' {
					unsupported("Only optional regular expression groups are supported")
				}
				r.repeatLimit()
				reluctant := r.lazy()
				r.runtime.tick(len(r.ops) - begin)
				hasChar := false
				for i := begin; i < len(r.ops); i++ {
					if r.ops[i].kind == opChar {
						hasChar = true
						break
					}
				}
				if !hasChar {
					for len(r.ops) > begin {
						r.runtime.tick(1)
						r.ops = r.ops[:len(r.ops)-1]
					}
				} else {
					r.ops[begin] = regexOp{kind: opOptional, skip: len(r.ops), lazy: reluctant}
				}
			}
		case '^', '$':
			r.emit(regexOp{kind: opAnchor, isStart: c == '^'})
		case '|', '*', '+', '?', '{', '}', ']':
			unsupported("Unsupported regular expression syntax")
		default:
			var test func(uint16) bool
			switch c {
			case '[':
				test = r.characterClass()
			case '.':
				dotAll := r.dotAll
				test = func(ch uint16) bool { return dotAll || !jsLineTerminator(ch) }
			case '\\':
				test = r.escape(false).test
			case '/':
				unsupported("Unescaped regular expression delimiter")
			default:
				test = r.literal(c).test
			}
			minQ, maxQ := 1, 1
			reluctant := false
			if r.p < r.end && (r.source[r.p] == '*' || r.source[r.p] == '+' || r.source[r.p] == '?') {
				r.repeatLimit()
				switch r.next() {
				case '*':
					minQ, maxQ = 0, 65_536
				case '+':
					maxQ = 65_536
				case '?':
					minQ = 0
				}
				reluctant = r.lazy()
			}
			r.emit(regexOp{kind: opChar, test: test, min: minQ, max: maxQ, lazy: reluctant})
		}
	}
}

func (r *boundedRegex) repeatLimit() {
	r.repeats++
	if r.repeats > 1 {
		unsupported("Multiple regular expression quantifiers are unsupported")
	}
}

func (r *boundedRegex) lazy() bool {
	if r.p < r.end && r.source[r.p] == '?' {
		r.p++
		return true
	}
	return false
}

func (r *boundedRegex) fold(c uint16) uint16 {
	if r.ignoreCase && c >= 'a' && c <= 'z' {
		return c - 32
	}
	return c
}

func (r *boundedRegex) literal(c uint16) classPart {
	if r.ignoreCase && c > 127 {
		unsupported("Non-ASCII case-insensitive regular expression")
	}
	folded := r.fold(c)
	return classPart{
		hasChar: true,
		ch:      c,
		test:    func(ch uint16) bool { return r.fold(ch) == folded },
	}
}

func (r *boundedRegex) hex(count int) uint16 {
	value := uint16(0)
	for i := 0; i < count; i++ {
		c := r.next()
		var digit uint16
		switch {
		case c >= '0' && c <= '9':
			digit = c - '0'
		case c >= 'a' && c <= 'f':
			digit = c - 'a' + 10
		case c >= 'A' && c <= 'F':
			digit = c - 'A' + 10
		default:
			unsupported("Invalid regular expression escape")
		}
		value = value*16 + digit
	}
	return value
}

func (r *boundedRegex) escape(inClass bool) classPart {
	c := r.next()
	switch c {
	case 'd', 'D':
		want := c == 'd'
		return classPart{test: func(ch uint16) bool { return (ch >= '0' && ch <= '9') == want }}
	case 'w', 'W':
		want := c == 'w'
		return classPart{test: func(ch uint16) bool {
			return ((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_') == want
		}}
	case 's', 'S':
		want := c == 's'
		return classPart{test: func(ch uint16) bool { return jsWhitespace(ch) == want }}
	}
	var out uint16
	switch c {
	case 'n':
		out = '\n'
	case 'r':
		out = '\r'
	case 't':
		out = '\t'
	case 'v':
		out = 0x000B
	case 'f':
		out = 0x000C
	case 'b':
		if inClass {
			out = '\b'
		} else {
			unsupported("Regular expression word boundaries are unsupported")
		}
	case 'B', 'k':
		unsupported("Unsupported regular expression escape")
	case 'x':
		out = r.hex(2)
	case 'u':
		out = r.hex(4)
	case 'c':
		letter := r.next()
		if !((letter >= 'a' && letter <= 'z') || (letter >= 'A' && letter <= 'Z')) {
			unsupported("Unsupported regular expression control escape")
		}
		out = letter % 32
	case '0':
		if r.p < r.end && r.source[r.p] >= '0' && r.source[r.p] <= '9' {
			unsupported("Regular expression octal escapes are unsupported")
		}
		out = 0
	default:
		if c >= '1' && c <= '9' {
			unsupported("Regular expression backreferences/octal escapes are unsupported")
		}
		out = c // Legacy non-u identity escape, including \A (never a host anchor).
	}
	return r.literal(out)
}

func (r *boundedRegex) characterClass() func(uint16) bool {
	negate := r.p < r.end && r.source[r.p] == '^'
	if negate {
		r.p++
	}
	var parts []classPart
	part := func() classPart {
		c := r.next()
		if c == '\\' {
			return r.escape(true)
		}
		return r.literal(c)
	}
	for r.p < r.end && r.source[r.p] != ']' {
		first := part()
		if r.p+1 < r.end && r.source[r.p] == '-' && r.source[r.p+1] != ']' {
			r.p++
			last := part()
			if !first.hasChar || !last.hasChar {
				unsupported("Unsupported regular expression class range")
			}
			lo, hi := first.ch, last.ch
			if lo > hi {
				unsupported("Invalid regular expression class range")
			}
			first = classPart{test: func(ch uint16) bool {
				canonical := r.fold(ch)
				return (canonical >= lo && canonical <= hi) ||
					(r.ignoreCase && canonical >= 'A' && canonical <= 'Z' && (canonical+32) >= lo && (canonical+32) <= hi)
			}}
		}
		r.runtime.allocate(1)
		parts = append(parts, first)
	}
	if r.next() != ']' {
		unsupported("Unclosed regular expression class")
	}
	return func(ch uint16) bool {
		found := false
		for _, pt := range parts {
			r.runtime.tick(1)
			if pt.test(ch) {
				found = true
				break
			}
		}
		return found != negate
	}
}

func (r *boundedRegex) literalText() u16str {
	size := r.end + 1
	if r.end == 1 {
		size = 6
	}
	r.runtime.tick(size + 4)
	r.runtime.allocate(size + 4)
	out := make(u16str, 0, size+4)
	if r.end == 1 {
		out = append(out, '/', '(', '?', ':', ')', '/')
	} else {
		out = append(out, r.source[:r.end+1]...)
	}
	if r.global {
		out = append(out, 'g')
	}
	if r.ignoreCase {
		out = append(out, 'i')
	}
	if r.multiline {
		out = append(out, 'm')
	}
	if r.dotAll {
		out = append(out, 's')
	}
	return out
}

func (r *boundedRegex) validateInput(value u16str) {
	if len(value) > 65_536 {
		unsupported("String size limit exceeded")
	}
	if r.ignoreCase {
		for _, c := range value {
			r.runtime.tick(1)
			if c > 127 {
				unsupported("Non-ASCII case-insensitive regular expression input")
			}
		}
	}
}

func (r *boundedRegex) find(value u16str, from int) *replaceMatch {
	for start := from; start <= len(value); start++ {
		r.runtime.tick(r.groups*2 + 1)
		r.runtime.allocate(r.groups * 2)
		captures := make([]int, r.groups*2)
		for i := range captures {
			captures[i] = -1
		}
		endPos, outCaps, ok := r.match(value, 0, start, captures)
		if !ok {
			continue
		}
		r.runtime.allocate(3)
		return &replaceMatch{start: start, end: endPos, captures: outCaps}
	}
	return nil
}

func (r *boundedRegex) match(value u16str, from, offset int, captures []int) (int, []int, bool) {
	pos := offset
	pc := from
	for pc < len(r.ops) {
		r.runtime.tick(1)
		op := r.ops[pc]
		switch op.kind {
		case opPass:
		case opSave:
			captures[op.slot] = pos
		case opAnchor:
			if op.isStart {
				if pos != 0 && !(r.multiline && jsLineTerminator(value[pos-1])) {
					return 0, nil, false
				}
			} else if pos != len(value) && !(r.multiline && jsLineTerminator(value[pos])) {
				return 0, nil, false
			}
		case opOptional:
			for attempt := 0; attempt <= 1; attempt++ {
				r.runtime.tick(len(captures) + 1)
				branch := pc + 1
				if (attempt == 0) == op.lazy {
					branch = op.skip
				}
				r.runtime.allocate(len(captures))
				cp := make([]int, len(captures))
				copy(cp, captures)
				if endPos, outCaps, ok := r.match(value, branch, pos, cp); ok {
					return endPos, outCaps, true
				}
			}
			return 0, nil, false
		case opChar:
			if op.min == 1 && op.max == 1 {
				if pos == len(value) || !op.test(value[pos]) {
					return 0, nil, false
				}
				pos++
			} else {
				count := 0
				for count < op.max && pos+count < len(value) {
					r.runtime.tick(1)
					if !op.test(value[pos+count]) {
						break
					}
					count++
				}
				if op.lazy {
					for size := op.min; size <= count; size++ {
						r.runtime.tick(len(captures) + 1)
						r.runtime.allocate(len(captures))
						cp := make([]int, len(captures))
						copy(cp, captures)
						if endPos, outCaps, ok := r.match(value, pc+1, pos+size, cp); ok {
							return endPos, outCaps, true
						}
					}
				} else {
					for size := count; size >= op.min; size-- {
						r.runtime.tick(len(captures) + 1)
						r.runtime.allocate(len(captures))
						cp := make([]int, len(captures))
						copy(cp, captures)
						if endPos, outCaps, ok := r.match(value, pc+1, pos+size, cp); ok {
							return endPos, outCaps, true
						}
					}
				}
				return 0, nil, false
			}
		}
		pc++
	}
	r.runtime.allocate(2)
	return pos, captures, true
}
