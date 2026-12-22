package web

import (
	"context"
	"encoding/json"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// readingChecks stands in for security scanning's checks of the releases
// plans build: each is a step that reads a file of the release, which
// fails when the release doesn't hold it, as a check fails a release that
// holds a web shell. The file is index.html until the test names another.
type readingChecks struct {
	*capabilitiestest.ReleaseChecks
	slug string
	file string
}

func newReadingChecks() *readingChecks {
	rc := &readingChecks{ReleaseChecks: capabilitiestest.NewReleaseChecks(), file: "index.html"}
	rc.Steps = func(req capabilities.ReleaseCheckRequest) []agent.Step {
		return []agent.Step{agent.ReadFile.Titled("Check release "+req.Release+" for web shells", agent.ReadFileInput{
			Path: path.Join(system.AccountDir(rc.slug), req.Dir, rc.file),
		})}
	}
	return rc
}

// newCheckedEnv is a panel whose releases are checked by rc.
func newCheckedEnv(t *testing.T, rc *readingChecks) *testEnv {
	t.Helper()
	e := newTestEnvWith(t, testEnvOptions{ReleaseChecks: rc.ReleaseChecks})
	rc.slug = e.slug
	return e
}

// lastCheck is the newest release check web hosting asked for.
func lastCheck(t *testing.T, rc *readingChecks) capabilities.ReleaseCheckRequest {
	t.Helper()
	reqs := rc.Requests()
	if len(reqs) == 0 {
		t.Fatal("no release was checked")
	}
	return reqs[len(reqs)-1]
}

// checkedBeforeFinish reports whether a plan's steps read the release
// right before the step that marks it complete.
func checkedBeforeFinish(steps []agent.Step) bool {
	i := slices.IndexFunc(steps, func(s agent.Step) bool { return s.Op == FinishRelease.Name() })
	return i > 0 && steps[i-1].Op == agent.ReadFile.Name()
}

// A release a deploy builds from Git is read by the release check right
// before it is marked complete, once its files are there, and a check that
// fails keeps it from going live.
func TestReleasesFromGitAreCheckedBeforeTheyGoLive(t *testing.T) {
	rc := newReadingChecks()
	e := newCheckedEnv(t, rc)
	url := "https://git.example.com/acme/app.git"
	SimulateRepository(url, map[string]SimCommit{"main": {Author: "Ann", Message: "First", Files: map[string]string{"index.html": "<h1>One</h1>"}}})
	s := e.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackStatic,
		Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url}}}, nil)
	cs := e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	if !checkedBeforeFinish(cs.Changes[0].Steps) {
		t.Errorf("the deploy doesn't check the release before it is complete: %+v", cs.Changes[0].Steps)
	}
	want := capabilities.ReleaseCheckRequest{Resource: s.ID, Name: "app", Account: e.scope.ID, Dir: "sites/app/releases/r1", Release: "r1"}
	if got := lastCheck(t, rc); got != want {
		t.Errorf("the check asked for %+v, wanted %+v", got, want)
	}
	if s = e.site(t, s.ID); s.Status.Release != "r1" || e.liveFile(t, "app", "index.html") != "<h1>One</h1>" {
		t.Fatalf("the checked release isn't live: %q", s.Status.Release)
	}

	rc.file = "missing.html"
	SimulatePush(url, "main", SimCommit{Author: "Mallory", Message: "Second", Files: map[string]string{"index.html": "<h1>Two</h1>"}})
	cs, err := e.Submit(t, changeset.Request{Title: "Deploy", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Site.Name(), ID: s.ID, Action: actionDeploy, Input: modulestest.JSON(t, DeployInput{}),
	}}})
	if err != nil || cs.State != changeset.StateFailed {
		t.Fatalf("the deploy whose check failed ended %v: %v", cs.State, err)
	}
	s = e.site(t, s.ID)
	if s.Status.Release != "r1" || e.liveFile(t, "app", "index.html") != "<h1>One</h1>" {
		t.Fatalf("after a failed check, %q is live", s.Status.Release)
	}
	if slices.ContainsFunc(s.Status.Releases, func(r Release) bool { return r.ID != "r1" && r.Ready }) {
		t.Errorf("the release whose check failed was marked complete: %+v", s.Status.Releases)
	}

	// Deploying again once the check passes puts the new commit live.
	rc.file = "index.html"
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	if s = e.site(t, s.ID); s.Status.Release == "r1" || !readyRelease(s.Status.Releases, s.Status.Release) || e.liveFile(t, "app", "index.html") != "<h1>Two</h1>" {
		t.Fatalf("deploying again: %q is live", s.Status.Release)
	}
}

