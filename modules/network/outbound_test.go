package network

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// accountWithUser puts an account in the store as one that was applied:
// with its Linux user and its slice, running.
func accountWithUser(t *testing.T, e *modulestest.Env, uid int) (store.ID, string) {
	t.Helper()
	ctx := context.Background()
	scope := e.Account(t)
	obj, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	slug := obj.Spec.Slug
	raw, _ := json.Marshal(account.AccountStatus{UID: uid})
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.UpdateStatus(ctx, scope.ID, raw)
	}); err != nil {
		t.Fatal(err)
	}
	units := e.Machine.Backend().Units
	slice := system.AccountSlice(slug)
	if err := units.WriteUnit(ctx, slice, []byte("[Slice]\n")); err != nil {
		t.Fatal(err)
	}
	if err := units.DaemonReload(ctx); err != nil {
		t.Fatal(err)
	}
	if err := units.Start(ctx, slice); err != nil {
		t.Fatal(err)
	}
	// The slice's control group, as systemd makes it when it starts.
	cg, _ := slicePath(slice)
	mkdirAll(t, e, path.Join(cgroupRoot, cg))
	return scope.ID, slug
}

func mkdirAll(t *testing.T, e *modulestest.Env, dir string) {
	t.Helper()
	ctx := context.Background()
	cur := "/"
	for _, part := range strings.Split(strings.Trim(dir, "/"), "/") {
		cur = path.Join(cur, part)
		if err := e.Machine.Backend().Files.Mkdir(ctx, cur, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
}

// What runs in an account's slice leaves from its outbound address: the
// slice puts its control group in the firewall's set, and what already
// runs is added to it each time the firewall is applied.
func TestOutboundAddressesMarkTheAccountsSlice(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	acct, slug := accountWithUser(t, e, 20001)
	slice := system.AccountSlice(slug)
	e.MustApply(t, changeset.Request{Title: "An address of its own", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(),
		Spec: spec(t, AddressSpec{Address: "203.0.113.20", Prefix: 24, Interface: "enp1s0", External: true, Role: capabilities.AddressDedicated, Owner: acct, Outbound: true}),
	}}})
	set := "out_" + slug
	dropIn := path.Join(system.UnitDir, slice+".d", outboundDropIn+".conf")
	cg, _ := slicePath(slice)
	// The firewall's own reconcile may still apply what it planned before
	// the address was there; the address's change has it run again.
	waitFor(t, "the account's slice to be marked", func() bool {
		ruleset, _ := e.Machine.Backend().Firewall.Ruleset(ctx)
		for _, want := range []string{
			"set " + set + " {\n\t\ttype cgroupsv2",
			"meta skuid 20001 meta mark set 0x52004e21",
			"socket cgroupv2 level 3 @" + set + " meta mark set 0x52004e21",
			`meta mark 0x52004e21 oifname "enp1s0" snat ip to 203.0.113.20`,
		} {
			if !strings.Contains(string(ruleset), want) {
				return false
			}
		}
		content, err := e.Machine.Backend().Files.ReadFile(ctx, dropIn, 1<<10)
		if err != nil || !strings.Contains(string(content), "NFTSet=cgroup:inet:racksail:"+set) {
			return false
		}
		elems, err := e.Machine.Backend().Firewall.Elements(ctx, system.SetRef{Family: "inet", Table: system.FirewallTable, Set: set})
		return err == nil && len(elems) == 1 && elems[0].Value == cg
	})
	// Nothing of it goes in the copy that loads at boot, when the slice
	// isn't there yet.
	saved, _ := e.Machine.Backend().Files.ReadFile(ctx, system.FirewallBootFile, 1<<20)
	if strings.Contains(string(saved), cg) {
		t.Error("the boot copy has the slice's control group")
	}

	// Once the address no longer carries the account's traffic, the slice
	// no longer marks it.
	out := addressOf(t, e, "203.0.113.20")
	next := out.Spec
	next.Outbound = false
	e.MustApply(t, changeset.Request{Title: "Shared again", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Address.Name(), ID: out.ID, Spec: spec(t, next)}}})
	waitFor(t, "the account's slice to be marked no longer", func() bool {
		_, err := e.Machine.Backend().Files.Stat(ctx, dropIn)
		ruleset, _ := e.Machine.Backend().Firewall.Ruleset(ctx)
		return errors.Is(err, system.ErrNotFound) && !strings.Contains(string(ruleset), set)
	})
}

// Forwarding IPv6 for a NAT bridge keeps the interfaces that take router
// advertisements taking them.
func TestForwardingKeepsRouterAdvertisements(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	sysctl := e.Machine.Backend().Sysctl
	for k, v := range map[string]string{"net.ipv6.conf.enp1s0.accept_ra": "1", "net.ipv6.conf.default.accept_ra": "1", "net.ipv6.conf.lo.accept_ra": "1"} {
		if err := sysctl.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	// The installer's file for enp1s0 doesn't say whether it takes router
	// advertisements, which networkd stops by default once the server
	// forwards IPv6.
	files := e.Machine.Backend().Files
	installer := system.NetworkdDir + "/90-installer.network"
	for _, d := range []string{"/etc/systemd", system.NetworkdDir} {
		if _, err := files.Stat(ctx, d); err != nil {
			if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := files.WriteFile(ctx, installer, []byte("[Match]\nName=enp1s0\n\n[Network]\nAddress=203.0.113.10/24\nGateway=203.0.113.1\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnableForwarding.Call(ctx, e.Agent, EnableForwardingInput{IPv4: true, IPv6: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"net.ipv4.ip_forward": "1", "net.ipv6.conf.all.forwarding": "1",
		"net.ipv6.conf.enp1s0.accept_ra": "2", "net.ipv6.conf.default.accept_ra": "2", "net.ipv6.conf.lo.accept_ra": "1",
	} {
		if v, _ := sysctl.Get(ctx, k); v != want {
			t.Errorf("%s = %q, want %q", k, v, want)
		}
	}
	file, err := e.Machine.Backend().Files.ReadFile(ctx, forwardingFile, 1<<10)
	if err != nil || !strings.Contains(string(file), "net.ipv6.conf.enp1s0.accept_ra = 2") || !strings.Contains(string(file), "net.ipv6.conf.all.forwarding = 1") {
		t.Errorf("%s = %q, %v", forwardingFile, file, err)
	}
	dropIn := installer + ".d/" + acceptRADropIn
	if got, err := files.ReadFile(ctx, dropIn, 1<<10); err != nil || !strings.Contains(string(got), "IPv6AcceptRA=yes") {
		t.Errorf("%s = %q, %v", dropIn, got, err)
	}
	// Again, nothing changes; IPv4 alone keeps what IPv6 needed.
	if res, err := EnableForwarding.Call(ctx, e.Agent, EnableForwardingInput{IPv4: true}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("forwarding again = %+v, %v", res, err)
	}
	if res, err := EnableForwarding.Call(ctx, e.Agent, EnableForwardingInput{IPv4: true, IPv6: true}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("forwarding IPv6 again = %+v, %v", res, err)
	}

	// A file that says itself is left to say it.
	if err := files.Remove(ctx, dropIn); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, installer, []byte("[Match]\nName=enp1s0\n\n[Network]\nIPv6AcceptRA=no\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if res, err := EnableForwarding.Call(ctx, e.Agent, EnableForwardingInput{IPv6: true}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("forwarding with a file that says = %+v, %v", res, err)
	}
	if _, err := files.Stat(ctx, dropIn); err == nil {
		t.Errorf("%s was written for a file that says no", dropIn)
	}
}
