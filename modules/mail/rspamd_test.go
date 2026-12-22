package mail

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// Rspamd keeps running with the configuration it has when it is reloaded
// with one it refuses, and only its log says so. So it tests what is
// written, as its own user, before it is reloaded; what it refuses never
// stays on the server, and is refused again the next time.
func TestRspamdTestsItsSettings(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "mail"})
	c := agent.NewLocal(m.Backend(), nil)
	if _, err := agent.InstallPackages.Call(ctx, c, agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: "rspamd"}}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.StartUnit.Call(ctx, c, agent.UnitInput{Name: rspamdUnit}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	const proxy, secret, extra = render.RspamdLocal + "/worker-proxy.inc", render.RspamdLocal + "/" + render.RspamdSecretFile, render.RspamdLocal + "/history_redis.conf"
	write := func(check bool, files ...ConfigFile) (agent.Result, error) {
		return WriteConfig.Call(ctx, c, WriteConfigInput{Files: files, Reload: []string{rspamdUnit}}, agent.CallOptions{Check: check})
	}
	calls := func() (tests, reloads int) {
		for _, c := range m.Calls() {
			switch {
			case c.Area == "exec" && strings.Contains(c.Target, rspamadm):
				tests++
			case c.Area == "units" && c.Op == "reload" && c.Target == rspamdUnit:
				reloads++
			}
		}
		return tests, reloads
	}
	good := []ConfigFile{file(proxy, []byte("timeout = 120;\n"), 0o644, system.Owner{}), file(secret, []byte("password = \"one\";\n"), 0o640, ownerRspamd)}
	if res, err := write(true, good...); err != nil || !res.Changed {
		t.Fatalf("check = %+v, %v", res, err)
	}
	if tests, reloads := calls(); tests+reloads != 0 {
		t.Errorf("a check had Rspamd test its settings %d times and reload %d times", tests, reloads)
	}
	if res, err := write(false, good...); err != nil || !res.Changed {
		t.Fatalf("settings Rspamd takes: %+v, %v", res, err)
	}
	if tests, reloads := calls(); tests != 1 || reloads != 1 {
		t.Errorf("Rspamd tested its settings %d times and reloaded %d times, want once each", tests, reloads)
	}
	if res, err := write(false, good...); err != nil || res.Changed {
		t.Fatalf("the same settings again: %+v, %v", res, err)
	}

	bad := []ConfigFile{
		file(secret, []byte("password = \"two\";\n"), 0o640, ownerRspamd),
		file(extra, []byte("nrows = 10;\n"), 0o644, system.Owner{}),
		file(proxy, []byte("timeout = \"120s\";\n"), 0o644, system.Owner{}),
	}
	for range 2 {
		_, err := write(false, bad...)
		if !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), "worker-proxy.inc: timeout isn't a time") {
			t.Fatalf("settings Rspamd refuses: %v", err)
		}
		files := m.Backend().Files
		for _, f := range good {
			got, err := files.ReadFile(ctx, f.Path, 0)
			if err != nil || string(got) != string(f.Content) {
				t.Errorf("%s = %q, %v; want what was there", f.Path, got, err)
			}
		}
		if st, err := files.Stat(ctx, secret); err != nil || st.Perm() != 0o640 || st.Owner != "root" || st.Group != rspamdUser {
			t.Errorf("%s is %v %s:%s, %v", secret, st.Perm(), st.Owner, st.Group, err)
		}
		if _, err := files.Stat(ctx, extra); !missing(err) {
			t.Errorf("a file that wasn't there stayed: %v", err)
		}
	}
	if tests, reloads := calls(); tests != 3 || reloads != 1 {
		t.Errorf("Rspamd tested its settings %d times and reloaded %d times, want 3 and 1", tests, reloads)
	}
	if got := drift(t, c); len(got) != 0 {
		t.Errorf("drift after refused settings = %+v", got)
	}
	// The settings the module writes pass.
	var files []ConfigFile
	written := render.WriteRspamd(render.RspamdDoc(render.Server{Hostname: "mail.example.net", Valkey: render.ValkeySocket}))
	for _, name := range slices.Sorted(maps.Keys(written)) {
		files = append(files, file(render.RspamdLocal+"/"+name, written[name], 0o644, system.Owner{}))
	}
	if _, err := write(false, files...); err != nil {
		t.Errorf("the module's settings: %v", err)
	}
}
