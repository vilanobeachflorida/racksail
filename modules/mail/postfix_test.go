package mail

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// Postfix's master runs as root and starts what master.cf names, from the
// directories main.cf names: /etc/postfix takes nothing but what
// ConfigurePostfix renders from settings that decide nothing about what
// runs as root.

// postfixSim is a simulated server with Postfix installed and running.
func postfixSim(t *testing.T) (context.Context, *sim.Machine, *agent.Local) {
	t.Helper()
	if err := agent.Err(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "mail"})
	c := agent.NewLocal(m.Backend(), nil)
	if _, err := agent.InstallPackages.Call(ctx, c, agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: "postfix"}}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.StartUnit.Call(ctx, c, agent.UnitInput{Name: postfixUnit}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	return ctx, m, c
}

// testPostfix is Postfix's configuration as the module renders it.
func testPostfix() PostfixInput {
	srv := render.Server{
		Hostname: "mail.example.net", MessageSizeBytes: 50 << 20, Chain: render.SnakeoilChain, Key: render.SnakeoilKey,
		Transports: []render.Transport{{Name: "smtp-mail1", Address: "203.0.113.25", HELO: "mx1.example.net"}},
	}
	return postfixInput(render.MainDoc(srv), render.MasterDoc(srv), []string{"203.0.113.25", "fe80::1%eth0", "2001:db8::25"})
}

// reloads counts Postfix's reloads.
func reloads(m *sim.Machine) int {
	n := 0
	for _, c := range m.Calls() {
		if c.Area == "units" && c.Op == "reload" && c.Target == postfixUnit {
			n++
		}
	}
	return n
}

func TestPostfixTakesNoRawFiles(t *testing.T) {
	ctx, m, c := postfixSim(t)
	evil := []byte("daemon_directory = /opt/racksail/x\n")
	for _, p := range []string{render.PostfixDir + "/main.cf", render.PostfixDir + "/master.cf", render.PostfixDir + "/postfix-script", render.SASLDir + "/smtpd.conf"} {
		if _, err := agent.WriteFile.Call(ctx, c, agent.WriteFileInput{Path: p, Content: evil, Mode: 0o755}, agent.CallOptions{}); err == nil {
			t.Errorf("WriteFile wrote %s", p)
		}
	}
	in := WriteConfigInput{Files: []ConfigFile{{Path: render.PostfixDir + "/main.cf", Content: evil, Mode: 0o644}}, Restart: []string{postfixUnit}}
	if _, err := WriteConfig.Call(ctx, c, in, agent.CallOptions{}); err == nil {
		t.Error("mail.WriteConfig wrote main.cf")
	}
	if _, err := agent.EnsureDir.Call(ctx, c, agent.EnsureDirInput{Path: render.PostfixDir + "/dynamicmaps.cf.d", Mode: 0o755}, agent.CallOptions{}); err == nil {
		t.Error("EnsureDir made a directory in /etc/postfix")
	}
	if _, err := agent.RemovePath.Call(ctx, c, agent.RemovePathInput{Path: render.PostfixDir, Recursive: true}, agent.CallOptions{}); err == nil {
		t.Error("RemovePath removed /etc/postfix")
	}
	if data, err := m.Backend().Files.ReadFile(ctx, render.PostfixDir+"/main.cf", 0); err == nil && bytes.Contains(data, []byte("daemon_directory")) {
		t.Errorf("main.cf = %s", data)
	}
}

