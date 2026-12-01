package cache

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golitespeed/internal/compression"
)

var coarseNowNano atomic.Int64

func init() {
	coarseNowNano.Store(time.Now().UnixNano())
	go func() {
		t := time.NewTicker(100 * time.Millisecond)
		for range t.C {
			coarseNowNano.Store(time.Now().UnixNano())
		}
	}()
}

// Entry stores a cached HTTP response.
type Entry struct {
	Domain        string      `json:"domain"`
	Key           string      `json:"key"`
	URI           string      `json:"uri,omitempty"`
	Status        int         `json:"status"`
	Headers       http.Header `json:"headers"`
	ContentType   string      `json:"content_type,omitempty"`
	ContentLength string      `json:"content_length,omitempty"`
	CTSlice       []string    `json:"-"`
	CLSlice       []string    `json:"-"`
	Tags          []string    `json:"tags,omitempty"`
	Body          []byte      `json:"body"`
	ExpiresAt     time.Time   `json:"expires_at"`
	expires       int64
	lruElem       *list.Element
	gzip          *gzipVariant
}

type entryKey struct{ domain, uri string }

type gzipVariant struct {
	once   sync.Once
	body   []byte
	length []string
}

// Stats reports cache usage.
type Stats struct {
	Enabled     bool  `json:"enabled"`
	Entries     int   `json:"entries"`
	Bytes       int64 `json:"bytes"`
	MaxBytes    int64 `json:"max_bytes"`
	DiskEnabled bool  `json:"disk_enabled"`
}

// Store is a thread-safe two-tier (L1 memory with LRU eviction + L2 disk) per-tenant full-page cache.
type Store struct {
	enabled       bool
	ttl           time.Duration
	bypassCookies []string
	diskDir       string
	maxBytes      int64

	entries sync.Map // entryKey -> *Entry; memory hits don't take mu.
	mu      sync.Mutex
	tags    map[string]map[entryKey]struct{}
	lru     list.List
	bytes   int64
	diskRev atomic.Uint64 // Detect disk changes while a promotion reads outside mu.
}

// ParseSize converts human sizes like "256MB" or "1GB" into bytes.
func ParseSize(s string) int64 {
	s = strings.TrimSpace(strings.ToUpper(s))
	if s == "" {
		return 0
	}
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "GB"):
		mult = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "GB")
	case strings.HasSuffix(s, "MB"):
		mult = 1024 * 1024
		s = strings.TrimSuffix(s, "MB")
	case strings.HasSuffix(s, "KB"):
		mult = 1024
		s = strings.TrimSuffix(s, "KB")
	case strings.HasSuffix(s, "B"):
		s = strings.TrimSuffix(s, "B")
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n * mult
}

// New creates an in-memory cache store.
func New(enabled bool, ttl time.Duration, bypassCookies []string) *Store {
	return NewWithLimits(enabled, ttl, bypassCookies, "", 0)
}

// NewWithDisk creates a two-tier (memory + optional disk) cache store.
func NewWithDisk(enabled bool, ttl time.Duration, bypassCookies []string, diskDir string) *Store {
	return NewWithLimits(enabled, ttl, bypassCookies, diskDir, 0)
}

// NewWithLimits creates a two-tier cache store with bounded maxBytes LRU eviction.
func NewWithLimits(enabled bool, ttl time.Duration, bypassCookies []string, diskDir string, maxBytes int64) *Store {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	if diskDir != "" {
		_ = os.MkdirAll(diskDir, 0750)
	}
	return &Store{
		enabled:       enabled,
		ttl:           ttl,
		bypassCookies: bypassCookies,
		diskDir:       diskDir,
		maxBytes:      maxBytes,
		tags:          make(map[string]map[entryKey]struct{}),
	}
}

func makeKey(domain, uri string) string {
	return domain + "|" + uri
}

func diskHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (s *Store) diskPath(key string) string {
	h := diskHash(key)
	return filepath.Join(s.diskDir, h[:2], h+".json")
}

// Enabled reports whether requests can use the cache.
func (s *Store) Enabled() bool { return s.enabled }

// ShouldBypass returns true when a request must not be served from cache.
func (s *Store) ShouldBypass(r *http.Request) bool {
	if !s.enabled {
		return true
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return true
	}
	if r.Header.Get("Authorization") != "" || r.Header.Get("Range") != "" {
		return true
	}
	if len(s.bypassCookies) == 0 || r.Header.Get("Cookie") == "" {
		return false
	}
	for _, c := range r.Cookies() {
		for _, prefix := range s.bypassCookies {
			if strings.HasPrefix(c.Name, prefix) {
				return true
			}
		}
	}
	return false
}

