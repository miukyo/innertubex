package innertubex

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/utils"
)

// SessionSnapshot is an immutable request identity. It contains sensitive
// credentials and must not be serialized or logged directly.
type SessionSnapshot struct {
	Locale               models.YouTubeLocale
	VisitorData          string
	DataSyncID           string
	DelegatedSessionID   string
	AuthUser             string
	Cookie               string
	Sapisid              string
	UseLoginForBrowse    bool
	RegionOverrideActive bool
	Generation           int64
}

func presence(s string) string {
	if strings.TrimSpace(s) == "" {
		return "missing"
	}
	return "present"
}

// String returns a redacted representation omitting all credentials and IDs.
func (s SessionSnapshot) String() string {
	return fmt.Sprintf(
		"SessionSnapshot(locale=%s/%s, visitorData=%s, dataSyncId=%s, delegatedSessionId=%s, authUser=%s, cookie=%s, sapisid=%s, useLoginForBrowse=%t, regionOverrideActive=%t, generation=%d)",
		s.Locale.GL, s.Locale.HL,
		presence(s.VisitorData),
		presence(s.DataSyncID),
		presence(s.DelegatedSessionID),
		presence(s.AuthUser),
		presence(s.Cookie),
		presence(s.Sapisid),
		s.UseLoginForBrowse,
		s.RegionOverrideActive,
		s.Generation,
	)
}

type sessionBoundRequest struct {
	id      uint64
	session SessionSnapshot
	cancel  context.CancelCauseFunc
}

type sessionSub struct {
	ch chan SessionSnapshot
}

type sessionManager struct {
	current   atomic.Pointer[SessionSnapshot]
	reqID     atomic.Uint64
	mu        sync.Mutex
	requests  []sessionBoundRequest
	subs      map[*sessionSub]struct{}
	closed    bool
}

func newSessionManager() *sessionManager {
	sm := &sessionManager{
		subs: make(map[*sessionSub]struct{}),
	}
	initial := SessionSnapshot{
		Locale:   models.DefaultYouTubeLocale(),
		AuthUser: "0",
	}
	sm.current.Store(&initial)
	return sm
}

func (sm *sessionManager) snapshot() SessionSnapshot {
	return *sm.current.Load()
}

func (sm *sessionManager) subscribe() (<-chan SessionSnapshot, func()) {
	sub := &sessionSub{ch: make(chan SessionSnapshot, 1)}
	sm.mu.Lock()
	cur := *sm.current.Load()
	sub.ch <- cur
	sm.subs[sub] = struct{}{}
	sm.mu.Unlock()
	unsub := func() {
		sm.mu.Lock()
		delete(sm.subs, sub)
		sm.mu.Unlock()
	}
	return sub.ch, unsub
}

func (sm *sessionManager) update(transform func(SessionSnapshot) SessionSnapshot) {
	sm.mu.Lock()
	cur := *sm.current.Load()
	updated := transform(cur)
	if updated == cur {
		sm.mu.Unlock()
		return
	}
	stale := sm.publishLocked(cur, updated)
	sm.mu.Unlock()
	for _, req := range stale {
		req.cancel(ErrSessionChanged)
	}
}

func (sm *sessionManager) publish(expected, updated SessionSnapshot) bool {
	sm.mu.Lock()
	cur := *sm.current.Load()
	if updated == expected {
		sm.mu.Unlock()
		return cur == expected
	}
	if cur != expected {
		sm.mu.Unlock()
		return false
	}
	stale := sm.publishLocked(cur, updated)
	sm.mu.Unlock()
	for _, req := range stale {
		req.cancel(ErrSessionChanged)
	}
	return true
}

func (sm *sessionManager) publishLocked(expected, updated SessionSnapshot) []sessionBoundRequest {
	updated.Generation = expected.Generation + 1
	cp := updated
	sm.current.Store(&cp)
	for sub := range sm.subs {
		select {
		case <-sub.ch:
		default:
		}
		select {
		case sub.ch <- cp:
		default:
		}
	}
	var active, stale []sessionBoundRequest
	for _, r := range sm.requests {
		if r.session.Generation > cp.Generation || SessionCompatible(r.session, cp) {
			active = append(active, r)
		} else {
			stale = append(stale, r)
		}
	}
	sm.requests = active
	return stale
}

