package system

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Logins are the names people sign in to an account with over SSH besides
// the account's own user: SFTP users and the account's shell sign-in. Each
// is a Linux user that shares the user and group IDs of the account it
// belongs to, so what it writes is the account's, as the account's
// services see it. A login's sign-ins go through the SSH server, which keeps
// SFTP logins in a directory of their own (Bind) and sends shell logins to
// the account's sandbox.
//
// Sign-ins run in logind's sessions, outside the account's slice, so the
// user manager logind would start for the account's IDs, which runs units
// it finds in the account's own directory, is masked while the account has
// a login, and nothing of the account's runs outside its sandbox.
type Logins interface {
	// Lookup describes a login; a name that is no login, an ordinary user
	// among them, is ErrNotFound.
	Lookup(ctx context.Context, name string) (Login, error)
	// List lists the logins of an account's user, or every login when
	// account is empty, sorted by name.
	List(ctx context.Context, account string) ([]Login, error)
	// Create adds a login sharing the IDs of its account's user, which
	// must exist; a name taken by any user or group is ErrExists.
	Create(ctx context.Context, l Login) error
	// Update changes a login's home, shell, comment and password hash.
	Update(ctx context.Context, l Login) error
	// Delete removes a login, and nothing else: not its home, nor its
	// account's user or group, nor what runs with their IDs.
	Delete(ctx context.Context, name string) error
	// Bind mounts the directory dir, which is relative to root and reached
	// from it without following symbolic links, on target, an empty
	// directory, without set-ID programs or device files, and read-only
	// when asked.
	Bind(ctx context.Context, root, dir, target string, readOnly bool) error
	// Bound reports whether target has the directory dir below root mounted
	// on it, read-only or not as asked.
	Bound(ctx context.Context, root, dir, target string, readOnly bool) (bool, error)
	// Unbind unmounts what is mounted on target; nothing mounted there is
	// no error.
	Unbind(ctx context.Context, target string) error
	// Sessions lists the open sign-ins of the logins named.
	Sessions(ctx context.Context, names []string) ([]LoginSession, error)
	// EndSessions ends the open sign-ins of the logins named and reports
	// how many it ended.
	EndSessions(ctx context.Context, names []string) (int, error)
}

// Login is a sign-in name that shares an account's IDs.
type Login struct {
	Name string `json:"name"`
	// Account is the account's user, whose IDs the login shares.
	Account string `json:"account"`
	UID     int    `json:"uid"`
	GID     int    `json:"gid"`
	Home    string `json:"home"`
	Shell   string `json:"shell"`
	Comment string `json:"comment,omitempty"`
	// PasswordHash is a crypt(3) hash the login signs in with; empty means
	// no password, so only keys sign it in. It never leaves the agent.
	PasswordHash string `json:"-"`
}

// LoginSession is one open sign-in of a login.
type LoginSession struct {
	ID    string `json:"id" doc:"The session, as logind names it"`
	Login string `json:"login" doc:"The login that signed in"`
	// From is the address the sign-in came from, when the session says.
	From string `json:"from,omitempty" doc:"Where the sign-in came from"`
}

// Where logins' sign-ins are set up.
const (
	// SFTPJailsDir holds the directory each SFTP login is kept to, with
	// what it may reach mounted inside. It is on /run, so after a restart a
	// login can't sign in until its directory is mounted again rather than
	// find it empty.
	SFTPJailsDir = "/run/racksail-sftp"
	// SSHConfigDir is where Debian's SSH server reads further settings
	// from, and SSHKeysDir where the keys of logins are kept, out of their
	// own reach.
	SSHConfigDir = "/etc/ssh/sshd_config.d"
	SSHKeysDir   = "/etc/ssh/racksail-keys"
	// ShellSocketDir holds the sockets of accounts' shell hosts.
	ShellSocketDir = "/run/racksail-shell"
)

// Shells logins sign in with: nothing for SFTP logins, whose sign-ins the
// SSH server serves itself, and a shell for shell logins, through which the
// SSH server runs the command that joins them to the account's sandbox.
const (
	LoginShellNone = "/usr/sbin/nologin"
	LoginShellSh   = "/bin/sh"
)

// loginPattern is a login's name: the account's slug, a dash and a name of
// its own, which keeps every login apart from the system's users and from
// other accounts'.
var loginPattern = lazyregexp.New(`^[a-z][a-z0-9]{2,15}-[a-z0-9][a-z0-9_-]{0,14}$`)

// accountSlugPattern is an account's slug (decision D3).
var accountSlugPattern = lazyregexp.New(`^[a-z][a-z0-9]{2,15}$`)

