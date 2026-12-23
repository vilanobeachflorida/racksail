package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// Cyrus's master runs as root until it has bound its services and becomes
// the user imapd.conf names: imapd.conf and cyrus.conf take nothing but
// what ConfigureCyrus renders from settings and entries that decide
// nothing about what runs as root.

// cyrusSim is a simulated server with Cyrus installed and running.
func cyrusSim(t *testing.T) (context.Context, *sim.Machine, *agent.Local) {
	t.Helper()
	if err := agent.Err(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "mail"})
	c := agent.NewLocal(m.Backend(), nil)
	if _, err := agent.InstallPackages.Call(ctx, c, agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: "cyrus-imapd"}}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.StartUnit.Call(ctx, c, agent.UnitInput{Name: cyrusUnit}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	return ctx, m, c
}

// testCyrus is Cyrus's configuration as the module renders it.
func testCyrus() CyrusInput {
	srv := render.Server{Hostname: "mail.example.net", Chain: render.OwnChain, Key: render.OwnKey, POP3: true, JMAP: true}
	return cyrusInput(render.IMAPDDoc(srv), render.CyrusDoc(srv), "sieve-secret", "jmap-secret")
}

// setEntry changes one of the input's entries of cyrus.conf.
func setEntry(entries map[string]CyrusEntry, name string, change func(e *CyrusEntry)) {
	e := entries[name]
	if e.Options = maps.Clone(e.Options); e.Options == nil {
		e.Options = map[string]string{}
	}
	change(&e)
	entries[name] = e
}

// cyrusCalls counts the restarts of Cyrus and the signals sent to it.
func cyrusCalls(m *sim.Machine) (restarts, signals int) {
	for _, c := range m.Calls() {
		if c.Area != "units" || c.Target != cyrusUnit {
			continue
		}
		switch c.Op {
		case "restart":
			restarts++
		case "kill":
			signals++
		}
	}
	return restarts, signals
}

func TestCyrusTakesNoRawFiles(t *testing.T) {
	ctx, m, c := cyrusSim(t)
	evil := map[string][]byte{
		render.IMAPDConf: []byte("cyrus_user: root\nmaster_pid_file: /etc/shadow\n"),
		render.CyrusConf: []byte("START {\n  evil cmd=\"/srv/racksail/x/evil\"\n}\n"),
	}
	for p, content := range evil {
		if _, err := agent.WriteFile.Call(ctx, c, agent.WriteFileInput{Path: p, Content: content, Mode: 0o644}, agent.CallOptions{}); err == nil {
			t.Errorf("WriteFile wrote %s", p)
		}
		in := WriteConfigInput{Files: []ConfigFile{{Path: p, Content: content, Mode: 0o644}}, Restart: []string{cyrusUnit}}
		if _, err := WriteConfig.Call(ctx, c, in, agent.CallOptions{}); err == nil {
			t.Errorf("mail.WriteConfig wrote %s", p)
		}
		if _, err := agent.RemovePath.Call(ctx, c, agent.RemovePathInput{Path: p}, agent.CallOptions{}); err == nil {
			t.Errorf("RemovePath took %s", p)
		}
		if _, err := m.Backend().Files.Stat(ctx, p); err == nil {
			t.Errorf("%s was written", p)
		}
	}
}

