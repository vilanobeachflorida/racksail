package security

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Where the module keeps what it moves out of accounts' reach, and the
// programs it runs.
const (
	// StateDir is the module's part of the agent's own state, which the
	// panel and the agent's generic operations can't reach.
	StateDir = system.AgentStateDir + "/security"
	// QuarantineDir holds one folder per quarantined file, readable by
	// root alone, so nothing an account runs, nothing the panel serves and
	// nothing the panel's own user can reach it.
	QuarantineDir = StateDir + "/quarantine"
	clamdscan     = "/usr/bin/clamdscan"
	clamscan      = "/usr/bin/clamscan"
	clamdUnit     = "clamav-daemon.service"
	freshclamUnit = "clamav-freshclam.service"
	clamavConfDir = "/etc/clamav"
	clamavDBDir   = "/var/lib/clamav"
)

// The agent renders ClamAV's files itself, from typed settings, and writes
// them through its own view of /etc/clamav: the folder is no location the
// generic file operations reach, so the panel can't write a line of the
// scanner's configuration, which root's services read, that the module
// doesn't. Reads stay allowed, for the drift ledger to compare them.
func init() {
	agent.AllowRead(clamavConfDir)
	agent.AllowUnit(clamdUnit)
	agent.AllowUnit(freshclamUnit)
	agent.AllowUnit("clamav-daemon.socket")
}

var (
	slugPattern       = lazyregexp.New(`^[a-z][a-z0-9]{2,15}$`)
	quarantinePattern = lazyregexp.New(`^q[0-9a-f]{24}$`)
	shaPattern        = lazyregexp.New(`^[0-9a-f]{64}$`)
)

// checkRelative checks a path within an account's files.
func checkRelative(field, p string) error {
	clean, ok := cleanScanPath(p)
	if !ok || clean != p {
		return fmt.Errorf("%s %q must be a clean path within the account's files", field, p)
	}
	return nil
}

// accountRoot is an account's folder, and the view of it that follows no
// symbolic link.
func accountRoot(env *agent.Env, slug string, read bool) (string, system.Files, error) {
	root := system.AccountDir(slug)
	files, err := agent.Beneath(env, root, read)
	if err != nil {
		return "", nil, err
	}
	return root, files, nil
}

// ClamScanInput names the folders and files ClamAV scans.
type ClamScanInput struct {
	Paths []string `json:"paths" minItems:"1" maxItems:"200" doc:"Absolute paths within accounts' folders to scan" example:"/srv/racksail/accounts/alice/sites"`
}

// Validate implements agent.Input.
func (in ClamScanInput) Validate() error {
	if len(in.Paths) == 0 || len(in.Paths) > maxClamPaths {
		return fmt.Errorf("give 1 to %d paths to scan", maxClamPaths)
	}
	for _, p := range in.Paths {
		if err := agent.CheckRead(p); err != nil {
			return err
		}
		if !strings.HasPrefix(p, system.AccountsDir+"/") {
			return fmt.Errorf("%s isn't within an account's folder", p)
		}
	}
	return nil
}

// ClamHit is a file ClamAV found malware in.
type ClamHit struct {
	Path      string `json:"path" doc:"The file's absolute path"`
	Signature string `json:"signature" doc:"The signature that matched" example:"Php.Trojan.WebShell-1"`
}

// ClamScanOutput is what ClamAV found.
type ClamScanOutput struct {
	// Result says whether the scanner had to be started first.
	agent.Result
	Hits []ClamHit `json:"hits" doc:"The files it found malware in"`
	// Errors are files it couldn't read, which aren't a failure of the
	// scan as a whole.
	Errors []string `json:"errors,omitempty" doc:"Files it couldn't scan, with why"`
}

// maxClamPaths is the most paths one call of ClamScan takes.
const maxClamPaths = 200

// ClamScan has ClamAV scan files, starting its scanner first.
var ClamScan = agent.Register(agent.Def[ClamScanInput, ClamScanOutput]{
	Name:    "security.ClamScan",
	Summary: "Scan accounts' files for malware with ClamAV",
	Description: "Starts ClamAV's scanner when it isn't running and has it scan the paths, passing it each file open so it reads " +
		"nothing the agent didn't open, and returns the files it found malware in. Paths that are or pass through symbolic links are refused. " +
		"Starting the scanner is what it changes; a dry run says whether it would.",
	Effects: func(ClamScanInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "start", Target: clamdUnit, Detail: "when it isn't running, to scan"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ClamScanInput) (ClamScanOutput, error) {
		for _, p := range in.Paths {
			if err := agent.CheckNoSymlinks(ctx, env, p); err != nil {
				return ClamScanOutput{}, err
			}
		}
		out := ClamScanOutput{Result: agent.Unchanged(), Hits: []ClamHit{}}
		if st, err := env.System.Units.Status(ctx, clamdUnit); err != nil || st.ActiveState != "active" {
			effect := system.Effect{Type: system.EffectService, Action: "start", Target: clamdUnit, Detail: "to scan"}
			out.Result = agent.Changed(effect)
			if env.Check {
				return out, nil
			}
			if err := env.System.Units.Start(ctx, clamdUnit); err != nil {
				return ClamScanOutput{}, fmt.Errorf("starting ClamAV's scanner: %w", err)
			}
		}
		if env.Check {
			return out, nil
		}
		res, err := env.System.Exec.Run(ctx, clamdscanCommand(in.Paths))
		var exit *system.ExitError
		if err != nil && (!errors.As(err, &exit) || exit.ExitCode > 1) {
			if exit != nil && len(res.Stdout) > 0 {
				// clamdscan exits with 2 when some files couldn't be read;
				// what it did scan still counts.
				parsed := parseClamOutput(res.Stdout)
				if len(parsed.Hits) > 0 || len(parsed.Errors) > 0 {
					parsed.Result = out.Result
					return parsed, nil
				}
			}
			return ClamScanOutput{}, fmt.Errorf("ClamAV: %w", err)
		}
		parsed := parseClamOutput(res.Stdout)
		parsed.Result = out.Result
		return parsed, nil
	},
})

