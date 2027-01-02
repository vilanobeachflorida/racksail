package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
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

// logSignIns logs a request whose sign-ins failed. The line is written
// whatever level the log is kept at, since the watchers depend on it.
func (e *Edge) logSignIns(r *http.Request, w *signInWatch) {
	n := w.failures()
	client := clientAddress(r)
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
