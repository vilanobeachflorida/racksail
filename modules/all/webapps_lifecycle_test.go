package all

import (
	"context"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/containers"
	"github.com/vilanobeachflorida/racksail/modules/databases"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// The web apps, starters and stacks are upgraded and uninstalled here the
// way the panel does it, after an install from the catalog, and what each
// recipe's upgrade and uninstall notes promise is checked on the simulated
// server.

// webWorkload is what a container app or stack runs, as the server has it.
type webWorkload struct {
	// dataDir holds the volumes.
	dataDir string
	// containers are the running containers by service, the app's own
	// under "app".
	containers map[string]system.ContainerSpec
	// labels are the resource's own.
	labels map[string]string
	// engine runs the containers.
	engine system.EngineRef
	// images is what the resource's settings say it runs: the app's image
	// and digest, or the stack's compose file.
	images string
}

// workload reads what an installation's app or stack runs, failing the
// test unless every container of it runs.
func (e *webAppsEnv) workload(t *testing.T, kind string, id store.ID) webWorkload {
	t.Helper()
	ctx := context.Background()
	out := webWorkload{containers: map[string]system.ContainerSpec{}}
	switch kind {
	case "app":
		app, c := e.app(t, id)
		out.dataDir, out.labels, out.engine = app.Spec.DataDir, app.Labels, system.EngineRef{Runtime: app.Status.Engine}
		out.images = app.Spec.Image + "@" + app.Spec.Digest
		out.containers["app"] = c
	case "stack":
		st, err := containers.StackKind.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		if st.Status.Phase != store.PhaseReady {
			t.Fatalf("the stack is %s: %s", st.Status.Phase, st.Status.Message)
		}
		out.dataDir, out.labels, out.engine = st.Spec.DataDir, st.Labels, system.EngineRef{Runtime: st.Status.Engine}
		out.images = st.Spec.Compose
		for _, svc := range st.Status.Services {
			if svc.Container == nil || svc.Container.State != "running" {
				t.Fatalf("%s doesn't run: %+v", svc.Name, svc.Container)
			}
			c, ok := e.Machine.ContainerSpecOf(out.engine, svc.Container.Name)
			if !ok {
				t.Fatalf("the engine has no container %s", svc.Container.Name)
			}
			out.containers[svc.Name] = c
		}
	default:
		t.Fatalf("no workload of kind %s", kind)
	}
	if out.dataDir == "" {
		t.Fatal("the workload has no data directory")
	}
	return out
}

// installation reads an installation the panel made at the server's scope.
func (e *webAppsEnv) installation(t *testing.T, id store.ID) *store.Object[recipes.InstallationSpec, recipes.InstallationStatus] {
	t.Helper()
	inst, err := recipes.ServerInstallationKind.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return inst
}

// webBump moves an item to a new release in its recipe, as Renovate's
// update of it does: the version, and the image that follows it, with the
// new tag and a new digest. It returns the rewrite and the new image.
func webBump(t *testing.T, dir, to string) (func(p string, data []byte) []byte, webImage) {
	t.Helper()
	r := webRecipeOf(t, dir)
	var own webImage
	for _, im := range webImages(t, r) {
		if im.repository == webTracked[dir] {
			own = im
		}
	}
	if own.digest == "" {
		t.Fatalf("%s runs no image of %s", dir, webTracked[dir])
	}
	next := webImage{repository: own.repository, tag: strings.Replace(own.tag, r.Version, to, 1), digest: "sha256:" + webHexSum([]byte(own.digest+to))}
	return func(p string, data []byte) []byte {
		if p != dir+"/recipe.yaml" {
			return data
		}
		s := strings.ReplaceAll(string(data), `version: "`+r.Version+`"`, `version: "`+to+`"`)
		s = strings.ReplaceAll(s, own.repository+":"+own.tag, next.repository+":"+next.tag)
		return []byte(strings.ReplaceAll(s, own.digest, next.digest))
	}, next
}

// webNext is a version with its last number one up, as a next release of
// it has.
func webNext(t *testing.T, version string) string {
	t.Helper()
	i := strings.LastIndexByte(version, '.') + 1
	n, err := strconv.Atoi(version[i:])
	if err != nil {
		t.Fatalf("the version %s doesn't end in a number", version)
	}
	return version[:i] + strconv.Itoa(n+1)
}

// webEnvs are the variables of each of a workload's containers.
func webEnvs(w webWorkload) map[string]map[string]string {
	out := map[string]map[string]string{}
	for svc, c := range w.containers {
		out[svc] = webEnvOf(c)
	}
	return out
}

// An upgrade from the catalog runs the new release's image over the data
// the app already has, as the recipes' notes say: the same app or stack,
// with the data directory it was given when it was made and the secrets
// given at install, after a snapshot of its data.
func TestWebAppsUpgrade(t *testing.T) {
	for _, tc := range []struct{ item, kind string }{
		{item: "ghost", kind: "stack"},
		{item: "umami", kind: "stack"},
		{item: "forgejo", kind: "app"},
		{item: "uptime-kuma", kind: "app"},
	} {
		t.Run(tc.item, func(t *testing.T) {
			ctx := context.Background()
			dir := "apps/" + tc.item
			e := newWebAppsEnv(t, nil, nil)
			cat := newWebSignedCatalog(t, []string{dir}, nil)
			e.addCatalog(t, cat)
			inst := e.install(t, tc.item, store.ServerScope())
			e.healthy(t, inst, 1)
			id := webResource(t, inst, tc.kind)
			before := e.workload(t, tc.kind, id)
			from := webRecipeOf(t, dir).Version
			to := webNext(t, from)
			// What the app wrote stays where it is.
			files := e.Machine.Backend().Files
			written := path.Join(before.dataDir, "written-before-the-upgrade")
			if err := files.WriteFile(ctx, written, []byte("kept"), 0o644, system.Owner{}); err != nil {
				t.Fatal(err)
			}

			bump, next := webBump(t, dir, to)
			cat.publish(t, []string{dir}, bump)
			e.sync(t)
			e.Machine.ResetCalls()
			req, err := e.Services.Recipes.UpgradeRequest(ctx, inst.ID, recipes.UpgradeInput{})
			if err != nil {
				t.Fatal(err)
			}
			e.MustApply(t, req)
			inst = e.installation(t, inst.ID)
			if inst.Spec.Version != to || inst.Status.Applied != to {
				t.Errorf("the installation is at %s, applied at %s, after upgrading to %s", inst.Spec.Version, inst.Status.Applied, to)
			}
			e.healthy(t, inst, 1)
			if got := webResource(t, inst, tc.kind); got != id {
				t.Fatalf("the upgrade replaced the %s %s with %s", tc.kind, id, got)
			}
			after := e.workload(t, tc.kind, id)
			if after.dataDir != before.dataDir {
				t.Errorf("the upgrade moved the data from %s to %s", before.dataDir, after.dataDir)
			}
			if got, err := files.ReadFile(ctx, written, 0); err != nil || string(got) != "kept" {
				t.Errorf("what the app wrote is gone after the upgrade: %q, %v", got, err)
			}
			// Every variable stays as it was, the secrets given at install
			// among them, which the upgrade didn't ask for again.
			if envs := webEnvs(after); !maps.EqualFunc(envs, webEnvs(before), maps.Equal) {
				t.Errorf("the upgrade changed the containers' variables from %v to %v", webEnvs(before), envs)
			}
			runs := false
			for _, c := range after.containers {
				runs = runs || strings.HasSuffix(c.Image, "@"+next.digest)
			}
			if !runs || !strings.Contains(after.images, next.repository+":"+next.tag) || !strings.Contains(after.images, next.digest) {
				t.Errorf("the %s doesn't run %s:%s@%s: %s, %v", tc.kind, next.repository, next.tag, next.digest, after.images, after.containers)
			}
			// The data was snapshotted before the new image was pulled, as
			// snapshot-then-replace says, labelled with the version it
			// was upgraded from.
			label := "/recipe_" + strings.NewReplacer("-", "_", ".", "_").Replace(tc.item+"_"+from) + "_"
			calls := e.Machine.Calls()
			snap := slices.IndexFunc(calls, func(c sim.Call) bool {
				return c.Area == "btrfs" && c.Op == "snapshot" && strings.Contains(c.Target, label)
			})
			pull := slices.IndexFunc(calls, func(c sim.Call) bool { return c.Area == "containers" && c.Op == "pull" })
			if snap < 0 || pull >= 0 && pull < snap {
				t.Errorf("the data wasn't snapshotted before the upgrade: %v", calls)
			}
		})
	}
}

// Uninstalling keeps what the recipes' notes say it keeps. With the data,
// the app or stack itself stays, still running, labelled with the item it
// came from, so a new install needs another name while it is there; without
// it, nothing of the app is left.
func TestWebAppsUninstall(t *testing.T) {
	for _, tc := range []struct {
		item, kind string
		keep       bool
	}{
		{item: "ghost", kind: "stack", keep: true},
		{item: "umami", kind: "stack", keep: false},
		{item: "forgejo", kind: "app", keep: true},
		{item: "uptime-kuma", kind: "app", keep: false},
	} {
		t.Run(tc.item, func(t *testing.T) {
			ctx := context.Background()
			dir := "apps/" + tc.item
			e := newWebAppsEnv(t, nil, nil)
			e.addCatalog(t, newWebSignedCatalog(t, []string{dir}, nil))
			inst := e.install(t, tc.item, store.ServerScope())
			e.healthy(t, inst, 1)
			id := webResource(t, inst, tc.kind)
			before := e.workload(t, tc.kind, id)
			r := webRecipeOf(t, dir)
			if r.Uninstall.KeepData == nil || !*r.Uninstall.KeepData {
				t.Fatalf("%s doesn't keep its data by default", tc.item)
			}

			var in recipes.UninstallInput
			if !tc.keep {
				in.KeepData = &tc.keep
			}
			req, err := e.Services.Recipes.UninstallRequest(ctx, inst.ID, in)
			if err != nil {
				t.Fatal(err)
			}
			e.MustApply(t, req)
			if _, err := e.Store.Get(ctx, inst.ID); !store.ErrNotFound.Is(err) {
				t.Errorf("the installation is still there: %v", err)
			}
			_, statErr := e.Machine.Backend().Files.Stat(ctx, before.dataDir)
			if !tc.keep {
				if _, err := e.Store.Get(ctx, id); !store.ErrNotFound.Is(err) || statErr == nil {
					t.Errorf("uninstalling without the data kept the %s (%v) or its data (%v)", tc.kind, err, statErr)
				}
				for name, c := range before.containers {
					if _, ok := e.Machine.ContainerSpecOf(before.engine, c.Name); ok {
						t.Errorf("the container of %s is still there", name)
					}
				}
				return
			}
			after := e.workload(t, tc.kind, id)
			if after.labels["racksail.com/kept-from"] != tc.item || statErr != nil || len(after.containers) != len(before.containers) {
				t.Errorf("the kept %s is labelled %v with %d of its %d containers running, its data %v", tc.kind, after.labels, len(after.containers), len(before.containers), statErr)
			}
			// While it is there, its name is taken.
			req, err = e.Services.Recipes.InstallRequest(ctx, recipes.InstallInput{
				Source: recipes.Source{Catalog: "official", Item: tc.item}, Scope: store.ServerScope(), Inputs: r.Tests.Inputs,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.Submit(t, req); !containers.ErrNameClash.Is(err) && !containers.ErrNameTaken.Is(err) {
				t.Errorf("a new install under the kept %s's name wasn't refused for the name: %v", tc.kind, err)
			}
		})
	}
}

// Uninstalling a starter or a stack keeps, with the data, the site itself,
// still serving the app, and a stack's database with its servers and the
// user the site connects as, so the site goes on reaching it; without the
// data, nothing of it is left.
func TestWebSitesUninstall(t *testing.T) {
	for _, tc := range []struct {
		dir   string
		files map[string]string
		keep  bool
	}{
		{dir: "apps/nuxt-starter", files: webNuxtStarter, keep: true},
		{dir: "stacks/nextjs-postgres", files: webCreateNextApp, keep: true},
		{dir: "stacks/nuxt-postgres-valkey", files: webNuxtStarter, keep: false},
	} {
		t.Run(path.Base(tc.dir), func(t *testing.T) {
			ctx := context.Background()
			e, inst, scope, release := webInstallStarter(t, tc.dir, tc.files)
			site := e.builtSite(t, inst, release)
			env := e.siteEnv(t, site)
			r := webRecipeOf(t, tc.dir)
			var in recipes.UninstallInput
			if !tc.keep {
				in.KeepData = &tc.keep
			}
			req, err := e.Services.Recipes.UninstallRequest(ctx, inst.ID, in)
			if err != nil {
				t.Fatal(err)
			}
			e.MustApply(t, req)
			if _, err := e.Store.Get(ctx, inst.ID); !store.ErrNotFound.Is(err) {
				t.Errorf("the installation is still there: %v", err)
			}
			for _, res := range inst.Spec.Resources {
				got, err := e.Store.Get(ctx, res.ID)
				switch {
				case tc.keep && (err != nil || got.Labels["racksail.com/kept-from"] != r.ID):
					t.Errorf("uninstalling with the data didn't keep the %s: %v", res.Name, err)
				case !tc.keep && !store.ErrNotFound.Is(err):
					t.Errorf("uninstalling without the data kept the %s: %v", res.Name, err)
				}
			}
			if !tc.keep {
				return
			}
			kept, err := web.Site.Get(ctx, e.Store, site.ID)
			if err != nil {
				t.Fatal(err)
			}
			if kept.Status.Phase != store.PhaseReady || kept.Status.Release != site.Status.Release {
				t.Errorf("the kept site is %s at %q: %s", kept.Status.Phase, kept.Status.Release, kept.Status.Message)
			}
			// It reaches its database as it did.
			if after := e.siteEnv(t, kept); after["DATABASE_URL"] != env["DATABASE_URL"] {
				t.Errorf("the kept site's DATABASE_URL went from %q to %q", env["DATABASE_URL"], after["DATABASE_URL"])
			}
			domain, _ := r.Tests.Inputs["domain"].(string)
			if status, _, err := e.internet.answer(ctx, domain, "/"); err != nil || status != 200 {
				t.Errorf("the kept site answered %d: %v", status, err)
			}
			// While it is there, its name is taken.
			req, err = e.Services.Recipes.InstallRequest(ctx, recipes.InstallInput{
				Source: recipes.Source{Catalog: "official", Item: r.ID}, Scope: scope, Inputs: r.Tests.Inputs,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.Submit(t, req); !web.ErrNameTaken.Is(err) && !databases.ErrServerTaken.Is(err) {
				t.Errorf("a new install under the kept site's name wasn't refused for the name: %v", err)
			}
		})
	}
}
