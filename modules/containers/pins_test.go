package containers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// toolsData makes the data of a server container named tools, a directory
// and a file root keeps below the server's apps, with the server's engine
// running as an app has it.
func toolsData(t *testing.T, e *modulestest.Env) (data, conf string) {
	t.Helper()
	ctx := context.Background()
	b := e.Machine.Backend()
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	tools := path.Join(serverAppsDir, "tools")
	data, conf = path.Join(tools, "data"), path.Join(tools, "app.conf")
	for _, dir := range []string{"/srv/racksail", serverAppsDir, tools, data} {
		if err := b.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	if err := b.Files.WriteFile(ctx, conf, []byte("listen 80\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	return data, conf
}

// pinsOf is what the pins of one of the server's Docker containers hold,
// by pin.
func pinsOf(e *modulestest.Env, name string) map[string]string {
	out := map[string]string{}
	for target, src := range e.Machine.Pins() {
		if strings.HasPrefix(target, pinDir(docker, name)+"/") {
			out[target] = src
		}
	}
	return out
}

func sources(mounts []system.ContainerMount) []string {
	out := make([]string, 0, len(mounts))
	for _, m := range mounts {
		out = append(out, m.Source)
	}
	return out
}

func runs(t *testing.T, e *modulestest.Env, name string) bool {
	t.Helper()
	info, err := e.Machine.Backend().Containers.InspectContainer(context.Background(), docker, name)
	if err != nil {
		t.Fatal(err)
	}
	return info.Running()
}

// The server's engine opens a bind mount's source by its path each time
// it starts the container, as root, so its containers mount pins instead:
// what the agent checked, opened without following links and mounted
// below a directory only root enters. What root alone keeps, the engine's
// socket, isn't pinned, and the container sees its directories where they
// are.
func TestServerContainersMountPins(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	b := e.Machine.Backend()
	data, conf := toolsData(t, e)
	// The engine's socket could take the server over, which root allows.
	allowPrivileged(t, e)
	in := mounting(docker, "tools", data)
	in.Spec.Mounts = append(in.Spec.Mounts,
		system.ContainerMount{Type: "bind", Source: conf, Target: "/etc/app.conf", ReadOnly: true},
		system.ContainerMount{Type: "bind", Source: docker.Socket(), Target: "/var/run/docker.sock"},
	)
	if _, err := EnsureContainer.Call(ctx, e.Agent, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	pin0, pin1 := pinTarget(docker, "tools", 0), pinTarget(docker, "tools", 1)
	created, ok := e.Machine.CreatedContainerSpec(docker, "tools")
	if !ok {
		t.Fatal("no container was made")
	}
	if got, want := sources(created.Mounts), []string{pin0, pin1, docker.Socket()}; !slices.Equal(got, want) {
		t.Errorf("the engine was given %v, want %v", got, want)
	}
	if got, want := pinsOf(e, "tools"), map[string]string{pin0: data, pin1: conf}; !maps.Equal(got, want) {
		t.Errorf("pins = %v, want %v", got, want)
	}
	if seen, _ := e.Machine.ContainerSpecOf(docker, "tools"); !slices.Equal(sources(seen.Mounts), []string{data, conf, docker.Socket()}) {
		t.Errorf("the container sees %v", sources(seen.Mounts))
	}
	if !runs(t, e, "tools") {
		t.Error("the container doesn't run")
	}
	for _, c := range []struct {
		rel, target string
		readOnly    bool
	}{{"apps/tools/data", pin0, false}, {"apps/tools/app.conf", pin1, true}} {
		if ok, err := b.Pins.Pinned(ctx, "/srv/racksail", c.rel, c.target, c.readOnly); err != nil || !ok {
			t.Errorf("%s holds %s read-only %v: %v, %v", c.target, c.rel, c.readOnly, ok, err)
		}
	}
	if ok, _ := b.Pins.Pinned(ctx, "/srv/racksail", "apps/tools/data", pin0, true); ok {
		t.Error("the data's pin is read-only")
	}
	// The pins only root enters.
	if info, err := b.Files.Stat(ctx, system.PinsDir); err != nil || info.Perm() != 0o700 || info.UID != 0 {
		t.Errorf("%s = %+v, %v", system.PinsDir, info, err)
	}
	// What the pins hold is kept to pin them again after a boot, and says
	// so in the container's settings.
	raw, err := b.Files.ReadFile(ctx, recordPath(docker, "tools"), 0)
	if err != nil {
		t.Fatal(err)
	}
	var rec pinRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	want := []pinnedMount{{Source: data}, {Source: conf, ReadOnly: true}}
	if !slices.Equal(rec.Mounts, want) {
		t.Errorf("record = %+v, want %+v", rec.Mounts, want)
	}
	if created.Labels[system.LabelPins] != pinsLabel(want) {
		t.Errorf("label = %q", created.Labels[system.LabelPins])
	}
	// The same container again changes nothing.
	if res, err := EnsureContainer.Call(ctx, e.Agent, in, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("ensuring the container again: %+v, %v", res, err)
	}
}

// A pin stays what was checked: a link put in the place of a directory
// since is refused by every start the agent makes, and a directory put
// back is pinned anew.
func TestPinsHoldWhatWasChecked(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	b := e.Machine.Backend()
	data, _ := toolsData(t, e)
	if _, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "tools", data), agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ControlContainer.Call(ctx, e.Agent, ControlInput{Engine: docker, Name: "tools", Verb: "stop"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.RemoveAll(ctx, data); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Symlink(ctx, "/etc", data); err != nil {
		t.Fatal(err)
	}
	for what, start := range map[string]func() error{
		"starting it": func() error {
			_, err := ControlContainer.Call(ctx, e.Agent, ControlInput{Engine: docker, Name: "tools", Verb: "start"}, agent.CallOptions{})
			return err
		},
		"restarting it": func() error {
			_, err := ControlContainer.Call(ctx, e.Agent, ControlInput{Engine: docker, Name: "tools", Verb: "restart"}, agent.CallOptions{})
			return err
		},
		"starting the app's containers": func() error {
			_, err := StartContainers.Call(ctx, e.Agent, StartInput{Engine: docker, Names: []string{"tools"}}, agent.CallOptions{})
			return err
		},
		"ensuring it": func() error {
			_, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "tools", data), agent.CallOptions{})
			return err
		},
	} {
		if err := start(); !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), "symbolic link") {
			t.Errorf("%s with a link in place: %v", what, err)
		}
		if runs(t, e, "tools") {
			t.Fatalf("%s started the container with a link in place", what)
		}
	}
	// The pin wasn't changed to what the link names.
	if got := pinsOf(e, "tools"); len(got) != 1 {
		t.Errorf("pins = %v", got)
	}

	if err := b.Files.Remove(ctx, data); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Mkdir(ctx, data, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.Pins.Pinned(ctx, "/srv/racksail", "apps/tools/data", pinTarget(docker, "tools", 0), false); err != nil || ok {
		t.Errorf("the pin holds the new directory before it was pinned: %v, %v", ok, err)
	}
	if _, err := ControlContainer.Call(ctx, e.Agent, ControlInput{Engine: docker, Name: "tools", Verb: "start"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.Pins.Pinned(ctx, "/srv/racksail", "apps/tools/data", pinTarget(docker, "tools", 0), false); err != nil || !ok {
		t.Errorf("the directory put back isn't pinned: %v, %v", ok, err)
	}
	if !runs(t, e, "tools") {
		t.Error("the container doesn't run")
	}
}

// A boot empties the pins with the rest of /run. The agent, which starts
// before the engines, pins them again from what it kept, so the containers
// the engines' restart policies start find their mounts; an engine that
// started first can't start them, rather than mount what the paths name.
func TestPinsComeBackAfterABoot(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	data, _ := toolsData(t, e)
	in := mounting(docker, "tools", data)
	in.Spec.Restart = "unless-stopped"
	if _, err := EnsureContainer.Call(ctx, e.Agent, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}

	e.Machine.Reboot()
	if got := pinsOf(e, "tools"); len(got) != 0 {
		t.Fatalf("pins after a boot = %v", got)
	}
	if runs(t, e, "tools") {
		t.Fatal("the engine started the container with no pin to mount")
	}
	boot := func() {
		t.Helper()
		rt := agent.NewRuntime(e.Machine.Backend(), agent.RuntimeOptions{Log: slog.New(slog.DiscardHandler)})
		if err := rt.Start(ctx); err != nil {
			t.Fatal(err)
		}
	}
	boot()
	if got := pinsOf(e, "tools"); got[pinTarget(docker, "tools", 0)] != data {
		t.Errorf("pins once the agent started = %v", got)
	}
	if _, err := ControlContainer.Call(ctx, e.Agent, ControlInput{Engine: docker, Name: "tools", Verb: "start"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}

	// In the order the units start: the agent, then the engine.
	e.Machine.Reboot()
	boot()
	if !runs(t, e, "tools") {
		t.Error("the engine didn't start the container after the agent pinned its mounts")
	}

	// A link put in the place of the directory while the server was down
	// is pinned by nothing, so the engine can't start the container.
	if _, err := ControlContainer.Call(ctx, e.Agent, ControlInput{Engine: docker, Name: "tools", Verb: "stop"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.Machine.Backend().Containers.UpdateRestart(ctx, docker, "tools", "always", 0); err != nil {
		t.Fatal(err)
	}
	e.Machine.Reboot()
	b := e.Machine.Backend()
	if err := b.Files.RemoveAll(ctx, data); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Symlink(ctx, "/etc", data); err != nil {
		t.Fatal(err)
	}
	boot()
	if got := pinsOf(e, "tools"); len(got) != 0 {
		t.Errorf("a link was pinned: %v", got)
	}
	if runs(t, e, "tools") {
		t.Error("the engine started the container with a link in place")
	}
}

// Removing a container takes its pins away, and removing what an engine
// kept takes away those of all its containers, with what the agent kept to
// pin them again.
func TestRemovedContainersLeaveNoPins(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	b := e.Machine.Backend()
	data, conf := toolsData(t, e)
	gone := func(what, name string) {
		t.Helper()
		if got := pinsOf(e, name); len(got) != 0 {
			t.Errorf("%s: pins left = %v", what, got)
		}
		if _, err := b.Files.Stat(ctx, pinDir(docker, name)); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s: %s is there: %v", what, pinDir(docker, name), err)
		}
		if _, err := b.Files.Stat(ctx, recordPath(docker, name)); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s: the record is there: %v", what, err)
		}
	}
	if _, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "tools", data), agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err := RemoveContainer.Call(ctx, e.Agent, ContainerInput{Engine: docker, Name: "tools"}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("removing the container: %+v, %v", res, err)
	}
	gone("removing the container", "tools")

	// Pins a container removed some other way left go when it is asked
	// to be removed.
	if _, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "tools", data), agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Containers.RemoveContainer(ctx, docker, "tools"); err != nil {
		t.Fatal(err)
	}
	if res, err := RemoveContainer.Call(ctx, e.Agent, ContainerInput{Engine: docker, Name: "tools"}, agent.CallOptions{}); err != nil || res.Changed {
		t.Fatalf("removing the container that is gone: %+v, %v", res, err)
	}
	gone("removing the container that is gone", "tools")

	// A container made again with nothing to pin keeps no record.
	if _, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "tools", data), agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	plain := mounting(docker, "tools", data)
	plain.Spec.Mounts = nil
	if _, err := EnsureContainer.Call(ctx, e.Agent, plain, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	gone("making the container again without binds", "tools")

	for _, c := range []struct{ name, src string }{{"tools", data}, {"conf", conf}} {
		if _, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, c.name, c.src), agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := StopEngine.Call(ctx, e.Agent, EngineInput{Engine: docker}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// A stopped engine keeps its containers, and their pins.
	if got := pinsOf(e, "conf"); len(got) != 1 {
		t.Errorf("pins of a stopped engine's container = %v", got)
	}
	if _, err := RemoveEngine.Call(ctx, e.Agent, EngineInput{Engine: docker}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tools", "conf"} {
		gone("removing what the engine kept", name)
	}
	if _, err := b.Files.Stat(ctx, path.Join(pinRecords, system.RuntimeDocker)); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the engine's records are there: %v", err)
	}
}

// A container made before its mounts were pinned mounts them by path, so
// it is made again, mounting pins, the next time it is ensured.
func TestContainersMadeBeforePinsAreMadeAgain(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	b := e.Machine.Backend()
	data, _ := toolsData(t, e)
	img, err := b.Containers.PullImage(ctx, docker, "nginx:1.27", nil)
	if err != nil {
		t.Fatal(err)
	}
	old := mounting(docker, "tools", data).Spec
	old.Labels = map[string]string{system.LabelConfig: old.Hash() + "-" + shortID(img.ID)}
	if _, err := b.Containers.CreateContainer(ctx, docker, old); err != nil {
		t.Fatal(err)
	}
	if err := b.Containers.StartContainer(ctx, docker, "tools"); err != nil {
		t.Fatal(err)
	}
	res, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "tools", data), agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Effects, func(ef system.Effect) bool { return ef.Action == "recreate" }) {
		t.Errorf("effects = %+v, want the container made again", res.Effects)
	}
	created, _ := e.Machine.CreatedContainerSpec(docker, "tools")
	if got, want := sources(created.Mounts), []string{pinTarget(docker, "tools", 0)}; !slices.Equal(got, want) {
		t.Errorf("the engine was given %v, want %v", got, want)
	}
	if !runs(t, e, "tools") {
		t.Error("the container made again doesn't run")
	}
}

// Only bind mounts of the server's engines are pinned, and of those not
// what root alone keeps; an account's engine runs as its user, who could
// reach what a link names anyway.
func TestPinPlan(t *testing.T) {
	data := system.ContainerMount{Type: "bind", Source: "/srv/racksail/apps/tools/data", Target: "/data"}
	disk := system.ContainerMount{Type: "bind", Source: "/mnt/racksail/disk1/media", Target: "/media", ReadOnly: true}
	socket := system.ContainerMount{Type: "bind", Source: docker.Socket(), Target: "/var/run/docker.sock"}
	zone := system.ContainerMount{Type: "bind", Source: "/etc/localtime", Target: "/etc/localtime", ReadOnly: true}
	volume := system.ContainerMount{Type: "volume", Source: "cache", Target: "/cache"}
	out, held := pinPlan(docker, "tools", []system.ContainerMount{socket, data, volume, zone, disk})
	if got, want := sources(out), []string{docker.Socket(), pinTarget(docker, "tools", 0), "cache", "/etc/localtime", pinTarget(docker, "tools", 1)}; !slices.Equal(got, want) {
		t.Errorf("mounts = %v, want %v", got, want)
	}
	if want := []pinnedMount{{Source: data.Source}, {Source: disk.Source, ReadOnly: true}}; !slices.Equal(held, want) {
		t.Errorf("held = %+v, want %+v", held, want)
	}
	if out[1].Target != "/data" || !out[4].ReadOnly {
		t.Errorf("mounts = %+v", out)
	}
	podman := system.EngineRef{Runtime: system.RuntimePodman}
	if _, held := pinPlan(podman, "tools", []system.ContainerMount{data}); len(held) != 1 || pinTarget(podman, "tools", 0) != system.PinsDir+"/podman/tools/0" {
		t.Errorf("the server's Podman holds %+v", held)
	}
	acme := system.EngineRef{Runtime: system.RuntimePodman, User: "acme", UID: 20001}
	own := system.ContainerMount{Type: "bind", Source: system.AccountDir("acme") + "/apps/notes/data", Target: "/data"}
	if out, held := pinPlan(acme, "notes", []system.ContainerMount{own}); len(held) != 0 || out[0].Source != own.Source {
		t.Errorf("an account's engine is given %+v, holding %+v", out, held)
	}
}
