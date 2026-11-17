package addon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// maxCall bounds what the panel sends in one call; a change set is far
// smaller.
const maxCall = 8 << 20

// observeTimeout bounds an observe hook, which runs after the add-on has
// answered.
const observeTimeout = time.Minute

// Addon is an add-on: its manifest and the handlers of everything it
// declares. Register handlers before serving it; each registration adds
// what it declares to the manifest.
type Addon struct {
	manifest Manifest
	// Log is where the add-on logs failures; slog's default when nil.
	Log *slog.Logger
	// Check, when set, says whether the add-on can take calls; the health
	// check answers degraded while it returns an error.
	Check func(ctx context.Context) error
	// Panel calls the panel's API with the add-on's token. Run connects it
	// from the environment systemd starts the add-on with; tests set it to
	// a fake panel's.
	Panel *Panel

	mu        sync.Mutex
	validate  []hook[func(context.Context, *ValidateCall) error]
	modify    []hook[func(context.Context, *ModifyCall) error]
	observe   []hook[func(context.Context, *ObserveCall) error]
	system    map[string]func(context.Context, *SystemCall) error
	provide   map[string]map[string]Method
	kinds     map[string]KindHandler
	routes    []route
	screens   http.Handler
	observers sync.WaitGroup
}

type hook[F any] struct {
	decl HookDecl
	fn   F
}

// covering finds the one hook declared to cover a point. The panel calls
// the add-on once for each of its hooks that covers the point, without
// saying which, so two can't be told apart; Validate refuses a manifest
// that declares them, and this refuses the call rather than answer twice.
func covering[F any](hooks []hook[F], kind, point string) (F, *Problem) {
	var found []hook[F]
	for _, h := range hooks {
		if MatchPoint(h.decl.Point, point) {
			found = append(found, h)
		}
	}
	var none F
	switch len(found) {
	case 0:
		return none, &Problem{Status: http.StatusNotFound, Title: "Not Found", Code: "addon.no_hook",
			Detail: fmt.Sprintf("The add-on has no %s hook at %s.", kind, point)}
	case 1:
		return found[0].fn, nil
	}
	points := make([]string, len(found))
	for i, h := range found {
		points[i] = h.decl.Point
	}
	return none, &Problem{Status: http.StatusInternalServerError, Title: "Internal Server Error", Code: "addon.overlapping_hooks",
		Detail: fmt.Sprintf("The add-on's %s hooks on %s all cover %s, so the panel calls it once for each.", kind, strings.Join(points, " and "), point)}
}

type route struct {
	decl    RouteDecl
	handler http.Handler
}

// New returns an add-on with the manifest m. Format and APIVersions are
// filled in when m leaves them out.
func New(m Manifest) *Addon {
	if m.Format == 0 {
		m.Format = 1
	}
	if len(m.APIVersions) == 0 {
		m.APIVersions = []string{APIVersions[0]}
	}
	return &Addon{
		manifest: m,
		system:   map[string]func(context.Context, *SystemCall) error{},
		provide:  map[string]map[string]Method{},
		kinds:    map[string]KindHandler{},
	}
}

// Manifest returns the add-on's manifest with everything registered on it:
// its hooks with the levels they need, the capabilities it provides, its
// routes and its kinds.
func (a *Addon) Manifest() Manifest {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.manifest
	m.Hooks = slices.Clone(m.Hooks)
	m.Permissions.Hooks = slices.Clone(m.Permissions.Hooks)
	level := func(kind string) {
		if !slices.Contains(m.Permissions.Hooks, kind) {
			m.Permissions.Hooks = append(m.Permissions.Hooks, kind)
		}
	}
	addHook := func(d HookDecl) {
		if !slices.Contains(m.Hooks, d) {
			m.Hooks = append(m.Hooks, d)
		}
		level(d.Kind)
	}
	for _, h := range a.validate {
		addHook(h.decl)
	}
	for _, h := range a.modify {
		addHook(h.decl)
	}
	for _, h := range a.observe {
		addHook(h.decl)
	}
	systems := make([]string, 0, len(a.system))
	for p := range a.system {
		systems = append(systems, p)
	}
	slices.Sort(systems)
	for _, p := range systems {
		addHook(HookDecl{Point: p, Kind: KindSystem})
	}
	m.Provides = slices.Clone(m.Provides)
	for _, c := range Capabilities {
		if _, ok := a.provide[c]; ok && !slices.Contains(m.Provides, c) {
			m.Provides = append(m.Provides, c)
		}
	}
	m.Routes = slices.Clone(m.Routes)
	for _, r := range a.routes {
		if !slices.Contains(m.Routes, r.decl) {
			m.Routes = append(m.Routes, r.decl)
		}
	}
	if len(m.Kinds) > 0 {
		level(KindSystem)
	}
	order := map[string]int{KindObserve: 0, KindValidate: 1, KindModify: 2, KindSystem: 3}
	slices.SortStableFunc(m.Permissions.Hooks, func(x, y string) int { return order[x] - order[y] })
	return m
}

