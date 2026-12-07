package mail

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// followingEnv is a mail server whose addresses come from a fake of the
// network's, with the reconcile queue running as the panel runs it.
type followingEnv struct {
	*modulestest.Env
	mod   *Module
	addrs *capabilitiestest.Addresses
	dns   *capabilitiestest.DNS
	srv   store.ID
}

func newFollowingEnv(t *testing.T, addresses ...capabilities.NetworkAddress) *followingEnv {
	t.Helper()
	addrs := capabilitiestest.NewAddresses(addresses...)
	dns := capabilitiestest.NewDNS("example.com", "example.org", "example.net")
	mod := New()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()), capabilities.Addresses.Provide(addrs)),
		modulestest.StandIn("dns", capabilities.DNS.Provide(dns)), modulestest.StandIn("web"), mod)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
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
	return &followingEnv{Env: e, mod: mod, addrs: addrs, dns: dns}
}

// assigned publishes what the network module publishes once an address
// changed hands.
func (e *followingEnv) assigned(t *testing.T, a capabilities.AddressAssignment) {
	t.Helper()
	if err := e.Events.Publish(context.Background(), events.Event{
		Type: capabilities.AddressAssigned, Message: a.Address + " changed hands.", Data: modulestest.JSON(t, a),
	}); err != nil {
		t.Fatal(err)
	}
}

// eventually waits for what the module does once it heard of an
// assignment, or what the reconciles a change set set off do, which
// Settle doesn't wait for. On a busy machine they can wait behind others
// as long as a change set's job may take.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// quiet waits until the reconcile queue has gone through every resource
// once and has nothing queued or running, which Settle, waiting for change
// sets' jobs, doesn't.
func (e *followingEnv) quiet(t *testing.T) {
	t.Helper()
	idle := func() bool {
		st := e.Runner.Stats()
		return st.Resyncs > 0 && st.Queued == 0 && st.Running == 0
	}
	eventually(t, "the reconcile queue to go quiet", func() bool {
		if !idle() {
			return false
		}
		time.Sleep(50 * time.Millisecond)
		return idle()
	})
}

// spf is the SPF record a domain keeps in the zones this server serves.
func (e *followingEnv) spf(domain store.ID) string {
	for _, r := range e.dns.Owned(domain) {
		if r.Type == capabilities.DNSTXT && strings.HasPrefix(r.Value, "v=spf1") {
			return r.Value
		}
	}
	return ""
}

// hostAddresses are the addresses the mail hostname's records name.
func (e *followingEnv) hostAddresses() []string {
	var out []string
	for _, r := range e.dns.Owned(e.srv) {
		if r.Type == capabilities.DNSA || r.Type == capabilities.DNSAAAA {
			out = append(out, r.Value)
		}
	}
	slices.Sort(out)
	return out
}

// transport is the Postfix transport a domain's mail leaves by, as the
// mail service has it.
func (e *followingEnv) transport(t *testing.T, name string) string {
	t.Helper()
	data, err := e.Machine.Backend().Files.ReadFile(context.Background(), mailauth.DomainFile(mailauth.DataDir, name), 0)
	if err != nil {
		return "unwritten"
	}
	var d mailauth.Domain
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	return d.Transport
}

