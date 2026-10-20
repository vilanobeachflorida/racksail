package agent

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestRollBackNetworkConfigNow(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	events, stop := c.Runtime().Subscribe()
	defer stop()
	in := NetworkConfigInput{Files: map[string]string{"50-racksail-enp1s0.network": "[Match]\nName=enp1s0\n[Network]\nAddress=203.0.113.9/24\n"}, ConfirmWithin: 60}
	res, err := ApplyNetworkConfig.Call(ctx, c, in, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	if _, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: strings.Repeat("0", 32)}, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("another change's token: %v", err)
	}
	check, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: res.Pending.Token}, CallOptions{Check: true})
	if err != nil || !check.Changed {
		t.Errorf("check = %+v, %v", check, err)
	}
	if cfg, _ := m.Backend().Network.Config(ctx); len(cfg) != 1 {
		t.Error("check mode rolled back")
	}
	done, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: res.Pending.Token}, CallOptions{})
	if err != nil || !done.Changed {
		t.Fatalf("roll back = %+v, %v", done, err)
	}
	if cfg, _ := m.Backend().Network.Config(ctx); len(cfg) != 0 {
		t.Errorf("config after rolling back = %v", cfg)
	}
	select {
	case e := <-events:
		if e.Type != EventNetworkRolledBack || !strings.Contains(e.Message, "undone") {
			t.Errorf("event = %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	again, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: res.Pending.Token}, CallOptions{})
	if err != nil || again.Changed {
		t.Errorf("rolling back twice = %+v, %v", again, err)
	}
	if _, err := ConfirmNetworkConfig.Call(ctx, c, ConfirmNetworkInput{Token: res.Pending.Token}, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("keeping a change that was undone: %v", err)
	}

	// A change that was kept can't be undone this way.
	res, _ = ApplyNetworkConfig.Call(ctx, c, in, CallOptions{})
	if _, err := ConfirmNetworkConfig.Call(ctx, c, ConfirmNetworkInput{Token: res.Pending.Token}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: res.Pending.Token}, CallOptions{}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "confirmed") {
		t.Errorf("undoing a kept change: %v", err)
	}
	if _, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: "nope"}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a malformed token: %v", err)
	}
}

