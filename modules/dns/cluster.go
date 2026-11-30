package dns

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/netip"
	"slices"
	"strconv"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The cluster module keeps its servers with the dns role as secondaries of
// every zone, and moves accounts between servers, through dns.records.

var (
	_ capabilities.DNSSecondaries = (*records)(nil)
	_ capabilities.DNSMoves       = (*records)(nil)
)

// clusterAddresses are the addresses an account's new zones point at
// while it runs on a server of the cluster rather than this one; ok is
// false when they point at this server's.
func (m *Module) clusterAddresses(ctx context.Context, rd store.Reader, account store.ID) ([]capabilities.NetworkAddress, bool, error) {
	s, err := capabilities.Servers.Get(m.capabilities())
	if err != nil {
		return nil, false, nil
	}
	c, ok := s.(capabilities.ClusterAddresses)
	if !ok {
		return nil, false, nil
	}
	list, ok, err := c.AccountAddresses(ctx, rd, account)
	if err != nil || !ok {
		return nil, false, err
	}
	out := make([]capabilities.NetworkAddress, 0, len(list))
	for _, a := range list {
		out = append(out, capabilities.NetworkAddress{IP: a})
	}
	return out, true, nil
}

// movedTTLLabel keeps on a record the TTL it had before a move lowered it,
// 0 for the zone's.
const movedTTLLabel = "racksail.com/ttl-before-move"

// Secondary implements capabilities.DNSSecondaries.
func (r *records) Secondary(ctx context.Context, rd store.Reader, req capabilities.DNSSecondaryRequest) ([]changeset.Change, error) {
	if err := req.Owner.Validate(); err != nil {
		return nil, err
	}
	if req.Server == "" || len(req.Addresses) == 0 {
		return nil, errors.New("a cluster secondary needs the server it runs on and that server's addresses")
	}
	spec := SecondarySpec{Title: req.Title, Type: SecondaryCluster, Addresses: addrStrings(req.Addresses), Primaries: addrStrings(req.Primaries)}
	owned, err := capabilities.OwnedBy(ctx, rd, Secondary.Name(), req.Owner.ID)
	if err != nil {
		return nil, err
	}
	var out []changeset.Change
	for i, res := range owned {
		cur, err := Secondary.Decode(res)
		if err != nil {
			return nil, err
		}
		// One secondary per owner, on the server asked for: a secondary
		// can't move, so one elsewhere goes and a new one comes.
		if i > 0 || cur.Server != req.Server {
			out = append(out, changeset.Change{Op: changeset.OpDelete, Kind: Secondary.Name(), ID: cur.ID})
			continue
		}
		next := spec
		next.TSIGName, next.Algorithm, next.TSIGKey = cur.Spec.TSIGName, cur.Spec.Algorithm, cur.Spec.TSIGKey
		next.Nameservers = cur.Spec.Nameservers
		if same, _ := sameJSON(cur.Spec, next); same {
			return out, nil
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return nil, err
		}
		return append(out, changeset.Change{Op: changeset.OpUpdate, Kind: Secondary.Name(), ID: cur.ID, Revision: cur.Revision, Spec: raw, Labels: maps.Clone(cur.Labels)}), nil
	}
	// Hooks add the secondary, and what hooks add carries no secret, so
	// its transfers aren't signed; the address lists keep them to the two
	// servers.
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	return append(out, changeset.Change{
		Op: changeset.OpCreate, Kind: Secondary.Name(), ID: store.NewID(Secondary.Info().Prefix), Scope: store.ServerScope(),
		Server: req.Server, Spec: raw, Labels: req.Owner.Labels(nil),
	}), nil
}

// DropSecondary implements capabilities.DNSSecondaries.
func (r *records) DropSecondary(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	return capabilities.ReleaseOwned(ctx, rd, owner, Secondary.Name())
}