// clamdscanCommand has the scanner scan the paths, each file passed to it
// open so it reads only what the agent opened, with every core and
// printing only what it finds or can't read. It never goes through a
// shell.
func clamdscanCommand(paths []string) system.Command {
	args := append([]string{"--fdpass", "--multiscan", "--infected", "--no-summary", "--stdout"}, paths...)
	return system.Command{Path: clamdscan, Args: args, Timeout: 6 * time.Hour, MaxOutput: 8 << 20}
}

// parseClamOutput reads clamdscan's lines: "<path>: <signature> FOUND"
// for malware and "<path>: <reason> ERROR" for a file it couldn't read.
func parseClamOutput(stdout []byte) ClamScanOutput {
	res := ClamScanOutput{Hits: []ClamHit{}}
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		i := strings.LastIndex(line, ": ")
		if i <= 0 {
			continue
		}
		file, rest := line[:i], line[i+2:]
		switch {
		case strings.HasSuffix(rest, " FOUND"):
			res.Hits = append(res.Hits, ClamHit{Path: file, Signature: strings.TrimSuffix(rest, " FOUND")})
		case strings.HasSuffix(rest, " ERROR") && len(res.Errors) < 100:
			res.Errors = append(res.Errors, file+": "+strings.TrimSuffix(rest, " ERROR"))
		}
	}
	return res
}

// invoke runs another operation within this one, on the same machine and
// in the same mode.
func invoke[Out any](ctx context.Context, env *agent.Env, op agent.Entry, in any) (Out, error) {
	var out Out
	raw, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	res, err := op.Invoke(ctx, env, raw)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(res, &out)
}

// The bounds of the settings ClamAV's files are rendered from, as the
// module's manifest states them.
const (
	minClamFileMB      = 1
	maxClamFileMB      = 2048
	minSignatureChecks = 1
	maxSignatureChecks = 50
)

// maxClamConfig bounds what is read back of each of ClamAV's files to
// compare it with what it should be.
const maxClamConfig = 64 << 10

// clamConfigMode is the mode of ClamAV's files, which are root's and hold
// nothing secret.
const clamConfigMode fs.FileMode = 0o644

// ClamConfigInput is what ClamAV's configuration follows: the module's
// settings, from which the agent renders both of its files.
type ClamConfigInput struct {
	MaxFileMB       int `json:"maxFileMB" minimum:"1" maximum:"2048" doc:"The largest file the scanner reads, in MB"`
	SignatureChecks int `json:"signatureChecks" minimum:"1" maximum:"50" doc:"How many times a day the signature updater checks for new signatures"`
	// RestartScanner is left out while a scan may be using the scanner,
	// which then reads its settings when it next starts.
	RestartScanner bool `json:"restartScanner,omitempty" doc:"Restart the scanner when its settings changed and it runs; left out while a scan may be using it, which then reads them when it next starts"`
}

// clamConfig is the configuration the module's settings ask for.
func clamConfig(s settings, restartScanner bool) ClamConfigInput {
	return ClamConfigInput{MaxFileMB: s.MaxFileMB, SignatureChecks: s.SignatureChecks, RestartScanner: restartScanner}
}

// Validate implements agent.Input.
func (in ClamConfigInput) Validate() error {
	if in.MaxFileMB < minClamFileMB || in.MaxFileMB > maxClamFileMB {
		return fmt.Errorf("the largest file the scanner reads must be from %d to %d MB, not %d", minClamFileMB, maxClamFileMB, in.MaxFileMB)
	}
	if in.SignatureChecks < minSignatureChecks || in.SignatureChecks > maxSignatureChecks {
		return fmt.Errorf("signatures are checked for from %d to %d times a day, not %d", minSignatureChecks, maxSignatureChecks, in.SignatureChecks)
	}
	return nil
}

// clamFile is one of ClamAV's files: what it holds, the service that
// reads it, and whether that service may be restarted to read it.
type clamFile struct {
	path    string
	content []byte
	unit    string
	restart bool
}

// files renders ClamAV's files.
func (in ClamConfigInput) files() []clamFile {
	return []clamFile{
		{path: clamdConf, content: renderClamd(in), unit: clamdUnit, restart: in.RestartScanner},
		{path: freshclamConf, content: renderFreshclam(in), unit: freshclamUnit, restart: true},
	}
}

