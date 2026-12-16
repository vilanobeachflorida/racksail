package phpapps

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/databases"
	"github.com/vilanobeachflorida/racksail/modules/marketplace"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// appsDir holds the official catalog's apps.
const appsDir = "../../../catalog/apps"

// app is a recipe the tests install, and what its stand-in releases hold.
type app struct {
	// id is the recipe's directory under catalog/apps.
	id string
	// alsoMoves finds another release the new version moves up too, such
	// as the plugin a WordPress release comes with; its group is the
	// release's version.
	alsoMoves *regexp.Regexp
	// files are the release's files below its top folder: what the health
	// checks ask for and what the app is recognized by.
	files map[string]string
	// routes are what the app's front controller answers, by path, for
	// paths that aren't files; it answers anything else with a 404.
	routes map[string]int
	// keep is a file below the site's shared directory that using the app
	// writes, such as an upload, which upgrading must keep.
	keep string
	// log are commands the deploy log shows, in order: the recipe's build
	// and hooks ran, and in the order it gives them.
	log []string
	// jobs are the site's scheduled jobs, by name: its framework preset's
	// that the recipe keeps, and the recipe's own.
	jobs map[string]job
	// workers are the site's background processes, by name.
	workers []string
	// postgres says the app runs on PostgreSQL as well as MariaDB, so it
	// is installed on both.
	postgres bool
	// signedBy names the key upstream signs the release with, which the
	// recipe has the release checked against; empty when upstream signs
	// none.
	signedBy string
}

// job is when a scheduled job runs, as its timer's calendar event, and
// how long a run may take, as its service's start timeout.
type job struct{ when, timeout string }

// Calendar events of the jobs' schedules.
const (
	everyMinute   = "*-*-* *:*:00"
	every5Minutes = "*-*-* *:00/5:00"
	hourly        = "*-*-* *:00:00"
)

// wordpress are the files of a WordPress release that the checks and the
// framework preset look for.
var wordpress = map[string]string{
	"index.php": "<?php require __DIR__ . '/wp-blog-header.php';", "wp-login.php": "<?php", "wp-blog-header.php": "<?php",
	"wp-config-sample.php": "<?php", "wp-includes/version.php": "<?php $wp_version = 'stand-in';",
	"wp-content/themes/twentytwentyfive/style.css": "/* Theme Name: Twenty Twenty-Five */",
	"wp-content/plugins/akismet/akismet.php":       "<?php",
}

