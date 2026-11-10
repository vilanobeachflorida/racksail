package dns

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// External zones are served by an outside DNS service through a provider
// at provide.dns, usually an add-on's. Racksail keeps their records, and
// sends each record set there as it changes.

// openProvider connects the provider a connection names, with its saved
// settings and its secret filled in.
func (m *Module) openProvider(ctx context.Context, c *store.Object[ConnectionSpec, ConnectionStatus]) (hooks.DNSProvider, error) {
	runner := m.hooks()
	if runner == nil {
		return nil, ErrProviderMissing.New("provider", c.Spec.Provider)
	}
	reg, ok := runner.Registry.Provider(hooks.ProvideDNS, c.Spec.Provider)
	if !ok {
		return nil, ErrProviderMissing.New("provider", c.Spec.Provider)
	}
	settings := map[string]any{}
	for k, v := range c.Spec.Settings {
		settings[k] = v
	}
	if c.Spec.Secret != "" {
		svc := m.services()
		if svc == nil || svc.Secrets == nil {
			return nil, ErrProviderMissing.New("provider", c.Spec.Provider)
		}
		v, err := svc.Secrets.Get(ctx, secrets.Ref(c.Spec.Secret))
		if err != nil {
			return nil, err
		}
		settings["secret"] = string(v)
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	v, err := reg.Provider.Open(ctx, raw)
	if err != nil {
		return nil, ErrProviderFailed.New("provider", c.Spec.Title, "reason", i18n.From(err).Message)
	}
	switch p := v.(type) {
	case hooks.DNSProvider:
		return p, nil
	case auth.Caller:
		return hooks.RemoteDNSProvider(p), nil
	}
	return nil, ErrProviderMissing.New("provider", c.Spec.Provider)
}

// connectionOf reads an external zone's connection and opens it.
func (m *Module) connectionOf(ctx context.Context, rd store.Reader, z *store.Object[ZoneSpec, ZoneStatus]) (hooks.DNSProvider, *store.Object[ConnectionSpec, ConnectionStatus], error) {
	c, err := Connection.Get(ctx, rd, z.Spec.Connection)
	if err != nil {
		return nil, nil, ErrConnectionMissing.New("connection", string(z.Spec.Connection))
	}
	p, err := m.openProvider(ctx, c)
	return p, c, err
}

// providerZones lists the zones a connection's service holds.
func (m *Module) providerZones(ctx context.Context, rd store.Reader, c *store.Object[ConnectionSpec, ConnectionStatus]) ([]string, error) {
	p, err := m.openProvider(ctx, c)
	if err != nil {
		return nil, err
	}
	zones, err := p.Zones(ctx)
	if err != nil {
		return nil, ErrProviderFailed.New("provider", c.Spec.Title, "reason", err.Error())
	}
	sort.Strings(zones)
	return zones, nil
}

// syncEffect is what sending records to an outside service looks like in
// a preview.
func syncEffect(z *store.Object[ZoneSpec, ZoneStatus], what string) system.Effect {
	detail := z.Spec.Name
	if what != "" {
		detail = what
	}
	return system.Effect{Type: system.EffectNetwork, Action: "update", Target: "external DNS of " + z.Spec.Name, Detail: detail}
}

// externalZonePlan changes nothing on the server: the records go to the
// outside service once applied.
func (m *Module) externalZonePlan(ctx context.Context, rd store.Reader, z *store.Object[ZoneSpec, ZoneStatus]) (reconcile.Plan, error) {
	if z.Deleted() {
		return reconcile.Plan{}, nil
	}
	return reconcile.Plan{Effects: []system.Effect{syncEffect(z, "")}}, nil
}

// applyExternalZone checks the service holds the zone and sends it every
// record set that differs there.
func (m *Module) applyExternalZone(ctx context.Context, req reconcile.Request, z *store.Object[ZoneSpec, ZoneStatus], st ZoneStatus) (any, error) {
	p, c, err := m.connectionOf(ctx, req.Read, z)
	if err != nil {
		return st, failWith(&st.Status, z.Generation, err)
	}
	zones, err := p.Zones(ctx)
	if err != nil {
		return st, failWith(&st.Status, z.Generation, ErrProviderFailed.New("provider", c.Spec.Title, "reason", err.Error()))
	}
	if !slices.Contains(zones, z.Spec.Name) {
		return st, failWith(&st.Status, z.Generation, ErrProviderZone.New("provider", c.Spec.Title, "zone", z.Spec.Name))
	}
	if err := m.pushSets(ctx, req.Read, p, c, z); err != nil {
		return st, failWith(&st.Status, z.Generation, err)
	}
	recs, err := zoneRecords(ctx, req.Read, z.ID)
	if err != nil {
		return st, err
	}
	st.Records, st.Provider, st.File, st.DNSSEC = len(recs), c.Spec.Title, "", nil
	return st, nil
}

// pushZone sends an external zone's records to its service again.
func (m *Module) pushZone(ctx context.Context, rd store.Reader, z *store.Object[ZoneSpec, ZoneStatus]) error {
	p, c, err := m.connectionOf(ctx, rd, z)
	if err != nil {
		return err
	}
	return m.pushSets(ctx, rd, p, c, z)
}

// recordSets groups a zone's records into sets of one name and type, with
// their values sorted.
func recordSets(z *store.Object[ZoneSpec, ZoneStatus], recs []*store.Object[RecordSpec, RecordStatus]) map[RecordSet]hooks.DNSRecordSet {
	out := map[RecordSet]hooks.DNSRecordSet{}
	for _, r := range recs {
		value, err := NormalizeValue(r.Spec.Type, r.Spec.Value)
		if err != nil {
			continue
		}
		key := RecordSet{Name: r.Spec.Name, Type: r.Spec.Type}
		set := out[key]
		set.Name, set.Type = absoluteName(r.Spec.Name, z.Spec.Name), r.Spec.Type
		if set.TTL == 0 || (r.Spec.TTL != 0 && r.Spec.TTL < set.TTL) {
			set.TTL = r.Spec.TTL
		}
		if !slices.Contains(set.Values, value) {
			set.Values = append(set.Values, value)
		}
		out[key] = set
	}
	for k, set := range out {
		if set.TTL == 0 {
			set.TTL = z.Spec.TTL
		}
		sort.Strings(set.Values)
		out[k] = set
	}
	return out
}

// pushSets sends every record set of a zone that differs at the service.
func (m *Module) pushSets(ctx context.Context, rd store.Reader, p hooks.DNSProvider, c *store.Object[ConnectionSpec, ConnectionStatus], z *store.Object[ZoneSpec, ZoneStatus]) error {
	recs, err := zoneRecords(ctx, rd, z.ID)
	if err != nil {
		return err
	}
	there, err := p.Records(ctx, z.Spec.Name)
	if err != nil {
		return ErrProviderFailed.New("provider", c.Spec.Title, "reason", err.Error())
	}
	have := map[RecordSet][]string{}
	for _, r := range there {
		rel, ok := relativeName(r.Name, z.Spec.Name)
		if !ok {
			continue
		}
		value, err := NormalizeValue(r.Type, r.Value)
		if err != nil {
			value = r.Value
		}
		key := RecordSet{Name: rel, Type: r.Type}
		have[key] = append(have[key], value)
	}
	sets := recordSets(z, recs)
	keys := make([]RecordSet, 0, len(sets))
	for k := range sets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Name+string(keys[i].Type) < keys[j].Name+string(keys[j].Type) })
	var errs []error
	for _, k := range keys {
		current := have[k]
		sort.Strings(current)
		if slices.Equal(current, sets[k].Values) {
			continue
		}
		if err := p.SetRecords(ctx, z.Spec.Name, sets[k]); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return ErrProviderFailed.New("provider", c.Spec.Title, "reason", err.Error())
	}
	return nil
}

