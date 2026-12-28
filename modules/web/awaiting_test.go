package web

import (
	"context"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// refused submits a change that has to be refused, and returns why.
func (e *testEnv) refused(t *testing.T, ch changeset.Change) error {
	t.Helper()
	cs, err := e.Submit(t, changeset.Request{Title: "Try", Changes: []changeset.Change{ch}})
	if err == nil {
		t.Fatalf("%s %s %s was accepted, and %s", ch.Op, ch.Action, ch.Kind, cs.State)
	}
	return err
}

// isOrHas reports whether an error, or one of the problems with its fields,
// has the code.
func isOrHas(err error, def *i18n.Def) bool {
	return def.Is(err) || slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool { return f.Code == def.Code })
}

// lose takes a site's files and stops what it runs, as on a server that was
// set up again with the settings of the one it replaces.
func (e *testEnv) lose(t *testing.T, s *store.Object[SiteSpec, SiteStatus]) {
	t.Helper()
	ctx := context.Background()
	steps := []agent.Step{agent.RemovePath.Step(agent.RemovePathInput{Path: siteDirOf(e.slug, s.Spec.Name), Recursive: true})}
	for _, u := range s.Status.Units {
		steps = append(steps, agent.RemoveUnit.Step(agent.UnitInput{Name: u}))
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
}

// Sites whose files a restore is still to put back are set up, and nothing
// of them starts, deploys or changes before the files are there. Then they
// go on as they were: with the release that was live, and none built anew.
func TestSitesWaitForTheirFiles(t *testing.T) {
	restores := capabilitiestest.NewRestores()
	e := newTestEnvWith(t, testEnvOptions{Restores: restores})
	ctx := context.Background()
	url := "https://git.example.com/acme/waits.git"
	page := func(name string) string { return path.Join(siteDirOf(e.slug, name), "files", "index.php") }
	sites := map[string]*store.Object[SiteSpec, SiteStatus]{
		"shop": e.deployedShop(t, url),
		"news": e.create(t, SiteSpec{Name: "news", Stack: StackPHP, AlwaysOn: true, Source: SiteSource{Type: SourceDirect}}, nil),
		"wiki": e.create(t, SiteSpec{Name: "wiki", Stack: StackApache, Source: SiteSource{Type: SourceDirect}}, nil),
		"docs": e.create(t, SiteSpec{Name: "docs", Stack: StackStatic, Source: SiteSource{Type: SourceDirect}}, nil),
		"app": e.create(t, SiteSpec{Name: "app", Stack: StackStatic, Source: SiteSource{Type: SourceArchive,
			Archive: e.release(t, "https://downloads.example.com/waits-1.0.zip", map[string]string{"index.html": "<h1>One</h1>"})}}, nil),
	}
	for _, name := range []string{"news", "wiki", "docs"} {
		e.write(t, e.slug, page(name), name)
	}
	var ids []store.ID
	names := []string{"app", "docs", "news", "shop", "wiki"}
	for _, name := range names {
		e.reconcile(t, sites[name].ID)
		sites[name] = e.site(t, sites[name].ID)
		if s := sites[name]; s.Status.Phase != store.PhaseReady {
			t.Fatalf("%s is %s: %s", name, s.Status.Phase, s.Status.Message)
		}
		ids = append(ids, sites[name].ID)
	}
	kept := e.archived(t, ids...)
	for _, name := range names {
		e.lose(t, sites[name])
	}

	restores.Await(ids...)
	e.Machine.ResetCalls()
	for _, name := range names {
		// Twice: once the settings are there, a site isn't taken for one that
		// is up either.
		e.reconcile(t, sites[name].ID)
		e.reconcile(t, sites[name].ID)
		s := e.site(t, sites[name].ID)
		if s.Status.Phase != store.PhasePending || s.Status.Code != ErrAwaitsData.Code || !strings.Contains(s.Status.Message, name) || s.Status.Unreachable {
			t.Errorf("%s waits as %s %s: %s", name, s.Status.Phase, s.Status.Code, s.Status.Message)
		}
	}
	if units := e.startedUnits(); len(units) > 0 {
		t.Errorf("%q were started or enabled before the sites' files were back", units)
	}
	if got := e.published(t, eventUnreachable.Name); len(got) > 0 {
		t.Errorf("sites that wait for their files were reported down: %+v", got)
	}
	// watched are the sites with a check that says when they are down.
	watched := func() []store.ID {
		t.Helper()
		targets, err := monitoringTargets{e.mod}.Targets(ctx, e.Store)
		if err != nil {
			t.Fatal(err)
		}
		var out []store.ID
		for _, m := range targets {
			if m.Kind == Site.Name() && len(m.Checks) > 0 {
				out = append(out, m.Resource)
			}
		}
		return out
	}
	if got := watched(); len(got) > 0 {
		t.Errorf("checks say that %v, which wait, are down", got)
	}
	if e.exists(path.Join(siteDirOf(e.slug, "app"), "releases", "r1")) || e.exists(path.Join(siteDirOf(e.slug, "app"), "releases", "r2")) {
		t.Error("the app's site deployed its release before its files were back")
	}

	// Nobody has them run or replaced meanwhile either.
	shop := sites["shop"]
	for action, input := range map[string]any{
		actionDeploy: DeployInput{}, actionRollback: RollbackInput{Release: "r2"}, actionRestart: nil,
		actionRun: RunInput{Tool: "node", Args: []string{"-v"}}, actionRunSchedule: RunScheduleInput{Name: "cleanup"},
	} {
		ch := changeset.Change{Op: changeset.OpAction, Kind: Site.Name(), ID: shop.ID, Action: action}
		if input != nil {
			ch.Input = modulestest.JSON(t, input)
		}
		if err := e.refused(t, ch); !isOrHas(err, ErrAwaitsData) {
			t.Errorf("%s was refused with %v", action, err)
		}
	}
	if _, err := e.deliver(t, shop.ID, "s3cret", map[string]any{"ref": "refs/heads/main"}); !isOrHas(err, ErrAwaitsData) {
		t.Errorf("a push to a site that waits for its files: %v", err)
	}
	req, err := e.mod.stagingRequest(auth.WithActor(ctx, e.Admin), e.Services, &stagingInput{ID: sites["docs"].ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.refused(t, req.Changes[0]); !isOrHas(err, ErrAwaitsData) {
		t.Errorf("a staging copy of a site that waits for its files was refused with %v", err)
	}

	for i, name := range names {
		if _, err := ImportFiles.Call(ctx, e.Agent, ImportFilesInput{Site: SiteDir{Account: e.slug, Name: name}, From: kept.Data[i].Path}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	restores.Await()
	for _, name := range names {
		e.reconcile(t, sites[name].ID)
		had, s := sites[name], e.site(t, sites[name].ID)
		if s.Status.Phase != store.PhaseReady || s.Status.Code != "" || s.Status.Release != had.Status.Release || len(s.Status.Releases) != len(had.Status.Releases) || !slices.Equal(s.Status.Units, had.Status.Units) {
			t.Errorf("once its files are back, %s is %s on %q of %+v with %q: %s", name, s.Status.Phase, s.Status.Release, s.Status.Releases, s.Status.Units, s.Status.Message)
		}
	}
	for _, unit := range []string{
		unitBase(e.slug, "shop") + ".socket", unitBase(e.slug, "shop") + "-worker-queue.service", unitBase(e.slug, "shop") + "-job-cleanup.timer",
		unitBase(e.slug, "news") + ".service",
	} {
		e.RequireUnit(t, unit, "active")
	}
	if got := watched(); !slices.Contains(got, shop.ID) {
		t.Errorf("with their files back only %v are checked", got)
	}
	if got := e.file(t, page("news")); got != "news" {
		t.Errorf("the news site has %q", got)
	}
	if got := e.liveFile(t, "app", "index.html"); got != "<h1>One</h1>" {
		t.Errorf("the app's site has %q", got)
	}
	e.act(t, Site.Name(), shop.ID, actionRollback, RollbackInput{Release: "r2"})
	if s := e.site(t, shop.ID); s.Status.Release != "r2" || e.liveFile(t, "shop", "server.js") != "// second" {
		t.Errorf("after going to its second release the shop is on %q", s.Status.Release)
	}
}

// backup is how sites are backed up and restored.
func (e *testEnv) backup(t *testing.T) modules.Backup {
	t.Helper()
	list := e.mod.Backups()
	i := slices.IndexFunc(list, func(b modules.Backup) bool { return b.Kind == Site.Name() })
	if i < 0 {
		t.Fatal("sites aren't backed up")
	}
	return list[i]
}

// control runs what stops or starts a site around a restore, and returns the
// units it did that to, in order.
func (e *testEnv) control(t *testing.T, id store.ID, steps func(context.Context, *store.Resource) ([]agent.Step, error)) []string {
	t.Helper()
	ctx := context.Background()
	r, err := e.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	list, err := steps(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, step := range list {
		out = append(out, strings.TrimPrefix(step.Input.(agent.UnitInput).Name, baseOfDir(siteDirOf(e.slug, e.site(t, id).Spec.Name))))
	}
	if _, err := agent.Execute(ctx, e.Agent, list, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	return out
}

// active are the units of a site that run.
func (e *testEnv) active(t *testing.T, id store.ID) []string {
	t.Helper()
	var out []string
	s := e.site(t, id)
	for _, u := range s.Status.Units {
		if st, err := e.Machine.Backend().Units.Status(context.Background(), u); err == nil && st.Active() {
			out = append(out, strings.TrimPrefix(u, baseOfDir(s.Status.Dir)))
		}
	}
	return out
}

// A restore stops what runs of a site while its files are put in place, first
// what would start it again, and starts it afterwards. The account's Apache,
// which other sites are behind too, goes on, and nothing starts what wasn't
// to run.
func TestASiteStopsForARestore(t *testing.T) {
	restores := capabilitiestest.NewRestores()
	e := newTestEnvWith(t, testEnvOptions{Restores: restores})
	b := e.backup(t)
	node := SiteSpec{Stack: StackNode, Runtime: RuntimeRef{Version: "24"}, Source: SiteSource{Type: SourceDirect},
		Processes: []Process{{Name: "web", Command: "node server.js"}, {Name: "queue", Command: "node queue.js"}},
		Schedules: []Schedule{{Name: "cleanup", When: "@daily", Command: "node cleanup.js"}}}
	always, off := node, node
	node.Name, always.Name, off.Name, always.AlwaysOn, off.Suspended = "shop", "api", "old", true, &Suspension{Reason: "admin"}
	for _, tc := range []struct {
		spec        SiteSpec
		stop, start []string
	}{
		{node, []string{"-job-cleanup.timer", ".socket", "-proxy.service", "-job-cleanup.service", "-worker-queue.service", ".service"},
			[]string{"-job-cleanup.timer", "-worker-queue.service", ".socket"}},
		{always, []string{"-job-cleanup.timer", ".socket", "-proxy.service", "-job-cleanup.service", "-worker-queue.service", ".service"},
			[]string{"-job-cleanup.timer", "-worker-queue.service", ".service", ".socket"}},
		{off, nil, nil},
		{SiteSpec{Name: "news", Stack: StackPHP, Source: SiteSource{Type: SourceDirect}}, []string{".socket", "-proxy.service", ".service"}, []string{".socket"}},
		{SiteSpec{Name: "wiki", Stack: StackApache, Source: SiteSource{Type: SourceDirect}}, []string{".service"}, []string{".service"}},
		{SiteSpec{Name: "docs", Stack: StackStatic, Source: SiteSource{Type: SourceDirect}}, nil, nil},
	} {
		s := e.create(t, tc.spec, nil)
		name, before := tc.spec.Name, e.active(t, s.ID)
		if name == "shop" {
			// Its first visitor woke it.
			e.started(t, unitBase(e.slug, name)+".service")
		}
		restores.Await(s.ID)
		if got := e.control(t, s.ID, b.Stop); !slices.Equal(got, tc.stop) {
			t.Errorf("%s: a restore stops %q, want %q", name, got, tc.stop)
		}
		apache := slices.DeleteFunc(slices.Clone(before), func(u string) bool { return !strings.HasPrefix(u, apacheBase(e.slug)) })
		if got := e.active(t, s.ID); !slices.Equal(got, apache) {
			t.Errorf("%s: %q still run", name, got)
		}
		// Nothing starts it meanwhile, nor counts it as down.
		e.reconcile(t, s.ID)
		if got := e.active(t, s.ID); !slices.Equal(got, apache) {
			t.Errorf("%s: a reconcile started %q", name, got)
		}
		if got := e.control(t, s.ID, b.Start); !slices.Equal(got, tc.start) {
			t.Errorf("%s: a restore starts %q, want %q", name, got, tc.start)
		}
		restores.Await()
		e.reconcile(t, s.ID)
		if got, is := e.active(t, s.ID), e.site(t, s.ID); name != "wiki" && !slices.Equal(got, before) || is.Status.Phase != s.Status.Phase {
			t.Errorf("%s: after a restore %q run, not %q, and it is %s, not %s", name, got, before, is.Status.Phase, s.Status.Phase)
		}
	}
	if got := e.published(t, eventUnreachable.Name); len(got) > 0 {
		t.Errorf("sites a restore stopped were reported down: %+v", got)
	}
}

// goBack has a release that isn't the newest live again, as a restore does
// that puts back the files a site had then.
func (e *testEnv) goBack(t *testing.T, name, release string) {
	t.Helper()
	if _, err := SwitchRelease.Call(context.Background(), e.Agent, SwitchInput{Site: SiteDir{Account: e.slug, Name: name}, Release: release}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
}

// A restored site goes on with the release that was live when its files were
// kept, rather than with the one its settings name by now. Undoing that goes
// back to that one.
func TestARestoredSiteGoesOnWithWhatWasLive(t *testing.T) {
	restores := capabilitiestest.NewRestores()
	e := newTestEnvWith(t, testEnvOptions{Restores: restores})
	ctx := context.Background()
	b := e.backup(t)
	restored := func(id store.ID) {
		t.Helper()
		r, err := e.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.Restored(ctx, r); err != nil {
			t.Fatal(err)
		}
		restores.Await()
		e.reconcile(t, id)
	}
	url := "https://git.example.com/acme/lives.git"
	shop := e.deployedShop(t, url)
	e.act(t, Site.Name(), shop.ID, actionRollback, RollbackInput{Release: "r2"})
	one := e.release(t, "https://downloads.example.com/lives-1.0.zip", map[string]string{"index.html": "<h1>One</h1>"})
	app := e.create(t, SiteSpec{Name: "app", Stack: StackStatic, Source: SiteSource{Type: SourceArchive, Archive: one}}, nil)
	two := e.release(t, "https://downloads.example.com/lives-2.0.zip", map[string]string{"index.html": "<h1>Two</h1>"})
	if app = e.update(t, app.ID, func(spec *SiteSpec) { spec.Source.Archive = two }); app.Status.Release != "r2" {
		t.Fatalf("the app's site is on %q", app.Status.Release)
	}
	for name, id := range map[string]store.ID{"shop": shop.ID, "app": app.ID} {
		// What is live stays so when the files are those it had.
		restores.Await(id)
		was := e.site(t, id)
		restored(id)
		if s := e.site(t, id); s.Generation != was.Generation || s.Status.Release != "r2" {
			t.Errorf("%s: restoring what is live changed its settings, and %q is live", name, s.Status.Release)
		}

		restores.Await(id)
		e.goBack(t, name, "r1")
		restored(id)
		if s := e.site(t, id); s.Spec.Release != "r1" || s.Status.Release != "r1" || s.Status.Phase != store.PhaseReady {
			t.Errorf("%s: with r1 live in what was restored, its settings name %q and %q is live: %s", name, s.Spec.Release, s.Status.Release, s.Status.Message)
		}
	}
	if got := e.liveFile(t, "app", "index.html"); got != "<h1>One</h1>" {
		t.Errorf("the app's site has %q", got)
	}
	// Its app's next release goes live as ever.
	three := e.release(t, "https://downloads.example.com/lives-3.0.zip", map[string]string{"index.html": "<h1>Three</h1>"})
	if app = e.update(t, app.ID, func(spec *SiteSpec) { spec.Source.Archive = three }); app.Status.Release != "r3" {
		t.Errorf("after the app's next release its site is on %q", app.Status.Release)
	}
}

// The edge is let in to a site's files once, and anew when they are of a
// server where it had another number, or a restore put others there. Then it
// isn't let in to what the account closed since.
func TestTheEdgeIsLetInToTheFilesThatAreThere(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	var calls []string
	e.Machine.SetProgram("/usr/bin/setfacl", func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		calls = append(calls, strings.Join(cmd.Args[:len(cmd.Args)-1], " "))
		return system.Output{}, nil
	})
	s := e.create(t, SiteSpec{Name: "docs", Stack: StackStatic, Source: SiteSource{Type: SourceDirect}}, nil)
	marker := path.Join(siteDirOf(e.slug, "docs"), ".racksail", "edge-access")
	edge, err := e.Machine.Backend().Users.LookupUser(ctx, edgeUser)
	if err != nil {
		t.Fatal(err)
	}
	number := strconv.Itoa(edge.UID)
	home := system.AccountDir(e.slug)
	pass := "--modify u:racksail-edge:--x -- " + home
	read := "-R -P --modify u:racksail-edge:rX,d:u:racksail-edge:rX --"
	if want := []string{pass, read}; !slices.Equal(calls, want) || strings.TrimSpace(e.file(t, marker)) != number {
		t.Fatalf("a new site has %q done, and keeps %q", calls, e.file(t, marker))
	}
	read = "-R -P --no-mask --modify u:racksail-edge:rX,d:u:racksail-edge:rX --"
	for name, tc := range map[string]struct {
		marker string
		again  bool
		want   []string
	}{
		"as it was":                          {number, false, nil},
		"files of another server":            {"77", false, []string{"--remove u:77 -- " + home, "-R -P --no-mask --remove u:77,d:u:77 --", pass, read}},
		"let in by an earlier release":       {"", false, []string{pass, read}},
		"what the account wrote there":       {"x:y", false, []string{pass, read}},
		"other files put there by a restore": {number, true, []string{pass, read}},
	} {
		e.write(t, e.slug, marker, tc.marker)
		calls = nil
		if tc.again {
			r, err := e.Store.Get(ctx, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.backup(t).Restored(ctx, r); err != nil {
				t.Fatal(err)
			}
		} else {
			e.reconcile(t, s.ID)
		}
		if !slices.Equal(calls, tc.want) || strings.TrimSpace(e.file(t, marker)) != number {
			t.Errorf("%s: %q was done, not %q, and it keeps %q", name, calls, tc.want, e.file(t, marker))
		}
	}
	// A site whose files the edge doesn't read stays closed to it.
	api := e.create(t, SiteSpec{Name: "api", Stack: StackNode, Runtime: RuntimeRef{Version: "24"}, Source: SiteSource{Type: SourceDirect},
		Processes: []Process{{Name: "web", Command: "node server.js"}}}, nil)
	calls = nil
	r, err := e.Store.Get(ctx, api.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.backup(t).Restored(ctx, r); err != nil || len(calls) > 0 {
		t.Errorf("a restored site the edge doesn't read has %q done, %v", calls, err)
	}
}

// A site that runs while its files are brought back beside it goes on, and
// says nothing of it.
func TestARunningSiteGoesOnUntilItsRestore(t *testing.T) {
	restores := capabilitiestest.NewRestores()
	e := newTestEnvWith(t, testEnvOptions{Restores: restores})
	s := e.deployedShop(t, "https://git.example.com/acme/runs.git")
	restores.Await(s.ID)
	e.reconcile(t, s.ID)
	if got := e.site(t, s.ID); got.Status.Phase != store.PhaseReady || got.Status.Release != "r1" {
		t.Errorf("while its files are brought back it is %s on %q: %s", got.Status.Phase, got.Status.Release, got.Status.Message)
	}
	e.RequireUnit(t, unitBase(e.slug, "shop")+".socket", "active")
}

// A staging copy whose runtime the builder makes is filled once the build is
// in place, rather than never: what copies the data runs on it.
func TestAStagingCopyWaitsForItsBuild(t *testing.T) {
	builds := capabilitiestest.NewRuntimes()
	e := newTestEnv(t, modulestest.StandIn("builder", capabilities.Runtimes.Provide(builds)))
	e.TurnOn(t, "builder")
	prod := e.create(t, SiteSpec{Name: "shop", Stack: StackPHP, Source: SiteSource{Type: SourceDirect}}, nil)
	e.write(t, e.slug, path.Join(siteDirOf(e.slug, "shop"), "files", "index.php"), "<?php // shop")
	copied := path.Join(siteDirOf(e.slug, "shop-staging"), "files", "index.php")
	s := e.create(t, SiteSpec{Name: "shop-staging", Stack: StackPHP, Source: SiteSource{Type: SourceDirect}, Staging: &StagingLink{Of: prod.ID},
		Runtime: RuntimeRef{Version: "8.4", Builder: true}}, nil)
	if s.Status.Cloned || s.Status.Code != ErrBuildPending.Code || e.exists(copied) {
		t.Fatalf("before its build is in place, the copy is %s %s, cloned %v", s.Status.Phase, s.Status.Code, s.Status.Cloned)
	}
	builds.SetReady(s.Status.Runtime.Build)
	e.reconcile(t, s.ID)
	if s = e.site(t, s.ID); !s.Status.Cloned || e.file(t, copied) != "<?php // shop" {
		t.Errorf("once its build is in place, the copy is %s, cloned %v: %s", s.Status.Phase, s.Status.Cloned, s.Status.Message)
	}
	// It is filled once: what is changed in it stays.
	e.write(t, e.slug, copied, "<?php // staging")
	e.reconcile(t, s.ID)
	if got := e.file(t, copied); got != "<?php // staging" {
		t.Errorf("the copy was filled again: %q", got)
	}
}
