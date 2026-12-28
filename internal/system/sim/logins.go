package sim

import (
	"context"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// loginState is what the simulated server keeps of logins besides their
// users: password hashes, the directories bound into SFTP logins' jails,
// the masked user managers and the open sign-ins tests start.
type loginState struct {
	Hashes   map[string]string     `json:"hashes,omitempty"`
	Binds    map[string]simBind    `json:"binds,omitempty"`
	Masked   []int                 `json:"masked,omitempty"`
	Sessions []system.LoginSession `json:"sessions,omitempty"`
	NextID   int                   `json:"nextId,omitempty"`
}

// simBind is a directory mounted on an SFTP login's jail, with the device
// and the filesystem it was on then.
type simBind struct {
	Root     string `json:"root"`
	Dir      string `json:"dir"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	Device   string `json:"device,omitempty"`
	FSType   string `json:"fsType,omitempty"`
}

// loginsState returns the machine's login state, making it the first
// time. The caller holds m.mu.
func (m *Machine) loginsState() *loginState {
	if m.logins == nil {
		m.logins = &loginState{}
	}
	if m.logins.Hashes == nil {
		m.logins.Hashes = map[string]string{}
	}
	if m.logins.Binds == nil {
		m.logins.Binds = map[string]simBind{}
	}
	return m.logins
}

type simLogins struct{ m *Machine }

// accountOf returns the account a login name belongs to.
func accountOf(name string) string {
	slug, _, _ := strings.Cut(name, "-")
	return slug
}

// login finds a login among the users. The caller holds m.mu.
func (m *Machine) login(name string) (system.Login, bool) {
	u, ok := m.users[name]
	if !ok {
		return system.Login{}, false
	}
	acct, ok := m.users[accountOf(name)]
	if !ok || !system.ValidLoginName(acct.Name, name) || acct.UID != u.UID || acct.GID != u.GID ||
		u.UID < system.AccountUIDMin || u.UID > system.AccountUIDMax || acct.Home != system.AccountDir(acct.Name) {
		return system.Login{}, false
	}
	hash := ""
	if m.logins != nil {
		hash = m.logins.Hashes[name]
	}
	return system.Login{Name: u.Name, Account: acct.Name, UID: u.UID, GID: u.GID, Home: u.Home, Shell: u.Shell, Comment: u.Comment, PasswordHash: hash}, true
}

func (l simLogins) Lookup(ctx context.Context, name string) (system.Login, error) {
	m := l.m
	if err := m.lock(ctx); err != nil {
		return system.Login{}, err
	}
	defer m.mu.Unlock()
	login, ok := m.login(name)
	if !ok {
		return system.Login{}, notFound("login " + name)
	}
	return login, nil
}

func (l simLogins) List(ctx context.Context, account string) ([]system.Login, error) {
	m := l.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	var out []system.Login
	for name := range m.users {
		if account != "" && accountOf(name) != account {
			continue
		}
		if login, ok := m.login(name); ok {
			out = append(out, login)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (l simLogins) Create(ctx context.Context, login system.Login) error {
	if err := login.Validate(); err != nil {
		return err
	}
	m := l.m
	m.delay(ctx, opCreateUser, 0)
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("logins", "create", login.Name); err != nil {
		return err
	}
	if _, taken := m.users[login.Name]; taken {
		return fmt.Errorf("user %s: %w", login.Name, system.ErrExists)
	}
	if _, taken := m.groups[login.Name]; taken {
		return fmt.Errorf("group %s: %w", login.Name, system.ErrExists)
	}
	acct, ok := m.users[login.Account]
	if !ok {
		return notFound("account user " + login.Account)
	}
	if acct.UID != login.UID || acct.GID != login.GID {
		return invalid("login %s would share ids %d:%d, but %s has %d:%d", login.Name, login.UID, login.GID, acct.Name, acct.UID, acct.GID)
	}
	st := m.loginsState()
	if !slices.Contains(st.Masked, login.UID) {
		st.Masked = append(st.Masked, login.UID)
	}
	m.users[login.Name] = &system.User{Name: login.Name, UID: login.UID, GID: login.GID, Home: login.Home, Shell: login.Shell, Comment: login.Comment, Locked: login.PasswordHash == ""}
	if login.PasswordHash != "" {
		st.Hashes[login.Name] = login.PasswordHash
	}
	return nil
}

func (l simLogins) Update(ctx context.Context, login system.Login) error {
	if err := login.Validate(); err != nil {
		return err
	}
	m := l.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("logins", "update", login.Name); err != nil {
		return err
	}
	cur, ok := m.login(login.Name)
	if !ok {
		return notFound("login " + login.Name)
	}
	if cur.UID != login.UID || cur.GID != login.GID || cur.Account != login.Account {
		return invalid("login %s shares the ids of %s, which don't change", login.Name, cur.Account)
	}
	u := m.users[login.Name]
	u.Home, u.Shell, u.Comment, u.Locked = login.Home, login.Shell, login.Comment, login.PasswordHash == ""
	st := m.loginsState()
	if login.PasswordHash == "" {
		delete(st.Hashes, login.Name)
	} else {
		st.Hashes[login.Name] = login.PasswordHash
	}
	return nil
}

func (l simLogins) Delete(ctx context.Context, name string) error {
	m := l.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("logins", "delete", name); err != nil {
		return err
	}
	login, ok := m.login(name)
	if !ok {
		return notFound("login " + name)
	}
	delete(m.users, name)
	st := m.loginsState()
	delete(st.Hashes, name)
	for n := range m.users {
		if other, ok := m.login(n); ok && other.UID == login.UID {
			return nil
		}
	}
	st.Masked = slices.DeleteFunc(st.Masked, func(uid int) bool { return uid == login.UID })
	return nil
}

// checkJailTarget holds bind mounts to the directories of SFTP logins.
func checkJailTarget(target string) error {
	if path.Clean(target) != target || path.Dir(path.Dir(target)) != system.SFTPJailsDir {
		return invalid("%s isn't a directory of an SFTP login", target)
	}
	return nil
}

func (l simLogins) Bind(ctx context.Context, root, dir, target string, readOnly bool) error {
	if err := checkJailTarget(target); err != nil {
		return err
	}
	clean, err := system.CleanTreeName(dir)
	if err != nil {
		return err
	}
	m := l.m
	src := path.Join(root, clean)
	// The directory is reached without following links, as on a server.
	if info, err := (simFiles{m}).Beneath(root).Stat(ctx, src); err != nil {
		return err
	} else if !info.IsDir() {
		return invalid("%s isn't a directory", src)
	}
	if info, err := (simFiles{m}).Stat(ctx, target); err != nil {
		return err
	} else if !info.IsDir() {
		return invalid("%s isn't a directory", target)
	}
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("logins", "bind", target); err != nil {
		return err
	}
	b := simBind{Root: root, Dir: clean, ReadOnly: readOnly}
	if mt, ok := m.mountOf(src); ok {
		b.Device, b.FSType = mt.Source, mt.FSType
	}
	m.loginsState().Binds[target] = b
	return nil
}

func (l simLogins) Bound(ctx context.Context, root, dir, target string, readOnly bool) (bool, error) {
	if err := checkJailTarget(target); err != nil {
		return false, err
	}
	clean, err := system.CleanTreeName(dir)
	if err != nil {
		return false, err
	}
	m := l.m
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	if m.logins == nil {
		return false, nil
	}
	b, ok := m.logins.Binds[target]
	return ok && b.Root == root && b.Dir == clean && b.ReadOnly == readOnly, nil
}

func (l simLogins) Unbind(ctx context.Context, target string) error {
	if err := checkJailTarget(target); err != nil {
		return err
	}
	m := l.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if m.logins == nil {
		return nil
	}
	if _, ok := m.logins.Binds[target]; !ok {
		return nil
	}
	if err := m.record("logins", "unbind", target); err != nil {
		return err
	}
	delete(m.logins.Binds, target)
	return nil
}

func (l simLogins) Sessions(ctx context.Context, names []string) ([]system.LoginSession, error) {
	m := l.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	var out []system.LoginSession
	if m.logins != nil {
		for _, s := range m.logins.Sessions {
			if slices.Contains(names, s.Login) {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

func (l simLogins) EndSessions(ctx context.Context, names []string) (int, error) {
	m := l.m
	if err := m.lock(ctx); err != nil {
		return 0, err
	}
	defer m.mu.Unlock()
	if m.logins == nil {
		return 0, nil
	}
	before := len(m.logins.Sessions)
	m.logins.Sessions = slices.DeleteFunc(m.logins.Sessions, func(s system.LoginSession) bool { return slices.Contains(names, s.Login) })
	ended := before - len(m.logins.Sessions)
	if ended > 0 {
		if err := m.record("logins", "end_sessions", strings.Join(names, ",")); err != nil {
			return 0, err
		}
	}
	return ended, nil
}

// SignIn opens a simulated sign-in of a login, as someone connecting over
// SSH would, and returns the session's ID.
func (m *Machine) SignIn(login, from string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.login(login); !ok {
		return "", notFound("login " + login)
	}
	st := m.loginsState()
	st.NextID++
	id := fmt.Sprintf("c%d", st.NextID)
	st.Sessions = append(st.Sessions, system.LoginSession{ID: id, Login: login, From: from})
	m.changed()
	return id, nil
}

// UserManagerMasked reports whether logind's user manager for a user ID
// is masked, as it is while an account has logins.
func (m *Machine) UserManagerMasked(uid int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.logins != nil && slices.Contains(m.logins.Masked, uid)
}

// PasswordHash returns the password hash a login signs in with.
func (m *Machine) PasswordHash(login string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.logins == nil {
		return ""
	}
	return m.logins.Hashes[login]
}

// Bind returns what is mounted on an SFTP login's jail: the directory
// below its root and whether it is read-only.
func (m *Machine) Bind(target string) (root, dir string, readOnly, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.logins == nil {
		return "", "", false, false
	}
	b, ok := m.logins.Binds[target]
	return b.Root, b.Dir, b.ReadOnly, ok
}
