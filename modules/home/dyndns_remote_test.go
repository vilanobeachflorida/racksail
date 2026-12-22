package home

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// addonDNS answers the provide.dns methods the way an add-on does over its
// socket, as JSON, from a provider of its own. Like the add-on runtime's
// providers, it is a caller and not a hooks.DNSProvider.
type addonDNS struct {
	mu sync.Mutex
	p  *capabilitiestest.DNSProvider
}

// use swaps the provider behind the add-on, which the background check
// may be calling meanwhile.
func (a *addonDNS) use(p *capabilitiestest.DNSProvider) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.p = p
}

func (a *addonDNS) provider() *capabilitiestest.DNSProvider {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.p
}

func (a *addonDNS) Call(ctx context.Context, method string, in, out any) error {
	p := a.provider()
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	var answer any = struct{}{}
	switch method {
	case hooks.MethodDNSZones:
		zones, err := p.Zones(ctx)
		if err != nil {
			return err
		}
		answer = hooks.DNSZoneList{Zones: zones}
	case hooks.MethodDNSRecords:
		var q hooks.DNSZoneName
		if err := json.Unmarshal(body, &q); err != nil {
			return err
		}
		recs, err := p.Records(ctx, q.Zone)
		if err != nil {
			return err
		}
		answer = hooks.DNSRecordList{Records: recs}
	case hooks.MethodDNSSetRecords:
		var q hooks.DNSSetRecords
		if err := json.Unmarshal(body, &q); err != nil {
			return err
		}
		if err := p.SetRecords(ctx, q.Zone, q.Set); err != nil {
			return err
		}
	default:
		return fmt.Errorf("no method %s", method)
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// A name kept at a DNS provider an add-on brings, such as the Cloudflare
// add-on's, is pointed at the public address through the add-on, and its
// records go when the name does.
func TestDynamicDNSAtAnAddonsProvider(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	remote := &addonDNS{p: capabilitiestest.NewDNSProvider("example.net")}
	if err := te.Hooks.Registry.Register(hooks.Registration{
		Point: hooks.ProvideDNS, Kind: hooks.Provide, Owner: "addon:cloudflare-dns",
		Provider: &hooks.Provider{Name: "cloudflare-dns", Title: "Cloudflare", Open: func(ctx context.Context, settings json.RawMessage) (any, error) {
			var s map[string]any
			_ = json.Unmarshal(settings, &s)
			if s["secret"] != "api-token" {
				return nil, i18n.ErrBadRequest.New("reason", "no token")
			}
			return remote, nil
		}},
	}); err != nil {
		t.Fatal(err)
	}
	name := store.NewID(DynamicDNS.Info().Prefix)
	te.apply(t, "Keep vpn.example.net current at Cloudflare", create(t, DynamicDNS.Name(), name,
		DynamicDNSSpec{Name: "vpn.example.net", Provider: "cloudflare-dns"}, map[string]string{"secret": "api-token"}))
	// A new name is checked at once, by the background work.
	eventually(t, "the first check", func() bool { return len(te.eventsOf(t, EventAddressChanged)) == 1 })
	if _, err := te.m.checkName(ctx, name); err != nil {
		t.Fatal(err)
	}
	recs, _ := remote.provider().Records(ctx, "example.net")
	if len(recs) != 1 || recs[0].Name != "vpn.example.net" || recs[0].Type != capabilities.DNSA || recs[0].Value != "203.0.113.10" {
		t.Errorf("the add-on's records: %+v", recs)
	}
	if n := get(t, te, DynamicDNS, name); n.Status.Zone != "example.net" || n.Status.Phase != store.PhaseReady {
		t.Errorf("the name at the add-on's provider: %+v", n.Status)
	}

	// What the add-on answers is held to the provide.dns rules: a zone
	// that isn't a zone's name fails the check rather than reaching it.
	remote.use(capabilitiestest.NewDNSProvider("Example.NET."))
	if _, err := te.m.checkName(ctx, name); err != nil {
		t.Fatal(err)
	}
	te.Machine.SetDownload(addressServices[4][0], []byte("198.51.100.20\n"))
	if _, err := te.m.checkName(ctx, name); err == nil {
		t.Error("a zone that isn't a zone's name was taken")
	}
	if n := get(t, te, DynamicDNS, name); n.Status.Phase != store.PhaseDegraded {
		t.Errorf("the name after a bad answer: %+v", n.Status)
	}

	remote.use(capabilitiestest.NewDNSProvider("example.net"))
	if _, err := te.m.checkName(ctx, name); err != nil {
		t.Fatal(err)
	}
	if recs, _ := remote.provider().Records(ctx, "example.net"); len(recs) != 1 || recs[0].Value != "198.51.100.20" {
		t.Errorf("the records after the address changed: %+v", recs)
	}
	te.apply(t, "Stop keeping it", remove(DynamicDNS.Name(), name))
	if recs, _ := remote.provider().Records(ctx, "example.net"); len(recs) != 0 {
		t.Errorf("the add-on kept %+v", recs)
	}
}

// noSteps runs the steps of plans that have none.
type noSteps struct{}

func (noSteps) Run(context.Context, []agent.Step) ([]agent.StepResult, error) { return nil, nil }

// A reconcile publishes a name at the address its last check found, which
// may be newer than the one of the name as the reconcile read it, rather
// than pointing the name back at the old one.
func TestNamePublishedWhereLastChecked(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	remote := &addonDNS{p: capabilitiestest.NewDNSProvider("example.net")}
	if err := te.Hooks.Registry.Register(hooks.Registration{
		Point: hooks.ProvideDNS, Kind: hooks.Provide, Owner: "addon:cloudflare-dns",
		Provider: &hooks.Provider{Name: "cloudflare-dns", Title: "Cloudflare", Open: func(context.Context, json.RawMessage) (any, error) {
			return remote, nil
		}},
	}); err != nil {
		t.Fatal(err)
	}
	name := store.NewID(DynamicDNS.Info().Prefix)
	te.apply(t, "Keep vpn.example.net current at Cloudflare", create(t, DynamicDNS.Name(), name,
		DynamicDNSSpec{Name: "vpn.example.net", Provider: "cloudflare-dns"}, map[string]string{"secret": "api-token"}))
	eventually(t, "the first check", func() bool { return len(te.eventsOf(t, EventAddressChanged)) == 1 })
	read, err := te.Store.Get(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	te.Machine.SetDownload(addressServices[4][0], []byte("198.51.100.20\n"))
	if _, err := te.m.checkName(ctx, name); err != nil {
		t.Fatal(err)
	}
	var rec reconcile.Reconciler
	for _, r := range te.m.Reconcilers() {
		if r.Kind() == DynamicDNS.Name() {
			rec = r
		}
	}
	got, err := rec.Apply(ctx, reconcile.Request{Resource: read, Read: te.Store}, reconcile.Plan{}, noSteps{})
	if err != nil {
		t.Fatal(err)
	}
	if st := got.(DynamicDNSStatus); st.IPv4 != "198.51.100.20" {
		t.Errorf("the reconcile's status: %+v", st)
	}
	if recs, _ := remote.provider().Records(ctx, "example.net"); len(recs) != 1 || recs[0].Value != "198.51.100.20" {
		t.Errorf("the add-on's records after the reconcile: %+v", recs)
	}
}

// A name that is being deleted isn't pointed again once its records went,
// neither by a check, to which it looks changed, nor by a reconcile that
// read it before.
func TestDeletedNameNotPointedAgain(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	cloud := capabilitiestest.NewDNSProvider("example.net")
	if err := te.Hooks.Registry.Register(hooks.Registration{
		Point: hooks.ProvideDNS, Kind: hooks.Provide, Owner: "addon:cloud-dns",
		Provider: &hooks.Provider{Name: "cloud", Title: "Cloud DNS", Open: func(context.Context, json.RawMessage) (any, error) { return cloud, nil }},
	}); err != nil {
		t.Fatal(err)
	}
	name := store.NewID(DynamicDNS.Info().Prefix)
	te.apply(t, "Keep vpn.example.net current", create(t, DynamicDNS.Name(), name, DynamicDNSSpec{Name: "vpn.example.net", Provider: "cloud"}, nil))
	eventually(t, "the first check", func() bool { return len(te.eventsOf(t, EventAddressChanged)) == 1 })
	read, err := te.Store.Get(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	// Deleted, and its records removed, as while a deletion is carried out.
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:test"}, func(tx store.Tx) error { return tx.Delete(ctx, name, 0) }); err != nil {
		t.Fatal(err)
	}
	if err := cloud.SetRecords(ctx, "example.net", hooks.DNSRecordSet{Name: "vpn.example.net", Type: capabilities.DNSA, Values: []string{}}); err != nil {
		t.Fatal(err)
	}
	if out, err := te.m.checkName(ctx, name); err != nil || out.Changed {
		t.Errorf("checking it: %+v, %v", out, err)
	}
	if recs, _ := cloud.Records(ctx, "example.net"); len(recs) != 0 {
		t.Errorf("the check made %+v", recs)
	}
	for _, r := range te.m.Reconcilers() {
		if r.Kind() != DynamicDNS.Name() {
			continue
		}
		if _, err := r.Apply(ctx, reconcile.Request{Resource: read, Read: te.Store}, reconcile.Plan{}, noSteps{}); err != nil {
			t.Error(err)
		}
	}
	if recs, _ := cloud.Records(ctx, "example.net"); len(recs) != 0 {
		t.Errorf("the reconcile made %+v", recs)
	}
}
