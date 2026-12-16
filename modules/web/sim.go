package web

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// What the module's programs do on a simulated server, which has no
// network: git serves the repositories SimulateRepository describes,
// commands in a site's sandbox succeed, setfacl changes nothing that
// matters to the simulation and uv installs Python. Deploys can be tried,
// and tested, end to end that way.

// DemoRepository is the repository racksail dev deploys from: a static
// site whose main branch has its first page and whose next branch a newer
// one, so a deploy, a rollback and a staging copy on another branch can be
// tried in development. The address is for documentation, which no real
// server answers, and only simulated machines reach it.
const DemoRepository = "https://git.example.com/demo/site.git"

// demoBranches are the demo repository's branches.
func demoBranches() map[string]SimCommit {
	page := func(title, text string) string {
		return "<!doctype html>\n<html lang=\"en\">\n<head><meta charset=\"utf-8\"><title>" + title + "</title></head>\n" +
			"<body><h1>" + title + "</h1><p>" + text + "</p></body>\n</html>\n"
	}
	robots := "User-agent: *\nAllow: /\n"
	return map[string]SimCommit{
		"main": {Author: "Dana Demo", Message: "Add the first page", Files: map[string]string{
			"index.html": page("Demo site", "The first version, from the main branch."),
			"robots.txt": robots,
		}},
		"next": {Author: "Dana Demo", Message: "Write the next version of the page", Files: map[string]string{
			"index.html": page("Demo site, next", "The next version, from the next branch."),
			"robots.txt": robots,
		}},
	}
}

func init() {
	SimulateRepository(DemoRepository, demoBranches())
	sim.RegisterProgram("/usr/bin/systemd-run", simSystemdRun)
	sim.RegisterServiceCheck(simPHPStarts)
	sim.RegisterServiceCheck(simCompilerStarts)
	sim.RegisterProgram("/usr/bin/setfacl", func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
		return system.Output{}, nil
	})
	uv := runtimesUV()
	sim.RegisterProgram(path.Join(runtimeDir(RuntimeUV, uv.Patch), "uv"), simUV)
	for _, l := range phpLines {
		fpm := "php" + l.Version + "-fpm"
		sim.RegisterPackage(fpm, sim.PackageInfo{Version: l.Version + ".0-1+0~sury", Origin: "packages.sury.org",
			DownloadBytes: 2 << 20, InstalledBytes: 7 << 20, Units: []string{fpm + ".service"}})
	}
	sim.RegisterPackage("apache2", sim.PackageInfo{Version: "2.4.65-2", DownloadBytes: 300 << 10, InstalledBytes: 2 << 20, Units: []string{"apache2.service"}})
	sim.RegisterDownload(nodeIndexURL, simNodeIndex())
}

// simNodeIndex is nodejs.org's list of releases as a simulated server
// reads it: the releases Racksail pins, each out long enough to move to.
func simNodeIndex() []byte {
	type release struct {
		Version  string `json:"version"`
		Date     string `json:"date"`
		Security bool   `json:"security"`
	}
	var index []release
	for i := len(nodeLines) - 1; i >= 0; i-- {
		index = append(index, release{Version: "v" + nodeLines[i].Patch, Date: "2026-01-06"})
	}
	data, err := json.Marshal(index)
	if err != nil {
		panic(err)
	}
	return data
}

// SimCommit is a commit of a simulated repository.
type SimCommit struct {
	Author  string
	Message string
	// Files are the commit's files by their path in the repository.
	Files map[string]string
}

// simRepo is a simulated repository: its branches' heads and its commits.
type simRepo struct {
	branches map[string]string
	commits  map[string]SimCommit
}

var (
	simReposMu sync.RWMutex
	simRepos   = map[string]*simRepo{}
)

// SimulateRepository makes url a repository the simulated git serves, with
// one commit on each of the branches given, and returns their IDs by
// branch.
func SimulateRepository(url string, branches map[string]SimCommit) map[string]string {
	simReposMu.Lock()
	defer simReposMu.Unlock()
	r := &simRepo{branches: map[string]string{}, commits: map[string]SimCommit{}}
	simRepos[url] = r
	ids := map[string]string{}
	for _, b := range slices.Sorted(maps.Keys(branches)) {
		ids[b] = r.commit(url, b, branches[b])
	}
	return ids
}

