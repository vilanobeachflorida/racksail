// Package modulestest runs modules in a whole panel kept in memory, against
// a simulated server, for their tests: the store, the change pipeline, the
// hook pipeline, the reconcilers and the module manager, wired as the panel
// wires them.
//
// Lifecycle is the test every module passes: it is turned on, used,
// turned off and removed, and afterwards nothing it installed, wrote or
// started is left on the server, except the data the person chose to keep.
//
//	func TestLifecycle(t *testing.T) {
//		modulestest.Lifecycle(t, &Module{Base: modules.NewBase(manifest)}, modulestest.Use{
//			Changes: func(e *modulestest.Env) []changeset.Change { return []changeset.Change{newZone(e, "example.com")} },
//			Check:   func(t *testing.T, e *modulestest.Env) { e.RequireUnit(t, "knot.service", "active") },
//		})
//	}
package modulestest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/stick"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// Env is a panel and the simulated server it manages.
type Env struct {
	Machine  *sim.Machine
	Agent    agent.Client
	Store    *store.Memory
	Kinds    *store.KindRegistry
	Events   *events.Log
	Queue    *jobs.Manager
	Runner   *reconcile.Runner
	Pipeline *changeset.Engine
	Hooks    *hooks.Runner
	Registry *modules.Registry
	Manager  *modules.Manager
	Services *modules.Services
	// Capabilities has what the modules provide each other, and the fakes
	// Options.Capabilities named.
	Capabilities *capabilities.Registry
	// Admin is a server admin, who makes the changes.
	Admin *auth.Actor

	logs *logBuffer
	jobs *queue

	mu sync.Mutex
	// off are the providers of fakes that SetAvailable turned off.
	off map[string]bool
	// pass is the last of the reconcile queue's passes over every resource
	// that Settle saw done.
	pass atomic.Int64
}

// Logged returns what the panel wrote to its log so far.
func (e *Env) Logged() string {
	e.logs.mu.Lock()
	defer e.logs.mu.Unlock()
	return e.logs.text.String()
}

// logBuffer keeps a log that many goroutines write to.
type logBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

// Options adjust the panel and the server.
type Options struct {
	// Machine is the simulated server; a new one when nil.
	Machine *sim.Machine
	// Kinds are core kinds the panel has besides the modules' and accounts,
	// such as catalogs or notification channels.
	Kinds []store.Kind
	// Reconcilers builds the reconcilers of those kinds from the services,
	// once the store and the agent are there; it may fill in services too.
	Reconcilers func(svc *modules.Services) []reconcile.Reconciler
	// Capabilities are fakes of what other modules provide, by the id of
	// the module that would provide them, such as a capabilitiestest.DNS
	// as dns's. A module the test doesn't register is on until
	// SetAvailable turns it off. When the module under test requires or
	// uses that module, register a stand-in for it (StandIn) or the module
	// itself, as long as it doesn't provide those capabilities: the fakes
	// are then available while the manager has it on.
	Capabilities map[string][]capabilities.Provision
}

