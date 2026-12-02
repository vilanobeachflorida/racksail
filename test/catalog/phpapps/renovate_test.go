package phpapps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

// The Symfony recipe deploys the skeleton of a long-term support release,
// as its description says, and the skeleton's tags go on to the next major
// release once there is one. Renovate proposes the newest tag, so a rule
// holds the recipe to the major release its version is of.
func TestSymfonyStaysOnItsLongTermRelease(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(appsDir, "symfony", "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := recipes.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(r.Version, ".")
	major, err := strconv.Atoi(parts[0])
	if err != nil || len(parts) < 2 {
		t.Fatalf("the version %s isn't a release's", r.Version)
	}
	if line := parts[0] + "." + parts[1]; !strings.Contains(r.Description, "the "+line+" long-term support release") {
		t.Errorf("the recipe installs %s, but its description doesn't name the %s long-term support release", r.Version, line)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "renovate.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		PackageRules []struct {
			MatchFileNames  []string `json:"matchFileNames"`
			MatchDepNames   []string `json:"matchDepNames"`
			AllowedVersions string   `json:"allowedVersions"`
		} `json:"packageRules"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	var allowed []string
	for _, rule := range cfg.PackageRules {
		if slices.Contains(rule.MatchFileNames, "catalog/apps/symfony/recipe.yaml") && slices.Contains(rule.MatchDepNames, "symfony/skeleton") &&
			rule.AllowedVersions != "" {
			allowed = append(allowed, rule.AllowedVersions)
		}
	}
	if want := "<" + strconv.Itoa(major+1); !slices.Equal(allowed, []string{want}) {
		t.Errorf("Renovate may move the Symfony skeleton to %q, not only to %s, the versions of its long-term support release's major", allowed, want)
	}
}
