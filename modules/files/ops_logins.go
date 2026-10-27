package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// sshUnit is Debian's SSH server.
const sshUnit = "ssh.service"

// progSSHD checks the SSH server's settings before it reloads them.
const progSSHD = "/usr/sbin/sshd"

// LoginInput is a login of an account as it should be on the server.
type LoginInput struct {
	Account string `json:"account" doc:"The account's slug"`
	Login   string `json:"login" doc:"The login's name: the account's slug, a dash and a name of its own"`
	Kind    string `json:"kind" enum:"sftp,shell" doc:"sftp for an SFTP user kept to its folder, shell for the account's shell"`
	// Directory is the folder an SFTP login is kept to.
	Directory string `json:"directory,omitempty" doc:"The folder an SFTP login is kept to, within the account's files; all of them when empty"`
	ReadOnly  bool   `json:"readOnly,omitempty" doc:"Let an SFTP login read but not change files"`
	// Password is the login's password, or a crypt(3) hash of it.
	Password string   `json:"password,omitempty" doc:"An SFTP login's password, or a crypt(3) hash of it"`
	Keys     []string `json:"keys,omitempty" doc:"The SSH public keys that sign the login in"`
	// Locked keeps everyone out, as while the account is suspended.
	Locked bool `json:"locked,omitempty" doc:"Let nobody sign in, whatever the password and keys"`
	// Tunables are what hooks at system.sshd.config may change.
	Tunables sshTunables `json:"tunables,omitzero" doc:"Sessions, sign-in attempts, idle connections and logging, as hooks may change them"`
}

// Validate implements agent.Input.
func (in LoginInput) Validate() error {
	switch {
	case !system.ValidLoginName(in.Account, in.Login):
		return fmt.Errorf("%q isn't a login of %q", in.Login, in.Account)
	case in.Kind != LoginSFTP && in.Kind != LoginShell:
		return fmt.Errorf("login kind %q", in.Kind)
	case in.Kind == LoginShell && (in.Password != "" || in.Directory != "" || in.ReadOnly):
		return fmt.Errorf("a shell login signs in with keys alone and reaches the whole account")
	case len(in.Password) > 1024 || strings.ContainsAny(in.Password, "\r\n\x00"):
		return fmt.Errorf("a password is one line of up to 1024 bytes")
	case len(in.Keys) > 200:
		return fmt.Errorf("a login has up to 200 keys")
	}
	if err := in.Tunables.check(); err != nil {
		return err
	}
	if err := checkRel("directory", in.Directory); err != nil {
		return err
	}
	if inTrash(in.Directory) {
		return fmt.Errorf("an SFTP login can't be kept to the trash")
	}
	for _, k := range in.Keys {
		if _, err := keyFingerprint(k); err != nil {
			return fmt.Errorf("an SSH key: %w", err)
		}
	}
	return nil
}

// home is where a login is at home: an SFTP login's jail, or the account's
// directory for its shell.
func (in LoginInput) home() string {
	if in.Kind == LoginSFTP {
		return system.SFTPJail(in.Login)
	}
	return system.AccountDir(in.Account)
}

