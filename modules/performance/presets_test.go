package performance

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The presets the module ships read as recipes, say what they give a site,
// and are the catalog's tuning presets, which differ only by their icon.
func TestShippedPresets(t *testing.T) {
	presets, err := shippedPresets()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range presets {
		names = append(names, p.Name)
		if p.App != p.ID || p.PHP.MemoryLimitMB == 0 || p.PHP.OPcacheMB == 0 || p.Summary == "" || p.Description == "" {
			t.Errorf("%s: %+v", p.ID, p)
		}
		// One click turns the page cache on as the preset would.
		if p.PageCache.Enabled && !slices.Equal(p.PageCache.Exclude, pageCacheFor(p.App).Exclude) {
			t.Errorf("%s leaves out %v, one click %v", p.ID, p.PageCache.Exclude, pageCacheFor(p.App).Exclude)
		}
	}
	if strings.Join(names, ",") != "Laravel,Magento,WooCommerce,WordPress" {
		t.Errorf("presets: %v", names)
	}
	for _, p := range presets {
		shipped, err := shippedRecipes.ReadFile("recipes/" + p.ID + ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		listed, err := os.ReadFile(filepath.Join("..", "..", "catalog", "tuning-presets", p.ID, "recipe.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(bytes.Replace(listed, []byte("icon: icon.svg\n"), nil, 1), shipped) {
			t.Errorf("the catalog's %s preset isn't the module's", p.ID)
		}
	}
}
