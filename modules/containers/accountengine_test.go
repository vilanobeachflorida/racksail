package containers

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An account owns the runtime directory its Podman listens in, so it can
// put a link to the server's engine's socket in the place of its own. Its
// engine then doesn't answer at all, rather than the server's, which runs
// as root, answering for it.
func TestAccountsEnginesAreTheirOwn(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	b := e.Machine.Backend()
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	scope := accountOnServer(t, e, 20001)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	slug := acct.Spec.Slug
	create(t, e, AppKind.Name(), scope, AppSpec{Name: "notes", Image: "ghcr.io/example/notes:2"}, nil)
	named := system.EngineRef{Runtime: system.RuntimePodman, User: slug}
	socket := system.EngineRef{Runtime: system.RuntimePodman, User: slug, UID: 20001}.Socket()
	if err := b.Files.Remove(ctx, socket); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Symlink(ctx, docker.Socket(), socket); err != nil {
		t.Fatal(err)
	}
	web, _ := e.Machine.ContainerState(docker, "web")

	if out, err := EngineInfo.Call(ctx, e.Agent, EngineInput{Engine: named}, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("the account's engine: %+v, %v", out, err)
	}
	if _, err := ControlContainer.Call(ctx, e.Agent, ControlInput{Engine: named, Name: "web", Verb: "restart"}, agent.CallOptions{}); err == nil {
		t.Error("the server's container was restarted through the account's engine")
	}
	tool := EnsureContainerInput{Engine: named, Name: "tool", Running: true, Spec: system.ContainerSpec{Name: "tool", Image: "alpine:3.20", Network: "none"}}
	if _, err := EnsureContainer.Call(ctx, e.Agent, tool, agent.CallOptions{}); err == nil {
		t.Error("a container was made through the account's engine")
	}
	if _, ok := e.Machine.ContainerState(docker, "tool"); ok {
		t.Error("the account's container is in the server's engine")
	}
	local := agent.NewLocal(b, nil)
	if s, err := local.ExecContainer(ctx, agent.ExecContainerInput{Engine: named, Name: "web", Command: []string{"sh"}}); err == nil {
		s.Close()
		t.Error("a shell opened in the server's container through the account's engine")
	}
	none := func(system.LogLine) error { return nil }
	follow, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := local.FollowContainerLogs(follow, agent.FollowContainerLogsInput{Engine: named, Name: "web"}, none); err == nil {
		t.Error("the server's container's output was followed through the account's engine")
	}
	if now, _ := e.Machine.ContainerState(docker, "web"); now.State != web.State || now.StartedAt != web.StartedAt {
		t.Errorf("the server's container went from %+v to %+v", web, now)
	}

	// Its Podman still stops when it is told to, as when the module is
	// turned off, with its user's systemd.
	if res, err := StopEngine.Call(ctx, e.Agent, EngineInput{Engine: named}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Errorf("stopping the account's engine: %+v, %v", res, err)
	}
	if _, err := b.Files.Stat(ctx, path.Dir(path.Dir(socket))); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the account's runtime directory stayed: %v", err)
	}
	if now, _ := e.Machine.ContainerState(docker, "web"); now.State != web.State {
		t.Errorf("the server's container went from %+v to %+v", web, now)
	}

	// Root's own runtime directory is no account's engine, nor is root's
	// Podman, the server's, one to remove.
	root := system.EngineRef{Runtime: system.RuntimePodman, User: "root"}
	for _, op := range []func() error{
		func() error {
			_, err := EngineInfo.Call(ctx, e.Agent, EngineInput{Engine: root}, agent.CallOptions{})
			return err
		},
		func() error {
			_, err := StopEngine.Call(ctx, e.Agent, EngineInput{Engine: root}, agent.CallOptions{})
			return err
		},
		func() error {
			_, err := RemoveEngine.Call(ctx, e.Agent, EngineInput{Engine: root}, agent.CallOptions{})
			return err
		},
	} {
		if err := op(); !errors.Is(err, system.ErrInvalid) && !errors.Is(err, agent.ErrInvalidInput) {
			t.Errorf("root's engine: %v", err)
		}
	}
	if _, err := EngineInfo.Call(ctx, e.Agent, EngineInput{Engine: system.EngineRef{Runtime: system.RuntimePodman, User: slug, UID: 20001}}, agent.CallOptions{}); err == nil {
		t.Error("an engine named with its user's ID was taken")
	}
}

// rootful stands for an engine running as root that answers for an
// account's Podman: it doesn't say it runs rootless.
type rootful struct{ system.Containers }

func (r rootful) Ping(ctx context.Context, e system.EngineRef) (system.EngineInfo, error) {
	info, err := r.Containers.Ping(ctx, e)
	if err == nil && e.Rootless() {
		err = fmt.Errorf("%s doesn't run rootless: %w", e, system.ErrInvalid)
	}
	return info, err
}

// An account's Podman must say it runs rootless before it is given a
// container to make, so whatever else answers on the account's socket
// never makes one with root's privileges and the account's mounts.
func TestAccountsContainersNeedRootlessEngines(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	scope := accountOnServer(t, e, 20001)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	create(t, e, AppKind.Name(), scope, AppSpec{Name: "notes", Image: "ghcr.io/example/notes:2"}, nil)
	named := system.EngineRef{Runtime: system.RuntimePodman, User: acct.Spec.Slug}
	b := *e.Machine.Backend()
	b.Containers = rootful{b.Containers}
	local := agent.NewLocal(&b, nil)

	tool := EnsureContainerInput{Engine: named, Name: "tool", Running: true, Spec: system.ContainerSpec{Name: "tool", Image: "alpine:3.20", Network: "none"}}
	if _, err := EnsureContainer.Call(ctx, local, tool, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "rootless") {
		t.Errorf("making a container in an engine that doesn't run rootless: %v", err)
	}
	if _, ok := e.Machine.ContainerState(named, "tool"); ok {
		t.Error("the container was made all the same")
	}
	// A preview asks nothing of the engine but what it has.
	if res, err := EnsureContainer.Call(ctx, local, tool, agent.CallOptions{Check: true}); err != nil || !res.Changed {
		t.Errorf("previewing it: %+v, %v", res, err)
	}
	// The server's engine is asked as it always is.
	web := EnsureContainerInput{Engine: docker, Name: "tool", Running: true, Spec: system.ContainerSpec{Name: "tool", Image: "alpine:3.20", Network: "none"}}
	if _, err := EnsureContainer.Call(ctx, local, web, agent.CallOptions{}); err != nil {
		t.Errorf("making the server's container: %v", err)
	}
}
