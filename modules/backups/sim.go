package backups

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server runs restic as the real one would, against
// repositories it keeps as files: a local repository in its directory, and
// one elsewhere under simRemotes, as storage reached over the network
// would keep it, on the machine that stands for what the server's network
// reaches (sim.LAN), or on its own disk when it is on none.
// Backups hold the files they read, deduplicated by their contents;
// restores write them back with their modes, owners and times; keys, retention,
// checks and locks behave as restic's do, and so do its exit codes and its
// JSON output. ssh-keyscan answers for every host with a key of the host's
// own.
func init() {
	sim.RegisterTransient(unitPrefix, simRestic)
	sim.RegisterProgram("/usr/bin/ssh-keyscan", simKeyscan)
}

// simRemotes is where the simulated server keeps repositories it reaches
// over the network.
const simRemotes = "/var/lib/racksail-sim/remote"

// simNetworkOf is the machine whose disk keeps the repositories m reaches
// over the network: the outside of the network it is on, which every
// server on it reaches, as the servers of a cluster reach the same remote
// destinations, and m itself when it is on none.
func simNetworkOf(m *sim.Machine) *sim.Machine {
	if lan := m.LAN(); lan != nil {
		return lan.Outside()
	}
	return m
}

// simRepo is a repository as the simulated restic keeps it: on the disk of
// store, which is the machine restic runs on, m, unless the repository is
// reached over the network.
type simRepo struct {
	m     *sim.Machine
	store *sim.Machine
	root  string
	loc   string
	view  simView
}

type simConfig struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
}

type simKey struct {
	Hash    string    `json:"hash"`
	Created time.Time `json:"created"`
}

// simEntry is a file, directory or link a backup holds.
type simEntry struct {
	Path    string    `json:"path"`
	Type    string    `json:"type"`
	Mode    uint32    `json:"mode"`
	Size    int64     `json:"size,omitempty"`
	MTime   time.Time `json:"mtime"`
	UID     int       `json:"uid"`
	GID     int       `json:"gid"`
	User    string    `json:"user,omitempty"`
	Group   string    `json:"group,omitempty"`
	Content string    `json:"content,omitempty"`
	Target  string    `json:"target,omitempty"`
}

type simSnapshot struct {
	ResticSnapshot
	Entries []simEntry `json:"entries"`
}

func simExitCode(code int, format string, args ...any) (system.Output, error) {
	return system.Output{ExitCode: code, Stderr: []byte(fmt.Sprintf(format, args...) + "\n")}, nil
}

// simRestic runs the restic command of a backup unit.
func simRestic(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
	command, into := u.Command, ""
	if len(command) > 5 && slices.Equal(command[:4], []string{"/bin/sh", "-c", startMarked, "restic"}) {
		into, command = command[4], command[5:]
	}
	if len(command) == 0 || command[0] != resticBinary() {
		return simExitCode(1, "%s: no such program", strings.Join(u.Command, " "))
	}
	files := m.Backend().Files
	if _, err := files.Stat(ctx, resticDir()); err != nil {
		return simExitCode(127, "%s: not installed", command[0])
	}
	env, err := simEnv(ctx, files, u.Property("EnvironmentFile"))
	if err != nil {
		return simExitCode(1, "Failed to load environment files: %v", err)
	}
	view := simViewOf(u)
	if err := view.check(ctx, files); errors.Is(err, system.ErrNotFound) {
		return simExitCode(exitNamespace, "")
	} else if err != nil {
		return system.Output{}, err
	}
	if into != "" {
		if info, err := files.Stat(ctx, view.real(into)+"/"+env["RACKSAIL_MARK"]); err != nil || info.IsDir() {
			return simExitCode(1, "%s isn't the directory it was", into)
		}
	}
	var flags []string
	args := command[1:]
	for len(args) > 0 && strings.HasPrefix(args[0], "--") {
		flags = append(flags, args[0])
		args = args[1:]
	}
	if len(args) == 0 {
		return simExitCode(1, "Fatal: no command given")
	}
	loc, password := env["RESTIC_REPOSITORY"], env["RESTIC_PASSWORD"]
	if loc == "" {
		return simExitCode(1, "Fatal: Please specify repository location (-r or --repository-file)")
	}
	if out, ok, err := simReach(ctx, files, loc, env, flags); !ok || err != nil {
		return out, err
	}
	repo := simRepo{m: m, store: m, root: simRoot(loc), loc: loc, view: view}
	if path.IsAbs(loc) {
		repo.root = view.real(loc)
		// restic locks a repository even to read it.
		locks, err := files.Stat(ctx, repo.root+"/locks")
		switch lock := loc + "/locks/" + simID() + "-tmp-1"; {
		case !view.writes(loc):
			return simExitCode(1, "Fatal: unable to create lock in backend: open %s: read-only file system", lock)
		case err == nil && !locks.IsDir():
			return simExitCode(1, "Fatal: unable to create lock in backend: open %s: not a directory", lock)
		}
	} else {
		repo.store = simNetworkOf(m)
	}
	cmd, rest := args[0], args[1:]
	if cmd == "init" {
		return repo.init(ctx, password)
	}
	if _, err := repo.config(ctx); err != nil {
		return simExitCode(exitNoRepo, "Fatal: repository does not exist: unable to open config file: stat %s/config: no such file or directory", loc)
	}
	keyID, ok, err := repo.open(ctx, password)
	if err != nil {
		return system.Output{}, err
	}
	if !ok {
		return simExitCode(exitWrongKey, "Fatal: wrong password or no key found")
	}
	if cmd != "unlock" && !slices.Contains(rest, noLock) {
		if locked, _ := repo.locked(ctx); locked {
			return simExitCode(exitLocked, "Fatal: unable to create lock in backend: repository is already locked exclusively by PID 4242 on localhost")
		}
	}
	switch cmd {
	case "cat":
		if _, what := flagValues(rest); !slices.Equal(what, []string{"config"}) {
			return simExitCode(1, "Fatal: only cat config is simulated")
		}
		cfg, _ := repo.config(ctx)
		raw, _ := json.Marshal(cfg)
		return system.Output{Stdout: append(raw, '\n')}, nil
	case "backup":
		return repo.backup(ctx, rest)
	case "snapshots":
		return repo.snapshotsCmd(ctx, rest)
	case "forget":
		return repo.forget(ctx, rest)
	case "prune":
		return repo.prune(ctx)
	case "check":
		return repo.check(ctx)
	case "ls":
		return repo.ls(ctx, rest)
	case "restore":
		return repo.restore(ctx, rest)
	case "stats":
		return repo.stats(ctx)
	case "key":
		return repo.key(ctx, rest, keyID)
	case "unlock":
		return system.Output{}, repo.files().RemoveAll(ctx, repo.root+"/locks")
	}
	return simExitCode(1, "Fatal: unknown command %q", cmd)
}

