package hosting

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

// The plan screen offers the features modules read, by the names they read
// them by, in the server's order, each with words of its own.
func TestPlanScreenOffersTheFeaturesModulesRead(t *testing.T) {
	ui := filepath.Join("..", "..", "ui", "src", "modules", "hosting")
	raw, err := os.ReadFile(filepath.Join(ui, "screens", "plan.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`(?s)export const knownFeatures = \[(.*?)\] as const`).FindSubmatch(raw)
	if list == nil {
		t.Fatal("the plan screen has no knownFeatures list")
	}
	var offered []string
	for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllSubmatch(list[1], -1) {
		offered = append(offered, string(m[1]))
	}
	if !slices.Equal(offered, capabilities.PlanFeatures) {
		t.Errorf("the plan screen offers %v, and modules read %v", offered, capabilities.PlanFeatures)
	}
	words, err := os.ReadFile(filepath.Join(ui, "messages", "screens", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]string
	if err := json.Unmarshal(words, &catalog); err != nil {
		t.Fatal(err)
	}
	for _, f := range capabilities.PlanFeatures {
		if !strings.Contains(catalog["hosting.feature"], " "+capabilities.FeatureKey(f)+" {") {
			t.Errorf("hosting.feature has no words for %s", f)
		}
	}
}
