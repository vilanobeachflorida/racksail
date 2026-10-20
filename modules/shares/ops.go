package shares

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The agent operations the shares module adds. Samba's and the NFS
// server's settings are each one file for every share, so they are
// written whole, checked before they replace the running ones, and the
// services reload only when something changed, which keeps plans
// idempotent. Programs get fixed paths and argument vectors.

// Programs the operations run.
const (
	testparmPath   = "/usr/bin/testparm"
	smbcontrolPath = "/usr/bin/smbcontrol"
	pdbeditPath    = "/usr/bin/pdbedit"
	smbpasswdPath  = "/usr/bin/smbpasswd"
	exportfsPath   = "/usr/sbin/exportfs"
)

// Files the operations write.
const (
	sambaConfFile = "/etc/samba/smb.conf"
	exportsFile   = "/etc/exports.d/racksail.exports"
	// maxConfig bounds what the operations read back and accept.
	maxConfig = 4 << 20
)

// Units the module manages.
const (
	smbdUnit = "smbd.service"
	nmbdUnit = "nmbd.service"
	nfsUnit  = "nfs-server.service"
)

func init() {
	agent.AllowUnit(smbdUnit)
	agent.AllowUnit(nmbdUnit)
	agent.AllowUnit(nfsUnit)
}

var linuxUserPattern = regexp.MustCompile(`^` + unixUserPrefix + `[a-z][a-z0-9._-]{0,16}$`)

// SambaConfigInput is Samba's configuration.
type SambaConfigInput struct {
	Config  []byte `json:"config" doc:"The whole smb.conf"`
	UserMap []byte `json:"userMap" doc:"The username map smb.conf names"`
}

// Validate implements agent.Input.
func (in SambaConfigInput) Validate() error {
	if len(in.Config) == 0 || len(in.Config) > maxConfig || len(in.UserMap) > maxConfig {
		return fmt.Errorf("the configuration is empty or too large: %w", system.ErrInvalid)
	}
	if !bytes.Contains(in.Config, []byte("username map = "+sambaUserMap+"\n")) {
		return fmt.Errorf("the configuration doesn't use Racksail's username map: %w", system.ErrInvalid)
	}
	if err := checkSambaConfig(in.Config); err != nil {
		return fmt.Errorf("%w: %w", err, system.ErrInvalid)
	}
	if err := checkUserMap(in.UserMap); err != nil {
		return fmt.Errorf("%w: %w", err, system.ErrInvalid)
	}
	return nil
}

// ApplySamba installs Samba's configuration: it writes the username map,
// checks smb.conf with testparm before it replaces the running one, and
// reloads smbd when it runs.
var ApplySamba = agent.Register(agent.Def[SambaConfigInput, agent.Result]{
	Name:    "shares.ApplySamba",
	Summary: "Install Samba's configuration",
	Description: "Writes smb.conf and Samba's username map, checks the configuration with testparm before it replaces the " +
		"running one, and has smbd reload it. Nothing happens when both files already say the same.",
	Effects: func(in SambaConfigInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectFile, Action: "write", Target: sambaConfFile},
			{Type: system.EffectFile, Action: "write", Target: sambaUserMap},
			{Type: system.EffectService, Action: "reload", Target: smbdUnit},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in SambaConfigInput) (agent.Result, error) {
		files := env.System.Files
		confSame, err := sameContent(ctx, files, sambaConfFile, in.Config)
		if err != nil {
			return agent.Result{}, err
		}
		mapSame, err := sameContent(ctx, files, sambaUserMap, in.UserMap)
		if err != nil {
			return agent.Result{}, err
		}
		if confSame && mapSame {
			return agent.Unchanged(), nil
		}
		var effects []system.Effect
		if !confSame {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: sambaConfFile})
		}
		if !mapSame {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: sambaUserMap})
		}
		running, err := unitActive(ctx, env, smbdUnit)
		if err != nil {
			return agent.Result{}, err
		}
		if running {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "reload", Target: smbdUnit})
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if err := files.Mkdir(ctx, "/etc/samba", 0o755, system.Owner{}); err != nil && !errors.Is(err, fs.ErrExist) && !errors.Is(err, system.ErrExists) {
			return agent.Result{}, err
		}
		if !mapSame {
			if err := files.WriteFile(ctx, sambaUserMap, in.UserMap, 0o644, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
		}
		if !confSame {
			candidate := sambaConfFile + ".racksail-new"
			if err := files.WriteFile(ctx, candidate, in.Config, 0o644, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
			if out, err := env.System.Exec.Run(ctx, system.Command{Path: testparmPath, Args: []string{"-s", candidate}}); err != nil {
				_ = files.Remove(ctx, candidate)
				return agent.Result{}, fmt.Errorf("testparm refused the configuration: %s: %w", firstLine(out.Stderr), err)
			}
			if err := files.Rename(ctx, candidate, sambaConfFile); err != nil {
				return agent.Result{}, err
			}
		}
		if running {
			if out, err := env.System.Exec.Run(ctx, system.Command{Path: smbcontrolPath, Args: []string{"smbd", "reload-config"}}); err != nil {
				return agent.Result{}, fmt.Errorf("smbd didn't reload its configuration: %s: %w", firstLine(out.Stderr), err)
			}
		}
		return agent.Changed(effects...), nil
	},
})

