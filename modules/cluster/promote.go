package cluster

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Promoting makes the standby panel's server the panel. Run as root there
// with sudo racksail agent promote, it has the agent, in that command's
// own process, stop the server's own panel, keep its database, secrets and
// key aside, restore the panel's database from the replica, put the
// panel's secrets and their key in place and start the panel. The steps
// that replace the panel's state are local operations: the panel that
// would ask for them is stopped by then, and no panel on the agent's
// socket may have its own database replaced.

// promoteStamp is how the names of what a promotion keeps aside end: when
// it began, such as 20261116T230000Z.
var promoteStamp = lazyregexp.New(`^[0-9]{8}T[0-9]{6}Z$`)

// PromoteStamp is the stamp of a promotion that begins at t.
func PromoteStamp(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

// InstalledLitestream is the release of Litestream on this server to
// restore the panel's database with: the one this release of Racksail
// installs, or else the newest one the panel installed when it shipped the
// replica, should the panel have run another release.
func InstalledLitestream(ctx context.Context, c agent.Client) (string, error) {
	dir := modules.RuntimeDir("litestream", "")
	var found []string
	if list, err := agent.ListDir.Call(ctx, c, agent.PathInput{Path: dir}, agent.CallOptions{}); err == nil {
		for _, e := range list.Entries {
			if v := path.Base(e.Path); e.IsDir() && litestreamVersionPattern.MatchString(v) {
				found = append(found, v)
			}
		}
	}
	slices.SortFunc(found, compareReleases)
	if i := slices.Index(found, litestreamRelease.Version); i >= 0 {
		found = append(slices.Delete(found, i, i+1), litestreamRelease.Version)
	}
	for i := len(found) - 1; i >= 0; i-- {
		if info, err := agent.StatPath.Call(ctx, c, agent.PathInput{Path: litestreamBinaryOf(found[i])}, agent.CallOptions{}); err == nil && info.Exists {
			return found[i], nil
		}
	}
	return "", fmt.Errorf("there is no Litestream in %s to restore with; the panel installs it there when it first ships the replica", dir)
}

// compareReleases orders releases such as 0.5.17 by their numbers.
func compareReleases(a, b string) int {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(x), len(y)) {
		n, _ := strconv.Atoi(x[i])
		m, _ := strconv.Atoi(y[i])
		if n != m {
			return n - m
		}
	}
	return len(x) - len(y)
}

// PanelStateInput names the standby's panel state directory and the
// promotion working on it.
type PanelStateInput struct {
	State string `json:"state" doc:"The panel's state directory, such as /var/lib/racksail"`
	Stamp string `json:"stamp,omitempty" doc:"When the promotion began, such as 20261116T230000Z, which the names of what it keeps aside end in"`
	// Version is the release of Litestream that restores the database.
	Version string `json:"version,omitempty" doc:"The installed release of Litestream that restores the panel's database"`
}

// Validate implements agent.Input.
func (in PanelStateInput) Validate() error {
	if !path.IsAbs(in.State) || path.Clean(in.State) != in.State || in.State == "/" {
		return fmt.Errorf("the panel's state directory %q must be an absolute, clean path", in.State)
	}
	if err := agent.CheckWrite(in.State); err != nil {
		return err
	}
	if in.Stamp != "" && !promoteStamp.MatchString(in.Stamp) {
		return fmt.Errorf("%q isn't when a promotion began, such as 20261116T230000Z", in.Stamp)
	}
	if in.Version != "" && !litestreamVersionPattern.MatchString(in.Version) {
		return fmt.Errorf("%q isn't a release of Litestream", in.Version)
	}
	return nil
}

func (in PanelStateInput) database() string { return path.Join(in.State, "state.db") }
func (in PanelStateInput) secrets() string  { return path.Join(in.State, "secrets") }

// panelFiles are what promoting replaces in the panel's state directory:
// its database with the files SQLite keeps beside it, its secrets and its
// key file.
func (in PanelStateInput) panelFiles() []string {
	db := in.database()
	return []string{db, db + "-wal", db + "-shm", in.secrets(), path.Join(in.State, "secrets.key")}
}

// aside is where a promotion keeps one of the panel's files: beside it,
// named for the promotion, with what SQLite keeps beside the database
// following the database's new name.
func (in PanelStateInput) aside(p string) string {
	tag := ".before-promote-" + in.Stamp
	db := in.database()
	for _, suffix := range []string{"-wal", "-shm"} {
		if p == db+suffix {
			return db + tag + suffix
		}
	}
	return p + tag
}

// PanelFilesResult lists what a step of promoting moved.
type PanelFilesResult struct {
	agent.Result
	Moved []string `json:"moved,omitempty" doc:"What was moved, where it was"`
}

