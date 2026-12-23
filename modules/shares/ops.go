package shares

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The agent operations the shares module adds for Samba and the NFS
// server. Samba's settings are one file for every share, so smb.conf is
// written whole, checked before it replaces the running one, and smbd
// reloads only when something changed, which keeps plans idempotent. Each
// share's NFS export is a file of its own that the agent renders from the
// share's settings. Programs get fixed paths and argument vectors, and the
// files these operations write are reached by no other operation.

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
	sambaDir      = "/etc/samba"
	sambaConfFile = sambaDir + "/smb.conf"
	exportsDir    = "/etc/exports.d"
	nfsConfDir    = "/etc/nfs.conf.d"
	nfsConfFile   = nfsConfDir + "/racksail.conf"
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
	for _, u := range []string{smbdUnit, nmbdUnit, nfsUnit, apacheUnit, apacheCleanUnit, avahiUnit, avahiSocketUnit, debianWSDDUnit} {
		agent.AllowUnit(u)
	}
}

var linuxUserPattern = lazyregexp.New(`^` + unixUserPrefix + `[a-z][a-z0-9._-]{0,16}$`)

// exportFile is where a share's NFS export goes.
func exportFile(share store.ID) string { return exportsDir + "/racksail-" + string(share) + ".exports" }

// checkShareID holds a share's ID to what names its files.
func checkShareID(id string) error {
	sid := store.ID(id)
	if !sid.Valid() || sid.Prefix() != Share.Info().Prefix {
		return fmt.Errorf("%q isn't a share's ID: %w", id, system.ErrInvalid)
	}
	return nil
}

// checkSharePath holds a path to a share's place on the data disks: clean,
// at least two levels into a pool, so a whole pool or the disks' directory
// is never shared, and out of what a pool keeps of the server itself.
func checkSharePath(p string) error {
	if !dataPath(p) || len(strings.Split(strings.TrimPrefix(p, system.DataDisksDir+"/"), "/")) < 2 {
		return fmt.Errorf("%q isn't a share's directory on the data disks: %w", p, system.ErrInvalid)
	}
	if agent.ServersData(p) {
		return fmt.Errorf("%s has the server's own data: %w", p, system.ErrInvalid)
	}
	return nil
}

// noLinks refuses a path below the data disks that is or passes through a
// symbolic link, since the programs the path is handed to would follow
// it. A path that doesn't exist yet is left to the volume that makes it.
func noLinks(ctx context.Context, env *agent.Env, p string) error {
	info, err := env.System.Files.Beneath(system.DataDisksDir).Stat(ctx, p)
	switch {
	case errors.Is(err, system.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("%s: %w", p, err)
	case info.IsSymlink():
		return fmt.Errorf("%s is a symbolic link, which shares never follow: %w", p, system.ErrInvalid)
	}
	return nil
}

// exists reports whether a path below the data disks is there.
func exists(ctx context.Context, env *agent.Env, p string) (bool, error) {
	_, err := env.System.Files.Beneath(system.DataDisksDir).Stat(ctx, p)
	switch {
	case errors.Is(err, system.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// SambaConfigInput is smb.conf.
type SambaConfigInput struct {
	Config []byte `json:"config" doc:"The whole smb.conf, as the shares module renders it"`
}

// Validate implements agent.Input.
func (in SambaConfigInput) Validate() error {
	if len(in.Config) == 0 || len(in.Config) > maxConfig {
		return fmt.Errorf("the configuration is empty or too large: %w", system.ErrInvalid)
	}
	if !bytes.Contains(in.Config, []byte("username map = "+sambaUserMap+"\n")) {
		return fmt.Errorf("the configuration doesn't use Racksail's username map: %w", system.ErrInvalid)
	}
	if err := checkSambaConfig(in.Config); err != nil {
		return fmt.Errorf("%w: %w", err, system.ErrInvalid)
	}
	return nil
}

// ApplySamba installs smb.conf: it checks it with testparm before it
// replaces the running one, and reloads smbd when it runs. The connections
// open to shares the new configuration no longer serves, deleted or made
// unavailable as an account's are while it is suspended, end with it.
var ApplySamba = agent.Register(agent.Def[SambaConfigInput, agent.Result]{
	Name:    "shares.ApplySamba",
	Summary: "Install Samba's configuration",
	Description: "Writes smb.conf, which may only hold the sections and settings the shares module renders, checks it with testparm " +
		"before it replaces the running one, has smbd reload it, and ends the connections to shares it no longer serves. Shares' " +
		"paths must be on the data disks and pass through no symbolic link. Nothing happens when the file already says the same.",
	Effects: func(in SambaConfigInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectFile, Action: "write", Target: sambaConfFile},
			{Type: system.EffectService, Action: "reload", Target: smbdUnit},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in SambaConfigInput) (agent.Result, error) {
		for _, p := range sambaPaths(in.Config) {
			if err := noLinks(ctx, env, p); err != nil {
				return agent.Result{}, err
			}
		}
		files := env.System.Files
		current, err := files.ReadFile(ctx, sambaConfFile, maxConfig)
		if err != nil && !errors.Is(err, system.ErrNotFound) && !errors.Is(err, fs.ErrNotExist) {
			return agent.Result{}, err
		}
		if err == nil && bytes.Equal(current, in.Config) {
			return agent.Unchanged(), nil
		}
		effects := []system.Effect{{Type: system.EffectFile, Action: "write", Target: sambaConfFile}}
		running, err := unitActive(ctx, env, smbdUnit)
		if err != nil {
			return agent.Result{}, err
		}
		var closing []string
		if running {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "reload", Target: smbdUnit})
			closing = sambaClosed(current, in.Config)
			for _, name := range closing {
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "disconnect", Target: smbdUnit, Detail: "the connections to " + name})
			}
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if err := ensureDir(ctx, files, sambaDir); err != nil {
			return agent.Result{}, err
		}
		// smb.conf names the username map, which share users' plans write;
		// until there is one, an empty one keeps Samba from complaining.
		if _, err := files.Stat(ctx, sambaUserMap); errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			if err := files.WriteFile(ctx, sambaUserMap, renderUserMap(nil), 0o644, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
		}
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
		if running {
			if out, err := env.System.Exec.Run(ctx, system.Command{Path: smbcontrolPath, Args: []string{"smbd", "reload-config"}}); err != nil {
				return agent.Result{}, fmt.Errorf("smbd didn't reload its configuration: %s: %w", firstLine(out.Stderr), err)
			}
			for _, name := range closing {
				if out, err := env.System.Exec.Run(ctx, system.Command{Path: smbcontrolPath, Args: []string{"smbd", "close-share", name}}); err != nil {
					return agent.Result{}, fmt.Errorf("smbd didn't end the connections to %s: %s: %w", name, firstLine(out.Stderr), err)
				}
			}
		}
		return agent.Changed(effects...), nil
	},
})

// sambaServed lists the shares an smb.conf serves, by their names in
// lowercase, as SMB matches them: its sections but [global], less those it
// makes unavailable.
func sambaServed(conf []byte) map[string]string {
	out := map[string]string{}
	section := ""
	for _, line := range strings.Split(string(conf), "\n") {
		t := strings.TrimSpace(line)
		if m := sambaSection.FindStringSubmatch(t); m != nil {
			section = m[1]
			if !strings.EqualFold(section, "global") && shareNamePattern.MatchString(section) {
				out[strings.ToLower(section)] = section
			}
			continue
		}
		if key, value, ok := strings.Cut(t, " = "); ok && strings.TrimSpace(key) == "available" && strings.TrimSpace(value) == "no" {
			delete(out, strings.ToLower(section))
		}
	}
	return out
}

// sambaClosed lists the shares the old smb.conf serves and the new one
// doesn't, whose connections end when the new one is in use.
func sambaClosed(old, new []byte) []string {
	served := sambaServed(new)
	var out []string
	for key, name := range sambaServed(old) {
		if _, ok := served[key]; !ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// UserMapInput is Samba's username map.
type UserMapInput struct {
	Content []byte `json:"content" doc:"The username map, which maps each share user's name to its Linux user"`
}

// Validate implements agent.Input.
func (in UserMapInput) Validate() error {
	if len(in.Content) > maxConfig {
		return fmt.Errorf("the username map is too large: %w", system.ErrInvalid)
	}
	if err := checkUserMap(in.Content); err != nil {
		return fmt.Errorf("%w: %w", err, system.ErrInvalid)
	}
	return nil
}

// ApplyUserMap writes Samba's username map. Samba reads it again for every
// new session, so nothing reloads.
var ApplyUserMap = agent.Register(agent.Def[UserMapInput, agent.Result]{
	Name:    "shares.ApplyUserMap",
	Summary: "Install Samba's username map",
	Description: "Writes the username map that lets share users sign in to Samba with their own names, each mapped to the share " +
		"user's own Linux user and to nobody else. Nothing happens when the file already says the same.",
	Effects: func(in UserMapInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: sambaUserMap}}
	},
	Run: func(ctx context.Context, env *agent.Env, in UserMapInput) (agent.Result, error) {
		files := env.System.Files
		same, err := sameContent(ctx, files, sambaUserMap, in.Content)
		if err != nil || same {
			return agent.Unchanged(), err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: sambaUserMap}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := ensureDir(ctx, files, sambaDir); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), files.WriteFile(ctx, sambaUserMap, in.Content, 0o644, system.Owner{})
	},
})

