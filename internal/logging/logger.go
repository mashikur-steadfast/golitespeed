package logging

import (
	"log/slog"
	"net"
	"os"
	"sync"
	"time"
)

// AccessEntry represents a single HTTP access log entry.
type AccessEntry struct {
	Timestamp  time.Time `json:"timestamp"`
	Method     string    `json:"method"`
	Host       string    `json:"host"`
	Path       string    `json:"path"`
	Status     int       `json:"status"`
	DurationMs float64   `json:"duration_ms"`
	Bytes      int64     `json:"bytes"`
	Cache      string    `json:"cache"`
	RemoteAddr string    `json:"remote_addr"`
	addr       net.Addr  // Format an immutable connection address in the log worker.
}

// Logger wraps slog and maintains a bounded ring buffer of recent access logs via an async channel.
type Logger struct {
	Slog          *slog.Logger
	AccessEnabled bool

	ch      chan AccessEntry
	mu      sync.RWMutex
	entries []AccessEntry
	maxSize int
	next    int
}

// New creates a Logger with an async ring buffer so request hot paths never block on a mutex.
func New(level string, maxEntries int) *Logger {
	if maxEntries <= 0 {
		maxEntries = 200
	}
	var lvl slog.Level
	accessEnabled := true
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
		accessEnabled = false
	case "error":
		lvl = slog.LevelError
		accessEnabled = false
	default:
		lvl = slog.LevelInfo
	}
	handler := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: lvl})
	l := &Logger{
		Slog:          slog.New(handler),
		AccessEnabled: accessEnabled,
		ch:            make(chan AccessEntry, 4096),
		entries:       make([]AccessEntry, 0, maxEntries),
		maxSize:       maxEntries,
	}
	go l.drain()
	return l
}

func (l *Logger) drain() {
	for e := range l.ch {
		if e.addr != nil {
			e.RemoteAddr = e.addr.String()
			e.addr = nil
		}
		l.mu.Lock()
		if len(l.entries) < l.maxSize {
			l.entries = append(l.entries, e)
		} else {
			l.entries[l.next] = e
		}
		l.next++
		if l.next == l.maxSize {
			l.next = 0
		}
		l.mu.Unlock()
	}
}

// RecordAccessFrom defers formatting the connection address until a log is drained.
func (l *Logger) RecordAccessFrom(e AccessEntry, addr net.Addr) {
	e.addr = addr
	l.RecordAccess(e)
}

// RecordAccess enqueues an access log entry non-blockingly.
func (l *Logger) RecordAccess(e AccessEntry) {
	select {
	case l.ch <- e:
	default:
	}
}

// Recent returns the most recent access log entries (newest first).
func (l *Logger) Recent(limit int) []AccessEntry {
	l.mu.RLock()
	defer l.mu.RUnlock()

	n := len(l.entries)
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]AccessEntry, limit)
	next := l.next
	for i := range out {
		if next == 0 {
			next = n
		}
		next--
		out[i] = l.entries[next]
	}
	return out
}
