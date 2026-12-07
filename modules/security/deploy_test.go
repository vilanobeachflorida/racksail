package security

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// webEnv is a panel with web hosting itself, the module, and stand-ins for
// the rest, with an account set up on the server.
type webEnv struct {
	*modulestest.Env
	m     *Module
	scope store.Scope
	slug  string
}

func newWebEnv(t *testing.T) *webEnv {
	t.Helper()
	e := newWebEnvOff(t)
	e.TurnOn(t, "security")
	return e
}

// newWebEnvOff is newWebEnv with the module still off.
func newWebEnvOff(t *testing.T) *webEnv {
	t.Helper()
	m := New()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())),
		modulestest.StandIn("databases", capabilities.Databases.Provide(capabilitiestest.NewDatabases())),
		modulestest.StandIn("hosting", capabilities.Plans.Provide(capabilitiestest.NewPlans())),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(capabilitiestest.NewSnapshots())),
		modulestest.StandIn("files", capabilities.Files.Provide(capabilitiestest.NewFiles())),
		web.New(), m)
	for _, id := range []string{"network", "web", "databases", "hosting", "backups", "files"} {
		e.TurnOn(t, id)
	}
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := account.Steps(acct.Spec, system.AccountUIDMin+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	return &webEnv{Env: e, m: m, scope: scope, slug: acct.Spec.Slug}
}

// site makes a static site of the account.
func (e *webEnv) site(t *testing.T, name string, source web.SiteSource, staging *web.StagingLink) store.ID {
	t.Helper()
	id := store.NewID("site")
	e.MustApply(t, changeset.Request{Title: "Add " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: web.Site.Name(), ID: id, Scope: e.scope,
		Spec: mustJSON(web.SiteSpec{Name: name, Domains: []web.SiteDomain{{Name: name + ".example.com"}}, Stack: web.StackStatic, Source: source, Staging: staging}),
	}}})
	return id
}

func (e *webEnv) siteObj(t *testing.T, id store.ID) *store.Object[web.SiteSpec, web.SiteStatus] {
	t.Helper()
	s, err := web.Site.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// act takes an action on a site, returning the change set or why it was
// refused.
func (e *webEnv) act(t *testing.T, id store.ID, action string, input any) (*changeset.ChangeSet, error) {
	t.Helper()
	cs, err := e.Submit(t, changeset.Request{Title: action, Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: web.Site.Name(), ID: id, Action: action, Input: mustJSON(input),
	}}})
	if err == nil && cs.State != changeset.StateApplied {
		t.Fatalf("%s ended %s: %s", action, cs.State, cs.Error)
	}
	e.Settle(t)
	return cs, err
}

// write puts a file on the simulated server, making its folders.
func (e *webEnv) write(t *testing.T, p string, content []byte) {
	t.Helper()
	files := e.Machine.Backend().Files
	owner := system.Owner{User: e.slug, Group: e.slug}
	dir := system.AccountDir(e.slug)
	rel := strings.TrimPrefix(strings.TrimPrefix(path.Dir(p), dir), "/")
	for _, part := range strings.Split(rel, "/") {
		dir = path.Join(dir, part)
		_ = files.Mkdir(ctx, dir, 0o755, owner)
	}
	if err := files.WriteFile(ctx, p, content, 0o644, owner); err != nil {
		t.Fatal(err)
	}
}

