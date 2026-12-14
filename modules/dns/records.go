package dns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// records is dns.records: the records other modules keep for their
// resources, as dns.record resources labelled with their owner in the
// zones this server keeps.
type records struct{ m *Module }

var _ capabilities.DNSRecords = (*records)(nil)

// zoneInfo describes a zone for consumers.
func (r *records) zoneInfo(ctx context.Context, rd store.Reader, z *store.Object[ZoneSpec, ZoneStatus]) capabilities.DNSZone {
	out := capabilities.DNSZone{ID: z.ID, Name: z.Spec.Name, Scope: z.Scope, Nameservers: z.Status.Nameservers}
	if z.Spec.mode() == ModeExternal {
		if c, err := Connection.Get(ctx, rd, z.Spec.Connection); err == nil {
			out.Provider = c.Spec.Provider
		}
	}
	if len(out.Nameservers) == 0 && z.Spec.mode() == ModePrimary {
		if ns, err := nameserversFor(ctx, rd, z.Scope, z.Spec.Nameservers, z.Spec.Name, environment{}); err == nil {
			out.Nameservers = ns.names()
		}
	}
	return out
}

// Zone implements capabilities.DNSRecords.
func (r *records) Zone(ctx context.Context, rd store.Reader, name string) (capabilities.DNSZone, bool, error) {
	z, _, err := zoneFor(ctx, rd, cleanName(name))
	if err != nil || z == nil {
		return capabilities.DNSZone{}, false, err
	}
	return r.zoneInfo(ctx, rd, z), true, nil
}

// wanted is one record an owner asks for, placed in its zone.
type wanted struct {
	zone  *store.Object[ZoneSpec, ZoneStatus]
	name  string
	typ   RecordType
	value string
	ttl   uint32
	asked capabilities.DNSRecord
}

func (w wanted) key() string {
	return string(w.zone.ID) + "\x00" + w.name + "\x00" + string(w.typ) + "\x00" + w.value
}

// clash says why a record can't be at a name beside another.
func clash(a, b RecordType) string {
	switch {
	case a == TypeCNAME || b == TypeCNAME:
		return "a CNAME can't share its name with other records"
	case a == TypeALIAS && (b == TypeA || b == TypeAAAA || b == TypeALIAS),
		b == TypeALIAS && (a == TypeA || a == TypeAAAA):
		return "an ALIAS makes the name's addresses itself, so it can't share it with other addresses"
	}
	return ""
}