// EnsureLogin makes a login of an account what it should be.
var EnsureLogin = agent.Register(agent.Def[LoginInput, agent.Result]{
	Name:    "files.EnsureLogin",
	Summary: "Set up a login of an account",
	Description: "Makes a login share the user and group IDs of its account's user, with its password and keys, and the SSH server's " +
		"settings for it: an SFTP login kept to its folder, mounted in a jail of its own, or the account's shell login, whose sign-ins join " +
		"the account's sandbox. The SSH server checks its settings before it reloads them.",
	Sensitive: true,
	Effects: func(in LoginInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectUser, Action: "ensure", Target: in.Login},
			{Type: system.EffectFile, Action: "write", Target: system.SSHConfigFile(in.Login)},
			{Type: system.EffectService, Action: "reload", Target: sshUnit},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in LoginInput) (agent.Result, error) {
		a, err := accountOn(ctx, env, in.Account)
		if err != nil {
			return agent.Result{}, err
		}
		var res agent.Result
		note := func(e system.Effect) {
			res.Changed = true
			res.Effects = append(res.Effects, e)
		}

		// The login itself, sharing the account's IDs.
		want := system.Login{Name: in.Login, Account: in.Account, UID: a.uid, GID: a.gid, Home: in.home(), Shell: system.LoginShellNone,
			Comment: "Racksail SFTP user of " + in.Account}
		if in.Kind == LoginShell {
			want.Shell, want.Comment = system.LoginShellSh, "Racksail shell of "+in.Account
		}
		cur, err := env.System.Logins.Lookup(ctx, in.Login)
		found := err == nil
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return res, err
		}
		switch {
		case in.Locked || in.Password == "":
		case system.ValidCryptHash(in.Password):
			want.PasswordHash = in.Password
		case found && passwordMatches(cur.PasswordHash, in.Password):
			want.PasswordHash = cur.PasswordHash
		default:
			want.PasswordHash = hashPassword(in.Password)
		}
		switch {
		case !found:
			note(system.Effect{Type: system.EffectUser, Action: "create", Target: in.Login, Detail: "shares the IDs of " + in.Account})
			if !env.Check {
				if err := env.System.Logins.Create(ctx, want); err != nil {
					return res, err
				}
			}
		case cur.Home != want.Home || cur.Shell != want.Shell || cur.Comment != want.Comment || cur.PasswordHash != want.PasswordHash:
			note(system.Effect{Type: system.EffectUser, Action: "update", Target: in.Login})
			if !env.Check {
				if err := env.System.Logins.Update(ctx, want); err != nil {
					return res, err
				}
			}
		}

		// The keys it signs in with, kept where the account can't change
		// them.
		keys := in.Keys
		if in.Locked {
			keys = nil
		}
		content, err := renderKeys(in.Kind, keys)
		if err != nil {
			return res, err
		}
		if changed, err := ensureRootFile(ctx, env, system.SSHKeysDir, system.SSHKeysFile(in.Login), content); err != nil {
			return res, err
		} else if changed {
			note(system.Effect{Type: system.EffectFile, Action: "write", Target: system.SSHKeysFile(in.Login)})
		}

		// An SFTP login's jail, with its folder mounted inside.
		shownAs := ""
		if in.Kind == LoginSFTP {
			shownAs = system.SFTPMountName(in.Account, in.Directory)
			changed, err := ensureJail(ctx, env, a, in, shownAs)
			if err != nil {
				return res, err
			}
			if changed {
				note(system.Effect{Type: system.EffectStorage, Action: "mount", Target: path.Join(system.SFTPJail(in.Login), shownAs), Detail: a.abs(in.Directory)})
			}
		}

		// The SSH server's settings for it.
		conf, err := renderLoginSettings(loginSettings{
			Kind: in.Kind, Login: in.Login, Account: in.Account, Shown: shownAs, ReadOnly: in.ReadOnly,
			Password: want.PasswordHash != "", Keys: len(keys) > 0, Tunables: in.Tunables,
		})
		if err != nil {
			return res, err
		}
		changed, err := ensureSSHSettings(ctx, env, system.SSHConfigFile(in.Login), conf)
		if err != nil {
			return res, err
		}
		if changed {
			note(system.Effect{Type: system.EffectFile, Action: "write", Target: system.SSHConfigFile(in.Login)})
			note(system.Effect{Type: system.EffectService, Action: "reload", Target: sshUnit})
		}
		return res, nil
	},
})

