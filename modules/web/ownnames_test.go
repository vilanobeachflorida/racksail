package web

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/ownca"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Sites keep to names that are theirs: never the server's own, where
// temporary addresses and the panel are, never one the server serves for
// another site or someone else, and never one in a DNS zone that is
// someone else's here. Otherwise any account could take over another's
// temporary address, existing or still to come, or have the panel's
// scripts served from its own files, since the edge settles routes of
// one priority by their owners' IDs, which a create may choose.
func TestSitesKeepToTheirOwnNames(t *testing.T) {
	ctx := context.Background()
	e := newTestEnvZones(t, []string{"example.com"})
	e.Services.Config.Panel.Hostname = "cp.hosting.example"
	e.Services.OwnCA = ownca.New(ownca.Options{
		Host: func() (string, error) { return "nas", nil }, Search: func() []string { return []string{"home.example"} },
	})
	alice, aliceSlug := e.scope, e.slug
	e.dns.AddZone("alice.zone", alice)
	blog := e.create(t, SiteSpec{Name: "blog2", Domains: []SiteDomain{{Name: "alice-shop.example"}}}, nil)
	temp := "blog2-" + aliceSlug + ".sim.racksail.test"
	if blog.Status.URL != "https://"+temp {
		t.Fatalf("the site's temporary address = %q", blog.Status.URL)
	}
	e.create(t, SiteSpec{Name: "wild", Domains: []SiteDomain{{Name: "*.wild.example"}}}, nil)
	app, err := e.Store.Get(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.edge.SetRoutes(ctx, app.ID, []edge.Route{{ID: "app", Owner: app.ID, Hosts: []string{"app.example.org"}, Handler: edge.Handler{Type: edge.HandleRespond, Code: 200}}}); err != nil {
		t.Fatal(err)
	}
	panel, err := edge.PanelRoute("panel.example.org", "127.0.0.1:8443", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.edge.SetRoutes(ctx, edge.PanelOwner, []edge.Route{panel}); err != nil {
		t.Fatal(err)
	}

	bob, _ := e.account(t)
	owner := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: bob}}}
	refusal := func(actor *auth.Actor, name string) i18n.Code {
		t.Helper()
		_, err := e.Submit(t, changeset.Request{Title: "Try a site", Actor: actor, DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Site.Name(), Scope: bob, Spec: modulestest.JSON(t, SiteSpec{Name: "squat", Domains: []SiteDomain{{Name: name}}}),
		}}})
		if err == nil {
			return ""
		}
		for _, f := range i18n.From(err).Fields {
			if f.Path == "spec.domains[0].name" {
				return f.Code
			}
		}
		// The domains' index refuses a domain of another site on its own.
		if code := i18n.From(err).Code; code == ErrDomainTaken.Code {
			return code
		}
		t.Fatalf("%s is refused for something else: %v %+v", name, err, i18n.From(err).Fields)
		return ""
	}
	for name, want := range map[string]*i18n.Def{
		temp: ErrDomainReserved,
		"home-" + aliceSlug + ".sim.racksail.test":      ErrDomainReserved,
		"sim.racksail.test":                             ErrDomainReserved,
		"*.sim.racksail.test":                           ErrDomainReserved,
		"*.racksail.test":                               ErrDomainReserved,
		"cp.hosting.example":                            ErrDomainReserved,
		"assets.cp.hosting.example":                     ErrDomainReserved,
		"blog2-" + aliceSlug + ".203-0-113-10.sslip.io": ErrDomainReserved,
		"panel.example.org":                             ErrDomainReserved,
		"www.alice-shop.example":                        ErrDomainTaken,
		"shop.wild.example":                             ErrDomainServed,
		"app.example.org":                               ErrDomainServed,
		"shop.example.com":                              ErrZoneServer,
		"www.alice.zone":                                ErrZoneElsewhere,
		"alice-shop.example":                            ErrDomainTaken,
		"nas.local":                                     ErrDomainHome,
		"www.nas.local":                                 ErrDomainHome,
		"nas.home.example":                              ErrDomainHome,
		"*.home.example":                                ErrDomainHome,
		// Routers give the server one of these without telling it.
		"nas.fritz.box": ErrDomainHome,
		"www.nas.lan":   ErrDomainHome,
		"*.fritz.box":   ErrDomainHome,
	} {
		if got := refusal(owner, name); got != want.Code {
			t.Errorf("%s as another account's site = %q, want %s", name, got, want.Code)
		}
	}
	for _, name := range []string{"bob.example", "bob.example.org", "*.bob.example", "photos.nas.local", "bob.home.example", "photos.lan"} {
		if got := refusal(owner, name); got != "" {
			t.Errorf("%s, a name of Bob's own, = %s", name, got)
		}
	}
	// The server's admins own its zones, and give names in them to sites.
	if got := refusal(e.Admin, "shop.example.com"); got != "" {
		t.Errorf("an admin giving a name in the server's zone = %s", got)
	}
	// So are the names people reach the panel at on its port, and a site
	// that has one keeps it as its owner changes other settings.
	if got := refusal(e.Admin, "nas.local"); got != "" {
		t.Errorf("an admin giving the server's name at home = %s", got)
	}
	e.scope = bob
	home := e.create(t, SiteSpec{Name: "home", Domains: []SiteDomain{{Name: "nas.local"}}}, nil)
	spec := home.Spec
	spec.WWW = WWWOff
	if cs, err := e.Submit(t, changeset.Request{Title: "Change it", Actor: owner, Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Site.Name(), ID: home.ID, Revision: home.Revision, Spec: modulestest.JSON(t, spec),
	}}}); err != nil || cs.State != changeset.StateApplied {
		t.Errorf("its owner changing the site at the server's name = %+v, %v", cs, err)
	}
	if !slices.Contains(home.Status.Hosts, "nas.local") {
		t.Errorf("the site at the server's name is served at %v", home.Status.Hosts)
	}

	// A name a site had before sites were held to this stays its own as
	// it changes the rest of its settings, but it isn't served, and gets no
	// certificate, while its own temporary address does.
	e.scope = bob
	squat := e.create(t, SiteSpec{Name: "squat", Domains: []SiteDomain{{Name: "bob.example"}}}, nil)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, squat.ID)
		if err != nil {
			return err
		}
		obj, err := Site.Decode(r)
		if err != nil {
			return err
		}
		obj.Spec.Domains = append(obj.Spec.Domains, SiteDomain{Name: "home-" + aliceSlug + ".sim.racksail.test"}, SiteDomain{Name: "cp.hosting.example"})
		obj.Status.Hosts = append(obj.Status.Hosts, "home-"+aliceSlug+".sim.racksail.test")
		next, err := Site.Encode(obj)
		if err != nil {
			return err
		}
		next.Revision = r.Revision
		return tx.Update(ctx, next)
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.mod.approveName(ctx, "home-"+aliceSlug+".sim.racksail.test"); ok || err != nil {
		t.Errorf("a certificate for another account's temporary address = %v, %v", ok, err)
	}
	squat = e.update(t, squat.ID, func(s *SiteSpec) { s.WWW = WWWBoth })
	for _, r := range e.edge.routesOf(squat.ID) {
		for _, h := range r.Hosts {
			if strings.HasSuffix(h, ".sim.racksail.test") && "https://"+h != squat.Status.URL || h == "cp.hosting.example" {
				t.Errorf("the route %s serves %s", r.ID, h)
			}
		}
	}
	if slices.Contains(squat.Status.Hosts, "cp.hosting.example") || !slices.Contains(squat.Status.Hosts, "www.bob.example") {
		t.Errorf("the site is served at %v", squat.Status.Hosts)
	}
	if ok, err := e.mod.approveName(ctx, strings.TrimPrefix(squat.Status.URL, "https://")); !ok || err != nil {
		t.Errorf("a certificate for the site's own temporary address = %v, %v", ok, err)
	}
	if ok, _ := e.mod.approveName(ctx, temp); !ok {
		t.Error("the other site lost its certificate")
	}
}