func (sm *sessionManager) beginBound(parent context.Context, reqSession SessionSnapshot) (context.Context, func(), error) {
	if err := parent.Err(); err != nil {
		return nil, nil, err
	}
	sm.mu.Lock()
	if sm.closed {
		sm.mu.Unlock()
		return nil, nil, ErrClosed
	}
	if !SessionCompatible(reqSession, *sm.current.Load()) {
		sm.mu.Unlock()
		return nil, nil, ErrSessionChanged
	}
	ctx, cancel := context.WithCancelCause(parent)
	id := sm.reqID.Add(1)
	sm.requests = append(sm.requests, sessionBoundRequest{id: id, session: reqSession, cancel: cancel})
	sm.mu.Unlock()

	finish := func() {
		sm.mu.Lock()
		for i, r := range sm.requests {
			if r.id == id {
				sm.requests = append(sm.requests[:i], sm.requests[i+1:]...)
				break
			}
		}
		sm.mu.Unlock()
		cancel(nil)
	}
	return ctx, finish, nil
}

func (sm *sessionManager) checkCompatible(reqSession SessionSnapshot) error {
	if !SessionCompatible(reqSession, *sm.current.Load()) {
		return ErrSessionChanged
	}
	return nil
}

func (sm *sessionManager) closeAll() {
	sm.mu.Lock()
	sm.closed = true
	reqs := sm.requests
	sm.requests = nil
	sm.mu.Unlock()
	for _, r := range reqs {
		r.cancel(ErrClosed)
	}
}

// SessionCompatible reports whether expected and current represent the same
// logical session (allowing a single-step visitorData backfill).
func SessionCompatible(expected, current SessionSnapshot) bool {
	if expected.Generation == current.Generation {
		return true
	}
	if expected.VisitorData == "" && current.VisitorData != "" && current.Generation == expected.Generation+1 {
		backfilled := expected
		backfilled.VisitorData = current.VisitorData
		backfilled.Generation = current.Generation
		return backfilled == current
	}
	return false
}

func sanitizeAuthUser(value string) string {
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c >= '0' && c <= '9' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "0"
	}
	return b.String()
}

// SessionSnapshot returns the current immutable session snapshot.
func (c *InnerTube) SessionSnapshot() SessionSnapshot {
	return c.sess.snapshot()
}

// SubscribeSession returns a buffered channel receiving updated session snapshots
// and an unsubscribe function.
func (c *InnerTube) SubscribeSession() (<-chan SessionSnapshot, func()) {
	return c.sess.subscribe()
}

// SessionSnapshotWithVisitorData returns the current snapshot iff its visitor
// data matches visitorData and it remains compatible with expected.
func (c *InnerTube) SessionSnapshotWithVisitorData(expected SessionSnapshot, visitorData string) (SessionSnapshot, bool) {
	cur := c.sess.snapshot()
	if cur.VisitorData == visitorData && SessionCompatible(expected, cur) {
		return cur, true
	}
	return SessionSnapshot{}, false
}

func (c *InnerTube) Locale() models.YouTubeLocale { return c.sess.snapshot().Locale }
func (c *InnerTube) SetLocale(loc models.YouTubeLocale) {
	c.sess.update(func(s SessionSnapshot) SessionSnapshot { s.Locale = loc; return s })
}

func (c *InnerTube) VisitorData() string { return c.sess.snapshot().VisitorData }
func (c *InnerTube) SetVisitorData(vd string) {
	san := utils.SanitizeVisitorData(vd)
	c.sess.update(func(s SessionSnapshot) SessionSnapshot { s.VisitorData = san; return s })
}

func (c *InnerTube) DataSyncID() string { return c.sess.snapshot().DataSyncID }
func (c *InnerTube) SetDataSyncID(id string) {
	c.sess.update(func(s SessionSnapshot) SessionSnapshot { s.DataSyncID = id; return s })
}

func (c *InnerTube) AuthUser() string { return c.sess.snapshot().AuthUser }
func (c *InnerTube) SetAuthUser(au string) {
	san := sanitizeAuthUser(au)
	c.sess.update(func(s SessionSnapshot) SessionSnapshot { s.AuthUser = san; return s })
}

func (c *InnerTube) Cookie() string { return c.sess.snapshot().Cookie }

