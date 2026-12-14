package dns

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A change beyond a zone's own, such as other name servers or secondaries,
// or a reseller's new names for the name servers, has zones published
// again. Every zone reconcile writes Knot DNS's configuration, which names
// every zone of its server, so a reconcile of each zone would take time
// growing with the square of their number. The zones are marked as waiting
// instead, one of them is queued, and its reconcile publishes the others of
// its server with it, from one reading of the zones.

// waiting reports whether a zone waits to be published again: republish or
// republishZones marked it pending at the generation it was ready at, not
// for a change of its own, which its own reconcile carries out.
func waiting(z *store.Object[ZoneSpec, ZoneStatus]) bool {
	st := z.Status
	return st.Phase == store.PhasePending && st.ObservedGeneration > 0 && st.ObservedGeneration == z.Generation &&
		!z.Deleted() && z.Spec.mode() == ModePrimary
}

// markApplying marks a zone that waits to be published again as being
// applied, as its reconcile is about to publish it from what it reads from
// then on. A zone marked to be published again while the reconcile runs is
// then told apart from it (see zoneReconciler.MergeStatus), and republish
// and republishZones have a zone being applied reconciled again rather
// than mark it.
func (m *Module) markApplying(ctx context.Context, zone store.ID) error {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil
	}
	return svc.Store.Write(ctx, store.WriteMeta{Actor: "system:dns"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, zone)
		if err != nil {
			return err
		}
		z, err := Zone.Decode(r)
		if err != nil || !waiting(z) {
			return err
		}
		z.Status.Phase = store.PhaseApplying
		raw, err := json.Marshal(z.Status)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, zone, raw)
	})
}

// waitingOn keeps the servers where zones may wait to be published again,
// so zone reconciles look for them only there and then.
type waitingOn struct {
	mu      sync.Mutex
	servers map[store.ID]bool
}

func (w *waitingOn) mark(server store.ID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.servers == nil {
		w.servers = map[store.ID]bool{}
	}
	w.servers[server] = true
}

// take reports whether zones may wait on a server, and forgets it.
func (w *waitingOn) take(server store.ID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	marked := w.servers[server]
	delete(w.servers, server)
	return marked
}

// republishZones has primary zones published again, each server's together
// with the reconcile of one of them. A zone that isn't ready, as one whose
// own change is being carried out, is reconciled on its own, so whatever it
// reports stays its own.
func (m *Module) republishZones(ctx context.Context, zones []*store.Object[ZoneSpec, ZoneStatus], reason string) {
	svc := m.services()
	if svc == nil || svc.Store == nil || len(zones) == 0 {
		return
	}
	carriers := map[store.ID]store.ID{}
	var alone []store.ID
	err := svc.Store.Write(ctx, store.WriteMeta{Actor: "system:dns"}, func(tx store.Tx) error {
		clear(carriers)
		alone = alone[:0]
		for _, z := range zones {
			r, err := tx.Get(ctx, z.ID)
			switch {
			case store.ErrNotFound.Is(err):
				continue
			case err != nil:
				return err
			}
			cur, err := Zone.Decode(r)
			if err != nil {
				return err
			}
			if cur.Deleted() || cur.Spec.mode() != ModePrimary {
				continue
			}
			st := cur.Status
			if st.Phase != store.PhaseReady || st.ObservedGeneration != cur.Generation {
				if !waiting(cur) {
					alone = append(alone, cur.ID)
				} else if _, ok := carriers[cur.Server]; !ok {
					carriers[cur.Server] = cur.ID
				}
				continue
			}
			st.Phase, st.Message, st.Code, st.Params = store.PhasePending, reason, "", nil
			raw, err := json.Marshal(st)
			if err != nil {
				return err
			}
			if err := tx.UpdateStatus(ctx, cur.ID, raw); err != nil {
				return err
			}
			if _, ok := carriers[cur.Server]; !ok {
				carriers[cur.Server] = cur.ID
			}
		}
		return nil
	})
	if err != nil {
		if svc.Log != nil {
			svc.Log.Warn("marking zones to be published again", "error", err)
		}
		// Each zone is published by a reconcile of its own then.
		for _, z := range zones {
			m.enqueue(z.ID, reason)
		}
		return
	}
	for server, id := range carriers {
		m.waits.mark(server)
		m.enqueue(id, reason)
	}
	for _, id := range alone {
		m.enqueue(id, reason)
	}
}