// The steps of a build talk to each other over ports the kernel picks, as
// those of Next.js's do, and the kernel picks none of those Racksail gives
// out, which a site may be about to start on.
func TestBuildsAskForAnyFreePort(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/next.git"
	SimulateRepository(url, map[string]SimCommit{"main": {Author: "Ann", Message: "First", Files: map[string]string{"package.json": "{}"}}})
	s := e.create(t, SiteSpec{Name: "next", Stack: StackNode, Runtime: RuntimeRef{Version: "24"}, Processes: []Process{{Name: "web", Command: "node server.js"}},
		Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url}}, Build: BuildSettings{Commands: []string{"npm run build"}}}, nil)
	ctx := context.Background()
	afterBoot := e.file(t, "/etc/sysctl.d/90-racksail-ports.conf")
	for k, want := range system.KeepGivenPorts() {
		if got, err := e.Machine.Backend().Sysctl.Get(ctx, k); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", k, got, err, want)
		}
		if !strings.Contains(afterBoot, k+" = "+want+"\n") {
			t.Errorf("after the next boot, %s isn't %q: %q", k, want, afterBoot)
		}
	}
	if s.Spec.Port < system.FirstGivenPort || portFirst < system.FirstGivenPort || portLast > system.LastGivenPort ||
		previewPortFirst < system.FirstGivenPort || previewPortLast > system.LastGivenPort {
		t.Errorf("the site is on port %d; not every port sites and previews are given is kept for them", s.Spec.Port)
	}
	cs := e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	i := slices.IndexFunc(cs.Changes[0].Steps, func(s agent.Step) bool { return s.Op == Build.Name() })
	if i < 0 {
		t.Fatalf("nothing is built: %+v", cs.Changes[0].Steps)
	}
	var in BuildInput
	if err := json.Unmarshal(modulestest.JSON(t, cs.Changes[0].Steps[i].Input), &in); err != nil {
		t.Fatal(err)
	}
	in.Run.Argv = []string{"/usr/bin/true"}
	args, err := in.Run.systemdRun("racksail-run-x.service")
	if err != nil || !slices.Contains(args, "--property=SocketBindDeny=1-65535") || slices.Contains(args, "--property=SocketBindDeny=any") {
		t.Errorf("a build runs with %q, %v", args, err)
	}
}

