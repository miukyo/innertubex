package quackjs

import (
	"math"
	"strings"
	"testing"
)

func evalTestExpr(t *testing.T, code string) jsValue {
	t.Helper()
	u := u16FromUTF8(code)
	expr := newParser(newLexer(u, 0).tokens(), u, nil).completeExpression()
	rt := newRuntime(&sourceIndex{definitions: map[string]int{}}, nil, nil, nil, nil, false, 0, nil, nil)
	return rt.expression(expr, nil)
}

func TestMathSemantics(t *testing.T) {
	if !math.IsNaN(jsPow(1, math.Inf(1))) {
		t.Fatal("jsPow(1, Inf) must be NaN")
	}
	if !math.IsNaN(jsPow(-1, math.Inf(-1))) {
		t.Fatal("jsPow(-1, -Inf) must be NaN")
	}
	if jsPow(math.NaN(), 0) != 1 {
		t.Fatal("jsPow(NaN, 0) must be 1")
	}
	if v := jsRound(-0.5); v != 0 || !math.Signbit(v) {
		t.Fatalf("jsRound(-0.5) = %v (signbit=%v), want -0.0", v, math.Signbit(v))
	}
	if v := jsRound(-1.5); v != -1 {
		t.Fatalf("jsRound(-1.5) = %v, want -1", v)
	}
	if v := jsRound(0.49999999999999994); v != 0 {
		t.Fatalf("jsRound(0.49999999999999994) = %v, want 0", v)
	}
	if toInt32Float(math.NaN()) != 0 || toInt32Float(math.Inf(1)) != 0 {
		t.Fatal("toInt32Float non-finite must be 0")
	}
	if toUint32Float(4294967296.0) != 0 {
		t.Fatal("toUint32Float(2^32) must be 0")
	}
	if numericString(u16FromASCII("0x1fffffffffffff")) != 9007199254740991.0 {
		t.Fatal("hex max safe int mismatch")
	}
	if numericString(u16FromASCII("0x20000000000001")) != 9007199254740992.0 {
		t.Fatal("hex ties-to-even mismatch")
	}
	if !math.IsNaN(numericString(u16FromASCII("1_000"))) {
		t.Fatal("underscore numeric string must be NaN")
	}
}

func TestUTF16SurrogatesAndReplace(t *testing.T) {
	// Reversed surrogate pair preserved via u16str.
	orig := u16str{0x2603, 0xD83D, 0xDE00}
	rev := u16str{orig[2], orig[1], orig[0]}
	if rev[0] != 0xDE00 || rev[1] != 0xD83D || rev[2] != 0x2603 {
		t.Fatalf("surrogate reversal broken: %x", rev)
	}

	// Map key round-trip for lone surrogate.
	k := u16ToKey(u16str{0xD800, 'x'})
	rt := u16FromKey(k)
	if !u16Equal(rt, u16str{0xD800, 'x'}) {
		t.Fatalf("WTF-8 key round-trip failed: %x", rt)
	}

	// Regex . matches UTF-16 code units, so emoji surrogate pair becomes "XX".
	res := evalTestExpr(t, `"\ud83d\ude00".replace(/./g, "X")`).(jsString)
	if !u16EqualASCII(res.val, "XX") {
		t.Fatalf("got %q want XX", u16ToUTF8(res.val))
	}
	// Lone surrogate match.
	res = evalTestExpr(t, `"\ud800x".replace(/\ud800/, "X")`).(jsString)
	if !u16EqualASCII(res.val, "Xx") {
		t.Fatalf("got %q want Xx", u16ToUTF8(res.val))
	}
	// Callback receives UTF-16 offsets.
	res = evalTestExpr(t, `"\ud83d\ude00".replace(/(?:)/g, function(m, i){ return String(i); })`).(jsString)
	if !u16Equal(res.val, u16str{'0', 0xD83D, '1', 0xDE00, '2'}) {
		t.Fatalf("offset mismatch: %x", res.val)
	}
	// Substitution $1/$2 fallback (plus trailing literal 'c').
	res = evalTestExpr(t, `"abc".replace(/(a)(b)/, "$12-$01-$$-$&-$` + "`" + `-$'")`).(jsString)
	if !u16EqualASCII(res.val, "a2-a-$-ab--cc") {
		t.Fatalf("template mismatch: %q", u16ToUTF8(res.val))
	}
	// Non-ASCII i-flag regex must fail closed.
	func() {
		defer func() {
			rec := recover()
			if _, ok := rec.(*UnsupportedPlayerError); !ok {
				t.Fatalf("expected UnsupportedPlayerError, got %v", rec)
			}
		}()
		evalTestExpr(t, `"é".replace(/a/i, "b")`)
	}()
	// Error default toString must fail closed.
	func() {
		defer func() {
			rec := recover()
			if _, ok := rec.(*UnsupportedPlayerError); !ok {
				t.Fatalf("expected UnsupportedPlayerError, got %v", rec)
			}
		}()
		evalTestExpr(t, `String(new Error("secret"))`)
	}()
}

