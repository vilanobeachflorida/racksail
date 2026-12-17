package cluster

import (
	"path"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A release of Racksail that installs another Litestream than the one the
// panel installed on the standby restores with the one that is there.
func TestInstalledLitestream(t *testing.T) {
	ctx := t.Context()
	machine := sim.New(sim.Options{Hostname: "web2"})
	files := machine.Backend().Files
	c := agent.NewLocal(machine.Backend(), nil)
	if v, err := InstalledLitestream(ctx, c); err == nil {
		t.Errorf("found Litestream %s where there is none", v)
	}
	releases := path.Dir(LitestreamDir())
	for _, v := range []string{"0.3.13", "0.5.9", "0.5.10"} {
		mkdirs(t, files, releases+"/"+v, system.Owner{})
		write(t, files, releases+"/"+v+"/litestream", "litestream", 0o755, system.Owner{})
	}
	// A release whose directory holds no program doesn't count, nor does
	// what isn't a release.
	mkdirs(t, files, releases+"/0.9.0", system.Owner{})
	mkdirs(t, files, releases+"/latest", system.Owner{})
	write(t, files, releases+"/latest/litestream", "litestream", 0o755, system.Owner{})
	if got, err := InstalledLitestream(ctx, c); err != nil || got != "0.5.10" {
		t.Errorf("with older releases = %q, %v; want the newest", got, err)
	}
	mkdirs(t, files, LitestreamDir(), system.Owner{})
	if got, err := InstalledLitestream(ctx, c); err != nil || got != "0.5.10" {
		t.Errorf("with this release's directory empty = %q, %v; want the newest that has the program", got, err)
	}
	write(t, files, LitestreamBinary(), "litestream", 0o755, system.Owner{})
	if got, err := InstalledLitestream(ctx, c); err != nil || got != litestreamRelease.Version {
		t.Errorf("with this release's = %q, %v; want %s", got, err, litestreamRelease.Version)
	}
}

// Keeping the panel aside never overwrites what an earlier promotion kept,
// and putting it back undoes it; only the command, in the agent's own
// process, may ask for either.
func TestKeepPanelAside(t *testing.T) {
	ctx := t.Context()
	machine := sim.New(sim.Options{Hostname: "web2"})
	files := machine.Backend().Files
	c := agent.NewLocal(machine.Backend(), nil)
	state := system.StateDir
	write(t, files, state+"/state.db", "own", 0o600, system.Owner{})
	write(t, files, state+"/state.db-shm", "own", 0o600, system.Owner{})
	in := PanelStateInput{State: state, Stamp: PromoteStamp(time.Date(2026, 11, 16, 23, 0, 0, 0, time.UTC))}
	if _, err := KeepPanelAside.Call(ctx, c, PanelStateInput{State: state}, agent.CallOptions{}); err == nil {
		t.Error("kept the panel aside without saying when the promotion began")
	}

	write(t, files, state+"/state.db.before-promote-20261116T230000Z", "kept before", 0o600, system.Owner{})
	if _, err := KeepPanelAside.Call(ctx, c, in, agent.CallOptions{}); err == nil {
		t.Error("kept the panel aside over what was kept there before")
	}
	if got := read(t, files, state+"/state.db"); got != "own" {
		t.Errorf("after refusing the database holds %q", got)
	}
	if err := files.Remove(ctx, state+"/state.db.before-promote-20261116T230000Z"); err != nil {
		t.Fatal(err)
	}

	res, err := KeepPanelAside.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || len(res.Moved) != 2 {
		t.Fatalf("keeping the panel aside = %+v, %v", res, err)
	}
	if got := read(t, files, state+"/state.db.before-promote-20261116T230000Z-shm"); got != "own" {
		t.Errorf("what SQLite keeps beside the database, kept aside, holds %q", got)
	}
	write(t, files, state+"/state.db", "restored", 0o600, system.Owner{})
	if _, err := PutPanelBack.Call(ctx, c, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, files, state+"/state.db"); got != "own" {
		t.Errorf("put back, the database holds %q", got)
	}
	if got := read(t, files, state+"/state.db-shm"); got != "own" {
		t.Errorf("put back, what SQLite keeps beside the database holds %q", got)
	}
	// With nothing kept aside, putting back leaves the panel as it is.
	if res, err := PutPanelBack.Call(ctx, c, in, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("putting back again = %+v, %v", res, err)
	}
	if got := read(t, files, state+"/state.db"); got != "own" {
		t.Errorf("put back again, the database holds %q", got)
	}

	// The agent's socket refuses them: the panel that would ask is the
	// one whose database they replace.
	for _, op := range []string{KeepPanelAside.Name(), PutPanelBack.Name(), RestorePanelDatabase.Name(), PlacePanelSecrets.Name()} {
		if def, ok := agent.Lookup(op); !ok || !def.Local() {
			t.Errorf("%s runs over the agent's socket", op)
		}
	}
}
