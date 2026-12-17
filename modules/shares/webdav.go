package shares

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// WebDAV is served by Apache's mod_dav behind the edge, which terminates
// HTTPS and publishes it at a host name of its own. Apache sleeps until a
// client connects: systemd holds the socket the edge reaches it at, and
// Racksail's wake proxy starts it. It runs as a user of its own in the
// shares' group, so it reaches the shares' files as Samba's users do, and
// signs share users in with HTTP basic authentication against bcrypt
// hashes of their passwords, in files its user owns and only it and root
// can read: the shares' group, which every share user is in, can't. Guests
// may read a guest share over WebDAV but never write to one, since the
// edge can make it reachable from anywhere.
const (
	apacheUnit      = "apache2.service"
	apacheCleanUnit = "apache-htcacheclean.service"
	apacheBinary    = "/usr/sbin/apache2"
	apacheModules   = "/usr/lib/apache2/modules"
	// webdavUser runs Apache for WebDAV.
	webdavUser = "racksail-webdav"
	// webdavBase names its units: the socket, the wake proxy and Apache.
	webdavBase   = "racksail-webdav"
	webdavSocket = "/run/racksail-webdav/edge.sock"
	// webdavRun is Apache's runtime directory, with its lock database.
	webdavRun  = "racksail-webdav-app"
	webdavPort = 8733
	// webdavDir holds Apache's configuration and the sign-in files, in
	// Apache's own configuration directory as smb.conf is in Samba's:
	// outside the locations the agent's general file operations write,
	// so only this module's operations, which check what they write, do.
	webdavDir        = "/etc/apache2/racksail-webdav"
	webdavConf       = webdavDir + "/httpd.conf"
	webdavUsersFile  = webdavDir + "/users"
	webdavGroupsFile = webdavDir + "/groups"
	// webdavLockedFile holds the sign-ins of share users locked out after
	// too many wrong passwords, with when each lockout ends. Apache never
	// reads it.
	webdavLockedFile = webdavDir + "/locked"
	// webdavAppUnit is Apache's unit, whose log says which sign-ins failed.
	webdavAppUnit = webdavBase + ".service"
	// signInMode lets the WebDAV server's user, which owns the sign-in
	// files, read them, and nobody else but root.
	signInMode = 0o400
	// webdavIdle is how long Apache stays up without a client.
	webdavIdle = 10 * time.Minute
	// bcryptCost keeps a guess at a password slow without making signing
	// in so.
	bcryptCost = 10
)

// webdavUnits are the WebDAV server's units, in the order they start.
var webdavUnits = system.WakeUnitNames(webdavBase)

// readMethods are what a share user who may only read, or a guest, may do.
const readMethods = "GET HEAD OPTIONS PROPFIND"

// webdavLogFormat writes each line of Apache's log as the module that
// logged it, its level and the message, such as "[auth_basic:error]
// AH01617: user alice: authentication failure for "/Media/": Password
// Mismatch".
const webdavLogFormat = "[%-m:%l] %M"

// webdavShare is one share as Apache serves it.
type webdavShare struct {
	Name, Path string
	ReadOnly   bool
	// GuestRead lets anyone read without signing in.
	GuestRead bool
	// ReadUsers, WriteUsers, ReadGroups and WriteGroups are share users'
	// and share groups' names.
	ReadUsers, WriteUsers, ReadGroups, WriteGroups []string
}

