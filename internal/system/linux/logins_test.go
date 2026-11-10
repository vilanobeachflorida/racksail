package linux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The test machine's account blog has the user ID 20001, as testRoot sets
// it up; its logins share it.
const testHash = "$6$rounds=5000$saltsaltsaltsalt$Gm1hZ5bHqQ0i0ZqKqv7b2mJm0kq5bYV8eQkQO2a7mQ1c0b6v0YkqQ8m9b2v0c5hK3e1s4m2a9n6d7f8g0h1j2."

// loginsBackend returns the Linux adapters over a test machine whose
// runner makes the changes useradd, usermod, userdel and chpasswd would to
// /etc/passwd and /etc/shadow, so what follows a change reads it back.
func loginsBackend(t *testing.T, handler func(system.Command) (system.Output, error)) (*system.Backend, *fakeRunner, *fakeSystemd, string) {
	t.Helper()
	var root string
	b, runner, sd, r := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		flag := func(name string) string {
			if i := slices.Index(cmd.Args, name); i >= 0 && i+1 < len(cmd.Args) {
				return cmd.Args[i+1]
			}
			return ""
		}
		name := ""
		if len(cmd.Args) > 0 {
			name = cmd.Args[len(cmd.Args)-1]
		}
		switch cmd.Path {
		case progUseradd:
			appendTo(t, root, "/etc/passwd", fmt.Sprintf("%s:x:%s:%s:%s:%s:%s\n", name, flag("--uid"), flag("--gid"), flag("--comment"), flag("--home-dir"), flag("--shell")))
		case progUsermod:
			replaceLine(t, root, "/etc/passwd", name, fmt.Sprintf("%s:x:20001:20001:%s:%s:%s\n", name, flag("--comment"), flag("--home"), flag("--shell")))
		case progUserdel:
			replaceLine(t, root, "/etc/passwd", name, "")
		case progChpasswd:
			user, hash, _ := strings.Cut(strings.TrimSpace(string(cmd.Stdin)), ":")
			replaceLine(t, root, "/etc/shadow", user, user+":"+hash+":19000::::::\n")
		}
		if handler != nil {
			return handler(cmd)
		}
		return system.Output{}, nil
	})
	root = r
	return b, runner, sd, root
}

func appendTo(t *testing.T, root, p, content string) {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(root, p))
	write(t, root, p, string(data)+content)
}

// replaceLine replaces the line of an account file that names a user, or
// adds it.
func replaceLine(t *testing.T, root, p, name, line string) {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(root, p))
	var out []string
	found := false
	for _, l := range strings.SplitAfter(string(data), "\n") {
		if strings.HasPrefix(l, name+":") {
			l, found = line, true
		}
		out = append(out, l)
	}
	if !found {
		out = append(out, line)
	}
	write(t, root, p, strings.Join(out, ""))
}