// Ensure implements capabilities.DNSRecords.
func (r *records) Ensure(ctx context.Context, rd store.Reader, req capabilities.DNSRecordsRequest) (capabilities.DNSRecordsPlan, error) {
	var plan capabilities.DNSRecordsPlan
	if err := req.Owner.Validate(); err != nil {
		return plan, err
	}
	var errs []error
	for _, rec := range req.Records {
		if err := rec.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return plan, err
	}
	ownedRes, err := capabilities.OwnedBy(ctx, rd, Record.Name(), req.Owner.ID)
	if err != nil {
		return plan, err
	}
	owned := make([]*store.Object[RecordSpec, RecordStatus], 0, len(ownedRes))
	for _, r := range ownedRes {
		o, err := Record.Decode(r)
		if err != nil {
			return plan, err
		}
		owned = append(owned, o)
	}
	ownedIDs := map[store.ID]bool{}
	for _, o := range owned {
		ownedIDs[o.ID] = true
	}
	// held are the zones that hold records of the owner's already, which a
	// request for new zones leaves as they are, unread.
	var held map[store.ID]bool
	if req.NewZones {
		held = map[store.ID]bool{}
		for _, o := range owned {
			held[o.Spec.Zone] = true
		}
	}
	// The records of each zone, read once.
	zoneRecs := map[store.ID][]*store.Object[RecordSpec, RecordStatus]{}
	recordsOf := func(z store.ID) ([]*store.Object[RecordSpec, RecordStatus], error) {
		if list, ok := zoneRecs[z]; ok {
			return list, nil
		}
		list, err := zoneRecords(ctx, rd, z)
		zoneRecs[z] = list
		return list, err
	}
	var want []wanted
	for _, rec := range req.Records {
		rec.Owner = req.Owner.ID
		z, rel, err := zoneFor(ctx, rd, rec.Name)
		if err != nil {
			return plan, err
		}
		if z == nil {
			plan.Manual = append(plan.Manual, rec)
			continue
		}
		// A zone there before the owner last asked had its records then.
		if held[z.ID] || req.NewZones && !req.Since.IsZero() && !z.CreatedAt.After(req.Since) {
			continue
		}
		// Records go only in the owner's own zones; the server's own
		// resources, which only administrators make, may use any.
		if z.Scope != req.Owner.Scope && req.Owner.Scope.Level != store.ScopeServer {
			plan.Conflicts = append(plan.Conflicts, capabilities.DNSConflict{Record: rec, Reason: "the zone " + z.Spec.Name + " that serves the name belongs to someone else on this server"})
			continue
		}
		info := r.zoneInfo(ctx, rd, z)
		if !slices.ContainsFunc(plan.Zones, func(have capabilities.DNSZone) bool { return have.ID == info.ID }) {
			plan.Zones = append(plan.Zones, info)
		}
		value, err := NormalizeValue(rec.Type, rec.Value)
		if err != nil {
			return plan, fmt.Errorf("the %s record of %s: %w", rec.Type, rec.Name, err)
		}
		w := wanted{zone: z, name: rel, typ: rec.Type, value: value, ttl: rec.TTL, asked: rec}
		if rel == Apex && (rec.Type == TypeNS || rec.Type == TypeDS || rec.Type == TypeCNAME) {
			plan.Conflicts = append(plan.Conflicts, capabilities.DNSConflict{Record: rec, Reason: "the zone's own name can't have a " + string(rec.Type) + " record that isn't the zone's"})
			continue
		}
		list, err := recordsOf(z.ID)
		if err != nil {
			return plan, err
		}
		var with []capabilities.DNSRecord
		present, reason := false, ""
		for _, o := range list {
			if ownedIDs[o.ID] || o.Spec.Name != rel {
				continue
			}
			ov, _ := NormalizeValue(o.Spec.Type, o.Spec.Value)
			if o.Spec.Type == w.typ && ov == w.value {
				present = true
				continue
			}
			if why := clash(w.typ, o.Spec.Type); why != "" {
				reason = why
				with = append(with, publicRecord(z, o))
			}
		}
		// What the owner asks for must fit together too.
		for _, other := range want {
			if other.zone.ID == z.ID && other.name == rel && other.key() != w.key() {
				if why := clash(w.typ, other.typ); why != "" {
					reason = why
					with = append(with, other.asked)
				}
			}
		}
		switch {
		case len(with) > 0:
			plan.Conflicts = append(plan.Conflicts, capabilities.DNSConflict{Record: rec, With: with, Reason: reason})
		case present:
			// Someone added it already; it stays theirs.
		default:
			if !slices.ContainsFunc(want, func(o wanted) bool { return o.key() == w.key() }) {
				want = append(want, w)
			}
		}
	}
	if req.NewZones {
		err := appendCreates(&plan, want, req.Owner)
		return plan, err
	}
	// Deletes come first, so a record that replaces another of the owner's
	// at the same name passes validation.
	have := map[string]bool{}
	var updates []changeset.Change
	for _, o := range owned {
		z, ok := zoneOf(want, o.Spec.Zone)
		value, _ := NormalizeValue(o.Spec.Type, o.Spec.Value)
		key := string(o.Spec.Zone) + "\x00" + o.Spec.Name + "\x00" + string(o.Spec.Type) + "\x00" + value
		i := slices.IndexFunc(want, func(w wanted) bool { return w.key() == key })
		if !ok || i < 0 || have[key] {
			plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpDelete, Kind: Record.Name(), ID: o.ID})
			continue
		}
		have[key] = true
		if o.Spec.TTL != want[i].ttl {
			spec := o.Spec
			spec.TTL = want[i].ttl
			raw, err := json.Marshal(spec)
			if err != nil {
				return plan, err
			}
			updates = append(updates, changeset.Change{Op: changeset.OpUpdate, Kind: Record.Name(), ID: o.ID, Scope: z.Scope, Spec: raw, Labels: o.Labels})
		}
	}
	plan.Changes = append(plan.Changes, updates...)
	err = appendCreates(&plan, slices.DeleteFunc(want, func(w wanted) bool { return have[w.key()] }), req.Owner)
	return plan, err
}

// appendCreates adds the creation of wanted records, kept for owner, to a
// plan.
func appendCreates(plan *capabilities.DNSRecordsPlan, want []wanted, owner capabilities.Owner) error {
	for _, w := range want {
		raw, err := json.Marshal(RecordSpec{Zone: w.zone.ID, Name: w.name, Type: w.typ, TTL: w.ttl, Value: w.value})
		if err != nil {
			return err
		}
		plan.Changes = append(plan.Changes, changeset.Change{
			Op: changeset.OpCreate, Kind: Record.Name(), Scope: w.zone.Scope, Spec: raw, Labels: owner.Labels(nil),
		})
	}
	return nil
}

// zoneOf finds the zone an owner's wanted records place in a zone ID.
func zoneOf(want []wanted, id store.ID) (*store.Object[ZoneSpec, ZoneStatus], bool) {
	for _, w := range want {
		if w.zone.ID == id {
			return w.zone, true
		}
	}
	return nil, false
}