// webdav is the WebDAV server's view of the world. The shares of accounts
// held back are left out, so nobody reaches them until they are let go.
func (w world) webdav() []webdavShare {
	var out []webdavShare
	for _, s := range w.Shares {
		spec := s.Spec
		if !spec.Protocols.WebDAV || s.Path == "" || w.held(s.Scope) {
			continue
		}
		ws := webdavShare{Name: spec.Name, Path: s.Path, ReadOnly: spec.ReadOnly, GuestRead: spec.guest() != GuestOff}
		for _, g := range spec.Access {
			switch {
			case g.User != "":
				u, ok := w.Users[g.User]
				if !ok {
					continue
				}
				if g.Access == AccessWrite {
					ws.WriteUsers = append(ws.WriteUsers, u.Name)
				} else {
					ws.ReadUsers = append(ws.ReadUsers, u.Name)
				}
			default:
				grp, ok := w.Groups[g.Group]
				if !ok {
					continue
				}
				if g.Access == AccessWrite {
					ws.WriteGroups = append(ws.WriteGroups, grp.Name)
				} else {
					ws.ReadGroups = append(ws.ReadGroups, grp.Name)
				}
			}
		}
		out = append(out, ws)
	}
	slices.SortFunc(out, func(a, b webdavShare) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out
}

// apacheModuleNames are the Apache modules WebDAV needs, which Debian's
// apache2 package ships.
var apacheModuleNames = []string{
	"mpm_event", "authz_core", "authz_user", "authz_groupfile", "authn_core", "authn_file", "auth_basic",
	"alias", "mime", "setenvif", "dav", "dav_fs",
}

// renderWebDAV renders Apache's configuration for the WebDAV shares.
func renderWebDAV(shares []webdavShare) []byte {
	var b bytes.Buffer
	b.WriteString("# Written by Racksail from the shares module's settings. Changes made here are replaced.\n")
	fmt.Fprintf(&b, "ServerRoot %q\n", webdavDir)
	fmt.Fprintf(&b, "DocumentRoot %q\n", webdavDir)
	b.WriteString("ServerName localhost\n")
	fmt.Fprintf(&b, "Listen 127.0.0.1:%d\n", webdavPort)
	fmt.Fprintf(&b, "PidFile /run/%s/apache2.pid\n", webdavRun)
	fmt.Fprintf(&b, "DefaultRuntimeDir /run/%s\n", webdavRun)
	fmt.Fprintf(&b, "Mutex file:/run/%s default\n", webdavRun)
	// The log goes to the journal, where the module reads the wrong
	// passwords share users give, one line each in a fixed form. It goes
	// there through syslog: a service's error output leads to the journal
	// too, but has no path Apache could open.
	b.WriteString("ErrorLog syslog:daemon:" + webdavBase + "\nLogLevel warn\n")
	fmt.Fprintf(&b, "ErrorLogFormat %q\n", webdavLogFormat)
	for _, m := range apacheModuleNames {
		fmt.Fprintf(&b, "LoadModule %s_module %s/mod_%s.so\n", m, apacheModules, m)
	}
	b.WriteString("TypesConfig /etc/mime.types\n")
	fmt.Fprintf(&b, "DavLockDB /run/%s/davlock\n", webdavRun)
	b.WriteString(`ServerTokens Prod
ServerSignature Off
TraceEnable Off
Timeout 3600
KeepAlive On
LimitRequestBody 0
StartServers 1
ServerLimit 2
ThreadsPerChild 25
MaxRequestWorkers 50
MinSpareThreads 5
MaxSpareThreads 25
# Clients whose WebDAV needs redirects kept to the letter.
BrowserMatch "Microsoft Data Access Internet Publishing Provider" redirect-carefully
BrowserMatch "MS FrontPage" redirect-carefully
BrowserMatch "^WebDrive" redirect-carefully
BrowserMatch "^WebDAVFS/1.[01234]" redirect-carefully
BrowserMatch "^gnome-vfs/1.0" redirect-carefully

<Directory />
    Options None
    AllowOverride None
    Require all denied
</Directory>
# The recycle bins keep what was deleted over SMB, which WebDAV doesn't
# show; Macs' own dot files stay reachable, since Finder writes them.
<LocationMatch "^/[^/]+/\.recycle(/|$)">
    Require all denied
</LocationMatch>
`)
	for _, s := range shares {
		b.WriteString("\n")
		fmt.Fprintf(&b, "Alias %q %q\n", "/"+s.Name, s.Path)
		fmt.Fprintf(&b, "<Directory %q>\n", s.Path)
		b.WriteString("    Dav On\n    Options None\n    AllowOverride None\n")
		b.WriteString("    AuthType Basic\n")
		fmt.Fprintf(&b, "    AuthName %q\n", s.Name)
		b.WriteString("    AuthBasicProvider file\n")
		fmt.Fprintf(&b, "    AuthUserFile %q\n    AuthGroupFile %q\n", webdavUsersFile, webdavGroupsFile)
		// A share user the share doesn't let in, such as a reader writing,
		// is answered 403 rather than asked for the password again, so a 401
		// only ever means a wrong password or user, which the edge counts
		// towards banning the address. A 403 shows the password was right
		// even where its user can't go, but every wrong one still counts
		// towards the user's lockout and the address's ban.
		b.WriteString("    AuthzSendForbiddenOnFailure On\n")
		readers := requires(append(slices.Clone(s.ReadUsers), s.WriteUsers...), append(slices.Clone(s.ReadGroups), s.WriteGroups...))
		if s.GuestRead {
			readers = []string{"Require all granted"}
		}
		writers := requires(s.WriteUsers, s.WriteGroups)
		if s.ReadOnly {
			writers = nil
		}
		writeBlock(&b, "<Limit "+readMethods+">", "</Limit>", readers)
		writeBlock(&b, "<LimitExcept "+readMethods+">", "</LimitExcept>", writers)
		b.WriteString("</Directory>\n")
	}
	return b.Bytes()
}

// requires are the Require lines letting users and groups in.
func requires(users, groups []string) []string {
	var out []string
	if u := sorted(users); len(u) > 0 {
		out = append(out, "Require user "+strings.Join(u, " "))
	}
	if g := sorted(groups); len(g) > 0 {
		out = append(out, "Require group "+strings.Join(g, " "))
	}
	return out
}

func writeBlock(b *bytes.Buffer, open, close string, lines []string) {
	if len(lines) == 0 {
		lines = []string{"Require all denied"}
	}
	fmt.Fprintf(b, "    %s\n", open)
	for _, l := range lines {
		fmt.Fprintf(b, "        %s\n", l)
	}
	fmt.Fprintf(b, "    %s\n", close)
}

// WebDAVGroup is a share group as the WebDAV server signs its members in.
type WebDAVGroup struct {
	Name    string   `json:"name" doc:"The group's name"`
	Members []string `json:"members" doc:"The names of its members who may sign in"`
}

// webdavGroups are the share groups with members who may sign in.
func (w world) webdavGroups() []WebDAVGroup {
	var out []WebDAVGroup
	for id, g := range w.Groups {
		if m := w.membersOf(id); len(m) > 0 {
			out = append(out, WebDAVGroup{Name: g.Name, Members: m})
		}
	}
	slices.SortFunc(out, func(a, b WebDAVGroup) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// renderWebDAVGroups renders the share groups and the members who may
// sign in, as Apache's group file has them.
func renderWebDAVGroups(groups []WebDAVGroup) []byte {
	var b bytes.Buffer
	b.WriteString("# Written by Racksail from the share groups. Changes made here are replaced.\n")
	list := slices.Clone(groups)
	slices.SortFunc(list, func(a, b WebDAVGroup) int { return strings.Compare(a.Name, b.Name) })
	for _, g := range list {
		if len(g.Members) > 0 {
			fmt.Fprintf(&b, "%s: %s\n", g.Name, strings.Join(sorted(g.Members), " "))
		}
	}
	return b.Bytes()
}

// webdavUnitFiles renders the WebDAV server's units: the socket the edge
// connects to, the wake proxy, which the server's racksail executable
// runs, and Apache, sandboxed as the shares' group, writing files only
// that group may change, and reaching the data disks' shares, which their
// group's permissions keep it to. With an open share among them, what it
// writes is open to everyone on the server, and a share that isn't open
// keeps them out of its files by its own directory.
func webdavUnitFiles(binary string, open bool) (map[string][]byte, error) {
	umask := "0007"
	if open {
		umask = "0000"
	}
	app := system.ServiceSpec{
		Description:      "Apache serving the shares over WebDAV",
		ExecStart:        []string{apacheBinary, "-f", webdavConf, "-D", "FOREGROUND"},
		ReloadSignal:     system.SIGUSR1,
		RuntimeDirectory: webdavRun,
		WorkingDirectory: webdavDir,
		Restart:          "on-failure",
		RestartDelay:     2 * time.Second,
		SyslogIdentifier: webdavBase,
		UMask:            umask,
		Sandbox: &system.Sandbox{
			User: webdavUser, Group: sharesGroup, BindPaths: []string{system.DataDisksDir},
			SocketBindAllow: []string{"tcp:" + strconv.Itoa(webdavPort)},
		},
	}
	return system.WakeSpec{
		Name: webdavBase, Description: app.Description, Socket: webdavSocket, SocketGroup: "racksail-edge",
		Upstream: "127.0.0.1:" + strconv.Itoa(webdavPort), IdleTimeout: webdavIdle, StartTimeout: 30 * time.Second,
		Binary: binary, App: app,
	}.Units()
}

// WebDAVConfigInput is Apache's configuration for WebDAV.
type WebDAVConfigInput struct {
	Config []byte `json:"config" doc:"Apache's configuration, as the shares module renders it"`
}

var (
	webdavAliasLine = lazyregexp.New(`^Alias "/([A-Za-z0-9][A-Za-z0-9._-]{0,63})" "([^"]+)"$`)
	webdavDirLine   = lazyregexp.New(`^<Directory "([^"]+)">$`)
	webdavRequire   = lazyregexp.New(`^Require (all granted|all denied|(user|group)( [a-z][a-z0-9._-]{0,16})+)$`)
)

// webdavFixed are the lines of Apache's configuration that don't depend
// on the shares, as renderWebDAV writes them.
var webdavFixed = func() map[string]bool {
	out := map[string]bool{}
	for _, l := range strings.Split(string(renderWebDAV(nil)), "\n") {
		out[strings.TrimSpace(l)] = true
	}
	for _, l := range []string{"Dav On", "Options None", "AllowOverride None", "AuthType Basic", "AuthBasicProvider file",
		"AuthzSendForbiddenOnFailure On", "</Directory>", "<Limit " + readMethods + ">", "</Limit>", "<LimitExcept " + readMethods + ">", "</LimitExcept>",
		fmt.Sprintf("AuthUserFile %q", webdavUsersFile), fmt.Sprintf("AuthGroupFile %q", webdavGroupsFile)} {
		out[l] = true
	}
	return out
}()

// checkWebDAVConfig takes only a configuration renderWebDAV would write:
// its fixed lines, and shares aliased to directories on the data disks with
// the sign-ins they take. Apache loads modules and runs programs from its
// configuration, so nothing else passes.
func checkWebDAVConfig(conf []byte) error {
	for n, line := range strings.Split(string(conf), "\n") {
		l := strings.TrimSpace(line)
		switch {
		case l == "" || strings.HasPrefix(l, "#") || webdavFixed[l]:
		case webdavRequire.MatchString(l):
		case strings.HasPrefix(l, "AuthName "):
			name, err := strconv.Unquote(strings.TrimPrefix(l, "AuthName "))
			if err != nil || !shareNamePattern.MatchString(name) {
				return fmt.Errorf("line %d names a realm Racksail doesn't write", n+1)
			}
		default:
			p := ""
			if m := webdavAliasLine.FindStringSubmatch(l); m != nil {
				p = m[2]
			} else if m := webdavDirLine.FindStringSubmatch(l); m != nil {
				p = m[1]
			} else {
				return fmt.Errorf("line %d isn't one Racksail writes", n+1)
			}
			if err := checkSharePath(p); err != nil {
				return fmt.Errorf("line %d: %w", n+1, err)
			}
		}
	}
	return nil
}

// webdavPaths are the share directories Apache's configuration names.
func webdavPaths(conf []byte) []string {
	var out []string
	for _, line := range strings.Split(string(conf), "\n") {
		if m := webdavAliasLine.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			out = append(out, m[2])
		}
	}
	return out
}

// Validate implements agent.Input.
func (in WebDAVConfigInput) Validate() error {
	if len(in.Config) == 0 || len(in.Config) > maxConfig {
		return fmt.Errorf("the configuration is empty or too large: %w", system.ErrInvalid)
	}
	if err := checkWebDAVConfig(in.Config); err != nil {
		return fmt.Errorf("%w: %w", err, system.ErrInvalid)
	}
	return nil
}

// ApplyWebDAV installs Apache's configuration for WebDAV: it checks it
// with Apache before it replaces the one in use, and has Apache reload it
// when it runs. It also makes sure of the sign-in files, which only the
// WebDAV server's user and root may read.
var ApplyWebDAV = agent.Register(agent.Def[WebDAVConfigInput, agent.Result]{
	Name:    "shares.ApplyWebDAV",
	Summary: "Install the WebDAV server's configuration",
	Description: "Writes the configuration of Apache serving shares over WebDAV, which may only hold what the shares module renders: " +
		"shares on the data disks and who may sign in to each. It checks the file with Apache before it replaces the one in use and " +
		"has Apache reload it when it runs, and gives the files of the share users' sign-ins to the WebDAV server's user, readable by it " +
		"and root alone. Nothing happens when the files already say the same.",
	Effects: func(in WebDAVConfigInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: webdavConf}}
	},
	Run: func(ctx context.Context, env *agent.Env, in WebDAVConfigInput) (agent.Result, error) {
		for _, p := range webdavPaths(in.Config) {
			if err := noLinks(ctx, env, p); err != nil {
				return agent.Result{}, err
			}
		}
		files := env.System.Files
		signInsMu.Lock()
		defer signInsMu.Unlock()
		owner := signInOwner(ctx, env)
		var effects []system.Effect
		for _, f := range []string{webdavUsersFile, webdavGroupsFile, webdavLockedFile} {
			changed, err := ensureSignInFile(ctx, env, f, owner, f != webdavLockedFile)
			if err != nil {
				return agent.Result{}, err
			}
			if changed {
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: f})
			}
		}
		same, err := sameContent(ctx, files, webdavConf, in.Config)
		if err != nil {
			return agent.Result{}, err
		}
		if same {
			if len(effects) == 0 {
				return agent.Unchanged(), nil
			}
			return agent.Changed(effects...), nil
		}
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: webdavConf})
		app := webdavBase + ".service"
		running, err := unitActive(ctx, env, app)
		if err != nil {
			return agent.Result{}, err
		}
		if running {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "reload", Target: app})
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if err := mkdirs(ctx, files, webdavDir); err != nil {
			return agent.Result{}, err
		}
		candidate := webdavConf + ".racksail-new"
		if err := files.WriteFile(ctx, candidate, in.Config, 0o644, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		if out, err := env.System.Exec.Run(ctx, system.Command{Path: apacheBinary, Args: []string{"-t", "-f", candidate}}); err != nil {
			_ = files.Remove(ctx, candidate)
			return agent.Result{}, fmt.Errorf("apache2 refused the WebDAV configuration: %s: %w", firstLine(out.Stderr), err)
		}
		if err := files.Rename(ctx, candidate, webdavConf); err != nil {
			return agent.Result{}, err
		}
		if running {
			if err := env.System.Units.Reload(ctx, app); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effects...), nil
	},
})

