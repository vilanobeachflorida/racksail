package web

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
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

// A push of a staging copy's files makes them production's live release,
// which production keeps when it is reconciled again and leaves when the
// push is undone, as a staging copy keeps production's files after a
// refresh.
func TestDemoRepositoryStagesAndPushes(t *testing.T) {
	e := newTestEnv(t)
	prod := e.create(t, SiteSpec{Name: "demo", Domains: []SiteDomain{{Name: "demo.example.com"}}, Stack: StackStatic,
		Source: SiteSource{Type: SourceGit, Git: GitSource{URL: DemoRepository}}}, nil)
	e.act(t, Site.Name(), prod.ID, actionDeploy, DeployInput{})
	before := e.site(t, prod.ID).Status.Release

	req, err := e.mod.stagingRequest(auth.WithActor(context.Background(), e.Admin), e.Services, &stagingInput{ID: prod.ID})
	if err != nil {
		t.Fatal(err)
	}
	cs := e.MustApply(t, req)
	staging := e.site(t, cs.Changes[len(cs.Changes)-1].ID)
	e.act(t, Site.Name(), staging.ID, actionDeploy, DeployInput{Ref: "next"})
	if page := e.liveFile(t, "demo-staging", "index.html"); !strings.Contains(page, "from the next branch") {
		t.Fatalf("staging didn't deploy next: %q", page)
	}

	pushed := e.act(t, Site.Name(), staging.ID, actionPush, PushInput{Files: true})
	e.reconcile(t, prod.ID)
	prod = e.site(t, prod.ID)
	if prod.Spec.Release == before || prod.Status.Release != prod.Spec.Release {
		t.Fatalf("production runs %q, its settings name %q, and it ran %q before the push", prod.Status.Release, prod.Spec.Release, before)
	}
	if page := e.liveFile(t, "demo", "index.html"); !strings.Contains(page, "from the next branch") {
		t.Errorf("production doesn't serve the push: %q", page)
	}

	undo, err := e.Pipeline.Undo(context.Background(), changeset.UndoRequest{Actor: e.Admin, ChangeSet: pushed.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Queue.Wait(context.Background(), undo.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if prod = e.site(t, prod.ID); prod.Status.Release != before {
		t.Fatalf("after undoing the push, production runs %q, not %q", prod.Status.Release, before)
	}
	if page := e.liveFile(t, "demo", "index.html"); !strings.Contains(page, "from the main branch") {
		t.Errorf("production doesn't serve main's page again: %q", page)
	}

	e.act(t, Site.Name(), staging.ID, actionRefresh, PushInput{Files: true})
	e.reconcile(t, staging.ID)
	if page := e.liveFile(t, "demo-staging", "index.html"); !strings.Contains(page, "from the main branch") {
		t.Errorf("staging doesn't keep production's files after a refresh: %q", page)
	}
}
