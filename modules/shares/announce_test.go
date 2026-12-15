package shares

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// wsddDir is where wsdd's release is unpacked, and avahiPackage what Debian
// calls Avahi's daemon: what the tests make fail.
var wsddDir = modules.RuntimeDir(upstreamWSDD, wsddRelease.Version)

const avahiPackage = "avahi-daemon"

var errNoNetwork = errors.New("the network is unreachable")

// announceNow has the announcers that failed tried again at the next
// reconcile, as they are once announceAgain has passed.
func (te *testEnv) announceNow(t *testing.T, shares ...store.ID) {
	t.Helper()
	te.m.mu.Lock()
	clear(te.m.unannounced)
	te.m.mu.Unlock()
	for _, id := range shares {
		if err := te.Runner.Reconcile(context.Background(), id, nil); err != nil {
			t.Fatal(err)
		}
	}
	te.Settle(t)
}

// People reach a share without anything announcing the server, so a share
// works when wsdd or Avahi can't be set up: it says it works in part and
// why, the other announcer runs all the same, and the next reconcile that
// manages makes the share ready.
func TestShareWorksUnannounced(t *testing.T) {
	for _, tt := range []struct {
		name     string
		to       string
		op, what string
		runs     string
		waits    string
	}{
		{"wsdd can't be downloaded", toWindows, "packages.install_archive", wsddDir, avahiUnit, wsddUnit},
		{"Python can't be installed", toWindows, "packages.install", pythonPackage, avahiUnit, wsddUnit},
		{"wsdd doesn't start", toWindows, "units.start", wsddUnit, avahiUnit, wsddUnit},
		{"Avahi can't be installed", toMacs, "packages.install", avahiPackage, wsddUnit, avahiUnit},
	} {
		t.Run(tt.name, func(t *testing.T) {
			te := newEnv(t)
			docs, alice := store.NewID("share"), store.NewID("shuser")
			te.Machine.FailNext(tt.op, tt.what, errNoNetwork)
			te.apply(t, "Share Docs",
				create(t, User.Name(), alice, store.ServerScope(), UserSpec{Name: "alice"}, map[string]string{"password": "correct horse"}),
				create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", Protocols: Protocols{SMB: true},
					Access: []Grant{{User: alice, Access: AccessWrite}}}, nil))
			te.makeVolumes(t, docs)

			s := te.share(t, docs)
			reason, _ := s.Status.Params["reason"].(map[string]any)
			if s.Status.Phase != store.PhaseDegraded || s.Status.Code != ErrNotAnnounced.Code || s.Status.Params["to"] != tt.to ||
				!strings.Contains(s.Status.Message, errNoNetwork.Error()) || reason["code"] != "agent.operation_failed" {
				t.Errorf("the share is %s, %s %v: %s", s.Status.Phase, s.Status.Code, s.Status.Params, s.Status.Message)
			}
			if !te.active(t, smbdUnit) || !strings.Contains(te.read(t, sambaConfFile), "[Docs]") || s.Status.SMB == "" || s.Status.Path == "" {
				t.Errorf("the share isn't served: %+v", s.Status)
			}
			if !te.active(t, tt.runs) || te.active(t, tt.waits) {
				t.Errorf("%s runs %v, %s runs %v", tt.runs, te.active(t, tt.runs), tt.waits, te.active(t, tt.waits))
			}

			te.announceNow(t, docs)
			if s := te.share(t, docs); s.Status.Phase != store.PhaseReady || s.Status.Message != "" || s.Status.Code != "" || !te.active(t, tt.waits) {
				t.Errorf("once it can be announced the share is %s: %s; %s runs %v", s.Status.Phase, s.Status.Message, tt.waits, te.active(t, tt.waits))
			}
		})
	}
}

// With neither announced the share says so once, and an announcer that
// failed a moment ago isn't tried again for each of the other shares, which
// would wait for a download that doesn't come as often as there are shares.
func TestUnannouncedIsTriedOnce(t *testing.T) {
	te := newEnv(t)
	te.Machine.FailNext("packages.install_archive", wsddDir, errNoNetwork)
	te.Machine.FailNext("packages.install", avahiPackage, errNoNetwork)
	docs, films := store.NewID("share"), store.NewID("share")
	te.apply(t, "Share Docs and Films",
		create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", Protocols: Protocols{SMB: true}}, nil),
		create(t, Share.Name(), films, store.ServerScope(), ShareSpec{Name: "Films", Protocols: Protocols{SMB: true}}, nil))
	te.makeVolumes(t, docs, films)
	for _, id := range []store.ID{docs, films} {
		s := te.share(t, id)
		if s.Status.Phase != store.PhaseDegraded || s.Status.Code != ErrAnnouncedToNobody.Code || strings.Count(s.Status.Message, errNoNetwork.Error()) != 2 {
			t.Errorf("%s is %s %v: %s", s.Spec.Name, s.Status.Phase, s.Status.Params, s.Status.Message)
		}
	}
	if te.active(t, avahiUnit) || te.active(t, wsddUnit) {
		t.Error("an announcer was tried again within the same pass over the shares")
	}
	te.announceNow(t, docs, films)
	for _, id := range []store.ID{docs, films} {
		if s := te.share(t, id); s.Status.Phase != store.PhaseReady {
			t.Errorf("%s is %s: %s", s.Spec.Name, s.Status.Phase, s.Status.Message)
		}
	}
}

