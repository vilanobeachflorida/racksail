package network

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// ensureSetUp makes the firewall and the network settings the first time
// the module starts, with a record of the addresses the server has, in one
// change set. The addresses are recorded as configured elsewhere, so
// nothing about the network changes until someone asks for it.
func (m *Module) ensureSetUp(ctx context.Context, svc *modules.Services) error {
	fw, err := singleton(ctx, svc.Store, Firewall)
	if err != nil {
		return err
	}
	settings, err := singleton(ctx, svc.Store, Settings)
	if err != nil {
		return err
	}
	if fw != nil && settings != nil {
		return nil
	}
	var changes []changeset.Change
	if fw == nil {
		spec, err := json.Marshal(FirewallSpec{SSH: SSHAccess{Port: defaultSSHPort}})
		if err != nil {
			return err
		}
		changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: Firewall.Name(), Scope: store.ServerScope(), Spec: spec})
	}
	if settings == nil {
		facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			return err
		}
		spec := SettingsSpec{Hostname: facts.Hostname, Blocklists: defaultBlocklists, MailProbe: defaultMailProbe}
		if domain, ok := strings.CutPrefix(facts.FQDN, facts.Hostname+"."); ok && validDomain(domain) {
			spec.Domain = domain
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(), Spec: raw})
		// The first start also records the server's addresses, unless some
		// were recorded already.
		existing, err := listAll(ctx, svc.Store, Address)
		if err != nil {
			return err
		}
		if len(existing) == 0 {
			state, err := agent.GetNetworkState.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
			if err != nil {
				return err
			}
			for _, spec := range discoveredAddresses(state) {
				raw, err := json.Marshal(spec)
				if err != nil {
					return err
				}
				changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: raw})
			}
		}
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{Actor: systemActor, Title: "Set up the network", Changes: changes})
	return err
}

// discoveredAddresses turns the addresses the server has into records:
// the first IPv4 and IPv6 address of the interface the default route
// leaves through are shared, and the others free to dedicate. Addresses
// of bridges something else made, such as a container engine's, and
// link-local ones are left out.
func discoveredAddresses(state agent.NetworkState) []AddressSpec {
	uplink := map[bool]string{}
	for _, r := range state.Routes {
		if r.Table == 0 && (r.Destination == "0.0.0.0/0" || r.Destination == "::/0") && r.Interface != "" {
			v4 := r.Destination == "0.0.0.0/0"
			if _, ok := uplink[v4]; !ok {
				uplink[v4] = r.Interface
			}
		}
	}
	var out []AddressSpec
	shared := map[bool]bool{}
	ifaces := slices.Clone(state.Interfaces)
	// The uplink's addresses come first, so they are the shared ones.
	slices.SortStableFunc(ifaces, func(a, b system.Interface) int {
		ua, ub := a.Name == uplink[true] || a.Name == uplink[false], b.Name == uplink[true] || b.Name == uplink[false]
		switch {
		case ua && !ub:
			return -1
		case ub && !ua:
			return 1
		}
		return a.Index - b.Index
	})
	for _, ifc := range ifaces {
		if ifc.Type != "ether" && ifc.Type != "bond" && ifc.Type != "vlan" {
			continue
		}
		for _, a := range ifc.Addresses {
			p, err := netip.ParsePrefix(a.CIDR)
			if err != nil || a.Scope != "global" || p.Addr().IsLinkLocalUnicast() || p.Addr().IsLoopback() {
				continue
			}
			v4 := p.Addr().Unmap().Is4()
			role := capabilities.AddressDedicated
			if !shared[v4] && ifc.Name == uplink[v4] {
				role, shared[v4] = capabilities.AddressShared, true
			}
			out = append(out, AddressSpec{
				Address: p.Addr().Unmap().String(), Prefix: p.Bits(), Interface: ifc.Name, External: true, Role: role,
			})
		}
	}
	// A server without a default route still shares its first addresses.
	for _, v4 := range []bool{true, false} {
		if shared[v4] {
			continue
		}
		for i := range out {
			if a, _ := netip.ParseAddr(out[i].Address); a.Is4() == v4 {
				out[i].Role, shared[v4] = capabilities.AddressShared, true
				break
			}
		}
	}
	return out
}

