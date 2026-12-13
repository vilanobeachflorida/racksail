package capabilities_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A DNS module that keeps records as resources of its own, and a web
// module whose sites ask it for their addresses' records, as the bundled
// modules do through dns.records.

type recordSpec struct {
	Name  string `json:"name" doc:"The record's name"`
	Type  string `json:"type" doc:"The record type"`
	Value string `json:"value" doc:"The record's data"`
}

type recordStatus struct{ store.Status }

var recordKind = store.Define[recordSpec, recordStatus](store.KindInfo{
	Name: "dns.record", Prefix: "rec", Scope: store.ScopeAccount, Title: "Record", Plural: "records",
	Description: "A record in a zone the test's DNS module serves.",
})

type siteSpec struct {
	Domains []string `json:"domains" doc:"The site's domains"`
}

type siteStatus struct{ store.Status }

var siteKind = store.Define[siteSpec, siteStatus](store.KindInfo{
	Name: "web.site", Prefix: "site", Scope: store.ScopeAccount, Title: "Site", Plural: "sites",
	Description: "A site of the test's web module.",
})

func manifest(id, provides string) []byte {
	m := "id: " + id + "\nname: Test " + id + "\ndescription: A module of the capabilities tests.\nversion: 0.1.0\n" +
		"license: AGPL-3.0-or-later\ncategory: hosting\ndependencies: {}\nprofiles: [all-in-one]\nhardware: {arch: [amd64, arm64]}\n" +
		"cost: {idleMemoryMB: 1, activeMemoryMB: 1, diskMB: 1}\nupstream: []\n"
	if provides != "" {
		m += "capabilities: {provides: [" + provides + "]}\n"
	}
	return []byte(m)
}

type dnsModule struct{ modules.Base }

func (dnsModule) Kinds() []store.Kind { return []store.Kind{recordKind} }

func (dnsModule) Capabilities(svc *modules.Services) []capabilities.Provision {
	return []capabilities.Provision{capabilities.DNS.Provide(records{zone: "example.com"})}
}

// records keeps an owner's records as dns.record resources labelled with
// the owner, in a zone of its own.
type records struct{ zone string }

func (r records) served(name string) bool {
	return name == r.zone || strings.HasSuffix(name, "."+r.zone)
}

func (r records) Zone(ctx context.Context, rd store.Reader, name string) (capabilities.DNSZone, bool, error) {
	if !r.served(name) {
		return capabilities.DNSZone{}, false, nil
	}
	return capabilities.DNSZone{Name: r.zone}, true, nil
}

func (r records) Ensure(ctx context.Context, rd store.Reader, req capabilities.DNSRecordsRequest) (capabilities.DNSRecordsPlan, error) {
	owned, err := capabilities.OwnedBy(ctx, rd, recordKind.Name(), req.Owner.ID)
	if err != nil {
		return capabilities.DNSRecordsPlan{}, err
	}
	var plan capabilities.DNSRecordsPlan
	want := map[recordSpec]bool{}
	for _, rec := range req.Records {
		if !r.served(rec.Name) {
			plan.Manual = append(plan.Manual, rec)
			continue
		}
		spec := recordSpec{Name: rec.Name, Type: string(rec.Type), Value: rec.Value}
		want[spec] = true
	}
	have := map[recordSpec]bool{}
	for _, res := range owned {
		var spec recordSpec
		if err := json.Unmarshal(res.Spec, &spec); err != nil {
			return capabilities.DNSRecordsPlan{}, err
		}
		have[spec] = true
		if !want[spec] {
			plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpDelete, Kind: recordKind.Name(), ID: res.ID})
		}
	}
	for _, rec := range req.Records {
		spec := recordSpec{Name: rec.Name, Type: string(rec.Type), Value: rec.Value}
		if want[spec] && !have[spec] {
			raw, _ := json.Marshal(spec)
			plan.Changes = append(plan.Changes, changeset.Change{
				Op: changeset.OpCreate, Kind: recordKind.Name(), Scope: req.Owner.Scope, Spec: raw, Labels: req.Owner.Labels(nil),
			})
		}
	}
	return plan, nil
}

func (records) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	return capabilities.ReleaseOwned(ctx, rd, owner, recordKind.Name())
}

