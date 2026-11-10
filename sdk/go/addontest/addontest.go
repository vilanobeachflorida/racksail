// Package addontest fakes the panel for an add-on's tests.
//
// New serves the add-on on a Unix socket and calls it there as the panel
// does: its health, its hooks with only what its manifest's permissions
// let it read, the capabilities it provides, the plans and applies of its
// kinds, with the plans' steps carried out in a directory of the test's
// own, and its routes and screens. It checks the answers as the panel
// would, so a hook that changes more than it may or a DNS provider that
// answers with records outside the zone fails the test.
//
// The fake panel also serves the API the add-on calls back through its
// Panel client, from resources and secrets the test puts there, holding
// every call to the add-on's permissions and keeping what it asked to
// change.
package addontest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// Panel is a fake panel serving one add-on.
type Panel struct {
	t      testing.TB
	addon  *addon.Addon
	man    addon.Manifest
	grants grants
	dir    string
	// KindDir is where the steps of the add-on's kinds' plans run.
	KindDir string
	client  *http.Client
	token   string

	mu      sync.Mutex
	objects map[string]*addon.Resource
	secrets map[string]string
	changes []Submitted
	keys    map[string][]byte
	serial  int
}

// Actor is who the fake panel says makes the changes it sends hooks, and
// asks for routes and screens.
var Actor = addon.Actor{Type: "user", ID: "user_test", Name: "ada", Source: "ui"}

// New checks the add-on's manifest as the panel would, serves the add-on
// and a fake of the panel's API it calls back, and stops both when the
// test ends. It gives the add-on a Panel client of the fake when it has
// none.
func New(t testing.TB, a *addon.Addon) *Panel {
	t.Helper()
	man := a.Manifest()
	if err := man.Validate(); err != nil {
		t.Fatal(err)
	}
	// macOS keeps Unix socket paths to 104 bytes, which its temporary
	// directory leaves little room for.
	dir, err := os.MkdirTemp("/tmp", "addontest")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	p := &Panel{
		t: t, addon: a, man: man, grants: grants{man.Permissions}, dir: dir, KindDir: filepath.Join(dir, "kinds"),
		token: "rsa_test_token", objects: map[string]*addon.Resource{}, secrets: map[string]string{}, keys: map[string][]byte{},
	}
	if err := os.MkdirAll(p.KindDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if a.Log == nil {
		a.Log = slog.New(slog.NewTextHandler(testLog{t}, nil))
	}
	panelSock, addonSock := filepath.Join(dir, "panel.sock"), filepath.Join(dir, "addon.sock")
	p.serve(t, panelSock, p.api())
	if a.Panel == nil {
		a.Panel = addon.NewPanel(panelSock, p.token)
	}
	p.serve(t, addonSock, a.Handler())
	t.Cleanup(a.Wait)
	p.client = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", addonSock)
		},
	}}
	return p
}

func (p *Panel) serve(t testing.TB, sock string, h http.Handler) {
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
}

// testLog writes what the add-on logs to the test's log, which shows it
// only when the test fails.
type testLog struct{ t testing.TB }

func (l testLog) Write(b []byte) (int, error) {
	l.t.Log(strings.TrimSuffix(string(b), "\n"))
	return len(b), nil
}

// Manifest is the add-on's manifest, with what it registered.
func (p *Panel) Manifest() addon.Manifest { return p.man }

// call posts in to the add-on at path and decodes its answer into out. A
// problem it answers with becomes an error with its detail.
func (p *Panel) call(method, path string, in, out any, header http.Header) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, "http://addon"+path, body)
	if err != nil {
		return err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(addon.HeaderAPI, addon.APIVersions[0])
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var prob addon.Problem
		if json.Unmarshal(data, &prob) == nil && prob.Detail != "" {
			return &Failure{Status: resp.StatusCode, Problem: prob}
		}
		return &Failure{Status: resp.StatusCode, Problem: addon.Problem{Detail: strings.TrimSpace(string(data))}}
	}
	if out == nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("the add-on's answer isn't what the protocol says: %w", err)
	}
	return nil
}

