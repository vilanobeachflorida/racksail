package shares

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// PurgeRecycleInput says what to remove from a share's recycle bin.
type PurgeRecycleInput struct {
	// Dir is the share's data directory, whose .recycle folder is the bin.
	Dir string `json:"dir" doc:"The share's data directory"`
	// Before keeps what was deleted since; the zero time empties the bin.
	Before time.Time `json:"before,omitzero" doc:"Remove only files deleted before this time; everything when left out"`
}

// Validate implements agent.Input.
func (in PurgeRecycleInput) Validate() error {
	if in.Dir == "" || path.Clean(in.Dir) != in.Dir || !strings.HasPrefix(in.Dir, system.DataDisksDir+"/") {
		return fmt.Errorf("%q isn't a share's directory under %s: %w", in.Dir, system.DataDisksDir, system.ErrInvalid)
	}
	return nil
}

// PurgeResult says what a purge removed, or in check mode would remove.
type PurgeResult struct {
	agent.Result
	Files int   `json:"files" doc:"How many files were removed"`
	Bytes int64 `json:"bytes" doc:"The space freed, in bytes"`
}

// PurgeRecycleBin removes files from a share's recycle bin. Samba touches
// what it moves there, so a file's modification time is when it was
// deleted. Links people made in the share are removed, never followed.
var PurgeRecycleBin = agent.Register(agent.Def[PurgeRecycleInput, PurgeResult]{
	Name:    "shares.PurgeRecycleBin",
	Summary: "Empty a share's recycle bin",
	Description: "Removes the files in a share's .recycle folder that were deleted before a time, or all of them, and the " +
		"folders left empty. Nothing happens when there are none.",
	Effects: func(in PurgeRecycleInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: path.Join(in.Dir, recycleDir), Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PurgeRecycleInput) (PurgeResult, error) {
		files := env.System.Files.Beneath(in.Dir)
		bin := path.Join(in.Dir, recycleDir)
		var res PurgeResult
		var walk func(dir string) (empty bool, err error)
		walk = func(dir string) (bool, error) {
			entries, err := files.ReadDir(ctx, dir)
			if err != nil {
				return false, err
			}
			kept := 0
			for _, e := range entries {
				p := e.Path
				if !strings.HasPrefix(p, "/") {
					p = path.Join(dir, path.Base(e.Path))
				}
				if e.Mode.IsDir() {
					empty, err := walk(p)
					if err != nil {
						return false, err
					}
					if !empty {
						kept++
						continue
					}
					if !env.Check {
						if err := files.Remove(ctx, p); err != nil {
							return false, err
						}
					}
					continue
				}
				if !in.Before.IsZero() && !e.ModTime.Before(in.Before) {
					kept++
					continue
				}
				res.Files++
				if e.Mode.IsRegular() {
					res.Bytes += e.Size
				}
				if !env.Check {
					if err := files.Remove(ctx, p); err != nil {
						return false, err
					}
				}
			}
			return kept == 0, nil
		}
		if _, err := walk(bin); err != nil {
			if errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
				return res, nil
			}
			return PurgeResult{}, err
		}
		if res.Files > 0 {
			res.Result = agent.Changed(system.Effect{Type: system.EffectFile, Action: "delete", Target: bin,
				Detail: fmt.Sprintf("%d files", res.Files), Destructive: true})
		}
		return res, nil
	},
})