// A login is a user with its account's IDs and its own name, password and
// shell; the account's user manager is masked while it has any, and
// nothing else about the account changes.
func TestLoginsShareTheAccountsIDs(t *testing.T) {
	ctx := context.Background()
	b, runner, sd, root := loginsBackend(t, nil)
	login := system.Login{
		Name: "blog-designer", Account: "blog", UID: 20001, GID: 20001, Home: "/run/racksail-sftp/blog-designer",
		Shell: system.LoginShellNone, Comment: "Designer", PasswordHash: testHash,
	}
	if err := b.Logins.Create(ctx, login); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/usr/sbin/useradd --non-unique --uid 20001 --gid 20001 --no-create-home --no-user-group --home-dir /run/racksail-sftp/blog-designer " +
			"--shell /usr/sbin/nologin -K SUB_UID_COUNT=0 -K SUB_GID_COUNT=0 --comment Designer -- blog-designer",
		"/usr/sbin/chpasswd --encrypted",
	}
	if got := runner.argv(); !slices.Equal(got, want) {
		t.Errorf("commands =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The hash goes on chpasswd's input, never on a command line.
	if stdin := string(runner.calls[1].Stdin); stdin != "blog-designer:"+testHash+"\n" {
		t.Errorf("chpasswd read %q", stdin)
	}
	if target, err := os.Readlink(filepath.Join(root, "etc/systemd/system/user@20001.service")); err != nil || target != "/dev/null" {
		t.Errorf("the user manager's mask = %q, %v", target, err)
	}
	if !slices.Contains(sd.ops, "daemon-reload") {
		t.Errorf("systemd = %v", sd.ops)
	}

	got, err := b.Logins.Lookup(ctx, "blog-designer")
	if err != nil || got.Account != "blog" || got.UID != 20001 {
		t.Fatalf("lookup = %+v, %v", got, err)
	}
	if list, err := b.Logins.List(ctx, "blog"); err != nil || len(list) != 1 || list[0].Name != "blog-designer" {
		t.Errorf("list = %+v, %v", list, err)
	}
	// Ordinary users and the account's own aren't logins.
	for _, name := range []string{"tester", "blog", "root"} {
		if _, err := b.Logins.Lookup(ctx, name); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("lookup of %s = %v", name, err)
		}
	}

	// Taken names and other IDs are refused before anything runs.
	runner.calls = nil
	if err := b.Logins.Create(ctx, login); !errors.Is(err, system.ErrExists) {
		t.Errorf("creating it again = %v", err)
	}
	other := login
	other.Name, other.UID = "blog-other", 20002
	if err := b.Logins.Create(ctx, other); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a login with other IDs = %v", err)
	}
	if len(runner.calls) != 0 {
		t.Errorf("refused logins ran %v", runner.argv())
	}

	if got.PasswordHash != testHash || got.Comment != "Designer" {
		t.Errorf("read back = %+v", got)
	}
	// An update changes what changed, and the password apart.
	got.Shell, got.Comment = system.LoginShellSh, "Designer with a shell"
	if err := b.Logins.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if argv := runner.argv(); len(argv) != 1 || argv[0] != "/usr/sbin/usermod --home /run/racksail-sftp/blog-designer --shell /bin/sh --comment Designer with a shell -- blog-designer" {
		t.Errorf("update = %v", argv)
	}
	runner.calls = nil
	got.PasswordHash = ""
	if err := b.Logins.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 || string(runner.calls[0].Stdin) != "blog-designer:!\n" {
		t.Errorf("removing the password = %v", runner.argv())
	}
	runner.calls = nil
	if err := b.Logins.Update(ctx, got); err != nil || len(runner.calls) != 0 {
		t.Errorf("an update that changes nothing ran %v, %v", runner.argv(), err)
	}
	moved := got
	moved.UID = 20002
	if err := b.Logins.Update(ctx, moved); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("moving a login to other IDs = %v", err)
	}
	// passwd's comment field holds no commas, which would split it.
	split := got
	split.Comment = "Designer, shell"
	if err := b.Logins.Update(ctx, split); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a comment with a comma = %v", err)
	}

	// The last login going lifts the mask.
	runner.calls, sd.ops = nil, nil
	if err := b.Logins.Delete(ctx, "blog-designer"); err != nil {
		t.Fatal(err)
	}
	if argv := runner.argv(); len(argv) != 1 || argv[0] != "/usr/sbin/userdel --force -- blog-designer" {
		t.Errorf("delete = %v", argv)
	}
	if _, err := os.Lstat(filepath.Join(root, "etc/systemd/system/user@20001.service")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the mask stayed: %v", err)
	}
	if !slices.Contains(sd.ops, "daemon-reload") {
		t.Errorf("systemd = %v", sd.ops)
	}
	if err := b.Logins.Delete(ctx, "blog-designer"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("deleting it again = %v", err)
	}
}

