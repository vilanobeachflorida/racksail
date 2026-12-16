package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Port 53 goes to whoever asks for it, and back to systemd-resolved when
// the last of them is gone.
func TestTakeDNSPort(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	restarts := func() int {
		n := 0
		for _, call := range m.Calls() {
			if call.Area == "units" && call.Op == "restart" && call.Target == resolvedUnit {
				n++
			}
		}
		return n
	}
	take := func(who string, taken, check bool) Result {
		t.Helper()
		res, err := TakeDNSPort.Call(ctx, c, DNSPortInput{For: who, Taken: taken}, CallOptions{Check: check})
		if err != nil {
			t.Fatalf("%s %v: %v", who, taken, err)
		}
		return res
	}
	if res := take(DNSPortContainers, false, false); res.Changed {
		t.Errorf("giving back what nobody took changed %+v", res.Effects)
	}
	if res := take(DNSPortContainers, true, true); !res.Changed || len(res.Effects) != 2 {
		t.Errorf("a preview says %+v", res)
	}
	if _, err := b.Files.Stat(ctx, resolvedDropIns); err == nil || restarts() != 0 {
		t.Fatal("a preview changed the server")
	}
	take(DNSPortContainers, true, false)
	if conf, err := b.Files.ReadFile(ctx, resolvedDropIns+"/racksail-containers.conf", 0); err != nil || !strings.Contains(string(conf), "\n[Resolve]\nDNSStubListener=no\n") {
		t.Errorf("the settings are %q, %v", conf, err)
	}
	if res := take(DNSPortContainers, true, false); res.Changed || restarts() != 1 {
		t.Errorf("taking it again changed %+v, with %d restarts", res.Effects, restarts())
	}
	// Each who has it keeps it, whatever the other does.
	take(DNSPortKnot, true, false)
	take(DNSPortContainers, false, false)
	if _, err := b.Files.Stat(ctx, resolvedDropIns+"/racksail-knot.conf"); err != nil {
		t.Errorf("Knot DNS lost the port when the containers gave it back: %v", err)
	}
	take(DNSPortKnot, false, false)
	if left, err := b.Files.ReadDir(ctx, resolvedDropIns); err != nil || len(left) != 0 {
		t.Errorf("%d settings are left, %v", len(left), err)
	}
	if _, err := TakeDNSPort.Call(ctx, c, DNSPortInput{For: "someone", Taken: true}, CallOptions{}); err == nil {
		t.Error("anyone can take the port")
	}
}

// A server keeps asking a DNS server that answers: a resolv.conf written by
// hand that names systemd-resolved's listener holds the port.
func TestTakeDNSPortKeepsAResolver(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files := m.Backend().Files
	take := func() error {
		_, err := TakeDNSPort.Call(ctx, c, DNSPortInput{For: DNSPortContainers, Taken: true}, CallOptions{})
		return err
	}
	if err := files.WriteFile(ctx, resolvConf, []byte("# mine\nnameserver 127.0.0.53\noptions edns0\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := take(); !ErrResolverFixed.Is(err) {
		t.Errorf("a resolv.conf that names the listener: %v", err)
	}
	if _, err := files.Stat(ctx, resolvedDropIns); err == nil {
		t.Error("the settings were written all the same")
	}
	if err := files.WriteFile(ctx, resolvConf, []byte("nameserver 192.0.2.53\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := take(); err != nil {
		t.Errorf("a resolv.conf that names another server: %v", err)
	}
}
