package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// makeCatalog runs a catalog target of the repository's Makefile with its
// output in out and the given environment on top of a clean one.
func makeCatalog(t *testing.T, target, out, public string, env ...string) (string, error) {
	t.Helper()
	makeBin, err := exec.LookPath("make")
	if err != nil {
		t.Skip("make isn't installed")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go isn't on the PATH")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(makeBin, "-C", root, "--no-print-directory", target,
		"GO="+goBin, "BIN="+out, "CATALOG_OUT="+filepath.Join(out, "catalog"), "CATALOG_PUBLIC="+public)
	// The make running these tests, if any, mustn't hand its jobs or
	// variables to this one.
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "MAKEFLAGS", "MFLAGS", "MAKELEVEL", "MAKEOVERRIDES", "CATALOG_SIGNING_KEY":
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	cmd.Env = append(cmd.Env, env...)
	output, err := cmd.CombinedOutput()
	return string(output), err
}

// panelReadsTheRelease serves what the catalog workflow attaches to the
// catalog release, from what make catalog-publish wrote in out, as a
// release serves files: by their names alone, and nothing else. A panel
// that trusts key must find every item there, its recipe, icon and, for an
// add-on, its manifest, as it does for the official catalog.
func panelReadsTheRelease(t *testing.T, out, key string) {
	t.Helper()
	assets := map[string]string{
		recipes.IndexName:     filepath.Join(out, "catalog", recipes.IndexName),
		recipes.SignatureName: filepath.Join(out, "catalog", recipes.SignatureName),
		recipes.ArchiveName:   filepath.Join(out, recipes.ArchiveName),
	}
	var mu sync.Mutex
	archives := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/releases/download/catalog/")
		file, ok := assets[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if name == recipes.ArchiveName {
			mu.Lock()
			archives++
			mu.Unlock()
		}
		http.ServeFile(w, r, file)
	}))
	t.Cleanup(srv.Close)

	ctx := context.Background()
	kinds := store.NewKindRegistry()
	if err := kinds.Register(recipes.CatalogKind); err != nil {
		t.Fatal(err)
	}
	st := store.NewMemory(kinds)
	id := store.NewID(recipes.CatalogKind.Info().Prefix)
	spec, _ := json.Marshal(recipes.CatalogSpec{Name: "official", Title: "Racksail", URL: srv.URL + "/releases/download/catalog", Keys: []string{key}})
	if err := st.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: recipes.CatalogKind.Name(), Scope: store.ServerScope()}, Spec: spec})
	}); err != nil {
		t.Fatal(err)
	}
	cats := recipes.NewCatalogs(recipes.CatalogOptions{Store: st, Cache: t.TempDir(), Logger: slog.New(slog.DiscardHandler)})
	idx, err := cats.Sync(ctx, id)
	if err != nil {
		t.Fatalf("fetching the release's index: %v", err)
	}
	for _, it := range idx.Items {
		if _, _, _, err := cats.Recipe(ctx, id, it.ID); err != nil {
			t.Errorf("%s's recipe: %v", it.ID, err)
		}
		if it.Icon != "" {
			if _, err := cats.File(ctx, id, it.ID, it.Icon); err != nil {
				t.Errorf("%s's icon: %v", it.ID, err)
			}
		}
		if it.Kind == recipes.KindAddon {
			if _, err := cats.AddonItem(ctx, string(id), it.ID); err != nil {
				t.Errorf("the add-on %s: %v", it.ID, err)
			}
		}
	}
	if archives != 1 {
		t.Errorf("the archive was fetched %d times for %d items", archives, len(idx.Items))
	}
}

// CI keeps the signing key as the whole key file keygen writes, comment line
// included, so the secret make gets from the environment holds newlines.
func TestMakeCatalogPublish(t *testing.T) {
	if testing.Short() {
		t.Skip("runs make and builds the tool")
	}
	keys := t.TempDir()
	if _, err := GenerateKeys(filepath.Join(keys, "k"), filepath.Join(keys, "k.pub")); err != nil {
		t.Fatal(err)
	}
	secret := mustRead(t, filepath.Join(keys, "k"))
	if !strings.HasPrefix(secret, "#") || strings.Count(secret, "\n") < 2 {
		t.Fatalf("keygen's file changed shape, so this test no longer covers it:\n%s", secret)
	}
	public := filepath.Join(keys, "k.pub")

	out := t.TempDir()
	output, err := makeCatalog(t, "catalog-publish", out, public, "CATALOG_SIGNING_KEY="+secret)
	if err != nil {
		t.Fatalf("make catalog-publish: %v\n%s", err, output)
	}
	if !strings.Contains(output, "items, signed") || !strings.Contains(output, "signature good") {
		t.Errorf("the index wasn't signed and verified:\n%s", output)
	}
	if strings.Contains(output, strings.TrimSpace(strings.Split(secret, "\n")[1])) {
		t.Error("make printed the signing key")
	}
	for _, f := range []string{"catalog/index.json", "catalog/index.json.sig", "catalog.tar.gz"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Error(err)
		}
	}
	panelReadsTheRelease(t, out, mustRead(t, public))

	output, err = makeCatalog(t, "catalog-publish", t.TempDir(), public)
	if err == nil || !strings.Contains(output, "CATALOG_SIGNING_KEY, which isn't set") {
		t.Errorf("publishing without a key must refuse: %v\n%s", err, output)
	}

	// Without a key, make catalog builds the index unsigned.
	out = t.TempDir()
	if output, err := makeCatalog(t, "catalog", out, public); err != nil || !strings.Contains(output, "items, unsigned") {
		t.Fatalf("make catalog: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(out, "catalog", "index.json.sig")); err == nil {
		t.Error("an index built without a key has a signature")
	}
}
