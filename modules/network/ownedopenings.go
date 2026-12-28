package network

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strconv"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// checkOwnersOpening holds an opening that stands only as made for its
// owner, by someone who can't change the server's firewall themselves, to
// what can't reach other customers: a forward only on addresses dedicated
// to the owner, its account or its reseller, and only to the networks of
// the bridges the owner is attached to, and an opening only on the
// addresses the owner is reached at, its own or the shared ones, on a port
// no active module, SSH, the panel or another owner's opening uses there,
// and no route through the server. Anything more takes a server admin.
func (m *Module) checkOwnersOpening(ctx context.Context, c *hooks.Context) error {
	change := c.Change
	svc := m.services()
	if change == nil || change.Kind != Opening.Name() || change.Op == changeset.OpDelete || svc == nil || svc.Authorizer == nil || c.Actor == nil {
		return nil
	}
	perm := auth.Permission(Opening.Name() + "." + string(change.Op))
	if svc.Authorizer.Authorize(ctx, c.Actor, perm, auth.Target{Scope: store.ServerScope(), Object: change.ID}) == nil {
		return nil
	}
	var spec OpeningSpec
	if err := json.Unmarshal(change.After, &spec); err != nil {
		return nil
	}
	// What is routed through the server reaches every network it does, so
	// only a server admin's change routes anything.
	if len(spec.Routes) > 0 {
		return i18n.Invalid(i18n.ErrForbidden.New("action", "route traffic through the server").At("spec.routes"))
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		rd = svc.Store
	}
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return err
	}
	in, err := m.firewallInputs(ctx, rd)
	if err != nil {
		return err
	}
	info, known, err := ownerOf(ctx, rd, spec.Owner)
	if err != nil {
		return err
	}
	theirs := map[store.ID]bool{}
	for _, id := range reachCandidates(spec.Owner, info) {
		theirs[id] = true
	}
	dedicated, shared := map[netip.Addr]bool{}, map[netip.Addr]bool{}
	for _, a := range cfg.addresses {
		for _, s := range []string{a.Spec.Address, a.Spec.Public} {
			ip, err := netip.ParseAddr(s)
			if err != nil {
				continue
			}
			switch {
			case a.Spec.Role == capabilities.AddressShared:
				shared[ip.Unmap()] = true
			case a.Spec.Owner != "" && theirs[a.Spec.Owner]:
				dedicated[ip.Unmap()] = true
			}
		}
	}
	var behind []netip.Prefix
	for _, b := range cfg.bridges {
		if !slices.Contains(b.Spec.Users, spec.Owner) {
			continue
		}
		for _, s := range b.Spec.Subnets {
			if p, err := netip.ParsePrefix(s); err == nil {
				behind = append(behind, p.Masked())
			}
		}
	}
	// What the owner opens to every address is open on those it is
	// reached at, as the firewall renders it.
	if known {
		cfg.owners[spec.Owner] = info
	}
	reached := cfg.reachedAt(spec.Owner)
	taken := m.takenPorts(cfg, in, spec.Owner)
	edge := slices.Contains(edgeKinds(), spec.OwnerKind)
	for i, op := range spec.Openings {
		at := "spec.openings[" + strconv.Itoa(i) + "]"
		ownAddresses := len(op.To) > 0 && !slices.ContainsFunc(op.To, func(a netip.Addr) bool { return !dedicated[a.Unmap()] })
		if op.Forward != nil {
			if !ownAddresses {
				return i18n.Invalid(ErrOwnerForward.New("opening", op.Name).At(at + ".to"))
			}
			if !slices.ContainsFunc(behind, func(p netip.Prefix) bool { return p.Contains(op.Forward.Address.Unmap()) }) {
				return i18n.Invalid(ErrOwnerForwardTarget.New("opening", op.Name, "address", op.Forward.Address.String()).At(at + ".forward.address"))
			}
			continue
		}
		if ownAddresses {
			continue
		}
		for _, a := range op.To {
			if !dedicated[a.Unmap()] && !shared[a.Unmap()] {
				return i18n.Invalid(ErrOwnerAddress.New("opening", op.Name, "port", strconv.Itoa(int(op.Port)), "address", a.String()).At(at + ".to"))
			}
		}
		// The edge answers on its ports for everything it serves, telling
		// them apart by name, so a publication or a certificate takes
		// nothing from what else the edge serves there.
		if edge && edgePort(op) {
			continue
		}
		to := op.To
		if len(to) == 0 {
			to = reached
		}
		lo, hi := int(op.Port), int(max(op.Port, op.ToPort))
		for _, t := range taken {
			// Publishing gives the ports publications have in place of
			// names, and one owner's at different paths share one.
			if edge && t.edge {
				continue
			}
			if t.protocol == op.Protocol && t.lo <= hi && lo <= t.hi && t.overlapsAddresses(to) {
				return i18n.Invalid(ErrOwnerPortTaken.New("opening", op.Name, "port", strconv.Itoa(max(lo, t.lo)), "by", t.by).At(at + ".port"))
			}
		}
	}
	return nil
}