// ExportInput is a share's NFS export.
type ExportInput struct {
	Share    string      `json:"share" doc:"The share's ID, which names its exports file and its file system ID"`
	Path     string      `json:"path" doc:"The share's directory on the data disks"`
	ReadOnly bool        `json:"readOnly,omitempty" doc:"Let every client only read"`
	Clients  []NFSClient `json:"clients" doc:"Who may mount the share"`
	Open     bool        `json:"open,omitempty" doc:"Whether the share's files are open to the server's apps, so its clients act as they would on an Unraid server: as user 99 in the group users"`
}

// Validate implements agent.Input.
func (in ExportInput) Validate() error {
	if err := checkShareID(in.Share); err != nil {
		return err
	}
	if err := checkSharePath(in.Path); err != nil {
		return err
	}
	if len(in.Clients) == 0 || len(in.Clients) > 64 {
		return fmt.Errorf("an export needs between 1 and 64 clients: %w", system.ErrInvalid)
	}
	for _, c := range in.Clients {
		if network, err := parseNetwork(c.Network); err != nil || network != c.Network {
			return fmt.Errorf("%q isn't an address or network as the shares module writes them: %w", c.Network, system.ErrInvalid)
		}
		if !slices.Contains([]string{"", SquashRoot, SquashAll, SquashNone}, c.Squash) {
			return fmt.Errorf("squash %q: %w", c.Squash, system.ErrInvalid)
		}
	}
	return nil
}

// ExportResult says what became of an export.
type ExportResult struct {
	agent.Result
	// Waiting is set while the share's directory isn't there yet, so
	// nothing is exported until its volume is made.
	Waiting bool `json:"waiting,omitempty" doc:"Whether the export waits for the share's directory to be made"`
	// GroupID is the ID of the group the share's files belong to, which
	// the users of a client who keep their own IDs need among their groups
	// to open the share.
	GroupID int `json:"groupId,omitempty" doc:"The ID of the group the share's files belong to"`
}

// ApplyExport writes a share's exports file, rendered here from the
// share's settings, and has the NFS server export everything again when it
// changed.
var ApplyExport = agent.Register(agent.Def[ExportInput, ExportResult]{
	Name:    "shares.ApplyExport",
	Summary: "Export a share over NFS",
	Description: "Writes the share's file under /etc/exports.d, rendered from its clients: each an address or network, read-only or " +
		"not, whose users act as nobody in the shares' group unless asked otherwise, or as Unraid's nobody in the group users on a share " +
		"whose files are open to the server's apps, and has the NFS server read every export again. " +
		"Unless the share is a filesystem of its own, the NFS server checks that each file a client asks for is below the share. " +
		"A share whose directory isn't there yet isn't exported until it is. Nothing happens when the file already says the same. " +
		"It answers with the ID of the group the share's files belong to, which the users of a client who keep their own IDs need to open the share.",
	Effects: func(in ExportInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: exportFile(store.ID(in.Share))},
			{Type: system.EffectService, Action: "reload", Target: nfsUnit}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ExportInput) (ExportResult, error) {
		if err := noLinks(ctx, env, in.Path); err != nil {
			return ExportResult{}, err
		}
		there, err := exists(ctx, env, in.Path)
		if err != nil {
			return ExportResult{}, err
		}
		if !there {
			res, err := removeExport(ctx, env, store.ID(in.Share))
			return ExportResult{Result: res, Waiting: true}, err
		}
		group := sharesGroup
		if in.Open {
			group = openGroup
		}
		grp, err := env.System.Users.LookupGroup(ctx, group)
		if err != nil {
			return ExportResult{}, fmt.Errorf("the group %s that the share's files belong to: %w", group, err)
		}
		own, err := mountedAt(ctx, env, in.Path)
		if err != nil {
			return ExportResult{}, err
		}
		content := renderExport(nfsExport{ID: in.Share, Path: in.Path, ReadOnly: in.ReadOnly, Clients: in.Clients, Filesystem: own, Open: in.Open}, grp.GID)
		file := exportFile(store.ID(in.Share))
		files := env.System.Files
		same, err := sameContent(ctx, files, file, content)
		if err != nil || same {
			return ExportResult{Result: agent.Unchanged(), GroupID: grp.GID}, err
		}
		effects := []system.Effect{{Type: system.EffectFile, Action: "write", Target: file}}
		running, err := unitActive(ctx, env, nfsUnit)
		if err != nil {
			return ExportResult{}, err
		}
		if running {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "reload", Target: nfsUnit})
		}
		if env.Check {
			return ExportResult{Result: agent.Changed(effects...), GroupID: grp.GID}, nil
		}
		if err := ensureDir(ctx, files, exportsDir); err != nil {
			return ExportResult{}, err
		}
		if err := files.WriteFile(ctx, file, content, 0o644, system.Owner{}); err != nil {
			return ExportResult{}, err
		}
		if running {
			if err := reexport(ctx, env); err != nil {
				return ExportResult{}, err
			}
		}
		return ExportResult{Result: agent.Changed(effects...), GroupID: grp.GID}, nil
	},
})

