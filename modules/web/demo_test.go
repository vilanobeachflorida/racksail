package web

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// racksail dev's demo repository deploys its main branch, then its next
// branch once the site is told to, and goes back to main's release.
func TestDemoRepositoryDeploys(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "demo", Domains: []SiteDomain{{Name: "demo.example.com"}}, Stack: StackStatic,
		Source: SiteSource{Type: SourceGit, Git: GitSource{URL: DemoRepository}}}, nil)
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	s = e.site(t, s.ID)
	if s.Status.Phase != store.PhaseReady || len(s.Status.Releases) != 1 {
		t.Fatalf("the site is %s (%s) with releases %+v", s.Status.Phase, s.Status.Message, s.Status.Releases)
	}
	first := s.Status.Release
	if page := e.liveFile(t, "demo", "index.html"); !strings.Contains(page, "from the main branch") {
		t.Errorf("main's page isn't live: %q", page)
	}

	e.update(t, s.ID, func(spec *SiteSpec) { spec.Source.Git.Branch = "next" })
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	s = e.site(t, s.ID)
	if s.Status.Release == first || len(s.Status.Releases) != 2 {
		t.Fatalf("after deploying next: live %q, %+v", s.Status.Release, s.Status.Releases)
	}
	if page := e.liveFile(t, "demo", "index.html"); !strings.Contains(page, "from the next branch") {
		t.Errorf("next's page isn't live: %q", page)
	}

	e.act(t, Site.Name(), s.ID, actionRollback, RollbackInput{})
	if s = e.site(t, s.ID); s.Status.Release != first {
		t.Fatalf("after rolling back, %q is live, not %q", s.Status.Release, first)
	}
	if page := e.liveFile(t, "demo", "index.html"); !strings.Contains(page, "from the main branch") {
		t.Errorf("main's page isn't live again: %q", page)
	}
}
