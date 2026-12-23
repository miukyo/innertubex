package cipher

import "sync"

// PlayerConfigRepository stores remote Faraday player config metadata and cache state.
type PlayerConfigRepository interface {
	Enabled() bool
	SourceURL() string
	DefaultSourceURL() string
	CachedJSON() string
	SetCachedJSON(string)
	CachedAtMs() int64
	SetCachedAtMs(int64)
	CachedSourceURL() string
	SetCachedSourceURL(string)
	CachedEtag() string
	SetCachedEtag(string)
}

type disabledRepo struct{}

func (disabledRepo) Enabled() bool            { return false }
func (disabledRepo) SourceURL() string        { return "" }
func (disabledRepo) DefaultSourceURL() string { return "" }
func (disabledRepo) CachedJSON() string       { return "" }
func (disabledRepo) SetCachedJSON(string)     {}
func (disabledRepo) CachedAtMs() int64        { return 0 }
func (disabledRepo) SetCachedAtMs(int64)      {}
func (disabledRepo) CachedSourceURL() string  { return "" }
func (disabledRepo) SetCachedSourceURL(string) {}
func (disabledRepo) CachedEtag() string       { return "" }
func (disabledRepo) SetCachedEtag(string)     {}

// DisabledPlayerConfigRepository returns a non-persistent disabled repository.
func DisabledPlayerConfigRepository() PlayerConfigRepository {
	return disabledRepo{}
}

// MemoryPlayerConfigRepository is a thread-safe in-memory PlayerConfigRepository.
type MemoryPlayerConfigRepository struct {
	mu              sync.Mutex
	enabled         bool
	sourceURL       string
	defaultURL      string
	cachedJSON      string
	cachedAtMs      int64
	cachedSourceURL string
	cachedEtag      string
}

func NewMemoryPlayerConfigRepository(enabled bool, sourceURL, defaultSourceURL string) *MemoryPlayerConfigRepository {
	return &MemoryPlayerConfigRepository{
		enabled:    enabled,
		sourceURL:  sourceURL,
		defaultURL: defaultSourceURL,
	}
}

func (r *MemoryPlayerConfigRepository) Enabled() bool            { r.mu.Lock(); defer r.mu.Unlock(); return r.enabled }
func (r *MemoryPlayerConfigRepository) SourceURL() string        { r.mu.Lock(); defer r.mu.Unlock(); return r.sourceURL }
func (r *MemoryPlayerConfigRepository) DefaultSourceURL() string { r.mu.Lock(); defer r.mu.Unlock(); return r.defaultURL }
func (r *MemoryPlayerConfigRepository) CachedJSON() string       { r.mu.Lock(); defer r.mu.Unlock(); return r.cachedJSON }
func (r *MemoryPlayerConfigRepository) SetCachedJSON(v string)   { r.mu.Lock(); r.cachedJSON = v; r.mu.Unlock() }
func (r *MemoryPlayerConfigRepository) CachedAtMs() int64        { r.mu.Lock(); defer r.mu.Unlock(); return r.cachedAtMs }
func (r *MemoryPlayerConfigRepository) SetCachedAtMs(v int64)    { r.mu.Lock(); r.cachedAtMs = v; r.mu.Unlock() }
func (r *MemoryPlayerConfigRepository) CachedSourceURL() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cachedSourceURL
}
func (r *MemoryPlayerConfigRepository) SetCachedSourceURL(v string) {
	r.mu.Lock()
	r.cachedSourceURL = v
	r.mu.Unlock()
}
func (r *MemoryPlayerConfigRepository) CachedEtag() string     { r.mu.Lock(); defer r.mu.Unlock(); return r.cachedEtag }
func (r *MemoryPlayerConfigRepository) SetCachedEtag(v string) { r.mu.Lock(); r.cachedEtag = v; r.mu.Unlock() }
