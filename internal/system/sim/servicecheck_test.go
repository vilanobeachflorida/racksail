package sim

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A service whose program refuses to run with what it has doesn't start, and
// says why in its journal; what the check writes is there for the service.
func TestServiceChecks(t *testing.T) {
	ctx := context.Background()
	serviceChecksMu.RLock()
	before := serviceChecks
	serviceChecksMu.RUnlock()
	defer func() {
		serviceChecksMu.Lock()
		serviceChecks = before
		serviceChecksMu.Unlock()
	}()
	RegisterServiceCheck(func(s ServiceStart) error {
		if s.Unit != "racksail-checked.service" {
			return nil
		}
		if args := s.Args(); len(args) != 2 || args[0] != "/usr/bin/checked" || s.Directive("User") != "nobody" {
			t.Errorf("the check sees %q, run as %q", args, s.Directive("User"))
		}
		conf, err := s.ReadFile(s.Args()[1])
		if err != nil {
			return errors.New("no configuration")
		}
		s.WriteFile("/var/lib/checked/copy", conf, 0o644)
		return nil
	})
	RegisterPackage("checked", PackageInfo{Version: "1", Files: map[string]string{"/usr/bin/checked": ""}})
	defer func() {
		catalogMu.Lock()
		delete(catalog, "checked")
		catalogMu.Unlock()
	}()

	_, b := newMachine(t)
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "checked"}); err != nil {
		t.Fatal(err)
	}
	const unit = "racksail-checked.service"
	if err := b.Units.WriteUnit(ctx, unit, []byte("[Service]\nUser=nobody\nExecStart=/usr/bin/checked /etc/checked.conf\n")); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, unit); err == nil || !strings.Contains(err.Error(), "no configuration") {
		t.Errorf("a service that can't run: %v", err)
	}
	if st, _ := b.Units.Status(ctx, unit); st.ActiveState != "failed" {
		t.Errorf("it is %s", st.ActiveState)
	}
	if log := journalOf(t, b, unit); !strings.Contains(log, "no configuration") {
		t.Errorf("its journal says %q", log)
	}
	if err := b.Files.WriteFile(ctx, "/etc/checked.conf", []byte("ok"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, unit); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.Units.Status(ctx, unit); !st.Active() {
		t.Errorf("it is %s", st.ActiveState)
	}
	if got, err := b.Files.ReadFile(ctx, "/var/lib/checked/copy", 0); err != nil || string(got) != "ok" {
		t.Errorf("what the check wrote: %q, %v", got, err)
	}
}

const apacheConf = `# A server of Racksail's.
PidFile /run/x/httpd.pid
Listen 127.0.0.1:8080
LoadModule mpm_event_module /usr/lib/apache2/modules/mod_mpm_event.so
LoadModule alias_module /usr/lib/apache2/modules/mod_alias.so
ErrorLog syslog:daemon:x
Alias "/media" "/srv/media"
<Directory "/srv/media">
  Options None
</Directory>
`

