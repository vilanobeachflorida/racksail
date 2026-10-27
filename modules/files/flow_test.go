package files

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// An SFTP user is a login sharing the account's IDs, kept to its folder in
// a jail of its own, signing in with its password and keys, which the SSH
// server's settings for it say; changing it changes them, turning it off
// locks it, and removing it leaves the account's files as they are.
func TestSFTPUserFlow(t *testing.T) {
	e := newEnv(t)
	u := e.sftpUser(t, SFTPUserSpec{Name: "designer", Directory: "sites/example.com", SSHKeys: []SSHKey{{Name: "laptop", PublicKey: testKey}}}, "correct horse")
	login := e.slug + "-designer"
	if u.Status.Phase != store.PhaseReady || u.Status.Login != login || u.Status.SignIn != "both" || u.Status.Shown != "example.com" {
		t.Fatalf("status = %+v", u.Status)
	}
	b := e.Machine.Backend()
	l, err := b.Logins.Lookup(ctx, login)
	if err != nil {
		t.Fatal(err)
	}
	acct, _ := b.Users.LookupUser(ctx, e.slug)
	if l.UID != acct.UID || l.GID != acct.GID || l.Shell != system.LoginShellNone || l.Home != system.SFTPJail(login) {
		t.Errorf("login = %+v", l)
	}
	hash := e.Machine.PasswordHash(login)
	if !passwordMatches(hash, "correct horse") {
		t.Errorf("hash = %q", hash)
	}
	if !e.Machine.UserManagerMasked(acct.UID) {
		t.Error("the account's user manager isn't masked")
	}
	if !e.exists(system.AccountDir(e.slug) + "/sites/example.com") {
		t.Error("the user's folder wasn't made")
	}
	jail := system.SFTPJail(login) + "/example.com"
	if root, dir, ro, ok := e.Machine.Bind(jail); !ok || root != system.AccountDir(e.slug) || dir != "sites/example.com" || ro {
		t.Errorf("bind = %s %s %v %v", root, dir, ro, ok)
	}
	conf := e.file(t, system.SSHConfigFile(login))
	for _, want := range []string{"Match User " + login, "ChrootDirectory " + system.SFTPJail(login), "ForceCommand internal-sftp -l INFO -d /example.com", "AuthenticationMethods publickey password"} {
		if !strings.Contains(conf, want) {
			t.Errorf("settings lack %q:\n%s", want, conf)
		}
	}
	if keys := e.file(t, system.SSHKeysFile(login)); !strings.Contains(keys, "restrict ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw7LvwMxHf0FpGF5oxM8D5Gd+wMx3sVQyBO9g0R4e7") {
		t.Errorf("keys = %s", keys)
	}
	// The same password applied again keeps its hash.
	if err := e.Runner.Reconcile(ctx, u.ID, nil); err != nil {
		t.Fatal(err)
	}
	if e.Machine.PasswordHash(login) != hash {
		t.Error("the password's hash changed on a resync")
	}

	// Read-only, it is mounted read-only; turned off, nothing signs it in.
	spec := u.Spec
	spec.ReadOnly = true
	e.apply(t, changeset.Change{Op: changeset.OpUpdate, Kind: kindSFTPUser, ID: u.ID, Spec: modulestest.JSON(t, spec)})
	if _, _, ro, _ := e.Machine.Bind(jail); !ro {
		t.Error("the folder isn't read-only")
	}
	if !strings.Contains(e.file(t, system.SSHConfigFile(login)), "internal-sftp -l INFO -d /example.com -R") {
		t.Error("the SFTP server isn't read-only")
	}
	spec.Disabled = true
	e.apply(t, changeset.Change{Op: changeset.OpUpdate, Kind: kindSFTPUser, ID: u.ID, Spec: modulestest.JSON(t, spec)})
	if keys := e.file(t, system.SSHKeysFile(login)); strings.Contains(keys, "ssh-ed25519") || e.Machine.PasswordHash(login) != "" {
		t.Error("a turned-off user can still sign in")
	}
	obj, _ := SFTPUser.Get(ctx, e.Store, u.ID)
	if obj.Status.SignIn != "none" {
		t.Errorf("signIn = %s", obj.Status.SignIn)
	}

	// Disconnecting ends its open sessions.
	if _, err := e.Machine.SignIn(login, "203.0.113.9"); err != nil {
		t.Fatal(err)
	}
	e.apply(t, changeset.Change{Op: changeset.OpAction, Kind: kindSFTPUser, ID: u.ID, Action: "disconnect"})
	if s, _ := b.Logins.Sessions(ctx, []string{login}); len(s) != 0 {
		t.Errorf("sessions = %+v", s)
	}

	// Removed, it is gone from the server, and the account's files stay.
	e.apply(t, changeset.Change{Op: changeset.OpDelete, Kind: kindSFTPUser, ID: u.ID})
	if _, err := b.Logins.Lookup(ctx, login); err == nil {
		t.Error("the login is still there")
	}
	if e.exists(system.SSHConfigFile(login)) || e.exists(system.SSHKeysFile(login)) || e.exists(system.SFTPJail(login)) {
		t.Error("the login's settings, keys or jail are still there")
	}
	if _, _, _, ok := e.Machine.Bind(jail); ok {
		t.Error("the folder is still mounted")
	}
	if !e.exists(system.AccountDir(e.slug)+"/sites/example.com") || e.Machine.UserManagerMasked(acct.UID) {
		t.Error("the account's files went, or its user manager stays masked")
	}
}