// Sessions as loginctl on Debian 13 lists them: logind names every
// session of an account's logins after the account's user, since they
// share its user ID, so the SSH server's process leading each session says
// which login signed in.
func TestLoginSessions(t *testing.T) {
	ctx := context.Background()
	shown := map[string]string{
		"3":  "Leader=4120\nRemoteHost=203.0.113.9\n",
		"7":  "Leader=4388\nRemoteHost=2001:db8::7\n",
		"9":  "Leader=5012\nRemoteHost=198.51.100.4\n",
		"11": "Leader=5100\nRemoteHost=203.0.113.20\n",
		"12": "Leader=5230\nRemoteHost=203.0.113.21\n",
	}
	b, runner, _, root := loginsBackend(t, func(cmd system.Command) (system.Output, error) {
		if cmd.Path != progLoginctl {
			return system.Output{}, nil
		}
		switch cmd.Args[0] {
		case "list-sessions":
			return system.Output{Stdout: []byte(`[{"session":"3","uid":20001,"user":"blog","seat":null,"leader":4120,"class":"user","tty":null,"idle":false,"since":null},` +
				`{"session":"7","uid":20001,"user":"blog","seat":null,"leader":4388,"class":"user","tty":"pts/1","idle":false,"since":null},` +
				`{"session":"9","uid":1000,"user":"tester","seat":null,"leader":5012,"class":"user","tty":"pts/0","idle":false,"since":null},` +
				`{"session":"11","uid":20001,"user":"blog","seat":null,"leader":5100,"class":"user","tty":null,"idle":false,"since":null},` +
				`{"session":"12","uid":20001,"user":"blog","seat":null,"leader":5230,"class":"user","tty":null,"idle":false,"since":null}]`)}, nil
		case "show-session":
			if p, ok := shown[cmd.Args[len(cmd.Args)-1]]; ok {
				return system.Output{Stdout: []byte(p)}, nil
			}
			return system.Output{}, &system.ExitError{Program: cmd.Path, ExitCode: 1, Stderr: "Failed to get session: No session"}
		}
		return system.Output{}, nil
	})
	appendTo(t, root, "/etc/passwd", "blog-designer:x:20001:20001::/run/racksail-sftp/blog-designer:/usr/sbin/nologin\n"+
		"blog-shell:x:20001:20001::/srv/racksail/accounts/blog:/bin/sh\n")
	padded := func(title string) string { return title + strings.Repeat("\x00", 24) }
	// The SSH server's processes for two sign-ins, titled after their
	// logins; one of the account's own processes titled like one of them;
	// and session 11's leader is gone.
	write(t, root, "/proc/4120/cmdline", padded("sshd-session: blog-designer [priv]"))
	write(t, root, "/proc/4120/status", "Name:\tsshd-session\nUid:\t0\t0\t0\t0\nGid:\t0\t0\t0\t0\n")
	write(t, root, "/proc/4388/cmdline", padded("sshd: blog-shell [priv]"))
	write(t, root, "/proc/4388/status", "Name:\tsshd\nUid:\t0\t0\t0\t0\n")
	write(t, root, "/proc/5230/cmdline", padded("sshd-session: blog-designer [priv]"))
	write(t, root, "/proc/5230/status", "Name:\tbash\nUid:\t20001\t20001\t20001\t20001\n")

	sessions, err := b.Logins.Sessions(ctx, []string{"blog-designer"})
	if err != nil || len(sessions) != 1 || sessions[0] != (system.LoginSession{ID: "3", Login: "blog-designer", From: "203.0.113.9"}) {
		t.Fatalf("the designer's sessions = %+v, %v", sessions, err)
	}
	sessions, err = b.Logins.Sessions(ctx, []string{"blog-shell"})
	if err != nil || len(sessions) != 1 || sessions[0] != (system.LoginSession{ID: "7", Login: "blog-shell", From: "2001:db8::7"}) {
		t.Fatalf("the shell's sessions = %+v, %v", sessions, err)
	}
	// With every login of the account named, as when it is suspended, the
	// sessions no login can be told for are the account's too.
	sessions, err = b.Logins.Sessions(ctx, []string{"blog-designer", "blog-shell"})
	var ids []string
	for _, s := range sessions {
		ids = append(ids, s.ID+" "+s.Login)
	}
	if err != nil || !slices.Equal(ids, []string{"11 blog", "12 blog", "3 blog-designer", "7 blog-shell"}) {
		t.Fatalf("the account's sessions = %v, %v", ids, err)
	}
	if sessions, err := b.Logins.Sessions(ctx, []string{"tester", "blog-nobody"}); err != nil || len(sessions) != 0 {
		t.Errorf("sessions of names that are no logins = %+v, %v", sessions, err)
	}

	runner.calls = nil
	ended, err := b.Logins.EndSessions(ctx, []string{"blog-designer"})
	if err != nil || ended != 1 {
		t.Fatalf("ended = %d, %v", ended, err)
	}
	var terminated []string
	for _, c := range runner.argv() {
		if strings.Contains(c, "terminate-session") {
			terminated = append(terminated, c)
		}
	}
	if !slices.Equal(terminated, []string{"/usr/bin/loginctl terminate-session -- 3"}) {
		t.Errorf("terminated = %v", terminated)
	}
}

