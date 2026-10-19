package edge

import (
	"bytes"
	"container/list"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The page cache keeps answers sites may give everyone, shared by every
// route of the edge, within a memory budget; the least recently used go
// first. Only plain GET and HEAD requests of visitors who aren't signed in
// are answered from it, and only answers the application allows public
// caching of, with status 200 and no cookie, are kept.

// Limits of the page cache.
const (
	defaultCacheBudget = 64 << 20
	maxCachedAnswer    = 2 << 20
)

type pageCache struct {
	budget int64

	mu    sync.Mutex
	used  int64
	order *list.List
	items map[string]*list.Element
}

type cachedAnswer struct {
	key     string
	owner   store.ID
	path    string
	status  int
	header  http.Header
	body    []byte
	stored  time.Time
	expires time.Time
}

func (a *cachedAnswer) size() int64 {
	n := int64(len(a.body) + len(a.key) + 256)
	for k, vs := range a.header {
		n += int64(len(k))
		for _, v := range vs {
			n += int64(len(v))
		}
	}
	return n
}

func newPageCache(budget int64) *pageCache {
	if budget <= 0 {
		budget = defaultCacheBudget
	}
	return &pageCache{budget: budget, order: list.New(), items: map[string]*list.Element{}}
}

func (c *pageCache) get(key string, now time.Time) (*cachedAnswer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	a := el.Value.(*cachedAnswer)
	if !now.Before(a.expires) {
		c.remove(el)
		return nil, false
	}
	c.order.MoveToFront(el)
	return a, true
}

func (c *pageCache) put(a *cachedAnswer) {
	if a.size() > c.budget/4 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[a.key]; ok {
		c.remove(el)
	}
	c.items[a.key] = c.order.PushFront(a)
	c.used += a.size()
	for c.used > c.budget {
		c.remove(c.order.Back())
	}
}

// remove drops an entry. The caller holds c.mu.
func (c *pageCache) remove(el *list.Element) {
	a := el.Value.(*cachedAnswer)
	c.order.Remove(el)
	delete(c.items, a.key)
	c.used -= a.size()
}

// purge drops an owner's answers under the path prefixes, or all of them
// when none are given, and says how many went.
func (c *pageCache) purge(owner store.ID, prefixes []string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for el := c.order.Front(); el != nil; {
		next := el.Next()
		a := el.Value.(*cachedAnswer)
		if a.owner == owner && (len(prefixes) == 0 || slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(a.path, p) })) {
			c.remove(el)
			n++
		}
		el = next
	}
	return n
}

// stats reports how many answers are kept and the bytes they take.
func (c *pageCache) stats() (entries int, bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items), c.used
}

// PurgeCache drops an owner's cached answers under the path prefixes, or
// all of them when none are given, and says how many it dropped.
func (e *Edge) PurgeCache(owner store.ID, prefixes []string) int {
	return e.pages.purge(owner, prefixes)
}

// cacheHandler answers from the page cache and keeps what may be reused.
type cacheHandler struct {
	Instance      string   `json:"instance"`
	Owner         store.ID `json:"owner"`
	TTL           string   `json:"ttl"`
	BypassCookies []string `json:"bypass_cookies,omitempty"`
	Exclude       []string `json:"exclude,omitempty"`

	ttl   time.Duration
	cache *pageCache
}

// CaddyModule implements caddy.Module.
func (*cacheHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers.racksail_cache", New: func() caddy.Module { return new(cacheHandler) }}
}

// Provision implements caddy.Provisioner.
func (h *cacheHandler) Provision(caddy.Context) error {
	e, err := lookup(h.Instance)
	if err != nil {
		return err
	}
	h.cache = e.pages
	h.ttl, err = time.ParseDuration(h.TTL)
	if err != nil || h.ttl <= 0 {
		return fmt.Errorf("page cache: ttl %q", h.TTL)
	}
	return nil
}

// cacheable reports whether a request may be answered from the cache.
func (h *cacheHandler) cacheable(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if r.Header.Get("Authorization") != "" || strings.Contains(strings.ToLower(r.Header.Get("Cache-Control")), "no-cache") {
		return false
	}
	for _, p := range h.Exclude {
		if strings.HasPrefix(r.URL.Path, p) {
			return false
		}
	}
	for _, c := range r.Cookies() {
		for _, prefix := range h.BypassCookies {
			if strings.HasPrefix(c.Name, prefix) {
				return false
			}
		}
	}
	return true
}

