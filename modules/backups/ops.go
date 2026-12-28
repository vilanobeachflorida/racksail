package backups

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// restic runs only through these operations, each in a transient unit of
// its own (unitRun), with the repository's credentials in a file of root's
// under /run/racksail-backups for as long as it runs, where no general file
// operation reaches: the environment file systemd reads for restic decides
// what restic runs. Every path restic is given to read or write is checked
// against the agent's policy first, so a panel can't have restic read what
// Racksail doesn't manage, or write outside the backups' own directories.

// RepoInput names a repository and how to reach it.
type RepoInput struct {
	Repo Repo `json:"repo" doc:"The repository and how to reach it"`
}

// Validate implements agent.Input.
func (in RepoInput) Validate() error { return in.Repo.Validate() }

// newUnit names a restic run: what it does, for which destination, with a
// part of its own so runs at the same moment never share a unit.
func newUnit(what, destination string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return unitPrefix + what + "-" + destination + "-" + hex.EncodeToString(b[:])
}

// installed reports whether restic is on the server: its release's
// directory, which installing it makes only once the build in it was
// checked and unpacked.
func installed(ctx context.Context, env *agent.Env) (bool, error) {
	_, err := env.System.Files.Stat(ctx, resticDir())
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, system.ErrNotFound):
		return false, nil
	}
	return false, err
}

// errNotInstalled is what a run answers before restic is installed.
var errNotInstalled = errors.New("restic isn't installed yet")

// noLock has restic read a repository without locking it. A prune has the
// repository for itself for as long as it takes, and restic refuses what else
// wants a lock meanwhile. A lock for reading keeps nothing out but that.
const noLock = "--no-lock"

// runRestic runs restic as u says and turns restic's exit codes into
// errors people can act on. Restic's output comes back even when it fails.
func runRestic(ctx context.Context, env *agent.Env, u unitRun) (system.Output, error) {
	out, err := execRestic(ctx, env, u)
	return out, resticError(u.Repo, actionOf(u.Args), out, err)
}

// execRestic runs restic as u says, with the run's credentials in place
// only while it runs, and returns how it exited as it is.
func execRestic(ctx context.Context, env *agent.Env, u unitRun) (system.Output, error) {
	if ok, err := installed(ctx, env); err != nil {
		return system.Output{}, err
	} else if !ok {
		return system.Output{}, errNotInstalled
	}
	files, err := runFiles(ctx, env)
	if err != nil {
		return system.Output{}, err
	}
	if err := files.Mkdir(ctx, u.dir(), 0o700, system.Owner{}); err != nil {
		return system.Output{}, err
	}
	defer files.RemoveAll(context.WithoutCancel(ctx), u.dir())
	repo := u.Repo
	if at := u.repository(); at != repo.Location {
		if err := files.Mkdir(ctx, at, 0o700, system.Owner{}); err != nil {
			return system.Output{}, err
		}
		repo.Location = at
	}
	envFile, err := repo.envFile()
	if err != nil {
		return system.Output{}, err
	}
	if u.Into != "" {
		if err := files.Mkdir(ctx, u.into(), 0o700, system.Owner{}); err != nil {
			return system.Output{}, err
		}
		// Everyone may read what a unit runs, but not this file.
		envFile = append(envFile, "RACKSAIL_MARK="+u.Mark+"\n"...)
	}
	if u.tells() {
		// Every ten seconds, rather than ten times a second.
		envFile = append(envFile, "RESTIC_PROGRESS_FPS=0.1\n"...)
	}
	if err := files.WriteFile(ctx, u.dir()+"/env", envFile, 0o600, system.Owner{}); err != nil {
		return system.Output{}, err
	}
	if s := u.Repo.SSH; s != nil {
		key := strings.TrimRight(s.PrivateKey, "\n") + "\n"
		if err := files.WriteFile(ctx, u.dir()+"/key", []byte(key), 0o600, system.Owner{}); err != nil {
			return system.Output{}, err
		}
		if err := files.WriteFile(ctx, u.dir()+"/known_hosts", []byte(s.knownHosts()), 0o600, system.Owner{}); err != nil {
			return system.Output{}, err
		}
	}
	if err := ensureDir(ctx, env.System.Files.Beneath(system.StateDir), CacheDir, 0o700); err != nil {
		return system.Output{}, err
	}
	cmd := u.Command()
	var told runOutput
	if u.tells() {
		cmd.Stdout = &told
	}
	out, err := env.System.Exec.Run(ctx, cmd)
	if u.tells() {
		out.Stdout = told.Bytes()
	}
	// People know the repository and what is restored by their own places.
	if repo.Location != u.Repo.Location {
		out.Stderr = bytes.ReplaceAll(out.Stderr, []byte(repo.Location), []byte(u.Repo.Location))
	}
	if u.Into != "" {
		out.Stderr = bytes.ReplaceAll(out.Stderr, []byte(u.into()), []byte(u.Into))
	}
	return out, err
}

