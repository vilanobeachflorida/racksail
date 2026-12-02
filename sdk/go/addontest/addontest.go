// Package addontest fakes the panel for an add-on's tests.
//
// New serves the add-on on a Unix socket and calls it there as the panel
// does: its health, its hooks with only what its manifest's permissions
// let it read, the capabilities it provides, the plans and applies of its
// kinds, with the plans' steps carried out in a directory of the test's
// own, and its routes and screens, whose bodies it passes on in chunks as
// the panel does. It checks the answers as the panel would: a modify
// hook's answer is taken into the change set by the panel's rules, so a
// hook that changes more than it may fails the test, and a DNS provider
// that answers with records outside the zone fails it too.
//
// The fake panel also serves the API the add-on calls back through its
// Panel client, from resources and secrets the test puts there, holding
// every call to the add-on's permissions as the panel does, answering
// changes with change sets like the panel's and keeping what it asked to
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
	"maps"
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

	mu       sync.Mutex
	objects  map[string]*addon.Resource
	secrets  map[string]string
	changes  []Submitted
	keys     map[string]answer
	serial   int
	defaults map[string]json.RawMessage
	titles   map[string]string
	planners []func(*addon.ChangeSet)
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
		token: "rsa_test_token", objects: map[string]*addon.Resource{}, secrets: map[string]string{}, keys: map[string]answer{},
		defaults: map[string]json.RawMessage{}, titles: map[string]string{},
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