// clamConfFiles returns the view of /etc/clamav ClamAV's files are written
// through, which follows no symbolic link, or nil while ClamAV's packages
// haven't made the folder.
func clamConfFiles(ctx context.Context, env *agent.Env) (system.Files, error) {
	if _, err := env.System.Files.Stat(ctx, clamavConfDir); errors.Is(err, system.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return env.System.Files.Beneath(clamavConfDir), nil
}

// putClamFile puts one of ClamAV's files in place, root's with mode 0644,
// unless it already is, records it in the drift ledger, and reports
// whether it changed. files is nil only in a dry run before ClamAV is
// installed.
func putClamFile(ctx context.Context, env *agent.Env, files system.Files, f clamFile) (bool, error) {
	if files == nil {
		return true, nil
	}
	info, err := files.Stat(ctx, f.path)
	switch {
	case err == nil && info.IsDir():
		return false, fmt.Errorf("%s is a directory: %w", f.path, system.ErrExists)
	case err == nil && !info.IsSymlink() && info.Perm() == clamConfigMode && info.Owner == "root" && info.Group == "root":
		current, err := files.ReadFile(ctx, f.path, maxClamConfig)
		if err == nil && bytes.Equal(current, f.content) {
			env.RememberFile(ctx, f.path, f.content)
			return false, nil
		}
	case err != nil && !errors.Is(err, system.ErrNotFound):
		return false, err
	}
	if env.Check {
		return true, nil
	}
	if err := files.WriteFile(ctx, f.path, f.content, clamConfigMode, system.Owner{}); err != nil {
		return false, err
	}
	env.RememberFile(ctx, f.path, f.content)
	return true, nil
}

// WriteClamConfig renders ClamAV's configuration and has its services read
// it: the signature updater, which reads its settings only as it starts,
// is restarted when they changed, as is the scanner when it may be. The
// panel can't write in /etc/clamav otherwise, so these files only ever
// hold what the module renders.
var WriteClamConfig = agent.Register(agent.Def[ClamConfigInput, agent.Result]{
	Name:    "security.WriteClamConfig",
	Summary: "Write ClamAV's configuration",
	Description: "Renders clamd.conf and freshclam.conf from the largest file to scan and how often to check for signatures, writes " +
		"them, then restarts the signature updater when its file changed and it runs, so it checks for signatures as often as asked, " +
		"and the scanner when its file changed, it runs and it may be restarted. Nothing happens when both files are as asked.",
	Effects: func(in ClamConfigInput) []system.Effect {
		var out []system.Effect
		for _, f := range in.files() {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: f.path, DiskBytes: int64(len(f.content))})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in ClamConfigInput) (agent.Result, error) {
		files, err := clamConfFiles(ctx, env)
		if err != nil {
			return agent.Result{}, err
		}
		if files == nil && !env.Check {
			return agent.Result{}, fmt.Errorf("ClamAV isn't installed: %s is missing: %w", clamavConfDir, system.ErrNotFound)
		}
		res := agent.Unchanged()
		var restart []string
		for _, f := range in.files() {
			changed, err := putClamFile(ctx, env, files, f)
			if err != nil {
				return agent.Result{}, err
			}
			if !changed {
				continue
			}
			res.Changed = true
			res.Effects = append(res.Effects, system.Effect{Type: system.EffectFile, Action: "write", Target: f.path, DiskBytes: int64(len(f.content))})
			if f.restart {
				restart = append(restart, f.unit)
			}
		}
		for _, u := range restart {
			if st, err := env.System.Units.Status(ctx, u); err != nil || !st.Active() {
				continue
			}
			r, err := invoke[agent.Result](ctx, env, agent.RestartUnit, agent.UnitInput{Name: u})
			if err != nil {
				return agent.Result{}, fmt.Errorf("restarting %s to read its settings: %w", u, err)
			}
			res.Effects = append(res.Effects, r.Effects...)
		}
		return res, nil
	},
})

// ClamInfoInput asks nothing.
type ClamInfoInput struct{}

// Validate implements agent.Input.
func (ClamInfoInput) Validate() error { return nil }

// ClamInfo describes the installed ClamAV and its signatures.
type ClamInfo struct {
	Installed bool   `json:"installed" doc:"Whether ClamAV is installed"`
	Version   string `json:"version,omitempty" doc:"ClamAV's version" example:"1.4.3"`
	// Signatures is the version of the daily signatures, and Updated when
	// they were built; both empty until freshclam has fetched them.
	Signatures string     `json:"signatures,omitempty" doc:"The version of the daily signatures" example:"27460"`
	Updated    *time.Time `json:"updated,omitempty" doc:"When the daily signatures were published"`
	Scanner    string     `json:"scanner,omitempty" doc:"Whether the scanner runs: active, inactive or failed"`
	Updater    string     `json:"updater,omitempty" doc:"Whether the signature updater runs: active, inactive or failed"`
}

// ClamAVInfo reads ClamAV's version and its signatures'.
var ClamAVInfo = agent.Register(agent.Def[ClamInfoInput, ClamInfo]{
	Name:        "security.ClamAVInfo",
	Summary:     "Describe ClamAV and its signatures",
	Description: "Reports ClamAV's version, the version and age of its daily malware signatures, and whether its scanner and signature updater run.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in ClamInfoInput) (ClamInfo, error) {
		if pkgs, err := env.System.Packages.Installed(ctx, "clamav"); err != nil || len(pkgs) == 0 {
			return ClamInfo{}, nil
		}
		info := ClamInfo{Installed: true}
		out, err := env.System.Exec.Run(ctx, system.Command{Path: clamscan, Args: []string{"--version"}, Timeout: time.Minute})
		if err != nil {
			return ClamInfo{}, fmt.Errorf("asking ClamAV its version: %w", err)
		}
		info.Version, info.Signatures, info.Updated = parseClamVersion(string(out.Stdout))
		for unit, field := range map[string]*string{clamdUnit: &info.Scanner, freshclamUnit: &info.Updater} {
			if st, err := env.System.Units.Status(ctx, unit); err == nil {
				*field = st.ActiveState
			}
		}
		return info, nil
	},
})

// parseClamVersion reads "ClamAV 1.4.3/27460/Tue Nov 10 08:23:01 2026",
// which leaves out the signatures before they were fetched.
func parseClamVersion(s string) (version, signatures string, updated *time.Time) {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "ClamAV "))
	parts := strings.SplitN(s, "/", 3)
	version = parts[0]
	if len(parts) == 3 {
		signatures = parts[1]
		if t, err := time.Parse("Mon Jan _2 15:04:05 2006", strings.TrimSpace(parts[2])); err == nil {
			t = t.UTC()
			updated = &t
		}
	}
	return version, signatures, updated
}

// integrityKeyFile holds the key integrity monitoring hashes files with.
// It stays in the agent's state, so the digests the panel keeps can't be
// used to test guesses of what a secret file holds.
const integrityKeyFile = StateDir + "/integrity.key"

// integrityKeyBytes is the key's length.
const integrityKeyBytes = 32

// IntegrityKeyOutput names the key integrity monitoring hashes with.
type IntegrityKeyOutput struct {
	agent.Result
	KeyID string `json:"keyId,omitempty" doc:"A name of the key, which changes when the key does"`
}

