package network

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
// the module starts, with a record of the addresses the server has. The
// firewall comes in a change set of its own, so nothing about the server's
// names or addresses can keep it from being set up. The addresses are
// recorded as configured elsewhere, so nothing about the network changes
// until someone asks for it. What the change sets don't carry out goes to
// the reconcile queue, which tries it again.
func (m *Module) ensureSetUp(ctx context.Context, svc *modules.Services) error {
	fw, err := singleton(ctx, svc.Store, Firewall)
	if err != nil {
		return err
	}
	settings, err := singleton(ctx, svc.Store, Settings)
	if err != nil {
		return err
	}
	var errs []error
	var made []*changeset.ChangeSet
	if fw == nil {
		cs, err := m.setUpFirewall(ctx, svc)
		if err != nil {
			errs = append(errs, fmt.Errorf("setting up the firewall: %w", err))
		} else {
			made = append(made, cs)
		}
	}
	if settings == nil {
		cs, err := m.setUpSettings(ctx, svc)
		if err != nil {
			errs = append(errs, fmt.Errorf("recording the server's names and addresses: %w", err))
		} else {
			made = append(made, cs)
		}
	}
	for _, cs := range made {
		m.queueWhatFailed(ctx, svc, cs)
	}
	return errors.Join(errs...)
}

// queueWhatFailed waits for the job of a change set the module made on its
// own, and hands the changes it didn't carry out to the reconcile queue,
// which tries them again with a growing wait. A change set's job stops at
// the first change that fails and leaves trying again to whoever asked for
// it, and nobody asked for these: while nftables can't be installed because
// the package lists can't be downloaded yet, the firewall would otherwise
// wait for the next resync, and the addresses recorded after the first
// wouldn't be tried until then.
func (m *Module) queueWhatFailed(ctx context.Context, svc *modules.Services, cs *changeset.ChangeSet) {
	if cs == nil || cs.Job == "" || svc.Jobs == nil || svc.Modules == nil {
		return
	}
	if _, err := svc.Jobs.Wait(ctx, cs.Job); err != nil {
		if ctx.Err() == nil {
			svc.Log.Warn("waiting for the network module's first changes", "changeSet", cs.ID, "error", err)
		}
		return
	}
	final, err := svc.Pipeline.Get(ctx, cs.ID)
	if err != nil {
		if ctx.Err() == nil {
			svc.Log.Warn("reading how the network module's first changes went", "changeSet", cs.ID, "error", err)
		}
		return
	}
	if final.State != changeset.StateFailed {
		return
	}
	for _, c := range final.Changes {
		if c.State != changeset.ChangeDone {
			svc.Modules.Enqueue(c.ID, "the network module's first start couldn't apply it")
		}
	}
}

// setUpFirewall makes the firewall, which lets SSH in on the port sshd
// listens on.
func (m *Module) setUpFirewall(ctx context.Context, svc *modules.Services) (*changeset.ChangeSet, error) {
	ssh, err := SSHPorts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	access := SSHAccess{Port: defaultSSHPort}
	if len(ssh.Ports) > 0 {
		access.Port = ssh.Ports[0]
		for _, p := range ssh.Ports[1:] {
			if p != access.Port && !slices.Contains(access.Ports, p) {
				access.Ports = append(access.Ports, p)
			}
		}
	}
	spec, err := json.Marshal(FirewallSpec{SSH: access})
	if err != nil {
		return nil, err
	}
	return svc.Pipeline.Submit(ctx, changeset.Request{Actor: systemActor, Title: "Set up the firewall", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: Firewall.Name(), Scope: store.ServerScope(), Spec: spec},
	}})
}

// setUpSettings records the server's names and, unless some were recorded
// already, the addresses it has.
func (m *Module) setUpSettings(ctx context.Context, svc *modules.Services) (*changeset.ChangeSet, error) {
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	host, domain := hostNames(facts.Hostname, facts.FQDN)
	raw, err := json.Marshal(SettingsSpec{Hostname: host, Domain: domain, Blocklists: defaultBlocklists, MailProbe: defaultMailProbe})
	if err != nil {
		return nil, err
	}
	changes := []changeset.Change{{Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(), Spec: raw}}
	existing, err := listAll(ctx, svc.Store, Address)
	if err != nil {
		return nil, err
	}
	if len(existing) == 0 {
		state, err := agent.GetNetworkState.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		for _, spec := range discoveredAddresses(state) {
			raw, err := json.Marshal(spec)
			if err != nil {
				return nil, err
			}
			changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: raw})
		}
	}
	return svc.Pipeline.Submit(ctx, changeset.Request{Actor: systemActor, Title: "Record the server's network", Changes: changes})
}

// hostNames turns what the server is called now into the network
// settings' names: the host name alone, in lowercase, and the domain it is
// in, whether /etc/hostname holds the fully qualified name, as some
// installers write it, or the host name alone. A name that isn't a host
// name is made into one, so the settings are made whatever was there.
func hostNames(hostname, fqdn string) (host, domain string) {
	clean := func(s string) string { return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".") }
	hostname, fqdn = clean(hostname), clean(fqdn)
	host, rest, dotted := strings.Cut(hostname, ".")
	switch {
	case dotted:
		domain = rest
	default:
		if d, ok := strings.CutPrefix(fqdn, host+"."); ok {
			domain = d
		}
	}
	host = hostLabel(host)
	if !validDomain(domain) || len(host)+1+len(domain) > 253 {
		domain = ""
	}
	return host, domain
}

