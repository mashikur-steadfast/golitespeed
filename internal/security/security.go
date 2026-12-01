package security

import (
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const numShards = 64

var coarseSec atomic.Int64

func init() {
	coarseSec.Store(time.Now().Unix())
	go func() {
		t := time.NewTicker(250 * time.Millisecond)
		for range t.C {
			coarseSec.Store(time.Now().Unix())
		}
	}()
}

// Config configures IP access control and per-IP rate limiting.
type Config struct {
	AllowIPs       []string
	DenyIPs        []string
	RateLimitRPS   int
	RateLimitBurst int
}

type bucket struct {
	tokens  float64
	lastSec int64
}

type shard struct {
	mu      sync.Mutex
	buckets map[string]*bucket
}

// Guard enforces IP allow/deny rules and per-IP token-bucket rate limiting.
type Guard struct {
	hasAllow bool
	allow    []netip.Prefix
	deny     []netip.Prefix

	rps    float64
	burst  float64
	shards [numShards]shard
}

// NewGuard creates a security Guard from config.
func NewGuard(cfg Config) *Guard {
	g := &Guard{
		hasAllow: len(cfg.AllowIPs) > 0,
		allow:    parsePrefixes(cfg.AllowIPs),
		deny:     parsePrefixes(cfg.DenyIPs),
		rps:      float64(cfg.RateLimitRPS),
		burst:    float64(cfg.RateLimitBurst),
	}
	if g.rps > 0 && g.burst <= 0 {
		g.burst = g.rps * 2
	}
	for i := range g.shards {
		g.shards[i].buckets = make(map[string]*bucket)
	}
	return g
}

func parsePrefixes(items []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(items))
	for _, raw := range items {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p)
			continue
		}
		if addr, err := netip.ParseAddr(s); err == nil {
			out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	return out
}

// Enabled reports whether any IP ACL or rate limit rule is active.
func (g *Guard) Enabled() bool {
	return g != nil && (g.hasAllow || len(g.deny) > 0 || g.rps > 0)
}

// Allow checks IP allow/deny lists and per-IP rate limit.
// Returns (allowed, reason).
func (g *Guard) Allow(remoteIP string) (bool, string) {
	if g == nil {
		return true, ""
	}

	if len(g.deny) > 0 || g.hasAllow {
		addr, err := netip.ParseAddr(stripPort(remoteIP))
		if err == nil {
			for _, p := range g.deny {
				if p.Contains(addr) {
					return false, "ip_denied"
				}
			}
			if g.hasAllow {
				matched := false
				for _, p := range g.allow {
					if p.Contains(addr) {
						matched = true
						break
					}
				}
				if !matched {
					return false, "ip_not_allowed"
				}
			}
		}
	}

	if g.rps <= 0 {
		return true, ""
	}

	ipKey := stripPort(remoteIP)
	sh := &g.shards[fnv32(ipKey)&(numShards-1)]
	now := coarseSec.Load()

	sh.mu.Lock()
	b := sh.buckets[ipKey]
	if b == nil {
		sh.buckets[ipKey] = &bucket{
			tokens:  g.burst - 1,
			lastSec: now,
		}
		sh.mu.Unlock()
		return true, ""
	}

	if elapsed := now - b.lastSec; elapsed > 0 {
		b.tokens += float64(elapsed) * g.rps
		if b.tokens > g.burst {
			b.tokens = g.burst
		}
		b.lastSec = now
	}
	if b.tokens < 1 {
		sh.mu.Unlock()
		return false, "rate_limited"
	}
	b.tokens--
	sh.mu.Unlock()
	return true, ""
}

func stripPort(s string) string {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().String()
	}
	return s
}

func fnv32(s string) uint32 {
	var h uint32 = 2166136261
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}
