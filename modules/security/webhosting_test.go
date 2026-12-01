package security

import (
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// The module reaches web hosting through capabilities alone: web hosting
// tells it where sites' files are and what changes put live, and takes the
// checks of the releases its plans build from it. The hook points it
// registers on are web hosting's sites' own.
func TestWebHostingAndTheModuleMeetThroughCapabilities(t *testing.T) {
	e := newWebEnv(t)
	if _, err := capabilities.SiteReleases.Get(e.Capabilities); err != nil {
		t.Errorf("web hosting doesn't tell where sites' files are: %v", err)
	}
	if got := e.Capabilities.Providers(capabilities.ReleaseChecks.Name()); !slices.Equal(got, []string{"security"}) {
		t.Errorf("the checks of releases are provided by %v", got)
	}
	if web.Site.Name() != siteKind {
		t.Errorf("the module checks changes of %s, and web hosting's sites are %s", siteKind, web.Site.Name())
	}
	actions := map[string]bool{}
	for _, a := range web.Site.Info().Actions {
		actions[a.Name] = true
	}
	for _, action := range []string{actionDeploy, actionPush, actionRefresh, actionRollback} {
		if !actions[action] {
			t.Errorf("web hosting's sites have no %s action", action)
		}
	}
}

// paramOf reads a parameter of the error of def within err, as the hook
// that refused a change wraps it.
func paramOf(err error, def *i18n.Def, name string) string {
	for err != nil {
		var e *i18n.Error
		if !errors.As(err, &e) {
			return ""
		}
		if e.Code == def.Code {
			s, _ := e.Params[name].(string)
			return s
		}
		err = e.Unwrap()
	}
	return ""
}

// The release the check reads before a change of a site's settings is the
// one web hosting itself then makes live, whichever way it picks it: the
// newest release built from the app's release the settings name, the one
// they hold the site at, or none when the change builds a new release or
// leaves the live one where it is. Each change is first previewed with a
// shell in every release kept on the server that isn't live, which the
// check refuses naming the release it read, and then made with them gone.
func TestTheCheckReadsWhatWebHostingMakesLive(t *testing.T) {
	e := newWebEnv(t)
	v1 := e.appRelease(t, "blog-1.0", map[string]string{"index.php": "<?php echo 'one';"})
	v2 := e.appRelease(t, "blog-2.0", map[string]string{"index.php": "<?php echo 'two';"})
	v3 := e.appRelease(t, "blog-3.0", map[string]string{"index.php": "<?php echo 'three';"})
	blog := e.site(t, "blog", web.SiteSource{Type: web.SourceArchive, Archive: v1}, nil)
	r1 := e.siteObj(t, blog).Status.Release
	if _, err := e.act(t, blog, "deploy", web.DeployInput{}); err != nil {
		t.Fatal(err)
	}
	s := e.siteObj(t, blog)
	r2 := s.Status.Release
	if r1 == "" || r2 == r1 || s.Spec.Release != r2 {
		t.Fatalf("live %q then %q, held at %q", r1, r2, s.Spec.Release)
	}

	files := e.Machine.Backend().Files
	change := func(what string, edit func(*web.SiteSpec)) (read, live string) {
		t.Helper()
		s := e.siteObj(t, blog)
		spec := s.Spec
		edit(&spec)
		req := changeset.Request{Title: what, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: web.Site.Name(), ID: blog, Spec: mustJSON(spec)}}}
		var shells []string
		for _, r := range s.Status.Releases {
			if r.Ready && r.ID != s.Status.Release {
				p := path.Join(system.AccountDir(e.slug), "sites", "blog", "releases", r.ID, "x.php")
				e.write(t, p, []byte(evalShell))
				shells = append(shells, p)
			}
		}
		req.DryRun = true
		_, err := e.Submit(t, req)
		if err != nil && !ErrWebShell.Is(err) {
			t.Fatalf("%s: %v", what, err)
		}
		if err != nil {
			file := paramOf(err, ErrWebShell, "file")
			rest, ok := strings.CutPrefix(file, "sites/blog/releases/")
			if read, _, _ = strings.Cut(rest, "/"); !ok || read == "" {
				t.Fatalf("%s: refused for %q", what, file)
			}
		}
		for _, p := range shells {
			if err := files.Remove(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
		req.DryRun = false
		e.MustApply(t, req)
		return read, e.siteObj(t, blog).Status.Release
	}
	expect := func(what, read, live, wantRead, wantLive string) {
		t.Helper()
		if read != wantRead || live != wantLive {
			t.Errorf("%s: the check read %q and %q went live, wanted %q and %q", what, read, live, wantRead, wantLive)
		}
	}

	// A new release of the app lets go of the release the deploy held the
	// site at, and is built and made live by the change itself.
	read, r3 := change("upgrade", func(s *web.SiteSpec) { s.Source.Archive = v2 })
	if read != "" || r3 == r1 || r3 == r2 || r3 == "" {
		t.Fatalf("upgrade: the check read %q and %q went live", read, r3)
	}
	read, live := change("back to the first release of the app", func(s *web.SiteSpec) { s.Source.Archive = v1 })
	expect("back to the first release of the app", read, live, r2, r2)
	read, live = change("hold", func(s *web.SiteSpec) { s.Release = r1 })
	expect("hold", read, live, r1, r1)
	read, live = change("let go", func(s *web.SiteSpec) { s.Release = "" })
	expect("let go", read, live, r2, r2)
	// A release of the app the site had before keeps it where the
	// settings hold it.
	read, live = change("upgrade while held", func(s *web.SiteSpec) { s.Source.Archive, s.Release = v2, r1 })
	expect("upgrade while held", read, live, r1, r1)
	read, live = change("let go on the upgrade", func(s *web.SiteSpec) { s.Release = "" })
	expect("let go on the upgrade", read, live, r3, r3)
	read, live = change("hold where it is", func(s *web.SiteSpec) { s.Release = r3 })
	expect("hold where it is", read, live, "", r3)
	// One it never had lets go of the release the settings name, kept or
	// not, and builds a new one.
	read, r4 := change("upgrade naming a kept release", func(s *web.SiteSpec) { s.Source.Archive, s.Release = v3, r1 })
	if read != "" || r4 == "" || r4 == r1 || r4 == r3 {
		t.Fatalf("upgrade naming a kept release: the check read %q and %q went live", read, r4)
	}
}

// A site's findings are those in the folder web hosting keeps the site's
// files in, which the server works out from the site rather than each
// screen: another site's, another account's, or those of what isn't a
// site aren't among them, and a folder narrows them further.
func TestFindingsOfASite(t *testing.T) {
	e := newWebEnv(t)
	blog := e.site(t, "blog", web.SiteSource{Type: web.SourceUpload}, nil)
	shop := e.site(t, "shop", web.SiteSource{Type: web.SourceUpload}, nil)
	if got, want := e.siteObj(t, blog).Status.Dir, path.Join(system.AccountDir(e.slug), "sites", "blog"); got != want {
		t.Fatalf("web hosting keeps the site's files in %s, and the test looks in %s", got, want)
	}
	other := e.Account(t)
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for _, f := range []Finding{
		{Scope: e.scope, Path: "sites/blog/x.php"}, {Scope: e.scope, Path: "sites/blog/wp/y.php"},
		{Scope: e.scope, Path: "sites/blog2/x.php"}, {Scope: e.scope, Path: "sites/shop/x.php"}, {Scope: other, Path: "sites/blog/x.php"},
	} {
		f.Account, f.Engine, f.Rule, f.Title, f.Severity, f.State = f.Scope.ID, "rules", "php.eval.request", "Runs PHP code a request sends", SeverityHigh, StateOpen
		f.FirstSeen, f.LastSeen = at, at
		f.ID = f.key()
		if err := e.m.putFinding(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	api := apiAs(t, e.Env, e.m, e.Admin)
	for query, want := range map[string][]string{
		"site=" + string(blog):                                  {"sites/blog/wp/y.php", "sites/blog/x.php"},
		"site=" + string(shop):                                  {"sites/shop/x.php"},
		"site=" + string(blog) + "&folder=sites/blog/wp":        {"sites/blog/wp/y.php"},
		"site=" + string(blog) + "&folder=sites":                {"sites/blog/wp/y.php", "sites/blog/x.php"},
		"site=" + string(blog) + "&folder=sites/shop":           nil,
		"site=" + string(blog) + "&account=" + string(other.ID): nil,
		"site=" + string(e.scope.ID):                            nil,
	} {
		resp := api.Get("/api/v1/security/findings?" + query)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", query, resp.Code, resp.Body)
		}
		var got []string
		for _, f := range decodeBody[FindingList](t, resp.Body.Bytes()).Items {
			if f.Account != e.scope.ID {
				t.Errorf("%s listed %s of another account", query, f.Path)
			}
			got = append(got, f.Path)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s = %v, wanted %v", query, got, want)
		}
	}
}

// What web hosting says a change puts live is read as the check reads it,
// and files the check can't read fail it, saying why, rather than being
// passed over, so they never go live unread: an archive in a format the
// check doesn't read, and a path that isn't a clean one within the
// account's files.
func TestTargetsFailClosed(t *testing.T) {
	targets, err := targetsOf("acme", "blog", capabilities.LiveChange{Site: "site_1", Files: []capabilities.LiveFiles{
		{Path: "sites/blog/.racksail/uploads/u0000000000000001.tar.gz", Format: "tar.gz"},
		{Path: "sites/shop/current", Format: "dir"},
		{Path: "sites/blog/releases/r2", Format: "dir", Release: "r2"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []releaseTarget{
		{input: ScanReleaseInput{Account: "acme", Path: "sites/blog/.racksail/uploads/u0000000000000001.tar.gz", Format: "tar.gz"}, archive: true},
		{input: ScanReleaseInput{Account: "acme", Path: "sites/shop/current", Format: "dir"}},
		{input: ScanReleaseInput{Account: "acme", Path: "sites/blog/releases/r2", Format: "dir"}, kept: "r2"},
	}
	if !slices.Equal(targets, want) {
		t.Errorf("targets = %+v", targets)
	}
	if targets, err := targetsOf("acme", "blog", capabilities.LiveChange{}); err != nil || len(targets) != 0 {
		t.Errorf("a change that puts nothing live: %+v, %v", targets, err)
	}

	for _, c := range []struct {
		files capabilities.LiveFiles
		def   *i18n.Def
	}{
		{capabilities.LiveFiles{Path: "sites/blog/.racksail/uploads/u0000000000000002.tar.zst", Format: "tar.zst"}, ErrUnreadFormat},
		{capabilities.LiveFiles{Path: "sites/../sites/shop/files", Format: "dir"}, ErrUncheckable},
		{capabilities.LiveFiles{Path: "/srv/elsewhere", Format: "dir"}, ErrUncheckable},
		{capabilities.LiveFiles{Path: "sites/blog/files"}, ErrUncheckable},
	} {
		targets, err := targetsOf("acme", "blog", capabilities.LiveChange{Files: []capabilities.LiveFiles{c.files}})
		if !c.def.Is(err) {
			t.Errorf("%+v: %+v, %v", c.files, targets, err)
		}
		// What is shown says nothing but what it names: the cause stays in
		// the logs.
		if e := i18n.From(err); e != nil && strings.Contains(e.Message, c.files.Path) {
			t.Errorf("%+v: the refusal shows %q", c.files, e.Message)
		}
	}
	_, err = targetsOf("acme", "blog", capabilities.LiveChange{Files: []capabilities.LiveFiles{{Path: "a.tar.zst", Format: "tar.zst"}}})
	if e := i18n.From(err); e == nil || e.Params["format"] != "tar.zst" || e.Params["site"] != "blog" {
		t.Errorf("the refusal of a tar.zst archive says %+v", e)
	}
}