// RemoveWebDAVInput says what of the WebDAV server's files to remove.
type RemoveWebDAVInput struct {
	// SignIns removes the share users' sign-ins too, as removing the
	// module does; while Apache stays installed they are kept current.
	SignIns bool `json:"signIns,omitempty" doc:"Remove the share users' sign-ins and groups as well as the configuration"`
}

// Validate implements agent.Input.
func (in RemoveWebDAVInput) Validate() error { return nil }

// RemoveWebDAV removes the WebDAV server's configuration once no share is
// reached over WebDAV, and its sign-in files too when the module is
// removed. Sign-ins it keeps go back to root, since the WebDAV server's
// user, which owned them, goes next.
var RemoveWebDAV = agent.Register(agent.Def[RemoveWebDAVInput, agent.Result]{
	Name:    "shares.RemoveWebDAV",
	Summary: "Remove the WebDAV server's configuration",
	Description: "Removes the configuration of Apache serving shares over WebDAV, and with signIns the share users' WebDAV " +
		"sign-ins, lockouts and groups; without, the sign-ins stay, readable by root alone. Nothing happens when they are gone.",
	Effects: func(in RemoveWebDAVInput) []system.Effect {
		if in.SignIns {
			return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: webdavDir}}
		}
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: webdavConf}}
	},
	Run: func(ctx context.Context, env *agent.Env, in RemoveWebDAVInput) (agent.Result, error) {
		files := env.System.Files
		signInsMu.Lock()
		defer signInsMu.Unlock()
		var effects []system.Effect
		targets := []string{webdavConf, webdavConf + ".racksail-new"}
		if in.SignIns {
			targets = append(targets, webdavUsersFile, webdavGroupsFile, webdavLockedFile)
		} else {
			for _, f := range []string{webdavUsersFile, webdavGroupsFile, webdavLockedFile} {
				changed, err := ensureSignInFile(ctx, env, f, rootOwner, false)
				if err != nil {
					return agent.Result{}, err
				}
				if changed {
					effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: f})
				}
			}
		}
		for _, f := range targets {
			if _, err := files.Stat(ctx, f); err != nil {
				continue
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: f})
			if !env.Check {
				if err := files.Remove(ctx, f); err != nil {
					return agent.Result{}, err
				}
			}
		}
		// With the sign-ins the module's directory goes too, and Apache's
		// once Apache is uninstalled and left it empty.
		var dirs []string
		if in.SignIns {
			dirs = append(dirs, webdavDir)
			installed, err := apacheInstalled(ctx, env)
			if err != nil {
				return agent.Result{}, err
			}
			if !installed {
				dirs = append(dirs, path.Dir(webdavDir))
			}
		}
		for _, dir := range dirs {
			if entries, err := files.ReadDir(ctx, dir); err == nil && len(entries) == 0 {
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: dir})
				if !env.Check {
					if err := files.Remove(ctx, dir); err != nil {
						return agent.Result{}, err
					}
				}
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effects...), nil
	},
})

