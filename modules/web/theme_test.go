package web

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// The pages visitors see instead of a site wear the theme of whoever hosts
// it, with its name, and Racksail's own when the server has none.
func TestPagesWearTheHostsTheme(t *testing.T) {
	e := newTestEnvWith(t, testEnvOptions{Kinds: []store.Kind{themes.Kind}})
	plain := e.create(t, SiteSpec{Name: "plain", Stack: StackStatic, Suspended: &Suspension{Message: "Gone for now."}}, nil)
	if body := maintenanceOf(t, e, plain.ID); !strings.Contains(body, "Racksail") || !strings.Contains(body, "Gone for now.") {
		t.Fatalf("the page without a theme:\n%s", body)
	}

	data, err := os.ReadFile("../../catalog/themes/compact/theme.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Brand the server", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: themes.Kind.Name(), Scope: store.ServerScope(),
		Spec: mustJSON(themes.ThemeSpec{Theme: mustJSON(raw), BrandName: "Acme Hosting"}),
	}}})
	s := e.create(t, SiteSpec{Name: "shop", Stack: StackStatic, Rules: SiteRules{Maintenance: &MaintenanceRule{Enabled: true}}}, nil)
	body := maintenanceOf(t, e, s.ID)
	if !strings.Contains(body, "Acme Hosting") || strings.Contains(body, "Racksail") {
		t.Errorf("the page doesn't wear the server's theme:\n%s", body)
	}
	if !strings.Contains(body, "#0062CC") {
		t.Errorf("the page doesn't have the theme's colors:\n%s", body)
	}
}

// maintenanceOf is the page a site's main route shows instead of the site.
func maintenanceOf(t *testing.T, e *testEnv, id store.ID) string {
	t.Helper()
	for _, r := range e.edge.routesOf(id) {
		if r.Rules != nil && r.Rules.Maintenance != nil {
			return r.Rules.Maintenance.Body
		}
	}
	routes, _ := json.Marshal(e.edge.routesOf(id))
	t.Fatalf("no route shows a page instead of the site: %s", routes)
	return ""
}

