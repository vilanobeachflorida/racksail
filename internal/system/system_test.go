package system

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func TestSiteUnitGolden(t *testing.T) {
	sandbox := Sandbox{
		User:              "blog",
		Group:             "blog",
		BindPaths:         []string{"/srv/racksail/accounts/blog/sites/www"},
		BindReadOnlyPaths: []string{"/opt/racksail/runtimes/php/8.4.13"},
		SocketBindAllow:   []string{"tcp:9000"},
	}
	entries, err := sandbox.Entries()
	if err != nil {
		t.Fatal(err)
	}
	var u UnitFile
	u.Section("Unit").Add("Description", "Site www of blog").Add("After", "network.target")
	svc := u.Section("Service")
	svc.Add("Slice", AccountSlice("blog")).Add("ExecStart", "/opt/racksail/runtimes/php/8.4.13/sbin/php-fpm --nodaemonize")
	svc.AddEntries(entries...)
	u.Section("Install").Add("WantedBy", "multi-user.target")
	out, err := u.Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "site.service", out)
}

func TestLegacySandbox(t *testing.T) {
	entries := func(s Sandbox) map[string]string {
		t.Helper()
		list, err := s.Entries()
		if err != nil {
			t.Fatal(err)
		}
		have := map[string]string{}
		for _, e := range list {
			have[e.Key] = e.Value
		}
		return have
	}
	// Runtimes with a JIT compiler can't run without memory that is both
	// writable and executable, past their end of life as before it.
	for _, tc := range []struct {
		jit              bool
		denied, families string
	}{
		{false, "yes", "AF_UNIX AF_INET AF_INET6"},
		{true, "", "AF_UNIX AF_INET AF_INET6 AF_NETLINK"},
	} {
		have := entries(Sandbox{User: "old", AllowWriteExecute: tc.jit, Legacy: true})
		for key, want := range map[string]string{
			"MemoryDenyWriteExecute":  tc.denied,
			"RestrictAddressFamilies": tc.families,
			"ProtectProc":             "invisible",
			"ProtectSystem":           "strict",
			"NoNewPrivileges":         "yes",
			"SocketBindDeny":          "any",
			"InaccessiblePaths":       "-/run/racksail",
		} {
			if have[key] != want {
				t.Errorf("with a JIT compiler %v: %s = %q, want %q", tc.jit, key, have[key], want)
			}
		}
	}
	if have := entries(Sandbox{User: "node", AllowWriteExecute: true}); have["MemoryDenyWriteExecute"] != "" {
		t.Error("runtimes with a JIT need write-execute memory")
	}
}

func TestSandboxRejectsUnsafeInput(t *testing.T) {
	for _, s := range []Sandbox{
		{},
		{User: "root"},
		{User: "blog", Group: "root"},
		{User: "blog", BindPaths: []string{"relative"}},
		{User: "blog", BindPaths: []string{"/srv/../etc"}},
		{User: "blog", BindPaths: []string{"/srv/a b"}},
		{User: "blog", SocketBindAllow: []string{"tcp:80 tcp:443"}},
		{User: "blog", Hidden: []string{"relative"}},
		{User: "blog", Hidden: []string{"/var/lib/racksail:rw"}},
	} {
		if _, err := s.Entries(); err == nil {
			t.Errorf("Entries(%+v) should fail", s)
		}
	}
}

// What a build runs may ask for any free port, though not for one by its
// number. A service of an account's may not.
func TestSandboxWithAnyFreePort(t *testing.T) {
	for _, free := range []bool{false, true} {
		e, err := Sandbox{User: "blog", AnyFreePort: free}.Entries()
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(e, func(u UnitEntry) bool { return u.Key == "SocketBindDeny" })
		if want := map[bool]string{false: "any", true: "1-65535"}[free]; i < 0 || e[i].Value != want {
			t.Errorf("AnyFreePort %t: entries = %v", free, e)
		}
		u := UnitFile{Sections: []UnitSection{{Name: "Service", Entries: append([]UnitEntry{{"ExecStart", "/usr/bin/true"}}, e...)}}}
		unit, err := u.Render()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := CheckUnitFile("racksail-site-blog.service", unit, testUnitRules()); (err != nil) != free {
			t.Errorf("AnyFreePort %t: as a service: %v", free, err)
		}
	}
}

// A hidden directory is an empty one the workload can't write to, which
// what is bound inside it shows through.
func TestSandboxHidesDirectories(t *testing.T) {
	e, err := Sandbox{User: "blog", Hidden: []string{"/var/lib/racksail"}, BindReadOnlyPaths: []string{"/var/lib/racksail/ai/models"}}.Entries()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(e, UnitEntry{"TemporaryFileSystem", "/var/lib/racksail:ro"}) || !slices.Contains(e, UnitEntry{"BindReadOnlyPaths", "/var/lib/racksail/ai/models"}) {
		t.Errorf("entries = %v", e)
	}
	u := UnitFile{Sections: []UnitSection{{Name: "Service", Entries: append([]UnitEntry{{"ExecStart", "/usr/bin/true"}}, e...)}}}
	if _, err := u.Render(); err != nil {
		t.Error(err)
	}
}

