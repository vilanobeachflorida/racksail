package marketplace_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/modules/containers"
)

// Renovate keeps these items current through the renovate comments in
// their recipes, each marking a line that a custom manager in
// .github/renovate.json updates. A recipe pins the version it installs in
// several places: its version, the downloads that carry it and the images
// it pins by tag and digest. An update that changed one without the others,
// such as the version without the image tag, would install something other
// than what the recipe says, so each of them is marked with the package it
// follows, and the version and the app's own image tag agree.

// webRenovateConfig is the repository's Renovate configuration.
const webRenovateConfig = "../../.github/renovate.json"

// webTracked is the package each item's version follows. The other items
// start from a commit of a starter project and carry the day of it as
// their version, which nothing publishes.
var webTracked = map[string]string{
	"apps/ghost":             "ghost",
	"apps/umami":             "ghcr.io/umami-software/umami",
	"apps/forgejo":           "codeberg.org/forgejo/forgejo",
	"apps/uptime-kuma":       "louislam/uptime-kuma",
	"apps/static-site":       "h5bp/html5-boilerplate",
	"apps/nextjs-starter":    "create-next-app",
	"stacks/nextjs-postgres": "create-next-app",
}

// webMark is a line a renovate comment marks, as Renovate reads it.
type webMark struct {
	key, datasource, depName, value, digest, text string
}

// webMarks runs the custom managers that read catalog recipes over an
// item's recipe and returns what they find.
func webMarks(t *testing.T, dir string) []webMark {
	t.Helper()
	data, err := os.ReadFile(webRenovateConfig)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		CustomManagers []struct {
			ManagerFilePatterns []string `json:"managerFilePatterns"`
			MatchStrings        []string `json:"matchStrings"`
		} `json:"customManagers"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	file := "catalog/" + dir + "/recipe.yaml"
	recipe, err := os.ReadFile(filepath.Join(webCatalogRoot, filepath.FromSlash(dir), "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var out []webMark
	for _, m := range cfg.CustomManagers {
		reads := false
		for _, p := range m.ManagerFilePatterns {
			re := regexp.MustCompile(strings.TrimSuffix(strings.TrimPrefix(p, "/"), "/"))
			reads = reads || re.MatchString(file)
		}
		if !reads {
			continue
		}
		for _, s := range m.MatchStrings {
			re := regexp.MustCompile(s)
			for _, match := range re.FindAllStringSubmatch(string(recipe), -1) {
				mk := webMark{text: match[0]}
				for i, name := range re.SubexpNames() {
					switch name {
					case "datasource":
						mk.datasource = match[i]
					case "depName":
						mk.depName = match[i]
					case "currentValue":
						mk.value = match[i]
					case "currentDigest":
						mk.digest = match[i]
					}
				}
				// What follows the comment says what the line pins.
				_, rest, _ := strings.Cut(match[0], "\n")
				key, _, _ := strings.Cut(strings.TrimLeft(rest, " -"), ":")
				mk.key = key
				out = append(out, mk)
			}
		}
	}
	return out
}

// webImage is an image a recipe pins by tag and digest.
type webImage struct{ repository, tag, digest string }

// webImages lists the images an item's container apps and compose stacks
// run.
func webImages(t *testing.T, r *recipes.Recipe) []webImage {
	t.Helper()
	var out []webImage
	split := func(ref string) webImage {
		name, digest, _ := strings.Cut(ref, "@")
		i := strings.LastIndex(name, ":")
		if i < 0 {
			t.Fatalf("%s: the image %s has no tag", r.ID, ref)
		}
		return webImage{repository: name[:i], tag: name[i+1:], digest: digest}
	}
	for _, res := range r.Resources {
		switch res.Kind {
		case containers.AppKind.Name():
			image, _ := res.Spec["image"].(string)
			im := split(image)
			im.digest, _ = res.Spec["digest"].(string)
			out = append(out, im)
		case containers.StackKind.Name():
			compose, _ := res.Spec["compose"].(string)
			var project struct {
				Services map[string]struct {
					Image string `yaml:"image"`
				} `yaml:"services"`
			}
			if err := yaml.Unmarshal([]byte(compose), &project); err != nil {
				t.Fatalf("%s: %v", r.ID, err)
			}
			for _, svc := range project.Services {
				out = append(out, split(svc.Image))
			}
		}
	}
	return out
}

func TestWebRecipesMarkWhatUpdatesChange(t *testing.T) {
	for _, dir := range webItems {
		t.Run(dir, func(t *testing.T) {
			r := webRecipeOf(t, dir)
			marks := webMarks(t, dir)
			images := webImages(t, r)
			dep, tracked := webTracked[dir]
			if !tracked {
				if len(marks) != 0 || len(images) != 0 {
					t.Errorf("an item that follows no release marks %+v and runs %+v", marks, images)
				}
				return
			}
			want := 1 + len(images)
			var versions []webMark
			for _, mk := range marks {
				if mk.key == "version" {
					versions = append(versions, mk)
				}
			}
			if len(versions) != 1 || versions[0].depName != dep || versions[0].value != r.Version {
				t.Errorf("the version %s should be marked once as %s's: %+v", r.Version, dep, versions)
			}
			// Each download that carries the version moves with it, and
			// the pins workflow writes its new checksum.
			for _, d := range r.Downloads {
				if !strings.Contains(d.URL, r.Version) {
					continue
				}
				want++
				found := false
				for _, mk := range marks {
					found = found || (mk.key == "url" && mk.depName == dep && mk.value == r.Version && strings.Contains(mk.text, d.URL))
				}
				if !found {
					t.Errorf("the download %s isn't marked as %s's", d.URL, dep)
				}
			}
			// Each image moves its tag and digest together, and the app's
			// own image is the version the recipe says it installs.
			own := false
			for _, im := range images {
				found := false
				for _, mk := range marks {
					found = found || (mk.key == "image" && mk.datasource == "docker" && mk.depName == im.repository && mk.value == im.tag && mk.digest == im.digest)
				}
				if !found || !strings.HasPrefix(im.digest, "sha256:") {
					t.Errorf("the image %s:%s@%s isn't marked with its tag and digest", im.repository, im.tag, im.digest)
				}
				if im.repository == dep {
					own = true
					if version, _, _ := strings.Cut(im.tag, "-"); version != r.Version {
						t.Errorf("the recipe says it installs %s %s, but runs %s:%s", r.Name, r.Version, im.repository, im.tag)
					}
				}
			}
			if versions != nil && versions[0].datasource == "docker" && !own {
				t.Errorf("the version follows the image %s, which the recipe doesn't run: %+v", dep, images)
			}
			// Nothing else is marked, so no update changes a line that
			// isn't one of these.
			if len(marks) != want {
				t.Errorf("%d lines are marked, not %d: %+v", len(marks), want, marks)
			}
		})
	}
}