// ExportsInput is the NFS server's exports file of the module.
type ExportsInput struct {
	Content []byte `json:"content" doc:"The exports file"`
}

// Validate implements agent.Input.
func (in ExportsInput) Validate() error {
	if len(in.Content) > maxConfig {
		return fmt.Errorf("the exports file is too large: %w", system.ErrInvalid)
	}
	for _, line := range strings.Split(string(in.Content), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if err := checkExportLine(line); err != nil {
			return fmt.Errorf("%w: %w", err, system.ErrInvalid)
		}
	}
	return nil
}

// exportOptions are the only options the module writes; anything else,
// such as insecure or crossmnt, would widen an export past its settings.
var exportOptions = map[string]bool{
	"rw": true, "ro": true, "sync": true, "no_subtree_check": true, "sec=sys": true,
	"root_squash": true, "no_root_squash": true, "all_squash": true,
}

var exportClient = regexp.MustCompile(`^([0-9A-Fa-f.:/]+)\(([a-z_=0-9,-]+)\)$`)

// checkExportLine takes only lines the way renderExports writes them: a
// clean path inside the data disks and clients named by address or network.
func checkExportLine(line string) error {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return fmt.Errorf("an export without clients")
	}
	p, err := unescapeExportPath(fields[0])
	if err != nil {
		return err
	}
	if path.Clean(p) != p || !strings.HasPrefix(p, system.DataDisksDir+"/") || slices.Contains(strings.Split(p, "/"), "..") {
		return fmt.Errorf("an export outside %s", system.DataDisksDir)
	}
	for _, client := range fields[1:] {
		m := exportClient.FindStringSubmatch(client)
		if m == nil {
			return fmt.Errorf("an export client %q the module doesn't write", client)
		}
		if network, err := parseNetwork(m[1]); err != nil || network != m[1] {
			return fmt.Errorf("an export client %q the module doesn't write", client)
		}
		fsid := 0
		for _, opt := range strings.Split(m[2], ",") {
			if strings.HasPrefix(opt, "fsid=") && exportFSIDPattern.MatchString(opt[len("fsid="):]) {
				fsid++
				continue
			}
			if !exportOptions[opt] {
				return fmt.Errorf("an export option %q the module doesn't write", opt)
			}
		}
		if fsid != 1 {
			return fmt.Errorf("an export client %q without its file system ID", client)
		}
	}
	return nil
}

var exportFSIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// unescapeExportPath reverses exportPath's octal escapes.
func unescapeExportPath(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		if i+4 > len(s) {
			return "", fmt.Errorf("an export path with a broken escape")
		}
		n, err := strconv.ParseUint(s[i+1:i+4], 8, 8)
		if err != nil {
			return "", fmt.Errorf("an export path with a broken escape")
		}
		b.WriteByte(byte(n))
		i += 3
	}
	return b.String(), nil
}