// What logind lists is read as JSON, and an ID that could pass for an
// option never reaches loginctl.
func TestLoginSessionsListing(t *testing.T) {
	ctx := context.Background()
	b, runner, _, root := loginsBackend(t, func(cmd system.Command) (system.Output, error) {
		if cmd.Path == progLoginctl && cmd.Args[0] == "list-sessions" {
			// A systemd that lists no user IDs names the user alone.
			return system.Output{Stdout: []byte(`[{"session":"--all","user":"blog"},{"session":"c2","user":"blog","seat":"seat0","tty":"tty1"}]`)}, nil
		}
		return system.Output{Stdout: []byte("Leader=1\nRemoteHost=\n")}, nil
	})
	appendTo(t, root, "/etc/passwd", "blog-designer:x:20001:20001::/run/racksail-sftp/blog-designer:/usr/sbin/nologin\n")
	sessions, err := b.Logins.Sessions(ctx, []string{"blog-designer"})
	if err != nil || len(sessions) != 1 || sessions[0].ID != "c2" || sessions[0].Login != "blog" || sessions[0].From != "" {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}
	for _, c := range runner.argv() {
		if strings.Contains(c, "--all") {
			t.Errorf("ran %s", c)
		}
	}

	bad, _, _, badRoot := loginsBackend(t, func(cmd system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte("No sessions.\n")}, nil
	})
	appendTo(t, badRoot, "/etc/passwd", "blog-designer:x:20001:20001::/run/racksail-sftp/blog-designer:/usr/sbin/nologin\n")
	if _, err := bad.Logins.Sessions(ctx, []string{"blog-designer"}); err == nil {
		t.Error("loginctl's output that isn't JSON was taken")
	}
}

func TestSSHDTitles(t *testing.T) {
	for title, want := range map[string]string{
		"sshd-session: acme-designer [priv]\x00\x00\x00": "acme-designer",
		"sshd: acme-shell [priv]":                        "acme-shell",
		"sshd-session: acme-designer [priv]   ":          "acme-designer",
		"sshd-session: acme-designer@notty":              "",
		"sshd-session: unknown [net]":                    "",
		"sshd-session:  [priv]":                          "",
		"bash\x00-c\x00sshd: acme-x [priv]":              "",
		"/usr/sbin/sshd\x00-D":                           "",
	} {
		got, ok := sshdLogin([]byte(title))
		if got != want || ok != (want != "") {
			t.Errorf("%q = %q, %v", title, got, ok)
		}
	}
	for status, want := range map[string]bool{
		"Uid:\t0\t0\t0\t0\n":                     true,
		"Name:\tx\nUid:\t0\t20001\t0\t0\n":       false,
		"Uid:\t20001\t20001\t20001\t20001\n":     false,
		"Name:\tzombie\n":                        false,
		"Uid:\t0\t0\t0\t0\nGid:\t20001\t0\t0\t0": true,
	} {
		if got := runsAsRoot([]byte(status)); got != want {
			t.Errorf("%q = %v", status, got)
		}
	}
}

// SFTP logins' folders are mounted only in their jails, from a folder
// reached without following links.
func TestLoginBindsStayInJails(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	write(t, root, "/srv/racksail/accounts/blog/www/index.html", "page")
	if err := os.MkdirAll(filepath.Join(root, "etc/outside"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "etc/outside"), filepath.Join(root, "srv/racksail/accounts/blog/out")); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/etc/ssh", "/run/racksail-sftp/blog-designer", "/run/racksail-sftp/blog-designer/a/b", "/run/racksail-sftp/../x/y"} {
		if err := b.Logins.Bind(ctx, "/srv/racksail/accounts/blog", "www", target, true); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("binding on %s = %v", target, err)
		}
		if err := b.Logins.Unbind(ctx, target); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("unbinding %s = %v", target, err)
		}
	}
	jail := "/run/racksail-sftp/blog-designer/www"
	if err := b.Logins.Bind(ctx, "/srv/racksail/accounts/blog", "out", jail, true); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("binding a folder through a link = %v", err)
	}
	if ok, err := b.Logins.Bound(ctx, "/srv/racksail/accounts/blog", "www", jail, true); err != nil || ok {
		t.Errorf("bound before anything was mounted = %v, %v", ok, err)
	}
	if err := os.MkdirAll(filepath.Join(root, "run/racksail-sftp/blog-designer/www"), 0o755); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.Logins.Bound(ctx, "/srv/racksail/accounts/blog", "www", jail, true); err != nil || ok {
		t.Errorf("bound on an empty folder = %v, %v", ok, err)
	}
}
