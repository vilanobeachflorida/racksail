package cluster

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The standby panel's Litestream runs as a service the agent renders
// itself, as the panel's user, from the release installed: asked again
// with the same input the agent leaves it running, with another sync
// interval or another release it starts it again, and it refuses a
// release that isn't installed. The panel can't write the service or
// adjust it.
func TestEnsureLitestream(t *testing.T) {
	ctx := t.Context()
	machine := sim.New(sim.Options{Hostname: "web1"})
	backend := machine.Backend()
	c := agent.NewLocal(backend, nil)
	ensure := func(in LitestreamInput) (agent.Result, error) {
		return EnsureLitestream.Call(ctx, c, in, agent.CallOptions{})
	}
	in := LitestreamInput{Version: litestreamRelease.Version, SyncSeconds: 1}

	if _, err := ensure(in); err == nil || !strings.Contains(err.Error(), "isn't installed") {
		t.Fatalf("without Litestream installed: %v", err)
	}
	if _, err := backend.Units.ReadUnit(ctx, LitestreamUnit); err == nil {
		t.Error("the service was written for a release that isn't installed")
	}
	mkdirs(t, backend.Files, LitestreamDir(), system.Owner{})
	write(t, backend.Files, LitestreamBinary(), "litestream", 0o755, system.Owner{})

	res, err := ensure(in)
	if err != nil || !res.Changed {
		t.Fatalf("running Litestream = %+v, %v", res, err)
	}
	unit, err := backend.Units.ReadUnit(ctx, LitestreamUnit)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := litestreamUnitFile(litestreamRelease.Version); string(unit) != string(want) {
		t.Errorf("the service holds:\n%s", unit)
	}
	if got := read(t, backend.Files, litestreamConfigPath(system.StateDir)); got != string(litestreamConfigFile(panelDatabasePath(), panelReplica(system.StateDir), time.Second)) {
		t.Errorf("the configuration holds:\n%s", got)
	}
	st, err := backend.Units.Status(ctx, LitestreamUnit)
	if err != nil || !st.Active() || st.UnitFileState != "enabled" {
		t.Fatalf("the service = %+v, %v; want it running and enabled", st, err)
	}
	procs, err := backend.Processes.List(ctx)
	procs = slices.DeleteFunc(procs, func(p system.Process) bool { return p.Unit != LitestreamUnit })
	if err != nil || len(procs) != 1 || procs[0].User != panelUser {
		t.Errorf("Litestream's processes = %+v, %v; want one, as the panel's user", procs, err)
	}

	if res, err := ensure(in); err != nil || res.Changed {
		t.Errorf("asked again with the same input = %+v, %v", res, err)
	}
	in.SyncSeconds = 10
	if res, err := ensure(in); err != nil || !res.Changed {
		t.Fatalf("with another sync interval = %+v, %v", res, err)
	}
	if got := read(t, backend.Files, litestreamConfigPath(system.StateDir)); !strings.Contains(got, "sync-interval: 10s") {
		t.Errorf("the configuration after the change holds:\n%s", got)
	}
	now, err := backend.Units.Status(ctx, LitestreamUnit)
	if err != nil || !now.Active() || now.MainPID == st.MainPID {
		t.Errorf("after the change the service = %+v, %v; want it started again", now, err)
	}

	// A new release runs once it is installed beside the one before.
	next := LitestreamInput{Version: "99.0.0", SyncSeconds: 10}
	mkdirs(t, backend.Files, modules.RuntimeDir("litestream", next.Version), system.Owner{})
	write(t, backend.Files, litestreamBinaryOf(next.Version), "litestream", 0o755, system.Owner{})
	if res, err := ensure(next); err != nil || !res.Changed {
		t.Fatalf("with a new release = %+v, %v", res, err)
	}
	if got, _ := backend.Units.ReadUnit(ctx, LitestreamUnit); !strings.Contains(string(got), litestreamBinaryOf(next.Version)) {
		t.Errorf("with a new release the service holds:\n%s", got)
	}
	if after, err := backend.Units.Status(ctx, LitestreamUnit); err != nil || !after.Active() || after.MainPID == now.MainPID {
		t.Errorf("with a new release the service = %+v, %v; want it started again", after, err)
	}
	if _, err := ensure(in); err != nil {
		t.Fatal(err)
	}
	unit, _ = backend.Units.ReadUnit(ctx, LitestreamUnit)

	// The panel can't replace what runs as its user, nor adjust it.
	if _, err := agent.EnsureUnit.Call(ctx, c, agent.EnsureUnitInput{Name: LitestreamUnit, Content: unit}, agent.CallOptions{}); err == nil {
		t.Error("the panel wrote Litestream's service")
	}
	if _, err := agent.EnsureDropIn.Call(ctx, c, agent.DropInInput{Unit: LitestreamUnit, Name: "racksail-limits", Content: []byte("[Service]\nMemoryMax=4G\n")}, agent.CallOptions{}); err == nil {
		t.Error("the panel adjusted Litestream's service with a drop-in")
	}
	if got, _ := backend.Units.ReadUnit(ctx, LitestreamUnit); string(got) != string(unit) {
		t.Errorf("Litestream's service changed to:\n%s", got)
	}
}
