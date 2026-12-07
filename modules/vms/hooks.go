package vms

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// instancePoint is where hooks patch a machine's Incus instance before it
// is applied.
const instancePoint = hooks.Point("system.incus.instance")

// Hooks implements modules.HookProvider: what machines need of other
// modules, their bridges, firewall openings, storage volumes and web
// interfaces, joins their change sets; changes that name what isn't
// there are refused; and machines waiting for a bridge start once a change
// set made it.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.keep(svc)
	if svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil {
		// The point's patches are checked as the agent would check the
		// instance, and may not move it to another name, owner or pool.
		_ = svc.Hooks.Registry.DeclareConfig(hooks.ConfigService{
			Point: instancePoint, Description: "Patches to a machine's Incus instance before it is applied: its config keys and devices, within what Racksail allows.",
			Check: func(ctx context.Context, doc map[string]any) error {
				spec, err := specFromDoc(doc)
				if err != nil {
					return err
				}
				return spec.Validate()
			},
			Invariants: []hooks.Invariant{
				hooks.KeepValue("name", "the instance's name"), hooks.KeepValue("type", "whether it is a virtual machine"),
				hooks.KeepValue("owner", "the machine it belongs to"), hooks.KeepValue("pool", "where its disks are"),
				hooks.KeepValue("source", "what it is made from"),
			},
		})
	}
	owner := "module:vms"
	contribute := func(op string) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(Machine.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Virtual machines",
			OnModify: func(ctx context.Context, c *hooks.Context) error { return m.contribute(ctx, c, op) },
		}
	}
	return []hooks.Registration{
		contribute("create"), contribute("update"), contribute("delete"),
		{
			Point: hooks.Point("vms.machine.*.validate"), Kind: hooks.Validate, Owner: owner, Failure: hooks.Block, Deadline: 5 * time.Second,
			OnValidate: m.validateMachine,
		},
		{
			Point: hooks.KindPoint(ISO.Name(), "create", changeset.StageValidate), Kind: hooks.Validate, Owner: owner, Failure: hooks.Block, Deadline: 10 * time.Second,
			OnValidate: m.validateISOCreate,
		},
		{
			Point: hooks.KindPoint(ISO.Name(), "delete", changeset.StageValidate), Kind: hooks.Validate, Owner: owner, Failure: hooks.Block, Deadline: 5 * time.Second,
			OnValidate: m.validateISODelete,
		},
		{
			Point: hooks.Point("*.*.*.applied"), Kind: hooks.Observe, Owner: owner, Deadline: 10 * time.Second,
			OnObserve: m.applied,
		},
	}
}

// specFromDoc reads an instance back from the document hooks patched.
func specFromDoc(doc map[string]any) (system.InstanceSpec, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return system.InstanceSpec{}, err
	}
	var spec system.InstanceSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return system.InstanceSpec{}, fmt.Errorf("the patched instance isn't one: %w", err)
	}
	return spec, nil
}

// patchInstance offers a machine's instance to the hooks of its point.
func patchInstance(ctx context.Context, svc *modules.Services, spec system.InstanceSpec) (system.InstanceSpec, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return spec, err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return spec, err
	}
	res, err := svc.Hooks.PatchConfig(ctx, "incus", "instance", doc)
	if err != nil {
		return spec, err
	}
	if len(res.Applied) == 0 {
		return spec, nil
	}
	return specFromDoc(res.Config)
}

// contribute adds what a machine needs of other modules to its change
// set: bridges for its network cards, the firewall's forwards to it and a
// volume on a storage pool for its disks, and takes them away with it.
func (m *Module) contribute(ctx context.Context, c *hooks.Context, op string) error {
	svc := m.services()
	caps := capsOf(svc)
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	// Each card's bridge is planned with those of the cards and machines
	// before it in the change set, so two new bridges never take one name
	// or network, and machines that join or leave one bridge together
	// change it once.
	seen := plannedWith(rd, svc)
	added := contributions{cs: c.ChangeSet, at: map[store.ID]int{}}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		o := capabilities.Owner{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}
		if op == "delete" {
			changes, err := releaseAll(ctx, caps, seen, ch.ID)
			if err != nil {
				return err
			}
			if err := seen.add(ctx, changes); err != nil {
				return err
			}
			if err := added.add(changes); err != nil {
				return err
			}
			continue
		}
		var s MachineSpec
		if err := json.Unmarshal(ch.After, &s); err != nil {
			return err
		}
		var changes []changeset.Change
		planned := map[string]capabilities.NetworkBridge{}
		if len(s.Networks) > 0 {
			bridges, err := capabilities.Bridges.Get(caps)
			if err != nil {
				return ErrNoBridges.New("reason", reasonOf(err))
			}
			for _, n := range s.Networks {
				key := bridgeKey(n)
				if _, ok := planned[key]; ok {
					continue
				}
				plan, err := bridges.Ensure(ctx, seen, bridgeRequest(o, n))
				if err != nil {
					return err
				}
				if err := keptApart(ctx, rd, o, plan.Bridge); err != nil {
					return err
				}
				if err := seen.add(ctx, plan.Changes); err != nil {
					return err
				}
				changes = append(changes, plan.Changes...)
				planned[key] = plan.Bridge
			}
			if err := onTheirNetworks(s, planned); err != nil {
				return err
			}
			if o.Scope.Level != store.ScopeServer {
				after, err := assignAddresses(ctx, seen, ch, s, planned)
				if err != nil {
					return err
				}
				if after != nil {
					c.ChangeSet.Changes[i].After = after
					s = MachineSpec{}
					if err := json.Unmarshal(after, &s); err != nil {
						return err
					}
					// The machines after it take other addresses.
					seen.put(ch, after)
				}
			}
		}
		if op == "update" {
			more, err := leaveBridges(ctx, caps, seen, o, ch.Before, s, planned)
			if err != nil {
				return err
			}
			if err := seen.add(ctx, more); err != nil {
				return err
			}
			changes = append(changes, more...)
		}
		to, err := forwardAddresses(ctx, caps, rd, o, s)
		if err != nil {
			return err
		}
		if openings := forwardsOf(s, to); len(openings) > 0 || op == "update" {
			if fw, err := capabilities.Firewall.Get(caps); err == nil {
				more, err := fw.Open(ctx, rd, capabilities.OpeningsRequest{Owner: o, Openings: openings})
				if err != nil {
					return err
				}
				changes = append(changes, more...)
			} else if len(openings) > 0 {
				return err
			}
		}
		if op == "create" && s.StoragePool != "" {
			alloc, err := capabilities.Storage.Get(caps)
			if err != nil {
				return ErrStorageNeeded.New("reason", reasonOf(err))
			}
			plan, err := alloc.Allocate(ctx, rd, volumeRequest(o, s.StoragePool))
			if err != nil {
				return err
			}
			changes = append(changes, plan.Changes...)
		}
		if err := added.add(changes); err != nil {
			return err
		}
	}
	return nil
}