// An app's release the reconcile installs or upgrades to is read before it
// goes live too, and one whose check fails isn't tried again by itself.
func TestAppReleasesAreCheckedBeforeTheyGoLive(t *testing.T) {
	rc := newReadingChecks()
	e := newCheckedEnv(t, rc)
	one := e.release(t, "https://downloads.example.com/app-1.0.zip", map[string]string{"index.html": "<h1>One</h1>"})
	s := e.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackStatic,
		Source: SiteSource{Type: SourceArchive, Archive: one}}, nil)
	want := capabilities.ReleaseCheckRequest{Resource: s.ID, Name: "app", Account: e.scope.ID, Dir: "sites/app/releases/r1", Release: "r1"}
	if got := lastCheck(t, rc); got != want {
		t.Errorf("the check asked for %+v, wanted %+v", got, want)
	}
	if s.Status.Release != "r1" {
		t.Fatalf("the checked release isn't live: %q (%s)", s.Status.Release, s.Status.Message)
	}

	rc.file = "missing.html"
	two := e.release(t, "https://downloads.example.com/app-2.0.zip", map[string]string{"index.html": "<h1>Two</h1>"})
	spec := s.Spec
	spec.Source.Archive = two
	cs, err := e.Submit(t, changeset.Request{Title: "Upgrade", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Site.Name(), ID: s.ID, Spec: modulestest.JSON(t, spec),
	}}})
	if err != nil || cs.State != changeset.StateFailed {
		t.Fatalf("the upgrade whose check failed ended %v: %v", cs.State, err)
	}
	e.Settle(t)
	s = e.site(t, s.ID)
	if s.Status.Release != "r1" || e.liveFile(t, "app", "index.html") != "<h1>One</h1>" {
		t.Fatalf("after a failed check, %q is live", s.Status.Release)
	}
	if s.Status.Attempted != two.SHA256 {
		t.Errorf("the refused release would be tried again: attempted %q", s.Status.Attempted)
	}

	// Nothing reconciled the site since, so its status doesn't list what
	// the refused upgrade left, and a deploy once the check passes numbers
	// its release the same: the app's release is built again in place of
	// the unfinished one.
	if slices.ContainsFunc(s.Status.Releases, func(r Release) bool { return r.ID == "r2" }) || s.Spec.Release != "" {
		t.Fatalf("the site knows of the refused release: %q, %+v", s.Spec.Release, s.Status.Releases)
	}
	rc.file = "index.html"
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	if s = e.site(t, s.ID); s.Status.Release != "r2" || e.liveFile(t, "app", "index.html") != "<h1>Two</h1>" {
		t.Fatalf("deploying the upgrade: %q is live (%s)", s.Status.Release, s.Status.Message)
	}
}

// A preview whose release a check refused builds it again with the next
// commit pushed to its branch, in place of what the refused one left,
// whose number the preview's status doesn't list.
func TestRefusedPreviewIsBuiltAgain(t *testing.T) {
	rc := newReadingChecks()
	e := newCheckedEnv(t, rc)
	url := "https://git.example.com/acme/app.git"
	SimulateRepository(url, map[string]SimCommit{
		"main":      {Author: "Ann", Message: "Launch", Files: map[string]string{"index.html": "<h1>App</h1>"}},
		"feature/x": {Author: "Bo", Message: "Try X", Files: map[string]string{"index.html": "<h1>X</h1>"}},
	})
	s := e.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackStatic,
		Source:   SiteSource{Type: SourceGit, Git: GitSource{URL: url, AutoDeploy: true}},
		Previews: PreviewSettings{Enabled: true}}, map[string]string{"source.git.webhookSecret": "s3cret"})

	rc.file = "missing.html"
	first := SimulatePush(url, "feature/x", SimCommit{Author: "Bo", Message: "X again", Files: map[string]string{"index.html": "<h1>X2</h1>"}})
	if res := e.push(t, s.ID, "s3cret", map[string]any{"ref": "refs/heads/feature/x", "after": first}); res.Result != "previewed" {
		t.Fatalf("the push did %q: %s", res.Result, res.Reason)
	}
	p := e.previewOf(t, s.ID, "feature/x")
	if p == nil || p.Status.Release != "" || len(p.Status.Releases) != 0 {
		t.Fatalf("the refused preview: %+v", p)
	}
	refused := lastCheck(t, rc).Release
	left := lastCheck(t, rc).Dir

	// A server can't move a checkout onto a folder that isn't empty, so
	// the folder the refused build left goes first.
	rc.file = "index.html"
	e.Machine.ResetCalls()
	next := SimulatePush(url, "feature/x", SimCommit{Author: "Bo", Message: "X fixed", Files: map[string]string{"index.html": "<h1>X3</h1>"}})
	if res := e.push(t, s.ID, "s3cret", map[string]any{"ref": "refs/heads/feature/x", "after": next}); res.Result != "previewed" {
		t.Fatalf("the next push did %q: %s", res.Result, res.Reason)
	}
	p = e.previewOf(t, s.ID, "feature/x")
	if p.Status.Release != refused || p.Status.Commit != next {
		t.Fatalf("the preview runs %q at %q (%s), wanted %q at %q", p.Status.Release, p.Status.Commit, p.Status.Message, refused, next)
	}
	cleared, moved := -1, -1
	for i, c := range e.Machine.Calls() {
		switch {
		case c.Area == "files" && c.Op == "remove_all" && strings.HasSuffix(c.Target, "/"+left) && cleared < 0:
			cleared = i
		case c.Area == "files" && c.Op == "rename" && strings.HasSuffix(c.Target, " "+path.Join(system.AccountDir(e.slug), left)) && moved < 0:
			moved = i
		}
	}
	if cleared < 0 || moved < cleared {
		t.Errorf("the checkout went onto what the refused build left: cleared at %d, moved at %d", cleared, moved)
	}
}