// mountedAt reports whether a filesystem is mounted at a share's
// directory, as a ZFS dataset is, so the share is one of its own. The
// agent looks for itself rather than taking the panel's word, since it
// decides whether the NFS server checks clients' file handles.
func mountedAt(ctx context.Context, env *agent.Env, dir string) (bool, error) {
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil {
		return false, fmt.Errorf("listing what is mounted: %w", err)
	}
	return slices.ContainsFunc(mounts, func(m system.Mount) bool { return path.Clean(m.Target) == dir }), nil
}

// ShareRef names a share.
type ShareRef struct {
	Share string `json:"share" doc:"The share's ID"`
}

// Validate implements agent.Input.
func (in ShareRef) Validate() error { return checkShareID(in.Share) }

// RemoveExport stops exporting a share over NFS.
var RemoveExport = agent.Register(agent.Def[ShareRef, agent.Result]{
	Name:        "shares.RemoveExport",
	Summary:     "Stop exporting a share over NFS",
	Description: "Removes the share's file under /etc/exports.d and has the NFS server read its exports again. Nothing happens when there is none.",
	Effects: func(in ShareRef) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: exportFile(store.ID(in.Share))}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ShareRef) (agent.Result, error) {
		return removeExport(ctx, env, store.ID(in.Share))
	},
})

func removeExport(ctx context.Context, env *agent.Env, share store.ID) (agent.Result, error) {
	file := exportFile(share)
	files := env.System.Files
	if _, err := files.Stat(ctx, file); errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return agent.Unchanged(), nil
	} else if err != nil {
		return agent.Result{}, err
	}
	effect := system.Effect{Type: system.EffectFile, Action: "delete", Target: file}
	if env.Check {
		return agent.Changed(effect), nil
	}
	if err := files.Remove(ctx, file); err != nil {
		return agent.Result{}, err
	}
	running, err := unitActive(ctx, env, nfsUnit)
	if err != nil {
		return agent.Result{}, err
	}
	if running {
		if err := reexport(ctx, env); err != nil {
			return agent.Result{}, err
		}
	}
	return agent.Changed(effect), nil
}

// reexport has the NFS server read every export again.
func reexport(ctx context.Context, env *agent.Env) error {
	if out, err := env.System.Exec.Run(ctx, system.Command{Path: exportfsPath, Args: []string{"-ra"}}); err != nil {
		return fmt.Errorf("the NFS server didn't take the exports: %s: %w", firstLine(out.Stderr), err)
	}
	return nil
}

