package rewrite

import (
	"bufio"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Rule represents a compiled Apache RewriteRule with its preceding RewriteConds.
type Rule struct {
	Pattern     *regexp.Regexp
	Target      string
	Conditions  []Condition
	Last        bool
	Redirect    int // 0 if internal rewrite, 301/302 if external redirect
	QueryAppend bool
}

// RedirectRule represents a static Apache `Redirect` directive.
type RedirectRule struct {
	Prefix string
	Target string
	Status int
}

// HeaderOp represents an Apache `Header set|add` directive.
type HeaderOp struct {
	Action string // "set" or "add"
	Name   string
	Value  string
}

// Condition represents a compiled RewriteCond.
type Condition struct {
	TestString string
	Pattern    string
	Negate     bool
	IsFile     bool
	IsDir      bool
	Regex      *regexp.Regexp
}

type cachedRuleset struct {
	checkedAt      time.Time
	modTime        time.Time
	size           int64
	enabled        bool
	denyAll        bool
	cacheDisabled  bool
	directoryIndex []string
	errorDocs      map[int]string
	headers        []HeaderOp
	redirects      []RedirectRule
	rules          []Rule
}

// Engine compiles and caches .htaccess rewrite and Apache directives in memory with 1s mtime invalidation.
type Engine struct {
	mu    sync.RWMutex
	cache map[string]cachedRuleset
}

// NewEngine creates an in-memory .htaccess rewrite engine.
func NewEngine() *Engine {
	return &Engine{
		cache: make(map[string]cachedRuleset),
	}
}

// Result describes the outcome of applying .htaccess directives.
type Result struct {
	Path           string
	Query          string
	RedirectURL    string
	StatusCode     int
	Modified       bool
	Denied         bool
	CacheDisabled  bool
	DirectoryIndex []string
	ErrorDocs      map[int]string
	Headers        []HeaderOp
}

// Apply evaluates .htaccess directives in docRoot against the incoming request.
func (e *Engine) Apply(docRoot string, r *http.Request) Result {
	rs := e.load(docRoot)
	res := Result{
		Path:           r.URL.Path,
		Query:          r.URL.RawQuery,
		Denied:         rs.denyAll,
		CacheDisabled:  rs.cacheDisabled,
		DirectoryIndex: rs.directoryIndex,
		ErrorDocs:      rs.errorDocs,
		Headers:        rs.headers,
	}
	if rs.denyAll {
		res.StatusCode = http.StatusForbidden
		res.Modified = true
		return res
	}

	for _, red := range rs.redirects {
		if strings.HasPrefix(r.URL.Path, red.Prefix) {
			res.RedirectURL = red.Target
			res.StatusCode = red.Status
			res.Modified = true
			return res
		}
	}

	if !rs.enabled || len(rs.rules) == 0 {
		return res
	}

	relPath := strings.TrimPrefix(r.URL.Path, "/")
	curQuery := r.URL.RawQuery

	for _, rule := range rs.rules {
		if !matchConditions(rule.Conditions, docRoot, relPath, r) {
			continue
		}
		matches := rule.Pattern.FindStringSubmatch(relPath)
		if matches == nil {
			continue
		}

		target := expandBackrefs(rule.Target, matches)
		if target == "-" {
			if rule.Last {
				break
			}
			continue
		}

		newPath, newQuery := splitQuery(target)
		if rule.QueryAppend && curQuery != "" {
			if newQuery != "" {
				newQuery = newQuery + "&" + curQuery
			} else {
				newQuery = curQuery
			}
		}

		if rule.Redirect > 0 {
			loc := newPath
			if !strings.HasPrefix(loc, "http://") && !strings.HasPrefix(loc, "https://") && !strings.HasPrefix(loc, "/") {
				loc = "/" + loc
			}
			if newQuery != "" {
				loc += "?" + newQuery
			}
			res.RedirectURL = loc
			res.StatusCode = rule.Redirect
			res.Modified = true
			return res
		}

		relPath = strings.TrimPrefix(newPath, "/")
		if newQuery != "" {
			curQuery = newQuery
		}
		res.Modified = true
		if rule.Last {
			break
		}
	}

	res.Path = "/" + relPath
	res.Query = curQuery
	return res
}

func (e *Engine) load(docRoot string) cachedRuleset {
	htPath := filepath.Join(docRoot, ".htaccess")

	e.mu.RLock()
	cached, ok := e.cache[htPath]
	e.mu.RUnlock()
	if ok && time.Since(cached.checkedAt) < time.Second {
		return cached
	}

	info, err := os.Stat(htPath)
	if err != nil || info.IsDir() {
		e.mu.Lock()
		e.cache[htPath] = cachedRuleset{checkedAt: time.Now()}
		e.mu.Unlock()
		return cachedRuleset{}
	}

	if ok && cached.modTime.Equal(info.ModTime()) && cached.size == info.Size() {
		cached.checkedAt = time.Now()
		e.mu.Lock()
		e.cache[htPath] = cached
		e.mu.Unlock()
		return cached
	}

	rs := parseFile(htPath, info.ModTime(), info.Size())
	rs.checkedAt = time.Now()
	e.mu.Lock()
	e.cache[htPath] = rs
	e.mu.Unlock()
	return rs
}

func parseFile(path string, modTime time.Time, size int64) cachedRuleset {
	f, err := os.Open(path)
	if err != nil {
		return cachedRuleset{}
	}
	defer f.Close()

	rs := cachedRuleset{
		modTime:   modTime,
		size:      size,
		errorDocs: make(map[int]string),
	}
	var pendingConds []Condition

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch strings.ToLower(fields[0]) {
		case "rewriteengine":
			if len(fields) >= 2 && strings.EqualFold(fields[1], "on") {
				rs.enabled = true
			}
		case "rewritecond":
			if len(fields) >= 3 {
				if cond, ok := parseCondition(fields[1], fields[2]); ok {
					pendingConds = append(pendingConds, cond)
				}
			}
		case "rewriterule":
			if len(fields) >= 3 {
				flags := ""
				if len(fields) >= 4 {
					flags = fields[3]
				}
				if rule, ok := parseRule(fields[1], fields[2], flags, pendingConds); ok {
					rs.rules = append(rs.rules, rule)
				}
			}
			pendingConds = nil
		case "directoryindex":
			if len(fields) >= 2 {
				rs.directoryIndex = append(rs.directoryIndex, fields[1:]...)
			}
		case "errordocument":
			if len(fields) >= 3 {
				if code, err := strconv.Atoi(fields[1]); err == nil {
					rs.errorDocs[code] = strings.Trim(fields[2], `"'`)
				}
			}
		case "redirect":
			if len(fields) >= 3 {
				status := http.StatusFound
				fromIdx := 1
				if code, err := strconv.Atoi(fields[1]); err == nil && len(fields) >= 4 {
					status = code
					fromIdx = 2
				} else if strings.EqualFold(fields[1], "permanent") && len(fields) >= 4 {
					status = http.StatusMovedPermanently
					fromIdx = 2
				} else if strings.EqualFold(fields[1], "temp") && len(fields) >= 4 {
					status = http.StatusFound
					fromIdx = 2
				}
				rs.redirects = append(rs.redirects, RedirectRule{
					Prefix: fields[fromIdx],
					Target: fields[fromIdx+1],
					Status: status,
				})
			}
		case "header":
			if len(fields) >= 4 && (strings.EqualFold(fields[1], "set") || strings.EqualFold(fields[1], "add")) {
				val := strings.Join(fields[3:], " ")
				val = strings.Trim(val, `"'`)
				rs.headers = append(rs.headers, HeaderOp{
					Action: strings.ToLower(fields[1]),
					Name:   fields[2],
					Value:  val,
				})
			}
		case "deny":
			if strings.EqualFold(line, "deny from all") {
				rs.denyAll = true
			}
		case "require":
			if strings.EqualFold(line, "require all denied") {
				rs.denyAll = true
			}
		case "cachedisable":
			rs.cacheDisabled = true
		case "cacheenable":
			rs.cacheDisabled = false
		}
	}
	return rs
}

