package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The edge reaches an app's published port on the simulated server through
// a loopback listener racksail dev keeps for it, and gets nothing where
// nothing runs.
func TestDevUpstreamsReachTheSimulatedServer(t *testing.T) {
	ctx := context.Background()
	machine := sim.New(sim.Options{Hostname: "racksail-dev"})
	b := machine.Backend()
	docker := system.EngineRef{Runtime: system.RuntimeDocker}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "docker.io"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Containers.PullImage(ctx, docker, "traefik/whoami:v1.10", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Containers.CreateContainer(ctx, docker, system.ContainerSpec{
		Name: "whoami", Image: "traefik/whoami:v1.10", Network: "host", Env: []string{"WHOAMI_PORT_NUMBER=8080"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.Containers.StartContainer(ctx, docker, "whoami"); err != nil {
		t.Fatal(err)
	}
	upstreams := newDevUpstreams(machine, slog.New(slog.DiscardHandler))
	app := upstreams.Map(edge.Upstream{Network: "tcp", Address: "127.0.0.1:8080", Weight: 3})
	if again := upstreams.Map(edge.Upstream{Network: "tcp", Address: "127.0.0.1:8080", Weight: 3}); again != app {
		t.Errorf("the same upstream maps to %+v, then %+v", app, again)
	}
	if host, _, err := net.SplitHostPort(app.Address); err != nil || host != "127.0.0.1" || app.Network != "tcp" || app.Weight != 3 || app.Address == "127.0.0.1:8080" {
		t.Fatalf("the app maps to %+v", app)
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Get("http://" + app.Address + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), "Hostname: racksail-dev\n") {
		t.Errorf("whoami through its listener: %d %q", res.StatusCode, body)
	}
	missing := upstreams.Map(edge.Upstream{Network: "tcp", Address: "127.0.0.1:8081"})
	if missing.Address == app.Address {
		t.Fatal("two upstreams share a listener")
	}
	if _, err := client.Get("http://" + missing.Address + "/"); err == nil {
		t.Error("a port nothing listens on answered")
	}
	upstreams.Close()
	if _, err := client.Get("http://" + app.Address + "/"); err == nil {
		t.Error("a listener answered once racksail dev stopped")
	}
	if after := upstreams.Map(edge.Upstream{Network: "tcp", Address: "127.0.0.1:9000"}); after.Address != "127.0.0.1:9000" {
		t.Errorf("an upstream mapped after closing: %+v", after)
	}
}