// GetPtr retrieves a non-expired entry. Published response data is read-only.
func (s *Store) GetPtr(domain, uri string) (*Entry, bool) {
	if !s.enabled {
		return nil, false
	}
	k := entryKey{domain, uri}
	if e := s.load(k); e != nil {
		if coarseNowNano.Load() <= e.expires {
			return e, true
		}
		return s.expire(k)
	}
	if s.diskDir == "" {
		return nil, false
	}
	return s.promote(k)
}

func (s *Store) load(k entryKey) *Entry {
	if v, ok := s.entries.Load(k); ok {
		return v.(*Entry)
	}
	return nil
}

func (s *Store) expire(k entryKey) (*Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentLocked(k)
}

func (s *Store) currentLocked(k entryKey) (*Entry, bool) {
	if e := s.load(k); e != nil {
		if coarseNowNano.Load() <= e.expires {
			return e, true
		}
		s.deleteLocked(k, e)
	}
	return nil, false
}

func (s *Store) promote(k entryKey) (*Entry, bool) {
	key := makeKey(k.domain, k.uri)
	revision := s.diskRev.Load()
	e, err := s.readDisk(key)
	if err != nil {
		return nil, false // A disk miss never serializes with other requests.
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.load(k) != nil {
		return s.currentLocked(k)
	}
	if revision != s.diskRev.Load() {
		// A write or purge raced the disk read; don't resurrect the old copy.
		e, err = s.readDisk(key)
		if err != nil {
			return nil, false
		}
	}
	e.expires = e.ExpiresAt.UnixNano()
	if coarseNowNano.Load() > e.expires {
		s.removeDiskLocked(key)
		return nil, false
	}
	e.Domain, e.Key, e.URI = k.domain, key, key[len(k.domain)+1:]
	e.prepare()
	s.storeLocked(&e)
	s.evictIfNeededLocked()
	return &e, true
}

// Get retrieves a non-expired cache entry from L1 memory, falling back to L2 disk.
func (s *Store) Get(domain, uri string) (Entry, bool) {
	e, ok := s.GetPtr(domain, uri)
	if !ok {
		return Entry{}, false
	}
	return *e, true
}

// Set stores a cacheable response using the store's default TTL.
func (s *Store) Set(domain, uri string, status int, headers http.Header, body []byte) {
	s.SetWithTTL(domain, uri, status, headers, body, s.ttl)
}

// SetWithTTL stores a cacheable response with an explicit TTL, enforcing maxBytes LRU eviction.
func (s *Store) SetWithTTL(domain, uri string, status int, headers http.Header, body []byte, ttl time.Duration) {
	if !s.enabled || status != http.StatusOK {
		return
	}
	if ttl <= 0 {
		ttl = s.ttl
	}
	key := makeKey(domain, uri)
	clonedHeaders := headers.Clone()
	bodyCopy := make([]byte, len(body))
	copy(bodyCopy, body)

	tags := parseTags(domain, headers)
	ct := clonedHeaders.Get("Content-Type")
	cl := strconv.Itoa(len(bodyCopy))
	e := &Entry{
		Domain:        key[:len(domain)],
		Key:           key,
		URI:           key[len(domain)+1:], // Own the URI even when the caller borrows a request buffer.
		Status:        status,
		Headers:       clonedHeaders,
		ContentType:   ct,
		ContentLength: cl,
		Tags:          tags,
		Body:          bodyCopy,
		ExpiresAt:     time.Now().Add(ttl),
	}
	e.expires = e.ExpiresAt.UnixNano()
	e.prepare()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.storeLocked(e)
	s.evictIfNeededLocked()

	if s.diskDir != "" {
		s.writeDisk(*e)
	}
}

func (e *Entry) prepare() {
	e.CTSlice = []string{e.ContentType}
	e.CLSlice = []string{e.ContentLength}
	if len(e.Body) >= 128 && e.Headers.Get("Content-Encoding") == "" && compression.IsCompressible(e.ContentType) {
		e.gzip = new(gzipVariant)
	}
}

// CanGzip reports whether the response is eligible for an on-demand gzip variant.
func (e *Entry) CanGzip() bool { return e.gzip != nil }

// Gzip returns a shared gzip representation and its Content-Length, if the
// variant saves space and fits alongside the identity body in the cache budget.
func (s *Store) Gzip(e *Entry) ([]byte, []string) {
	v := e.gzip
	if v == nil {
		return nil, nil
	}
	v.once.Do(func() {
		body := compression.GzipBytes(e.Body)
		if len(body) >= len(e.Body) {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.load(entryKey{e.Domain, e.URI}) != e || (s.maxBytes > 0 && int64(cap(body)) > s.maxBytes-s.bytes) {
			return
		}
		v.body = body
		v.length = []string{strconv.Itoa(len(body))}
		s.bytes += int64(cap(body))
	})
	return v.body, v.length
}

func (s *Store) storeLocked(e *Entry) {
	k := entryKey{e.Domain, e.URI}
	if old := s.load(k); old != nil {
		s.unlinkLocked(k, old)
	}
	e.lruElem = s.lru.PushFront(e)
	s.bytes += int64(len(e.Body))
	s.indexTagsLocked(k, e.Tags)
	s.entries.Store(k, e)
}

func (s *Store) evictIfNeededLocked() {
	if s.maxBytes <= 0 {
		return
	}
	for s.bytes > s.maxBytes {
		e := s.lru.Back().Value.(*Entry)
		s.deleteLocked(entryKey{e.Domain, e.URI}, e)
	}
}

// Purge clears cached entries for a specific domain, or all entries when domain is empty.
func (s *Store) Purge(domain string) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	if domain == "" {
		removed := s.lru.Len()
		s.entries.Clear()
		clear(s.tags)
		s.lru.Init()
		s.bytes = 0
		if s.diskDir != "" {
			_ = os.RemoveAll(s.diskDir)
			_ = os.MkdirAll(s.diskDir, 0750)
			s.diskRev.Add(1)
		}
		return removed
	}

	removed := 0
	for elem := s.lru.Front(); elem != nil; {
		e := elem.Value.(*Entry)
		elem = elem.Next()
		if e.Domain == domain {
			s.deleteLocked(entryKey{e.Domain, e.URI}, e)
			removed++
		}
	}
	return removed
}

// PurgeTag invalidates all entries matching a domain-scoped cache tag.
func (s *Store) PurgeTag(domain, tag string) int {
	scoped := domain + ":" + strings.TrimSpace(tag)
	s.mu.Lock()
	defer s.mu.Unlock()

	keys, ok := s.tags[scoped]
	if !ok {
		return 0
	}
	removed := 0
	for k := range keys {
		if e := s.load(k); e != nil {
			s.deleteLocked(k, e)
			removed++
		}
	}
	delete(s.tags, scoped)
	return removed
}

// Stats returns current cache entry count and memory usage.
func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{
		Enabled:     s.enabled,
		Entries:     s.lru.Len(),
		Bytes:       s.bytes,
		MaxBytes:    s.maxBytes,
		DiskEnabled: s.diskDir != "",
	}
}

