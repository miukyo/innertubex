package httpx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type trackingReadCloser struct {
	io.Reader
	closed bool
}

func (t *trackingReadCloser) Close() error {
	t.closed = true
	return nil
}

func TestReadTextLimitedWithStopAtLimit(t *testing.T) {
	const limit = 60 * 1024
	prefix := strings.Repeat("x", limit-5) + "ready"
	payload := []byte(prefix + "overflow")

	for _, chunkSize := range []int{1021, 8192} {
		rc := &trackingReadCloser{Reader: &chunkedReader{data: payload, chunkSize: chunkSize}}
		resp := &http.Response{Body: rc, ContentLength: -1}
		var checked []int
		got, err := ReadTextLimitedWithStop(resp, limit, func(s string) bool {
			checked = append(checked, len(s))
			return strings.HasSuffix(s, "ready")
		})
		if err != nil {
			t.Fatalf("chunkSize=%d unexpected err: %v", chunkSize, err)
		}
		if got != prefix {
			t.Fatalf("chunkSize=%d len=%d want %d", chunkSize, len(got), len(prefix))
		}
		if len(checked) == 0 || checked[len(checked)-1] != limit {
			t.Fatalf("chunkSize=%d checked=%v want last=%d", chunkSize, checked, limit)
		}
		if !rc.closed {
			t.Fatalf("chunkSize=%d body not closed", chunkSize)
		}
	}
}

type chunkedReader struct {
	data      []byte
	pos       int
	chunkSize int
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if c.pos >= len(c.data) {
		return 0, io.EOF
	}
	n := c.chunkSize
	if n > len(p) {
		n = len(p)
	}
	if n > len(c.data)-c.pos {
		n = len(c.data) - c.pos
	}
	copy(p, c.data[c.pos:c.pos+n])
	c.pos += n
	return n, nil
}

func TestFinalPrefixCheckDoesNotSplitUTF8(t *testing.T) {
	const limit = 60 * 1024
	expected := strings.Repeat("x", limit-1)
	raw := []byte(expected + "\u20acoverflow")
	resp := &http.Response{Body: io.NopCloser(bytes.NewReader(raw)), ContentLength: -1}
	got, err := ReadTextLimitedWithStop(resp, limit, func(s string) bool {
		return len(s) == len(expected)
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got != expected {
		t.Fatalf("got len=%d want %d", len(got), len(expected))
	}
}

func TestExactByteLimitAndOverflow(t *testing.T) {
	const limit = 60 * 1024
	exact := strings.Repeat("x", limit)
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(exact)), ContentLength: -1}
	got, err := ReadTextLimitedWithStop(resp, limit, func(string) bool { return false })
	if err != nil || got != exact {
		t.Fatalf("exact limit failed: len=%d err=%v", len(got), err)
	}

	over := strings.Repeat("x", limit+1)
	resp2 := &http.Response{Body: io.NopCloser(strings.NewReader(over)), ContentLength: -1}
	_, err = ReadTextLimitedWithStop(resp2, limit, func(string) bool { return false })
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.MaxBytes != limit {
		t.Fatalf("expected ResponseTooLargeError(%d), got %v", limit, err)
	}
}

func TestDeclaredContentLengthRejectedBeforeReading(t *testing.T) {
	rc := &trackingReadCloser{Reader: strings.NewReader(strings.Repeat("x", 1024))}
	resp := &http.Response{Body: rc, ContentLength: 1024}
	_, err := ReadTextLimited(resp, 8)
	if err == nil || err.Error() != "Response exceeded the 8 byte limit" {
		t.Fatalf("unexpected err: %v", err)
	}
	if !rc.closed {
		t.Fatal("body not closed")
	}
}

func TestRestrictedHttpFetchNoRedirectAndNonSuccess(t *testing.T) {
	calls := 0
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.Host == "www.youtube.com" {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {"https://example.com/untrusted.js"}},
					Body:       io.NopCloser(strings.NewReader("redirect")),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"valid":true}`)),
				Request:    r,
			}, nil
		}),
	}

	u1, _ := url.Parse("https://www.youtube.com/s/player/hash/base.js")
	res1, err := GetTextWithoutRedirects(context.Background(), client, u1, 1024, nil, nil)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res1.StatusCode != http.StatusFound || res1.Body != nil || calls != 1 {
		t.Fatalf("redirect test failed: %+v calls=%d", res1, calls)
	}

	u2, _ := url.Parse("https://raw.githubusercontent.com/test/config.json")
	res2, err := GetTextWithoutRedirects(context.Background(), client, u2, 1024, nil, nil)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res2.StatusCode != http.StatusNotFound || res2.Body != nil {
		t.Fatalf("non-success test failed: %+v", res2)
	}
}

func TestRestrictedHttpCompressionAndLimit(t *testing.T) {
	gzip4096X := []byte{
		31, 139, 8, 0, 0, 0, 0, 0, 2, 255, 237, 193, 1, 13, 0, 0, 0, 194, 160,
		218, 143, 111, 15, 7, 20, 0, 0, 0, 240, 110, 193, 119, 16, 62, 0, 16, 0, 0,
	}
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				t.Errorf("missing gzip Accept-Encoding: %q", r.Header.Get("Accept-Encoding"))
			}
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Errorf("credentials leaked: auth=%q cookie=%q", r.Header.Get("Authorization"), r.Header.Get("Cookie"))
			}
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: int64(len(gzip4096X)),
				Header: http.Header{
					"Content-Encoding": {"gzip"},
					"Content-Length":   {"38"},
				},
				Body:    io.NopCloser(bytes.NewReader(gzip4096X)),
				Request: r,
			}, nil
		}),
	}
	u, _ := url.Parse("https://www.youtube.com/s/player/synthetic/base.js")
	res, err := GetTextWithoutRedirects(context.Background(), client, u, 8192, nil, nil)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.Body == nil || *res.Body != strings.Repeat("x", 4096) {
		t.Fatalf("unexpected body len=%d", len(*res.Body))
	}

	_, err = GetTextWithoutRedirects(context.Background(), client, u, 1024, nil, nil)
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("expected ResponseTooLargeError, got %v", err)
	}
}
