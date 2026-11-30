package cluster

import (
	"context"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A pair that fails over by DNS keeps the records of its accounts short,
// as a move does while it copies, so that once the standby takes over, or
// the primary takes them back, resolvers soon learn the new addresses
// rather than keeping the old ones for as long as the zone says, an hour
// unless it says otherwise. Removing the pair gives the records back their
// own TTLs.

const (
	// standbyTTL is how long resolvers may keep those records, in seconds.
	standbyTTL = 300
	// ttlsEvery is how often a pair's records are looked at again, which
	// keeps those added since short too.
	ttlsEvery = 10 * time.Minute
)

// pairAccounts lists the accounts a pair fails over or back: those on its
// primary, and those it failed over that its standby still runs.
func pairAccounts(ctx context.Context, rd store.Reader, spec StandbySpec, st StandbyStatus) ([]store.ID, error) {
	primary := spec.Primary
	var out []store.ID
	cursor := ""
	for {
		page, err := rd.List(ctx, store.Query{Kind: "core.account", Server: &primary, Cursor: cursor, Limit: store.MaxLimit})
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if !r.Deleted() && r.Server == primary {
				out = append(out, r.ID)
			}
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	for _, rid := range st.Resources {
		r, err := rd.Get(ctx, rid)
		if err != nil || r.Deleted() || r.Kind != "core.account" || r.Server != spec.Standby || slices.Contains(out, r.ID) {
			continue
		}
		out = append(out, r.ID)
	}
	return out, nil
}

// keepTTLsShort keeps the records of the accounts of a pair that fails
// over by DNS at standbyTTL at most, looking again every ttlsEvery, though
// not while the pair copies, fails over or fails back.
func (m *Module) keepTTLsShort(ctx context.Context, p *store.Object[StandbySpec, StandbyStatus], now time.Time) {
	if p.Spec.Failover.Method == FailoverFloatingIP || p.Status.State == StateFailingOver || p.Status.State == StateFailingBack {
		return
	}
	if last, ok := m.ttlsKept.Load(p.ID); ok && now.Sub(last.(time.Time)) < ttlsEvery {
		return
	}
	if _, busy := m.moving.Load(p.ID); busy {
		return
	}
	accounts, err := pairAccounts(ctx, m.services().Store, p.Spec, p.Status)
	if err != nil {
		return
	}
	m.shortenTTLs(ctx, p, accounts, now)
}

// shortenTTLs lowers the records of accounts of a pair that fails over by
// DNS to standbyTTL, but not those already as short. Each remembers the
// TTL it had before it was first lowered, which a move gives back once it
// points the record elsewhere, as does removing the pair.
func (m *Module) shortenTTLs(ctx context.Context, p *store.Object[StandbySpec, StandbyStatus], accounts []store.ID, now time.Time) {
	if p.Spec.Failover.Method == FailoverFloatingIP {
		return
	}
	moves, ok := m.dnsMoves()
	if !ok {
		return
	}
	svc := m.services()
	var changes []changeset.Change
	for _, a := range accounts {
		c, err := moves.LowerTTLs(ctx, svc.Store, a, standbyTTL)
		if err != nil {
			if svc.Log != nil {
				svc.Log.Warn("keeping the DNS records of a standby pair's account short", "pair", p.ID, "account", a, "error", err)
			}
			continue
		}
		changes = append(changes, c...)
	}
	m.ttlsKept.Store(p.ID, now)
	if len(changes) == 0 {
		return
	}
	if _, err := svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("cluster"), Title: "Keep the DNS records of the accounts of " + p.Spec.Name + " short", Changes: changes}); err != nil {
		// The watch tries again a minute later.
		m.ttlsKept.Delete(p.ID)
		if svc.Log != nil {
			svc.Log.Warn("keeping the DNS records of a standby pair's accounts short", "pair", p.ID, "error", err)
		}
	}
}

// giveBackTTLs gives the records of a removed pair's accounts back their
// own TTLs, but not those of an account whose move keeps them short.
func (m *Module) giveBackTTLs(ctx context.Context, p *store.Object[StandbySpec, StandbyStatus], st StandbyStatus) {
	m.ttlsKept.Delete(p.ID)
	if p.Spec.Failover.Method == FailoverFloatingIP {
		return
	}
	moves, ok := m.dnsMoves()
	if !ok {
		return
	}
	svc := m.services()
	accounts, err := pairAccounts(ctx, svc.Store, p.Spec, st)
	if err != nil {
		return
	}
	moving, _, err := Move.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return
	}
	held := map[store.ID]bool{}
	for _, mv := range moving {
		if !mv.Deleted() && mv.Status.Lowered {
			held[mv.Spec.Account] = true
		}
	}
	var changes []changeset.Change
	for _, a := range accounts {
		if held[a] {
			continue
		}
		c, err := moves.Repoint(ctx, svc.Store, a, nil, nil)
		if err != nil {
			continue
		}
		changes = append(changes, c...)
	}
	if len(changes) == 0 {
		return
	}
	if _, err := svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("cluster"), Title: "Give the DNS records of the accounts of " + p.Spec.Name + " back their TTLs", Changes: changes}); err != nil && svc.Log != nil {
		svc.Log.Warn("giving the DNS records of a removed standby pair's accounts back their TTLs", "pair", p.ID, "error", err)
	}
}