func parseCondition(testStr, pat string) (Condition, bool) {
	negate := false
	if strings.HasPrefix(pat, "!") {
		negate = true
		pat = pat[1:]
	}
	c := Condition{
		TestString: testStr,
		Pattern:    pat,
		Negate:     negate,
	}
	switch pat {
	case "-f":
		c.IsFile = true
		return c, true
	case "-d":
		c.IsDir = true
		return c, true
	default:
		re, err := regexp.Compile(pat)
		if err != nil {
			return Condition{}, false
		}
		c.Regex = re
		return c, true
	}
}

func parseRule(pattern, target, flags string, conds []Condition) (Rule, bool) {
	nocase := false
	rule := Rule{
		Target:     target,
		Conditions: conds,
	}
	if strings.HasPrefix(flags, "[") && strings.HasSuffix(flags, "]") {
		for _, fl := range strings.Split(flags[1:len(flags)-1], ",") {
			fl = strings.TrimSpace(fl)
			upper := strings.ToUpper(fl)
			switch {
			case upper == "L":
				rule.Last = true
			case upper == "NC":
				nocase = true
			case upper == "QSA":
				rule.QueryAppend = true
			case upper == "R":
				rule.Redirect = http.StatusFound
			case strings.HasPrefix(upper, "R="):
				if code, err := strconv.Atoi(upper[2:]); err == nil {
					rule.Redirect = code
				}
			}
		}
	}
	if nocase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return Rule{}, false
	}
	rule.Pattern = re
	return rule, true
}

func matchConditions(conds []Condition, docRoot, relPath string, r *http.Request) bool {
	for _, c := range conds {
		val := expandTestString(c.TestString, docRoot, relPath, r)
		var matched bool
		switch {
		case c.IsFile:
			st, err := os.Stat(val)
			matched = err == nil && !st.IsDir()
		case c.IsDir:
			st, err := os.Stat(val)
			matched = err == nil && st.IsDir()
		case c.Regex != nil:
			matched = c.Regex.MatchString(val)
		}
		if c.Negate {
			matched = !matched
		}
		if !matched {
			return false
		}
	}
	return true
}

func expandTestString(s, docRoot, relPath string, r *http.Request) string {
	switch s {
	case "%{REQUEST_FILENAME}":
		return filepath.Join(docRoot, filepath.FromSlash(relPath))
	case "%{REQUEST_URI}":
		return "/" + relPath
	case "%{HTTP_HOST}":
		return r.Host
	case "%{QUERY_STRING}":
		return r.URL.RawQuery
	case "%{REQUEST_METHOD}":
		return r.Method
	default:
		return s
	}
}

func expandBackrefs(target string, matches []string) string {
	for i := 1; i < len(matches) && i <= 9; i++ {
		target = strings.ReplaceAll(target, "$"+strconv.Itoa(i), matches[i])
	}
	return target
}

func splitQuery(target string) (string, string) {
	if idx := strings.IndexByte(target, '?'); idx != -1 {
		return target[:idx], target[idx+1:]
	}
	return target, ""
}