// WebDAVUserInput is a share user's WebDAV sign-in.
type WebDAVUserInput struct {
	User        string `json:"user" doc:"The name the share user signs in with"`
	Password    string `json:"password,omitempty" doc:"The user's password"`
	SetPassword bool   `json:"setPassword,omitempty" doc:"Check the password and replace the sign-in when it is a new one"`
	Disabled    bool   `json:"disabled,omitempty" doc:"Remove the sign-in, so the user can't sign in"`
}

// Validate implements agent.Input.
func (in WebDAVUserInput) Validate() error {
	if !userNamePattern.MatchString(in.User) {
		return fmt.Errorf("%q isn't a share user's name: %w", in.User, system.ErrInvalid)
	}
	// bcrypt reads at most 72 bytes, and a colon or line break would
	// break the file's lines.
	if strings.ContainsAny(in.Password, "\r\n\x00") || len(in.Password) > 72 {
		return fmt.Errorf("the password can't hold line breaks or be longer than 72 bytes: %w", system.ErrInvalid)
	}
	if !in.Disabled && in.Password == "" {
		return fmt.Errorf("a sign-in needs its password: %w", system.ErrInvalid)
	}
	return nil
}

// WebDAVUserResult says what became of a share user's WebDAV sign-in.
type WebDAVUserResult struct {
	agent.Result
	// LockedUntil is when a lockout ends, while one keeps the user out.
	LockedUntil time.Time `json:"lockedUntil,omitzero" doc:"When the lockout that keeps the user from signing in ends; empty while there is none"`
}

