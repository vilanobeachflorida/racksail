package ai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/vendorkey"
)

func init() {
	// Programs keep their people's sign-ins with their vendors there: no
	// operation reaches it by path, whatever roots modules add, and only
	// those here make and remove the homes in it.
	agent.KeepPrivate(system.ProgramHomesDir)
}

// ProgramInput names a program assistant terminals run.
type ProgramInput struct {
	Program string `json:"program" enum:"claude-code" doc:"The program"`
}

// Validate implements agent.Input.
func (in ProgramInput) Validate() error {
	if _, ok := terminalPrograms[in.Program]; !ok {
		return fmt.Errorf("%q isn't a program assistant terminals run", in.Program)
	}
	return nil
}

// EnsureProgramRepository adds the package repository a program comes
// from, signed by its vendor's key, which is fetched from where the vendor
// publishes it and taken only when its fingerprint is the one pinned in the
// binary. A key that has expired since is fetched again, as its vendor
// publishes it with a later date.
var EnsureProgramRepository = agent.Register(agent.Def[ProgramInput, agent.Result]{
	Name:    "ai.EnsureProgramRepository",
	Summary: "Add a program vendor's package repository",
	Description: "Adds the package repository the vendor of an assistant terminal's program publishes, pinned so it can only provide that program, " +
		"and signed by the vendor's key, which is downloaded from the vendor's own site and taken only when its fingerprint is the one Racksail pins.",
	Effects: func(in ProgramInput) []system.Effect {
		return []system.Effect{sourceEffect(terminalPrograms[in.Program])}
	},
	Run: func(ctx context.Context, env *agent.Env, in ProgramInput) (agent.Result, error) {
		p := terminalPrograms[in.Program]
		key, err := p.Key.Kept(ctx, env, p.Source.KeyPath())
		switch {
		case err == nil && !p.Key.Expired(key, time.Now()):
			there, err := sourceThere(ctx, env.System.Files, p.signed(key))
			if err != nil {
				return agent.Result{}, err
			}
			if there {
				return agent.Unchanged(), nil
			}
		case err != nil && !missing(err) && !errors.Is(err, vendorkey.ErrUnpinned):
			return agent.Result{}, err
		default:
			key = nil
		}
		effect := sourceEffect(p)
		if env.Check {
			return agent.Changed(effect), nil
		}
		if key == nil {
			if key, err = p.Key.Fetch(ctx, env); err != nil {
				var found *vendorkey.UnpinnedError
				if errors.As(err, &found) {
					return agent.Result{}, ErrVendorKey.New("key", found.From, "vendor", p.Vendor, "fingerprint", found.Fingerprint)
				}
				return agent.Result{}, err
			}
		}
		if err := env.System.Packages.AddSource(ctx, p.signed(key)); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), env.System.Packages.UpdateIndex(ctx)
	},
})

func sourceEffect(p terminalProgram) system.Effect {
	return system.Effect{Type: system.EffectPackage, Action: "add-source", Target: p.Source.Name, Source: p.Source.URIs[0]}
}

