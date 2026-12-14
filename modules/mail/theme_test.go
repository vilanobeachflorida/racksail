package mail

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// The edge's own pages at a domain's names, such as autoconfig's missing
// page, wear the theme of the reseller whose customer has the domain, as
// it is now. The server's customers' domains have none of their own: the
// edge dresses them in the server's theme itself.
func TestDomainPagesWearTheirHostsTheme(t *testing.T) {
	ctx := context.Background()
	dns := capabilitiestest.NewDNS("example.com", "example.org")
	e := modulestest.New(t, modulestest.Options{Kinds: []store.Kind{themes.Kind}}, append(standIns(dns), New())...)
	table := edge.NewTable()
	e.Services.Edge = table
	e.Services.Themes = themes.New(themes.Options{Files: themes.NewMemoryFiles(), Store: e.Store})
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	// The hooks that follow themes run once the change set is applied, and
	// the reconciles they ask for after that, as the reconcile queue gets to
	// them.
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Runner.Run(run, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	reseller := store.NewID("rsl")
	customerID := store.NewID(account.Kind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: customerID, Kind: account.Kind.Name(), Scope: store.AccountScope(customerID)},
			Spec: modulestest.JSON(t, account.AccountSpec{Slug: "bright", Name: "A reseller's customer", Reseller: reseller})})
	}); err != nil {
		t.Fatal(err)
	}
	customer, own := store.AccountScope(customerID), e.Account(t)
	branded, plain := store.NewID(Domain.Info().Prefix), store.NewID(Domain.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add domains", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: kindDomain, ID: branded, Scope: customer, Spec: modulestest.JSON(t, DomainSpec{Name: "example.com"})},
		{Op: changeset.OpCreate, Kind: kindDomain, ID: plain, Scope: own, Spec: modulestest.JSON(t, DomainSpec{Name: "example.org"})},
	}})

	// looks are the error templates of a domain's routes; every route of a
	// domain has the same.
	looks := func(domain store.ID) []string {
		t.Helper()
		routes, err := table.Routes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range routes {
			if r.Owner != domain {
				continue
			}
			page := ""
			if r.Rules != nil {
				page = r.Rules.ErrorTemplate
			}
			out = append(out, page)
		}
		if len(out) == 0 {
			t.Fatalf("the edge serves nothing for %s", domain)
		}
		return out
	}
	until := func(what string, domain store.ID, cond func(page string) bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			pages := looks(domain)
			ok := true
			for _, p := range pages {
				ok = ok && cond(p)
			}
			if ok {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the pages of %s = %.300q", what, domain, pages)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	none := func(page string) bool { return page == "" }
	until("without themes", branded, none)
	until("without themes", plain, none)

	// A reseller's theme comes with the hosting module, which keeps
	// resellers: the themes are written as it would have them, and the
	// mail module's hooks that follow themes run as the change pipeline
	// runs them once a change set changed one.
	setTheme := func(owner store.Scope, id, brand string) {
		t.Helper()
		th := theme.Default()
		th.ID, th.Name = id, brand
		th.Tokens.Light.Brand, th.Tokens.Light.BrandText = "#5b1a8a", "#ffffff"
		doc, err := json.Marshal(th)
		if err != nil {
			t.Fatal(err)
		}
		r := &store.Resource{Meta: store.Meta{Kind: themes.Kind.Name(), Scope: owner}, Spec: modulestest.JSON(t, themes.ThemeSpec{Theme: doc, BrandName: brand})}
		op := changeset.OpCreate
		obj, err := themes.Of(ctx, e.Store, owner)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
			if obj == nil {
				r.ID = store.NewID(themes.Kind.Info().Prefix)
				return tx.Create(ctx, r)
			}
			op, r.ID = changeset.OpUpdate, obj.ID
			return tx.Update(ctx, r)
		}); err != nil {
			t.Fatal(err)
		}
		observed(t, e, op, owner)
	}
	setTheme(store.ServerScope(), "acme", "Acme Hosting")
	setTheme(store.ResellerScope(reseller), "bright", "Brightweb")
	until("the reseller's new theme", branded, func(page string) bool {
		return strings.Contains(page, "Brightweb") && strings.Contains(page, "#5b1a8a") && !strings.Contains(page, "Acme Hosting") && strings.Contains(page, edge.MarkTitle)
	})
	for _, page := range looks(plain) {
		if page != "" {
			t.Errorf("the server's customer's domain wears a theme of its own: %.200q", page)
		}
	}

	setTheme(store.ResellerScope(reseller), "bright", "Brightweb Mail")
	until("the theme's new brand", branded, func(page string) bool { return strings.Contains(page, "Brightweb Mail") })

	obj, err := themes.Of(ctx, e.Store, store.ResellerScope(reseller))
	if err != nil || obj == nil {
		t.Fatalf("the reseller's theme = %v, %v", obj, err)
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Delete(ctx, obj.ID, 0) }); err != nil {
		t.Fatal(err)
	}
	observed(t, e, changeset.OpDelete, store.ResellerScope(reseller))
	until("the theme gone", branded, none)
}

// observed runs the mail module's hooks that follow themes as the change
// pipeline does once a change set changed the theme of owner.
func observed(t *testing.T, e *modulestest.Env, op changeset.Op, owner store.Scope) {
	t.Helper()
	point := hooks.KindPoint(themes.Kind.Name(), string(op), changeset.StageApplied)
	ran := false
	for _, reg := range e.Hooks.Registry.For(point, hooks.Observe) {
		if reg.Owner != "module:mail" {
			continue
		}
		cs := &changeset.ChangeSet{Changes: []changeset.ResourceChange{{Op: op, Kind: themes.Kind.Name(), Scope: owner}}}
		reg.OnObserve(context.Background(), &hooks.Context{Point: point, ChangeSet: cs, Changes: []int{0}})
		ran = true
	}
	if !ran {
		t.Fatalf("the mail module doesn't follow %s", point)
	}
}
