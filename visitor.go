package innertubex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/miukyo/innertubex/internal/httpx"
	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/utils"
)

var visitorDataRegex = regexp.MustCompile(`"(?:VISITOR_DATA|visitorData)"\s*:\s*"([^"]+)"`)

type visitorDataFlight struct {
	sessionIdentity SessionSnapshot
	done            chan struct{}
	value           string
	err             error
}

type visitorDataFailure struct {
	sessionIdentity SessionSnapshot
	failedAt        time.Time
}

type visitorManager struct {
	mu      sync.Mutex
	flight  *visitorDataFlight
	failure *visitorDataFailure
}

// FetchFreshVisitorData forces a refresh for the current session snapshot.
func (c *InnerTube) FetchFreshVisitorData(ctx context.Context) (string, error) {
	return c.FetchFreshVisitorDataForSession(ctx, c.SessionSnapshot(), true)
}

// FetchFreshVisitorDataForSession fetches or reuses visitor data for requestSession,
// coalescing concurrent requests onto a single background fetch decoupled from
// individual caller cancellations.
func (c *InnerTube) FetchFreshVisitorDataForSession(ctx context.Context, requestSession SessionSnapshot, forceRefresh bool) (string, error) {
	if err := c.visitorCtx.Err(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	c.visitor.mu.Lock()
	cur := c.SessionSnapshot()
	if !SessionCompatible(requestSession, cur) {
		c.visitor.mu.Unlock()
		return "", ErrSessionChanged
	}
	if (!forceRefresh || requestSession != cur) && strings.TrimSpace(cur.VisitorData) != "" && SessionCompatible(requestSession, cur) {
		vd := cur.VisitorData
		c.visitor.mu.Unlock()
		return vd, nil
	}
	identity := requestSession
	identity.VisitorData = ""
	if !forceRefresh && c.visitor.failure != nil && c.visitor.failure.sessionIdentity == identity &&
		c.now().Sub(c.visitor.failure.failedAt) < visitorFailureCooldown {
		c.visitor.mu.Unlock()
		return "", nil
	}
	flight := c.visitor.flight
	if flight == nil || flight.sessionIdentity != identity || isClosed(flight.done) {
		flight = &visitorDataFlight{
			sessionIdentity: identity,
			done:            make(chan struct{}),
		}
		c.visitor.flight = flight
		go c.runVisitorFlight(flight, requestSession, identity)
	}
	c.visitor.mu.Unlock()

	select {
	case <-flight.done:
		return flight.value, flight.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (c *InnerTube) runVisitorFlight(flight *visitorDataFlight, requestSession, identity SessionSnapshot) {
	fCtx, cancel := context.WithTimeout(c.visitorCtx, visitorFetchTimeout)
	defer cancel()

	vd, err := c.fetchFreshVisitorDataNetwork(fCtx, requestSession)
	flight.value = vd
	flight.err = err

	c.visitor.mu.Lock()
	if c.visitor.flight == flight {
		c.visitor.flight = nil
		if err == nil {
			if strings.TrimSpace(vd) == "" {
				c.visitor.failure = &visitorDataFailure{sessionIdentity: identity, failedAt: c.now()}
			} else {
				c.visitor.failure = nil
			}
		}
	}
	c.visitor.mu.Unlock()
	close(flight.done)
}

func (c *InnerTube) fetchFreshVisitorDataNetwork(ctx context.Context, requestSession SessionSnapshot) (string, error) {
	start := c.now()
	c.logD(innerTubeTag, "fetchFreshVisitorData start")

	swCtx, swCancel := context.WithTimeout(ctx, serviceWorkerVisitorTimeout)
	swData := c.fetchServiceWorkerVisitorData(swCtx, requestSession)
	swCancel()

	data := swData
	source := "service-worker"
	if data == "" {
		source = "homepage"
		hp, err := c.fetchHomepageVisitorData(ctx, requestSession)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			c.logW(innerTubeTag, "fetchFreshVisitorData failed")
			return "", nil
		}
		data = utils.SanitizeVisitorData(hp)
	}
	if data != "" {
		updated := requestSession
		updated.VisitorData = data
		c.sess.publish(requestSession, updated)
	}
	elapsed := c.now().Sub(start).Milliseconds()
	c.logD(innerTubeTag, fmt.Sprintf("fetchFreshVisitorData success hasVisitorData=%t source=%s elapsed=%dms", data != "", source, elapsed))
	return data, nil
}

func (c *InnerTube) fetchServiceWorkerVisitorData(ctx context.Context, requestSession SessionSnapshot) string {
	resp, err := c.executeRequest(ctx, "fetchFreshVisitorData", false, false, 1, 500*time.Millisecond, 2.0, func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, visitorDataURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", models.UserAgentWeb)
		req.Header.Set("Accept", "application/json,text/plain,*/*")
		req.Header.Set("Accept-Language", requestSession.Locale.AcceptLanguageHeader())
		return c.doRaw(c.anonymousClient, req)
	})
	if err != nil {
		return ""
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return ""
	}
	unpacked, err := httpx.WrapGzipBody(resp)
	if err != nil {
		return ""
	}
	text, err := httpx.ReadTextLimited(unpacked, maxVisitorResponseBytes)
	if err != nil {
		return ""
	}
	return utils.SanitizeVisitorData(parseServiceWorkerVisitorData(text))
}

func (c *InnerTube) fetchHomepageVisitorData(ctx context.Context, requestSession SessionSnapshot) (string, error) {
	var found string
	resp, err := c.executeRequest(ctx, "fetchFreshVisitorData", true, false, 2, 500*time.Millisecond, 2.0, func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, originMusic, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", models.UserAgentWeb)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Accept-Language", requestSession.Locale.AcceptLanguageHeader())
		return c.doRaw(c.anonymousClient, req)
	})
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return "", nil
	}
	if resp.ContentLength > maxVisitorResponseBytes {
		_ = resp.Body.Close()
		return "", &ResponseTooLargeError{MaxBytes: maxVisitorResponseBytes}
	}
	unpacked, err := httpx.WrapGzipBody(resp)
	if err != nil {
		return "", err
	}
	html, err := httpx.ReadTextLimitedWithStop(unpacked, maxVisitorResponseBytes, func(prefix string) bool {
		if m := visitorDataRegex.FindStringSubmatch(prefix); len(m) == 2 {
			found = m[1]
			return true
		}
		return false
	})
	if err != nil {
		return "", err
	}
	if found != "" {
		return found, nil
	}
	if m := visitorDataRegex.FindStringSubmatch(html); len(m) == 2 {
		return m[1], nil
	}
	return "", nil
}

func parseServiceWorkerVisitorData(text string) string {
	_, rest, ok := strings.Cut(text, "\n")
	if !ok {
		rest = text
	}
	rest = strings.TrimLeft(rest, " \t\r\n")
	var root []any
	if err := json.Unmarshal([]byte(rest), &root); err != nil || len(root) < 1 {
		return ""
	}
	a0, ok := root[0].([]any)
	if !ok || len(a0) < 3 {
		return ""
	}
	a2, ok := a0[2].([]any)
	if !ok || len(a2) < 1 {
		return ""
	}
	a20, ok := a2[0].([]any)
	if !ok || len(a20) < 1 {
		return ""
	}
	a200, ok := a20[0].([]any)
	if !ok || len(a200) < 14 {
		return ""
	}
	s, ok := a200[13].(string)
	if !ok || strings.TrimSpace(s) == "" {
		return ""
	}
	return s
}