func TestTheChangeWaitingIsNamedAndAppliedOnce(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	events, stop := c.Runtime().Subscribe()
	defer stop()
	fp := strings.Repeat("ab", 16)
	in := NetworkConfigInput{Files: map[string]string{"50-racksail-enp1s0.network": "[Match]\nName=enp1s0\n[Network]\nAddress=203.0.113.9/24\n"}, ConfirmWithin: 60, Fingerprint: fp}
	res, err := ApplyNetworkConfig.Call(ctx, c, in, CallOptions{})
	if err != nil || !res.Changed || res.Pending == nil || res.Pending.Fingerprint != fp {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	if st, err := GetNetworkChange.Call(ctx, c, Empty{}, CallOptions{}); err != nil || st.Pending == nil || st.Pending.Fingerprint != fp {
		t.Errorf("status = %+v, %v", st, err)
	}
	// The same files again, as a concurrent reconcile applies them, change
	// nothing and report the change waiting, with or without a countdown.
	for _, within := range []int{60, 0} {
		again := in
		again.ConfirmWithin = within
		res, err := ApplyNetworkConfig.Call(ctx, c, again, CallOptions{})
		if err != nil || res.Changed {
			t.Errorf("applying the same files again (within %d) = %+v, %v", within, res, err)
		}
		if within > 0 && (res.Pending == nil || res.Pending.Token == "") {
			t.Errorf("the change waiting isn't reported: %+v", res)
		}
	}
	// Other files still wait.
	other := NetworkConfigInput{Files: map[string]string{"50-racksail-enp1s0.network": "[Match]\nName=enp1s0\n[Network]\nAddress=203.0.113.10/24\n"}, ConfirmWithin: 60}
	if _, err := ApplyNetworkConfig.Call(ctx, c, other, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("other files while a change waits: %v", err)
	}
	if _, err := ConfirmNetworkConfig.Call(ctx, c, ConfirmNetworkInput{Token: res.Pending.Token}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-events:
		if e.Type != EventNetworkConfirmed || e.Token != res.Pending.Token || e.Fingerprint != fp {
			t.Errorf("event = %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	if cfg, _ := m.Backend().Network.Config(ctx); !strings.Contains(string(cfg["50-racksail-enp1s0.network"]), "203.0.113.9/24") {
		t.Errorf("config = %v", cfg)
	}
	// Undoing says so in the event.
	res, err = ApplyNetworkConfig.Call(ctx, c, other, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	if _, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: res.Pending.Token}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-events:
		if e.Type != EventNetworkRolledBack || e.Token != res.Pending.Token || !e.Undone {
			t.Errorf("event = %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	if err := (NetworkConfigInput{Fingerprint: "NOT-HEX"}).Validate(); err == nil {
		t.Error("a fingerprint that isn't one is taken")
	}
}

// A bridge nothing is bridged into can't cut the server off, so it comes
// and goes at once, even while another change waits, which keeps it when
// it goes back.
func TestStandaloneFilesApplyAtOnce(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	uplink := map[string]string{"50-racksail-enp1s0.network": "[Match]\nName=enp1s0\n[Network]\nAddress=203.0.113.9/24\n"}
	bridge := map[string]string{
		"50-racksail-rsbr0.netdev":  "[NetDev]\nName=rsbr0\nKind=bridge\n",
		"50-racksail-rsbr0.network": "[Match]\nName=rsbr0\n[Network]\nAddress=10.64.0.1/24\n",
	}
	standalone := []string{"50-racksail-rsbr0.netdev", "50-racksail-rsbr0.network"}
	with := func(sets ...map[string]string) map[string]string {
		out := map[string]string{}
		for _, s := range sets {
			for k, v := range s {
				out[k] = v
			}
		}
		return out
	}
	res, err := ApplyNetworkConfig.Call(ctx, c, NetworkConfigInput{Files: bridge, Standalone: standalone, ConfirmWithin: 60}, CallOptions{})
	if err != nil || !res.Changed || res.Pending != nil {
		t.Fatalf("a bridge alone = %+v, %v", res, err)
	}
	// The uplink waits; a bridge removed and another added meanwhile don't.
	res, err = ApplyNetworkConfig.Call(ctx, c, NetworkConfigInput{Files: with(uplink, bridge), Standalone: standalone, ConfirmWithin: 60}, CallOptions{})
	if err != nil || res.Pending == nil {
		t.Fatalf("the uplink = %+v, %v", res, err)
	}
	token := res.Pending.Token
	other := map[string]string{"50-racksail-rsbr1.netdev": "[NetDev]\nName=rsbr1\nKind=bridge\n"}
	res, err = ApplyNetworkConfig.Call(ctx, c, NetworkConfigInput{Files: with(uplink, other), Standalone: append(standalone, "50-racksail-rsbr1.netdev"), ConfirmWithin: 60}, CallOptions{})
	if err != nil || !res.Changed || res.Pending == nil || res.Pending.Token != token {
		t.Fatalf("bridges while the uplink waits = %+v, %v", res, err)
	}
	// Only the bridges, leaving the rest as it is.
	res, err = ApplyNetworkConfig.Call(ctx, c, NetworkConfigInput{Files: bridge, Standalone: standalone, StandaloneOnly: true, ConfirmWithin: 60}, CallOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("only the bridges = %+v, %v", res, err)
	}
	if cfg, _ := m.Backend().Network.Config(ctx); len(cfg) != 4 {
		t.Errorf("config = %v", cfg)
	}
	if _, err := RollBackNetworkConfig.Call(ctx, c, RollBackNetworkInput{Token: token}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, _ := m.Backend().Network.Config(ctx)
	if _, ok := cfg["50-racksail-enp1s0.network"]; ok || len(cfg) != 3 {
		t.Errorf("after going back = %v", cfg)
	}
	if err := (NetworkConfigInput{Files: uplink, Standalone: standalone, StandaloneOnly: true}).Validate(); err == nil {
		t.Error("standaloneOnly with other files is taken")
	}
	if err := (NetworkConfigInput{Standalone: []string{"/etc/passwd"}}).Validate(); err == nil {
		t.Error("a standalone file that isn't one is taken")
	}
}

func TestPersistFirewall(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	if res, err := PersistFirewall.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("before any firewall = %+v, %v", res, err)
	}
	ruleset, err := system.FirewallPolicy{
		Open: []system.PortRule{{Protocol: "tcp", Ports: []string{"22"}}}, Bans: []system.BanSet{{Name: "ssh", Timeout: time.Hour}}, BlockSets: []string{"countries"},
	}.Render()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyFirewall.Call(ctx, c, ApplyFirewallInput{Ruleset: string(ruleset)}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	countries := system.FirewallSet("block_countries", false)
	if _, err := AddFirewallElements.Call(ctx, c, SetElementsInput{Set: countries, Elements: []system.SetElement{{Value: "198.19.0.0/22"}, {Value: "198.18.0.0-198.18.0.9"}}}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := AddFirewallElements.Call(ctx, c, SetElementsInput{Set: system.FirewallSet("ban_ssh", false), Elements: []system.SetElement{{Value: "203.0.113.66", Timeout: time.Hour}}}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	check, err := PersistFirewall.Call(ctx, c, Empty{}, CallOptions{Check: true})
	if err != nil || !check.Changed {
		t.Errorf("check = %+v, %v", check, err)
	}
	if _, err := b.Files.Stat(ctx, system.FirewallBootFile); err == nil {
		t.Error("check mode wrote the boot file")
	}
	res, err := PersistFirewall.Call(ctx, c, Empty{}, CallOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("persist = %+v, %v", res, err)
	}
	saved, err := b.Files.ReadFile(ctx, system.FirewallBootFile, 1<<20)
	if err != nil || !strings.Contains(string(saved), "add element inet racksail block_countries_v4 { 198.18.0.0-198.18.0.9, 198.19.0.0/22 }") {
		t.Errorf("boot file = %s, %v", saved, err)
	}
	if strings.Contains(string(saved), "203.0.113.66") {
		t.Error("a ban that expires was kept for the next boot")
	}
	if st, _ := b.Units.Status(ctx, system.FirewallBootUnitName); st.UnitFileState != "enabled" {
		t.Errorf("the boot unit is %q", st.UnitFileState)
	}
	if res, err := PersistFirewall.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("persisting again = %+v, %v", res, err)
	}
}

func TestProbeOperations(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	names, err := LookupAddress.Call(ctx, c, LookupAddressInput{Address: netip.MustParseAddr("203.0.113.10")}, CallOptions{})
	if err != nil || !names.Found || len(names.Names) != 1 {
		t.Errorf("reverse DNS = %+v, %v", names, err)
	}
	if names, err := LookupAddress.Call(ctx, c, LookupAddressInput{Address: netip.MustParseAddr("198.51.100.1")}, CallOptions{}); err != nil || names.Found {
		t.Errorf("an address without PTR records = %+v, %v", names, err)
	}
	m.SetDNS("10.113.0.203.bl.example.net", netip.MustParseAddr("127.0.0.2"))
	if found, err := LookupName.Call(ctx, c, LookupNameInput{Name: "10.113.0.203.bl.example.net"}, CallOptions{}); err != nil || !found.Found {
		t.Errorf("a listed address = %+v, %v", found, err)
	}
	if found, err := LookupName.Call(ctx, c, LookupNameInput{Name: "11.113.0.203.bl.example.net"}, CallOptions{}); err != nil || found.Found {
		t.Errorf("an address no list has = %+v, %v", found, err)
	}
	res, err := DialMail.Call(ctx, c, DialMailInput{Address: "gmail-smtp-in.l.google.com:25", Source: netip.MustParseAddr("203.0.113.10")}, CallOptions{})
	if err != nil || !res.Connected || !strings.HasPrefix(res.Greeting, "220") {
		t.Errorf("reaching a mail server = %+v, %v", res, err)
	}
	m.SetDNS("inside.example.net", netip.MustParseAddr("10.0.0.5"))
	if res, err := DialMail.Call(ctx, c, DialMailInput{Address: "inside.example.net:25"}, CallOptions{}); err != nil || res.Connected || !strings.Contains(res.Error, "no public address") {
		t.Errorf("a name for a private address = %+v, %v", res, err)
	}
	for _, bad := range []DialMailInput{
		{Address: "gmail-smtp-in.l.google.com:22"}, {Address: "127.0.0.1:25"}, {Address: "10.0.0.5:25"}, {Address: "[::1]:587"},
		{Address: "gmail-smtp-in.l.google.com"}, {Address: "gmail-smtp-in.l.google.com:25", TimeoutSeconds: 120},
	} {
		if _, err := DialMail.Call(ctx, c, bad, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("DialMail(%+v) = %v", bad, err)
		}
	}
}
