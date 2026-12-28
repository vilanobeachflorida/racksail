package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The agent operations the web module adds. Each validates its input
// strictly: directories are a site's, inside its account's, users are
// accounts, and programs run only as the account in the site's sandbox,
// through transient systemd units with the limits of a build. External
// programs get fixed paths and argument vectors.

var (
	accountPattern = lazyregexp.New(`^[a-z][a-z0-9]{2,15}$`)
	sitePattern    = lazyregexp.New(`^[a-z]([a-z0-9-]{0,30}[a-z0-9])?$`)
	releasePattern = lazyregexp.New(`^r[0-9]{1,9}$`)
	gitRefPattern  = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	commitPattern  = lazyregexp.New(`^[0-9a-f]{7,64}$`)
)

// SiteDir names a site's directory by its account and name, which is how
// operations check it is one: /srv/racksail/accounts/<account>/sites/<name>.
type SiteDir struct {
	Account string `json:"account" doc:"The account the site belongs to, whose user the site runs as"`
	Name    string `json:"name" doc:"The site's short name"`
	// Sub is a directory below the site's, such as previews/<branch>.
	Sub string `json:"sub,omitempty" doc:"A directory below the site's, for previews"`
}

// Validate checks the account and the site.
func (d SiteDir) Validate() error {
	if !accountPattern.MatchString(d.Account) {
		return fmt.Errorf("account %q", d.Account)
	}
	if !sitePattern.MatchString(d.Name) {
		return fmt.Errorf("site %q", d.Name)
	}
	if d.Sub != "" {
		if c, err := cleanRelative(d.Sub); err != nil || c != d.Sub || !strings.HasPrefix(d.Sub, "previews/") {
			return fmt.Errorf("sub-directory %q must be a preview's", d.Sub)
		}
	}
	return nil
}

// Path is the directory.
func (d SiteDir) Path() string {
	p := siteDirOf(d.Account, d.Name)
	if d.Sub != "" {
		p = path.Join(p, d.Sub)
	}
	return p
}

// owner is the account's user and group, which the site's files belong to.
func (d SiteDir) owner() system.Owner { return system.Owner{User: d.Account, Group: d.Account} }

// files returns a view of the site's directory that follows no link the
// account planted.
func (d SiteDir) files(env *agent.Env) system.Files { return env.System.Files.Beneath(d.Path()) }

// checkAccountUser makes sure the account's user exists and is an
// account's, never root or a system user.
func checkAccountUser(ctx context.Context, env *agent.Env, name string) error {
	u, err := env.System.Users.LookupUser(ctx, name)
	if err != nil {
		return fmt.Errorf("the account's user %s: %w", name, err)
	}
	if u.UID < system.AccountUIDMin || u.UID > system.AccountUIDMax {
		return fmt.Errorf("%s isn't an account's user: %w", name, system.ErrInvalid)
	}
	return nil
}

// Sandboxed runs.

// SandboxRun is a program run as an account in its site's sandbox, in a
// transient unit with a build's limits.
type SandboxRun struct {
	Site SiteDir `json:"site" doc:"The site the program runs for"`
	// Dir is where it runs, relative to the site's directory.
	Dir string `json:"dir,omitempty" doc:"Where it runs, relative to the site's directory"`
	// Argv is the program and its arguments; the program is absolute.
	Argv []string `json:"argv" doc:"The program and its arguments"`
	// Env adds variables; EnvFile is the site's environment.
	Env     map[string]string `json:"env,omitempty" doc:"More environment variables"`
	EnvFile string            `json:"envFile,omitempty" doc:"The site's environment file"`
	// ReadOnly are the runtime directories the program reads.
	ReadOnly   []string      `json:"readOnly,omitempty" doc:"Runtime directories bound read-only"`
	MemoryMB   int           `json:"memoryMB,omitempty" doc:"The memory it may use, in MiB"`
	CPUPercent int           `json:"cpuPercent,omitempty" doc:"The CPU time it may use"`
	Timeout    time.Duration `json:"timeout,omitempty" doc:"How long it may run"`
	JIT        bool          `json:"jit,omitempty" doc:"Whether it needs writable, executable memory"`
	Legacy     bool          `json:"legacy,omitempty" doc:"Whether it gets the strictest sandbox"`
}

// programRoots are where programs that run in a sandbox may come from,
// besides the site's own directory.
var programRoots = []string{"/usr/bin/", "/usr/sbin/", "/usr/local/bin/", "/bin/", system.RuntimesDir + "/"}

// Validate checks the run.
func (r SandboxRun) Validate() error {
	if err := r.Site.Validate(); err != nil {
		return err
	}
	if _, err := cleanRelative(r.Dir); err != nil {
		return err
	}
	if len(r.Argv) == 0 || len(r.Argv) > 512 {
		return fmt.Errorf("a run needs a program and at most 511 arguments")
	}
	prog := r.Argv[0]
	if !path.IsAbs(prog) || path.Clean(prog) != prog {
		return fmt.Errorf("program %q must be absolute", prog)
	}
	inSite := strings.HasPrefix(prog, r.Site.Path()+"/")
	if !inSite && !slices.ContainsFunc(programRoots, func(root string) bool { return strings.HasPrefix(prog, root) }) {
		return fmt.Errorf("program %s isn't the site's or one of the system's", prog)
	}
	for _, a := range r.Argv {
		if strings.ContainsRune(a, 0) || len(a) > 32<<10 {
			return fmt.Errorf("an argument is too long or has a NUL byte")
		}
	}
	for k, v := range r.Env {
		if !envKeyPattern.MatchString(k) || strings.ContainsAny(v, "\x00\n\r") {
			return fmt.Errorf("environment variable %q", k)
		}
	}
	if r.EnvFile != "" {
		if err := system.CheckEnvironmentFile(r.EnvFile); err != nil {
			return err
		}
	}
	for _, p := range r.ReadOnly {
		if !strings.HasPrefix(p, system.RuntimesDir+"/") || path.Clean(p) != p {
			return fmt.Errorf("read-only path %q must be a runtime's", p)
		}
	}
	if r.MemoryMB < 0 || r.MemoryMB > 1<<20 || r.CPUPercent < 0 || r.CPUPercent > 409600 || r.Timeout < 0 || r.Timeout > 24*time.Hour {
		return fmt.Errorf("the run's limits are out of range")
	}
	return nil
}

// systemdRun is the argument vector that runs r in a transient unit.
func (r SandboxRun) systemdRun(unit string) ([]string, error) {
	// The processes of a build may talk to each other over a port, as those
	// of Next.js's do.
	box := system.Sandbox{
		User: r.Site.Account, Group: r.Site.Account, BindPaths: []string{r.Site.Path()},
		BindReadOnlyPaths: r.ReadOnly, Hidden: []string{spoolDir}, AnyFreePort: true, AllowWriteExecute: r.JIT, Legacy: r.Legacy,
	}
	entries, err := box.Entries()
	if err != nil {
		return nil, err
	}
	mem, cpu, timeout := r.MemoryMB, r.CPUPercent, r.Timeout
	if mem == 0 {
		mem = 2048
	}
	if cpu == 0 {
		cpu = 100
	}
	if timeout == 0 {
		timeout = 20 * time.Minute
	}
	// A $ in a command is the program's, such as a variable of the code
	// php -r runs, which systemd would otherwise take for one of its own.
	args := []string{"--wait", "--pipe", "--collect", "--quiet", "--expand-environment=no", "--service-type=exec", "--unit=" + unit,
		"--uid=" + r.Site.Account, "--gid=" + r.Site.Account, "--working-directory=" + path.Join(r.Site.Path(), r.Dir),
		"--slice=" + system.AccountSlice(r.Site.Account), "--nice=10"}
	for _, e := range entries {
		if e.Key == "User" || e.Key == "Group" {
			continue
		}
		args = append(args, "--property="+e.Key+"="+e.Value)
	}
	args = append(args, "--property=MemoryMax="+strconv.Itoa(mem)+"M", "--property=CPUQuota="+strconv.Itoa(cpu)+"%",
		"--property=TasksMax=1024", "--property=RuntimeMaxSec="+system.Seconds(timeout), "--property=IOWeight=50")
	if r.EnvFile != "" {
		args = append(args, "--property=EnvironmentFile=-"+r.EnvFile)
	}
	for _, k := range sortedKeys(r.Env) {
		args = append(args, "--setenv="+k+"="+r.Env[k])
	}
	args = append(args, "--")
	return append(args, r.Argv...), nil
}

// runUnit names a transient unit of a site.
func runUnit(site SiteDir) string {
	var b [4]byte
	rand.Read(b[:])
	return "racksail-run-" + site.Account + "-" + site.Name + "-" + hex.EncodeToString(b[:]) + ".service"
}