// contributions are the changes a hook added to its change set, by the
// resource each changes.
type contributions struct {
	cs *changeset.ChangeSet
	at map[store.ID]int
}

// add adds changes to the change set. A resource the hook changed already,
// as a bridge another machine of the change set joined or left, takes the
// newer spec in that change, or its delete when the last of its users
// left, since two changes of one resource at one revision can't both
// apply.
func (a contributions) add(changes []changeset.Change) error {
	var rest []changeset.Change
	for _, ch := range changes {
		if j, ok := a.at[ch.ID]; ok && ch.ID != "" {
			prev := &a.cs.Changes[j]
			switch {
			case ch.Op == changeset.OpUpdate && prev.Op != changeset.OpDelete:
				prev.After = ch.Spec
				continue
			case ch.Op == changeset.OpDelete && prev.Op == changeset.OpUpdate:
				prev.Op, prev.After = changeset.OpDelete, nil
				continue
			}
		}
		rest = append(rest, ch)
	}
	start := len(a.cs.Changes)
	if err := capabilities.Contribute(a.cs, rest); err != nil {
		return err
	}
	for j, ch := range rest {
		if ch.ID != "" {
			a.at[ch.ID] = start + j
		}
	}
	return nil
}

// planning is the state a change set leaves with what a hook planned so
// far on top, which the change set itself only has once the hook returns.
type planning struct {
	store.Reader
	overlay *store.Overlay
}

// plannedWith starts a planning on top of rd. Without the kinds, which
// the overlay's lists need, it is rd itself.
func plannedWith(rd store.Reader, svc *modules.Services) planning {
	if svc == nil || svc.Kinds == nil {
		return planning{Reader: rd}
	}
	ov := store.NewOverlay(rd, svc.Kinds)
	return planning{Reader: ov, overlay: ov}
}

// put puts a resource of the change set in the planning as a hook leaves
// it.
func (p planning) put(ch changeset.ResourceChange, after json.RawMessage) {
	if p.overlay == nil {
		return
	}
	p.overlay.Put(&store.Resource{Meta: store.Meta{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope, Server: ch.Server, Labels: ch.Labels}, Spec: after})
}

// add puts changes in the planning as the pipeline plans them.
func (p planning) add(ctx context.Context, changes []changeset.Change) error {
	if p.overlay == nil {
		return nil
	}
	for _, c := range changes {
		if c.ID == "" {
			continue
		}
		r := &store.Resource{Meta: store.Meta{ID: c.ID, Kind: c.Kind, Scope: c.Scope, Labels: c.Labels}, Spec: c.Spec}
		if c.Op != changeset.OpCreate {
			cur, err := p.overlay.Get(ctx, c.ID)
			if err != nil {
				return err
			}
			r = cur
			switch c.Op {
			case changeset.OpUpdate:
				r.Spec = c.Spec
			case changeset.OpDelete:
				now := time.Now().UTC()
				r.DeletedAt = &now
			}
		}
		p.overlay.Put(r)
	}
	return nil
}