var apps = []app{
	{
		id: "wordpress-site", files: wordpress,
		keep: "wp-content/uploads/2026/11/photo.jpg",
		log: []string{
			"$ wp config create", "$ wp config set DB_NAME", "$ wp config set DB_HOST", "$ wp config set MYSQL_CLIENT_FLAGS",
			"$ wp config set DISALLOW_FILE_EDIT", "$ wp eval --url=https://blog.example.test", "$ wp core update-db",
		},
		jobs: map[string]job{"wp-cron": {every5Minutes, "3600s"}},
	},
	{
		// A new version is a new WordPress release, which moves WooCommerce
		// up too.
		id: "woocommerce-shop", alsoMoves: regexp.MustCompile(`/woocommerce\.([0-9.]+)\.zip`), files: wordpress,
		routes: map[string]int{"/wp-json/wc/store/v1/products": 200},
		keep:   "wp-content/uploads/2026/11/product.jpg",
		log: []string{
			"$ wp config create", "$ wp config set DB_HOST", "$ wp config set MYSQL_CLIENT_FLAGS",
			"$ wp eval --url=https://shop.example.test", "$ wp core update-db",
			"$ wp eval --url=https://shop.example.test", "$ wp plugin verify-checksums woocommerce", "$ wp wc update",
		},
		// Action Scheduler's queue is worked through every minute.
		jobs: map[string]job{"wp-cron": {everyMinute, "3600s"}},
	},
	{
		id: "laravel-app",
		files: map[string]string{
			"artisan": "#!/usr/bin/env php\n<?php", "composer.json": `{"require": {"laravel/framework": "^13.0"}}`,
			"bootstrap/app.php": "<?php", "public/index.php": "<?php", "storage/app/public/.gitignore": "*", "storage/logs/.gitignore": "*",
		},
		routes:   map[string]int{"/up": 200},
		keep:     "storage/app/public/avatar.png",
		log:      []string{"$ php -r", "$ composer install", "$ php artisan storage:link", "$ php artisan migrate --force", "$ php artisan optimize"},
		jobs:     map[string]job{"scheduler": {everyMinute, "3600s"}},
		workers:  []string{"queue"},
		postgres: true,
	},
	{
		id: "symfony",
		// public/index.php stands for what the Flex recipes write.
		files:    map[string]string{"composer.json": `{"require": {"symfony/flex": "^2"}}`, "public/index.php": "<?php"},
		routes:   map[string]int{"/up": 200},
		keep:     "var/log/prod.log",
		log:      []string{"$ php -r", "$ php -r", "$ composer require symfony/console", "$ php bin/console cache:clear"},
		postgres: true,
	},
	{
		id: "drupal",
		files: map[string]string{
			"composer.json": `{"require": {"drupal/core-recommended": "^11.4"}}`, "composer.lock": "{}", "web/index.php": "<?php",
			"web/core/lib/Drupal.php": "<?php", "web/sites/default/default.settings.php": "<?php",
		},
		routes: map[string]int{"/user/login": 200},
		keep:   "web/sites/default/files/styles/photo.jpg",
		log: []string{
			"$ composer require drush/drush", "$ php -r", "$ php -r", "$ php vendor/bin/drush.php updatedb --yes", "$ php vendor/bin/drush.php cache:rebuild",
		},
		jobs:     map[string]job{"cron": {hourly, "3600s"}},
		postgres: true,
	},
	{
		id: "joomla",
		files: map[string]string{
			"index.php": "<?php", "administrator/index.php": "<?php", "administrator/manifests/files/joomla.xml": "<extension/>",
			"installation/joomla.php": "<?php", "cli/joomla.php": "<?php", "images/joomla_black.png": "png",
		},
		keep: "images/banners/photo.jpg",
		log: []string{
			"$ php -r", "$ php -r", "$ rm -rf installation", "$ php cli/joomla.php update:joomla:remove-old-files",
			"$ php cli/joomla.php maintenance:database --fix", "$ php cli/joomla.php cache:clean",
		},
		postgres: true,
	},
	{
		id: "nextcloud",
		files: map[string]string{
			"index.php": "<?php", "status.php": "<?php", "occ": "<?php", "cron.php": "<?php", "version.php": "<?php",
			"config/config.sample.php": "<?php", "config/CAN_INSTALL": "", "apps/files/appinfo/info.xml": "<info/>",
		},
		keep:     "custom_apps/calendar/appinfo/info.xml",
		log:      []string{"$ php -r", "$ php -r", "$ php occ upgrade --no-interaction"},
		jobs:     map[string]job{"cron": {every5Minutes, "3600s"}},
		postgres: true,
		signedBy: "nextcloud",
	},
	{
		id: "magento-open-source",
		files: map[string]string{
			"composer.json": `{"name": "magento/magento2ce", "require": {"magento/magento-composer-installer": "*"}}`, "composer.lock": "{}",
			"bin/magento": "#!/usr/bin/env php\n<?php", "app/etc/di.xml": "<config/>", "pub/index.php": "<?php", "pub/health_check.php": "<?php",
		},
		routes: map[string]int{"/": 200},
		keep:   "pub/media/catalog/product/p/h/photo.jpg",
		log: []string{
			"$ composer install", "$ php -r", "$ php bin/magento setup:upgrade --keep-generated", "$ php bin/magento setup:di:compile",
			"$ php bin/magento setup:static-content:deploy", "$ php bin/magento cache:flush",
		},
		// The index and consumers groups run apart from the rest, and a run
		// may take a day, as a reindex can.
		jobs: map[string]job{"cron": {everyMinute, "86400s"}, "cron-consumers": {everyMinute, "86400s"}, "cron-index": {everyMinute, "86400s"}},
	},
}

// vendorProgram is a program of a Composer package that PHP is asked to run,
// by a command of a recipe or by the code of one.
var vendorProgram = regexp.MustCompile(`(?:\bphp |PHP_BINARY, ")(vendor/bin/[\w.-]+)`)

