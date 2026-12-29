package edge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// A route is compiled into Caddy handlers in a context of its own, so
// replacing or removing it cleans up exactly what it started, such as
// health checks, without touching the rest of the configuration.

// compiledRoute is a route ready to serve.
type compiledRoute struct {
	route   Route
	hash    string
	handler caddyhttp.Handler
	cancel  func()
}

func routeHash(r Route) string {
	b, _ := json.Marshal(r)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:8])
}

// rootFS serves files inside a directory without following links out of
// it. Each call opens the directory anew, so a site whose root is a link
// to its current release sees the new release as soon as the link moves.
// The directory itself, or one on the way to it, may be such a link, which
// its account controls, so what was opened is checked against where the
// kernel found it: inside the route's confinement, when it has one, such
// as the account's own directory, since the edge may read other accounts'
// sites too, and never among the edge's own files: its certificates and
// keys, and the uploaded certificates it reads.
type rootFS struct {
	dir       string
	protected []string
	within    *confinement
}

func (r rootFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	f, err := os.OpenInRoot(r.dir, name)
	if err != nil {
		return nil, err
	}
	if len(r.protected) > 0 || r.within != nil {
		real, err := openedPath(f)
		if err != nil || insideAny(real, r.protected) || (r.within != nil && !r.within.holds(real)) {
			f.Close()
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
	}
	return f, nil
}

// confinement is the directory every file of a route must be found in.
// Its owner can't replace it, so the links that lead to it are root's
// own, such as one to a data disk the accounts' area moved to, and it is
// resolved once and again only when a file seems to lie outside it.
type confinement struct {
	dir  string
	mu   sync.Mutex
	real string
}

func newConfinement(dir string) *confinement {
	if dir == "" {
		return nil
	}
	return &confinement{dir: dir}
}

// holds reports whether p, a path as the kernel resolved it, lies in the
// confinement.
func (c *confinement) holds(p string) bool {
	if real := c.resolve(false); real != "" && within(p, real) {
		return true
	}
	real := c.resolve(true)
	return real != "" && within(p, real)
}

// resolve returns where the directory is with every link resolved, empty
// while it can't be found.
func (c *confinement) resolve(again bool) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.real == "" || again {
		real, err := filepath.EvalSymlinks(c.dir)
		if err != nil {
			c.real = ""
			return ""
		}
		c.real = filepath.ToSlash(real)
	}
	return c.real
}

// insideAny reports whether p is one of dirs or below one.
func insideAny(p string, dirs []string) bool {
	for _, d := range dirs {
		if within(p, d) {
			return true
		}
	}
	return false
}

func within(p, dir string) bool {
	return dir == "/" || p == dir || strings.HasPrefix(p, dir+"/")
}

// Stat implements fs.StatFS.
func (r rootFS) Stat(name string) (fs.FileInfo, error) {
	f, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

// hiddenFiles are never served from a static root.
var hiddenFiles = []string{".git", ".env", ".htaccess", ".htpasswd", ".DS_Store"}

// module is a Caddy handler module as JSON.
func module(name string, fields obj) json.RawMessage {
	o := obj{"handler": name}
	maps.Copy(o, fields)
	b, err := json.Marshal(o)
	if err != nil {
		// Only values this package builds go in; they always encode.
		panic(err)
	}
	return b
}

func matchers(sets ...obj) []caddy.ModuleMap {
	var out []caddy.ModuleMap
	for _, set := range sets {
		m := caddy.ModuleMap{}
		for k, v := range set {
			b, err := json.Marshal(v)
			if err != nil {
				panic(err)
			}
			m[k] = b
		}
		out = append(out, m)
	}
	return out
}

func seconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) + "s" }

// escapePlaceholders keeps Caddy from expanding placeholders in a value
// that comes from a route, such as a header value: they would read files
// ({file.*}), the environment ({env.*}) and the request. Caddy reads \{ and
// \} as plain braces and leaves every other backslash alone.
func escapePlaceholders(v string) string {
	return strings.NewReplacer("{", `\{`, "}", `\}`).Replace(v)
}

// replaceURI turns the {uri} of a redirect target into Caddy's
// placeholder; every other brace is escaped.
func replaceURI(to string) string {
	return strings.ReplaceAll(escapePlaceholders(to), `\{uri\}`, "{http.request.uri}")
}