// What would have Postfix run something of the panel's as root is
// refused before anything is written: a setting naming its directories,
// programs, environment or users, and a service running anything but
// Postfix's own daemons, or one as root that drops root's privileges.
func TestConfigurePostfixRefusesRoot(t *testing.T) {
	ctx, m, c := postfixSim(t)
	for what, change := range map[string]func(in *PostfixInput){
		"daemon_directory":       func(in *PostfixInput) { in.Main["daemon_directory"] = "/opt/racksail/x" },
		"command_directory":      func(in *PostfixInput) { in.Main["command_directory"] = "/opt/racksail/x" },
		"meta_directory":         func(in *PostfixInput) { in.Main["meta_directory"] = "/opt/racksail/x" },
		"shlib_directory":        func(in *PostfixInput) { in.Main["shlib_directory"] = "/opt/racksail/x" },
		"import_environment":     func(in *PostfixInput) { in.Main["import_environment"] = "LD_PRELOAD=/opt/racksail/x/evil.so" },
		"mail_owner":             func(in *PostfixInput) { in.Main["mail_owner"] = "root" },
		"virtual_uid_maps":       func(in *PostfixInput) { in.Main["virtual_uid_maps"] = "static:0" },
		"cyrus_sasl_config_path": func(in *PostfixInput) { in.Main["cyrus_sasl_config_path"] = "/opt/racksail/x" },
		"a multi-line value":     func(in *PostfixInput) { in.Main["myhostname"] = "mail.example.net\ndaemon_directory = /opt/racksail/x" },
		"an option's directory": func(in *PostfixInput) {
			setService(in, "smtp/unix", func(s *PostfixService) { s.Options = map[string]string{"daemon_directory": "/x"} })
		},
		"pipe": func(in *PostfixInput) { setService(in, "smtp/unix", func(s *PostfixService) { s.Command = "pipe" }) },
		"a program by path": func(in *PostfixInput) {
			setService(in, "smtp/unix", func(s *PostfixService) { s.Command = "../../../../opt/racksail/x/evil" })
		},
		"a daemon's debugger":     func(in *PostfixInput) { setService(in, "smtp/unix", func(s *PostfixService) { s.Command = "smtp -D" }) },
		"root's privileges kept":  func(in *PostfixInput) { setService(in, "smtp/unix", func(s *PostfixService) { s.Unpriv = "n" }) },
		"a service of no type":    func(in *PostfixInput) { in.Services["evil"] = in.Services["smtp/unix"] },
		"an address that isn't":   func(in *PostfixInput) { in.OwnAddresses = append(in.OwnAddresses, "203.0.113.0/24 OK") },
		"the guarded options too": func(in *PostfixInput) { setService(in, "submission/inet", func(s *PostfixService) { s.Options = nil }) },
	} {
		in := testPostfix()
		change(&in)
		if _, err := ConfigurePostfix.Call(ctx, c, in, agent.CallOptions{}); err == nil {
			t.Errorf("ConfigurePostfix took %s", what)
		}
	}
	if _, err := m.Backend().Files.Stat(ctx, render.PostfixDir+"/main.cf"); err == nil {
		t.Error("a refused configuration wrote main.cf")
	}
}