// runFiles returns the view runs keep their files through, with RunDir in
// place: a directory of root's alone, which it is made again whatever was
// there, since systemd and restic believe what it holds.
func runFiles(ctx context.Context, env *agent.Env) (system.Files, error) {
	files := env.System.Files.Beneath(path.Dir(RunDir))
	info, err := files.Stat(ctx, RunDir)
	switch {
	case errors.Is(err, system.ErrNotFound):
		if err := files.Mkdir(ctx, RunDir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return nil, err
		}
		return files, nil
	case err != nil:
		return nil, err
	case !info.IsDir():
		return nil, fmt.Errorf("%s isn't a directory: %w", RunDir, system.ErrExists)
	}
	if info.Owner != "root" || info.Group != "root" {
		if err := files.Chown(ctx, RunDir, system.Owner{}); err != nil {
			return nil, err
		}
	}
	if info.Mode.Perm() != 0o700 || info.Mode&(fs.ModeSticky|fs.ModeSetuid|fs.ModeSetgid) != 0 {
		if err := files.Chmod(ctx, RunDir, 0o700); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func init() { agent.OnStart("backups.runs", endLeftRuns) }

// endLeftRuns ends the runs of restic that an agent before this one left
// behind, as one that was killed does: their units go on without it, but
// nobody waits for them, and what they read or write is taken away under
// them. Restic takes up to a minute to give back its lock on the repository,
// which the agent's start doesn't wait for. Runs started from now on aren't
// among them.
func endLeftRuns(ctx context.Context, env *agent.Env) error {
	files := env.System.Files.Beneath(path.Dir(RunDir))
	left, err := files.ReadDir(ctx, RunDir)
	if errors.Is(err, system.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	for _, dir := range left {
		unit := path.Base(dir.Path)
		if !strings.HasPrefix(unit, unitPrefix) {
			continue
		}
		go func() {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			if err := env.System.Units.Stop(ctx, unit+".service"); err != nil && !errors.Is(err, system.ErrNotFound) {
				env.Log.Error("ending a run of restic that was left behind", "unit", unit, "error", err)
				return
			}
			if err := files.RemoveAll(ctx, RunDir+"/"+unit); err != nil {
				env.Log.Error("removing what a run of restic left behind", "unit", unit, "error", err)
			}
		}()
	}
	return nil
}

// RemoveRunFiles removes what runs of restic keep while they run, which
// the general file operations can't reach.
var RemoveRunFiles = agent.Register(agent.Def[agent.Empty, agent.Result]{
	Name:        "backups.RemoveRunFiles",
	Summary:     "Remove what restic's runs keep",
	Description: "Removes the directory where each run of restic keeps its credentials while it runs, with whatever a run that was stopped left there.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: RunDir, Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (agent.Result, error) {
		files := env.System.Files.Beneath(path.Dir(RunDir))
		if _, err := files.Stat(ctx, RunDir); errors.Is(err, system.ErrNotFound) {
			return agent.Unchanged(), nil
		} else if err != nil {
			return agent.Result{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "delete", Target: RunDir, Destructive: true}
		if env.Check {
			return agent.Changed(effect), nil
		}
		return agent.Changed(effect), files.RemoveAll(ctx, RunDir)
	},
})

// actionOf says what a run of restic does, for messages.
func actionOf(args []string) string {
	if len(args) == 0 {
		return "run"
	}
	switch args[0] {
	case "init":
		return "make the repository"
	case "backup":
		return "back up"
	case "forget":
		return "forget old backups"
	case "prune":
		return "give back space"
	case "check":
		return "check the repository"
	case "restore":
		return "restore"
	case "snapshots":
		return "list the backups"
	case "ls":
		return "list the files"
	case "stats":
		return "measure the repository"
	case "key":
		return "change the repository's key"
	case "unlock":
		return "unlock the repository"
	}
	return "open the repository"
}

// resticError turns how a run of restic ended into an error.
func resticError(r Repo, action string, out system.Output, err error) error {
	var exit *system.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	switch exit.ExitCode {
	case exitWrongKey:
		return ErrWrongKey.New("destination", r.Name)
	case exitLocked:
		return ErrLocked.New("destination", r.Name)
	case exitNoRepo:
		return ErrNoRepository.New("destination", r.Name)
	}
	reason := lastLine(out.Stderr)
	if reason == "" {
		reason = fmt.Sprintf("restic exited with status %d", exit.ExitCode)
	}
	return ErrRestic.New("action", action, "destination", r.Name, "reason", reason)
}

// lastLine is the last line of what a program printed that says
// something, which is where restic says why it stopped.
func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" || strings.HasPrefix(l, "Finished with result") || strings.HasPrefix(l, "Main processes terminated") {
			continue
		}
		var msg struct {
			Message string `json:"message"`
			Error   struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if strings.HasPrefix(l, "{") && json.Unmarshal([]byte(l), &msg) == nil {
			if msg.Error.Message != "" {
				return msg.Error.Message
			}
			if msg.Message != "" {
				return msg.Message
			}
		}
		if len(l) > 300 {
			l = l[:300] + "..."
		}
		return l
	}
	return ""
}

// ensureDir makes dir and what is missing above it, below the root files
// is a view of, root's alone.
func ensureDir(ctx context.Context, files system.Files, dir string, mode fs.FileMode) error {
	if info, err := files.Stat(ctx, dir); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s isn't a directory: %w", dir, system.ErrExists)
		}
		return nil
	} else if !errors.Is(err, system.ErrNotFound) {
		return err
	}
	if parent := path.Dir(dir); parent != dir {
		if err := ensureDir(ctx, files, parent, 0o755); err != nil {
			return err
		}
	}
	if err := files.Mkdir(ctx, dir, mode, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// repoEffect describes a change at a repository for previews.
func repoEffect(r Repo, action, detail string) system.Effect {
	return system.Effect{Type: system.EffectStorage, Action: action, Target: "repository " + r.Name, Detail: detail}
}

// RepositoryResult says what the repository is.
type RepositoryResult struct {
	agent.Result
	ID      string `json:"id,omitempty" doc:"The repository's ID"`
	Version int    `json:"version,omitempty" doc:"The version of restic's repository format"`
}

// readConfig asks restic what the repository is.
func readConfig(ctx context.Context, env *agent.Env, r Repo) (RepositoryResult, error) {
	out, err := runRestic(ctx, env, unitRun{
		Unit: newUnit("open", r.Name), Description: "Open the backup repository " + r.Name, Repo: r,
		Args: []string{"cat", noLock, "config"}, Priority: priorityRestore, Timeout: 10 * time.Minute,
	})
	if err != nil {
		return RepositoryResult{}, err
	}
	var cfg struct {
		Version int    `json:"version"`
		ID      string `json:"id"`
	}
	if err := json.Unmarshal(out.Stdout, &cfg); err != nil || !snapshotIDPattern.MatchString(cfg.ID) {
		return RepositoryResult{}, ErrRestic.New("action", "read the repository's configuration", "destination", r.Name, "reason", "its answer can't be read")
	}
	return RepositoryResult{ID: cfg.ID, Version: cfg.Version}, nil
}

// InitInput is a repository to have.
type InitInput struct {
	Repo Repo   `json:"repo" doc:"The repository and how to reach it"`
	Made string `json:"made,omitempty" doc:"The ID of the repository that was made there before. When it is gone, a new one is only made on a disk of its own below /mnt/racksail"`
}

// Validate implements agent.Input.
func (in InitInput) Validate() error {
	if in.Made != "" && !snapshotIDPattern.MatchString(in.Made) {
		return fmt.Errorf("repository %q", in.Made)
	}
	return in.Repo.Validate()
}

// lost fails when the repository that was there before is gone and a new one
// would only hide that: on the system disk, where there is only the folder that
// the disk with the backups was mounted at, or with whoever lost it. Another
// disk that is mounted there gets a repository of its own.
func (in InitInput) lost(ctx context.Context, env *agent.Env) error {
	if in.Made == "" {
		return nil
	}
	dir := in.Repo.LocalDir()
	if dir == "" {
		return ErrRepoGone.New("destination", in.Repo.Name, "location", in.Repo.Display())
	}
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil || strings.HasPrefix(mountOf(mounts, dir).Target, system.DataDisksDir+"/") {
		return err
	}
	return ErrDiskGone.New("destination", in.Repo.Name, "location", dir)
}

// InitRepository makes a repository where a destination says, unless it
// is there already and opens with the key.
var InitRepository = agent.Register(agent.Def[InitInput, RepositoryResult]{
	Name:    "backups.InitRepository",
	Summary: "Make a backup repository",
	Description: "Makes a restic repository at a destination, encrypted with the backup key, unless one that opens with the key is there already. " +
		"A repository that opens with another key is refused rather than made again. In the place of one that was there before, a new one is only made on another disk.",
	Sensitive: true,
	Effects: func(in InitInput) []system.Effect {
		if in.Made != "" {
			return nil
		}
		return []system.Effect{repoEffect(in.Repo, "create", in.Repo.Display())}
	},
	Run: func(ctx context.Context, env *agent.Env, in InitInput) (RepositoryResult, error) {
		r := in.Repo
		effect := repoEffect(r, "create", r.Display())
		ok, err := installed(ctx, env)
		if err != nil {
			return RepositoryResult{}, err
		}
		if !ok {
			if env.Check {
				return RepositoryResult{Result: agent.Changed(effect)}, nil
			}
			return RepositoryResult{}, errNotInstalled
		}
		if dir := r.LocalDir(); dir != "" {
			if err := agent.CheckWrite(dir); err != nil {
				return RepositoryResult{}, err
			}
			files, err := agent.Beneath(env, dir, false)
			if err != nil {
				return RepositoryResult{}, err
			}
			if _, err := files.Stat(ctx, dir); errors.Is(err, system.ErrNotFound) {
				if err := in.lost(ctx, env); err != nil {
					return RepositoryResult{}, err
				}
				if env.Check {
					return RepositoryResult{Result: agent.Changed(effect)}, nil
				}
				if err := ensureDir(ctx, files, dir, 0o700); err != nil {
					return RepositoryResult{}, err
				}
			} else if err != nil {
				return RepositoryResult{}, err
			}
		}
		res, err := readConfig(ctx, env, r)
		switch {
		case err == nil:
			if !env.Check {
				if err := markRepository(ctx, env, r); err != nil {
					return RepositoryResult{}, err
				}
			}
			return res, nil
		case !ErrNoRepository.Is(err):
			return RepositoryResult{}, err
		}
		if err := in.lost(ctx, env); err != nil {
			return RepositoryResult{}, err
		}
		if env.Check {
			return RepositoryResult{Result: agent.Changed(effect)}, nil
		}
		if _, err := runRestic(ctx, env, unitRun{
			Unit: newUnit("init", r.Name), Description: "Make the backup repository " + r.Name, Repo: r,
			Args: []string{"init"}, Priority: priorityRestore, Timeout: 30 * time.Minute,
		}); err != nil {
			return RepositoryResult{}, err
		}
		if err := markRepository(ctx, env, r); err != nil {
			return RepositoryResult{}, err
		}
		res, err = readConfig(ctx, env, r)
		res.Result = agent.Changed(effect)
		return res, err
	},
})

// A repository on this server's disks holds a marker, so a backup of a
// directory it is in leaves it out, whichever destination it belongs to,
// and once its destination is gone too: backups never take backups.
const (
	repoMarker       = ".racksail-repository"
	repoMarkerHeader = "Racksail backups repository"
)

// markRepository writes a local repository's marker, unless it is there.
func markRepository(ctx context.Context, env *agent.Env, r Repo) error {
	dir := r.LocalDir()
	if dir == "" {
		return nil
	}
	files, err := agent.Beneath(env, dir, false)
	if err != nil {
		return err
	}
	if _, err := files.Stat(ctx, dir+"/"+repoMarker); err == nil || !errors.Is(err, system.ErrNotFound) {
		return err
	}
	return files.WriteFile(ctx, dir+"/"+repoMarker, []byte(repoMarkerHeader+": restic keeps this server's backups here, and backups leave it out.\n"), 0o600, system.Owner{})
}

// BackupInput is what one backup takes to a repository.
type BackupInput struct {
	Repo Repo `json:"repo" doc:"The repository and how to reach it"`
	// Paths are what is backed up, as they are on the server.
	Paths   []string `json:"paths" doc:"What is backed up, as paths on the server"`
	Exclude []string `json:"exclude,omitempty" doc:"Patterns of what to leave out"`
	Tags    []string `json:"tags" doc:"The tags the backup gets, which tell its policy and its account"`
	Host    string   `json:"host" doc:"The server the backup is of"`
	// Binds are read-only snapshots restic reads in the place of the
	// subvolumes they were taken of.
	Binds []agent.Snapshot `json:"binds,omitempty" doc:"Read-only snapshots read in the place of the subvolumes they were taken of"`
}

var hostnamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)