// ensureRootFile writes a file root keeps, readable by everyone, in a
// directory only root changes, when its contents differ.
func ensureRootFile(ctx context.Context, env *agent.Env, dir, file string, content []byte) (bool, error) {
	if cur, err := env.System.Files.ReadFile(ctx, file, 1<<20); err == nil && bytes.Equal(cur, content) {
		return false, nil
	}
	if env.Check {
		return true, nil
	}
	if err := ensureRootDir(ctx, env, dir); err != nil {
		return false, err
	}
	return true, env.System.Files.WriteFile(ctx, file, content, 0o644, system.Owner{})
}

// ensureRootDir makes a directory root owns, and the ones above it.
func ensureRootDir(ctx context.Context, env *agent.Env, dir string) error {
	info, err := env.System.Files.Stat(ctx, dir)
	switch {
	case err == nil && info.IsDir():
		if info.UID != 0 || info.Mode.Perm()&0o022 != 0 {
			return fmt.Errorf("%s must be root's and writable by root alone: %w", dir, system.ErrInvalid)
		}
		return nil
	case err == nil:
		return fmt.Errorf("%s isn't a directory: %w", dir, system.ErrInvalid)
	case !errors.Is(err, system.ErrNotFound):
		return err
	}
	if err := ensureRootDir(ctx, env, path.Dir(dir)); err != nil {
		return err
	}
	if err := env.System.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// ensureJail makes an SFTP login's jail, owned by root as the SSH server
// requires of what it confines a login to, with the login's folder
// mounted in it under shownAs and nothing else.
func ensureJail(ctx context.Context, env *agent.Env, a accountFS, in LoginInput, shownAs string) (bool, error) {
	jail := system.SFTPJail(in.Login)
	target := path.Join(jail, shownAs)
	dir := in.Directory
	if dir == "" {
		dir = "."
	}
	// The folder is made by the user's reconciler; a folder that isn't
	// there is the account's to make again.
	if info, err := a.files.Stat(ctx, a.abs(in.Directory)); err != nil {
		return false, fileErr(in.Directory, err)
	} else if !info.IsDir() {
		return false, ErrNotDir.New("path", shown(in.Directory))
	}
	changed := false
	entries, err := env.System.Files.ReadDir(ctx, jail)
	switch {
	case errors.Is(err, system.ErrNotFound):
		changed = true
		if env.Check {
			return true, nil
		}
		if err := ensureRootDir(ctx, env, jail); err != nil {
			return false, err
		}
	case err != nil:
		return false, err
	}
	// What was mounted under another name, as before the folder changed,
	// goes.
	for _, e := range entries {
		if path.Base(e.Path) == shownAs {
			continue
		}
		changed = true
		if env.Check {
			continue
		}
		if err := env.System.Logins.Unbind(ctx, path.Join(jail, path.Base(e.Path))); err != nil {
			return false, err
		}
		if err := env.System.Files.Remove(ctx, path.Join(jail, path.Base(e.Path))); err != nil && !errors.Is(err, system.ErrNotFound) {
			return false, err
		}
	}
	if _, err := env.System.Files.Stat(ctx, target); errors.Is(err, system.ErrNotFound) {
		changed = true
		if env.Check {
			return true, nil
		}
		if err := env.System.Files.Mkdir(ctx, target, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return false, err
		}
	} else if err != nil {
		return false, err
	}
	bound, err := env.System.Logins.Bound(ctx, a.root, dir, target, in.ReadOnly)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return false, err
	}
	if bound {
		return changed, nil
	}
	if env.Check {
		return true, nil
	}
	if err := env.System.Logins.Unbind(ctx, target); err != nil {
		return false, err
	}
	return true, env.System.Logins.Bind(ctx, a.root, dir, target, in.ReadOnly)
}

