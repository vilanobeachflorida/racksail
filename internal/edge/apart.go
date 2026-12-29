package edge

import (
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// PanelCookies starts the name of every cookie the panel sets, and of
// those its sign-in sets at what the edge serves. Over HTTPS some of them
// have a prefix before it that browsers know, such as __Host-.
const PanelCookies = "racksail_"

// panelCookies matches a cookie of the panel's, as name=value with whatever
// follows it. Browsers send one that has no name as its value alone, which
// may read as if it had one of these.
var panelCookies = lazyregexp.New(`^[\s=]*(__([A-Za-z]+-)+)?` + PanelCookies)

const (
	strictTransport = "Strict-Transport-Security"
	clearSiteData   = "Clear-Site-Data"
)

// apartHandler stands between a route and what answers it, and keeps that
// apart from the panel. Browsers share cookies among all ports of a host, so
// the panel's come along with requests for whatever else is at a name or an
// address people reach the panel at: at a port of the server, and on 443
// under a name the server has at home, or one it never heard of. The
// upstream gets none of them and sets none. Nor does it decide for the
// other ports of such a host, which are those of other apps: it doesn't
// have browsers insist on HTTPS there, which some of them don't speak, and
// clears no cookies but its own.
type apartHandler struct {
	// Port says that the route has a port of its own.
	Port bool `json:"port,omitempty"`
}

// CaddyModule implements caddy.Module.
func (apartHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers.racksail_apart", New: func() caddy.Module { return new(apartHandler) }}
}

// ServeHTTP implements caddyhttp.MiddlewareHandler.
func (h apartHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	if cookies := r.Header.Values("Cookie"); len(cookies) > 0 {
		r.Header.Del("Cookie")
		for _, c := range cookies {
			if c = withoutPanelCookies(c); c != "" {
				r.Header.Add("Cookie", c)
			}
		}
	}
	if h.Port {
		// Some programs only make addresses of their own with the port when
		// they are told it apart from the host.
		r.Header.Set("X-Forwarded-Port", strconv.Itoa(arrivedAt(r)))
	}
	return next.ServeHTTP(&apartWriter{ResponseWriterWrapper: &caddyhttp.ResponseWriterWrapper{ResponseWriter: w}, host: r.Host, port: h.Port}, r)
}

// withoutPanelCookies is a Cookie header without the panel's cookies, nor
// the gaps that taking one out earlier left.
func withoutPanelCookies(header string) string {
	return strings.TrimSpace(strings.Join(slices.DeleteFunc(strings.Split(header, ";"), func(c string) bool {
		return panelCookie(c) || strings.TrimSpace(c) == ""
	}), ";"))
}

func panelCookie(c string) bool { return panelCookies.MatchString(c) }

// withoutCookies is what a Clear-Site-Data header names besides cookies,
// which the browser would clear for the whole host. The rest is kept for
// each port apart.
func withoutCookies(values []string) string {
	var kept []string
	for what := range strings.SplitSeq(strings.Join(values, ","), ",") {
		switch what = strings.TrimSpace(what); what {
		case "", `"cookies"`:
		case `"*"`:
			kept = append(kept, `"cache"`, `"storage"`)
		default:
			kept = append(kept, what)
		}
	}
	return strings.Join(kept, ", ")
}

// apartWriter leaves out of an answer what isn't the route's to say.
type apartWriter struct {
	*caddyhttp.ResponseWriterWrapper
	host  string
	port  bool
	wrote bool
}

// shared reports whether the host the browser asked for is the server's
// other ports' too, as far as anyone can tell: the route has one of them, or
// the host is an address or a name at home, which people know the server by.
func (w *apartWriter) shared() bool { return w.port || !PublicName(NormalizeHost(w.host)) }

// WriteHeader implements http.ResponseWriter.
func (w *apartWriter) WriteHeader(code int) {
	h := w.Header()
	if h.Get(strictTransport) != "" && w.shared() {
		h.Del(strictTransport)
	}
	if values := h.Values(clearSiteData); len(values) > 0 && w.shared() {
		if kept := withoutCookies(values); kept != "" {
			h.Set(clearSiteData, kept)
		} else {
			h.Del(clearSiteData)
		}
	}
	if cookies := h.Values("Set-Cookie"); slices.ContainsFunc(cookies, panelCookie) {
		h["Set-Cookie"] = slices.DeleteFunc(slices.Clone(cookies), panelCookie)
	}
	w.wrote = w.wrote || code >= 200 || code == http.StatusSwitchingProtocols
	w.ResponseWriterWrapper.WriteHeader(code)
}

// Write implements http.ResponseWriter.
func (w *apartWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriterWrapper.Write(b)
}

// ReadFrom implements io.ReaderFrom.
func (w *apartWriter) ReadFrom(r io.Reader) (int64, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriterWrapper.ReadFrom(r)
}

var (
	_ caddyhttp.MiddlewareHandler = apartHandler{}
	_ io.ReaderFrom               = (*apartWriter)(nil)
)
