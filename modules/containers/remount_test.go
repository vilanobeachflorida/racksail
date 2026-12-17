package containers

import (
	"context"
	"maps"
	"path"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// While a pool is mounted another way, the containers with a directory on
// it stop and let go of their pins, and so do those in the network of one,
// which lose it when that one restarts. After, each goes on as it did.
func TestContainersLetGoOfAPool(t *testing.T) {
	e := newEnv(t, newFakes())
	ctx := context.Background()
	b := e.Machine.Backend()
	env := &agent.Env{System: b}
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	pool, disk := path.Join(system.DataDisksDir, "array"), path.Join(system.DataDisksDir, "array.disk1")
	elsewhere := path.Join(system.DataDisksDir, "array2/downloads")
	mkdirAll(t, e, elsewhere)
	for _, name := range []string{"vpn", "torrent", "plex", "old", "other"} {
		dir := path.Join(pool, name)
		in := mounting(docker, name, dir)
		switch name {
		case "torrent":
			dir = elsewhere
			in = mounting(docker, name, dir)
			in.Spec.Network = "container:vpn"
		case "other":
			dir = elsewhere
			in = mounting(docker, name, dir)
		}
		mkdirAll(t, e, dir)
		if _, err := EnsureContainer.Call(ctx, e.Agent, in, agent.CallOptions{}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, verb := range map[string]string{"plex": "pause", "old": "stop"} {
		if _, err := ControlContainer.Call(ctx, e.Agent, ControlInput{Engine: docker, Name: name, Verb: verb}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	states := func() map[string]string {
		list, err := b.Containers.ListContainers(ctx, docker, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, c := range list {
			out[c.Name] = c.State
		}
		return out
	}
	before, pins := states(), e.Machine.Pins()
	if before["plex"] != "paused" || before["old"] != "exited" || before["torrent"] != "running" {
		t.Fatalf("the containers are %v", before)
	}

	if hold, err := holdOn(ctx, env, []string{path.Join(system.DataDisksDir, "arr"), path.Join(system.DataDisksDir, "fast")}); err != nil || hold != nil {
		t.Errorf("containers elsewhere hold on: %+v, %v", hold, err)
	}
	hold, err := holdOn(ctx, env, []string{disk, pool})
	if err != nil || hold == nil {
		t.Fatalf("hold = %+v, %v", hold, err)
	}
	var restarts []string
	for _, eff := range hold.Effects {
		if eff.Type != system.EffectProcess || eff.Action != "restart" {
			t.Errorf("effect %+v", eff)
		}
		restarts = append(restarts, eff.Target)
	}
	slices.Sort(restarts)
	if want := []string{"container plex", "container torrent", "container vpn"}; !slices.Equal(restarts, want) || len(hold.Units) != len(want) {
		t.Errorf("it says %v restart, in the units %v, want %v", restarts, hold.Units, want)
	}
	if err := hold.LetGo(ctx); err != nil {
		t.Fatal(err)
	}
	want := maps.Clone(before)
	want["vpn"], want["torrent"], want["plex"] = "exited", "exited", "exited"
	if got := states(); !maps.Equal(got, want) {
		t.Errorf("after letting go the containers are %v, want %v", got, want)
	}
	for _, name := range []string{"vpn", "plex", "old"} {
		if held := pinsOf(e, name); len(held) != 0 {
			t.Errorf("%s still has %v pinned", name, held)
		}
	}
	if len(pinsOf(e, "torrent")) != 1 || len(pinsOf(e, "other")) != 1 {
		t.Errorf("what is on another pool was let go of: %v", e.Machine.Pins())
	}
	if err := hold.Again(ctx); err != nil {
		t.Fatal(err)
	}
	if got := states(); !maps.Equal(got, before) {
		t.Errorf("then they are %v, and were %v", got, before)
	}
	if got := e.Machine.Pins(); !maps.Equal(got, pins) {
		t.Errorf("pins = %v, want %v", got, pins)
	}
}
