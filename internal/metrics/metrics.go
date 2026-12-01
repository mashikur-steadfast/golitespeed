package metrics

import (
	"runtime"
	"sync/atomic"
	"time"
)

const cacheHitShards = 64

type cacheHitShard struct {
	hits  atomic.Int64
	bytes atomic.Int64
	_     [128 - 2*8]byte // Keep independent writers off the same cache line.
}

// Collector tracks live server performance metrics using lock-free atomic counters.
type Collector struct {
	startTime         time.Time
	requestsTotal     atomic.Int64
	activeConnections atomic.Int64
	bytesSent         atomic.Int64
	cacheMisses       atomic.Int64
	phpRequests       atomic.Int64
	phpErrors         atomic.Int64
	cacheHits         [cacheHitShards]cacheHitShard
}

// Snapshot is a point-in-time JSON-serializable view of server metrics.
type Snapshot struct {
	UptimeSeconds     int64   `json:"uptime_seconds"`
	RequestsTotal     int64   `json:"requests_total"`
	ActiveConnections int64   `json:"active_connections"`
	BytesSent         int64   `json:"bytes_sent"`
	CacheHits         int64   `json:"cache_hits"`
	CacheMisses       int64   `json:"cache_misses"`
	CacheHitRate      float64 `json:"cache_hit_rate"`
	PHPRequests       int64   `json:"php_requests"`
	PHPErrors         int64   `json:"php_errors"`
	MemoryAllocMB     float64 `json:"memory_alloc_mb"`
	Goroutines        int     `json:"goroutines"`
}

func New() *Collector {
	return &Collector{startTime: time.Now()}
}

func (c *Collector) IncActive()             { c.activeConnections.Add(1) }
func (c *Collector) DecActive()             { c.activeConnections.Add(-1) }
func (c *Collector) IncRequest(bytes int64) { c.requestsTotal.Add(1); c.bytesSent.Add(bytes) }
func (c *Collector) IncCacheMiss()          { c.cacheMisses.Add(1) }
func (c *Collector) IncPHPRequest(err bool) {
	c.phpRequests.Add(1)
	if err {
		c.phpErrors.Add(1)
	}
}

// RecordCacheHit accounts for a completed cache hit and the bytes it served.
// HTTP/1 callers use the connection ID to spread writes across the shards.
func (c *Collector) RecordCacheHit(connID uint64, bytes int64) {
	shard := &c.cacheHits[connID&(cacheHitShards-1)]
	shard.hits.Add(1)
	shard.bytes.Add(bytes)
}

// Snapshot returns current server metrics.
func (c *Collector) Snapshot() Snapshot {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	var hits, hitBytes int64
	for i := range c.cacheHits {
		hits += c.cacheHits[i].hits.Load()
		hitBytes += c.cacheHits[i].bytes.Load()
	}
	misses := c.cacheMisses.Load()
	var hitRate float64
	if total := hits + misses; total > 0 {
		hitRate = float64(hits) / float64(total) * 100
	}

	return Snapshot{
		UptimeSeconds:     int64(time.Since(c.startTime).Seconds()),
		RequestsTotal:     c.requestsTotal.Load() + hits,
		ActiveConnections: c.activeConnections.Load(),
		BytesSent:         c.bytesSent.Load() + hitBytes,
		CacheHits:         hits,
		CacheMisses:       misses,
		CacheHitRate:      hitRate,
		PHPRequests:       c.phpRequests.Load(),
		PHPErrors:         c.phpErrors.Load(),
		MemoryAllocMB:     float64(mem.Alloc) / (1024 * 1024),
		Goroutines:        runtime.NumGoroutine(),
	}
}