// What a site serves leaves out the server's own names, its temporary
// address aside, and its main name falls back to that address when the
// main domain is one of them.
func TestResolvedSitesLeaveTheServersNamesOut(t *testing.T) {
	spec := SiteSpec{Name: "shop", Stack: StackStatic, Domains: []SiteDomain{
		{Name: "blog-alice.web1.racksail.com"}, {Name: "cp.hosting.example"}, {Name: "x.203-0-113-10.sslip.io"}, {Name: "shop.example"},
	}}
	in := siteInputs{Account: "acme", Runtimes: map[string]*resolvedRuntime{}, FQDN: "web1.racksail.com", Address: "203.0.113.10",
		PanelHost: "cp.hosting.example", Now: time.Now()}
	c, err := resolveSite("site_test", spec, SiteStatus{}, in)
	if err != nil {
		t.Fatal(err)
	}
	all := slices.Concat(c.Hosts.Serve, c.Hosts.ServeAsk, c.Hosts.Redirect, c.Hosts.RedirectAsk)
	slices.Sort(all)
	if want := []string{"shop-acme.web1.racksail.com", "shop.example", "www.shop.example"}; !slices.Equal(all, want) {
		t.Errorf("the site serves %v, want %v", all, want)
	}
	if c.Primary != c.Temp {
		t.Errorf("the main name is %s", c.Primary)
	}
	data, _ := json.Marshal(c.Hosts)
	if strings.Contains(string(data), "sslip.io") {
		t.Errorf("hosts = %s", data)
	}
}
