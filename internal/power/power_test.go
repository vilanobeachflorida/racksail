package power_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/power"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// panel is a panel on a simulated server.
type panel struct {
	*modulestest.Env
	t       *testing.T
	service *power.Service
	// facts is what the panel hears of the server, and unread why it hears
	// nothing.
	mu     sync.Mutex
	facts  system.MachineFacts
	unread error
	// stuck keeps the server from starting again.
	stuck error
	// asked are the commands that do something in a few seconds.
	asked []string
	// under is what a module has under way.
	under *capabilitiestest.WorkUnderWay
}

func newPanel(t *testing.T, server sim.Options, work ...capabilities.Work) *panel {
	t.Helper()
	p := &panel{t: t, under: capabilitiestest.NewWorkUnderWay(work...)}
	machine := sim.New(server)
	machine.SetProgram("/usr/bin/systemd-run", func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		p.asked = append(p.asked, cmd.Args[len(cmd.Args)-1])
		return system.Output{}, nil
	})
	p.Env = modulestest.New(t, modulestest.Options{
		Machine: machine, Kinds: []store.Kind{power.Kind},
		Capabilities: map[string][]capabilities.Provision{"storage": {capabilities.UnderWay.Provide(p.under)}},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			p.service = power.New(power.Options{
				Store: svc.Store, Agent: svc.Agent, Jobs: svc.Jobs, Capabilities: svc.Capabilities,
				Facts: func(context.Context) (system.MachineFacts, error) {
					p.mu.Lock()
					defer p.mu.Unlock()
					return p.facts, p.unread
				},
				CanStart: func(context.Context) error { return p.stuck },
				Submit: func(ctx context.Context, req changeset.Request) (*changeset.ChangeSet, error) {
					return svc.Pipeline.Submit(ctx, req)
				},
			})
			return []reconcile.Reconciler{p.service.Reconciler()}
		},
	})
	facts, err := agent.GetFacts.Call(t.Context(), p.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p.facts = facts
	p.boot()
	return p
}

// boot starts the panel's part again, as a start of the server does.
func (p *panel) boot() {
	p.t.Helper()
	if err := p.service.Boot(p.t.Context()); err != nil {
		p.t.Fatal(err)
	}
	p.Settle(p.t)
}

func (p *panel) server() *store.Object[power.ServerSpec, power.ServerStatus] {
	p.t.Helper()
	list, _, err := power.Kind.List(p.t.Context(), p.Store, store.Query{})
	if err != nil || len(list) != 1 {
		p.t.Fatalf("the servers: %+v (%v)", list, err)
	}
	return list[0]
}

func (p *panel) act(action string, preview bool) (*changeset.ChangeSet, error) {
	p.t.Helper()
	return p.Submit(p.t, changeset.Request{DryRun: preview, Changes: []changeset.Change{{Op: changeset.OpAction, Kind: power.Kind.Name(), ID: p.server().ID, Action: action}}})
}

// lines are a preview's effects, as people read them.
func lines(cs *changeset.ChangeSet) []string {
	var out []string
	for _, e := range cs.Effects {
		out = append(out, strings.TrimSpace(e.Action+" "+e.Target+": "+e.Detail))
	}
	return out
}

func TestRestartAndShutDown(t *testing.T) {
	for action, want := range map[string]string{power.ActionRestart: "reboot", power.ActionShutDown: "poweroff"} {
		t.Run(action, func(t *testing.T) {
			p := newPanel(t, sim.Options{})
			cs, err := p.act(action, true)
			if err != nil || len(cs.Effects) != 1 || cs.Effects[0].Action != action || cs.Effects[0].Target != "server" || cs.Risk != store.RiskHigh {
				t.Fatalf("the preview: %+v (%v)", cs, err)
			}
			if len(p.asked) != 0 {
				t.Fatalf("a preview had the server do %v", p.asked)
			}
			if _, err := p.act(action, false); err != nil {
				t.Fatal(err)
			}
			p.Settle(t)
			if !slices.Equal(p.asked, []string{want}) {
				t.Errorf("the server was told to %v, want %s", p.asked, want)
			}
		})
	}
}

