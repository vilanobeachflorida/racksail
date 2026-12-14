package publishing

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// The edge's own pages for what a reseller's customer publishes, such as
// the one for an upstream that doesn't answer, wear the reseller's theme as
// it is now. What the server's customers publish has none of its own: the
// edge dresses it in the server's theme itself.
func TestPublicationPagesWearTheirHostsTheme(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t, "server.example.test", nil)
	if te.service.Hooks() != nil {
		t.Error("publishing follows themes it doesn't have")
	}
	te.service.opts.Themes = themes.New(themes.Options{Files: themes.NewMemoryFiles(), Store: te.Store})
	write := func(fn func(tx store.Tx) error) {
		t.Helper()
		if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, fn); err != nil {
			t.Fatal(err)
		}
	}
	reseller := store.NewID("rsl")
	customerID := store.NewID(account.Kind.Info().Prefix)
	write(func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: customerID, Kind: account.Kind.Name(), Scope: store.AccountScope(customerID)},
			Spec: modulestest.JSON(t, account.AccountSpec{Slug: "bright", Name: "A reseller's customer", Reseller: reseller})})
	})
	// A reseller's theme comes with the hosting module, which keeps
	// resellers, so it is written as that module would have it.
	themeID := store.NewID(themes.Kind.Info().Prefix)
	setTheme := func(brand string, create bool) {
		t.Helper()
		th := theme.Default()
		th.ID, th.Name = "bright", brand
		th.Tokens.Light.Brand, th.Tokens.Light.BrandText = "#5b1a8a", "#ffffff"
		doc, err := json.Marshal(th)
		if err != nil {
			t.Fatal(err)
		}
		r := &store.Resource{Meta: store.Meta{ID: themeID, Kind: themes.Kind.Name(), Scope: store.ResellerScope(reseller)},
			Spec: modulestest.JSON(t, themes.ThemeSpec{Theme: doc, BrandName: brand})}
		write(func(tx store.Tx) error {
			if create {
				return tx.Create(ctx, r)
			}
			return tx.Update(ctx, r)
		})
	}
	setTheme("Brightweb", true)

	branded := te.newApp(t, store.AccountScope(customerID), appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}})
	plain := te.newApp(t, te.Account(t), appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePanel)}})
	look := func(app store.ID) string {
		t.Helper()
		pub := te.publications(t, app)["web"]
		if pub == nil {
			t.Fatalf("%s publishes nothing", app)
		}
		r, ok := te.routes(t)[string(pub.ID)+"/web"]
		if !ok {
			t.Fatalf("the edge doesn't serve %s", pub.ID)
		}
		if r.Rules == nil {
			return ""
		}
		return r.Rules.ErrorTemplate
	}
	if page := look(branded); !strings.Contains(page, "Brightweb") || !strings.Contains(page, "#5b1a8a") || !strings.Contains(page, edge.MarkTitle) {
		t.Errorf("the reseller's customer's publication's pages = %.300q", page)
	}
	if page := look(plain); page != "" {
		t.Errorf("the server's customer's publication has pages of its own: %.200q", page)
	}

	// A change of the reseller's theme has its customers' publications
	// reconciled again, and only theirs.
	brandedPub := te.publications(t, branded)["web"].ID
	observe := func(op changeset.Op) {
		t.Helper()
		point := hooks.KindPoint(themes.Kind.Name(), string(op), changeset.StageApplied)
		te.mu.Lock()
		te.enqueued = nil
		te.mu.Unlock()
		ran := false
		for _, reg := range te.service.Hooks() {
			if reg.Point != point || reg.Kind != hooks.Observe {
				continue
			}
			cs := &changeset.ChangeSet{Changes: []changeset.ResourceChange{
				{Op: changeset.OpUpdate, Kind: themes.Kind.Name(), Scope: store.ServerScope()},
				{Op: op, Kind: themes.Kind.Name(), Scope: store.ResellerScope(reseller)},
			}}
			reg.OnObserve(ctx, &hooks.Context{Point: point, ChangeSet: cs, Changes: []int{0, 1}})
			ran = true
		}
		if !ran {
			t.Fatalf("publishing doesn't follow %s", point)
		}
		te.mu.Lock()
		asked := slices.Clone(te.enqueued)
		te.mu.Unlock()
		if !slices.Equal(asked, []store.ID{brandedPub}) {
			t.Errorf("%s asked to reconcile %v, not %v", point, asked, brandedPub)
		}
		te.reconcileAsked(t)
	}
	setTheme("Brightweb Apps", false)
	observe(changeset.OpUpdate)
	if page := look(branded); !strings.Contains(page, "Brightweb Apps") {
		t.Errorf("the pages after the theme changed = %.300q", page)
	}
	write(func(tx store.Tx) error { return tx.Delete(ctx, themeID, 0) })
	observe(changeset.OpDelete)
	if page := look(branded); page != "" {
		t.Errorf("the pages after the theme went = %.300q", page)
	}
}