// SimulatePush puts a new commit on a branch of a simulated repository,
// making the branch when it isn't there, and returns its ID.
func SimulatePush(url, branch string, c SimCommit) string {
	simReposMu.Lock()
	defer simReposMu.Unlock()
	r, ok := simRepos[url]
	if !ok {
		r = &simRepo{branches: map[string]string{}, commits: map[string]SimCommit{}}
		simRepos[url] = r
	}
	return r.commit(url, branch, c)
}

func (r *simRepo) commit(url, branch string, c SimCommit) string {
	h := sha1.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%d", url, branch, r.branches[branch], c.Author, c.Message, len(r.commits))
	for _, name := range slices.Sorted(maps.Keys(c.Files)) {
		fmt.Fprintf(h, "\x00%s\x00%s", name, c.Files[name])
	}
	id := hex.EncodeToString(h.Sum(nil))
	c.Files = maps.Clone(c.Files)
	r.commits[id] = c
	r.branches[branch] = id
	return id
}

// simCommit finds a commit of any simulated repository.
func simCommit(id string) (SimCommit, bool) {
	simReposMu.RLock()
	defer simReposMu.RUnlock()
	for _, r := range simRepos {
		if c, ok := r.commits[id]; ok {
			return c, true
		}
	}
	return SimCommit{}, false
}

// simClone is what a simulated clone keeps in its repository: where it
// came from and its branches as of the last fetch.
type simClone struct {
	URL      string            `json:"url"`
	Branches map[string]string `json:"branches"`
}

const simCloneFile = "racksail-sim.json"

// simSystemdRun runs a command the way systemd-run runs it in a transient
// unit: git as the simulated git, and anything else successfully, except PHP
// where the unit doesn't let it run.
func simSystemdRun(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	u, err := sim.ParseSystemdRun(cmd.Args)
	if err != nil {
		return simExit(1, "systemd-run: %v", err)
	}
	if u.UID != "" {
		if _, err := m.Backend().Users.LookupUser(ctx, u.UID); err != nil {
			return simExit(217, "Failed to determine user credentials: No such process")
		}
	}
	command := strings.Join(u.Command, " ")
	switch path.Base(u.Command[0]) {
	case "git":
		return simGit(ctx, m, system.Owner{User: u.UID, Group: u.UID}, u.Command[1:])
	case "false":
		return simExit(1, "")
	case "true":
		return system.Output{}, nil
	}
	if (strings.Contains(command, "php") || strings.Contains(command, "composer")) &&
		u.Property("MemoryDenyWriteExecute") == "yes" && simRegexCompiler(ctx, m, u) {
		return simExit(255, "PHP Warning:  preg_match(): Allocation of JIT memory failed, PCRE JIT will be disabled. This is likely caused by security restrictions.")
	}
	return system.Output{Stdout: []byte("ran " + command + " in the simulator\n")}, nil
}

// simRegexCompiler reports whether PHP compiles regular expressions to
// machine code in a transient unit: it does unless the unit's environment
// names a directory whose settings turn that off.
func simRegexCompiler(ctx context.Context, m *sim.Machine, u sim.TransientUnit) bool {
	files := m.Backend().Files
	env, err := files.ReadFile(ctx, strings.TrimPrefix(u.Property("EnvironmentFile"), "-"), 0)
	if err != nil {
		return true
	}
	for line := range strings.Lines(string(env)) {
		dirs, ok := strings.CutPrefix(strings.TrimSpace(line), phpScanVar+"=")
		if !ok {
			continue
		}
		for _, dir := range strings.Split(strings.Trim(dirs, `"`), ":") {
			if ini, err := files.ReadFile(ctx, path.Join(dir, sandboxINI), 0); err == nil && strings.Contains(string(ini), noRegexCompiler) {
				return false
			}
		}
	}
	return true
}

// simCompilerStarts is what ends Node.js, Bun and Deno as they start: a unit
// that denies them the memory they compile programs into.
func simCompilerStarts(s sim.ServiceStart) error {
	if args := s.Args(); len(args) > 0 && s.Directive("MemoryDenyWriteExecute") == "yes" {
		if name := path.Base(args[0]); name == RuntimeNode || name == RuntimeBun || name == RuntimeDeno {
			return fmt.Errorf("%s: making memory executable: Permission denied", name)
		}
	}
	return nil
}