// WriteConfig, which writes the mail services' other files, takes none of
// Postfix's, whatever they hold, Racksail's own main.cf included, nor does
// the generic WriteFile: what root's Postfix runs and loads is
// ConfigurePostfix's alone to write.
func TestWriteConfigTakesNoPostfixFile(t *testing.T) {
	ctx, m, c := postfixSim(t)
	main := render.WriteMain(render.MainDoc(render.Server{Hostname: "mail.example.com"}))
	refused := map[string]ConfigFile{
		"another daemon directory": {Path: render.PostfixDir + "/main.cf", Content: []byte("daemon_directory = /srv/racksail/x\n"), Mode: 0o644},
		"a preloaded library":      {Path: render.PostfixDir + "/master.cf", Content: []byte("smtp inet n - n - - smtpd -o import_environment=LD_PRELOAD=/x.so\n"), Mode: 0o644},
		"Postfix's map libraries":  {Path: render.PostfixDir + "/dynamicmaps.cf", Content: []byte("x /srv/racksail/x.so dict_x_open\n"), Mode: 0o644},
		"a table of root's file":   {Path: render.PostfixDir + "/main.cf", Content: []byte("smtp_sasl_password_maps = texthash:/var/lib/racksail-agent/cluster.json\n"), Mode: 0o644},
		"Racksail's main.cf":       {Path: render.PostfixDir + "/main.cf", Content: main, Mode: 0o644},
	}
	for name, f := range refused {
		if err := (WriteConfigInput{Files: []ConfigFile{f}}).Validate(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := ConfigurePostfix.Call(ctx, c, testPostfix(), agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	written, _ := m.Backend().Files.ReadFile(ctx, render.PostfixDir+"/main.cf", 1<<20)
	if _, err := agent.WriteFile.Call(ctx, c, agent.WriteFileInput{Path: render.PostfixDir + "/main.cf", Content: []byte("daemon_directory = /srv/racksail/x\n"), Mode: 0o644}, agent.CallOptions{}); !errors.Is(err, agent.ErrInvalidInput) {
		t.Errorf("the generic WriteFile on main.cf: %v", err)
	}
	if got, _ := m.Backend().Files.ReadFile(ctx, render.PostfixDir+"/main.cf", 1<<20); !bytes.Equal(got, written) {
		t.Errorf("main.cf now says %q", got)
	}
}

// A panel that was broken into can't have Postfix run a command of its
// choosing as root, or with a group that is as good as root, through
// ConfigurePostfix: no pipe or spawn service, which run what master.cf
// names as a user it names, whether port 25's local delivery, a transport
// main.cf sends everything to or a port anyone connects to, and no table
// whose library reads settings that load a module, such as a MySQL table
// of aliases local opens as root, or one of a file root keeps from the
// panel. Nothing is written, and Postfix isn't reloaded.
func TestConfigurePostfixRunsNoCommandOfThePanels(t *testing.T) {
	ctx, m, c := postfixSim(t)
	if _, err := ConfigurePostfix.Call(ctx, c, testPostfix(), agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	files := m.Backend().Files
	master, _ := files.ReadFile(ctx, render.PostfixDir+"/master.cf", 1<<20)
	main, _ := files.ReadFile(ctx, render.PostfixDir+"/main.cf", 1<<20)
	reloaded := reloads(m)
	service := func(command string) PostfixService {
		return PostfixService{Private: "-", Unpriv: "n", Chroot: "n", Wakeup: "-", MaxProc: "-", Command: command}
	}
	for what, change := range map[string]func(in *PostfixInput){
		"local through pipe as the disk group": func(in *PostfixInput) {
			in.Services["local/unix"] = service("pipe flags=R user=nobody:disk argv=/usr/bin/dd if=/srv/racksail/x of=/dev/sda")
		},
		"a transport through pipe with Docker's group": func(in *PostfixInput) {
			in.Services["evil/unix"] = service("pipe flags=R user=nobody:docker argv=/usr/bin/docker run --rm --privileged -v /:/h debian chroot /h sh /h/srv/racksail/x.sh")
			in.Main["default_transport"] = "evil"
		},
		"a spawn service": func(in *PostfixInput) {
			in.Services["127.0.0.1:9999/inet"] = service("spawn user=nobody:disk argv=/bin/sh /srv/racksail/x.sh")
		},
		"aliases from MySQL":     func(in *PostfixInput) { in.Main["alias_maps"] = "mysql:/etc/postfix/racksail-aliases.cf" },
		"MySQL behind the proxy": func(in *PostfixInput) { in.Main["smtpd_sender_login_maps"] = "proxy:mysql:/etc/postfix/racksail-x.cf" },
		"a table pieced together": func(in *PostfixInput) {
			in.Main["part"] = "my"
			in.Main["transport_maps"] = "${part}sql:/etc/postfix/racksail-x.cf"
		},
		"relay passwords of root's file": func(in *PostfixInput) {
			in.Main["smtp_sasl_password_maps"] = "texthash:/var/lib/racksail-agent/cluster.json"
		},
		"an LDAP table a service opens": func(in *PostfixInput) {
			setService(in, "smtp/unix", func(s *PostfixService) {
				s.Options = map[string]string{"smtp_tls_policy_maps": "ldap:/etc/postfix/racksail-x.cf"}
			})
		},
	} {
		in := testPostfix()
		change(&in)
		for _, check := range []bool{true, false} {
			if _, err := ConfigurePostfix.Call(ctx, c, in, agent.CallOptions{Check: check}); !errors.Is(err, agent.ErrInvalidInput) {
				t.Errorf("%s, check %v: %v", what, check, err)
			}
		}
	}
	if got, _ := files.ReadFile(ctx, render.PostfixDir+"/master.cf", 1<<20); !bytes.Equal(got, master) {
		t.Errorf("master.cf now says %q", got)
	}
	if got, _ := files.ReadFile(ctx, render.PostfixDir+"/main.cf", 1<<20); !bytes.Equal(got, main) {
		t.Errorf("main.cf now says %q", got)
	}
	if n := reloads(m); n != reloaded {
		t.Errorf("Postfix reloaded %d times, want %d", n, reloaded)
	}
}

// setService changes one of the input's services.
func setService(in *PostfixInput, name string, change func(s *PostfixService)) {
	s := in.Services[name]
	change(&s)
	in.Services[name] = s
}

func TestConfigurePostfix(t *testing.T) {
	ctx, m, c := postfixSim(t)
	in := testPostfix()
	files := m.Backend().Files
	check, err := ConfigurePostfix.Call(ctx, c, in, agent.CallOptions{Check: true})
	if err != nil || !check.Changed {
		t.Fatalf("check = %+v, %v; want a change", check, err)
	}
	if _, err := files.Stat(ctx, render.SASLDir); err == nil {
		t.Fatal("check mode made Cyrus SASL's directory")
	}
	first, err := ConfigurePostfix.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || !first.Changed {
		t.Fatalf("apply = %+v, %v; want a change", first, err)
	}
	for _, f := range in.files() {
		got, err := files.ReadFile(ctx, f.path, 0)
		if err != nil || !bytes.Equal(got, f.content) {
			t.Errorf("%s = %q, %v", f.path, got, err)
		}
		if info, err := files.Stat(ctx, f.path); err != nil || info.Perm() != 0o644 || info.Owner != "root" || info.Group != "root" {
			t.Errorf("%s is %v %s:%s, %v", f.path, info.Perm(), info.Owner, info.Group, err)
		}
	}
	main, _ := files.ReadFile(ctx, render.PostfixDir+"/main.cf", 0)
	if !strings.Contains(string(main), "myhostname = mail.example.net\n") || !strings.Contains(string(main), "cyrus_sasl_config_path = "+render.SASLDir+"\n") {
		t.Errorf("main.cf = %s", main)
	}
	table, _ := files.ReadFile(ctx, render.OwnAddressesTable, 0)
	if !strings.Contains(string(table), "203.0.113.25/32 REJECT") || !strings.Contains(string(table), "2001:db8::25/128 REJECT") || strings.Contains(string(table), "fe80") {
		t.Errorf("the server's own addresses = %s", table)
	}
	if n := reloads(m); n != 1 {
		t.Errorf("Postfix reloaded %d times, want once", n)
	}
	again, err := ConfigurePostfix.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || again.Changed {
		t.Fatalf("second apply = %+v, %v; want nothing to change", again, err)
	}
	if n := reloads(m); n != 1 {
		t.Errorf("Postfix reloaded %d times, want once", n)
	}

	// A file changed by hand is drift, which writing it again puts right.
	if err := files.WriteFile(ctx, render.PostfixDir+"/main.cf", []byte("daemon_directory = /opt/racksail/x\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if got := drift(t, c); len(got) != 1 || got[0].Target != render.PostfixDir+"/main.cf" || got[0].Reason != "changed" {
		t.Errorf("drift = %+v, want main.cf changed", got)
	}
	if fixed, err := ConfigurePostfix.Call(ctx, c, in, agent.CallOptions{}); err != nil || !fixed.Changed {
		t.Fatalf("putting main.cf back = %+v, %v", fixed, err)
	}
	if got := drift(t, c); len(got) != 0 {
		t.Errorf("drift after putting main.cf back = %+v", got)
	}

	// Removing the module takes away the files Racksail adds, and leaves
	// Postfix's own to purging its package.
	removed, err := RemovePostfixFiles.Call(ctx, c, NoInput{}, agent.CallOptions{})
	if err != nil || !removed.Changed {
		t.Fatalf("removing = %+v, %v; want a change", removed, err)
	}
	for _, p := range postfixOwnFiles {
		if _, err := files.Stat(ctx, p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
	if _, err := files.Stat(ctx, render.PostfixDir+"/main.cf"); err != nil {
		t.Errorf("main.cf went too: %v", err)
	}
	if again, err := RemovePostfixFiles.Call(ctx, c, NoInput{}, agent.CallOptions{}); err != nil || again.Changed {
		t.Errorf("removing again = %+v, %v; want nothing to change", again, err)
	}
	// Nothing ConfigurePostfix wrote is drift once it's gone, main.cf
	// included when purging Postfix's package takes it.
	if err := files.Remove(ctx, render.PostfixDir+"/main.cf"); err != nil {
		t.Fatal(err)
	}
	if got := drift(t, c); len(got) != 0 {
		t.Errorf("drift after removing the module = %+v", got)
	}
	for _, f := range in.files() {
		if !slices.Contains(postfixFiles, f.path) {
			t.Errorf("RemovePostfixFiles doesn't forget %s", f.path)
		}
	}
}

// drift is what the agent finds changed on the machine.
func drift(t *testing.T, c agent.Client) []agent.Drift {
	t.Helper()
	report, err := agent.CheckDrift.Call(context.Background(), c, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return report.Drift
}
