package sim

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

var acmeEngine = system.EngineRef{Runtime: system.RuntimePodman, User: "acme", UID: 20001}

// accountWithPodman is a machine where the account acme's rootless Podman
// runs.
func accountWithPodman(t *testing.T) (*Machine, *system.Backend) {
	t.Helper()
	ctx := context.Background()
	m, b := newMachine(t)
	if err := b.Users.CreateUser(ctx, system.User{Name: "acme", UID: 20001, Home: system.AccountDir("acme"), Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "podman"}, system.PackageRequest{Name: "docker.io"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Containers.EnableRootless(ctx, system.RootlessSetup{User: "acme", UID: 20001, Slice: system.AccountSlice("acme")}); err != nil {
		t.Fatal(err)
	}
	return m, b
}

func TestAccountsPodmanListensInItsRuntimeDirectory(t *testing.T) {
	ctx := context.Background()
	_, b := accountWithPodman(t)
	socket := acmeEngine.Socket()
	for p, want := range map[string]fs.FileMode{
		path.Dir(path.Dir(socket)): fs.ModeDir | 0o700,
		path.Dir(socket):           fs.ModeDir | 0o755,
		socket:                     fs.ModeSocket | 0o660,
	} {
		info, err := b.Files.Stat(ctx, p)
		if err != nil || info.Mode != want || info.UID != 20001 {
			t.Errorf("%s: %+v, %v", p, info, err)
		}
	}
	info, err := b.Containers.Ping(ctx, acmeEngine)
	if err != nil || !info.Rootless {
		t.Fatalf("the account's Podman: %+v, %v", info, err)
	}
	if info, err := b.Containers.Ping(ctx, system.EngineRef{Runtime: system.RuntimeDocker}); err != nil || info.Rootless {
		t.Errorf("the server's engine: %+v, %v", info, err)
	}
	// Enabling it again changes nothing.
	if changed, err := b.Containers.EnableRootless(ctx, system.RootlessSetup{User: "acme", UID: 20001, Slice: system.AccountSlice("acme")}); err != nil || changed {
		t.Errorf("enabling it again: %v, %v", changed, err)
	}
	// Without lingering the user's runtime directory goes, and the engine
	// stops answering.
	if changed, err := b.Containers.DisableRootless(ctx, "acme", false); err != nil || !changed {
		t.Fatalf("disabling it: %v, %v", changed, err)
	}
	if _, err := b.Files.Stat(ctx, path.Dir(path.Dir(socket))); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the runtime directory after: %v", err)
	}
	if _, err := b.Containers.Ping(ctx, acmeEngine); !errors.Is(err, system.ErrEngineStopped) {
		t.Errorf("the disabled engine: %v", err)
	}
	if changed, err := b.Containers.EnableRootless(ctx, system.RootlessSetup{User: "acme", UID: 20001, Slice: system.AccountSlice("acme")}); err != nil || !changed {
		t.Errorf("enabling it again: %v, %v", changed, err)
	}
	if _, err := b.Containers.Ping(ctx, acmeEngine); err != nil {
		t.Errorf("enabled again: %v", err)
	}
}

// An account owns its runtime directory, where its Podman listens, so it
// can put anything there: the server's engine, which runs as root, is
// never reached in its place.
func TestAccountsCanNotRedirectTheirEngines(t *testing.T) {
	ctx := context.Background()
	socket := acmeEngine.Socket()
	runtimeDir := path.Dir(path.Dir(socket))
	for _, c := range []struct {
		name  string
		setup func(b *system.Backend) error
		want  string
	}{
		{"the socket is a link to the server's engine", func(b *system.Backend) error {
			if err := b.Files.Remove(ctx, socket); err != nil {
				return err
			}
			return b.Files.Symlink(ctx, "/run/docker.sock", socket)
		}, "symbolic link"},
		{"its directory is a link", func(b *system.Backend) error {
			if err := b.Files.Rename(ctx, path.Dir(socket), runtimeDir+"/old"); err != nil {
				return err
			}
			return b.Files.Symlink(ctx, "/run", path.Dir(socket))
		}, "symbolic link"},
		{"the socket is a file", func(b *system.Backend) error {
			if err := b.Files.Remove(ctx, socket); err != nil {
				return err
			}
			return b.Files.WriteFile(ctx, socket, nil, 0o600, system.Owner{User: "acme"})
		}, "isn't a socket"},
		{"others may write in its directory", func(b *system.Backend) error {
			return b.Files.Chmod(ctx, runtimeDir, 0o777)
		}, "written by others"},
		{"the socket is another account's", func(b *system.Backend) error {
			return b.Files.Chown(ctx, socket, system.Owner{User: "other"})
		}, "not to the engine's user"},
		{"a directory on the way is another account's", func(b *system.Backend) error {
			return b.Files.Chown(ctx, path.Dir(socket), system.Owner{User: "other"})
		}, "could swap"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, b := accountWithPodman(t)
			if err := b.Users.CreateUser(ctx, system.User{Name: "other", UID: 20002, Home: system.AccountDir("other"), Shell: "/usr/sbin/nologin"}); err != nil {
				t.Fatal(err)
			}
			if err := c.setup(b); err != nil {
				t.Fatal(err)
			}
			_, err := b.Containers.Ping(ctx, acmeEngine)
			if !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Ping = %v, want %q", err, c.want)
			}
			if _, err := b.Containers.ListContainers(ctx, acmeEngine, nil); !errors.Is(err, system.ErrInvalid) {
				t.Errorf("listing its containers: %v", err)
			}
			if _, err := b.Containers.CreateContainer(ctx, acmeEngine, system.ContainerSpec{Name: "x", Image: "alpine:3.20"}); !errors.Is(err, system.ErrInvalid) {
				t.Errorf("creating a container: %v", err)
			}
		})
	}
}

