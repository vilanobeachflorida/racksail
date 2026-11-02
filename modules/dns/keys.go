package dns

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Knot DNS writes the copies of zones' keys that backups carry, and reads
// those restores bring, only in a directory of its own storage: knotd runs
// as knot, which can't reach the directories backups are made in. The
// agent carries the copies between there and a backup, as root, through
// views that follow no link.
const keysDir = KnotStorage + "/racksail-keys"

// The directories of keysDir.
const (
	// keysWork holds the copy a backup or a restore is making.
	keysWork = "work"
	// keysHeld holds what knotd wrote of the signed zones' keys as DNS was
	// turned off, which backups take while Knot DNS is stopped: nothing
	// changes the keys until it starts again.
	keysHeld = "held"
	// keysPending holds the keys restores brought while Knot DNS was
	// stopped, which it loads once it runs again.
	keysPending = "pending"
)

// maxKeysBackup bounds what one zone's copy of keys may hold. Knot DNS
// writes a few kilobytes for a zone; anything near this isn't its backup.
const maxKeysBackup = 64 << 20

// keysPath is where a zone's copy of keys is in a directory of keysDir.
func keysPath(part, zone string) string { return path.Join(keysDir, part, zone) }

// keysMu keeps one copy of keys from being made, or loaded, over another.
var keysMu sync.Mutex

// knotOwned owns what Knot DNS writes and reads in its storage.
var knotOwned = system.Owner{User: knotUser, Group: knotUser}

// BackupInput names a zone and the directory its keys are written to or
// read from.
type BackupInput struct {
	Zone string `json:"zone" doc:"The zone's name" example:"example.com"`
	Dir  string `json:"dir" doc:"The directory the backup is in, under /var/lib/racksail, /srv/racksail or /mnt/racksail"`
}

// backupRoots are where zone backups may be written.
var backupRoots = []string{"/var/lib/racksail/", "/srv/racksail/", "/mnt/racksail/"}

// Validate implements agent.Input.
func (in BackupInput) Validate() error {
	if err := (ZoneInput{Zone: in.Zone}).Validate(); err != nil {
		return err
	}
	if !path.IsAbs(in.Dir) || path.Clean(in.Dir) != in.Dir || strings.ContainsRune(in.Dir, 0) {
		return fmt.Errorf("%q isn't a clean absolute path", in.Dir)
	}
	for _, r := range backupRoots {
		if strings.HasPrefix(in.Dir+"/", r) && in.Dir+"/" != r {
			return nil
		}
	}
	return fmt.Errorf("%s isn't somewhere backups are kept", in.Dir)
}

// knotBackupDir is the directory of one zone's keys in a backup.
func knotBackupDir(dir, zone string) (parent, backup string) {
	parent = path.Join(dir, "knot")
	return parent, path.Join(parent, zone)
}

// backupFiles is the view a zone's backup is reached through: the backup
// root that holds dir, below which no symbolic link is followed, so a link
// planted where a backup goes can't send what the agent does as root
// anywhere else. The directories on the way to the zone's keys can't be
// links either.
func backupFiles(ctx context.Context, env *agent.Env, in BackupInput) (system.Files, error) {
	root := ""
	for _, r := range backupRoots {
		if strings.HasPrefix(in.Dir+"/", r) {
			root = strings.TrimSuffix(r, "/")
		}
	}
	if root == "" {
		return nil, fmt.Errorf("%s isn't somewhere backups are kept: %w", in.Dir, system.ErrInvalid)
	}
	files := env.System.Files.Beneath(root)
	parent, backup := knotBackupDir(in.Dir, in.Zone)
	for _, p := range []string{in.Dir, parent, backup} {
		info, err := files.Stat(ctx, p)
		switch {
		case errors.Is(err, system.ErrNotFound):
			if p == in.Dir {
				return nil, fmt.Errorf("the backup directory %s: %w", in.Dir, fs.ErrNotExist)
			}
		case err != nil:
			return nil, err
		case info.IsSymlink():
			return nil, fmt.Errorf("%s is a symbolic link, which isn't followed here: %w", p, system.ErrInvalid)
		case !info.IsDir():
			return nil, fmt.Errorf("%s isn't a directory: %w", p, system.ErrInvalid)
		}
	}
	return files, nil
}

// knotStorage is Knot DNS's storage, below which no link is followed:
// knotd writes there as knot, so what it leaves is read and replaced as an
// account's files are.
func knotStorage(env *agent.Env) system.Files { return env.System.Files.Beneath(KnotStorage) }

// keysDirFor makes the directory of keysDir that dir is in, for Knot DNS.
func keysDirFor(ctx context.Context, knot system.Files, dir string) error {
	for _, p := range []string{keysDir, path.Dir(dir)} {
		info, err := knot.Stat(ctx, p)
		switch {
		case errors.Is(err, system.ErrNotFound):
			if err := knot.Mkdir(ctx, p, 0o700, knotOwned); err != nil && !errors.Is(err, system.ErrExists) {
				return err
			}
		case err != nil:
			return err
		case !info.IsDir() || info.IsSymlink():
			return fmt.Errorf("%s isn't a directory: %w", p, system.ErrInvalid)
		}
	}
	return nil
}

// removeKeys removes a copy of keys, if there is one.
func removeKeys(ctx context.Context, files system.Files, dir string) error {
	if err := files.RemoveAll(ctx, dir); err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	return nil
}

// knotBackup has knotd write a zone's keys and their timing into dir, a
// directory of its own storage, in place of what was there.
func knotBackup(ctx context.Context, env *agent.Env, knot system.Files, zone, dir string) error {
	if err := keysDirFor(ctx, knot, dir); err != nil {
		return err
	}
	if err := removeKeys(ctx, knot, dir); err != nil {
		return err
	}
	if out, err := runProgram(ctx, env, knotcPath, "-b", "zone-backup", zone, "+backupdir", dir,
		"+kaspdb", "+nozonefile", "+nojournal", "+notimers", "+nocatalog"); err != nil {
		return ErrKnotFailed.New("what", "back up the keys of "+zone, "reason", reason(out, err))
	}
	return nil
}

// knotRestore has knotd load a zone's keys from dir, a directory of its
// own storage. It reports whether knotd serves the zone at all.
func knotRestore(ctx context.Context, env *agent.Env, zone, dir string) (bool, error) {
	out, err := runProgram(ctx, env, knotcPath, "-b", "zone-restore", zone, "+backupdir", dir,
		"+kaspdb", "+nozonefile", "+nojournal", "+notimers", "+nocatalog")
	switch {
	case err == nil:
		return true, nil
	case noSuchZone(out, err):
		return false, nil
	}
	return false, ErrKnotFailed.New("what", "restore the keys of "+zone, "reason", reason(out, err))
}

// copyKeys copies a copy of keys, a directory of directories and regular
// files, from one view to another, where it must not be yet. Directories
// are made 0700 and files 0600, owned by owner. A link, a device or more
// than maxKeysBackup isn't what Knot DNS writes, so it stops the copy.
func copyKeys(ctx context.Context, from system.Files, src string, to system.Files, dst string, owner system.Owner) error {
	left := int64(maxKeysBackup)
	var walk func(src, dst string) error
	walk = func(src, dst string) error {
		info, err := from.Stat(ctx, src)
		if err != nil {
			return err
		}
		switch {
		case info.IsSymlink():
			return fmt.Errorf("%s is a symbolic link, which a copy of keys doesn't hold: %w", src, system.ErrInvalid)
		case info.IsDir():
			if err := to.Mkdir(ctx, dst, 0o700, owner); err != nil {
				return err
			}
			entries, err := from.ReadDir(ctx, src)
			if err != nil {
				return err
			}
			for _, e := range entries {
				name := path.Base(e.Path)
				if err := walk(path.Join(src, name), path.Join(dst, name)); err != nil {
					return err
				}
			}
			return nil
		case info.Mode.IsRegular():
			if left -= info.Size; left < 0 {
				return fmt.Errorf("%s holds more than a copy of keys does: %w", src, system.ErrTooLarge)
			}
			r, err := from.Open(ctx, src)
			if err != nil {
				return err
			}
			defer r.Close()
			return to.WriteFrom(ctx, dst, io.LimitReader(r, info.Size), 0o600, owner)
		}
		return fmt.Errorf("%s isn't a file or a directory: %w", src, system.ErrInvalid)
	}
	return walk(src, dst)
}

// BackupZone writes a zone's DNSSEC keys to a backup.
var BackupZone = agent.Register(agent.Def[BackupInput, agent.Result]{
	Name:    "dns.BackupZone",
	Summary: "Back up a zone's DNSSEC keys",
	Description: "Has Knot DNS write a zone's signing keys and their timing into its own storage, and copies them into a backup " +
		"directory, so a restore keeps the DS record the parent zone has. While Knot DNS is stopped, as DNS is while it is turned " +
		"off, the backup gets the copy it wrote as it stopped. The records themselves are settings, which the panel's own backup holds.",
	Effects: func(in BackupInput) []system.Effect {
		_, b := knotBackupDir(in.Dir, in.Zone)
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: b}}
	},
	Run: func(ctx context.Context, env *agent.Env, in BackupInput) (agent.Result, error) {
		parent, backup := knotBackupDir(in.Dir, in.Zone)
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: backup}
		if env.Check {
			return agent.Changed(effect), nil
		}
		dst, err := backupFiles(ctx, env, in)
		if err != nil {
			return agent.Result{}, err
		}
		keysMu.Lock()
		defer keysMu.Unlock()
		knot := knotStorage(env)
		from := keysPath(keysHeld, in.Zone)
		if unitActive(ctx, env, knotUnit) {
			work := keysPath(keysWork, in.Zone)
			defer func() { _ = removeKeys(context.WithoutCancel(ctx), knot, work) }()
			if err := knotBackup(ctx, env, knot, in.Zone, work); err != nil {
				return agent.Result{}, err
			}
			from = work
		} else if _, err := knot.Stat(ctx, from); err != nil {
			// Knot DNS stopped without handing its keys over, so only it
			// can say what they are now.
			return agent.Result{}, ErrKnotStopped.New("what", "back up the keys of "+in.Zone)
		}
		if _, err := dst.Stat(ctx, parent); errors.Is(err, system.ErrNotFound) {
			if err := dst.Mkdir(ctx, parent, 0o700, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
		}
		if err := removeKeys(ctx, dst, backup); err != nil {
			return agent.Result{}, err
		}
		if err := copyKeys(ctx, knot, from, dst, backup, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// RestoreZone loads a zone's DNSSEC keys back from a backup.
var RestoreZone = agent.Register(agent.Def[BackupInput, agent.Result]{
	Name:    "dns.RestoreZone",
	Summary: "Restore a zone's DNSSEC keys",
	Description: "Copies a zone's signing keys from a backup BackupZone wrote into Knot DNS's storage and has Knot DNS load them, so " +
		"the zone is signed with the keys its parent's DS record names. While Knot DNS is stopped, as DNS is while it is turned off, " +
		"it loads them once it starts again, and backups made until then have them.",
	Effects: func(in BackupInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "restore", Target: knotUnit, Detail: in.Zone}}
	},
	Run: func(ctx context.Context, env *agent.Env, in BackupInput) (agent.Result, error) {
		_, backup := knotBackupDir(in.Dir, in.Zone)
		effect := system.Effect{Type: system.EffectService, Action: "restore", Target: knotUnit, Detail: in.Zone}
		if env.Check {
			return agent.Changed(effect), nil
		}
		src, err := backupFiles(ctx, env, in)
		if err != nil {
			return agent.Result{}, err
		}
		if _, err := src.Stat(ctx, backup); err != nil {
			return agent.Result{}, fmt.Errorf("the backup has no keys of %s: %w", in.Zone, err)
		}
		keysMu.Lock()
		defer keysMu.Unlock()
		knot := knotStorage(env)
		if !unitActive(ctx, env, knotUnit) {
			// Both copies are whole before either takes the place of
			// what was there, so one cut short leaves things as they were.
			parts := []string{keysHeld, keysPending}
			staged := map[string]string{}
			for _, part := range parts {
				tmp := keysPath(keysWork, part+"-"+in.Zone)
				if err := keysDirFor(ctx, knot, tmp); err != nil {
					return agent.Result{}, err
				}
				if err := removeKeys(ctx, knot, tmp); err != nil {
					return agent.Result{}, err
				}
				defer func() { _ = removeKeys(context.WithoutCancel(ctx), knot, tmp) }()
				if err := copyKeys(ctx, src, backup, knot, tmp, knotOwned); err != nil {
					return agent.Result{}, err
				}
				staged[part] = tmp
			}
			for _, part := range parts {
				to := keysPath(part, in.Zone)
				if err := keysDirFor(ctx, knot, to); err != nil {
					return agent.Result{}, err
				}
				if err := removeKeys(ctx, knot, to); err != nil {
					return agent.Result{}, err
				}
				if err := knot.Rename(ctx, staged[part], to); err != nil {
					return agent.Result{}, err
				}
			}
			return agent.Changed(effect), nil
		}
		work := keysPath(keysWork, in.Zone)
		if err := keysDirFor(ctx, knot, work); err != nil {
			return agent.Result{}, err
		}
		if err := removeKeys(ctx, knot, work); err != nil {
			return agent.Result{}, err
		}
		defer func() { _ = removeKeys(context.WithoutCancel(ctx), knot, work) }()
		if err := copyKeys(ctx, src, backup, knot, work, knotOwned); err != nil {
			return agent.Result{}, err
		}
		served, err := knotRestore(ctx, env, in.Zone, work)
		if err != nil {
			return agent.Result{}, err
		}
		if !served {
			return agent.Result{}, ErrKnotFailed.New("what", "restore the keys of "+in.Zone, "reason", "it doesn't serve the zone")
		}
		// An earlier restore Knot DNS hasn't loaded yet, or what it held
		// while it was stopped, would put other keys back later.
		for _, part := range []string{keysPending, keysHeld} {
			if err := removeKeys(ctx, knot, keysPath(part, in.Zone)); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effect), nil
	},
})

// HoldKeysInput names the zones whose keys Knot DNS hands over as it stops.
type HoldKeysInput struct {
	Zones []string `json:"zones" maxItems:"100000" doc:"The signed zones the server serves"`
}

// Validate implements agent.Input.
func (in HoldKeysInput) Validate() error {
	for _, z := range in.Zones {
		if err := (ZoneInput{Zone: z}).Validate(); err != nil {
			return err
		}
	}
	return nil
}

// HoldZoneKeys has Knot DNS write the signed zones' keys into its storage
// before it is stopped, as DNS is turned off.
var HoldZoneKeys = agent.Register(agent.Def[HoldKeysInput, agent.Result]{
	Name:    "dns.HoldZoneKeys",
	Summary: "Keep the zones' DNSSEC keys for backups",
	Description: "Has Knot DNS write every signed zone's keys and their timing into its own storage before it stops, as when DNS is " +
		"turned off, so backups made while it is stopped have them. Nothing changes the keys until Knot DNS starts again.",
	Effects: func(in HoldKeysInput) []system.Effect {
		if len(in.Zones) == 0 {
			return nil
		}
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: path.Join(keysDir, keysHeld), Detail: fmt.Sprintf("the keys of %d zones", len(in.Zones))}}
	},
	Run: func(ctx context.Context, env *agent.Env, in HoldKeysInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: path.Join(keysDir, keysHeld), Detail: fmt.Sprintf("the keys of %d zones", len(in.Zones))}
		if len(in.Zones) == 0 || !unitActive(ctx, env, knotUnit) {
			// Stopped already, it handed over what it had when it stopped.
			return agent.Result{}, nil
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		keysMu.Lock()
		defer keysMu.Unlock()
		knot := knotStorage(env)
		// What was held before is of keys Knot DNS may have changed since.
		if err := removeKeys(ctx, knot, path.Join(keysDir, keysHeld)); err != nil {
			return agent.Result{}, err
		}
		var effects []system.Effect
		for _, z := range in.Zones {
			dir := keysPath(keysHeld, z)
			// A zone Knot DNS can't back up doesn't keep DNS from being
			// turned off; backups of it fail until it runs again, saying so.
			if err := knotBackup(ctx, env, knot, z, dir); err != nil {
				if env.Log != nil {
					env.Log.Warn("keeping a zone's keys for backups", "zone", z, "error", err)
				}
				// Whatever it wrote of them isn't a copy of its keys.
				if err := removeKeys(ctx, knot, dir); err != nil {
					return agent.Result{}, err
				}
				continue
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: dir})
		}
		return agent.Changed(effects...), nil
	},
})

// ReleaseZoneKeys has Knot DNS, running again, load the keys restores
// brought while it was stopped, and lets go of the copies it held, whose
// keys it may change from now on.
var ReleaseZoneKeys = agent.Register(agent.Def[agent.Empty, agent.Result]{
	Name:    "dns.ReleaseZoneKeys",
	Summary: "Load the DNSSEC keys restored while Knot DNS was stopped",
	Description: "Once Knot DNS runs again, as when DNS is turned on, has it load the zones' keys that restores brought while it was " +
		"stopped, and removes the copies of keys it wrote as it stopped, which no longer say what its keys are.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "restore", Target: knotUnit, Detail: "the keys restored while it was stopped"}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (agent.Result, error) {
		knot := knotStorage(env)
		if _, err := knot.Stat(ctx, keysDir); errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, nil
		} else if err != nil {
			return agent.Result{}, err
		}
		pending, err := knot.ReadDir(ctx, path.Join(keysDir, keysPending))
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		var effects []system.Effect
		for _, e := range pending {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restore", Target: knotUnit, Detail: path.Base(e.Path)})
		}
		held := path.Join(keysDir, keysHeld)
		if _, err := knot.Stat(ctx, held); err == nil {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: held})
		} else if !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if len(pending) > 0 && !unitActive(ctx, env, knotUnit) {
			return agent.Result{}, ErrKnotStopped.New("what", "load the keys restored while it was stopped")
		}
		keysMu.Lock()
		defer keysMu.Unlock()
		for _, e := range pending {
			zone := path.Base(e.Path)
			dir := keysPath(keysPending, zone)
			if (ZoneInput{Zone: zone}).Validate() == nil && e.IsDir() && !e.IsSymlink() {
				// A zone Knot DNS doesn't serve any more has nothing to
				// load them into.
				if _, err := knotRestore(ctx, env, zone, dir); err != nil {
					return agent.Result{}, err
				}
			}
			if err := removeKeys(ctx, knot, dir); err != nil {
				return agent.Result{}, err
			}
		}
		for _, part := range []string{keysPending, keysHeld} {
			if err := removeKeys(ctx, knot, path.Join(keysDir, part)); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effects...), nil
	},
})
