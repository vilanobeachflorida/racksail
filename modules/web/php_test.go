package web

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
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

// The compiler PHP has for regular expressions needs memory a site's sandbox
// refuses, so it's off in every PHP the site runs: PHP-FPM, which keeps its
// environment when it reloads, by its php.ini, and the rest by the directory
// their environment names, beside the one their PHP has built in. With PHP's
// own JIT compiler on, the sandbox allows that memory, and PHP-FPM is told of
// it once more, since the settings of Debian's package, which it reads after
// php.ini, turn it off. Left off, it gets no memory at all. A version past
// its end of life doesn't get it, and runs without either compiler.
func TestPHPRunsWithoutTheMemoryItsSandboxRefuses(t *testing.T) {
	for _, tc := range []struct {
		version     string
		jit, allows bool
	}{{"8.4", false, false}, {"8.4", true, true}, {"7.4", false, false}, {"8.1", true, false}} {
		c := configFor(t, testID(51), SiteSpec{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: tc.version},
			PHP: PHPSettings{OPcache: OPcacheSettings{JIT: tc.jit}}, Processes: []Process{{Name: "queue", Command: "php worker.php"}}}, SiteStatus{})
		out, err := renderSite(c)
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, f := range out.Files {
			files[strings.TrimPrefix(f.Path, c.ConfigDir+"/")] = string(f.Content)
		}
		const off = "\npcre.jit = 0\n"
		if got := strings.Contains(files["php.ini"], off); got == tc.allows {
			t.Errorf("%+v: php.ini turns the regular expressions' compiler off: %v", tc, got)
		}
		if got := strings.Contains(files["php.d/sandbox.ini"], off); got == tc.allows {
			t.Errorf("%+v: php.d turns it off: %v", tc, got)
		}
		if got := strings.Contains(files["php.ini"], "opcache.jit_buffer_size = 64M"); got != tc.allows {
			t.Errorf("%+v: PHP's JIT compiler is on: %v", tc, got)
		}
		if got := strings.Contains(files["php.ini"], "opcache.jit = disable\nopcache.jit_buffer_size = 0\n"); got == tc.allows {
			t.Errorf("%+v: PHP's JIT compiler gets no memory: %v", tc, got)
		}
		if got := strings.Contains(string(out.Units[c.Base+".service"]), " --define opcache.jit=tracing "); got != tc.allows {
			t.Errorf("%+v: PHP-FPM turns its JIT compiler on: %v\n%s", tc, got, out.Units[c.Base+".service"])
		}
		if got := strings.Contains(files["env"], `PHP_INI_SCAN_DIR=":`+c.ConfigDir+`/php.d"`) || strings.Contains(files["env"], "PHP_INI_SCAN_DIR=:"+c.ConfigDir+"/php.d\n"); !got {
			t.Errorf("%+v: the environment doesn't name php.d\n%s", tc, files["env"])
		}
		for name, unit := range out.Units {
			if strings.HasSuffix(name, "-proxy.service") || !strings.HasSuffix(name, ".service") {
				continue
			}
			if got := strings.Contains(string(unit), "MemoryDenyWriteExecute=yes"); got == tc.allows {
				t.Errorf("%+v: %s denies the memory: %v", tc, name, got)
			}
		}
		if run := sandboxRun(c, SiteSpec{}); run.JIT != tc.allows {
			t.Errorf("%+v: builds may have the memory: %v", tc, run.JIT)
		}
	}
}