// awaitJob waits for a job the module starts from an observe hook, which
// runs once the change set's own job is done, and for what it starts.
func (e *webEnv) awaitJob(t *testing.T, typ, title string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		list, _, err := e.Queue.List(ctx, jobs.Filter{Type: typ, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range list {
			if j.Title == title && (j.State == jobs.StateSucceeded || j.State == jobs.StateFailed) {
				e.Settle(t)
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %s job %q finished", typ, title)
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(content))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func tarGzOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(content))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// upload puts an archive where web hosting's uploads wait for a deploy, a
// tar.gz archive when its name says so and a zip archive otherwise.
func (e *webEnv) upload(t *testing.T, site, name string, files map[string]string) {
	t.Helper()
	data := zipOf(t, files)
	if strings.HasSuffix(name, ".tar.gz") {
		data = tarGzOf(t, files)
	}
	e.write(t, path.Join(system.AccountDir(e.slug), "sites", site, ".racksail", "uploads", name), data)
}

func (e *webEnv) findings(t *testing.T) []Finding {
	t.Helper()
	rows, err := e.m.records().list(ctx, recordQuery{Kind: recFinding, All: true})
	if err != nil {
		t.Fatal(err)
	}
	return decodeRows[Finding](rows)
}

const evalShell = "<?php @eval($_POST['x']);"

// A deploy of an upload holding a web shell is refused through the change
// pipeline itself, with a finding of the file inside the archive; a clean
// upload goes live; and once the finding is marked as safe, the same
// contents deploy.
func TestDeployOfUploadIsChecked(t *testing.T) {
	e := newWebEnv(t)
	blog := e.site(t, "blog", web.SiteSource{Type: web.SourceUpload}, nil)

	e.upload(t, "blog", "u0000000000000001.zip", map[string]string{"index.php": "<?php echo 'hello';", "x.php": evalShell})
	if _, err := e.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000001.zip"}); !ErrWebShell.Is(err) {
		t.Fatalf("the deploy of a shell = %v", err)
	}
	if s := e.siteObj(t, blog); s.Status.Release != "" {
		t.Fatalf("release %s went live", s.Status.Release)
	}
	found := e.findings(t)
	if len(found) != 1 || found[0].Entry != "x.php" || found[0].Path != "sites/blog/.racksail/uploads/u0000000000000001.zip" || found[0].State != StateOpen {
		t.Fatalf("findings = %+v", found)
	}

	// A dry run says no too, but records nothing more.
	if _, err := e.Submit(t, changeset.Request{Title: "Preview", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: web.Site.Name(), ID: blog, Action: "deploy", Input: mustJSON(web.DeployInput{Upload: "u0000000000000001.zip"}),
	}}}); !ErrWebShell.Is(err) {
		t.Fatalf("the preview of the deploy = %v", err)
	}
	if refused := e.refusals(t); len(refused) != 1 {
		t.Fatalf("refusals after the preview = %+v", refused)
	}
	e.upload(t, "blog", "u0000000000000004.zip", map[string]string{"y.php": evalShell})
	if _, err := e.Submit(t, changeset.Request{Title: "Preview", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: web.Site.Name(), ID: blog, Action: "deploy", Input: mustJSON(web.DeployInput{Upload: "u0000000000000004.zip"}),
	}}}); !ErrWebShell.Is(err) {
		t.Fatalf("the preview of another deploy = %v", err)
	}
	if got := e.findings(t); len(got) != 1 || len(e.refusals(t)) != 1 {
		t.Fatalf("a preview recorded findings %+v and refusals %+v", got, e.refusals(t))
	}

	e.upload(t, "blog", "u0000000000000002.zip", map[string]string{"index.php": "<?php echo 'hello';"})
	if _, err := e.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000002.zip"}); err != nil {
		t.Fatalf("the clean deploy = %v", err)
	}
	if s := e.siteObj(t, blog); s.Status.Release == "" {
		t.Fatalf("the clean release isn't live: %s", s.Status.Message)
	}

	// Marked as safe, the same file goes live in another archive too.
	f := found[0]
	f.State, f.By = StateIgnored, "admin"
	if err := e.m.putFinding(ctx, f); err != nil {
		t.Fatal(err)
	}
	e.upload(t, "blog", "u0000000000000003.zip", map[string]string{"admin/x.php": evalShell})
	if _, err := e.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000003.zip"}); err != nil {
		t.Fatalf("the deploy of what was marked as safe = %v", err)
	}
}

