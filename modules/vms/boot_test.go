package vms

import (
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// resync reconciles machines again, as the panel does when it starts and
// every few minutes after.
func (te *testEnv) resync(t *testing.T, ids ...store.ID) {
	t.Helper()
	for _, id := range ids {
		if err := te.Runner.Reconcile(ctx, id, nil); err != nil {
			t.Fatalf("reconciling %s: %v", id, err)
		}
	}
}

func (te *testEnv) recovered(t *testing.T, id store.ID) int {
	t.Helper()
	evs, _, err := te.Events.QueryEvents(ctx, events.Query{Subject: id, Types: []string{EventRecovered}})
	if err != nil {
		t.Fatal(err)
	}
	return len(evs)
}

// After the server restarts, Incus starts the machines that autostart and
// the panel leaves the others stopped, without calling it a recovery; a
// machine that stops by itself while the server runs is started again.
func TestServerRestart(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	first, second, manual := debian("first"), debian("second"), debian("manual")
	first.Autostart = Autostart{Enabled: true, Order: 1}
	second.Autostart = Autostart{Enabled: true, Order: 2, DelaySeconds: 30}
	a, b, m := te.create(t, first), te.create(t, second), te.create(t, manual)
	if in := instance(t, te.Machine, "first"); in.Config["boot.autostart.priority"] != "100" || in.Config["boot.autostart"] != "true" {
		t.Fatalf("config = %v", in.Config)
	}

	te.Machine.Reboot()
	te.resync(t, a.ID, b.ID, m.ID)
	for name, want := range map[string]string{"first": system.StateRunning, "second": system.StateRunning, "manual": system.StateStopped} {
		if in := instance(t, te.Machine, name); in.State != want {
			t.Errorf("%s is %s after the restart, not %s", name, in.State, want)
		}
	}
	if obj := te.machine(t, m.ID); obj.Status.State != string(StateStopped) || obj.Status.Phase != store.PhaseReady {
		t.Errorf("the machine that doesn't autostart = %s %s", obj.Status.State, obj.Status.Phase)
	}
	for _, id := range []store.ID{a.ID, b.ID, m.ID} {
		if n := te.recovered(t, id); n != 0 {
			t.Errorf("%s: %d recoveries after a restart", id, n)
		}
	}

	if err := te.Machine.Backend().Virt.SetInstanceState(ctx, "first", system.StateChange{Action: "stop", Force: true}); err != nil {
		t.Fatal(err)
	}
	te.resync(t, a.ID)
	if in := instance(t, te.Machine, "first"); in.State != system.StateRunning || te.recovered(t, a.ID) != 1 {
		t.Errorf("a machine that stopped by itself = %s, %d recoveries", in.State, te.recovered(t, a.ID))
	}

	te.action(t, m.ID, "start", nil)
	if in := instance(t, te.Machine, "manual"); in.State != system.StateRunning {
		t.Errorf("starting the machine after the restart = %s", in.State)
	}
}

// While the module is off, its machines and Incus are stopped, and Incus
// doesn't start with the server, so no machine autostarts behind the
// panel's back; turning it on again starts Incus, at boot too, and the
// machines that should run.
func TestOffKeepsIncusFromBoot(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	s := debian("auto")
	s.Autostart = Autostart{Enabled: true, Order: 1}
	te.create(t, s)
	units := te.Machine.Backend().Units
	enabled := func() map[string]string {
		out := map[string]string{}
		for _, n := range incusUnits {
			st, err := units.Status(ctx, n)
			if err != nil {
				t.Fatal(err)
			}
			out[n] = st.UnitFileState
		}
		return out
	}
	if got := enabled(); got["incus.service"] != "enabled" || got["incus-startup.service"] != "enabled" {
		t.Fatalf("before = %v", got)
	}
	te.TurnOff(t, "vms")
	if got := enabled(); got["incus.service"] == "enabled" || got["incus.socket"] == "enabled" || got["incus-startup.service"] == "enabled" {
		t.Errorf("while off = %v", got)
	}
	// Its machines stop, and Incus with them.
	if st, _ := units.Status(ctx, "incus.service"); st.Active() {
		t.Errorf("while off, Incus runs: %+v", st)
	}
	// Nothing starts Incus as the server boots, so the machine that
	// autostarts stays stopped.
	te.Machine.Reboot()
	if st, _ := units.Status(ctx, "incus.service"); st.Active() {
		t.Errorf("after a reboot while off, Incus runs: %+v", st)
	}
	te.TurnOn(t, "vms")
	if got := enabled(); got["incus.service"] != "enabled" || got["incus-startup.service"] != "enabled" {
		t.Errorf("on again = %v", got)
	}
	if in := instance(t, te.Machine, "auto"); in.State != system.StateRunning {
		t.Errorf("on again the machine is %s", in.State)
	}
}

// Before the first machine, Incus isn't installed, and the module still
// turns off and on.
func TestOffAndOnBeforeIncus(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	te.TurnOff(t, "vms")
	te.TurnOn(t, "vms")
	if st, err := te.Machine.Backend().Units.Status(ctx, "incus.service"); err != nil || st.LoadState != "not-found" {
		t.Errorf("incus.service = %+v, %v", st, err)
	}
}

// Whoever restarts the server sees which machines stay off after it: those
// that run now and don't start with it.
func TestMachinesARestartLeavesOff(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	left := func() []string {
		t.Helper()
		work, err := underWay{}.UnderWay(ctx, te.Store)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, w := range work {
			out = append(out, w.Title+" "+w.After)
		}
		slices.Sort(out)
		return out
	}
	back, box, off := debian("back"), debian("box"), debian("off")
	box.Type, box.Firmware = TypeContainer, Firmware{}
	back.Autostart.Enabled, off.State = true, StateStopped
	te.create(t, back)
	te.create(t, box)
	te.create(t, off)
	manual := te.create(t, debian("manual"))
	want := []string{
		"The system container box stays off once the server is back, until someone starts it",
		"The virtual machine manual stays off once the server is back, until someone starts it",
	}
	if got := left(); !slices.Equal(got, want) {
		t.Errorf("a restart leaves off %q, want %q", got, want)
	}
	te.action(t, manual.ID, "stop", nil)
	if got := left(); !slices.Equal(got, want[:1]) {
		t.Errorf("with one stopped, a restart leaves off %q, want %q", got, want[:1])
	}
}
