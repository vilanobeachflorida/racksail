package security

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A release web hosting builds, from Git, from an app's address or from
// another site's files, is checked by a step of the plan that builds it,
// on the server the release is on, before the step that marks it
// complete: a release holding a known web shell stops the plan there, so
// it never goes live. The plan's failure carries only its message, so what
// the check found is kept in the agent's own state until the module takes
// it, makes findings of it and says the release was refused.

// RefusedDir holds what release checks refused, one record per release
// folder, readable by root alone, until the module takes them.
const RefusedDir = StateDir + "/refused"

// Bounds of what a release check is given and keeps.
const (
	// maxSafeSums bounds the contents marked as safe a check is given.
	maxSafeSums = 1000
	// maxRefusalMatches bounds the files one record names.
	maxRefusalMatches = 100
	// maxRefusalsTaken bounds the records one call takes.
	maxRefusalsTaken = 50
	// maxRefusalBytes bounds what is read of one record.
	maxRefusalBytes = 256 << 10
	// maxCheckName bounds what names a release's site in a refusal.
	maxCheckName = 300
)

var (
	releaseIDPattern = lazyregexp.New(`^r[0-9]{1,9}$`)
	refusalPattern   = lazyregexp.New(`^[0-9a-f]{24}$`)
)

// CheckReleaseInput names a release a plan built and is about to mark
// complete.
type CheckReleaseInput struct {
	Account string `json:"account" doc:"The account's slug"`
	Path    string `json:"path" doc:"The release's folder within the account's files" example:"sites/blog/releases/r4"`
	Release string `json:"release" doc:"The release's ID" example:"r4"`
	// Resource, AccountID and Name are kept with a refusal, for its
	// findings and what the module says of it.
	Resource  store.ID `json:"resource" doc:"The site, or the preview of one, whose release it is"`
	AccountID store.ID `json:"accountId" doc:"The account the release belongs to"`
	Name      string   `json:"name" doc:"What names the release's site where a refusal is told" example:"blog"`
	// Safe are contents someone marked as safe in the account, whose files
	// don't stop the release.
	Safe []string `json:"safe,omitempty" maxItems:"1000" doc:"The SHA-256 of contents marked as safe in the account, whose files don't stop the release"`
}

// Validate implements agent.Input.
func (in CheckReleaseInput) Validate() error {
	switch {
	case !slugPattern.MatchString(in.Account):
		return fmt.Errorf("%q isn't an account", in.Account)
	case in.Path == "" || in.Path == ".":
		return fmt.Errorf("the release's folder is missing")
	case !releaseIDPattern.MatchString(in.Release):
		return fmt.Errorf("%q isn't a release", in.Release)
	case !in.Resource.Valid() || !in.AccountID.Valid():
		return fmt.Errorf("the release's site and account must be given")
	case in.Name == "" || len(in.Name) > maxCheckName || strings.ContainsFunc(in.Name, unicode.IsControl):
		return fmt.Errorf("the name of the release's site must be one line of at most %d bytes", maxCheckName)
	case len(in.Safe) > maxSafeSums:
		return fmt.Errorf("at most %d contents marked as safe", maxSafeSums)
	}
	for _, sum := range in.Safe {
		if !shaPattern.MatchString(sum) {
			return fmt.Errorf("%q isn't a SHA-256", sum)
		}
	}
	return checkRelative("path", in.Path)
}

// CheckReleaseOutput is what a check that let a release through read.
type CheckReleaseOutput struct {
	agent.Result
	Files int `json:"files" doc:"How many files that hold PHP the rules read"`
}

// Refusal is what a release check refused, kept until the panel takes it.
type Refusal struct {
	// Key names the record, one per release folder.
	Key       string      `json:"key" doc:"The record, which a later call deletes once the panel has kept it"`
	Resource  store.ID    `json:"resource" doc:"The site, or the preview of one, whose release was refused"`
	AccountID store.ID    `json:"accountId" doc:"The account the release belongs to"`
	Name      string      `json:"name" doc:"What names the release's site"`
	Release   string      `json:"release" doc:"The release that was refused"`
	Dir       string      `json:"dir" doc:"The release's folder within the account's files"`
	Matches   []FileMatch `json:"matches" doc:"The files a critical or high rule matched that nobody marked as safe, within the release's folder"`
	At        time.Time   `json:"at" doc:"When the release was refused"`
}

// refusalKey names the record of a release folder.
func refusalKey(account, dir string) string {
	sum := sha256.Sum256([]byte(account + "\x00" + dir))
	return hex.EncodeToString(sum[:12])
}

func refusalFile(key string) string { return RefusedDir + "/" + key + ".json" }

