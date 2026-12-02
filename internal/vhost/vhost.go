package vhost

import (
	"net"
	"strings"
	"sync"
	"sync/atomic"

	"golitespeed/internal/config"
)

// Site represents a configured virtual host.
type Site struct {
	Domain      string                    `json:"domain"`
	Aliases     []string                  `json:"aliases"`
	Root        string                    `json:"root"`
	PHPVersion  string                    `json:"php_version"`
	PHPSocket   string                    `json:"php_socket"`
	IndexFiles  []string                  `json:"index_files"`
	ProxyRoutes []config.ProxyRouteConfig `json:"proxy_routes,omitempty"`
	Enabled     bool                      `json:"enabled"`
}

// MatchProxy returns the upstream target URL for the longest matching path prefix.
func (s *Site) MatchProxy(reqPath string) (string, bool) {
	if s == nil || len(s.ProxyRoutes) == 0 {
		return "", false
	}
	var bestTarget string
	bestLen := -1
	for _, pr := range s.ProxyRoutes {
		prefix := strings.TrimSpace(pr.PathPrefix)
		target := strings.TrimSpace(pr.Target)
		if target == "" {
			continue
		}
		if prefix == "" || prefix == "/" {
			if 1 > bestLen {
				bestLen = 1
				bestTarget = target
			}
			continue
		}
		if !strings.HasPrefix(prefix, "/") {
			prefix = "/" + prefix
		}
		prefix = strings.TrimRight(prefix, "/")
		if reqPath == prefix || strings.HasPrefix(reqPath, prefix+"/") {
			if len(prefix) > bestLen {
				bestLen = len(prefix)
				bestTarget = target
			}
		}
	}
	return bestTarget, bestLen >= 0
}

type vhostTable struct {
	exact    map[string]*Site
	wildcard map[string]*Site
	fallback *Site
}

// Manager resolves incoming Host headers to virtual hosts lock-free.
type Manager struct {
	mu       sync.Mutex
	exact    map[string]*Site
	wildcard map[string]*Site
	list     []*Site
	fallback *Site
	table    atomic.Pointer[vhostTable]
}

// NewManager initializes a virtual host manager from config.
func NewManager(vhosts []config.VHostConfig, phpCfg config.PHPConfig) *Manager {
	m := &Manager{
		exact:    make(map[string]*Site),
		wildcard: make(map[string]*Site),
	}
	for _, vc := range vhosts {
		m.Add(siteFromConfig(vc, phpCfg))
	}
	m.publishLocked()
	return m
}

func (m *Manager) publishLocked() {
	ex := make(map[string]*Site, len(m.exact))
	for k, v := range m.exact {
		ex[k] = v
	}
	wc := make(map[string]*Site, len(m.wildcard))
	for k, v := range m.wildcard {
		wc[k] = v
	}
	m.table.Store(&vhostTable{
		exact:    ex,
		wildcard: wc,
		fallback: m.fallback,
	})
}

func siteFromConfig(vc config.VHostConfig, phpCfg config.PHPConfig) *Site {
	ver := vc.PHPVersion
	if ver == "" {
		ver = phpCfg.DefaultVersion
	}
	sock := vc.PHPSocket
	if sock == "" {
		if pv, ok := phpCfg.Versions[ver]; ok {
			sock = pv.Socket
		}
	}
	idx := vc.IndexFiles
	if len(idx) == 0 {
		idx = []string{"index.php", "index.html"}
	}
	return &Site{
		Domain:      strings.ToLower(vc.Domain),
		Aliases:     vc.Aliases,
		Root:        vc.Root,
		PHPVersion:  ver,
		PHPSocket:   sock,
		IndexFiles:  idx,
		ProxyRoutes: vc.ProxyRoutes,
		Enabled:     vc.Enabled,
	}
}

// Add registers or updates a virtual host.
func (m *Manager) Add(s *Site) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.fallback == nil {
		m.fallback = s
	}
	m.registerDomainLocked(s.Domain, s)
	for _, alias := range s.Aliases {
		m.registerDomainLocked(strings.ToLower(alias), s)
	}

	replaced := false
	for i, existing := range m.list {
		if existing.Domain == s.Domain {
			m.list[i] = s
			replaced = true
			break
		}
	}
	if !replaced {
		m.list = append(m.list, s)
	}
	m.publishLocked()
}

func (m *Manager) registerDomainLocked(domain string, s *Site) {
	if strings.HasPrefix(domain, "*.") {
		m.wildcard[domain[1:]] = s // store ".example.com"
		return
	}
	m.exact[domain] = s
}

// Remove deletes a virtual host by primary domain.
func (m *Manager) Remove(domain string) bool {
	domain = strings.ToLower(domain)
	m.mu.Lock()
	defer m.mu.Unlock()

	var target *Site
	filtered := m.list[:0]
	for _, s := range m.list {
		if s.Domain == domain {
			target = s
			continue
		}
		filtered = append(filtered, s)
	}
	if target == nil {
		return false
	}
	m.list = filtered
	delete(m.exact, domain)
	delete(m.wildcard, strings.TrimPrefix(domain, "*"))
	for _, alias := range target.Aliases {
		a := strings.ToLower(alias)
		delete(m.exact, a)
		delete(m.wildcard, strings.TrimPrefix(a, "*"))
	}
	if m.fallback == target {
		if len(m.list) > 0 {
			m.fallback = m.list[0]
		} else {
			m.fallback = nil
		}
	}
	m.publishLocked()
	return true
}

// List returns a snapshot of all configured virtual hosts.
func (m *Manager) List() []*Site {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]*Site, len(m.list))
	copy(out, m.list)
	return out
}

// Resolve matches a Host header (with or without port) to a Site without locks.
func (m *Manager) Resolve(hostHeader string) *Site {
	t := m.table.Load()
	if t == nil {
		return nil
	}
	if s, ok := t.exact[hostHeader]; ok {
		return s
	}
	host := hostHeader
	if colon := strings.LastIndexByte(host, ':'); colon != -1 {
		if !strings.ContainsRune(host[colon+1:], ']') {
			if s, ok := t.exact[host[:colon]]; ok {
				return s
			}
		}
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
	}

	host = strings.ToLower(host)
	if host != hostHeader {
		if s, ok := t.exact[host]; ok {
			return s
		}
	}
	if len(t.wildcard) != 0 {
		if dot := strings.IndexByte(host, '.'); dot != -1 {
			if s, ok := t.wildcard[host[dot:]]; ok {
				return s
			}
		}
	}
	return t.fallback
}