// ManifestYAML writes the manifest as addon.yaml.
func (a *Addon) ManifestYAML() ([]byte, error) {
	return encodeYAML(a.Manifest())
}

// Validate registers a validate hook, which allows or refuses one change.
// Returning Deny refuses it with a reason; any other error fails the hook.
func (a *Addon) Validate(h Hook, fn func(ctx context.Context, c *ValidateCall) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.validate = append(a.validate, hook[func(context.Context, *ValidateCall) error]{decl: h.decl(KindValidate), fn: fn})
}

// Modify registers a modify hook, which adds to or changes the change set
// before it is previewed.
func (a *Addon) Modify(h Hook, fn func(ctx context.Context, c *ModifyCall) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.modify = append(a.modify, hook[func(context.Context, *ModifyCall) error]{decl: h.decl(KindModify), fn: fn})
}

// Observe registers an observe hook, which reacts once something happened.
// The add-on answers the panel at once and runs fn in the background, for
// up to a minute; an error it returns is logged.
func (a *Addon) Observe(h Hook, fn func(ctx context.Context, c *ObserveCall) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	h.Deadline, h.Failure, h.Security = 0, "", false
	a.observe = append(a.observe, hook[func(context.Context, *ObserveCall) error]{decl: h.decl(KindObserve), fn: fn})
}

// System registers a system hook on a service's configuration point, such
// as system.caddy.config, which patches the configuration in place.
func (a *Addon) System(point string, fn func(ctx context.Context, c *SystemCall) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.system[point] = fn
}

// Provide registers a method of a capability, such as notifier's send.
// The typed helpers, such as ProvideDNS, register every method of theirs.
func (a *Addon) Provide(capability, method string, fn Method) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.provide[capability] == nil {
		a.provide[capability] = map[string]Method{}
	}
	a.provide[capability][method] = fn
}

// Kind adds a kind, whose resources h plans and applies.
func (a *Addon) Kind(k KindDecl, h KindHandler) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.manifest.Kinds = append(slices.DeleteFunc(a.manifest.Kinds, func(x KindDecl) bool { return x.Name == k.Name }), k)
	a.kinds[k.Name] = h
}

// Route serves an API route under /api/v1/addons/<id>/, where {name} in
// the path stands for one segment, which r.PathValue reads. RequestActor
// says who asks.
func (a *Addon) Route(r RouteDecl, h http.Handler) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.routes = append(a.routes, route{decl: r, handler: h})
}

// Screens serves the add-on's pages under /ui/, which the panel shows in a
// sandboxed frame. FrameOf tells a page where it is shown.
func (a *Addon) Screens(h http.Handler) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.screens = h
}

// Wait waits for the observe hooks that are running to finish.
func (a *Addon) Wait() { a.observers.Wait() }

func (a *Addon) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

// Handler serves the add-on protocol.
func (a *Addon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", a.serveHealth)
	mux.HandleFunc("POST /hooks/{point}", a.serveHook)
	mux.HandleFunc("POST /provide/{capability}/{method}", a.serveProvide)
	mux.HandleFunc("POST /kinds/{kind}/{step}", a.serveKind)
	mux.HandleFunc("/routes/{path...}", a.serveRoute)
	mux.HandleFunc("GET /ui/{path...}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		h := a.screens
		a.mu.Unlock()
		if h == nil {
			writeProblem(w, Problem{Status: http.StatusNotFound, Title: "Not Found", Code: "addon.not_found", Detail: "The add-on has no screens."})
			return
		}
		http.StripPrefix("/ui", h).ServeHTTP(w, r)
	})
	return mux
}

