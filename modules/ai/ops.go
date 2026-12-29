package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// DownloadInput is a model file to download.
type DownloadInput struct {
	URL    string `json:"url" doc:"Where the file downloads from, over HTTPS"`
	SHA256 string `json:"sha256" doc:"The SHA-256 the file must have"`
	Size   int64  `json:"size" doc:"The file's size, in bytes"`
	Path   string `json:"path" doc:"Where the file goes, under the models' directory"`
}

// Validate implements agent.Validator.
func (in DownloadInput) Validate() error {
	if err := system.CheckFetchURL(in.URL); err != nil || !strings.HasPrefix(in.URL, "https://") {
		return fmt.Errorf("model URL %q must be https: %w", in.URL, system.ErrInvalid)
	}
	if len(in.SHA256) != 64 || strings.Trim(in.SHA256, "0123456789abcdef") != "" {
		return fmt.Errorf("checksum %q: %w", in.SHA256, system.ErrInvalid)
	}
	if in.Size <= 0 {
		return fmt.Errorf("size %d: %w", in.Size, system.ErrInvalid)
	}
	return checkModelPath(in.Path)
}

// ModelFile names a model's file.
type ModelFile struct {
	Path string `json:"path" doc:"The model's file, under the models' directory"`
}

// Validate implements agent.Validator.
func (in ModelFile) Validate() error { return checkModelPath(in.Path) }

// ModelProgress is how much of a model's file is on the server.
type ModelProgress struct {
	Bytes int64 `json:"bytes" doc:"How much of the file is on the server, in bytes"`
	Done  bool  `json:"done" doc:"Whether the whole file is there and verified"`
}

// SpeedInput is a speed test to run, within the local service's caps.
type SpeedInput struct {
	Path    string `json:"path" doc:"The model's file"`
	Threads int    `json:"threads" doc:"How many threads the test computes with"`
	// MemoryMax and CPUPercent are the service's caps, which the test
	// keeps to as well.
	MemoryMax  int64 `json:"memoryMax" doc:"The most memory the test may use, in bytes, as the service may"`
	CPUPercent int   `json:"cpuPercent" doc:"The CPU time the test may use, in percent of one core, as the service may"`
}

// Validate implements agent.Validator.
func (in SpeedInput) Validate() error {
	if in.Threads < 1 || in.Threads > 256 {
		return fmt.Errorf("threads %d: %w", in.Threads, system.ErrInvalid)
	}
	if in.MemoryMax < 1<<20 {
		return fmt.Errorf("memory cap %d: %w", in.MemoryMax, system.ErrInvalid)
	}
	if in.CPUPercent < 1 || in.CPUPercent > 100*1024 {
		return fmt.Errorf("CPU cap %d%%: %w", in.CPUPercent, system.ErrInvalid)
	}
	return checkModelPath(in.Path)
}

// ServiceInput is the local model service's units.
type ServiceInput struct {
	Units []ServiceUnit `json:"units" doc:"The units, in the order they are installed"`
	// Stop are the units stopped when any unit changed.
	Stop []string `json:"stop,omitempty" doc:"The units stopped when any unit changed, so the next question starts them with the new settings"`
}

// ServiceUnit is one unit file.
type ServiceUnit struct {
	Name    string `json:"name" doc:"The unit's name"`
	Content []byte `json:"content" doc:"The unit file"`
}

// Validate implements agent.Validator.
func (in ServiceInput) Validate() error {
	if len(in.Units) == 0 {
		return fmt.Errorf("no units: %w", system.ErrInvalid)
	}
	for _, u := range in.Units {
		if err := (agent.EnsureUnitInput{Name: u.Name, Content: u.Content}).Validate(); err != nil {
			return err
		}
	}
	for _, name := range in.Stop {
		if !slices.ContainsFunc(in.Units, func(u ServiceUnit) bool { return u.Name == name }) {
			return fmt.Errorf("unit %q to stop isn't one of the service's: %w", name, system.ErrInvalid)
		}
	}
	return nil
}

