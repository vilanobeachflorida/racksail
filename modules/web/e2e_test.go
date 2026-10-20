package web

import (
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A static site edited in place gets its directories, its routes on the
// edge and nothing to run.
func TestStaticSiteInPlace(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.com"}}, Stack: StackStatic}, nil)
	if s.Status.Phase != store.PhaseReady {
		t.Fatalf("the site is %s: %s", s.Status.Phase, s.Status.Message)
	}
	dir := siteDirOf(e.slug, "blog")
	for _, d := range []string{"files", "logs", "shared", "tmp"} {
		if !e.exists(path.Join(dir, d)) {
			t.Errorf("%s/%s wasn't made", dir, d)
		}
	}
	routes := e.edge.routesOf(s.ID)
	if len(routes) == 0 {
		t.Fatal("the edge got no routes")
	}
	if !strings.Contains(strings.Join(routes[0].Hosts, " "), "blog.example.com") {
		t.Errorf("the main route serves %v", routes[0].Hosts)
	}
	if len(s.Status.Units) != 0 {
		t.Errorf("a static site runs %v", s.Status.Units)
	}
}

// A Node site deployed from Git builds a release, makes it live, runs
// behind a socket that wakes it, and goes back to the release before.
func TestGitDeployAndRollback(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/shop.git"
	heads := SimulateRepository(url, map[string]SimCommit{"main": {Author: "Ann", Message: "First", Files: map[string]string{
		"package.json": `{"name":"shop","scripts":{"start":"node server.js"},"dependencies":{"express":"^5.0.0"}}`,
		"server.js":    "require('http').createServer((q, r) => r.end('hi')).listen(process.env.PORT)",
	}}})
	s := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackNode,
		Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url}}}, nil)
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	s = e.site(t, s.ID)
	if s.Status.Phase != store.PhaseReady {
		t.Fatalf("the site is %s: %s", s.Status.Phase, s.Status.Message)
	}
	if s.Status.Release == "" || len(s.Status.Releases) != 1 || s.Status.Releases[0].Commit != heads["main"] {
		t.Fatalf("releases: live %q, %+v", s.Status.Release, s.Status.Releases)
	}
	first := s.Status.Release
	if !strings.Contains(e.liveFile(t, "shop", "server.js"), "createServer") {
		t.Errorf("the live release doesn't have the commit's files")
	}
	base := unitBase(e.slug, "shop")
	e.RequireUnit(t, base+".socket", "active")

	SimulatePush(url, "main", SimCommit{Author: "Ann", Message: "Second", Files: map[string]string{
		"package.json": `{"name":"shop","scripts":{"start":"node server.js"}}`,
		"server.js":    "// second\nrequire('http').createServer((q, r) => r.end('hello')).listen(process.env.PORT)",
	}})
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	s = e.site(t, s.ID)
	if s.Status.Release == first || len(s.Status.Releases) != 2 {
		t.Fatalf("after the second deploy: live %q, %+v", s.Status.Release, s.Status.Releases)
	}
	if !strings.Contains(e.liveFile(t, "shop", "server.js"), "// second") {
		t.Errorf("the second release isn't live")
	}

	e.act(t, Site.Name(), s.ID, actionRollback, RollbackInput{})
	s = e.site(t, s.ID)
	if s.Status.Release != first {
		t.Fatalf("after rolling back, %q is live, not %q", s.Status.Release, first)
	}
	if strings.Contains(e.liveFile(t, "shop", "server.js"), "// second") {
		t.Errorf("the first release's files aren't live again")
	}
}
