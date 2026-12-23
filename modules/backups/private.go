package backups

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A restore brings its data back into the backups' staging, which the
// panel's file operations reach, so what is there may have been put there
// by the panel rather than by the restore. That is fine for the server's
// data at large, which the panel may write anyway, but not for the private
// directories (agent.KeepPrivate), such as the VPN's keys: a restore put
// back in place restores those a second time into the agent's own state,
// where no operation reaches by path, and PlaceFiles puts them back from
// there alone, with the owners and modes the backup holds.

// restoredDir holds what restores keep aside of the private directories,
// each restore's in a directory named as its target is below the staging.
var restoredDir = path.Join(system.AgentStateDir, "backups-restored")

// keptAside is where a restore into target keeps what it restores of the
// private directories, each at the path it had.
func keptAside(target string) string {
	return path.Join(restoredDir, strings.TrimPrefix(target, StagingDir+"/"))
}

// restoredFrom returns the target of the restore a placement puts back
// from, when from is to as that restore brought it back into the staging.
func restoredFrom(from, to string) (string, bool) {
	rest, ok := strings.CutPrefix(from, StagingDir+"/")
	if !ok {
		return "", false
	}
	rel, ok := strings.CutSuffix(rest, to)
	if !ok || rel == "" || strings.HasSuffix(rel, "/") || path.Clean(rel) != rel {
		return "", false
	}
	return StagingDir + "/" + rel, true
}