// KeepPanelAside moves the server's own panel database, secrets and key
// file out of the way, renamed for the promotion, so that putting them
// back undoes it.
var KeepPanelAside = agent.Register(agent.Def[PanelStateInput, PanelFilesResult]{
	Name:    "cluster.KeepPanelAside",
	Summary: "Keep this server's own panel aside before promoting",
	Description: "Renames the panel's database, the files SQLite keeps beside it, its secrets and its key file in the given state directory, " +
		"adding .before-promote- and when the promotion began to their names. Only sudo racksail agent promote runs it, in the agent's own process.",
	Local: true,
	Effects: func(in PanelStateInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "rename", Target: in.database(), Detail: "kept aside for the promotion"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PanelStateInput) (PanelFilesResult, error) {
		if in.Stamp == "" {
			return PanelFilesResult{}, fmt.Errorf("say when the promotion began: %w", system.ErrInvalid)
		}
		files, err := agent.Beneath(env, in.State, false)
		if err != nil {
			return PanelFilesResult{}, err
		}
		var res PanelFilesResult
		for _, p := range in.panelFiles() {
			if _, err := files.Stat(ctx, p); errors.Is(err, system.ErrNotFound) {
				continue
			} else if err != nil {
				return res, err
			}
			if _, err := files.Stat(ctx, in.aside(p)); err == nil {
				return res, fmt.Errorf("%s is there already: %w", in.aside(p), system.ErrExists)
			}
			res.Moved = append(res.Moved, p)
		}
		if len(res.Moved) == 0 {
			res.Result = agent.Unchanged()
			return res, nil
		}
		var effects []system.Effect
		for _, p := range res.Moved {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "rename", Target: p, Detail: "to " + in.aside(p)})
		}
		res.Result = agent.Changed(effects...)
		if env.Check {
			return res, nil
		}
		for i, p := range res.Moved {
			if err := files.Rename(ctx, p, in.aside(p)); err != nil {
				// What was moved goes back, so that failing changes nothing.
				for _, q := range res.Moved[:i] {
					_ = files.Rename(context.WithoutCancel(ctx), in.aside(q), q)
				}
				return PanelFilesResult{}, err
			}
		}
		return res, nil
	},
})

// PutPanelBack removes what a promotion put in the panel's state
// directory and puts back what it kept aside. Once KeepPanelAside moved
// the server's own panel away, whatever is in its place came from the
// promotion; when the promotion kept nothing aside it changes nothing.
var PutPanelBack = agent.Register(agent.Def[PanelStateInput, PanelFilesResult]{
	Name:    "cluster.PutPanelBack",
	Summary: "Put this server's own panel back after a failed promotion",
	Description: "Removes the panel database, secrets and key file a promotion restored in the given state directory and renames back what " +
		"KeepPanelAside kept aside for it, changing nothing when it kept nothing aside. Only sudo racksail agent promote runs it, in the agent's " +
		"own process.",
	Local: true,
	Effects: func(in PanelStateInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "restore", Target: in.database(), Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PanelStateInput) (PanelFilesResult, error) {
		if in.Stamp == "" {
			return PanelFilesResult{}, fmt.Errorf("say when the promotion began: %w", system.ErrInvalid)
		}
		files, err := agent.Beneath(env, in.State, false)
		if err != nil {
			return PanelFilesResult{}, err
		}
		var res PanelFilesResult
		kept := slices.ContainsFunc(in.panelFiles(), func(p string) bool {
			_, err := files.Stat(ctx, in.aside(p))
			return err == nil
		})
		if !kept {
			res.Result = agent.Unchanged()
			return res, nil
		}
		var effects []system.Effect
		for _, p := range in.panelFiles() {
			_, errNow := files.Stat(ctx, p)
			_, errKept := files.Stat(ctx, in.aside(p))
			if errors.Is(errNow, system.ErrNotFound) && errors.Is(errKept, system.ErrNotFound) {
				continue
			}
			res.Moved = append(res.Moved, p)
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "restore", Target: p, Destructive: true})
			if env.Check {
				continue
			}
			if errNow == nil {
				if err := files.RemoveAll(ctx, p); err != nil {
					return res, err
				}
			}
			if errKept == nil {
				if err := files.Rename(ctx, in.aside(p), p); err != nil {
					return res, err
				}
			}
		}
		if len(effects) == 0 {
			res.Result = agent.Unchanged()
			return res, nil
		}
		res.Result = agent.Changed(effects...)
		return res, nil
	},
})

// restoreTimeout bounds restoring the panel's database from the replica,
// which takes as long as the database is big.
const restoreTimeout = time.Hour