// What a plan that stopped left of a release is cleared before the release
// is built again; a complete release and the live one never are.
func TestClearReleaseOnlyClearsUnfinishedOnes(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	files := e.Machine.Backend().Files
	site := SiteDir{Account: e.slug, Name: "app"}
	dir := site.Path()
	write := func(name, content string) {
		t.Helper()
		if _, err := agent.EnsureDir.Call(ctx, e.Agent, agent.EnsureDirInput{Path: path.Dir(name), Mode: 0o755, Parents: true}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := files.WriteFile(ctx, name, []byte(content), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	complete := `{"id":"r1","createdAt":"2026-11-30T10:00:00Z"}`
	write(path.Join(dir, "releases", "r1", "index.html"), "live")
	write(path.Join(dir, "releases", "r1", ".racksail-release.json"), complete)
	write(path.Join(dir, "releases", "r2", "x.php"), "left by a refused build")
	write(path.Join(dir, "releases", "r3", "index.html"), "complete")
	write(path.Join(dir, "releases", "r3", ".racksail-release.json"), complete)
	write(path.Join(dir, "releases", "r4", "index.html"), "unfinished, yet live")
	if err := files.Symlink(ctx, "releases/r4", path.Join(dir, "current")); err != nil {
		t.Fatal(err)
	}
	clear := func(release string, check bool) agent.Result {
		t.Helper()
		res, err := ClearRelease.Call(ctx, e.Agent, ClearReleaseInput{Site: site, Release: release}, agent.CallOptions{Check: check})
		if err != nil {
			t.Fatalf("clearing %s: %v", release, err)
		}
		return res
	}
	exists := func(release string) bool {
		_, err := files.Stat(ctx, path.Join(dir, "releases", release))
		return err == nil
	}

	if res := clear("r2", true); !res.Changed || !exists("r2") {
		t.Fatalf("a preview of clearing an unfinished release: %+v, still there %v", res, exists("r2"))
	}
	if res := clear("r2", false); !res.Changed || exists("r2") {
		t.Fatalf("clearing an unfinished release: %+v, still there %v", res, exists("r2"))
	}
	for _, release := range []string{"r1", "r3", "r4", "r5"} {
		if res := clear(release, false); res.Changed {
			t.Errorf("clearing %s changed something: %+v", release, res)
		}
	}
	for _, release := range []string{"r1", "r3", "r4"} {
		if !exists(release) {
			t.Errorf("%s was removed", release)
		}
	}
	if _, err := ClearRelease.Call(ctx, e.Agent, ClearReleaseInput{Site: site, Release: "../r1"}, agent.CallOptions{}); err == nil {
		t.Error("a release outside the site's releases was taken")
	}
}

// A copy of another site's files into a new release, as a staging copy's
// first fill and a push to production make, is read before the release is
// complete, as the site the release is for.
func TestCopiesIntoReleasesAreChecked(t *testing.T) {
	rc := newReadingChecks()
	e := newCheckedEnv(t, rc)
	url := "https://git.example.com/acme/shop.git"
	SimulateRepository(url, map[string]SimCommit{"main": {Author: "Ann", Message: "First", Files: map[string]string{"index.html": "<h1>Shop</h1>"}}})
	prod := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic,
		Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url}}}, nil)
	e.act(t, Site.Name(), prod.ID, actionDeploy, DeployInput{})

	req, err := e.mod.stagingRequest(auth.WithActor(context.Background(), e.Admin), e.Services, &stagingInput{ID: prod.ID})
	if err != nil {
		t.Fatal(err)
	}
	cs := e.MustApply(t, req)
	staging := e.site(t, cs.Changes[len(cs.Changes)-1].ID)
	if got := lastCheck(t, rc); got.Resource != staging.ID || got.Name != staging.Spec.Name || got.Release != staging.Status.Release {
		t.Errorf("the staging copy's fill asked for %+v, and staging is %s on %q", got, staging.ID, staging.Status.Release)
	}

	pushed := e.act(t, Site.Name(), staging.ID, actionPush, PushInput{Files: true})
	if !checkedBeforeFinish(pushed.Changes[0].Steps) {
		t.Errorf("the push doesn't check the release before it is complete: %+v", pushed.Changes[0].Steps)
	}
	live := e.site(t, prod.ID).Status.Release
	want := capabilities.ReleaseCheckRequest{Resource: prod.ID, Name: "shop", Account: e.scope.ID, Dir: "sites/shop/releases/" + live, Release: live}
	if got := lastCheck(t, rc); live == "r1" || got != want {
		t.Errorf("the push asked for %+v, wanted %+v", got, want)
	}

	// A push whose check fails leaves production as it was, and the next
	// one, once the check passes, copies into a release again though the
	// refused push left its folder.
	rc.file = "missing.html"
	cs, err = e.Submit(t, changeset.Request{Title: "Push", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Site.Name(), ID: staging.ID, Action: actionPush, Input: modulestest.JSON(t, PushInput{Files: true}),
	}}})
	if err != nil || cs.State != changeset.StateFailed {
		t.Fatalf("the push whose check failed ended %v: %v", cs.State, err)
	}
	if got := e.site(t, prod.ID).Status.Release; got != live {
		t.Fatalf("after a failed check, production runs %q, wanted %q", got, live)
	}
	rc.file = "index.html"
	e.act(t, Site.Name(), staging.ID, actionPush, PushInput{Files: true})
	if p := e.site(t, prod.ID); p.Status.Release == live || !readyRelease(p.Status.Releases, p.Status.Release) {
		t.Fatalf("pushing again: production runs %q of %+v", p.Status.Release, p.Status.Releases)
	}
}

