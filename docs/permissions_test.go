package docs

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// permissionName finds a permission's name in a table's first column, as
// `security.finding.read`, or a wildcard over a kind's, as `security.scan.*`.
var permissionName = regexp.MustCompile("`([a-z][a-z0-9_]*(?:\\.[a-z0-9_*]+)+)`")

// TestPermissionTablesListEveryPermission checks that a module's page with
// a table of permissions names each of the module's own in it: those it
// registers and those of its kinds' operations and actions, or a kind's all
// at once with a wildcard.
func TestPermissionTablesListEveryPermission(t *testing.T) {
	all := auth.Permissions(store.Kinds().All())
	for _, page := range pages(t) {
		module, ok := strings.CutPrefix(page.slug, "modules/")
		if !ok || strings.Contains(module, "/") {
			continue
		}
		_, section, ok := strings.Cut(page.body, "\n## Permissions\n")
		if !ok {
			continue
		}
		section, _, _ = strings.Cut(section, "\n## ")
		named := map[string]bool{}
		var wildcards []string
		table := false
		for _, line := range strings.Split(section, "\n") {
			if !strings.HasPrefix(line, "|") {
				continue
			}
			table = true
			first, _, _ := strings.Cut(strings.TrimPrefix(line, "|"), "|")
			for _, m := range permissionName.FindAllStringSubmatch(first, -1) {
				if prefix, ok := strings.CutSuffix(m[1], "*"); ok {
					wildcards = append(wildcards, prefix)
				} else {
					named[m[1]] = true
				}
			}
		}
		// A page that says who may do what in sentences instead is left
		// to its words.
		if !table {
			continue
		}
		for _, p := range all {
			name := string(p.Name)
			if !strings.HasPrefix(name, module+".") || named[name] {
				continue
			}
			covered := false
			for _, w := range wildcards {
				covered = covered || strings.HasPrefix(name, w)
			}
			if !covered {
				t.Errorf("%s: the permissions table doesn't list %s", filepath.ToSlash(page.file), name)
			}
		}
	}
}
