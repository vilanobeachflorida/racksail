package network

import (
	"context"
	"net/netip"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Where something is reached decides more than its DNS records: an
// account's openings let traffic in only on the addresses the account is
// reached at, so what one account opens never reaches another account's
// dedicated address.

// ownerInfo is where a resource the network keeps something for belongs.
type ownerInfo struct {
	Scope store.Scope
	// Reseller is the reseller of the account it belongs to, if any.
	Reseller store.ID
	// Server is the server of the cluster it runs on; "" for this one.
	Server store.ID
}

// tenant reports whether the owner is an account's or a reseller's, whose
// openings stay on the addresses it is reached at.
func (o ownerInfo) tenant() bool {
	return o.Scope.Level == store.ScopeAccount || o.Scope.Level == store.ScopeReseller
}

// ownerOf reads where a resource belongs; ok is false when it isn't in rd.
func ownerOf(ctx context.Context, rd store.Reader, id store.ID) (ownerInfo, bool, error) {
	r, err := rd.Get(ctx, id)
	if store.ErrNotFound.Is(err) {
		return ownerInfo{}, false, nil
	}
	if err != nil {
		return ownerInfo{}, false, err
	}
	info := ownerInfo{Scope: r.Scope, Server: r.Server}
	if r.Scope.Level == store.ScopeAccount {
		if acct, err := account.Kind.Get(ctx, rd, r.Scope.ID); err == nil {
			info.Reseller = acct.Spec.Reseller
		} else if !store.ErrNotFound.Is(err) {
			return ownerInfo{}, false, err
		}
	}
	return info, true, nil
}

// reachCandidates are, in order, whose dedicated addresses a resource is
// reached at: its own, its account's or reseller's, and its account's
// reseller's.
func reachCandidates(id store.ID, info ownerInfo) []store.ID {
	out := []store.ID{id}
	if info.Scope.ID != "" && info.Scope.ID != id {
		out = append(out, info.Scope.ID)
	}
	if info.Reseller != "" && !slices.Contains(out, info.Reseller) {
		out = append(out, info.Reseller)
	}
	return out
}

// reachedBy returns the addresses of a list that something with the given
// candidates is reached at: those dedicated to the first candidate that has
// any, and otherwise the shared ones.
func reachedBy(list []*store.Object[AddressSpec, AddressStatus], candidates []store.ID) []*store.Object[AddressSpec, AddressStatus] {
	for _, want := range candidates {
		var out []*store.Object[AddressSpec, AddressStatus]
		for _, a := range list {
			if a.Spec.Owner == want && a.Spec.Role == capabilities.AddressDedicated {
				out = append(out, a)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	var out []*store.Object[AddressSpec, AddressStatus]
	for _, a := range list {
		if a.Spec.Role == capabilities.AddressShared {
			out = append(out, a)
		}
	}
	return out
}

// reachedAt lists the server's own addresses, as its interfaces have them,
// that an owner of an account or a reseller is reached at; nil for owners
// the configuration doesn't know of or that are the server's, whose
// openings are on every address.
func (c *netConfig) reachedAt(owner store.ID) []netip.Addr {
	info, ok := c.owners[owner]
	if !ok || !info.tenant() {
		return nil
	}
	var out []netip.Addr
	for _, a := range reachedBy(c.addresses, reachCandidates(owner, info)) {
		if ip, err := netip.ParseAddr(a.Spec.Address); err == nil && !slices.Contains(out, ip.Unmap()) {
			out = append(out, ip.Unmap())
		}
	}
	slices.SortFunc(out, func(a, b netip.Addr) int { return a.Compare(b) })
	return out
}

// loadOwners reads where the owners of openings belong.
func (c *netConfig) loadOwners(ctx context.Context, rd store.Reader) error {
	c.owners = map[store.ID]ownerInfo{}
	for _, o := range c.openings {
		if _, done := c.owners[o.Spec.Owner]; done || !o.Spec.Owner.Valid() {
			continue
		}
		info, ok, err := ownerOf(ctx, rd, o.Spec.Owner)
		if err != nil {
			return err
		}
		if ok {
			c.owners[o.Spec.Owner] = info
		}
	}
	return nil
}

// routesElsewhere reports whether an opening routes traffic for an owner
// that runs on another server of the cluster, which nothing routes: the
// firewall this module keeps is the panel's own server's, and the cluster
// opens another server's for what runs there without routes.
func routesElsewhere(ctx context.Context, rd store.Reader, spec OpeningSpec) (bool, error) {
	if len(spec.Routes) == 0 || !spec.Owner.Valid() {
		return false, nil
	}
	info, known, err := ownerOf(ctx, rd, spec.Owner)
	return known && info.Server != "", err
}
