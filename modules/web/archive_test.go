package web

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// release makes an app's release: a zip with its files in one folder, as
// downloads of apps usually are, offered at url on the simulated server.
func (e *testEnv) release(t *testing.T, url string, files map[string]string) *ArchiveSource {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, content := range files {
		f, err := w.Create("app/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	e.Machine.SetDownload(url, b.Bytes())
	sum := sha256.Sum256(b.Bytes())
	return &ArchiveSource{URL: url, SHA256: hex.EncodeToString(sum[:]), Size: int64(b.Len()), Strip: 1}
}

// A site that deploys its app's release deploys it as it is made, and
// again whenever its settings name another release, even after a rollback
// held it at an earlier one; undoing that change goes back.
func TestArchiveSiteFollowsItsRelease(t *testing.T) {
	e := newTestEnv(t)
	one := e.release(t, "https://downloads.example.com/app-1.0.zip", map[string]string{"index.html": "<h1>One</h1>"})
	s := e.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackStatic,
		Source: SiteSource{Type: SourceArchive, Archive: one}}, nil)
	if s.Status.Phase != store.PhaseReady || s.Status.Release != "r1" {
		t.Fatalf("the site is %s on %q: %s", s.Status.Phase, s.Status.Release, s.Status.Message)
	}
	if got := e.liveFile(t, "app", "index.html"); got != "<h1>One</h1>" {
		t.Fatalf("the live release has %q", got)
	}
	r := s.Status.Releases[0]
	if r.Source != "archive" || r.Ref != one.SHA256 || r.Message != "app-1.0.zip" {
		t.Errorf("the release says %+v", r)
	}
	if e.exists(path.Join(siteDirOf(e.slug, "app"), downloadsDir, one.SHA256+".zip")) {
		t.Error("the download was kept once unpacked")
	}

	two := e.release(t, "https://downloads.example.com/app-2.0.zip", map[string]string{"index.html": "<h1>Two</h1>"})
	s = e.update(t, s.ID, func(spec *SiteSpec) { spec.Source.Archive = two })
	if s.Status.Release != "r2" || e.liveFile(t, "app", "index.html") != "<h1>Two</h1>" {
		t.Fatalf("a new release of the app didn't go live: %q", s.Status.Release)
	}

	e.act(t, Site.Name(), s.ID, actionRollback, RollbackInput{Release: "r1"})
	e.reconcile(t, s.ID)
	s = e.site(t, s.ID)
	if s.Spec.Release != "r1" || s.Status.Release != "r1" || e.liveFile(t, "app", "index.html") != "<h1>One</h1>" {
		t.Fatalf("after rolling back, %q is live (pinned %q)", s.Status.Release, s.Spec.Release)
	}
	three := e.release(t, "https://downloads.example.com/app-3.0.zip", map[string]string{"index.html": "<h1>Three</h1>"})
	spec := s.Spec
	spec.Source.Archive = three
	upgrade := e.MustApply(t, changeset.Request{Title: "Upgrade app", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Site.Name(), ID: s.ID, Revision: s.Revision, Spec: mustJSON(spec),
	}}})
	s = e.site(t, s.ID)
	if s.Spec.Release != "" || s.Status.Release != "r3" || e.liveFile(t, "app", "index.html") != "<h1>Three</h1>" {
		t.Fatalf("the app's new release didn't go live: %q (held at %q)", s.Status.Release, s.Spec.Release)
	}
	// The change itself says it lets go of the release: its preview shows
	// it, as the module's.
	var after SiteSpec
	if len(upgrade.Changes) == 0 || json.Unmarshal(upgrade.Changes[0].After, &after) != nil || after.Release != "" {
		t.Errorf("the change kept the site at %q", after.Release)
	}

	undo, err := e.Pipeline.Undo(context.Background(), changeset.UndoRequest{Actor: e.Admin, ChangeSet: upgrade.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Queue.Wait(context.Background(), undo.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	s = e.site(t, s.ID)
	if s.Spec.Release != "r1" || s.Status.Release != "r1" || e.liveFile(t, "app", "index.html") != "<h1>One</h1>" {
		t.Fatalf("after undoing the upgrade, %q is live (held at %q)", s.Status.Release, s.Spec.Release)
	}

	// Deploying builds the release again and holds the site at it, as it
	// does for every site.
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	s = e.site(t, s.ID)
	if s.Spec.Release != "r4" || s.Status.Release != "r4" || e.liveFile(t, "app", "index.html") != "<h1>Two</h1>" {
		t.Fatalf("deploying: %q is live (held at %q)", s.Status.Release, s.Spec.Release)
	}
}

// A release that isn't what its checksum says is refused before anything
// is unpacked, and isn't tried again by itself.
func TestArchiveChecksumRefused(t *testing.T) {
	e := newTestEnv(t)
	good := e.release(t, "https://downloads.example.com/app-1.0.zip", map[string]string{"index.html": "<h1>One</h1>"})
	s := e.create(t, SiteSpec{Name: "app", Stack: StackStatic, Source: SiteSource{Type: SourceArchive, Archive: good}}, nil)
	bad := e.release(t, "https://downloads.example.com/app-2.0.zip", map[string]string{"index.html": "<h1>Tampered</h1>"})
	bad.SHA256 = strings.Repeat("0", 64)
	spec := s.Spec
	spec.Source.Archive = bad
	cs, err := e.Submit(t, changeset.Request{Title: "Change app", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Site.Name(), ID: s.ID, Revision: s.Revision, Spec: mustJSON(spec),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "checksum") {
		t.Fatalf("a tampered release: the change set ended %s: %s", cs.State, cs.Error)
	}
	if got := e.liveFile(t, "app", "index.html"); got != "<h1>One</h1>" {
		t.Fatalf("the live release has %q", got)
	}
	s = e.site(t, s.ID)
	if s.Status.Attempted != bad.SHA256 {
		t.Errorf("the attempt wasn't recorded: %q", s.Status.Attempted)
	}
	e.reconcile(t, s.ID)
	s = e.site(t, s.ID)
	if s.Status.Phase != store.PhaseReady || len(s.Status.Releases) != 1 {
		t.Errorf("the next reconcile tried again: %s, %d releases", s.Status.Phase, len(s.Status.Releases))
	}
}

// A release the run never reached, as when the runtime it needs couldn't
// be installed first, is tried by the next reconcile.
func TestArchiveReleaseLeftUntilReached(t *testing.T) {
	e := newTestEnv(t)
	app := e.release(t, "https://downloads.example.com/shop-1.0.zip", map[string]string{"public/index.php": "<?php echo 'shop';"})
	e.Machine.FailNext("packages.install", "php8.4-fpm", errors.New("the mirror didn't answer"))
	spec := SiteSpec{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}, Root: "public",
		Source: SiteSource{Type: SourceArchive, Archive: app}}
	cs, err := e.Submit(t, changeset.Request{Title: "Create shop", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Site.Name(), Scope: e.scope, Spec: modulestest.JSON(t, spec),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "mirror") {
		t.Fatalf("the change set ended %s: %s", cs.State, cs.Error)
	}
	s := e.site(t, cs.Changes[0].ID)
	if s.Status.Attempted != "" || len(s.Status.Releases) != 0 {
		t.Fatalf("a release the run never reached counts as tried: %q, %d releases", s.Status.Attempted, len(s.Status.Releases))
	}
	e.reconcile(t, s.ID)
	s = e.site(t, s.ID)
	if s.Status.Release != "r1" || e.liveFile(t, "shop", "public/index.php") != "<?php echo 'shop';" {
		t.Fatalf("the next reconcile didn't deploy the release: %s on %q: %s", s.Status.Phase, s.Status.Release, s.Status.Message)
	}
}

// A site edited in place starts from its app's release once, and its
// files are its own after that.
func TestDirectSiteFilledOnce(t *testing.T) {
	e := newTestEnv(t)
	one := e.release(t, "https://downloads.example.com/wordpress-1.zip", map[string]string{"index.php": "<?php echo 'one';", "wp-config-sample.php": "<?php"})
	s := e.create(t, SiteSpec{Name: "blog", Stack: StackStatic, Source: SiteSource{Type: SourceDirect, Archive: one}}, nil)
	if !s.Status.Filled || s.Status.Phase != store.PhaseReady {
		t.Fatalf("the site is %s, filled %v: %s", s.Status.Phase, s.Status.Filled, s.Status.Message)
	}
	files := path.Join(siteDirOf(e.slug, "blog"), "files")
	if got := e.file(t, path.Join(files, "index.php")); got != "<?php echo 'one';" {
		t.Fatalf("the files have %q", got)
	}
	if err := e.Machine.Backend().Files.WriteFile(context.Background(), path.Join(files, "index.php"), []byte("<?php echo 'mine';"), 0o644,
		system.Owner{User: e.slug, Group: e.slug}); err != nil {
		t.Fatal(err)
	}
	two := e.release(t, "https://downloads.example.com/wordpress-2.zip", map[string]string{"index.php": "<?php echo 'two';"})
	e.update(t, s.ID, func(spec *SiteSpec) { spec.Source.Archive = two })
	if got := e.file(t, path.Join(files, "index.php")); got != "<?php echo 'mine';" {
		t.Errorf("a site edited in place was overwritten: %q", got)
	}
}

// Releases come from public hosts by name, with a checksum and a size.
func TestArchiveSourceChecked(t *testing.T) {
	ok := ArchiveSource{URL: "https://wordpress.org/wordpress-6.8.3.zip", SHA256: strings.Repeat("a", 64), Size: 1 << 20}
	if err := ok.check(); err != nil {
		t.Fatalf("a release from a public host: %v", err)
	}
	for _, url := range []string{
		"http://wordpress.org/latest.zip", "https://127.0.0.1/app.zip", "https://[::1]/app.zip", "https://localhost/app.zip",
		"https://intranet/app.zip", "https://files.local/app.zip", "https://user:pass@example.com/app.zip", "https://example.com/app.rar",
		"https://localhost./app.zip", "https://files.local./app.zip", "https://intranet./app.zip", "https://[::ffff:127.0.0.1]/app.zip",
	} {
		a := ok
		a.URL = url
		if err := a.check(); err == nil {
			t.Errorf("%s was allowed", url)
		}
	}
	a := ok
	a.SHA256 = "abc"
	if a.check() == nil {
		t.Error("a short checksum was allowed")
	}
	a = ok
	a.URL, a.Format = "https://example.com/download?id=1", "tar.gz"
	if err := a.check(); err != nil {
		t.Errorf("a release whose format is given: %v", err)
	}
}

// A PHP app built as it is made needs PHP and Composer before its build
// runs, though they come in the same change, after the site: the site
// installs them first, and their own reconciles find them in place.
func TestArchiveSiteInstallsItsRuntimeFirst(t *testing.T) {
	e := newTestEnv(t)
	app := e.release(t, "https://downloads.example.com/shop-1.0.zip", map[string]string{
		"composer.json": `{"require":{"php":">=8.2"}}`, "public/index.php": "<?php echo 'shop';",
	})
	e.Machine.ResetCalls()
	s := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"},
		Root: "public", Source: SiteSource{Type: SourceArchive, Archive: app}, Build: BuildSettings{Commands: []string{"composer install --no-dev"}}}, nil)
	if s.Status.Phase != store.PhaseReady || s.Status.Release != "r1" {
		t.Fatalf("the site is %s on %q: %s", s.Status.Phase, s.Status.Release, s.Status.Message)
	}
	installed, built := -1, -1
	for i, c := range e.Machine.Calls() {
		switch {
		case c.Area == "packages" && c.Op == "install" && c.Target == "php8.4-fpm" && installed < 0:
			installed = i
		case c.Area == "exec" && c.Op == "run" && strings.HasSuffix(c.Target, "systemd-run") && built < 0:
			built = i
		}
	}
	if installed < 0 || built < 0 || installed > built {
		t.Fatalf("PHP was installed at call %d and the build ran at %d", installed, built)
	}
	for _, ref := range []string{"php", "composer"} {
		rt := e.runtimeOf(t, ref, map[string]string{"php": "8.4", "composer": "2"}[ref])
		if rt.Status.Phase != store.PhaseReady || !rt.Status.Installed {
			t.Errorf("%s is %s: %s", ref, rt.Status.Phase, rt.Status.Message)
		}
	}
	log := e.file(t, path.Join(siteDirOf(e.slug, "shop"), "logs", "deploy-r1.log"))
	if !strings.Contains(log, "$ composer install --no-dev") {
		t.Errorf("the build's log:\n%s", log)
	}
}