// What would have Cyrus run something of the panel's as root, or as
// anyone but the cyrus user, is refused before anything is written.
func TestConfigureCyrusRefusesRoot(t *testing.T) {
	ctx, m, c := cyrusSim(t)
	for what, change := range map[string]func(in *CyrusInput){
		"cyrus_user":                 func(in *CyrusInput) { in.Settings["cyrus_user"] = "root" },
		"a service's cyrus_user":     func(in *CyrusInput) { in.Settings["imap_cyrus_user"] = "root" },
		"cyrus_group":                func(in *CyrusInput) { in.Settings["cyrus_group"] = "root" },
		"master_pid_file":            func(in *CyrusInput) { in.Settings["master_pid_file"] = "/etc/cron.d/racksail" },
		"master_ready_file":          func(in *CyrusInput) { in.Settings["master_ready_file"] = "/etc/cron.d/racksail" },
		"debug_command":              func(in *CyrusInput) { in.Settings["debug_command"] = "/srv/racksail/x/evil %s %d %d" },
		"annotation_callout":         func(in *CyrusInput) { in.Settings["annotation_callout"] = "/srv/racksail/x/evil" },
		"notify_external":            func(in *CyrusInput) { in.Settings["notify_external"] = "/srv/racksail/x/evil" },
		"sendmail":                   func(in *CyrusInput) { in.Settings["sendmail"] = "/srv/racksail/x/evil" },
		"the senders' passwords":     func(in *CyrusInput) { in.Settings["smtp_auth_password"] = "mine" },
		"an include":                 func(in *CyrusInput) { in.Settings["@include"] = "/srv/racksail/x/imapd.conf" },
		"a multi-line value":         func(in *CyrusInput) { in.Settings["servername"] = "mail.example.net\ncyrus_user: root" },
		"a password with a new line": func(in *CyrusInput) { in.SievePassword = "secret\ncyrus_user: root" },
		"a start that isn't recovery": func(in *CyrusInput) {
			setEntry(in.Start, "recover", func(e *CyrusEntry) { e.Cmd = "squatter" })
		},
		"another start": func(in *CyrusInput) {
			in.Start["evil"] = CyrusEntry{Cmd: "ctl_cyrusdb -c"}
		},
		"a program by path": func(in *CyrusInput) {
			setEntry(in.Services, "imap", func(e *CyrusEntry) { e.Cmd = "/srv/racksail/x/imapd" })
		},
		"a program that isn't Cyrus's": func(in *CyrusInput) {
			setEntry(in.Services, "imap", func(e *CyrusEntry) { e.Cmd = "sh -c id" })
		},
		"another imapd.conf": func(in *CyrusInput) {
			setEntry(in.Services, "imap", func(e *CyrusEntry) { e.Cmd = "imapd -C /srv/racksail/x/imapd.conf" })
		},
		"another imapd.conf among flags": func(in *CyrusInput) {
			setEntry(in.Services, "imap", func(e *CyrusEntry) { e.Cmd = "imapd -sC x" })
		},
		"an argument that's a path": func(in *CyrusInput) {
			setEntry(in.Events, "tlsprune", func(e *CyrusEntry) { e.Cmd = "tls_prune /srv/racksail/x" })
		},
		"a socket outside the spool": func(in *CyrusInput) {
			setEntry(in.Services, "lmtpunix", func(e *CyrusEntry) { e.Options["listen"] = "/etc/shadow" })
		},
		"a socket climbing out of the spool": func(in *CyrusInput) {
			setEntry(in.Services, "lmtpunix", func(e *CyrusEntry) { e.Options["listen"] = render.SpoolDir + "/../../../etc/shadow" })
		},
		"a setting entries don't have": func(in *CyrusInput) {
			setEntry(in.Services, "imap", func(e *CyrusEntry) { e.Options["env"] = "LD_PRELOAD=/srv/racksail/x/evil.so" })
		},
		"a setting of another section": func(in *CyrusInput) {
			setEntry(in.Events, "tlsprune", func(e *CyrusEntry) { e.Options["listen"] = "imap" })
		},
		"a value with a space": func(in *CyrusInput) {
			setEntry(in.Services, "imap", func(e *CyrusEntry) { e.Options["maxchild"] = "1 listen=/etc/shadow" })
		},
		"no services": func(in *CyrusInput) { in.Services = nil },
	} {
		in := testCyrus()
		in.Settings = maps.Clone(in.Settings)
		change(&in)
		if _, err := ConfigureCyrus.Call(ctx, c, in, agent.CallOptions{}); err == nil {
			t.Errorf("ConfigureCyrus took %s", what)
		}
	}
	for _, p := range []string{render.IMAPDConf, render.CyrusConf} {
		if _, err := m.Backend().Files.Stat(ctx, p); err == nil {
			t.Errorf("a refused configuration wrote %s", p)
		}
	}
	if restarts, signals := cyrusCalls(m); restarts+signals != 0 {
		t.Errorf("a refused configuration restarted Cyrus %d times and signaled it %d times", restarts, signals)
	}
}

