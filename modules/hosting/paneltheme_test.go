package hosting

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// The edge's own pages at a reseller's panel host name, such as the one
// for a panel that doesn't answer, wear the reseller's theme as it is now,
// and the server's, which the edge wears itself, while the reseller has
// none.
func TestResellerPanelPagesWearItsTheme(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	server := theme.Default()
	server.ID, server.Name = "acme", "Acme"
	e.theme(t, store.ServerScope(), server, "Acme Hosting", nil)
	reseller, _ := newReseller(t, e, ResellerSpec{Name: "Brightweb", Branding: Branding{PanelHostname: "panel.brightweb.example"}})
	look := func() string {
		t.Helper()
		route, ok := e.table.Match("panel.brightweb.example", "/")
		if !ok || route.Owner != reseller {
			t.Fatalf("the reseller's panel isn't served: %+v", route)
		}
		if route.Rules == nil {
			return ""
		}
		return route.Rules.ErrorTemplate
	}
	if page := look(); page != "" {
		t.Errorf("the panel of a reseller without a theme has pages of its own: %.200q", page)
	}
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
	until := func(what string, cond func(page string) bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for page := look(); !cond(page); page = look() {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the panel's pages = %.300q", what, page)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	bright := theme.Default()
	bright.ID, bright.Name = "bright", "Bright"
	bright.Tokens.Light.Brand, bright.Tokens.Light.BrandText = "#5b1a8a", "#ffffff"
	e.theme(t, store.ResellerScope(reseller), bright, "Brightweb", nil)
	until("the reseller's new theme", func(page string) bool {
		return strings.Contains(page, "Brightweb") && strings.Contains(page, "#5b1a8a") && strings.Contains(page, edge.MarkTitle)
	})
	if strings.Contains(look(), "Acme Hosting") {
		t.Error("the reseller's panel's pages name the server's brand")
	}

	obj, err := themes.Of(ctx, e.Store, store.ResellerScope(reseller))
	if err != nil || obj == nil {
		t.Fatalf("the reseller's theme = %v, %v", obj, err)
	}
	spec := obj.Spec
	spec.BrandName = "Brightweb Hosting"
	e.MustApply(t, changeset.Request{Title: "Rename the brand", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: themes.Kind.Name(), ID: obj.ID, Spec: modulestest.JSON(t, spec), Revision: obj.Revision,
	}}})
	until("the theme's new brand", func(page string) bool { return strings.Contains(page, "Brightweb Hosting") })

	e.MustApply(t, changeset.Request{Title: "Drop the theme", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: themes.Kind.Name(), ID: obj.ID}}})
	until("the theme gone", func(page string) bool { return page == "" })
}