// EnsureIntegrityKey makes the key integrity monitoring hashes files with.
var EnsureIntegrityKey = agent.Register(agent.Def[agent.Empty, IntegrityKeyOutput]{
	Name:    "security.EnsureIntegrityKey",
	Summary: "Make the key integrity monitoring hashes files with",
	Description: "Makes a random key in the agent's own state, readable by root alone, when there is none. Integrity monitoring " +
		"keys its digests of system files with it, so what the panel keeps can't be used to confirm guesses of what a secret file holds.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "create", Target: integrityKeyFile, Detail: "when missing"}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (IntegrityKeyOutput, error) {
		if key, err := readIntegrityKey(ctx, env); err == nil {
			return IntegrityKeyOutput{Result: agent.Unchanged(), KeyID: keyID(key)}, nil
		} else if !errors.Is(err, system.ErrNotFound) && !errors.Is(err, fs.ErrNotExist) {
			return IntegrityKeyOutput{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "create", Target: integrityKeyFile}
		if env.Check {
			return IntegrityKeyOutput{Result: agent.Changed(effect)}, nil
		}
		if err := ensureStateDirs(ctx, env, StateDir); err != nil {
			return IntegrityKeyOutput{}, err
		}
		key := make([]byte, integrityKeyBytes)
		if _, err := rand.Read(key); err != nil {
			return IntegrityKeyOutput{}, err
		}
		if err := stateFiles(env).WriteFile(ctx, integrityKeyFile, key, 0o600, system.Owner{}); err != nil {
			return IntegrityKeyOutput{}, err
		}
		return IntegrityKeyOutput{Result: agent.Changed(effect), KeyID: keyID(key)}, nil
	},
})

// readIntegrityKey reads the key, refusing one that isn't root's alone.
func readIntegrityKey(ctx context.Context, env *agent.Env) ([]byte, error) {
	state := stateFiles(env)
	info, err := state.Stat(ctx, integrityKeyFile)
	if err != nil {
		return nil, err
	}
	if !info.Mode.IsRegular() || info.UID != 0 || info.Mode.Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s isn't a file only root reads: %w", integrityKeyFile, system.ErrInvalid)
	}
	key, err := state.ReadFile(ctx, integrityKeyFile, integrityKeyBytes)
	if err != nil {
		return nil, err
	}
	if len(key) != integrityKeyBytes {
		return nil, fmt.Errorf("%s holds %d bytes: %w", integrityKeyFile, len(key), system.ErrInvalid)
	}
	return key, nil
}

// keyID names a key without giving it away.
func keyID(key []byte) string {
	sum := sha256.Sum256(append([]byte("racksail integrity key\x00"), key...))
	return hex.EncodeToString(sum[:8])
}

// HashInput names the system folders whose files are hashed.
type HashInput struct {
	Paths   []string `json:"paths" minItems:"1" maxItems:"30" doc:"The system folders to read"`
	Exclude []string `json:"exclude,omitempty" maxItems:"100" doc:"Patterns of paths to leave out, matched against each path below a folder"`
}

// maxHashedFiles bounds what one check reads, so a folder that holds far
// more than system files can't run the agent out of memory.
const maxHashedFiles = 200_000

// Validate implements agent.Input.
func (in HashInput) Validate() error {
	if len(in.Paths) == 0 || len(in.Paths) > 30 {
		return fmt.Errorf("give 1 to 30 folders")
	}
	for _, p := range in.Paths {
		if !systemPathAllowed(p) {
			return fmt.Errorf("%s isn't a system folder integrity monitoring watches", p)
		}
	}
	for _, p := range in.Exclude {
		if _, err := path.Match(p, "x"); err != nil {
			return fmt.Errorf("pattern %q: %w", p, err)
		}
	}
	return nil
}

// FileHash is what a check records of one file.
type FileHash struct {
	Path string `json:"path" doc:"The file's absolute path"`
	Type string `json:"type" enum:"file,dir,link,other" doc:"What it is"`
	Mode uint32 `json:"mode" doc:"Its permission bits, set-ID bits included"`
	UID  int    `json:"uid" doc:"The user that owns it"`
	GID  int    `json:"gid" doc:"The group that owns it"`
	// Size is left out of files only some may read, whose size can say
	// something of what they hold, such as a password's length.
	Size int64 `json:"size,omitempty" doc:"Its size in bytes; left out of files not everyone may read"`
	// Digest is keyed with a key only the agent reads, so it shows a
	// change without letting anyone test guesses of the contents.
	Digest string `json:"digest,omitempty" doc:"An HMAC-SHA-256 of a file's contents, keyed with a key only the agent reads"`
	Target string `json:"target,omitempty" doc:"Where a symbolic link leads"`
}

// HashOutput lists the files, sorted by path.
type HashOutput struct {
	Files []FileHash `json:"files" doc:"Every file below the folders, sorted by path"`
	// KeyID changes when the key does, which changes every digest.
	KeyID     string `json:"keyId" doc:"A name of the key the digests were made with"`
	Truncated bool   `json:"truncated,omitempty" doc:"Whether there were more files than one check reads"`
}

// HashFiles hashes the files of system folders.
var HashFiles = agent.Register(agent.Def[HashInput, HashOutput]{
	Name:    "security.HashFiles",
	Summary: "Hash the files of system folders",
	Description: "Reads every file below system folders, without following symbolic links, and returns each one's digest, " +
		"permissions and owner, for integrity monitoring. The digests are keyed with a key only the agent reads, files only " +
		"some may read go without their size, and nothing of what the files hold is returned.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in HashInput) (HashOutput, error) {
		key, err := readIntegrityKey(ctx, env)
		if err != nil {
			return HashOutput{}, fmt.Errorf("the integrity key: %w", err)
		}
		out := HashOutput{Files: []FileHash{}, KeyID: keyID(key)}
		for _, root := range in.Paths {
			files := env.System.Files.Beneath(root)
			if err := hashTree(ctx, files, key, root, root, in.Exclude, &out); err != nil {
				return HashOutput{}, err
			}
		}
		sort.Slice(out.Files, func(i, j int) bool { return out.Files[i].Path < out.Files[j].Path })
		return out, nil
	},
})

func excluded(root, p string, patterns []string) bool {
	rel := strings.TrimPrefix(strings.TrimPrefix(p, root), "/")
	base := path.Base(p)
	for _, pat := range patterns {
		if ok, _ := path.Match(pat, rel); ok {
			return true
		}
		if ok, _ := path.Match(pat, base); ok {
			return true
		}
	}
	return false
}