func (r records) Records(ctx context.Context, rd store.Reader, name string, types ...capabilities.DNSRecordType) ([]capabilities.DNSRecord, error) {
	page, err := rd.List(ctx, store.Query{Kind: recordKind.Name(), Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	var out []capabilities.DNSRecord
	for _, res := range page.Items {
		var spec recordSpec
		if err := json.Unmarshal(res.Spec, &spec); err != nil {
			return nil, err
		}
		if spec.Name == name && (len(types) == 0 || slices.Contains(types, capabilities.DNSRecordType(spec.Type))) {
			out = append(out, capabilities.DNSRecord{Name: spec.Name, Type: capabilities.DNSRecordType(spec.Type), Value: spec.Value, Owner: store.ID(res.Labels[capabilities.OwnerLabel])})
		}
	}
	return out, nil
}

// Answer is Records for the names of the zone, which has no wildcards or
// delegations.
func (r records) Answer(ctx context.Context, rd store.Reader, name string, types ...capabilities.DNSRecordType) ([]capabilities.DNSRecord, bool, error) {
	if !r.served(name) {
		return nil, false, nil
	}
	list, err := r.Records(ctx, rd, name, types...)
	return list, err == nil, err
}

func (records) Check(ctx context.Context, list []capabilities.DNSRecord) ([]capabilities.DNSRecordCheck, error) {
	out := make([]capabilities.DNSRecordCheck, len(list))
	for i, rec := range list {
		out[i] = capabilities.DNSRecordCheck{Record: rec}
	}
	return out, nil
}

type webModule struct{ modules.Base }

func (webModule) Kinds() []store.Kind { return []store.Kind{siteKind} }

// Hooks keeps each site's address records with the site: asked for as the
// site is created or its domains change, and released with it. Without the
// DNS module there is nothing to ask, and the site goes ahead.
func (webModule) Hooks(svc *modules.Services) []hooks.Registration {
	ensure := func(ctx context.Context, c *hooks.Context) error {
		dns, err := capabilities.DNS.Get(svc.Capabilities)
		if err != nil {
			return nil
		}
		rd, _ := store.ReaderFrom(ctx)
		for _, i := range c.Changes {
			site := c.ChangeSet.Changes[i]
			var spec siteSpec
			if err := json.Unmarshal(site.After, &spec); err != nil {
				return err
			}
			var want []capabilities.DNSRecord
			for _, d := range spec.Domains {
				want = append(want, capabilities.DNSRecord{Name: d, Type: capabilities.DNSA, Value: "203.0.113.10"})
			}
			owner := capabilities.Owner{ID: site.ID, Kind: site.Kind, Scope: site.Scope}
			plan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{Owner: owner, Records: want})
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, plan.Changes); err != nil {
				return err
			}
		}
		return nil
	}
	release := func(ctx context.Context, c *hooks.Context) error {
		dns, err := capabilities.DNS.Get(svc.Capabilities)
		if err != nil {
			return nil
		}
		rd, _ := store.ReaderFrom(ctx)
		for _, i := range c.Changes {
			changes, err := dns.Release(ctx, rd, c.ChangeSet.Changes[i].ID)
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
		}
		return nil
	}
	reg := func(op string, fn func(context.Context, *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(siteKind.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: "module:web",
			Failure: hooks.Block, OnModify: fn,
		}
	}
	return []hooks.Registration{reg("create", ensure), reg("update", ensure), reg("delete", release)}
}

func newSite(scope store.Scope, domains ...string) changeset.Change {
	raw, _ := json.Marshal(siteSpec{Domains: domains})
	return changeset.Change{Op: changeset.OpCreate, Kind: siteKind.Name(), Scope: scope, Spec: raw}
}

func recordsOf(t *testing.T, e *modulestest.Env, owner store.ID) []string {
	t.Helper()
	owned, err := capabilities.OwnedBy(context.Background(), e.Store, recordKind.Name(), owner)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range owned {
		var spec recordSpec
		if err := json.Unmarshal(r.Spec, &spec); err != nil {
			t.Fatal(err)
		}
		out = append(out, spec.Name)
	}
	slices.Sort(out)
	return out
}

// The changes a capability answers with join the consumer's change set:
// one preview shows them labelled with the hook that added them, they're
// applied with it, and releasing the owner removes them.
func TestCapabilityChangesJoinTheConsumersChangeSet(t *testing.T) {
	e := modulestest.New(t, modulestest.Options{},
		&dnsModule{Base: modules.NewBase(manifest("dns", "dns.records"))}, &webModule{Base: modules.NewBase(manifest("web", ""))})
	e.TurnOn(t, "dns")
	e.TurnOn(t, "web")
	scope := e.Account(t)

	preview := changeset.Request{DryRun: true, Changes: []changeset.Change{newSite(scope, "example.com", "www.example.com", "shop.example.net")}}
	cs, err := e.Submit(t, preview)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs.Changes) != 3 {
		t.Fatalf("the preview has %d changes, want the site and its two records here: %+v", len(cs.Changes), cs.Changes)
	}
	for _, c := range cs.Changes[1:] {
		if c.Kind != recordKind.Name() || c.Source.Type != "module" || c.Source.Name != "web" || c.Labels[capabilities.OwnerLabel] != string(cs.Changes[0].ID) {
			t.Errorf("contributed change = %+v", c)
		}
		if c.Scope != scope {
			t.Errorf("the record belongs to %v, not the site's account", c.Scope)
		}
	}

	applied := e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(scope, "example.com", "www.example.com")}})
	site := applied.Changes[0].ID
	if got := recordsOf(t, e, site); !slices.Equal(got, []string{"example.com", "www.example.com"}) {
		t.Fatalf("records = %v", got)
	}

	// Changing the domains changes the records with them.
	obj, err := siteKind.Get(context.Background(), e.Store, site)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(siteSpec{Domains: []string{"example.com", "blog.example.com"}})
	update := e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: siteKind.Name(), ID: site, Spec: raw, Revision: obj.Revision}}})
	if got := recordsOf(t, e, site); !slices.Equal(got, []string{"blog.example.com", "example.com"}) {
		t.Fatalf("records after the update = %v", got)
	}

	// Undoing the update puts the records back with the site's settings.
	undo, err := e.Pipeline.Undo(context.Background(), changeset.UndoRequest{Actor: e.Admin, ChangeSet: update.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Queue.Wait(context.Background(), undo.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if got := recordsOf(t, e, site); !slices.Equal(got, []string{"example.com", "www.example.com"}) {
		t.Fatalf("records after undoing the update = %v", got)
	}

	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: siteKind.Name(), ID: site}}})
	if got := recordsOf(t, e, site); len(got) != 0 {
		t.Fatalf("deleting the site left its records: %v", got)
	}
}

