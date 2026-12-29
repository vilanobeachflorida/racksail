package edge

import (
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// PanelCookies starts the name of every cookie the panel sets, and of
// those its sign-in sets at what the edge serves.
const PanelCookies = "racksail_"

// apartHandler stands between a route and what answers it, and keeps that
// apart from the panel. Browsers share cookies among all ports of a host, so
// the panel's come along with requests for whatever else is at a name or an
// address people reach the panel at: at a port of the server, and on 443
// under a name the server has at home, or one it never heard of. The
// upstream gets none of them and sets none.
type apartHandler struct {
	// Port says that the route has a port of its own. What answers there
	// doesn't have browsers insist on HTTPS, which would count for every
	// port of the host, those of apps that only speak HTTP among them.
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
	return next.ServeHTTP(&apartWriter{ResponseWriterWrapper: &caddyhttp.ResponseWriterWrapper{ResponseWriter: w}, port: h.Port}, r)
}

// withoutPanelCookies is a Cookie header without the panel's cookies, nor
// the gaps that taking one out earlier left.
func withoutPanelCookies(header string) string {
	return strings.TrimSpace(strings.Join(slices.DeleteFunc(strings.Split(header, ";"), func(c string) bool {
		return panelCookie(c) || strings.TrimSpace(c) == ""
	}), ";"))
}

// panelCookie reports whether a cookie, as name=value with whatever follows
// it, is one of the panel's.
func panelCookie(c string) bool { return strings.HasPrefix(strings.TrimSpace(c), PanelCookies) }

// apartWriter leaves out of an answer what isn't the route's to say.
type apartWriter struct {
	*caddyhttp.ResponseWriterWrapper
	port  bool
	wrote bool
}

// WriteHeader implements http.ResponseWriter.
func (w *apartWriter) WriteHeader(code int) {
	h := w.Header()
	if w.port {
		h.Del("Strict-Transport-Security")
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