// ensureSSHSettings writes a login's settings for the SSH server when they
// differ, has the SSH server check all of its settings, putting back what
// was there when they don't pass, and reloads it.
func ensureSSHSettings(ctx context.Context, env *agent.Env, file string, conf []byte) (bool, error) {
	before, err := env.System.Files.ReadFile(ctx, file, 1<<20)
	existed := err == nil
	if existed && bytes.Equal(before, conf) {
		return false, nil
	}
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return false, err
	}
	if env.Check {
		return true, nil
	}
	if err := ensureRootDir(ctx, env, system.SSHConfigDir); err != nil {
		return false, err
	}
	if err := env.System.Files.WriteFile(ctx, file, conf, 0o644, system.Owner{}); err != nil {
		return false, err
	}
	if err := testSSHSettings(ctx, env); err != nil {
		if existed {
			_ = env.System.Files.WriteFile(ctx, file, before, 0o644, system.Owner{})
		} else {
			_ = env.System.Files.Remove(ctx, file)
		}
		return false, err
	}
	return true, reloadSSH(ctx, env)
}

// testSSHSettings has the SSH server check its settings, drop-ins and
// all.
func testSSHSettings(ctx context.Context, env *agent.Env) error {
	out, err := env.System.Exec.Run(ctx, system.Command{Path: progSSHD, Args: []string{"-t"}})
	if err != nil {
		msg := strings.TrimSpace(string(out.Stderr))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("the SSH server refuses its settings: %s: %w", msg, system.ErrInvalid)
	}
	return nil
}

// reloadSSH has a running SSH server read its settings again; sessions
// that are open carry on.
func reloadSSH(ctx context.Context, env *agent.Env) error {
	st, err := env.System.Units.Status(ctx, sshUnit)
	if err != nil || !st.Active() {
		return nil
	}
	return env.System.Units.Reload(ctx, sshUnit)
}

// RemoveLoginInput removes a login of an account.
type RemoveLoginInput struct {
	Account string `json:"account" doc:"The account's slug"`
	Login   string `json:"login" doc:"The login's name"`
}

// Validate implements agent.Input.
func (in RemoveLoginInput) Validate() error {
	if !system.ValidLoginName(in.Account, in.Login) {
		return fmt.Errorf("%q isn't a login of %q", in.Login, in.Account)
	}
	return nil
}

// RemoveLogin removes a login of an account, with its sessions, keys,
// jail and settings, and nothing of the account's files.
var RemoveLogin = agent.Register(agent.Def[RemoveLoginInput, agent.Result]{
	Name:    "files.RemoveLogin",
	Summary: "Remove a login of an account",
	Description: "Ends a login's sessions, unmounts its folder from its jail, removes its keys and its settings for the SSH server and the " +
		"login itself. The account's files stay as they are.",
	Effects: func(in RemoveLoginInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "delete", Target: in.Login}}
	},
	Run: func(ctx context.Context, env *agent.Env, in RemoveLoginInput) (agent.Result, error) {
		var res agent.Result
		note := func(e system.Effect) {
			res.Changed = true
			res.Effects = append(res.Effects, e)
		}
		if sessions, err := env.System.Logins.Sessions(ctx, []string{in.Login}); err == nil && len(sessions) > 0 {
			note(system.Effect{Type: system.EffectService, Action: "stop", Target: in.Login, Detail: fmt.Sprintf("%d open sessions", len(sessions))})
			if !env.Check {
				if _, err := env.System.Logins.EndSessions(ctx, []string{in.Login}); err != nil {
					return res, err
				}
			}
		}
		jail := system.SFTPJail(in.Login)
		if entries, err := env.System.Files.ReadDir(ctx, jail); err == nil {
			note(system.Effect{Type: system.EffectStorage, Action: "unmount", Target: jail})
			if !env.Check {
				for _, e := range entries {
					target := path.Join(jail, path.Base(e.Path))
					if err := env.System.Logins.Unbind(ctx, target); err != nil {
						return res, err
					}
					if err := env.System.Files.Remove(ctx, target); err != nil && !errors.Is(err, system.ErrNotFound) {
						return res, err
					}
				}
				if err := env.System.Files.Remove(ctx, jail); err != nil && !errors.Is(err, system.ErrNotFound) {
					return res, err
				}
			}
		} else if !errors.Is(err, system.ErrNotFound) {
			return res, err
		}
		if _, err := env.System.Files.Stat(ctx, system.SSHKeysFile(in.Login)); err == nil {
			note(system.Effect{Type: system.EffectFile, Action: "remove", Target: system.SSHKeysFile(in.Login)})
			if !env.Check {
				if err := env.System.Files.Remove(ctx, system.SSHKeysFile(in.Login)); err != nil && !errors.Is(err, system.ErrNotFound) {
					return res, err
				}
			}
		}
		if _, err := env.System.Files.Stat(ctx, system.SSHConfigFile(in.Login)); err == nil {
			note(system.Effect{Type: system.EffectFile, Action: "remove", Target: system.SSHConfigFile(in.Login)})
			if !env.Check {
				if err := env.System.Files.Remove(ctx, system.SSHConfigFile(in.Login)); err != nil && !errors.Is(err, system.ErrNotFound) {
					return res, err
				}
				if err := reloadSSH(ctx, env); err != nil {
					return res, err
				}
			}
		}
		if _, err := env.System.Logins.Lookup(ctx, in.Login); err == nil {
			note(system.Effect{Type: system.EffectUser, Action: "delete", Target: in.Login})
			if !env.Check {
				if err := env.System.Logins.Delete(ctx, in.Login); err != nil {
					return res, err
				}
			}
		} else if !errors.Is(err, system.ErrNotFound) {
			return res, err
		}
		return res, nil
	},
})

