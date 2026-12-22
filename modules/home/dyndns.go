package home

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// conditionPublished says whether a name's records point at the address
// last seen.
const conditionPublished = "Published"

// published sets a name's phase and Published condition from how keeping
// it current went: degraded, with what to do, when it couldn't be.
func published(st *DynamicDNSStatus, generation int64, err error, now time.Time) {
	if err == nil {
		st.SetCondition(store.Condition{Type: conditionPublished, Status: store.ConditionTrue, Reason: "Current", ObservedGeneration: generation}, now)
		if st.Phase == store.PhaseDegraded {
			st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
		}
		return
	}
	e := i18n.From(err)
	st.SetCondition(store.Condition{Type: conditionPublished, Status: store.ConditionFalse, Reason: "NotPublished", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, now)
	if st.Phase == store.PhaseReady || st.Phase == store.PhaseDegraded {
		st.Phase, st.Message, st.Code, st.Params = store.PhaseDegraded, e.Message, e.Code, e.Params
	}
}

// openProvider connects a name's outside DNS provider with its settings
// and secret. An add-on's provider opens to a caller of its socket, which
// hooks.RemoteDNSProvider speaks to and holds to what it may answer.
func (m *Module) openProvider(ctx context.Context, spec DynamicDNSSpec) (hooks.DNSProvider, error) {
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil {
		return nil, ErrUnknownProvider.New("provider", spec.Provider)
	}
	reg, ok := svc.Hooks.Registry.Provider(hooks.ProvideDNS, spec.Provider)
	if !ok {
		return nil, ErrUnknownProvider.New("provider", spec.Provider)
	}
	settings := map[string]any{}
	for k, v := range spec.Settings {
		settings[k] = v
	}
	if spec.Secret != "" {
		secret, err := secretOf(ctx, svc.Secrets, spec.Secret)
		if err != nil {
			return nil, fmt.Errorf("the provider's secret: %w", err)
		}
		settings["secret"] = secret
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	v, err := reg.Provider.Open(ctx, raw)
	if err != nil {
		return nil, err
	}
	switch p := v.(type) {
	case hooks.DNSProvider:
		return p, nil
	case auth.Caller:
		return hooks.RemoteDNSProvider(p), nil
	}
	return nil, fmt.Errorf("the provider %s, from %s, returned %T, which isn't a DNS provider", spec.Provider, reg.Owner, v)
}

// providerZone is the zone a name's records go in at its provider: the one
// its settings name, or the longest of the provider's zones it is in.
func providerZone(ctx context.Context, p hooks.DNSProvider, spec DynamicDNSSpec) (string, error) {
	if spec.Zone != "" {
		return spec.Zone, nil
	}
	zones, err := p.Zones(ctx)
	if err != nil {
		return "", err
	}
	best := ""
	for _, z := range zones {
		if hooks.InDNSZone(spec.Name, z) && len(z) > len(best) {
			best = z
		}
	}
	if best == "" {
		return "", ErrNoZone.New("provider", spec.Provider, "name", spec.Name)
	}
	return best, nil
}

// setAtProvider makes the name's A and AAAA records at its provider the
// addresses given; an empty one removes that family's records, for the
// families the name keeps.
func setAtProvider(ctx context.Context, p hooks.DNSProvider, zone string, spec DynamicDNSSpec, v4, v6 string) error {
	sets := []struct {
		typ   capabilities.DNSRecordType
		value string
		keep  bool
	}{
		{capabilities.DNSA, v4, spec.Addresses != "ipv6"},
		{capabilities.DNSAAAA, v6, spec.Addresses != "ipv4"},
	}
	for _, s := range sets {
		set := hooks.DNSRecordSet{Name: spec.Name, Type: s.typ, TTL: uint32(spec.TTL), Values: []string{}}
		if s.keep && s.value != "" {
			set.Values = []string{s.value}
		}
		if s.keep && s.value == "" {
			continue
		}
		if err := set.Validate(); err != nil {
			return err
		}
		if err := p.SetRecords(ctx, zone, set); err != nil {
			return err
		}
	}
	return nil
}

// publishName keeps what a name's settings ask for: at an outside provider
// its records at the addresses last seen, and for a zone this server serves
// what the reconcile can say of it, as the change sets keep its records.
func (m *Module) publishName(ctx context.Context, obj *store.Object[DynamicDNSSpec, DynamicDNSStatus], st *DynamicDNSStatus) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	now := time.Now()
	if obj.Spec.Provider == providerRacksail {
		published(st, obj.Generation, m.racksailZone(ctx, obj.Spec, st), now)
		return nil
	}
	st.Manual = nil
	p, err := m.openProvider(ctx, obj.Spec)
	if err != nil {
		published(st, obj.Generation, err, now)
		return nil
	}
	zone, err := providerZone(ctx, p, obj.Spec)
	if err != nil {
		published(st, obj.Generation, err, now)
		return nil
	}
	st.Zone = zone
	if st.IPv4 != "" || st.IPv6 != "" {
		err = setAtProvider(ctx, p, zone, obj.Spec, st.IPv4, st.IPv6)
	}
	published(st, obj.Generation, err, now)
	return nil
}

// publishChecked publishes a name at the addresses its last check found,
// which may be newer than those of the name the reconcile read, unless the
// name was deleted since. Checks wait meanwhile, so none points the name
// elsewhere while it is published.
func (m *Module) publishChecked(ctx context.Context, obj *store.Object[DynamicDNSSpec, DynamicDNSStatus], st *DynamicDNSStatus) error {
	m.namesMu.Lock()
	defer m.namesMu.Unlock()
	if svc := m.services(); svc != nil {
		cur, err := DynamicDNS.Get(ctx, svc.Store, obj.ID)
		if store.ErrNotFound.Is(err) || err == nil && cur.Deleted() {
			return nil
		}
		if err == nil {
			checked(st, cur.Status)
		}
	}
	return m.publishName(ctx, obj, st)
}

// checked copies what checking a name records, the addresses it found and
// when and how it looked, from one status to another.
func checked(to *DynamicDNSStatus, from DynamicDNSStatus) {
	to.IPv4, to.IPv6, to.CarrierNAT = from.IPv4, from.IPv6, from.CarrierNAT
	to.CheckedAt, to.ChangedAt = from.CheckedAt, from.ChangedAt
}

// racksailZone finds the zone this server serves that a name is in.
// Without the DNS module, or a zone of its own, the name waits for one,
// with the records to make by hand meanwhile.
func (m *Module) racksailZone(ctx context.Context, spec DynamicDNSSpec, st *DynamicDNSStatus) error {
	svc := m.services()
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		st.Zone, st.Manual = "", nameRecordsOf(spec, st.IPv4, st.IPv6)
		return ErrNoDNS.New("name", spec.Name)
	}
	zone, ok, err := dns.Zone(ctx, svc.Store, spec.Name)
	if err != nil {
		return err
	}
	if !ok {
		st.Zone, st.Manual = "", nameRecordsOf(spec, st.IPv4, st.IPv6)
		return ErrNotServedHere.New("name", spec.Name)
	}
	st.Zone, st.Manual = zone.Name, nil
	return nil
}

