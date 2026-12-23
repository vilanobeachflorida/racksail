package linux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// progChpasswd sets password hashes from its standard input, so a hash
// never shows on a command line other users can read.
const progChpasswd = "/usr/sbin/chpasswd"

// unitDir is where the masks of user managers go.
const unitDir = "/etc/systemd/system"

type logins struct {
	h     *host
	units system.Units
}

// accountOf returns the account a login name belongs to: the part before
// its first dash.
func accountOf(name string) string {
	slug, _, _ := strings.Cut(name, "-")
	return slug
}

// login finds a login in the account files: a user whose name is one of its
// account's logins and who shares the IDs of the account's user.
func (db *accountDB) login(name string, hashes map[string]string) (system.Login, bool) {
	u, ok := db.user(name)
	if !ok {
		return system.Login{}, false
	}
	acct, ok := db.user(accountOf(name))
	if !ok || !system.ValidLoginName(acct.Name, name) || acct.UID != u.UID || acct.GID != u.GID ||
		u.UID < system.AccountUIDMin || u.UID > system.AccountUIDMax || acct.Home != system.AccountDir(acct.Name) {
		return system.Login{}, false
	}
	return system.Login{
		Name: u.Name, Account: acct.Name, UID: u.UID, GID: u.GID, Home: u.Home, Shell: u.Shell, Comment: u.Comment,
		PasswordHash: hashes[name],
	}, true
}

// shadowHashes reads the password hashes of /etc/shadow; a locked or
// empty password has none.
func (h *host) shadowHashes() (map[string]string, error) {
	data, err := h.readOptional("/etc/shadow")
	if err != nil {
		return nil, fmt.Errorf("reading /etc/shadow: %w", err)
	}
	out := map[string]string{}
	eachLine(data, func(line string) {
		f := strings.Split(line, ":")
		if len(f) < 2 || !system.ValidCryptHash(f[1]) {
			return
		}
		out[f[0]] = f[1]
	})
	return out, nil
}

func (l *logins) read() (*accountDB, map[string]string, error) {
	db, err := l.h.accounts()
	if err != nil {
		return nil, nil, err
	}
	hashes, err := l.h.shadowHashes()
	if err != nil {
		return nil, nil, err
	}
	return db, hashes, nil
}

func (l *logins) Lookup(ctx context.Context, name string) (system.Login, error) {
	db, hashes, err := l.read()
	if err != nil {
		return system.Login{}, err
	}
	login, ok := db.login(name, hashes)
	if !ok {
		return system.Login{}, fmt.Errorf("login %s: %w", name, system.ErrNotFound)
	}
	return login, nil
}