// A share the server isn't announced for is looked after like any other:
// its scheduled snapshots are taken, and its use is measured.
func TestHousekeepingUnannounced(t *testing.T) {
	te := newEnv(t)
	docs := store.NewID("share")
	te.Machine.FailNext("packages.install_archive", wsddDir, errNoNetwork)
	te.apply(t, "Share Docs", create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", Protocols: Protocols{SMB: true},
		Snapshots: Snapshots{Enabled: true, Keep: 2}}, nil))
	te.makeVolumes(t, docs)
	if s := te.share(t, docs); s.Status.Phase != store.PhaseDegraded {
		t.Fatalf("the share is %s: %s", s.Status.Phase, s.Status.Message)
	}
	if err := te.m.housekeepOnce(context.Background(), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	s := te.share(t, docs)
	if len(s.Status.Snapshots) != 1 || s.Status.SnapshotError != "" || s.Status.MeasuredAt.IsZero() {
		t.Errorf("after the housekeeping the share has %+v", s.Status)
	}
	if s.Status.Phase != store.PhaseDegraded || s.Status.Code != ErrNotAnnounced.Code {
		t.Errorf("the housekeeping made the share %s: %s", s.Status.Phase, s.Status.Message)
	}
}

// A share only reached another way says nothing of the announcements, which
// are about SMB, and neither does one whose volume isn't there yet.
func TestUnannouncedIsAboutSMB(t *testing.T) {
	te := newEnv(t)
	te.Machine.FailNext("packages.install_archive", wsddDir, errNoNetwork)
	docs, films := store.NewID("share"), store.NewID("share")
	te.apply(t, "Share Docs and Films",
		create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", Protocols: Protocols{SMB: true}}, nil),
		create(t, Share.Name(), films, store.ServerScope(), ShareSpec{Name: "Films", Protocols: Protocols{NFS: true},
			NFS: NFSSettings{Clients: []NFSClient{{Network: "192.168.1.0/24"}}}}, nil))
	if s := te.share(t, docs); s.Status.Phase != store.PhasePending {
		t.Errorf("without its volume Docs is %s: %s", s.Status.Phase, s.Status.Message)
	}
	te.makeVolumes(t, docs, films)
	if s := te.share(t, docs); s.Status.Phase != store.PhaseDegraded {
		t.Errorf("Docs is %s: %s", s.Status.Phase, s.Status.Message)
	}
	if s := te.share(t, films); s.Status.Phase != store.PhaseReady {
		t.Errorf("Films, reached over NFS alone, is %s: %s", s.Status.Phase, s.Status.Message)
	}
}