// edgeKinds are the kinds of what the edge keeps for modules, whose
// openings are the edge's own: publications and certificates for services.
func edgeKinds() []string {
	return []string{publishing.PublicationKind.Name(), publishing.CertificateKind.Name()}
}

// edgePort reports whether an opening is of one of the ports the edge
// answers on: HTTP, HTTPS and HTTP/3.
func edgePort(op capabilities.FirewallOpening) bool {
	if op.ToPort != 0 && op.ToPort != op.Port {
		return false
	}
	return (op.Protocol == "tcp" && (op.Port == 80 || op.Port == 443)) || (op.Protocol == "udp" && op.Port == 443)
}

// takenPort is a port something other than an owner's opening answers on.
type takenPort struct {
	protocol string
	lo, hi   int
	by       string
	// to is the addresses it is taken on; all of them when empty.
	to []netip.Addr
	// edge says the edge answers on it, for a publication or a certificate.
	edge bool
}

func (t takenPort) overlapsAddresses(to []netip.Addr) bool {
	if len(t.to) == 0 || len(to) == 0 {
		return true
	}
	return slices.ContainsFunc(to, func(a netip.Addr) bool { return slices.Contains(t.to, a.Unmap()) })
}

// takenPorts lists the ports on the server's addresses that SSH, the
// panel, active modules and other owners' openings use.
func (m *Module) takenPorts(cfg *netConfig, in firewallInputs, owner store.ID) []takenPort {
	ssh := []int{defaultSSHPort}
	if cfg.firewall != nil {
		ssh = cfg.firewall.Spec.sshPorts()
	}
	out := []takenPort{{protocol: "tcp", lo: in.PanelPort, hi: in.PanelPort, by: "the panel"}}
	for _, port := range ssh {
		out = append(out, takenPort{protocol: "tcp", lo: port, hi: port, by: "SSH"})
	}
	for _, mod := range in.Modules {
		if !mod.Active {
			continue
		}
		for _, p := range mod.Ports {
			out = append(out, takenPort{protocol: p.Protocol, lo: p.Port, hi: p.Port, by: mod.Name})
		}
	}
	for _, o := range cfg.openings {
		if o.Spec.Owner == owner || o.Deleted() {
			continue
		}
		reached := cfg.reachedAt(o.Spec.Owner)
		for _, op := range o.Spec.Openings {
			var to []netip.Addr
			for _, a := range op.To {
				to = append(to, a.Unmap())
			}
			if len(to) == 0 && op.Forward == nil {
				to = reached
			}
			out = append(out, takenPort{protocol: op.Protocol, lo: int(op.Port), hi: int(max(op.Port, op.ToPort)), by: o.Spec.OwnerKind + " " + string(o.Spec.Owner), to: to, edge: slices.Contains(edgeKinds(), o.Spec.OwnerKind)})
		}
	}
	return out
}