func checkModelPath(p string) error {
	if path.Dir(p) != modelDir || !strings.HasSuffix(p, ".gguf") || path.Clean(p) != p {
		return fmt.Errorf("model file %q must be a .gguf file in %s: %w", p, modelDir, system.ErrInvalid)
	}
	return nil
}

// The suffixes of a download's part file and of the note that a file was
// verified, which spares hashing gigabytes on every reconcile.
const (
	partSuffix     = ".part"
	verifiedSuffix = ".sha256"
)

// downloadAttempts is how many times a download picks up again within one
// run after the connection broke.
const downloadAttempts = 5

// downloadEffect is a model's download as the change preview shows it,
// with the bytes it fetches and the disk it takes, so the preview's
// estimate counts gigabytes a model may need.
func downloadEffect(in DownloadInput) system.Effect {
	return system.Effect{
		Type: system.EffectDownload, Action: "download", Target: in.Path, Source: in.URL,
		DownloadBytes: in.Size, DiskBytes: in.Size,
		Detail: "checked against its SHA-256 before it is used; an interrupted download picks up where it stopped",
	}
}

// downloads holds a lock for each model file being downloaded: the
// model's own reconcile and the local service's both make sure a file is
// there, and the second to come waits for the first rather than adding to
// the same part file at once, then finds the file verified.
var downloads = &pathLocks{held: map[string]chan struct{}{}}

type pathLocks struct {
	mu   sync.Mutex
	held map[string]chan struct{}
}

// lock waits until no one else holds p, then holds it until unlock is
// called.
func (l *pathLocks) lock(ctx context.Context, p string) (unlock func(), err error) {
	for {
		l.mu.Lock()
		wait, busy := l.held[p]
		if !busy {
			done := make(chan struct{})
			l.held[p] = done
			l.mu.Unlock()
			return func() {
				l.mu.Lock()
				delete(l.held, p)
				l.mu.Unlock()
				close(done)
			}, nil
		}
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-wait:
		}
	}
}