// keepPrivateAside restores what a restore holds of the private
// directories again, into the restore's directory in the agent's own
// state, replacing what an earlier run of it kept there. options are those
// the restore itself ran restic with.
func keepPrivateAside(ctx context.Context, env *agent.Env, in RestoreInput, options ...string) error {
	includes := in.Include
	if len(includes) == 0 {
		includes = []string{"/"}
	}
	var parts []string
	for _, p := range includes {
		parts = append(parts, agent.PrivateParts(p)...)
	}
	parts = dedupe(parts)
	aside := keptAside(in.Target)
	files := env.System.Files.Beneath(system.AgentStateDir)
	if err := files.RemoveAll(ctx, aside); err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	if len(parts) == 0 {
		return nil
	}
	if err := env.System.Files.Beneath(path.Dir(system.AgentStateDir)).Mkdir(ctx, system.AgentStateDir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	if err := ensureDir(ctx, files, aside, 0o700); err != nil {
		return err
	}
	in.Include, in.Target = parts, aside
	_, err := runRestic(ctx, env, in.run("", options...))
	return err
}

// placePrivate puts the private part p of a placement back from what the
// restore kept aside: a file or a whole directory, with the owners and
// modes the backup holds. Something the staging holds there that the
// restore didn't keep aside isn't the backup's, and is refused.
func placePrivate(ctx context.Context, env *agent.Env, staging brought, dest system.Files, in PlaceInput, p string, res *PlaceResult) error {
	target, ok := restoredFrom(in.From, in.To)
	if !ok {
		return fmt.Errorf("%s is put back from a restore of its own: %w", p, system.ErrInvalid)
	}
	aside := keptAside(target)
	src := aside + p
	var info system.FileInfo
	kept, err := broughtIn(ctx, env.System.Files.Beneath(system.AgentStateDir), aside)
	if err == nil {
		defer kept.close()
		info, err = kept.stat(src)
	}
	if errors.Is(err, system.ErrNotFound) {
		if _, err := staging.stat(in.From + strings.TrimPrefix(p, in.To)); err == nil {
			return fmt.Errorf("%s wasn't brought back by the restore itself, so it isn't put back: %w", p, system.ErrInvalid)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if err := ensurePrivateDir(ctx, dest, kept, path.Dir(p)); err != nil {
		return err
	}
	switch {
	case info.IsDir():
		mode, owner := dirOf(p, info, system.Owner{})
		err := dest.Mkdir(ctx, p, mode, owner)
		if err != nil && !errors.Is(err, system.ErrExists) {
			return err
		}
		made := err == nil
		to, err := dest.OpenTree(ctx, p)
		if err != nil {
			return err
		}
		defer to.Close()
		plan := copyPlan{to: p, replace: in.Replace}
		name := strings.TrimPrefix(p, "/")
		if _, err := copyTree(ctx, kept.tree, name, to, ".", !made, plan, res); err != nil || !made && !in.Replace {
			return err
		}
		return plan.dirAs(kept.tree, name, to, ".", info, made)
	case info.Mode.IsRegular():
		to, err := dest.OpenTree(ctx, path.Dir(p))
		if err != nil {
			return err
		}
		defer to.Close()
		return copyPlan{to: path.Dir(p), replace: in.Replace}.file(kept.tree, strings.TrimPrefix(p, "/"), to, path.Base(p), info, res)
	default:
		res.Skipped++
	}
	return nil
}

// ensurePrivateDir makes dir and what is missing above it for root, but for
// the private directories among them, which get the owner and mode the
// backup holds, or root's alone when it holds none.
func ensurePrivateDir(ctx context.Context, dest system.Files, kept brought, dir string) error {
	if info, err := dest.Stat(ctx, dir); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s isn't a directory: %w", dir, system.ErrExists)
		}
		return nil
	} else if !errors.Is(err, system.ErrNotFound) {
		return err
	}
	if parent := path.Dir(dir); parent != dir {
		if err := ensurePrivateDir(ctx, dest, kept, parent); err != nil {
			return err
		}
	}
	perm, owner := fs.FileMode(0o755), system.Owner{}
	if agent.IsPrivate(dir) {
		perm = 0o700
		if info, err := kept.stat(kept.dir + dir); err == nil && info.IsDir() {
			perm, owner = info.Perm(), ownerOf(info, system.Owner{})
		}
	}
	if err := dest.Mkdir(ctx, dir, perm, owner); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// RestoredInput names a restore by where it brought its data back to.
type RestoredInput struct {
	Target string `json:"target" doc:"Where the restore brought its data back to, in the backups' staging"`
}

// Validate implements agent.Input.
func (in RestoredInput) Validate() error {
	if err := checkPlainPath(in.Target); err != nil {
		return err
	}
	if !strings.HasPrefix(in.Target, StagingDir+"/") {
		return fmt.Errorf("restores go into %s", StagingDir)
	}
	return nil
}

// ForgetRestored removes what a restore brought back to anywhere but its
// staging, once the restore is over, as the module removes that.
var ForgetRestored = agent.Register(agent.Def[RestoredInput, agent.Result]{
	Name:    "backups.ForgetRestored",
	Summary: "Remove what a restore brought back outside its staging",
	Description: "Removes what a restore put back in place kept aside of the private directories, in the agent's own state, and what it brought back to the disks its data goes to, " +
		"once the restore is over. Nothing is put back from there afterwards.",
	Effects: func(in RestoredInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: keptAside(in.Target)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in RestoredInput) (agent.Result, error) {
		var effects []system.Effect
		gone := func(p string) {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: p})
		}
		mounts, err := env.System.Mounts.List(ctx)
		if err != nil {
			return agent.Result{}, err
		}
		name := path.Base(in.Target)
		for _, dir := range besides(mounts) {
			was, err := removeBeside(ctx, env, dir, name)
			if err != nil {
				return agent.Result{}, err
			}
			if was {
				gone(dir + "/" + name)
			}
		}
		files := env.System.Files.Beneath(system.AgentStateDir)
		aside := keptAside(in.Target)
		if _, err := files.Stat(ctx, aside); err == nil {
			if !env.Check {
				if err := files.RemoveAll(ctx, aside); err != nil && !errors.Is(err, system.ErrNotFound) {
					return agent.Result{}, err
				}
			}
			gone(aside)
		} else if !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		if len(effects) == 0 {
			return agent.Result{}, nil
		}
		return agent.Changed(effects...), nil
	},
})
