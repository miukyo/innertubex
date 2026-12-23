package quackjs

import (
	"unicode/utf16"
	"unicode/utf8"
)

// u16str represents a JavaScript string / source sequence of UTF-16 code units,
// preserving lone and reversed surrogates identically to ECMAScript and Kotlin.
type u16str []uint16

func u16FromUTF8(s string) u16str {
	if s == "" {
		return nil
	}
	isASCII := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			isASCII = false
			break
		}
	}
	if isASCII {
		out := make(u16str, len(s))
		for i := 0; i < len(s); i++ {
			out[i] = uint16(s[i])
		}
		return out
	}
	return u16str(utf16.Encode([]rune(s)))
}

func u16FromASCII(s string) u16str {
	if s == "" {
		return nil
	}
	out := make(u16str, len(s))
	for i := 0; i < len(s); i++ {
		out[i] = uint16(s[i])
	}
	return out
}

// u16FromKey decodes a WTF-8 map key back into UTF-16 code units losslessly
// (preserving lone surrogates stored as 3-byte CESU-8 sequences).
func u16FromKey(s string) u16str {
	if s == "" {
		return nil
	}
	out := make(u16str, 0, len(s))
	for i := 0; i < len(s); {
		b0 := s[i]
		if b0 < 0x80 {
			out = append(out, uint16(b0))
			i++
			continue
		}
		// Check 3-byte WTF-8 lone surrogate: ED (A0..BF) (80..BF)
		if b0 == 0xED && i+2 < len(s) && s[i+1] >= 0xA0 && s[i+1] <= 0xBF && s[i+2] >= 0x80 && s[i+2] <= 0xBF {
			cp := uint16(0xD000 | (uint16(s[i+1]&0x3F) << 6) | uint16(s[i+2]&0x3F))
			out = append(out, cp)
			i += 3
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		if r <= 0xFFFF {
			out = append(out, uint16(r))
		} else {
			r1, r2 := utf16.EncodeRune(r)
			out = append(out, uint16(r1), uint16(r2))
		}
		i += sz
	}
	return out
}

// u16ToKey encodes UTF-16 code units to a lossless WTF-8 Go string suitable for
// map keys and internal identifier comparisons while matching ASCII/valid UTF-8 literally.
func u16ToKey(u u16str) string {
	if len(u) == 0 {
		return ""
	}
	isASCII := true
	for _, c := range u {
		if c >= 0x80 {
			isASCII = false
			break
		}
	}
	if isASCII {
		b := make([]byte, len(u))
		for i, c := range u {
			b[i] = byte(c)
		}
		return string(b)
	}
	buf := make([]byte, 0, len(u)*2)
	for i := 0; i < len(u); i++ {
		c := u[i]
		if c < 0x80 {
			buf = append(buf, byte(c))
		} else if c >= 0xD800 && c <= 0xDBFF && i+1 < len(u) && u[i+1] >= 0xDC00 && u[i+1] <= 0xDFFF {
			r := utf16.DecodeRune(rune(c), rune(u[i+1]))
			buf = utf8.AppendRune(buf, r)
			i++
		} else if c >= 0xD800 && c <= 0xDFFF {
			// Emit 3-byte WTF-8 surrogate code unit directly.
			buf = append(buf, 0xE0|byte(c>>12), 0x80|byte((c>>6)&0x3F), 0x80|byte(c&0x3F))
		} else {
			buf = utf8.AppendRune(buf, rune(c))
		}
	}
	return string(buf)
}

func u16ToUTF8(u u16str) string {
	if len(u) == 0 {
		return ""
	}
	isASCII := true
	for _, c := range u {
		if c >= 0x80 {
			isASCII = false
			break
		}
	}
	if isASCII {
		b := make([]byte, len(u))
		for i, c := range u {
			b[i] = byte(c)
		}
		return string(b)
	}
	return string(utf16.Decode(u))
}

func u16Equal(a, b u16str) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func u16EqualASCII(a u16str, s string) bool {
	if len(a) != len(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if a[i] != uint16(s[i]) {
			return false
		}
	}
	return true
}

func u16RegionMatchesASCII(src u16str, offset int, target string) bool {
	if offset < 0 || offset+len(target) > len(src) {
		return false
	}
	for i := 0; i < len(target); i++ {
		if src[offset+i] != uint16(target[i]) {
			return false
		}
	}
	return true
}

func u16RegionMatchesFoldASCIIPrefix(src u16str, offset int, prefix string) bool {
	if offset < 0 || offset+len(prefix) > len(src) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		c := src[offset+i]
		p := uint16(prefix[i])
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		if p >= 'A' && p <= 'Z' {
			p += 32
		}
		if c != p {
			return false
		}
	}
	return true
}

func u16Compare(a, b u16str) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

func u16Index(haystack u16str, needle u16str, from int) int {
	if from < 0 {
		from = 0
	}
	if len(needle) == 0 {
		if from > len(haystack) {
			return len(haystack)
		}
		return from
	}
	last := len(haystack) - len(needle)
	for i := from; i <= last; i++ {
		if haystack[i] != needle[0] {
			continue
		}
		ok := true
		for j := 1; j < len(needle); j++ {
			if haystack[i+j] != needle[j] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func u16IndexASCII(haystack u16str, needle string, from int) int {
	if from < 0 {
		from = 0
	}
	if len(needle) == 0 {
		if from > len(haystack) {
			return len(haystack)
		}
		return from
	}
	n0 := uint16(needle[0])
	last := len(haystack) - len(needle)
	for i := from; i <= last; i++ {
		if haystack[i] != n0 {
			continue
		}
		ok := true
		for j := 1; j < len(needle); j++ {
			if haystack[i+j] != uint16(needle[j]) {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func u16IndexUnit(haystack u16str, unit uint16, from int) int {
	if from < 0 {
		from = 0
	}
	for i := from; i < len(haystack); i++ {
		if haystack[i] == unit {
			return i
		}
	}
	return -1
}

func u16LastIndexUnit(haystack u16str, unit uint16, from int) int {
	if len(haystack) == 0 || from < 0 {
		return -1
	}
	if from >= len(haystack) {
		from = len(haystack) - 1
	}
	for i := from; i >= 0; i-- {
		if haystack[i] == unit {
			return i
		}
	}
	return -1
}

func u16StartsWith(s, prefix u16str, pos int) bool {
	if pos < 0 || pos+len(prefix) > len(s) {
		return false
	}
	for i := range prefix {
		if s[pos+i] != prefix[i] {
			return false
		}
	}
	return true
}

func u16EndsWith(s, suffix u16str) bool {
	if len(suffix) > len(s) {
		return false
	}
	off := len(s) - len(suffix)
	for i := range suffix {
		if s[off+i] != suffix[i] {
			return false
		}
	}
	return true
}

func u16TrimWhitespace(s u16str) u16str {
	start := 0
	for start < len(s) && jsWhitespace(s[start]) {
		start++
	}
	end := len(s)
	for end > start && jsWhitespace(s[end-1]) {
		end--
	}
	return s[start:end]
}

func u16Single(c uint16) u16str {
	return u16str{c}
}

func u16Concat(a, b u16str) u16str {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := make(u16str, len(a)+len(b))
	copy(out, a)
	copy(out[len(a):], b)
	return out
}

func u16Clone(s u16str) u16str {
	if len(s) == 0 {
		return nil
	}
	out := make(u16str, len(s))
	copy(out, s)
	return out
}