// pushRecord sends the set a record is in, and the set it was in before
// when its name or type changed. It returns the set the record is in now.
func (m *Module) pushRecord(ctx context.Context, rd store.Reader, z *store.Object[ZoneSpec, ZoneStatus], rec *store.Object[RecordSpec, RecordStatus]) (*RecordSet, error) {
	p, c, err := m.connectionOf(ctx, rd, z)
	if err != nil {
		return nil, err
	}
	recs, err := zoneRecords(ctx, rd, z.ID)
	if err != nil {
		return nil, err
	}
	sets := recordSets(z, recs)
	push := func(key RecordSet) error {
		set, ok := sets[key]
		if !ok {
			set = hooks.DNSRecordSet{Name: absoluteName(key.Name, z.Spec.Name), Type: key.Type, Values: []string{}}
		}
		if err := p.SetRecords(ctx, z.Spec.Name, set); err != nil {
			return ErrProviderFailed.New("provider", c.Spec.Title, "reason", err.Error())
		}
		return nil
	}
	now := RecordSet{Name: rec.Spec.Name, Type: rec.Spec.Type}
	if err := push(now); err != nil {
		return nil, err
	}
	if old := rec.Status.Published; old != nil && *old != now {
		if err := push(*old); err != nil {
			return nil, err
		}
	}
	if rec.Deleted() {
		return nil, nil
	}
	return &now, nil
}

// providerRecords reads what an outside service holds for a zone, for an
// import.
func (m *Module) providerRecords(ctx context.Context, rd store.Reader, connection store.ID, zone string) (*ImportedZone, error) {
	c, err := Connection.Get(ctx, rd, connection)
	if err != nil {
		return nil, ErrConnectionMissing.New("connection", string(connection))
	}
	p, err := m.openProvider(ctx, c)
	if err != nil {
		return nil, err
	}
	list, err := p.Records(ctx, zone)
	if err != nil {
		return nil, ErrProviderFailed.New("provider", c.Spec.Title, "reason", err.Error())
	}
	out := &ImportedZone{Name: zone, TTL: defaultTTL, Records: []ImportedRecord{}}
	seen := map[ImportedRecord]bool{}
	for _, r := range list {
		rel, ok := relativeName(r.Name, zone)
		switch {
		case !ok:
			continue
		case r.Type == capabilities.DNSNS && rel == Apex:
			out.Nameservers = append(out.Nameservers, cleanName(r.Value))
			continue
		}
		value, err := NormalizeValue(r.Type, r.Value)
		if err != nil {
			out.Skipped = append(out.Skipped, SkippedRecord{Name: r.Name, Type: string(r.Type), Reason: err.Error()})
			continue
		}
		rec := ImportedRecord{Name: rel, Type: r.Type, TTL: r.TTL, Value: value}
		if !seen[rec] {
			seen[rec] = true
			out.Records = append(out.Records, rec)
		}
	}
	SortImported(out.Records)
	return out, nil
}