// simPHPSettings are the settings of PHP-FPM's that Racksail writes and not
// every version knows, each with the first that does.
var simPHPSettings = map[string]string{"decorate_workers_output": "7.3", "pm.status_listen": "8.0"}

// simPHPStarts is what keeps PHP-FPM from starting: an option or a setting
// its version doesn't know, or a log it can't open.
func simPHPStarts(s sim.ServiceStart) error {
	args := s.Args()
	if len(args) == 0 {
		return nil
	}
	version, ok := strings.CutPrefix(path.Base(args[0]), "php-fpm")
	if !ok {
		return nil
	}
	php := phpConfig{Version: version}
	if slices.Contains(args, "--force-stderr") && php.before(forceStderrSince) {
		return errors.New("php-fpm: unrecognized option '--force-stderr'")
	}
	i := slices.Index(args, "--fpm-config")
	if i < 0 || i+1 == len(args) {
		return nil
	}
	conf, err := s.ReadFile(args[i+1])
	if err != nil {
		return fmt.Errorf("failed to open configuration file '%s': No such file or directory (2)", args[i+1])
	}
	for n, line := range strings.Split(string(conf), "\n") {
		key, value, _ := strings.Cut(line, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if since := simPHPSettings[key]; since != "" && php.before(since) {
			return fmt.Errorf("[%s:%d] unknown entry '%s'", args[i+1], n+1, key)
		}
		if key == "error_log" && sim.LeadsToJournal(value) {
			return fmt.Errorf("failed to open error_log (%s): No such device or address (6)", value)
		}
	}
	return nil
}

// simGit does what git does for a deploy: clone, fetch, rev-parse, log and
// checkout, for the repositories SimulateRepository made.
func simGit(ctx context.Context, m *sim.Machine, owner system.Owner, args []string) (system.Output, error) {
	files := m.Backend().Files
	var gitDir, workTree string
	for len(args) > 0 {
		a := args[0]
		switch {
		case strings.HasPrefix(a, "--git-dir="):
			gitDir = strings.TrimPrefix(a, "--git-dir=")
		case strings.HasPrefix(a, "--work-tree="):
			workTree = strings.TrimPrefix(a, "--work-tree=")
		case a == "-c" && len(args) > 1:
			args = args[1:]
		default:
			return simGitCommand(ctx, files, owner, gitDir, workTree, a, args[1:])
		}
		args = args[1:]
	}
	return simExit(1, "usage: git <command>")
}

func simGitCommand(ctx context.Context, files system.Files, owner system.Owner, gitDir, workTree, command string, args []string) (system.Output, error) {
	var operands []string
	for i, a := range args {
		if a == "--" {
			operands = append(operands, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") {
			operands = append(operands, a)
		}
	}
	switch command {
	case "clone":
		if len(operands) != 2 {
			return simExit(129, "usage: git clone [<options>] [--] <repo> [<dir>]")
		}
		url, dir := operands[0], operands[1]
		state, ok := simFetch(url)
		if !ok {
			return simExit(128, "fatal: repository '%s' not found", url)
		}
		if err := mkdirAll(ctx, files, dir, owner); err != nil {
			return system.Output{}, err
		}
		if err := files.WriteFile(ctx, path.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644, owner); err != nil {
			return system.Output{}, err
		}
		return system.Output{}, simWriteClone(ctx, files, owner, dir, state)
	case "fetch":
		if len(operands) < 1 {
			return simExit(128, "fatal: no remote given")
		}
		state, ok := simFetch(operands[0])
		if !ok {
			return simExit(128, "fatal: repository '%s' not found", operands[0])
		}
		return system.Output{}, simWriteClone(ctx, files, owner, gitDir, state)
	case "rev-parse":
		state, err := simReadClone(ctx, files, gitDir)
		if err != nil || len(operands) == 0 {
			return simExit(128, "fatal: not a git repository")
		}
		ref := strings.TrimSuffix(operands[len(operands)-1], "^{commit}")
		if id, ok := state.Branches[ref]; ok {
			return system.Output{Stdout: []byte(id + "\n")}, nil
		}
		if len(ref) >= 7 && strings.Trim(ref, "0123456789abcdef") == "" {
			for _, id := range state.Branches {
				if strings.HasPrefix(id, ref) {
					return system.Output{Stdout: []byte(id + "\n")}, nil
				}
			}
			simReposMu.RLock()
			r := simRepos[state.URL]
			var found string
			if r != nil {
				for id := range r.commits {
					if strings.HasPrefix(id, ref) {
						found = id
					}
				}
			}
			simReposMu.RUnlock()
			if found != "" {
				return system.Output{Stdout: []byte(found + "\n")}, nil
			}
		}
		return simExit(1, "")
	case "log":
		if len(operands) == 0 {
			return simExit(128, "fatal: bad object")
		}
		c, ok := simCommit(operands[len(operands)-1])
		if !ok {
			return simExit(128, "fatal: bad object")
		}
		return system.Output{Stdout: []byte(c.Author + "\x00" + c.Message + "\n")}, nil
	case "checkout":
		if workTree == "" || len(operands) == 0 {
			return simExit(128, "fatal: this operation must be run in a work tree")
		}
		c, ok := simCommit(operands[0])
		if !ok {
			return simExit(128, "fatal: reference is not a tree: %s", operands[0])
		}
		for _, name := range slices.Sorted(maps.Keys(c.Files)) {
			target := path.Join(workTree, path.Clean("/" + name)[1:])
			if err := mkdirAll(ctx, files, path.Dir(target), owner); err != nil {
				return system.Output{}, err
			}
			if err := files.WriteFile(ctx, target, []byte(c.Files[name]), 0o644, owner); err != nil {
				return system.Output{}, err
			}
		}
		return system.Output{}, nil
	}
	return simExit(1, "git: '%s' is not a git command the simulator knows", command)
}

// simFetch is what fetching a simulated repository gets.
func simFetch(url string) (simClone, bool) {
	simReposMu.RLock()
	defer simReposMu.RUnlock()
	r, ok := simRepos[url]
	if !ok {
		return simClone{}, false
	}
	return simClone{URL: url, Branches: maps.Clone(r.branches)}, true
}

func simWriteClone(ctx context.Context, files system.Files, owner system.Owner, dir string, state simClone) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return files.WriteFile(ctx, path.Join(dir, simCloneFile), data, 0o644, owner)
}

func simReadClone(ctx context.Context, files system.Files, dir string) (simClone, error) {
	var state simClone
	data, err := files.ReadFile(ctx, path.Join(dir, simCloneFile), 1<<20)
	if err != nil {
		return state, err
	}
	return state, json.Unmarshal(data, &state)
}

// simPythonPatches are the patch releases simulated uv installs.
var simPythonPatches = map[string]string{
	"3.9": "3.9.25", "3.10": "3.10.19", "3.11": "3.11.14", "3.12": "3.12.12", "3.13": "3.13.9", "3.14": "3.14.0",
}

// simUV installs a Python the way uv python install lays it out.
func simUV(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	args := cmd.Args
	if len(args) < 2 || args[0] != "python" || args[1] != "install" {
		return simExit(2, "error: the simulator's uv only installs Python")
	}
	var dir, line string
	for i := 2; i < len(args); i++ {
		switch {
		case args[i] == "--install-dir" && i+1 < len(args):
			dir = args[i+1]
			i++
		case args[i] == "--":
			if i+1 < len(args) {
				line = args[i+1]
			}
			i = len(args)
		}
	}
	patch, ok := simPythonPatches[line]
	if dir == "" || !ok {
		return simExit(2, "error: No download found for request: cpython-%s", line)
	}
	files := m.Backend().Files
	bin := path.Join(dir, "cpython-"+patch+"-linux-x86_64-gnu", "bin")
	if err := mkdirAll(ctx, files, bin, system.Owner{}); err != nil {
		return system.Output{}, err
	}
	for _, name := range []string{"python3", "python" + line} {
		if err := files.WriteFile(ctx, path.Join(bin, name), []byte("simulated python "+patch+"\n"), 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return system.Output{}, err
		}
	}
	return system.Output{Stderr: []byte("Installed Python " + patch + "\n")}, nil
}

// simExit is a program that failed the way the real one says.
func simExit(code int, format string, args ...any) (system.Output, error) {
	msg := fmt.Sprintf(format, args...)
	if msg != "" {
		msg += "\n"
	}
	return system.Output{ExitCode: code, Stderr: []byte(msg)}, nil
}