// DownloadModel downloads a model file where it doesn't exist yet,
// picking up where an earlier download stopped, and checks it against its
// checksum before it takes the file's place.
var DownloadModel = agent.Register(agent.Def[DownloadInput, agent.Result]{
	Name:    "ai.DownloadModel",
	Summary: "Download a model file",
	Description: "Downloads a model's GGUF file over HTTPS into the models' directory, asking for the rest of the file where an earlier " +
		"download stopped, checks the whole file against its SHA-256 and size, and only then puts it in place. A file that doesn't " +
		"match is thrown away. Nothing happens when the verified file is there already.",
	Effects: func(in DownloadInput) []system.Effect {
		return []system.Effect{downloadEffect(in)}
	},
	Run: func(ctx context.Context, env *agent.Env, in DownloadInput) (agent.Result, error) {
		files := env.System.Files
		if verified(ctx, files, in.Path, in.SHA256, in.Size) {
			return agent.Unchanged(), nil
		}
		effect := downloadEffect(in)
		if env.Check {
			return agent.Changed(effect), nil
		}
		unlock, err := downloads.lock(ctx, in.Path)
		if err != nil {
			return agent.Result{}, err
		}
		defer unlock()
		if verified(ctx, files, in.Path, in.SHA256, in.Size) {
			return agent.Unchanged(), nil
		}
		requester, ok := env.System.Packages.(system.Requester)
		if !ok {
			return agent.Result{}, fmt.Errorf("this server can't download: %w", errors.ErrUnsupported)
		}
		appender, ok := files.(system.Appender)
		if !ok {
			return agent.Result{}, fmt.Errorf("this server can't resume downloads: %w", errors.ErrUnsupported)
		}
		if err := ensureModelDir(ctx, files); err != nil {
			return agent.Result{}, err
		}
		part := in.Path + partSuffix
		have, err := fileSize(ctx, files, part)
		if err != nil {
			return agent.Result{}, err
		}
		if have > in.Size {
			if err := files.Remove(ctx, part); err != nil {
				return agent.Result{}, err
			}
			have = 0
		}
		var lastErr error
		for attempt := 0; attempt < downloadAttempts && have < in.Size; attempt++ {
			added, err := fetchRange(ctx, requester, appender, files, in, part, have)
			have += added
			if err == nil {
				continue
			}
			if ctx.Err() != nil {
				return agent.Result{}, ctx.Err()
			}
			lastErr = err
			if added == 0 {
				// Nothing came this time; wait a little before asking again.
				select {
				case <-ctx.Done():
					return agent.Result{}, ctx.Err()
				case <-time.After(time.Duration(attempt+1) * time.Second):
				}
			}
		}
		if have < in.Size {
			if lastErr == nil {
				lastErr = errors.New("the download ended early")
			}
			return agent.Result{}, fmt.Errorf("downloading %s: %d of %d bytes: %w", in.URL, have, in.Size, lastErr)
		}
		sum, err := hashFile(ctx, files, part)
		if err != nil {
			return agent.Result{}, err
		}
		if sum != in.SHA256 {
			_ = files.Remove(ctx, part)
			return agent.Result{}, fmt.Errorf("%s has the SHA-256 %s, not %s; the download was thrown away: %w", in.URL, sum, in.SHA256, system.ErrInvalid)
		}
		if err := files.Rename(ctx, part, in.Path); err != nil {
			return agent.Result{}, err
		}
		if err := files.WriteFile(ctx, in.Path+verifiedSuffix, []byte(in.SHA256+"\n"), 0o644, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// fetchRange asks for the file from an offset on and adds what comes to
// the part file. A server that sends the whole file again starts it over.
func fetchRange(ctx context.Context, rq system.Requester, ap system.Appender, files system.Files, in DownloadInput, part string, from int64) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, in.URL, nil)
	if err != nil {
		return 0, err
	}
	if from > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(from, 10)+"-")
	}
	resp, err := rq.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusPartialContent && from > 0:
	case resp.StatusCode == http.StatusOK:
		if from > 0 {
			if err := files.Remove(ctx, part); err != nil && !missing(err) {
				return 0, err
			}
			return ap.AppendFrom(ctx, part, io.LimitReader(resp.Body, in.Size), 0o644, system.Owner{})
		}
	default:
		return 0, fmt.Errorf("%s answered %s", in.URL, resp.Status)
	}
	return ap.AppendFrom(ctx, part, io.LimitReader(resp.Body, in.Size-from), 0o644, system.Owner{})
}

// verified reports whether a model's file is there with the note that it
// matched its checksum.
func verified(ctx context.Context, files system.Files, p, sum string, size int64) bool {
	fi, err := files.Stat(ctx, p)
	if err != nil || fi.Size != size {
		return false
	}
	note, err := files.ReadFile(ctx, p+verifiedSuffix, 128)
	return err == nil && strings.TrimSpace(string(note)) == sum
}

func fileSize(ctx context.Context, files system.Files, p string) (int64, error) {
	fi, err := files.Stat(ctx, p)
	if missing(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return fi.Size, nil
}

func missing(err error) bool {
	return errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist)
}