// An account's engine is reached with its user's ID, and only an
// account's: root's own runtime directory is no account's.
func TestAccountEnginesNeedTheirAccountsID(t *testing.T) {
	ctx := context.Background()
	_, b := accountWithPodman(t)
	for _, e := range []system.EngineRef{
		{Runtime: system.RuntimePodman, User: "acme"},
		{Runtime: system.RuntimePodman, User: "root"},
		{Runtime: system.RuntimePodman, User: "acme", UID: 1000},
	} {
		if _, err := b.Containers.Ping(ctx, e); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("%+v: %v", e, err)
		}
	}
	// Nor is root's Podman, the server's own, stopped or reset as an
	// account's, as the server's backend refuses it.
	if _, err := b.Containers.EnableRootless(ctx, system.RootlessSetup{User: "root", UID: 0}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("enabling root's: %v", err)
	}
	if _, err := b.Containers.DisableRootless(ctx, "root", true); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("resetting root's: %v", err)
	}
	if _, err := b.Containers.DisableRootless(ctx, "nobody-here", false); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a user who isn't there: %v", err)
	}
}

// What was put in the place of the server's engine's socket isn't
// followed either.
func TestServerEnginesSocketsAreNotFollowed(t *testing.T) {
	ctx := context.Background()
	_, b := accountWithPodman(t)
	docker := system.EngineRef{Runtime: system.RuntimeDocker}
	if err := b.Files.Symlink(ctx, acmeEngine.Socket(), docker.Socket()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Containers.Ping(ctx, docker); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("Docker Engine's socket as a link: %v", err)
	}
}

