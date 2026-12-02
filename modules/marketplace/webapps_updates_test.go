package marketplace_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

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

// webTracked is the package each item's version follows.
var webTracked = map[string]string{
	"apps/ghost":             "ghost",
	"apps/umami":             "ghcr.io/umami-software/umami",
	"apps/forgejo":           "codeberg.org/forgejo/forgejo",
	"apps/uptime-kuma":       "louislam/uptime-kuma",
	"apps/static-site":       "h5bp/html5-boilerplate",
	"apps/nextjs-starter":    "create-next-app",
	"stacks/nextjs-postgres": "create-next-app",
}

// webCommits is the repository and branch each of the other items follows.
// They start from a commit of a starter project, pinned as GitHub's archive
// of it, and carry the day of the commit as their version, which nothing
// publishes: Renovate moves the archive to the branch's newest commit, and
// the pins workflow writes its checksum, its size and the day.
var webCommits = map[string]struct{ repo, branch string }{
	"apps/nuxt-starter":           {"nuxt/starter", "v4"},
	"apps/astro-starter":          {"withastro/blog-tutorial-demo", "complete"},
	"stacks/nuxt-postgres-valkey": {"nuxt/starter", "v4"},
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
			if follows, ok := webCommits[dir]; ok {
				if _, err := time.Parse("2006.01.02", r.Version); err != nil {
					t.Errorf("the version %s isn't the day of the commit the item starts from, such as 2026.11.09", r.Version)
				}
				// The archive the site unpacks is the one line marked.
				archive := "https://codeload.github.com/" + follows.repo + "/tar.gz/"
				i := slices.IndexFunc(r.Downloads, func(d recipes.Download) bool { return strings.HasPrefix(d.URL, archive) })
				if i < 0 {
					t.Fatalf("no download is an archive of a commit of %s", follows.repo)
				}
				url := r.Downloads[i].URL
				if len(marks) != 1 || marks[0].key != "url" || marks[0].datasource != "git-refs" || marks[0].depName != follows.repo ||
					marks[0].value != follows.branch || marks[0].digest != strings.TrimPrefix(url, archive) || !strings.Contains(marks[0].text, url) {
					t.Errorf("only %s should be marked, as a commit of %s's %s branch: %+v", url, follows.repo, follows.branch, marks)
				}
				if len(images) != 0 {
					t.Errorf("an item that follows a branch runs %+v", images)
				}
				return
			}
			if !tracked {
				t.Fatal("the item follows neither a release nor a branch")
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