// Validate implements agent.Input.
func (in BackupInput) Validate() error {
	if err := in.Repo.Validate(); err != nil {
		return err
	}
	if len(in.Paths) == 0 || len(in.Paths) > maxPaths {
		return fmt.Errorf("give between 1 and %d paths", maxPaths)
	}
	// Backups keep the server's data whole, the secrets made on the
	// server in private directories included, encrypted like the rest.
	for _, p := range in.Paths {
		if err := checkPath(p); err != nil {
			return err
		}
		if err := agent.CheckReadPrivate(p); err != nil {
			return err
		}
	}
	if err := checkPatterns(in.Exclude); err != nil {
		return err
	}
	if len(in.Tags) == 0 || len(in.Tags) > 16 {
		return fmt.Errorf("a backup has between 1 and 16 tags")
	}
	for _, t := range in.Tags {
		if !tagPattern.MatchString(t) {
			return fmt.Errorf("tag %q", t)
		}
	}
	if !hostnamePattern.MatchString(in.Host) {
		return fmt.Errorf("host %q", in.Host)
	}
	return checkBinds(in.Binds)
}

// What one run of restic takes at most. A mailbox has two paths and six
// patterns, and what a program runs with holds two MiB in all, which is a
// few thousand mailboxes.
const (
	maxPaths    = 16384
	maxPatterns = 32768
)

// checkPath checks a path only restic's arguments and the file operations
// get, such as one that is backed up or restored: absolute and clean, with
// any name people give their files.
func checkPath(p string) error {
	switch {
	case !path.IsAbs(p) || path.Clean(p) != p || p == "/":
		return fmt.Errorf("%q must be an absolute, clean path", p)
	case !nameable(p):
		return fmt.Errorf("%q has a name with control characters or that isn't UTF-8, which can't be given: name the directory it is in", p)
	}
	return nil
}

// nameable reports whether a path can be given by its name. One that isn't
// UTF-8 can't: the panel and restic's answers have U+FFFD in place of what
// they can't show, and nothing is called that.
func nameable(p string) bool {
	return utf8.ValidString(p) && !strings.ContainsRune(p, utf8.RuneError) && printableUTF8(p)
}