// releaseAll returns the changes that take back what a machine had of
// other modules, of those that are on.
func releaseAll(ctx context.Context, caps *capabilities.Registry, rd store.Reader, id store.ID) ([]changeset.Change, error) {
	var out []changeset.Change
	if b, err := capabilities.Bridges.Get(caps); err == nil {
		more, err := b.Release(ctx, rd, id)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	if fw, err := capabilities.Firewall.Get(caps); err == nil {
		more, err := fw.Close(ctx, rd, id)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	if st, err := capabilities.Storage.Get(caps); err == nil {
		more, err := st.Release(ctx, rd, id, false)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	return out, nil
}

// forwardsOf is the firewall's forwards of the server's ports to a
// machine's NAT cards, on the server's addresses in to, or on every one
// when to is empty.
func forwardsOf(s MachineSpec, to []netip.Addr) []capabilities.FirewallOpening {
	var out []capabilities.FirewallOpening
	for _, n := range s.Networks {
		if n.Mode != "nat" || n.Address == "" {
			continue
		}
		pfx, err := netip.ParsePrefix(n.Address)
		if err != nil {
			continue
		}
		for _, f := range n.Forwards {
			port := f.ToPort
			if port == 0 {
				port = f.Port
			}
			o := capabilities.FirewallOpening{
				Name: fmt.Sprintf("%s-%s-%d", n.Name, f.Protocol, f.Port), Protocol: f.Protocol, Port: uint16(f.Port),
				Forward:     &capabilities.PortForward{Address: pfx.Addr(), Port: uint16(port)},
				Description: fmt.Sprintf("%s/%d to %s's port %d", strings.ToUpper(f.Protocol), f.Port, s.Name, port),
				To:          slices.Clone(to),
			}
			for _, from := range f.From {
				if p, err := netip.ParsePrefix(from); err == nil {
					o.From = append(o.From, p)
				}
			}
			out = append(out, o)
		}
	}
	return out
}

// forwardAddresses are the server's addresses a machine's forwards apply
// to: every one for the server's own machines, and only those dedicated
// to an account's machine or to its account otherwise, so an account
// can't take a port of the shared addresses from the server or from
// other accounts.
func forwardAddresses(ctx context.Context, caps *capabilities.Registry, rd store.Reader, o capabilities.Owner, s MachineSpec) ([]netip.Addr, error) {
	if o.Scope.Level == store.ScopeServer || !slices.ContainsFunc(s.Networks, func(n NIC) bool { return len(n.Forwards) > 0 }) {
		return nil, nil
	}
	refuse := func(why string) error {
		i := slices.IndexFunc(s.Networks, func(n NIC) bool { return len(n.Forwards) > 0 })
		f := s.Networks[i].Forwards[0]
		return ErrPortTaken.New("port", f.Protocol+"/"+strconv.Itoa(f.Port), "machine", s.Name, "reason", why)
	}
	alloc, err := capabilities.Addresses.Get(caps)
	if err != nil {
		return nil, refuse("an account's machine forwards ports only on an address dedicated to its account, which needs the network module: " + reasonOf(err))
	}
	addrs, err := alloc.For(ctx, rd, o)
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, a := range addrs {
		if a.Role == capabilities.AddressDedicated && (a.Owner == o.ID || a.Owner == o.Scope.ID) {
			out = append(out, a.IP)
		}
	}
	if len(out) == 0 {
		return nil, refuse("an account's machine forwards ports only on an address dedicated to its account, and it has none")
	}
	return out, nil
}

// serverPorts are the ports the server serves itself, by protocol and
// port, with what for: SSH, the edge's websites and the panel where the
// configuration has them listen, the hub servers reach the panel through,
// Incus's moves between servers and every module's.
func serverPorts(cfg config.Config) map[string]string {
	out := map[string]string{
		"tcp/22": "SSH",
		"tcp/" + strconv.Itoa(agent.DefaultHubPort): "the panel's hub",
		"tcp/" + strconv.Itoa(system.MigrationPort): "moving machines between servers",
	}
	listens := func(addr, fallback string) string {
		if _, port, err := net.SplitHostPort(addr); err == nil && port != "" {
			return port
		}
		return fallback
	}
	https := listens(cfg.Edge.HTTPS, "443")
	out["tcp/"+listens(cfg.Edge.HTTP, "80")] = "websites"
	out["tcp/"+https], out["udp/"+https] = "websites", "websites"
	out["tcp/"+listens(cfg.Panel.Listen, "8443")] = "the panel"
	for _, mod := range modules.Default().All() {
		man := mod.Manifest()
		for _, p := range man.Ports {
			if key := p.Protocol + "/" + strconv.Itoa(p.Port); out[key] == "" {
				out[key] = man.Name
			}
		}
	}
	return out
}

// checkForwards refuses forwards of ports that aren't the machine's to
// take: one the server serves itself, and one another machine on the
// same server forwards already on the same addresses.
func checkForwards(ctx context.Context, caps *capabilities.Registry, cfg config.Config, rd store.Reader, ch *changeset.ResourceChange, s MachineSpec) error {
	if !slices.ContainsFunc(s.Networks, func(n NIC) bool { return len(n.Forwards) > 0 }) {
		return nil
	}
	server := ch.Server
	mine, err := forwardAddresses(ctx, caps, rd, capabilities.Owner{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}, s)
	if err != nil {
		return err
	}
	others, err := listMachines(ctx, rd, nil)
	if err != nil {
		return err
	}
	type taken struct {
		machine string
		to      []netip.Addr
	}
	held := map[string][]taken{}
	for _, o := range others {
		if o.ID == ch.ID || o.Deleted() || o.Server != server || !slices.ContainsFunc(o.Spec.Networks, func(n NIC) bool { return len(n.Forwards) > 0 }) {
			continue
		}
		// What another machine took is checked against the addresses it
		// has now; an account that lost its address keeps nothing.
		to, err := forwardAddresses(ctx, caps, rd, capabilities.Owner{ID: o.ID, Kind: Machine.Name(), Scope: o.Scope}, o.Spec)
		if err != nil && o.Scope.Level == store.ScopeServer {
			return err
		}
		if err != nil {
			continue
		}
		for _, op := range forwardsOf(o.Spec, to) {
			key := op.Protocol + "/" + strconv.Itoa(int(op.Port))
			held[key] = append(held[key], taken{machine: o.Spec.Name, to: op.To})
		}
	}
	overlap := func(a, b []netip.Addr) bool {
		return len(a) == 0 || len(b) == 0 || slices.ContainsFunc(a, func(x netip.Addr) bool { return slices.Contains(b, x) })
	}
	reserved := serverPorts(cfg)
	for _, n := range s.Networks {
		for _, f := range n.Forwards {
			key := f.Protocol + "/" + strconv.Itoa(f.Port)
			if by := reserved[key]; by != "" {
				return ErrPortTaken.New("port", key, "machine", s.Name, "reason", "the server serves "+by+" on it")
			}
			for _, t := range held[key] {
				if overlap(mine, t.to) {
					return ErrPortTaken.New("port", key, "machine", s.Name, "reason", t.machine+" has it already")
				}
			}
		}
	}
	return nil
}

// validateMachine refuses a machine that names what isn't there or isn't
// the owner's: ISO images of the library, a machine to clone, a storage
// pool without the storage module.
func (m *Module) validateMachine(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != Machine.Name() || ch.Op == changeset.OpDelete || len(ch.After) == 0 {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var s MachineSpec
	if err := json.Unmarshal(ch.After, &s); err != nil {
		return err
	}
	// What hooks refuse is said in a message of its own, which the panel
	// shows as it is.
	for _, md := range s.Media {
		iso, err := ISO.Get(ctx, rd, md.ISO)
		if err != nil || !isoVisible(iso.Scope, ch.Scope) {
			return ErrISOMissing.New("iso", string(md.ISO))
		}
	}
	if ch.Op == changeset.OpCreate && s.Source.Type == "clone" {
		from, err := Machine.Get(ctx, rd, s.Source.Machine)
		switch {
		case err != nil || from.Scope != ch.Scope && ch.Scope.Level != store.ScopeServer:
			return ErrMachineMissing.New("machine", string(s.Source.Machine))
		case from.Spec.Type != s.Type:
			return ErrCloneType.New("machine", from.Spec.Name, "type", typeName(from.Spec.Type))
		case s.Source.Snapshot != "" && !slices.ContainsFunc(from.Status.Snapshots, func(sn Snapshot) bool { return sn.Name == s.Source.Snapshot }):
			return ErrSnapshotMissing.New("machine", from.Spec.Name, "snapshot", s.Source.Snapshot)
		}
	}
	caps := capsOf(m.services())
	if s.StoragePool != "" {
		if _, err := capabilities.Storage.Get(caps); err != nil {
			return ErrStorageNeeded.New("reason", reasonOf(err))
		}
	}
	if len(s.Networks) > 0 {
		if _, err := capabilities.Bridges.Get(caps); err != nil {
			return ErrNoBridges.New("reason", reasonOf(err))
		}
	}
	if err := checkAddresses(ctx, rd, ch, s); err != nil {
		return err
	}
	if err := checkAccountLimits(ctx, rd, ch, s); err != nil {
		return err
	}
	if err := m.checkDiskRoom(ctx, rd, ch, s); err != nil {
		return err
	}
	var cfg config.Config
	if svc := m.services(); svc != nil {
		cfg = svc.Config
	}
	return checkForwards(ctx, caps, cfg, rd, ch, s)
}

// checkAccountLimits keeps an account's machines, which Incus runs outside
// the account's slice, within the memory and CPUs its limits give all of
// its processes.
func checkAccountLimits(ctx context.Context, rd store.Reader, ch *changeset.ResourceChange, s MachineSpec) error {
	if ch.Scope.Level != store.ScopeAccount {
		return nil
	}
	acct, err := account.Kind.Get(ctx, rd, ch.Scope.ID)
	if err != nil {
		return nil
	}
	limits := acct.Spec.Limits
	if limits.MemoryMax <= 0 && limits.CPU <= 0 {
		return nil
	}
	others, err := listMachines(ctx, rd, nil)
	if err != nil {
		return err
	}
	memory, cpus := int64(s.MemoryMB)<<20, s.CPUs
	for _, o := range others {
		if o.ID != ch.ID && !o.Deleted() && o.Scope == ch.Scope {
			memory += int64(o.Spec.MemoryMB) << 20
			cpus += o.Spec.CPUs
		}
	}
	if limits.MemoryMax > 0 && memory > limits.MemoryMax {
		return ErrAccountLimit.New("total", fmt.Sprintf("%d MiB", memory>>20), "what", "memory", "limit", fmt.Sprintf("%d MiB", limits.MemoryMax>>20))
	}
	if limits.CPU > 0 && cpus*100 > limits.CPU {
		return ErrAccountLimit.New("total", strconv.Itoa(cpus), "what", "CPUs", "limit", strconv.FormatFloat(float64(limits.CPU)/100, 'f', -1, 64))
	}
	return nil
}

// checkAddresses refuses a card's fixed address that is no host's on its
// own prefix, and one another machine's card on the same kind of bridge of
// the same scope has, which would take that machine's traffic. Bridges of
// nat and isolated cards are each scope's own, so machines of other scopes
// are on other networks. Whether the address is in its bridge's network
// is checked by the plan, which knows the bridge (onTheirNetworks).
func checkAddresses(ctx context.Context, rd store.Reader, ch *changeset.ResourceChange, s MachineSpec) error {
	if !slices.ContainsFunc(s.Networks, func(n NIC) bool { return n.Address != "" }) {
		return nil
	}
	others, err := listMachines(ctx, rd, nil)
	if err != nil {
		return err
	}
	for _, n := range s.Networks {
		pfx, err := netip.ParsePrefix(n.Address)
		if err != nil {
			continue
		}
		if why := reservedOn(pfx, pfx.Addr()); why != nil {
			return refuseAddress(pfx.Addr(), n.Name, why)
		}
		for _, o := range others {
			if o.ID == ch.ID || o.Deleted() || o.Server != ch.Server || bridgeScope(o.Scope) != bridgeScope(ch.Scope) {
				continue
			}
			for _, on := range o.Spec.Networks {
				if op, err := netip.ParsePrefix(on.Address); err == nil && on.Mode == n.Mode && op.Addr() == pfx.Addr() {
					return refuseAddress(pfx.Addr(), n.Name, refusal{"why", "taken"})
				}
			}
		}
	}
	return nil
}

// bridgeScope is the scope whose nat and isolated bridges a machine of
// scope is on: its own account's or reseller's, or the server's.
func bridgeScope(scope store.Scope) store.Scope {
	if scope.Level == store.ScopeServer {
		return store.Scope{}
	}
	return scope
}

// refusal is why an address can't be a card's, as the params of
// vms.address_taken's message: why picks the words it says it with in
// each language, and the rest fill them. It is nil when the address can
// be the card's.
type refusal []any

// refuseAddress refuses addr as the address of a card, for why.
func refuseAddress(addr netip.Addr, card string, why refusal) error {
	return ErrAddressTaken.New(append([]any{"address", addr.String(), "card", card}, why...)...)
}

// reservedOn says why addr can't be a machine's own on sub, or nil when it
// can. The network and broadcast addresses are no host's, and the first
// host is the bridge's: the gateway and resolver every guest is given, so
// a guest holding it would take the other machines' traffic.
func reservedOn(sub netip.Prefix, addr netip.Addr) refusal {
	sub = sub.Masked()
	if (addr.Is4() && sub.Bits() > 30) || sub.Bits() > 126 {
		return nil
	}
	switch {
	case addr == sub.Addr():
		return refusal{"why", "network", "network", sub.String()}
	case addr == sub.Addr().Next():
		return refusal{"why", "gateway", "network", sub.String()}
	case addr.Is4() && addr == broadcastOf(sub):
		return refusal{"why", "broadcast", "network", sub.String()}
	}
	return nil
}

// broadcastOf is an IPv4 network's last address.
func broadcastOf(sub netip.Prefix) netip.Addr {
	a := sub.Masked().Addr().As4()
	v := binary.BigEndian.Uint32(a[:]) | (uint32(1)<<(32-sub.Bits()) - 1)
	binary.BigEndian.PutUint32(a[:], v)
	return netip.AddrFrom4(a)
}

// validateISOCreate takes an uploaded image only from an upload of the
// image's owner, of its size and checksum, once every piece of it is
// there.
func (m *Module) validateISOCreate(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != ISO.Name() || len(ch.After) == 0 {
		return nil
	}
	var s ISOSpec
	if err := json.Unmarshal(ch.After, &s); err != nil {
		return err
	}
	if rd, ok := store.ReaderFrom(ctx); ok {
		if err := checkDownloads(ctx, rd, ch, s); err != nil {
			return err
		}
	}
	svc := m.services()
	if s.Source.Type != "upload" || svc == nil || svc.Agent == nil {
		return nil
	}
	u, err := readUpload(ctx, svc, s.Source.Upload)
	if err != nil || u.Scope != ch.Scope {
		return ErrUploadMissing.New("upload", s.Source.Upload)
	}
	if u.SizeBytes != s.Source.SizeBytes {
		return ErrUploadMismatch.New("reason", fmt.Sprintf("the upload is of %d bytes, not %d", u.SizeBytes, s.Source.SizeBytes))
	}
	if u.SHA256 != "" && s.Source.SHA256 != "" && u.SHA256 != s.Source.SHA256 {
		return ErrUploadMismatch.New("reason", "its SHA-256 isn't the one the upload was started with")
	}
	st, err := uploadStatus(ctx, svc, u)
	if err != nil {
		return err
	}
	if !st.Complete {
		return ErrUploadIncomplete.New("missing", st.Chunks-len(st.Received), "chunks", st.Chunks)
	}
	return nil
}

// validateISODelete keeps an ISO image in the library while a machine has
// it in a CD drive or Windows media is made from it.
func (m *Module) validateISODelete(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	machines, err := listMachines(ctx, rd, nil)
	if err != nil {
		return err
	}
	var using []string
	for _, mc := range machines {
		if slices.ContainsFunc(mc.Spec.Media, func(md Media) bool { return md.ISO == ch.ID }) {
			using = append(using, mc.Spec.Name)
		}
	}
	isos, _, err := ISO.List(ctx, rd, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	for _, iso := range isos {
		if iso.Spec.Drivers == ch.ID && iso.ID != ch.ID {
			using = append(using, iso.Spec.Name)
		}
	}
	if len(using) == 0 {
		return nil
	}
	name := string(ch.ID)
	if iso, err := ISO.Get(ctx, rd, ch.ID); err == nil {
		name = iso.Spec.Name
	}
	return ErrISOInUse.New("iso", name, "machines", strings.Join(using, ", "))
}

// droppedBridges reports whether a machine no longer has a network card of
// a mode and uplink it had before.
func droppedBridges(before json.RawMessage, s MachineSpec) bool {
	var old MachineSpec
	if json.Unmarshal(before, &old) != nil {
		return false
	}
	keep := map[string]bool{}
	for _, n := range s.Networks {
		keep[bridgeKey(n)] = true
	}
	return slices.ContainsFunc(old.Networks, func(n NIC) bool { return !keep[bridgeKey(n)] })
}

// bridgeKey tells apart the bridges a machine's cards need: one for each
// mode, and for lan one for each interface it bridges.
func bridgeKey(n NIC) string { return n.Mode + "/" + n.Uplink }

// bridgeRequest asks for the bridge of a card. An account's or reseller's
// machine gets one of its own scope's, apart from the bridges the
// server's machines and other tenants' are on, so it can neither take
// another machine's address, such as one their DHCP server handed out,
// nor reach another tenant's machines.
func bridgeRequest(o capabilities.Owner, n NIC) capabilities.BridgeRequest {
	return capabilities.BridgeRequest{Owner: o, Mode: capabilities.BridgeMode(n.Mode), Uplink: n.Uplink, Separate: o.Scope.Level != store.ScopeServer}
}

// keptApart refuses a nat or isolated bridge that something of another
// scope is on: a guest on such a bridge reaches whatever else is on it, and
// could answer for an address its DHCP server gave another machine, so
// accounts' machines and the server's own never share one. A bridge on
// the local network bridges the server's own, which only the server's
// machines are on.
func keptApart(ctx context.Context, rd store.Reader, o capabilities.Owner, b capabilities.NetworkBridge) error {
	if b.Mode == capabilities.BridgeLAN {
		return nil
	}
	for _, u := range b.Users {
		if u == o.ID {
			continue
		}
		r, err := rd.Get(ctx, u)
		if store.ErrNotFound.Is(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !r.Deleted() && bridgeScope(r.Scope) != bridgeScope(o.Scope) {
			return ErrNoBridges.New("reason", "the bridge it gave "+b.Name+" is another account's or the server's too, and machines of different owners never share one")
		}
	}
	return nil
}

// onTheirNetworks refuses a card's fixed address outside the networks of
// the bridge it is on, that is the network's own, its gateway's or its
// broadcast address, or that the bridge's DHCP server hands out, as
// network.bridges says: a machine that leased it, or is yet to, would
// share it with the card, which could answer for it and take its traffic.
func onTheirNetworks(s MachineSpec, bridges map[string]capabilities.NetworkBridge) error {
	for _, n := range s.Networks {
		pfx, err := netip.ParsePrefix(n.Address)
		b, ok := bridges[bridgeKey(n)]
		if err != nil || !ok || len(b.Subnets) == 0 {
			continue
		}
		i := slices.IndexFunc(b.Subnets, func(sub netip.Prefix) bool { return sub.Contains(pfx.Addr()) })
		if i < 0 || b.Subnets[i].Bits() != pfx.Bits() {
			return refuseAddress(pfx.Addr(), n.Name, refusal{"why", "outside", "mode", n.Mode, "network", b.Subnets[0].Masked().String()})
		}
		if why := reservedOn(b.Subnets[i], pfx.Addr()); why != nil {
			return refuseAddress(pfx.Addr(), n.Name, why)
		}
		if why := leasedOn(b, pfx.Addr()); why != nil {
			return refuseAddress(pfx.Addr(), n.Name, why)
		}
	}
	return nil
}

// leasedOn says why addr can't be a fixed address on a bridge whose DHCP
// server hands it out, or nil when it can.
func leasedOn(b capabilities.NetworkBridge, addr netip.Addr) refusal {
	for _, r := range b.Leases {
		if r.Contains(addr) {
			return refusal{"why", "leased", "bridge", b.Name, "first", r.First.String(), "last", r.Last.String()}
		}
	}
	return nil
}

// leaveBridges takes a machine off the bridges its cards are no longer on:
// those of cards it dropped, and one its cards moved off, as an account's
// machine does from a bridge everyone shares to its account's own. A
// provider that can't take it off one bridge at a time has it released
// from every bridge only once it has no card left: releasing them all and
// ensuring the kept ones again in one change set would remove a bridge the
// machine still uses.
func leaveBridges(ctx context.Context, caps *capabilities.Registry, rd store.Reader, o capabilities.Owner, before json.RawMessage, s MachineSpec, kept map[string]capabilities.NetworkBridge) ([]changeset.Change, error) {
	alloc, err := capabilities.Bridges.Get(caps)
	if err != nil {
		return nil, nil
	}
	if len(s.Networks) == 0 {
		if !droppedBridges(before, s) {
			return nil, nil
		}
		return alloc.Release(ctx, rd, o.ID)
	}
	leaver, ok := alloc.(capabilities.BridgeLeaver)
	if !ok {
		return nil, nil
	}
	list, err := alloc.Bridges(ctx, rd)
	if err != nil {
		return nil, err
	}
	stay := map[store.ID]bool{}
	for _, b := range kept {
		stay[b.ID] = true
	}
	var out []changeset.Change
	for _, b := range list {
		if stay[b.ID] || !slices.Contains(b.Users, o.ID) {
			continue
		}
		more, err := leaver.Leave(ctx, rd, o.ID, b.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	return out, nil
}

// assignAddresses gives each NAT card of an account's machine without an
// address one of the account's own network that its DHCP server doesn't
// hand out: the one it had before, or else the first one no other
// machine's card has. It refuses an address outside that network. It
// returns the machine's spec as the change set then has it, which the
// preview shows, or nil when it stays as it was.
func assignAddresses(ctx context.Context, rd store.Reader, ch changeset.ResourceChange, s MachineSpec, bridges map[string]capabilities.NetworkBridge) (json.RawMessage, error) {
	var before MachineSpec
	if len(ch.Before) > 0 {
		_ = json.Unmarshal(ch.Before, &before)
	}
	others, err := listMachines(ctx, rd, nil)
	if err != nil {
		return nil, err
	}
	taken := map[netip.Addr]bool{}
	for _, o := range others {
		if o.ID == ch.ID || o.Deleted() || o.Server != ch.Server || o.Scope != ch.Scope {
			continue
		}
		for _, n := range o.Spec.Networks {
			if p, err := netip.ParsePrefix(n.Address); err == nil {
				taken[p.Addr()] = true
			}
		}
	}
	for _, n := range s.Networks {
		if p, err := netip.ParsePrefix(n.Address); err == nil {
			taken[p.Addr()] = true
		}
	}
	assigned := map[int]string{}
	for i, n := range s.Networks {
		if n.Mode != "nat" {
			continue
		}
		b := bridges[bridgeKey(n)]
		i4 := slices.IndexFunc(b.Subnets, func(p netip.Prefix) bool { return p.Addr().Is4() })
		if i4 < 0 {
			return nil, ErrNoBridges.New("reason", "the account's network has no IPv4 addresses")
		}
		sub := b.Subnets[i4].Masked()
		// One given is checked against the network (onTheirNetworks).
		if n.Address != "" {
			continue
		}
		addr, ok := previousAddress(before, n.Name, b, sub, taken)
		if !ok {
			addr, ok = freeAddress(b, sub, taken)
		}
		if !ok {
			return nil, ErrNetworkFull.New("network", sub.String(), "card", n.Name)
		}
		taken[addr] = true
		assigned[i] = netip.PrefixFrom(addr, sub.Bits()).String()
	}
	if len(assigned) == 0 {
		return nil, nil
	}
	return setAddresses(ch.After, assigned)
}

// previousAddress is the address a card of the same name had before, when
// it is still one of the network's own for fixed addresses, which the
// bridge b's DHCP server doesn't hand out, and nothing else took it since.
func previousAddress(before MachineSpec, card string, b capabilities.NetworkBridge, sub netip.Prefix, taken map[netip.Addr]bool) (netip.Addr, bool) {
	for _, n := range before.Networks {
		if n.Name != card {
			continue
		}
		p, err := netip.ParsePrefix(n.Address)
		if err == nil && p.Bits() == sub.Bits() && sub.Contains(p.Addr()) && fixable(b, sub, p.Addr()) && !taken[p.Addr()] {
			return p.Addr(), true
		}
	}
	return netip.Addr{}, false
}

// freeAddress is the first address of an IPv4 network that is no host's
// but the guests', after the gateway, that the bridge b's DHCP server
// doesn't hand out, and that nothing has taken.
func freeAddress(b capabilities.NetworkBridge, sub netip.Prefix, taken map[netip.Addr]bool) (netip.Addr, bool) {
	for a := sub.Addr(); sub.Contains(a); a = a.Next() {
		if fixable(b, sub, a) && !taken[a] {
			return a, true
		}
	}
	return netip.Addr{}, false
}

// fixable reports whether addr can be a card's fixed address on the bridge
// b's network sub: a guest's, and not one its DHCP server hands out.
func fixable(b capabilities.NetworkBridge, sub netip.Prefix, addr netip.Addr) bool {
	return reservedOn(sub, addr) == nil && leasedOn(b, addr) == nil
}

// setAddresses writes the addresses chosen for some cards, by their index,
// into a machine's spec, leaving the rest of it as it was written.
func setAddresses(raw json.RawMessage, assigned map[int]string) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	cards, _ := doc["networks"].([]any)
	for i, addr := range assigned {
		if i >= len(cards) {
			return nil, fmt.Errorf("the machine has no network card %d", i)
		}
		card, ok := cards[i].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("network card %d isn't an object", i)
		}
		card["address"] = addr
	}
	return json.Marshal(doc)
}

// waitRetry is how long a machine that waited for its bridge waits before
// it is started again.
const waitRetry = 30 * time.Second

// attempts keeps when each waiting machine was last started.
type attempts struct {
	mu   sync.Mutex
	last map[store.ID]time.Time
}

// due reports whether a waiting machine may be started again now, and
// notes that it is.
func (a *attempts) due(id store.ID, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if now.Sub(a.last[id]) < waitRetry {
		return false
	}
	if a.last == nil {
		a.last = map[store.ID]time.Time{}
	}
	a.last[id] = now
	return true
}

// applied follows what other changes leave machines with: the bridges
// machines waited for, and the addresses accounts' machines forward on.
func (m *Module) applied(ctx context.Context, c *hooks.Context) {
	m.startWaiting(ctx, c)
	m.refreshForwards(ctx, c)
}

// refreshForwards keeps the forwards of accounts' machines on the
// addresses their accounts still have. An account's machine forwards ports
// only on addresses dedicated to its account, so once the account loses
// one, which may then be another's, the forwards on it go; once it has
// none, they all do, until the machine's forwards are changed.
func (m *Module) refreshForwards(ctx context.Context, c *hooks.Context) {
	svc := m.services()
	if svc == nil || svc.Pipeline == nil || c.ChangeSet == nil {
		return
	}
	// Only a change to something other than machines and images can take
	// an address away from an account.
	if !slices.ContainsFunc(c.ChangeSet.Changes, func(ch changeset.ResourceChange) bool { return !strings.HasPrefix(ch.Kind, "vms.") }) {
		return
	}
	caps := capsOf(svc)
	fw, err := capabilities.Firewall.Get(caps)
	if err != nil {
		return
	}
	machines, err := listMachines(ctx, svc.Store, nil)
	if err != nil {
		return
	}
	for _, mc := range machines {
		if mc.Deleted() || mc.Scope.Level == store.ScopeServer || !slices.ContainsFunc(mc.Spec.Networks, func(n NIC) bool { return len(n.Forwards) > 0 }) {
			continue
		}
		o := capabilities.Owner{ID: mc.ID, Kind: Machine.Name(), Scope: mc.Scope}
		var want []capabilities.FirewallOpening
		if to, err := forwardAddresses(ctx, caps, svc.Store, o, mc.Spec); err == nil {
			want = forwardsOf(mc.Spec, to)
		}
		have, err := fw.Openings(ctx, svc.Store, mc.ID)
		if err != nil || sameOpenings(have, want) {
			continue
		}
		changes, err := fw.Open(ctx, svc.Store, capabilities.OpeningsRequest{Owner: o, Openings: want})
		if err == nil && len(changes) > 0 {
			_, err = svc.Pipeline.Submit(ctx, changeset.Request{
				Actor: auth.System("vms"), Title: "Keep the forwards of " + mc.Spec.Name + " on the addresses its account has",
				Changes: changes,
			})
		}
		if err != nil && svc.Log != nil {
			svc.Log.Warn("moving an account's machine's forwards off an address it lost", "machine", mc.Spec.Name, "error", err)
		}
	}
}

// sameOpenings reports whether two lists of openings let the same traffic
// in to the same places.
func sameOpenings(a, b []capabilities.FirewallOpening) bool {
	key := func(o capabilities.FirewallOpening) string {
		to := slices.Clone(o.To)
		slices.SortFunc(to, func(x, y netip.Addr) int { return x.Compare(y) })
		from := slices.Clone(o.From)
		slices.SortFunc(from, func(x, y netip.Prefix) int { return strings.Compare(x.String(), y.String()) })
		fwd := ""
		if o.Forward != nil {
			fwd = o.Forward.Address.String() + ":" + strconv.Itoa(int(o.Forward.Port))
		}
		return fmt.Sprint(o.Name, o.Protocol, o.Port, o.ToPort, to, from, fwd)
	}
	if len(a) != len(b) {
		return false
	}
	keys := map[string]int{}
	for _, o := range a {
		keys[key(o)]++
	}
	for _, o := range b {
		if keys[key(o)] == 0 {
			return false
		}
		keys[key(o)]--
	}
	return true
}

// startWaiting starts the machines that waited for a bridge once a change
// set has been applied, as when the one that made the bridge is.
func (m *Module) startWaiting(ctx context.Context, c *hooks.Context) {
	svc := m.services()
	if svc == nil || svc.Pipeline == nil || c.ChangeSet == nil {
		return
	}
	// The machines' own starts don't make bridges.
	if !slices.ContainsFunc(c.ChangeSet.Changes, func(ch changeset.ResourceChange) bool { return ch.Kind != Machine.Name() }) {
		return
	}
	machines, err := listMachines(ctx, svc.Store, nil)
	if err != nil {
		return
	}
	now := time.Now()
	for _, mc := range machines {
		if mc.Deleted() || mc.Spec.State != StateRunning || !waiting(mc.Status.Status) {
			continue
		}
		if !m.started.due(mc.ID, now) {
			continue
		}
		_, err := svc.Pipeline.Submit(ctx, changeset.Request{
			Actor: auth.System("vms"), Title: "Start " + mc.Spec.Name + " now that its network is there",
			Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Machine.Name(), ID: mc.ID, Action: "start"}},
		})
		if err != nil && svc.Log != nil {
			svc.Log.Warn("starting a machine that waited for its bridge", "machine", mc.Spec.Name, "error", err)
		}
	}
}

// conditionWaiting is the reason of the Ready condition of a machine that
// waits for a bridge, and conditionWaitingBackup of one that waits for the
// backup it is made from.
const (
	conditionWaiting       = "WaitingForNetwork"
	conditionWaitingBackup = "WaitingForBackup"
)

func waiting(st store.Status) bool {
	for _, c := range st.Conditions {
		if c.Type == reconcile.ConditionReady && c.Reason == conditionWaiting {
			return true
		}
	}
	return false
}

// machineKey is a machine's key among an archive's items.
func machineKey(name string) string { return "vm:" + name }

// sizeGB reads a disk's size in whole GiB, rounded up, at least one.
func sizeGB(bytes int64) int {
	gb := (bytes + 1<<30 - 1) >> 30
	return max(int(gb), 1)
}

// typeName says what kind of machine a type is.
func typeName(t MachineType) string {
	if t == TypeContainer {
		return "system container"
	}
	return "virtual machine"
}