// What every share needs comes first in a plan and what announces the
// server last, where Apply finds it: the preview lists both.
func TestAnnouncingIsPlannedLast(t *testing.T) {
	te := newEnv(t)
	docs := store.NewID("share")
	cs, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{
		create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", Protocols: Protocols{SMB: true}}, nil)}})
	if err != nil {
		t.Fatal(err)
	}
	var installs []string
	for _, e := range cs.Effects {
		if e.Action == "install" || e.Action == "download" {
			installs = append(installs, e.Target)
		}
	}
	for _, want := range []string{"samba", avahiPackage, "wsdd " + wsddRelease.Version, pythonPackage} {
		if !slices.Contains(installs, want) {
			t.Errorf("the preview doesn't say it installs %s: %v", want, installs)
		}
	}

	steps := []agent.Step{ApplySamba.Step(SambaConfigInput{}), RemoveExport.Step(ShareRef{Share: string(docs)})}
	macs := []agent.Step{ClaimAvahi.Step(agent.Empty{}), ApplyBonjour.Step(BonjourInput{})}
	windows := []agent.Step{InstallWSDD.Step(agent.Empty{}), ApplyWSDD.Step(WSDDInput{Workgroup: "HOME"})}
	ops := func(steps []agent.Step) []string {
		var out []string
		for _, s := range steps {
			out = append(out, s.Op)
		}
		return out
	}
	for _, tt := range []struct {
		plan []agent.Step
		to   []string
	}{
		{steps, nil},
		{slices.Concat(steps, macs), []string{toMacs}},
		{slices.Concat(steps, windows), []string{toWindows}},
		{slices.Concat(steps, macs, windows), []string{toMacs, toWindows}},
	} {
		rest, announcers := cutAnnouncers(tt.plan)
		if !slices.Equal(ops(rest), ops(steps)) {
			t.Errorf("the share's own steps = %v", ops(rest))
		}
		var to []string
		for _, a := range announcers {
			to = append(to, a.to)
			if want := map[string][]agent.Step{toMacs: macs, toWindows: windows}[a.to]; !slices.Equal(ops(a.steps), ops(want)) {
				t.Errorf("what announces to %s = %v", a.to, ops(a.steps))
			}
		}
		if !slices.Equal(to, tt.to) {
			t.Errorf("the announcers = %v, want %v", to, tt.to)
		}
	}
}

// executorFunc runs steps with a function.
type executorFunc func(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error)

func (f executorFunc) Run(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error) {
	return f(ctx, steps)
}

// A share whose agent goes out of reach while it is announced failed, as
// its reconcile did, though everything before that was applied.
func TestAgentLeavesWhileAnnouncing(t *testing.T) {
	te := newEnv(t)
	docs := store.NewID("share")
	te.apply(t, "Share Docs", create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", Protocols: Protocols{SMB: true}}, nil))
	te.makeVolumes(t, docs)
	te.setSettings(t, map[string]any{"wsDiscovery": false})
	te.announceNow(t, docs)
	te.setSettings(t, map[string]any{"wsDiscovery": true})
	te.Machine.FailNext("units.start", wsddUnit, agent.ErrUnreachable.New("reason", "it restarts"))
	if err := te.Runner.Reconcile(context.Background(), docs, nil); !agent.ErrUnreachable.Is(err) {
		t.Fatalf("the reconcile ended with %v", err)
	}
	if s := te.share(t, docs); s.Status.Phase != store.PhaseFailed || s.Status.Code != agent.ErrUnreachable.Code {
		t.Errorf("the share is %s: %s", s.Status.Phase, s.Status.Message)
	}
	te.announceNow(t, docs)
	if s := te.share(t, docs); s.Status.Phase != store.PhaseReady || !te.active(t, wsddUnit) {
		t.Errorf("once the agent is back the share is %s: %s", s.Status.Phase, s.Status.Message)
	}
}

// A reconcile that is stopped, or whose agent is out of reach, says nothing
// about the announcers: it fails, to be tried again, rather than call the
// share announced or not.
func TestAnnounceStops(t *testing.T) {
	macs := []announcer{{to: toMacs, steps: []agent.Step{ClaimAvahi.Step(agent.Empty{})}}}
	m := New()
	calls := 0
	var ex reconcile.Executor = executorFunc(func(context.Context, []agent.Step) ([]agent.StepResult, error) {
		calls++
		return nil, agent.ErrUnreachable.New("reason", "it restarts")
	})
	if why, err := m.announce(context.Background(), macs, ex); !agent.ErrUnreachable.Is(err) || why != nil {
		t.Errorf("with the agent out of reach = %v, %v", why, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ex = executorFunc(func(ctx context.Context, _ []agent.Step) ([]agent.StepResult, error) {
		calls++
		return nil, ctx.Err()
	})
	if why, err := m.announce(ctx, macs, ex); !errors.Is(err, context.Canceled) || why != nil {
		t.Errorf("stopped = %v, %v", why, err)
	}
	if len(m.unannounced) != 0 || calls != 2 {
		t.Errorf("after %d tries the module holds %v against the announcers", calls, m.unannounced)
	}
	// A failure is remembered until announceAgain has passed.
	ex = executorFunc(func(context.Context, []agent.Step) ([]agent.StepResult, error) {
		calls++
		return nil, errNoNetwork
	})
	for range 3 {
		if why, err := m.announce(context.Background(), macs, ex); err != nil || len(why) != 1 || why[toMacs] == nil {
			t.Errorf("failing = %v, %v", why, err)
		}
	}
	if calls != 3 {
		t.Errorf("a failing announcer was tried %d times in a row", calls-2)
	}
	m.unannounced[toMacs] = failedAnnouncer{at: time.Now().Add(-announceAgain), err: errNoNetwork}
	ex = executorFunc(func(context.Context, []agent.Step) ([]agent.StepResult, error) { return nil, nil })
	if why, err := m.announce(context.Background(), macs, ex); err != nil || len(why) != 0 || len(m.unannounced) != 0 {
		t.Errorf("once it works = %v, %v, and the module holds %v", why, err, m.unannounced)
	}
}

// The module turns on again while the server can't be announced, as it
// does when it can.
func TestTurningOnUnannounced(t *testing.T) {
	te := newEnv(t)
	docs := store.NewID("share")
	te.Machine.FailNext("packages.install_archive", wsddDir, errNoNetwork)
	te.Machine.FailNext("packages.install", avahiPackage, errNoNetwork)
	te.apply(t, "Share Docs", create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", Protocols: Protocols{SMB: true}}, nil))
	te.makeVolumes(t, docs)
	te.TurnOff(t, moduleID)
	te.TurnOn(t, moduleID)
	te.RequireState(t, moduleID, modules.StateActive)
	if !te.active(t, smbdUnit) {
		t.Error("Samba doesn't run again")
	}
}
