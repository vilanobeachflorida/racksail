package edge

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"slices"
	"strings"
)

// A preview route shows a site before its domain points at this server, as
// a migration shows the sites it imported: a request for one of the
// preview's names reaches the site's own route as a request for the name
// it stands for, and the links, redirects and cookies the site answers
// with are rewritten to the preview's names, so visitors stay in the
// preview rather than land on the server the domain still points at.

// Preview says what a preview route shows.
type Preview struct {
	// Names maps every name the site answers on, such as example.com and
	// www.example.com, to the name that stands for it in the preview. The
	// route's hosts are those preview names, one for each of the site's,
	// so a redirect from one of the site's names to another stays in the
	// preview.
	Names map[string]string `json:"names" doc:"The site's names, each with the preview name that stands for it"`
}

// maxPreviewNames bounds the names a preview stands for, as a route's
// hosts are bounded.
const maxPreviewNames = maxHosts

// validatePreview checks a preview route: its names are the site's exact
// names, each with a preview name of its own among the route's hosts, and
// it has none of what the route it shows decides itself.
func (r Route) validatePreview() error {
	p := r.Handler.Preview
	switch {
	case p == nil || len(p.Names) == 0:
		return fmt.Errorf("route %s: a preview needs the names of the site it shows", r.ID)
	case len(p.Names) > maxPreviewNames:
		return fmt.Errorf("route %s: a preview stands for at most %d names", r.ID, maxPreviewNames)
	case r.Auth != nil || r.Rules != nil || len(r.Headers) > 0:
		return fmt.Errorf("route %s: a preview answers as the site it shows, without rules, headers or a sign-in of its own", r.ID)
	case r.Path != "" && r.Path != "/":
		return fmt.Errorf("route %s: a preview shows the whole site", r.ID)
	}
	seen := map[string]bool{}
	for name, preview := range p.Names {
		if !exactHost(name) || !exactHost(preview) {
			return fmt.Errorf("route %s: a preview's names are host names, not %q or %q", r.ID, name, preview)
		}
		if name == preview {
			return fmt.Errorf("route %s: %s can't stand for itself", r.ID, name)
		}
		if seen[preview] {
			return fmt.Errorf("route %s: %s stands for two names", r.ID, preview)
		}
		seen[preview] = true
		if !slices.Contains(r.Hosts, preview) {
			return fmt.Errorf("route %s: the preview name %s isn't one of the route's hosts", r.ID, preview)
		}
	}
	for _, h := range r.Hosts {
		if !seen[h] {
			return fmt.Errorf("route %s: the host %s stands for none of the site's names", r.ID, h)
		}
	}
	return nil
}

// exactHost reports whether h is a lowercase host name, not a wildcard, an
// address or the catch-all.
func exactHost(h string) bool {
	return h != CatchAll && !strings.HasPrefix(h, "*.") && net.ParseIP(h) == nil && hostPattern.MatchString(h)
}

// standsFor returns the site's name a request to a preview route is for.
func (p *Preview) standsFor(host string) (string, bool) {
	host = NormalizeHost(host)
	for name, preview := range p.Names {
		if preview == host {
			return name, true
		}
	}
	return "", false
}

// previewTarget finds the route a preview request reaches: the one that
// serves the name the request's host stands for, which mustn't be a
// preview itself.
func (e *Edge) previewTarget(route Route, r *http.Request) (Route, string, bool) {
	name, ok := route.Handler.Preview.standsFor(r.Host)
	if !ok {
		return Route{}, "", false
	}
	target, ok := e.table.Match(name, r.URL.Path)
	if !ok || target.Handler.Type == HandlePreview {
		return Route{}, "", false
	}
	return target, name, true
}