// upstreamDial is the address Caddy dials.
func upstreamDial(u Upstream) string {
	if u.Network == "unix" {
		return "unix/" + u.Address
	}
	return u.Address
}

// askedHost is the host a request came for, port and all. Caddy names an
// upstream it speaks HTTPS to by the address it reaches it at, unless told
// to send this.
const askedHost = "{http.request.hostport}"

// proxyHandler builds a reverse proxy over the route's upstreams with the
// given transport. keepHost tells them the host a request came for whatever
// they speak.
func proxyHandler(h Handler, transport obj, keepHost bool) json.RawMessage {
	var upstreams []obj
	var weights []int
	weighted := false
	for _, u := range h.Upstreams {
		upstreams = append(upstreams, obj{"dial": upstreamDial(u)})
		w := u.Weight
		if w == 0 {
			w = 1
		} else {
			weighted = true
		}
		weights = append(weights, w)
	}
	lb := obj{"selection_policy": obj{"policy": "round_robin"}}
	if weighted {
		lb["selection_policy"] = obj{"policy": "weighted_round_robin", "weights": weights}
	}
	// A sleeping upstream behind socket activation accepts the connection
	// at once and answers once it has started.
	if h.WakeTimeout > 0 {
		lb["try_duration"] = seconds(h.WakeTimeout)
		lb["try_interval"] = "250ms"
	} else if len(upstreams) > 1 {
		lb["try_duration"] = "5s"
	}
	set := http.Header{"X-Real-Ip": {"{http.vars.client_ip}"}}
	if keepHost {
		set.Set("Host", askedHost)
	}
	fields := obj{
		"upstreams":      upstreams,
		"load_balancing": lb,
		"transport":      transport,
		// The upstream sees the edge as its client, so the edge writes the
		// headers that name the client: Caddy writes X-Forwarded-For over
		// what the client sent, X-Real-IP is set here, and True-Client-IP,
		// which apps such as those built on chi's RealIP believe first, is
		// never the client's to send.
		"headers": obj{"request": obj{
			"set":    set,
			"delete": []string{"True-Client-Ip"},
		}},
	}
	// Checks are for going round an upstream that fails when there are
	// others. Requests always go to a lone one: it answers as soon as it has
	// started, and a redirect, which a check takes for a failure, is as good
	// an answer as any.
	if len(upstreams) > 1 {
		health := obj{"passive": obj{"fail_duration": "30s", "max_fails": 2}}
		if h.HealthPath != "" {
			health["active"] = obj{"uri": h.HealthPath, "interval": "15s", "timeout": "5s"}
		}
		fields["health_checks"] = health
	}
	return module("reverse_proxy", fields)
}