// Failure is a problem the add-on answered a call with.
type Failure struct {
	Status  int
	Problem addon.Problem
}

func (f *Failure) Error() string {
	return fmt.Sprintf("the add-on answered %d (%s): %s", f.Status, f.Problem.Code, f.Problem.Detail)
}

// Health asks the add-on how it is, and checks the answer.
func (p *Panel) Health() addon.Health {
	p.t.Helper()
	var h addon.Health
	if err := p.call(http.MethodGet, "/health", nil, &h, nil); err != nil {
		p.t.Fatalf("the health check failed: %v", err)
	}
	if h.Status != "ok" && h.Status != "degraded" || h.Version != p.man.Version || !addon.Supports(h.APIVersion) {
		p.t.Errorf("the health check answered %+v; the manifest says version %s", h, p.man.Version)
	}
	return h
}

// declared returns the manifest's hook of kind at point.
func (p *Panel) declared(kind, point string) error {
	for _, h := range p.man.Hooks {
		if h.Kind == kind && addon.MatchPoint(h.Point, point) {
			return nil
		}
	}
	return fmt.Errorf("the manifest declares no %s hook at %s, so the panel would never call one", kind, point)
}

// changeSet builds the change set the panel sends a hook, with what the
// add-on may read of each change.
func (p *Panel) changeSet(changes []addon.ResourceChange) *addon.ChangeSet {
	p.mu.Lock()
	p.serial++
	n := p.serial
	p.mu.Unlock()
	cs := &addon.ChangeSet{
		ID: fmt.Sprintf("chg_test%04d", n), Title: "A change in the add-on's tests", Actor: &Actor,
		Risk: "low", State: "planned", Effects: []addon.Effect{}, CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	for _, ch := range changes {
		if ch.Scope.Level == "" {
			ch.Scope = addon.ServerScope()
		}
		if ch.Source.Type == "" {
			ch.Source = addon.Source{Type: "request"}
		}
		cs.Changes = append(cs.Changes, p.grants.filter(ch))
	}
	return cs
}

// Decision is what a validate hook decided.
type Decision struct {
	Denied bool
	Reason string
}

// Validate runs the add-on's validate hook at point on one change, as the
// panel does: with only what the add-on may read of it.
func (p *Panel) Validate(point string, change addon.ResourceChange) (Decision, error) {
	if err := p.declared(addon.KindValidate, point); err != nil {
		return Decision{}, err
	}
	first := 0
	var reply addon.HookReply
	call := addon.HookCall{Point: point, Kind: addon.KindValidate, Actor: &Actor, ChangeSet: p.changeSet([]addon.ResourceChange{change}), Change: &first}
	if err := p.call(http.MethodPost, "/hooks/"+url.PathEscape(point), call, &reply, nil); err != nil {
		return Decision{}, err
	}
	if reply.ChangeSet != nil || reply.Config != nil {
		return Decision{}, errors.New("a validate hook answered with a change set or configuration, which the panel ignores")
	}
	return Decision{Denied: reply.Deny, Reason: reply.Reason}, nil
}

// Check runs the add-on's validate hook at a point outside the change
// pipeline, such as auth.login.validate, with data describing what is
// checked.
func (p *Panel) Check(point string, data any) (Decision, error) {
	if err := p.declared(addon.KindValidate, point); err != nil {
		return Decision{}, err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return Decision{}, err
	}
	var reply addon.HookReply
	if err := p.call(http.MethodPost, "/hooks/"+url.PathEscape(point), addon.HookCall{Point: point, Kind: addon.KindValidate, Actor: &Actor, Data: raw}, &reply, nil); err != nil {
		return Decision{}, err
	}
	return Decision{Denied: reply.Deny, Reason: reply.Reason}, nil
}

// Modify runs the add-on's modify hook at point on changes, as the panel
// does, and returns the change set with what the hook added, after
// checking the hook changed only what it may: the settings of the changes
// it was sent, in the fields it may write, and changes and effects it
// added after them.
func (p *Panel) Modify(point string, changes ...addon.ResourceChange) (*addon.ChangeSet, error) {
	if err := p.declared(addon.KindModify, point); err != nil {
		return nil, err
	}
	sent := p.changeSet(changes)
	indexes := make([]int, len(changes))
	for i := range indexes {
		indexes[i] = i
	}
	var reply addon.HookReply
	call := addon.HookCall{Point: point, Kind: addon.KindModify, Actor: &Actor, ChangeSet: sent, Changes: indexes}
	if err := p.call(http.MethodPost, "/hooks/"+url.PathEscape(point), call, &reply, nil); err != nil {
		return nil, err
	}
	if reply.ChangeSet == nil {
		return sent, nil
	}
	got := reply.ChangeSet
	if len(got.Changes) < len(sent.Changes) {
		return nil, fmt.Errorf("the hook answered with %d changes, fewer than the %d it was sent", len(got.Changes), len(sent.Changes))
	}
	for i, ch := range sent.Changes {
		back := got.Changes[i]
		if back.Op != ch.Op || back.Kind != ch.Kind || back.ID != ch.ID || back.Scope != ch.Scope {
			return nil, fmt.Errorf("the hook changed what change %d is about, which only its settings may change", i)
		}
		changed := changedFields(ch.After, back.After)
		if len(changed) == 0 {
			continue
		}
		if ch.Op == addon.OpDelete {
			return nil, fmt.Errorf("the hook changed the settings of %s, which is being deleted", ch.ID)
		}
		s, ok := p.grants.canWrite(ch.Kind)
		for _, f := range changed {
			if !ok || !fieldWritable(s, f) {
				return nil, fmt.Errorf("the hook changed %s of %s, which its permissions don't let it write", f, ch.Kind)
			}
		}
	}
	for _, added := range got.Changes[len(sent.Changes):] {
		s, ok := p.grants.canWrite(added.Kind)
		switch {
		case !ok:
			return nil, fmt.Errorf("the hook added a change of %s, which its permissions don't let it write", added.Kind)
		case added.Op == addon.OpDelete && !whole(s) && !s.Delete:
			return nil, fmt.Errorf("the hook added a delete of %s, which its permissions don't let it make", added.Kind)
		case added.Op == addon.OpAction && !whole(s) && !slices.Contains(s.Actions, added.Action):
			return nil, fmt.Errorf("the hook added the %s action of %s, which its permissions don't let it run", added.Action, added.Kind)
		}
	}
	if len(got.Effects) < len(sent.Effects) {
		return nil, errors.New("the hook took effects out of the change set")
	}
	return got, nil
}

// Observe runs the add-on's observe hooks at point on changes and waits for
// them to finish their work.
func (p *Panel) Observe(point string, changes ...addon.ResourceChange) error {
	if err := p.declared(addon.KindObserve, point); err != nil {
		return err
	}
	indexes := make([]int, len(changes))
	for i := range indexes {
		indexes[i] = i
	}
	call := addon.HookCall{Point: point, Kind: addon.KindObserve, Actor: &Actor, ChangeSet: p.changeSet(changes), Changes: indexes}
	if err := p.call(http.MethodPost, "/hooks/"+url.PathEscape(point), call, nil, nil); err != nil {
		return err
	}
	p.addon.Wait()
	return nil
}

// Notify runs the add-on's observe hooks at a point outside the change
// pipeline, such as backups.run.after, with data describing what happened,
// and waits for them to finish their work.
func (p *Panel) Notify(point string, data any) error {
	if err := p.declared(addon.KindObserve, point); err != nil {
		return err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err := p.call(http.MethodPost, "/hooks/"+url.PathEscape(point), addon.HookCall{Point: point, Kind: addon.KindObserve, Actor: &Actor, Data: raw}, nil, nil); err != nil {
		return err
	}
	p.addon.Wait()
	return nil
}

// System runs the add-on's system hook at point on a service's
// configuration and returns the patched configuration.
func (p *Panel) System(point, service string, config map[string]any) (map[string]any, error) {
	if err := p.declared(addon.KindSystem, point); err != nil {
		return nil, err
	}
	var reply addon.HookReply
	call := addon.HookCall{Point: point, Kind: addon.KindSystem, Config: &addon.ConfigPatch{Service: service, Config: config}}
	if err := p.call(http.MethodPost, "/hooks/"+url.PathEscape(point), call, &reply, nil); err != nil {
		return nil, err
	}
	if reply.Config == nil {
		return nil, errors.New("the hook returned no configuration")
	}
	return reply.Config, nil
}

// Provide calls a method of a capability the add-on provides, with the
// settings an admin saved and what the method takes, and decodes what it
// answers into out when out isn't nil.
func (p *Panel) Provide(capability, method string, settings, input, out any) error {
	if !slices.Contains(p.man.Provides, capability) {
		return fmt.Errorf("the manifest doesn't provide %s, so the panel would never call it", capability)
	}
	if input == nil {
		input = struct{}{}
	}
	body := map[string]any{"input": map[string]any{"settings": settings, "input": input}}
	return p.call(http.MethodPost, "/provide/"+url.PathEscape(capability)+"/"+url.PathEscape(method), body, out, nil)
}

// Request calls one of the add-on's routes, as the panel passes on a
// request for /api/v1/addons/<id>/<path>, with who asks.
func (p *Panel) Request(method, path string, body io.Reader, who *addon.Actor) *http.Response {
	p.t.Helper()
	rest := strings.TrimPrefix(path, "/")
	found := false
	for _, r := range p.man.Routes {
		found = found || addonRouteMatches(r, method, "/"+strings.SplitN(rest, "?", 2)[0])
	}
	if !found {
		p.t.Errorf("the manifest declares no route %s /%s, so the panel would refuse the request", method, rest)
	}
	return p.raw(method, "/routes/"+rest, body, who, nil)
}

func addonRouteMatches(r addon.RouteDecl, method, path string) bool {
	if !strings.EqualFold(r.Method, method) {
		return false
	}
	ps, xs := strings.Split(strings.Trim(r.Path, "/"), "/"), strings.Split(strings.Trim(path, "/"), "/")
	if len(ps) != len(xs) {
		return false
	}
	for i := range ps {
		if !(strings.HasPrefix(ps[i], "{") && strings.HasSuffix(ps[i], "}") && xs[i] != "") && ps[i] != xs[i] {
			return false
		}
	}
	return true
}

// Screen asks for one of the add-on's pages, as the panel does for the
// frame it shows it in.
func (p *Panel) Screen(path string, who *addon.Actor) *http.Response {
	p.t.Helper()
	header := http.Header{}
	header.Set(addon.HeaderFrameBase, "https://panel.test/api/v1/addons/"+p.man.ID+"/frames/frame_test/")
	header.Set(addon.HeaderNonce, "nonce-test")
	return p.raw(http.MethodGet, "/ui/"+strings.TrimPrefix(path, "/"), nil, who, header)
}

func (p *Panel) raw(method, path string, body io.Reader, who *addon.Actor, header http.Header) *http.Response {
	p.t.Helper()
	req, err := http.NewRequest(method, "http://addon"+path, body)
	if err != nil {
		p.t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if who == nil {
		who = &Actor
	}
	raw, _ := json.Marshal(who)
	req.Header.Set(addon.HeaderActor, string(raw))
	req.Header.Set(addon.HeaderRequestID, "req_test")
	req.Header.Set(addon.HeaderAPI, addon.APIVersions[0])
	resp, err := p.client.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { resp.Body.Close() })
	return resp
}
