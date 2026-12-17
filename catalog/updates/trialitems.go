package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/catalog/updates/vendors"
	"github.com/vilanobeachflorida/racksail/modules/builder"
)

// The catalog has no items of the programs that a module installs to do its
// work, such as restic, and those of what the builder makes name their line
// alone. A release of these is tried with an item made for it, which is of
// the release's version: test/qemu compares that with what the server says
// it uses.

// trialSuffix ends the IDs of the items made for trials.
const trialSuffix = "-trial"

const trialIcon = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><path d="M0 0h1v1z"/></svg>` + "\n"

// trialModel is the model llama.cpp is tried with: the smallest of the
// catalog's that calls tools, as the assistant has its models do.
const trialModel = "models/qwen2-5-1-5b"

// How many seconds the install tests of these items have. What the builder
// makes may compile for an hour, and a program is only downloaded. A trial
// waits for twice as long, for each thing it does, and has to say what took
// too long before the workflow's own time for it is up.
const (
	compiled   = 3600
	downloaded = 900
)

// object is something in a recipe.
type object = map[string]any

// trialItem is the recipe of an item made for a trial, as far as it is
// different from the others'.
type trialItem struct {
	modules                   []string
	inputs, resources, health []object
	// values are what the trial gives the inputs.
	values object
}

// add adds a resource, which has to get ready.
func (t *trialItem) add(name, kind string, spec any) {
	t.resources = append(t.resources, object{"name": name, "kind": kind, "spec": spec})
	t.health = append(t.health, object{"type": "resource", "target": name})
}

// build adds a build of the builder's.
func (t *trialItem) build(name string, spec builder.RecipeSpec) error {
	// The specs' fields are named for JSON.
	data, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	var fields object
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	t.add(name, "builder.recipe", fields)
	return nil
}

// madeFor is the folder of the item made to try a line's releases.
func madeFor(u *update) string {
	folder := "runtimes/"
	if slices.Contains(u.Modules, "ai") {
		folder = "models/"
	}
	return folder + itemID(u.Item) + trialSuffix
}

// writeTrialItem writes the item made to try a version of a line into a
// directory of the finder's.
func (f *finder) writeTrialItem(u *update, version, to string) error {
	recipe, err := f.trialRecipe(u, version)
	if err != nil {
		return err
	}
	dir := filepath.Join(f.out, to, filepath.FromSlash(madeFor(u)))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, recipeFile), recipe, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "icon.svg"), []byte(trialIcon), 0o644)
}

// trialRecipe is the recipe of the item made to try a version of a line: it
// installs what each module that pins the line makes of it. What the trial
// does with it then is test/qemu's to know.
func (f *finder) trialRecipe(u *update, version string) ([]byte, error) {
	about := object{"id": itemID(u.Item) + trialSuffix, "name": u.Name, "version": version, "summary": whole(u.Name, version) + ", made to try this release."}
	tests := object{"timeoutSeconds": compiled}
	if u.program() {
		tests["timeoutSeconds"] = downloaded
	}
	if slices.Contains(u.Modules, "ai") {
		// llama.cpp answers with a model, which the catalog has recipes of.
		data, err := os.ReadFile(filepath.Join(f.repo.dir, "catalog", filepath.FromSlash(trialModel), recipeFile))
		if err != nil {
			return nil, err
		}
		recipe := object{}
		if err := yaml.Unmarshal(data, &recipe); err != nil {
			return nil, fmt.Errorf("%s: %w", trialModel, err)
		}
		for name, v := range about {
			recipe[name] = v
		}
		recipe["tests"] = tests
		return yaml.Marshal(recipe)
	}

	t := &trialItem{modules: u.Modules}
	for _, m := range u.Modules {
		if err := f.installs(t, u, m, version); err != nil {
			return nil, err
		}
	}
	recipe := object{
		"format": 1, "kind": "runtime", "license": "AGPL-3.0-only", "licenseClass": "open-source",
		"icon": "icon.svg", "categories": []string{"runtime"},
		"maintainers": []object{{"name": "Racksail maintainers", "github": "vilanobeachflorida"}},
		"requires":    object{"modules": t.modules}, "resources": t.resources, "health": t.health, "tests": tests,
	}
	if len(t.inputs) > 0 {
		recipe["inputs"], tests["inputs"] = t.inputs, t.values
	}
	for name, v := range about {
		recipe[name] = v
	}
	return yaml.Marshal(recipe)
}

// installs has the item install what a module makes of a version of a line.
func (f *finder) installs(t *trialItem, u *update, module, version string) error {
	runtime, series, _ := strings.Cut(u.Item, "-")
	switch module {
	case "builder":
		if runtime == "pecl" {
			return f.installExtension(t, u, series, version)
		}
		build, err := popularBuild(runtime, series)
		if err != nil {
			return err
		}
		build.Version = version
		return t.build("build", build)

	case "web":
		spec := object{"name": runtime, "version": series}
		if runtime == "node" {
			// A server would take one that came out since.
			spec["patch"] = version
		}
		t.add("runtime", "web.runtime", spec)

	case "backups":
		t.add("destination", "backups.destination", object{"name": "trial", "type": "local"})
		// The trial runs it, and its schedule mustn't come in between. Two
		// backups are made with the release that servers have and then two
		// with the new one, which so has one of the first two to delete, as
		// it does with what isn't kept any more, and one to restore.
		t.add("policy", "backups.policy", object{
			"name": "trial", "target": object{"paths": []string{"/srv/racksail/trial"}}, "frequency": "weekly", "paused": true, "keep": object{"last": 3},
			"destinations": []string{"${resources.destination.id}"},
		})

	case "home":
		t.add("mesh", "home.mesh", object{"host": "mesh.example.test", "relay": "embedded"})
		t.add("user", "home.mesh_user", object{"name": "trial"})

	case "cluster":
		t.inputs = append(t.inputs, object{"name": "server", "type": "resource", "kind": "cluster.server", "label": "Server", "required": true})
		t.values = object{"server": "srv_02dsnm0c0qfvpg2evsx7xdbe00"}
		t.add("standby", "cluster.panel_standby", object{"server": "${inputs.server}"})

	case "performance":
		t.modules = append([]string{"web"}, t.modules...)
		// The edge has a robots.txt to serve without a file in the site.
		t.add("site", "web.site", object{
			"name": "trial", "stack": "static", "domains": []object{{"name": "site.example.test"}}, "rules": object{"robots": object{"mode": "block-all"}},
		})
		t.add("test", "performance.capacity_test", object{"site": "${resources.site.id}", "path": "/robots.txt", "maxConcurrency": 4, "steps": 2, "stepSeconds": 5})

	case "shares":
		t.modules = append([]string{"storage"}, t.modules...)
		t.add("share", "shares.share", object{"name": "trial", "protocols": object{"smb": true}})

	default:
		return fmt.Errorf("nothing in the catalog installs %s, and the trial can't make an item of the %s module", u.Name, module)
	}
	return nil
}

// installExtension has the item build PHP with an extension, for the oldest
// and the newest line of PHP the release is for. A build ends with a look
// whether PHP loads all it was built with.
func (f *finder) installExtension(t *trialItem, u *update, name, version string) error {
	lines, err := vendors.Lines(f.repo.dir)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(lines, func(l vendors.Line) bool { return l.ID == u.Item })
	extension, ok := builder.LookupExtension(name)
	if i < 0 || !ok {
		return fmt.Errorf("the builder doesn't know %s", u.Name)
	}
	var php []builder.Release
	for _, line := range lines[i].PHP {
		release, ok := builder.LatestRelease(builder.PHP, line)
		if !ok {
			return fmt.Errorf("the builder has no PHP %s", line)
		}
		// Some of the Debian releases that PHP is built on lack what the
		// extension needs.
		if _, can := builder.ExtensionBuildFor(extension, release); can.Available {
			php = append(php, release)
		}
	}
	if len(php) == 0 {
		return fmt.Errorf("the builder builds %s for no PHP", u.Name)
	}
	if len(php) > 2 {
		php = []builder.Release{php[0], php[len(php)-1]}
	}
	for _, release := range php {
		spec := builder.RecipeSpec{Runtime: builder.PHP, Version: release.Version, Extensions: []builder.RecipeExtension{{Name: name, Version: version}}}
		if err := t.build("php"+strings.ReplaceAll(release.Line(), ".", ""), spec); err != nil {
			return err
		}
	}
	return nil
}

// popularBuild is the build of a line that most servers have, with the most
// in it.
func popularBuild(runtime, line string) (builder.RecipeSpec, error) {
	var out *builder.RecipeContent
	newest, _ := builder.LatestRelease(runtime, line)
	for _, c := range builder.PopularRecipes() {
		if c.Runtime == runtime && c.Version == newest.Version && (out == nil || len(c.Extensions) > len(out.Extensions)) {
			out = &c
		}
	}
	if out == nil {
		return builder.RecipeSpec{}, fmt.Errorf("the builder makes nothing of %s %s", runtime, line)
	}
	return out.Spec(), nil
}