// A preview's release is served at an address of its own, so it is read
// before it goes live, as the preview.
func TestPreviewReleasesAreChecked(t *testing.T) {
	rc := newReadingChecks()
	e := newCheckedEnv(t, rc)
	url := "https://git.example.com/acme/app.git"
	heads := SimulateRepository(url, map[string]SimCommit{
		"main":      {Author: "Ann", Message: "Launch", Files: map[string]string{"index.html": "<h1>App</h1>"}},
		"feature/x": {Author: "Bo", Message: "Try X", Files: map[string]string{"index.html": "<h1>X</h1>"}},
	})
	s := e.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackStatic,
		Source:   SiteSource{Type: SourceGit, Git: GitSource{URL: url, AutoDeploy: true}},
		Previews: PreviewSettings{Enabled: true}}, map[string]string{"source.git.webhookSecret": "s3cret"})
	if res := e.push(t, s.ID, "s3cret", map[string]any{"ref": "refs/heads/feature/x", "after": heads["feature/x"]}); res.Result != "previewed" {
		t.Fatalf("the push to feature/x did %q: %s", res.Result, res.Reason)
	}
	p := e.previewOf(t, s.ID, "feature/x")
	if p == nil || p.Status.Release == "" {
		t.Fatalf("the preview: %+v", p)
	}
	got := lastCheck(t, rc)
	if got.Resource != p.ID || got.Name != "app (feature/x)" || got.Account != e.scope.ID || got.Release != p.Status.Release ||
		!strings.HasSuffix(got.Dir, "/releases/"+p.Status.Release) {
		t.Errorf("the preview asked for %+v", got)
	}
}

