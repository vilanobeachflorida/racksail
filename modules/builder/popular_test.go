package builder

import (
	"slices"
	"testing"
)

func TestPopularRecipesAreRecipesTheBuilderTakes(t *testing.T) {
	recipes := PopularRecipes()
	seen := map[string]string{}
	for _, c := range recipes {
		if problems := recipeProblems(c.Spec()); len(problems) > 0 {
			t.Errorf("%s: %+v", c.Title(), problems)
		}
		if other, ok := seen[c.Hash()]; ok {
			t.Errorf("%s has the hash of %s", c.Title(), other)
		}
		seen[c.Hash()] = c.Title()
	}
	// The newest release of every line is prebuilt at least plain, and
	// the PHP lines with the extensions most sites need.
	for _, rt := range runtimeNames {
		for _, rel := range LatestReleases(rt) {
			if !slices.ContainsFunc(recipes, func(c RecipeContent) bool { return c.Runtime == rt && c.Version == rel.Version }) {
				t.Errorf("%s %s isn't prebuilt", rt, rel.Version)
			}
		}
	}
	names := func(c RecipeContent) []string {
		var out []string
		for _, e := range c.Extensions {
			out = append(out, e.Name)
		}
		return out
	}
	newest, _ := LatestRelease(PHP, "8.4")
	var php84, php56 []string
	for _, c := range recipes {
		switch {
		case c.Runtime == PHP && c.Version == newest.Version && len(c.Extensions) > 1:
			php84 = names(c)
		case c.Runtime == PHP && c.Version == "5.6.40" && len(c.Extensions) > 1:
			php56 = names(c)
		}
	}
	for _, want := range []string{"intl", "gd", "imagick", "redis", "opcache", "pdo_mysql", "zip"} {
		if !slices.Contains(php84, want) {
			t.Errorf("PHP 8.4 is prebuilt without %s: %v", want, php84)
		}
	}
	// Old lines also get what the applications that keep them alive use.
	if !slices.Contains(php56, "mysql") || !slices.Contains(php56, "mcrypt") {
		t.Errorf("PHP 5.6 is prebuilt with %v", php56)
	}
}