// forgetName removes a deleted name's records. A check that was running
// when the name was deleted finishes first, as it may still point the name
// somewhere, and later ones leave the name alone.
func (m *Module) forgetName(ctx context.Context, obj *store.Object[DynamicDNSSpec, DynamicDNSStatus]) error {
	m.namesMu.Lock()
	defer m.namesMu.Unlock()
	if obj.Spec.Provider == providerRacksail {
		return m.releaseRecords(ctx, obj)
	}
	p, err := m.openProvider(ctx, obj.Spec)
	if ErrUnknownProvider.Is(err) {
		// The provider went, with the add-on that brought it.
		return nil
	}
	if err != nil {
		return err
	}
	zone := obj.Status.Zone
	if zone == "" {
		if zone, err = providerZone(ctx, p, obj.Spec); err != nil {
			return nil
		}
	}
	spec := obj.Spec
	spec.Addresses = "both"
	for _, typ := range []capabilities.DNSRecordType{capabilities.DNSA, capabilities.DNSAAAA} {
		if err := p.SetRecords(ctx, zone, hooks.DNSRecordSet{Name: spec.Name, Type: typ, Values: []string{}}); err != nil {
			return err
		}
	}
	return nil
}

// releaseRecords removes the records a deleted name still has in a zone
// this server serves. Those it had when it was deleted went with its change
// set, so these are of a check that was running then.
func (m *Module) releaseRecords(ctx context.Context, obj *store.Object[DynamicDNSSpec, DynamicDNSStatus]) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		// Without the DNS module no check made any.
		return nil
	}
	changes, err := dns.Release(ctx, svc.Store, obj.ID)
	if err != nil || len(changes) == 0 {
		return err
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{Actor: actor(), Title: "Remove the records of " + obj.Spec.Name, Changes: changes})
	return err
}

