package builder

import "slices"

// phpCommon are the extensions most PHP sites ask for, such as WordPress,
// WooCommerce, Laravel and Drupal: built for every PHP line, as far as
// each can build them.
var phpCommon = []string{
	"apcu", "bcmath", "curl", "exif", "gd", "imagick", "intl", "mbstring", "mysqli", "opcache",
	"pdo_mysql", "pdo_pgsql", "redis", "soap", "sodium", "zip",
}

// phpLegacy adds what the old applications that keep PHP 5 and 7 alive
// were written against.
var phpLegacy = []string{"mcrypt", "mysql", "xmlrpc"}

// PopularRecipes are the recipes Racksail's build service prebuilds and
// publishes, signed, for both architectures, of the newest release of
// every line: for PHP the extensions most sites need and a plain build,
// and Node.js, Python and Ruby plain, Ruby with YJIT where it has it.
// Servers download these instead of compiling them.
func PopularRecipes() []RecipeContent {
	var out []RecipeContent
	for _, rel := range LatestReleases(PHP) {
		out = append(out, RecipeSpec{Runtime: PHP, Version: rel.Version, Extensions: []RecipeExtension{{Name: "opcache"}}}.Content())
		names := slices.Clone(phpCommon)
		if compareVersions(rel.Line(), "8.0") < 0 {
			names = append(names, phpLegacy...)
		}
		var exts []RecipeExtension
		for _, name := range names {
			ext, ok := LookupExtension(name)
			if !ok {
				continue
			}
			if _, a := ExtensionBuildFor(ext, rel); a.Available {
				exts = append(exts, RecipeExtension{Name: name})
			}
		}
		out = append(out, RecipeSpec{Runtime: PHP, Version: rel.Version, Extensions: exts}.Content())
	}
	for _, rel := range LatestReleases(Node) {
		out = append(out, RecipeSpec{Runtime: Node, Version: rel.Version}.Content())
	}
	for _, rel := range LatestReleases(Python) {
		out = append(out, RecipeSpec{Runtime: Python, Version: rel.Version}.Content())
	}
	for _, rel := range LatestReleases(Ruby) {
		spec := RecipeSpec{Runtime: Ruby, Version: rel.Version}
		if f, ok := lookupFlag(Ruby, "yjit"); ok && FlagFor(f, rel).Available {
			spec.Flags = []string{"yjit"}
		}
		out = append(out, spec.Content())
	}
	return out
}