// EnsureWebDAVUser keeps a share user's WebDAV sign-in: a bcrypt hash of
// their password in the file Apache checks, made the first time, made
// again when the password is new, and taken away while they're turned
// off. A password that already matches its hash changes nothing. While a
// lockout keeps the user out, the sign-in waits apart, a new password
// with it, and once the lockout has ended it is back.
var EnsureWebDAVUser = agent.Register(agent.Def[WebDAVUserInput, WebDAVUserResult]{
	Name:    "shares.EnsureWebDAVUser",
	Summary: "Keep a share user's WebDAV sign-in",
	Description: "Adds a bcrypt hash of the share user's password to the file the WebDAV server signs share users in with, replaces " +
		"it when the password changed, and removes it while the user is turned off. While a lockout keeps the user out after too many " +
		"wrong passwords, the sign-in waits until the lockout ends, with the new password when one is set, and is back once it has. " +
		"Nothing happens when the files already hold it.",
	Sensitive: true,
	Effects: func(in WebDAVUserInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "webdav-sign-in", Target: in.User}}
	},
	Run: func(ctx context.Context, env *agent.Env, in WebDAVUserInput) (WebDAVUserResult, error) {
		installed, err := apacheInstalled(ctx, env)
		if err != nil || !installed {
			return WebDAVUserResult{Result: agent.Unchanged()}, err
		}
		signInsMu.Lock()
		defer signInsMu.Unlock()
		return ensureWebDAVUser(ctx, env, in, false)
	},
})

// ensureWebDAVUser keeps a share user's sign-in in the password file;
// createOnly makes the sign-in of a user who may sign in and has none, and
// leaves every other as it is, but for one whose lockout has ended, which
// it lets back in. The caller holds signInsMu.
func ensureWebDAVUser(ctx context.Context, env *agent.Env, in WebDAVUserInput, createOnly bool) (WebDAVUserResult, error) {
	st, err := loadSignIns(ctx, env.System.Files)
	if err != nil {
		return WebDAVUserResult{}, err
	}
	hash, has := st.active.get(in.User)
	lock, locked := st.locked.get(in.User)
	// newPassword reports whether a hash is of another password than the
	// one set now.
	newPassword := func(h string) bool {
		return !createOnly && in.SetPassword && bcrypt.CompareHashAndPassword([]byte(h), []byte(in.Password)) != nil
	}
	// made hashes the password set now; a check changes nothing, so it
	// hashes nothing either.
	made := func() (string, error) {
		if env.Check {
			return "", nil
		}
		return hashPassword(in.Password)
	}
	var res WebDAVUserResult
	effect := system.Effect{Type: system.EffectUser, Action: "webdav-sign-in", Target: in.User}
	switch {
	case in.Disabled && (createOnly || !has && !locked):
		res.Result = agent.Unchanged()
		return res, nil
	case in.Disabled:
		// Turned off, nothing of the sign-in is kept, locked out or not.
		effect.Action = "remove-webdav-sign-in"
		st.active, st.locked = st.active.without(in.User), st.locked.without(in.User)
	case locked && machineNow(ctx, env).Before(lock.Until):
		res.LockedUntil = lock.Until
		renew := newPassword(lock.Hash)
		if !has && !renew {
			res.Result = agent.Unchanged()
			return res, nil
		}
		// The lockout goes on, and a new password waits with the sign-in.
		effect.Detail = "kept out until " + lock.Until.UTC().Format(time.RFC3339)
		st.active = st.active.without(in.User)
		if renew {
			if lock.Hash, err = made(); err != nil {
				return WebDAVUserResult{}, err
			}
			st.locked = st.locked.with(lock)
		}
	case locked:
		// The lockout has ended, so the sign-in is back.
		effect.Detail = "after a lockout"
		h := lock.Hash
		if newPassword(h) {
			if h, err = made(); err != nil {
				return WebDAVUserResult{}, err
			}
		}
		st.locked = st.locked.without(in.User)
		st.active = st.active.with(in.User, h)
	case has && !newPassword(hash):
		res.Result = agent.Unchanged()
		return res, nil
	default:
		h, err := made()
		if err != nil {
			return WebDAVUserResult{}, err
		}
		st.active = st.active.with(in.User, h)
	}
	res.Result = agent.Changed(effect)
	if env.Check {
		return res, nil
	}
	return res, st.save(ctx, env)
}

