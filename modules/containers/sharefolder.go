package containers

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// maxShareFolder bounds the path of a folder in a share.
const maxShareFolder = 512

// checkShareFolder refuses what isn't a clean path to something in a
// share.
func checkShareFolder(p string) error {
	clean, err := capabilities.CleanRelativePath(p)
	if err != nil {
		return err
	}
	if clean == "" || clean != p || len(p) > maxShareFolder || strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return fmt.Errorf("%q isn't the path of a folder in a share: %w", p, system.ErrInvalid)
	}
	return nil
}

// ShareFolderInput is a folder of a file share an app mounts.
type ShareFolderInput struct {
	Share  string `json:"share" doc:"The share's directory"`
	Folder string `json:"folder" doc:"The folder, as a path in the share"`
}

// Validate implements agent.Input.
func (in ShareFolderInput) Validate() error {
	if !path.IsAbs(in.Share) || path.Clean(in.Share) != in.Share {
		return fmt.Errorf("%q isn't a share's directory", in.Share)
	}
	// Only the server's own apps mount shares.
	if err := allowedSource(system.EngineRef{Runtime: system.RuntimeDocker}, system.ContainerMount{Type: "bind", Source: in.Share}); err != nil {
		return err
	}
	return checkShareFolder(in.Folder)
}

// MakeShareFolder makes the folder of a share an app mounts when it isn't
// there, as an engine makes no container that mounts what isn't.
var MakeShareFolder = agent.Register(agent.Def[ShareFolderInput, agent.Result]{
	Name:        "containers.MakeShareFolder",
	Summary:     "Make a folder in a share",
	Description: "Makes the folder of a file share that an app mounts, unless it is there. The folder, and those on the way to it, get the owner and the permissions of the one they are in, so whoever uses the share uses them too.",
	Effects: func(in ShareFolderInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "mkdir", Target: path.Join(in.Share, in.Folder)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ShareFolderInput) (agent.Result, error) {
		files := env.System.Files.Beneath(in.Share)
		parent, err := files.Stat(ctx, in.Share)
		if err != nil {
			return agent.Result{}, err
		}
		var made []system.Effect
		dir := in.Share
		names := strings.Split(in.Folder, "/")
		for i, name := range names {
			dir = path.Join(dir, name)
			info, err := files.Stat(ctx, dir)
			switch {
			case err == nil && info.IsSymlink():
				return agent.Result{}, fmt.Errorf("%s is a symbolic link, which containers don't mount: %w", dir, system.ErrInvalid)
			case err == nil && !info.IsDir() && i < len(names)-1:
				return agent.Result{}, fmt.Errorf("%s isn't a folder: %w", dir, system.ErrInvalid)
			case err == nil:
				parent = info
				continue
			case !errors.Is(err, system.ErrNotFound):
				return agent.Result{}, err
			}
			made = append(made, system.Effect{Type: system.EffectFile, Action: "mkdir", Target: dir})
			if env.Check {
				continue
			}
			if err := mkdirLike(ctx, files, dir, parent); err != nil {
				return agent.Result{}, err
			}
		}
		if len(made) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(made...), nil
	},
})

// mkdirLike makes a directory with the owner and the permissions of the
// one it is in. Its owner may have no name here, as one on disks that came
// from another server.
func mkdirLike(ctx context.Context, files system.Files, dir string, parent system.FileInfo) error {
	if err := files.Mkdir(ctx, dir, 0o700, system.Owner{}); err != nil {
		return err
	}
	tree, err := files.OpenTree(ctx, path.Dir(dir))
	if err != nil {
		return err
	}
	defer tree.Close()
	owners, ok := tree.(system.TreeOwners)
	if !ok {
		return fmt.Errorf("setting the owner of %s isn't possible on this server", dir)
	}
	if err := owners.SetOwnerIDs(path.Base(dir), parent.UID, parent.GID); err != nil {
		return err
	}
	return files.Chmod(ctx, dir, parent.Mode&(fs.ModePerm|fs.ModeSetgid|fs.ModeSticky))
}