// Web hosting says where a site's files are and what a change of it puts
// live: the release a rollback makes live again, nothing for a rebuild,
// which copies the live release, and the release a deploy replaced.
func TestSiteReleasesSayWhatGoesLive(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	sr := siteReleases{m: e.mod}
	direct := e.create(t, SiteSpec{Name: "notes", Domains: []SiteDomain{{Name: "notes.example.com"}}, Stack: StackStatic}, nil)
	files, ok, err := sr.Files(ctx, e.Store, direct.ID)
	if err != nil || !ok || !files.InPlace || files.Dir != "sites/notes" || files.Live != "sites/notes/files" || files.Account != e.scope.ID {
		t.Fatalf("a site edited in place: %+v, %v, %v", files, ok, err)
	}

	url := "https://git.example.com/acme/app.git"
	SimulateRepository(url, map[string]SimCommit{"main": {Author: "Ann", Message: "First", Files: map[string]string{"index.html": "<h1>One</h1>"}}})
	s := e.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackStatic,
		Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url}}}, nil)
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	deployed := e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	files, ok, err = sr.Files(ctx, e.Store, s.ID)
	if err != nil || !ok || files.InPlace || files.Release != "r2" || files.Live != "sites/app/releases/r2" ||
		len(files.Releases) != 2 || files.Releases[0] != (capabilities.SiteRelease{ID: "r2", Dir: "sites/app/releases/r2", Ready: true}) {
		t.Fatalf("a site with releases: %+v, %v, %v", files, ok, err)
	}
	if _, ok, err := sr.Files(ctx, e.Store, e.scope.ID); ok || err != nil {
		t.Errorf("an account is taken for a site: %v, %v", ok, err)
	}

	went, ok, err := sr.WentLive(ctx, e.Store, &deployed.Changes[0])
	if err != nil || !ok || went != (capabilities.WentLive{Site: s.ID, Previous: "r1"}) {
		t.Errorf("the deploy put live %+v, %v, %v", went, ok, err)
	}

	plan := func(action string, input any) *changeset.ResourceChange {
		t.Helper()
		cs, err := e.Submit(t, changeset.Request{Title: action, DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpAction, Kind: Site.Name(), ID: s.ID, Action: action, Input: modulestest.JSON(t, input),
		}}})
		if err != nil {
			t.Fatal(err)
		}
		return &cs.Changes[0]
	}
	live, err := sr.Live(ctx, e.Store, plan(actionRollback, RollbackInput{Release: "r1"}))
	if err != nil || !reflect.DeepEqual(live, capabilities.LiveChange{Site: s.ID, Files: []capabilities.LiveFiles{{Path: "sites/app/releases/r1", Format: "dir", Release: "r1"}}}) {
		t.Errorf("the rollback puts live %+v, %v", live, err)
	}
	if live, err := sr.Live(ctx, e.Store, plan(actionDeploy, DeployInput{Rebuild: true})); err != nil || len(live.Files) != 0 {
		t.Errorf("the rebuild puts live %+v, %v", live, err)
	}
	if live, err := sr.Live(ctx, e.Store, plan(actionDeploy, DeployInput{})); err != nil || len(live.Files) != 0 || live.Site != s.ID {
		t.Errorf("the deploy from Git puts live %+v before it runs, %v", live, err)
	}

	change := sr.Rollback(s.ID, "r1")
	var in RollbackInput
	if change.Op != changeset.OpAction || change.Kind != Site.Name() || change.ID != s.ID || change.Action != actionRollback ||
		json.Unmarshal(change.Input, &in) != nil || in.Release != "r1" {
		t.Errorf("the rollback asked for is %+v", change)
	}
}

