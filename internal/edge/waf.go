package edge

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	coreruleset "github.com/corazawaf/coraza-coreruleset/v4"
	"github.com/corazawaf/coraza/v3"
	"github.com/corazawaf/coraza/v3/types"
	"go.uber.org/zap"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The web application firewall is Coraza with the OWASP Core Rule Set,
// built into the binary. The rule set takes tens of megabytes once loaded,
// so every route in a mode shares one firewall, made the first time a route
// asks for it. It inspects requests, headers and bodies, not answers, which
// would mean holding every answer back.

var wafs struct {
	mu  sync.Mutex
	by  map[WAFMode]coraza.WAF
	err map[WAFMode]error
}

// wafFor returns the firewall of a mode.
func wafFor(mode WAFMode) (coraza.WAF, error) {
	wafs.mu.Lock()
	defer wafs.mu.Unlock()
	if w, ok := wafs.by[mode]; ok {
		return w, nil
	}
	if err, ok := wafs.err[mode]; ok {
		return nil, err
	}
	if wafs.by == nil {
		wafs.by, wafs.err = map[WAFMode]coraza.WAF{}, map[WAFMode]error{}
	}
	engine := "DetectionOnly"
	if mode == WAFBlock {
		engine = "On"
	}
	w, err := coraza.NewWAF(coraza.NewWAFConfig().
		WithRootFS(coreruleset.FS).
		WithDirectives("Include @coraza.conf-recommended").
		WithDirectives("SecRuleEngine " + engine).
		WithDirectives("SecResponseBodyAccess Off").
		WithDirectives("SecAuditEngine Off").
		WithDirectives("Include @crs-setup.conf.example").
		WithDirectives("Include @owasp_crs/*.conf"))
	if err != nil {
		err = fmt.Errorf("loading the firewall's rules: %w", err)
		wafs.err[mode] = err
		return nil, err
	}
	wafs.by[mode] = w
	return w, nil
}

// wafHandler inspects requests with the firewall of its mode.
type wafHandler struct {
	Instance string   `json:"instance"`
	Mode     WAFMode  `json:"mode"`
	Owner    store.ID `json:"owner"`
	// Look is the route's error template.
	Look string `json:"look,omitempty"`

	waf    coraza.WAF
	logger *zap.Logger
}

// CaddyModule implements caddy.Module.
func (*wafHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers.racksail_waf", New: func() caddy.Module { return new(wafHandler) }}
}

// Provision implements caddy.Provisioner.
func (h *wafHandler) Provision(ctx caddy.Context) error {
	if h.Mode != WAFDetect && h.Mode != WAFBlock {
		return fmt.Errorf("firewall mode %q", h.Mode)
	}
	w, err := wafFor(h.Mode)
	if err != nil {
		return err
	}
	h.waf, h.logger = w, ctx.Logger()
	return nil
}

// ServeHTTP implements caddyhttp.MiddlewareHandler.
func (h *wafHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	tx := h.waf.NewTransaction()
	defer func() {
		tx.ProcessLogging()
		_ = tx.Close()
	}()
	if tx.IsRuleEngineOff() {
		return next.ServeHTTP(w, r)
	}
	it, err := inspect(tx, r)
	if err != nil {
		return caddyhttp.Error(http.StatusBadRequest, err)
	}
	if matched := matchedRules(tx); len(matched) > 0 {
		verdict := "detected"
		if it != nil {
			verdict = "blocked"
		}
		caddyhttp.SetVar(r.Context(), varWAF, verdict)
		h.logger.Warn("the firewall matched a request", zap.String("owner", string(h.Owner)), zap.String("verdict", verdict),
			zap.String("host", r.Host), zap.String("path", r.URL.Path), zap.Strings("rules", matched))
	}
	if it != nil {
		status := it.Status
		if it.Action != "deny" || status == 0 {
			status = http.StatusForbidden
		}
		writePage(w, r, h.Look, status, PageFirewall)
		return nil
	}
	return next.ServeHTTP(w, r)
}

// inspect runs the firewall's request phases, as Coraza's own HTTP
// middleware does, leaving the body readable for the handler.
func inspect(tx types.Transaction, r *http.Request) (*types.Interruption, error) {
	client, port := r.RemoteAddr, 0
	if i := strings.LastIndexByte(r.RemoteAddr, ':'); i >= 0 {
		client = r.RemoteAddr[:i]
		port, _ = strconv.Atoi(r.RemoteAddr[i+1:])
	}
	tx.ProcessConnection(strings.Trim(client, "[]"), port, "", 0)
	tx.ProcessURI(r.URL.String(), r.Method, r.Proto)
	for k, vs := range r.Header {
		for _, v := range vs {
			tx.AddRequestHeader(k, v)
		}
	}
	if r.Host != "" {
		tx.AddRequestHeader("Host", r.Host)
		tx.SetServerName(r.Host)
	}
	for _, te := range r.TransferEncoding {
		tx.AddRequestHeader("Transfer-Encoding", te)
	}
	if it := tx.ProcessRequestHeaders(); it != nil {
		return it, nil
	}
	if tx.IsRequestBodyAccessible() && r.Body != nil && r.Body != http.NoBody {
		it, _, err := tx.ReadRequestBodyFrom(r.Body)
		if err != nil {
			return nil, fmt.Errorf("reading the request's body: %w", err)
		}
		if it != nil {
			return it, nil
		}
		rest, err := tx.RequestBodyReader()
		if err != nil {
			return nil, fmt.Errorf("reading the request's body: %w", err)
		}
		r.Body = io.NopCloser(io.MultiReader(rest, r.Body))
	}
	return tx.ProcessRequestBody()
}

// matchedRules lists the rules a request matched that say what they
// found, by ID and message.
func matchedRules(tx types.Transaction) []string {
	var out []string
	for _, m := range tx.MatchedRules() {
		msg := m.Message()
		if msg == "" {
			continue
		}
		out = append(out, strconv.Itoa(m.Rule().ID())+" "+msg)
		if len(out) == 10 {
			break
		}
	}
	return out
}
