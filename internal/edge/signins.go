package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/logspace"
)

// The edge tells the network module's brute-force watchers about sign-ins
// to the web apps it serves that failed, in a line of its log, which they
// read from the journal: WordPress answers a failed sign-in on wp-login.php
// with the form again rather than a redirect, and one on xmlrpc.php with a
// fault whose code is 403, as many times as one request tried. An upstream
// that asks for HTTP sign-ins, as WebDAV does, answers a request whose
// credentials it refuses with 401; only the edge sees where those come
// from, since the upstream sees every request come from the edge.

// SignInFailedMessage is the message of the line the edge logs for each
// request with failed sign-ins.
const SignInFailedMessage = "web sign-in failed"

// The attributes of that line.
const (
	signInApp      = "app"
	signInClient   = "client"
	signInHost     = "host"
	signInFailures = "failures"
)

// The apps whose sign-ins the edge watches.
const (
	AppWordPress = "wordpress"
	// AppWebDAV names HTTP sign-ins, which the shares module's WebDAV
	// server asks for; a route whose upstream asks for them names it in
	// SignIns.
	AppWebDAV = "webdav"
)

// SignInFailure is a request with sign-ins that failed.
type SignInFailure struct {
	App    string
	Client netip.Addr
	Host   string
	// Failures is how many sign-ins failed; one XML-RPC request can try
	// many.
	Failures int
}

// maxFaultScan bounds how much of an XML-RPC answer is read for faults.
const maxFaultScan = 256 << 10

// rpcSignInFault is how WordPress's XML-RPC server answers a sign-in that
// failed, once for each one a multicall tried.
var rpcSignInFault = lazyregexp.New(`<name>faultCode</name>\s*<value>\s*<(?:int|i4)>\s*403\s*</(?:int|i4)>`)

// signInKind says which sign-ins a request may be: on a route whose
// upstream asks for HTTP sign-ins, any request with credentials; elsewhere
// wp-login.php or xmlrpc.php, by POST; or "" for anything else.
func signInKind(r *http.Request, signIns string) string {
	if signIns == AppWebDAV {
		if r.Header.Get("Authorization") != "" {
			return "http"
		}
		return ""
	}
	if r.Method != http.MethodPost {
		return ""
	}
	path := strings.ToLower(r.URL.Path)
	// PHP runs a script whatever comes after its name.
	if script, _, more := strings.Cut(path, ".php/"); more {
		path = script + ".php"
	}
	switch {
	case strings.HasSuffix(path, "/wp-login.php"):
		return "login"
	case strings.HasSuffix(path, "/xmlrpc.php"):
		return "xmlrpc"
	}
	return ""
}

// signInWatch follows the answer to a request that may be a sign-in.
type signInWatch struct {
	*caddyhttp.ResponseWriterWrapper
	app    string
	kind   string
	status int
	body   bytes.Buffer
	// foreign says that a page of another origin sent it, as far as the
	// browser tells, so what fails counts with the edge's foreignSignIns.
	foreign bool
}

func (w *signInWatch) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriterWrapper.WriteHeader(code)
}

func (w *signInWatch) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.kind == "xmlrpc" && w.body.Len() < maxFaultScan {
		w.body.Write(b[:min(len(b), maxFaultScan-w.body.Len())])
	}
	return w.ResponseWriterWrapper.Write(b)
}

// failures counts the sign-ins that failed, once the answer is written.
func (w *signInWatch) failures() int {
	switch {
	case w.kind == "login" && w.status == http.StatusOK:
		return 1
	case w.kind == "xmlrpc" && w.status == http.StatusOK:
		return len(rpcSignInFault.FindAllIndex(w.body.Bytes(), -1))
	case w.kind == "http" && w.status == http.StatusUnauthorized:
		return 1
	}
	return 0
}

// watchSignIns wraps what answers a request that may be a sign-in, on a
// route whose upstream asks for the sign-ins signIns names. An XML-RPC
// answer is asked for uncompressed, so its faults can be read; the answers
// are small and for programs.
func watchSignIns(w http.ResponseWriter, r *http.Request, signIns string) (http.ResponseWriter, *signInWatch) {
	kind := signInKind(r, signIns)
	if kind == "" {
		return w, nil
	}
	app := AppWordPress
	if kind == "http" {
		app = signIns
	}
	if kind == "xmlrpc" {
		r.Header.Del("Accept-Encoding")
	}
	sw := &signInWatch{ResponseWriterWrapper: &caddyhttp.ResponseWriterWrapper{ResponseWriter: w}, app: app, kind: kind}
	return sw, sw
}

// fromElsewhere reports whether a page of another origin had the browser
// send a request. Browsers say where a request comes from, older ones only
// which origin. Programs may say what they like.
func fromElsewhere(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return false
	case "":
		origin := r.Header.Get("Origin")
		if origin == "" {
			return false
		}
		u, err := url.Parse(origin)
		return err != nil || !strings.EqualFold(u.Host, r.Host)
	}
	return true
}

// How many sign-ins that pages of other origins send may fail for each
// network, at once and after that, and how many networks the edge counts
// them for.
const (
	foreignAtOnce = 10
	foreignEvery  = 6 * time.Minute
	maxForeign    = 10_000
)

// foreignSignIns counts the sign-ins that pages of other origins send and
// that fail. Any page can have its visitors' browsers send some. Counted
// like all others, those would have the firewall ban people who only looked
// at a page. So they count here alone, and past so many the edge lets
// through no more of them for a while. Someone who guesses gains nothing by
// saying that their requests are such, since that is all they get.
type foreignSignIns struct {
	now func() time.Time

	mu     sync.Mutex
	by     map[netip.Prefix]*foreignTries
	pruned time.Time
}