// hashPassword makes the bcrypt hash Apache checks a password against.
// Apache's own htpasswd writes the 2y variant; the hash is the same.
func hashPassword(password string) (string, error) {
	made, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return "", err
	}
	return "$2y$" + strings.TrimPrefix(string(made), "$2a$"), nil
}

// WebDAVUsersInput are every share user's WebDAV sign-in.
type WebDAVUsersInput struct {
	Users []WebDAVUserInput `json:"users" doc:"The share users, with their passwords"`
}

// Validate implements agent.Input.
func (in WebDAVUsersInput) Validate() error {
	if len(in.Users) > 10000 {
		return fmt.Errorf("too many users: %w", system.ErrInvalid)
	}
	for _, u := range in.Users {
		if err := u.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// EnsureWebDAVUsers makes the WebDAV sign-ins of share users who have
// none, as when Apache is installed for the first share reached over
// WebDAV after share users were made. It leaves existing sign-ins as they
// are, and those a lockout keeps out until it ends; each share user's own
// plan keeps its password and state.
var EnsureWebDAVUsers = agent.Register(agent.Def[WebDAVUsersInput, agent.Result]{
	Name:    "shares.EnsureWebDAVUsers",
	Summary: "Make share users' missing WebDAV sign-ins",
	Description: "Adds a bcrypt hash of the password of every share user who may sign in and has no WebDAV sign-in yet to the " +
		"file the WebDAV server signs share users in with. Existing sign-ins are left as they are, and those a lockout keeps out " +
		"until it ends.",
	Sensitive: true,
	Effects: func(in WebDAVUsersInput) []system.Effect {
		var out []system.Effect
		for _, u := range in.Users {
			out = append(out, system.Effect{Type: system.EffectUser, Action: "webdav-sign-in", Target: u.User})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in WebDAVUsersInput) (agent.Result, error) {
		installed, err := apacheInstalled(ctx, env)
		if err != nil || !installed {
			return agent.Unchanged(), err
		}
		signInsMu.Lock()
		defer signInsMu.Unlock()
		var effects []system.Effect
		for _, u := range in.Users {
			res, err := ensureWebDAVUser(ctx, env, u, true)
			if err != nil {
				return agent.Result{}, err
			}
			effects = append(effects, res.Effects...)
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effects...), nil
	},
})

// WebDAVGroupsInput are the share groups the WebDAV server signs their
// members in by.
type WebDAVGroupsInput struct {
	Groups []WebDAVGroup `json:"groups,omitempty" doc:"The share groups and their members who may sign in"`
}

// Validate implements agent.Input.
func (in WebDAVGroupsInput) Validate() error {
	if len(in.Groups) > 10000 {
		return fmt.Errorf("too many groups: %w", system.ErrInvalid)
	}
	for i, g := range in.Groups {
		if !groupNamePattern.MatchString(g.Name) || slices.ContainsFunc(in.Groups[:i], func(o WebDAVGroup) bool { return o.Name == g.Name }) {
			return fmt.Errorf("%q isn't a share group's name, or is listed twice: %w", g.Name, system.ErrInvalid)
		}
		if len(g.Members) > 10000 {
			return fmt.Errorf("the group %s has too many members: %w", g.Name, system.ErrInvalid)
		}
		for _, u := range g.Members {
			if !userNamePattern.MatchString(u) {
				return fmt.Errorf("%q isn't a share user's name: %w", u, system.ErrInvalid)
			}
		}
	}
	return nil
}

// ApplyWebDAVGroups writes the share groups the WebDAV server signs their
// members in by, rendered here from their names. Apache reads the file
// for every sign-in, so nothing reloads.
var ApplyWebDAVGroups = agent.Register(agent.Def[WebDAVGroupsInput, agent.Result]{
	Name:    "shares.ApplyWebDAVGroups",
	Summary: "Write the WebDAV server's share groups",
	Description: "Writes the share groups and their members who may sign in to the file the WebDAV server checks a share's " +
		"groups against, readable by the WebDAV server's user and root alone. Nothing happens until Apache is installed, or when " +
		"the file already says the same.",
	Effects: func(in WebDAVGroupsInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: webdavGroupsFile}}
	},
	Run: func(ctx context.Context, env *agent.Env, in WebDAVGroupsInput) (agent.Result, error) {
		installed, err := apacheInstalled(ctx, env)
		if err != nil || !installed {
			return agent.Unchanged(), err
		}
		signInsMu.Lock()
		defer signInsMu.Unlock()
		content := renderWebDAVGroups(in.Groups)
		files := env.System.Files
		same, err := sameContent(ctx, files, webdavGroupsFile, content)
		if err != nil {
			return agent.Result{}, err
		}
		owner := signInOwner(ctx, env)
		changed, err := ensureSignInFile(ctx, env, webdavGroupsFile, owner, false)
		if err != nil {
			return agent.Result{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: webdavGroupsFile}
		switch {
		case same && changed:
			return agent.Changed(effect), nil
		case same:
			return agent.Unchanged(), nil
		case env.Check:
			return agent.Changed(effect), nil
		}
		if err := mkdirs(ctx, files, webdavDir); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), files.WriteFile(ctx, webdavGroupsFile, content, signInMode, owner)
	},
})

// apacheInstalled reports whether Apache is installed, which the WebDAV
// server's sign-ins wait for.
func apacheInstalled(ctx context.Context, env *agent.Env) (bool, error) {
	installed, err := env.System.Packages.Installed(ctx, "apache2")
	if err != nil {
		return false, fmt.Errorf("asking whether Apache is installed: %w", err)
	}
	return len(installed) > 0, nil
}

// WebDAVUserName names a share user's WebDAV sign-in.
type WebDAVUserName struct {
	User string `json:"user" doc:"The name the share user signs in with"`
}

// Validate implements agent.Input.
func (in WebDAVUserName) Validate() error {
	if !userNamePattern.MatchString(in.User) {
		return fmt.Errorf("%q isn't a share user's name: %w", in.User, system.ErrInvalid)
	}
	return nil
}

// DeleteWebDAVUser removes a share user's WebDAV sign-in.
var DeleteWebDAVUser = agent.Register(agent.Def[WebDAVUserName, agent.Result]{
	Name:    "shares.DeleteWebDAVUser",
	Summary: "Remove a share user's WebDAV sign-in",
	Description: "Removes the share user from the file the WebDAV server signs share users in with, and the sign-in a lockout keeps " +
		"out. Nothing happens when they are in neither.",
	Effects: func(in WebDAVUserName) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "remove-webdav-sign-in", Target: in.User}}
	},
	Run: func(ctx context.Context, env *agent.Env, in WebDAVUserName) (agent.Result, error) {
		signInsMu.Lock()
		defer signInsMu.Unlock()
		st, err := loadSignIns(ctx, env.System.Files)
		if err != nil {
			return agent.Result{}, err
		}
		_, has := st.active.get(in.User)
		_, locked := st.locked.get(in.User)
		if !has && !locked {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectUser, Action: "remove-webdav-sign-in", Target: in.User}
		if env.Check {
			return agent.Changed(effect), nil
		}
		st.active, st.locked = st.active.without(in.User), st.locked.without(in.User)
		return agent.Changed(effect), st.save(ctx, env)
	},
})

