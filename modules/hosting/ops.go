package hosting

import (
	"context"
	"errors"
	"fmt"
	"path"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The hosting module's agent operations. Both work on an account's files
// and slice, named by the account's slug, so neither takes a path.

var slugPattern = lazyregexp.New(`^[a-z][a-z0-9]{2,15}$`)

func checkSlug(slug string) error {
	if !slugPattern.MatchString(slug) {
		return fmt.Errorf("%q isn't an account's short name", slug)
	}
	return nil
}

// AccountQuotaInput is the disk space an account may use.
type AccountQuotaInput struct {
	Slug       string `json:"slug" doc:"The account's short name"`
	LimitBytes int64  `json:"limitBytes" doc:"The space the account's files may take, in bytes; zero removes the limit"`
}

// Validate implements agent.Input.
func (in AccountQuotaInput) Validate() error {
	if in.LimitBytes < 0 {
		return errors.New("a quota can't be negative")
	}
	return checkSlug(in.Slug)
}

// AccountQuotaResult says whether the file system enforces the quota.
type AccountQuotaResult struct {
	agent.Result
	// Enforced says the account's files are a Btrfs subvolume of their own,
	// whose quota group holds the limit.
	Enforced bool `json:"enforced,omitempty" doc:"Whether the file system enforces the limit"`
	// Note says why it doesn't, and Reason says it in a word the panel
	// translates.
	Note   string      `json:"note,omitempty" doc:"Why the file system doesn't enforce the limit"`
	Reason QuotaReason `json:"reason,omitempty" enum:"no_files,not_btrfs,not_own_subvolume" doc:"Why the file system doesn't enforce the limit, as a code: the account has no files yet, they aren't on Btrfs, or they aren't a subvolume of their own"`
}

// QuotaReason is why the file system doesn't enforce an account's disk
// space.
type QuotaReason string

// Why the file system doesn't enforce an account's disk space.
const (
	QuotaNoFiles         QuotaReason = "no_files"
	QuotaNotBtrfs        QuotaReason = "not_btrfs"
	QuotaNotOwnSubvolume QuotaReason = "not_own_subvolume"
)

// Notes of AccountQuota, which the customer's status shows.
const (
	noteNoFiles     = "The account has no files on the server yet."
	noteNotBtrfs    = "The account's files aren't on a Btrfs file system, so the usage checks keep the account to its disk space."
	noteNotOwnSubvo = "The account's files were there before it had a quota and aren't a subvolume of their own, so the usage checks keep the account to its disk space."
)

// AccountQuota limits the disk space of an account's files with a Btrfs
// quota. The quota group of a plain directory would be that of the
// subvolume it is in, the whole /srv/racksail, so the files must be a
// subvolume of their own: an account whose directory is still empty gets
// one in its place, and one that already has files is left to the usage
// checks.
var AccountQuota = agent.Register(agent.Def[AccountQuotaInput, AccountQuotaResult]{
	Name:    "hosting.AccountQuota",
	Summary: "Limit the disk space of an account",
	Description: "Sets the Btrfs quota of an account's files, /srv/racksail/accounts/<slug>, making the still empty directory of a new account " +
		"a subvolume of its own first. Files that aren't a subvolume of their own are left as they are, and the answer says the quota isn't enforced there.",
	Effects: func(in AccountQuotaInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "quota", Target: system.AccountDir(in.Slug), DiskBytes: in.LimitBytes}}
	},
	Run: func(ctx context.Context, env *agent.Env, in AccountQuotaInput) (AccountQuotaResult, error) {
		dir := system.AccountDir(in.Slug)
		files := env.System.Files
		info, err := files.Stat(ctx, dir)
		switch {
		case errors.Is(err, system.ErrNotFound):
			return AccountQuotaResult{Note: noteNoFiles, Reason: QuotaNoFiles}, nil
		case err != nil:
			return AccountQuotaResult{}, err
		case !info.IsDir() || info.IsSymlink():
			return AccountQuotaResult{}, fmt.Errorf("%s isn't a directory: %w", dir, system.ErrInvalid)
		}
		btrfs := env.System.Btrfs
		subs, err := btrfs.Subvolumes(ctx, path.Dir(dir))
		if err != nil {
			return AccountQuotaResult{Note: noteNotBtrfs, Reason: QuotaNotBtrfs}, nil
		}
		own := false
		for _, sv := range subs {
			if sv.Path == dir {
				own = true
			}
		}
		var effects []system.Effect
		if !own {
			if in.LimitBytes == 0 {
				return AccountQuotaResult{}, nil
			}
			entries, err := files.ReadDir(ctx, dir)
			if err != nil {
				return AccountQuotaResult{}, err
			}
			if len(entries) > 0 {
				return AccountQuotaResult{Note: noteNotOwnSubvo, Reason: QuotaNotOwnSubvolume}, nil
			}
			effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "create-subvolume", Target: dir})
			if !env.Check {
				if err := toSubvolume(ctx, env.System, info); err != nil {
					return AccountQuotaResult{}, err
				}
			}
		} else if q, err := btrfs.Quota(ctx, dir); err == nil && q.LimitBytes == in.LimitBytes {
			return AccountQuotaResult{Enforced: in.LimitBytes > 0}, nil
		}
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "quota", Target: dir, DiskBytes: in.LimitBytes})
		if !env.Check {
			if err := btrfs.SetQuota(ctx, dir, in.LimitBytes); err != nil {
				return AccountQuotaResult{}, err
			}
		}
		return AccountQuotaResult{Result: agent.Changed(effects...), Enforced: in.LimitBytes > 0}, nil
	},
})