// previewRequest is the request a preview sends the site: for its own
// name, with the preview's names in Origin and Referer turned back into
// the site's, so its own checks of where a form came from pass, and asking
// for what can be rewritten: the whole body, uncompressed.
func previewRequest(r *http.Request, name string, p *Preview) *http.Request {
	out := r.Clone(r.Context())
	out.Host = name
	for _, h := range []string{"Accept-Encoding", "Range", "If-Range", "If-None-Match", "If-Modified-Since"} {
		out.Header.Del(h)
	}
	back := make(map[string]string, len(p.Names))
	for site, preview := range p.Names {
		back[preview] = site
	}
	for _, h := range []string{"Origin", "Referer"} {
		if v := out.Header.Get(h); v != "" {
			out.Header.Set(h, string(RewriteURLs([]byte(v), back, "")))
		}
	}
	return out
}

// maxPreviewBody bounds the part of an answer a preview rewrites; what
// comes after it passes as the site sent it.
const maxPreviewBody = 16 << 20

// previewWriter rewrites what a site answers a preview request with: the
// headers that hold addresses, cookies kept for the site's own domain, and
// the body of text answers, held back until it is whole so a link split
// between two writes is rewritten too.
type previewWriter struct {
	w     http.ResponseWriter
	names map[string]string
	port  string

	status   int
	held     bool
	rewrite  bool
	passing  bool
	finished bool
	body     bytes.Buffer
}

func newPreviewWriter(w http.ResponseWriter, p *Preview, port string) *previewWriter {
	return &previewWriter{w: w, names: p.Names, port: port}
}

// Header implements http.ResponseWriter.
func (pw *previewWriter) Header() http.Header { return pw.w.Header() }

// Unwrap gives http.ResponseController what the writer doesn't do itself,
// such as taking the connection over for a WebSocket.
func (pw *previewWriter) Unwrap() http.ResponseWriter { return pw.w }

// ReadFrom copies through Write, so a body copied in, as file servers and
// proxies do, is rewritten too.
func (pw *previewWriter) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{pw}, r)
}

// requestPort is the port a request came in on, when it isn't HTTPS's own,
// which links to the preview keep.
func requestPort(host string) string {
	if _, port, err := net.SplitHostPort(host); err == nil && port != "443" {
		return port
	}
	return ""
}

// rewritable are the types of answers whose bodies hold links.
var rewritable = []string{
	"text/html", "application/xhtml+xml", "text/css", "text/javascript", "application/javascript", "application/x-javascript",
	"application/ecmascript", "application/json", "application/ld+json", "application/manifest+json", "text/xml",
	"application/xml", "application/rss+xml", "application/atom+xml", "image/svg+xml", "text/plain",
}

func (pw *previewWriter) WriteHeader(code int) {
	if pw.held || pw.passing {
		return
	}
	h := pw.Header()
	if code < 200 && code != http.StatusSwitchingProtocols {
		pw.w.WriteHeader(code)
		return
	}
	for _, name := range []string{"Location", "Content-Location", "Refresh", "Link"} {
		if v := h.Values(name); len(v) > 0 {
			h.Del(name)
			for _, s := range v {
				h.Add(name, string(RewriteURLs([]byte(s), pw.names, pw.port)))
			}
		}
	}
	if cookies := h.Values("Set-Cookie"); len(cookies) > 0 {
		h.Del("Set-Cookie")
		for _, c := range cookies {
			h.Add("Set-Cookie", hostOnlyCookie(c))
		}
	}
	// A preview is the site before it is launched, which search engines
	// shouldn't list under the preview's names.
	h.Set("X-Robots-Tag", "noindex, nofollow")
	mediaType, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	encoding := h.Get("Content-Encoding")
	pw.rewrite = slices.Contains(rewritable, mediaType) && (encoding == "" || encoding == "identity")
	if pw.rewrite {
		h.Del("Content-Length")
		h.Del("ETag")
		pw.status, pw.held = code, true
		return
	}
	pw.passing = true
	pw.w.WriteHeader(code)
}

func (pw *previewWriter) Write(b []byte) (int, error) {
	if !pw.held && !pw.passing {
		pw.WriteHeader(http.StatusOK)
	}
	if pw.passing {
		return pw.w.Write(b)
	}
	if pw.body.Len()+len(b) <= maxPreviewBody {
		return pw.body.Write(b)
	}
	// Too large to hold: what was held goes out rewritten, the rest as it
	// comes.
	if err := pw.release(); err != nil {
		return 0, err
	}
	pw.passing = true
	return pw.w.Write(b)
}