// TestPHPIsGivenPHP looks through the recipes for programs of Composer
// packages that PHP is asked to run. One without PHP in its name may be a
// shell script, as Drush's drush is, which PHP only prints, and it counts
// that as a success.
func TestPHPIsGivenPHP(t *testing.T) {
	files, err := filepath.Glob("../../../catalog/*/*/recipe.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("found %d recipes: %v", len(files), err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range vendorProgram.FindAllStringSubmatch(string(raw), -1) {
			if !strings.HasSuffix(m[1], ".php") {
				t.Errorf("%s has PHP run %s, which needn't be written in PHP", filepath.Base(filepath.Dir(f)), m[1])
			}
		}
	}
}

// TestApps installs each PHP app of the official catalog with its install
// test's inputs, checks it, upgrades it to a newer release and uninstalls
// it, keeping its data; apps that run on PostgreSQL as well go through it
// again with their database on PostgreSQL. The newer release is the recipe's version with its
// last number one up, wherever the recipe names it, so the test follows
// the recipe through dependency updates.
func TestApps(t *testing.T) {
	for _, a := range apps {
		t.Run(a.id, func(t *testing.T) {
			t.Parallel()
			testApp(t, a, serverID)
		})
		if a.postgres {
			t.Run(a.id+"-on-postgresql", func(t *testing.T) {
				t.Parallel()
				testApp(t, a, postgresID)
			})
		}
	}
}

