package network

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// testModule returns the module with short intervals for tests.
func testModule() *Module {
	m := New()
	m.bans.pollEvery, m.bans.auditEvery = 50*time.Millisecond, 50*time.Millisecond
	m.bans.guestGrace = 2 * time.Second
	return m
}

// started builds a panel with the network module, and a stand-in of the
// DNS module it uses unless extra has one, and waits until the module has
// set itself up: the firewall applied, the settings and the addresses the
// server has recorded.
func started(t *testing.T, opts modulestest.Options, extra ...modules.Module) (*modulestest.Env, *Module) {
	t.Helper()
	e, m := start(t, opts, extra...)
	waitFor(t, "the firewall to be applied", func() bool {
		fw, err := singleton(context.Background(), e.Store, Firewall)
		return err == nil && fw != nil && fw.Status.Phase == store.PhaseReady
	})
	waitFor(t, "the server's names and addresses to be recorded", func() bool {
		s, err := singleton(context.Background(), e.Store, Settings)
		return err == nil && s != nil && s.Status.Phase == store.PhaseReady
	})
	e.Settle(t)
	return e, m
}

// start builds the panel started does, with the reconcile queue running,
// and leaves the module setting itself up.
func start(t *testing.T, opts modulestest.Options, extra ...modules.Module) (*modulestest.Env, *Module) {
	t.Helper()
	m := testModule()
	hasDNS := false
	for _, x := range extra {
		hasDNS = hasDNS || x.Manifest().ID == "dns"
	}
	if !hasDNS {
		extra = append(extra, modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS("example.com"))))
	}
	e := modulestest.New(t, opts, append(extra, m)...)
	// The reconcile queue runs, as in the panel, so what the module asks
	// to have reconciled again is.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Runner.Run(ctx, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return e, m
}

// waitFor waits for a condition, failing the test after a while.
func waitFor(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func spec(t testing.TB, v any) json.RawMessage { return modulestest.JSON(t, v) }

func TestStartSetsUpTheFirewallSettingsAndAddresses(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	// The module keeps resources from its first start, so it is active.
	e.RequireState(t, "network", modules.StateActive)
	ruleset, err := e.Machine.Backend().Firewall.Ruleset(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"policy drop", `tcp dport 22 accept comment "SSH"`, `tcp dport 8443 accept comment "Panel"`, "set ban_ssh_v4", "set ban_manual_v6"} {
		if !strings.Contains(string(ruleset), want) {
			t.Errorf("the applied ruleset lacks %q:\n%s", want, ruleset)
		}
	}
	unit, err := e.Machine.Backend().Units.ReadUnit(ctx, system.FirewallBootUnitName)
	if err != nil || !strings.Contains(string(unit), "Before=network-pre.target") {
		t.Errorf("boot unit = %s, %v", unit, err)
	}
	if st, _ := e.Machine.Backend().Units.Status(ctx, system.FirewallBootUnitName); st.UnitFileState != "enabled" {
		t.Errorf("the boot unit is %q, not enabled", st.UnitFileState)
	}
	settings, err := singleton(ctx, e.Store, Settings)
	if err != nil || settings == nil || settings.Spec.Hostname != "sim" {
		t.Fatalf("settings = %+v, %v", settings, err)
	}
	addrs, err := listAll(ctx, e.Store, Address)
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]capabilities.AddressRole{}
	for _, a := range addrs {
		roles[a.Spec.Address] = a.Spec.Role
		if !a.Spec.External {
			t.Errorf("%s was recorded as configured by Racksail", a.Spec.Address)
		}
	}
	if roles["203.0.113.10"] != capabilities.AddressShared || roles["2001:db8::10"] != capabilities.AddressShared || len(roles) != 2 {
		t.Errorf("addresses = %v", roles)
	}
	// Recording the addresses changed nothing about the network.
	cfg, err := e.Machine.Backend().Network.Config(ctx)
	if err != nil || len(cfg) != 0 {
		t.Errorf("networkd files = %v, %v", cfg, err)
	}
}

func TestRequiredModuleCantBeTurnedOffOrRemoved(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	if _, err := e.Manager.TurnOffRequest("network"); err == nil {
		req, _ := e.Manager.TurnOffRequest("network")
		if _, err := e.Submit(t, req); !modules.ErrRequired.Is(err) {
			t.Errorf("turning network off = %v", err)
		}
	}
	for _, kind := range []string{Firewall.Name(), Settings.Name()} {
		var id store.ID
		if kind == Firewall.Name() {
			fw, _ := singleton(context.Background(), e.Store, Firewall)
			id = fw.ID
		} else {
			s, _ := singleton(context.Background(), e.Store, Settings)
			id = s.ID
		}
		_, err := e.Submit(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: kind, ID: id}}})
		if err == nil {
			t.Errorf("deleting %s was allowed", kind)
		}
	}
}

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }
