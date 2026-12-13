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
	// OlderThanDays keeps what was deleted since; zero empties the bin. It
	// is a number of days rather than a time, so a preview and its apply
	// plan the same step.
	OlderThanDays int `json:"olderThanDays,omitempty" minimum:"0" maximum:"3650" doc:"Remove only files deleted at least this many days ago; everything when 0"`
}

// Validate implements agent.Input.
func (in PurgeRecycleInput) Validate() error {
	if err := checkSharePath(in.Dir); err != nil {
		return err
	}
	if in.OlderThanDays < 0 || in.OlderThanDays > 3650 {
		return fmt.Errorf("keep files for 0 to 3650 days: %w", system.ErrInvalid)
	}
	return nil
}

// PurgeResult says what a purge removed, or in check mode would remove.
type PurgeResult struct {
	agent.Result
	Files int   `json:"files" doc:"How many files were removed"`
	Bytes int64 `json:"bytes" doc:"The space freed, in bytes"`
}

// PurgeRecycleBin removes files from a share's recycle bin. Samba moves a
// deleted file there with a rename and keeps its modification time, so
// it can come back as it was: the file's ctime, which the rename and
// Samba's touch set and nobody can set back, is when it was deleted.
// Links people made in the share are removed, never followed.
var PurgeRecycleBin = agent.Register(agent.Def[PurgeRecycleInput, PurgeResult]{
	Name:    "shares.PurgeRecycleBin",
	Summary: "Empty a share's recycle bin",
	Description: "Removes the files in a share's .recycle folder that were deleted at least some days ago, or all of them, and the " +
		"folders left empty. Nothing happens when there are none.",
	Effects: func(in PurgeRecycleInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: path.Join(in.Dir, recycleDir), Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PurgeRecycleInput) (PurgeResult, error) {
		var before time.Time
		if in.OlderThanDays > 0 {
			before = machineNow(ctx, env).Add(-time.Duration(in.OlderThanDays) * 24 * time.Hour)
		}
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
				if !before.IsZero() && !deletedAt(e).Before(before) {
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

// deletedAt is when a file in a recycle bin was deleted: when it last
// changed in any way, its move into the bin included. A file changed
// later than that, as when someone opened it from the bin and saved it,
// is kept as long from then.
func deletedAt(e system.FileInfo) time.Time {
	if e.ChangeTime.After(e.ModTime) {
		return e.ChangeTime
	}
	return e.ModTime
}

// machineNow is the time on the server, which names snapshots and says
// how long the recycle bin kept a file.
func machineNow(ctx context.Context, env *agent.Env) time.Time {
	if facts, err := env.System.Facts.Facts(ctx); err == nil && !facts.CollectedAt.IsZero() {
		return facts.CollectedAt.UTC()
	}
	return time.Now().UTC()
}