// encodingOf is the encoding the encode handler will choose for a request,
// which the cached body is in.
func encodingOf(r *http.Request) string {
	accept := strings.ToLower(r.Header.Get("Accept-Encoding"))
	switch {
	case strings.Contains(accept, "zstd"):
		return "zstd"
	case strings.Contains(accept, "gzip"):
		return "gzip"
	}
	return "identity"
}

// ServeHTTP implements caddyhttp.MiddlewareHandler.
func (h *cacheHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	if !h.cacheable(r) {
		caddyhttp.SetVar(r.Context(), varCache, "bypass")
		return next.ServeHTTP(w, r)
	}
	key := string(h.Owner) + "\x00" + strings.ToLower(NormalizeHost(r.Host)) + "\x00" + r.URL.RequestURI() + "\x00" + encodingOf(r)
	now := time.Now()
	if a, ok := h.cache.get(key, now); ok {
		caddyhttp.SetVar(r.Context(), varCache, "hit")
		for k, vs := range a.header {
			w.Header()[k] = slices.Clone(vs)
		}
		w.Header().Set("Age", strconv.Itoa(int(now.Sub(a.stored).Seconds())))
		w.Header().Set("X-Cache", "HIT")
		w.WriteHeader(a.status)
		if r.Method != http.MethodHead {
			_, err := w.Write(a.body)
			return err
		}
		return nil
	}
	caddyhttp.SetVar(r.Context(), varCache, "miss")
	w.Header().Set("X-Cache", "MISS")
	rec := &recordingWriter{ResponseWriterWrapper: &caddyhttp.ResponseWriterWrapper{ResponseWriter: w}, limit: maxCachedAnswer}
	if err := next.ServeHTTP(rec, r); err != nil {
		return err
	}
	if ttl, ok := h.keep(rec, r); ok {
		header := rec.Header().Clone()
		header.Del("X-Cache")
		header.Del("Date")
		h.cache.put(&cachedAnswer{
			key: key, owner: h.Owner, path: r.URL.Path, status: rec.status, header: header,
			body: bytes.Clone(rec.body.Bytes()), stored: now, expires: now.Add(ttl),
		})
	}
	return nil
}

// keep decides whether an answer may be cached, and for how long.
func (h *cacheHandler) keep(rec *recordingWriter, r *http.Request) (time.Duration, bool) {
	if rec.status != http.StatusOK || rec.overflow || r.Method != http.MethodGet {
		return 0, false
	}
	hdr := rec.Header()
	if len(hdr.Values("Set-Cookie")) > 0 {
		return 0, false
	}
	if vary := strings.ToLower(hdr.Get("Vary")); vary != "" && vary != "accept-encoding" {
		return 0, false
	}
	ttl := h.ttl
	for _, d := range strings.Split(strings.ToLower(hdr.Get("Cache-Control")), ",") {
		d = strings.TrimSpace(d)
		switch {
		case d == "private", d == "no-store", d == "no-cache":
			return 0, false
		case strings.HasPrefix(d, "s-maxage="), strings.HasPrefix(d, "max-age="):
			_, v, _ := strings.Cut(d, "=")
			if n, err := strconv.Atoi(v); err == nil {
				if n <= 0 {
					return 0, false
				}
				if s := time.Duration(n) * time.Second; s < ttl {
					ttl = s
				}
			}
		}
	}
	return ttl, true
}

// recordingWriter passes an answer on while keeping a copy of it, up to a
// limit past which the copy is given up.
type recordingWriter struct {
	*caddyhttp.ResponseWriterWrapper
	limit    int
	status   int
	body     bytes.Buffer
	overflow bool
}

func (w *recordingWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriterWrapper.WriteHeader(code)
}

func (w *recordingWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if !w.overflow {
		if w.body.Len()+len(b) > w.limit {
			w.overflow = true
			w.body.Reset()
		} else {
			w.body.Write(b)
		}
	}
	return w.ResponseWriterWrapper.Write(b)
}
