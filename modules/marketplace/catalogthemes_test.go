package marketplace

import (
	"context"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// catalogThemes is where the official catalog keeps its themes.
const catalogThemes = "../../catalog/themes"

// Every theme in the official catalog installs from a catalog as a panel
// installs it: its package checks out, it becomes the server's theme, the
// installation's health check of it passes, and uninstalling it gives the
// server back what it had.
func TestOfficialThemesInstall(t *testing.T) {
	entries, err := os.ReadDir(catalogThemes)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		found++
		id := e.Name()
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			te := newEnv(t)
			dir := filepath.Join(catalogThemes, id)
			err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				data, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				rel, err := filepath.Rel(dir, p)
				if err != nil {
					return err
				}
				te.catalog.Set(path.Join("themes", id, filepath.ToSlash(rel)), data)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			te.republish(t)

			var cs changeset.ChangeSet
			install := recipes.InstallInput{Source: recipes.Source{Catalog: te.cat, Item: id}, Scope: store.ServerScope()}
			if code := te.call(t, http.MethodPost, "/api/v1/catalog/install", install, &cs); code != http.StatusAccepted {
				t.Fatalf("install = %d %+v", code, cs)
			}
			te.Settle(t)
			server, err := serverTheme(ctx, te)
			if err != nil || themeOf(server.Spec) != id || server.Labels[LabelInstallation] == "" {
				t.Fatalf("the server's theme = %+v, %v", server, err)
			}
			inst := te.installation(t, id)
			if inst == nil || inst.Status.Phase != store.PhaseReady {
				t.Fatalf("the installation = %+v", inst)
			}
			if len(inst.Status.Health) == 0 {
				t.Error("the installation's health checks haven't run")
			}
			for _, hc := range inst.Status.Health {
				if !hc.OK {
					t.Errorf("the %s check of %s failed", hc.Type, hc.Target)
				}
			}

			if code := te.call(t, http.MethodPost, "/api/v1/catalog/installations/"+string(inst.ID)+"/uninstall", recipes.UninstallInput{}, &cs); code != http.StatusAccepted {
				t.Fatalf("uninstall = %d %+v", code, cs)
			}
			te.Settle(t)
			if server, err := serverTheme(ctx, te); err == nil && server != nil && server.Labels[LabelInstallation] != "" {
				t.Errorf("after uninstalling, the server's theme is still the item's: %+v", server)
			}
		})
	}
	if found < 3 {
		t.Errorf("the catalog has %d themes; it has at least the default, high-contrast and compact ones", found)
	}
}