// A machine saved before accounts' Podman listened in their runtime
// directories gets them where it runs.
func TestSavedMachinesGetRuntimeDirectories(t *testing.T) {
	ctx := context.Background()
	m, _ := accountWithPodman(t)
	m.mu.Lock()
	m.removeTree(path.Dir(path.Dir(acmeEngine.Socket())))
	data, err := json.Marshal(m.snapshot())
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := load(data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loaded.Backend().Containers.Ping(ctx, acmeEngine); err != nil {
		t.Errorf("the account's Podman after loading: %v", err)
	}
}

// An engine calls a container healthy at its first passing check, however
// long its start period, so an app that takes a while to start is ready as
// soon as it answers rather than once the period is over. A check that
// fails afterwards makes it unhealthy until it starts again, and a
// container without a check, or with its image's turned off, has no health.
func TestContainersAreHealthyAtTheirFirstPassingCheck(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "docker.io"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, "docker.service"); err != nil {
		t.Fatal(err)
	}
	docker := system.EngineRef{Runtime: system.RuntimeDocker}
	const image = "paperlessngx/paperless-ngx:2.14"
	if _, err := b.Containers.PullImage(ctx, docker, image, nil); err != nil {
		t.Fatal(err)
	}
	slow := &system.HealthCheck{Test: []string{"CMD-SHELL", "curl -f http://localhost:8000"}, Interval: 30 * time.Second, Timeout: 10 * time.Second, StartPeriod: 900 * time.Second, Retries: 3}
	want := map[string]string{"slow": "healthy", "plain": "", "off": ""}
	for name, check := range map[string]*system.HealthCheck{"slow": slow, "plain": nil, "off": {Test: []string{"NONE"}}} {
		if _, err := b.Containers.CreateContainer(ctx, docker, system.ContainerSpec{Name: name, Image: image, Network: "none", Health: check}); err != nil {
			t.Fatal(err)
		}
		if err := b.Containers.StartContainer(ctx, docker, name); err != nil {
			t.Fatal(err)
		}
		if info, err := b.Containers.InspectContainer(ctx, docker, name); err != nil || info.Health != want[name] {
			t.Errorf("%s just started: health %q, %v", name, info.Health, err)
		}
	}
	if !m.FailHealthCheck(docker, "slow") {
		t.Fatal("the slow container's check can't be failed")
	}
	if info, _ := b.Containers.InspectContainer(ctx, docker, "slow"); info.Health != "unhealthy" {
		t.Errorf("once its check fails: %q", info.Health)
	}
	if err := b.Containers.StopContainer(ctx, docker, "slow", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := b.Containers.StartContainer(ctx, docker, "slow"); err != nil {
		t.Fatal(err)
	}
	if info, _ := b.Containers.InspectContainer(ctx, docker, "slow"); info.Health != "healthy" {
		t.Errorf("started again: %q", info.Health)
	}
}

// A container whose program can't start keeps stopping, and its engine
// keeps starting it again as its restart policy says, each look at it
// standing in for the time between crashes: Podman starts it again at
// once, Docker after a pause in which it is restarting. Its health check
// never passes, what it says as it dies is in its log, and once fixed it
// stays up. A container the engine doesn't start again stays stopped.
func TestContainersThatCantStartKeepStopping(t *testing.T) {
	ctx := context.Background()
	m, b := accountWithPodman(t)
	if err := b.Units.Start(ctx, "docker.service"); err != nil {
		t.Fatal(err)
	}
	docker, podman := system.EngineRef{Runtime: system.RuntimeDocker}, acmeEngine
	const image = "ghcr.io/example/notes:1"
	check := &system.HealthCheck{Test: []string{"CMD-SHELL", "curl -f http://localhost:3000"}, Interval: 30 * time.Second, Timeout: 10 * time.Second, Retries: 3}
	start := func(e system.EngineRef, name, restart string) {
		t.Helper()
		if _, err := b.Containers.PullImage(ctx, e, image, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Containers.CreateContainer(ctx, e, system.ContainerSpec{Name: name, Image: image, Network: "none", Restart: restart, Health: check}); err != nil {
			t.Fatal(err)
		}
		m.CrashLoop(e, name, 1, "Error: DATABASE_URL isn't set")
		if err := b.Containers.StartContainer(ctx, e, name); err != nil {
			t.Fatal(err)
		}
	}
	look := func(e system.EngineRef, name string) system.ContainerInfo {
		t.Helper()
		info, err := b.Containers.InspectContainer(ctx, e, name)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	start(podman, "notes", "unless-stopped")
	for i := 1; i <= 3; i++ {
		if info := look(podman, "notes"); info.State != "running" || info.RestartCount != i || info.Health != "starting" {
			t.Errorf("Podman's container after %d crashes: %s, restarted %d times, health %q", i, info.State, info.RestartCount, info.Health)
		}
	}
	start(docker, "notes", "always")
	for i, want := range []string{"restarting", "running", "restarting", "running"} {
		if info := look(docker, "notes"); info.State != want || info.RestartCount != (i+2)/2 {
			t.Errorf("Docker's container at look %d: %s, restarted %d times; want %s", i+1, info.State, info.RestartCount, want)
		}
	}
	lines, err := b.Containers.Logs(ctx, docker, "notes", system.LogOptions{Tail: 2})
	if err != nil || len(lines) != 2 || lines[0].Text != "Error: DATABASE_URL isn't set" || lines[0].Stream != "stderr" || lines[1].Text != "Starting "+image {
		t.Errorf("the log of Docker's container ends with %+v, %v", lines, err)
	}
	// Once fixed, it stays up, and its check passes.
	m.FixCrash(docker, "notes")
	for range 3 {
		look(docker, "notes")
	}
	if info := look(docker, "notes"); info.State != "running" || info.RestartCount != 2 || info.Health != "healthy" {
		t.Errorf("Docker's container once fixed: %s, restarted %d times, health %q", info.State, info.RestartCount, info.Health)
	}
	// A container that is stopped while it restarts isn't started again.
	look(podman, "notes")
	if err := b.Containers.StopContainer(ctx, podman, "notes", time.Second); err != nil {
		t.Fatal(err)
	}
	if info := look(podman, "notes"); info.State != "exited" {
		t.Errorf("Podman's container once stopped: %s", info.State)
	}
	// Nor is one whose policy says not to, nor one that ran out of tries.
	start(docker, "once", "no")
	if info := look(docker, "once"); info.State != "exited" || info.ExitCode != 1 || info.RestartCount != 0 {
		t.Errorf("a container that isn't started again: %s with %d, restarted %d times", info.State, info.ExitCode, info.RestartCount)
	}
	if _, err := b.Containers.PullImage(ctx, podman, image, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Containers.CreateContainer(ctx, podman, system.ContainerSpec{Name: "tries", Image: image, Network: "none", Restart: "on-failure", MaxRetries: 2}); err != nil {
		t.Fatal(err)
	}
	m.CrashLoop(podman, "tries", 3, "")
	if err := b.Containers.StartContainer(ctx, podman, "tries"); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		look(podman, "tries")
	}
	if info := look(podman, "tries"); info.State != "exited" || info.ExitCode != 3 || info.RestartCount != 2 {
		t.Errorf("a container out of tries: %s with %d, restarted %d times", info.State, info.ExitCode, info.RestartCount)
	}
}
