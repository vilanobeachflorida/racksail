package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// Extension adds the core's own operations that live outside this
// package, such as those of the module manager, notifications and
// catalogs: their packages import this one, so it can't import them. They
// register from init functions, and every server adds them after the
// modules' operations and before the kinds'.
type Extension struct {
	// Name orders extensions and must be unique.
	Name string
	// Operations registers documented operations.
	Operations func(api huma.API, svc *modules.Services)
	// Streams are documented operations that answer with Server-Sent
	// Events, as the API's own streams do.
	Streams func(svc *modules.Services) []ExtensionStream
	// Routes are handlers by ServeMux pattern under Prefix, for what an
	// operation can't describe, such as an add-on's own routes, which it
	// documents itself. Requests reach them signed in like any other.
	Routes map[string]func(svc *modules.Services) http.Handler
	// PathCredentials are patterns of Routes whose paths carry what signs
	// a request in, as the wildcard {token}, rather than the session, as
	// the frames of add-ons' screens do. Pages of other origins may send
	// them, since the session cookie isn't what lets them through, and the
	// access log leaves the token out.
	PathCredentials []string
	// PathActor returns who the token in such a path stands for, or nil
	// for nobody. The request counts against their rate limit and the
	// access log names them, never whoever its session cookie signs in;
	// the route itself still checks the token.
	PathActor func(svc *modules.Services, token string) *auth.Actor
	// CrossSite are patterns of Routes that pages of other sites may send
	// changes to, since what signs such a request in is in the request
	// itself, never the session: an OpenID Connect token request's client
	// credentials or PKCE verifier, say. The panel's check against other
	// sites' pages lets them through.
	CrossSite []string
	// Reserved are first path segments under Prefix the extension uses,
	// which no module's kinds may.
	Reserved []string
}

// ExtensionStream is an extension's operation that answers with
// Server-Sent Events. Like every stream of the API, it sends a comment now
// and then so proxies keep it open, and ends when the client goes away or
// the server closes.
type ExtensionStream struct {
	Operation huma.Operation
	// Events are what the stream sends, by name, with the type of what
	// each carries.
	Events map[string]any
	// Open checks the request before anything is sent, so what it refuses
	// is a problem like any other operation's, and returns what sends the
	// stream's events.
	Open func(ctx context.Context) (Follow, error)
}

// Follow sends a stream's events with send until ctx ends or what it
// follows does. It calls ready once it follows what it streams, which is
// when the client sees the stream open, so nothing after that is missed;
// sending calls ready too.
type Follow func(ctx context.Context, send func(event, id string, data any) error, ready func() error) error

var extensions = struct {
	sync.Mutex
	list []Extension
	errs []error
}{}

// RegisterExtension adds an extension. Call it from an init function.
func RegisterExtension(e Extension) {
	extensions.Lock()
	defer extensions.Unlock()
	for _, other := range extensions.list {
		if other.Name == e.Name {
			extensions.errs = append(extensions.errs, fmt.Errorf("api: extension %s is registered twice", e.Name))
			return
		}
	}
	extensions.list = append(extensions.list, e)
}

// registeredExtensions returns the extensions by name.
func registeredExtensions() []Extension {
	extensions.Lock()
	defer extensions.Unlock()
	out := append([]Extension(nil), extensions.list...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ExtensionErr reports problems found while extensions registered.
func ExtensionErr() error {
	extensions.Lock()
	defer extensions.Unlock()
	return errors.Join(extensions.errs...)
}

// addExtensions registers every extension's operations and routes.
func (s *Server) addExtensions() {
	for _, e := range registeredExtensions() {
		if e.Operations != nil {
			e.Operations(s.api, s.opts.Services)
		}
		if e.Streams != nil {
			for _, st := range e.Streams(s.opts.Services) {
				open := st.Open
				registerStream(s, st.Operation, st.Events, func(ctx context.Context, _ *struct{}) (stream, error) {
					follow, err := open(ctx)
					if err != nil {
						return nil, err
					}
					return func(ctx context.Context, out send, ready func() error) error { return follow(ctx, out, ready) }, nil
				})
			}
		}
		patterns := make([]string, 0, len(e.Routes))
		for p := range e.Routes {
			patterns = append(patterns, p)
		}
		sort.Strings(patterns)
		for _, p := range patterns {
			s.mux.Handle(p, e.Routes[p](s.opts.Services))
			s.rawRoutes = append(s.rawRoutes, [2]string{p, "a route of " + e.Name})
		}
		for _, p := range e.PathCredentials {
			s.crossOrigin.AddInsecureBypassPattern(p)
			if _, path, ok := strings.Cut(p, " "); ok {
				p = path
			}
			c := pathCredential{segments: strings.Split(strings.Trim(p, "/"), "/")}
			if who := e.PathActor; who != nil {
				svc := s.opts.Services
				c.actor = func(token string) *auth.Actor { return who(svc, token) }
			}
			s.credentials = append(s.credentials, c)
		}
		for _, p := range e.CrossSite {
			s.crossOrigin.AddInsecureBypassPattern(p)
		}
	}
}

// pathCredential is a pattern of paths that carry a token of their own,
// as segments, and who a token stands for.
type pathCredential struct {
	segments []string
	actor    func(token string) *auth.Actor
}

// pathActor reports whether a request's path carries a token of its own,
// and who the token stands for, nil for nobody.
func (s *Server) pathActor(path string) (*auth.Actor, bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for _, c := range s.credentials {
		if i, ok := tokenAt(c.segments, parts); ok {
			if c.actor == nil {
				return nil, true
			}
			return c.actor(parts[i]), true
		}
	}
	return nil, false
}

// loggedPath is a request's path as the access log keeps it, without the
// token of a path that carries one.
func (s *Server) loggedPath(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for _, c := range s.credentials {
		if i, ok := tokenAt(c.segments, parts); ok {
			parts[i] = "…"
			return "/" + strings.Join(parts, "/")
		}
	}
	return path
}

// tokenAt returns where a pattern's {token} is among a path's segments,
// when the path is one of the pattern's.
func tokenAt(pattern, parts []string) (int, bool) {
	token := -1
	for i, seg := range pattern {
		if strings.HasSuffix(seg, "...}") {
			return token, token >= 0
		}
		if i >= len(parts) {
			return 0, false
		}
		switch {
		case seg == "{token}":
			token = i
		case strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}"):
		case seg != parts[i]:
			return 0, false
		}
	}
	return token, token >= 0 && len(parts) == len(pattern)
}

// reservedByExtensions are the first path segments extensions use.
func reservedByExtensions() []string {
	var out []string
	for _, e := range registeredExtensions() {
		out = append(out, e.Reserved...)
	}
	return out
}