func hashTree(ctx context.Context, files system.Files, key []byte, root, dir string, exclude []string, out *HashOutput) error {
	entries, err := files.ReadDir(ctx, dir)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, system.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", dir, err)
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if excluded(root, e.Path, exclude) {
			continue
		}
		if len(out.Files) >= maxHashedFiles {
			out.Truncated = true
			return nil
		}
		h := FileHash{Path: e.Path, Mode: uint32(e.Mode.Perm() | (e.Mode & (fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky))), UID: e.UID, GID: e.GID}
		switch {
		case e.IsSymlink():
			h.Type, h.Target = "link", e.Target
		case e.IsDir():
			h.Type = "dir"
			out.Files = append(out.Files, h)
			if err := hashTree(ctx, files, key, root, e.Path, exclude, out); err != nil {
				return err
			}
			continue
		case e.Mode.IsRegular():
			h.Type = "file"
			if e.Mode.Perm()&0o004 != 0 {
				h.Size = e.Size
			}
			sum, err := hashFile(ctx, files, key, e.Path)
			if err != nil {
				return fmt.Errorf("reading %s: %w", e.Path, err)
			}
			h.Digest = sum
		default:
			h.Type = "other"
		}
		out.Files = append(out.Files, h)
	}
	return nil
}

func hashFile(ctx context.Context, files system.Files, key []byte, p string) (string, error) {
	r, err := files.Open(ctx, p)
	if err != nil {
		return "", err
	}
	defer r.Close()
	h := hmac.New(sha256.New, key)
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// QuarantineInput moves one file of an account into quarantine.
type QuarantineInput struct {
	ID      string `json:"id" doc:"The quarantined file's id" example:"q0123456789abcdef01234567"`
	Account string `json:"account" doc:"The account's slug"`
	Path    string `json:"path" doc:"The file's path within the account's files"`
	// SHA256 refuses a file that changed since it was found.
	SHA256 string `json:"sha256,omitempty" doc:"The SHA-256 the file had when it was found; a file that changed since is left alone"`
}

// Validate implements agent.Input.
func (in QuarantineInput) Validate() error {
	switch {
	case !quarantinePattern.MatchString(in.ID):
		return fmt.Errorf("%q isn't a quarantine id", in.ID)
	case !slugPattern.MatchString(in.Account):
		return fmt.Errorf("%q isn't an account", in.Account)
	case in.Path == "":
		return fmt.Errorf("name the file")
	case in.SHA256 != "" && !shaPattern.MatchString(in.SHA256):
		return fmt.Errorf("%q isn't a SHA-256", in.SHA256)
	}
	return checkRelative("path", in.Path)
}

// QuarantineOutput describes the file that went into quarantine.
type QuarantineOutput struct {
	agent.Result
	SHA256 string `json:"sha256,omitempty" doc:"The SHA-256 of what was moved"`
	Size   int64  `json:"size,omitempty" doc:"Its size in bytes"`
	Mode   uint32 `json:"mode,omitempty" doc:"Its permission bits"`
}

// quarantineMeta is what the quarantine keeps beside a file.
type quarantineMeta struct {
	Account string    `json:"account"`
	Path    string    `json:"path"`
	SHA256  string    `json:"sha256"`
	Size    int64     `json:"size"`
	Mode    uint32    `json:"mode"`
	At      time.Time `json:"at"`
}

func quarantineFolder(id string) string { return QuarantineDir + "/" + id }

// maxQuarantineMeta bounds what is read of a quarantined file's record.
const maxQuarantineMeta = 64 << 10

// stateFiles is the agent's own state, reached without following any
// symbolic link below it.
func stateFiles(env *agent.Env) system.Files {
	return env.System.Files.Beneath(system.AgentStateDir)
}

// ensureStateDirs makes the module's folders in the agent's state, owned by
// root and closed to everyone else, and refuses one that is there already
// but is a link, isn't a folder or isn't root's.
func ensureStateDirs(ctx context.Context, env *agent.Env, dirs ...string) error {
	if err := ensureRootDir(ctx, env.System.Files.Beneath(path.Dir(system.AgentStateDir)), system.AgentStateDir); err != nil {
		return err
	}
	state := stateFiles(env)
	for _, d := range dirs {
		if err := ensureRootDir(ctx, state, d); err != nil {
			return err
		}
	}
	return nil
}

func ensureRootDir(ctx context.Context, files system.Files, dir string) error {
	info, err := files.Stat(ctx, dir)
	if err == nil {
		if info.IsSymlink() || !info.IsDir() || info.UID != 0 {
			return fmt.Errorf("%s isn't a folder of root's: %w", dir, system.ErrInvalid)
		}
		return nil
	}
	if !errors.Is(err, system.ErrNotFound) && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := files.Mkdir(ctx, dir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return fmt.Errorf("making %s: %w", dir, err)
	}
	return nil
}

// Quarantine moves a file out of an account's files.
var Quarantine = agent.Register(agent.Def[QuarantineInput, QuarantineOutput]{
	Name:    "security.Quarantine",
	Summary: "Move an account's file into quarantine",
	Description: "Copies one of an account's files into the quarantine in the agent's own state, which only root reads, checks the " +
		"copy, and removes the file from the account's folder, following no symbolic link on either side.",
	Effects: func(in QuarantineInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "move", Target: path.Join(system.AccountDir(in.Account), in.Path), Detail: "into quarantine"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in QuarantineInput) (QuarantineOutput, error) {
		root, files, err := accountRoot(env, in.Account, false)
		if err != nil {
			return QuarantineOutput{}, err
		}
		src := path.Join(root, in.Path)
		info, err := files.Stat(ctx, src)
		if err != nil {
			return QuarantineOutput{}, fmt.Errorf("%s: %w", in.Path, err)
		}
		if !info.Mode.IsRegular() {
			return QuarantineOutput{}, fmt.Errorf("%s isn't a regular file: %w", in.Path, system.ErrInvalid)
		}
		effect := system.Effect{Type: system.EffectFile, Action: "move", Target: src, Detail: "into quarantine"}
		if env.Check {
			return QuarantineOutput{Result: agent.Changed(effect), Size: info.Size, Mode: uint32(info.Mode.Perm())}, nil
		}
		dir := quarantineFolder(in.ID)
		if err := ensureStateDirs(ctx, env, StateDir, QuarantineDir, dir); err != nil {
			return QuarantineOutput{}, err
		}
		state := stateFiles(env)
		r, err := files.Open(ctx, src)
		if err != nil {
			return QuarantineOutput{}, err
		}
		h := sha256.New()
		err = state.WriteFrom(ctx, dir+"/file", io.TeeReader(r, h), 0o600, system.Owner{})
		r.Close()
		if err != nil {
			return QuarantineOutput{}, fmt.Errorf("copying %s into quarantine: %w", in.Path, err)
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if in.SHA256 != "" && sum != in.SHA256 {
			_ = state.RemoveAll(ctx, dir)
			return QuarantineOutput{}, fmt.Errorf("%s changed since it was found: %w", in.Path, system.ErrInvalid)
		}
		meta, _ := json.Marshal(quarantineMeta{Account: in.Account, Path: in.Path, SHA256: sum, Size: info.Size, Mode: uint32(info.Mode.Perm()), At: time.Now().UTC()})
		if err := state.WriteFile(ctx, dir+"/meta.json", meta, 0o600, system.Owner{}); err != nil {
			return QuarantineOutput{}, err
		}
		if err := files.Remove(ctx, src); err != nil {
			return QuarantineOutput{}, fmt.Errorf("removing %s: %w", in.Path, err)
		}
		return QuarantineOutput{Result: agent.Changed(effect), SHA256: sum, Size: info.Size, Mode: uint32(info.Mode.Perm())}, nil
	},
})

// ReleaseInput puts a quarantined file back.
type ReleaseInput struct {
	ID      string `json:"id" doc:"The quarantined file's id"`
	Account string `json:"account" doc:"The account's slug"`
	// Path is where it goes, where it was unless given another.
	Path string `json:"path" doc:"Where the file goes within the account's files"`
	Mode uint32 `json:"mode,omitempty" doc:"Its permission bits; 0644 when zero"`
}

// Validate implements agent.Input.
func (in ReleaseInput) Validate() error {
	switch {
	case !quarantinePattern.MatchString(in.ID):
		return fmt.Errorf("%q isn't a quarantine id", in.ID)
	case !slugPattern.MatchString(in.Account):
		return fmt.Errorf("%q isn't an account", in.Account)
	case in.Path == "":
		return fmt.Errorf("name where the file goes")
	case in.Mode&^0o777 != 0:
		return fmt.Errorf("mode %o", in.Mode)
	}
	return checkRelative("path", in.Path)
}

// Release puts a quarantined file back into an account's files.
var Release = agent.Register(agent.Def[ReleaseInput, agent.Result]{
	Name:    "security.Release",
	Summary: "Put a quarantined file back",
	Description: "Writes a quarantined file back into the files of the account it was taken from, owned by the account's user, and " +
		"removes it from the quarantine. It never replaces a file that is there now, and refuses another account's.",
	Effects: func(in ReleaseInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: path.Join(system.AccountDir(in.Account), in.Path), Detail: "out of quarantine"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ReleaseInput) (agent.Result, error) {
		root, files, err := accountRoot(env, in.Account, false)
		if err != nil {
			return agent.Result{}, err
		}
		dst := path.Join(root, in.Path)
		if _, err := files.Stat(ctx, dst); err == nil {
			return agent.Result{}, fmt.Errorf("%s is there now: %w", in.Path, system.ErrExists)
		}
		dir := quarantineFolder(in.ID)
		state := stateFiles(env)
		if info, err := state.Stat(ctx, dir+"/file"); err != nil {
			return agent.Result{}, fmt.Errorf("the quarantined file: %w", err)
		} else if !info.Mode.IsRegular() {
			return agent.Result{}, fmt.Errorf("the quarantined file isn't a regular file: %w", system.ErrInvalid)
		}
		// A file only goes back into the account it was taken from, however
		// the panel asks.
		raw, err := state.ReadFile(ctx, dir+"/meta.json", maxQuarantineMeta)
		if err != nil {
			return agent.Result{}, fmt.Errorf("the quarantined file's record: %w", err)
		}
		var meta quarantineMeta
		if err := json.Unmarshal(raw, &meta); err != nil || meta.Account != in.Account {
			return agent.Result{}, fmt.Errorf("the quarantined file wasn't taken from %s: %w", in.Account, system.ErrInvalid)
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: dst, Detail: "out of quarantine"}
		if env.Check {
			return agent.Changed(effect), nil
		}
		mode := fs.FileMode(in.Mode)
		if mode == 0 {
			mode = 0o644
		}
		r, err := state.Open(ctx, dir+"/file")
		if err != nil {
			return agent.Result{}, err
		}
		err = files.WriteFrom(ctx, dst, r, mode, system.Owner{User: in.Account, Group: in.Account})
		r.Close()
		if err != nil {
			return agent.Result{}, fmt.Errorf("writing %s: %w", in.Path, err)
		}
		if err := state.RemoveAll(ctx, dir); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// PurgeInput names a quarantined file to delete.
type PurgeInput struct {
	ID string `json:"id" doc:"The quarantined file's id"`
}

// Validate implements agent.Input.
func (in PurgeInput) Validate() error {
	if !quarantinePattern.MatchString(in.ID) {
		return fmt.Errorf("%q isn't a quarantine id", in.ID)
	}
	return nil
}

// Purge deletes a quarantined file for good.
var Purge = agent.Register(agent.Def[PurgeInput, agent.Result]{
	Name:        "security.Purge",
	Summary:     "Delete a quarantined file",
	Description: "Deletes a quarantined file for good. Nothing changes when it is gone already.",
	Effects: func(in PurgeInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: quarantineFolder(in.ID)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PurgeInput) (agent.Result, error) {
		dir := quarantineFolder(in.ID)
		return removeState(ctx, env, dir)
	},
})

// removeState deletes a path in the module's state, which is unchanged when
// it is gone already.
func removeState(ctx context.Context, env *agent.Env, p string) (agent.Result, error) {
	state := stateFiles(env)
	if _, err := state.Stat(ctx, p); err != nil {
		if errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return agent.Unchanged(), nil
		}
		return agent.Result{}, err
	}
	effect := system.Effect{Type: system.EffectFile, Action: "delete", Target: p}
	if env.Check {
		return agent.Changed(effect), nil
	}
	if err := state.RemoveAll(ctx, p); err != nil {
		return agent.Result{}, err
	}
	return agent.Changed(effect), nil
}

// ClearState deletes the module's state: the quarantined files and the key
// integrity monitoring hashes with.
var ClearState = agent.Register(agent.Def[agent.Empty, agent.Result]{
	Name:        "security.ClearState",
	Summary:     "Delete the security module's state",
	Description: "Deletes what the security module keeps in the agent's own state: the files in quarantine and the key integrity monitoring hashes files with.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: StateDir}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (agent.Result, error) {
		return removeState(ctx, env, StateDir)
	},
})

// ScanReleaseInput names what a deploy is about to put live: an archive
// uploaded into an account's files, or a folder of them.
type ScanReleaseInput struct {
	Account string `json:"account" doc:"The account's slug"`
	Path    string `json:"path" doc:"The archive or folder within the account's files"`
	// Format is zip, tar or tar.gz for an archive, dir for a folder.
	Format string `json:"format" enum:"zip,tar,tar.gz,dir" doc:"zip, tar or tar.gz for an archive, dir for a folder"`
	// From passes over the files an earlier call read, so a release past
	// one call's bounds is read in parts.
	From int `json:"from,omitempty" minimum:"0" doc:"How many of the files the rules read to pass over first, as the next of an earlier call that stopped at its bounds"`
	// Only reads the files named as PHP, the code a site runs, or only the
	// rest, read for PHP hidden in them, as in an image; From counts the
	// files of the same choice.
	Only string `json:"only,omitempty" enum:"named,unnamed" doc:"Only the files named as PHP (named), or only the others, read for PHP hidden in them (unnamed); every file when left out"`
	// WithinMS stops the check once it has read for that long, as its
	// bounds do, answering what it found and where to read on.
	WithinMS int `json:"withinMs,omitempty" minimum:"0" maximum:"600000" doc:"How long the check reads before it stops as at its bounds, in milliseconds; as long as it takes when left out"`
}

// What a release check reads, by the files' names.
const (
	onlyNamed   = "named"
	onlyUnnamed = "unnamed"
)

// releaseFormats are what a release check reads.
var releaseFormats = []string{"zip", "tar", "tar.gz", "dir"}

// Validate implements agent.Input.
func (in ScanReleaseInput) Validate() error {
	switch {
	case !slugPattern.MatchString(in.Account):
		return fmt.Errorf("%q isn't an account", in.Account)
	case !slices.Contains(releaseFormats, in.Format):
		return fmt.Errorf("format %q", in.Format)
	case in.From < 0:
		return fmt.Errorf("from %d", in.From)
	case in.Only != "" && in.Only != onlyNamed && in.Only != onlyUnnamed:
		return fmt.Errorf("only %q", in.Only)
	case in.WithinMS < 0 || in.WithinMS > 600_000:
		return fmt.Errorf("withinMs %d", in.WithinMS)
	}
	return checkRelative("path", in.Path)
}

// scanClock is what a release check's time to read is measured by.
var scanClock = time.Now

// FileMatch is a file a rule matched.
type FileMatch struct {
	Path string `json:"path" doc:"The file, within the archive or the folder"`
	Match
	SHA256 string `json:"sha256" doc:"The SHA-256 of the file's contents"`
	Size   int64  `json:"size" doc:"Its size in bytes"`
}

// ScanReleaseOutput is what the rules matched.
type ScanReleaseOutput struct {
	// Dir is the folder read, once a link in its place was followed, as a
	// release reached through a site's current link is.
	Dir     string      `json:"dir,omitempty" doc:"The folder read, within the account's files, once a link in the path's place was followed"`
	Matches []FileMatch `json:"matches" doc:"The files a rule matched, with the surest rule of each"`
	// Files counts the files that hold PHP, which the bounds count too:
	// the other files looked at for a shell hidden in them, such as
	// images, aren't counted when they hold none.
	Files int `json:"files" doc:"How many files that hold PHP the rules read"`
	// Truncated says the check stopped at its bounds or once its time to
	// read was up, so files past them went unread; Next is the From that
	// reads on from there.
	Truncated bool `json:"truncated,omitempty" doc:"Whether the check stopped at its bounds, or once its time to read was up, before reading everything"`
	Next      int  `json:"next,omitempty" doc:"When the check stopped, the from that reads on where it stopped"`
}

// Bounds of what one check reads, so a large release or an archive that
// unpacks to far more than it weighs can't hold a deploy up or run the
// agent out of memory. They count the files that hold PHP and what they
// weigh: a release's images and other media are read for a shell hidden in
// them, one at a time, and count for nothing when they hold none, so a
// site with much media isn't taken for one with much code.
var maxReleaseFiles = 200_000

const (
	maxReleaseBytes = 1 << 30
	// maxArchiveBytes bounds what an archive may unpack to while it is
	// read, files the rules skip included.
	maxArchiveBytes = 8 << 30
)

// errBounds stops a check at its bounds.
var errBounds = errors.New("the check reached its bounds")

// ScanRelease runs the web-shell rules over what a deploy puts live.
var ScanRelease = agent.Register(agent.Def[ScanReleaseInput, ScanReleaseOutput]{
	Name:    "security.ScanRelease",
	Summary: "Look for web shells in what a deploy puts live",
	Description: "Runs Racksail's web-shell rules over the PHP files in an archive uploaded for a deploy, or in a folder of an " +
		"account's files, reading them in place without following symbolic links. A link in the folder's own place is followed " +
		"when it leads to another folder of the same account, as a site's current release is reached. What it reads is bounded, " +
		"and an archive is read only as far as it unpacks to a bounded size.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in ScanReleaseInput) (ScanReleaseOutput, error) {
		root, files, err := accountRoot(env, in.Account, true)
		if err != nil {
			return ScanReleaseOutput{}, err
		}
		target := path.Join(root, in.Path)
		out := ScanReleaseOutput{Matches: []FileMatch{}}
		if in.Format == "dir" {
			if target, err = followDirLink(ctx, files, root, target); err != nil {
				return ScanReleaseOutput{}, fmt.Errorf("reading %s: %w", in.Path, err)
			}
			out.Dir = strings.TrimPrefix(strings.TrimPrefix(target, root), "/")
		}
		var read int64
		seen := 0
		var stop time.Time
		if in.WithinMS > 0 {
			stop = scanClock().Add(time.Duration(in.WithinMS) * time.Millisecond)
		}
		check := func(name string, size int64, open func() (io.ReadCloser, error)) error {
			if !Scannable(name, size) {
				return nil
			}
			if named := namedPHP(name); in.Only == onlyNamed && !named || in.Only == onlyUnnamed && named {
				return nil
			}
			if seen < in.From {
				seen++
				return nil
			}
			if !stop.IsZero() && !scanClock().Before(stop) {
				out.Next = seen
				return errBounds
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
				seen++
				return nil
			}
			// The file that would go past the bounds is the next call's
			// first.
			if out.Files >= maxReleaseFiles || read > maxReleaseBytes {
				out.Next = seen
				return errBounds
			}
			seen++
			out.Files++
			read += int64(len(data))
			if m := ScanContent(name, data); len(m) > 0 {
				sum := sha256.Sum256(data)
				out.Matches = append(out.Matches, FileMatch{Path: name, Match: worst(m), SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))})
			}
			return nil
		}
		switch in.Format {
		case "dir":
			err = walkFiles(ctx, files, target, "", check)
		case "zip":
			err = scanZip(ctx, files, target, check)
		default:
			err = scanTar(ctx, files, target, in.Format == "tar.gz", check)
		}
		if errors.Is(err, errBounds) {
			out.Truncated, err = true, nil
		}
		if err != nil {
			return ScanReleaseOutput{}, fmt.Errorf("reading %s: %w", in.Path, err)
		}
		return out, nil
	},
})

