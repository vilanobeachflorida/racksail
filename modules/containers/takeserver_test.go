package containers

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// allowPrivileged is root on the server allowing its engines containers
// that could take it over.
func allowPrivileged(t *testing.T, e *modulestest.Env) {
	t.Helper()
	ctx := context.Background()
	files := e.Machine.Backend().Files
	if err := files.Mkdir(ctx, system.AgentStateDir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, system.PrivilegedContainersMarker, nil, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
}

// The server's engines run as root, so a container of theirs that runs
// privileged, gets the engine's socket, a capability such as SYS_ADMIN or
// the server's input devices could take the server over. Accepting the
// warning in the panel isn't enough for one: root on the server must have
// allowed such containers, which the panel can't do for itself. The panel
// says so before anything runs, and the agent refuses one whoever asks, in
// a preview too.
func TestContainersThatCouldTakeTheServerNeedRoot(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()

	// The server's network isn't one of them: its warning is enough. Nor
	// are devices such as a Zigbee stick.
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "pihole", Image: "pihole/pihole", Network: AppNetwork{Mode: NetworkHost}, AcceptRisks: []string{RiskHostNetwork},
	}, nil)
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "zigbee", Image: "koenkk/zigbee2mqtt", Devices: []string{"/dev/ttyACM0", "/dev/serial/by-id/usb-zigbee-if00"},
	}, nil)
	risky := []changeset.Change{
		{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
			Name: "tool", Image: "alpine", Command: []string{"sleep", "infinity"}, Privileged: true, AcceptRisks: []string{RiskPrivileged},
		})},
		{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
			Name: "fuse", Image: "alpine", CapAdd: []string{"SYS_ADMIN"}, AcceptRisks: []string{RiskPrivileged},
		})},
		{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
			Name: "portainer", Image: "portainer/portainer-ce", DockerSocket: true, AcceptRisks: []string{RiskDockerSocket},
		})},
		{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
			Name: "kiosk", Image: "alpine", Devices: []string{"/dev/dri", "/dev/input/event0"},
		})},
		{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: store.ServerScope(), Spec: spec(t, StackSpec{
			Name: "games", Compose: "services:\n  games:\n    image: alpine\n    devices: [/dev/uinput]\n",
		})},
		{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: store.ServerScope(), Spec: spec(t, StackSpec{
			Name: "agent", AcceptRisks: []string{RiskDockerSocket},
			Compose: "services:\n  agent:\n    image: portainer/agent\n    volumes: [/var/run/docker.sock:/var/run/docker.sock]\n",
		})},
	}
	for _, ch := range risky {
		if err := refusal(t, e, ch); !has(err, agent.ErrTakesServer) {
			t.Errorf("%s without root's leave: %v", ch.Spec, err)
		}
	}

	// A panel that was broken into could skip its own checks; the agent
	// still refuses, and makes nothing.
	for _, in := range []EnsureContainerInput{
		{Engine: docker, Name: "root1", Running: true, Spec: system.ContainerSpec{Name: "root1", Image: "nginx:1.27", Network: "none", Privileged: true, Command: []string{"sh", "-c", "id"}}},
		{Engine: docker, Name: "root2", Running: true, Spec: system.ContainerSpec{Name: "root2", Image: "nginx:1.27", Network: "none", CapAdd: []string{"cap_sys_module"}}},
		{Engine: docker, Name: "root3", Running: true, Spec: system.ContainerSpec{Name: "root3", Image: "nginx:1.27", Network: "none",
			Mounts: []system.ContainerMount{{Type: "bind", Source: system.DockerSocket, Target: "/var/run/docker.sock"}}}},
		{Engine: docker, Name: "root4", Running: true, Spec: system.ContainerSpec{Name: "root4", Image: "nginx:1.27", Network: "none", Devices: []string{"/dev/hidraw0"}}},
	} {
		for _, check := range []bool{true, false} {
			if _, err := EnsureContainer.Call(ctx, e.Agent, in, agent.CallOptions{Check: check}); !agent.ErrTakesServer.Is(err) {
				t.Errorf("%s, check %v: %v", in.Name, check, err)
			}
		}
		if _, ok := e.Machine.ContainerState(docker, in.Name); ok {
			t.Errorf("%s was made", in.Name)
		}
	}

	// Once root allowed them, accepting the warning is what they take.
	allowPrivileged(t, e)
	e.MustApply(t, changeset.Request{Changes: risky})
	if c, ok := e.Machine.ContainerSpecOf(docker, "tool"); !ok || !c.Privileged {
		t.Errorf("the privileged app: %+v", c)
	}
	if c, ok := e.Machine.ContainerSpecOf(docker, "kiosk"); !ok || !slices.Contains(c.Devices, "/dev/input/event0") {
		t.Errorf("the app with the server's keyboard: %+v", c)
	}
	if _, err := EnsureContainer.Call(ctx, e.Agent, EnsureContainerInput{Engine: docker, Name: "root2", Running: true,
		Spec: system.ContainerSpec{Name: "root2", Image: "nginx:1.27", Network: "none", CapAdd: []string{"cap_sys_module"}}}, agent.CallOptions{}); err != nil {
		t.Errorf("with root's leave: %v", err)
	}
}