func TestTryCatchCannotSwallowUnsupported(t *testing.T) {
	defer func() {
		rec := recover()
		if _, ok := rec.(*UnsupportedPlayerError); !ok {
			t.Fatalf("expected UnsupportedPlayerError, got %v", rec)
		}
	}()
	evalTestExpr(t, `(function(){ try { return "a".replace(/a|b/, "c"); } catch(e) { return "swallowed"; } })()`)
}

func TestUTF16RelationalOrder(t *testing.T) {
	// In UTF-16, U+D800 (0xD800) < U+E000 (0xE000), unlike UTF-8 byte order for supplementary planes.
	v := evalTestExpr(t, `"\ud83d\ude00" < "\ue000"`).(jsBoolean)
	if !v.val {
		t.Fatal("expected supplementary pair to sort before U+E000 in UTF-16 order")
	}
}

func TestNumberAndEqualitySemantics(t *testing.T) {
	if !evalTestExpr(t, `null == undefined`).(jsBoolean).val {
		t.Fatal("null == undefined must be true")
	}
	if evalTestExpr(t, `null == 0`).(jsBoolean).val {
		t.Fatal("null == 0 must be false")
	}
	if evalTestExpr(t, `NaN === NaN`).(jsBoolean).val {
		t.Fatal("NaN === NaN must be false")
	}
	if !evalTestExpr(t, `Math.max(-0, 0) === 0 && 1 / Math.max(-0, 0) === Infinity`).(jsBoolean).val {
		t.Fatal("Math.max(-0, 0) must be +0")
	}
	if !evalTestExpr(t, `1 / Math.min(-0, 0) === -Infinity`).(jsBoolean).val {
		t.Fatal("Math.min(-0, 0) must be -0")
	}
	if got := evalTestExpr(t, `Math.imul(0xffffffff, 5)`).(jsNumber).val; got != -5 {
		t.Fatalf("Math.imul = %v, want -5", got)
	}
	if got := evalTestExpr(t, `Math.clz32(1)`).(jsNumber).val; got != 31 {
		t.Fatalf("Math.clz32(1) = %v, want 31", got)
	}
}

func TestCompileRejectsInvalidInputs(t *testing.T) {
	if _, err := Compile("var x = 1;", &PlayerHints{SignatureExpression: "f(INPUT)", NClass: "C", SignatureTimestamp: 1}); err == nil {
		t.Fatal("expected error for missing n class")
	}
	if _, err := Compile("var x = 1;", nil); err == nil {
		t.Fatal("expected error for missing landmarks")
	}
	if _, err := Compile(strings.Repeat(" ", 8*1024*1024+1), nil); err == nil {
		t.Fatal("expected source limit error")
	}
}