// The simulated Apache refuses what the real one does, whether it's asked to
// check a configuration or started with it.
func TestApacheRefusesWhatItCantRunWith(t *testing.T) {
	ctx := context.Background()
	_, b := newMachine(t)
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "apache2"}); err != nil {
		t.Fatal(err)
	}
	const unit = "racksail-x.service"
	if err := b.Units.WriteUnit(ctx, unit, []byte("[Service]\nExecStart=/usr/sbin/apache2 -f /etc/x.conf -D FOREGROUND\n")); err != nil {
		t.Fatal(err)
	}
	run := func(conf string) string {
		t.Helper()
		if err := b.Files.WriteFile(ctx, "/etc/x.conf", []byte(conf), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		_, checked := b.Exec.Run(ctx, system.Command{Path: apachePath, Args: []string{"-t", "-f", "/etc/x.conf"}})
		started := b.Units.Restart(ctx, unit)
		if (checked == nil) != (started == nil) {
			t.Errorf("checked: %v, but started: %v", checked, started)
		}
		if started == nil {
			return ""
		}
		return started.Error()
	}
	if err := run(apacheConf); err != "" {
		t.Errorf("a good configuration: %s", err)
	}
	load := "LoadModule alias_module /usr/lib/apache2/modules/mod_alias.so\n"
	for _, tc := range []struct{ old, new, want string }{
		{load, "", "line 6 of /etc/x.conf: Invalid command 'Alias'"},
		{load, "LoadModule unixd_module /usr/lib/apache2/modules/mod_unixd.so\n", "line 5 of /etc/x.conf: Cannot load /usr/lib/apache2/modules/mod_unixd.so into server"},
		{load, "LoadModule alias_module modules/mod_alias.so\n", "Cannot load modules/mod_alias.so"},
		{load, "LoadModule alias_module\n", "LoadModule takes two arguments"},
		{"Options None", "Optionz None", "line 9 of /etc/x.conf: Invalid command 'Optionz'"},
		{"syslog:daemon:x", "/dev/stderr", "for main error log"},
		{"syslog:daemon:x", `"/proc/self/fd/2"`, "for main error log"},
		{"</Directory>\n", "", "<Directory> was not closed"},
		{"</Directory>", "</Location>", "</Location> without matching <Location> section"},
		{"Listen 127.0.0.1:8080\n", "", "no listening sockets available"},
		{"LoadModule mpm_event_module /usr/lib/apache2/modules/mod_mpm_event.so\n", "", "Invalid command 'PidFile'"},
	} {
		if !strings.Contains(apacheConf, tc.old) {
			t.Fatalf("the configuration has no %q", tc.old)
		}
		if got := run(strings.Replace(apacheConf, tc.old, tc.new, 1)); !strings.Contains(got, tc.want) {
			t.Errorf("with %q for %q: %q, want %q", tc.new, tc.old, got, tc.want)
		}
	}
}

// Packages installed together are all there before the first of their
// services starts, and one whose service doesn't start is installed all the
// same, as on a real server.
func TestPackagesServicesStartOnceAllAreUnpacked(t *testing.T) {
	ctx := context.Background()
	serviceChecksMu.RLock()
	before := serviceChecks
	serviceChecksMu.RUnlock()
	RegisterServiceCheck(func(s ServiceStart) error {
		if s.Unit != "needy.service" {
			return nil
		}
		_, err := s.ReadFile("/usr/share/needed")
		return err
	})
	RegisterPackage("needy", PackageInfo{Version: "1", Units: []string{"needy.service"}})
	RegisterPackage("zz-needed", PackageInfo{Version: "1", Files: map[string]string{"/usr/share/needed": "data"}})
	defer func() {
		serviceChecksMu.Lock()
		serviceChecks = before
		serviceChecksMu.Unlock()
		catalogMu.Lock()
		delete(catalog, "needy")
		delete(catalog, "zz-needed")
		catalogMu.Unlock()
	}()
	for _, tc := range []struct {
		install []string
		state   string
	}{{[]string{"needy", "zz-needed"}, "active"}, {[]string{"needy"}, "failed"}} {
		_, b := newMachine(t)
		var req []system.PackageRequest
		for _, p := range tc.install {
			req = append(req, system.PackageRequest{Name: p})
		}
		if err := b.Packages.Install(ctx, req...); err != nil {
			t.Fatal(err)
		}
		if got, err := b.Packages.Installed(ctx, tc.install...); err != nil || len(got) != len(tc.install) {
			t.Errorf("%v: installed %v, %v", tc.install, got, err)
		}
		if st, _ := b.Units.Status(ctx, "needy.service"); st.ActiveState != tc.state {
			t.Errorf("%v: the service is %s, want %s", tc.install, st.ActiveState, tc.state)
		}
	}
}