// What a plan's steps bring into a site is read from them before they
// run: the archive an upload unpacks, the folder a copy reads and a ready
// release a switch makes live again. Steps of another account, or that
// read from outside its files, which web hosting refuses itself, and a
// switch to the release that is live already or one that isn't complete
// bring nothing, and a step that can't be read fails, rather than being
// passed over, so what it brings never goes live unread. Formats and paths
// are told as the steps have them, for the check to judge.
func TestLiveFilesOfPlans(t *testing.T) {
	root := system.AccountDir("acme") + "/"
	s := &store.Object[SiteSpec, SiteStatus]{Spec: SiteSpec{Name: "blog"}, Status: SiteStatus{
		Release: "r1", Releases: []Release{{ID: "r1", Ready: true}, {ID: "r2", Ready: true}, {ID: "r3"}},
	}}
	kept := func(release string) capabilities.LiveFiles {
		return capabilities.LiveFiles{Path: "sites/blog/releases/" + release, Format: "dir", Release: release}
	}
	switchTo := func(release string) agent.Step {
		return agent.Step{Op: SwitchRelease.Name(), Input: SwitchInput{Site: SiteDir{Account: "acme", Name: "blog"}, Release: release}}
	}
	var got []capabilities.LiveFiles
	for _, step := range []agent.Step{
		{Op: agent.ExtractArchive.Name(), Input: agent.ExtractArchiveInput{Root: root + "sites/blog", Archive: ".racksail/uploads/u0000000000000001.tar.gz", Format: "tar.gz"}},
		{Op: CopyTree.Name(), Input: CopyTreeInput{Account: "acme", From: root + "sites/shop/current"}},
		switchTo("r2"), switchTo("r1"), switchTo("r3"),
		{Op: CopyTree.Name(), Input: CopyTreeInput{Account: "other", From: system.AccountDir("other") + "/sites/x/files"}},
		{Op: CopyTree.Name(), Input: CopyTreeInput{Account: "acme", From: "/srv/elsewhere"}},
		{Op: agent.ExtractArchive.Name(), Input: agent.ExtractArchiveInput{Root: root + "sites/blog", Archive: ".racksail/uploads/u0000000000000002.tar.zst", Format: "tar.zst"}},
		{Op: CopyTree.Name(), Input: CopyTreeInput{Account: "acme", From: root + "sites/../sites/shop/files"}},
		{Op: agent.EnsureDir.Name(), Input: "anything"},
	} {
		files, ok, err := liveFilesOf(step, "acme", root, s, kept)
		if err != nil {
			t.Fatalf("%s: %v", step.Op, err)
		}
		if ok {
			got = append(got, files)
		}
	}
	want := []capabilities.LiveFiles{
		{Path: "sites/blog/.racksail/uploads/u0000000000000001.tar.gz", Format: "tar.gz"},
		{Path: "sites/shop/current", Format: "dir"},
		kept("r2"),
		{Path: "sites/blog/.racksail/uploads/u0000000000000002.tar.zst", Format: "tar.zst"},
		{Path: "sites/../sites/shop/files", Format: "dir"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the plan brings %+v", got)
	}

	for _, step := range []agent.Step{
		{Op: SwitchRelease.Name(), Input: "r2"},
		{Op: CopyTree.Name(), Input: func() {}},
	} {
		if files, ok, err := liveFilesOf(step, "acme", root, s, kept); err == nil || !strings.Contains(err.Error(), "couldn't be read") {
			t.Errorf("%s of %T: %+v, %v, %v", step.Op, step.Input, files, ok, err)
		}
	}
}