// An address dedicated to an account's outgoing mail carries its domains'
// mail from then on: their SPF records name it, the mail hostname leads to
// it, as its reverse DNS gives the hostname, and Postfix sends from it.
// Once it is freed, all of that goes back to the server's own address for
// mail. Another account's domain leaves from the server's throughout.
func TestMailFollowsItsAddresses(t *testing.T) {
	ctx := context.Background()
	own := netip.MustParseAddr("203.0.113.30")
	e := newFollowingEnv(t,
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared},
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: netip.MustParseAddr("203.0.113.25"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressMail},
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: own, Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated},
	)
	acme, other := e.Account(t), e.Account(t)
	acmeDomain, otherDomain := store.NewID(Domain.Info().Prefix), store.NewID(Domain.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Two domains", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: kindDomain, ID: acmeDomain, Scope: acme, Spec: modulestest.JSON(t, DomainSpec{Name: "example.com"})},
		{Op: changeset.OpCreate, Kind: kindDomain, ID: otherDomain, Scope: other, Spec: modulestest.JSON(t, DomainSpec{Name: "example.org"})},
	}})
	srv, err := serverOf(ctx, e.Store)
	if err != nil || srv == nil {
		t.Fatalf("no mail server: %v", err)
	}
	e.srv = srv.ID
	spec := srv.Spec
	spec.Hostname = "mail.example.net"
	e.MustApply(t, changeset.Request{Title: "Name the mail server", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: kindServer, ID: srv.ID, Spec: modulestest.JSON(t, spec),
	}}})
	// The hostname leads to the shared address and to the server's own for
	// outgoing mail, which greets other servers with it.
	eventually(t, "the hostname to lead to the shared address and the one for mail", func() bool {
		return slices.Equal(e.hostAddresses(), []string{"203.0.113.10", "203.0.113.25"})
	})
	for _, id := range []store.ID{acmeDomain, otherDomain} {
		eventually(t, "the SPF record of "+id.String()+" to name the address for mail", func() bool {
			return strings.Contains(e.spf(id), "ip4:203.0.113.25")
		})
	}

	owner := capabilities.Owner{ID: acme.ID, Kind: "core.account", Scope: acme}
	if _, err := e.addrs.Assign(ctx, e.Store, capabilities.AddressRequest{Owner: owner, Role: capabilities.AddressMail, Address: own}); err != nil {
		t.Fatal(err)
	}
	e.assigned(t, capabilities.AddressAssignment{Address: own.String(), Role: string(capabilities.AddressMail), Owner: acme.ID})
	eventually(t, "acme's SPF record to name its address", func() bool { return strings.Contains(e.spf(acmeDomain), "ip4:203.0.113.30") })
	eventually(t, "acme's mail to leave from its address", func() bool { return e.transport(t, "example.com") == "smtp-203-0-113-30:" })
	eventually(t, "the hostname to lead to acme's address", func() bool {
		return slices.Equal(e.hostAddresses(), []string{"203.0.113.10", "203.0.113.25", "203.0.113.30"})
	})
	eventually(t, "Postfix to have a transport for acme's address", func() bool {
		return strings.Contains(string(readFile(t, e.Env, "/etc/postfix/master.cf")), "smtp_bind_address=203.0.113.30")
	})
	if spf := e.spf(otherDomain); strings.Contains(spf, "203.0.113.30") || !strings.Contains(spf, "ip4:203.0.113.25") {
		t.Errorf("the other account's SPF record is %q", spf)
	}
	if got := e.transport(t, "example.org"); got != "" {
		t.Errorf("the other account's mail leaves by %q", got)
	}
	// The domain says what it needs once it is reconciled again, which
	// isn't a job Settle would wait for.
	eventually(t, "the records acme's domain says it needs to name its address", func() bool {
		d, err := Domain.Get(ctx, e.Store, acmeDomain)
		return err == nil && strings.Contains(publishedSPF(d.Status), "ip4:203.0.113.30")
	})

	if _, err := e.addrs.Release(ctx, e.Store, acme.ID); err != nil {
		t.Fatal(err)
	}
	e.assigned(t, capabilities.AddressAssignment{Address: own.String(), Role: string(capabilities.AddressDedicated), Previous: acme.ID})
	eventually(t, "acme's SPF record to name the server's address again", func() bool {
		spf := e.spf(acmeDomain)
		return strings.Contains(spf, "ip4:203.0.113.25") && !strings.Contains(spf, "203.0.113.30")
	})
	eventually(t, "acme's mail to leave from the server's address again", func() bool { return e.transport(t, "example.com") == "" })
	eventually(t, "the hostname to leave acme's address", func() bool {
		return slices.Equal(e.hostAddresses(), []string{"203.0.113.10", "203.0.113.25"})
	})
	eventually(t, "Postfix to drop acme's address", func() bool {
		return !strings.Contains(string(readFile(t, e.Env, "/etc/postfix/master.cf")), "smtp_bind_address=203.0.113.30")
	})
}