// publicRecord describes a record for consumers, with its full name.
func publicRecord(z *store.Object[ZoneSpec, ZoneStatus], r *store.Object[RecordSpec, RecordStatus]) capabilities.DNSRecord {
	value, err := NormalizeValue(r.Spec.Type, r.Spec.Value)
	if err != nil {
		value = r.Spec.Value
	}
	return capabilities.DNSRecord{
		Name: absoluteName(r.Spec.Name, z.Spec.Name), Type: r.Spec.Type, TTL: r.Spec.TTL, Value: value,
		Owner: store.ID(r.Labels[capabilities.OwnerLabel]),
	}
}

// Release implements capabilities.DNSRecords.
func (r *records) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	return capabilities.ReleaseOwned(ctx, rd, owner, Record.Name())
}

// Records implements capabilities.DNSRecords.
func (r *records) Records(ctx context.Context, rd store.Reader, name string, types ...capabilities.DNSRecordType) ([]capabilities.DNSRecord, error) {
	z, rel, err := zoneFor(ctx, rd, cleanName(name))
	if err != nil || z == nil {
		return nil, err
	}
	list, err := zoneRecords(ctx, rd, z.ID)
	if err != nil {
		return nil, err
	}
	var out []capabilities.DNSRecord
	for _, rec := range list {
		if rec.Spec.Name == rel && (len(types) == 0 || slices.Contains(types, rec.Spec.Type)) {
			out = append(out, publicRecord(z, rec))
		}
	}
	sortRecords(out)
	return out, nil
}

// sortRecords orders records by type, then value.
func sortRecords(list []capabilities.DNSRecord) {
	slices.SortFunc(list, func(a, b capabilities.DNSRecord) int {
		if a.Type != b.Type {
			return typeOrder[a.Type] - typeOrder[b.Type]
		}
		return strings.Compare(a.Value, b.Value)
	})
}

// Answer implements capabilities.DNSRecords: what the zone file the name
// server serves answers, which leaves out records of another scope than
// the zone's.
func (r *records) Answer(ctx context.Context, rd store.Reader, name string, types ...capabilities.DNSRecordType) ([]capabilities.DNSRecord, bool, error) {
	name = cleanName(name)
	z, rel, err := zoneFor(ctx, rd, name)
	if err != nil || z == nil {
		return nil, false, err
	}
	list, err := zoneRecords(ctx, rd, z.ID)
	if err != nil {
		return nil, false, err
	}
	byName := map[string][]*store.Object[RecordSpec, RecordStatus]{}
	for _, rec := range list {
		if rec.Scope == z.Scope {
			byName[rec.Spec.Name] = append(byName[rec.Spec.Name], rec)
		}
	}
	// NS records below the apex hand the names at and below them to other
	// name servers, which answer for them instead.
	for n := rel; n != Apex; n = parentName(n) {
		if slices.ContainsFunc(byName[n], func(rec *store.Object[RecordSpec, RecordStatus]) bool { return rec.Spec.Type == TypeNS }) {
			return nil, false, nil
		}
	}
	// A name the zone doesn't have takes the wildcard of the closest name
	// above it that it has, the apex at the least, or has no records when
	// that has no wildcard.
	source := rel
	for !nameThere(byName, source) {
		source = parentName(source)
		if nameThere(byName, source) {
			source = wildcardBelow(source)
			break
		}
	}
	var out []capabilities.DNSRecord
	for _, rec := range byName[source] {
		if len(types) == 0 || slices.Contains(types, rec.Spec.Type) {
			pr := publicRecord(z, rec)
			pr.Name = name
			out = append(out, pr)
		}
	}
	sortRecords(out)
	return out, true, nil
}

// parentName is the relative name one label up, the apex above a name of
// one label.
func parentName(rel string) string {
	if _, parent, ok := strings.Cut(rel, "."); ok {
		return parent
	}
	return Apex
}

// wildcardBelow is the relative name of the wildcard right below a name.
func wildcardBelow(rel string) string {
	if rel == Apex {
		return "*"
	}
	return "*." + rel
}

// nameThere reports whether a zone has a relative name: records at it,
// or at a name below it, which make it there without records of its own.
// The apex always is.
func nameThere[T any](byName map[string]T, rel string) bool {
	if rel == Apex {
		return true
	}
	for n := range byName {
		if n == rel || strings.HasSuffix(n, "."+rel) {
			return true
		}
	}
	return false
}

// Check implements capabilities.DNSRecords.
func (r *records) Check(ctx context.Context, list []capabilities.DNSRecord) ([]capabilities.DNSRecordCheck, error) {
	var errs []error
	for _, rec := range list {
		if err := rec.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return r.m.checkPublic(ctx, list), nil
}