// CheckRelease reads a release a plan built before it goes live.
var CheckRelease = agent.Register(agent.Def[CheckReleaseInput, CheckReleaseOutput]{
	Name:    "security.CheckRelease",
	Summary: "Check a release for web shells before it goes live",
	Description: "Runs Racksail's web-shell rules over every file of a release a plan built, reading them in place without following " +
		"symbolic links, before the plan marks the release complete. A file a critical or high rule matches, whose contents nobody " +
		"marked as safe, fails the step, so the release never goes live, and what was found is kept in the agent's own state for the " +
		"panel to take. A preview reads nothing, since the steps that build the release haven't run.",
	Effects: func(CheckReleaseInput) []system.Effect { return nil },
	Run: func(ctx context.Context, env *agent.Env, in CheckReleaseInput) (CheckReleaseOutput, error) {
		if env.Check {
			return CheckReleaseOutput{Result: agent.Unchanged()}, nil
		}
		unread := func(err error) error {
			return ErrReleaseUnread.Wrap(fmt.Errorf("reading %s: %w", in.Path, err), "site", in.Name, "release", in.Release)
		}
		root, files, err := accountRoot(env, in.Account, true)
		if err != nil {
			return CheckReleaseOutput{}, unread(err)
		}
		safe := map[string]bool{}
		for _, sum := range in.Safe {
			safe[sum] = true
		}
		out := CheckReleaseOutput{Result: agent.Unchanged()}
		var found []FileMatch
		err = walkFiles(ctx, files, path.Join(root, in.Path), "", func(name string, size int64, open func() (io.ReadCloser, error)) error {
			if !Scannable(name, size) {
				return nil
			}
			r, err := open()
			if err != nil {
				return err
			}
			data, err := io.ReadAll(io.LimitReader(r, MaxRuleBytes))
			r.Close()
			if err != nil {
				return err
			}
			if !LooksLikePHP(name, data) {
				return nil
			}
			out.Files++
			matches := ScanContent(name, data)
			if len(matches) == 0 {
				return nil
			}
			match := worst(matches)
			sum := sha256.Sum256(data)
			hexSum := hex.EncodeToString(sum[:])
			if !match.Severity.blocks() || safe[hexSum] || len(found) == maxRefusalMatches {
				return nil
			}
			found = append(found, FileMatch{Path: name, Match: match, SHA256: hexSum, Size: int64(len(data))})
			return nil
		})
		if err != nil {
			return CheckReleaseOutput{}, unread(err)
		}
		if len(found) == 0 {
			return out, nil
		}
		rec := Refusal{
			Key: refusalKey(in.Account, in.Path), Resource: in.Resource, AccountID: in.AccountID, Name: in.Name,
			Release: in.Release, Dir: in.Path, Matches: found, At: time.Now().UTC(),
		}
		if err := keepRefusal(ctx, env, rec); err != nil && env.Log != nil {
			// The release still doesn't go live, and the step's error names
			// the file; only the finding is missing.
			env.Log.Warn("keeping what a release check refused", "path", in.Path, "error", err)
		}
		return CheckReleaseOutput{}, ErrWebShell.New("file", found[0].Path, "rule", found[0].Title)
	},
})

// keepRefusal writes a refusal's record, replacing an earlier one of the
// same release folder.
func keepRefusal(ctx context.Context, env *agent.Env, rec Refusal) error {
	if err := ensureStateDirs(ctx, env, StateDir, RefusedDir); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return stateFiles(env).WriteFile(ctx, refusalFile(rec.Key), data, 0o600, system.Owner{})
}

// TakeRefusalsInput names the records the panel kept since its last call.
type TakeRefusalsInput struct {
	Done []string `json:"done,omitempty" maxItems:"50" doc:"The records an earlier call answered that the panel has kept, deleted first"`
}

// Validate implements agent.Input.
func (in TakeRefusalsInput) Validate() error {
	if len(in.Done) > maxRefusalsTaken {
		return fmt.Errorf("at most %d records at once", maxRefusalsTaken)
	}
	for _, k := range in.Done {
		if !refusalPattern.MatchString(k) {
			return fmt.Errorf("%q isn't a record", k)
		}
	}
	return nil
}

// TakeRefusalsOutput is what release checks refused that the panel hasn't
// kept yet.
type TakeRefusalsOutput struct {
	Refusals []Refusal `json:"refusals" doc:"What release checks refused that the panel hasn't kept yet, oldest first"`
}

// TakeRefusals hands the panel what release checks refused.
var TakeRefusals = agent.Register(agent.Def[TakeRefusalsInput, TakeRefusalsOutput]{
	Name:    "security.TakeRefusals",
	Summary: "Take what release checks refused",
	Description: "Deletes the records of refused releases the panel kept, then answers those the agent's own state still holds, oldest " +
		"first, so the panel makes a finding of every file a release check refused and says the release didn't go live.",
	Effects: func(in TakeRefusalsInput) []system.Effect {
		var out []system.Effect
		for _, k := range in.Done {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "delete", Target: refusalFile(k)})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in TakeRefusalsInput) (TakeRefusalsOutput, error) {
		state := stateFiles(env)
		out := TakeRefusalsOutput{Refusals: []Refusal{}}
		gone := func(err error) bool { return errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) }
		if !env.Check {
			for _, k := range in.Done {
				if err := state.Remove(ctx, refusalFile(k)); err != nil && !gone(err) {
					return TakeRefusalsOutput{}, err
				}
			}
		}
		entries, err := state.ReadDir(ctx, RefusedDir)
		if gone(err) {
			return out, nil
		}
		if err != nil {
			return TakeRefusalsOutput{}, err
		}
		for _, e := range entries {
			name := path.Base(e.Path)
			key, ok := strings.CutSuffix(name, ".json")
			if !ok || !refusalPattern.MatchString(key) || !e.Mode.IsRegular() {
				continue
			}
			data, err := state.ReadFile(ctx, refusalFile(key), maxRefusalBytes)
			if gone(err) {
				continue
			}
			if err != nil {
				return TakeRefusalsOutput{}, err
			}
			var rec Refusal
			if json.Unmarshal(data, &rec) != nil || rec.Key != key || !rec.AccountID.Valid() || len(rec.Matches) == 0 {
				// Nothing the panel could keep; it would come back each time.
				if !env.Check {
					_ = state.Remove(ctx, refusalFile(key))
				}
				continue
			}
			out.Refusals = append(out.Refusals, rec)
		}
		slices.SortFunc(out.Refusals, func(a, b Refusal) int { return cmp.Or(a.At.Compare(b.At), strings.Compare(a.Key, b.Key)) })
		if len(out.Refusals) > maxRefusalsTaken {
			out.Refusals = out.Refusals[:maxRefusalsTaken]
		}
		return out, nil
	},
})