type foreignTries struct {
	left float64
	at   time.Time
}

func newForeignSignIns() *foreignSignIns {
	return &foreignSignIns{now: time.Now, by: map[netip.Prefix]*foreignTries{}}
}

// tries returns what a client's network has left, or nil when the edge
// counts for as many others as it can. f.mu must be held.
func (f *foreignSignIns) tries(client netip.Addr) *foreignTries {
	bits := client.BitLen()
	if client.Is6() {
		bits = 64
	}
	network, err := client.Prefix(bits)
	if err != nil {
		return nil
	}
	now := f.now()
	t := f.by[network]
	if t == nil {
		if len(f.by) >= maxForeign && now.Sub(f.pruned) >= time.Minute {
			f.pruned = now
			maps.DeleteFunc(f.by, func(_ netip.Prefix, t *foreignTries) bool {
				t.fill(now)
				return t.left >= foreignAtOnce
			})
		}
		if len(f.by) >= maxForeign {
			return nil
		}
		t = &foreignTries{left: foreignAtOnce, at: now}
		f.by[network] = t
	}
	t.fill(now)
	return t
}

func (t *foreignTries) fill(now time.Time) {
	t.left = min(foreignAtOnce, t.left+now.Sub(t.at).Seconds()/foreignEvery.Seconds())
	t.at = now
}

// begin counts a sign-in as if it failed, so many sent at once don't all
// get through, or reports that no more may.
func (f *foreignSignIns) begin(client netip.Addr) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tries(client)
	if t == nil || t.left < 1 {
		return false
	}
	t.left--
	return true
}

// end sets right what begin counted, once it is known how many sign-ins of
// the request failed.
func (f *foreignSignIns) end(client netip.Addr, failures int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t := f.tries(client); t != nil {
		t.left = max(t.left+1-float64(failures), -foreignAtOnce)
	}
}

// clientAddress is the address a request came from.
func clientAddress(r *http.Request) netip.Addr {
	if ip, ok := caddyhttp.GetVar(r.Context(), caddyhttp.ClientIPVarKey).(string); ok {
		if a, err := netip.ParseAddr(ip); err == nil {
			return a.Unmap()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, _ := netip.ParseAddr(host)
	return a.Unmap()
}

// logSignIns logs a request whose sign-ins failed, unless a page of another
// origin sent it. The line is written whatever level the log is kept at,
// since the watchers depend on it.
func (e *Edge) logSignIns(r *http.Request, w *signInWatch) {
	n := w.failures()
	client := clientAddress(r)
	if w.foreign {
		e.foreign.end(client, n)
		return
	}
	if n == 0 || !client.IsValid() {
		return
	}
	rec := slog.NewRecord(time.Now(), slog.LevelWarn, SignInFailedMessage, 0)
	rec.AddAttrs(
		slog.String(signInApp, w.app), slog.String(signInClient, client.String()),
		slog.String(signInHost, logspace.Cut(NormalizeHost(r.Host), maxAccessHost)), slog.Int(signInFailures, n),
	)
	_ = e.log.Handler().Handle(context.Background(), rec)
}

// ParseSignInFailure reads a line the edge logged for failed sign-ins, as
// the panel's log writes it: text, with key=value pairs, or JSON.
func ParseSignInFailure(line string) (SignInFailure, bool) {
	line = strings.TrimSpace(line)
	var attrs map[string]string
	if strings.HasPrefix(line, "{") {
		var doc map[string]any
		if json.Unmarshal([]byte(line), &doc) != nil {
			return SignInFailure{}, false
		}
		attrs = map[string]string{}
		for k, v := range doc {
			switch x := v.(type) {
			case string:
				attrs[k] = x
			case float64:
				attrs[k] = strconv.FormatFloat(x, 'f', -1, 64)
			}
		}
	} else {
		attrs = logfmt(line)
	}
	if attrs["msg"] != SignInFailedMessage {
		return SignInFailure{}, false
	}
	client, err := netip.ParseAddr(attrs[signInClient])
	if err != nil || client.Zone() != "" {
		return SignInFailure{}, false
	}
	n, err := strconv.Atoi(attrs[signInFailures])
	if err != nil || n < 1 {
		n = 1
	}
	return SignInFailure{App: attrs[signInApp], Client: client.Unmap(), Host: attrs[signInHost], Failures: min(n, 1000)}, true
}

// logfmt reads the key=value pairs of a line slog's text handler wrote,
// where values with spaces or quotes are quoted.
func logfmt(line string) map[string]string {
	out := map[string]string{}
	for i := 0; i < len(line); {
		for i < len(line) && line[i] == ' ' {
			i++
		}
		eq := strings.IndexByte(line[i:], '=')
		if eq < 0 {
			break
		}
		key := line[i : i+eq]
		i += eq + 1
		var value string
		if i < len(line) && line[i] == '"' {
			end := i + 1
			for end < len(line) && (line[end] != '"' || line[end-1] == '\\') {
				end++
			}
			if unquoted, err := strconv.Unquote(line[i:min(end+1, len(line))]); err == nil {
				value = unquoted
			}
			i = end + 1
		} else {
			end := strings.IndexByte(line[i:], ' ')
			if end < 0 {
				end = len(line) - i
			}
			value = line[i : i+end]
			i += end
		}
		if !strings.ContainsAny(key, " \"") {
			out[key] = value
		}
	}
	return out
}