// Two SFTP users of one account can't have one name, nor take the name the
// account's shell signs in as.
func TestSFTPUserNames(t *testing.T) {
	e := newEnv(t)
	e.sftpUser(t, SFTPUserSpec{Name: "designer"}, "pw one")
	for name, want := range map[string]i18n.Code{"designer": ErrNameTaken.Code, "shell": ErrNameReserved.Code, "Bad Name": i18n.ErrBadValue.Code} {
		_, err := e.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: kindSFTPUser, Scope: e.scope, Spec: modulestest.JSON(t, SFTPUserSpec{Name: name})}}})
		if f := i18n.From(err).Fields; len(f) == 0 || f[0].Path != "spec.name" || (f[0].Code != want && name != "Bad Name") {
			t.Errorf("%s: %v %+v", name, err, f)
		}
	}
}

// A plan without shell access refuses turning it on, and one without SSH
// keys refuses SSH sign-ins and SFTP users' keys; what an account had
// before it moved to a smaller plan stays, and without hosting nothing is
// held back.
func TestPlansDecideShellAndKeys(t *testing.T) {
	e := newEnv(t)
	acct := e.scope.ID
	e.plans.Put(acct, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic"})
	refusals := func(ch changeset.Change) []string {
		t.Helper()
		_, err := e.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{ch}})
		if err == nil {
			return nil
		}
		var out []string
		for _, f := range i18n.From(err).Fields {
			if f.Code == capabilities.ErrNotInPlan.Code {
				out = append(out, f.Path+"="+f.Params["feature"].(string))
			}
		}
		if len(out) == 0 {
			t.Fatalf("refused for something else: %v", err)
		}
		return out
	}
	shell := changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{SSH: true, Keys: []SSHKey{{Name: "deploy", PublicKey: testKey}}})}
	if got := refusals(shell); !slices.Equal(got, []string{"spec=shell", "spec.ssh=ssh_keys"}) {
		t.Errorf("shell on Basic = %v", got)
	}
	_, err := e.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{shell}})
	if msg := i18n.From(err).Message; !strings.Contains(msg, "doesn't include shell access") {
		t.Errorf("refused with %q", msg)
	}
	keyed := changeset.Change{Op: changeset.OpCreate, Kind: kindSFTPUser, Scope: e.scope, Spec: modulestest.JSON(t, SFTPUserSpec{Name: "a", SSHKeys: []SSHKey{{Name: "k", PublicKey: testKey}}})}
	if got := refusals(keyed); !slices.Equal(got, []string{"spec.sshKeys=ssh_keys"}) {
		t.Errorf("an SFTP user's keys on Basic = %v", got)
	}
	// A password alone needs nothing of the plan.
	if got := refusals(changeset.Change{Op: changeset.OpCreate, Kind: kindSFTPUser, Scope: e.scope, Spec: modulestest.JSON(t, SFTPUserSpec{Name: "b"})}); got != nil {
		t.Errorf("an SFTP user with a password = %v", got)
	}

	// On a plan with shell access but no keys, the shell opens without SSH.
	e.plans.Put(acct, capabilities.AccountPlan{ID: "plan_shell", Name: "Shell", Shell: true})
	plain := changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{})}
	if got := refusals(plain); got != nil {
		t.Errorf("shell without SSH = %v", got)
	}
	cs := e.apply(t, plain)
	sh, err := Shell.Get(ctx, e.Store, cs.Changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	on := changeset.Change{Op: changeset.OpUpdate, Kind: kindShell, ID: sh.ID, Spec: modulestest.JSON(t, ShellSpec{SSH: true})}
	if got := refusals(on); !slices.Equal(got, []string{"spec.ssh=ssh_keys"}) {
		t.Errorf("turning SSH on = %v", got)
	}

	// With keys in the plan it goes through; back on Basic, what the shell
	// has stays and other changes go through.
	e.plans.Put(acct, capabilities.AccountPlan{ID: "plan_pro", Name: "Pro", Shell: true, Features: []string{capabilities.FeatureSSHKeys}})
	e.apply(t, on)
	e.plans.Put(acct, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic"})
	more := changeset.Change{Op: changeset.OpUpdate, Kind: kindShell, ID: sh.ID, Spec: modulestest.JSON(t, ShellSpec{SSH: true, Keys: []SSHKey{{Name: "deploy", PublicKey: testKey}}})}
	if got := refusals(more); got != nil {
		t.Errorf("a change of what the shell had = %v", got)
	}

	// An account without hosting, or a server without the hosting module,
	// holds nothing back.
	e.plans.Remove(acct)
	if got := refusals(keyed); got != nil {
		t.Errorf("without hosting = %v", got)
	}
	e.plans.Put(acct, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic"})
	e.SetAvailable(t, "hosting", false)
	if got := refusals(keyed); got != nil {
		t.Errorf("without the hosting module = %v", got)
	}
}

// Shell access sets up the account's shell host and, with SSH, the shell
// login, whose keys are the further keys and those of the people listed
// who may sign in; the panel's terminal opens a shell in the sandbox.
func TestShellFlow(t *testing.T) {
	e := newEnv(t)
	ada := e.person(t, "ada", auth.RoleOwner, testKey)
	bob := e.person(t, "bob", auth.RoleReadOnly, otherKey)
	cs := e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{SSH: true, People: []store.ID{ada, bob}})})
	sh, err := Shell.Get(ctx, e.Store, cs.Changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	login := e.slug + "-shell"
	if sh.Status.Phase != store.PhaseReady || sh.Status.Login != login || sh.Status.Keys != 1 || !slices.Equal(sh.Status.LeftOut, []store.ID{bob}) {
		t.Fatalf("status = %+v", sh.Status)
	}
	e.RequireUnit(t, sim.ShellSocketUnit(e.slug), "active")
	keys := e.file(t, system.SSHKeysFile(login))
	if !strings.Contains(keys, "restrict,pty ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw7LvwMxHf0FpGF5oxM8D5Gd+wMx3sVQyBO9g0R4e7") || strings.Contains(keys, "AIOkYMg5") {
		t.Errorf("keys = %s", keys)
	}
	if conf := e.file(t, system.SSHConfigFile(login)); !strings.Contains(conf, "ForceCommand /usr/bin/racksail shell join "+e.slug) {
		t.Errorf("settings = %s", conf)
	}
	l, err := e.Machine.Backend().Logins.Lookup(ctx, login)
	if err != nil || l.Shell != system.LoginShellSh || l.PasswordHash != "" {
		t.Errorf("login = %+v, %v", l, err)
	}

	// A terminal opens a shell as the account's user in its directory.
	con, err := e.Agent.(agent.Terminals).Terminal(ctx, agent.TerminalInput{Account: e.slug, Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer con.Close()
	if _, err := con.Write([]byte("whoami\r")); err != nil {
		t.Fatal(err)
	}
	if out := readUntil(t, con, e.slug+"\r\n"); !strings.Contains(out, e.slug+"@") {
		t.Errorf("the shell said %q", out)
	}

	// Without SSH, the login goes and the shell stays for the terminal.
	e.apply(t, changeset.Change{Op: changeset.OpUpdate, Kind: kindShell, ID: sh.ID, Spec: modulestest.JSON(t, ShellSpec{})})
	if _, err := e.Machine.Backend().Logins.Lookup(ctx, login); err == nil || e.exists(system.SSHConfigFile(login)) {
		t.Error("the shell login stayed")
	}
	e.RequireUnit(t, sim.ShellSocketUnit(e.slug), "active")
	e.apply(t, changeset.Change{Op: changeset.OpDelete, Kind: kindShell, ID: sh.ID})
	if _, err := e.Agent.(agent.Terminals).Terminal(ctx, agent.TerminalInput{Account: e.slug}); err == nil {
		t.Error("a terminal opened without shell access")
	}
}

// readUntil reads a terminal until it shows want.
func readUntil(t *testing.T, r interface{ Read([]byte) (int, error) }, want string) string {
	t.Helper()
	var out strings.Builder
	buf := make([]byte, 4096)
	for !strings.Contains(out.String(), want) {
		n, err := r.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			t.Fatalf("read %q: %v", out.String(), err)
		}
	}
	return out.String()
}

// While the hosting module holds an account back, its logins lock, and
// suspending it ends what it has open; once it is back, they sign in
// again.
func TestSuspendedAccountsAreLockedOut(t *testing.T) {
	e := newEnv(t)
	u := e.sftpUser(t, SFTPUserSpec{Name: "designer", SSHKeys: []SSHKey{{Name: "k", PublicKey: testKey}}}, "pw")
	login := e.slug + "-designer"
	if _, err := e.Machine.SignIn(login, "203.0.113.9"); err != nil {
		t.Fatal(err)
	}
	e.held.Suspend(e.scope.ID, capabilities.AccountSuspension{State: "suspended", Reason: "billing"})
	e.mod.held(ctx, e.scope.ID, "suspended")
	if err := e.Runner.Reconcile(ctx, u.ID, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := e.Machine.Backend().Logins.Sessions(ctx, []string{login}); len(s) != 0 {
		t.Errorf("sessions = %+v", s)
	}
	if strings.Contains(e.file(t, system.SSHKeysFile(login)), "ssh-ed25519") || e.Machine.PasswordHash(login) != "" {
		t.Error("a suspended account's user can still sign in")
	}
	e.held.Lift(e.scope.ID)
	if err := e.Runner.Reconcile(ctx, u.ID, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.file(t, system.SSHKeysFile(login)), "ssh-ed25519") || e.Machine.PasswordHash(login) == "" {
		t.Error("the user didn't get its sign-in back")
	}
	obj, _ := SFTPUser.Get(ctx, e.Store, u.ID)
	if obj.Status.SignIn != "both" {
		t.Errorf("signIn = %s", obj.Status.SignIn)
	}
}

// What an SFTP user is goes into the portable archive, and an FTP user of
// another panel comes back as an SFTP user, with its password hash and,
// while the plan allows, its keys.
func TestArchive(t *testing.T) {
	e := newEnv(t)
	u := e.sftpUser(t, SFTPUserSpec{Name: "designer", Directory: "uploads", SSHKeys: []SSHKey{{Name: "laptop", PublicKey: testKey}}}, "pw")
	r, err := e.Store.Get(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	a := &archive{m: e.mod}
	exp, err := a.Export(ctx, e.Store, r, "/srv/racksail/archive")
	if err != nil || len(exp.Items) != 1 || exp.Items[0].SFTPUser.Username != e.slug+"-designer" || len(exp.Secrets) != 1 || exp.Secrets[0].Name != "spec.password" {
		t.Fatalf("export = %+v, %v", exp, err)
	}
	if err := exp.Items[0].Validate(); err != nil {
		t.Fatal(err)
	}
	e.plans.Put(e.scope.ID, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic"})
	plan, err := a.Import(ctx, e.Store, capabilities.ArchiveImport{
		Scope: e.scope, Source: capabilities.ArchiveSource{Product: "cpanel", Hostname: "old.example.com"},
		Items: []capabilities.ArchiveItem{{
			Type: capabilities.ItemSFTPUser, Key: "sftp_user:ftp1", Title: "designer@example.com",
			SFTPUser: &capabilities.SFTPUserItem{Username: "designer@example.com", Home: "public_html", SSHKeys: []string{otherKey}},
		}},
		Secrets: []capabilities.ArchiveSecret{{Item: "sftp_user:ftp1", Name: "passwordHash", Value: "{MD5-CRYPT}$1$abcdefgh$k8rJRbQUq5I1zKtxSa9ID."}},
	})
	if err != nil || len(plan.Changes) != 1 {
		t.Fatalf("import = %+v, %v", plan, err)
	}
	var spec SFTPUserSpec
	decode(t, plan.Changes[0].Spec, &spec)
	if spec.Name != "designer2" || spec.Directory != "public_html" || len(spec.SSHKeys) != 0 || !strings.Contains(spec.Description, "old.example.com") {
		t.Errorf("imported = %+v", spec)
	}
	if plan.Changes[0].Secrets["password"] != "$1$abcdefgh$k8rJRbQUq5I1zKtxSa9ID." {
		t.Errorf("secrets = %v", plan.Changes[0].Secrets)
	}
	e.apply(t, plan.Changes...)
	if e.Machine.PasswordHash(e.slug+"-designer2") != "$1$abcdefgh$k8rJRbQUq5I1zKtxSa9ID." {
		t.Error("the imported hash isn't the login's")
	}
}

// The module turns on without touching the server; an SFTP user and shell
// access set up their logins and the shell host; and removing the module
// takes everything it made away, leaving the account's files.
func TestLifecycle(t *testing.T) {
	var slug string
	modulestest.Lifecycle(t, New(), modulestest.Use{
		Setup: func(t *testing.T, e *modulestest.Env) {
			te := &testEnv{Env: e}
			e.SetAvailable(t, "hosting", true)
			te.scope, te.slug = te.account(t)
			slug = te.slug
		},
		Changes: func(e *modulestest.Env) []changeset.Change {
			scope := store.AccountScope(accountBySlug(t, e, slug))
			return []changeset.Change{
				{Op: changeset.OpCreate, Kind: kindSFTPUser, Scope: scope, Spec: modulestest.JSON(t, SFTPUserSpec{Name: "designer", SSHKeys: []SSHKey{{Name: "k", PublicKey: testKey}}})},
				{Op: changeset.OpCreate, Kind: kindShell, Scope: scope, Spec: modulestest.JSON(t, ShellSpec{SSH: true, Keys: []SSHKey{{Name: "deploy", PublicKey: otherKey}}})},
			}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			for _, login := range []string{slug + "-designer", slug + "-shell"} {
				if _, err := e.Machine.Backend().Logins.Lookup(ctx, login); err != nil {
					t.Errorf("%s: %v", login, err)
				}
			}
			e.RequireUnit(t, sim.ShellSocketUnit(slug), "active")
		},
	}, modulestest.StandIn("hosting", capabilities.Plans.Provide(capabilitiestest.NewPlans()), capabilities.Suspensions.Provide(capabilitiestest.NewSuspensions())),
		modulestest.StandIn("backups"))
}

// accountBySlug finds the account with a slug.
func accountBySlug(t *testing.T, e *modulestest.Env, slug string) store.ID {
	t.Helper()
	page, err := e.Store.List(ctx, store.Query{Kind: account.Kind.Name(), Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range page.Items {
		if a, err := account.Kind.Decode(r); err == nil && a.Spec.Slug == slug {
			return a.ID
		}
	}
	t.Fatalf("no account %s", slug)
	return ""
}

func decode(t *testing.T, raw json.RawMessage, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}