func (a *Addon) serveHealth(w http.ResponseWriter, r *http.Request) {
	m := a.Manifest()
	status := "ok"
	if a.Check != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := a.Check(ctx); err != nil {
			a.log().Warn("the add-on can't take calls", "error", err)
			status = "degraded"
		}
	}
	writeJSON(w, http.StatusOK, Health{Status: status, Version: m.Version, APIVersion: APIVersions[0]})
}

// readCall reads a call's body into v.
func readCall(r *http.Request, v any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxCall+1))
	if err != nil {
		return err
	}
	if len(body) > maxCall {
		return fmt.Errorf("the call is larger than %d bytes", maxCall)
	}
	return json.Unmarshal(body, v)
}

func (a *Addon) serveHook(w http.ResponseWriter, r *http.Request) {
	var call HookCall
	if err := readCall(r, &call); err != nil {
		writeProblem(w, Problem{Status: http.StatusBadRequest, Title: "Bad Request", Code: "addon.bad_call", Detail: "The hook call isn't what the add-on protocol says: " + err.Error()})
		return
	}
	point := r.PathValue("point")
	if call.Point == "" {
		call.Point = point
	}
	base := Call{Point: call.Point, Actor: call.Actor, ChangeSet: call.ChangeSet, Data: call.Data}
	a.mu.Lock()
	validate, modify, observe := slices.Clone(a.validate), slices.Clone(a.modify), slices.Clone(a.observe)
	system := a.system[call.Point]
	a.mu.Unlock()
	switch call.Kind {
	case KindValidate:
		fn, p := covering(validate, call.Kind, call.Point)
		if p != nil {
			writeProblem(w, *p)
			return
		}
		c := &ValidateCall{Call: base}
		if call.ChangeSet != nil && call.Change != nil {
			if *call.Change < 0 || *call.Change >= len(call.ChangeSet.Changes) {
				writeProblem(w, Problem{Status: http.StatusBadRequest, Title: "Bad Request", Code: "addon.bad_call", Detail: "The call names a change the change set doesn't have."})
				return
			}
			c.Change = &call.ChangeSet.Changes[*call.Change]
		}
		err := fn(r.Context(), c)
		if reason, denied := IsDenial(err); denied {
			writeJSON(w, http.StatusOK, HookReply{Deny: true, Reason: reason})
			return
		}
		if err != nil {
			a.fail(w, "validate", call.Point, err)
			return
		}
		writeJSON(w, http.StatusOK, HookReply{})
		return
	case KindModify:
		fn, p := covering(modify, call.Kind, call.Point)
		if p != nil {
			writeProblem(w, *p)
			return
		}
		if call.ChangeSet == nil {
			writeJSON(w, http.StatusOK, HookReply{})
			return
		}
		c := &ModifyCall{Call: base, Changes: call.Changes, sent: len(call.ChangeSet.Changes)}
		if err := fn(r.Context(), c); err != nil {
			a.fail(w, "modify", call.Point, err)
			return
		}
		writeJSON(w, http.StatusOK, HookReply{ChangeSet: c.ChangeSet})
		return
	case KindObserve:
		fn, p := covering(observe, call.Kind, call.Point)
		if p != nil {
			writeProblem(w, *p)
			return
		}
		a.observers.Add(1)
		go func() {
			defer a.observers.Done()
			ctx, cancel := context.WithTimeout(context.Background(), observeTimeout)
			defer cancel()
			c := &ObserveCall{Call: base, Changes: call.Changes}
			if err := fn(ctx, c); err != nil {
				a.log().Warn("an observe hook failed", "point", call.Point, "error", err)
			}
		}()
		writeJSON(w, http.StatusOK, HookReply{})
		return
	case KindSystem:
		if system == nil || call.Config == nil {
			break
		}
		c := &SystemCall{Point: call.Point, Service: call.Config.Service, Config: call.Config.Config}
		if c.Config == nil {
			c.Config = map[string]any{}
		}
		if err := system(r.Context(), c); err != nil {
			a.fail(w, "system", call.Point, err)
			return
		}
		writeJSON(w, http.StatusOK, HookReply{Config: c.Config})
		return
	}
	writeProblem(w, Problem{Status: http.StatusNotFound, Title: "Not Found", Code: "addon.no_hook",
		Detail: fmt.Sprintf("The add-on has no %s hook at %s.", call.Kind, call.Point)})
}