// RestorePanelDatabase restores the panel's database from the replica
// shipped to this server, with Litestream, and gives it to the panel's
// user, who owns the state directory.
var RestorePanelDatabase = agent.Register(agent.Def[PanelStateInput, agent.Result]{
	Name:    "cluster.RestorePanelDatabase",
	Summary: "Restore the panel's database from the standby panel's replica",
	Description: "Runs the given installed release of Litestream's restore of the replica in " + ReplicaDir + " into the panel's database in the " +
		"given state directory, which must not be there, and gives the database to the owner of that directory. Only sudo racksail agent promote " +
		"runs it, in the agent's own process.",
	Local: true,
	Effects: func(in PanelStateInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "restore", Target: in.database(), Source: ReplicaDir}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PanelStateInput) (agent.Result, error) {
		if in.Version == "" {
			return agent.Result{}, fmt.Errorf("name the release of Litestream that restores the database: %w", system.ErrInvalid)
		}
		effect := system.Effect{Type: system.EffectFile, Action: "restore", Target: in.database(), Source: ReplicaDir}
		bin := litestreamBinaryOf(in.Version)
		if _, err := env.System.Files.Stat(ctx, bin); err != nil {
			return agent.Result{}, fmt.Errorf("there is no Litestream at %s to restore with: %w", bin, err)
		}
		files, err := agent.Beneath(env, in.State, false)
		if err != nil {
			return agent.Result{}, err
		}
		dir, err := files.Stat(ctx, in.State)
		if err != nil {
			return agent.Result{}, err
		}
		if _, err := files.Stat(ctx, in.database()); err == nil {
			return agent.Result{}, fmt.Errorf("%s is there; keep the panel's own aside first: %w", in.database(), system.ErrExists)
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		cmd := system.Command{Path: bin, Args: []string{"restore", "-o", in.database(), "file://" + ReplicaDir}, Timeout: restoreTimeout}
		if _, err := env.System.Exec.Run(ctx, cmd); err != nil {
			return agent.Result{}, fmt.Errorf("restoring the panel's database: %w", err)
		}
		if err := files.Chown(ctx, in.database(), system.Owner{User: dir.Owner, Group: dir.Group}); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// PlacePanelSecrets copies the panel's secrets shipped to this server to
// where the panel keeps its own, readable by the owner of the state
// directory, the panel's user, alone.
var PlacePanelSecrets = agent.Register(agent.Def[PanelStateInput, agent.Result]{
	Name:    "cluster.PlacePanelSecrets",
	Summary: "Put the panel's shipped secrets in place",
	Description: "Copies the directories and files of the panel's secrets shipped to " + SecretsDir + " into the secrets directory of the given state " +
		"directory, which must not be there, owned by that directory's owner and readable by it alone. Only sudo racksail agent promote runs it, " +
		"in the agent's own process.",
	Local: true,
	Effects: func(in PanelStateInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.secrets(), Source: SecretsDir}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PanelStateInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.secrets(), Source: SecretsDir}
		src, err := agent.Beneath(env, SecretsDir, true)
		if err != nil {
			return agent.Result{}, err
		}
		if info, err := src.Stat(ctx, SecretsDir); err != nil || !info.IsDir() {
			return agent.Result{}, fmt.Errorf("the panel's secrets never reached %s: %w", SecretsDir, system.ErrNotFound)
		}
		dst, err := agent.Beneath(env, in.State, false)
		if err != nil {
			return agent.Result{}, err
		}
		dir, err := dst.Stat(ctx, in.State)
		if err != nil {
			return agent.Result{}, err
		}
		if _, err := dst.Stat(ctx, in.secrets()); err == nil {
			return agent.Result{}, fmt.Errorf("%s is there; keep the panel's own aside first: %w", in.secrets(), system.ErrExists)
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		owner := system.Owner{User: dir.Owner, Group: dir.Group}
		var copyDir func(from, to string) error
		copyDir = func(from, to string) error {
			if err := dst.Mkdir(ctx, to, 0o700, owner); err != nil {
				return err
			}
			entries, err := src.ReadDir(ctx, from)
			if err != nil {
				return err
			}
			for _, e := range entries {
				name := path.Base(e.Path)
				switch {
				case e.IsDir():
					if err := copyDir(path.Join(from, name), path.Join(to, name)); err != nil {
						return err
					}
				case e.Mode.Type() == 0:
					data, err := src.ReadFile(ctx, path.Join(from, name), 1<<20)
					if err != nil {
						return err
					}
					if err := dst.WriteFile(ctx, path.Join(to, name), data, fs.FileMode(0o600), owner); err != nil {
						return err
					}
				}
				// The panel writes only directories and files there.
			}
			return nil
		}
		if err := copyDir(SecretsDir, in.secrets()); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})