// watchStore follows what the firewall depends on outside the module's
// own resources: which modules are active, whose ports it opens, and
// accounts' user IDs, for their outbound addresses.
func (m *Module) watchStore(ctx context.Context) {
	svc := m.services()
	if svc == nil {
		return
	}
	w := svc.Store.Watch(store.WatchFilter{Kinds: []string{modules.Kind.Name(), account.Kind.Name()}}, 256)
	defer w.Close()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	pending := false
	for {
		select {
		case <-ctx.Done():
			return
		case n, ok := <-w.C:
			if !ok {
				return
			}
			if n.Op == store.NoticeStatus || n.Op == store.NoticeDeleted || n.Op == store.NoticePurged {
				pending = true
				timer.Reset(time.Second)
			}
		case <-timer.C:
			if pending {
				pending = false
				m.refreshFirewall("the modules or accounts changed")
			}
		}
	}
}

// followNetworkChanges records how a network change waiting to be kept
// ended, as the agent reports it: the configuration someone kept is put
// back without asking again, and one that was rolled back isn't tried
// again until it changes.
func (m *Module) followNetworkChanges(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	sub := svc.Events.Subscribe(events.Filter{Types: []string{"core.network.confirmed", "core.network.rolled_back"}}, 16)
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-sub.C:
			if !ok {
				return
			}
			m.recordOutcome(ctx, e.Type == "core.network.confirmed")
		}
	}
}

// recordOutcome records that the configuration the resources describe now
// was kept or rolled back.
func (m *Module) recordOutcome(ctx context.Context, kept bool) {
	svc := m.services()
	if svc == nil {
		return
	}
	hash, err := m.desiredFingerprint(ctx, svc.Store)
	if err != nil {
		svc.Log.Warn("working out the network configuration", "error", err)
		return
	}
	now := time.Now().UTC()
	if err := m.setSettingsStatus(ctx, func(st *SettingsStatus) {
		if kept {
			st.Confirmed, st.ConfirmedAt = hash, &now
			if st.RolledBack == hash {
				st.RolledBack, st.RolledBackAt = "", nil
			}
		} else {
			st.RolledBack, st.RolledBackAt = hash, &now
		}
	}); err != nil {
		svc.Log.Warn("recording how a network change ended", "error", err)
	}
	m.enqueueNetwork("a network change was kept or rolled back")
}

// desiredFingerprint is the fingerprint of the networkd configuration the
// resources describe.
func (m *Module) desiredFingerprint(ctx context.Context, rd store.Reader) (string, error) {
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return "", err
	}
	accounts, err := accountUIDs(ctx, rd)
	if err != nil {
		return "", err
	}
	nc, err := cfg.networkd(accounts)
	if err != nil {
		return "", err
	}
	nc, _, err = m.patchNetworkd(ctx, nc)
	if err != nil {
		return "", err
	}
	files, err := nc.Render()
	if err != nil {
		return "", err
	}
	return fingerprint(files), nil
}

// dailyFirst is how long after the module starts the daily checks first
// run, so they don't crowd the panel's start.
const dailyFirst = 5 * time.Minute

// daily runs the checks that keep their answers current: the countries'
// address lists while countries are blocked, the addresses' reverse DNS
// and blocklists, outgoing mail, and where failover addresses are routed.
func (m *Module) daily(ctx context.Context) {
	timer := time.NewTimer(dailyFirst)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		m.queueChecks(ctx)
		timer.Reset(24 * time.Hour)
	}
}

// queueChecks queues the daily checks as jobs, so they show with their
// progress and logs.
func (m *Module) queueChecks(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Jobs == nil {
		return
	}
	queue := func(typ, title string) {
		if _, err := svc.Jobs.Enqueue(ctx, typ, struct{}{}, jobOptions(title)); err != nil {
			svc.Log.Warn("queuing a network check", "job", typ, "error", err)
		}
	}
	if fw, err := singleton(ctx, svc.Store, Firewall); err == nil && fw != nil && len(fw.Spec.Countries) > 0 {
		queue(JobCountries, "Refresh the countries' address lists")
	}
	queue(JobAddresses, "Check the server's addresses")
	queue(JobMail, "Check that mail can leave the server")
	providers, err := listAll(ctx, svc.Store, FailoverProvider)
	if err == nil && svc.Modules != nil {
		for _, p := range providers {
			svc.Modules.Enqueue(p.ID, "daily check of the failover addresses")
		}
	}
}