// The WebDAV server's sign-ins are read, changed and written whole by the
// share users' plans, the shares' and the lockouts, which can run at the
// same time, so signInsMu has them take turns: none writes over a sign-in
// another just made.
var signInsMu sync.Mutex

// signIns are the lines of the WebDAV server's password file.
type signIns [][2]string

var signInLine = lazyregexp.New(`^([a-z][a-z0-9._-]{0,16}):(\$2[aby]\$[0-9]{2}\$[./A-Za-z0-9]{53})$`)

func (s signIns) get(user string) (string, bool) {
	for _, e := range s {
		if e[0] == user {
			return e[1], true
		}
	}
	return "", false
}

func (s signIns) without(user string) signIns {
	return slices.DeleteFunc(slices.Clone(s), func(e [2]string) bool { return e[0] == user })
}

func (s signIns) with(user, hash string) signIns {
	out := s.without(user)
	out = append(out, [2]string{user, hash})
	slices.SortFunc(out, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	return out
}

func (s signIns) render() []byte {
	var b bytes.Buffer
	for _, e := range s {
		b.WriteString(e[0] + ":" + e[1] + "\n")
	}
	return b.Bytes()
}

// lockedSignIn is a share user's sign-in a lockout keeps out of the file
// Apache checks until it ends.
type lockedSignIn struct {
	User  string
	Until time.Time
	Hash  string
}

// lockedSignIns are the lines of the file of locked sign-ins.
type lockedSignIns []lockedSignIn

var lockedLine = lazyregexp.New(`^([a-z][a-z0-9._-]{0,16}):([0-9]{1,12}):(\$2[aby]\$[0-9]{2}\$[./A-Za-z0-9]{53})$`)

func (l lockedSignIns) get(user string) (lockedSignIn, bool) {
	i := slices.IndexFunc(l, func(e lockedSignIn) bool { return e.User == user })
	if i < 0 {
		return lockedSignIn{}, false
	}
	return l[i], true
}

func (l lockedSignIns) without(user string) lockedSignIns {
	return slices.DeleteFunc(slices.Clone(l), func(e lockedSignIn) bool { return e.User == user })
}

func (l lockedSignIns) with(e lockedSignIn) lockedSignIns {
	out := append(l.without(e.User), e)
	slices.SortFunc(out, func(a, b lockedSignIn) int { return strings.Compare(a.User, b.User) })
	return out
}

func (l lockedSignIns) render() []byte {
	var b bytes.Buffer
	for _, e := range l {
		fmt.Fprintf(&b, "%s:%d:%s\n", e.User, e.Until.Unix(), e.Hash)
	}
	return b.Bytes()
}

// signInState is the WebDAV server's sign-ins as their files hold them:
// those Apache checks, and those lockouts keep out.
type signInState struct {
	active signIns
	locked lockedSignIns
	// wasActive and wasLocked are what was read, so saving writes only
	// the files that changed.
	wasActive, wasLocked []byte
}

// readSignInFile reads the lines of a sign-in file that a pattern takes,
// leaving out those Racksail didn't write; none when there is no file.
func readSignInFile(ctx context.Context, files system.Files, file string, line *lazyregexp.Regexp) ([][]string, error) {
	data, err := files.ReadFile(ctx, file, maxConfig)
	if errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out [][]string
	for _, l := range strings.Split(string(data), "\n") {
		if m := line.FindStringSubmatch(l); m != nil {
			out = append(out, m[1:])
		}
	}
	return out, nil
}

// readSignIns reads the password file Apache checks.
func readSignIns(ctx context.Context, files system.Files) (signIns, error) {
	lines, err := readSignInFile(ctx, files, webdavUsersFile, signInLine)
	var out signIns
	for _, l := range lines {
		out = append(out, [2]string{l[0], l[1]})
	}
	return out, err
}

// loadSignIns reads both sign-in files.
func loadSignIns(ctx context.Context, files system.Files) (signInState, error) {
	active, err := readSignIns(ctx, files)
	if err != nil {
		return signInState{}, err
	}
	lines, err := readSignInFile(ctx, files, webdavLockedFile, lockedLine)
	if err != nil {
		return signInState{}, err
	}
	st := signInState{active: active}
	for _, l := range lines {
		secs, err := strconv.ParseInt(l[1], 10, 64)
		if err != nil {
			continue
		}
		st.locked = append(st.locked, lockedSignIn{User: l[0], Until: time.Unix(secs, 0).UTC(), Hash: l[2]})
	}
	st.wasActive, st.wasLocked = st.active.render(), st.locked.render()
	return st, nil
}

// save writes the sign-in files that changed since they were read, and
// removes the file of locked sign-ins once no lockout is left.
func (s signInState) save(ctx context.Context, env *agent.Env) error {
	files := env.System.Files
	owner := signInOwner(ctx, env)
	if active := s.active.render(); !bytes.Equal(active, s.wasActive) {
		if err := mkdirs(ctx, files, webdavDir); err != nil {
			return err
		}
		if err := files.WriteFile(ctx, webdavUsersFile, active, signInMode, owner); err != nil {
			return err
		}
	}
	locked := s.locked.render()
	switch {
	case bytes.Equal(locked, s.wasLocked):
	case len(s.locked) == 0:
		if err := files.Remove(ctx, webdavLockedFile); err != nil && !errors.Is(err, system.ErrNotFound) && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	default:
		if err := mkdirs(ctx, files, webdavDir); err != nil {
			return err
		}
		if err := files.WriteFile(ctx, webdavLockedFile, locked, signInMode, owner); err != nil {
			return err
		}
	}
	return nil
}

// rootOwner owns the sign-in files while there is no WebDAV server's user.
var rootOwner = system.Owner{User: "root", Group: "root"}

// signInOwner owns the sign-in files: the WebDAV server's user, which
// alone reads them besides root, once there is one.
func signInOwner(ctx context.Context, env *agent.Env) system.Owner {
	if _, err := env.System.Users.LookupUser(ctx, webdavUser); err == nil {
		return system.Owner{User: webdavUser, Group: "root"}
	}
	return rootOwner
}

// ensureSignInFile makes a sign-in file when it is missing and create says
// so, and gives it to owner, readable by it alone.
func ensureSignInFile(ctx context.Context, env *agent.Env, file string, owner system.Owner, create bool) (bool, error) {
	files := env.System.Files
	info, err := files.Stat(ctx, file)
	switch {
	case errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		if !create {
			return false, nil
		}
		if env.Check {
			return true, nil
		}
		if err := mkdirs(ctx, files, webdavDir); err != nil {
			return false, err
		}
		return true, files.WriteFile(ctx, file, nil, signInMode, owner)
	case err != nil:
		return false, err
	case info.Owner == owner.User && info.Group == owner.Group && info.Mode.Perm() == signInMode:
		return false, nil
	}
	if env.Check {
		return true, nil
	}
	if err := files.Chown(ctx, file, owner); err != nil {
		return false, err
	}
	return true, files.Chmod(ctx, file, signInMode)
}

// mkdirs makes a directory of Racksail's configuration and those above it.
func mkdirs(ctx context.Context, files system.Files, dir string) error {
	if dir == "/" || dir == "." {
		return nil
	}
	if _, err := files.Stat(ctx, dir); err == nil {
		return nil
	}
	if err := mkdirs(ctx, files, path.Dir(dir)); err != nil {
		return err
	}
	return ensureDir(ctx, files, dir)
}
