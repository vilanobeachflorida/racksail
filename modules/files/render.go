package files

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What the module writes for the SSH server and the shell hosts, rendered
// from typed input alone so the same input always gives the same files.

// Kinds of logins.
const (
	LoginSFTP  = "sftp"
	LoginShell = "shell"
)

// loginSettings is what a login's drop-in of the SSH server's settings
// says.
type loginSettings struct {
	Kind    string
	Login   string
	Account string
	// Shown is the folder an SFTP login starts in, at the top of its jail.
	Shown    string
	ReadOnly bool
	// Password lets the login sign in with its password, and Keys with
	// its keys; a login with neither can't sign in.
	Password bool
	Keys     bool
	// Binary is the server's racksail executable, which a shell login's
	// sign-ins run to join the account's shell host.
	Binary string
	// Tunables are what hooks may change; the SSH server's own settings
	// apply where they are zero.
	Tunables sshTunables
}

var settingsWord = lazyregexp.New(`^[A-Za-z0-9_.-]{1,64}$`)

func (s loginSettings) check() error {
	switch {
	case s.Kind != LoginSFTP && s.Kind != LoginShell:
		return fmt.Errorf("login kind %q: %w", s.Kind, system.ErrInvalid)
	case !system.ValidLoginName(s.Account, s.Login):
		return fmt.Errorf("login %q of %q: %w", s.Login, s.Account, system.ErrInvalid)
	case s.Kind == LoginSFTP && !settingsWord.MatchString(s.Shown):
		return fmt.Errorf("folder name %q: %w", s.Shown, system.ErrInvalid)
	case s.Kind == LoginShell && s.Password:
		return fmt.Errorf("a shell login signs in with keys alone: %w", system.ErrInvalid)
	case s.Kind == LoginShell && !slices.Contains(system.RacksailBinaries, s.Binary):
		return fmt.Errorf("a shell login joins its shell with the racksail executable, not %q: %w", s.Binary, system.ErrInvalid)
	}
	return s.Tunables.check()
}

// renderLoginSettings renders a login's settings as a Match block of their
// own, which applies to that login alone. SFTP logins are kept in their
// jail and can only use SFTP; shell logins run the command that joins them
// to their account's sandbox, whatever they ask for. Neither may forward
// anything, nor read keys or run commands from what the account controls.
func renderLoginSettings(s loginSettings) ([]byte, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("# Managed by Racksail. Changes made here are overwritten.\n")
	if s.Kind == LoginSFTP {
		fmt.Fprintf(&b, "# An SFTP user of the account %s.\n", s.Account)
	} else {
		fmt.Fprintf(&b, "# The shell of the account %s.\n", s.Account)
	}
	fmt.Fprintf(&b, "Match User %s\n", s.Login)
	line := func(key, value string) { fmt.Fprintf(&b, "\t%s %s\n", key, value) }
	yesNo := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	line("AuthorizedKeysFile", system.SSHKeysFile(s.Login))
	line("AuthorizedKeysCommand", "none")
	line("AuthorizedPrincipalsFile", "none")
	line("PubkeyAuthentication", "yes")
	line("PasswordAuthentication", yesNo(s.Password))
	line("KbdInteractiveAuthentication", "no")
	line("HostbasedAuthentication", "no")
	switch {
	case s.Password && s.Keys:
		line("AuthenticationMethods", "publickey password")
	case s.Password:
		line("AuthenticationMethods", "password")
	default:
		line("AuthenticationMethods", "publickey")
	}
	if s.Kind == LoginSFTP {
		line("ChrootDirectory", system.SFTPJail(s.Login))
		cmd := "internal-sftp -l INFO -d /" + s.Shown
		if s.ReadOnly {
			cmd += " -R"
		}
		line("ForceCommand", cmd)
		line("PermitTTY", "no")
	} else {
		// The SSH server runs this with the login's shell, which exec
		// replaces, so nothing of the account's user but the guarded
		// join process waits outside the sandbox.
		line("ForceCommand", "exec "+s.Binary+" shell join "+s.Account)
		line("PermitTTY", "yes")
	}
	line("DisableForwarding", "yes")
	line("PermitTunnel", "no")
	line("PermitUserRC", "no")
	t := s.Tunables
	for _, n := range []struct {
		key string
		v   int
	}{{"MaxSessions", t.MaxSessions}, {"MaxAuthTries", t.MaxAuthTries}, {"ClientAliveInterval", t.ClientAliveInterval},
		{"ClientAliveCountMax", t.ClientAliveCountMax}, {"UnusedConnectionTimeout", t.UnusedConnectionTimeout}} {
		if n.v > 0 {
			line(n.key, strconv.Itoa(n.v))
		}
	}
	if t.LogLevel != "" {
		line("LogLevel", t.LogLevel)
	}
	return []byte(b.String()), nil
}