// Defaults says what a kind fills in by itself for a new resource's fields
// that are left out, as the panel's kinds do. The panel holds an add-on to
// the fields it may set only beyond these, and a resource its modify hook
// or its client creates gets them.
func (p *Panel) Defaults(kind string, spec any) {
	raw, err := json.Marshal(spec)
	if err != nil {
		p.t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.defaults[kind] = raw
}

// KindTitle says what a kind is called, as the panel's kinds say, for the
// titles of change sets, such as Create backup policy. A kind of the
// add-on's own is called what its declaration says, and any other by the
// last part of its name until a test says otherwise.
func (p *Panel) KindTitle(kind, title string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.titles[kind] = title
}

// OnChange has fn shape the change sets the fake panel plans for the
// add-on's requests before it answers them, as the panel's modules and
// other hooks would: add effects and changes, or raise the risk.
func (p *Panel) OnChange(fn func(*addon.ChangeSet)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.planners = append(p.planners, fn)
}

func (p *Panel) next(prefix string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.serial++
	return fmt.Sprintf("%s%04d", prefix, p.serial)
}

func (p *Panel) kindTitle(kind string) string {
	p.mu.Lock()
	title, ok := p.titles[kind]
	p.mu.Unlock()
	if ok {
		return strings.ToLower(title)
	}
	for _, k := range p.man.Kinds {
		if k.Name == kind && k.Title != "" {
			return strings.ToLower(k.Title)
		}
	}
	_, name, _ := strings.Cut(kind, ".")
	return strings.ReplaceAll(name, "_", " ")
}

func (p *Panel) actionRisk(kind, action string) string {
	for _, k := range p.man.Kinds {
		if k.Name != kind {
			continue
		}
		for _, a := range k.Actions {
			if a.Name == action && a.Risk != "" {
				return a.Risk
			}
		}
	}
	return "medium"
}

func (p *Panel) title(ch addon.ResourceChange) string {
	verb := map[string]string{addon.OpCreate: "Create", addon.OpUpdate: "Update", addon.OpDelete: "Delete"}[ch.Op]
	if ch.Op == addon.OpAction {
		verb = strings.ReplaceAll(ch.Action, "_", " ")
		if verb == "" {
			verb = "act on"
		}
		verb = strings.ToUpper(verb[:1]) + verb[1:]
	}
	return verb + " " + p.kindTitle(ch.Kind)
}

func (p *Panel) risk(ch addon.ResourceChange) string {
	switch ch.Op {
	case addon.OpAction:
		return p.actionRisk(ch.Kind, ch.Action)
	case addon.OpDelete:
		return "high"
	}
	return "low"
}

var risks = []string{"read", "low", "medium", "high", "critical"}

func higher(a, b string) string {
	if slices.Index(risks, b) > slices.Index(risks, a) {
		return b
	}
	return a
}

// ChangeSet returns a change set as the panel plans one, with its changes
// filled in as the panel fills them in: a scope, a source and a diff of
// their settings, and a title and a risk from what they do. Hooks are sent
// what the add-on may read of it.
func (p *Panel) ChangeSet(changes ...addon.ResourceChange) *addon.ChangeSet {
	return p.changeSet("planned", &Actor, changes)
}

func (p *Panel) changeSet(state string, actor *addon.Actor, changes []addon.ResourceChange) *addon.ChangeSet {
	cs := &addon.ChangeSet{
		ID: p.next("chg_test"), Actor: actor, Risk: "low", State: state,
		Changes: []addon.ResourceChange{}, Effects: []addon.Effect{}, CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	if state == "applied" {
		at := cs.CreatedAt
		cs.AppliedAt = &at
	}
	var titles []string
	for _, ch := range changes {
		if ch.Op == "" {
			ch.Op = addon.OpUpdate
		}
		if ch.Scope.Level == "" {
			ch.Scope = addon.ServerScope()
		}
		if ch.Source.Type == "" {
			ch.Source = addon.Source{Type: "request"}
		}
		// A change's state is how far carrying it out got, which only an
		// applied change set's changes have: all of them are in place.
		if ch.State == "" && state == "applied" {
			ch.State = "done"
		}
		if ch.Diff == nil && (ch.Op == addon.OpCreate || ch.Op == addon.OpUpdate) {
			before := ch.Before
			if ch.Op == addon.OpCreate {
				before = nil
			}
			ch.Diff, _ = Diff(before, ch.After)
		}
		cs.Changes = append(cs.Changes, ch)
		cs.Risk = higher(cs.Risk, p.risk(ch))
		titles = append(titles, p.title(ch))
	}
	switch len(titles) {
	case 0:
	case 1:
		cs.Title = titles[0]
	case 2:
		cs.Title = titles[0] + " and " + strings.ToLower(titles[1][:1]) + titles[1][1:]
	default:
		cs.Title = fmt.Sprintf("%s and %d more changes", titles[0], len(titles)-1)
	}
	return cs
}

func (p *Panel) hook(kind, point string, call addon.HookCall, reply *addon.HookReply) error {
	call.Point, call.Kind = point, kind
	if call.Actor == nil && kind != addon.KindSystem {
		call.Actor = &Actor
	}
	var out any
	if reply != nil {
		out = reply
	}
	return p.call(http.MethodPost, "/hooks/"+url.PathEscape(point), call, out, nil)
}

// Decision is what a validate hook decided.
type Decision struct {
	Denied bool
	Reason string
}

// Validate runs the add-on's validate hook at point on one change, as the
// panel does: with only what the add-on may read of it.
func (p *Panel) Validate(point string, change addon.ResourceChange) (Decision, error) {
	return p.ValidateSet(point, p.ChangeSet(change), 0)
}

// ValidateSet runs the add-on's validate hook at point on the change at
// index of a change set, such as one ChangeSet made.
func (p *Panel) ValidateSet(point string, cs *addon.ChangeSet, index int) (Decision, error) {
	if err := p.declared(addon.KindValidate, point); err != nil {
		return Decision{}, err
	}
	var reply addon.HookReply
	if err := p.hook(addon.KindValidate, point, addon.HookCall{Actor: cs.Actor, ChangeSet: p.grants.filterSet(cs), Change: &index}, &reply); err != nil {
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
	if err := p.hook(addon.KindValidate, point, addon.HookCall{Data: raw}, &reply); err != nil {
		return Decision{}, err
	}
	return Decision{Denied: reply.Deny, Reason: reply.Reason}, nil
}

// Modify runs the add-on's modify hook at point on changes, and returns
// the change set as the panel takes the hook's answer into it.
func (p *Panel) Modify(point string, changes ...addon.ResourceChange) (*addon.ChangeSet, error) {
	indexes := make([]int, len(changes))
	for i := range indexes {
		indexes[i] = i
	}
	return p.ModifySet(point, p.ChangeSet(changes...), indexes...)
}

// ModifySet runs the add-on's modify hook at point on the changes at
// indexes of a change set, and returns the change set as the panel takes
// the hook's answer into it: new settings for those changes in the fields
// the add-on may write, and the creates, updates, deletes and effects it
// added, as far as its permissions allow. What the panel would refuse is
// an error; what it would ignore, such as anything else the hook changed,
// is left out.
func (p *Panel) ModifySet(point string, cs *addon.ChangeSet, indexes ...int) (*addon.ChangeSet, error) {
	if err := p.declared(addon.KindModify, point); err != nil {
		return nil, err
	}
	work := cloneSet(cs)
	var reply addon.HookReply
	if err := p.hook(addon.KindModify, point, addon.HookCall{Actor: cs.Actor, ChangeSet: p.grants.filterSet(work), Changes: indexes}, &reply); err != nil {
		return nil, err
	}
	if reply.ChangeSet == nil {
		return work, nil
	}
	if err := p.merge(work, reply.ChangeSet, indexes, point); err != nil {
		return nil, fmt.Errorf("the panel would refuse the hook's answer: %w", err)
	}
	return work, nil
}

// merge takes a modify hook's answer into the change set, as the panel's
// pipeline does, and records what the add-on contributed.
func (p *Panel) merge(work, answer *addon.ChangeSet, mine []int, point string) error {
	sent := len(work.Changes)
	if len(answer.Changes) < sent {
		return fmt.Errorf("the add-on's answer has %d changes, fewer than the %d it was sent", len(answer.Changes), sent)
	}
	source := addon.Source{Type: "addon", Name: p.man.ID, Hook: point}
	contribution := addon.Contribution{Source: source, Summary: fmt.Sprintf("%s %s changed the plan", p.man.Name, p.man.Version)}
	for _, i := range mine {
		if i < 0 || i >= sent {
			continue
		}
		ch := &work.Changes[i]
		fields, ok := p.grants.canWrite(ch.Kind)
		if !ok {
			continue
		}
		readable, _ := p.grants.canRead(ch.Kind)
		seen, returned := project(ch.After, readable), answer.Changes[i].After
		if sameJSON(seen, returned) {
			continue
		}
		if ch.Op == addon.OpDelete {
			return fmt.Errorf("the add-on changed the spec of %s, which is being deleted", ch.ID)
		}
		diffs, err := Diff(seen, returned)
		if err != nil {
			return err
		}
		merged, err := applyDiffs(ch.After, returned, diffs, fields)
		if err != nil {
			return err
		}
		ch.After = merged
		before := ch.Before
		if ch.Op == addon.OpCreate {
			before = nil
		}
		ch.Diff, _ = Diff(before, ch.After)
		contribution.Changes = append(contribution.Changes, i)
	}
	for _, added := range answer.Changes[sent:] {
		if err := p.takeAdded(work.Changes, sent, &added); err != nil {
			return err
		}
		added.Source = source
		contribution.Changes = append(contribution.Changes, len(work.Changes))
		work.Changes = append(work.Changes, added)
		work.Risk = higher(work.Risk, p.risk(added))
	}
	for i := len(work.Effects); i < len(answer.Effects); i++ {
		e := answer.Effects[i]
		e.Contributor = "addon:" + p.man.ID
		contribution.Effects = append(contribution.Effects, len(work.Effects))
		work.Effects = append(work.Effects, e)
	}
	if len(contribution.Changes) > 0 || len(contribution.Effects) > 0 {
		work.Contributions = append(work.Contributions, contribution)
	}
	return nil
}

// planned returns a resource as the change set leaves it before what a
// hook added: as the fake panel holds it, then as each change before
// plans it.
func (p *Panel) planned(changes []addon.ResourceChange, sent int, id string) (*addon.Resource, bool) {
	p.mu.Lock()
	var r *addon.Resource
	if obj, ok := p.objects[id]; ok && obj.DeletedAt == nil {
		c := *obj
		r = &c
	}
	p.mu.Unlock()
	gone := time.Time{}
	for i, c := range changes {
		if c.ID != id {
			continue
		}
		switch {
		case i < sent && c.Source.Type == "request" || c.Op == addon.OpCreate:
			r = &addon.Resource{ID: id, Kind: c.Kind, Scope: c.Scope, Labels: maps.Clone(c.Labels), Spec: c.After}
			if c.Op == addon.OpDelete {
				r.DeletedAt = &gone
			}
		case r != nil && c.Op == addon.OpUpdate:
			if c.After != nil {
				r.Spec = c.After
			}
			if c.Labels != nil {
				r.Labels = maps.Clone(c.Labels)
			}
		case r != nil && c.Op == addon.OpDelete:
			r.DeletedAt = &gone
		}
	}
	return r, r != nil && r.DeletedAt == nil
}

// takeAdded checks a change a modify hook added against the add-on's
// permissions, as the panel does, and keeps what they allow of it.
func (p *Panel) takeAdded(changes []addon.ResourceChange, sent int, added *addon.ResourceChange) error {
	a := p.grants.writes(added.Kind)
	if !a.granted {
		return fmt.Errorf("the add-on added a change to a %s, which it may not change", added.Kind)
	}
	switch added.Op {
	case addon.OpCreate, addon.OpUpdate, addon.OpDelete:
	default:
		if !a.action(added.Action) {
			return fmt.Errorf("the add-on added the %s action of a %s, which it may not run", added.Action, added.Kind)
		}
		return errors.New("hooks can add creates, updates and deletes, not actions")
	}
	if added.Action != "" || len(added.Input) > 0 || len(added.Steps) > 0 || len(added.Checks) > 0 {
		return errors.New("a change the hook added carries an action's input, steps or checks")
	}
	if added.Scope.Level == "" {
		added.Scope = addon.ServerScope()
	}
	if added.Op == addon.OpCreate {
		if added.ID != "" {
			if _, exists := p.planned(changes, sent, added.ID); exists {
				return fmt.Errorf("the add-on added a create of %s, which exists already", added.ID)
			}
		} else {
			_, name, _ := strings.Cut(added.Kind, ".")
			added.ID = p.next(strings.ReplaceAll(name, "_", "") + "_test")
		}
		if !a.whole {
			if len(added.Labels) > 0 && !a.labels {
				return fmt.Errorf("the add-on set the labels of a %s, which it may not change", added.Kind)
			}
			diffs, err := Diff(nil, added.After)
			if err != nil {
				return err
			}
			for _, d := range diffs {
				if !PathAllowed(d.Path, a.fields) {
					return fmt.Errorf("the add-on set %s of a %s, which it may not change", d.Path, added.Kind)
				}
			}
		}
		p.mu.Lock()
		added.After = withDefaults(added.After, p.defaults[added.Kind])
		p.mu.Unlock()
		added.Diff, _ = Diff(nil, added.After)
		return nil
	}
	current, ok := p.planned(changes, sent, added.ID)
	if !ok || current.Kind != added.Kind {
		return fmt.Errorf("the add-on added a change to %s, which isn't a %s it can change", added.ID, added.Kind)
	}
	added.Scope, added.Before = current.Scope, current.Spec
	if added.Op == addon.OpDelete {
		if !a.deleting() {
			return fmt.Errorf("the add-on added a delete of a %s, which it may not delete", added.Kind)
		}
		added.After = nil
		return nil
	}
	if added.Labels != nil && !maps.Equal(added.Labels, current.Labels) && !a.relabeling() {
		return fmt.Errorf("the add-on set the labels of a %s, which it may not change", added.Kind)
	}
	added.LabelsBefore = maps.Clone(current.Labels)
	switch {
	case added.After == nil:
		added.After = current.Spec
	case !a.whole:
		readable, _ := p.grants.canRead(added.Kind)
		diffs, err := Diff(project(current.Spec, readable), added.After)
		if err != nil {
			return err
		}
		merged, err := applyDiffs(current.Spec, added.After, diffs, a.fields)
		if err != nil {
			return err
		}
		added.After = merged
	}
	added.Diff, _ = Diff(added.Before, added.After)
	return nil
}

// Observe runs the add-on's observe hook at point on changes once they are
// applied, and waits for its work.
func (p *Panel) Observe(point string, changes ...addon.ResourceChange) error {
	indexes := make([]int, len(changes))
	for i := range indexes {
		indexes[i] = i
	}
	return p.ObserveSet(point, p.changeSet("applied", &Actor, changes), indexes...)
}

// ObserveSet runs the add-on's observe hook at point on the changes at
// indexes of a change set, and waits for its work.
func (p *Panel) ObserveSet(point string, cs *addon.ChangeSet, indexes ...int) error {
	if err := p.declared(addon.KindObserve, point); err != nil {
		return err
	}
	if err := p.hook(addon.KindObserve, point, addon.HookCall{Actor: cs.Actor, ChangeSet: p.grants.filterSet(cs), Changes: indexes}, nil); err != nil {
		return err
	}
	p.addon.Wait()
	return nil
}

// Notify runs the add-on's observe hook at a point outside the change
// pipeline, such as backups.run.after, with data describing what happened,
// and waits for its work.
func (p *Panel) Notify(point string, data any) error {
	if err := p.declared(addon.KindObserve, point); err != nil {
		return err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err := p.hook(addon.KindObserve, point, addon.HookCall{Data: raw}, nil); err != nil {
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
	if err := p.hook(addon.KindSystem, point, addon.HookCall{Config: &addon.ConfigPatch{Service: service, Config: config}}, &reply); err != nil {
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
// request for /api/v1/addons/<id>/<path>, with who asks. The panel passes
// a body on without its length, so it goes in chunks.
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
	if body != nil {
		body = struct{ io.Reader }{body}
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
