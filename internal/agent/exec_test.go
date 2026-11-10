package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// runningContainer is a simulated server with Docker Engine running one
// container, web.
func runningContainer(t *testing.T) *sim.Machine {
	t.Helper()
	ctx := context.Background()
	m := sim.New(sim.Options{})
	b := m.Backend()
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "docker.io"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, "docker.service"); err != nil {
		t.Fatal(err)
	}
	docker := system.EngineRef{Runtime: system.RuntimeDocker}
	if _, err := b.Containers.PullImage(ctx, docker, "nginx:1.27", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Containers.CreateContainer(ctx, docker, system.ContainerSpec{Name: "web", Image: "docker.io/library/nginx:1.27", Network: "none"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Containers.StartContainer(ctx, docker, "web"); err != nil {
		t.Fatal(err)
	}
	return m
}

// readUntil reads a stream until what it wrote has want in it.
func readUntil(t *testing.T, s ExecStream, want string) string {
	t.Helper()
	var out strings.Builder
	buf := make([]byte, 256)
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(out.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("no %q in %q", want, out.String())
		}
		n, err := s.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			if strings.Contains(out.String(), want) {
				break
			}
			t.Fatalf("reading: %v (got %q)", err, out.String())
		}
	}
	return out.String()
}

func shellIn(t *testing.T, c ContainerExec) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := c.ExecContainer(ctx, ExecContainerInput{
		Engine: system.EngineRef{Runtime: system.RuntimeDocker}, Name: "web", Command: []string{"sh"}, Tty: true, Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	readUntil(t, s, "/ # ")
	if err := s.Resize(120, 40); err != nil {
		t.Fatal(err)
	}
	if err := s.Send([]byte("whoami\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, s, "root\r\n")
	if err := s.Send([]byte("exit\r")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, s); err != nil {
		t.Fatal(err)
	}
	if code, err := s.Wait(); err != nil || code != 0 {
		t.Errorf("exit %d: %v", code, err)
	}
}

func TestExecContainerLocally(t *testing.T) {
	m := runningContainer(t)
	shellIn(t, NewLocal(m.Backend(), nil))
}

func TestExecContainerOverHTTP(t *testing.T) {
	m := runningContainer(t)
	srv := NewServer(m.Backend(), "test", nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := NewHTTPClient(ts.URL, ts.Client())
	shellIn(t, client)
	// A container that doesn't run has no shell, which the agent says
	// before taking the connection over.
	if err := m.Backend().Containers.StopContainer(context.Background(), system.EngineRef{Runtime: system.RuntimeDocker}, "web", time.Second); err != nil {
		t.Fatal(err)
	}
	_, err := client.ExecContainer(context.Background(), ExecContainerInput{Engine: system.EngineRef{Runtime: system.RuntimeDocker}, Name: "web", Command: []string{"sh"}})
	if err == nil {
		t.Fatal("a shell opened in a stopped container")
	}
	if _, err := client.ExecContainer(context.Background(), ExecContainerInput{Engine: system.EngineRef{Runtime: system.RuntimeDocker}, Name: "web", Command: nil}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a command-less exec: %v", err)
	}
}

// Streams reach an account's engine as the operations on engines do: by
// its user's name, and only an account's. Root, a system user or an ID
// given with the name would have the agent look for an engine in another
// user's runtime directory.
func TestStreamsReachOnlyAccountsEngines(t *testing.T) {
	ctx := context.Background()
	m := runningContainer(t)
	b := m.Backend()
	if err := b.Users.CreateUser(ctx, system.User{Name: "admin", UID: 1000, Home: "/home/admin", Shell: "/bin/bash"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Users.CreateUser(ctx, system.User{Name: "acme", UID: 20001, Home: system.AccountDir("acme"), Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	local := NewLocal(b, nil)
	none := func(system.LogLine) error { return nil }
	for _, e := range []system.EngineRef{
		{Runtime: system.RuntimePodman, User: "root"},
		{Runtime: system.RuntimePodman, User: "racksail"},
		{Runtime: system.RuntimePodman, User: "admin"},
		{Runtime: system.RuntimePodman, User: "acme", UID: 20001},
	} {
		if err := local.FollowContainerLogs(ctx, FollowContainerLogsInput{Engine: e, Name: "web"}, none); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("following a container in %+v: %v", e, err)
		}
		s, err := local.ExecContainer(ctx, ExecContainerInput{Engine: e, Name: "web", Command: []string{"sh"}})
		if s != nil {
			s.Close()
		}
		if !errors.Is(err, ErrInvalidInput) {
			t.Errorf("a shell in %+v: %v", e, err)
		}
	}
	// The account's own engine is reached by its name; its Podman doesn't
	// run here.
	err := local.FollowContainerLogs(ctx, FollowContainerLogsInput{Engine: system.EngineRef{Runtime: system.RuntimePodman, User: "acme"}, Name: "web"}, none)
	if err == nil || errors.Is(err, ErrInvalidInput) {
		t.Errorf("following a container in the account's engine: %v", err)
	}
}

// notRootless stands for an engine running as root behind an account's
// socket: it doesn't say it runs rootless, and notes what is asked of it
// all the same.
type notRootless struct {
	system.Containers
	asked []string
}

func (n *notRootless) Ping(ctx context.Context, e system.EngineRef) (system.EngineInfo, error) {
	info, err := n.Containers.Ping(ctx, e)
	if err == nil && e.Rootless() {
		err = fmt.Errorf("%s doesn't run rootless: %w", e, system.ErrInvalid)
	}
	return info, err
}

func (n *notRootless) Exec(ctx context.Context, e system.EngineRef, name string, spec system.ExecSpec) (system.ExecSession, error) {
	n.asked = append(n.asked, "a shell in "+e.String())
	return n.Containers.Exec(ctx, e, name, spec)
}

func (n *notRootless) FollowLogs(ctx context.Context, e system.EngineRef, name string, opts system.LogOptions, fn func(system.LogLine) error) error {
	n.asked = append(n.asked, "the output of "+e.String())
	return n.Containers.FollowLogs(ctx, e, name, opts, fn)
}

// What answers on an account's socket must say it runs rootless before a
// stream hands over a shell or a container's output, as the operations
// hold it to before they make containers.
func TestStreamsNeedAccountsEnginesRootless(t *testing.T) {
	ctx := context.Background()
	m := runningContainer(t)
	b := *m.Backend()
	if err := b.Users.CreateUser(ctx, system.User{Name: "acme", UID: 20001, Home: system.AccountDir("acme"), Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "podman"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Containers.EnableRootless(ctx, system.RootlessSetup{User: "acme", UID: 20001, Slice: system.AccountSlice("acme")}); err != nil {
		t.Fatal(err)
	}
	engine := &notRootless{Containers: b.Containers}
	b.Containers = engine
	local := NewLocal(&b, nil)
	acme := system.EngineRef{Runtime: system.RuntimePodman, User: "acme"}
	err := local.FollowContainerLogs(ctx, FollowContainerLogsInput{Engine: acme, Name: "web"}, func(system.LogLine) error { return nil })
	if !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), "rootless") {
		t.Errorf("following a container: %v", err)
	}
	s, err := local.ExecContainer(ctx, ExecContainerInput{Engine: acme, Name: "web", Command: []string{"sh"}})
	if s != nil {
		s.Close()
	}
	if !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), "rootless") {
		t.Errorf("a shell: %v", err)
	}
	if len(engine.asked) > 0 {
		t.Errorf("the engine was asked for %v", engine.asked)
	}
	// The server's engine is asked as it is.
	follow, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := local.FollowContainerLogs(follow, FollowContainerLogsInput{Engine: system.EngineRef{Runtime: system.RuntimeDocker}, Name: "web", Tail: 1}, func(system.LogLine) error { return errStop }); err != nil && !errors.Is(err, errStop) {
		t.Errorf("following the server's container: %v", err)
	}
	if len(engine.asked) != 1 {
		t.Errorf("the server's engine was asked for %v", engine.asked)
	}
}

// errStop ends a follow once it has a line.
var errStop = errors.New("enough")