func (l *logins) List(ctx context.Context, account string) ([]system.Login, error) {
	db, hashes, err := l.read()
	if err != nil {
		return nil, err
	}
	var out []system.Login
	for _, u := range db.users {
		if account != "" && accountOf(u.Name) != account {
			continue
		}
		if login, ok := db.login(u.Name, hashes); ok {
			out = append(out, login)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (l *logins) Create(ctx context.Context, login system.Login) error {
	if err := login.Validate(); err != nil {
		return err
	}
	db, err := l.h.accounts()
	if err != nil {
		return err
	}
	if _, taken := db.user(login.Name); taken {
		return fmt.Errorf("user %s: %w", login.Name, system.ErrExists)
	}
	if _, taken := db.group(login.Name); taken {
		return fmt.Errorf("group %s: %w", login.Name, system.ErrExists)
	}
	acct, ok := db.user(login.Account)
	if !ok {
		return fmt.Errorf("account user %s: %w", login.Account, system.ErrNotFound)
	}
	if acct.UID != login.UID || acct.GID != login.GID {
		return fmt.Errorf("login %s would share ids %d:%d, but %s has %d:%d: %w", login.Name, login.UID, login.GID, acct.Name, acct.UID, acct.GID, system.ErrInvalid)
	}
	// The user manager must be masked before anyone can sign in with the
	// account's IDs.
	if err := l.maskUserManager(ctx, login.UID); err != nil {
		return err
	}
	// --non-unique gives the login the account's IDs; subordinate IDs are
	// the account's alone.
	args := []string{"--non-unique", "--uid", strconv.Itoa(login.UID), "--gid", strconv.Itoa(login.GID), "--no-create-home",
		"--no-user-group", "--home-dir", login.Home, "--shell", login.Shell, "-K", "SUB_UID_COUNT=0", "-K", "SUB_GID_COUNT=0"}
	if login.Comment != "" {
		args = append(args, "--comment", login.Comment)
	}
	args = append(args, "--", login.Name)
	if _, err := l.h.exec(ctx, progUseradd, args...); err != nil {
		return fmt.Errorf("creating login %s: %w", login.Name, err)
	}
	return l.setPassword(ctx, login.Name, login.PasswordHash)
}

func (l *logins) Update(ctx context.Context, login system.Login) error {
	if err := login.Validate(); err != nil {
		return err
	}
	cur, err := l.Lookup(ctx, login.Name)
	if err != nil {
		return err
	}
	if cur.UID != login.UID || cur.GID != login.GID || cur.Account != login.Account {
		return fmt.Errorf("login %s shares the ids of %s, which don't change: %w", login.Name, cur.Account, system.ErrInvalid)
	}
	if err := l.maskUserManager(ctx, login.UID); err != nil {
		return err
	}
	if cur.Home != login.Home || cur.Shell != login.Shell || cur.Comment != login.Comment {
		if _, err := l.h.exec(ctx, progUsermod, "--home", login.Home, "--shell", login.Shell, "--comment", login.Comment, "--", login.Name); err != nil {
			return fmt.Errorf("updating login %s: %w", login.Name, err)
		}
	}
	if cur.PasswordHash != login.PasswordHash {
		return l.setPassword(ctx, login.Name, login.PasswordHash)
	}
	return nil
}

// setPassword writes a login's hash, or a lock that no password matches.
func (l *logins) setPassword(ctx context.Context, name, hash string) error {
	if hash == "" {
		hash = "!"
	}
	if _, err := l.h.execInput(ctx, []byte(name+":"+hash+"\n"), progChpasswd, "--encrypted"); err != nil {
		return fmt.Errorf("setting the password of %s: %w", name, err)
	}
	return nil
}

func (l *logins) Delete(ctx context.Context, name string) error {
	login, err := l.Lookup(ctx, name)
	if err != nil {
		return err
	}
	// The account's services run with the login's IDs, so userdel would
	// always find it in use; --force removes the name alone, as no
	// --remove asks for its home.
	if _, err := l.h.exec(ctx, progUserdel, "--force", "--", name); err != nil {
		return fmt.Errorf("deleting login %s: %w", name, err)
	}
	rest, err := l.List(ctx, login.Account)
	if err != nil || len(rest) > 0 {
		return err
	}
	return l.unmaskUserManager(ctx, login.UID)
}

// maskUserManager keeps logind from starting a user manager for an
// account's IDs, which would run units it finds in the account's own
// directory outside the account's sandbox.
func (l *logins) maskUserManager(ctx context.Context, uid int) error {
	link := l.h.path(path.Join(unitDir, system.UserManagerUnit(uid)))
	if target, err := os.Readlink(link); err == nil && target == "/dev/null" {
		return nil
	}
	if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return mapErr("mask", link, err)
	}
	if err := os.Symlink("/dev/null", link); err != nil {
		return mapErr("mask", link, err)
	}
	return l.units.DaemonReload(ctx)
}

// unmaskUserManager lifts the mask once the account has no login left.
func (l *logins) unmaskUserManager(ctx context.Context, uid int) error {
	link := l.h.path(path.Join(unitDir, system.UserManagerUnit(uid)))
	if target, err := os.Readlink(link); err != nil || target != "/dev/null" {
		return nil
	}
	if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return mapErr("unmask", link, err)
	}
	return l.units.DaemonReload(ctx)
}

// openBelow opens dir below root as a directory, one part at a time
// without following symbolic links, as views of what accounts can change
// do. The caller closes it.
func (h *host) openBelow(root, dir string) (*fdDir, error) {
	clean, err := system.CleanTreeName(dir)
	if err != nil {
		return nil, err
	}
	parts, err := nameParts(clean)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Open(h.path(root), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, mapErr("open", root, err)
	}
	top := &fdDir{h: h, fd: fd, path: root}
	defer top.close()
	return top.dir(parts)
}

// checkTarget holds bind mounts to the directories of SFTP logins.
func checkTarget(target string) error {
	if path.Clean(target) != target || path.Dir(path.Dir(target)) != system.SFTPJailsDir {
		return fmt.Errorf("%s isn't a directory of an SFTP login: %w", target, system.ErrInvalid)
	}
	return nil
}

func (l *logins) Bind(ctx context.Context, root, dir, target string, readOnly bool) error {
	if err := checkTarget(target); err != nil {
		return err
	}
	src, err := l.h.openBelow(root, dir)
	if err != nil {
		return err
	}
	defer src.close()
	if err := bindDir(src.fd, l.h.path(target), readOnly); err != nil {
		return mapErr("bind", target, err)
	}
	return nil
}

func (l *logins) Bound(ctx context.Context, root, dir, target string, readOnly bool) (bool, error) {
	if err := checkTarget(target); err != nil {
		return false, err
	}
	src, err := l.h.openBelow(root, dir)
	if err != nil {
		return false, err
	}
	defer src.close()
	var want, have unix.Stat_t
	if err := unix.Fstat(src.fd, &want); err != nil {
		return false, mapErr("stat", path.Join(root, dir), err)
	}
	if err := unix.Lstat(l.h.path(target), &have); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false, nil
		}
		return false, mapErr("stat", target, err)
	}
	if want.Dev != have.Dev || want.Ino != have.Ino {
		return false, nil
	}
	ro, err := mountedReadOnly(l.h.path(target))
	if err != nil {
		return false, mapErr("statfs", target, err)
	}
	return ro == readOnly, nil
}

