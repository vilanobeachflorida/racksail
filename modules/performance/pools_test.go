package performance

import (
	"context"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// While the module is on, a site's pool writes its access log beside PHP's
// errors; a pool whose errors go anywhere else is left as it is, and so is
// every pool once the module is off.
func TestPoolWritesItsAccessLogWhileOn(t *testing.T) {
	e := newEnv(t)
	pool := func(errLog any) map[string]any {
		doc := map[string]any{"listen": "/run/racksail-sites/acme-shop/php.sock", "pm": "ondemand", "pm.max_children": 5}
		if errLog != nil {
			doc["php_admin_value[error_log]"] = errLog
		}
		return doc
	}
	patch := func(doc map[string]any) map[string]any {
		t.Helper()
		p := &hooks.ConfigPatch{Service: "phpfpm", Config: doc}
		if err := e.m.patchPool(context.Background(), p); err != nil {
			t.Fatal(err)
		}
		return p.Config
	}

	got := patch(pool("/home/acme/sites/shop/logs/php-error.log"))
	if got["access.log"] != "/home/acme/sites/shop/logs/php-access.log" {
		t.Errorf("the access log: %v", got["access.log"])
	}
	if got["access.format"] != `"`+accessFormat+`"` {
		t.Errorf("the access log's format: %v", got["access.format"])
	}
	for _, errLog := range []any{nil, "logs/php-error.log", "/var/log/php-error.log", 42} {
		if got := patch(pool(errLog)); len(got) != len(pool(errLog)) {
			t.Errorf("a pool whose errors go to %v: %v", errLog, got)
		}
	}

	e.TurnOff(t, moduleID)
	if got := patch(pool("/home/acme/sites/shop/logs/php-error.log")); len(got) != 4 {
		t.Errorf("the module is off, and the pool is %v", got)
	}
}

// Web hosting writes a PHP site's pool with its access log while the module
// is on, which the module then reads, and writes it again without the log
// once the module is turned off, and with it once it is back on.
func TestWebHostingsPoolsWriteTheAccessLog(t *testing.T) {
	ctx := context.Background()
	e, m, scope, slug := webEnv(t)
	cs := e.MustApply(t, changeset.Request{Title: "Create shop", Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: kindSite, Scope: scope,
		Spec: modulestest.JSON(t, map[string]any{"name": "shop", "stack": "php", "domains": []map[string]any{{"name": "shop.example.com"}}})}}})
	site := cs.Changes[0].ID
	conf := path.Join(system.GeneratedDir, "web", string(site), "php-fpm.conf")
	logFile := path.Join(siteDirOf(slug, "shop"), "logs", accessLogName)
	lines := []string{"access.log = " + logFile, `access.format = "` + accessFormat + `"`}
	poolSays(t, e, conf, true, lines...)

	// PHP-FPM writes what it answered, as the module's format has it, and a
	// round reads it from where it got to.
	files := e.Machine.Backend().Files
	if err := e.Machine.Backend().Units.Start(ctx, "racksail-site-"+slug+"-shop.service"); err != nil {
		t.Fatal(err)
	}
	if err := m.Round(ctx); err != nil {
		t.Fatal(err)
	}
	log, err := files.ReadFile(ctx, logFile, 8<<20)
	if err != nil {
		t.Fatalf("PHP-FPM wrote no access log: %v", err)
	}
	written := strings.Split(strings.TrimSuffix(string(log), "\n"), "\n")
	for _, line := range written {
		if _, ok := parseAccessLine(line); !ok {
			t.Fatalf("a line the module can't read: %q", line)
		}
	}
	if len(written) == 0 || written[0] == "" {
		t.Fatal("the access log is empty")
	}
	if info, err := files.Stat(ctx, logFile); err != nil || info.Owner != slug {
		t.Errorf("the access log belongs to %+v, %v", info, err)
	}
	if err := m.Round(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := m.store().State(ctx, site)
	if err != nil {
		t.Fatal(err)
	}
	if st.PHPLog < int64(len(log)) {
		t.Errorf("the round read the access log up to %d of %d bytes", st.PHPLog, len(log))
	}

	// The reconcile queue runs, as in the panel, so the sites the module
	// asks to have written again are.
	queue, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Runner.Run(queue, time.Hour)
	}()
	t.Cleanup(func() {
		stop()
		<-done
	})
	e.TurnOff(t, moduleID)
	poolSays(t, e, conf, false, lines...)
	e.TurnOn(t, moduleID)
	poolSays(t, e, conf, true, lines...)
}

// poolSays waits for a pool's settings to have every line, or none of
// them, since web hosting writes pools again on its own time once the
// module is turned on or off.
func poolSays(t *testing.T, e *modulestest.Env, name string, want bool, lines ...string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		data, err := e.Machine.Backend().Files.ReadFile(context.Background(), name, 1<<20)
		found := 0
		for _, line := range lines {
			if strings.Contains(string(data), line+"\n") {
				found++
			}
		}
		if err == nil && (want && found == len(lines) || !want && found == 0) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pool, wanting %v of %q: %v\n%s", want, lines, err, data)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
