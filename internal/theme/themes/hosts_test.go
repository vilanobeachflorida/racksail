package themes

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// What a reseller hosts wears the reseller's theme on the edge's own pages,
// and what the server hosts, or a reseller without a theme, none of its
// own, since the edge wears the server's for every route without one.
func TestErrorTemplateIsTheHosts(t *testing.T) {
	ctx := context.Background()
	kinds := store.NewKindRegistry()
	for _, k := range []store.Kind{Kind, account.Kind} {
		if err := kinds.Register(k); err != nil {
			t.Fatal(err)
		}
	}
	st := store.NewMemory(kinds)
	s := New(Options{Files: NewMemoryFiles(), Store: st})
	write := func(r *store.Resource) {
		t.Helper()
		if err := st.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Create(ctx, r) }); err != nil {
			t.Fatal(err)
		}
	}
	branded, plain := store.NewID("rsl"), store.NewID("rsl")
	accountOf := func(slug string, reseller store.ID) store.Scope {
		t.Helper()
		id := store.NewID(account.Kind.Info().Prefix)
		raw, _ := json.Marshal(account.AccountSpec{Slug: slug, Name: slug, Reseller: reseller})
		write(&store.Resource{Meta: store.Meta{ID: id, Kind: account.Kind.Name(), Scope: store.AccountScope(id)}, Spec: raw})
		return store.AccountScope(id)
	}
	customer, plainCustomer, own := accountOf("acme", branded), accountOf("plain", plain), accountOf("ours", "")
	put := func(owner store.Scope, th theme.Theme, brand string, files map[string]string) {
		t.Helper()
		sp := spec(t, th, files)
		sp.BrandName = brand
		raw, _ := json.Marshal(sp)
		write(&store.Resource{Meta: store.Meta{ID: store.NewID(Kind.Info().Prefix), Kind: Kind.Name(), Scope: owner}, Spec: raw})
	}
	server := theme.Default()
	server.ID, server.Name = "acme", "Acme"
	put(store.ServerScope(), server, "Acme Hosting", nil)

	page := func(scope store.Scope) string {
		t.Helper()
		out, err := s.ErrorTemplate(ctx, st, scope)
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		return out
	}
	for name, scope := range map[string]store.Scope{
		"the server":                       store.ServerScope(),
		"the server's customer":            own,
		"a reseller without a theme":       store.ResellerScope(plain),
		"its customer":                     plainCustomer,
		"a reseller whose theme isn't yet": store.ResellerScope(branded),
		"an account that isn't there":      store.AccountScope(store.NewID(account.Kind.Info().Prefix)),
	} {
		if out := page(scope); out != "" {
			t.Errorf("%s has an error template of its own: %.80q", name, out)
		}
	}

	bright := theme.Default()
	bright.ID, bright.Name = "bright", "Bright"
	bright.Tokens.Light.Brand, bright.Tokens.Light.BrandText = "#5b1a8a", "#ffffff"
	put(store.ResellerScope(branded), bright, "Brightweb", nil)
	for name, scope := range map[string]store.Scope{"the reseller": store.ResellerScope(branded), "its customer": customer} {
		out := page(scope)
		if !strings.Contains(out, "Brightweb") || !strings.Contains(out, "#5b1a8a") || strings.Contains(out, "Acme Hosting") || !strings.Contains(out, edge.MarkTitle) {
			t.Errorf("%s's error template = %.200q", name, out)
		}
		if len(out) > edge.MaxErrorTemplate {
			t.Errorf("%s's error template is %d bytes, more than the edge takes", name, len(out))
		}
	}
	if out := page(plainCustomer); out != "" {
		t.Errorf("another reseller's customer wears its theme: %.80q", out)
	}
}

// A theme whose files can't be read still gives the reseller's pages its
// colors and name, and says what went wrong.
func TestErrorTemplateWithoutTheThemesFiles(t *testing.T) {
	ctx := context.Background()
	kinds := store.NewKindRegistry()
	for _, k := range []store.Kind{Kind, account.Kind} {
		if err := kinds.Register(k); err != nil {
			t.Fatal(err)
		}
	}
	st := store.NewMemory(kinds)
	s := New(Options{Files: NewMemoryFiles(), Store: st})
	reseller := store.NewID("rsl")
	th := acme(t)
	th.Tokens.Light.Brand, th.Tokens.Light.BrandText = "#5b1a8a", "#ffffff"
	sp := spec(t, th, map[string]string{"logo.svg": Hash([]byte(logoSVG)), "brand/icon.png": Hash(pngFile)})
	sp.BrandName = "Brightweb"
	raw, _ := json.Marshal(sp)
	if err := st.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: store.NewID(Kind.Info().Prefix), Kind: Kind.Name(), Scope: store.ResellerScope(reseller)}, Spec: raw})
	}); err != nil {
		t.Fatal(err)
	}
	out, err := s.ErrorTemplate(ctx, st, store.ResellerScope(reseller))
	if err == nil {
		t.Error("a theme without its files read without a word")
	}
	if !strings.Contains(out, "Brightweb") || !strings.Contains(out, "#5b1a8a") {
		t.Errorf("the error template without the theme's files = %.200q", out)
	}
}

// The hooks that follow themes pass on the resellers whose own themes a
// change set changed, once each, and nothing for the server's theme, which
// the edge wears itself.
func TestChangedHooksNameTheResellers(t *testing.T) {
	ctx := context.Background()
	one, two := store.NewID("rsl"), store.NewID("rsl")
	var got [][]store.ID
	regs := ChangedHooks("module:tests", "Tests", func(_ context.Context, resellers []store.ID) { got = append(got, resellers) })
	var points []hooks.Point
	for _, r := range regs {
		if r.Kind != hooks.Observe || r.Owner != "module:tests" || r.OnObserve == nil {
			t.Errorf("registration = %+v", r)
		}
		points = append(points, r.Point)
	}
	want := []hooks.Point{
		hooks.KindPoint(Kind.Name(), "create", changeset.StageApplied),
		hooks.KindPoint(Kind.Name(), "update", changeset.StageApplied),
		hooks.KindPoint(Kind.Name(), "delete", changeset.StageApplied),
	}
	if !slices.Equal(points, want) {
		t.Fatalf("points = %q, want %q", points, want)
	}
	cs := &changeset.ChangeSet{Changes: []changeset.ResourceChange{
		{Op: changeset.OpUpdate, Kind: Kind.Name(), Scope: store.ServerScope()},
		{Op: changeset.OpUpdate, Kind: Kind.Name(), Scope: store.ResellerScope(one)},
		{Op: changeset.OpCreate, Kind: "core.publication", Scope: store.ResellerScope(two)},
		{Op: changeset.OpDelete, Kind: Kind.Name(), Scope: store.ResellerScope(two)},
		{Op: changeset.OpUpdate, Kind: Kind.Name(), Scope: store.ResellerScope(one)},
	}}
	regs[1].OnObserve(ctx, &hooks.Context{ChangeSet: cs, Changes: []int{0, 1, 2, 3, 4, 9, -1}})
	if len(got) != 1 || !slices.Equal(got[0], []store.ID{one, two}) {
		t.Errorf("resellers = %v", got)
	}
	got = nil
	regs[0].OnObserve(ctx, &hooks.Context{ChangeSet: cs, Changes: []int{0, 2}})
	regs[2].OnObserve(ctx, &hooks.Context{})
	regs[2].OnObserve(ctx, nil)
	if len(got) != 0 {
		t.Errorf("a change of no reseller's theme = %v", got)
	}
}