func (s *Store) indexTagsLocked(key entryKey, tags []string) {
	for _, t := range tags {
		set, ok := s.tags[t]
		if !ok {
			set = make(map[entryKey]struct{})
			s.tags[t] = set
		}
		set[key] = struct{}{}
	}
}

func (s *Store) unlinkLocked(k entryKey, e *Entry) {
	s.bytes -= int64(len(e.Body))
	if e.gzip != nil {
		s.bytes -= int64(cap(e.gzip.body))
	}
	s.lru.Remove(e.lruElem)
	for _, t := range e.Tags {
		keys := s.tags[t]
		delete(keys, k)
		if len(keys) == 0 {
			delete(s.tags, t)
		}
	}
}

func (s *Store) deleteLocked(k entryKey, e *Entry) {
	s.entries.Delete(k)
	s.unlinkLocked(k, e)
	if s.diskDir != "" {
		s.removeDiskLocked(e.Key)
	}
}

func (s *Store) removeDiskLocked(key string) {
	_ = os.Remove(s.diskPath(key))
	s.diskRev.Add(1)
}

func (s *Store) writeDisk(e Entry) {
	p := s.diskPath(e.Key)
	if err := os.MkdirAll(filepath.Dir(p), 0750); err != nil {
		return
	}
	data, err := json.Marshal(e)
	if err != nil {
		return
	}
	_ = os.WriteFile(p, data, 0640)
	s.diskRev.Add(1)
}

func (s *Store) readDisk(key string) (Entry, error) {
	data, err := os.ReadFile(s.diskPath(key))
	if err != nil {
		return Entry{}, err
	}
	var e Entry
	if err := json.Unmarshal(data, &e); err != nil {
		return Entry{}, err
	}
	return e, nil
}

func parseTags(domain string, headers http.Header) []string {
	raw := headers.Get("X-GoLiteSpeed-Tag")
	if raw == "" {
		raw = headers.Get("X-LiteSpeed-Tag")
	}
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, domain+":"+t)
		}
	}
	return out
}