// publishWaiting publishes the zones of a server that wait to be published
// again, once a zone reconcile there, self's, has written Knot DNS's
// configuration with every zone of the server in it. The zones published
// report what their files hold and are ready; one whose file can't be
// published is reconciled on its own, which says why.
func (m *Module) publishWaiting(ctx context.Context, req reconcile.Request, ex reconcile.Executor, server, self store.ID) {
	if !m.waits.take(server) {
		return
	}
	set, err := readZoneSet(ctx, req.Read)
	if err != nil {
		m.warn("reading the zones that wait to be published again", err)
		m.waits.mark(server)
		return
	}
	var queued []*store.Object[ZoneSpec, ZoneStatus]
	for _, z := range set.zones {
		if z.ID != self && z.Server == server && waiting(z) {
			queued = append(queued, z)
		}
	}
	if len(queued) == 0 {
		return
	}
	env, err := m.environment(ctx, req.Read, req.Facts)
	if err != nil {
		m.warn("reading what publishing zones needs", err)
		for _, z := range queued {
			m.enqueue(z.ID, "The zones of its server couldn't be published together.")
		}
		return
	}
	var builds []*built
	var steps []agent.Step
	for _, z := range queued {
		b, err := m.buildIn(ctx, req.Read, set, z, env)
		if err != nil {
			m.enqueue(z.ID, "Its file couldn't be built with the other zones of its server.")
			continue
		}
		builds = append(builds, b)
		steps = append(steps, m.publishStep(b))
	}
	var published []*built
	for len(steps) > 0 {
		results, err := m.runPublish(ctx, ex, steps)
		done := len(results)
		published = append(published, builds[:done]...)
		if err == nil {
			break
		}
		// The zone whose file was refused says so in a reconcile of its
		// own; the rest go on.
		m.enqueue(builds[done].zone, "Its file couldn't be published with the other zones of its server.")
		builds, steps = builds[done+1:], steps[done+1:]
	}
	m.rebuilt(ctx, published)
	// A zone served here that delegates to one with other name servers
	// delegates to those once it is published again too, unless it just
	// was.
	done := map[store.ID]bool{}
	for _, b := range published {
		done[b.zone] = true
	}
	for _, b := range published {
		z := zoneIn(set.zones, b.zone)
		if z == nil || slices.Equal(z.Status.Nameservers, b.nameservers) {
			continue
		}
		parent, err := servingZone(ctx, req.Read, parentZone(z.Spec.Name))
		if err == nil && parent != nil && !done[parent.ID] && parent.Spec.mode() == ModePrimary {
			m.republish(ctx, parent.ID, "A zone it delegates to, "+z.Spec.Name+", has other name servers.")
		}
	}
}

// runPublish runs steps that publish zones' files, keeping the ledger of
// what the files hold, and returns the results of those that ran.
func (m *Module) runPublish(ctx context.Context, ex reconcile.Executor, steps []agent.Step) ([]agent.StepResult, error) {
	results, err := ex.Run(ctx, steps)
	for i, s := range steps {
		in, ok := publishInput(s)
		if !ok {
			continue
		}
		switch {
		case i < len(results):
			m.ledger.published(in)
		case i == len(results) && err != nil:
			m.ledger.forget(in.Zone)
		}
	}
	return results, err
}

// handOn has another zone of a server that waits to be published again
// carry the rest at once, when the zone that was to carry them couldn't be
// reconciled, so its problem holds up only itself.
func (m *Module) handOn(ctx context.Context, rd store.Reader, failed *store.Object[ZoneSpec, ZoneStatus]) {
	zones, err := allZones(ctx, rd)
	if err != nil {
		m.warn("finding the zones that wait to be published again", err)
		return
	}
	for _, z := range zones {
		if z.ID != failed.ID && z.Server == failed.Server && waiting(z) {
			m.waits.mark(z.Server)
			m.enqueue(z.ID, "The zone that was to publish the zones of its server with it couldn't be reconciled.")
			return
		}
	}
}

// waitingInterval is how often zones that wait to be published again are
// looked for, in case the zone that was to publish them couldn't be
// planned, or the panel restarted before it did.
const waitingInterval = 2 * time.Minute

