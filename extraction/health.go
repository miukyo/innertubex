package extraction

import (
	"sync"
	"time"
)

type ClientFailureKind string

const (
	FailureKindPlayerRequest  ClientFailureKind = "PLAYER_REQUEST"
	FailureKindPlayability    ClientFailureKind = "PLAYABILITY"
	FailureKindToken          ClientFailureKind = "TOKEN"
	FailureKindMediaForbidden ClientFailureKind = "MEDIA_FORBIDDEN"
	FailureKindMediaFailure   ClientFailureKind = "MEDIA_FAILURE"
)

type ClientHealthContent string

const (
	HealthContentNormal        ClientHealthContent = "NORMAL"
	HealthContentExplicit      ClientHealthContent = "EXPLICIT"
	HealthContentKids          ClientHealthContent = "KIDS"
	HealthContentAgeRestricted ClientHealthContent = "AGE_RESTRICTED"
	HealthContentLive          ClientHealthContent = "LIVE"
	HealthContentUpload        ClientHealthContent = "UPLOAD"
)

type ClientHealthScope struct {
	Content       ClientHealthContent
	Authenticated bool
	WantVideo     bool
}

func HealthScopeFrom(hints ContentHints, authenticated bool) ClientHealthScope {
	content := HealthContentNormal
	switch {
	case hints.IsUploaded != nil && *hints.IsUploaded:
		content = HealthContentUpload
	case hints.IsLive != nil && *hints.IsLive:
		content = HealthContentLive
	case hints.IsAgeRestricted != nil && *hints.IsAgeRestricted:
		content = HealthContentAgeRestricted
	case hints.IsKidsContent != nil && *hints.IsKidsContent:
		content = HealthContentKids
	case hints.IsExplicit != nil && *hints.IsExplicit:
		content = HealthContentExplicit
	}
	return ClientHealthScope{Content: content, Authenticated: authenticated, WantVideo: hints.WantVideo}
}

type ClientHealthMonitor interface {
	ScoreAdjustment(clientID string, scope *ClientHealthScope) int
	RecordSuccess(clientID string, scope *ClientHealthScope)
	RecordFailure(clientID string, kind ClientFailureKind, scope *ClientHealthScope)
}

type nopHealthMonitor struct{}

func (nopHealthMonitor) ScoreAdjustment(string, *ClientHealthScope) int           { return 0 }
func (nopHealthMonitor) RecordSuccess(string, *ClientHealthScope)                 {}
func (nopHealthMonitor) RecordFailure(string, ClientFailureKind, *ClientHealthScope) {}

var NopHealthMonitor ClientHealthMonitor = nopHealthMonitor{}

const (
	healthMaxConsecutiveFailures = 5
	healthFailurePenalty         = 18
	healthCooldownPenalty        = 1_000
	healthFailuresBeforeCooldown = 2
	healthDefaultCooldownMs      = int64(2 * 60 * 1000)
	healthForbiddenCooldownMs    = int64(10 * 60 * 1000)
	healthMaxEntries             = 128
	healthFailureMemoryMs        = int64(10 * 60 * 1000)
)

type healthKey struct {
	clientID string
	hasScope bool
	scope    ClientHealthScope
}

type healthEntry struct {
	consecutiveFailures int
	cooldownUntilMs     int64
	lastFailureAtMs     int64
}

// InMemoryClientHealthMonitor tracks per-client failure streaks and cooldowns.
type InMemoryClientHealthMonitor struct {
	mu          sync.Mutex
	sessionGen  func() int64
	nowMs       func() int64
	generation  int64
	entries     map[healthKey]healthEntry
	order       []healthKey
}

func NewInMemoryClientHealthMonitor(sessionGen func() int64, nowMs func() int64) *InMemoryClientHealthMonitor {
	if sessionGen == nil {
		sessionGen = func() int64 { return 0 }
	}
	if nowMs == nil {
		nowMs = func() int64 { return time.Now().UnixMilli() }
	}
	return &InMemoryClientHealthMonitor{
		sessionGen: sessionGen,
		nowMs:      nowMs,
		generation: sessionGen(),
		entries:    make(map[healthKey]healthEntry),
	}
}

func makeHealthKey(clientID string, scope *ClientHealthScope) healthKey {
	if scope == nil {
		return healthKey{clientID: clientID}
	}
	return healthKey{clientID: clientID, hasScope: true, scope: *scope}
}

func (m *InMemoryClientHealthMonitor) syncGenLocked(gen int64) {
	if m.generation == gen {
		return
	}
	m.generation = gen
	var kept []healthKey
	for _, k := range m.order {
		if k.hasScope && k.scope.Authenticated {
			delete(m.entries, k)
		} else {
			kept = append(kept, k)
		}
	}
	m.order = kept
}

func (m *InMemoryClientHealthMonitor) ScoreAdjustment(clientID string, scope *ClientHealthScope) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncGenLocked(m.sessionGen())
	now := m.nowMs()
	total := 0
	keys := []healthKey{{clientID: clientID}}
	if scope != nil {
		keys = append(keys, makeHealthKey(clientID, scope))
	}
	for _, k := range keys {
		e, ok := m.entries[k]
		if !ok || now-e.lastFailureAtMs >= healthFailureMemoryMs {
			continue
		}
		total -= min(e.consecutiveFailures, healthMaxConsecutiveFailures) * healthFailurePenalty
		if e.cooldownUntilMs > now {
			total -= healthCooldownPenalty
		}
	}
	return total
}

func (m *InMemoryClientHealthMonitor) RecordSuccess(clientID string, scope *ClientHealthScope) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncGenLocked(m.sessionGen())
	k := makeHealthKey(clientID, scope)
	delete(m.entries, k)
	for i, existing := range m.order {
		if existing == k {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
}

func (m *InMemoryClientHealthMonitor) RecordFailure(clientID string, kind ClientFailureKind, scope *ClientHealthScope) {
	m.recordFailureForGen(clientID, kind, scope, m.sessionGen())
}

func (m *InMemoryClientHealthMonitor) recordFailureForGen(clientID string, kind ClientFailureKind, scope *ClientHealthScope, expectedGen int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	curGen := m.sessionGen()
	if expectedGen != curGen {
		return
	}
	m.syncGenLocked(curGen)
	now := m.nowMs()
	k := makeHealthKey(clientID, scope)
	prev, ok := m.entries[k]
	consec := 1
	if ok && now-prev.lastFailureAtMs < healthFailureMemoryMs {
		consec = prev.consecutiveFailures + 1
	}
	cooldown := int64(0)
	if kind == FailureKindMediaForbidden {
		cooldown = healthForbiddenCooldownMs
	} else if consec >= healthFailuresBeforeCooldown {
		cooldown = healthDefaultCooldownMs
	}
	m.entries[k] = healthEntry{
		consecutiveFailures: consec,
		cooldownUntilMs:     now + cooldown,
		lastFailureAtMs:     now,
	}
	for i, existing := range m.order {
		if existing == k {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	m.order = append(m.order, k)
	for len(m.order) > healthMaxEntries {
		oldest := m.order[0]
		m.order = m.order[1:]
		delete(m.entries, oldest)
	}
}