// testApp installs, upgrades and uninstalls an app with its database on
// server.
func testApp(t *testing.T, a app, server store.ID) {
	ctx := context.Background()
	dir := filepath.Join(appsDir, a.id)
	original, err := os.ReadFile(filepath.Join(dir, "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := recipes.Parse(original)
	if err != nil {
		t.Fatal(err)
	}
	icon, err := os.ReadFile(filepath.Join(dir, r.Icon))
	if err != nil {
		t.Fatal(err)
	}
	next := nextVersion(t, r.Version)
	checkSignatures(t, a, r)
	if got := r.Tests.Inputs["databaseServer"]; got != string(serverID) {
		t.Fatalf("the install test names database server %v, not the tests' %s", got, serverID)
	}
	inputs := maps.Clone(r.Tests.Inputs)
	inputs["databaseServer"] = string(server)
	te := newEnv(t, a)

	// Install.
	te.offer(t, te.standIn(t, string(original)), icon)
	req, err := te.Services.Recipes.InstallRequest(ctx, recipes.InstallInput{
		Source: recipes.Source{Catalog: te.cat, Item: a.id}, Scope: te.scope, Inputs: inputs,
	})
	if err != nil {
		t.Fatal(err)
	}
	cs := te.apply(t, req)
	var instID store.ID
	for _, ch := range cs.Changes {
		if ch.Kind == recipes.InstallationKind.Name() {
			instID = ch.ID
		}
	}
	inst := te.installation(t, instID)
	if inst.Status.Applied != r.Version || len(inst.Status.Health) != len(r.Health) {
		t.Fatalf("the installation is at %q with health %+v", inst.Status.Applied, inst.Status.Health)
	}
	for _, h := range inst.Status.Health {
		if !h.OK {
			t.Errorf("the %s check of %s failed: %s", h.Type, h.Target, h.Message)
		}
	}
	if len(inst.Status.Downloads) != len(r.Downloads) {
		t.Errorf("checked downloads %+v, want %d", inst.Status.Downloads, len(r.Downloads))
	}
	for _, d := range r.Downloads {
		if d.Signature != nil && !slices.ContainsFunc(inst.Status.Downloads, func(v recipes.VerifiedDownload) bool {
			return v.URL == d.URL && v.Signature == d.Signature.Type
		}) {
			t.Errorf("%s wasn't checked against its %s signature: %+v", d.URL, d.Signature.Type, inst.Status.Downloads)
		}
	}
	site := te.site(t, inst)
	if site.Status.Phase != store.PhaseReady || site.Status.Release != "r1" {
		t.Fatalf("the site is %s at %q: %s", site.Status.Phase, site.Status.Release, site.Status.Message)
	}
	// The site's environment names the engine, which the apps' own
	// configuration and installers pick their driver by.
	engine := map[store.ID]string{serverID: capabilities.EngineMariaDB, postgresID: capabilities.EnginePostgreSQL}[server]
	if site.Status.Database == nil || site.Status.Database.Engine != engine {
		t.Errorf("the site reaches its database as %+v, want one on %s", site.Status.Database, engine)
	}
	if got, want := te.liveFile(t, site, "release.txt"), archiveOf(t, r); got != want {
		t.Fatalf("the live release is %q, want %s", got, want)
	}
	te.checkLog(t, site, "r1")
	te.checkUnits(t, site)
	db, user := te.database(t, inst)
	if name := r.Tests.Inputs["databaseName"]; db.Spec.Name != name || user.Spec.Username != name {
		t.Errorf("the database is %s with user %s, want %v", db.Spec.Name, user.Spec.Username, name)
	}
	if db.Spec.Server != server || user.Spec.Server != server || (server == postgresID && db.Spec.Charset != "") {
		t.Errorf("the database is on %s with character set %q, and its user on %s, want %s", db.Spec.Server, db.Spec.Charset, user.Spec.Server, server)
	}
	if db.Status.Phase != store.PhaseReady || user.Status.Phase != store.PhaseReady {
		t.Errorf("the database is %s and its user %s", db.Status.Phase, user.Status.Phase)
	}
	if site.Spec.Database != db.ID || !slices.ContainsFunc(user.Spec.Grants, func(g databases.Grant) bool { return g.Database == db.ID && g.Access == "all" }) {
		t.Errorf("the site uses %s and the user may use %+v", site.Spec.Database, user.Spec.Grants)
	}
	if user.Spec.Password == "" || (len(site.Spec.SecretNames) > 0 && site.Spec.Secrets == "") {
		t.Error("the passwords given weren't kept as secrets")
	}
	raw, _ := json.Marshal(site.Spec)
	for name, v := range r.Tests.Inputs {
		if s, ok := v.(string); ok && strings.Contains(name, "assword") && strings.Contains(string(raw), s) {
			t.Errorf("the site's settings show the %s", name)
		}
	}
	// Someone uses the app, which writes to what its releases share.
	kept := path.Join(siteDir(site.Spec.Name), "shared", a.keep)
	te.write(t, kept, "kept")

	// Upgrade. Upstream files the new version doesn't move stay as they
	// were, byte for byte, as upstream's do.
	newer := strings.ReplaceAll(string(original), r.Version, next)
	var moved []string
	if a.alsoMoves != nil {
		m := a.alsoMoves.FindStringSubmatch(newer)
		if m == nil {
			t.Fatalf("%s pins no release %s finds", a.id, a.alsoMoves)
		}
		to := strings.Replace(m[0], m[1], nextVersion(t, m[1]), 1)
		newer = strings.ReplaceAll(newer, m[0], to)
		moved = append(moved, to)
	}
	nr, err := recipes.Parse([]byte(newer))
	if err != nil {
		t.Fatal(err)
	}
	te.offer(t, te.standIn(t, newer), icon)
	req, err = te.Services.Recipes.UpgradeRequest(ctx, inst.ID, recipes.UpgradeInput{})
	if err != nil {
		t.Fatal(err)
	}
	te.apply(t, req)
	inst = te.installation(t, inst.ID)
	if inst.Spec.Version != next || inst.Status.Applied != next {
		t.Fatalf("after the upgrade the installation is at %s, applied %s", inst.Spec.Version, inst.Status.Applied)
	}
	for _, h := range inst.Status.Health {
		if !h.OK {
			t.Errorf("after the upgrade, the %s check of %s failed: %s", h.Type, h.Target, h.Message)
		}
	}
	upgraded := te.site(t, inst)
	if upgraded.ID != site.ID || upgraded.Status.Release != "r2" || te.liveFile(t, upgraded, "release.txt") != archiveOf(t, nr) {
		t.Fatalf("after the upgrade the site is at %q", upgraded.Status.Release)
	}
	te.checkLog(t, upgraded, "r2")
	te.checkUnits(t, upgraded)
	spec, _ := json.Marshal(upgraded.Spec)
	for _, release := range moved {
		if !strings.Contains(string(spec), release) {
			t.Errorf("after the upgrade the site doesn't pin %s", release)
		}
	}
	// The subvolume the site's files are on is snapshotted, labelled for
	// the version the upgrade leaves.
	label := "recipe_" + strings.NewReplacer("-", "_", ".", "_").Replace(a.id+"_"+r.Version)
	if !slices.ContainsFunc(te.Machine.Calls(), func(c sim.Call) bool {
		source, dest, _ := strings.Cut(c.Target, " ")
		return c.Area == "btrfs" && c.Op == "snapshot" && strings.HasPrefix(siteDir(site.Spec.Name)+"/", strings.TrimSuffix(source, "/")+"/") &&
			strings.Contains(dest, "/"+label+"/")
	}) {
		t.Errorf("the upgrade didn't snapshot the site's files as %s first", label)
	}
	if te.read(kept) != "kept" || te.liveFile(t, upgraded, a.keep) != "kept" {
		t.Errorf("the upgrade lost %s", a.keep)
	}
	if db2, user2 := te.database(t, inst); db2.ID != db.ID || user2.Spec.Password != user.Spec.Password {
		t.Error("the upgrade replaced the database or its user's password")
	}
	if upgraded.Spec.Secrets != site.Spec.Secrets {
		t.Error("the upgrade lost the site's secrets")
	}

	// Uninstall, keeping the data.
	req, err = te.Services.Recipes.UninstallRequest(ctx, inst.ID, recipes.UninstallInput{})
	if err != nil {
		t.Fatal(err)
	}
	te.apply(t, req)
	if _, err := te.Store.Get(ctx, inst.ID); !store.ErrNotFound.Is(err) {
		t.Errorf("the installation is still there: %v", err)
	}
	for _, id := range []store.ID{site.ID, db.ID} {
		res, err := te.Store.Get(ctx, id)
		if err != nil || res.Deleted() || res.Labels["racksail.com/kept-from"] != a.id {
			t.Errorf("%s wasn't kept: %v %+v", id, err, res)
		}
	}
	if te.read(kept) != "kept" {
		t.Errorf("uninstalling removed %s", a.keep)
	}
}

// write writes a file of the account's on the simulated server, making
// the directories it is in, as the site's processes would.
func (te *env) write(t *testing.T, p, content string) {
	t.Helper()
	ctx := context.Background()
	files := te.Machine.Backend().Files
	owner := system.Owner{User: slug, Group: slug}
	var missing []string
	for dir := path.Dir(p); ; dir = path.Dir(dir) {
		if _, err := files.Stat(ctx, dir); err == nil {
			break
		}
		missing = append(missing, dir)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := files.Mkdir(ctx, missing[i], 0o750, owner); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, p, []byte(content), 0o640, owner); err != nil {
		t.Fatal(err)
	}
}

// installation reads an installation.
func (te *env) installation(t *testing.T, id store.ID) *store.Object[recipes.InstallationSpec, recipes.InstallationStatus] {
	t.Helper()
	obj, err := recipes.InstallationKind.Get(context.Background(), te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// created is the ID of the installation's resource of a kind.
func created(t *testing.T, inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus], kind string) store.ID {
	t.Helper()
	for _, res := range inst.Spec.Resources {
		if res.Kind == kind {
			return res.ID
		}
	}
	t.Fatalf("the installation has no %s", kind)
	return ""
}

// site reads the installation's site.
func (te *env) site(t *testing.T, inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus]) *store.Object[web.SiteSpec, web.SiteStatus] {
	t.Helper()
	obj, err := web.Site.Get(context.Background(), te.Store, created(t, inst, web.Site.Name()))
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// database reads the installation's database and its user.
func (te *env) database(t *testing.T, inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus]) (*store.Object[databases.DatabaseSpec, databases.DatabaseStatus], *store.Object[databases.UserSpec, databases.UserStatus]) {
	t.Helper()
	ctx := context.Background()
	db, err := databases.Database.Get(ctx, te.Store, created(t, inst, databases.Database.Name()))
	if err != nil {
		t.Fatal(err)
	}
	user, err := databases.User.Get(ctx, te.Store, created(t, inst, databases.User.Name()))
	if err != nil {
		t.Fatal(err)
	}
	return db, user
}

// liveFile reads a file of a site's live release.
func (te *env) liveFile(t *testing.T, site *store.Object[web.SiteSpec, web.SiteStatus], name string) string {
	t.Helper()
	p, err := te.resolve(path.Join(siteDir(site.Spec.Name), "current", name))
	if err != nil {
		t.Fatal(err)
	}
	return te.read(p)
}

// checkLog checks that a release's deploy ran the app's commands in order.
func (te *env) checkLog(t *testing.T, site *store.Object[web.SiteSpec, web.SiteStatus], release string) {
	t.Helper()
	log := te.read(path.Join(siteDir(site.Spec.Name), "logs", "deploy-"+release+".log"))
	at := 0
	for _, want := range te.app.log {
		i := strings.Index(log[at:], want)
		if i < 0 {
			t.Errorf("the deploy log of %s doesn't run %q after what came before:\n%s", release, want, log)
			return
		}
		at += i + len(want)
	}
}

// checkUnits checks that the timers of the site's scheduled jobs are set
// for when each should run, with the time a run may take, and that its
// workers run, and that it has no other jobs or workers.
func (te *env) checkUnits(t *testing.T, site *store.Object[web.SiteSpec, web.SiteStatus]) {
	t.Helper()
	ctx := context.Background()
	units := te.Machine.Backend().Units
	base := "racksail-site-" + slug + "-" + site.Spec.Name
	timers, err := units.List(ctx, base+"-job-*.timer")
	if err != nil {
		t.Fatal(err)
	}
	var jobs []string
	for _, u := range timers {
		name := strings.TrimSuffix(strings.TrimPrefix(u.Name, base+"-job-"), ".timer")
		jobs = append(jobs, name)
		if u.ActiveState != "active" {
			t.Errorf("the timer of the site's %s job is %s", name, u.ActiveState)
		}
		want, ok := te.app.jobs[name]
		if !ok {
			continue
		}
		timer, _ := units.ReadUnit(ctx, u.Name)
		service, _ := units.ReadUnit(ctx, strings.TrimSuffix(u.Name, ".timer")+".service")
		if !slices.Contains(strings.Split(string(timer), "\n"), "OnCalendar="+want.when) {
			t.Errorf("the site's %s job doesn't run at %s:\n%s", name, want.when, timer)
		}
		if !slices.Contains(strings.Split(string(service), "\n"), "TimeoutStartSec="+want.timeout) {
			t.Errorf("a run of the site's %s job may not take %s:\n%s", name, want.timeout, service)
		}
	}
	if slices.Sort(jobs); !slices.Equal(jobs, slices.Sorted(maps.Keys(te.app.jobs))) {
		t.Errorf("the site's scheduled jobs are %q, want those of %v", jobs, te.app.jobs)
	}
	running, err := units.List(ctx, base+"-worker-*.service")
	if err != nil {
		t.Fatal(err)
	}
	var workers []string
	for _, u := range running {
		name := strings.TrimSuffix(strings.TrimPrefix(u.Name, base+"-worker-"), ".service")
		workers = append(workers, name)
		if u.ActiveState != "active" {
			t.Errorf("the site's %s worker is %s", name, u.ActiveState)
		}
	}
	if slices.Sort(workers); !slices.Equal(workers, te.app.workers) {
		t.Errorf("the site's workers are %q, want %q", workers, te.app.workers)
	}
}

// checkSignatures checks that the release the app's site deploys is
// checked against the signature of the key upstream signs it with, as the
// recipe names it before the stand-ins replace it, and that the panel
// carries that key, which a recipe can only name. Other downloads carry
// no signature the app doesn't expect.
func checkSignatures(t *testing.T, a app, r *recipes.Recipe) {
	t.Helper()
	sites := siteArchives(t, r)
	for _, d := range r.Downloads {
		_, release := sites[d.URL]
		switch {
		case release && a.signedBy != "" && (d.Signature == nil || d.Signature.Type != recipes.SignatureGPG || d.Signature.Key != a.signedBy):
			t.Errorf("%s isn't checked against an OpenPGP signature by the %s key: %+v", d.URL, a.signedBy, d.Signature)
		case d.Signature != nil && (!release || a.signedBy == ""):
			t.Errorf("%s is checked against a signature by %s, which the tests don't expect", d.URL, d.Signature.Key)
		}
	}
	if a.signedBy != "" && !slices.Contains(marketplace.SigningKeys(), a.signedBy) {
		t.Errorf("the panel carries no signing key called %s", a.signedBy)
	}
}

// nextVersion is the version after another, its last number one up, as
// 2.4.10 follows 2.4.9 and 2.4.9-p2 follows 2.4.9-p1.
func nextVersion(t *testing.T, v string) string {
	t.Helper()
	i := len(strings.TrimRightFunc(v, func(r rune) bool { return r >= '0' && r <= '9' }))
	n, err := strconv.Atoi(v[i:])
	if err != nil {
		t.Fatalf("version %s doesn't end in a number", v)
	}
	return v[:i] + strconv.Itoa(n+1)
}

func TestNextVersion(t *testing.T) {
	for v, want := range map[string]string{"7.1.4": "7.1.5", "2.4.9": "2.4.10", "2.4.9-p1": "2.4.9-p2", "7.4.99": "7.4.100", "35.0.9": "35.0.10"} {
		if got := nextVersion(t, v); got != want {
			t.Errorf("after %s comes %s, want %s", v, got, want)
		}
	}
}

// archiveOf is the address of the release a recipe's site deploys.
func archiveOf(t *testing.T, r *recipes.Recipe) string {
	t.Helper()
	for url := range siteArchives(t, r) {
		return url
	}
	t.Fatalf("%s: no site deploys a release", r.ID)
	return ""
}

// TestNewVersionsDeploy holds each recipe's sites to the version: a site
// deploys a new release only when the release its archive names changes,
// so a new version whose site archive stayed the same would deploy
// nothing. The archive's address carries the version, so it changes with
// every new version.
func TestNewVersionsDeploy(t *testing.T) {
	for _, a := range apps {
		data, err := os.ReadFile(filepath.Join(appsDir, a.id, "recipe.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Fatal(err)
		}
		for url := range siteArchives(t, r) {
			if !strings.Contains(path.Base(url), r.Version) {
				t.Errorf("%s: version %s deploys %s, whose address doesn't carry it", a.id, r.Version, url)
			}
		}
	}
}

// TestPinnedDownloads holds each recipe to the downloads it pins: a site
// deploys a release the installation checked first, at the same address,
// checksum and size, and every other upstream file its commands fetch is
// named in its environment, beside its checksum, both as the downloads
// pin it. Dependency updates and the pin tool keep those in step with
// the downloads, which they can't do inside a command.
func TestPinnedDownloads(t *testing.T) {
	for _, a := range apps {
		data, err := os.ReadFile(filepath.Join(appsDir, a.id, "recipe.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Fatal(err)
		}
		sites := siteArchives(t, r)
		if len(sites) == 0 {
			t.Errorf("%s: no site deploys a release", a.id)
		}
		for url, s := range sites {
			if !slices.ContainsFunc(r.Downloads, func(d recipes.Download) bool { return d.URL == url && d.SHA256 == s.SHA256 && d.Size == s.Size }) {
				t.Errorf("%s: the site deploys %s, which the recipe's downloads don't pin as it does", a.id, url)
			}
		}
		for _, res := range r.Resources {
			raw, err := json.Marshal(res.Spec)
			if err != nil {
				t.Fatal(err)
			}
			var spec struct {
				Build struct {
					Commands []string `json:"commands"`
				} `json:"build"`
				Hooks struct {
					Before []string `json:"before"`
					After  []string `json:"after"`
				} `json:"hooks"`
				Schedules []struct {
					Command string `json:"command"`
				} `json:"schedules"`
				Env map[string]string `json:"env"`
			}
			json.Unmarshal(raw, &spec)
			cmds := slices.Concat(spec.Build.Commands, spec.Hooks.Before, spec.Hooks.After)
			for _, j := range spec.Schedules {
				cmds = append(cmds, j.Command)
			}
			for _, cmd := range cmds {
				for _, url := range upstreamURL.FindAllString(cmd, -1) {
					t.Errorf("%s: a command names %s itself, rather than reading it from the site's environment", a.id, url)
				}
			}
			for name, v := range spec.Env {
				for _, url := range upstreamURL.FindAllString(v, -1) {
					i := slices.IndexFunc(r.Downloads, func(d recipes.Download) bool { return d.URL == url })
					switch {
					case i < 0:
						t.Errorf("%s: %s names %s, which the recipe's downloads don't pin", a.id, name, url)
					case !slices.Contains(slices.Collect(maps.Values(spec.Env)), r.Downloads[i].SHA256):
						t.Errorf("%s: %s names %s without its pinned checksum beside it", a.id, name, url)
					}
				}
			}
		}
	}
}

// upstreamURL finds upstream files, which have extensions, apart from the
// site's own address.
var upstreamURL = regexp.MustCompile(`https://[^\s"']+\.(zip|tar\.gz|tgz|tar\.zst|phar)\b`)
