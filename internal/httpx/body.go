package httpx

import (
	"fmt"
	"io"
	"net/http"
	"unicode/utf8"
)

const (
	defaultReadBufferSize = 8 * 1024
	firstStopCheckBytes   = 32 * 1024
)

// ResponseTooLargeError reports that a bounded HTTP body exceeded its configured limit.
// It is deterministic, so callers should not retry it.
type ResponseTooLargeError struct {
	MaxBytes int
}

func (e *ResponseTooLargeError) Error() string {
	return fmt.Sprintf("Response exceeded the %d byte limit", e.MaxBytes)
}

// ReadTextLimited reads a response body while enforcing a byte limit before and
// during streaming. It always closes resp.Body before returning.
func ReadTextLimited(resp *http.Response, maxBytes int) (string, error) {
	return ReadTextLimitedWithStop(resp, maxBytes, nil)
}

// ReadTextLimitedWithStop behaves like ReadTextLimited, except it returns the
// UTF-8 prefix read so far and closes resp.Body as soon as stopWhen returns true.
// stopWhen is checked at doubling intervals starting at 32 KiB and again at maxBytes.
func ReadTextLimitedWithStop(resp *http.Response, maxBytes int, stopWhen func(string) bool) (string, error) {
	if maxBytes <= 0 {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return "", fmt.Errorf("maximum response size must be positive")
	}
	if resp == nil || resp.Body == nil {
		return "", nil
	}
	defer func() { _ = resp.Body.Close() }()

	if stopWhen == nil && resp.ContentLength > int64(maxBytes) {
		return "", &ResponseTooLargeError{MaxBytes: maxBytes}
	}

	readBufSize := defaultReadBufferSize
	if maxBytes < readBufSize {
		readBufSize = maxBytes
	}
	readBuf := make([]byte, readBufSize)

	initCap := int64(defaultReadBufferSize)
	if resp.ContentLength > 0 {
		initCap = resp.ContentLength
	}
	maxInit := int64(maxBytes)
	if stopWhen != nil && firstStopCheckBytes*2 < maxInit {
		maxInit = firstStopCheckBytes * 2
	}
	if initCap > maxInit {
		initCap = maxInit
	}
	if initCap < 0 {
		initCap = 0
	}

	data := make([]byte, 0, int(initCap))
	nextCheck := firstStopCheckBytes
	var decoded []byte
	decodedBytes := 0

	for {
		var readSize int
		if len(data) < maxBytes {
			remaining := maxBytes - len(data)
			readSize = len(readBuf)
			if remaining < readSize {
				readSize = remaining
			}
		} else {
			readSize = 1
		}

		n, err := resp.Body.Read(readBuf[:readSize])
		if n > 0 {
			if len(data) > maxBytes-n {
				return "", &ResponseTooLargeError{MaxBytes: maxBytes}
			}
			data = append(data, readBuf[:n]...)

			if stopWhen != nil && (len(data) >= nextCheck || len(data) == maxBytes) {
				nextCheck = len(data) * 2
				safeEnd := CompleteUTF8End(data, decodedBytes, len(data))
				if safeEnd > decodedBytes {
					decoded = append(decoded, data[decodedBytes:safeEnd]...)
					decodedBytes = safeEnd
				}
				prefix := string(decoded)
				if stopWhen(prefix) {
					return prefix, nil
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return "", err
		}
	}

	if stopWhen != nil {
		if len(data) > decodedBytes {
			decoded = append(decoded, decodeValidUTF8String(data[decodedBytes:])...)
		}
		return string(decoded), nil
	}
	return string(data), nil
}

func decodeValidUTF8String(b []byte) []byte {
	if utf8.Valid(b) {
		return b
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		out = utf8.AppendRune(out, r)
		i += size
	}
	return out
}

// CompleteUTF8End returns the largest index in [from, limit] that does not split
// a trailing multi-byte UTF-8 sequence, so incremental prefix decoding never emits
// spurious replacement characters across chunk boundaries.
func CompleteUTF8End(bytes []byte, from, limit int) int {
	if limit <= from {
		return from
	}
	index := limit - 1
	continuations := 0
	for index >= from && continuations < 3 && (bytes[index]&0xC0) == 0x80 {
		continuations++
		index--
	}
	if index < from {
		return limit
	}
	lead := bytes[index]
	var expectedLength int
	switch {
	case lead < 0x80:
		expectedLength = 1
	case lead >= 0xC2 && lead <= 0xDF:
		expectedLength = 2
	case lead >= 0xE0 && lead <= 0xEF:
		expectedLength = 3
	case lead >= 0xF0 && lead <= 0xF4:
		expectedLength = 4
	default:
		return limit
	}
	if limit-index < expectedLength {
		return index
	}
	return limit
}