// ApplyExports writes the module's exports and has the NFS server export
// them again when they changed.
var ApplyExports = agent.Register(agent.Def[ExportsInput, agent.Result]{
	Name:    "shares.ApplyExports",
	Summary: "Install the NFS exports",
	Description: "Writes the shares' exports file under /etc/exports.d and has the NFS server read every export again. " +
		"Nothing happens when the file already says the same.",
	Effects: func(in ExportsInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: exportsFile},
			{Type: system.EffectService, Action: "reload", Target: nfsUnit}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ExportsInput) (agent.Result, error) {
		files := env.System.Files
		same, err := sameContent(ctx, files, exportsFile, in.Content)
		if err != nil || same {
			return agent.Unchanged(), err
		}
		effects := []system.Effect{{Type: system.EffectFile, Action: "write", Target: exportsFile}}
		running, err := unitActive(ctx, env, nfsUnit)
		if err != nil {
			return agent.Result{}, err
		}
		if running {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "reload", Target: nfsUnit})
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if err := files.Mkdir(ctx, "/etc/exports.d", 0o755, system.Owner{}); err != nil && !errors.Is(err, fs.ErrExist) && !errors.Is(err, system.ErrExists) {
			return agent.Result{}, err
		}
		if err := files.WriteFile(ctx, exportsFile, in.Content, 0o644, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		if running {
			if out, err := env.System.Exec.Run(ctx, system.Command{Path: exportfsPath, Args: []string{"-ra"}}); err != nil {
				return agent.Result{}, fmt.Errorf("the NFS server didn't take the exports: %s: %w", firstLine(out.Stderr), err)
			}
		}
		return agent.Changed(effects...), nil
	},
})

// SambaUserInput is a share user's Samba account.
type SambaUserInput struct {
	User string `json:"user" doc:"The share user's Linux user, racksail-share- and their name"`
	// Password is set when the account is made, and again with
	// SetPassword.
	Password    string `json:"password,omitempty" doc:"The user's password"`
	SetPassword bool   `json:"setPassword,omitempty" doc:"Set the password even when the account exists"`
	Disabled    bool   `json:"disabled,omitempty" doc:"Keep the account from signing in"`
}

// Validate implements agent.Input.
func (in SambaUserInput) Validate() error {
	if !linuxUserPattern.MatchString(in.User) {
		return fmt.Errorf("%q isn't a share user's Linux user: %w", in.User, system.ErrInvalid)
	}
	if strings.ContainsAny(in.Password, "\r\n\x00") || len(in.Password) > 256 {
		return fmt.Errorf("the password can't hold line breaks or be longer than 256 characters: %w", system.ErrInvalid)
	}
	if in.SetPassword && in.Password == "" {
		return fmt.Errorf("setting the password needs one: %w", system.ErrInvalid)
	}
	return nil
}

// EnsureSambaUser makes a share user's account in Samba's password
// database, sets its password when asked, and turns it on or off.
var EnsureSambaUser = agent.Register(agent.Def[SambaUserInput, agent.Result]{
	Name:    "shares.EnsureSambaUser",
	Summary: "Make a share user's Samba account",
	Description: "Adds the share user's Linux user to Samba's password database with its password, sets the password again " +
		"when asked, and disables or enables the account. Nothing happens when the account is already as asked.",
	Sensitive: true,
	Effects: func(in SambaUserInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "samba-account", Target: in.User}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SambaUserInput) (agent.Result, error) {
		acct, err := sambaAccount(ctx, env, in.User)
		if err != nil {
			return agent.Result{}, err
		}
		var runs [][]string
		var stdin []byte
		if in.Password != "" {
			stdin = []byte(in.Password + "\n" + in.Password + "\n")
		}
		effect := system.Effect{Type: system.EffectUser, Action: "samba-account", Target: in.User}
		switch {
		case acct == nil:
			if in.Password == "" {
				return agent.Result{}, fmt.Errorf("%s has no Samba account yet, and making one needs its password: %w", in.User, system.ErrInvalid)
			}
			effect.Action = "create-samba-account"
			runs = append(runs, []string{pdbeditPath, "-a", "-t", "-u", in.User})
			if in.Disabled {
				runs = append(runs, []string{smbpasswdPath, "-d", in.User})
			}
		default:
			if in.SetPassword {
				effect.Action = "set-samba-password"
				runs = append(runs, []string{smbpasswdPath, "-s", in.User})
			}
			if acct.disabled != in.Disabled {
				flag := "-e"
				if in.Disabled {
					flag = "-d"
				}
				runs = append(runs, []string{smbpasswdPath, flag, in.User})
			}
		}
		if len(runs) == 0 {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		for _, argv := range runs {
			cmd := system.Command{Path: argv[0], Args: argv[1:]}
			if (argv[0] == pdbeditPath && argv[1] == "-a") || (argv[0] == smbpasswdPath && argv[1] == "-s") {
				cmd.Stdin = stdin
			}
			if out, err := env.System.Exec.Run(ctx, cmd); err != nil {
				return agent.Result{}, fmt.Errorf("changing %s's Samba account: %s: %w", in.User, firstLine(out.Stderr), err)
			}
		}
		return agent.Changed(effect), nil
	},
})