// While the module that provides a capability is off, consumers are told
// so and go ahead without it.
func TestConsumersGoAheadWithoutTheProvider(t *testing.T) {
	e := modulestest.New(t, modulestest.Options{},
		&dnsModule{Base: modules.NewBase(manifest("dns", "dns.records"))}, &webModule{Base: modules.NewBase(manifest("web", ""))})
	e.TurnOn(t, "web")
	if _, err := capabilities.DNS.Get(e.Capabilities); !capabilities.ErrUnavailable.Is(err) {
		t.Fatalf("DNS is off: %v", err)
	}
	cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(e.Account(t), "example.com")}})
	if len(cs.Changes) != 1 {
		t.Errorf("records were added while DNS is off: %+v", cs.Changes)
	}
	e.TurnOn(t, "dns")
	if _, err := capabilities.DNS.Get(e.Capabilities); err != nil {
		t.Fatalf("DNS is on: %v", err)
	}
}

// A consumer's tests hand it a fake as if the provider's module gave it,
// and turn that module off to see what happens then.
func TestFakesStandInForProviders(t *testing.T) {
	dns := capabilitiestest.NewDNS("example.com")
	e := modulestest.New(t, modulestest.Options{
		Capabilities: map[string][]capabilities.Provision{"dns": {capabilities.DNS.Provide(dns)}},
	}, &webModule{Base: modules.NewBase(manifest("web", ""))})
	e.TurnOn(t, "web")
	scope := e.Account(t)
	cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(scope, "example.com", "shop.example.net")}})
	site := cs.Changes[0].ID
	if got := dns.Owned(site); len(got) != 1 || got[0].Name != "example.com" {
		t.Errorf("the fake keeps %+v for the site", got)
	}
	if reqs := dns.Requests(); len(reqs) != 1 || reqs[0].Owner.ID != site || len(reqs[0].Records) != 2 {
		t.Errorf("requests = %+v", reqs)
	}

	e.SetAvailable(t, "dns", false)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(scope, "example.org")}})
	if n := len(dns.Requests()); n != 1 {
		t.Errorf("the fake was asked %d times while its module was off", n)
	}
}

// consumer is the web module with dependencies on dns, as its manifest
// says them.
func consumer(deps, needs string) *webModule {
	m := strings.Replace(string(manifest("web", "")), "dependencies: {}", "dependencies: "+deps, 1)
	if needs != "" {
		m += "capabilities: {needs: [" + needs + "]}\n"
	}
	return &webModule{Base: modules.NewBase([]byte(m))}
}