// A program with PHP in its first line, as most of those Composer puts in
// vendor/bin have, runs with the php it finds in its path. That is the
// site's own, not the system's, which is the newest version installed. A
// build of PHP brings its own along.
func TestProgramsFindTheSitesPHP(t *testing.T) {
	for _, tc := range []struct {
		stack   Stack
		runtime RuntimeRef
		php     string
	}{
		{StackPHP, RuntimeRef{Version: "8.2"}, "/usr/bin/php8.2"},
		{StackApache, RuntimeRef{Version: "7.4"}, "/usr/bin/php7.4"},
		{StackPHP, RuntimeRef{Build: "0123456789abcdef"}, ""},
	} {
		c := configFor(t, testID(54), SiteSpec{Name: "shop", Stack: tc.stack, Runtime: tc.runtime}, SiteStatus{})
		out, err := renderSite(c)
		if err != nil {
			t.Fatal(err)
		}
		dir, _, _ := strings.Cut(c.Env["PATH"], ":")
		if run := sandboxRun(c, SiteSpec{}); run.Env["PATH"] != c.Env["PATH"] {
			t.Errorf("%+v: builds look for programs in %s, the site in %s", tc.runtime, run.Env["PATH"], c.Env["PATH"])
		}
		i := slices.IndexFunc(out.Files, func(f renderedFile) bool { return path.Base(f.Path) == "php" })
		if tc.php == "" {
			if dir != path.Join(c.Runtime.Dir, "bin") || i >= 0 {
				t.Errorf("%+v: the path starts with %s, and the site has a php of its own: %v", tc.runtime, dir, i >= 0)
			}
			continue
		}
		if i < 0 {
			t.Errorf("%+v: the site has no php of its own", tc.runtime)
			continue
		}
		f := out.Files[i]
		if path.Dir(f.Path) != dir || f.Mode != 0o750 || f.Group != c.Account || !strings.HasPrefix(string(f.Content), "#!/bin/sh\n") ||
			!strings.HasSuffix(string(f.Content), "\nexec "+tc.php+" \"$@\"\n") {
			t.Errorf("%+v: the path is %s, and %s (%o, %s) is\n%s", tc.runtime, c.Env["PATH"], f.Path, f.Mode, f.Group, f.Content)
		}
	}
}

// Postfix's sendmail can't hand mail over from inside a site's sandbox, so
// every site has Racksail's in its path, ahead of the system's programs,
// and PHP sends with it unless the site's own settings name another
// sendmail; the sandbox hides Postfix's queue, so Postfix's own says at
// once that it can't send rather than trying again and again.
func TestSitesSendWithRacksailsSendmail(t *testing.T) {
	const sendmail = `"/usr/bin/racksail sendmail -t -i"`
	for _, tc := range []struct {
		name string
		spec SiteSpec
		// path is sendmail_path, empty for a site without PHP.
		path string
	}{
		{"php", SiteSpec{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}}, sendmail},
		{"php with the JIT", SiteSpec{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}, PHP: PHPSettings{OPcache: OPcacheSettings{JIT: true}}}, sendmail},
		{"php's own sendmail", SiteSpec{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.3"}, PHP: PHPSettings{INI: "; ours\nsendmail_path = '/usr/bin/msmtp -t'\n"}}, `"/usr/bin/msmtp -t"`},
		{"apache", SiteSpec{Name: "shop", Stack: StackApache, Runtime: RuntimeRef{Version: "7.4"}}, sendmail},
		{"node", SiteSpec{Name: "app", Stack: StackNode, Processes: []Process{{Name: "web", Command: "node server.js"}}}, ""},
	} {
		c := configFor(t, testID(55), tc.spec, SiteStatus{})
		out, err := renderSite(c)
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]renderedFile{}
		for _, f := range out.Files {
			files[strings.TrimPrefix(f.Path, c.ConfigDir+"/")] = f
		}
		bin := files["bin/sendmail"]
		if bin.Mode != 0o750 || bin.Group != c.Account || string(bin.Content) != "#!/bin/sh\n"+system.GeneratedHeader+"\nexec /usr/bin/racksail sendmail \"$@\"\n" {
			t.Errorf("%s: bin/sendmail (%o, %s) is\n%s", tc.name, bin.Mode, bin.Group, bin.Content)
		}
		dirs := strings.Split(c.Env["PATH"], ":")
		if i := slices.Index(dirs, path.Join(c.ConfigDir, "bin")); i < 0 || i > slices.Index(dirs, "/usr/bin") {
			t.Errorf("%s: the path is %s", tc.name, c.Env["PATH"])
		}
		if tc.path != "" {
			if !strings.Contains(string(files["php.ini"].Content), "\nsendmail_path = "+sendmail+"\n") {
				t.Errorf("%s: php.ini doesn't send with Racksail's sendmail\n%s", tc.name, files["php.ini"].Content)
			}
			if !strings.Contains(string(files["php.d/sandbox.ini"].Content), "\nsendmail_path = "+tc.path+"\n") {
				t.Errorf("%s: php.d sends with something else than %s\n%s", tc.name, tc.path, files["php.d/sandbox.ini"].Content)
			}
		} else if _, ok := files["php.d/sandbox.ini"]; ok {
			t.Errorf("%s: a site without PHP has PHP settings", tc.name)
		}
		for name, unit := range out.Units {
			if strings.HasSuffix(name, ".service") && !strings.HasSuffix(name, "-proxy.service") && !strings.Contains(string(unit), "\nTemporaryFileSystem=/var/spool:ro\n") {
				t.Errorf("%s: %s shows the system's spool\n%s", tc.name, name, unit)
			}
		}
		args, err := sandboxRun(c, tc.spec).systemdRun("racksail-run-x.service")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(args, "--property=TemporaryFileSystem=/var/spool:ro") {
			t.Errorf("%s: builds and tools see the system's spool: %q", tc.name, args)
		}
	}
}