// EndSessionsInput ends open sign-ins of logins of an account.
type EndSessionsInput struct {
	Account string `json:"account" doc:"The account's slug"`
	// Logins are the logins whose sessions end; every login of the
	// account's when empty.
	Logins []string `json:"logins,omitempty" maxItems:"1000" doc:"The logins whose sessions end; all of the account's when left out"`
}

// Validate implements agent.Input.
func (in EndSessionsInput) Validate() error {
	if !system.ValidAccountSlug(in.Account) {
		return fmt.Errorf("account %q isn't an account's slug", in.Account)
	}
	for _, l := range in.Logins {
		if !system.ValidLoginName(in.Account, l) {
			return fmt.Errorf("%q isn't a login of %q", l, in.Account)
		}
	}
	return nil
}

// SessionsEnded says how many sessions ended.
type SessionsEnded struct {
	agent.Result
	Ended int `json:"ended" doc:"How many sessions ended, or in check mode would end"`
}

// EndSessions ends the open SSH and SFTP sessions of logins of an account.
var EndSessions = agent.Register(agent.Def[EndSessionsInput, SessionsEnded]{
	Name:        "files.EndSessions",
	Summary:     "End the SSH sessions of an account's logins",
	Description: "Ends the open SSH and SFTP sessions of some of an account's logins, or of all of them, as when the account is suspended.",
	Run: func(ctx context.Context, env *agent.Env, in EndSessionsInput) (SessionsEnded, error) {
		names := in.Logins
		if len(names) == 0 {
			logins, err := env.System.Logins.List(ctx, in.Account)
			if err != nil {
				return SessionsEnded{}, err
			}
			for _, l := range logins {
				names = append(names, l.Name)
			}
		}
		if len(names) == 0 {
			return SessionsEnded{}, nil
		}
		sessions, err := env.System.Logins.Sessions(ctx, names)
		if err != nil {
			return SessionsEnded{}, err
		}
		out := SessionsEnded{Ended: len(sessions)}
		if len(sessions) == 0 {
			return out, nil
		}
		out.Result = agent.Changed(system.Effect{Type: system.EffectService, Action: "stop", Target: strings.Join(names, ", "), Detail: fmt.Sprintf("%d open sessions", len(sessions))})
		if env.Check {
			return out, nil
		}
		ended, err := env.System.Logins.EndSessions(ctx, names)
		out.Ended = ended
		return out, err
	},
})