// checkName looks up the address the internet sees this server at and
// points a name at it when it changed. A name being deleted is left alone:
// its records are gone, or about to be.
func (m *Module) checkName(ctx context.Context, id store.ID) (CheckOutput, error) {
	svc := m.services()
	if svc == nil {
		return CheckOutput{}, nil
	}
	// The background check and the check action would otherwise both see
	// a new address and point the name at it twice.
	m.namesMu.Lock()
	defer m.namesMu.Unlock()
	obj, err := DynamicDNS.Get(ctx, svc.Store, id)
	if err != nil || obj.Deleted() {
		return CheckOutput{}, err
	}
	now := time.Now().UTC()
	var out CheckOutput
	var lookErr error
	carrier := false
	for _, family := range []int{4, 6} {
		if family == 4 && obj.Spec.Addresses == "ipv6" || family == 6 && obj.Spec.Addresses == "ipv4" {
			continue
		}
		addr, err := LookupAddress.Call(ctx, svc.Agent, AddressInput{Family: family}, agent.CallOptions{Owner: obj.ID})
		switch {
		case err != nil:
			lookErr = err
		case addr.CarrierNAT:
			carrier = true
			lookErr = ErrCarrierNAT.New("address", addr.Address)
		case addr.Address == "":
			// An IPv6 address is missing on many connections; only a
			// family the name keeps alone fails the check.
			if obj.Spec.Addresses != "both" || family == 4 {
				lookErr = addr.Problem()
			}
		case family == 4:
			out.IPv4 = addr.Address
		default:
			out.IPv6 = addr.Address
		}
	}
	// Families that didn't answer keep what they had.
	v4, v6 := out.IPv4, out.IPv6
	if v4 == "" {
		v4 = obj.Status.IPv4
	}
	if v6 == "" {
		v6 = obj.Status.IPv6
	}
	out.Changed = v4 != obj.Status.IPv4 || v6 != obj.Status.IPv6
	// A name that couldn't be pointed at the address last time, or whose
	// settings changed since, is pointed again until it is current.
	cond, ok := obj.Status.Condition(conditionPublished)
	current := ok && cond.Status == store.ConditionTrue && cond.ObservedGeneration == obj.Generation
	var pubErr error
	if (out.Changed || !current) && (v4 != "" || v6 != "") {
		pubErr = m.pointName(ctx, obj, v4, v6)
	}
	err = lookErr
	if pubErr != nil {
		err = pubErr
	}
	st := obj.Status
	// The status says how the check went, so a provider that refused the
	// new address leaves the name degraded rather than current. Without a
	// zone here, the records to make by hand say where the name should
	// point meanwhile.
	checkErr := err
	here := DynamicDNSStatus{IPv4: v4, IPv6: v6, Zone: st.Zone, Manual: st.Manual}
	if obj.Spec.Provider == providerRacksail {
		if zerr := m.racksailZone(ctx, obj.Spec, &here); checkErr == nil {
			checkErr = zerr
		}
	}
	nowBehind := false
	if err := m.updateStatus(ctx, obj.ID, func(r *store.Resource) error {
		o, err := DynamicDNS.Decode(r)
		if err != nil {
			return err
		}
		o.Status.CheckedAt = now
		if out.Changed {
			o.Status.ChangedAt = now
		}
		o.Status.IPv4, o.Status.IPv6 = v4, v6
		nowBehind = carrier && !o.Status.CarrierNAT
		o.Status.CarrierNAT = carrier
		if obj.Spec.Provider == providerRacksail {
			o.Status.Zone, o.Status.Manual = here.Zone, here.Manual
		}
		published(&o.Status, o.Generation, checkErr, now)
		return encodeStatus(r, o.Status)
	}); err != nil {
		return out, err
	}
	if nowBehind {
		publish(ctx, svc, events.Event{
			Type: EventCarrierNAT, Severity: events.SeverityWarning, Subject: obj.ID, Kind: DynamicDNS.Name(), Scope: obj.Scope, Actor: actor(),
			Message: "The internet connection is behind the carrier's own NAT, so " + obj.Spec.Name + " can't reach this server.",
		}, AddressData{Name: obj.Spec.Name})
	}
	data := AddressData{Name: obj.Spec.Name, IPv4: v4, IPv6: v6, Was4: st.IPv4, Was6: st.IPv6}
	switch {
	case pubErr != nil && !out.Changed && !current:
		// It failed the same way before; the name's status says so.
	case pubErr != nil:
		data.Reason = i18n.From(pubErr).Message
		publish(ctx, svc, events.Event{
			Type: EventUpdateFailed, Severity: events.SeverityWarning, Subject: obj.ID, Kind: DynamicDNS.Name(), Scope: obj.Scope, Actor: actor(),
			Message: obj.Spec.Name + " couldn't be pointed at " + strings.Trim(v4+" "+v6, " ") + ": " + data.Reason,
		}, data)
	case out.Changed:
		publish(ctx, svc, events.Event{
			Type: EventAddressChanged, Severity: events.SeverityNotice, Subject: obj.ID, Kind: DynamicDNS.Name(), Scope: obj.Scope, Actor: actor(),
			Message: obj.Spec.Name + " now points at " + strings.Trim(v4+" "+v6, " ") + ".",
		}, data)
		if svc.Hooks != nil {
			svc.Hooks.Notify(ctx, PointAddressChanged, actor(), data)
		}
	}
	return out, err
}

