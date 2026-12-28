package main

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/backups"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// A site that is deployed from Git comes back from its account's backup as it
// was then: the release that was live runs again, whether the site is still
// there, with a newer one by now, or was deleted. It doesn't run while its
// files are put in place, and isn't built anew.
func TestASiteComesBackFromItsAccountsBackup(t *testing.T) {
	ctx := t.Context()
	s := newServerOn(t, devMachine{})
	s.turnOn("web")
	s.turnOn("backups")
	acct := s.account("acme", "Acme")

	url := "https://git.example.com/acme/shop-of-a-backup.git"
	commit := func(text string) web.SimCommit {
		return web.SimCommit{Author: "Ann", Message: text, Files: map[string]string{"package.json": `{"name":"shop"}`, "server.js": "// " + text}}
	}
	web.SimulateRepository(url, map[string]web.SimCommit{"main": commit("the first")})
	site := func() *store.Object[web.SiteSpec, web.SiteStatus] {
		t.Helper()
		list, _, err := web.Site.List(ctx, s.core.services.Store, store.Query{})
		if err != nil || len(list) != 1 {
			t.Fatalf("there are %d sites (%v)", len(list), err)
		}
		return list[0]
	}
	deploy := func() {
		t.Helper()
		s.must(changeset.Change{Op: changeset.OpAction, Kind: web.Site.Name(), ID: site().ID, Action: "deploy", Input: json.RawMessage(`{}`)})
	}
	var made changeset.ChangeSet
	s.post("/web/sites", map[string]any{"scope": map[string]any{"level": "account", "id": acct}, "spec": web.SiteSpec{
		Name: "shop", Domains: []web.SiteDomain{{Name: "shop.example.com"}}, Stack: web.StackNode, Runtime: web.RuntimeRef{Version: "24"}, AlwaysOn: true,
		Source:    web.SiteSource{Type: web.SourceGit, Git: web.GitSource{URL: url}},
		Processes: []web.Process{{Name: "web", Command: "node server.js"}, {Name: "queue", Command: "node queue.js"}},
	}}, &made)
	s.done(made.Job)
	deploy()
	dir := site().Status.Dir
	live := func() string {
		t.Helper()
		files := s.machine.Backend().Files
		current, err := files.Stat(ctx, dir+"/current")
		if err != nil {
			return ""
		}
		data, err := files.ReadFile(ctx, path.Join(dir, current.Target, "server.js"), 0)
		if err != nil {
			return ""
		}
		return string(data)
	}
	runs := func() []string {
		var out []string
		for _, u := range site().Status.Units {
			if st, err := s.machine.Backend().Units.Status(ctx, u); err == nil && st.Active() {
				out = append(out, u)
			}
		}
		slices.Sort(out)
		return out
	}
	running := []string{"racksail-site-acme-shop-worker-queue.service", "racksail-site-acme-shop.service", "racksail-site-acme-shop.socket"}
	if st := site().Status; st.Release != "r1" || live() != "// the first" || !slices.Equal(runs(), running) {
		t.Fatalf("the site is %s with %q live: %q, and runs %q", st.Phase, st.Release, live(), runs())
	}
	if run := s.backUpAccount(s.accountPolicy(acct)); run.Outcome != backups.OutcomeSucceeded {
		t.Fatalf("the backup = %+v", run)
	}
	var there struct {
		Points []backups.Point `json:"points"`
	}
	s.ask("GET", "/backups/points?source=backup", nil, &there)
	i := slices.IndexFunc(there.Points, func(p backups.Point) bool { return p.Scope.ID == acct })
	if i < 0 {
		t.Fatalf("the backups are %+v", there.Points)
	}
	restore := func(releases int) {
		t.Helper()
		s.machine.ResetCalls()
		var asked changeset.ChangeSet
		s.post("/backups/accounts/"+string(acct)+"/restore", backups.AccountRestore{Point: there.Points[i].ID, Replace: true}, &asked)
		s.done(asked.Job)
		s.wait("the restore", func() bool {
			list := s.jobsOf("backups.restore")
			return len(list) > 0 && list[0].State.Done()
		})
		if job := s.jobsOf("backups.restore")[0]; job.State != jobs.StateSucceeded {
			t.Fatalf("the restore = %+v", job)
		}
		s.wait("the site", func() bool { return site().Status.Phase == store.PhaseReady && slices.Equal(runs(), running) })
		calls := s.machine.Calls()
		placed := slices.IndexFunc(calls, func(c sim.Call) bool {
			return c.Area == "files" && c.Op == "write" && c.Target == dir+"/releases/r1/server.js"
		})
		started := slices.IndexFunc(calls, func(c sim.Call) bool {
			return c.Area == "units" && (c.Op == "start" || c.Op == "restart" || c.Op == "enable") && c.Target == "racksail-site-acme-shop.service"
		})
		if placed < 0 || started < placed {
			t.Errorf("the site's files were put back as %d, and it started as %d", placed, started)
		}
		if st := site(); st.Status.Release != "r1" || live() != "// the first" || st.Spec.Release != "" && st.Spec.Release != "r1" {
			t.Errorf("after the restore %q is live: %q, its settings name %q", st.Status.Release, live(), st.Spec.Release)
		}
		if n := len(site().Status.Releases); n != releases {
			t.Errorf("after the restore the site has %d releases, not %d", n, releases)
		}
	}

	web.SimulatePush(url, "main", commit("the second"))
	deploy()
	if st := site().Status; st.Release != "r2" || live() != "// the second" {
		t.Fatalf("after another deploy %q is live: %q", st.Release, live())
	}
	// The newer release stays, to go to again.
	restore(2)

	was := site().ID
	s.must(changeset.Change{Op: changeset.OpDelete, Kind: web.Site.Name(), ID: was})
	if _, err := s.machine.Backend().Files.Stat(ctx, dir); err == nil {
		t.Fatal("the deleted site's files are still there")
	}
	restore(1)
	if is := site(); is.ID == was || is.Spec.Name != "shop" || !strings.HasPrefix(fmt.Sprint(is.Spec.Domains), "[{shop.example.com") {
		t.Errorf("the site made in the deleted one's place is %+v", is.Spec)
	}
	// Its next deploy goes on from there.
	deploy()
	if st := site().Status; live() != "// the second" || st.Phase != store.PhaseReady {
		t.Errorf("after the restored site's deploy %q is live: %q (%s)", st.Release, live(), st.Message)
	}
}