// simEnv reads an environment file as systemd does for the values
// Racksail writes: quoted in single or double quotes.
func simEnv(ctx context.Context, files system.Files, file string) (map[string]string, error) {
	out := map[string]string{}
	if file == "" {
		return out, nil
	}
	data, err := files.ReadFile(ctx, file, 1<<20)
	if err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(v, "'") && strings.HasSuffix(v, "'") && len(v) >= 2:
			v = v[1 : len(v)-1]
		case strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`) && len(v) >= 2:
			v = strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(v[1 : len(v)-1])
		}
		out[k] = v
	}
	return out, sc.Err()
}

// simReach is whether restic reaches the repository's backend with the
// credentials it was given, as the backend would answer.
func simReach(ctx context.Context, files system.Files, loc string, env map[string]string, flags []string) (system.Output, bool, error) {
	scheme, rest, _ := strings.Cut(loc, ":")
	switch {
	case path.IsAbs(loc):
		return system.Output{}, true, nil
	case scheme == "s3" && (env["AWS_ACCESS_KEY_ID"] == "" || env["AWS_SECRET_ACCESS_KEY"] == ""):
		out, err := simExitCode(1, "Fatal: unable to open repository at %s: Access Denied", loc)
		return out, false, err
	case scheme == "b2" && (env["B2_ACCOUNT_ID"] == "" || env["B2_ACCOUNT_KEY"] == ""):
		out, err := simExitCode(1, "Fatal: unable to open B2 backend: $B2_ACCOUNT_ID and $B2_ACCOUNT_KEY are not set")
		return out, false, err
	case scheme == "rest" && env["RESTIC_REST_USERNAME"] != "" && env["RESTIC_REST_PASSWORD"] == "":
		out, err := simExitCode(1, "Fatal: unable to open repository at %s: unexpected HTTP response (401): 401 Unauthorized", loc)
		return out, false, err
	case scheme == "sftp":
		_, hostPath, _ := strings.Cut(rest, "@")
		host, _, _ := strings.Cut(hostPath, ":")
		var command string
		for _, f := range flags {
			if c, ok := strings.CutPrefix(f, "--option=sftp.command="); ok {
				command = c
			}
		}
		known := ""
		for _, part := range strings.Fields(command) {
			if file, ok := strings.CutPrefix(part, "UserKnownHostsFile="); ok {
				data, err := files.ReadFile(ctx, file, 1<<16)
				if err != nil {
					return system.Output{}, false, err
				}
				known = string(data)
			}
		}
		want, _, err := simHostKey(host)
		if err != nil {
			return system.Output{}, false, err
		}
		if !strings.Contains(known, " "+want) {
			out, err := simExitCode(1, "Host key verification failed.\nsubprocess ssh: Connection closed by remote host\nFatal: unable to open repository at %s: unable to start the sftp session, error: EOF", loc)
			return out, false, err
		}
	}
	return system.Output{}, true, nil
}

// simRoot is where the simulated server keeps a repository.
func simRoot(loc string) string {
	if path.IsAbs(loc) {
		return loc
	}
	sum := sha256.Sum256([]byte(loc))
	return simRemotes + "/" + hex.EncodeToString(sum[:8])
}

// simView is what a unit sees of the server's files: directories shown in the
// place of others, by where they are shown, and what it may write, as a unit
// that keeps the whole system read-only says.
type simView struct {
	shown    map[string]simShown
	writable []string
}

type simShown struct {
	source   string
	writable bool
}

func simViewOf(u sim.TransientUnit) simView {
	v := simView{shown: map[string]simShown{}}
	for _, prop := range []string{"BindReadOnlyPaths", "BindPaths"} {
		for _, b := range strings.Fields(strings.Join(u.Properties[prop], " ")) {
			if src, dst, ok := strings.Cut(b, ":"); ok {
				v.shown[dst] = simShown{source: src, writable: prop == "BindPaths"}
			}
		}
	}
	v.writable = strings.Fields(strings.Join(u.Properties["ReadWritePaths"], " "))
	return v
}

// exitNamespace is how systemd ends a unit whose view of the files it can't
// put together.
const exitNamespace = 226

// check fails as systemd does before it starts a unit when a directory that
// is shown, the place it is shown at or one the unit may write isn't there.
func (v simView) check(ctx context.Context, files system.Files) error {
	need := slices.Clone(v.writable)
	for dst, s := range v.shown {
		need = append(need, s.source, dst)
	}
	for _, p := range need {
		if _, err := files.Stat(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// over is the directory shown that a path is in, the closest one.
func (v simView) over(p string) (string, bool) {
	best := ""
	for dst := range v.shown {
		if (p == dst || strings.HasPrefix(p, strings.TrimSuffix(dst, "/")+"/")) && len(dst) > len(best) {
			best = dst
		}
	}
	return best, best != ""
}

// real is the file on the server that the unit finds at a path.
func (v simView) real(p string) string {
	if dst, ok := v.over(p); ok {
		return path.Join(v.shown[dst].source, strings.TrimPrefix(p, dst))
	}
	return p
}

// writes reports whether the unit can write at a path. What is said to be
// writable stays read-only where a read-only snapshot is shown.
func (v simView) writes(p string) bool {
	if dst, ok := v.over(p); ok {
		return v.shown[dst].writable
	}
	return slices.ContainsFunc(v.writable, func(w string) bool { return p == w || strings.HasPrefix(p, w+"/") })
}

// files are the repository's disk, and local those of the machine restic
// runs on, whose files it backs up and restores.
func (r simRepo) files() system.Files { return r.store.Backend().Files }
func (r simRepo) local() system.Files { return r.m.Backend().Files }

func (r simRepo) config(ctx context.Context) (simConfig, error) {
	var cfg simConfig
	data, err := r.files().ReadFile(ctx, r.root+"/config", 1<<16)
	if err != nil {
		return cfg, err
	}
	return cfg, json.Unmarshal(data, &cfg)
}

func passwordHash(p string) string {
	sum := sha256.Sum256([]byte("restic-key:" + p))
	return hex.EncodeToString(sum[:])
}

// simContent is what a backup knows a file's contents by.
func simContent(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func simID() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (r simRepo) init(ctx context.Context, password string) (system.Output, error) {
	files := r.files()
	if _, err := r.config(ctx); err == nil {
		return simExitCode(1, "Fatal: create repository at %s failed: config file already exists", r.loc)
	}
	for _, d := range []string{r.root, r.root + "/keys", r.root + "/snapshots", r.root + "/data", r.root + "/locks"} {
		if err := ensureDir(ctx, files, d, 0o700); err != nil {
			return system.Output{}, err
		}
	}
	cfg := simConfig{Version: 2, ID: simID()}
	raw, _ := json.Marshal(cfg)
	if err := files.WriteFile(ctx, r.root+"/config", raw, 0o600, system.Owner{}); err != nil {
		return system.Output{}, err
	}
	if err := r.addKey(ctx, password); err != nil {
		return system.Output{}, err
	}
	msg, _ := json.Marshal(map[string]any{"message_type": "initialized", "id": cfg.ID, "repository": r.loc})
	return system.Output{Stdout: append(msg, '\n')}, nil
}

func (r simRepo) addKey(ctx context.Context, password string) error {
	raw, _ := json.Marshal(simKey{Hash: passwordHash(password), Created: r.m.Now()})
	return r.files().WriteFile(ctx, r.root+"/keys/"+simID()[:16], raw, 0o600, system.Owner{})
}

// open finds the key a password opens.
func (r simRepo) open(ctx context.Context, password string) (string, bool, error) {
	entries, err := r.files().ReadDir(ctx, r.root+"/keys")
	if err != nil {
		return "", false, err
	}
	for _, e := range entries {
		data, err := r.files().ReadFile(ctx, e.Path, 1<<16)
		if err != nil {
			return "", false, err
		}
		var k simKey
		if json.Unmarshal(data, &k) == nil && k.Hash == passwordHash(password) {
			return path.Base(e.Path), true, nil
		}
	}
	return "", false, nil
}

func (r simRepo) locked(ctx context.Context) (bool, error) {
	entries, err := r.files().ReadDir(ctx, r.root+"/locks")
	if errors.Is(err, system.ErrNotFound) {
		return false, nil
	}
	return len(entries) > 0, err
}

// snapshots reads every snapshot, oldest first.
func (r simRepo) snapshots(ctx context.Context) ([]simSnapshot, error) {
	entries, err := r.files().ReadDir(ctx, r.root+"/snapshots")
	if err != nil {
		return nil, err
	}
	var out []simSnapshot
	for _, e := range entries {
		data, err := r.files().ReadFile(ctx, e.Path, 256<<20)
		if err != nil {
			return nil, err
		}
		var s simSnapshot
		if err := json.Unmarshal(data, &s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, nil
}

// find returns the snapshot an ID or its start names.
func (r simRepo) find(ctx context.Context, id string) (simSnapshot, bool, error) {
	// A backup's file is called as its whole ID.
	if snapshotIDPattern.MatchString(id) {
		var s simSnapshot
		data, err := r.files().ReadFile(ctx, r.root+"/snapshots/"+id, 256<<20)
		if err == nil {
			err = json.Unmarshal(data, &s)
			return s, err == nil, err
		}
		if !errors.Is(err, system.ErrNotFound) {
			return s, false, err
		}
	}
	all, err := r.snapshots(ctx)
	if err != nil {
		return simSnapshot{}, false, err
	}
	for _, s := range all {
		if s.ID == id || (len(id) >= 8 && strings.HasPrefix(s.ID, id)) {
			return s, true, nil
		}
	}
	return simSnapshot{}, false, nil
}

// flagValues splits a command's arguments into its flags, by name, and
// its operands.
func flagValues(args []string) (map[string][]string, []string) {
	flags := map[string][]string{}
	var operands []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			operands = append(operands, args[i+1:]...)
			break
		}
		if name, ok := strings.CutPrefix(a, "--"); ok {
			k, v, _ := strings.Cut(name, "=")
			flags[k] = append(flags[k], v)
			continue
		}
		operands = append(operands, a)
	}
	return flags, operands
}

// excluded reports whether restic's patterns leave a path out.
func excluded(p string, patterns []string) bool {
	for _, pat := range patterns {
		if strings.Contains(pat, "/") {
			if ok, _ := path.Match(pat, p); ok {
				return true
			}
			continue
		}
		if ok, _ := path.Match(pat, path.Base(p)); ok {
			return true
		}
	}
	return false
}

// markedDir reports whether a directory holds a file restic's
// --exclude-if-present names, starting with the header given, and which.
func markedDir(ctx context.Context, files system.Files, dir string, markers []string) (string, bool) {
	for _, m := range markers {
		name, header, _ := strings.Cut(m, ":")
		data, err := files.ReadFile(ctx, path.Join(dir, name), 4096)
		if err == nil && strings.HasPrefix(string(data), header) {
			return name, true
		}
	}
	return "", false
}

func (r simRepo) backup(ctx context.Context, args []string) (system.Output, error) {
	flags, paths := flagValues(args)
	files, local := r.files(), r.local()
	all, err := r.snapshots(ctx)
	if err != nil {
		return system.Output{}, err
	}
	host := ""
	if h := flags["host"]; len(h) > 0 {
		host = h[0]
	}
	tags := slices.Clone(flags["tag"])
	sort.Strings(tags)
	// The parent is the newest snapshot of the same host and paths.
	var parent *simSnapshot
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Hostname == host && slices.Equal(all[i].Paths, paths) {
			parent = &all[i]
			break
		}
	}
	before := map[string]string{}
	if parent != nil {
		for _, e := range parent.Entries {
			before[e.Path] = e.Content
		}
	}
	var sum ResticSummary
	var entries []simEntry
	var problems []string
	seen := map[string]bool{}
	addDir := func(p string, info system.FileInfo) {
		if seen[p] {
			return
		}
		seen[p] = true
		entries = append(entries, simEntry{Path: p, Type: "dir", Mode: uint32(info.Mode), MTime: info.ModTime, UID: info.UID, GID: info.GID, User: info.Owner, Group: info.Group})
	}
	var walk func(p string) error
	walk = func(p string) error {
		if excluded(p, flags["exclude"]) {
			return nil
		}
		info, err := local.Stat(ctx, r.view.real(p))
		if err != nil {
			problems = append(problems, p)
			return nil
		}
		switch {
		case info.IsDir():
			addDir(p, info)
			children, err := local.ReadDir(ctx, r.view.real(p))
			if err != nil {
				return err
			}
			// A directory with a marker restic is told about keeps only
			// the marker.
			if marker, ok := markedDir(ctx, local, r.view.real(p), flags["exclude-if-present"]); ok {
				return walk(path.Join(p, marker))
			}
			for _, c := range children {
				if err := walk(path.Join(p, path.Base(c.Path))); err != nil {
					return err
				}
			}
		case info.IsSymlink():
			entries = append(entries, simEntry{Path: p, Type: "symlink", Mode: uint32(info.Mode), MTime: info.ModTime, UID: info.UID, GID: info.GID, User: info.Owner, Group: info.Group, Target: info.Target})
		default:
			data, err := local.ReadFile(ctx, r.view.real(p), 0)
			if err != nil {
				problems = append(problems, p)
				return nil
			}
			content := simContent(data)
			blob := r.root + "/data/" + content
			if _, err := files.Stat(ctx, blob); errors.Is(err, system.ErrNotFound) {
				if err := files.WriteFile(ctx, blob, data, 0o600, system.Owner{}); err != nil {
					return err
				}
				sum.DataAdded += int64(len(data))
			}
			switch prev, ok := before[p]; {
			case !ok:
				sum.FilesNew++
			case prev != content:
				sum.FilesChanged++
			default:
				sum.FilesUnmodified++
			}
			sum.TotalFilesProcessed++
			sum.TotalBytesProcessed += int64(len(data))
			entries = append(entries, simEntry{Path: p, Type: "file", Mode: uint32(info.Mode), Size: int64(len(data)), MTime: info.ModTime, UID: info.UID, GID: info.GID, User: info.Owner, Group: info.Group, Content: content})
		}
		return nil
	}
	for _, p := range paths {
		// restic keeps the directories above what it backs up.
		for d := path.Dir(p); d != "/" && d != "."; d = path.Dir(d) {
			if info, err := local.Stat(ctx, r.view.real(d)); err == nil {
				addDir(d, info)
			}
		}
		if err := walk(p); err != nil {
			return system.Output{}, err
		}
	}
	sum.DataAddedPacked = sum.DataAdded
	snap := simSnapshot{ResticSnapshot: ResticSnapshot{ID: simID(), Time: r.m.Now(), Hostname: host, Paths: paths, Tags: tags}, Entries: entries}
	snap.ShortID = snap.ID[:8]
	if parent != nil {
		snap.Parent = parent.ID
	}
	sum.SnapshotID = snap.ID
	sum.TotalDuration = 0.25
	snap.Summary = &sum
	raw, _ := json.Marshal(snap)
	if err := files.WriteFile(ctx, r.root+"/snapshots/"+snap.ID, raw, 0o600, system.Owner{}); err != nil {
		return system.Output{}, err
	}
	var out system.Output
	for _, p := range problems {
		line, _ := json.Marshal(map[string]any{"message_type": "error", "error": map[string]string{"message": "permission denied"}, "during": "archival", "item": p})
		out.Stderr = append(append(out.Stderr, line...), '\n')
	}
	line, _ := json.Marshal(struct {
		MessageType string `json:"message_type"`
		ResticSummary
	}{"summary", sum})
	out.Stdout = append(line, '\n')
	if len(problems) > 0 {
		out.ExitCode = exitIncomplete
		out.Stderr = append(out.Stderr, []byte("Warning: at least one source file could not be read\n")...)
	}
	return out, nil
}

func (r simRepo) snapshotsCmd(ctx context.Context, args []string) (system.Output, error) {
	flags, _ := flagValues(args)
	all, err := r.snapshots(ctx)
	if err != nil {
		return system.Output{}, err
	}
	list := []ResticSnapshot{}
	for _, s := range all {
		if matchTags(s.Tags, flags["tag"]) {
			list = append(list, s.ResticSnapshot)
		}
	}
	raw, _ := json.Marshal(list)
	return system.Output{Stdout: append(raw, '\n')}, nil
}

// matchTags reports whether tags match restic's --tag filters: any of the
// filters, each of whose comma-separated tags the snapshot has.
func matchTags(tags []string, filters []string) bool {
	if len(filters) == 0 {
		return true
	}
	for _, f := range filters {
		all := true
		for _, t := range strings.Split(f, ",") {
			if !slices.Contains(tags, t) {
				all = false
			}
		}
		if all {
			return true
		}
	}
	return false
}

func (r simRepo) forget(ctx context.Context, args []string) (system.Output, error) {
	flags, ids := flagValues(args)
	all, err := r.snapshots(ctx)
	if err != nil {
		return system.Output{}, err
	}
	if len(ids) > 0 {
		// Those that are named go whatever the retention says, and restic
		// answers nothing.
		for _, id := range ids {
			if err := r.files().Remove(ctx, r.root+"/snapshots/"+id); err != nil {
				return system.Output{}, err
			}
		}
		return system.Output{}, nil
	}
	keep := Retention{}
	for name, dst := range map[string]*int{"keep-last": &keep.Last, "keep-hourly": &keep.Hourly, "keep-daily": &keep.Daily,
		"keep-weekly": &keep.Weekly, "keep-monthly": &keep.Monthly, "keep-yearly": &keep.Yearly} {
		if v := flags[name]; len(v) > 0 {
			*dst, _ = strconv.Atoi(v[0])
		}
	}
	groups := map[string][]simSnapshot{}
	var order []string
	for _, s := range all {
		if !matchTags(s.Tags, flags["tag"]) {
			continue
		}
		k := s.Hostname + "\x00" + strings.Join(s.Tags, ",")
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], s)
	}
	type group struct {
		Host   string           `json:"host"`
		Tags   []string         `json:"tags"`
		Keep   []ResticSnapshot `json:"keep"`
		Remove []ResticSnapshot `json:"remove"`
	}
	out := []group{}
	for _, k := range order {
		list := groups[k]
		var all []dated
		for _, s := range list {
			all = append(all, dated{ID: s.ID, Time: s.Time})
		}
		kept := keepOf(all, keep)
		g := group{Host: list[0].Hostname, Tags: list[0].Tags, Keep: []ResticSnapshot{}, Remove: []ResticSnapshot{}}
		for _, s := range list {
			if kept[s.ID] {
				g.Keep = append(g.Keep, s.ResticSnapshot)
				continue
			}
			g.Remove = append(g.Remove, s.ResticSnapshot)
			if err := r.files().Remove(ctx, r.root+"/snapshots/"+s.ID); err != nil {
				return system.Output{}, err
			}
		}
		out = append(out, g)
	}
	if len(flags["prune"]) > 0 {
		if _, err := r.prune(ctx); err != nil {
			return system.Output{}, err
		}
	}
	raw, _ := json.Marshal(out)
	return system.Output{Stdout: append(raw, '\n')}, nil
}

// prune removes the data no snapshot uses.
func (r simRepo) prune(ctx context.Context) (system.Output, error) {
	all, err := r.snapshots(ctx)
	if err != nil {
		return system.Output{}, err
	}
	used := map[string]bool{}
	for _, s := range all {
		for _, e := range s.Entries {
			if e.Content != "" {
				used[e.Content] = true
			}
		}
	}
	blobs, err := r.files().ReadDir(ctx, r.root+"/data")
	if err != nil {
		return system.Output{}, err
	}
	for _, b := range blobs {
		if !used[path.Base(b.Path)] {
			if err := r.files().Remove(ctx, b.Path); err != nil {
				return system.Output{}, err
			}
		}
	}
	return system.Output{Stdout: []byte("{\"message_type\":\"summary\"}\n")}, nil
}

// check finds snapshots whose data is missing or changed.
func (r simRepo) check(ctx context.Context) (system.Output, error) {
	all, err := r.snapshots(ctx)
	if err != nil {
		return system.Output{}, err
	}
	var problems []string
	for _, s := range all {
		for _, e := range s.Entries {
			if e.Content == "" {
				continue
			}
			data, err := r.files().ReadFile(ctx, r.root+"/data/"+e.Content, 0)
			if err != nil {
				problems = append(problems, fmt.Sprintf("tree %s: file %q blob %s not found in index", s.ShortID, e.Path, e.Content[:8]))
				continue
			}
			h := sha256.Sum256(data)
			if hex.EncodeToString(h[:]) != e.Content {
				problems = append(problems, fmt.Sprintf("pack for blob %s: ciphertext verification failed", e.Content[:8]))
			}
		}
	}
	if len(problems) > 0 {
		return system.Output{ExitCode: 1, Stderr: []byte(strings.Join(problems, "\n") + "\nFatal: repository contains errors\n")}, nil
	}
	return system.Output{Stdout: []byte("no errors were found\n")}, nil
}

func (r simRepo) ls(ctx context.Context, args []string) (system.Output, error) {
	flags, operands := flagValues(args)
	if len(operands) == 0 {
		return simExitCode(1, "Fatal: no snapshot ID specified")
	}
	snap, ok, err := r.find(ctx, operands[0])
	if err != nil {
		return system.Output{}, err
	}
	if !ok {
		return simExitCode(1, "Fatal: no matching ID found for prefix %q", operands[0])
	}
	dir := "/"
	if len(operands) > 1 {
		dir = operands[1]
	}
	recursive := len(flags["recursive"]) > 0
	var b bytes.Buffer
	head, _ := json.Marshal(struct {
		ResticSnapshot
		StructType  string `json:"struct_type"`
		MessageType string `json:"message_type"`
	}{snap.ResticSnapshot, "snapshot", "snapshot"})
	b.Write(append(head, '\n'))
	below := strings.TrimSuffix(dir, "/") + "/"
	for _, e := range snap.Entries {
		rest, in := strings.CutPrefix(e.Path, below)
		if e.Path != dir && (!in || !recursive && strings.Contains(rest, "/")) {
			continue
		}
		line, _ := json.Marshal(map[string]any{
			"name": path.Base(e.Path), "type": e.Type, "path": e.Path, "uid": e.UID, "gid": e.GID, "size": e.Size,
			"mode": e.Mode, "mtime": e.MTime, "struct_type": "node", "message_type": "node",
		})
		b.Write(append(line, '\n'))
	}
	return system.Output{Stdout: b.Bytes()}, nil
}

func (r simRepo) restore(ctx context.Context, args []string) (system.Output, error) {
	flags, operands := flagValues(args)
	if len(operands) == 0 || len(flags["target"]) == 0 {
		return simExitCode(1, "Fatal: please specify a snapshot and a target")
	}
	snap, ok, err := r.find(ctx, operands[0])
	if err != nil {
		return system.Output{}, err
	}
	if !ok {
		return simExitCode(1, "Fatal: no matching ID found for prefix %q", operands[0])
	}
	_, dry := flags["dry-run"]
	if _, verify := flags["verify"]; dry && verify {
		return simExitCode(1, "Fatal: --dry-run and --verify are mutually exclusive")
	}
	target := flags["target"][0]
	if !dry && !r.view.writes(target) {
		return simExitCode(1, "Fatal: mkdir %s: read-only file system", target)
	}
	target = r.view.real(target)
	// restic restores what a pattern matches part by part, with everything
	// below it and the directories on the way to it. A pattern without a
	// character that stands for others is looked up: there may be thousands.
	var includes [][]string
	named, above := map[string]bool{}, map[string]bool{}
	for _, inc := range flags["include"] {
		if !wellFormed(inc) {
			return simExitCode(1, "Fatal: --include: invalid pattern(s) provided:\n%s", inc)
		}
		inc = strings.TrimSuffix(path.Clean(inc), "/")
		if strings.ContainsAny(inc, `*?[\`) || !path.IsAbs(inc) {
			includes = append(includes, strings.Split(inc, "/"))
			continue
		}
		named[inc] = true
		for dir := path.Dir(inc); !above[dir]; dir = path.Dir(dir) {
			above[dir] = true
		}
	}
	files := r.local()
	var sum RestoreSummary
	wanted := func(p string) bool {
		if len(flags["include"]) == 0 || above[p] {
			return true
		}
		for dir := p; dir != "/"; dir = path.Dir(dir) {
			if named[dir] {
				return true
			}
		}
		parts := strings.Split(p, "/")
		return slices.ContainsFunc(includes, func(inc []string) bool {
			for i := range min(len(inc), len(parts)) {
				if ok, _ := path.Match(inc[i], parts[i]); !ok {
					return false
				}
			}
			return true
		})
	}
	dates := map[string]time.Time{}
	for _, e := range snap.Entries {
		if !wanted(e.Path) {
			continue
		}
		to := path.Join(target, e.Path)
		if dry {
			// What is there from a run before isn't written again.
			switch data, err := files.ReadFile(ctx, to, 0); {
			case e.Type == "dir":
			case e.Type == "file" && err == nil && simContent(data) == e.Content:
				sum.TotalFiles++
				sum.FilesSkipped++
			default:
				sum.TotalFiles++
				sum.FilesRestored++
				sum.TotalBytes += e.Size
				sum.BytesRestored += e.Size
			}
			continue
		}
		dates[to] = e.MTime
		owner := system.Owner{User: e.User, Group: e.Group}
		switch e.Type {
		case "dir":
			if err := errors.Join(ensureDir(ctx, files, to, 0o700), files.Chmod(ctx, to, fs.FileMode(e.Mode))); err != nil {
				return system.Output{}, err
			}
			_ = files.Chown(ctx, to, owner)
		case "symlink":
			if err := ensureDir(ctx, files, path.Dir(to), 0o755); err != nil {
				return system.Output{}, err
			}
			_ = files.Remove(ctx, to)
			if err := files.Symlink(ctx, e.Target, to); err != nil {
				return system.Output{}, err
			}
			sum.TotalFiles++
			sum.FilesRestored++
		default:
			data, err := r.files().ReadFile(ctx, r.root+"/data/"+e.Content, 0)
			if err != nil {
				return simExitCode(1, "Fatal: restoring %s: blob %s not found", e.Path, e.Content[:8])
			}
			if err := ensureDir(ctx, files, path.Dir(to), 0o755); err != nil {
				return system.Output{}, err
			}
			if err := files.WriteFile(ctx, to, data, fs.FileMode(e.Mode).Perm(), owner); err != nil {
				if err := files.WriteFile(ctx, to, data, fs.FileMode(e.Mode).Perm(), system.Owner{}); err != nil {
					return system.Output{}, err
				}
			}
			sum.TotalFiles++
			sum.FilesRestored++
			sum.TotalBytes += int64(len(data))
			sum.BytesRestored += int64(len(data))
		}
	}
	for p, at := range dates {
		if err := r.m.SetModTime(p, at); err != nil {
			return system.Output{}, err
		}
	}
	line, _ := json.Marshal(struct {
		MessageType string `json:"message_type"`
		RestoreSummary
	}{"summary", sum})
	return system.Output{Stdout: append(line, '\n')}, nil
}

func (r simRepo) stats(ctx context.Context) (system.Output, error) {
	all, err := r.snapshots(ctx)
	if err != nil {
		return system.Output{}, err
	}
	blobs, err := r.files().ReadDir(ctx, r.root+"/data")
	if err != nil {
		return system.Output{}, err
	}
	var size int64
	for _, b := range blobs {
		size += b.Size
	}
	raw, _ := json.Marshal(map[string]any{"total_size": size, "total_uncompressed_size": size, "snapshots_count": len(all), "total_blob_count": len(blobs)})
	return system.Output{Stdout: append(raw, '\n')}, nil
}

func (r simRepo) key(ctx context.Context, args []string, current string) (system.Output, error) {
	flags, operands := flagValues(args)
	if len(operands) == 0 {
		return simExitCode(1, "Fatal: no key command given")
	}
	files := r.files()
	switch operands[0] {
	case "list":
		entries, err := files.ReadDir(ctx, r.root+"/keys")
		if err != nil {
			return system.Output{}, err
		}
		type key struct {
			Current bool      `json:"current"`
			ID      string    `json:"id"`
			Created time.Time `json:"created"`
		}
		list := []key{}
		for _, e := range entries {
			data, _ := files.ReadFile(ctx, e.Path, 1<<16)
			var k simKey
			_ = json.Unmarshal(data, &k)
			list = append(list, key{Current: path.Base(e.Path) == current, ID: path.Base(e.Path), Created: k.Created})
		}
		raw, _ := json.Marshal(list)
		return system.Output{Stdout: append(raw, '\n')}, nil
	case "add":
		file := ""
		if v := flags["new-password-file"]; len(v) > 0 {
			file = v[0]
		}
		data, err := r.local().ReadFile(ctx, file, 1<<16)
		if err != nil {
			return simExitCode(1, "Fatal: unable to read the new password file: %v", err)
		}
		return system.Output{}, r.addKey(ctx, strings.TrimRight(string(data), "\n"))
	case "remove":
		if len(operands) != 2 {
			return simExitCode(1, "Fatal: key remove takes one key")
		}
		if operands[1] == current {
			return simExitCode(1, "Fatal: refusing to remove key currently used to access repository")
		}
		if err := files.Remove(ctx, r.root+"/keys/"+operands[1]); err != nil {
			return simExitCode(1, "Fatal: key %s not found", operands[1])
		}
		return system.Output{}, nil
	}
	return simExitCode(1, "Fatal: unknown key command %q", operands[0])
}

// simHostKey is the key a simulated SSH server answers with: one of the
// host's own, the same every time.
func simHostKey(host string) (string, string, error) {
	seed := sha256.Sum256([]byte("simulated ssh host " + host))
	pub, err := ssh.NewPublicKey(ed25519.NewKeyFromSeed(seed[:]).Public())
	if err != nil {
		return "", "", err
	}
	blob := base64.StdEncoding.EncodeToString(pub.Marshal())
	return "ssh-ed25519 " + blob, blob, nil
}

// simKeyscan answers as ssh-keyscan does for a host that runs SSH.
func simKeyscan(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) == 0 {
		return simExitCode(1, "usage: ssh-keyscan host")
	}
	host := cmd.Args[len(cmd.Args)-1]
	key, _, err := simHostKey(host)
	if err != nil {
		return system.Output{}, err
	}
	return system.Output{Stdout: []byte(host + " " + key + "\n"), Stderr: []byte("# " + host + ":22 SSH-2.0-OpenSSH_10.0p2 Debian-7\n")}, nil
}