// checkPlainPath checks a path that goes into a unit's properties too:
// absolute, clean, and free of what those would read otherwise.
func checkPlainPath(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || p == "/" || !printable(p) || strings.ContainsAny(p, ` :"'\`) {
		return fmt.Errorf("%q must be an absolute, clean path without spaces, quotes or colons", p)
	}
	return nil
}

// checkPatterns checks exclude patterns, which restic refuses to run with
// when one isn't well formed.
func checkPatterns(patterns []string) error {
	if len(patterns) > maxPatterns {
		return fmt.Errorf("too many patterns")
	}
	for _, p := range patterns {
		if p == "" || len(p) > 8192 || !nameable(p) || !wellFormed(p) {
			return fmt.Errorf("pattern %q", p)
		}
	}
	return nil
}

// checkBinds checks snapshots shown in the place of their subvolumes:
// read-only snapshots the module took for a run, of subvolumes Racksail
// reads.
func checkBinds(binds []agent.Snapshot) error {
	for _, b := range binds {
		if err := checkPlainPath(b.Path); err != nil {
			return err
		}
		if err := checkPlainPath(b.Source); err != nil && b.Source != "/" {
			return err
		}
		if !strings.Contains(b.Path, "/.snapshots/racksail/"+labelRun) && !strings.Contains(b.Path, "/.snapshots/racksail/"+labelReplica) {
			return fmt.Errorf("%s isn't a snapshot taken for a backup", b.Path)
		}
		// A snapshot of a subvolume that holds a private directory is the
		// agent's alone, never one of these, and restic reads the private
		// directories as they are: shown in their place, a directory the
		// panel filled would go into the backup as their contents.
		if agent.ReachesPrivate(b.Source) {
			return fmt.Errorf("%s holds a private directory, which a backup reads where it is", b.Source)
		}
		if err := agent.CheckRead(b.Path); err != nil {
			return err
		}
		if err := agent.CheckRead(b.Source); err != nil {
			return err
		}
	}
	return nil
}

// BackupResult is what a backup did.
type BackupResult struct {
	agent.Result
	Summary ResticSummary `json:"summary" doc:"What restic says the backup did"`
	// Problems are files restic couldn't read; the backup holds the rest.
	Problems []string `json:"problems,omitempty" doc:"Files restic couldn't read, which the backup goes without"`
}

// Backup backs paths up to a repository as one snapshot.
var Backup = agent.Register(agent.Def[BackupInput, BackupResult]{
	Name:    "backups.Backup",
	Summary: "Back paths up to a repository",
	Description: "Backs paths up to a restic repository as one snapshot with the tags given, reading read-only snapshots in the place of their subvolumes " +
		"so the backup holds the data as it was when they were taken, at the lowest CPU and disk priority.",
	Sensitive: true,
	Effects: func(in BackupInput) []system.Effect {
		return []system.Effect{repoEffect(in.Repo, "backup", strings.Join(in.Paths, ", "))}
	},
	Run: func(ctx context.Context, env *agent.Env, in BackupInput) (BackupResult, error) {
		effect := repoEffect(in.Repo, "backup", strings.Join(in.Paths, ", "))
		if env.Check {
			return BackupResult{Result: agent.Changed(effect)}, nil
		}
		for _, b := range in.Binds {
			if err := agent.CheckNoSymlinks(ctx, env, b.Path); err != nil {
				return BackupResult{}, err
			}
		}
		paths, err := present(ctx, env, in.Paths, in.Binds)
		if err != nil {
			return BackupResult{}, err
		}
		if len(paths) == 0 {
			return BackupResult{}, ErrRestic.New("action", "back up", "destination", in.Repo.Name, "reason", "nothing it backs up is there")
		}
		args := []string{"backup", "--quiet", "--host=" + in.Host, "--exclude-caches", "--exclude-if-present=" + repoMarker + ":" + repoMarkerHeader, "--read-concurrency=2"}
		// The backups' own directories are never backed up, whatever the
		// paths given hold, nor is what a restore has yet to put in place,
		// nor the server's own data where a pool has it.
		servers, err := agent.ServersFolders(ctx, env)
		if err != nil {
			return BackupResult{}, err
		}
		for _, own := range append(servers, LocalRepositories, ReplicasDir, in.Repo.LocalDir(), system.RestoreDir) {
			if own != "" {
				args = append(args, "--exclude="+patternOf(own))
			}
		}
		for _, t := range in.Tags {
			args = append(args, "--tag="+t)
		}
		for _, x := range in.Exclude {
			args = append(args, "--exclude="+x)
		}
		args = append(args, "--")
		args = append(args, paths...)
		u := unitRun{
			Unit: newUnit("backup", in.Repo.Name), Description: "Back up to " + in.Repo.Name, Repo: in.Repo,
			Args: args, Binds: in.Binds, Priority: priorityIdle,
		}
		out, err := execRestic(ctx, env, u)
		// restic makes the snapshot when some files couldn't be read, and
		// says so with exit code 3; anything else that failed made none.
		var exit *system.ExitError
		if err != nil && !(errors.As(err, &exit) && exit.ExitCode == exitIncomplete) {
			return BackupResult{}, resticError(in.Repo, "back up", out, err)
		}
		sum, problems, perr := parseBackup(out.Stdout, out.Stderr)
		if perr != nil {
			return BackupResult{}, ErrRestic.New("action", "back up", "destination", in.Repo.Name, "reason", perr.Error())
		}
		effect.DiskBytes = sum.DataAddedPacked
		return BackupResult{Result: agent.Changed(effect), Summary: sum, Problems: problems}, nil
	},
})

// present are the paths that are there to back up, looked for where restic
// reads them. A path that isn't there holds nothing yet, as a mailbox's
// Sieve scripts before it has any, which restic would count as a file it
// couldn't read.
func present(ctx context.Context, env *agent.Env, paths []string, binds []agent.Snapshot) ([]string, error) {
	var out []string
	for _, p := range paths {
		at := shownAt(p, binds)
		files, err := agent.Beneath(env, at, true)
		if err != nil {
			return nil, err
		}
		if _, err := files.Stat(ctx, at); errors.Is(err, system.ErrNotFound) {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

// shownAt is where restic finds a path: in the snapshot shown in place of
// the subvolume that holds it, when there is one.
func shownAt(p string, binds []agent.Snapshot) string {
	var best *agent.Snapshot
	for i, b := range binds {
		if (b.Source == "/" || p == b.Source || strings.HasPrefix(p, b.Source+"/")) && (best == nil || len(b.Source) > len(best.Source)) {
			best = &binds[i]
		}
	}
	if best == nil {
		return p
	}
	return path.Join(best.Path, strings.TrimPrefix(p, best.Source))
}

// ForgetInput forgets the backups no retention keeps.
type ForgetInput struct {
	Repo   Repo          `json:"repo" doc:"The repository and how to reach it"`
	Groups []ForgetGroup `json:"groups" doc:"The backups to look at, each set kept by its own retention"`
	// Prune gives back the space of what was forgotten right away.
	Prune bool `json:"prune,omitempty" doc:"Whether the space of what was forgotten is given back right away"`
}

// Validate implements agent.Input.
func (in ForgetInput) Validate() error {
	if err := in.Repo.Validate(); err != nil {
		return err
	}
	if len(in.Groups) == 0 || len(in.Groups) > 256 {
		return fmt.Errorf("give between 1 and 256 groups")
	}
	for _, g := range in.Groups {
		if len(g.Tags) == 0 || len(g.Tags) > 8 {
			return fmt.Errorf("a group names its backups by 1 to 8 tags")
		}
		for _, t := range g.Tags {
			if !tagPattern.MatchString(t) {
				return fmt.Errorf("tag %q", t)
			}
		}
		if len(g.Scopes) > 100000 {
			return fmt.Errorf("a group keeps to at most 100000 accounts")
		}
		for _, sc := range g.Scopes {
			if !tagPattern.MatchString(tag("scope", sc)) {
				return fmt.Errorf("scope %q", sc)
			}
		}
	}
	return nil
}

// ForgetResult lists the backups forgotten.
type ForgetResult struct {
	agent.Result
	Removed []string `json:"removed,omitempty" doc:"The IDs of the backups forgotten"`
}

// Forget forgets the backups each group's retention doesn't keep.
var Forget = agent.Register(agent.Def[ForgetInput, ForgetResult]{
	Name:    "backups.Forget",
	Summary: "Forget the backups no retention keeps",
	Description: "Forgets the backups of each group that its retention doesn't keep: the newest of every hour, day, week, month and year for as many as it says. " +
		"A group that keeps nothing in particular keeps its newest.",
	Sensitive: true,
	Effects: func(in ForgetInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "forget", Target: "repository " + in.Repo.Name, Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ForgetInput) (ForgetResult, error) {
		effect := system.Effect{Type: system.EffectStorage, Action: "forget", Target: "repository " + in.Repo.Name, Destructive: true}
		if env.Check {
			return ForgetResult{Result: agent.Changed(effect)}, nil
		}
		var out ForgetResult
		for i, g := range in.Groups {
			res, err := runRestic(ctx, env, unitRun{
				Unit: newUnit("forget", in.Repo.Name), Description: "Forget old backups at " + in.Repo.Name, Repo: in.Repo,
				Args: forgetArgs(g, in.Prune && i == len(in.Groups)-1), Priority: priorityIdle,
			})
			if err != nil {
				return out, err
			}
			kept, removed, err := parseForget(res.Stdout)
			if err != nil {
				return out, err
			}
			out.Removed = append(out.Removed, removed...)
			for ids := range slices.Chunk(outlived(kept, g.Keep), 500) {
				if _, err := runRestic(ctx, env, unitRun{
					Unit: newUnit("forget", in.Repo.Name), Description: "Forget old backups at " + in.Repo.Name, Repo: in.Repo,
					Args: append([]string{"forget"}, ids...), Priority: priorityIdle,
				}); err != nil {
					return out, err
				}
				out.Removed = append(out.Removed, ids...)
			}
		}
		out.Changed = len(out.Removed) > 0
		if out.Changed {
			out.Effects = []system.Effect{effect}
		}
		return out, nil
	},
})

// Prune removes the data no backup uses any more.
var Prune = agent.Register(agent.Def[RepoInput, agent.Result]{
	Name:        "backups.Prune",
	Summary:     "Give back the space of forgotten backups",
	Description: "Removes the data no backup in the repository uses any more, repacking what is mostly unused, so the destination takes less space.",
	Sensitive:   true,
	Effects: func(in RepoInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "prune", Target: "repository " + in.Repo.Name}}
	},
	Run: func(ctx context.Context, env *agent.Env, in RepoInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectStorage, Action: "prune", Target: "repository " + in.Repo.Name}
		if env.Check {
			return agent.Changed(effect), nil
		}
		args := []string{"prune", "--max-unused=5%"}
		if in.Repo.LocalDir() == "" {
			// What it repacks goes over the line twice while backups wait for
			// it, and a prune that is cut off did nothing. So it leaves the
			// rest to the next one.
			args = append(args, "--max-repack-size=200G")
		}
		_, err := runRestic(ctx, env, unitRun{
			Unit: newUnit("prune", in.Repo.Name), Description: "Give back space at " + in.Repo.Name, Repo: in.Repo,
			Args: args, Priority: priorityIdle,
		})
		return agent.Changed(effect), err
	},
})

// CheckInput checks a repository's integrity.
type CheckInput struct {
	Repo Repo `json:"repo" doc:"The repository and how to reach it"`
	// ReadData reads part of the data back, as restic's
	// --read-data-subset takes it, such as 3/12 for the third of twelve
	// parts or 5% for a random twentieth.
	ReadData string `json:"readData,omitempty" doc:"How much of the data to read back: a part such as 3/12, or a percentage such as 5%; none when left out"`
}

var subsetPattern = lazyregexp.New(`^([1-9][0-9]{0,3}/[1-9][0-9]{0,3}|[1-9][0-9]?(\.[0-9]+)?%|100%)$`)

// Validate implements agent.Input.
func (in CheckInput) Validate() error {
	if err := in.Repo.Validate(); err != nil {
		return err
	}
	if in.ReadData != "" && !subsetPattern.MatchString(in.ReadData) {
		return fmt.Errorf("read-data subset %q", in.ReadData)
	}
	return nil
}

// CheckResult is what a check found.
type CheckResult struct {
	Passed bool     `json:"passed" doc:"Whether everything was as it should be"`
	Errors []string `json:"errors,omitempty" doc:"What was wrong"`
}

// Check checks a repository's structure, and reads part of its data back.
var Check = agent.Register(agent.Def[CheckInput, CheckResult]{
	Name:    "backups.Check",
	Summary: "Check a repository's integrity",
	Description: "Checks that every backup in a repository is complete and its structure sound, and reads part of its data back to check it, " +
		"at the lowest CPU and disk priority. It changes nothing.",
	ReadOnly: true, Sensitive: true,
	Run: func(ctx context.Context, env *agent.Env, in CheckInput) (CheckResult, error) {
		// restic lists the backups before it reads the index, so those that
		// come meanwhile are nothing to it, and they can go on. The panel
		// removes nothing while it checks.
		args := []string{"check", noLock}
		if in.ReadData != "" {
			args = append(args, "--read-data-subset="+in.ReadData)
		}
		out, err := runRestic(ctx, env, unitRun{
			Unit: newUnit("check", in.Repo.Name), Description: "Check the backups at " + in.Repo.Name, Repo: in.Repo,
			Args: args, Priority: priorityIdle,
		})
		if err == nil {
			return CheckResult{Passed: true}, nil
		}
		if !ErrRestic.Is(err) {
			return CheckResult{}, err
		}
		var problems []string
		for _, l := range strings.Split(string(out.Stderr)+"\n"+string(out.Stdout), "\n") {
			l = strings.TrimSpace(l)
			if l != "" && !strings.HasPrefix(l, "{") && !strings.HasPrefix(l, "Finished with") && !strings.HasPrefix(l, "Main processes") && len(problems) < 50 {
				problems = append(problems, l)
			}
		}
		if len(problems) == 0 {
			problems = []string{i18n.From(err).Message}
		}
		return CheckResult{Passed: false, Errors: problems}, nil
	},
})

// SnapshotsInput lists the backups in a repository.
type SnapshotsInput struct {
	Repo Repo     `json:"repo" doc:"The repository and how to reach it"`
	Tags []string `json:"tags,omitempty" doc:"Tags every backup listed has; every backup when left out"`
}

// Validate implements agent.Input.
func (in SnapshotsInput) Validate() error {
	if err := in.Repo.Validate(); err != nil {
		return err
	}
	for _, t := range in.Tags {
		if !tagPattern.MatchString(t) {
			return fmt.Errorf("tag %q", t)
		}
	}
	return nil
}

// SnapshotsResult lists backups.
type SnapshotsResult struct {
	Snapshots []ResticSnapshot `json:"snapshots" doc:"The backups, oldest first"`
}

// ListSnapshots lists the backups in a repository.
var ListSnapshots = agent.Register(agent.Def[SnapshotsInput, SnapshotsResult]{
	Name:        "backups.ListSnapshots",
	Summary:     "List the backups in a repository",
	Description: "Lists the backups in a restic repository, with their tags, what they hold and what taking them did.",
	ReadOnly:    true, Sensitive: true,
	Run: func(ctx context.Context, env *agent.Env, in SnapshotsInput) (SnapshotsResult, error) {
		args := []string{"snapshots", noLock}
		if len(in.Tags) > 0 {
			args = append(args, "--tag="+strings.Join(in.Tags, ","))
		}
		out, err := runRestic(ctx, env, unitRun{
			Unit: newUnit("list", in.Repo.Name), Description: "List the backups at " + in.Repo.Name, Repo: in.Repo,
			Args: args, Priority: priorityRestore, Timeout: time.Hour,
		})
		if err != nil {
			return SnapshotsResult{}, err
		}
		res := SnapshotsResult{Snapshots: []ResticSnapshot{}}
		if err := json.Unmarshal(out.Stdout, &res.Snapshots); err != nil {
			return SnapshotsResult{}, ErrRestic.New("action", "list the backups", "destination", in.Repo.Name, "reason", "its answer can't be read")
		}
		return res, nil
	},
})

// FilesInput lists what a backup holds below a directory.
type FilesInput struct {
	Repo     Repo   `json:"repo" doc:"The repository and how to reach it"`
	Snapshot string `json:"snapshot" doc:"The backup's ID"`
	Dir      string `json:"dir" doc:"The directory whose contents are listed, as it was on the server"`
	// Recursive lists everything below the directory, not just in it.
	Recursive bool `json:"recursive,omitempty" doc:"Whether everything below the directory is listed, not only what is in it"`
	Limit     int  `json:"limit,omitempty" doc:"The most entries listed; 1000 when left out"`
}

// Validate implements agent.Input.
func (in FilesInput) Validate() error {
	if err := in.Repo.Validate(); err != nil {
		return err
	}
	if !snapshotIDPattern.MatchString(in.Snapshot) {
		return fmt.Errorf("snapshot %q", in.Snapshot)
	}
	if in.Dir != "/" {
		if err := checkPath(in.Dir); err != nil {
			return err
		}
	}
	if in.Limit < 0 || in.Limit > 100000 {
		return fmt.Errorf("limit %d", in.Limit)
	}
	return nil
}

// FilesResult lists files of a backup.
type FilesResult struct {
	Entries   []FileEntry `json:"entries" doc:"The files and directories"`
	Truncated bool        `json:"truncated,omitempty" doc:"Whether there were more than the limit"`
}

// ListFiles lists what a backup holds below a directory.
var ListFiles = agent.Register(agent.Def[FilesInput, FilesResult]{
	Name:        "backups.ListFiles",
	Summary:     "List the files in a backup",
	Description: "Lists the files and directories a backup holds in a directory, or below it, with their sizes and when they last changed.",
	ReadOnly:    true, Sensitive: true,
	Run: func(ctx context.Context, env *agent.Env, in FilesInput) (FilesResult, error) {
		args := []string{"ls", noLock, "--long"}
		if in.Recursive {
			args = append(args, "--recursive")
		}
		args = append(args, in.Snapshot, in.Dir)
		out, err := runRestic(ctx, env, unitRun{
			Unit: newUnit("ls", in.Repo.Name), Description: "List files at " + in.Repo.Name, Repo: in.Repo,
			Args: args, Priority: priorityRestore, Timeout: time.Hour,
		})
		if err != nil {
			return FilesResult{}, err
		}
		limit := in.Limit
		if limit == 0 {
			limit = 1000
		}
		entries, truncated, err := parseLs(out.Stdout, limit+1)
		if err != nil {
			return FilesResult{}, err
		}
		// restic lists the directory itself first.
		res := FilesResult{Entries: make([]FileEntry, 0, len(entries))}
		for _, e := range entries {
			if e.Path == in.Dir {
				continue
			}
			if len(res.Entries) == limit {
				truncated = true
				break
			}
			res.Entries = append(res.Entries, e)
		}
		res.Truncated = truncated
		return res, nil
	},
})

// RestoreInput restores what a backup holds into a directory.
type RestoreInput struct {
	Repo     Repo   `json:"repo" doc:"The repository and how to reach it"`
	Snapshot string `json:"snapshot" doc:"The backup's ID"`
	// Include are the paths restored; everything when empty.
	Include []string `json:"include,omitempty" doc:"The paths restored, as they were on the server; everything when left out"`
	// Target is where they go, each below it at the path it had.
	Target string `json:"target" doc:"The directory restored paths go into, each below it at the path it had"`
	// Verify reads every file back once it is restored.
	Verify bool `json:"verify,omitempty" doc:"Whether every restored file is read back and compared"`
	// Foreground restores at a priority above backups', for restores
	// someone waits for.
	Foreground bool `json:"foreground,omitempty" doc:"Whether the restore runs above the lowest priority, as one someone waits for"`
	// PutBack says PlaceFiles puts what is restored in place afterwards,
	// so what it holds of the private directories is restored a second
	// time, where only the agent reaches.
	PutBack bool `json:"putBack,omitempty" doc:"Whether what is restored is put in place afterwards: what it holds of the private directories is then restored a second time where only the agent reaches, which is all PlaceFiles puts back in them"`
}

// Validate implements agent.Input.
func (in RestoreInput) Validate() error {
	if err := in.Repo.Validate(); err != nil {
		return err
	}
	if !snapshotIDPattern.MatchString(in.Snapshot) {
		return fmt.Errorf("snapshot %q", in.Snapshot)
	}
	if len(in.Include) > maxPaths {
		return fmt.Errorf("too many paths")
	}
	for _, p := range in.Include {
		if err := checkPath(p); err != nil {
			return err
		}
	}
	if err := checkPlainPath(in.Target); err != nil {
		return err
	}
	if !strings.HasPrefix(in.Target, StagingDir+"/") {
		return fmt.Errorf("restores go into %s, and are put in place from there", StagingDir)
	}
	return nil
}

// restoreLockWait is how long a restore someone waits for waits for a
// lock another run of restic holds on the repository, such as a prune's.
const restoreLockWait = "6h"

// dryRun has a restore only add up what it would write.
const dryRun = "--dry-run"

// run is a run of restic that restores what in says, with more options. One
// with a mark is shown the target in its own directory (unitRun.Into).
func (in RestoreInput) run(mark string, options ...string) unitRun {
	u := unitRun{Unit: newUnit("restore", in.Repo.Name), Description: "Restore from " + in.Repo.Name, Repo: in.Repo, Priority: priorityIdle}
	target := in.Target
	if mark == "" {
		u.Writable = []string{in.Target}
	} else {
		u.Into, u.Mark = in.Target, mark
		target = u.into()
	}
	if slices.Contains(options, dryRun) {
		// restic compares what is in the target with the backup, byte by byte,
		// which takes as long as restoring it. So it adds up what goes into a
		// directory that isn't there.
		target += "/" + system.TreeTempPrefix + "room"
	}
	u.Args = append([]string{"restore", in.Snapshot, "--target=" + target}, options...)
	if in.Foreground {
		// Someone waits for it, so it waits out a prune's exclusive lock
		// rather than failing at once.
		u.Priority = priorityRestore
		u.Args = append(u.Args, "--retry-lock="+restoreLockWait)
	}
	for _, p := range in.Include {
		u.Args = append(u.Args, "--include="+patternOf(p))
	}
	return u
}

// runRestore runs a restore as u says, and returns what restic says of it.
func runRestore(ctx context.Context, env *agent.Env, u unitRun) (RestoreSummary, error) {
	out, err := runRestic(ctx, env, u)
	if err != nil {
		return RestoreSummary{}, err
	}
	sum, err := parseRestore(out.Stdout)
	if err != nil {
		return RestoreSummary{}, ErrRestic.New("action", "restore", "destination", u.Repo.Name, "reason", err.Error())
	}
	return sum, nil
}

// RestoreResult is what a restore brought back.
type RestoreResult struct {
	agent.Result
	Summary RestoreSummary `json:"summary" doc:"What restic says it restored"`
}

// RestoreFiles restores what a backup holds into a directory where the
// module puts it in place from.
var RestoreFiles = agent.Register(agent.Def[RestoreInput, RestoreResult]{
	Name:    "backups.RestoreFiles",
	Summary: "Restore from a backup into a directory",
	Description: "Restores paths of a backup, or all of it, into a directory of the backups' own, each below it at the path it had, " +
		"with its owner and mode, reading every file back when asked. The module puts what it restored in place from there. " +
		"One someone waits for is refused when it doesn't fit there with what the server keeps free. " +
		"For a restore put back in place, what the backup holds of the private directories, such as the VPN's keys, is restored a second time " +
		"into the agent's own state, which no operation reaches by path, and PlaceFiles puts those directories back from there alone.",
	Sensitive: true,
	Effects: func(in RestoreInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "restore", Target: in.Target, Detail: strings.Join(in.Include, ", ")}}
	},
	Run: func(ctx context.Context, env *agent.Env, in RestoreInput) (RestoreResult, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "restore", Target: in.Target, Detail: strings.Join(in.Include, ", ")}
		if env.Check {
			return RestoreResult{Result: agent.Changed(effect)}, nil
		}
		files := env.System.Files.Beneath(system.StateDir)
		if err := ensureDir(ctx, files, in.Target, 0o700); err != nil {
			return RestoreResult{}, err
		}
		if in.Foreground {
			// A test of a backup restores little of it. Anything else may
			// not fit.
			mounts, err := env.System.Mounts.List(ctx)
			if err != nil {
				return RestoreResult{}, err
			}
			sum, err := runRestore(ctx, env, in.run("", dryRun))
			if err != nil {
				return RestoreResult{}, err
			}
			staging, err := broughtIn(ctx, files, StagingDir)
			if err != nil {
				return RestoreResult{}, err
			}
			defer staging.close()
			taken, err := staging.taken(ctx, strings.TrimPrefix(in.Target, StagingDir+"/"), in.Include)
			if err != nil {
				return RestoreResult{}, err
			}
			at := mountOf(mounts, in.Target)
			if err := checkRoom(ctx, env, map[string]space{spaceOf(at): {mount: at, path: system.StateDir, bytes: sum.TotalBytes - min(taken, sum.TotalBytes)}}); err != nil {
				return RestoreResult{}, err
			}
		}
		var options []string
		if in.Verify {
			options = append(options, "--verify")
		}
		sum, err := runRestore(ctx, env, in.run("", options...))
		if err != nil {
			return RestoreResult{}, err
		}
		if in.PutBack {
			if err := keepPrivateAside(ctx, env, in, options...); err != nil {
				return RestoreResult{}, err
			}
		}
		effect.DiskBytes = sum.BytesRestored
		return RestoreResult{Result: agent.Changed(effect), Summary: sum}, nil
	},
})

// StatsResult is what a repository takes.
type StatsResult struct {
	SizeBytes        int64 `json:"sizeBytes" doc:"What the repository takes, in bytes"`
	UncompressedSize int64 `json:"uncompressedBytes,omitempty" doc:"What its data would take uncompressed, in bytes"`
	Snapshots        int   `json:"snapshots" doc:"How many backups it holds"`
}

// RepositoryStats measures a repository.
var RepositoryStats = agent.Register(agent.Def[RepoInput, StatsResult]{
	Name:        "backups.RepositoryStats",
	Summary:     "Measure a repository",
	Description: "Says how much a restic repository takes and how many backups it holds.",
	ReadOnly:    true, Sensitive: true,
	Run: func(ctx context.Context, env *agent.Env, in RepoInput) (StatsResult, error) {
		out, err := runRestic(ctx, env, unitRun{
			Unit: newUnit("stats", in.Repo.Name), Description: "Measure the backups at " + in.Repo.Name, Repo: in.Repo,
			Args: []string{"stats", noLock, "--mode=raw-data"}, Priority: priorityIdle, Timeout: time.Hour,
		})
		if err != nil {
			return StatsResult{}, err
		}
		var raw struct {
			TotalSize             int64 `json:"total_size"`
			TotalUncompressedSize int64 `json:"total_uncompressed_size"`
			SnapshotsCount        int   `json:"snapshots_count"`
		}
		if err := json.Unmarshal(out.Stdout, &raw); err != nil {
			return StatsResult{}, ErrRestic.New("action", "measure the repository", "destination", in.Repo.Name, "reason", "its answer can't be read")
		}
		return StatsResult{SizeBytes: raw.TotalSize, UncompressedSize: raw.TotalUncompressedSize, Snapshots: raw.SnapshotsCount}, nil
	},
})

// ChangeKeyInput moves a repository to a new key.
type ChangeKeyInput struct {
	// Repo opens with the key it has now.
	Repo   Repo   `json:"repo" doc:"The repository and how to reach it, with the key it opens with now"`
	NewKey string `json:"newKey" doc:"The key the repository opens with from now on"`
}

// Validate implements agent.Input.
func (in ChangeKeyInput) Validate() error {
	if err := in.Repo.Validate(); err != nil {
		return err
	}
	if len(in.NewKey) < 16 || len(in.NewKey) > 256 || !printable(in.NewKey) {
		return fmt.Errorf("the new key must be 16 to 256 printable characters")
	}
	return nil
}

// ChangeKey moves a repository to a new key: it adds the new key, then
// removes every other, so only the new key opens it. Asked again once the
// new key opens the repository, it only removes what other keys are left.
var ChangeKey = agent.Register(agent.Def[ChangeKeyInput, agent.Result]{
	Name:    "backups.ChangeKey",
	Summary: "Move a repository to a new key",
	Description: "Adds the new backup key to a repository and removes the others, so only the new key opens it. The data stays as it is: " +
		"restic's keys open the one key the data is encrypted with.",
	Sensitive: true,
	Effects: func(in ChangeKeyInput) []system.Effect {
		return []system.Effect{repoEffect(in.Repo, "rekey", "")}
	},
	Run: func(ctx context.Context, env *agent.Env, in ChangeKeyInput) (agent.Result, error) {
		effect := repoEffect(in.Repo, "rekey", "")
		withNew := in.Repo
		withNew.Password = in.NewKey
		keys, err := listKeys(ctx, env, withNew)
		opensWithNew := err == nil
		if err != nil && !ErrWrongKey.Is(err) {
			return agent.Result{}, err
		}
		if !opensWithNew {
			if env.Check {
				return agent.Changed(effect), nil
			}
			if err := runWithNewKey(ctx, env, in.Repo, in.NewKey); err != nil {
				return agent.Result{}, err
			}
			if keys, err = listKeys(ctx, env, withNew); err != nil {
				return agent.Result{}, err
			}
		}
		var others []string
		for _, k := range keys {
			if !k.Current {
				others = append(others, k.ID)
			}
		}
		if len(others) == 0 {
			if opensWithNew {
				return agent.Unchanged(), nil
			}
			return agent.Changed(effect), nil
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		for _, id := range others {
			if _, err := runRestic(ctx, env, unitRun{
				Unit: newUnit("key", in.Repo.Name), Description: "Remove an old key at " + in.Repo.Name, Repo: withNew,
				Args: []string{"key", "remove", id}, Priority: priorityRestore, Timeout: 30 * time.Minute,
			}); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effect), nil
	},
})

// resticKey is one of a repository's keys.
type resticKeyInfo struct {
	Current bool   `json:"current"`
	ID      string `json:"id"`
}

var keyIDPattern = lazyregexp.New(`^[0-9a-f]{8,64}$`)

// listKeys lists a repository's keys, opening it with r's.
func listKeys(ctx context.Context, env *agent.Env, r Repo) ([]resticKeyInfo, error) {
	out, err := runRestic(ctx, env, unitRun{
		Unit: newUnit("keys", r.Name), Description: "List the keys at " + r.Name, Repo: r,
		Args: []string{"key", "list"}, Priority: priorityRestore, Timeout: 30 * time.Minute,
	})
	if err != nil {
		return nil, err
	}
	var keys []resticKeyInfo
	if err := json.Unmarshal(out.Stdout, &keys); err != nil {
		return nil, ErrRestic.New("action", "list the keys", "destination", r.Name, "reason", "its answer can't be read")
	}
	for _, k := range keys {
		if !keyIDPattern.MatchString(k.ID) {
			return nil, ErrRestic.New("action", "list the keys", "destination", r.Name, "reason", "a key has no ID")
		}
	}
	return keys, nil
}

// runWithNewKey adds a key to a repository, the new key in a file of the
// run's own for restic to read.
func runWithNewKey(ctx context.Context, env *agent.Env, r Repo, key string) error {
	files, err := runFiles(ctx, env)
	if err != nil {
		return err
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	file := RunDir + "/newkey-" + hex.EncodeToString(b[:])
	if err := files.WriteFile(ctx, file, []byte(key), 0o600, system.Owner{}); err != nil {
		return err
	}
	defer files.Remove(context.WithoutCancel(ctx), file)
	_, err = runRestic(ctx, env, unitRun{
		Unit: newUnit("key", r.Name), Description: "Add the new key at " + r.Name, Repo: r,
		Args: []string{"key", "add", "--new-password-file=" + file}, Priority: priorityRestore, Timeout: 30 * time.Minute,
	})
	return err
}

// Unlock removes the locks stopped runs left in a repository.
var Unlock = agent.Register(agent.Def[RepoInput, agent.Result]{
	Name:        "backups.Unlock",
	Summary:     "Unlock a repository",
	Description: "Removes the locks that backups, restores and checks which were stopped left in a repository. Locks of runs that go on stay.",
	Sensitive:   true,
	Effects: func(in RepoInput) []system.Effect {
		return []system.Effect{repoEffect(in.Repo, "unlock", "")}
	},
	Run: func(ctx context.Context, env *agent.Env, in RepoInput) (agent.Result, error) {
		effect := repoEffect(in.Repo, "unlock", "")
		if env.Check {
			return agent.Changed(effect), nil
		}
		_, err := runRestic(ctx, env, unitRun{
			Unit: newUnit("unlock", in.Repo.Name), Description: "Unlock " + in.Repo.Name, Repo: in.Repo,
			Args: []string{"unlock"}, Priority: priorityRestore, Timeout: 30 * time.Minute,
		})
		return agent.Changed(effect), err
	},
})