// carryWaiting has one zone of each server where zones wait to be
// published again reconciled, every waitingInterval until ctx ends.
func (m *Module) carryWaiting(ctx context.Context) {
	t := time.NewTicker(waitingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if rd := m.store(); rd != nil {
			m.carryOn(ctx, rd)
		}
	}
}

// carryOn queues a zone of each server where zones wait to be published
// again, whose reconcile publishes them all.
func (m *Module) carryOn(ctx context.Context, rd store.Reader) {
	zones, err := allZones(ctx, rd)
	if err != nil {
		m.warn("finding the zones that wait to be published again", err)
		return
	}
	queued := map[store.ID]bool{}
	for _, z := range zones {
		if waiting(z) && !queued[z.Server] {
			queued[z.Server] = true
			m.waits.mark(z.Server)
			m.enqueue(z.ID, "Zones of its server wait to be published again.")
		}
	}
}

// zoneIn finds a zone by its ID.
func zoneIn(zones []*store.Object[ZoneSpec, ZoneStatus], id store.ID) *store.Object[ZoneSpec, ZoneStatus] {
	for _, z := range zones {
		if z.ID == id {
			return z
		}
	}
	return nil
}

// warn logs what went wrong in the background.
func (m *Module) warn(what string, err error) {
	if svc := m.services(); svc != nil && svc.Log != nil {
		svc.Log.Warn(what, "error", err)
	}
}

// vanityNames are the names a reseller's settings give the server's name
// servers, as zones would name them.
func vanityNames(raw json.RawMessage) []string {
	var spec resellerNameservers
	if len(raw) == 0 || json.Unmarshal(raw, &spec) != nil {
		return nil
	}
	var out []string
	for _, n := range spec.Nameservers {
		if n = cleanName(n); validHostname(n) {
			out = appendNew(out, n)
		}
	}
	return out
}

// resellersRenamed publishes the zones of a reseller's customers again
// once the reseller's own names for the name servers changed, which those
// zones' NS and SOA records give.
func (m *Module) resellersRenamed(ctx context.Context, c *hooks.Context) {
	if c.ChangeSet == nil {
		return
	}
	var renamed []store.ID
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		if !slices.Equal(vanityNames(ch.Before), vanityNames(ch.After)) {
			renamed = append(renamed, ch.ID)
		}
	}
	if len(renamed) == 0 {
		return
	}
	m.republishWhere(ctx, "The name servers of its reseller changed.", func(l *nsLookup, scope store.Scope) bool {
		return slices.Contains(renamed, l.resellerOf(ctx, scope))
	})
}

// republishWhere publishes the primary zones of the scopes match picks
// again. While the module is off nothing is published, and every zone is
// reconciled once it is on again.
func (m *Module) republishWhere(ctx context.Context, reason string, match func(l *nsLookup, scope store.Scope) bool) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	if id := m.Manifest().ID; svc.Modules != nil && !svc.Modules.State(id).IsOn() && !svc.Modules.Enabled(id) {
		return
	}
	rd := svc.Store
	zones, err := allZones(ctx, rd)
	if err != nil {
		m.warn("finding the zones to publish again", err)
		return
	}
	lookup := newNSLookup(rd)
	var picked []*store.Object[ZoneSpec, ZoneStatus]
	for _, z := range zones {
		if z.Spec.mode() == ModePrimary && match(lookup, z.Scope) {
			picked = append(picked, z)
		}
	}
	m.republishZones(ctx, picked, reason)
}

// observeNameservers is the hook that follows what decides the name
// servers of zones besides the module's own kinds: a reseller's own names
// for them, which its customers' zones name, when the module that keeps
// resellers is there. An account's reseller never changes.
func (m *Module) observeNameservers(reg *hooks.Registry, owner string) []hooks.Registration {
	p := hooks.KindPoint(resellerKind, "update", changeset.StageApplied)
	if reg == nil || !reg.Known(p) {
		return nil
	}
	return []hooks.Registration{{
		Point: p, Kind: hooks.Observe, Owner: owner,
		Label: "Resellers' name servers", Deadline: hooks.MaxDeadline, OnObserve: m.resellersRenamed,
	}}
}