func TestUnitRenderRejectsBadValues(t *testing.T) {
	for _, u := range []UnitFile{
		{Sections: []UnitSection{{Name: "Service", Entries: []UnitEntry{{"ExecStart", "/bin/true\nExecStartPre=/bin/evil"}}}}},
		{Sections: []UnitSection{{Name: "Service", Entries: []UnitEntry{{"Environment", `A=1\`}}}}},
		{Sections: []UnitSection{{Name: "Service", Entries: []UnitEntry{{"Bad Key", "x"}}}}},
		{Sections: []UnitSection{{Name: "Ser]vice"}}},
	} {
		if _, err := u.Render(); err == nil {
			t.Errorf("Render should refuse %+v", u)
		}
	}
}

func TestAptSourceGolden(t *testing.T) {
	src := AptSource{
		Name:       "php",
		URIs:       []string{"https://packages.sury.org/php/"},
		Suites:     []string{"trixie"},
		Components: []string{"main"},
		Key:        []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nexample\n-----END PGP PUBLIC KEY BLOCK-----\n"),
		Packages:   []string{"php*", "libapache2-mod-php*"},
	}
	files, err := src.Render()
	if err != nil {
		t.Fatal(err)
	}
	if files.SourcesPath != "/etc/apt/sources.list.d/racksail-php.sources" || files.KeyPath != "/etc/apt/keyrings/racksail-php.asc" || files.KeyPath != src.KeyPath() {
		t.Errorf("paths = %+v", files)
	}
	golden(t, "racksail-php.sources", files.Sources)
	golden(t, "racksail-php.pref", files.Prefs)

	bad := src
	bad.URIs = []string{"http://packages.sury.org/php/"}
	if err := bad.Validate(); err == nil {
		t.Error("plain http sources must be refused")
	}
	bad = src
	bad.Packages = nil
	if err := bad.Validate(); err == nil {
		t.Error("a source must say which packages it provides")
	}
}

func TestArchiveValidate(t *testing.T) {
	good := Archive{URL: "https://nodejs.org/dist/v22.11.0/node-v22.11.0-linux-x64.tar.xz", SHA256: strings.Repeat("a", 64), Size: 30 << 20, Format: "tar.xz", Dest: "/opt/racksail/runtimes/node/22.11.0", StripComponents: 1}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Archive){
		func(a *Archive) { a.URL = "ftp://example.test/x.tar.gz" },
		func(a *Archive) { a.SHA256 = "ABC" },
		func(a *Archive) { a.Size = 0 },
		func(a *Archive) { a.Format = "rar" },
		func(a *Archive) { a.Dest = "/opt/racksail/../etc" },
	} {
		a := good
		mutate(&a)
		if err := a.Validate(); err == nil {
			t.Errorf("Validate(%+v) should fail", a)
		}
	}
}

func TestBackendCheck(t *testing.T) {
	err := (&Backend{Name: "partial"}).Check()
	if err == nil || !strings.Contains(err.Error(), "facts") || !strings.Contains(err.Error(), "exec") {
		t.Errorf("Check = %v", err)
	}
}

func TestCommandValidate(t *testing.T) {
	if err := (Command{Path: "/usr/sbin/useradd", Args: []string{"--uid", "20001", "blog"}}).Validate(); err != nil {
		t.Error(err)
	}
	for _, c := range []Command{
		{Path: "useradd"},
		{Path: "/usr/sbin/../sbin/useradd"},
		{Path: "/bin/echo", Args: []string{"a\x00b"}},
		{Path: "/bin/echo", Env: []string{"NOEQUALS"}},
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("Validate(%+v) should fail", c)
		}
	}
}

// A program says why it failed at the end of what it prints, which may be a
// lot, so that is what its error keeps most of.
func TestExitErrorKeepsTheEnd(t *testing.T) {
	short := strings.Repeat("x", errorStart+errorEnd)
	if got := (&ExitError{Program: "/usr/bin/tool", ExitCode: 2, Stderr: "\n" + short + "\n"}).Error(); got != "/usr/bin/tool exited with status 2: "+short {
		t.Errorf("a message with room for it became %q", got)
	}
	long := "mysqld starts up" + strings.Repeat("ü", 2000) + "the disk is full"
	got := (&ExitError{Program: "/usr/bin/tool", ExitCode: 2, Stderr: long + "\n"}).Error()
	if !strings.HasPrefix(got, "/usr/bin/tool exited with status 2: mysqld starts up") || !strings.HasSuffix(got, "the disk is full") || !strings.Contains(got, " ... ") {
		t.Errorf("a long message became %q", got)
	}
	if len(got) > 1000 || !utf8.ValidString(got) {
		t.Errorf("a long message became %d bytes, valid text: %v", len(got), utf8.ValidString(got))
	}
	if got := (&ExitError{Program: "/usr/bin/tool", ExitCode: -1, Signal: syscall.SIGKILL}).Error(); got != "/usr/bin/tool was ended by signal 9 (killed)" {
		t.Errorf("a program that was killed became %q", got)
	}
}

func TestNames(t *testing.T) {
	if !ValidUnitName("racksail-site-blog.service") || !ValidUnitName("racksail-accounts-blog.slice") || !ValidUnitName("site@www.service") {
		t.Error("valid unit names rejected")
	}
	if ValidUnitName("../etc/passwd") || ValidUnitName("noext") {
		t.Error("invalid unit names accepted")
	}
	if !(SetRef{Family: "inet", Table: "racksail", Set: "bans"}).Valid() || (SetRef{Family: "inet", Table: "filter", Set: "x"}).Valid() {
		t.Error("set reference validation is wrong")
	}
	if got := AccountSubIDs(20001); got.Start != 1_065_536 || got.Count != 65_536 {
		t.Errorf("AccountSubIDs = %+v", got)
	}
	if !ValidSysctlKey("net.ipv4.tcp_congestion_control") || ValidSysctlKey("../../etc") {
		t.Error("sysctl key validation is wrong")
	}
}
