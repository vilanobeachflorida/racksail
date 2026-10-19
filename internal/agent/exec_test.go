package agent

import (
	"context"
	"errors"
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