// sourceThere reports whether a source is on the server as it should be.
func sourceThere(ctx context.Context, files system.Files, s system.AptSource) (bool, error) {
	want, err := s.Render()
	if err != nil {
		return false, err
	}
	for _, f := range []struct {
		path string
		data []byte
	}{{want.SourcesPath, want.Sources}, {want.KeyPath, want.Key}, {want.PrefsPath, want.Prefs}} {
		have, err := files.ReadFile(ctx, f.path, 1<<20)
		if missing(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !bytes.Equal(have, f.data) {
			return false, nil
		}
	}
	return true, nil
}

// TerminalHome names the directory of an assistant terminal by its system
// user.
type TerminalHome struct {
	User string `json:"user" doc:"The system user the terminal's program runs as"`
}

// Validate implements agent.Input.
func (in TerminalHome) Validate() error {
	if !system.ValidProgramUser(in.User) {
		return fmt.Errorf("%q isn't the user of an assistant terminal: %w", in.User, system.ErrInvalid)
	}
	return nil
}

// EnsureTerminalHome makes the directory an assistant terminal's program
// keeps everything in, which nobody but its system user may enter.
var EnsureTerminalHome = agent.Register(agent.Def[TerminalHome, agent.Result]{
	Name:    "ai.EnsureTerminalHome",
	Summary: "Make an assistant terminal's directory",
	Description: "Makes the directory in which the program of an assistant terminal keeps what it needs, its person's sign-in with its vendor included, " +
		"for its system user alone. The agent's file operations neither read it nor write to it, and backups leave it out. One that is there " +
		"already keeps what it holds, which goes to the user when it belonged to another, as after installing the server again.",
	Effects: func(in TerminalHome) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "mkdir", Target: system.ProgramHome(in.User)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in TerminalHome) (agent.Result, error) {
		files := env.System.Files.Beneath(path.Dir(system.ProgramHomesDir))
		home, owner := system.ProgramHome(in.User), system.Owner{User: in.User, Group: in.User}
		info, err := files.Stat(ctx, home)
		there := err == nil
		if err != nil && !missing(err) {
			return agent.Result{}, err
		}
		if there && !info.IsDir() {
			return agent.Result{}, fmt.Errorf("%s exists and isn't a directory: %w", home, system.ErrExists)
		}
		theirs := there && info.Owner == in.User && info.Group == in.User
		if theirs && info.Perm() == 0o700 {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "mkdir", Target: home}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if !there {
			if err := makeHomesDir(ctx, env, files); err != nil {
				return agent.Result{}, err
			}
			return agent.Changed(effect), files.Mkdir(ctx, home, 0o700, owner)
		}
		// Closed to everyone else before it changes hands.
		if err := files.Chmod(ctx, home, 0o700); err != nil {
			return agent.Result{}, err
		}
		if !theirs {
			if err := giveTree(ctx, files, home, owner); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effect), nil
	},
})

// giveTree gives a directory and everything in it to owner, leaving links
// alone. The directory itself goes last, so one whose owner is right was
// given away whole.
func giveTree(ctx context.Context, files system.Files, dir string, owner system.Owner) error {
	entries, err := files.ReadDir(ctx, dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		switch {
		case e.IsSymlink():
		case e.IsDir():
			err = giveTree(ctx, files, e.Path, owner)
		default:
			err = files.Chown(ctx, e.Path, owner)
		}
		if err != nil {
			return err
		}
	}
	return files.Chown(ctx, dir, owner)
}

// RemoveTerminalHome removes the directory of an assistant terminal and
// all its program kept there.
var RemoveTerminalHome = agent.Register(agent.Def[TerminalHome, agent.Result]{
	Name:    "ai.RemoveTerminalHome",
	Summary: "Remove an assistant terminal's directory",
	Description: "Removes the directory of an assistant terminal with everything its program kept there, its person's sign-in with its vendor included. " +
		"Nothing happens when it is gone.",
	Effects: func(in TerminalHome) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: system.ProgramHome(in.User)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in TerminalHome) (agent.Result, error) {
		files := env.System.Files.Beneath(path.Dir(system.ProgramHomesDir))
		home := system.ProgramHome(in.User)
		if _, err := files.Stat(ctx, home); missing(err) {
			removeHomesDir(ctx, env.Check, files)
			return agent.Unchanged(), nil
		} else if err != nil {
			return agent.Result{}, err
		}
		if !env.Check {
			if err := files.RemoveAll(ctx, home); err != nil {
				return agent.Result{}, err
			}
			removeHomesDir(ctx, false, files)
		}
		return agent.Changed(system.Effect{Type: system.EffectFile, Action: "delete", Target: home}), nil
	},
})

// makeHomesDir makes the directory that holds the homes. On Btrfs it is a
// subvolume of its own, which the snapshots of the system taken before
// updates leave out: a sign-in somebody removed would stay in them for
// weeks.
func makeHomesDir(ctx context.Context, env *agent.Env, files system.Files) error {
	if _, err := files.Stat(ctx, system.ProgramHomesDir); !missing(err) {
		return err
	}
	if err := env.System.Btrfs.CreateSubvolume(ctx, system.ProgramHomesDir); err == nil {
		return files.Chmod(ctx, system.ProgramHomesDir, 0o755)
	}
	return files.Mkdir(ctx, system.ProgramHomesDir, 0o755, system.Owner{})
}

// removeHomesDir removes the directory that holds the homes once the last
// is gone.
func removeHomesDir(ctx context.Context, check bool, files system.Files) {
	if entries, err := files.ReadDir(ctx, system.ProgramHomesDir); err == nil && len(entries) == 0 && !check {
		_ = files.Remove(ctx, system.ProgramHomesDir)
	}
}