// followDirLink follows a link in a folder's place, once, as web hosting's
// copy of a site's current release does, as long as it leads to a folder
// within the same account.
func followDirLink(ctx context.Context, files system.Files, root, p string) (string, error) {
	info, err := files.Stat(ctx, p)
	if err != nil || !info.IsSymlink() {
		return p, err
	}
	target := info.Target
	if !path.IsAbs(target) {
		target = path.Join(path.Dir(p), target)
	}
	target = path.Clean(target)
	if !strings.HasPrefix(target, root+"/") {
		return "", fmt.Errorf("%s leads outside the account's files: %w", p, system.ErrInvalid)
	}
	return target, nil
}

type entryCheck func(name string, size int64, open func() (io.ReadCloser, error)) error

func walkFiles(ctx context.Context, files system.Files, dir, rel string, check entryCheck) error {
	entries, err := files.ReadDir(ctx, dir)
	if err != nil {
		return err
	}
	// In the same order each time, so a check read in parts carries on
	// where it stopped.
	slices.SortFunc(entries, func(a, b system.FileInfo) int { return strings.Compare(a.Path, b.Path) })
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := path.Join(rel, path.Base(e.Path))
		switch {
		case e.IsSymlink():
			continue
		case e.IsDir():
			if err := walkFiles(ctx, files, e.Path, name, check); err != nil {
				return err
			}
		case e.Mode.IsRegular():
			p := e.Path
			if err := check(name, e.Size, func() (io.ReadCloser, error) { return files.Open(ctx, p) }); err != nil {
				return err
			}
		}
	}
	return nil
}