// compile turns a route into Caddy routes. fsName is the file system its
// static or FastCGI root is registered under.
func (e *Edge) compile(r Route, fsName string) (caddyhttp.RouteList, error) {
	h := r.Handler
	// pre comes first among the route's handlers: its error pages and headers.
	var pre, handlers []json.RawMessage
	if pages := errorPagesHandler(r.Rules); pages != nil {
		pre = append(pre, pages)
	}
	if len(r.Headers) > 0 {
		set := http.Header{}
		for _, hd := range r.Headers {
			set.Add(hd.Name, escapePlaceholders(hd.Value))
		}
		pre = append(pre, module("headers", obj{"response": obj{"set": set, "deferred": true}}))
	}
	compressible := h.Type == HandleStatic || h.Type == HandleProxy || h.Type == HandleFastCGI
	if compressible {
		handlers = append(handlers, module("encode", obj{
			"encodings":      obj{"zstd": obj{}, "gzip": obj{}},
			"prefer":         []string{"zstd", "gzip"},
			"minimum_length": 512,
		}))
	}
	if h.StripPath && r.Path != "" && r.Path != "/" && (h.Type == HandleProxy || h.Type == HandleStatic) {
		handlers = append(handlers, module("rewrite", obj{"strip_path_prefix": r.Path}))
	}

	switch h.Type {
	case HandleStatic:
		server := module("file_server", obj{
			"fs": fsName, "root": ".", "index_names": []string{"index.html", "index.htm"}, "hide": hiddenFiles,
		})
		if h.Fallback == "" {
			handlers = append(handlers, server)
			break
		}
		// Paths that aren't files are served the fallback, as
		// applications that route in the browser need.
		handlers = append(handlers, module("subroute", obj{"routes": caddyhttp.RouteList{
			{
				MatcherSetsRaw: matchers(obj{"not": []obj{{"file": obj{"fs": fsName, "root": ".", "try_files": []string{"{http.request.uri.path}", "{http.request.uri.path}/"}}}}}),
				HandlersRaw:    []json.RawMessage{module("rewrite", obj{"uri": h.Fallback})},
			},
			{HandlersRaw: []json.RawMessage{server}},
		}}))
	case HandleProxy:
		if e.opts.MapUpstream != nil && r.ID != PanelRouteID {
			mapped := make([]Upstream, len(h.Upstreams))
			for i, u := range h.Upstreams {
				mapped[i] = e.opts.MapUpstream(u)
			}
			h.Upstreams = mapped
		}
		transport := obj{"protocol": "http", "dial_timeout": "5s"}
		if h.Upstreams[0].TLS {
			// Validation keeps HTTPS upstreams on loopback addresses.
			transport["tls"] = obj{"insecure_skip_verify": true}
		}
		if h.WakeTimeout > 0 {
			transport["response_header_timeout"] = seconds(h.WakeTimeout + 30*time.Second)
		}
		handlers = append(handlers, proxyHandler(h, transport, r.Port != 0))
	case HandleFastCGI:
		handlers = append(handlers, e.fastCGI(h, fsName)...)
	case HandleRedirect:
		code := h.Code
		if code == 0 {
			code = http.StatusPermanentRedirect
		}
		handlers = append(handlers, module("static_response", obj{
			"status_code": strconv.Itoa(code),
			"headers":     http.Header{"Location": {replaceURI(h.To)}},
		}))
	case HandleRespond:
		code := h.Code
		if code == 0 {
			code = http.StatusOK
		}
		handlers = append(handlers, module("static_response", obj{
			"status_code": strconv.Itoa(code),
			"headers":     http.Header{"Content-Type": {"text/plain; charset=utf-8"}},
			"body":        escapePlaceholders(h.Body),
		}))
	case HandlePreview:
		return nil, errors.New("a preview is served by the route of the site it shows")
	default:
		return nil, errors.New("unknown handler type " + string(h.Type))
	}
	if r.ID == PanelRouteID {
		// Caddy matches paths without regard to case, after decoding them
		// and merging slashes, so no spelling of these reaches the panel.
		hidden := caddyhttp.Route{
			MatcherSetsRaw: matchers(obj{"path": []string{PanelEdgePaths + "*"}}),
			HandlersRaw:    []json.RawMessage{module("static_response", obj{"status_code": strconv.Itoa(http.StatusNotFound)})},
			Terminal:       true,
		}
		return append(caddyhttp.RouteList{hidden}, append(e.compileRules(r), caddyhttp.Route{HandlersRaw: append(pre, handlers...)})...), nil
	}
	apart := caddyhttp.Route{HandlersRaw: []json.RawMessage{module("racksail_apart", obj{"port": r.Port != 0})}}
	if r.Auth == nil {
		return append(append(caddyhttp.RouteList{apart}, e.compileRules(r)...), caddyhttp.Route{HandlersRaw: append(pre, handlers...)}), nil
	}
	// The browser comes back from the panel's sign-in below the route's
	// own path, which goes to the panel as it is; everything else is
	// asked about first, before the route's rules, so nothing they answer,
	// cached pages among it, reaches anyone the panel wouldn't let in. The
	// panel needs its cookies for that, so they are kept back after it.
	signIn := r.Auth.SignIn
	if r.Path != "" && r.Path != "/" {
		signIn = r.Path + signIn
	}
	routes := caddyhttp.RouteList{
		{MatcherSetsRaw: matchers(obj{"path": []string{signIn}}), HandlersRaw: []json.RawMessage{signInProxy(r.Auth)}, Terminal: true},
		{HandlersRaw: forwardAuth(r.Auth)},
		apart,
	}
	routes = append(append(routes, e.compileRules(r)...), caddyhttp.Route{HandlersRaw: handlers})
	return caddyhttp.RouteList{{HandlersRaw: append(pre, module("subroute", obj{"routes": routes}))}}, nil
}

// panelTransport is how the edge speaks to the panel: plain HTTP on its
// socket, or HTTPS on a loopback address, trusting the panel's own
// certificate since nothing else can answer there.
func panelTransport(u Upstream) obj {
	t := obj{"protocol": "http", "dial_timeout": "5s"}
	if u.TLS {
		t["tls"] = obj{"insecure_skip_verify": true}
	}
	return t
}