// hostLabel makes a host name of a name: lowercase letters, digits and
// hyphens, at most 63 of them, starting and ending with a letter or digit.
func hostLabel(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 63 {
		out = strings.TrimRight(out[:63], "-")
	}
	if out == "" {
		return "server"
	}
	return out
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

// changeEnd is how a network change waiting to be kept ended.
type changeEnd int

const (
	// endKept: someone kept it from the panel.
	endKept changeEnd = iota
	// endTimedOut: nobody kept it in time, so the agent went back.
	endTimedOut
	// endUndone: someone went back to the configuration before by hand.
	endUndone
)

// changeEnded is how a network change that waited to be kept ended, and
// which files it put on probation, as the fingerprint they were applied
// with names them.
type changeEnded struct {
	How         changeEnd
	Fingerprint string
	At          time.Time
}

// changeEndData is the data of the agent's reports of how a network change
// ended.
type changeEndData struct {
	Token       string `json:"token"`
	Fingerprint string `json:"fingerprint"`
	Undone      bool   `json:"undone"`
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
			var data changeEndData
			if len(e.Data) > 0 {
				_ = json.Unmarshal(e.Data, &data)
			}
			end := changeEnded{How: endTimedOut, Fingerprint: data.Fingerprint, At: e.Time}
			switch {
			case e.Type == "core.network.confirmed":
				end.How = endKept
			case data.Undone:
				end.How = endUndone
			}
			m.recordOutcome(ctx, end)
		}
	}
}

// clusterMoved is the event the cluster module sends when something runs
// on another of its servers from then on, or on the panel's own again.
const clusterMoved = "cluster.resource.moved"

// followMoves has the opening of what moves between the cluster's servers
// reconciled again at once, so this server's firewall opens and routes for
// it only while it runs here, and the opening says when it routes for
// what runs elsewhere.
func (m *Module) followMoves(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Events == nil || svc.Modules == nil {
		return
	}
	sub := svc.Events.Subscribe(events.Filter{Types: []string{clusterMoved}}, 64)
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-sub.C:
			if !ok {
				return
			}
			o, err := openingOf(ctx, svc.Store, e.Subject)
			if err != nil {
				svc.Log.Warn("finding the openings of what moved to another server", "resource", e.Subject, "error", err)
				continue
			}
			if o != nil {
				svc.Modules.Enqueue(o.ID, "what it is for moved to another server of the cluster")
			}
		}
	}
}

// undoneLately is how long after someone undid a change by hand the agent's
// report of it going back is taken for the same thing.
const undoneLately = 2 * time.Minute

// recordOutcome records that the configuration a change put on probation
// was kept or went back. The fingerprint is the one the files were applied
// with, never what the resources describe by the time the outcome arrives:
// a change made meanwhile is in the store already, and recording it as kept
// would apply it later without a countdown of its own. A report without a
// fingerprint records nothing, so what it was about is tried on probation
// again. A report older than what is recorded, such as the agent's event
// arriving after the panel's own keep, changes nothing.
func (m *Module) recordOutcome(ctx context.Context, end changeEnded) {
	svc := m.services()
	if svc == nil {
		return
	}
	defer m.enqueueNetwork("a network change was kept or went back")
	if end.Fingerprint == "" {
		svc.Log.Warn("a network change ended without saying which configuration it was, so nothing is recorded")
		return
	}
	at := end.At.UTC()
	if end.At.IsZero() {
		at = time.Now().UTC()
	}
	hash := end.Fingerprint
	if err := m.setSettingsStatus(ctx, "outcome", func(st *SettingsStatus) {
		switch end.How {
		case endKept:
			if st.ConfirmedAt != nil && at.Before(*st.ConfirmedAt) {
				return
			}
			st.Confirmed, st.ConfirmedAt = hash, &at
			if st.RolledBack == hash {
				st.RolledBack, st.RolledBackAt, st.Undone = "", nil, false
			}
		case endUndone:
			st.RolledBack, st.RolledBackAt, st.Undone = hash, &at, true
		case endTimedOut:
			if st.RolledBackAt != nil && at.Before(*st.RolledBackAt) {
				return
			}
			// The agent reports going back after someone undid the change
			// too, which is what was recorded then.
			if st.Undone && st.RolledBack == hash && st.RolledBackAt != nil && at.Sub(*st.RolledBackAt) < undoneLately {
				return
			}
			st.RolledBack, st.RolledBackAt, st.Undone = hash, &at, false
		}
	}); err != nil {
		svc.Log.Warn("recording how a network change ended", "error", err)
	}
}

// desiredFingerprint is the fingerprint of the networkd configuration the
// resources describe, as what was kept and rolled back are recorded by.
func (m *Module) desiredFingerprint(ctx context.Context, rd store.Reader) (string, error) {
	r, err := m.renderNetworkd(ctx, rd)
	return r.hash, err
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