// runSandboxed runs a program in the site's sandbox and returns what it
// printed.
func runSandboxed(ctx context.Context, env *agent.Env, r SandboxRun) (system.Output, error) {
	if err := checkAccountUser(ctx, env, r.Site.Account); err != nil {
		return system.Output{}, err
	}
	argv, err := r.systemdRun(runUnit(r.Site))
	if err != nil {
		return system.Output{}, err
	}
	timeout := r.Timeout
	if timeout == 0 {
		timeout = 20 * time.Minute
	}
	return env.System.Exec.Run(ctx, system.Command{Path: "/usr/bin/systemd-run", Args: argv, Timeout: timeout + time.Minute})
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// RunOutput is what a run printed.
type RunResult struct {
	ExitCode int    `json:"exitCode" doc:"How the program exited"`
	Output   string `json:"output" doc:"What it printed, the last 64 KiB at most"`
}

// tail keeps the end of what a program printed.
func tail(out system.Output) string {
	b := append(append([]byte{}, out.Stdout...), out.Stderr...)
	if len(b) > 64<<10 {
		b = b[len(b)-64<<10:]
	}
	return string(b)
}

// RunTool runs one tool in a site's sandbox and returns what it printed,
// failing or not.
var RunTool = agent.Register(agent.Def[SandboxRun, RunResult]{
	Name:    "web.RunTool",
	Summary: "Run a tool in a site's sandbox",
	Description: "Runs a program as the site's account in a transient unit with the site's sandbox and a build's limits, " +
		"such as WP-CLI, Composer or npm, and returns its exit status and what it printed.",
	Effects: func(in SandboxRun) []system.Effect {
		return []system.Effect{{Type: system.EffectProcess, Action: "run", Target: path.Base(in.Argv[0]), Detail: strings.Join(in.Argv[1:], " ")}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SandboxRun) (RunResult, error) {
		if env.Check {
			return RunResult{}, nil
		}
		out, err := runSandboxed(ctx, env, in)
		var exit *system.ExitError
		if errors.As(err, &exit) {
			return RunResult{ExitCode: exit.ExitCode, Output: tail(out)}, nil
		}
		if err != nil {
			return RunResult{}, err
		}
		return RunResult{Output: tail(out)}, nil
	},
})

// Releases.

// CheckoutInput fetches a commit of a site's repository into a new
// release.
type CheckoutInput struct {
	Site    SiteDir `json:"site" doc:"The site"`
	Release string  `json:"release" doc:"The release to fill"`
	URL     string  `json:"url" doc:"The repository"`
	Ref     string  `json:"ref" doc:"The branch, tag or commit"`
	// Path is the repository's directory that holds the site.
	Path string `json:"path,omitempty" doc:"The repository's directory that holds the site"`
	// Key says the site's deploy key reads the repository.
	Key bool `json:"key,omitempty" doc:"Whether the site's deploy key reads the repository"`
}

// Validate checks the input.
func (in CheckoutInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if !releasePattern.MatchString(in.Release) {
		return fmt.Errorf("release %q", in.Release)
	}
	if err := checkGitURL(in.URL); err != nil {
		return err
	}
	if !gitRefPattern.MatchString(in.Ref) || strings.Contains(in.Ref, "..") {
		return fmt.Errorf("ref %q", in.Ref)
	}
	_, err := cleanRelative(in.Path)
	return err
}

// Commit describes a commit a release was built from.
type Commit struct {
	Commit  string `json:"commit" doc:"The commit"`
	Author  string `json:"author,omitempty" doc:"Who made it"`
	Message string `json:"message,omitempty" doc:"Its subject line"`
}

// gitEnv is the environment git runs with: the site's own home, and the
// deploy key when there is one, checking the host's key the first time.
func gitEnv(site SiteDir, key bool) map[string]string {
	dir := site.Path()
	env := map[string]string{"HOME": path.Join(dir, ".home"), "GIT_TERMINAL_PROMPT": "0"}
	if key {
		env["GIT_SSH_COMMAND"] = "ssh -i " + path.Join(dir, ".racksail", "deploy_key") + " -o IdentitiesOnly=yes " +
			"-o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=" + path.Join(dir, ".racksail", "known_hosts")
	}
	return env
}

// Checkout fetches a commit into a new release.
var Checkout = agent.Register(agent.Def[CheckoutInput, Commit]{
	Name:    "web.Checkout",
	Summary: "Fetch a commit into a new release",
	Description: "Fetches the site's repository into its cache, as the site's account in its sandbox, and writes the files of " +
		"one commit into a new release directory.",
	Effects: func(in CheckoutInput) []system.Effect {
		return []system.Effect{{Type: system.EffectDownload, Action: "fetch", Target: path.Join(in.Site.Path(), "releases", in.Release), Source: in.URL, Detail: in.Ref}}
	},
	Run: func(ctx context.Context, env *agent.Env, in CheckoutInput) (Commit, error) {
		// The repository's cache is the site's, which its previews share,
		// so git runs with the whole site's directory.
		root := SiteDir{Account: in.Site.Account, Name: in.Site.Name}
		files := root.files(env)
		release := path.Join(in.Site.Path(), "releases", in.Release)
		if _, err := files.Stat(ctx, path.Join(release, ".racksail-release.json")); err == nil {
			meta, err := readReleaseMeta(ctx, files, release)
			return Commit{Commit: meta.Commit, Author: meta.Author, Message: meta.Message}, err
		}
		if env.Check {
			return Commit{}, nil
		}
		repo := path.Join(root.Path(), ".racksail", "repo")
		git := func(args ...string) (system.Output, error) {
			return runSandboxed(ctx, env, SandboxRun{Site: root, Argv: append([]string{"/usr/bin/git"}, args...), Env: gitEnv(root, in.Key), Timeout: 15 * time.Minute})
		}
		if _, err := files.Stat(ctx, path.Join(repo, "HEAD")); errors.Is(err, system.ErrNotFound) {
			if _, err := git("clone", "--bare", "--quiet", "--", in.URL, repo); err != nil {
				return Commit{}, fmt.Errorf("cloning the repository: %w", err)
			}
		} else if err != nil {
			return Commit{}, err
		}
		gitDir := "--git-dir=" + repo
		if _, err := git(gitDir, "fetch", "--quiet", "--prune", "--tags", "--force", "--", in.URL, "+refs/heads/*:refs/heads/*"); err != nil {
			return Commit{}, fmt.Errorf("fetching the repository: %w", err)
		}
		out, err := git(gitDir, "rev-parse", "--verify", "--quiet", "--end-of-options", in.Ref+"^{commit}")
		if err != nil {
			return Commit{}, fmt.Errorf("the repository has no branch, tag or commit %s", in.Ref)
		}
		commit := strings.TrimSpace(string(out.Stdout))
		if !commitPattern.MatchString(commit) {
			return Commit{}, fmt.Errorf("git answered %q for %s", commit, in.Ref)
		}
		info, err := git(gitDir, "log", "-1", "--format=%an%x00%s", commit)
		if err != nil {
			return Commit{}, err
		}
		author, message, _ := strings.Cut(strings.TrimSpace(string(info.Stdout)), "\x00")
		staging := release + ".checkout"
		if err := files.RemoveAll(ctx, staging); err != nil && !errors.Is(err, system.ErrNotFound) {
			return Commit{}, err
		}
		if err := mkdirAll(ctx, files, path.Dir(staging), root.owner()); err != nil {
			return Commit{}, err
		}
		if err := files.Mkdir(ctx, staging, 0o750, root.owner()); err != nil {
			return Commit{}, err
		}
		if _, err := git(gitDir, "--work-tree="+staging, "-c", "core.hooksPath=/dev/null", "checkout", "--quiet", "--force", commit, "--", "."); err != nil {
			return Commit{}, fmt.Errorf("writing the commit's files: %w", err)
		}
		from := staging
		if in.Path != "" {
			from = path.Join(staging, in.Path)
		}
		if err := files.Rename(ctx, from, release); err != nil {
			return Commit{}, fmt.Errorf("the repository has no directory %s: %w", in.Path, err)
		}
		if err := files.RemoveAll(ctx, staging); err != nil && !errors.Is(err, system.ErrNotFound) {
			return Commit{}, err
		}
		c := Commit{Commit: commit, Author: author, Message: message}
		data, _ := json.Marshal(c)
		if err := files.WriteFile(ctx, path.Join(release, ".racksail-commit.json"), data, 0o644, system.Owner{}); err != nil {
			return Commit{}, err
		}
		return c, nil
	},
})

// CopyTreeInput copies a directory within an account's sites.
type CopyTreeInput struct {
	// From and To are directories of sites of one account.
	Account string `json:"account" doc:"The account both directories belong to"`
	From    string `json:"from" doc:"The directory copied"`
	To      string `json:"to" doc:"Where it goes; it must not exist yet unless Merge is set"`
	// Merge copies into a directory that exists, replacing files.
	Merge bool `json:"merge,omitempty" doc:"Copy into a directory that exists, replacing files"`
	// IfExists does nothing when From doesn't exist.
	IfExists bool `json:"ifExists,omitempty" doc:"Do nothing when the source doesn't exist"`
	// Replace puts a complete copy in To's place in one step, for a site
	// whose files are edited in place.
	Replace bool `json:"replace,omitempty" doc:"Replace what is at the destination with the copy once it is complete"`
}

// Validate checks both directories are inside the account's sites.
func (in CopyTreeInput) Validate() error {
	if !accountPattern.MatchString(in.Account) {
		return fmt.Errorf("account %q", in.Account)
	}
	root := path.Join(system.AccountDir(in.Account), "sites") + "/"
	for _, p := range []string{in.From, in.To} {
		if !strings.HasPrefix(p, root) || path.Clean(p) != p {
			return fmt.Errorf("%q isn't inside the account's sites", p)
		}
	}
	if in.From == in.To || strings.HasPrefix(in.To, in.From+"/") {
		return fmt.Errorf("a directory can't be copied into itself")
	}
	return nil
}

// CopyTree copies a directory of a site, never following a link.
var CopyTree = agent.Register(agent.Def[CopyTreeInput, agent.Result]{
	Name:    "web.CopyTree",
	Summary: "Copy a site's directory",
	Description: "Copies a directory within an account's sites, such as a staging site's live release into a new release of " +
		"production, keeping links as links and the account as the owner.",
	Effects: func(in CopyTreeInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "copy", Target: in.To, Source: in.From}}
	},
	Run: func(ctx context.Context, env *agent.Env, in CopyTreeInput) (agent.Result, error) {
		root := path.Join(system.AccountDir(in.Account), "sites")
		files := env.System.Files.Beneath(root)
		info, err := files.Stat(ctx, in.From)
		switch {
		case errors.Is(err, system.ErrNotFound) && in.IfExists:
			return agent.Unchanged(), nil
		case err != nil:
			return agent.Result{}, err
		case info.IsSymlink():
			// A release is reached through the current link; copy what it
			// points to, as long as that is the account's.
			target := info.Target
			if !path.IsAbs(target) {
				target = path.Join(path.Dir(in.From), target)
			}
			if !strings.HasPrefix(target, root+"/") {
				return agent.Result{}, fmt.Errorf("%s points outside the account's sites", in.From)
			}
			in.From = target
		}
		if _, err := files.Stat(ctx, in.To); err == nil && !in.Merge && !in.Replace {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "copy", Target: in.To, Source: in.From}
		if env.Check {
			return agent.Changed(effect), nil
		}
		owner := system.Owner{User: in.Account, Group: in.Account}
		if !in.Replace {
			if err := copyTree(ctx, files, in.From, in.To, owner); err != nil {
				return agent.Result{}, err
			}
			return agent.Changed(effect), nil
		}
		// The copy is made beside the destination and swapped in, so
		// visitors see the old files or the new ones, never half of each.
		next, old := in.To+".racksail-next", in.To+".racksail-old"
		for _, p := range []string{next, old} {
			if err := files.RemoveAll(ctx, p); err != nil && !errors.Is(err, system.ErrNotFound) {
				return agent.Result{}, err
			}
		}
		if err := copyTree(ctx, files, in.From, next, owner); err != nil {
			return agent.Result{}, err
		}
		if err := files.Rename(ctx, in.To, old); err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		if err := files.Rename(ctx, next, in.To); err != nil {
			return agent.Result{}, err
		}
		if err := files.RemoveAll(ctx, old); err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// copyTree copies a directory recursively through a view that follows no
// link, recreating links as they are.
func copyTree(ctx context.Context, files system.Files, from, to string, owner system.Owner) error {
	info, err := files.Stat(ctx, from)
	if err != nil {
		return err
	}
	switch {
	case info.IsSymlink():
		return files.Symlink(ctx, info.Target, to)
	case info.IsDir():
		if err := files.Mkdir(ctx, to, info.Perm()|0o700, owner); err != nil && !errors.Is(err, system.ErrExists) {
			return err
		}
		entries, err := files.ReadDir(ctx, from)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := path.Base(e.Path)
			if err := copyTree(ctx, files, path.Join(from, name), path.Join(to, name), owner); err != nil {
				return err
			}
		}
		return nil
	case info.Mode.IsRegular():
		r, err := files.Open(ctx, from)
		if err != nil {
			return err
		}
		defer r.Close()
		return files.WriteFrom(ctx, to, r, info.Perm(), owner)
	}
	// Devices, sockets and pipes aren't a site's files.
	return nil
}

// LinkSharedInput links a release's shared paths to the site's shared
// directory.
type LinkSharedInput struct {
	Site    SiteDir  `json:"site" doc:"The site"`
	Release string   `json:"release" doc:"The release"`
	Paths   []string `json:"paths" doc:"The paths kept from one release to the next"`
}

// Validate checks the input.
func (in LinkSharedInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if !releasePattern.MatchString(in.Release) {
		return fmt.Errorf("release %q", in.Release)
	}
	for _, p := range in.Paths {
		if c, err := cleanRelative(p); err != nil || c == "" || c != p {
			return fmt.Errorf("shared path %q", p)
		}
	}
	return nil
}

// LinkShared puts a site's shared paths in a release as links.
var LinkShared = agent.Register(agent.Def[LinkSharedInput, agent.Result]{
	Name:    "web.LinkShared",
	Summary: "Link a release's shared paths",
	Description: "Replaces each shared path of a release, such as uploads, with a link to the site's shared directory, " +
		"moving what the first release brings there.",
	Effects: func(in LinkSharedInput) []system.Effect {
		var out []system.Effect
		for _, p := range in.Paths {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "link", Target: path.Join(in.Site.Path(), "releases", in.Release, p)})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in LinkSharedInput) (agent.Result, error) {
		files := in.Site.files(env)
		dir := in.Site.Path()
		var effects []system.Effect
		for _, p := range in.Paths {
			inRelease := path.Join(dir, "releases", in.Release, p)
			shared := path.Join(dir, "shared", p)
			target, err := relativeTarget(path.Dir(inRelease), shared)
			if err != nil {
				return agent.Result{}, err
			}
			info, err := files.Stat(ctx, inRelease)
			if err == nil && info.IsSymlink() && info.Target == target {
				continue
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "link", Target: inRelease})
			if env.Check {
				continue
			}
			if err := mkdirAll(ctx, files, path.Dir(shared), in.Site.owner()); err != nil {
				return agent.Result{}, err
			}
			_, sharedErr := files.Stat(ctx, shared)
			switch {
			case errors.Is(sharedErr, system.ErrNotFound) && err == nil:
				// The first release brings what is shared from now on.
				if err := files.Rename(ctx, inRelease, shared); err != nil {
					return agent.Result{}, err
				}
			case errors.Is(sharedErr, system.ErrNotFound):
				if err := files.Mkdir(ctx, shared, 0o750, in.Site.owner()); err != nil {
					return agent.Result{}, err
				}
			case err == nil:
				if err := files.RemoveAll(ctx, inRelease); err != nil {
					return agent.Result{}, err
				}
			}
			if err := mkdirAll(ctx, files, path.Dir(inRelease), in.Site.owner()); err != nil {
				return agent.Result{}, err
			}
			if err := files.Symlink(ctx, target, inRelease); err != nil {
				return agent.Result{}, err
			}
			if err := files.Chown(ctx, inRelease, in.Site.owner()); err != nil && !errors.Is(err, system.ErrInvalid) {
				return agent.Result{}, err
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effects...), nil
	},
})

// relativeTarget is the relative link from a directory to a path, so links
// keep working wherever the site's directory is seen from.
func relativeTarget(fromDir, to string) (string, error) {
	from := strings.Split(strings.Trim(fromDir, "/"), "/")
	dest := strings.Split(strings.Trim(to, "/"), "/")
	i := 0
	for i < len(from) && i < len(dest) && from[i] == dest[i] {
		i++
	}
	parts := make([]string, 0, len(from)-i+len(dest)-i)
	for range from[i:] {
		parts = append(parts, "..")
	}
	parts = append(parts, dest[i:]...)
	if len(parts) == 0 {
		return "", fmt.Errorf("%s links to itself", to)
	}
	return strings.Join(parts, "/"), nil
}

// mkdirAll creates a directory and those missing above it. Only a missing
// directory sends it up a level: a parent the view can't see is an error,
// where climbing on would never end.
func mkdirAll(ctx context.Context, files system.Files, dir string, owner system.Owner) error {
	_, err := files.Stat(ctx, dir)
	if err == nil {
		return nil
	}
	parent := path.Dir(dir)
	if !errors.Is(err, system.ErrNotFound) || parent == dir {
		return err
	}
	if err := mkdirAll(ctx, files, parent, owner); err != nil {
		return err
	}
	if err := files.Mkdir(ctx, dir, 0o750, owner); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// releaseMeta is what a release records about itself.
type releaseMeta struct {
	ID        string    `json:"id"`
	Source    string    `json:"source,omitempty"`
	Ref       string    `json:"ref,omitempty"`
	Commit    string    `json:"commit,omitempty"`
	Author    string    `json:"author,omitempty"`
	Message   string    `json:"message,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	Framework string    `json:"framework,omitempty"`
}

func readReleaseMeta(ctx context.Context, files system.Files, release string) (releaseMeta, error) {
	var m releaseMeta
	data, err := files.ReadFile(ctx, path.Join(release, ".racksail-release.json"), 64<<10)
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(data, &m)
}

// BuildInput builds a release, or runs a deploy's hooks in it.
type BuildInput struct {
	Run SandboxRun `json:"run" doc:"How the commands run: the site, its environment and the build's limits"`
	// Release is the release the commands run in.
	Release string `json:"release" doc:"The release"`
	// Commands are the site's own; without any, a build runs the
	// framework's, worked out from the release's files when the site's
	// framework is auto.
	Commands [][]string `json:"commands,omitempty" doc:"The commands, each the program and its arguments"`
	// Framework is the preset whose build runs when there are no commands.
	Framework string `json:"framework,omitempty" doc:"The framework preset whose build runs when there are no commands; auto to detect it"`
	// Programs resolve the commands' programs, such as php or composer.
	Programs map[string][]string `json:"programs,omitempty" doc:"How the commands' programs are run, by name"`
	// Root is the directory served, relative to the release, for WP-CLI.
	Root string `json:"root,omitempty" doc:"The directory served, relative to the release"`
	// Copies run after the commands, when their source exists.
	Copies []CopyRule `json:"copies,omitempty" doc:"Directories copied after the build"`
	// Log is the deploy log the output goes to, relative to the site's
	// logs.
	Log  string `json:"log,omitempty" doc:"The deploy log, under the site's logs"`
	What string `json:"what,omitempty" enum:"build,before,after,clone" doc:"What the commands are, for the log"`
}

// Validate checks the input.
func (in BuildInput) Validate() error {
	if !releasePattern.MatchString(in.Release) && in.Release != "live" {
		return fmt.Errorf("release %q", in.Release)
	}
	probe := in.Run
	probe.Argv = []string{"/usr/bin/true"}
	if err := probe.Validate(); err != nil {
		return err
	}
	for _, c := range in.Commands {
		if len(c) == 0 {
			return fmt.Errorf("an empty command")
		}
	}
	for name, argv := range in.Programs {
		if len(argv) == 0 || !path.IsAbs(argv[0]) || !slices.ContainsFunc(programRoots, func(r string) bool { return strings.HasPrefix(argv[0], r) }) {
			return fmt.Errorf("program %s", name)
		}
	}
	if in.Log != "" && !regexp.MustCompile(`^deploy-r[0-9]{1,9}\.log$`).MatchString(in.Log) {
		return fmt.Errorf("log %q", in.Log)
	}
	if _, err := cleanRelative(in.Root); err != nil {
		return err
	}
	for _, c := range in.Copies {
		for _, p := range []string{c.From, c.To} {
			if x, err := cleanRelative(p); err != nil || x == "" {
				return fmt.Errorf("copy %q", p)
			}
		}
	}
	return nil
}

// BuildResult is what a build ran.
type BuildResult struct {
	Detection Detection `json:"detection" doc:"What the release's files look like"`
	Commands  []string  `json:"commands,omitempty" doc:"The commands that ran"`
	Output    string    `json:"output,omitempty" doc:"What they printed, the last 64 KiB at most"`
}

// releaseDirOf is a release's directory, or the live files.
func releaseDirOf(site SiteDir, release string) string {
	if release == "live" {
		return path.Join(site.Path(), "current")
	}
	return path.Join(site.Path(), "releases", release)
}

// Build runs a release's build or hooks in the site's sandbox.
var Build = agent.Register(agent.Def[BuildInput, BuildResult]{
	Name:    "web.Build",
	Summary: "Build a release",
	Description: "Runs a release's build commands, or its deploy hooks, one after another as the site's account in transient " +
		"units with the site's sandbox and the build's limits, and keeps what they print in the site's deploy log.",
	Effects: func(in BuildInput) []system.Effect {
		return []system.Effect{{Type: system.EffectProcess, Action: "run", Target: in.What + " of " + in.Release, Detail: path.Join(in.Run.Site.Path(), "releases", in.Release)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in BuildInput) (BuildResult, error) {
		files := in.Run.Site.files(env)
		dir := releaseDirOf(in.Run.Site, in.Release)
		var res BuildResult
		facts, err := inspectFiles(ctx, files, dir)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return res, err
		}
		res.Detection = detect(facts)
		commands := in.Commands
		if len(commands) == 0 && in.What == "build" {
			framework := in.Framework
			if framework == "auto" {
				framework = res.Detection.Framework
			}
			if p, ok := presetByID(framework); ok && p.build != nil {
				for _, line := range p.build(facts) {
					words, err := checkCommand(line)
					if err != nil {
						return res, err
					}
					commands = append(commands, words)
				}
			}
			if p, ok := presetByID(framework); ok {
				in.Copies = append(slices.Clone(p.Copies), in.Copies...)
			}
		}
		if env.Check {
			return res, nil
		}
		var log bytes.Buffer
		defer func() {
			if in.Log != "" && log.Len() > 0 {
				appendLog(ctx, files, path.Join(in.Run.Site.Path(), "logs", in.Log), log.Bytes(), in.Run.Site.owner())
			}
		}()
		rel, _ := relativeTarget(in.Run.Site.Path(), dir)
		for _, words := range commands {
			argv := resolveProgram(words, dir, in.Programs, path.Join(dir, in.Root))
			fmt.Fprintf(&log, "$ %s\n", strings.Join(words, " "))
			run := in.Run
			run.Dir, run.Argv = rel, argv
			out, err := runSandboxed(ctx, env, run)
			log.Write(out.Stdout)
			log.Write(out.Stderr)
			res.Commands = append(res.Commands, strings.Join(words, " "))
			res.Output = tail(system.Output{Stdout: log.Bytes()})
			if err != nil {
				fmt.Fprintf(&log, "%s failed: %v\n", words[0], err)
				return res, fmt.Errorf("%s: %w", strings.Join(words, " "), err)
			}
		}
		for _, c := range in.Copies {
			from, to := path.Join(dir, c.From), path.Join(dir, c.To)
			if _, err := files.Stat(ctx, from); err != nil {
				continue
			}
			if err := files.RemoveAll(ctx, to); err != nil && !errors.Is(err, system.ErrNotFound) {
				return res, err
			}
			if err := mkdirAll(ctx, files, path.Dir(to), in.Run.Site.owner()); err != nil {
				return res, err
			}
			if err := copyTree(ctx, files, from, to, in.Run.Site.owner()); err != nil {
				return res, err
			}
			fmt.Fprintf(&log, "copied %s to %s\n", c.From, c.To)
		}
		return res, nil
	},
})

// resolveProgram turns a command's program into what runs: a path within
// the release, a program the site's runtime provides, or the system's.
func resolveProgram(words []string, dir string, programs map[string][]string, root string) []string {
	prog, rest := words[0], words[1:]
	switch {
	case strings.HasPrefix(prog, "/"):
		return words
	case strings.Contains(prog, "/"):
		return append([]string{path.Join(dir, prog)}, rest...)
	}
	if argv, ok := programs[prog]; ok {
		out := slices.Clone(argv)
		if prog == "wp" {
			out = append(out, "--path="+root)
		}
		if prog == "artisan" {
			out = append(out, path.Join(dir, "artisan"))
		}
		return append(out, rest...)
	}
	return append([]string{"/usr/bin/" + prog}, rest...)
}

// appendLog adds to a deploy log, which belongs to the account.
func appendLog(ctx context.Context, files system.Files, name string, data []byte, owner system.Owner) {
	old, _ := files.ReadFile(ctx, name, 8<<20)
	if len(old)+len(data) > 8<<20 {
		old = old[min(len(old), len(data)):]
	}
	_ = files.WriteFile(ctx, name, append(old, data...), 0o640, owner)
}

// FinishReleaseInput marks a release complete.
type FinishReleaseInput struct {
	Site      SiteDir `json:"site" doc:"The site"`
	Release   string  `json:"release" doc:"The release"`
	Source    string  `json:"source,omitempty" doc:"Where it came from"`
	Ref       string  `json:"ref,omitempty" doc:"The branch or tag"`
	Message   string  `json:"message,omitempty" doc:"What was said when deploying"`
	Framework string  `json:"framework,omitempty" doc:"The framework it was built as"`
}

// Validate checks the input.
func (in FinishReleaseInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if !releasePattern.MatchString(in.Release) {
		return fmt.Errorf("release %q", in.Release)
	}
	if len(in.Message) > 2000 || len(in.Ref) > 200 {
		return fmt.Errorf("the release's message or ref is too long")
	}
	return nil
}

// FinishRelease records a release as complete, so it may go live.
var FinishRelease = agent.Register(agent.Def[FinishReleaseInput, agent.Result]{
	Name:        "web.FinishRelease",
	Summary:     "Mark a release complete",
	Description: "Writes what a release is next to its files, which marks it complete and ready to go live.",
	Effects: func(in FinishReleaseInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: path.Join(in.Site.Path(), "releases", in.Release, ".racksail-release.json")}}
	},
	Run: func(ctx context.Context, env *agent.Env, in FinishReleaseInput) (agent.Result, error) {
		files := in.Site.files(env)
		release := path.Join(in.Site.Path(), "releases", in.Release)
		name := path.Join(release, ".racksail-release.json")
		if _, err := files.Stat(ctx, name); err == nil {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: name}
		if env.Check {
			return agent.Changed(effect), nil
		}
		meta := releaseMeta{ID: in.Release, Source: in.Source, Ref: in.Ref, Message: in.Message, Framework: in.Framework, CreatedAt: time.Now().UTC()}
		if in.Source == "git" {
			if c, err := readCheckout(ctx, files, release); err == nil {
				meta.Commit, meta.Author = c.Commit, c.Author
				if meta.Message == "" {
					meta.Message = c.Message
				}
			}
		}
		data, _ := json.MarshalIndent(meta, "", "  ")
		if err := files.WriteFile(ctx, name, data, 0o644, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// readCheckout reads the commit a checkout recorded in the release's git
// metadata file, when there is one.
func readCheckout(ctx context.Context, files system.Files, release string) (Commit, error) {
	var c Commit
	data, err := files.ReadFile(ctx, path.Join(release, ".racksail-commit.json"), 16<<10)
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(data, &c)
}

// SwitchInput makes a release live.
type SwitchInput struct {
	Site    SiteDir `json:"site" doc:"The site"`
	Release string  `json:"release" doc:"The release to make live"`
	// IfReady leaves the live release alone when the one asked for isn't
	// complete yet, as when a deploy is still building it.
	IfReady bool `json:"ifReady,omitempty" doc:"Keep the live release when this one isn't complete yet"`
}

// Validate checks the input.
func (in SwitchInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if !releasePattern.MatchString(in.Release) {
		return fmt.Errorf("release %q", in.Release)
	}
	return nil
}

// SwitchResult says which release is live.
type SwitchResult struct {
	agent.Result
	Live string `json:"live,omitempty" doc:"The release that is live"`
}

// SwitchRelease points a site's current link at a release in one step.
var SwitchRelease = agent.Register(agent.Def[SwitchInput, SwitchResult]{
	Name:    "web.SwitchRelease",
	Summary: "Make a release live",
	Description: "Points the site's current link at a complete release, replacing the link in one step so requests see the " +
		"old release or the new one, never a mix.",
	Effects: func(in SwitchInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "link", Target: path.Join(in.Site.Path(), "current"), Detail: in.Release}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SwitchInput) (SwitchResult, error) {
		files := in.Site.files(env)
		dir := in.Site.Path()
		current := path.Join(dir, "current")
		target := path.Join("releases", in.Release)
		live := ""
		if info, err := files.Stat(ctx, current); err == nil && info.IsSymlink() {
			live = path.Base(info.Target)
			if info.Target == target {
				return SwitchResult{Live: live}, nil
			}
		}
		if _, err := files.Stat(ctx, path.Join(dir, target, ".racksail-release.json")); err != nil {
			if in.IfReady {
				return SwitchResult{Live: live}, nil
			}
			return SwitchResult{}, fmt.Errorf("release %s isn't complete: %w", in.Release, system.ErrNotFound)
		}
		effect := system.Effect{Type: system.EffectFile, Action: "link", Target: current, Detail: in.Release}
		if env.Check {
			return SwitchResult{Result: agent.Changed(effect), Live: in.Release}, nil
		}
		next := current + ".next"
		_ = files.Remove(ctx, next)
		if err := files.Symlink(ctx, target, next); err != nil {
			return SwitchResult{}, err
		}
		if err := files.Rename(ctx, next, current); err != nil {
			return SwitchResult{}, err
		}
		return SwitchResult{Result: agent.Changed(effect), Live: in.Release}, nil
	},
})

// ListReleasesInput names a site.
type ListReleasesInput struct {
	Site SiteDir `json:"site" doc:"The site"`
}

// Validate checks the site.
func (in ListReleasesInput) Validate() error { return in.Site.Validate() }

// ReleaseList lists a site's releases.
type ReleaseList struct {
	Releases []Release `json:"releases" doc:"The releases, newest first"`
	Live     string    `json:"live,omitempty" doc:"The live release"`
}

// ListReleases lists the releases kept for a site.
var ListReleases = agent.Register(agent.Def[ListReleasesInput, ReleaseList]{
	Name:        "web.ListReleases",
	Summary:     "List a site's releases",
	Description: "Lists the releases kept in the site's directory, newest first, with what each records about itself.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in ListReleasesInput) (ReleaseList, error) {
		files := in.Site.files(env)
		dir := in.Site.Path()
		out := ReleaseList{Releases: []Release{}}
		if info, err := files.Stat(ctx, path.Join(dir, "current")); err == nil && info.IsSymlink() {
			out.Live = path.Base(info.Target)
		}
		entries, err := files.ReadDir(ctx, path.Join(dir, "releases"))
		if errors.Is(err, system.ErrNotFound) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		for _, e := range entries {
			id := path.Base(e.Path)
			if !releasePattern.MatchString(id) || !e.IsDir() {
				continue
			}
			r := Release{ID: id, CreatedAt: e.ModTime.UTC(), Live: id == out.Live}
			if m, err := readReleaseMeta(ctx, files, path.Join(dir, "releases", id)); err == nil {
				r.Ready, r.Source, r.Ref, r.Commit, r.Author, r.Message, r.CreatedAt = true, m.Source, m.Ref, m.Commit, m.Author, m.Message, m.CreatedAt
			}
			out.Releases = append(out.Releases, r)
		}
		sort.Slice(out.Releases, func(i, j int) bool {
			return releaseNumber(out.Releases[i].ID) > releaseNumber(out.Releases[j].ID)
		})
		return out, nil
	},
})

// PruneInput keeps a site's newest releases.
type PruneInput struct {
	Site SiteDir `json:"site" doc:"The site"`
	Keep int     `json:"keep" doc:"How many releases to keep"`
	// Protect are releases kept whatever their age, such as the live one.
	Protect []string `json:"protect,omitempty" doc:"Releases kept whatever their age"`
}

// Validate checks the input.
func (in PruneInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if in.Keep < 1 || in.Keep > 50 {
		return fmt.Errorf("keep %d releases: from 1 to 50", in.Keep)
	}
	for _, r := range in.Protect {
		if !releasePattern.MatchString(r) {
			return fmt.Errorf("release %q", r)
		}
	}
	return nil
}

// PruneReleases removes a site's oldest releases.
var PruneReleases = agent.Register(agent.Def[PruneInput, agent.Result]{
	Name:        "web.PruneReleases",
	Summary:     "Remove a site's oldest releases",
	Description: "Removes the releases beyond the newest ones a site keeps, never the live one, and the leftovers of builds that stopped.",
	Run: func(ctx context.Context, env *agent.Env, in PruneInput) (agent.Result, error) {
		files := in.Site.files(env)
		dir := path.Join(in.Site.Path(), "releases")
		entries, err := files.ReadDir(ctx, dir)
		if errors.Is(err, system.ErrNotFound) {
			return agent.Unchanged(), nil
		}
		if err != nil {
			return agent.Result{}, err
		}
		live := ""
		if info, err := files.Stat(ctx, path.Join(in.Site.Path(), "current")); err == nil && info.IsSymlink() {
			live = path.Base(info.Target)
		}
		var ids []string
		var effects []system.Effect
		for _, e := range entries {
			name := path.Base(e.Path)
			switch {
			case releasePattern.MatchString(name):
				ids = append(ids, name)
			case strings.HasSuffix(name, ".checkout"):
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: path.Join(dir, name)})
			}
		}
		sort.Slice(ids, func(i, j int) bool { return releaseNumber(ids[i]) > releaseNumber(ids[j]) })
		for i, id := range ids {
			if i < in.Keep || id == live || slices.Contains(in.Protect, id) {
				continue
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: path.Join(dir, id), Destructive: true})
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		for _, e := range effects {
			if err := files.RemoveAll(ctx, e.Target); err != nil && !errors.Is(err, system.ErrNotFound) {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effects...), nil
	},
})

// ClearReleaseInput names a release a plan is about to build.
type ClearReleaseInput struct {
	Site    SiteDir `json:"site" doc:"The site"`
	Release string  `json:"release" doc:"The release about to be built"`
}

// Validate checks the input.
func (in ClearReleaseInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if !releasePattern.MatchString(in.Release) {
		return fmt.Errorf("release %q", in.Release)
	}
	return nil
}

// ClearRelease removes what a plan that stopped left of a release before
// the release is built again. A new release is numbered past those the
// site's status lists, which a plan that stopped part way doesn't update,
// so the next plan gets the same number, and the folder left unfinished,
// as by a build that failed or a release a check refused, would stop it.
var ClearRelease = agent.Register(agent.Def[ClearReleaseInput, agent.Result]{
	Name:    "web.ClearRelease",
	Summary: "Clear what a stopped build left of a release",
	Description: "Removes the folder of a release about to be built when a build that stopped, or a check that refused the release, " +
		"left it unfinished, so the release is built again from nothing. A complete release and the live one are left as they are.",
	Run: func(ctx context.Context, env *agent.Env, in ClearReleaseInput) (agent.Result, error) {
		files := in.Site.files(env)
		dir := path.Join(in.Site.Path(), "releases", in.Release)
		info, err := files.Stat(ctx, dir)
		if errors.Is(err, system.ErrNotFound) {
			return agent.Unchanged(), nil
		}
		if err != nil {
			return agent.Result{}, err
		}
		if !info.IsDir() {
			// Not what a build leaves; the step that builds the release
			// says what is in its way.
			return agent.Unchanged(), nil
		}
		if _, err := files.Stat(ctx, path.Join(dir, ".racksail-release.json")); err == nil {
			return agent.Unchanged(), nil
		} else if !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		if cur, err := files.Stat(ctx, path.Join(in.Site.Path(), "current")); err == nil && cur.IsSymlink() && path.Base(cur.Target) == in.Release {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "delete", Target: dir}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := files.RemoveAll(ctx, dir); err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// RestartInput restarts a site's units.
type RestartInput struct {
	Units []string `json:"units" doc:"The site's units to restart"`
	// Reload reloads those that can, such as PHP-FPM, instead.
	Reload []string `json:"reload,omitempty" doc:"Units reloaded rather than restarted"`
}

// Validate checks every unit is a site's.
func (in RestartInput) Validate() error {
	for _, u := range append(slices.Clone(in.Units), in.Reload...) {
		if !system.ValidUnitName(u) || !(strings.HasPrefix(u, "racksail-site-") || strings.HasPrefix(u, "racksail-apache-")) {
			return fmt.Errorf("%q isn't a site's unit", u)
		}
	}
	return nil
}

// RestartRolling restarts the running copies of a site's processes one at a
// time, so the others answer meanwhile, and leaves sleeping ones asleep.
var RestartRolling = agent.Register(agent.Def[RestartInput, agent.Result]{
	Name:    "web.RestartRolling",
	Summary: "Restart a site's processes one at a time",
	Description: "Restarts or reloads each of a site's running units in turn, waiting for one to be running again before the " +
		"next, and leaves units that sleep alone; systemd holds their sockets meanwhile, so requests wait rather than fail.",
	Effects: func(in RestartInput) []system.Effect {
		var out []system.Effect
		for _, u := range in.Units {
			out = append(out, system.Effect{Type: system.EffectService, Action: "restart", Target: u})
		}
		for _, u := range in.Reload {
			out = append(out, system.Effect{Type: system.EffectService, Action: "reload", Target: u})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in RestartInput) (agent.Result, error) {
		units := env.System.Units
		var effects []system.Effect
		for _, u := range append(slices.Clone(in.Reload), in.Units...) {
			st, err := units.Status(ctx, u)
			if err != nil {
				return agent.Result{}, err
			}
			if !st.Active() {
				continue
			}
			action := "restart"
			if slices.Contains(in.Reload, u) {
				action = "reload"
			}
			effects = append(effects, system.Effect{Type: system.EffectService, Action: action, Target: u})
			if env.Check {
				continue
			}
			if action == "reload" {
				err = units.Reload(ctx, u)
			} else {
				err = units.Restart(ctx, u)
			}
			if err != nil {
				return agent.Result{}, fmt.Errorf("%s %s: %w", action, u, err)
			}
			if err := waitActive(ctx, units, u); err != nil {
				return agent.Result{}, err
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effects...), nil
	},
})

// waitActive waits until a unit runs again.
func waitActive(ctx context.Context, units system.Units, name string) error {
	deadline := time.Now().Add(startTimeout)
	for {
		st, err := units.Status(ctx, name)
		if err != nil {
			return err
		}
		switch {
		case st.Active():
			return nil
		case st.Failed():
			return fmt.Errorf("%s failed to start again", name)
		case time.Now().After(deadline):
			return fmt.Errorf("%s didn't start again within %s", name, startTimeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// EdgeAccessInput gives the edge read access to a site's files.
type EdgeAccessInput struct {
	Site SiteDir `json:"site" doc:"The site"`
	// Again gives it anew where it was given before, for files that were put
	// there without it.
	Again bool `json:"again,omitempty" doc:"Give it anew where it was given before, as after a restore put other files in place"`
}

// Validate checks the site.
func (in EdgeAccessInput) Validate() error { return in.Site.Validate() }

// EnsureEdgeAccess lets the edge read a site's files: the account's
// directory may only be passed through, and the site's directory read,
// with the same for what is created in it later. It uses access control
// lists rather than groups, so the edge sees nothing of the account's
// other files and the account nothing of the edge.
//
// Lists name users by number, and files that come from another server, or
// stayed on its disks when this one took its place, have the number the edge
// had there. So the site keeps the number it let in, and lets the edge in anew
// when that isn't its own.
//
// The group's part of a file's mode is the most its list gives anyone, its
// mask: with chmod 600 the account closes a file to the edge as well. setfacl
// opens the mask again for what it adds, so it leaves the masks alone wherever
// the edge was let in before.
var EnsureEdgeAccess = agent.Register(agent.Def[EdgeAccessInput, agent.Result]{
	Name:    "web.EnsureEdgeAccess",
	Summary: "Let the edge read a site's files",
	Description: "Gives the edge's user permission to pass through the account's directory and to read the site's directory " +
		"and what is created in it later, with access control lists. Given anew, it leaves closed what the account closed since.",
	Effects: func(in EdgeAccessInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "allow", Target: in.Site.Path(), Detail: "read access for the edge"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in EdgeAccessInput) (agent.Result, error) {
		dir := in.Site.Path()
		files := in.Site.files(env)
		if _, err := files.Stat(ctx, dir); err != nil {
			return agent.Result{}, err
		}
		edge, err := env.System.Users.LookupUser(ctx, edgeUser)
		if err != nil {
			return agent.Result{}, err
		}
		marker, number := path.Join(dir, ".racksail", "edge-access"), strconv.Itoa(edge.UID)
		data, err := files.ReadFile(ctx, marker, 64)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		given, before := err == nil, strings.TrimSpace(string(data))
		if given && before == number && !in.Again || !given && in.Again {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "allow", Target: dir, Detail: "read access for the edge"}
		if env.Check {
			return agent.Changed(effect), nil
		}
		setfacl := func(args ...string) error {
			_, err := env.System.Exec.Run(ctx, system.Command{Path: "/usr/bin/setfacl", Args: args, Timeout: 30 * time.Minute})
			return err
		}
		parents := []string{system.AccountDir(in.Site.Account), path.Dir(dir)}
		// -P keeps setfacl from following a link the account planted.
		below := []string{"-R", "-P"}
		if given {
			below = append(below, "--no-mask")
		}
		if n, err := strconv.ParseUint(before, 10, 32); err == nil && before != number {
			old := "u:" + strconv.FormatUint(n, 10)
			if err := errors.Join(setfacl(append([]string{"--remove", old, "--"}, parents...)...), setfacl(slices.Concat(below, []string{"--remove", old + ",d:" + old, "--", dir})...)); err != nil {
				return agent.Result{}, err
			}
		}
		if err := setfacl(append([]string{"--modify", "u:" + edgeUser + ":--x", "--"}, parents...)...); err != nil {
			return agent.Result{}, err
		}
		if err := setfacl(slices.Concat(below, []string{"--modify", "u:" + edgeUser + ":rX,d:u:" + edgeUser + ":rX", "--", dir})...); err != nil {
			return agent.Result{}, err
		}
		if err := mkdirAll(ctx, files, path.Dir(marker), system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		if err := files.WriteFile(ctx, marker, []byte(number+"\n"), 0o644, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// InspectInput names a directory of a site to inspect.
type InspectInput struct {
	Site    SiteDir `json:"site" doc:"The site"`
	Release string  `json:"release,omitempty" doc:"The release to inspect; the live files when left out"`
}

// Validate checks the input.
func (in InspectInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if in.Release != "" && !releasePattern.MatchString(in.Release) {
		return fmt.Errorf("release %q", in.Release)
	}
	return nil
}

// Inspection is what a site's files say.
type Inspection struct {
	Detection Detection `json:"detection" doc:"The framework and stack the files look like"`
	// Found says whether there are files at all.
	Found bool `json:"found" doc:"Whether the site has files yet"`
}

// inspectFiles reads the marker files of a release.
func inspectFiles(ctx context.Context, files system.Files, dir string) (fileFacts, error) {
	f := fileFacts{Exists: map[string]bool{}, Contents: map[string]string{}}
	entries, err := files.ReadDir(ctx, dir)
	if err != nil {
		return f, err
	}
	f.Any = len(entries) > 0
	for _, name := range markerFiles {
		if _, err := files.Stat(ctx, path.Join(dir, name)); err == nil {
			f.Exists[name] = true
		}
	}
	for _, name := range manifestFiles {
		if !f.Exists[name] {
			continue
		}
		data, err := files.ReadFile(ctx, path.Join(dir, name), 64<<10)
		if err == nil {
			f.Contents[name] = string(data)
		}
	}
	return f, nil
}

// Inspect works out what a site's files are.
var Inspect = agent.Register(agent.Def[InspectInput, Inspection]{
	Name:        "web.Inspect",
	Summary:     "Work out what a site's files are",
	Description: "Looks for the files frameworks are known by in a site's live files or a release, and reads their manifests.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in InspectInput) (Inspection, error) {
		dir := path.Join(in.Site.Path(), "current")
		if in.Release != "" {
			dir = path.Join(in.Site.Path(), "releases", in.Release)
		}
		files := in.Site.files(env)
		if info, err := files.Stat(ctx, path.Join(in.Site.Path(), "files")); err == nil && info.IsDir() && in.Release == "" {
			if _, err := files.Stat(ctx, dir); err != nil {
				dir = path.Join(in.Site.Path(), "files")
			}
		}
		if info, err := files.Stat(ctx, dir); err == nil && info.IsSymlink() {
			dir = path.Join(in.Site.Path(), info.Target)
		}
		facts, err := inspectFiles(ctx, files, dir)
		if errors.Is(err, system.ErrNotFound) {
			return Inspection{}, nil
		}
		if err != nil {
			return Inspection{}, err
		}
		return Inspection{Detection: detect(facts), Found: facts.Any}, nil
	},
})

// MeasureInput names a site to measure.
type MeasureInput struct {
	Site SiteDir `json:"site" doc:"The site"`
}

// Validate checks the site.
func (in MeasureInput) Validate() error { return in.Site.Validate() }

// Measurement is the space a site's files take.
type Measurement struct {
	Bytes int64 `json:"bytes" doc:"The space the site's files take, in bytes"`
	Files int64 `json:"files" doc:"How many files it has"`
}

// Measure adds up the space a site's files take, without following links.
var Measure = agent.Register(agent.Def[MeasureInput, Measurement]{
	Name:        "web.Measure",
	Summary:     "Measure a site's files",
	Description: "Adds up the size of every file in the site's directory, without following links.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in MeasureInput) (Measurement, error) {
		var m Measurement
		files := in.Site.files(env)
		var walk func(dir string, depth int) error
		walk = func(dir string, depth int) error {
			if depth > 64 {
				return nil
			}
			entries, err := files.ReadDir(ctx, dir)
			if err != nil {
				return err
			}
			for _, e := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				switch {
				case e.IsSymlink():
				case e.IsDir():
					if err := walk(path.Join(dir, path.Base(e.Path)), depth+1); err != nil && !errors.Is(err, system.ErrNotFound) {
						return err
					}
				default:
					m.Bytes += e.Size
					m.Files++
				}
			}
			return nil
		}
		if err := walk(in.Site.Path(), 0); err != nil && !errors.Is(err, system.ErrNotFound) {
			return m, err
		}
		return m, nil
	},
})

// ReadLogInput reads the end of a site's log file.
type ReadLogInput struct {
	Site SiteDir `json:"site" doc:"The site"`
	// Name is a file in the site's logs, such as php-error.log.
	Name  string `json:"name" doc:"The log file, in the site's logs directory" example:"php-error.log"`
	Lines int    `json:"lines,omitempty" doc:"How many lines to return from the end; 200 when left out"`
	Grep  string `json:"grep,omitempty" doc:"Keep lines that contain this text, ignoring case"`
}

var logNamePattern = lazyregexp.New(`^[a-z][a-z0-9_.-]{0,63}\.log$`)

// Validate checks the input.
func (in ReadLogInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if !logNamePattern.MatchString(in.Name) {
		return fmt.Errorf("log %q", in.Name)
	}
	if in.Lines < 0 || in.Lines > 5000 || len(in.Grep) > 256 {
		return fmt.Errorf("lines or search text out of range")
	}
	return nil
}

// LogLines are lines of a log, oldest first.
type LogLines struct {
	Lines []string `json:"lines" doc:"The lines, oldest first"`
	Size  int64    `json:"size" doc:"The log's size, in bytes"`
}

// ReadLog reads the end of a site's log file.
var ReadLog = agent.Register(agent.Def[ReadLogInput, LogLines]{
	Name:        "web.ReadLog",
	Summary:     "Read a site's log file",
	Description: "Returns the last lines of a log file in the site's logs directory, such as its PHP errors or a deploy's log.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in ReadLogInput) (LogLines, error) {
		out := LogLines{Lines: []string{}}
		files := in.Site.files(env)
		name := path.Join(in.Site.Path(), "logs", in.Name)
		info, err := files.Stat(ctx, name)
		if errors.Is(err, system.ErrNotFound) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		if !info.Mode.IsRegular() {
			return out, fmt.Errorf("%s isn't a file: %w", in.Name, system.ErrInvalid)
		}
		out.Size = info.Size
		r, err := files.OpenRandom(ctx, name)
		if err != nil {
			return out, err
		}
		defer r.Close()
		const window = 4 << 20
		start := max(int64(0), r.Size()-window)
		buf := make([]byte, r.Size()-start)
		if _, err := r.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
			return out, err
		}
		lines := strings.Split(strings.TrimRight(string(buf), "\n"), "\n")
		if start > 0 && len(lines) > 0 {
			lines = lines[1:]
		}
		want := in.Lines
		if want == 0 {
			want = 200
		}
		grep := strings.ToLower(in.Grep)
		for i := len(lines) - 1; i >= 0 && len(out.Lines) < want; i-- {
			if lines[i] == "" || grep != "" && !strings.Contains(strings.ToLower(lines[i]), grep) {
				continue
			}
			out.Lines = append(out.Lines, lines[i])
		}
		slices.Reverse(out.Lines)
		return out, nil
	},
})

// InstallPythonInput installs a Python line with uv.
type InstallPythonInput struct {
	UV   string `json:"uv" doc:"The uv binary"`
	Line string `json:"line" doc:"The Python line" example:"3.13"`
}

var pythonLinePattern = lazyregexp.New(`^3\.[0-9]{1,2}$`)

// Validate checks the input.
func (in InstallPythonInput) Validate() error {
	if !strings.HasPrefix(in.UV, runtimeDir(RuntimeUV, "")+"/") || path.Base(in.UV) != "uv" || path.Clean(in.UV) != in.UV {
		return fmt.Errorf("uv %q isn't Racksail's", in.UV)
	}
	if !pythonLinePattern.MatchString(in.Line) {
		return fmt.Errorf("python line %q", in.Line)
	}
	return nil
}

// PythonInstall says which release a line got.
type PythonInstall struct {
	agent.Result
	Patch string `json:"patch,omitempty" doc:"The patch release installed"`
}

// InstallPython installs the newest patch release of a Python line with
// uv, which checks the download against the checksums it ships with, and
// points the line's current link at it.
var InstallPython = agent.Register(agent.Def[InstallPythonInput, PythonInstall]{
	Name:    "web.InstallPython",
	Summary: "Install a Python line with uv",
	Description: "Has uv install the newest patch release of a Python line from python-build-standalone, which uv checks against " +
		"the checksums it ships with, into /opt/racksail/runtimes/python, and points the line's current link at it.",
	Effects: func(in InstallPythonInput) []system.Effect {
		return []system.Effect{{Type: system.EffectDownload, Action: "download", Target: runtimeDir(RuntimePython, in.Line), Source: "https://github.com/astral-sh/python-build-standalone/releases", DownloadBytes: 40 << 20}}
	},
	Run: func(ctx context.Context, env *agent.Env, in InstallPythonInput) (PythonInstall, error) {
		files := env.System.Files.Beneath(system.RuntimesDir)
		dest := runtimeDir(RuntimePython, in.Line)
		link := path.Join(dest, "current")
		if info, err := files.Stat(ctx, link); err == nil && info.IsSymlink() {
			return PythonInstall{Patch: pythonPatch(path.Base(info.Target))}, nil
		}
		effect := system.Effect{Type: system.EffectDownload, Action: "download", Target: dest, Source: "https://github.com/astral-sh/python-build-standalone/releases", DownloadBytes: 40 << 20}
		if env.Check {
			return PythonInstall{Result: agent.Changed(effect)}, nil
		}
		if err := mkdirAll(ctx, files, dest, system.Owner{}); err != nil {
			return PythonInstall{}, err
		}
		_, err := env.System.Exec.Run(ctx, system.Command{
			Path: in.UV, Args: []string{"python", "install", "--install-dir", path.Join(dest, "pythons"), "--no-bin", "--", in.Line},
			Env: []string{"UV_CACHE_DIR=" + path.Join(dest, "cache"), "UV_PYTHON_INSTALL_DIR=" + path.Join(dest, "pythons")}, Timeout: 20 * time.Minute,
		})
		if err != nil {
			return PythonInstall{}, err
		}
		entries, err := files.ReadDir(ctx, path.Join(dest, "pythons"))
		if err != nil {
			return PythonInstall{}, err
		}
		var found string
		for _, e := range entries {
			name := path.Base(e.Path)
			if e.IsDir() && strings.HasPrefix(name, "cpython-"+in.Line+".") {
				found = name
			}
		}
		if found == "" {
			return PythonInstall{}, fmt.Errorf("uv installed no Python %s: %w", in.Line, system.ErrNotFound)
		}
		_ = files.RemoveAll(ctx, path.Join(dest, "cache"))
		if err := files.Symlink(ctx, path.Join("pythons", found), link); err != nil {
			return PythonInstall{}, err
		}
		return PythonInstall{Result: agent.Changed(effect), Patch: pythonPatch(found)}, nil
	},
})

// pythonPatch reads the version from an installation's directory name,
// such as cpython-3.13.5-linux-x86_64-gnu.
func pythonPatch(dir string) string {
	v, _, _ := strings.Cut(strings.TrimPrefix(dir, "cpython-"), "-")
	return v
}

// BundleInput names a builder bundle.
type BundleInput struct {
	Build string `json:"build" doc:"The recipe hash"`
}

var buildPattern = lazyregexp.New(`^[0-9a-f]{16,64}$`)

// Validate checks the hash.
func (in BundleInput) Validate() error {
	if !buildPattern.MatchString(in.Build) {
		return fmt.Errorf("build %q", in.Build)
	}
	return nil
}

// BundleState says whether a builder bundle is in place.
type BundleState struct {
	Ready bool   `json:"ready" doc:"Whether the bundle is built and complete"`
	Path  string `json:"path" doc:"Where it is"`
}

// CheckBundle reports whether the builder has finished a bundle.
var CheckBundle = agent.Register(agent.Def[BundleInput, BundleState]{
	Name:        "web.CheckBundle",
	Summary:     "Check a builder bundle",
	Description: "Reports whether a runtime the builder made, by its recipe hash, is complete in /opt/racksail/runtimes/builds.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in BundleInput) (BundleState, error) {
		dir := path.Join(buildsDir, in.Build)
		files := env.System.Files.Beneath(system.RuntimesDir)
		_, err := files.Stat(ctx, path.Join(dir, ".racksail-bundle.json"))
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return BundleState{}, err
		}
		return BundleState{Ready: err == nil, Path: dir}, nil
	},
})

// IncusInput names an Incus instance.
type IncusInput struct {
	Instance string `json:"instance" doc:"The instance"`
}

var incusPattern = lazyregexp.New(`^[a-zA-Z][a-zA-Z0-9-]{0,62}$`)

// Validate checks the name.
func (in IncusInput) Validate() error {
	if !incusPattern.MatchString(in.Instance) {
		return fmt.Errorf("instance %q", in.Instance)
	}
	return nil
}

// IncusAddresses are where an instance answers.
type IncusAddresses struct {
	Running   bool     `json:"running" doc:"Whether the instance runs"`
	Addresses []string `json:"addresses" doc:"Its addresses, IPv4 first"`
}

// IncusAddress asks Incus where an instance answers.
var IncusAddress = agent.Register(agent.Def[IncusInput, IncusAddresses]{
	Name:        "web.IncusAddress",
	Summary:     "Find an Incus instance's addresses",
	Description: "Asks Incus for the state of a system container or VM and returns the addresses of its network interfaces.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in IncusInput) (IncusAddresses, error) {
		out := IncusAddresses{Addresses: []string{}}
		res, err := env.System.Exec.Run(ctx, system.Command{Path: "/usr/bin/incus", Args: []string{"query", "--", "/1.0/instances/" + in.Instance + "/state"}, Timeout: 30 * time.Second})
		if err != nil {
			return out, err
		}
		var state struct {
			Status  string `json:"status"`
			Network map[string]struct {
				Addresses []struct {
					Family  string `json:"family"`
					Address string `json:"address"`
					Scope   string `json:"scope"`
				} `json:"addresses"`
			} `json:"network"`
		}
		if err := json.Unmarshal(res.Stdout, &state); err != nil {
			return out, fmt.Errorf("reading Incus's answer: %w", err)
		}
		out.Running = strings.EqualFold(state.Status, "running")
		var v4, v6 []string
		for name, nic := range state.Network {
			if name == "lo" {
				continue
			}
			for _, a := range nic.Addresses {
				if a.Scope != "global" {
					continue
				}
				if a.Family == "inet" {
					v4 = append(v4, a.Address)
				} else {
					v6 = append(v6, a.Address)
				}
			}
		}
		sort.Strings(v4)
		sort.Strings(v6)
		out.Addresses = append(append(out.Addresses, v4...), v6...)
		return out, nil
	},
})

// ContainerUnitInput is a container site's service.
type ContainerUnitInput struct {
	Site        SiteDir  `json:"site" doc:"The site"`
	Unit        string   `json:"unit" doc:"The service's name"`
	Description string   `json:"description" doc:"What the service is"`
	Image       string   `json:"image" doc:"The image"`
	Port        int      `json:"port" doc:"The loopback port the container's server is published on"`
	InnerPort   int      `json:"innerPort" doc:"The port it listens on inside the container"`
	EnvFile     string   `json:"envFile" doc:"The site's environment file"`
	EnvNames    []string `json:"envNames,omitempty" doc:"The variables passed into the container"`
	Command     []string `json:"command,omitempty" doc:"A command run instead of the image's own"`
	MemoryMB    int      `json:"memoryMB,omitempty" doc:"The memory the container may use, in MiB"`
	CPUPercent  int      `json:"cpuPercent,omitempty" doc:"The CPU time it may use"`
}

// Validate checks the input.
func (in ContainerUnitInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if !system.ValidUnitName(in.Unit) || !strings.HasPrefix(in.Unit, unitBase(in.Site.Account, in.Site.Name)) || !strings.HasSuffix(in.Unit, ".service") {
		return fmt.Errorf("unit %q isn't the site's", in.Unit)
	}
	if strings.ContainsAny(in.Description, "\n\r\\") || len(in.Description) > 200 {
		return fmt.Errorf("description")
	}
	if len(in.Image) > 300 || !imagePattern.MatchString(in.Image) {
		return fmt.Errorf("image %q", in.Image)
	}
	if in.Port < 1024 || in.Port > 65535 || slices.Contains(reservedPorts, in.Port) || in.InnerPort < 1 || in.InnerPort > 65535 {
		return fmt.Errorf("ports out of range")
	}
	if err := system.CheckEnvironmentFile(in.EnvFile); err != nil {
		return err
	}
	for _, n := range in.EnvNames {
		if !envKeyPattern.MatchString(n) {
			return fmt.Errorf("variable %q", n)
		}
	}
	for _, a := range in.Command {
		if strings.ContainsAny(a, "\x00\n\r") {
			return fmt.Errorf("command argument")
		}
	}
	if in.MemoryMB < 0 || in.CPUPercent < 0 {
		return fmt.Errorf("limits")
	}
	return nil
}

// renderContainerUnit renders a container site's service: rootless Podman
// as the account, in its slice, with the account's own files only.
func renderContainerUnit(in ContainerUnitInput) ([]byte, error) {
	dir := in.Site.Path()
	argv := []string{"/usr/bin/podman", "run", "--rm", "--replace", "--name", stem(in.Site.Account, in.Site.Name), "--pull=newer",
		"--publish", "127.0.0.1:" + strconv.Itoa(in.Port) + ":" + strconv.Itoa(in.InnerPort),
		"--cap-drop=all", "--security-opt=no-new-privileges", "--read-only", "--read-only-tmpfs",
		"--volume", path.Join(dir, "shared") + ":/data:Z", "--sdnotify=conmon", "--cgroups=split"}
	for _, n := range in.EnvNames {
		argv = append(argv, "--env", n)
	}
	argv = append(argv, in.Image)
	argv = append(argv, in.Command...)
	start, err := system.QuoteExec(argv)
	if err != nil {
		return nil, err
	}
	var u system.UnitFile
	u.Section("Unit").Add("Description", in.Description).Add("After", "network-online.target").Add("Wants", "network-online.target")
	svc := u.Section("Service").Add("Type", "notify").Add("NotifyAccess", "all").Add("User", in.Site.Account).Add("Group", in.Site.Account).
		Add("Slice", system.AccountSlice(in.Site.Account)).Add("Delegate", "yes").Add("EnvironmentFile", in.EnvFile).
		Add("Environment", `"HOME=`+path.Join(dir, ".home")+`"`).Add("WorkingDirectory", dir).Add("ExecStart", start).
		Add("Restart", "on-failure").Add("RestartSec", "5s").Add("TimeoutStopSec", "30s").Add("KillMode", "mixed").
		Add("ProtectSystem", "full").Add("ProtectKernelModules", "yes").Add("ProtectKernelLogs", "yes").Add("ProtectClock", "yes").
		Add("InaccessiblePaths", "-"+system.RunDir).Add("LogNamespace", in.Site.Account).Add("SyslogIdentifier", stem(in.Site.Account, in.Site.Name))
	if in.MemoryMB > 0 {
		svc.Add("MemoryMax", strconv.Itoa(in.MemoryMB)+"M")
	}
	if in.CPUPercent > 0 {
		svc.Add("CPUQuota", strconv.Itoa(in.CPUPercent)+"%")
	}
	return u.Render()
}

// EnsureContainerUnit writes a container site's service. Rootless Podman
// needs the user namespaces and set-ID helpers an account's sandbox
// forbids, so this unit is rendered here from typed input rather than
// written as an account's service: the container's own isolation, without
// capabilities and read-only, takes the sandbox's place.
var EnsureContainerUnit = agent.Register(agent.Def[ContainerUnitInput, agent.Result]{
	Name:    "web.EnsureContainerUnit",
	Summary: "Install a container site's service",
	Description: "Renders and installs the service that runs a container site's image with rootless Podman as the site's account, " +
		"published on a loopback port, without capabilities and with a read-only root.",
	Effects: func(in ContainerUnitInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: system.UnitDir + "/" + in.Unit}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ContainerUnitInput) (agent.Result, error) {
		if err := checkAccountUser(ctx, env, in.Site.Account); err != nil {
			return agent.Result{}, err
		}
		content, err := renderContainerUnit(in)
		if err != nil {
			return agent.Result{}, err
		}
		units := env.System.Units
		if cur, err := units.ReadUnit(ctx, in.Unit); err == nil && bytes.Equal(cur, content) {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: system.UnitDir + "/" + in.Unit}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := units.WriteUnit(ctx, in.Unit, content); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), units.DaemonReload(ctx)
	},
})

// EmptyDirsInput names directories to remove once they are empty.
type EmptyDirsInput struct {
	Paths []string `json:"paths" maxItems:"8" doc:"The directories, removed only when empty"`
}

// Validate checks the input: only the module's own parent directories.
func (in EmptyDirsInput) Validate() error {
	for _, p := range in.Paths {
		if path.Clean(p) != p {
			return fmt.Errorf("%q isn't clean", p)
		}
		rel, inRuntimes := strings.CutPrefix(p, system.RuntimesDir+"/")
		_, isRuntime := runtimeInfo(rel)
		sites := strings.HasPrefix(p, system.AccountsDir+"/") && path.Base(p) == "sites" && strings.Count(strings.TrimPrefix(p, system.AccountsDir+"/"), "/") == 1
		if p != generatedDir && !(inRuntimes && isRuntime) && !sites {
			return fmt.Errorf("%s isn't one of the directories the module prunes", p)
		}
	}
	return nil
}

// PruneEmpty removes directories the module made, once nothing is left in
// them.
var PruneEmpty = agent.Register(agent.Def[EmptyDirsInput, agent.Result]{
	Name:    "web.PruneEmpty",
	Summary: "Remove the module's empty directories",
	Description: "Removes the directories that hold sites' generated configuration, a runtime's versions or an account's sites, " +
		"once the last thing in them is gone; a directory that still has something in it stays.",
	Effects: func(in EmptyDirsInput) []system.Effect {
		var out []system.Effect
		for _, p := range in.Paths {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "remove", Target: p, Detail: "when empty"})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in EmptyDirsInput) (agent.Result, error) {
		var effects []system.Effect
		for _, p := range in.Paths {
			files := env.System.Files.Beneath(path.Dir(p))
			entries, err := files.ReadDir(ctx, p)
			if errors.Is(err, system.ErrNotFound) || err == nil && len(entries) > 0 {
				continue
			}
			if err != nil {
				return agent.Result{}, err
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "remove", Target: p})
			if env.Check {
				continue
			}
			if err := files.Remove(ctx, p); err != nil && !errors.Is(err, system.ErrNotFound) {
				return agent.Result{}, err
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effects...), nil
	},
})

// The unit names the module's operations control.
func init() {
	agent.AllowUnit("racksail-site-*")
	agent.AllowUnit("racksail-apache-*")
	// InstallPython runs uv as root, which writes Python's directory, so
	// only the releases of uv pinned here are unpacked where it runs from
	// and only uv writes Python's.
	agent.Guard(runtimeDir(RuntimeUV, ""))
	agent.Guard(runtimeDir(RuntimePython, ""))
	for patch, arches := range pinnedArchives[RuntimeUV] {
		for arch := range arches {
			a, _ := archiveFor(RuntimeUV, patch, arch)
			agent.PinArchive(a)
		}
	}
}