// ConfigureNFS keeps the NFS server to version 4, which serves on port
// 2049 alone. It runs before the NFS server is installed, so the server
// starts that way the first time.
var ConfigureNFS = agent.Register(agent.Def[agent.Empty, agent.Result]{
	Name:    "shares.ConfigureNFS",
	Summary: "Keep the NFS server to version 4",
	Description: "Writes /etc/nfs.conf.d/racksail.conf, which turns NFS version 3 off so the server needs port 2049 alone, and " +
		"restarts the NFS server when it runs and the file changed.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: nfsConfFile}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (agent.Result, error) {
		files := env.System.Files
		same, err := sameContent(ctx, files, nfsConfFile, []byte(nfsServerConf))
		if err != nil || same {
			return agent.Unchanged(), err
		}
		effects := []system.Effect{{Type: system.EffectFile, Action: "write", Target: nfsConfFile}}
		running, err := unitActive(ctx, env, nfsUnit)
		if err != nil {
			return agent.Result{}, err
		}
		if running {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: nfsUnit})
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if err := ensureDir(ctx, files, nfsConfDir); err != nil {
			return agent.Result{}, err
		}
		if err := files.WriteFile(ctx, nfsConfFile, []byte(nfsServerConf), 0o644, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		if running {
			return agent.Changed(effects...), env.System.Units.Restart(ctx, nfsUnit)
		}
		return agent.Changed(effects...), nil
	},
})

// UnitsInput names services the module stops.
type UnitsInput struct {
	Units []string `json:"units" doc:"The services"`
}

// quietable are the services the module keeps stopped: those packages
// start on their own that it never uses, and its own once nothing needs
// them.
var quietable = append([]string{smbdUnit, nmbdUnit, nfsUnit, apacheUnit, apacheCleanUnit, avahiUnit, avahiSocketUnit, debianWSDDUnit, wsddUnit}, webdavUnits...)

// Validate implements agent.Input.
func (in UnitsInput) Validate() error {
	if len(in.Units) == 0 {
		return fmt.Errorf("no services given: %w", system.ErrInvalid)
	}
	for _, u := range in.Units {
		if !slices.Contains(quietable, u) {
			return fmt.Errorf("%q isn't a service the shares module stops: %w", u, system.ErrInvalid)
		}
	}
	return nil
}

// StopServices stops and disables services, leaving alone those that
// aren't installed: those Debian's packages start that the module never
// uses, such as NetBIOS's nmbd, and its own once no share needs them.
var StopServices = agent.Register(agent.Def[UnitsInput, agent.Result]{
	Name:    "shares.StopServices",
	Summary: "Keep services stopped",
	Description: "Stops and disables services the shares module doesn't need running: NetBIOS's nmbd and the Apache and wsdd " +
		"Debian's packages start, which it never uses, smbd or the NFS server once no share is reached over them, and Avahi " +
		"once it announces nothing. Services that aren't installed are left alone.",
	Effects: func(in UnitsInput) []system.Effect {
		var out []system.Effect
		for _, u := range in.Units {
			out = append(out, system.Effect{Type: system.EffectService, Action: "stop", Target: u})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in UnitsInput) (agent.Result, error) {
		return stopUnits(ctx, env, in.Units)
	},
})

// stopUnits stops and disables units, leaving alone those that aren't
// installed and those that are stopped and disabled already.
func stopUnits(ctx context.Context, env *agent.Env, names []string) (agent.Result, error) {
	units := env.System.Units
	var effects []system.Effect
	type todo struct {
		unit          string
		stop, disable bool
	}
	var work []todo
	for _, u := range names {
		st, err := units.Status(ctx, u)
		if errors.Is(err, system.ErrNotFound) {
			continue
		}
		if err != nil {
			return agent.Result{}, err
		}
		if st.LoadState == "not-found" {
			continue
		}
		t := todo{unit: u, stop: st.Active() || st.ActiveState == "activating", disable: st.UnitFileState == "enabled"}
		if t.stop || t.disable {
			work = append(work, t)
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "stop", Target: u, MemoryBytes: -st.MemoryBytes})
		}
	}
	if len(work) == 0 {
		return agent.Unchanged(), nil
	}
	if env.Check {
		return agent.Changed(effects...), nil
	}
	for _, t := range work {
		if t.stop {
			if err := units.Stop(ctx, t.unit); err != nil {
				return agent.Result{}, err
			}
		}
		if t.disable {
			if err := units.Disable(ctx, t.unit); err != nil {
				return agent.Result{}, err
			}
		}
	}
	return agent.Changed(effects...), nil
}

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
// database, sets its password when asked, and turns it on or off. Until
// Samba is installed there is nothing to do; the first share reached over
// SMB makes the accounts of every share user there is.
var EnsureSambaUser = agent.Register(agent.Def[SambaUserInput, agent.Result]{
	Name:    "shares.EnsureSambaUser",
	Summary: "Make a share user's Samba account",
	Description: "Adds the share user's Linux user to Samba's password database with its password, sets the password again " +
		"when asked, and disables or enables the account. Nothing happens when the account is already as asked, or Samba isn't installed.",
	Sensitive: true,
	Effects: func(in SambaUserInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "samba-account", Target: in.User}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SambaUserInput) (agent.Result, error) {
		installed, err := sambaInstalled(ctx, env)
		if err != nil || !installed {
			return agent.Unchanged(), err
		}
		return ensureSambaUser(ctx, env, in, false)
	},
})