func hashFile(ctx context.Context, files system.Files, p string) (string, error) {
	r, err := files.Open(ctx, p)
	if err != nil {
		return "", err
	}
	defer r.Close()
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// removeEmptyDirs removes dir, the models' directory or that of the
// assistant terminals, and the module's own once the last thing in them is
// gone, so removing the module leaves nothing behind.
func removeEmptyDirs(ctx context.Context, files system.Files, check bool, dir string) {
	if check {
		return
	}
	for _, d := range []string{dir, path.Dir(dir)} {
		entries, err := files.ReadDir(ctx, d)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := files.Remove(ctx, d); err != nil {
			return
		}
	}
}

func ensureModelDir(ctx context.Context, files system.Files) error {
	for _, d := range []string{path.Dir(modelDir), modelDir} {
		if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return nil
}

// RemoveModel removes a model's file, what an unfinished download left
// and the note that it was verified.
var RemoveModel = agent.Register(agent.Def[ModelFile, agent.Result]{
	Name:        "ai.RemoveModel",
	Summary:     "Remove a model file",
	Description: "Removes a model's file from the models' directory, with an unfinished download of it. Nothing happens when it is gone.",
	Effects: func(in ModelFile) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: in.Path}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ModelFile) (agent.Result, error) {
		files := env.System.Files
		var found []string
		for _, p := range []string{in.Path, in.Path + partSuffix, in.Path + verifiedSuffix} {
			if _, err := files.Stat(ctx, p); err == nil {
				found = append(found, p)
			} else if !missing(err) {
				return agent.Result{}, err
			}
		}
		if len(found) == 0 {
			removeEmptyDirs(ctx, files, env.Check, modelDir)
			return agent.Unchanged(), nil
		}
		effects := make([]system.Effect, 0, len(found))
		for _, p := range found {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: p})
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		for _, p := range found {
			if err := files.Remove(ctx, p); err != nil && !missing(err) {
				return agent.Result{}, err
			}
		}
		removeEmptyDirs(ctx, files, false, modelDir)
		return agent.Changed(effects...), nil
	},
})

// StatModel says how much of a model's file is on the server, which the
// model picker shows while it downloads.
var StatModel = agent.Register(agent.Def[ModelFile, ModelProgress]{
	Name:     "ai.StatModel",
	Summary:  "Say how far a model's download got",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in ModelFile) (ModelProgress, error) {
		files := env.System.Files
		if fi, err := files.Stat(ctx, in.Path); err == nil {
			_, noteErr := files.Stat(ctx, in.Path+verifiedSuffix)
			return ModelProgress{Bytes: fi.Size, Done: noteErr == nil}, nil
		}
		n, err := fileSize(ctx, files, in.Path+partSuffix)
		return ModelProgress{Bytes: n}, err
	},
})

// benchResult is one line of what llama-bench writes as JSON.
type benchResult struct {
	NPrompt int     `json:"n_prompt"`
	NGen    int     `json:"n_gen"`
	AvgTS   float64 `json:"avg_ts"`
}

// benchUnit starts the names of the transient units speed tests run in.
const benchUnit = "racksail-ai-llama-bench"

// benchCommand is systemd-run running llama.cpp's benchmark as a unit of
// its own: as the local service's user, within the service's memory and
// CPU caps, and at the lowest CPU and disk priority, so a test on a busy
// server waits for what the sites leave over as the service does. It reaches
// the models as the service does too, which its user can't on its own.
func benchCommand(in SpeedInput, unit string) system.Command {
	dir := llamaDir()
	args := []string{"--quiet", "--wait", "--pipe", "--collect", "--unit=" + unit,
		"--description=Speed test of a local model for the assistant",
		"--uid=" + llamaUser, "--gid=" + llamaUser,
		"--property=Nice=19", "--property=CPUSchedulingPolicy=idle", "--property=IOSchedulingClass=idle",
		"--property=CPUWeight=1", "--property=IOWeight=1",
		"--property=CPUQuota=" + strconv.Itoa(in.CPUPercent) + "%",
		"--property=MemoryMax=" + strconv.FormatInt(in.MemoryMax, 10), "--property=MemorySwapMax=0",
		"--property=NoNewPrivileges=yes", "--property=PrivateTmp=yes", "--property=ProtectSystem=strict", "--property=ProtectHome=yes",
		"--property=TemporaryFileSystem=" + system.StateDir + ":ro", "--property=BindReadOnlyPaths=" + modelDir,
		"--setenv=LD_LIBRARY_PATH=" + dir, "--working-directory=" + dir,
		"--", dir + "/llama-bench", "-m", in.Path, "-p", "128", "-n", "64", "-r", "2", "-t", strconv.Itoa(in.Threads), "-o", "json"}
	return system.Command{Path: systemdRun, Args: args, Timeout: 10 * time.Minute, MaxOutput: 1 << 20}
}

