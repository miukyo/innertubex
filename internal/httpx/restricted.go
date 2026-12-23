package httpx

import (
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	DefaultRequestTimeout = 30 * time.Second
	DefaultConnectTimeout = 10 * time.Second
	DefaultSocketTimeout  = 10 * time.Second
)

// RestrictedTextResponse holds the status, headers, and optional bounded body
// of a no-redirect HTTP GET request. Body is nil for non-2xx responses.
type RestrictedTextResponse struct {
	StatusCode int
	Headers    http.Header
	Body       *string
}

// IsSuccess reports whether StatusCode is in the 2xx range.
func (r RestrictedTextResponse) IsSuccess() bool {
	return r.StatusCode >= 200 && r.StatusCode < 300
}

// NewNoRedirectClient returns a shallow copy of base (or a default client if nil)
// sharing the underlying Transport without inheriting cookie jars, redirects, or
// mutable client state.
func NewNoRedirectClient(base *http.Client) *http.Client {
	var transport http.RoundTripper
	if base != nil {
		transport = base.Transport
	}
	if transport == nil {
		transport = defaultDirectTransport()
	}
	return &http.Client{
		Transport: transport,
		Jar:       nil,
		Timeout:   DefaultRequestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func defaultDirectTransport() http.RoundTripper {
	dialer := &net.Dialer{
		Timeout:   DefaultConnectTimeout,
		KeepAlive: 30 * time.Second,
	}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   DefaultConnectTimeout,
		ResponseHeaderTimeout: DefaultSocketTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// WrapGzipBody transparently wraps resp.Body in a gzip.Reader when
// Content-Encoding is gzip, returning a response clone safe to pass to
// ReadTextLimitedWithStop. It also clears ContentLength so compressed wire size
// is never compared against uncompressed byte limits.
func WrapGzipBody(resp *http.Response) (*http.Response, error) {
	if resp == nil || resp.Body == nil {
		return resp, nil
	}
	enc := strings.TrimSpace(resp.Header.Get("Content-Encoding"))
	if !strings.EqualFold(enc, "gzip") {
		return resp, nil
	}
	gr, err := gzip.NewReader(resp.Body)
	if err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	cloned := *resp
	cloned.Body = &gzipReadCloser{gr: gr, raw: resp.Body}
	cloned.ContentLength = -1
	cloned.Uncompressed = true
	return &cloned, nil
}

type gzipReadCloser struct {
	gr  *gzip.Reader
	raw io.ReadCloser
}

func (g *gzipReadCloser) Read(p []byte) (int, error) {
	return g.gr.Read(p)
}

func (g *gzipReadCloser) Close() error {
	err1 := g.gr.Close()
	err2 := g.raw.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

// GetTextOnDirectClient executes a bounded GET on an already-isolated no-redirect
// client, negotiating gzip and ensuring non-2xx bodies are discarded immediately.
func GetTextOnDirectClient(
	ctx context.Context,
	client *http.Client,
	target *url.URL,
	maxBytes int,
	stopWhen func(string) bool,
	configure func(*http.Request),
) (RestrictedTextResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return RestrictedTextResponse{}, err
	}
	req.Header.Set("Accept-Encoding", "gzip")
	if configure != nil {
		configure(req)
	}
	resp, err := client.Do(req)
	if err != nil {
		return RestrictedTextResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return RestrictedTextResponse{
			StatusCode: resp.StatusCode,
			Headers:    resp.Header,
			Body:       nil,
		}, nil
	}
	unpacked, err := WrapGzipBody(resp)
	if err != nil {
		return RestrictedTextResponse{}, err
	}
	body, err := ReadTextLimitedWithStop(unpacked, maxBytes, stopWhen)
	if err != nil {
		return RestrictedTextResponse{}, err
	}
	return RestrictedTextResponse{
		StatusCode: resp.StatusCode,
		Headers:    resp.Header,
		Body:       &body,
	}, nil
}

// GetTextWithoutRedirects creates a one-shot no-redirect client sharing base's
// Transport and executes GetTextOnDirectClient.
func GetTextWithoutRedirects(
	ctx context.Context,
	base *http.Client,
	target *url.URL,
	maxBytes int,
	stopWhen func(string) bool,
	configure func(*http.Request),
) (RestrictedTextResponse, error) {
	direct := NewNoRedirectClient(base)
	return GetTextOnDirectClient(ctx, direct, target, maxBytes, stopWhen, configure)
}