// New builds a panel with the given modules registered, and boots the
// module manager, which adds the modules' core.module resources and turns
// on the required ones.
func New(t testing.TB, opts Options, mods ...modules.Module) *Env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	logs := &logBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	reg := modules.NewRegistry()
	kinds := store.NewKindRegistry()
	// Accounts are there for resources to belong to, as the pipeline only
	// creates resources of owners that exist (see Account).
	for _, k := range append([]store.Kind{modules.Kind, account.Kind}, opts.Kinds...) {
		if _, taken := kinds.Get(k.Info().Name); taken && k == account.Kind {
			continue
		}
		if err := kinds.Register(k); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range mods {
		if err := reg.Add(m, kinds); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Err(); err != nil {
		t.Fatal(err)
	}
	machine := opts.Machine
	if machine == nil {
		machine = sim.New(sim.Options{})
	}
	client := agent.NewLocal(machine.Backend(), log)
	st := store.NewMemory(kinds)
	bus := events.NewMemory(10_000)
	e := &Env{logs: logs, jobs: &queue{}, off: map[string]bool{}}
	e.Queue = jobs.NewMemory(ctx, jobs.MemoryOptions{Workers: 2, Log: log})
	e.jobs.now.Store(e.Queue)
	t.Cleanup(func() { e.Queue.Stop(context.Background()) })
	key, _ := secrets.NewKey()
	box, _ := secrets.NewBox(key)
	vault := secrets.NewMemory(box)

	hookReg := hooks.NewRegistry()
	if err := modules.DeclareHookPoints(hookReg, reg, kinds); err != nil {
		t.Fatal(err)
	}
	hookRunner := &hooks.Runner{Registry: hookReg, Events: bus, Audit: bus, Log: log}
	svc := &modules.Services{
		Store: st, Kinds: kinds, Jobs: e.jobs, Events: bus, Audit: bus, Agent: client, Secrets: vault,
		Hooks: hookRunner, Authorizer: auth.NewRoleAuthorizer(nil), Log: log,
	}
	facts := func(ctx context.Context) (system.MachineFacts, error) {
		return agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	}
	// A panel on a server that runs from a USB stick knows that it does.
	if f, err := facts(ctx); err != nil {
		t.Fatal(err)
	} else if f.Stick != nil {
		svc.Stick = stick.New(stick.Options{OnStick: true, Store: st, Agent: client, Facts: facts, Events: bus, Audit: bus, Logger: log})
	}
	runner := &reconcile.Runner{
		Store: st, Agent: client, Registry: reconcile.NewRegistry(), Secrets: vault, Events: bus, Log: log,
		Facts: func(ctx context.Context, server store.ID) (system.MachineFacts, error) { return facts(ctx) },
	}
	manager := modules.NewManager(reg, modules.ManagerOptions{Facts: facts, Services: svc, Enqueue: runner.Enqueue, LookAgain: runner.LookAgain, Idle: runner.Idle, Unplace: runner.Unplace, Log: log})
	svc.Modules = manager
	// A module of the test provides while the manager has it on, and a
	// fake's module until the test turns it off.
	svc.Capabilities = capabilities.NewRegistry(capabilities.Options{Active: func(id string) bool {
		if _, ok := reg.Get(id); ok {
			return manager.State(id).IsOn()
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		return !e.off[id]
	}})
	// Resources placed on other servers of a cluster reconcile through
	// those servers' agents, as the panel has them.
	runner.Agents = func(ctx context.Context, server store.ID) (agent.Client, error) {
		servers, err := capabilities.Servers.Get(svc.Capabilities)
		if err != nil {
			return nil, err
		}
		return servers.Agent(ctx, server)
	}
	runner.Facts = func(ctx context.Context, server store.ID) (system.MachineFacts, error) {
		if server == "" {
			return facts(ctx)
		}
		client, err := runner.AgentFor(ctx, server)
		if err != nil {
			return system.MachineFacts{}, err
		}
		return agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	}
	if err := runner.Registry.Register(manager.Reconciler()); err != nil {
		t.Fatal(err)
	}
	for _, m := range reg.All() {
		if rp, ok := m.(modules.ReconcilerProvider); ok {
			for _, r := range rp.Reconcilers() {
				if err := runner.Registry.Register(manager.Gate(r)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if opts.Reconcilers != nil {
		for _, r := range opts.Reconcilers(svc) {
			if err := runner.Registry.Register(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	pipeline, err := changeset.NewEngine(changeset.Options{
		Store: st, Kinds: kinds, Runner: runner, Jobs: e.jobs, Events: bus, Audit: bus, Hooks: hookRunner,
		Authorizer: svc.Authorizer, Secrets: vault, Log: log, Place: capabilities.Placer(svc.Capabilities),
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.Pipeline = pipeline
	for _, h := range manager.Hooks() {
		if err := hookReg.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range reg.All() {
		if hp, ok := m.(modules.HookProvider); ok {
			for _, h := range hp.Hooks(svc) {
				if err := hookReg.Register(h); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if err := modules.ProvideCapabilities(svc.Capabilities, reg, svc); err != nil {
		t.Fatal(err)
	}
	// A fake stands in for what a module of the test would provide only
	// while the module doesn't provide it itself.
	for id, fakes := range opts.Capabilities {
		if m, ok := reg.Get(id); ok {
			if _, stand := m.(standIn); stand {
				t.Fatalf("modulestest: %s is a stand-in, which provides its fakes itself; give them to StandIn rather than Options.Capabilities", id)
			}
			own := svc.Capabilities.Provides(id)
			for _, f := range fakes {
				if slices.Contains(own, f.Name()) {
					t.Fatalf("modulestest: %s provides %s itself, so a fake can't stand in for it", id, f.Name())
				}
			}
		}
		if err := svc.Capabilities.Add(id, fakes...); err != nil {
			t.Fatal(err)
		}
	}
	e.Machine, e.Agent, e.Store, e.Kinds, e.Events, e.Runner, e.Pipeline = machine, client, st, kinds, bus, runner, pipeline
	e.Hooks, e.Registry, e.Manager, e.Services, e.Capabilities = hookRunner, reg, manager, svc, svc.Capabilities
	e.Admin = &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "admin", Source: auth.SourceUI, Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
	if err := manager.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	e.Queue.Start()
	go manager.Run(ctx)
	e.Settle(t)
	t.Cleanup(func() { manager.Shutdown(context.Background()) })
	return e
}

// Restart stops the panel's jobs and modules as when it is updated or the
// server restarts, and starts them again. While the panel is down, down is
// called if there is one. Jobs that ran then go on or end, as their types say.
func (e *Env) Restart(t testing.TB, down func()) {
	t.Helper()
	ctx := context.Background()
	if err := e.Queue.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	e.Manager.Shutdown(ctx)
	if down != nil {
		down()
	}
	e.Queue = jobs.NewMemoryAfter(ctx, e.Queue, jobs.MemoryOptions{Workers: 2, Log: e.Services.Log})
	e.jobs.now.Store(e.Queue)
	if err := e.Manager.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	e.Queue.Start()
}

// queue is the job queue as the panel's parts have it. The one it stands for
// changes when the panel starts again.
type queue struct{ now atomic.Pointer[jobs.Manager] }

var _ jobs.Queue = (*queue)(nil)

func (q *queue) Handle(t jobs.Type) error { return q.now.Load().Handle(t) }

func (q *queue) Resumes(typ string) bool { return q.now.Load().Resumes(typ) }

func (q *queue) Enqueue(ctx context.Context, typ string, args any, opts jobs.Options) (*jobs.Job, error) {
	return q.now.Load().Enqueue(ctx, typ, args, opts)
}

func (q *queue) Get(ctx context.Context, id store.ID) (*jobs.Job, error) {
	return q.now.Load().Get(ctx, id)
}

func (q *queue) List(ctx context.Context, f jobs.Filter) ([]*jobs.Job, string, error) {
	return q.now.Load().List(ctx, f)
}

func (q *queue) Cancel(ctx context.Context, id store.ID) (bool, error) {
	return q.now.Load().Cancel(ctx, id)
}

func (q *queue) Retry(ctx context.Context, id store.ID, opts jobs.RetryOptions) (*jobs.Job, error) {
	return q.now.Load().Retry(ctx, id, opts)
}

func (q *queue) Retried(ctx context.Context, actor *auth.Actor, key string) (*jobs.Job, error) {
	return q.now.Load().Retried(ctx, actor, key)
}

func (q *queue) Logs(ctx context.Context, id store.ID) ([]jobs.LogLine, error) {
	return q.now.Load().Logs(ctx, id)
}

func (q *queue) LogsAfter(ctx context.Context, id store.ID, seq int64, limit int) ([]jobs.LogLine, error) {
	return q.now.Load().LogsAfter(ctx, id, seq, limit)
}

func (q *queue) Watch(ctx context.Context, id store.ID) (<-chan jobs.Update, func()) {
	return q.now.Load().Watch(ctx, id)
}

func (q *queue) Wait(ctx context.Context, id store.ID) (*jobs.Job, error) {
	return q.now.Load().Wait(ctx, id)
}

// Settle waits until no job is queued or running, the type of each job
// that ended has heard how and no observe hook has a call left, so what
// the last change set set off is done. While the reconcile queue runs, it
// also waits for the queue's latest pass over every resource to be done.
func (e *Env) Settle(t testing.TB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for !e.settled(ctx, t) {
		select {
		case <-ctx.Done():
			t.Fatal("jobs are still running")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// settled reports whether nothing is left to run. Observe hooks run in the
// background and may queue jobs, as one that submits a change set does
// once it has written the settings, so the jobs count as settled only with
// no hook call left before and after.
//
// A pass of the reconcile queue that started after a module made a
// resource reconciles it again, writing its status meanwhile, so a pass
// counts as done only once nothing is running and nothing in the queue is
// due but what waits for a later time, as a retry does, with no reconcile
// finishing between the looks. A pass seen done is done: what the queue
// takes up next, a test may be holding up on purpose.
func (e *Env) settled(ctx context.Context, t testing.TB) bool {
	t.Helper()
	before := e.Runner.Stats()
	pass := e.Runner.Check(ctx) == nil && (before.Resyncs == 0 || before.Resyncs != e.pass.Load())
	quiet := func(st reconcile.Stats) bool {
		return st.Resyncs > 0 && st.Queued == st.Waiting && st.Running == 0
	}
	if e.Hooks.Observing() || pass && !quiet(before) {
		return false
	}
	idle, err := e.Queue.Idle(ctx)
	if err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
	if !idle || e.Hooks.Observing() {
		return false
	}
	if pass {
		after := e.Runner.Stats()
		if !quiet(after) || after.Reconciles != before.Reconciles || after.Resyncs != before.Resyncs {
			return false
		}
		e.pass.Store(after.Resyncs)
	}
	return true
}

// Submit sends a request through the change pipeline as the admin and
// waits for its job. It returns the change set as it ended, or the error
// that stopped it from being planned.
func (e *Env) Submit(t testing.TB, req changeset.Request) (*changeset.ChangeSet, error) {
	t.Helper()
	if req.Actor == nil {
		req.Actor = e.Admin
	}
	cs, err := e.Pipeline.Submit(context.Background(), req)
	if err != nil || req.DryRun {
		return cs, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.Queue.Wait(ctx, cs.Job); err != nil {
		t.Fatal(err)
	}
	final, err := e.Pipeline.Get(ctx, cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	return final, nil
}

// MustApply submits a request and fails the test unless its change set
// was applied.
func (e *Env) MustApply(t testing.TB, req changeset.Request) *changeset.ChangeSet {
	t.Helper()
	cs, err := e.Submit(t, req)
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateApplied {
		t.Fatalf("%s: the change set ended %s: %s", cs.Title, cs.State, cs.Error)
	}
	e.Settle(t)
	return cs
}

// SetAvailable turns the module behind fakes Options.Capabilities named on
// or off, so a test sees how its module does while what they provide is
// unavailable. A module the test registers, such as a stand-in, is turned
// on or off through the module manager, which refuses to turn off one that
// a module that is on requires.
func (e *Env) SetAvailable(t testing.TB, module string, on bool) {
	t.Helper()
	if _, ok := e.Registry.Get(module); ok {
		switch state := e.Manager.State(module); {
		case on && !state.IsOn():
			e.TurnOn(t, module)
		case !on && state.IsOn():
			e.TurnOff(t, module)
		}
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.off[module] = !on
}

// standIn is a module that takes another's place in a test.
type standIn struct {
	modules.Base
	fakes []capabilities.Provision
}

func (s standIn) Capabilities(*modules.Services) []capabilities.Provision { return s.fakes }

// StandIn returns a module that takes the place of another in a test, with
// the other's id and nothing of its own but the fakes it provides, which
// its manifest lists. Register it beside the module under test when that
// module requires or uses the other, as the network module is required by
// most, so the dependency checks pass; its fakes are available while the
// manager has it on, which SetAvailable changes, and the manager turns it
// on with the modules that require it.
//
//	firewall := capabilitiestest.NewFirewall()
//	e := modulestest.New(t, modulestest.Options{},
//		modulestest.StandIn("network", capabilities.Firewall.Provide(firewall)),
//		&Module{Base: modules.NewBase(manifest)})
func StandIn(id string, fakes ...capabilities.Provision) modules.Module {
	names := make([]string, 0, len(fakes))
	for _, f := range fakes {
		names = append(names, string(f.Name()))
	}
	slices.Sort(names)
	manifest := fmt.Sprintf(`id: %s
name: %s
description: Takes the place of the %s module in tests.
version: 0.0.0
license: AGPL-3.0-or-later
category: operations
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}
upstream: []
capabilities: {provides: [%s]}
`, id, id, id, strings.Join(names, ", "))
	return standIn{Base: modules.NewBase([]byte(manifest)), fakes: fakes}
}

// TurnOn turns a module on, with the modules it needs.
func (e *Env) TurnOn(t testing.TB, id string) *changeset.ChangeSet {
	t.Helper()
	req, err := e.Manager.TurnOnRequest(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return e.MustApply(t, req)
}

// TurnOff turns a module off.
func (e *Env) TurnOff(t testing.TB, id string) *changeset.ChangeSet {
	t.Helper()
	req, err := e.Manager.TurnOffRequest(id)
	if err != nil {
		t.Fatal(err)
	}
	return e.MustApply(t, req)
}

// Remove removes a module, deleting its resources unless keepData is set.
func (e *Env) Remove(t testing.TB, id string, keepData bool) *changeset.ChangeSet {
	t.Helper()
	req, err := e.Manager.RemoveRequest(context.Background(), id, id, keepData)
	if err != nil {
		t.Fatal(err)
	}
	return e.MustApply(t, req)
}

// RequireState fails the test unless a module is in a state.
func (e *Env) RequireState(t testing.TB, id string, want modules.State) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if got := e.Manager.State(id); got == want {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s is %s, not %s", id, e.Manager.State(id), want)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// RequireUnit fails the test unless a unit is in an active state, such as
// active or inactive.
func (e *Env) RequireUnit(t testing.TB, name, activeState string) {
	t.Helper()
	st, err := e.Machine.Backend().Units.Status(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	if st.ActiveState != activeState {
		t.Fatalf("%s is %s, not %s", name, st.ActiveState, activeState)
	}
}

// Footprint is what a module can leave on a server: installed packages,
// apt sources, units, users and groups, and files under Racksail's roots.
type Footprint struct {
	Packages []string
	Sources  []string
	Units    []string
	Users    []string
	Groups   []string
	Files    []string
}

// managedRoots are where modules write.
var managedRoots = []string{system.ConfigDir, system.StateDir, system.RuntimesDir, system.ModulesDir, "/srv/racksail", "/etc/systemd/system"}

// Footprint records what is on the server now. packages are the Debian
// packages to look for, such as everything the module's manifest names.
func (e *Env) Footprint(t testing.TB, packages ...string) Footprint {
	t.Helper()
	return MachineFootprint(t, e.Machine, packages...)
}

// MachineFootprint records what is on a simulated server now, such as
// another server of a cluster, as Footprint does for the panel's own.
func MachineFootprint(t testing.TB, m *sim.Machine, packages ...string) Footprint {
	t.Helper()
	ctx := context.Background()
	b := m.Backend()
	var fp Footprint
	if len(packages) > 0 {
		installed, err := b.Packages.Installed(ctx, packages...)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range installed {
			fp.Packages = append(fp.Packages, p.Name)
		}
	}
	sources, err := b.Packages.Sources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fp.Sources = sources
	units, err := b.Units.List(ctx, "*")
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range units {
		if u.LoadState != "not-found" {
			fp.Units = append(fp.Units, u.Name+" "+u.ActiveState)
		}
	}
	users, err := b.Users.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		fp.Users = append(fp.Users, u.Name)
	}
	groups, err := b.Users.ListGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		fp.Groups = append(fp.Groups, g.Name)
	}
	for _, root := range managedRoots {
		fp.Files = append(fp.Files, walk(ctx, b.Files, root)...)
	}
	for _, list := range [][]string{fp.Packages, fp.Sources, fp.Units, fp.Users, fp.Groups, fp.Files} {
		slices.Sort(list)
	}
	return fp
}

func walk(ctx context.Context, files system.Files, dir string) []string {
	entries, err := files.ReadDir(ctx, dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Path)
		if e.Mode.IsDir() {
			out = append(out, walk(ctx, files, e.Path)...)
		}
	}
	return out
}

// Leftovers lists what is in after but not in before, leaving out paths
// under kept.
func Leftovers(before, after Footprint, kept ...string) []string {
	var out []string
	diff := func(what string, a, b []string, skip func(string) bool) {
		for _, x := range b {
			if !slices.Contains(a, x) && !skip(x) {
				out = append(out, what+" "+x)
			}
		}
	}
	never := func(string) bool { return false }
	diff("package", before.Packages, after.Packages, never)
	diff("apt source", before.Sources, after.Sources, never)
	diff("unit", before.Units, after.Units, never)
	diff("user", before.Users, after.Users, never)
	diff("group", before.Groups, after.Groups, never)
	diff("file", before.Files, after.Files, func(p string) bool {
		for _, k := range kept {
			if p == k || strings.HasPrefix(p, k+"/") || strings.HasPrefix(k, p+"/") {
				return true
			}
		}
		return false
	})
	return out
}

// Use says how a module is used in its lifecycle test.
type Use struct {
	// Setup prepares what the use needs that isn't the module's, such as
	// an account and its user on the server, before the server's
	// footprint is taken. It may be nil.
	Setup func(t *testing.T, e *Env)
	// On checks the module once it is on, before anything uses it, such
	// as that what it needs from other modules is there. It may be nil.
	On func(t *testing.T, e *Env)
	// Changes create what uses the module, such as a site for the web
	// module. They are applied as one change set once the module is on.
	Changes func(e *Env) []changeset.Change
	// Check verifies the module works while it is used, such as a service
	// answering. It may be nil.
	Check func(t *testing.T, e *Env)
	// Packages are the Debian packages the module may install, which are
	// checked for after removal; the ones its manifest names exactly are
	// checked anyway.
	Packages []string
	// KeepData removes the module keeping its data, and Kept lists the
	// paths that may remain then.
	KeepData bool
	Kept     []string
}

// Lifecycle is the on → use → off → remove test every module passes. The
// module is turned on and installs nothing; it is used, which makes it
// active and installs what the use needs; it is turned off, which must
// work if the module keeps resources while off, and is skipped otherwise;
// and it is removed. Then nothing it installed, wrote or started may be
// left on the server, except the data the test keeps. Modules the module
// needs are registered with deps, or stand-ins of them (StandIn).
func Lifecycle(t *testing.T, mod modules.Module, use Use, deps ...modules.Module) *Env {
	t.Helper()
	return LifecycleWith(t, Options{}, mod, use, deps...)
}

// LifecycleWith is Lifecycle on a panel set up by opts, such as one with
// fakes of what the panel provides itself, as the edge's publishing.
func LifecycleWith(t *testing.T, opts Options, mod modules.Module, use Use, deps ...modules.Module) *Env {
	t.Helper()
	e := New(t, opts, append(deps, mod)...)
	id := mod.Manifest().ID
	var packages []string
	for _, u := range mod.Manifest().Upstream {
		for _, p := range u.Source.Packages {
			if !strings.ContainsAny(p, "*?[") {
				packages = append(packages, p)
			}
		}
	}
	packages = append(packages, use.Packages...)
	if use.Setup != nil {
		use.Setup(t, e)
	}
	before := e.Footprint(t, packages...)

	on := e.TurnOn(t, id)
	e.RequireState(t, id, modules.StateOn)
	for _, eff := range on.Effects {
		if (eff.Type == system.EffectPackage || eff.Type == system.EffectDownload) && !modules.Later(eff) {
			t.Errorf("turning %s on installed %s %s; software is installed the first time something needs it", id, eff.Action, eff.Target)
		}
	}
	if left := Leftovers(before, e.Footprint(t, packages...)); len(left) > 0 {
		t.Errorf("turning %s on changed the server: %v", id, left)
	}
	if use.On != nil {
		use.On(t, e)
	}

	if use.Changes != nil {
		e.MustApply(t, changeset.Request{Title: "Use " + id, Changes: use.Changes(e)})
		e.RequireState(t, id, modules.StateActive)
		if use.Check != nil {
			use.Check(t, e)
		}
	}

	info, err := e.Manager.Info(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if info.Usage.Resources == 0 || info.Suspends {
		e.TurnOff(t, id)
		e.RequireState(t, id, modules.StateOff)
		e.TurnOn(t, id)
		if use.Check != nil && use.Changes != nil {
			e.RequireState(t, id, modules.StateActive)
			e.Settle(t)
			use.Check(t, e)
		}
	}

	e.Remove(t, id, use.KeepData)
	e.RequireState(t, id, modules.StateOff)
	if left := Leftovers(before, e.Footprint(t, packages...), use.Kept...); len(left) > 0 {
		t.Errorf("removing %s left things behind: %v", id, left)
	}
	if !use.KeepData {
		for _, kind := range e.Manager.KindsOf(id) {
			page, err := e.Store.List(context.Background(), store.Query{Kind: kind, IncludeDeleted: true, Limit: 1})
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Items) > 0 {
				t.Errorf("removing %s left %s resources", id, kind)
			}
		}
	}
	return e
}

// Account puts an account in the store, as opening one would, and returns
// it as the scope of the resources a test makes for it. The change pipeline
// refuses to create a resource for an account that doesn't exist.
func (e *Env) Account(t testing.TB) store.Scope {
	t.Helper()
	ctx := context.Background()
	id := store.NewID(account.Kind.Info().Prefix)
	spec := JSON(t, account.AccountSpec{Slug: "a" + strings.ToLower(string(id[len(id)-8:])), Name: "Test account"})
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: account.Kind.Name(), Scope: store.AccountScope(id)}, Spec: spec})
	}); err != nil {
		t.Fatal(err)
	}
	return store.AccountScope(id)
}

// JSON encodes v for a change's spec, failing the test when it can't.
func JSON(t testing.TB, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// AnyRelease writes RELEASE for the version in the paths of a program that a
// module pins a release of, for golden files: a newer release comes by
// itself, and they stay as they are.
func AnyRelease(text []byte, upstream, version string) []byte {
	return bytes.ReplaceAll(text, []byte(modules.RuntimeDir(upstream, version)), []byte(modules.RuntimeDir(upstream, "RELEASE")))
}