func (a *Addon) fail(w http.ResponseWriter, what, point string, err error) {
	p := problemOf(err)
	a.log().Warn("a hook failed", "kind", what, "point", point, "error", p.Detail)
	writeProblem(w, p)
}

func (a *Addon) serveProvide(w http.ResponseWriter, r *http.Request) {
	capability, method := r.PathValue("capability"), r.PathValue("method")
	a.mu.Lock()
	fn := a.provide[capability][method]
	_, provides := a.provide[capability]
	a.mu.Unlock()
	if fn == nil {
		detail := fmt.Sprintf("The add-on doesn't provide %s.", capability)
		if provides {
			detail = fmt.Sprintf("%s has no method %s here.", capability, method)
		}
		writeProblem(w, Problem{Status: http.StatusNotFound, Title: "Not Found", Code: "addon.no_method", Detail: detail})
		return
	}
	var call ProvideCall
	if err := readCall(r, &call); err != nil {
		writeProblem(w, Problem{Status: http.StatusBadRequest, Title: "Bad Request", Code: "addon.bad_call", Detail: "The call isn't what the add-on protocol says: " + err.Error()})
		return
	}
	out, err := fn(r.Context(), call.Input.Settings, call.Input.Input)
	if err != nil {
		p := problemOf(err)
		a.log().Warn("a call failed", "capability", capability, "method", method, "error", p.Detail)
		writeProblem(w, p)
		return
	}
	if out == nil {
		out = struct{}{}
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *Addon) serveKind(w http.ResponseWriter, r *http.Request) {
	kind, which := r.PathValue("kind"), r.PathValue("step")
	a.mu.Lock()
	h := a.kinds[kind]
	a.mu.Unlock()
	if h == nil || (which != "plan" && which != "apply") {
		writeProblem(w, Problem{Status: http.StatusNotFound, Title: "Not Found", Code: "addon.no_kind", Detail: fmt.Sprintf("The add-on doesn't add %s.", kind)})
		return
	}
	var call KindCall
	if err := readCall(r, &call); err != nil {
		writeProblem(w, Problem{Status: http.StatusBadRequest, Title: "Bad Request", Code: "addon.bad_call", Detail: "The call isn't what the add-on protocol says: " + err.Error()})
		return
	}
	if which == "plan" {
		plan, err := h.Plan(r.Context(), &call)
		if err == nil {
			err = CheckSteps(call.Dir, plan.Steps)
		}
		if err != nil {
			a.fail(w, "plan", kind, err)
			return
		}
		writeJSON(w, http.StatusOK, plan)
		return
	}
	applied, err := h.Apply(r.Context(), &call)
	if err != nil {
		a.fail(w, "apply", kind, err)
		return
	}
	writeJSON(w, http.StatusOK, applied)
}

func (a *Addon) serveRoute(w http.ResponseWriter, r *http.Request) {
	rest := "/" + strings.TrimPrefix(r.PathValue("path"), "/")
	a.mu.Lock()
	routes := slices.Clone(a.routes)
	a.mu.Unlock()
	allowed := false
	for _, rt := range routes {
		values, ok := matchRoute(rt.decl.Path, rest)
		if !ok {
			continue
		}
		if !strings.EqualFold(rt.decl.Method, r.Method) {
			allowed = true
			continue
		}
		req := r.Clone(r.Context())
		req.URL.Path = rest
		for k, v := range values {
			req.SetPathValue(k, v)
		}
		rt.handler.ServeHTTP(w, req)
		return
	}
	if allowed {
		writeProblem(w, Problem{Status: http.StatusMethodNotAllowed, Title: "Method Not Allowed", Code: "addon.method_not_allowed", Detail: "The route doesn't take " + r.Method + "."})
		return
	}
	writeProblem(w, Problem{Status: http.StatusNotFound, Title: "Not Found", Code: "addon.not_found", Detail: "The add-on has no route " + rest + "."})
}

// matchRoute matches a request's path against a route's, where {name}
// stands for one segment.
func matchRoute(pattern, p string) (map[string]string, bool) {
	ps, xs := strings.Split(strings.Trim(pattern, "/"), "/"), strings.Split(strings.Trim(p, "/"), "/")
	if len(ps) != len(xs) {
		return nil, false
	}
	values := map[string]string{}
	for i := range ps {
		if strings.HasPrefix(ps[i], "{") && strings.HasSuffix(ps[i], "}") && xs[i] != "" {
			values[strings.Trim(ps[i], "{}")] = xs[i]
			continue
		}
		if ps[i] != xs[i] {
			return nil, false
		}
	}
	return values, true
}

// RequestActor returns who asks for a route or a screen, as the panel
// signed them in, or nil when the request doesn't say.
func RequestActor(r *http.Request) *Actor {
	raw := r.Header.Get(HeaderActor)
	if raw == "" {
		return nil
	}
	var a Actor
	if json.Unmarshal([]byte(raw), &a) != nil || a.Type == "" {
		return nil
	}
	return &a
}

// Frame is where the panel shows one of the add-on's screens.
type Frame struct {
	// Base is the frame's address, ending in a slash: the add-on's screens
	// are at Base+"ui/<path>" and its routes at Base+"routes/<path>".
	Base string
	// Nonce is the nonce the page's inline scripts run with.
	Nonce string
}

// FrameOf returns where a screen request is shown.
func FrameOf(r *http.Request) Frame {
	return Frame{Base: r.Header.Get(HeaderFrameBase), Nonce: r.Header.Get(HeaderNonce)}
}

// listenFDsStart is the first file descriptor systemd passes a service it
// starts from a socket.
const listenFDsStart = 3

// Listen returns the socket systemd passed the add-on, as its
// racksail-addon@ socket unit does, or, to run it by hand, a new one at
// path.
func Listen(path string) (net.Listener, error) {
	if pid, err := strconv.Atoi(os.Getenv("LISTEN_PID")); err == nil && pid == os.Getpid() {
		if n, err := strconv.Atoi(os.Getenv("LISTEN_FDS")); err == nil && n >= 1 {
			f := os.NewFile(uintptr(listenFDsStart), "panel")
			l, err := net.FileListener(f)
			f.Close()
			return l, err
		}
	}
	if path == "" {
		return nil, errors.New("systemd passed no socket; give one to listen on with --socket")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return net.Listen("unix", path)
}

// Serve answers the panel on l until ctx ends, then waits for calls and
// observe hooks under way to finish.
func (a *Addon) Serve(ctx context.Context, l net.Listener) error {
	if err := a.Manifest().Validate(); err != nil {
		return err
	}
	srv := &http.Server{Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	errs := make(chan error, 1)
	go func() { errs <- srv.Serve(l) }()
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := srv.Shutdown(shutdown)
	a.Wait()
	return err
}

// Run is an add-on program's main: with the argument manifest it prints
// the manifest as addon.yaml; otherwise it serves on the socket systemd
// passed, or the one --socket names, with a panel client from the
// environment, until it is told to stop.
func (a *Addon) Run(args []string) error {
	fs := flag.NewFlagSet(a.manifest.ID, flag.ContinueOnError)
	socket := fs.String("socket", "", "the Unix socket to listen on when systemd passes none")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.Arg(0) == "manifest" {
		out, err := a.ManifestYAML()
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(out)
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unknown command %q; the add-on serves without one, or prints its manifest with manifest", fs.Arg(0))
	}
	if a.Panel == nil {
		if p, err := Connect(); err == nil {
			a.Panel = p
		} else if !errors.Is(err, ErrNoPanel) {
			return err
		}
	}
	l, err := Listen(*socket)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	return a.Serve(ctx, l)
}

// Main runs the add-on with the program's arguments and exits when it
// stops with an error.
func (a *Addon) Main() {
	if err := a.Run(os.Args[1:]); err != nil {
		a.log().Error("the add-on stopped", "error", err)
		os.Exit(1)
	}
}

// decodeStrict reads JSON into v, refusing fields v doesn't have, so a
// misspelt setting is reported rather than ignored.
func decodeStrict(raw json.RawMessage, v any, what string) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return Invalid("%s can't be read: %v", what, err)
	}
	return nil
}

// DecodeSettings reads a provider's settings into v, refusing settings v
// doesn't have, so a misspelt one is reported to the admin rather than
// ignored.
func DecodeSettings(settings json.RawMessage, v any) error {
	return decodeStrict(settings, v, "the settings")
}