// SambaUserName names a share user's Samba account.
type SambaUserName struct {
	User string `json:"user" doc:"The share user's Linux user"`
}

// Validate implements agent.Input.
func (in SambaUserName) Validate() error {
	if !linuxUserPattern.MatchString(in.User) {
		return fmt.Errorf("%q isn't a share user's Linux user: %w", in.User, system.ErrInvalid)
	}
	return nil
}

// DeleteSambaUser removes a share user's account from Samba's password
// database.
var DeleteSambaUser = agent.Register(agent.Def[SambaUserName, agent.Result]{
	Name:        "shares.DeleteSambaUser",
	Summary:     "Remove a share user's Samba account",
	Description: "Removes the share user from Samba's password database. Nothing happens when there is no such account.",
	Effects: func(in SambaUserName) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "delete-samba-account", Target: in.User}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SambaUserName) (agent.Result, error) {
		acct, err := sambaAccount(ctx, env, in.User)
		if err != nil || acct == nil {
			return agent.Unchanged(), err
		}
		effect := system.Effect{Type: system.EffectUser, Action: "delete-samba-account", Target: in.User}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if out, err := env.System.Exec.Run(ctx, system.Command{Path: pdbeditPath, Args: []string{"-x", "-u", in.User}}); err != nil {
			return agent.Result{}, fmt.Errorf("removing %s's Samba account: %s: %w", in.User, firstLine(out.Stderr), err)
		}
		return agent.Changed(effect), nil
	},
})

// sambaAcct is what Samba's password database says about an account.
type sambaAcct struct{ disabled bool }

// sambaAccount looks a user up in Samba's password database; nil when it
// has no account, or Samba isn't installed yet.
func sambaAccount(ctx context.Context, env *agent.Env, user string) (*sambaAcct, error) {
	installed, err := env.System.Packages.Installed(ctx, "samba")
	if err != nil {
		return nil, fmt.Errorf("asking whether Samba is installed: %w", err)
	}
	if len(installed) == 0 {
		return nil, nil
	}
	out, err := env.System.Exec.Run(ctx, system.Command{Path: pdbeditPath, Args: []string{"-L", "-w", "-u", user}})
	if err != nil {
		var exit *system.ExitError
		if errors.As(err, &exit) {
			return nil, nil
		}
		return nil, fmt.Errorf("looking up %s's Samba account: %w", user, err)
	}
	// user:uid:LM hash:NT hash:[flags]:LCT-time:
	fields := strings.Split(strings.TrimSpace(string(out.Stdout)), ":")
	if len(fields) < 5 || fields[0] != user {
		return nil, fmt.Errorf("pdbedit described %s in a way Racksail can't read", user)
	}
	return &sambaAcct{disabled: strings.Contains(fields[4], "D")}, nil
}

// sameContent reports whether a file holds exactly data; a missing file
// holds nothing.
func sameContent(ctx context.Context, files system.Files, path string, data []byte) (bool, error) {
	current, err := files.ReadFile(ctx, path, maxConfig)
	switch {
	case errors.Is(err, system.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	return bytes.Equal(current, data), nil
}

// unitActive reports whether a unit runs; a unit that isn't installed
// doesn't.
func unitActive(ctx context.Context, env *agent.Env, unit string) (bool, error) {
	st, err := env.System.Units.Status(ctx, unit)
	if errors.Is(err, system.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return st.Active(), nil
}

func firstLine(b []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	if line == "" {
		return "no message"
	}
	return line
}
