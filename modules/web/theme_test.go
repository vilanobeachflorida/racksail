package web

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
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
