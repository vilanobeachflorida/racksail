package agent

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// followWeb follows the web container's output: the lines it wrote
// first, then, once it is stopped, the end of the follow.
func followWeb(t *testing.T, m *sim.Machine, f ContainerLogFollower) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	docker := system.EngineRef{Runtime: system.RuntimeDocker}
	got := make(chan system.LogLine, 100)
	done := make(chan error, 1)
	go func() {
		done <- f.FollowContainerLogs(ctx, FollowContainerLogsInput{Engine: docker, Name: "web", Tail: 50}, func(l system.LogLine) error {
			got <- l
			return nil
		})
	}()
	select {
	case l := <-got:
		if l.Text == "" || l.Time.IsZero() {
			t.Errorf("a line without text or time: %+v", l)
		}
	case err := <-done:
		t.Fatalf("the follow ended before a line: %v", err)
	case <-ctx.Done():
		t.Fatal("no line came")
	}
	// Stopping the container ends the follow, as the engine's does.
	if err := m.Backend().Containers.StopContainer(ctx, docker, "web", time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the follow ended with %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the follow outlived its container")
	}
}

func TestFollowContainerLogsLocally(t *testing.T) {
	m := runningContainer(t)
	followWeb(t, m, NewLocal(m.Backend(), nil))
}

func TestFollowContainerLogsOverHTTP(t *testing.T) {
	m := runningContainer(t)
	ts := httptest.NewServer(NewServer(m.Backend(), "test", nil).Handler())
	defer ts.Close()
	client := NewHTTPClient(ts.URL, ts.Client())
	followWeb(t, m, client)

	docker := system.EngineRef{Runtime: system.RuntimeDocker}
	none := func(system.LogLine) error { return nil }
	// What the agent refuses comes back as the error it is.
	if err := client.FollowContainerLogs(context.Background(), FollowContainerLogsInput{Engine: docker, Name: "web", Tail: -1}, none); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a negative tail: %v", err)
	}
	err := client.FollowContainerLogs(context.Background(), FollowContainerLogsInput{Engine: docker, Name: "gone", Tail: 5}, none)
	if err == nil || i18n.From(err).Status != 404 {
		t.Errorf("a container that doesn't exist: %v", err)
	}

	// A caller that goes away ends the follow without an error.
	if err := m.Backend().Containers.StartContainer(context.Background(), docker, "web"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- client.FollowContainerLogs(ctx, FollowContainerLogsInput{Engine: docker, Name: "web"}, none)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("a follow its caller ended: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the follow outlived its caller")
	}
}