// cryptPattern is a crypt(3) hash Debian's libxcrypt reads: yescrypt,
// SHA-512, SHA-256, MD5 or bcrypt.
var cryptPattern = lazyregexp.New(`^\$(y|6|5|1|2[aby])\$[./0-9A-Za-z$=,]{8,512}$`)

// jailNamePattern is a name the directory an SFTP login reaches is shown
// under at the top of its own.
var jailNamePattern = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)

// ValidLoginName reports whether name can be a login of the account slug.
func ValidLoginName(slug, name string) bool {
	return accountSlugPattern.MatchString(slug) && loginPattern.MatchString(name) && strings.HasPrefix(name, slug+"-")
}

// ValidAccountSlug reports whether slug can name an account (decision D3).
func ValidAccountSlug(slug string) bool { return accountSlugPattern.MatchString(slug) }

// ValidCryptHash reports whether h is a crypt(3) hash a login can sign in
// with.
func ValidCryptHash(h string) bool { return cryptPattern.MatchString(h) }

// SFTPJail returns the directory an SFTP login is kept to.
func SFTPJail(login string) string { return path.Join(SFTPJailsDir, login) }

// SFTPMountName is what an SFTP login sees the directory it reaches as, at
// the top of its jail: the directory's own name when it is a plain one,
// the account's slug for the account's whole directory, and "files"
// otherwise.
func SFTPMountName(slug, dir string) string {
	if dir == "" || dir == "." {
		return slug
	}
	if name := path.Base(dir); name != "." && name != ".." && jailNamePattern.MatchString(name) {
		return name
	}
	return "files"
}

// SSHKeysFile returns where the keys a login signs in with are kept.
func SSHKeysFile(login string) string { return path.Join(SSHKeysDir, login) }

// SSHConfigFile returns the drop-in of the SSH server's settings that
// holds a login's settings.
func SSHConfigFile(login string) string { return path.Join(SSHConfigDir, "racksail-"+login+".conf") }

// ShellSocket returns the socket of an account's shell host.
func ShellSocket(slug string) string { return path.Join(ShellSocketDir, slug+".sock") }

// ShellConfigDir returns the folder of what an account's shells run with:
// the sendmail that sends from inside their sandbox.
func ShellConfigDir(slug string) string { return path.Join(GeneratedDir, "shell-"+slug) }

// ShellBinDir returns the folder first on the path of an account's shells,
// which holds a sendmail that runs Racksail's: Postfix's can't run in
// their sandbox.
func ShellBinDir(slug string) string { return path.Join(ShellConfigDir(slug), "bin") }

// ShellPHPDir returns the folder of settings PHP reads after its own in an
// account's shells: Racksail's sendmail, for mail().
func ShellPHPDir(slug string) string { return path.Join(ShellConfigDir(slug), "php.d") }

// Validate checks a login before it is created or changed.
func (l Login) Validate() error {
	switch {
	case !ValidLoginName(l.Account, l.Name):
		return fmt.Errorf("login %q of account %q: %w", l.Name, l.Account, ErrInvalid)
	case l.UID < AccountUIDMin || l.UID > AccountUIDMax || l.GID < AccountUIDMin || l.GID > AccountUIDMax:
		return fmt.Errorf("login %s shares ids %d:%d, outside the accounts' range: %w", l.Name, l.UID, l.GID, ErrInvalid)
	case l.Shell != LoginShellNone && l.Shell != LoginShellSh:
		return fmt.Errorf("login %s can't have the shell %q: %w", l.Name, l.Shell, ErrInvalid)
	case !path.IsAbs(l.Home) || path.Clean(l.Home) != l.Home || strings.ContainsAny(l.Home, ":\n"):
		return fmt.Errorf("login %s has the home %q: %w", l.Name, l.Home, ErrInvalid)
	case l.PasswordHash != "" && !ValidCryptHash(l.PasswordHash):
		return fmt.Errorf("login %s has a password hash that isn't one crypt(3) reads: %w", l.Name, ErrInvalid)
	case strings.ContainsAny(l.Comment, ":,\n\x00") || len(l.Comment) > 128:
		// A comma would end the comment's first field, the only one read
		// back.
		return fmt.Errorf("login %s has a comment passwd can't hold: %w", l.Name, ErrInvalid)
	}
	return nil
}

// UserManagerUnit is the unit of the user manager logind starts for a
// user ID when someone signs in with it, which is masked for accounts
// with logins.
func UserManagerUnit(uid int) string { return fmt.Sprintf("user@%d.service", uid) }