// toSubvolume puts a subvolume in the place of an empty directory, with the
// directory's owner and mode.
func toSubvolume(ctx context.Context, b *system.Backend, info system.FileInfo) error {
	if err := b.Files.Remove(ctx, info.Path); err != nil {
		return err
	}
	if err := b.Btrfs.CreateSubvolume(ctx, info.Path); err != nil {
		// Put the directory back, so the account still has its home.
		if merr := b.Files.Mkdir(ctx, info.Path, info.Perm(), system.Owner{User: info.Owner, Group: info.Group}); merr != nil {
			return errors.Join(err, merr)
		}
		return err
	}
	if err := b.Files.Chown(ctx, info.Path, system.Owner{User: info.Owner, Group: info.Group}); err != nil {
		return err
	}
	return b.Files.Chmod(ctx, info.Path, info.Perm())
}

// MeasureAccountInput names an account to measure.
type MeasureAccountInput struct {
	Slug string `json:"slug" doc:"The account's short name"`
}

// Validate implements agent.Input.
func (in MeasureAccountInput) Validate() error { return checkSlug(in.Slug) }

// AccountMeasurement is what an account uses now.
type AccountMeasurement struct {
	// DiskBytes is what the account's files take: the quota group's count
	// for a subvolume of its own, otherwise the sum of the files' sizes.
	DiskBytes int64 `json:"diskBytes" doc:"The space the account's files take, in bytes"`
	// Subvolume says the files are a Btrfs subvolume of their own.
	Subvolume bool `json:"subvolume,omitempty" doc:"Whether the account's files are a Btrfs subvolume of their own"`
	// Partial says the walk of the files stopped at its limit, so the
	// account takes at least DiskBytes.
	Partial bool `json:"partial,omitempty" doc:"Whether there were too many files to count them all, so the account takes at least that much"`
	// The control group of the account's slice.
	CPUUsage     time.Duration `json:"cpuUsage" doc:"CPU time the account's processes used since the slice started"`
	MemoryBytes  int64         `json:"memoryBytes" doc:"Memory the account's processes use now, in bytes"`
	IOReadBytes  int64         `json:"ioReadBytes" doc:"What the account's processes read from disk since the slice started, in bytes"`
	IOWriteBytes int64         `json:"ioWriteBytes" doc:"What they wrote to disk since the slice started, in bytes"`
	Tasks        int           `json:"tasks" doc:"Processes and threads the account runs now"`
	Frozen       bool          `json:"frozen,omitempty" doc:"Whether the account's processes are frozen"`
	At           time.Time     `json:"at" doc:"When it was measured"`
}

// maxWalk bounds how many files counting an account's disk use reads.
const maxWalk = 2_000_000

// MeasureAccount measures what an account uses: its files on disk and its
// slice's control group.
var MeasureAccount = agent.Register(agent.Def[MeasureAccountInput, AccountMeasurement]{
	Name:     "hosting.MeasureAccount",
	Summary:  "Measure an account's use of the server",
	ReadOnly: true,
	Description: "Reports the disk space an account's files take, from the quota group of its subvolume or else by adding up its files, " +
		"and the CPU time, memory, disk reads and writes and processes of its slice.",
	Run: func(ctx context.Context, env *agent.Env, in MeasureAccountInput) (AccountMeasurement, error) {
		out := AccountMeasurement{At: time.Now().UTC()}
		dir := system.AccountDir(in.Slug)
		if _, err := env.System.Files.Stat(ctx, dir); err == nil {
			if subs, err := env.System.Btrfs.Subvolumes(ctx, path.Dir(dir)); err == nil {
				for _, sv := range subs {
					if sv.Path == dir {
						out.Subvolume = true
					}
				}
			}
			if q, err := env.System.Btrfs.Quota(ctx, dir); out.Subvolume && err == nil {
				out.DiskBytes = q.ReferencedBytes
			} else {
				files := env.System.Files.Beneath(dir)
				out.DiskBytes, out.Partial, err = treeSize(ctx, files, dir)
				if err != nil {
					return out, err
				}
			}
		} else if !errors.Is(err, system.ErrNotFound) {
			return out, err
		}
		slice := system.AccountSlice(in.Slug)
		if units, err := env.System.Metrics.Units(ctx, slice); err == nil {
			for _, u := range units {
				out.CPUUsage, out.MemoryBytes, out.Tasks = u.CPUUsage, u.MemoryBytes, u.Tasks
				out.IOReadBytes, out.IOWriteBytes = u.IOReadBytes, u.IOWriteBytes
			}
		}
		if st, err := env.System.Units.Status(ctx, slice); err == nil {
			out.Frozen = st.Frozen()
		}
		return out, nil
	},
})

// treeSize adds up the sizes of the files under dir, following no symbolic
// link and counting at most maxWalk entries.
func treeSize(ctx context.Context, files system.Files, dir string) (int64, bool, error) {
	var total int64
	seen := 0
	stack := []string{dir}
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return total, true, err
		}
		d := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		entries, err := files.ReadDir(ctx, d)
		if err != nil {
			if errors.Is(err, system.ErrNotFound) {
				continue
			}
			return total, false, err
		}
		for _, e := range entries {
			if seen++; seen > maxWalk {
				return total, true, nil
			}
			switch {
			case e.IsSymlink():
			case e.IsDir():
				stack = append(stack, e.Path)
			default:
				total += e.Size
			}
		}
	}
	return total, false, nil
}