// forwardAuth builds what Caddy's forward_auth does, from the handlers it
// is made of: the headers that say who the person is are removed from what
// the client sent; the panel is asked with a GET at the check's address,
// told the request's method and address; an answer of 2xx lets the request
// on with the headers the answer set, and any other answer is the client's.
// The panel is told the host the client asked for, where the client comes
// back to once signed in. The sign-in's cookie is kept from the upstream
// last.
func forwardAuth(a *Auth) []json.RawMessage {
	var good []json.RawMessage
	// A route that handles the answer, if only with vars, keeps Caddy from
	// writing it to the client.
	good = append(good, mustJSON(caddyhttp.Route{HandlersRaw: []json.RawMessage{module("vars", nil)}}))
	for _, h := range a.Headers {
		name := http.CanonicalHeaderKey(h)
		value := "{http.reverse_proxy.header." + name + "}"
		good = append(good,
			mustJSON(caddyhttp.Route{HandlersRaw: []json.RawMessage{module("headers", obj{"request": obj{"delete": []string{name}}})}}),
			mustJSON(caddyhttp.Route{
				MatcherSetsRaw: matchers(obj{"not": []obj{{"vars": obj{value: []string{""}}}}}),
				HandlersRaw:    []json.RawMessage{module("headers", obj{"request": obj{"set": http.Header{name: {value}}}})},
			}),
		)
	}
	// The method becomes GET, so the request's body stays for the
	// upstream; an upgrade to a WebSocket is the upstream's to answer too.
	check := module("reverse_proxy", obj{
		"upstreams": []obj{{"dial": upstreamDial(a.Panel)}},
		"transport": panelTransport(a.Panel),
		"rewrite":   obj{"method": http.MethodGet, "uri": a.Check},
		"headers": obj{"request": obj{
			"set": http.Header{
				"Host":               {askedHost},
				"X-Forwarded-Method": {"{http.request.method}"},
				"X-Forwarded-Uri":    {"{http.request.uri}"},
			},
			"delete": []string{"Upgrade", "Connection"},
		}},
		"handle_response": []obj{{"match": obj{"status_code": []int{2}}, "routes": good}},
	})
	out := []json.RawMessage{check}
	if len(a.Headers) > 0 {
		out = append([]json.RawMessage{module("headers", obj{"request": obj{"delete": spellings(a.Headers)}})}, out...)
	}
	if a.Cookie != "" {
		// Only the panel reads the sign-in's cookie; the upstream gets the
		// rest of what the browser sent.
		out = append(out, module("headers", obj{"request": obj{"replace": obj{"Cookie": []obj{{
			"search_regexp": `(^|;)\s*` + regexp.QuoteMeta(a.Cookie) + `=[^;]*`, "replace": "$1",
		}}}}}))
	}
	return out
}

// signInProxy passes the browser coming back from the panel's sign-in to
// the panel, at the path that takes it, with the query it came with and
// under the host it came to.
func signInProxy(a *Auth) json.RawMessage {
	return module("reverse_proxy", obj{
		"upstreams": []obj{{"dial": upstreamDial(a.Panel)}},
		"transport": panelTransport(a.Panel),
		"rewrite":   obj{"uri": a.SignInTo + "?{http.request.uri.query}"},
		"headers":   obj{"request": obj{"set": http.Header{"Host": {askedHost}}}},
	})
}

// spellings are the names of headers as a client may send them for an
// upstream to read as the same: as they are, and with underscores for any
// of their dashes, which CGI, FastCGI and WSGI servers turn into the same
// variable, such as HTTP_REMOTE_USER for both Remote-User and Remote_User.
// Letter case is the same header already.
func spellings(names []string) []string {
	var out []string
	add := func(n string) {
		if c := http.CanonicalHeaderKey(n); !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	for _, n := range names {
		parts := strings.Split(n, "-")
		if len(parts) > maxSpelledDashes+1 {
			add(n)
			add(strings.ReplaceAll(n, "-", "_"))
			continue
		}
		// Each dash is a dash or an underscore: bit i of mask says which.
		for mask := 0; mask < 1<<(len(parts)-1); mask++ {
			var b strings.Builder
			b.WriteString(parts[0])
			for i, p := range parts[1:] {
				if mask&(1<<i) != 0 {
					b.WriteByte('_')
				} else {
					b.WriteByte('-')
				}
				b.WriteString(p)
			}
			add(b.String())
		}
	}
	return out
}

// maxSpelledDashes bounds the dashes of a header name whose every mix of
// dashes and underscores spellings lists; longer names get the two plain
// ones.
const maxSpelledDashes = 4

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		// Only values this package builds go in; they always encode.
		panic(err)
	}
	return b
}