// Drush is a shell script, which finds the site's PHP in its path and which
// PHP would print instead of running.
func TestDrushRunsAsItComes(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "docs", Stack: StackPHP, Framework: "drupal", Runtime: RuntimeRef{Version: "8.3"}}, nil)
	res, err := e.Store.Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := &siteReconciler{m: e.mod}
	out, err := r.runTool(ctx, s, reconcile.Request{Resource: res, Read: e.Store}, RunInput{Tool: "drush", Args: []string{"status"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "ran " + path.Join(siteDirOf(e.slug, "docs"), "files/vendor/bin/drush") + " status in the simulator"; !strings.Contains(out.Output, want) {
		t.Errorf("Drush ran as %q, want %q", out.Output, want)
	}
}

// A framework's own job is skipped while the site doesn't have the program it
// runs, such as Drupal without Drush. One the site names fails, as it should:
// somebody meant it to run.
func TestAFrameworksJobNeedsItsProgram(t *testing.T) {
	for _, tc := range []struct {
		framework, job string
		own            []Schedule
		skips          bool
	}{
		{"drupal", "cron", nil, true},
		{"drupal", "cron", []Schedule{{Name: "cron", When: "@daily", Command: "vendor/bin/drush cron"}}, false},
		{"drupal", "report", []Schedule{{Name: "report", When: "@daily", Command: "vendor/bin/drush watchdog:show"}}, false},
		// This one runs a program of the server's.
		{"wordpress", "wp-cron", nil, false},
	} {
		c := configFor(t, testID(55), SiteSpec{Name: "docs", Stack: StackPHP, Framework: tc.framework, Runtime: RuntimeRef{Version: "8.4"}, Schedules: tc.own}, SiteStatus{})
		out, err := renderSite(c)
		if err != nil {
			t.Fatal(err)
		}
		unit := string(out.Units[c.Base+"-job-"+tc.job+".service"])
		condition := "\nConditionPathExists=" + path.Join(c.Live, "vendor/bin/drush") + "\n"
		if got := strings.Contains(unit, condition); unit == "" || got != tc.skips {
			t.Errorf("the job %s of %s is skipped without its program: %v, want %v\n%s", tc.job, tc.framework, got, tc.skips, unit)
		}
	}
}

// Node.js can't run without the memory it compiles programs into, however
// old it is, nor can Ruby's builds, whose compiler Rails turns on where it
// finds it. Debian's Ruby comes without one.
func TestCompilingRuntimesGetTheMemoryTheyNeed(t *testing.T) {
	for _, tc := range []struct {
		stack   Stack
		runtime RuntimeRef
		allows  bool
	}{
		{StackNode, RuntimeRef{Version: "18"}, true},
		{StackNode, RuntimeRef{Version: "24"}, true},
		{StackBun, RuntimeRef{Version: "1"}, true},
		{StackDeno, RuntimeRef{Version: "2"}, true},
		{StackRuby, RuntimeRef{Version: "3.3"}, false},
		{StackRuby, RuntimeRef{Build: "0123456789abcdef"}, true},
		{StackPython, RuntimeRef{Version: "3.9"}, false},
	} {
		command := map[Stack]string{StackNode: "node server.js", StackBun: "bun server.js", StackDeno: "deno run server.js", StackRuby: "bundle exec puma", StackPython: "python app.py"}[tc.stack]
		c := configFor(t, testID(52), SiteSpec{Name: "app", Stack: tc.stack, Runtime: tc.runtime, Processes: []Process{{Name: "web", Command: command}}}, SiteStatus{})
		out, err := renderSite(c)
		if err != nil {
			t.Fatal(err)
		}
		unit := string(out.Units[c.Base+".service"])
		if got := !strings.Contains(unit, "MemoryDenyWriteExecute=yes"); unit == "" || got != tc.allows {
			t.Errorf("%s %+v may have the memory: %v\n%s", tc.stack, tc.runtime, got, unit)
		}
		if run := sandboxRun(c, SiteSpec{}); run.JIT != tc.allows {
			t.Errorf("%s %+v: its builds may have the memory: %v", tc.stack, tc.runtime, run.JIT)
		}
	}

	e := newTestEnv(t)
	e.create(t, SiteSpec{Name: "old", Stack: StackNode, Runtime: RuntimeRef{Version: "20"}, AlwaysOn: true, Processes: []Process{{Name: "web", Command: "node server.js"}}}, nil)
	e.started(t, unitBase(e.slug, "old")+".service")
}

// PHP-FPM keeps the environment it was started with when it reloads, so a
// changed variable restarts it, while changed settings only reload it.
func TestPHPVariablesRestart(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "blog", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}, Env: map[string]string{"GREETING": "hello"}}, nil)
	php := unitBase(e.slug, "blog") + ".service"
	e.started(t, php)
	for _, tc := range []struct {
		change  func(*SiteSpec)
		restart bool
	}{
		{func(spec *SiteSpec) { spec.Env = map[string]string{"GREETING": "good morning"} }, true},
		{func(spec *SiteSpec) { spec.PHP.MemoryLimitMB = 512 }, false},
	} {
		e.Machine.ResetCalls()
		e.update(t, s.ID, tc.change)
		var ops []string
		for _, c := range e.Machine.Calls() {
			if c.Area == "units" && c.Target == php && (c.Op == "reload" || c.Op == "restart") {
				ops = append(ops, c.Op)
			}
		}
		if want := map[bool]string{true: "restart", false: "reload"}[tc.restart]; !slices.Equal(ops, []string{want}) {
			t.Errorf("PHP-FPM was asked to %v, want %s", ops, want)
		}
	}
}