func ensureSambaUser(ctx context.Context, env *agent.Env, in SambaUserInput, createOnly bool) (agent.Result, error) {
	acct, err := sambaAccount(ctx, env, in.User)
	if err != nil {
		return agent.Result{}, err
	}
	var runs [][]string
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
	case createOnly:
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
	stdin := []byte(in.Password + "\n" + in.Password + "\n")
	for _, argv := range runs {
		cmd := system.Command{Path: argv[0], Args: argv[1:]}
		if (argv[0] == pdbeditPath && argv[1] == "-a") || (argv[0] == smbpasswdPath && argv[1] == "-s") {
			cmd.Stdin = stdin
		}
		if out, err := env.System.Exec.Run(ctx, cmd); err != nil {
			if argv[1] == "-a" {
				// A share user's own plan may have made the account meanwhile.
				if again, lookErr := sambaAccount(ctx, env, in.User); lookErr == nil && again != nil {
					continue
				}
			}
			return agent.Result{}, fmt.Errorf("changing %s's Samba account: %s: %w", in.User, firstLine(out.Stderr), err)
		}
	}
	return agent.Changed(effect), nil
}

// SambaUsersInput are every share user's Samba account.
type SambaUsersInput struct {
	Users []SambaUserInput `json:"users" doc:"The share users, with their passwords"`
}