func (l *logins) Unbind(ctx context.Context, target string) error {
	if err := checkTarget(target); err != nil {
		return err
	}
	if err := unbindDir(l.h.path(target)); err != nil {
		return mapErr("unmount", target, err)
	}
	return nil
}

// loginctlSession is a session as loginctl list-sessions writes it in
// JSON. uid is there from systemd 247 on.
type loginctlSession struct {
	Session string `json:"session"`
	UID     *int   `json:"uid"`
	User    string `json:"user"`
}

// Sessions lists the sessions of the logins named. logind keys a session's
// user by its user ID, and every login of an account shares the account's
// IDs, so it reports the account's own user for all of them. What tells
// the logins apart is the SSH server's process that leads each session:
// it runs as root and is titled after the login that signed in, such as
// "sshd-session: acme-designer [priv]". A session whose leader doesn't say,
// because it is gone or isn't the SSH server's, is the account's as a
// whole: it is listed, under the account's own user, only when every login
// of the account is named, as when the account is suspended.
func (l *logins) Sessions(ctx context.Context, names []string) ([]system.LoginSession, error) {
	if len(names) == 0 {
		return nil, nil
	}
	db, err := l.h.accounts()
	if err != nil {
		return nil, err
	}
	// The logins named, by the user ID they share.
	wanted := map[int][]string{}
	for _, n := range names {
		if login, ok := db.login(n, nil); ok && !slices.Contains(wanted[login.UID], n) {
			wanted[login.UID] = append(wanted[login.UID], n)
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	out, err := l.h.exec(ctx, progLoginctl, "list-sessions", "--no-pager", "--output=json")
	if err != nil {
		return nil, fmt.Errorf("listing sessions: %w", err)
	}
	var listed []loginctlSession
	if err := json.Unmarshal(out, &listed); err != nil {
		return nil, fmt.Errorf("reading loginctl's sessions: %w", err)
	}
	var sessions []system.LoginSession
	for _, s := range listed {
		uid, ok := s.uid(db)
		if !ok || len(wanted[uid]) == 0 || !sessionIDPattern(s.Session) {
			continue
		}
		props, err := l.sessionProperties(ctx, s.Session)
		if err != nil {
			// The session ended since it was listed.
			continue
		}
		name, known := l.signedIn(db, props["Leader"], uid)
		switch {
		case known && slices.Contains(wanted[uid], name):
		case !known && db.everyLogin(uid, wanted[uid]):
			if name = s.User; name == "" {
				name = db.accountWith(uid)
			}
		default:
			continue
		}
		sessions = append(sessions, system.LoginSession{ID: s.Session, Login: name, From: props["RemoteHost"]})
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].ID < sessions[j].ID })
	return sessions, nil
}