const systemdRun = "/usr/bin/systemd-run"

// SpeedTest runs llama.cpp's benchmark with a model: it reads a short
// prompt and writes a short answer, and says how fast it did each.
var SpeedTest = agent.Register(agent.Def[SpeedInput, SpeedResult]{
	Name:    "ai.SpeedTest",
	Summary: "Measure how fast a model answers",
	Description: "Runs llama.cpp's benchmark with the model as the local service's user, within the service's memory and CPU caps and at " +
		"the lowest CPU and disk priority, reading a 128-token prompt and writing 64 tokens, and answers with the tokens a second of each.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in SpeedInput) (SpeedResult, error) {
		if _, err := env.System.Files.Stat(ctx, in.Path); err != nil {
			return SpeedResult{}, err
		}
		unit := benchUnit + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		out, err := env.System.Exec.Run(ctx, benchCommand(in, unit))
		if err != nil {
			return SpeedResult{}, fmt.Errorf("llama-bench: %s: %w", firstLine(out.Stderr), err)
		}
		return parseBench(out.Stdout, in.Threads)
	},
})

// EnsureService installs the units of the local model service or of an
// assistant terminal, and stops the running service only when one of them
// changed: a model or settings switched take over at the next question, and
// a resync that finds everything as it was leaves an answer being written,
// or an open terminal, alone.
var EnsureService = agent.Register(agent.Def[ServiceInput, agent.Result]{
	Name:    "ai.EnsureService",
	Summary: "Install a service of the assistant's",
	Description: "Installs or updates the systemd units of the local model service or of an assistant terminal, then stops the units named, when " +
		"they run and any unit changed, so they start with what changed the next time they are used. Nothing happens when every unit is as asked.",
	Effects: func(in ServiceInput) []system.Effect {
		out := make([]system.Effect, 0, len(in.Units))
		for _, u := range in.Units {
			out = append(out, system.Effect{Type: system.EffectService, Action: "install", Target: u.Name})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in ServiceInput) (agent.Result, error) {
		var res agent.Result
		for _, u := range in.Units {
			r, err := invoke[agent.Result](ctx, env, agent.EnsureUnit, agent.EnsureUnitInput{Name: u.Name, Content: u.Content})
			if err != nil {
				return res, err
			}
			if r.Changed {
				res.Changed = true
				res.Effects = append(res.Effects, r.Effects...)
			}
		}
		if !res.Changed {
			return res, nil
		}
		for _, name := range in.Stop {
			st, err := env.System.Units.Status(ctx, name)
			if err != nil || !st.Active() {
				continue
			}
			r, err := invoke[agent.Result](ctx, env, agent.StopUnit, agent.UnitInput{Name: name})
			if err != nil {
				return res, err
			}
			res.Effects = append(res.Effects, r.Effects...)
		}
		return res, nil
	},
})

// invoke runs another agent operation from within one.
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

func parseBench(out []byte, threads int) (SpeedResult, error) {
	var results []benchResult
	if err := json.Unmarshal(out, &results); err != nil {
		return SpeedResult{}, fmt.Errorf("llama-bench wrote no results: %w", err)
	}
	r := SpeedResult{Threads: threads}
	for _, b := range results {
		switch {
		case b.NPrompt > 0 && b.NGen == 0:
			r.PromptPerSecond = b.AvgTS
		case b.NGen > 0 && b.NPrompt == 0:
			r.TokensPerSecond = b.AvgTS
		}
	}
	if r.TokensPerSecond == 0 {
		return SpeedResult{}, errors.New("llama-bench measured no answer")
	}
	return r, nil
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return "no message"
	}
	return s
}