// Whoever stops the server sees what that breaks into, and what becomes of
// it.
func TestBreaksInto(t *testing.T) {
	build := capabilities.Work{Title: "Build the parity of the pool media", After: capabilities.WorkGoesOn}
	p := newPanel(t, sim.Options{}, build)
	end := make(chan struct{})
	defer close(end)
	hold := func(ctx context.Context, _ *jobs.Job, _ json.RawMessage, _ jobs.Reporter) (any, error) {
		select {
		case <-end:
		case <-ctx.Done():
		}
		return nil, nil
	}
	start := func(name, title string, resume bool) store.ID {
		t.Helper()
		if err := p.Queue.Handle(jobs.Type{Name: name, Workers: 1, Resume: resume, Run: hold}); err != nil {
			t.Fatal(err)
		}
		job, err := p.Queue.Enqueue(t.Context(), name, nil, jobs.Options{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		for late := time.Now().Add(10 * time.Second); job.State != jobs.StateRunning; {
			if time.Now().After(late) {
				t.Fatalf("%s didn't start: %+v", title, job)
			}
			time.Sleep(time.Millisecond)
			if job, err = p.Queue.Get(t.Context(), job.ID); err != nil {
				t.Fatal(err)
			}
		}
		return job.ID
	}
	start("test.backup", "Back up the server", true)
	start("test.install", "Install an app", false)
	burnIn := start("test.burn_in", "Burn in a disk", true)
	p.under.Set(build, capabilities.Work{Title: "Burn in a disk", After: capabilities.WorkEnds, Job: burnIn})
	for _, action := range []string{power.ActionRestart, power.ActionShutDown} {
		cs, err := p.act(action, true)
		if err != nil {
			t.Fatal(err)
		}
		got := lines(cs)
		for _, want := range []string{
			"interrupt Build the parity of the pool media: goes on by itself once the server is back",
			"interrupt Back up the server: goes on by itself once the server is back",
			"interrupt Install an app: is cut short, and has to be started again",
			"interrupt Burn in a disk: is cut short, and has to be started again",
		} {
			if n := len(slices.DeleteFunc(slices.Clone(got), func(l string) bool { return l != want })); n != 1 {
				t.Errorf("%s: %q is there %d times in %q", action, want, n, got)
			}
		}
		if len(got) != 5 {
			t.Errorf("%s: %q", action, got)
		}
	}
}

// A server that can't start without its USB stick isn't restarted without
// it, though it can be turned off. One whose data has no pool yet forgets
// everything either way, which the preview says.
func TestOnAStick(t *testing.T) {
	p := newPanel(t, sim.Options{Stick: true})
	away := i18n.ErrConflict.New("reason", "the stick is away")
	p.stuck = away
	if _, err := p.act(power.ActionRestart, true); !i18n.ErrConflict.Is(err) {
		t.Errorf("restarting without the stick: %v", err)
	}
	for _, action := range []string{power.ActionShutDown, power.ActionRestart} {
		cs, err := p.act(action, true)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(cs.Effects, func(e system.Effect) bool { return e.Destructive && e.Action == "forget" }) {
			t.Errorf("%s on a server that keeps nothing yet: %q", action, lines(cs))
		}
		p.stuck = nil
	}
	state := modulestest.JSON(t, usb.State{Phase: system.StickReady, Pool: &usb.Pool{Name: "tank"}})
	if err := p.Machine.Backend().Files.WriteFile(t.Context(), system.StickStateFile, state, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	cs, err := p.act(power.ActionShutDown, true)
	if err != nil || len(cs.Effects) != 1 {
		t.Errorf("turning off a server with a data pool: %q (%v)", lines(cs), err)
	}
}

// While packages change nothing is offered that would leave them half done.
func TestPackagesChanging(t *testing.T) {
	p := newPanel(t, sim.Options{})
	p.Machine.SetPackagesChanging(true)
	for _, action := range []string{power.ActionRestart, power.ActionShutDown} {
		if cs, err := p.act(action, true); !agent.ErrPackagesChanging.Is(err) {
			t.Errorf("%s while packages change: %+v (%v)", action, cs, err)
		}
	}
	p.Machine.SetPackagesChanging(false)
	if _, err := p.act(power.ActionRestart, true); err != nil {
		t.Errorf("restarting once they are done: %v", err)
	}
}

// The panel knows when the server started, and hears of it once it was
// restarted. The clock being set right by a few seconds is no restart.
func TestStarted(t *testing.T) {
	p := newPanel(t, sim.Options{})
	first := p.server()
	if d := first.Status.StartedAt.Sub(p.facts.BootTime).Abs(); d > time.Second {
		t.Fatalf("the server started at %s, the panel says %s", p.facts.BootTime, first.Status.StartedAt)
	}
	p.facts.BootTime = p.facts.BootTime.Add(20 * time.Second)
	p.boot()
	if got := p.server().Status.StartedAt; !got.Equal(first.Status.StartedAt) {
		t.Errorf("a clock set right by seconds moved the start from %s to %s", first.Status.StartedAt, got)
	}
	p.facts.BootTime = p.facts.BootTime.Add(5 * time.Hour)
	p.boot()
	if got := p.server(); got.ID != first.ID || got.Status.StartedAt.Sub(p.facts.BootTime).Abs() > time.Second {
		t.Errorf("after a restart at %s: %+v", p.facts.BootTime, got)
	}
}

// The server's resource stays: restarting the server needs it, and its
// certificate authority belongs to it.
func TestTheServerCantBeDeleted(t *testing.T) {
	p := newPanel(t, sim.Options{})
	for _, h := range power.Hooks() {
		if err := p.Hooks.Registry.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	made, _, err := p.Pipeline.List(t.Context(), changeset.ListQuery{Resource: p.server().ID})
	if err != nil || len(made) != 1 {
		t.Fatalf("what made it: %+v (%v)", made, err)
	}
	if _, err := p.Pipeline.Undo(t.Context(), changeset.UndoRequest{Actor: p.Admin, ChangeSet: made[0].ID}); !power.ErrKeep.Is(err) {
		t.Errorf("undoing what made it: %v", err)
	}
	if _, err := p.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: power.Kind.Name(), ID: p.server().ID}}}); !power.ErrKeep.Is(err) {
		t.Errorf("deleting it: %v", err)
	}
	p.server()
}

// A panel that starts before the agent answers has the resource once it does.
func TestTheServerOnceTheAgentAnswers(t *testing.T) {
	p := newPanel(t, sim.Options{})
	again := p.facts
	again.BootTime = again.BootTime.Add(time.Hour)
	p.unread = errors.New("the agent isn't there yet")
	if err := p.service.Boot(t.Context()); err == nil {
		t.Fatal("without the agent, Boot said nothing")
	}
	done := make(chan struct{})
	go func() { p.service.Retry(t.Context(), time.Millisecond); close(done) }()
	time.Sleep(20 * time.Millisecond)
	p.mu.Lock()
	p.facts, p.unread = again, nil
	p.mu.Unlock()
	<-done
	if got := p.server().Status.StartedAt; !got.Equal(again.BootTime.UTC().Truncate(time.Second)) {
		t.Errorf("the server started at %s, not %s", got, again.BootTime)
	}
}