// SetCookie sanitizes and stores cookie, recomputing SAPISID automatically.
func (c *InnerTube) SetCookie(cookie string) error {
	if cookie == "" {
		c.sess.update(func(s SessionSnapshot) SessionSnapshot { s.Cookie = ""; s.Sapisid = ""; return s })
		return nil
	}
	san, err := utils.SanitizeCookieString(cookie)
	if err != nil {
		return err
	}
	sapisid := ResolveSapisidValue(san)
	c.sess.update(func(s SessionSnapshot) SessionSnapshot { s.Cookie = san; s.Sapisid = sapisid; return s })
	return nil
}

func (c *InnerTube) UseLoginForBrowse() bool { return c.sess.snapshot().UseLoginForBrowse }
func (c *InnerTube) SetUseLoginForBrowse(v bool) {
	c.sess.update(func(s SessionSnapshot) SessionSnapshot { s.UseLoginForBrowse = v; return s })
}

func (c *InnerTube) RegionOverrideActive() bool { return c.sess.snapshot().RegionOverrideActive }
func (c *InnerTube) SetRegionOverrideActive(v bool) {
	c.sess.update(func(s SessionSnapshot) SessionSnapshot { s.RegionOverrideActive = v; return s })
}

// ReplaceSession atomically replaces session fields after sanitization.
func (c *InnerTube) ReplaceSession(cookie, visitorData, dataSyncID, authUser string, useLoginForBrowse bool, delegatedSessionID string) error {
	var sanCookie string
	if cookie != "" {
		var err error
		sanCookie, err = utils.SanitizeCookieString(cookie)
		if err != nil {
			return err
		}
	}
	delegated := ""
	if strings.TrimSpace(delegatedSessionID) != "" {
		delegated = delegatedSessionID
	}
	sapisid := ResolveSapisidValue(sanCookie)
	sanVD := utils.SanitizeVisitorData(visitorData)
	sanAU := sanitizeAuthUser(authUser)
	c.sess.update(func(s SessionSnapshot) SessionSnapshot {
		s.VisitorData = sanVD
		s.DataSyncID = dataSyncID
		s.DelegatedSessionID = delegated
		s.AuthUser = sanAU
		s.Cookie = sanCookie
		s.Sapisid = sapisid
		s.UseLoginForBrowse = useLoginForBrowse
		return s
	})
	return nil
}

// ClearSessionIfMatches clears auth/visitor fields while preserving Locale and
// RegionOverrideActive if the current snapshot equals expected.
func (c *InnerTube) ClearSessionIfMatches(expected SessionSnapshot) bool {
	cleared := expected
	cleared.VisitorData = ""
	cleared.DataSyncID = ""
	cleared.DelegatedSessionID = ""
	cleared.AuthUser = "0"
	cleared.Cookie = ""
	cleared.Sapisid = ""
	cleared.UseLoginForBrowse = false
	return c.sess.publish(expected, cleared)
}

// HasSapCookieAuth reports whether the current session has both a cookie and SAPISID value.
func (c *InnerTube) HasSapCookieAuth() bool {
	return HasSapCookieAuth(c.sess.snapshot())
}

// HasSapCookieAuth reports whether snapshot has both a cookie and SAPISID value.
func HasSapCookieAuth(s SessionSnapshot) bool {
	return strings.TrimSpace(s.Cookie) != "" && strings.TrimSpace(s.Sapisid) != ""
}

// CreateIsolatedSession returns a new InnerTube sharing the caller's HTTP client,
// retry delay, clock, and logger, with independent mutable session state.
func (c *InnerTube) CreateIsolatedSession(includeAccount bool) *InnerTube {
	cur := c.SessionSnapshot()
	isolated := New(c.httpClient, WithLogger(c.logger), WithRetryDelay(c.retryDelay), WithClock(c.now))
	isolated.SetLocale(cur.Locale)
	isolated.SetRegionOverrideActive(cur.RegionOverrideActive)
	if includeAccount {
		_ = isolated.ReplaceSession(cur.Cookie, cur.VisitorData, cur.DataSyncID, cur.AuthUser, cur.UseLoginForBrowse, cur.DelegatedSessionID)
	} else {
		_ = isolated.ReplaceSession("", cur.VisitorData, "", "0", false, "")
	}
	return isolated
}