// An account's Apache reads changed settings without dropping a request, as
// its sites' PHP does, and starts again, its sites' PHP with it, when what
// they are started with changes.
func TestApacheRestartsOnlyWhenItHasTo(t *testing.T) {
	e := newTestEnv(t)
	create := func(name string) *store.Object[SiteSpec, SiteStatus] {
		return e.create(t, SiteSpec{Name: name, Stack: StackApache, Runtime: RuntimeRef{Version: "8.4"}}, nil)
	}
	s := create("blog")
	php, apache := unitBase(e.slug, "blog")+".service", apacheBase(e.slug)+".service"
	e.started(t, php)
	e.started(t, apache)
	for _, tc := range []struct {
		name   string
		change func()
		want   []string
	}{
		{"a setting of PHP's", func() { e.update(t, s.ID, func(spec *SiteSpec) { spec.PHP.MemoryLimitMB = 512 }) }, []string{"reload " + php, "reload " + apache}},
		{"a variable", func() {
			e.update(t, s.ID, func(spec *SiteSpec) { spec.Env = map[string]string{"GREETING": "good morning"} })
		}, []string{"restart " + apache}},
		{"another version of PHP", func() { e.update(t, s.ID, func(spec *SiteSpec) { spec.Runtime.Version = "8.5" }) }, []string{"restart " + apache}},
		{"another site", func() { create("forum") }, []string{"restart " + apache}},
	} {
		e.Machine.ResetCalls()
		tc.change()
		var got []string
		for _, c := range e.Machine.Calls() {
			if c.Area == "units" && (c.Op == "reload" || c.Op == "restart") && (c.Target == php || c.Target == apache) {
				got = append(got, c.Op+" "+c.Target)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("after %s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// One broken site leaves the others of its account alone: their Apache
// starts without its PHP. And PHP gets a connection for every request, since
// each takes one of its processes for as long as it is open.
func TestApacheSharesNothingBetweenSites(t *testing.T) {
	c := configFor(t, testID(53), SiteSpec{Name: "blog", Stack: StackApache, Runtime: RuntimeRef{Version: "8.4"}}, SiteStatus{})
	a := apacheConfig{Account: c.Account, Port: 30000, Sites: []*siteConfig{c}, Binary: c.Binary}
	units, _, err := apacheUnits(a)
	if err != nil {
		t.Fatal(err)
	}
	unit := string(units[apacheBase(c.Account)+".service"])
	if !strings.Contains(unit, "\nWants="+c.Base+".service\n") || strings.Contains(unit, "\nRequires=") {
		t.Errorf("Apache can't start without PHP:\n%s", unit)
	}
	if conf := string(renderApacheConf(a)); strings.Contains(conf, "enablereuse") || !strings.Contains(conf, "<Proxy \"fcgi://"+c.Stem+"/\">") {
		t.Errorf("Apache keeps its connections to PHP:\n%s", conf)
	}
}

// A preview has settings of its own for PHP, and its environment names them.
func TestPreviewsHaveTheirOwnPHPSettings(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/blog.git"
	files := map[string]string{"index.php": "<?php echo 'hello';"}
	SimulateRepository(url, map[string]SimCommit{"main": {Author: "Ann", Message: "Launch", Files: files}, "feature/x": {Author: "Ann", Message: "Try", Files: files}})
	s := e.create(t, SiteSpec{Name: "blog", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}, Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url}},
		Previews: PreviewSettings{Enabled: true}}, nil)
	cs := e.MustApply(t, changeset.Request{Title: "Preview feature/x", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Preview.Name(), Scope: e.scope, Spec: modulestest.JSON(t, PreviewSpec{Site: s.ID, Branch: "feature/x"}),
	}}})
	for _, id := range []store.ID{s.ID, cs.Changes[0].ID} {
		dir := path.Join(configDirOf(id), "php.d")
		if env := e.file(t, path.Join(configDirOf(id), "env")); strings.Count(env, "php.d") != 1 || !strings.Contains(env, ":"+dir) {
			t.Errorf("the environment of %s doesn't name %s:\n%s", id, dir, env)
		}
		if ini := e.file(t, path.Join(dir, sandboxINI)); !strings.Contains(ini, "pcre.jit = 0") {
			t.Errorf("%s: %s", dir, ini)
		}
		bin := path.Join(configDirOf(id), "bin")
		if env := e.file(t, path.Join(configDirOf(id), "env")); !strings.Contains(env, "PATH=\""+bin+":") && !strings.Contains(env, "PATH="+bin+":") {
			t.Errorf("%s doesn't come first in the path of %s:\n%s", bin, id, env)
		}
		if php := e.file(t, path.Join(bin, "php")); !strings.Contains(php, "\nexec /usr/bin/php8.4 ") {
			t.Errorf("%s/php: %s", bin, php)
		}
	}
}