// boundedReader stops reading once the context ends or more than max bytes
// went through it, so neither a slow archive nor one that unpacks to far
// more than it weighs outlasts the check.
type boundedReader struct {
	ctx  context.Context
	r    io.Reader
	left int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if b.left <= 0 {
		return 0, errBounds
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	return n, err
}

func scanZip(ctx context.Context, files system.Files, p string, check entryCheck) error {
	r, err := files.OpenRandom(ctx, p)
	if err != nil {
		return err
	}
	defer r.Close()
	zr, err := zip.NewReader(r, r.Size())
	if err != nil {
		return err
	}
	unpacked := &boundedReader{ctx: ctx, left: maxArchiveBytes}
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		if f.FileInfo().IsDir() || f.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		f := f
		open := func() (io.ReadCloser, error) {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			unpacked.r = rc
			return struct {
				io.Reader
				io.Closer
			}{unpacked, rc}, nil
		}
		if err := check(f.Name, int64(f.UncompressedSize64), open); err != nil {
			return err
		}
	}
	return nil
}

// scanTar reads a tar archive, compressed with gzip or not. Every byte it
// unpacks goes through one bounded reader, the entries it skips included.
func scanTar(ctx context.Context, files system.Files, p string, gzipped bool, check entryCheck) error {
	r, err := files.Open(ctx, p)
	if err != nil {
		return err
	}
	defer r.Close()
	var stream io.Reader = &boundedReader{ctx: ctx, r: r, left: maxArchiveBytes}
	if gzipped {
		gz, err := gzip.NewReader(stream)
		if err != nil {
			return err
		}
		defer gz.Close()
		stream = &boundedReader{ctx: ctx, r: gz, left: maxArchiveBytes}
	}
	tr := tar.NewReader(stream)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if err := check(h.Name, h.Size, func() (io.ReadCloser, error) { return io.NopCloser(tr), nil }); err != nil {
			return err
		}
	}
}