// fastCGI builds what Caddy's php_fastcgi does: directories redirect to
// their canonical path when they hold the index, missing files go to the
// front controller, or below a front's path to that front, and scripts go
// to FastCGI.
func (e *Edge) fastCGI(h Handler, fsName string) []json.RawMessage {
	index := h.Index
	if index == "" {
		index = "index.php"
	}
	split := h.SplitPath
	if len(split) == 0 {
		split = []string{".php"}
	}
	transport := obj{
		"protocol": "fastcgi", "root": h.Root, "split_path": split,
		"dial_timeout": "5s", "read_timeout": "300s", "write_timeout": "300s",
	}
	if len(h.Env) > 0 {
		env := make(map[string]string, len(h.Env))
		for k, v := range h.Env {
			env[k] = escapePlaceholders(v)
		}
		transport["env"] = env
	}
	var scripts []string
	for _, ext := range split {
		scripts = append(scripts, "*"+ext)
	}
	dirIndex := "{http.request.uri.path}/" + index
	routes := caddyhttp.RouteList{
		{
			MatcherSetsRaw: matchers(obj{
				"file": obj{"try_files": []string{dirIndex}},
				"not":  []obj{{"path": []string{"*/"}}},
			}),
			HandlersRaw: []json.RawMessage{module("static_response", obj{
				"status_code": strconv.Itoa(http.StatusPermanentRedirect),
				"headers":     http.Header{"Location": {"{http.request.orig_uri.path}/{http.request.orig_uri.prefixed_query}"}},
			})},
		},
	}
	// A front's missing paths go to it rather than the index, which then
	// finds the front there.
	for _, f := range h.Fronts {
		routes = append(routes, caddyhttp.Route{
			MatcherSetsRaw: matchers(obj{
				"path": []string{f.Path + "*"},
				"file": obj{"try_files": []string{"{http.request.uri.path}", f.Index}, "try_policy": "first_exist_fallback", "split_path": split},
			}),
			HandlersRaw: []json.RawMessage{module("rewrite", obj{"uri": "{http.matchers.file.relative}"})},
		})
	}
	routes = append(routes,
		caddyhttp.Route{
			MatcherSetsRaw: matchers(obj{"file": obj{
				"try_files": []string{"{http.request.uri.path}", dirIndex, index}, "try_policy": "first_exist_fallback", "split_path": split,
			}}),
			HandlersRaw: []json.RawMessage{module("rewrite", obj{"uri": "{http.matchers.file.relative}"})},
		},
		caddyhttp.Route{
			MatcherSetsRaw: matchers(obj{"path": scripts}),
			HandlersRaw:    []json.RawMessage{proxyHandler(h, transport, false)},
		},
	)
	return []json.RawMessage{
		// The file matchers look in the edge's view of the root; FastCGI is
		// given the root as the PHP processes see it.
		module("vars", obj{"root": ".", "fs": fsName}),
		module("subroute", obj{"routes": routes}),
		// What isn't a script, such as stylesheets and images next to the
		// scripts, is served as a file.
		module("file_server", obj{"fs": fsName, "root": ".", "hide": hiddenFiles}),
	}
}

// staticRoot is the directory a route's files come from, as the edge
// reads it.
func (e *Edge) staticRoot(r Route) string {
	if r.Handler.Type != HandleStatic && r.Handler.Type != HandleFastCGI {
		return ""
	}
	return e.mapPath(r.Handler.Root)
}

// staticFS is the file system a route's files are served from.
func (e *Edge) staticFS(r Route) rootFS {
	fsys := rootFS{dir: e.staticRoot(r), protected: e.protectedDirs()}
	if r.Handler.Within != "" {
		fsys.within = newConfinement(e.mapPath(r.Handler.Within))
	}
	return fsys
}

// fsKey names a route's file system in Caddy's registry.
func fsKey(r Route, hash string) string {
	return "racksail-" + strings.ReplaceAll(r.key(), "/", "-") + "-" + hash
}
