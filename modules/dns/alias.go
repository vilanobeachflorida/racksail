package dns

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"sort"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// ALIAS records point a name, usually the zone's own, at another name, and
// the zone serves that name's addresses in their place: a CNAME can't be at
// a zone's own name. Knot DNS doesn't look names up while it answers, so
// the panel looks the targets up and the zone's file holds their addresses.

// sharedSpace is the carrier-grade NAT range, private in all but name.
var sharedSpace = netip.MustParsePrefix("100.64.0.0/10")

// servable reports whether an ALIAS record may serve an address. The
// server's resolver also answers from /etc/hosts and the server's own
// zones, which can name hosts on the networks behind it; those addresses
// mean nothing elsewhere and would tell the world how they are laid out.
func servable(a netip.Addr) bool {
	return a.IsGlobalUnicast() && !a.IsPrivate() && !sharedSpace.Contains(a)
}

// aliasInterval is how often ALIAS targets are looked up again.
const aliasInterval = 5 * time.Minute

// flatten looks an ALIAS record's target up. When its addresses changed,
// the record's status keeps the new ones, which the zone's file is then
// written with.
func (m *Module) flatten(ctx context.Context, z *store.Object[ZoneSpec, ZoneStatus], rec *store.Object[RecordSpec, RecordStatus], st *RecordStatus) {
	addrs, err := m.resolver().LookupAddrs(ctx, rec.Spec.Value)
	now := time.Now().UTC()
	if err != nil {
		// What it last resolved to stays served.
		st.Message = "The target " + rec.Spec.Value + " couldn't be looked up: " + err.Error()
		return
	}
	var values []string
	for _, a := range addrs {
		a = a.Unmap().WithZone("")
		if v := a.String(); servable(a) && !slices.Contains(values, v) {
			values = append(values, v)
		}
	}
	sort.Strings(values)
	st.ResolvedAt = &now
	if slices.Equal(values, st.Addresses) {
		return
	}
	st.Addresses = values
	if svc := m.services(); svc != nil && svc.Store != nil {
		// The status is written now, so the zone's reconcile, which the
		// queue may start before this one ends, reads the new addresses.
		if raw, err := json.Marshal(st); err == nil {
			_ = svc.Store.Write(ctx, store.WriteMeta{Actor: "system:dns"}, func(tx store.Tx) error {
				return tx.UpdateStatus(ctx, rec.ID, raw)
			})
		}
	}
	m.republish(ctx, z.ID, "An ALIAS record's target has other addresses, which the zone is published with.")
	m.publish(ctx, rec.Meta, EventFlattened, events.SeverityInfo,
		"The ALIAS record "+absoluteName(rec.Spec.Name, z.Spec.Name)+" now serves the addresses of "+rec.Spec.Value+".",
		FlattenEvent{Name: absoluteName(rec.Spec.Name, z.Spec.Name), Target: rec.Spec.Value, Addresses: values})
}

// republish has a zone published again for something that changed beyond
// its settings, such as the addresses an ALIAS record serves. A ready zone
// is marked pending first, so its reconcile reads as the change it is
// rather than as drift put back; one that isn't ready keeps saying why.
func (m *Module) republish(ctx context.Context, zone store.ID, reason string) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	_ = svc.Store.Write(ctx, store.WriteMeta{Actor: "system:dns"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, zone)
		if err != nil || r.Deleted() {
			return err
		}
		z, err := Zone.Decode(r)
		if err != nil {
			return err
		}
		if z.Status.Phase != store.PhaseReady {
			return nil
		}
		z.Status.Phase, z.Status.Message = store.PhasePending, reason
		raw, err := json.Marshal(z.Status)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, zone, raw)
	})
	m.enqueue(zone, reason)
}

// refreshAliases has every ALIAS record looked up again regularly, until
// ctx ends.
func (m *Module) refreshAliases(ctx context.Context) {
	t := time.NewTicker(aliasInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		rd := m.store()
		if rd == nil {
			continue
		}
		list, err := listTyped(ctx, rd, Record, store.Query{Index: map[string]string{"type": string(TypeALIAS)}})
		if err != nil {
			continue
		}
		for _, r := range list {
			m.enqueue(r.ID, "its ALIAS target is looked up again")
		}
	}
}
