package edge

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// BotClass is what kind of client sent a request, judged by its user
// agent.
type BotClass string

// Classes of clients.
const (
	BotHuman  BotClass = "human"
	BotSearch BotClass = "search"
	BotAI     BotClass = "ai"
	BotOther  BotClass = "other"
)

// The user agents each class is recognized by, in lowercase. AI crawlers
// come first: several of them also say "bot" or name a search company.
var (
	aiAgents = []string{
		"gptbot", "chatgpt-user", "oai-searchbot", "claudebot", "claude-web", "claude-user", "claude-searchbot",
		"anthropic-ai", "ccbot", "perplexitybot", "perplexity-user", "bytespider", "amazonbot", "meta-externalagent",
		"meta-externalfetcher", "facebookbot", "cohere-ai", "cohere-training-data-crawler", "diffbot", "youbot",
		"imagesiftbot", "omgilibot", "omgili", "timpibot", "ai2bot", "kangaroo bot", "mistralai-user",
		"duckassistbot", "webzio-extended", "iaskspider", "icc-crawler", "img2dataset", "sidetrade",
		"velenpublicwebcrawler", "panscient", "google-cloudvertexbot", "novaact", "applebot-extended",
	}
	searchAgents = []string{
		"googlebot", "google-inspectiontool", "storebot-google", "googleother", "bingbot", "bingpreview", "msnbot",
		"duckduckbot", "yandexbot", "yandeximages", "baiduspider", "applebot", "sogou", "exabot", "seznambot",
		"qwantbot", "qwantify", "petalbot", "yeti", "coccocbot", "mojeekbot", "slurp", "ecosia",
	}
	otherAgents = []string{
		"bot", "crawler", "spider", "scraper", "curl/", "wget/", "python-requests", "python-urllib", "go-http-client",
		"java/", "libwww-perl", "okhttp", "headlesschrome", "phantomjs", "axios/", "node-fetch", "httpx", "aiohttp",
		"apache-httpclient", "facebookexternalhit", "whatsapp", "slurp", "ahrefs", "semrush", "dataforseo", "uptime",
		"pingdom", "monitor", "fetch", "scan", "preview", "feed", "rss",
	}
)

// ClassifyBot says what kind of client a user agent belongs to. A request
// without one is a bot's, since every browser sends one.
func ClassifyBot(userAgent string) BotClass {
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	if ua == "" {
		return BotOther
	}
	for _, list := range []struct {
		agents []string
		class  BotClass
	}{{aiAgents, BotAI}, {searchAgents, BotSearch}, {otherAgents, BotOther}} {
		for _, a := range list.agents {
			if strings.Contains(ua, a) {
				return list.class
			}
		}
	}
	return BotHuman
}

// Variables the edge's handlers leave on a request for its access log.
const (
	varBot   = "racksail.bot"
	varCache = "racksail.cache"
	varWAF   = "racksail.waf"
)

// botsHandler applies a route's bot policy: it lets each class through,
// limits how often one address of it may ask, or refuses it.
type botsHandler struct {
	Search BotAction `json:"search,omitempty"`
	AI     BotAction `json:"ai,omitempty"`
	Other  BotAction `json:"other,omitempty"`
	Limit  int       `json:"limit,omitempty"`

	limiter *windowLimiter
}

// CaddyModule implements caddy.Module.
func (*botsHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers.racksail_bots", New: func() caddy.Module { return new(botsHandler) }}
}

// Provision implements caddy.Provisioner.
func (h *botsHandler) Provision(caddy.Context) error {
	limit := h.Limit
	if limit <= 0 {
		limit = 60
	}
	h.limiter = newWindowLimiter(limit, time.Minute)
	return nil
}

func (h *botsHandler) action(c BotClass) BotAction {
	switch c {
	case BotSearch:
		return h.Search
	case BotAI:
		return h.AI
	case BotOther:
		return h.Other
	}
	return BotAllow
}

// ServeHTTP implements caddyhttp.MiddlewareHandler.
func (h *botsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	class := ClassifyBot(r.UserAgent())
	caddyhttp.SetVar(r.Context(), varBot, string(class))
	switch h.action(class) {
	case BotBlock:
		page(w, http.StatusForbidden, "Not allowed", "This site doesn't let automated clients like yours in.")
		return nil
	case BotLimit:
		if wait, ok := h.limiter.allow(string(class) + " " + clientIP(r)); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			page(w, http.StatusTooManyRequests, "Too many requests", "Slow down and try again in a minute.")
			return nil
		}
	}
	return next.ServeHTTP(w, r)
}

// clientIP is the address a request came from.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// windowLimiter counts requests per key in fixed windows, forgetting keys
// whose window ended so it doesn't grow with every address it has seen.
type windowLimiter struct {
	limit  int
	window time.Duration

	mu      sync.Mutex
	counts  map[string]*windowCount
	cleaned time.Time
}

type windowCount struct {
	start time.Time
	n     int
}

// maxLimiterKeys bounds the memory a flood of addresses can take; past it
// the oldest windows are dropped first.
const maxLimiterKeys = 100_000

func newWindowLimiter(limit int, window time.Duration) *windowLimiter {
	return &windowLimiter{limit: limit, window: window, counts: map[string]*windowCount{}}
}

// allow counts a request for key and reports whether it is within the
// limit, or how long to wait when it isn't.
func (l *windowLimiter) allow(key string) (time.Duration, bool) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.cleaned) > l.window || len(l.counts) > maxLimiterKeys {
		for k, c := range l.counts {
			if now.Sub(c.start) >= l.window {
				delete(l.counts, k)
			}
		}
		l.cleaned = now
	}
	c, ok := l.counts[key]
	if !ok || now.Sub(c.start) >= l.window {
		if len(l.counts) >= maxLimiterKeys {
			return l.window, false
		}
		l.counts[key] = &windowCount{start: now, n: 1}
		return 0, true
	}
	if c.n >= l.limit {
		return c.start.Add(l.window).Sub(now), false
	}
	c.n++
	return 0, true
}