// pointName points a name at new addresses: through a change set of its
// records in a zone this server serves, or at its outside provider.
func (m *Module) pointName(ctx context.Context, obj *store.Object[DynamicDNSSpec, DynamicDNSStatus], v4, v6 string) error {
	svc := m.services()
	if obj.Spec.Provider != providerRacksail {
		p, err := m.openProvider(ctx, obj.Spec)
		if err != nil {
			return err
		}
		zone, err := providerZone(ctx, p, obj.Spec)
		if err != nil {
			return err
		}
		return setAtProvider(ctx, p, zone, obj.Spec, v4, v6)
	}
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		return ErrNoDNS.New("name", obj.Spec.Name)
	}
	plan, err := dns.Ensure(ctx, svc.Store, capabilities.DNSRecordsRequest{
		Owner:   capabilities.Owner{ID: obj.ID, Kind: obj.Kind, Scope: obj.Scope},
		Records: nameRecordsOf(obj.Spec, v4, v6),
	})
	if err != nil {
		return err
	}
	if len(plan.Manual) > 0 {
		return ErrNotServedHere.New("name", obj.Spec.Name)
	}
	if len(plan.Conflicts) > 0 {
		return fmt.Errorf("%s has records of its own that %s", obj.Spec.Name, plan.Conflicts[0].Reason)
	}
	if len(plan.Changes) == 0 {
		return nil
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{
		Actor: actor(), Title: "Point " + obj.Spec.Name + " at " + strings.Trim(v4+" "+v6, " "), Changes: plan.Changes,
	})
	return err
}