// renderKeys renders the keys file of a login: each key with what it may
// do held to what the login is for, whatever its sign-in asks for.
func renderKeys(kind string, keys []string) ([]byte, error) {
	var b strings.Builder
	b.WriteString("# Managed by Racksail. Changes made here are overwritten.\n")
	opts := "restrict"
	if kind == LoginShell {
		opts = "restrict,pty"
	}
	for _, k := range keys {
		line, err := authorizedLine(k)
		if err != nil {
			return nil, fmt.Errorf("an SSH key that can't be read: %w", system.ErrInvalid)
		}
		b.WriteString(opts + " " + line + "\n")
	}
	return []byte(b.String()), nil
}

// Shell host units: a socket systemd holds for each account with shell
// access, which only the account's IDs reach, and the service it starts
// in the account's sandbox on the first connection.
func shellSocketUnit(slug string) string  { return "racksail-shell-" + slug + ".socket" }
func shellServiceUnit(slug string) string { return "racksail-shell-" + slug + ".service" }

// renderShellUnits renders the units of an account's shell host, run by
// the server's racksail executable.
func renderShellUnits(slug, binary string) (socket, service []byte, err error) {
	if !system.ValidAccountSlug(slug) {
		return nil, nil, fmt.Errorf("account %q: %w", slug, system.ErrInvalid)
	}
	dir := system.AccountDir(slug)
	description := "Racksail shell host of " + slug
	socket, err = system.SocketSpec{
		Description: description, ListenStream: []string{system.ShellSocket(slug)},
		SocketUser: slug, SocketGroup: slug, SocketMode: 0o600, Service: shellServiceUnit(slug),
		RemoveOnStop: true, WantedBy: []string{"sockets.target"},
	}.Render()
	if err != nil {
		return nil, nil, err
	}
	service, err = system.ServiceSpec{
		Description: description,
		Type:        "exec",
		ExecStart:   []string{binary, "shell", "host", "--account", slug},
		Slice:       system.AccountSlice(slug),
		Environment: map[string]string{"HOME": dir, "LANG": "C.UTF-8"},
		// Shells and what they run end with the host, which stops once it
		// has had nothing to do for a while.
		WorkingDirectory: dir,
		SyslogIdentifier: "racksail-shell",
		StopTimeout:      10 * time.Second,
		// What runs in a shell is anything the account runs, JIT
		// compilers included. Postfix's sendmail, which can't run here,
		// fails at once without the spool rather than try again for ever.
		Sandbox: &system.Sandbox{User: slug, Group: slug, BindPaths: []string{dir}, Hidden: []string{spoolDir}, AllowWriteExecute: true},
	}.Render()
	return socket, service, err
}

// spoolDir is the system's spool, Postfix's queue among what it holds.
const spoolDir = "/var/spool"

// shellSendmail and shellPHPINI are the files of an account's shells in
// system.ShellConfigDir: the sendmail first on their path, and PHP's
// settings for mail().
func shellSendmail(slug string) string { return path.Join(system.ShellBinDir(slug), "sendmail") }
func shellPHPINI(slug string) string   { return path.Join(system.ShellPHPDir(slug), "sendmail.ini") }

// renderShellSendmail renders the sendmail of accounts' shells, which runs
// Racksail's: it hands what it sends to the mail service, which knows the
// account by the user the kernel says ran it.
func renderShellSendmail(binary string) []byte {
	return []byte("#!/bin/sh\n" + system.GeneratedHeader + "\nexec " + binary + " sendmail \"$@\"\n")
}

// renderShellPHPINI renders what PHP run in a shell reads after its own
// settings: Racksail's sendmail, which mail() and the libraries that read
// sendmail_path then send with.
func renderShellPHPINI(binary string) []byte {
	return []byte("; " + system.GeneratedHeader + "\n; What an account's shells ask of PHP.\n[PHP]\nsendmail_path = \"" + binary + " sendmail -t -i\"\n")
}