// A host's theme package dresses the pages in its own templates with its
// logo, the error pages the edge answers with for the site too. A logo too
// large for a page is left out of it rather than the page refused.
func TestPagesTakeTheHostsTemplatesAndLogo(t *testing.T) {
	e := newTestEnvWith(t, testEnvOptions{Kinds: []store.Kind{themes.Kind}})
	files := themes.NewMemoryFiles()
	e.Services.Themes = themes.New(themes.Options{Files: files, Store: e.Store})
	data, err := os.ReadFile("../../catalog/themes/compact/theme.yaml")
	if err != nil {
		t.Fatal(err)
	}
	brand := func(logo, mark []byte) {
		t.Helper()
		var raw map[string]any
		if err := yaml.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		raw["templates"] = map[string]any{"maintenance": "templates/maintenance.html", "error": "templates/error.html"}
		assets := map[string]any{"logoLight": "logo.svg"}
		if mark != nil {
			assets["mark"] = "mark.svg"
		}
		raw["assets"] = assets
		hashes := map[string]string{}
		contents := map[string][]byte{
			"templates/maintenance.html": []byte(`<!doctype html><html lang="{{lang}}" dir="{{dir}}"><head><title>{{title}}</title><style>{{style}}</style></head>` +
				`<body class="acme-maintenance">{{logo}}<h1>{{title}}</h1><p>{{message}}</p><p>{{until}}</p><footer>{{brandName}}</footer></body></html>`),
			"templates/error.html": []byte(`<!doctype html><html lang="{{lang}}" dir="{{dir}}"><head><title>{{title}}</title><style>{{style}}</style></head>` +
				`<body class="acme-error">{{logo}}<p>{{status}}</p><h1>{{title}}</h1><p>{{message}}</p><p>{{siteName}} {{requestId}}</p></body></html>`),
			"logo.svg": logo,
		}
		if mark != nil {
			contents["mark.svg"] = mark
		}
		for p, content := range contents {
			h, err := files.Put(context.Background(), content, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			hashes[p] = h
		}
		spec := mustJSON(themes.ThemeSpec{Theme: mustJSON(raw), BrandName: "Acme Hosting", Files: hashes})
		op, id := changeset.OpCreate, store.ID("")
		if got, err := themes.Of(context.Background(), e.Store, store.ServerScope()); err == nil && got != nil {
			op, id = changeset.OpUpdate, got.ID
		}
		e.MustApply(t, changeset.Request{Title: "Brand the server", Changes: []changeset.Change{{
			Op: op, Kind: themes.Kind.Name(), ID: id, Scope: store.ServerScope(), Spec: spec,
		}}})
	}
	small := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"><rect width="10" height="10"/></svg>`)
	brand(small, nil)
	s := e.create(t, SiteSpec{Name: "shop", Stack: StackStatic, Rules: SiteRules{Maintenance: &MaintenanceRule{Enabled: true, Message: "Moving house."}}}, nil)
	body := maintenanceOf(t, e, s.ID)
	for _, want := range []string{`class="acme-maintenance"`, "data:image/svg+xml;base64,", "Acme Hosting", "Moving house.", edge.MarkTitle, edge.MarkLang, edge.MarkDir} {
		if !strings.Contains(body, want) {
			t.Errorf("the maintenance page has no %s:\n%s", want, body)
		}
	}
	look := errorTemplateOf(t, e, s.ID)
	for _, want := range []string{`class="acme-error"`, "data:image/svg+xml;base64,", edge.MarkStatus, edge.MarkSite, edge.MarkMessage} {
		if !strings.Contains(look, want) {
			t.Errorf("the error template has no %s:\n%s", want, look)
		}
	}

	// A logo too large for the pages leaves them, not the theme's template.
	large := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"><desc>` + strings.Repeat("x", 70<<10) + `</desc></svg>`)
	brand(large, nil)
	if err := e.Runner.Resync(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	body, look = maintenanceOf(t, e, s.ID), errorTemplateOf(t, e, s.ID)
	if !strings.Contains(body, `class="acme-maintenance"`) || strings.Contains(body, "data:image/svg+xml") || len(body) > edge.MaxPage {
		t.Errorf("the maintenance page with a large logo (%d bytes):\n%.400s", len(body), body)
	}
	if !strings.Contains(look, `class="acme-error"`) || strings.Contains(look, "data:image/svg+xml") {
		t.Errorf("the error template with a large logo:\n%.400s", look)
	}

	// The theme's mark stands in for a logo too large.
	brand(large, small)
	if err := e.Runner.Resync(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	body = maintenanceOf(t, e, s.ID)
	if !strings.Contains(body, "data:image/svg+xml") || len(body) > 8<<10 {
		t.Errorf("the maintenance page with the mark (%d bytes):\n%.400s", len(body), body)
	}
}

// errorTemplateOf is the error template of a site's main route.
func errorTemplateOf(t *testing.T, e *testEnv, id store.ID) string {
	t.Helper()
	for _, r := range e.edge.routesOf(id) {
		if r.Rules != nil && r.Rules.ErrorTemplate != "" {
			return r.Rules.ErrorTemplate
		}
	}
	t.Fatal("no route of the site has an error template")
	return ""
}

// A theme's change has only the sites whose pages wear it reconciled
// again: a reseller's those of its customers' accounts, and the server's
// those of the accounts without a reseller or whose reseller has no theme
// of its own.
func TestAThemesChangeReachesTheSitesThatWearItAlone(t *testing.T) {
	e := newTestEnvWith(t, testEnvOptions{Kinds: []store.Kind{themes.Kind}})
	ctx := context.Background()
	write := func(r *store.Resource) {
		t.Helper()
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Create(ctx, r) }); err != nil {
			t.Fatal(err)
		}
	}
	customer := func(reseller store.ID) store.Scope {
		id := store.NewID(account.Kind.Info().Prefix)
		write(&store.Resource{Meta: store.Meta{ID: id, Kind: account.Kind.Name(), Scope: store.AccountScope(id)},
			Spec: mustJSON(account.AccountSpec{Slug: "a" + strings.ToLower(string(id[len(id)-8:])), Name: "Customer", Reseller: reseller})})
		return store.AccountScope(id)
	}
	site := func(scope store.Scope, name string) store.ID {
		id := store.NewID(Site.Info().Prefix)
		write(&store.Resource{Meta: store.Meta{ID: id, Kind: Site.Name(), Scope: scope}, Spec: mustJSON(SiteSpec{Name: name, Stack: StackStatic})})
		return id
	}
	branded, plain := store.NewID("rsl"), store.NewID("rsl")
	own := site(e.scope, "own")
	brandedSite := site(customer(branded), "branded")
	plainSite := site(customer(plain), "plain")
	data, err := os.ReadFile("../../catalog/themes/compact/theme.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	write(&store.Resource{Meta: store.Meta{ID: store.NewID(themes.Kind.Info().Prefix), Kind: themes.Kind.Name(), Scope: store.ResellerScope(branded)},
		Spec: mustJSON(themes.ThemeSpec{Theme: mustJSON(raw), BrandName: "Branded"})})

	var queued []store.ID
	svc := *e.mod.svc()
	svc.Modules = modules.NewManager(modules.NewRegistry(), modules.ManagerOptions{Enqueue: func(id store.ID, _ string) { queued = append(queued, id) }})
	e.mod.setServices(&svc)
	changed := func(scopes ...store.Scope) []store.ID {
		t.Helper()
		queued = nil
		cs := &changeset.ChangeSet{}
		c := &hooks.Context{ChangeSet: cs}
		for i, scope := range scopes {
			cs.Changes = append(cs.Changes, changeset.ResourceChange{Op: changeset.OpUpdate, Kind: themes.Kind.Name(), Scope: scope})
			c.Changes = append(c.Changes, i)
		}
		e.mod.themeChanged(ctx, c)
		slices.Sort(queued)
		return queued
	}
	sorted := func(ids ...store.ID) []store.ID {
		slices.Sort(ids)
		return ids
	}
	for _, c := range []struct {
		what   string
		scopes []store.Scope
		want   []store.ID
	}{
		{"a reseller's theme", []store.Scope{store.ResellerScope(branded)}, sorted(brandedSite)},
		{"the theme of a reseller who had none", []store.Scope{store.ResellerScope(plain)}, sorted(plainSite)},
		{"the server's theme", []store.Scope{store.ServerScope()}, sorted(own, plainSite)},
		{"the server's and a reseller's", []store.Scope{store.ServerScope(), store.ResellerScope(branded)}, sorted(own, brandedSite, plainSite)},
		{"another reseller's theme", []store.Scope{store.ResellerScope(store.NewID("rsl"))}, nil},
	} {
		if got := changed(c.scopes...); !slices.Equal(got, c.want) {
			t.Errorf("%s had %v reconciled again, not %v", c.what, got, c.want)
		}
	}
}