// A site's commands reach their programs as they were given: systemd, which
// runs them, would put variables of its own in for every $ in them. And PHP
// runs in the site's sandbox without a warning, which Composer would take
// for a failure.
func TestCommandsReachTheirProgramsWhole(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/shop.git"
	SimulateRepository(url, map[string]SimCommit{"main": {Author: "Ann", Message: "Launch", Files: map[string]string{"composer.json": "{}", "index.php": "<?php"}}})
	code := `$total = 3; echo "$total of ${MAX}, $$5";`
	s := e.create(t, SiteSpec{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}, Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url}},
		Build: BuildSettings{Commands: []string{"composer install --no-dev", "php -r '" + code + "'"}}}, nil)
	cs := e.act(t, Site.Name(), s.ID, actionDeploy, DeployInput{})
	if s = e.site(t, s.ID); s.Status.Release != "r1" {
		t.Fatalf("the site is %s on %q: %s", s.Status.Phase, s.Status.Release, s.Status.Message)
	}
	if log := e.file(t, path.Join(siteDirOf(e.slug, "shop"), "logs", "deploy-r1.log")); !strings.Contains(log, " -r "+code+" in the simulator") {
		t.Errorf("the code didn't reach PHP whole:\n%s", log)
	}

	// Without the site's settings for PHP, the sandbox would have PHP warn.
	i := slices.IndexFunc(cs.Changes[0].Steps, func(s agent.Step) bool { return s.Op == Build.Name() })
	if i < 0 {
		t.Fatalf("nothing is built: %+v", cs.Changes[0].Steps)
	}
	var in BuildInput
	if err := json.Unmarshal(modulestest.JSON(t, cs.Changes[0].Steps[i].Input), &in); err != nil {
		t.Fatal(err)
	}
	in.Run.Argv = []string{"/usr/bin/php8.4", "-v"}
	args, err := in.Run.systemdRun("racksail-run-x.service")
	if err != nil {
		t.Fatal(err)
	}
	run := system.Command{Path: "/usr/bin/systemd-run", Args: args}
	ctx := context.Background()
	if _, err := e.Machine.Backend().Exec.Run(ctx, run); err != nil {
		t.Errorf("PHP in the site's sandbox: %v", err)
	}
	if err := e.Machine.Backend().Files.Remove(ctx, path.Join(configDirOf(s.ID), "php.d", sandboxINI)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Machine.Backend().Exec.Run(ctx, run); err == nil || !strings.Contains(err.Error(), "JIT") {
		t.Errorf("PHP in the sandbox without the site's settings: %v", err)
	}
}
