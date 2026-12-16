package containers

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// stubOff reports whether systemd-resolved leaves port 53 to containers.
func stubOff(t *testing.T, e *modulestest.Env) bool {
	t.Helper()
	data, err := e.Machine.Backend().Files.ReadFile(context.Background(), "/etc/systemd/resolved.conf.d/racksail-containers.conf", 0)
	return err == nil && strings.Contains(string(data), "DNSStubListener=no")
}

// An app or a stack that answers DNS on every address gets port 53 from
// systemd-resolved, which has it back once none of them does.
func TestContainersAnswerOnPort53(t *testing.T) {
	e := newEnv(t, newFakes())
	server := store.ServerScope()
	dns := func(address string, open bool) []AppPort {
		return []AppPort{
			{Name: "dns", Container: 53, Host: 53, Protocol: "udp", Open: open, Address: address},
			{Name: "dns-tcp", Container: 53, Host: 53, Protocol: "tcp", Open: open, Address: address},
		}
	}
	app := AppSpec{Name: "pihole", Image: "pihole/pihole:2026.11.0", Ports: dns("", false)}
	// On loopback, or on one address, both fit.
	id := create(t, e, AppKind.Name(), server, app, nil)
	if stubOff(t, e) {
		t.Error("an app that answers the server alone took the port")
	}
	change := func(id store.ID, kind string, v any) {
		t.Helper()
		e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: kind, ID: id, Spec: spec(t, v)}}})
	}
	app.Ports = dns("192.0.2.10", true)
	change(id, AppKind.Name(), app)
	if stubOff(t, e) {
		t.Error("an app with an address of its own took the port")
	}
	app.Ports = dns("", true)
	change(id, AppKind.Name(), app)
	if !stubOff(t, e) {
		t.Fatal("systemd-resolved still has the port an app answers on")
	}
	got, err := AppKind.Get(context.Background(), e.Store, id)
	if err != nil || got.Status.Phase != store.PhaseReady {
		t.Fatalf("the app: %+v, %v", got, err)
	}
	// Another port, and systemd-resolved has its own again.
	app.Ports[0].Host, app.Ports[1].Host = 5353, 5353
	change(id, AppKind.Name(), app)
	if stubOff(t, e) {
		t.Error("the port stays with an app that moved off it")
	}

	compose := "services:\n  dns:\n    image: adguard/adguardhome:v0.108.1\n    ports: [\"53:53/udp\", \"53:53/tcp\"]\n"
	stack := create(t, e, StackKind.Name(), server, StackSpec{Name: "adguard", Compose: compose, Openings: []StackOpening{{Port: 53, Protocol: "udp"}, {Port: 53}}}, nil)
	if !stubOff(t, e) {
		t.Fatal("systemd-resolved still has the port a stack answers on")
	}
	remove := func(id store.ID, kind string) {
		t.Helper()
		e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: kind, ID: id}}})
	}
	remove(id, AppKind.Name())
	if !stubOff(t, e) {
		t.Error("removing an app took the port from a stack")
	}
	remove(stack, StackKind.Name())
	if stubOff(t, e) {
		t.Error("the port stays taken though nothing answers there")
	}
}
