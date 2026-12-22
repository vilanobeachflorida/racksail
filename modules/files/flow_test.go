package files

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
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
	if conf := e.file(t, system.SSHConfigFile(login)); !strings.Contains(conf, "ForceCommand exec /usr/bin/racksail shell join "+e.slug) {
		t.Errorf("settings = %s", conf)
	}
	if scope, err := e.Machine.Backend().Sysctl.Get(ctx, ptraceScope); err != nil || scope != "1" || e.file(t, ptraceFile) != string(ptraceContent) {
		t.Errorf("with SSH sign-ins, the ptrace scope is %q (%v)", scope, err)
	}
	l, err := e.Machine.Backend().Logins.Lookup(ctx, login)
	if err != nil || l.Shell != system.LoginShellSh || l.PasswordHash != "" {
		t.Errorf("login = %+v, %v", l, err)
	}
	// Its shells send mail with Racksail's sendmail, first on their path,
	// which mail() in PHP sends with too.
	for file, want := range map[string]string{
		shellSendmail(e.slug): "exec /usr/bin/racksail sendmail \"$@\"\n",
		shellPHPINI(e.slug):   "sendmail_path = \"/usr/bin/racksail sendmail -t -i\"\n",
	} {
		info, err := e.Machine.Backend().Files.Stat(ctx, file)
		if err != nil || !strings.HasSuffix(e.file(t, file), want) || info.Group != e.slug || info.Perm()&0o007 != 0 {
			t.Errorf("%s = %q %+v %v", file, e.file(t, file), info, err)
		}
	}
	if !strings.Contains(e.file(t, path.Join(system.UnitDir, shellServiceUnit(e.slug))), "TemporaryFileSystem=/var/spool:ro\n") {
		t.Error("the shell host's sandbox shows the spool, where Postfix's sendmail waits for ever")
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
	if e.exists(system.ShellConfigDir(e.slug)) {
		t.Error("the shells' sendmail stayed")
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
// while the plan allows, its keys. One kept to a folder the server can't
// name, or to the trash, is left out rather than given all of the
// account's files.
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
		}, {
			Type: capabilities.ItemSFTPUser, Key: "sftp_user:ftp2", Title: "odd@example.com",
			SFTPUser: &capabilities.SFTPUserItem{Username: "odd@example.com", Home: `public_html\old`},
		}, {
			Type: capabilities.ItemSFTPUser, Key: "sftp_user:ftp3", Title: "binned@example.com",
			SFTPUser: &capabilities.SFTPUserItem{Username: "binned@example.com", Home: ".trash/old"},
		}},
		Secrets: []capabilities.ArchiveSecret{{Item: "sftp_user:ftp1", Name: "passwordHash", Value: "{MD5-CRYPT}$1$abcdefgh$k8rJRbQUq5I1zKtxSa9ID."}},
	})
	if err != nil || len(plan.Changes) != 1 || len(plan.Skipped) != 2 || plan.Skipped[0].Key != "sftp_user:ftp2" || plan.Skipped[1].Key != "sftp_user:ftp3" {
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

// Shell access goes into the portable archive: always as the archive's
// resource, which Racksail makes again within what the new account's plan
// includes, and with SSH as the user its sign-ins are, which is what other
// panels make of it.
func TestShellArchive(t *testing.T) {
	e := newEnv(t)
	a := &archive{m: e.mod}
	ada := e.person(t, "ada", auth.RoleOwner, testKey)
	gone := store.NewID(identity.UserKind.Info().Prefix)
	cs := e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{
		SSH: true, People: []store.ID{ada, gone}, Keys: []SSHKey{{Name: "deploy", PublicKey: otherKey}},
	})})
	r, err := e.Store.Get(ctx, cs.Changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	exp, err := a.Export(ctx, e.Store, r, "/srv/racksail/archive")
	login := e.slug + "-shell"
	if err != nil || len(exp.Items) != 1 || len(exp.Secrets) != 0 || len(exp.Contents) != 0 {
		t.Fatalf("export = %+v, %v", exp, err)
	}
	item := exp.Items[0]
	if item.Type != capabilities.ItemSFTPUser || item.Key != "shell:"+login || item.Resource != r.ID ||
		item.SFTPUser.Username != login || item.SFTPUser.Home != "" || !slices.Equal(item.SFTPUser.SSHKeys, []string{otherKey}) {
		t.Errorf("item = %+v %+v", item, item.SFTPUser)
	}
	if err := item.Validate(); err != nil {
		t.Fatal(err)
	}
	// Without SSH nothing signs in, so there is no user to describe.
	off := *r
	off.Spec = modulestest.JSON(t, ShellSpec{Keys: []SSHKey{{Name: "deploy", PublicKey: otherKey}}})
	if exp, err := a.Export(ctx, e.Store, &off, "/srv/racksail/archive"); err != nil || len(exp.Items) != 0 {
		t.Errorf("export without SSH = %+v, %v", exp, err)
	}

	archived := map[store.ID]capabilities.ArchivedResource{r.ID: {Kind: kindShell, ID: r.ID, Spec: r.Spec}}
	racksail := capabilities.ArchiveSource{Product: capabilities.ProductRacksail, Hostname: "old.example.com"}
	shellOf := func(t *testing.T, plan capabilities.ArchivePlan) ShellSpec {
		t.Helper()
		var spec ShellSpec
		for _, ch := range plan.Changes {
			if ch.Kind == kindShell {
				decode(t, ch.Spec, &spec)
				return spec
			}
		}
		t.Fatalf("no shell in %+v", plan)
		return spec
	}

	// Another account on a plan with shell access and SSH keys gets the
	// shell back as it was, with the people who are users here, and the
	// item makes no SFTP user of its own.
	scope, slug := e.account(t)
	e.plans.Put(scope.ID, capabilities.AccountPlan{ID: "plan_pro", Name: "Pro", Shell: true, Features: []string{capabilities.FeatureSSHKeys}})
	req := capabilities.ArchiveImport{Scope: scope, Source: racksail, Items: exp.Items, Resources: archived}
	plan, err := a.Import(ctx, e.Store, req)
	if err != nil || len(plan.Changes) != 1 || len(plan.Skipped) != 0 {
		t.Fatalf("import = %+v, %v", plan, err)
	}
	if spec := shellOf(t, plan); !spec.SSH || !slices.Equal(spec.People, []store.ID{ada}) || len(spec.Keys) != 1 || spec.Keys[0] != (SSHKey{Name: "deploy", PublicKey: otherKey}) {
		t.Errorf("imported = %+v", spec)
	}
	if plan.IDs["shell:"+login] != plan.Changes[0].ID || plan.Changes[0].Scope != scope {
		t.Errorf("ids = %v", plan.IDs)
	}
	e.apply(t, plan.Changes...)
	if keys := e.file(t, system.SSHKeysFile(slug+"-shell")); !strings.Contains(keys, "AIOkYMg5") {
		t.Errorf("the imported shell's keys = %s", keys)
	}
	// Once it has shell access, importing again leaves it as it is.
	if plan, err := a.Import(ctx, e.Store, req); err != nil || len(plan.Changes) != 0 || len(plan.Skipped) != 1 || !strings.Contains(plan.Skipped[0].Reason, "already") {
		t.Errorf("importing again = %+v, %v", plan, err)
	}

	// A plan without shell access leaves it out, and one without SSH keys
	// takes the shell without SSH sign-ins, keeping its keys for later.
	scope, _ = e.account(t)
	e.plans.Put(scope.ID, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic", Features: []string{capabilities.FeatureSSHKeys}})
	req.Scope = scope
	if plan, err := a.Import(ctx, e.Store, req); err != nil || len(plan.Changes) != 0 || len(plan.Skipped) != 1 || plan.Skipped[0].Key != "shell:"+login || !strings.Contains(plan.Skipped[0].Reason, "shell access") {
		t.Errorf("import on a plan without shell access = %+v, %v", plan, err)
	}
	e.plans.Put(scope.ID, capabilities.AccountPlan{ID: "plan_shell", Name: "Shell", Shell: true})
	plan, err = a.Import(ctx, e.Store, req)
	if err != nil || len(plan.Changes) != 1 {
		t.Fatalf("import on a plan without SSH keys = %+v, %v", plan, err)
	}
	if spec := shellOf(t, plan); spec.SSH || len(spec.Keys) != 1 {
		t.Errorf("imported without SSH keys = %+v", spec)
	}
	e.apply(t, plan.Changes...)

	// Shell access without SSH comes back with the account's SFTP users,
	// with only the keys that sign in.
	scope, _ = e.account(t)
	archived[r.ID] = capabilities.ArchivedResource{Kind: kindShell, ID: r.ID, Spec: modulestest.JSON(t, ShellSpec{
		Keys: []SSHKey{{Name: "", PublicKey: testKey}, {Name: "again", PublicKey: testKey}, {Name: "broken", PublicKey: "ssh-ed25519 nope"}, {Name: strings.Repeat("k", 80), PublicKey: otherKey}},
	})}
	plan, err = a.Import(ctx, e.Store, capabilities.ArchiveImport{Scope: scope, Source: racksail, Resources: archived, Items: []capabilities.ArchiveItem{{
		Type: capabilities.ItemSFTPUser, Key: "sftp_user:old-designer", Title: "old-designer",
		SFTPUser: &capabilities.SFTPUserItem{Username: "old-designer", Home: "uploads"},
	}}})
	if err != nil || len(plan.Changes) != 2 || plan.Changes[0].Kind != kindSFTPUser {
		t.Fatalf("import without SSH = %+v, %v", plan, err)
	}
	spec := shellOf(t, plan)
	if spec.SSH || len(spec.Keys) != 2 || spec.Keys[0] != (SSHKey{Name: "Key 1", PublicKey: testKey}) || spec.Keys[1].Name != strings.Repeat("k", 64) {
		t.Errorf("imported without SSH = %+v", spec)
	}
	e.apply(t, plan.Changes...)
	// A shell's settings that can't be read leave it out.
	scope, _ = e.account(t)
	archived[r.ID] = capabilities.ArchivedResource{Kind: kindShell, ID: r.ID, Spec: json.RawMessage(`{"ssh":"yes"}`)}
	if plan, err := a.Import(ctx, e.Store, capabilities.ArchiveImport{Scope: scope, Source: racksail, Resources: archived, Items: exp.Items}); err != nil ||
		len(plan.Changes) != 0 || len(plan.Skipped) != 1 || !strings.Contains(plan.Skipped[0].Reason, "can't be read") {
		t.Errorf("unreadable settings = %+v, %v", plan, err)
	}
	// Without its resource, as from another panel, the item is an SFTP user.
	plan, err = a.Import(ctx, e.Store, capabilities.ArchiveImport{Scope: scope, Source: racksail, Items: exp.Items})
	if err != nil || len(plan.Changes) != 1 || plan.Changes[0].Kind != kindSFTPUser {
		t.Fatalf("import without the resource = %+v, %v", plan, err)
	}
	var user SFTPUserSpec
	decode(t, plan.Changes[0].Spec, &user)
	if user.Name == shellLoginName || user.Directory != "" || len(user.SSHKeys) != 1 {
		t.Errorf("imported as an SFTP user = %+v", user)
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