// An address dedicated to one account's outgoing mail is that account's
// alone: another account's domain can't name it, and the mail of a domain
// that names it anyway leaves from its own account's address or the
// server's. TestAnAddressThatChangesHands follows a domain whose address
// goes to another account after it named it.
func TestAnotherAccountsAddressForMail(t *testing.T) {
	ctx := context.Background()
	taken := netip.MustParseAddr("203.0.113.30")
	e := newFollowingEnv(t,
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared},
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: netip.MustParseAddr("203.0.113.25"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressMail},
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: taken, Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated},
	)
	acme, other := e.Account(t), e.Account(t)
	if _, err := e.addrs.Assign(ctx, e.Store, capabilities.AddressRequest{
		Owner: capabilities.Owner{ID: acme.ID, Kind: "core.account", Scope: acme}, Role: capabilities.AddressMail, Address: taken,
	}); err != nil {
		t.Fatal(err)
	}
	otherDomain := store.NewID(Domain.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Domains", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: kindDomain, ID: otherDomain, Scope: other, Spec: modulestest.JSON(t, DomainSpec{Name: "example.org", OutboundAddress: "203.0.113.25"})},
		{Op: changeset.OpCreate, Kind: kindDomain, Scope: acme, Spec: modulestest.JSON(t, DomainSpec{Name: "example.com", OutboundAddress: taken.String()})},
	}})
	if got := e.transport(t, "example.com"); got != "smtp-203-0-113-30:" {
		t.Errorf("acme's domain naming its own address leaves by %q", got)
	}

	// Naming acme's address is refused, for a new domain and for one that
	// changes which address it names, while an update that leaves the name
	// as it was goes through.
	_, err := e.Submit(t, changeset.Request{Title: "Another domain", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: kindDomain, Scope: other, Spec: modulestest.JSON(t, DomainSpec{Name: "example.net", OutboundAddress: taken.String()})},
	}})
	if !i18n.ErrInvalid.Is(err) || !strings.Contains(fieldsOf(err), "spec.outboundAddress") {
		t.Fatalf("naming another account's address = %v %s", err, fieldsOf(err))
	}
	d, err := Domain.Get(ctx, e.Store, otherDomain)
	if err != nil {
		t.Fatal(err)
	}
	moved := d.Spec
	moved.OutboundAddress = taken.String()
	if _, err := e.Submit(t, changeset.Request{Title: "Leave from acme's address", Changes: []changeset.Change{
		{Op: changeset.OpUpdate, Kind: kindDomain, ID: otherDomain, Spec: modulestest.JSON(t, moved)},
	}}); !i18n.ErrInvalid.Is(err) {
		t.Fatalf("moving to another account's address = %v", err)
	}
	limited := d.Spec
	limited.SendPerHour = 50
	e.MustApply(t, changeset.Request{Title: "Limit the domain", Changes: []changeset.Change{
		{Op: changeset.OpUpdate, Kind: kindDomain, ID: otherDomain, Spec: modulestest.JSON(t, limited)},
	}})

	addrs := []capabilities.NetworkAddress{
		{IP: netip.MustParseAddr("203.0.113.25"), Role: capabilities.AddressMail},
		{IP: taken, Role: capabilities.AddressMail, Owner: acme.ID},
	}
	for _, tc := range []struct {
		name  string
		scope store.Scope
		want  string
	}{
		{"another account's domain", other, "203.0.113.25"},
		{"the account's own domain", acme, taken.String()},
		{"the server's own domain", store.ServerScope(), "203.0.113.25"},
	} {
		if a, ok := outboundOf(addrs, DomainSpec{OutboundAddress: taken.String()}, tc.scope); !ok || a.IP.String() != tc.want {
			t.Errorf("%s naming acme's address leaves from %v, want %s", tc.name, a.IP, tc.want)
		}
	}
}

