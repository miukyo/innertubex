package innertubex

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/miukyo/innertubex/internal/httpx"
)

// ErrSessionChanged is the cancellation cause supplied when an in-flight
// session-bound request is invalidated by an incompatible session update.
var ErrSessionChanged = errors.New("InnerTube session changed")

// ErrClosed is the cancellation cause supplied when InnerTube is closed.
var ErrClosed = errors.New("InnerTube is closed")

// ResponseTooLargeError reports that a bounded response body exceeded its byte limit.
type ResponseTooLargeError = httpx.ResponseTooLargeError

// HTTPStatusError reports a non-2xx HTTP status for a named InnerTube operation.
type HTTPStatusError struct {
	Operation  string
	StatusCode int
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("%s failed with HTTP %d", e.Operation, e.StatusCode)
}

// ReadTextLimited reads resp.Body while enforcing maxBytes before and during
// streaming, and always closes resp.Body.
func ReadTextLimited(resp *http.Response, maxBytes int) (string, error) {
	return httpx.ReadTextLimited(resp, maxBytes)
}

// ReadJSONObjectLimited decodes a bounded JSON object from resp.Body without
// exposing raw response contents in syntax error messages.
func ReadJSONObjectLimited(resp *http.Response, maxBytes int) (map[string]any, error) {
	text, err := httpx.ReadTextLimited(resp, maxBytes)
	if err != nil {
		return nil, err
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(text), &obj); err != nil {
		return nil, errors.New("invalid response JSON")
	}
	if obj == nil {
		return nil, errors.New("invalid response JSON")
	}
	return obj, nil
}