// A module whose manifest requires the provider's module, as most require
// network, is tested beside a stand-in of it, whose fakes are there while
// the manager has it on, which it is whenever the consumer is.
func TestStandInsOfRequiredModules(t *testing.T) {
	dns := capabilitiestest.NewDNS("example.com")
	e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("dns", capabilities.DNS.Provide(dns)), consumer("{requires: [dns]}", "dns.records"))
	e.TurnOn(t, "web")
	if !e.Manager.State("dns").IsOn() {
		t.Fatalf("the stand-in is %s while the module that requires it is on", e.Manager.State("dns"))
	}
	cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(e.Account(t), "example.com")}})
	if got := dns.Owned(cs.Changes[0].ID); len(got) != 1 {
		t.Errorf("the fake keeps %+v for the site", got)
	}
}

// A module that only uses the provider's module sees what happens without
// it as the stand-in is turned off and on.
func TestStandInsOfUsedModules(t *testing.T) {
	dns := capabilitiestest.NewDNS("example.com")
	e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("dns", capabilities.DNS.Provide(dns)), consumer("{uses: [dns]}", ""))
	e.TurnOn(t, "web")
	if _, err := capabilities.DNS.Get(e.Capabilities); !capabilities.ErrUnavailable.Is(err) {
		t.Fatalf("a used module came on with its user: %v", err)
	}
	e.SetAvailable(t, "dns", true)
	scope := e.Account(t)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(scope, "example.com")}})
	if n := len(dns.Requests()); n != 1 {
		t.Fatalf("the fake was asked %d times while the stand-in was on", n)
	}
	e.SetAvailable(t, "dns", false)
	e.RequireState(t, "dns", modules.StateOff)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(scope, "example.org")}})
	if n := len(dns.Requests()); n != 1 {
		t.Errorf("the fake was asked %d times after the stand-in was turned off", n)
	}
}

// bareDNS is a dns module that provides nothing yet, as a module whose
// section hasn't written its provider.
type bareDNS struct{ modules.Base }

// A module of the test that doesn't provide a capability itself has a
// fake provide it, there while the manager has the module on.
func TestFakesOfModulesOfTheTest(t *testing.T) {
	dns := capabilitiestest.NewDNS("example.com")
	e := modulestest.New(t, modulestest.Options{
		Capabilities: map[string][]capabilities.Provision{"dns": {capabilities.DNS.Provide(dns)}},
	}, &bareDNS{Base: modules.NewBase(manifest("dns", "dns.records"))}, consumer("{uses: [dns]}", ""))
	e.TurnOn(t, "web")
	if capabilities.DNS.Available(e.Capabilities) {
		t.Fatal("the fake is there while its module is off")
	}
	e.TurnOn(t, "dns")
	cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(e.Account(t), "example.com")}})
	if got := dns.Owned(cs.Changes[0].ID); len(got) != 1 {
		t.Errorf("the fake keeps %+v for the site", got)
	}
}

// fatal records why New stopped a test, so the test can look at it.
type fatal struct {
	testing.TB
	msg string
}

func (f *fatal) Fatal(args ...any)                 { f.msg = fmt.Sprint(args...); panic(f) }
func (f *fatal) Fatalf(format string, args ...any) { f.msg = fmt.Sprintf(format, args...); panic(f) }

func stops(t *testing.T, opts modulestest.Options, mods ...modules.Module) (msg string) {
	t.Helper()
	f := &fatal{TB: t}
	defer func() {
		if r := recover(); r != nil && r != f {
			panic(r)
		}
		msg = f.msg
	}()
	modulestest.New(f, opts, mods...)
	return ""
}

// A fake never answers for what a module of the test provides itself.
func TestFakesDontReplaceWhatModulesProvide(t *testing.T) {
	dns := capabilities.DNS.Provide(capabilitiestest.NewDNS("example.com"))
	msg := stops(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{"dns": {dns}}},
		&dnsModule{Base: modules.NewBase(manifest("dns", "dns.records"))})
	if !strings.Contains(msg, "provides dns.records itself") {
		t.Errorf("a fake of what the module provides: %q", msg)
	}
	msg = stops(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{"dns": {dns}}}, modulestest.StandIn("dns"))
	if !strings.Contains(msg, "give them to StandIn") {
		t.Errorf("fakes of a stand-in: %q", msg)
	}
	if msg := stops(t, modulestest.Options{}, consumer("{requires: [dns]}", "")); !strings.Contains(msg, "isn't a module") {
		t.Errorf("a required module without a stand-in: %q", msg)
	}
}