// Validate implements agent.Input.
func (in SambaUsersInput) Validate() error {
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

// EnsureSambaUsers makes the Samba accounts of share users who have none,
// as when Samba is installed for the first share reached over SMB after
// share users were made. It leaves existing accounts as they are; each
// share user's own plan keeps its password and state.
var EnsureSambaUsers = agent.Register(agent.Def[SambaUsersInput, agent.Result]{
	Name:    "shares.EnsureSambaUsers",
	Summary: "Make share users' missing Samba accounts",
	Description: "Adds every share user who has no account in Samba's password database yet, with their password and " +
		"turned off when the user is. Existing accounts are left as they are.",
	Sensitive: true,
	Effects: func(in SambaUsersInput) []system.Effect {
		var out []system.Effect
		for _, u := range in.Users {
			out = append(out, system.Effect{Type: system.EffectUser, Action: "samba-account", Target: u.User})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in SambaUsersInput) (agent.Result, error) {
		installed, err := sambaInstalled(ctx, env)
		if err != nil || !installed {
			return agent.Unchanged(), err
		}
		var effects []system.Effect
		for _, u := range in.Users {
			res, err := ensureSambaUser(ctx, env, u, true)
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
		installed, err := sambaInstalled(ctx, env)
		if err != nil || !installed {
			return agent.Unchanged(), err
		}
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

// GroupName names a share group's Linux group.
type GroupName struct {
	Group string `json:"group" doc:"The share group's Linux group, racksail-group- and its name"`
}

var linuxGroupPattern = lazyregexp.New(`^` + unixGroupPrefix + `[a-z][a-z0-9._-]{0,16}$`)

// Validate implements agent.Input.
func (in GroupName) Validate() error {
	if !linuxGroupPattern.MatchString(in.Group) {
		return fmt.Errorf("%q isn't a share group's Linux group: %w", in.Group, system.ErrInvalid)
	}
	return nil
}

// GroupInfo is what the server has of a share group.
type GroupInfo struct {
	Exists  bool     `json:"exists" doc:"Whether the group is there"`
	GID     int      `json:"gid,omitempty" doc:"Its group ID"`
	Members []string `json:"members,omitempty" doc:"Its members' Linux users"`
}

// LookupGroup describes a share group's Linux group.
var LookupGroup = agent.Register(agent.Def[GroupName, GroupInfo]{
	Name:     "shares.LookupGroup",
	Summary:  "Describe a share group's Linux group",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in GroupName) (GroupInfo, error) {
		g, err := env.System.Users.LookupGroup(ctx, in.Group)
		if errors.Is(err, system.ErrNotFound) {
			return GroupInfo{}, nil
		}
		if err != nil {
			return GroupInfo{}, err
		}
		return GroupInfo{Exists: true, GID: g.GID, Members: g.Members}, nil
	},
})

// RemoveConfig removes what the module wrote outside Racksail's own
// directories: Samba's username map and smb.conf once Samba is gone, the
// shares' exports, the NFS server's settings, and the service Avahi
// announced the shares with and the note that Racksail installed Avahi.
// Removing the module runs it after its software is uninstalled.
var RemoveConfig = agent.Register(agent.Def[agent.Empty, agent.Result]{
	Name:    "shares.RemoveConfig",
	Summary: "Remove the shares module's configuration",
	Description: "Removes Samba's username map, smb.conf when Samba isn't installed any more, every share's file in /etc/exports.d, " +
		"the NFS server's settings, the service Avahi announced the shares with and the note that Racksail installed Avahi. " +
		"Nothing happens when they are gone.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{
			{Type: system.EffectFile, Action: "delete", Target: sambaUserMap},
			{Type: system.EffectFile, Action: "delete", Target: exportsDir + "/racksail-*.exports"},
			{Type: system.EffectFile, Action: "delete", Target: nfsConfFile},
			{Type: system.EffectFile, Action: "delete", Target: avahiServiceFile},
			{Type: system.EffectFile, Action: "delete", Target: avahiClaim},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (agent.Result, error) {
		files := env.System.Files
		targets := []string{sambaUserMap, nfsConfFile, avahiServiceFile, avahiClaim}
		installed, err := sambaInstalled(ctx, env)
		if err != nil {
			return agent.Result{}, err
		}
		if !installed {
			targets = append(targets, sambaConfFile, sambaConfFile+".racksail-new")
		}
		avahi, err := env.System.Packages.Installed(ctx, "avahi-daemon")
		if err != nil {
			return agent.Result{}, err
		}
		if entries, err := files.ReadDir(ctx, exportsDir); err == nil {
			for _, e := range entries {
				name := path.Base(e.Path)
				if strings.HasPrefix(name, "racksail-") && strings.HasSuffix(name, ".exports") {
					targets = append(targets, path.Join(exportsDir, name))
				}
			}
		}
		var effects []system.Effect
		for _, t := range targets {
			if _, err := files.Stat(ctx, t); err != nil {
				continue
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: t})
			if !env.Check {
				if err := files.Remove(ctx, t); err != nil {
					return agent.Result{}, err
				}
			}
		}
		// The directories go too when nothing else is left in them and
		// their software is gone, which left them for the module's files.
		dirs := []string{nfsConfDir}
		if !installed {
			dirs = append(dirs, sambaDir)
		}
		if len(avahi) == 0 {
			dirs = append(dirs, avahiServices, path.Dir(avahiServices))
		}
		for _, dir := range dirs {
			if entries, err := files.ReadDir(ctx, dir); err == nil && len(entries) == 0 && !env.Check {
				_ = files.Remove(ctx, dir)
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effects...), nil
	},
})

// sambaAcct is what Samba's password database says about an account.
type sambaAcct struct{ disabled bool }

// sambaInstalled reports whether Samba is installed.
func sambaInstalled(ctx context.Context, env *agent.Env) (bool, error) {
	installed, err := env.System.Packages.Installed(ctx, "samba")
	if err != nil {
		return false, fmt.Errorf("asking whether Samba is installed: %w", err)
	}
	return len(installed) > 0, nil
}

// sambaAccount looks a user up in Samba's password database; nil when it
// has no account.
func sambaAccount(ctx context.Context, env *agent.Env, user string) (*sambaAcct, error) {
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

// ensureDir makes a directory of the system's configuration when it is
// missing, as before its package is installed.
func ensureDir(ctx context.Context, files system.Files, dir string) error {
	err := files.Mkdir(ctx, dir, 0o755, system.Owner{})
	if err != nil && !errors.Is(err, fs.ErrExist) && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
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