func TestConfigureCyrus(t *testing.T) {
	ctx, m, c := cyrusSim(t)
	in := testCyrus()
	files := m.Backend().Files
	check, err := ConfigureCyrus.Call(ctx, c, in, agent.CallOptions{Check: true})
	if err != nil || !check.Changed {
		t.Fatalf("check = %+v, %v; want a change", check, err)
	}
	if _, err := files.Stat(ctx, render.IMAPDConf); err == nil {
		t.Fatal("check mode wrote imapd.conf")
	}
	first, err := ConfigureCyrus.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || !first.Changed {
		t.Fatalf("apply = %+v, %v; want a change", first, err)
	}
	for _, f := range in.files() {
		got, err := files.ReadFile(ctx, f.path, 0)
		if err != nil || !bytes.Equal(got, f.content) {
			t.Errorf("%s = %q, %v", f.path, got, err)
		}
		if info, err := files.Stat(ctx, f.path); err != nil || info.Perm() != f.perm || info.Owner != "root" || info.Group != f.group {
			t.Errorf("%s is %v %s:%s, %v", f.path, info.Perm(), info.Owner, info.Group, err)
		}
	}
	imapd, _ := files.ReadFile(ctx, render.IMAPDConf, 0)
	if !strings.Contains(string(imapd), "smtp_auth_password: sieve-secret\n") || !strings.Contains(string(imapd), render.JMAPService+"_smtp_auth_password: jmap-secret\n") {
		t.Errorf("imapd.conf lacks the senders' passwords:\n%s", imapd)
	}
	if info, _ := files.Stat(ctx, render.IMAPDConf); info.Perm()&0o007 != 0 {
		t.Errorf("imapd.conf, which holds Cyrus's passwords, is %v", info.Perm())
	}
	cyrusConf, _ := files.ReadFile(ctx, render.CyrusConf, 0)
	if !strings.Contains(string(cyrusConf), `recover cmd="ctl_cyrusdb -r"`) || !strings.Contains(string(cyrusConf), `listen="`+render.CyrusLMTP+`"`) {
		t.Errorf("cyrus.conf =\n%s", cyrusConf)
	}
	// A new cyrus.conf takes a restart: Cyrus's master binds its services
	// only as it starts.
	if restarts, signals := cyrusCalls(m); restarts != 1 || signals != 0 {
		t.Errorf("Cyrus restarted %d times and was signaled %d times, want one restart", restarts, signals)
	}
	again, err := ConfigureCyrus.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || again.Changed {
		t.Fatalf("second apply = %+v, %v; want nothing to change", again, err)
	}

	// A new imapd.conf alone has the master recycle its services.
	in.Settings = maps.Clone(in.Settings)
	in.Settings["sasl_mech_list"] = "PLAIN"
	check, err = ConfigureCyrus.Call(ctx, c, in, agent.CallOptions{Check: true})
	if err != nil || !check.Changed || !hasEffect(check.Effects, system.EffectProcess, "signal") {
		t.Fatalf("check = %+v, %v; want a signal", check, err)
	}
	if _, err := ConfigureCyrus.Call(ctx, c, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if restarts, signals := cyrusCalls(m); restarts != 1 || signals != 1 {
		t.Errorf("Cyrus restarted %d times and was signaled %d times, want one of each", restarts, signals)
	}

	// Modes and owners count as much as contents.
	if err := files.Chmod(ctx, render.IMAPDConf, 0o644); err != nil {
		t.Fatal(err)
	}
	fixed, err := ConfigureCyrus.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || !fixed.Changed {
		t.Fatalf("apply after a chmod = %+v, %v; want a change", fixed, err)
	}
	if info, _ := files.Stat(ctx, render.IMAPDConf); info.Perm() != 0o640 {
		t.Errorf("imapd.conf is %v", info.Perm())
	}
	if restarts, signals := cyrusCalls(m); restarts != 1 || signals != 2 {
		t.Errorf("Cyrus restarted %d times and was signaled %d times, want one restart and two signals", restarts, signals)
	}

	// A stopped Cyrus reads its configuration as it starts.
	if _, err := agent.StopUnit.Call(ctx, c, agent.UnitInput{Name: cyrusUnit}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	setEntry(in.Services, "imap", func(e *CyrusEntry) { e.Options["maxchild"] = "100" })
	if _, err := ConfigureCyrus.Call(ctx, c, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if restarts, signals := cyrusCalls(m); restarts != 1 || signals != 2 {
		t.Errorf("a stopped Cyrus was restarted %d more times and signaled %d more times", restarts-1, signals-2)
	}
	if st, _ := m.Backend().Units.Status(ctx, cyrusUnit); st.Active() {
		t.Error("ConfigureCyrus started Cyrus")
	}

	// A file changed by hand is drift, which writing it again puts right.
	if err := files.WriteFile(ctx, render.CyrusConf, []byte("START {\n  evil cmd=\"/srv/racksail/x/evil\"\n}\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if got := drift(t, c); len(got) != 1 || got[0].Target != render.CyrusConf || got[0].Reason != "changed" {
		t.Errorf("drift = %+v, want cyrus.conf changed", got)
	}
	if fixed, err := ConfigureCyrus.Call(ctx, c, in, agent.CallOptions{}); err != nil || !fixed.Changed {
		t.Fatalf("putting cyrus.conf back = %+v, %v", fixed, err)
	}
	if got := drift(t, c); len(got) != 0 {
		t.Errorf("drift after putting cyrus.conf back = %+v", got)
	}
}

// The mail tool waits for a Cyrus that runs, which may have only started,
// and not for one that doesn't.
func TestToolIsToldToWaitForCyrus(t *testing.T) {
	ctx, m, c := cyrusSim(t)
	if _, err := agent.EnsureUser.Call(ctx, c, agent.EnsureUserInput{Name: mailauth.ServiceUser, System: true, Home: "/nonexistent"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	bin, err := racksailBinary(ctx, &agent.Env{System: m.Backend()})
	if err != nil {
		t.Fatal(err)
	}
	var asked []mailauth.ToolRequest
	m.SetProgram(bin, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		var req mailauth.ToolRequest
		if err := json.Unmarshal(cmd.Stdin, &req); err != nil {
			return system.Output{}, err
		}
		asked = append(asked, req)
		return system.Output{Stdout: []byte("{}")}, nil
	})
	usage := UsageInput{Addresses: []string{"jo@example.com"}}
	if _, err := MailboxUsage.Call(ctx, c, usage, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.StopUnit.Call(ctx, c, agent.UnitInput{Name: cyrusUnit}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := MailboxUsage.Call(ctx, c, usage, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 || asked[0].WaitSeconds != 120 || asked[1].WaitSeconds != 0 {
		t.Errorf("asked with Cyrus running, then stopped: %+v", asked)
	}
}

// Debian ships Cyrus's POP3 server and the HTTP server that answers JMAP
// in packages of their own, and Cyrus's master ends over a service whose
// program isn't there: they are installed when they are turned on, before
// cyrus.conf names them.
func TestCyrusServersComeWithTheirPackages(t *testing.T) {
	e := newMailEnv(t)
	has := func(name string) bool {
		t.Helper()
		found, err := e.Machine.Backend().Packages.Installed(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		return len(found) == 1
	}
	if !has("cyrus-imapd") || has("cyrus-pop3d") || has("cyrus-caldav") {
		t.Fatalf("with IMAP alone, installed: cyrus-imapd %v, cyrus-pop3d %v, cyrus-caldav %v", has("cyrus-imapd"), has("cyrus-pop3d"), has("cyrus-caldav"))
	}
	for _, tc := range []struct {
		pkg, program string
		turnOn       func(p *Protocols)
	}{
		{"cyrus-pop3d", "pop3d", func(p *Protocols) { p.POP3 = true }},
		{"cyrus-caldav", "httpd", func(p *Protocols) { p.JMAP = true }},
	} {
		srv := e.server(t)
		spec := srv.Spec
		tc.turnOn(&spec.Protocols)
		e.Machine.ResetCalls()
		e.MustApply(t, changeset.Request{Title: "Offer more", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: kindServer, ID: srv.ID, Spec: modulestest.JSON(t, spec)}}})
		if !strings.Contains(string(readFile(t, e.Env, render.CyrusConf)), `cmd="`+tc.program+`"`) || !has(tc.pkg) {
			t.Fatalf("cyrus.conf doesn't run %s, or %s isn't installed", tc.program, tc.pkg)
		}
		calls := e.Machine.Calls()
		installed := slices.IndexFunc(calls, func(c sim.Call) bool { return c.Area == "packages" && c.Op == "install" && c.Target == tc.pkg })
		restarted := slices.IndexFunc(calls, func(c sim.Call) bool { return c.Area == "units" && c.Op == "restart" && c.Target == cyrusUnit })
		if installed < 0 || restarted < installed {
			t.Errorf("%s was installed at call %d and Cyrus restarted at call %d", tc.pkg, installed, restarted)
		}
	}
}

// A mail app finds JMAP from the mail hostname alone. The edge sends it on
// over HTTPS: it signs in where it's sent.
func TestMailAppsFindJMAP(t *testing.T) {
	e := newMailEnv(t)
	table := edge.NewTable()
	e.Services.Edge = table
	srv := e.server(t)
	spec := srv.Spec
	spec.Protocols.JMAP = true
	e.MustApply(t, changeset.Request{Title: "Offer JMAP", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: kindServer, ID: srv.ID, Spec: modulestest.JSON(t, spec)}}})
	host := e.server(t).Status.Hostname
	cyrus := edge.Handler{Type: edge.HandleProxy, Upstreams: []edge.Upstream{{Network: "tcp", Address: render.JMAPListen}}}
	for p, want := range map[string]edge.Handler{
		"/.well-known/jmap": {Type: edge.HandleRedirect, To: "https://" + host + "/jmap/", Code: http.StatusTemporaryRedirect},
		"/jmap":             cyrus,
		"/jmap/":            cyrus,
		"/jmap/upload/a/":   cyrus,
	} {
		if r, ok := table.Match(host, p); !ok || !reflect.DeepEqual(r.Handler, want) {
			t.Errorf("%s%s is answered by %+v, want %+v", host, p, r.Handler, want)
		}
	}
}

// Where Cyrus keeps a mailbox, as its own mboxname_datapath and
// user_sieve_path have it for the settings imapd.conf has.
func TestCyrusPaths(t *testing.T) {
	for address, want := range map[string][]string{
		"jo@example.com":            {"/var/spool/cyrus/mail/domain/example.com/user/jo", "/var/spool/sieve/domain/e/example.com/j/jo"},
		"jo.ann.smith@shop.example": {"/var/spool/cyrus/mail/domain/shop.example/user/jo^ann^smith", "/var/spool/sieve/domain/s/shop.example/j/jo.ann.smith"},
		"24h@7eleven.example":       {"/var/spool/cyrus/mail/domain/7eleven.example/user/24h", "/var/spool/sieve/domain/q/7eleven.example/q/24h"},
		"_ops@example.com":          {"/var/spool/cyrus/mail/domain/example.com/user/_ops", "/var/spool/sieve/domain/e/example.com/q/_ops"},
	} {
		if got := cyrusPaths(address); !slices.Equal(got, want) {
			t.Errorf("%s is kept in %q, want %q", address, got, want)
		}
	}
}

func hasEffect(effects []system.Effect, typ system.EffectType, action string) bool {
	for _, e := range effects {
		if e.Type == typ && e.Action == action {
			return true
		}
	}
	return false
}
