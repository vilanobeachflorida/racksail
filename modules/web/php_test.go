package web

import (
	"context"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// started starts one of a site's units, as its first visitor does, and fails
// the test when it doesn't come up.
func (e *testEnv) started(t *testing.T, unit string) {
	t.Helper()
	ctx := context.Background()
	if err := e.Machine.Backend().Units.Start(ctx, unit); err != nil {
		t.Error(err)
		return
	}
	if st, err := e.Machine.Backend().Units.Status(ctx, unit); err != nil || !st.Active() {
		t.Errorf("%s is %s, %v", unit, st.ActiveState, err)
	}
}

// Every version of PHP starts with the settings and the options it knows,
// and an account's Apache starts beside it.
func TestEveryPHPStarts(t *testing.T) {
	e := newTestEnv(t)
	info, _ := runtimeInfo(RuntimePHP)
	for i, line := range info.Lines {
		stack := []Stack{StackPHP, StackApache}[i%2]
		name := "php" + strings.ReplaceAll(line.Version, ".", "")
		s := e.create(t, SiteSpec{Name: name, Stack: stack, Runtime: RuntimeRef{Version: line.Version}}, nil)
		if s.Status.Phase != store.PhaseReady {
			t.Errorf("PHP %s: the site is %s: %s", line.Version, s.Status.Phase, s.Status.Message)
			continue
		}
		e.started(t, unitBase(e.slug, name)+".service")
	}
	e.started(t, apacheBase(e.slug)+".service")
}

// PHP-FPM logs to the journal in every version, by the way that version has,
// and gets no setting or option it doesn't know: it would refuse to start.
// The builder makes versions no package carries, and a build a site names by
// its hash alone has no version to go by, and counts as a current one.
func TestRenderPHPOfEveryAge(t *testing.T) {
	for _, tc := range []struct {
		runtime                  RuntimeRef
		syslog, decorate, status bool
	}{
		{RuntimeRef{Version: "5.4.45", Builder: true}, true, false, false},
		{RuntimeRef{Version: "5.5", Builder: true}, true, false, false},
		{RuntimeRef{Version: "5.6"}, false, false, false},
		{RuntimeRef{Version: "7.2"}, false, false, false},
		{RuntimeRef{Version: "7.3"}, false, true, false},
		{RuntimeRef{Version: "7.4.33", Builder: true}, false, true, false},
		{RuntimeRef{Version: "8.0"}, false, true, true},
		{RuntimeRef{Version: "8.4"}, false, true, true},
		{RuntimeRef{Build: "0123456789abcdef"}, false, true, true},
	} {
		c := configFor(t, testID(50), SiteSpec{Name: "shop", Stack: StackPHP, Runtime: tc.runtime}, SiteStatus{})
		fpm, _ := renderPHP(c)
		unit, err := phpService(c).Render()
		if err != nil {
			t.Fatal(err)
		}
		for text, want := range map[string]bool{
			"\nerror_log = syslog\nsyslog.facility = daemon\nsyslog.ident = " + c.Stem + "\n": tc.syslog,
			"\nerror_log = /dev/null\n":      !tc.syslog,
			"\ndecorate_workers_output = no": tc.decorate,
			"\npm.status_listen = ":          tc.status,
			"\ncatch_workers_output = yes":   true,
		} {
			if got := strings.Contains(string(fpm), text); got != want {
				t.Errorf("%+v: the pool has %q: %v, want %v\n%s", tc.runtime, text, got, want, fpm)
			}
		}
		if got := strings.Contains(string(unit), " --force-stderr "); got == tc.syslog {
			t.Errorf("%+v: PHP-FPM runs with --force-stderr: %v\n%s", tc.runtime, got, unit)
		}
	}
}

// A site's commands reach their programs as they were given: systemd, which
// runs them, would put variables of its own in for every $ in them.
func TestCommandsReachTheirProgramsWhole(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/shop.git"
	SimulateRepository(url, map[string]SimCommit{"main": {Author: "Ann", Message: "Launch", Files: map[string]string{"composer.json": "{}", "index.php": "<?php"}}})
	code := `$total = 3; echo "$total of ${MAX}, $$5";`
	s := e.create(t, SiteSpec{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}, Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url}},
		Build: BuildSettings{Commands: []string{"composer install --no-dev", "php -r '" + code + "'"}}}, nil)
	e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	if s = e.site(t, s.ID); s.Status.Release != "r1" {
		t.Fatalf("the site is %s on %q: %s", s.Status.Phase, s.Status.Release, s.Status.Message)
	}
	if log := e.file(t, path.Join(siteDirOf(e.slug, "shop"), "logs", "deploy-r1.log")); !strings.Contains(log, " -r "+code+" in the simulator") {
		t.Errorf("the code didn't reach PHP whole:\n%s", log)
	}
}