// LowerTTLs implements capabilities.DNSMoves.
func (r *records) LowerTTLs(ctx context.Context, rd store.Reader, account store.ID, ttl uint32) ([]changeset.Change, error) {
	if ttl == 0 {
		return nil, errors.New("give the TTL to keep records at")
	}
	settings, err := settingsOf(ctx, rd)
	if err != nil {
		return nil, err
	}
	var out []changeset.Change
	err = r.eachAccountRecord(ctx, rd, account, func(z *store.Object[ZoneSpec, ZoneStatus], rec *store.Object[RecordSpec, RecordStatus]) error {
		effective := rec.Spec.TTL
		if effective == 0 {
			effective = z.Spec.TTL
		}
		if effective == 0 {
			effective = settings.ttl()
		}
		if effective <= ttl {
			return nil
		}
		spec := rec.Spec
		spec.TTL = ttl
		labels := maps.Clone(rec.Labels)
		if labels == nil {
			labels = map[string]string{}
		}
		// A record lowered already, and asked to be shorter still, keeps
		// the TTL it had before it was first lowered, to give back.
		if _, lowered := labels[movedTTLLabel]; !lowered {
			labels[movedTTLLabel] = strconv.FormatUint(uint64(rec.Spec.TTL), 10)
		}
		c, err := recordUpdate(rec, spec, labels)
		if err != nil {
			return err
		}
		out = append(out, c)
		return nil
	})
	return out, err
}

// Repoint implements capabilities.DNSMoves.
func (r *records) Repoint(ctx context.Context, rd store.Reader, account store.ID, from, to []netip.Addr) ([]changeset.Change, error) {
	var out []changeset.Change
	err := r.eachAccountRecord(ctx, rd, account, func(z *store.Object[ZoneSpec, ZoneStatus], rec *store.Object[RecordSpec, RecordStatus]) error {
		spec, labels := rec.Spec, maps.Clone(rec.Labels)
		changed := false
		if spec.Type == TypeA || spec.Type == TypeAAAA {
			if a, err := netip.ParseAddr(spec.Value); err == nil && slices.Contains(from, a.Unmap()) {
				// A public address is replaced only by a public one, and a
				// private one by a private one: a record people reach
				// mustn't end up on an address only the cluster reaches.
				for _, b := range to {
					if b.Is4() == a.Unmap().Is4() && b.IsPrivate() == a.Unmap().IsPrivate() {
						spec.Value, changed = b.String(), true
						break
					}
				}
			}
		}
		if before, ok := labels[movedTTLLabel]; ok {
			n, err := strconv.ParseUint(before, 10, 32)
			if err == nil {
				spec.TTL = uint32(n)
			}
			delete(labels, movedTTLLabel)
			changed = true
		}
		if !changed {
			return nil
		}
		c, err := recordUpdate(rec, spec, labels)
		if err != nil {
			return err
		}
		out = append(out, c)
		return nil
	})
	return out, err
}

// eachAccountRecord calls fn with every record of the zones an account's
// own name server serves.
func (r *records) eachAccountRecord(ctx context.Context, rd store.Reader, account store.ID, fn func(*store.Object[ZoneSpec, ZoneStatus], *store.Object[RecordSpec, RecordStatus]) error) error {
	scope := store.AccountScope(account)
	zones, err := listTyped(ctx, rd, Zone, store.Query{Scope: &scope})
	if err != nil {
		return err
	}
	for _, z := range zones {
		if z.Deleted() || z.Spec.mode() != ModePrimary {
			continue
		}
		recs, err := zoneRecords(ctx, rd, z.ID)
		if err != nil {
			return err
		}
		for _, rec := range recs {
			if rec.Deleted() {
				continue
			}
			if err := fn(z, rec); err != nil {
				return err
			}
		}
	}
	return nil
}

func recordUpdate(rec *store.Object[RecordSpec, RecordStatus], spec RecordSpec, labels map[string]string) (changeset.Change, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return changeset.Change{}, err
	}
	if labels == nil {
		labels = map[string]string{}
	}
	return changeset.Change{Op: changeset.OpUpdate, Kind: Record.Name(), ID: rec.ID, Revision: rec.Revision, Spec: raw, Labels: labels}, nil
}

func addrStrings(addrs []netip.Addr) []string {
	var out []string
	for _, a := range addrs {
		if a.IsValid() {
			out = append(out, a.String())
		}
	}
	return out
}

func sameJSON(a, b any) (bool, error) {
	ra, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	rb, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	return string(ra) == string(rb), nil
}
