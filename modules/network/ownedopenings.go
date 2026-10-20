package network

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strconv"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// checkOwnersOpening holds an opening that stands only as made for its
// owner, by someone who can't change the server's firewall themselves, to
// what can't reach other customers: a forward only on addresses dedicated
// to the owner, its account or its reseller, and only to the networks of
// the bridges the owner is attached to, and an opening on the server's
// shared addresses only on a port no active module, SSH, the panel or
// another owner's opening uses there. Anything more takes a server admin.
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
	theirs := map[store.ID]bool{spec.Owner: true}
	if owner, err := rd.Get(ctx, spec.Owner); err == nil && owner.Scope.ID != "" {
		theirs[owner.Scope.ID] = true
		// A reseller dedicates addresses to its customers' use too.
		if acct, err := account.Kind.Get(ctx, rd, owner.Scope.ID); err == nil && acct.Spec.Reseller != "" {
			theirs[acct.Spec.Reseller] = true
		}
	}
	dedicated := map[netip.Addr]bool{}
	for _, a := range cfg.addresses {
		if a.Spec.Owner == "" || !theirs[a.Spec.Owner] || a.Spec.Role == capabilities.AddressShared {
			continue
		}
		for _, s := range []string{a.Spec.Address, a.Spec.Public} {
			if ip, err := netip.ParseAddr(s); err == nil {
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
	taken := m.takenPorts(cfg, in, spec.Owner)
	for i, op := range spec.Openings {
		ownAddresses := len(op.To) > 0 && !slices.ContainsFunc(op.To, func(a netip.Addr) bool { return !dedicated[a.Unmap()] })
		if op.Forward != nil {
			if !ownAddresses {
				return i18n.Invalid(ErrOwnerForward.New("opening", op.Name).At("spec.openings[" + strconv.Itoa(i) + "].to"))
			}
			if !slices.ContainsFunc(behind, func(p netip.Prefix) bool { return p.Contains(op.Forward.Address.Unmap()) }) {
				return i18n.Invalid(ErrOwnerForwardTarget.New("opening", op.Name, "address", op.Forward.Address.String()).At("spec.openings[" + strconv.Itoa(i) + "].forward.address"))
			}
			continue
		}
		if ownAddresses {
			continue
		}
		lo, hi := int(op.Port), int(max(op.Port, op.ToPort))
		for _, t := range taken {
			if t.protocol == op.Protocol && t.lo <= hi && lo <= t.hi && t.overlapsAddresses(op.To) {
				return i18n.Invalid(ErrOwnerPortTaken.New("opening", op.Name, "port", strconv.Itoa(max(lo, t.lo)), "by", t.by).At("spec.openings[" + strconv.Itoa(i) + "].port"))
			}
		}
	}
	return nil
}

// takenPort is a port something other than an owner's opening answers on.
type takenPort struct {
	protocol string
	lo, hi   int
	by       string
	// to is the addresses it is taken on; all of them when empty.
	to []netip.Addr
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
		for _, op := range o.Spec.Openings {
			var to []netip.Addr
			for _, a := range op.To {
				to = append(to, a.Unmap())
			}
			out = append(out, takenPort{protocol: op.Protocol, lo: int(op.Port), hi: int(max(op.Port, op.ToPort)), by: o.Spec.OwnerKind + " " + string(o.Spec.Owner), to: to})
		}
	}
	return out
}