// Flush holds back a body being rewritten, which goes out whole.
func (pw *previewWriter) Flush() {
	if pw.passing {
		_ = http.NewResponseController(pw.w).Flush()
	}
}

// release sends the held answer, its body rewritten.
func (pw *previewWriter) release() error {
	if !pw.held {
		return nil
	}
	pw.held = false
	out := RewriteURLs(pw.body.Bytes(), pw.names, pw.port)
	pw.body.Reset()
	pw.w.WriteHeader(pw.status)
	_, err := pw.w.Write(out)
	return err
}

// finish sends what is still held once the site has answered.
func (pw *previewWriter) finish() error {
	if pw.finished {
		return nil
	}
	pw.finished = true
	return pw.release()
}

// hostOnlyCookie drops a cookie's Domain attribute, which names the site's
// domain, so the browser keeps the cookie for the preview's name instead.
func hostOnlyCookie(c string) string {
	parts := strings.Split(c, ";")
	out := parts[:1]
	for _, p := range parts[1:] {
		if k, _, _ := strings.Cut(strings.TrimSpace(p), "="); strings.EqualFold(k, "domain") {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, ";")
}

// slashForms are how texts write the // that starts an address's host:
// plainly, escaped as JSON escapes it, and percent-encoded, as in a query
// that carries an address back, such as a sign-in's redirect.
var slashForms = []struct{ slashes, http, https string }{
	{"//", "http:", "https:"},
	{`\/\/`, "http:", "https:"},
	{"%2F%2F", "http%3A", "https%3A"},
}

// RewriteURLs replaces the addresses of a site's names in text with those
// of the names that stand for them: http and https addresses, written
// plainly, escaped for JSON or percent-encoded, and addresses without a
// scheme. A rewritten address is always https, with port when the preview
// is reached on a port of its own. Hosts are compared whole, so a longer
// name that ends or starts like one of the site's is left alone, as is
// every other text.
func RewriteURLs(text []byte, names map[string]string, port string) []byte {
	if len(names) == 0 || len(text) == 0 {
		return text
	}
	var out []byte
	last := 0
	for i := 0; i < len(text); {
		form, ok := slashesAt(text, i)
		if !ok {
			i++
			continue
		}
		start := i + len(form.slashes)
		end := start
		for end < len(text) && hostByte(text[end]) {
			end++
		}
		preview, ok := names[strings.ToLower(string(text[start:end]))]
		if !ok || end == start {
			i = start
			continue
		}
		from := i
		scheme := ""
		switch {
		case hasFoldPrefixBefore(text, i, form.https):
			from, scheme = i-len(form.https), form.https
		case hasFoldPrefixBefore(text, i, form.http):
			from, scheme = i-len(form.http), form.https
		}
		// The site's own port means nothing on the preview's name.
		after := end
		if after < len(text) && text[after] == ':' {
			p := after + 1
			for p < len(text) && text[p] >= '0' && text[p] <= '9' {
				p++
			}
			if p > after+1 {
				after = p
			}
		}
		out = append(out, text[last:from]...)
		out = append(out, scheme...)
		out = append(out, text[i:start]...)
		out = append(out, preview...)
		if port != "" {
			out = append(out, ':')
			out = append(out, port...)
		}
		last, i = after, after
	}
	if out == nil {
		return text
	}
	return append(out, text[last:]...)
}

// slashesAt reports which form of // starts at i.
func slashesAt(text []byte, i int) (struct{ slashes, http, https string }, bool) {
	for _, f := range slashForms {
		if len(text)-i >= len(f.slashes) && strings.EqualFold(string(text[i:i+len(f.slashes)]), f.slashes) {
			return f, true
		}
	}
	return slashForms[0], false
}

// hasFoldPrefixBefore reports whether the text just before i is prefix,
// in any case.
func hasFoldPrefixBefore(text []byte, i int, prefix string) bool {
	return i >= len(prefix) && strings.EqualFold(string(text[i-len(prefix):i]), prefix)
}

// hostByte reports whether c can be part of a host name.
func hostByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-'
}
