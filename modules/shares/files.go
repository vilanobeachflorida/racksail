package shares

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

// Everything in a share belongs to the shares' group, which is how Samba's
// users, NFS clients and the WebDAV server all reach it. Files that come
// from elsewhere, such as a restore, a migration or a share kept while the
// module was removed, belong to group IDs that mean nothing here any more,
// so the share's plan hands them to the group once.

// shareMode is the mode a share's file gets: its owner's and group's bits,
// readable and writable by both, and nothing for anyone else.
func shareMode(info system.FileInfo) fs.FileMode {
	if info.IsDir() {
		return (info.Perm() & 0o770) | 0o770
	}
	return (info.Perm() & 0o770) | 0o660
}

// AdoptResult says what adopting a share's files changed.
type AdoptResult struct {
	agent.Result
	Files int `json:"files" doc:"How many files and folders were given to the shares' group"`
}

// AdoptShareFiles gives a share's files to the shares' group when its
// directory doesn't belong to the group: files whose user is gone go to
// root, and every file gets the group's read and write bits and loses
// everyone else's. A share whose directory is the group's is left as it
// is, so the plan that runs it costs a look at one directory.
var AdoptShareFiles = agent.Register(agent.Def[SharePathInput, AdoptResult]{
	Name:    "shares.AdoptShareFiles",
	Summary: "Give a share's files to the shares' group",
	Description: "When a share's directory doesn't belong to the group every share's files do, as after a restore, a migration " +
		"or a share kept while the module was removed, gives every file and folder in it to that group, readable and writable " +
		"by it and nobody else, never following a link. Nothing happens when the directory belongs to the group already, or isn't there.",
	Effects: func(in SharePathInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "chown", Target: in.Path, Detail: "to " + sharesGroup}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SharePathInput) (AdoptResult, error) {
		if err := noLinks(ctx, env, in.Path); err != nil {
			return AdoptResult{}, err
		}
		files := env.System.Files.Beneath(in.Path)
		root, err := files.Stat(ctx, in.Path)
		if errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return AdoptResult{Result: agent.Unchanged()}, nil
		}
		if err != nil {
			return AdoptResult{}, err
		}
		if root.Group == sharesGroup {
			return AdoptResult{Result: agent.Unchanged()}, nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "chown", Target: in.Path, Detail: "to " + sharesGroup}
		if env.Check {
			return AdoptResult{Result: agent.Changed(effect)}, nil
		}
		if _, err := env.System.Users.LookupGroup(ctx, sharesGroup); err != nil {
			return AdoptResult{}, fmt.Errorf("the group %s that shares' files belong to: %w", sharesGroup, err)
		}
		var res AdoptResult
		adopt := func(p string, info system.FileInfo) error {
			owner := system.Owner{User: info.Owner, Group: sharesGroup}
			if _, err := env.System.Users.LookupUser(ctx, info.Owner); info.Owner == "" || err != nil {
				owner.User = "root"
			}
			if err := files.Chown(ctx, p, owner); err != nil {
				return err
			}
			res.Files++
			return files.Chmod(ctx, p, shareMode(info))
		}
		var walk func(dir string, info system.FileInfo) error
		walk = func(dir string, info system.FileInfo) error {
			if err := adopt(dir, info); err != nil {
				return err
			}
			entries, err := files.ReadDir(ctx, dir)
			if err != nil {
				return err
			}
			for _, e := range entries {
				p := e.Path
				if !strings.HasPrefix(p, "/") {
					p = path.Join(dir, path.Base(e.Path))
				}
				switch {
				case e.IsSymlink():
					// A link stays as it is; it leads nowhere the share's
					// clients may follow.
				case e.IsDir():
					if err := walk(p, e); err != nil {
						return err
					}
				default:
					if err := adopt(p, e); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if err := walk(in.Path, root); err != nil {
			return AdoptResult{}, err
		}
		effect.Detail = fmt.Sprintf("%d files to %s", res.Files, sharesGroup)
		res.Result = agent.Changed(effect)
		return res, nil
	},
})
