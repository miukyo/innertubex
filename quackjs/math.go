package quackjs

import (
	"math"
	"strconv"
	"unicode"
)

func jsWhitespace(c uint16) bool {
	if c <= 0x007F {
		return c == ' ' || (c >= 0x0009 && c <= 0x000D)
	}
	return (c >= 0x2000 && c <= 0x200A) ||
		c == 0x00A0 || c == 0x1680 || c == 0x2028 || c == 0x2029 ||
		c == 0x202F || c == 0x205F || c == 0x3000 || c == 0xFEFF
}

func jsLineTerminator(c uint16) bool {
	return c == '\n' || c == '\r' || c == 0x2028 || c == 0x2029
}

func isUnicodeLetter(c uint16) bool {
	if c >= 0xD800 && c <= 0xDFFF {
		return false
	}
	return unicode.IsLetter(rune(c))
}

func isUnicodeDigit(c uint16) bool {
	if c >= 0xD800 && c <= 0xDFFF {
		return false
	}
	return unicode.IsDigit(rune(c))
}

func isUnicodeLetterOrDigit(c uint16) bool {
	if c >= 0xD800 && c <= 0xDFFF {
		return false
	}
	r := rune(c)
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func jsPow(base, exponent float64) float64 {
	if math.IsNaN(exponent) {
		return math.NaN()
	}
	if exponent == 0 {
		return 1
	}
	if math.IsNaN(base) || (math.Abs(base) == 1 && math.IsInf(exponent, 0)) {
		return math.NaN()
	}
	return math.Pow(base, exponent)
}

func jsRound(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value == 0 {
		return value
	}
	if value >= -0.5 && value < 0 {
		return math.Copysign(0, -1)
	}
	lower := math.Floor(value)
	// Adding 0.5 first rounds representable values just below a tie upwards.
	if value-lower < 0.5 {
		return lower
	}
	return lower + 1
}

func toInt32Float(n float64) int32 {
	if n >= -2147483648.0 && n < 2147483648.0 {
		return int32(n)
	}
	if math.IsNaN(n) || math.IsInf(n, 0) || n == 0 {
		return 0
	}
	t := math.Trunc(n)
	rem := math.Mod(t, 4294967296.0)
	return int32(int64(rem))
}

func toUint32Float(n float64) uint32 {
	return uint32(toInt32Float(n))
}

func toIntegerFloat(n float64) int {
	if math.IsNaN(n) {
		return 0
	}
	if n >= float64(int32(0x7FFFFFFF)) {
		return 0x7FFFFFFF
	}
	if n <= float64(int32(-0x80000000)) {
		return -0x80000000
	}
	return int(math.Trunc(n))
}

func relativeIndex(value float64, length int) int {
	n := toIntegerFloat(value)
	if n < 0 {
		v := int64(length) + int64(n)
		if v < 0 {
			return 0
		}
		return int(v)
	}
	if n > length {
		return length
	}
	return n
}

func isDecimalNumberU16(s u16str) bool {
	if len(s) == 0 {
		return false
	}
	i := 0
	if s[i] == '+' || s[i] == '-' {
		i++
		if i == len(s) {
			return false
		}
	}
	intDigits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		intDigits++
		i++
	}
	fracDigits := 0
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			fracDigits++
			i++
		}
	}
	if intDigits == 0 && fracDigits == 0 {
		return false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		expDigits := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			expDigits++
			i++
		}
		if expDigits == 0 {
			return false
		}
	}
	return i == len(s)
}

func numericString(value u16str) float64 {
	s := u16TrimWhitespace(value)
	if len(s) == 0 {
		return 0
	}
	if u16EqualASCII(s, "Infinity") || u16EqualASCII(s, "+Infinity") {
		return math.Inf(1)
	}
	if u16EqualASCII(s, "-Infinity") {
		return math.Inf(-1)
	}
	radix := 0
	if len(s) >= 2 && s[0] == '0' {
		switch s[1] {
		case 'x', 'X':
			radix = 16
		case 'b', 'B':
			radix = 2
		case 'o', 'O':
			radix = 8
		}
	}
	if radix != 0 {
		if len(s) == 2 {
			return math.NaN()
		}
		digitBits := 1
		switch radix {
		case 16:
			digitBits = 4
		case 8:
			digitBits = 3
		}
		var significand uint64
		bitsCount := 0
		guard := false
		sticky := false
		for i := 2; i < len(s); i++ {
			c := s[i]
			var digit int
			switch {
			case c >= '0' && c <= '9':
				digit = int(c - '0')
			case c >= 'a' && c <= 'f':
				digit = int(c-'a') + 10
			case c >= 'A' && c <= 'F':
				digit = int(c-'A') + 10
			default:
				return math.NaN()
			}
			if digit >= radix {
				return math.NaN()
			}
			for shift := digitBits - 1; shift >= 0; shift-- {
				bit := (digit >> shift) & 1
				if bitsCount == 0 && bit == 0 {
					continue
				}
				bitsCount++
				switch {
				case bitsCount <= 53:
					significand = (significand << 1) | uint64(bit)
				case bitsCount == 54:
					guard = bit != 0
				default:
					if bit != 0 {
						sticky = true
					}
				}
			}
		}
		if bitsCount <= 53 {
			return float64(significand)
		}
		if bitsCount > 1024 {
			return math.Inf(1)
		}
		if guard && (sticky || (significand&1) != 0) {
			significand++
		}
		return float64(significand) * math.Float64frombits(uint64(bitsCount-53+1023)<<52)
	}
	if !isDecimalNumberU16(s) {
		return math.NaN()
	}
	f, err := strconv.ParseFloat(u16ToKey(s), 64)
	if err != nil {
		// Overflow returns Inf with err == strconv.ErrRange; preserve IEEE value.
		if math.IsInf(f, 0) || f == 0 {
			return f
		}
		return math.NaN()
	}
	return f
}