// uid returns the user ID a session is of: the one loginctl lists, or for
// a systemd too old to list it, that of the user it names.
func (s loginctlSession) uid(db *accountDB) (int, bool) {
	if s.UID != nil {
		return *s.UID, true
	}
	u, ok := db.user(s.User)
	return u.UID, ok
}

// sessionProperties reads the properties of a session that Sessions uses.
func (l *logins) sessionProperties(ctx context.Context, id string) (map[string]string, error) {
	out, err := l.h.exec(ctx, progLoginctl, "show-session", "--property=Leader,RemoteHost", "--", id)
	if err != nil {
		return nil, err
	}
	props := map[string]string{}
	eachLine(out, func(line string) {
		if k, v, ok := strings.Cut(line, "="); ok {
			props[k] = strings.TrimSpace(v)
		}
	})
	return props, nil
}

// signedIn returns the login whose sign-in a session's leader is: the SSH
// server's privileged process for it, which runs as root and is titled
// after the login, and the login must share the session's user ID. A
// process of the account's own could take any title, so only root's count.
func (l *logins) signedIn(db *accountDB, leader string, uid int) (string, bool) {
	pid, err := strconv.Atoi(leader)
	if err != nil || pid <= 1 {
		return "", false
	}
	status, err := os.ReadFile(l.h.path(path.Join("/proc", strconv.Itoa(pid), "status")))
	if err != nil || !runsAsRoot(status) {
		return "", false
	}
	cmdline, err := os.ReadFile(l.h.path(path.Join("/proc", strconv.Itoa(pid), "cmdline")))
	if err != nil {
		return "", false
	}
	name, ok := sshdLogin(cmdline)
	if !ok {
		return "", false
	}
	login, ok := db.login(name, nil)
	return name, ok && login.UID == uid
}

// runsAsRoot reports whether /proc/<pid>/status says every user ID of the
// process is root's.
func runsAsRoot(status []byte) bool {
	root := false
	eachLine(status, func(line string) {
		if rest, ok := strings.CutPrefix(line, "Uid:"); ok {
			ids := strings.Fields(rest)
			root = len(ids) > 0
			for _, id := range ids {
				root = root && id == "0"
			}
		}
	})
	return root
}

// sshdLogin returns the login the SSH server's privileged process for a
// sign-in names in its title: "sshd-session: NAME [priv]", or before
// OpenSSH 9.8 "sshd: NAME [priv]". The title takes the place of the
// process's arguments, padded with NULs.
func sshdLogin(cmdline []byte) (string, bool) {
	title, _, _ := strings.Cut(string(cmdline), "\x00")
	title = strings.TrimRight(title, " ")
	rest, ok := strings.CutPrefix(title, "sshd-session: ")
	if !ok {
		rest, ok = strings.CutPrefix(title, "sshd: ")
	}
	if !ok {
		return "", false
	}
	name, ok := strings.CutSuffix(rest, " [priv]")
	if !ok || name == "" || strings.ContainsAny(name, " \t") {
		return "", false
	}
	return name, true
}

// everyLogin reports whether names holds every login with the user ID uid.
func (db *accountDB) everyLogin(uid int, names []string) bool {
	for _, u := range db.users {
		if login, ok := db.login(u.Name, nil); ok && login.UID == uid && !slices.Contains(names, u.Name) {
			return false
		}
	}
	return true
}

// accountWith returns the account's user that has the user ID uid.
func (db *accountDB) accountWith(uid int) string {
	for _, u := range db.users {
		if u.UID == uid && u.Home == system.AccountDir(u.Name) {
			return u.Name
		}
	}
	return strconv.Itoa(uid)
}

// sessionIDPattern reports whether id looks like a logind session's ID,
// which is passed to loginctl.
func sessionIDPattern(id string) bool {
	if id == "" || len(id) > 32 || strings.HasPrefix(id, "-") {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

func (l *logins) EndSessions(ctx context.Context, names []string) (int, error) {
	sessions, err := l.Sessions(ctx, names)
	if err != nil {
		return 0, err
	}
	ended := 0
	var errs []error
	for _, s := range sessions {
		if _, err := l.h.exec(ctx, progLoginctl, "terminate-session", "--", s.ID); err != nil {
			errs = append(errs, fmt.Errorf("ending session %s of %s: %w", s.ID, s.Login, err))
			continue
		}
		ended++
	}
	return ended, errors.Join(errs...)
}