// A domain whose address for outgoing mail goes to another account keeps
// naming it, and its owners keep changing its other settings, while its
// mail leaves from elsewhere: here, without an address of its account's
// or the server's for outgoing mail, from the default route's address,
// which its status, its records and its checklist say.
func TestAnAddressThatChangesHands(t *testing.T) {
	ctx := context.Background()
	moving := netip.MustParseAddr("203.0.113.31")
	e := newFollowingEnv(t,
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared},
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: moving, Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated},
	)
	acme, other := e.Account(t), e.Account(t)
	give := func(to store.Scope) {
		t.Helper()
		if _, err := e.addrs.Assign(ctx, e.Store, capabilities.AddressRequest{
			Owner: capabilities.Owner{ID: to.ID, Kind: "core.account", Scope: to}, Role: capabilities.AddressMail, Address: moving,
		}); err != nil {
			t.Fatal(err)
		}
		e.assigned(t, capabilities.AddressAssignment{Address: moving.String(), Role: string(capabilities.AddressMail), Owner: to.ID})
	}
	give(other)
	domain := store.NewID(Domain.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Leave from the account's address", Actor: owner(other), Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: kindDomain, ID: domain, Scope: other, Spec: modulestest.JSON(t, DomainSpec{Name: "example.org", OutboundAddress: moving.String()})},
	}})
	e.Settle(t)
	if got := e.transport(t, "example.org"); got != "smtp-203-0-113-31:" {
		t.Fatalf("the domain's mail leaves by %q", got)
	}
	status := func() DomainStatus {
		t.Helper()
		d, err := Domain.Get(ctx, e.Store, domain)
		if err != nil {
			t.Fatal(err)
		}
		return d.Status
	}
	if st := status(); st.Outbound != moving.String() || st.Elsewhere {
		t.Fatalf("the domain's status says its mail leaves from %q, elsewhere %v", st.Outbound, st.Elsewhere)
	}

	// The address goes to acme.
	if _, err := e.addrs.Release(ctx, e.Store, other.ID); err != nil {
		t.Fatal(err)
	}
	e.assigned(t, capabilities.AddressAssignment{Address: moving.String(), Role: string(capabilities.AddressDedicated), Previous: other.ID})
	give(acme)
	eventually(t, "the domain's mail to leave from the default route's address", func() bool {
		st := status()
		return e.transport(t, "example.org") == "" && st.Outbound == "" && st.Elsewhere
	})
	eventually(t, "the domain's SPF record to leave acme's address", func() bool {
		spf := e.spf(domain)
		return spf != "" && !strings.Contains(spf, moving.String())
	})
	d, err := Domain.Get(ctx, e.Store, domain)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.mod.outboundAddress(ctx, e.Store, d).String(); got != "203.0.113.10" {
		t.Errorf("the checklist looks at %s, not the default route's address", got)
	}

	// Its owners change its other settings and keep the address it names.
	limited := d.Spec
	limited.SendPerHour = 50
	cs, err := e.Submit(t, changeset.Request{Title: "Limit the domain", Actor: owner(other), Changes: []changeset.Change{
		{Op: changeset.OpUpdate, Kind: kindDomain, ID: domain, Spec: modulestest.JSON(t, limited)},
	}})
	switch {
	case err != nil:
		t.Fatalf("changing the domain's other settings = %v %s", err, fieldsOf(err))
	case cs.State != changeset.StateApplied:
		t.Fatalf("changing the domain's other settings ended %s: %s", cs.State, cs.Error)
	}
	if got := e.transport(t, "example.org"); got != "" {
		t.Errorf("after the change, the domain's mail leaves by %q", got)
	}
}

// Mail leaves from the address an account is given even when the records
// that follow it can't be moved, as while the zones refuse changes:
// Postfix's transports come from the assignments, not from the records.
func TestMailFollowsItsAddressesWhenItsRecordsCantMove(t *testing.T) {
	ctx := context.Background()
	own := netip.MustParseAddr("203.0.113.30")
	e := newFollowingEnv(t,
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared},
		capabilities.NetworkAddress{ID: store.NewID("addr"), IP: own, Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated},
	)
	acme := e.Account(t)
	domain := store.NewID(Domain.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "A domain", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: kindDomain, ID: domain, Scope: acme, Spec: modulestest.JSON(t, DomainSpec{Name: "example.com"})},
	}})
	e.quiet(t)
	if got := e.transport(t, "example.com"); got != "" {
		t.Fatalf("before the address, the domain's mail leaves by %q", got)
	}
	before := e.spf(domain)

	// Set while nothing runs, and read by what the assignment sets off.
	e.dns.Err = errors.New("the zones refuse changes")
	if _, err := e.addrs.Assign(ctx, e.Store, capabilities.AddressRequest{
		Owner: capabilities.Owner{ID: acme.ID, Kind: "core.account", Scope: acme}, Role: capabilities.AddressMail, Address: own,
	}); err != nil {
		t.Fatal(err)
	}
	e.assigned(t, capabilities.AddressAssignment{Address: own.String(), Role: string(capabilities.AddressMail), Owner: acme.ID})
	eventually(t, "acme's mail to leave from its address", func() bool { return e.transport(t, "example.com") == "smtp-203-0-113-30:" })
	if got := e.spf(domain); got != before {
		t.Errorf("the SPF record moved although the zones refused it: %q", got)
	}
}

// fieldsOf lists the paths of an error's invalid fields.
func fieldsOf(err error) string {
	var out []string
	for _, f := range i18n.From(err).Fields {
		out = append(out, f.Path)
	}
	return strings.Join(out, ", ")
}