// A deploy that copies another site's files reads them through that
// site's current link, and a push from staging reads staging's files: a
// shell in either is refused.
func TestCopiesFromOtherSitesAreChecked(t *testing.T) {
	e := newWebEnv(t)
	shop := e.site(t, "shop", web.SiteSource{Type: web.SourceUpload}, nil)
	e.upload(t, "shop", "u0000000000000001.zip", map[string]string{"index.php": "<?php echo 'shop';"})
	if _, err := e.act(t, shop, "deploy", web.DeployInput{Upload: "u0000000000000001.zip"}); err != nil {
		t.Fatal(err)
	}
	live := e.siteObj(t, shop).Status.Release
	if live == "" {
		t.Fatal("the shop has no live release")
	}
	// Something drops a shell into the shop's live files.
	e.write(t, path.Join(system.AccountDir(e.slug), "sites", "shop", "releases", live, "up.php"), []byte(evalShell))

	blog := e.site(t, "blog", web.SiteSource{Type: web.SourceUpload}, nil)
	if _, err := e.act(t, blog, "deploy", web.DeployInput{From: shop}); !ErrWebShell.Is(err) {
		t.Fatalf("the copy of the shop = %v", err)
	}
	found := e.findings(t)
	if len(found) != 1 || found[0].Path != path.Join("sites", "shop", "releases", live, "up.php") {
		t.Fatalf("findings = %+v", found)
	}

	// Staging edited in place, pushed to production.
	prod := e.site(t, "store", web.SiteSource{Type: web.SourceDirect}, nil)
	staging := e.site(t, "store-staging", web.SiteSource{Type: web.SourceDirect}, &web.StagingLink{Of: prod})
	e.write(t, path.Join(system.AccountDir(e.slug), "sites", "store-staging", "files", "index.php"), []byte("<?php echo 'store';"))
	if _, err := e.act(t, staging, "push", web.PushInput{Files: true}); err != nil {
		t.Fatalf("the clean push = %v", err)
	}
	e.write(t, path.Join(system.AccountDir(e.slug), "sites", "store-staging", "files", "wp-content", "cache.php"), []byte(evalShell))
	if _, err := e.act(t, staging, "push", web.PushInput{Files: true}); !ErrWebShell.Is(err) {
		t.Fatalf("the push of a shell = %v", err)
	}
	if _, err := e.Machine.Backend().Files.Stat(ctx, path.Join(system.AccountDir(e.slug), "sites", "store", "files", "wp-content", "cache.php")); err == nil {
		t.Error("the shell reached production")
	}
}

// A release fetched from Git is read before it is marked complete: one
// holding a shell stops its deploy there, so it never goes live, and once
// the deploy fails the module takes what the check found, keeps a finding
// and says which release was refused. Once the finding is marked as safe,
// the commit deploys.
func TestGitReleaseWithShellNeverGoesLive(t *testing.T) {
	e := newWebEnv(t)
	url := "https://git.example.com/acme/blog.git"
	web.SimulateRepository(url, map[string]web.SimCommit{"main": {Author: "Ann", Message: "First", Files: map[string]string{"index.php": "<?php echo 'one';"}}})
	blog := e.site(t, "blog", web.SiteSource{Type: web.SourceGit, Git: web.GitSource{URL: url}}, nil)
	if _, err := e.act(t, blog, "deploy", web.DeployInput{}); err != nil {
		t.Fatal(err)
	}
	first := e.siteObj(t, blog).Status.Release
	if first == "" {
		t.Fatal("the first release isn't live")
	}
	e.awaitObserved(t, blog, first)
	if n := e.releaseJobs(t, first); n != 0 {
		t.Errorf("the release read before it went live was read %d times once live", n)
	}

	web.SimulatePush(url, "main", web.SimCommit{Author: "Mallory", Message: "Second", Files: map[string]string{"index.php": "<?php echo 'two';", "x.php": evalShell}})
	why := e.fails(t, changeset.Request{Title: "Deploy", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: web.Site.Name(), ID: blog, Action: "deploy", Input: mustJSON(web.DeployInput{}),
	}}})
	if !strings.Contains(why, "x.php") {
		t.Errorf("the refusal says %q", why)
	}
	s := e.siteObj(t, blog)
	if s.Status.Release != first {
		t.Fatalf("live %q (wanted %q), releases %+v", s.Status.Release, first, s.Status.Releases)
	}
	// What the check found is taken as soon as the deploy fails, not at
	// the module's next minute.
	f := e.awaitFinding(t, "x.php")
	if f.State != StateOpen || f.Path != path.Join("sites", "blog", "releases", "r2", "x.php") || f.By != "deploy check" {
		t.Fatalf("the finding = %+v", f)
	}
	refused := e.refusals(t)
	if len(refused) != 1 || refused[0].Release != "r2" || refused[0].RolledBack || refused[0].Live || refused[0].Finding != f.ID {
		t.Errorf("refusals = %+v", refused)
	}

	f.State, f.By = StateIgnored, "admin"
	if err := e.m.putFinding(ctx, f); err != nil {
		t.Fatal(err)
	}
	if _, err := e.act(t, blog, "deploy", web.DeployInput{}); err != nil {
		t.Fatalf("the deploy once marked as safe = %v", err)
	}
	if s = e.siteObj(t, blog); s.Status.Release == first || s.Status.Release == "" {
		t.Fatalf("the commit marked as safe isn't live: %q", s.Status.Release)
	}
	if got := len(e.refusals(t)); got != 1 {
		t.Errorf("%d refusals once marked as safe", got)
	}
}
