package containers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The agent operations of the containers module. Each one validates what it
// is given, reaches the engines only through system.Containers, and does
// nothing when what it would do is done already.

// Bounds on what operations take.
const (
	maxEngineConfig = 64 << 10
	maxLogTail      = 5000
	maxWaitSeconds  = 600
)

// engineName names an engine for people.
func engineName(e system.EngineRef) string {
	name := runtimeName(e.Runtime)
	if e.Rootless() {
		name = "Podman of the account " + e.User
	}
	return name
}

// engineErr gives an engine's failure the module's code: the server's
// engine by its name, an account's by the account.
func engineErr(e system.EngineRef, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, system.ErrEngineStopped) && e.Rootless():
		return ErrAccountStopped.Wrap(err, "account", e.User)
	case errors.Is(err, system.ErrEngineStopped):
		return ErrEngineStopped.Wrap(err, "engine", runtimeName(e.Runtime))
	case errors.Is(err, system.ErrNotFound), errors.Is(err, system.ErrInvalid), errors.Is(err, system.ErrExists):
		return err
	}
	var coded *i18n.Error
	if errors.As(err, &coded) {
		return err
	}
	if e.Rootless() {
		return ErrAccountFailed.Wrap(err, "account", e.User, "reason", err.Error())
	}
	return ErrEngineFailed.Wrap(err, "engine", runtimeName(e.Runtime), "reason", err.Error())
}

// resolve fills in the user ID of an account's rootless engine, which only
// the machine knows, as the agent's streams do: only an account's user has
// an engine reached here.
func resolve(ctx context.Context, env *agent.Env, e system.EngineRef) (system.EngineRef, error) {
	return system.ResolveEngine(ctx, env.System.Users, e)
}

// checkEngine validates an engine named in an input; rootless engines get
// their user ID on the machine.
func checkEngine(e system.EngineRef) error { return e.ValidateNamed() }

// EnsureEngineInput makes an engine ready to run containers.
type EnsureEngineInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine"`
	// Config is daemon.json for Docker Engine, or Podman's containers.conf
	// drop-in.
	Config     []byte `json:"config,omitempty" doc:"daemon.json for Docker Engine, or the containers.conf drop-in for Podman"`
	Registries []byte `json:"registries,omitempty" doc:"Podman's registries.conf drop-in, for mirrors"`
	// Slice is the account's slice, for its rootless Podman.
	Slice string `json:"slice,omitempty" doc:"The account's slice, which its rootless Podman runs in"`
}

// Validate implements agent.Input.
func (in EnsureEngineInput) Validate() error {
	if err := checkEngine(in.Engine); err != nil {
		return err
	}
	if len(in.Config) > maxEngineConfig || len(in.Registries) > maxEngineConfig {
		return fmt.Errorf("the engine's settings are larger than %d bytes", maxEngineConfig)
	}
	if in.Engine.Runtime == system.RuntimeDocker && (len(in.Config) == 0 || !json.Valid(in.Config)) {
		return errors.New("the settings of Docker Engine must be JSON")
	}
	if in.Engine.Runtime == system.RuntimeDocker && len(in.Registries) > 0 {
		return errors.New("the mirrors of Docker Engine are in its daemon.json")
	}
	if in.Engine.Rootless() != (in.Slice != "") || in.Engine.Rootless() && in.Slice != system.AccountSlice(in.Engine.User) {
		return errors.New("an account's Podman runs in the account's own slice, and only it")
	}
	return checkEngineSettings(in.Engine.Runtime, in.Config, in.Registries)
}

// settingsFile is one of an engine's settings files as it should be, and
// as it was before, which a change that the engine doesn't take puts back.
type settingsFile struct {
	path       string
	content    []byte
	previous   []byte
	hadOne     bool
	changes    bool
	removeOnly bool
}

// settingsFiles are the files of an engine's settings and how they differ
// from what the machine has: a file with nothing to write goes.
func settingsFiles(ctx context.Context, env *agent.Env, in EnsureEngineInput) ([]settingsFile, error) {
	want := map[string][]byte{}
	switch in.Engine.Runtime {
	case system.RuntimeDocker:
		want[dockerConfigFile] = in.Config
	default:
		want[podmanConfigFile] = in.Config
		want[podmanRegistriesFile] = in.Registries
	}
	var out []settingsFile
	for _, p := range sortedKeys(want) {
		f := settingsFile{path: p, content: want[p]}
		current, err := env.System.Files.ReadFile(ctx, p, maxEngineConfig+1)
		switch {
		case err == nil:
			f.previous, f.hadOne = current, true
			f.changes = !bytes.Equal(current, f.content)
			f.removeOnly = len(f.content) == 0
		case errors.Is(err, system.ErrNotFound):
			f.changes = len(f.content) > 0
		default:
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// put writes a settings file, or removes it when it has nothing to say,
// making the directories it is in.
func put(ctx context.Context, env *agent.Env, p string, content []byte, exists bool) error {
	files := env.System.Files
	if len(content) == 0 {
		if !exists {
			return nil
		}
		return files.Remove(ctx, p)
	}
	for _, dir := range []string{path.Dir(path.Dir(p)), path.Dir(p)} {
		if _, err := files.Stat(ctx, dir); errors.Is(err, system.ErrNotFound) {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				return err
			}
		}
	}
	return files.WriteFile(ctx, p, content, 0o644, system.Owner{})
}

// putBack puts the settings files back as they were before.
func putBack(ctx context.Context, env *agent.Env, files []settingsFile) error {
	var errs []error
	for _, f := range files {
		if !f.changes {
			continue
		}
		if err := put(ctx, env, f.path, f.previous, true); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// The engines' programs, which read their settings before they are used.
const (
	progDockerd = "/usr/sbin/dockerd"
	progPodman  = "/usr/bin/podman"
)

// checkSettings has the engine read settings before they are written, as
// it would when it starts: dockerd --validate for Docker Engine's
// daemon.json, and podman info with the drop-in on top of its own for
// Podman. Settings it refuses never reach it. An engine too old to check
// them says so, and they are taken as they are.
func checkSettings(ctx context.Context, env *agent.Env, runtime string, config []byte) error {
	if len(config) == 0 {
		return nil
	}
	cmd := system.Command{Path: progDockerd, Args: []string{"--validate", "--config-file", "/dev/stdin"}, Stdin: config, Timeout: time.Minute}
	if runtime == system.RuntimePodman {
		cmd = system.Command{
			Path: progPodman, Args: []string{"info", "--format", "{{.Version.Version}}"}, Stdin: config, Timeout: time.Minute,
			Env: []string{"CONTAINERS_CONF_OVERRIDE=/dev/stdin"},
		}
	}
	_, err := env.System.Exec.Run(ctx, cmd)
	var exit *system.ExitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &exit) && strings.Contains(exit.Stderr, "unknown flag: --validate"):
		return nil
	case errors.As(err, &exit):
		return ErrSettingsRefused.New("engine", runtimeName(runtime), "reason", settingsProblem(exit.Stderr))
	}
	return err
}

// settingsProblem is the part of what an engine said about its settings
// that people need.
func settingsProblem(stderr string) string {
	msg := strings.TrimSpace(stderr)
	for _, prefix := range []string{"unable to configure the Docker daemon with file /dev/stdin: ", "Error: "} {
		msg = strings.TrimPrefix(msg, prefix)
	}
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	if msg == "" {
		msg = "it gave no reason"
	}
	return msg
}

// answers waits for an engine to answer after it was started, for as long
// as Docker Engine needs to come up.
func answers(ctx context.Context, c system.Containers, e system.EngineRef, within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		_, err := c.Ping(ctx, e)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// SettingsInput is settings an engine reads before they're written.
type SettingsInput struct {
	Runtime string `json:"runtime" enum:"docker,podman" doc:"docker for Docker Engine's daemon.json, podman for its containers.conf drop-in"`
	Config  []byte `json:"config" doc:"The settings"`
}

// Validate implements agent.Input.
func (in SettingsInput) Validate() error {
	if in.Runtime != system.RuntimeDocker && in.Runtime != system.RuntimePodman {
		return fmt.Errorf("container runtime %q", in.Runtime)
	}
	if len(in.Config) == 0 || len(in.Config) > maxEngineConfig {
		return fmt.Errorf("settings of 1 to %d bytes", maxEngineConfig)
	}
	return checkEngineSettings(in.Runtime, in.Config, nil)
}

// SettingsCheck says what an engine made of settings.
type SettingsCheck struct {
	// Checked says the engine is installed and read them.
	Checked bool   `json:"checked" doc:"Whether the engine is installed and read the settings"`
	Problem string `json:"problem,omitempty" doc:"Why it refused them"`
}

// CheckEngineSettings has an engine read settings, as it would when it
// starts, without writing them anywhere.
var CheckEngineSettings = agent.Register(agent.Def[SettingsInput, SettingsCheck]{
	Name:        "containers.CheckEngineSettings",
	Summary:     "Check a container engine's settings",
	Description: "Has Docker Engine or Podman read settings as it would when it starts, dockerd --validate or podman info, and says whether it takes them. Nothing is written; an engine that isn't installed reads nothing.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in SettingsInput) (SettingsCheck, error) {
		_, service := engineUnits(in.Runtime)
		st, err := env.System.Units.Status(ctx, service)
		if err != nil {
			return SettingsCheck{}, err
		}
		if st.LoadState == "not-found" {
			return SettingsCheck{}, nil
		}
		if err := checkSettings(ctx, env, in.Runtime, in.Config); err != nil {
			if ErrSettingsRefused.Is(err) {
				reason, _ := i18n.From(err).Params["reason"].(string)
				return SettingsCheck{Checked: true, Problem: reason}, nil
			}
			return SettingsCheck{}, err
		}
		return SettingsCheck{Checked: true}, nil
	},
})

// engineUnits are the units of the server's engines: the socket that
// starts them and the service.
func engineUnits(runtime string) (socket, service string) {
	if runtime == system.RuntimeDocker {
		return "docker.socket", "docker.service"
	}
	return "podman.socket", "podman.service"
}

// podmanRestart starts the containers of root Podman whose restart policy
// says so when the server boots, which Podman, having no daemon, leaves to
// it.
const podmanRestart = "podman-restart.service"

// EnsureEngine makes an engine ready.
var EnsureEngine = agent.Register(agent.Def[EnsureEngineInput, agent.Result]{
	Name:    "containers.EnsureEngine",
	Summary: "Make a container engine ready",
	Description: "Writes the settings of Docker Engine or Podman, once the engine has read them and accepted them, and starts it, restarting Docker Engine when its settings changed, " +
		"which keeps containers running; when it doesn't come back with them, the settings before are put back. " +
		"For an account, starts its rootless Podman in the account's slice, kept running while nobody is signed in.",
	Effects: func(in EnsureEngineInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "start", Target: engineName(in.Engine)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in EnsureEngineInput) (agent.Result, error) {
		var effects []system.Effect
		changed := false
		units := env.System.Units
		socket, service := engineUnits(in.Engine.Runtime)
		if !in.Engine.Rootless() {
			st, err := units.Status(ctx, service)
			if err != nil {
				return agent.Result{}, err
			}
			if st.LoadState == "not-found" {
				if env.Check {
					return agent.Changed(system.Effect{Type: system.EffectService, Action: "start", Target: service}), nil
				}
				return agent.Result{}, fmt.Errorf("%s isn't installed: %w", engineName(in.Engine), system.ErrNotFound)
			}
		}
		files, err := settingsFiles(ctx, env, in)
		if err != nil {
			return agent.Result{}, err
		}
		written := false
		for _, f := range files {
			if !f.changes {
				continue
			}
			action := "write"
			if f.removeOnly {
				action = "delete"
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: action, Target: f.path})
			written, changed = true, true
		}
		if written && !env.Check {
			if err := checkSettings(ctx, env, in.Engine.Runtime, in.Config); err != nil {
				return agent.Result{}, err
			}
			for _, f := range files {
				if f.changes {
					if err := put(ctx, env, f.path, f.content, f.hadOne); err != nil {
						return agent.Result{}, err
					}
				}
			}
		}
		if in.Engine.Rootless() {
			e, err := resolve(ctx, env, in.Engine)
			if err != nil {
				return agent.Result{}, err
			}
			if env.Check {
				if _, err := env.System.Containers.Ping(ctx, e); err != nil {
					effects = append(effects, system.Effect{Type: system.EffectService, Action: "start", Target: engineName(e)})
					return agent.Changed(effects...), nil
				}
				return agent.Result{Changed: changed, Effects: effects}, nil
			}
			c, err := env.System.Containers.EnableRootless(ctx, system.RootlessSetup{User: e.User, UID: e.UID, Slice: in.Slice})
			if err != nil {
				return agent.Result{}, err
			}
			if c {
				changed = true
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "start", Target: engineName(e)})
			}
			return agent.Result{Changed: changed, Effects: effects}, nil
		}
		var enable []string
		boot := []string{socket, service}
		if in.Engine.Runtime == system.RuntimePodman {
			boot = append(boot, podmanRestart)
		}
		for _, u := range boot {
			us, err := units.Status(ctx, u)
			if err != nil {
				return agent.Result{}, err
			}
			if us.LoadState != "not-found" && us.UnitFileState != "enabled" {
				enable = append(enable, u)
			}
		}
		if len(enable) > 0 {
			changed = true
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "enable", Target: strings.Join(enable, ", ")})
			if !env.Check {
				if err := units.Enable(ctx, enable...); err != nil {
					return agent.Result{}, err
				}
			}
		}
		// Podman's socket starts its service on the first request.
		target := service
		if in.Engine.Runtime == system.RuntimePodman {
			target = socket
		}
		ts, err := units.Status(ctx, target)
		if err != nil {
			return agent.Result{}, err
		}
		switch {
		case !ts.Active():
			changed = true
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "start", Target: target})
			if !env.Check {
				if err := units.Start(ctx, target); err != nil {
					return agent.Result{}, err
				}
			}
		case written && in.Engine.Runtime == system.RuntimeDocker:
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: service, Detail: "containers keep running"})
			if env.Check {
				break
			}
			failed := units.Restart(ctx, service)
			if failed == nil {
				failed = answers(ctx, env.System.Containers, in.Engine, 30*time.Second)
			}
			if failed != nil {
				// Docker Engine didn't come back with its new settings: the
				// ones before go back, and it starts with them again.
				rolledBack := ErrSettingsRolledBack.Wrap(failed, "engine", engineName(in.Engine), "reason", i18n.From(failed).Message)
				if err := putBack(ctx, env, files); err != nil {
					return agent.Result{}, errors.Join(rolledBack, fmt.Errorf("putting the settings before back: %w", err))
				}
				if err := units.Restart(ctx, service); err != nil {
					return agent.Result{}, errors.Join(rolledBack, fmt.Errorf("starting %s with the settings before: %w", engineName(in.Engine), err))
				}
				return agent.Result{}, rolledBack
			}
		}
		return agent.Result{Changed: changed, Effects: effects}, nil
	},
})

// EngineInput names an engine.
type EngineInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine"`
	// IfUnused leaves an engine that still has containers as it is, as
	// when the last app of an owner goes and others may remain.
	IfUnused bool `json:"ifUnused,omitempty" doc:"Leave the engine as it is while it still has containers"`
}

// Validate implements agent.Input.
func (in EngineInput) Validate() error { return checkEngine(in.Engine) }

// engineUsed reports whether a running engine still has containers.
func engineUsed(ctx context.Context, c system.Containers, e system.EngineRef) (bool, error) {
	list, err := c.ListContainers(ctx, e, nil)
	if errors.Is(err, system.ErrEngineStopped) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return len(list) > 0, nil
}

// stopContainers stops every container of an engine that runs, paused
// ones too, each given the time its settings give it, and reports what it
// stopped. Containers don't stop with their engine: Docker Engine keeps
// them running while it is stopped (live-restore), Podman needs no daemon
// for them, and an account's Podman would only kill them as its user's
// systemd stops. An engine that doesn't answer has none to stop.
func stopContainers(ctx context.Context, env *agent.Env, e system.EngineRef) ([]system.Effect, error) {
	c := env.System.Containers
	list, err := c.ListContainers(ctx, e, nil)
	if errors.Is(err, system.ErrEngineStopped) {
		return nil, nil
	}
	if err != nil {
		return nil, engineErr(e, err)
	}
	var effects []system.Effect
	for _, ctr := range list {
		if !ctr.Running() && ctr.State != "paused" {
			continue
		}
		effects = append(effects, system.Effect{Type: system.EffectProcess, Action: "stop", Target: "container " + ctr.Name})
		if env.Check {
			continue
		}
		if err := halt(ctx, c, e, ctr, 0); err != nil && !errors.Is(err, system.ErrNotFound) {
			return effects, engineErr(e, err)
		}
	}
	return effects, nil
}

// halt stops a container that runs or is paused. One that is paused goes on
// first, since frozen processes can't end by themselves and would be killed.
func halt(ctx context.Context, c system.Containers, e system.EngineRef, ctr system.ContainerInfo, timeout time.Duration) error {
	if ctr.State == "paused" {
		if err := c.UnpauseContainer(ctx, e, ctr.Name); err != nil {
			return err
		}
	}
	return c.StopContainer(ctx, e, ctr.Name, timeout)
}

// StopEngine stops an engine, as turning the module off does.
var StopEngine = agent.Register(agent.Def[EngineInput, agent.Result]{
	Name:    "containers.StopEngine",
	Summary: "Stop a container engine",
	Description: "Stops every container of Docker Engine or Podman, which would otherwise keep running without it, then stops the engine and keeps it from starting at boot; " +
		"an account's rootless Podman stops with its containers. Images, containers and data stay.",
	Effects: func(in EngineInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectProcess, Action: "stop", Target: "the containers of " + engineName(in.Engine)},
			{Type: system.EffectService, Action: "stop", Target: engineName(in.Engine)},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in EngineInput) (agent.Result, error) {
		if in.Engine.Rootless() {
			if _, err := env.System.Users.LookupUser(ctx, in.Engine.User); errors.Is(err, system.ErrNotFound) {
				return agent.Unchanged(), nil
			}
			e, err := resolve(ctx, env, in.Engine)
			if err != nil {
				return agent.Result{}, err
			}
			stop := system.Effect{Type: system.EffectService, Action: "stop", Target: engineName(e)}
			if _, err := env.System.Containers.Ping(ctx, e); err != nil {
				if !errors.Is(err, system.ErrInvalid) || in.IfUnused {
					return agent.Unchanged(), nil
				}
				// Something the account put in the place of its Podman's
				// socket doesn't keep it running: its user's systemd stops
				// its Podman and containers all the same.
				if !env.Check {
					if _, err := env.System.Containers.DisableRootless(ctx, e.User, false); err != nil {
						return agent.Result{}, err
					}
				}
				return agent.Changed(stop), nil
			}
			if in.IfUnused {
				if used, err := engineUsed(ctx, env.System.Containers, e); err != nil || used {
					return agent.Unchanged(), err
				}
			}
			effects, err := stopContainers(ctx, env, e)
			if err != nil {
				return agent.Result{}, err
			}
			effects = append(effects, stop)
			if env.Check {
				return agent.Changed(effects...), nil
			}
			if _, err := env.System.Containers.DisableRootless(ctx, e.User, false); err != nil {
				return agent.Result{}, err
			}
			return agent.Changed(effects...), nil
		}
		if in.IfUnused {
			if used, err := engineUsed(ctx, env.System.Containers, in.Engine); err != nil || used {
				return agent.Unchanged(), err
			}
		}
		effects, err := stopContainers(ctx, env, in.Engine)
		if err != nil {
			return agent.Result{}, err
		}
		units := env.System.Units
		socket, service := engineUnits(in.Engine.Runtime)
		var disable []string
		boot := []string{socket, service}
		if in.Engine.Runtime == system.RuntimePodman {
			boot = append(boot, podmanRestart)
		}
		for _, u := range boot {
			st, err := units.Status(ctx, u)
			if err != nil {
				return agent.Result{}, err
			}
			if st.LoadState == "not-found" {
				continue
			}
			if u != podmanRestart && (st.Active() || st.ActiveState == "activating") {
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "stop", Target: u})
				if !env.Check {
					if err := units.Stop(ctx, u); err != nil {
						return agent.Result{}, err
					}
				}
			}
			if st.UnitFileState == "enabled" {
				disable = append(disable, u)
			}
		}
		if len(disable) > 0 {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "disable", Target: strings.Join(disable, ", ")})
			if !env.Check {
				if err := units.Disable(ctx, disable...); err != nil {
					return agent.Result{}, err
				}
			}
		}
		return agent.Result{Changed: len(effects) > 0, Effects: effects}, nil
	},
})

// StartInput names containers of an engine to start, in order.
type StartInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine"`
	Names  []string         `json:"names" maxItems:"1024" doc:"The containers, in the order they start"`
}

// Validate implements agent.Input.
func (in StartInput) Validate() error {
	if err := checkEngine(in.Engine); err != nil {
		return err
	}
	if len(in.Names) > 1024 {
		return errors.New("at most 1024 containers at once")
	}
	for _, n := range in.Names {
		if !system.ValidContainerName(n) {
			return fmt.Errorf("container name %q", n)
		}
	}
	return nil
}

// StartContainers starts containers that are there, as turning the module
// on again does for those stopping it stopped.
var StartContainers = agent.Register(agent.Def[StartInput, agent.Result]{
	Name:        "containers.StartContainers",
	Summary:     "Start containers",
	Description: "Starts the containers named, in their order, those paused going on again; containers that run already, or that aren't there, are left as they are.",
	Effects: func(in StartInput) []system.Effect {
		out := make([]system.Effect, 0, len(in.Names))
		for _, n := range in.Names {
			out = append(out, system.Effect{Type: system.EffectProcess, Action: "start", Target: "container " + n})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in StartInput) (agent.Result, error) {
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return agent.Result{}, err
		}
		c := env.System.Containers
		var effects []system.Effect
		for _, name := range in.Names {
			info, err := c.InspectContainer(ctx, e, name)
			switch {
			case errors.Is(err, system.ErrNotFound):
				continue
			case errors.Is(err, system.ErrEngineStopped) && env.Check:
				effects = append(effects, system.Effect{Type: system.EffectProcess, Action: "start", Target: "container " + name})
				continue
			case err != nil:
				return agent.Result{}, engineErr(e, err)
			case info.State == "running" || info.State == "restarting":
				continue
			}
			effects = append(effects, system.Effect{Type: system.EffectProcess, Action: "start", Target: "container " + name})
			if env.Check {
				continue
			}
			if info.State == "paused" {
				err = c.UnpauseContainer(ctx, e, name)
			} else {
				settledCtx, settled := agent.SettledMounts(ctx)
				if err := repin(settledCtx, env, e, name); err != nil {
					settled()
					return agent.Result{}, err
				}
				err = c.StartContainer(settledCtx, e, name)
				settled()
			}
			if err != nil {
				return agent.Result{}, engineErr(e, err)
			}
		}
		return agent.Result{Changed: len(effects) > 0, Effects: effects}, nil
	},
})

// RemoveEngine removes what an engine kept.
var RemoveEngine = agent.Register(agent.Def[EngineInput, agent.Result]{
	Name:    "containers.RemoveEngine",
	Summary: "Remove what a container engine kept",
	Description: "Removes the images, containers and settings the server's engine kept, once its software is gone or stopped, " +
		"or an account's rootless Podman with its images and container storage.",
	Effects: func(in EngineInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: "the images and containers of " + engineName(in.Engine)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in EngineInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "delete", Target: "the images and containers of " + engineName(in.Engine)}
		if in.Engine.Rootless() {
			if _, err := env.System.Users.LookupUser(ctx, in.Engine.User); errors.Is(err, system.ErrNotFound) {
				return agent.Unchanged(), nil
			}
			// Only an account's user has a Podman to remove: root's is the
			// server's own.
			e, err := resolve(ctx, env, in.Engine)
			if err != nil {
				return agent.Result{}, err
			}
			if in.IfUnused {
				if _, err := env.System.Containers.Ping(ctx, e); err != nil {
					// A Podman that doesn't run can't say what it holds.
					return agent.Unchanged(), nil
				}
				if used, err := engineUsed(ctx, env.System.Containers, e); err != nil || used {
					return agent.Unchanged(), err
				}
			}
			if env.Check {
				return agent.Changed(effect), nil
			}
			changed, err := env.System.Containers.DisableRootless(ctx, e.User, true)
			if err != nil || !changed {
				return agent.Unchanged(), err
			}
			return agent.Changed(effect), nil
		}
		if in.IfUnused {
			if used, err := engineUsed(ctx, env.System.Containers, in.Engine); err != nil || used {
				return agent.Unchanged(), err
			}
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		changed, err := env.System.Containers.RemoveEngineData(ctx, in.Engine)
		if err != nil {
			return agent.Unchanged(), err
		}
		if err := unpinEngine(ctx, env, in.Engine); err != nil {
			return agent.Unchanged(), err
		}
		if !changed {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effect), nil
	},
})

// allowedSource reports whether a container of an engine may mount a
// directory or file of the server: data below /srv/racksail, out of every
// account's directory, and the data disks, the server's time zone
// read-only, and the engine's own socket for the server's engines; an
// account's only what is in its own directory.
func allowedSource(e system.EngineRef, m system.ContainerMount) error {
	if m.Type != "bind" {
		return nil
	}
	p := m.Source
	if under(p, system.RunDir) || p == system.RunDir || reservedAgentPath(p) {
		return fmt.Errorf("%s holds Racksail's own sockets and state", p)
	}
	if e.Rootless() {
		if !under(p, system.AccountDir(e.User)) && !(m.ReadOnly && slices.Contains(readOnlyHostFiles, p)) {
			return fmt.Errorf("an account's containers mount only what is in its own directory, not %s", p)
		}
		return nil
	}
	switch {
	case p == e.Socket():
		return nil
	case m.ReadOnly && slices.Contains(readOnlyHostFiles, p):
		return nil
	case p == system.AccountsDir || under(p, system.AccountsDir):
		// An account could put a link to anywhere in its directory, which
		// the server's engine, running as root, would follow.
		return fmt.Errorf("the server's containers mount nothing of an account's directory, as %s is", p)
	case under(p, "/srv/racksail"), under(p, system.DataDisksDir):
		return nil
	}
	return fmt.Errorf("containers mount directories below /srv/racksail or on a data disk, not %s", p)
}

// rootOwned reports whether a bind mount is of what root alone keeps: the
// server's engine's socket and the server's time zone.
func rootOwned(e system.EngineRef, m system.ContainerMount) bool {
	return !e.Rootless() && m.Source == e.Socket() || m.ReadOnly && slices.Contains(readOnlyHostFiles, m.Source)
}

// accountOwned reports whether an ID is an account's user's or one its
// rootless containers run as, which may change what they own.
func accountOwned(id int) bool {
	last := system.AccountSubIDs(system.AccountUIDMax)
	return id >= system.AccountUIDMin && id <= system.AccountUIDMax || id >= system.SubIDStart && id < last.Start+last.Count
}

// checkBinds refuses what a container would mount through a symbolic link,
// and for the server's engines through a directory an account or its
// containers may write in. An engine mounts a path as it finds it each
// time the container starts, so a link put in its place would have the
// server's engine, which runs as root, mount whatever it names. Only what
// is there is checked: a preview runs before the steps that make the
// directories of data volumes and a stack's own, without following links,
// and nothing makes a path of the server an app or a stack mounts as it
// is, which missingBind refuses before the container is made.
func checkBinds(ctx context.Context, env *agent.Env, e system.EngineRef, mounts []system.ContainerMount) error {
	for _, m := range mounts {
		if m.Type != "bind" || rootOwned(e, m) {
			continue
		}
		base, err := dataBase(e, m.Source)
		if err != nil {
			return err
		}
		var levels []string
		for d := m.Source; d != base && under(d, base); d = path.Dir(d) {
			levels = append(levels, d)
		}
		levels = append(levels, base)
		slices.Reverse(levels)
		files := env.System.Files.Beneath(base)
		for i, d := range levels {
			info, err := files.Stat(ctx, d)
			if errors.Is(err, system.ErrNotFound) {
				break
			}
			if err != nil {
				return err
			}
			if info.IsSymlink() {
				return fmt.Errorf("%s is a symbolic link, which containers don't mount: %w", d, system.ErrInvalid)
			}
			if !e.Rootless() && i < len(levels)-1 && writableByAccount(info) {
				return fmt.Errorf("%s may be changed by an account, which could put a link in the place of %s: %w", d, m.Source, system.ErrInvalid)
			}
		}
	}
	return nil
}

// missingBind refuses a container whose bind mount's source isn't there,
// which an engine won't make, with the module's own error naming the path
// rather than the engine's refusal.
func missingBind(ctx context.Context, env *agent.Env, e system.EngineRef, mounts []system.ContainerMount) error {
	for _, m := range mounts {
		if m.Type != "bind" || rootOwned(e, m) {
			continue
		}
		base, err := dataBase(e, m.Source)
		if err != nil {
			return err
		}
		_, err = env.System.Files.Beneath(base).Stat(ctx, m.Source)
		if errors.Is(err, system.ErrNotFound) {
			return ErrHostPathMissing.New("path", m.Source)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// writableByAccount reports whether an account's user or containers may
// write in a directory: they own it, or it is their group's to write.
func writableByAccount(info system.FileInfo) bool {
	return accountOwned(info.UID) || accountOwned(info.GID) && info.Mode.Perm()&0o020 != 0
}

// reservedAgentPath reports paths only the agent may reach.
func reservedAgentPath(p string) bool {
	for _, r := range []string{system.AgentStateDir, system.AgentLogDir, system.StateDir, system.ConfigDir} {
		if p == r || under(p, r) {
			return true
		}
	}
	return agent.ServersData(p)
}

// EnsureContainerInput is a container as it should be.
type EnsureContainerInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine"`
	// Name is the container's, for the audit trail.
	Name    string               `json:"name" doc:"The container's name"`
	Spec    system.ContainerSpec `json:"spec" doc:"The container's settings"`
	Running bool                 `json:"running,omitempty" doc:"Whether it runs"`
	// Waits leaves a container that is to run to be started later, by what
	// it waits for, such as a restore of its data.
	Waits bool `json:"waits,omitempty" doc:"Whether a container that is to run isn't started now: one that runs goes on, and any other is only made, for what it waits for to start"`
	// Pull fetches the image again even when the engine has it, as an
	// update does.
	Pull bool                 `json:"pull,omitempty" doc:"Whether the image is pulled again even when the engine has it"`
	Auth *system.RegistryAuth `json:"auth,omitempty" doc:"How to sign in to the image's registry"`
	// WaitSeconds waits for the container to run and, with a health check,
	// not to be unhealthy, failing when it stops or keeps stopping.
	WaitSeconds int `json:"waitSeconds,omitempty" doc:"How long to wait for the container to run, failing when it stops, keeps stopping and being started again, or turns unhealthy"`
	// EnvFiles are read in order, each over the one before, and the spec's
	// own variables go over them all.
	EnvFiles []EnvFile `json:"envFiles,omitempty" doc:"Files of variables the container reads, in order, below its own variables"`
	// EnvRoot is the directory the env files are read beneath, following
	// no link: a stack's data directory, which an account may own.
	EnvRoot string `json:"envRoot,omitempty" doc:"The directory the env files are in: the stack's data directory"`
}

// EnvFile is a file of variables a container reads when it is made: one
// in its stack's data directory, or the stack's own variables, which its
// .env stands for.
type EnvFile struct {
	Path     string            `json:"path,omitempty" doc:"The file, below envRoot"`
	Required bool              `json:"required,omitempty" doc:"Whether a missing file is an error rather than nothing"`
	Vars     map[string]string `json:"vars,omitempty" doc:"The stack's own variables, in place of a file"`
}

// maxEnvFile bounds a file of variables.
const maxEnvFile = 256 << 10

// envFromFiles reads a container's env files in order, later ones over
// earlier ones, and puts the container's own variables over them.
func envFromFiles(ctx context.Context, env *agent.Env, in EnsureContainerInput) ([]string, error) {
	vars := map[string]string{}
	files := env.System.Files.Beneath(in.EnvRoot)
	for _, f := range in.EnvFiles {
		if f.Path == "" {
			maps.Copy(vars, f.Vars)
			continue
		}
		raw, err := files.ReadFile(ctx, f.Path, maxEnvFile)
		if errors.Is(err, system.ErrNotFound) && !f.Required {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading the env file %s: %w", f.Path, err)
		}
		parsed, err := parseEnvFile(raw)
		if err != nil {
			return nil, fmt.Errorf("the env file %s: %w", f.Path, err)
		}
		maps.Copy(vars, parsed)
	}
	for _, kv := range in.Spec.Env {
		k, v, _ := strings.Cut(kv, "=")
		vars[k] = v
	}
	return envList(vars), nil
}

// parseEnvFile reads KEY=value lines as compose does: blank lines and
// comments are skipped, export in front is allowed, and a value may be
// quoted on its line, double quotes with escapes; a name alone sets
// nothing.
func parseEnvFile(raw []byte) (map[string]string, error) {
	out := map[string]string{}
	for n, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !envNamePattern.MatchString(k) {
			return nil, fmt.Errorf("line %d doesn't start with a variable's name", n+1)
		}
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch {
		case len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"':
			unquoted, err := strconv.Unquote(v)
			if err != nil {
				return nil, fmt.Errorf("line %d has a value that isn't quoted properly", n+1)
			}
			v = unquoted
		case len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'':
			v = v[1 : len(v)-1]
		case strings.HasPrefix(v, "\"") || strings.HasPrefix(v, "'"):
			return nil, fmt.Errorf("line %d has a quote that isn't closed on it", n+1)
		default:
			if i := strings.Index(v, " #"); i >= 0 {
				v = strings.TrimSpace(v[:i])
			}
		}
		out[k] = v
	}
	return out, nil
}

// Validate implements agent.Input.
func (in EnsureContainerInput) Validate() error {
	if err := checkEngine(in.Engine); err != nil {
		return err
	}
	if in.Name != in.Spec.Name {
		return errors.New("the name must be the container's")
	}
	if err := in.Spec.Validate(); err != nil {
		return err
	}
	for _, m := range in.Spec.Mounts {
		if err := allowedSource(in.Engine, m); err != nil {
			return err
		}
	}
	for _, d := range in.Spec.Devices {
		if !devicePattern.MatchString(d) {
			return fmt.Errorf("%s isn't a device containers may use", d)
		}
		if in.Engine.Rootless() {
			return errors.New("an account's containers use no devices of the server")
		}
	}
	if in.Engine.Rootless() && (in.Spec.Privileged || in.Spec.Network == "host") {
		return errors.New("an account's containers run neither privileged nor on the server's network")
	}
	if in.Engine.Rootless() {
		for _, p := range in.Spec.Ports {
			if err := accountBinding(p); err != nil {
				return err
			}
		}
	}
	for k := range in.Spec.Labels {
		if !labelKeyPattern.MatchString(k) {
			return fmt.Errorf("label %q", k)
		}
	}
	if in.Auth != nil && (in.Auth.Server == "" || in.Auth.Username == "") {
		return errors.New("signing in to a registry needs its host and a username")
	}
	if in.WaitSeconds < 0 || in.WaitSeconds > maxWaitSeconds {
		return fmt.Errorf("waiting is limited to %d seconds", maxWaitSeconds)
	}
	if len(in.EnvFiles) > 32 {
		return errors.New("a container reads at most 32 env files")
	}
	for _, f := range in.EnvFiles {
		if f.Path == "" {
			for k := range f.Vars {
				if !envNamePattern.MatchString(k) {
					return fmt.Errorf("variable %q", k)
				}
			}
			continue
		}
		if in.EnvRoot == "" || !path.IsAbs(f.Path) || path.Clean(f.Path) != f.Path || !under(f.Path, in.EnvRoot) {
			return fmt.Errorf("the env file %s isn't in %s", f.Path, in.EnvRoot)
		}
	}
	if in.EnvRoot != "" {
		if err := allowedSource(in.Engine, system.ContainerMount{Type: "bind", Source: in.EnvRoot}); err != nil {
			return err
		}
	}
	return nil
}

// accountBinding holds a port an account's engine publishes to the
// accounts' range, or to a web interface's port on the loopback address,
// which the panel hands out. The account's user binds them, so this is
// what keeps one account off ports the server forwards another's traffic
// to.
func accountBinding(p system.PortBinding) error {
	if accountPort(p.HostPort) {
		return nil
	}
	if p.HostPort >= firstLocalPort && p.HostPort <= lastLocalPort {
		if a, err := netip.ParseAddr(p.HostIP); err == nil && a.IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("an account's containers publish ports from %d to %d, and web interfaces on the loopback address from %d to %d, not %s:%d", firstAccountPort, lastAccountPort, firstLocalPort, lastLocalPort, p.HostIP, p.HostPort)
}

// ContainerResult is what EnsureContainer did and found.
type ContainerResult struct {
	agent.Result
	Container system.ContainerInfo  `json:"container" doc:"The container as the engine reports it"`
	Image     system.ContainerImage `json:"image" doc:"The image it runs"`
	// Digest is the image's registry digest for the container's
	// repository, and Digests every one it is known by there.
	Digest  string   `json:"digest,omitempty" doc:"The registry digest of the image it runs"`
	Digests []string `json:"digests,omitempty" doc:"Every registry digest the image is known by, as Podman knows a multi-arch image by its list's and its platform's"`
}

// shortID is the start of an image's ID.
func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// registryOf is the registry an image comes from, for previews.
func registryOf(image string) string {
	if r, err := system.ParseImageRef(image); err == nil {
		return r.Domain
	}
	return ""
}

// containerStep titles the step that makes a container what it should be.
func containerStep(name string, running, waits bool) string {
	switch {
	case running && waits:
		return "Make " + name + ", which starts once its data is back"
	case running:
		return "Run " + name
	}
	return "Make " + name + " without starting it"
}

// containerToMake is what becomes of a container whose engine can't be
// asked yet: it runs, or is only made when its app is stopped or waits.
func containerToMake(in EnsureContainerInput) system.Effect {
	action := "create"
	if in.Running && !in.Waits {
		action = "start"
	}
	return system.Effect{Type: system.EffectProcess, Action: action, Target: "container " + in.Spec.Name}
}

// gpuGroups are the groups that may use the GPU's device nodes.
var gpuGroups = []string{"render", "video"}

// EnsureContainer makes a container be as its settings say.
var EnsureContainer = agent.Register(agent.Def[EnsureContainerInput, ContainerResult]{
	Name:    "containers.EnsureContainer",
	Summary: "Make a container be as its settings say",
	Description: "Pulls the container's image when the engine doesn't have it or an update asks, creates the container, and creates it again when its settings or its image changed, " +
		"then starts or stops it. A container created with the same settings from the same image is left as it is, and one that waits for something isn't started.",
	Sensitive: true,
	Effects: func(in EnsureContainerInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectDownload, Action: "pull", Target: in.Spec.Image, Source: registryOf(in.Spec.Image), Detail: "when the engine doesn't have it"},
			containerToMake(in),
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in EnsureContainerInput) (ContainerResult, error) {
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return ContainerResult{}, err
		}
		if err := checkBinds(ctx, env, e, in.Spec.Mounts); err != nil {
			return ContainerResult{}, err
		}
		// The panel's warnings are the panel's own: a container of the
		// server's engine that could take the server over also needs root's
		// leave, which a panel that was broken into can't give itself.
		if !e.Rootless() {
			if err := agent.CheckTakesServer(ctx, env, in.Name, in.Spec.TakesServer()); err != nil {
				return ContainerResult{}, err
			}
		}
		c := env.System.Containers
		// What answers on an account's socket must say it runs rootless
		// before it is given a container and its mounts to make.
		if e.Rootless() && !env.Check {
			if _, err := c.Ping(ctx, e); err != nil {
				return ContainerResult{}, engineErr(e, err)
			}
		}
		spec := in.Spec
		if !e.Rootless() && slices.ContainsFunc(spec.Devices, func(d string) bool { return d == "/dev/dri" || strings.HasPrefix(d, "/dev/dri/") }) {
			for _, g := range gpuGroups {
				if grp, err := env.System.Users.LookupGroup(ctx, g); err == nil && !slices.Contains(spec.GroupAdd, strconv.Itoa(grp.GID)) {
					spec.GroupAdd = append(spec.GroupAdd, strconv.Itoa(grp.GID))
				}
			}
		}
		var effects []system.Effect
		img, err := c.InspectImage(ctx, e, spec.Image)
		missing := errors.Is(err, system.ErrNotFound)
		if env.Check {
			if errors.Is(err, system.ErrEngineStopped) {
				return ContainerResult{Result: agent.Changed(
					system.Effect{Type: system.EffectDownload, Action: "pull", Target: spec.Image, Source: registryOf(spec.Image)},
					containerToMake(in),
				)}, nil
			}
			if err != nil && !missing {
				return ContainerResult{}, engineErr(e, err)
			}
			if missing || in.Pull {
				effects = append(effects, system.Effect{Type: system.EffectDownload, Action: "pull", Target: spec.Image, Source: registryOf(spec.Image), DownloadBytes: img.SizeBytes})
			}
		} else if missing || in.Pull {
			pulled, err := c.PullImage(ctx, e, spec.Image, authFor(spec.Image, in.Auth))
			if err != nil {
				return ContainerResult{}, engineErr(e, err)
			}
			if !missing && pulled.ID == img.ID {
				// The registry had nothing newer.
			} else {
				effects = append(effects, system.Effect{Type: system.EffectDownload, Action: "pull", Target: spec.Image, Source: registryOf(spec.Image), DownloadBytes: pulled.SizeBytes, DiskBytes: pulled.SizeBytes})
			}
			img = pulled
		} else if err != nil {
			return ContainerResult{}, engineErr(e, err)
		}
		if len(in.EnvFiles) > 0 {
			// What the files hold counts towards the settings, so a change
			// of them makes the container again.
			if spec.Env, err = envFromFiles(ctx, env, in); err != nil {
				return ContainerResult{}, err
			}
		}
		if spec.Labels == nil {
			spec.Labels = map[string]string{}
		}
		if _, held := pinPlan(e, spec.Name, spec.Mounts); len(held) > 0 {
			spec.Labels[system.LabelPins] = pinsLabel(held)
		}
		spec.Labels[system.LabelConfig] = spec.Hash() + "-" + shortID(img.ID)
		// The container is found, pinned and started on mounts that stay as
		// they are meanwhile, not while a pool's are mounted another way.
		settled := func() {}
		if !env.Check {
			ctx, settled = agent.SettledMounts(ctx)
			defer settled()
		}
		current, err := c.InspectContainer(ctx, e, spec.Name)
		exists := err == nil
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			if env.Check && errors.Is(err, system.ErrEngineStopped) {
				return ContainerResult{Result: agent.Changed(append(effects, containerToMake(in))...)}, nil
			}
			return ContainerResult{}, engineErr(e, err)
		}
		same := exists && current.Labels[system.LabelConfig] == spec.Labels[system.LabelConfig] && (current.ImageID == img.ID || img.ID == "")
		// A restart policy changes where the container is, as stopping an
		// app does, so what it wrote stays to read.
		restart := spec.Restart
		if restart == "" {
			restart = "no"
		}
		if same && (current.Restart != restart || current.MaxRetries != spec.MaxRetries) {
			effect := system.Effect{Type: system.EffectProcess, Action: "update", Target: "container " + spec.Name, Detail: "restart policy " + restart}
			if env.Check {
				effects = append(effects, effect)
			} else if err := c.UpdateRestart(ctx, e, spec.Name, restart, spec.MaxRetries); err == nil {
				effects = append(effects, effect)
			} else if errors.Is(err, system.ErrInvalid) {
				// An engine that can't change it there gets the container
				// made again with it.
				same = false
			} else {
				return ContainerResult{}, engineErr(e, err)
			}
		}
		if !same {
			action := "create"
			if exists {
				action = "recreate"
			}
			effects = append(effects, system.Effect{Type: system.EffectProcess, Action: action, Target: "container " + spec.Name})
			if !env.Check {
				// The container that runs stays when its successor can't
				// be made.
				if err := missingBind(ctx, env, e, spec.Mounts); err != nil {
					return ContainerResult{}, err
				}
				if exists {
					if current.Running() || current.State == "paused" {
						if err := halt(ctx, c, e, current, stopTimeout(spec)); err != nil && !errors.Is(err, system.ErrNotFound) {
							return ContainerResult{}, engineErr(e, err)
						}
					}
					if err := c.RemoveContainer(ctx, e, spec.Name); err != nil && !errors.Is(err, system.ErrNotFound) {
						return ContainerResult{}, engineErr(e, err)
					}
				}
				created := spec
				if created.Mounts, err = pin(ctx, env, e, spec.Name, spec.Mounts, true); err != nil {
					return ContainerResult{}, err
				}
				if _, err := c.CreateContainer(ctx, e, created); err != nil {
					return ContainerResult{}, engineErr(e, err)
				}
			}
		} else if !env.Check && (in.Running || missingBind(ctx, env, e, spec.Mounts) == nil) {
			// What the pins hold is checked again, so a directory put in the
			// place of one since is what the container mounts from its next
			// start, whoever starts it. A container being stopped whose
			// directory went missing is stopped all the same: nothing starts
			// it again on its own, and a start pins it again first, which
			// waits for the directory to be back.
			if _, err := pin(ctx, env, e, spec.Name, spec.Mounts, false); err != nil {
				return ContainerResult{}, err
			}
		}
		running := same && current.Running()
		// One that is still paused, as when the panel stopped while a snapshot
		// of its data was taken, goes on where it was.
		paused := same && current.State == "paused"
		switch {
		case in.Running && paused:
			effects = append(effects, system.Effect{Type: system.EffectProcess, Action: "unpause", Target: "container " + spec.Name})
			if !env.Check {
				if err := c.UnpauseContainer(ctx, e, spec.Name); err != nil {
					return ContainerResult{}, engineErr(e, err)
				}
			}
		case in.Running && !running && !in.Waits:
			effects = append(effects, system.Effect{Type: system.EffectProcess, Action: "start", Target: "container " + spec.Name})
			if !env.Check {
				if err := c.StartContainer(ctx, e, spec.Name); err != nil {
					return ContainerResult{}, engineErr(e, err)
				}
			}
		case !in.Running && (running || paused):
			effects = append(effects, system.Effect{Type: system.EffectProcess, Action: "stop", Target: "container " + spec.Name})
			if !env.Check {
				if err := halt(ctx, c, e, current, stopTimeout(spec)); err != nil {
					return ContainerResult{}, engineErr(e, err)
				}
			}
		}
		settled()
		out := ContainerResult{Result: agent.Result{Changed: len(effects) > 0, Effects: effects}, Image: img}
		if r, err := system.ParseImageRef(spec.Image); err == nil {
			out.Digests = img.Digests(r.Repository())
			out.Digest = img.Digest(r.Repository())
		}
		if env.Check {
			out.Container = current
			return out, nil
		}
		// Restarts are counted from what the engine had counted before the
		// container started now: none for one it made.
		before := 0
		if same {
			before = current.RestartCount
		}
		info, err := waitFor(ctx, c, e, spec.Name, in.Running && !in.Waits && len(effects) > 0, in.WaitSeconds, before)
		if err != nil {
			return out, err
		}
		out.Container = info
		return out, nil
	},
})

func stopTimeout(s system.ContainerSpec) time.Duration {
	if s.StopTimeout > 0 {
		return time.Duration(s.StopTimeout) * time.Second
	}
	return 10 * time.Second
}

// waitFor reads a container once it started: when asked, it waits until
// the container runs and isn't unhealthy, and fails with the end of its
// output when it stops, keeps stopping as the engine starts it again or
// turns unhealthy, and what its health check said. Before is what the
// engine had counted of its restarts before it was started now.
func waitFor(ctx context.Context, c system.Containers, e system.EngineRef, name string, wait bool, seconds, before int) (system.ContainerInfo, error) {
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	base, restarts := -1, 0
	for {
		info, err := c.InspectContainer(ctx, e, name)
		if err != nil {
			return info, engineErr(e, err)
		}
		if !wait || seconds == 0 {
			return info, nil
		}
		// The engine counts the times it started the container again on
		// its own: Docker from the last start by hand, which this was, and
		// Podman from when it made the container.
		if base < 0 {
			base = before
			if info.RestartCount < before {
				base = 0
			}
		}
		restarts = max(restarts, info.RestartCount-base)
		switch {
		case info.State == "exited" || info.State == "dead":
			return info, fmt.Errorf("the container %s stopped with exit code %d%s", name, info.ExitCode, lastLines(ctx, c, e, name))
		case restarts >= loopRestarts:
			return info, keepsStopping(ctx, c, e, name, restarts)
		case info.Health == "unhealthy":
			said := ""
			if info.HealthOutput != "" {
				said = " (" + strings.Join(strings.Fields(info.HealthOutput), " ") + ")"
			}
			return info, fmt.Errorf("the container %s runs but its health check fails%s%s", name, said, lastLines(ctx, c, e, name))
		case info.State == "running" && info.Health != "starting":
			return info, nil
		case time.Now().After(deadline):
			// A slow app is ready once it runs; one that stopped again
			// meanwhile and isn't back never stayed up.
			if restarts > 0 && info.State != "running" {
				return info, keepsStopping(ctx, c, e, name, restarts)
			}
			return info, nil
		}
		select {
		case <-ctx.Done():
			return info, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// keepsStopping is the error of a container the engine started again
// restarts times as it started.
func keepsStopping(ctx context.Context, c system.Containers, e system.EngineRef, name string, restarts int) error {
	return fmt.Errorf("the container %s keeps stopping: the engine started it again %d times as it started%s", name, restarts, lastLines(ctx, c, e, name))
}

// lastLines is the end of a container's output, for errors.
func lastLines(ctx context.Context, c system.Containers, e system.EngineRef, name string) string {
	lines, err := c.Logs(ctx, e, name, system.LogOptions{Tail: 5})
	if err != nil || len(lines) == 0 {
		return ""
	}
	return ": " + joinLines(lines)
}

// maxLineRunes is as much of one line of a container's output as an error
// or a status says.
const maxLineRunes = 400

// joinLines puts lines of a container's output on one, each cut short
// when it is long. A line said again, as a container that keeps stopping
// says the same as it starts each time, is said once, where it was last.
func joinLines(lines []system.LogLine) string {
	var texts []string
	for _, l := range lines {
		text := l.Text
		if r := []rune(text); len(r) > maxLineRunes {
			text = string(r[:maxLineRunes]) + "…"
		}
		texts = append(slices.DeleteFunc(texts, func(t string) bool { return t == text }), text)
	}
	return strings.Join(texts, " / ")
}

// ContainerInput names a container of an engine.
type ContainerInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine"`
	Name   string           `json:"name" doc:"The container"`
}

// Validate implements agent.Input.
func (in ContainerInput) Validate() error {
	if err := checkEngine(in.Engine); err != nil {
		return err
	}
	if !system.ValidContainerName(in.Name) {
		return fmt.Errorf("container name %q", in.Name)
	}
	return nil
}

// RemoveContainer removes a container, whose data stays in its volumes.
var RemoveContainer = agent.Register(agent.Def[ContainerInput, agent.Result]{
	Name:        "containers.RemoveContainer",
	Summary:     "Remove a container",
	Description: "Stops and removes a container. Its volumes stay: they are directories of the server. An engine that doesn't run has no container to remove.",
	Effects: func(in ContainerInput) []system.Effect {
		return []system.Effect{{Type: system.EffectProcess, Action: "remove", Target: "container " + in.Name}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ContainerInput) (agent.Result, error) {
		if in.Engine.Rootless() {
			if _, err := env.System.Users.LookupUser(ctx, in.Engine.User); errors.Is(err, system.ErrNotFound) {
				return agent.Unchanged(), nil
			}
		}
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return agent.Result{}, err
		}
		c := env.System.Containers
		if _, err := c.InspectContainer(ctx, e, in.Name); err != nil {
			if errors.Is(err, system.ErrEngineStopped) {
				return agent.Unchanged(), nil
			}
			if errors.Is(err, system.ErrNotFound) {
				// Pins a container removed some other way left behind go
				// with it.
				if env.Check {
					return agent.Unchanged(), nil
				}
				return agent.Unchanged(), unpin(ctx, env, e, in.Name, true)
			}
			return agent.Result{}, engineErr(e, err)
		}
		effect := system.Effect{Type: system.EffectProcess, Action: "remove", Target: "container " + in.Name}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := c.RemoveContainer(ctx, e, in.Name); err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, engineErr(e, err)
		}
		if err := unpin(ctx, env, e, in.Name, true); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// ControlInput starts, stops, restarts, pauses or unpauses a container.
type ControlInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine"`
	Name   string           `json:"name" doc:"The container"`
	// Verb is start, stop, restart, pause or unpause.
	Verb           string `json:"verb" enum:"start,stop,restart,pause,unpause" doc:"What to do"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty" doc:"How long a stop waits before the container is killed"`
}

// Validate implements agent.Input.
func (in ControlInput) Validate() error {
	if err := (ContainerInput{Engine: in.Engine, Name: in.Name}).Validate(); err != nil {
		return err
	}
	if !slices.Contains([]string{"start", "stop", "restart", "pause", "unpause"}, in.Verb) {
		return fmt.Errorf("%q isn't something a container does", in.Verb)
	}
	if in.TimeoutSeconds < 0 || in.TimeoutSeconds > 600 {
		return errors.New("a stop waits at most 600 seconds")
	}
	return nil
}

// ControlContainer starts, stops, restarts, pauses or unpauses a container.
// Starting a running container, stopping one that is stopped or isn't there,
// and pausing or unpausing one already so, change nothing; restarting always
// does.
var ControlContainer = agent.Register(agent.Def[ControlInput, agent.Result]{
	Name:        "containers.ControlContainer",
	Summary:     "Start, stop, restart, pause or unpause a container",
	Description: "Starts, stops, restarts, pauses or unpauses a container. Pausing freezes its processes, as a consistent snapshot of its data needs.",
	Effects: func(in ControlInput) []system.Effect {
		return []system.Effect{{Type: system.EffectProcess, Action: in.Verb, Target: "container " + in.Name}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ControlInput) (agent.Result, error) {
		c := env.System.Containers
		var info system.ContainerInfo
		e, err := resolve(ctx, env, in.Engine)
		if err == nil {
			info, err = c.InspectContainer(ctx, e, in.Name)
		}
		if err != nil {
			if in.Verb == "stop" {
				if stopped, err := surelyStopped(ctx, env, in.Engine, err); err != nil || stopped {
					return agent.Unchanged(), err
				}
			}
			if env.Check && errors.Is(err, system.ErrEngineStopped) {
				return agent.Changed(system.Effect{Type: system.EffectProcess, Action: in.Verb, Target: "container " + in.Name}), nil
			}
			return agent.Result{}, engineErr(e, err)
		}
		needed := map[string]bool{
			"start": !info.Running() && info.State != "paused", "stop": info.Running() || info.State == "paused",
			"restart": true, "pause": info.State == "running", "unpause": info.State == "paused",
		}[in.Verb]
		if !needed {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectProcess, Action: in.Verb, Target: "container " + in.Name}
		if env.Check {
			return agent.Changed(effect), nil
		}
		timeout := time.Duration(in.TimeoutSeconds) * time.Second
		if in.Verb == "start" || in.Verb == "restart" {
			var settled func()
			ctx, settled = agent.SettledMounts(ctx)
			defer settled()
			if err := repin(ctx, env, e, in.Name); err != nil {
				return agent.Result{}, err
			}
		}
		switch in.Verb {
		case "start":
			err = c.StartContainer(ctx, e, in.Name)
		case "stop":
			err = halt(ctx, c, e, info, timeout)
		case "restart":
			err = c.RestartContainer(ctx, e, in.Name, timeout)
		case "pause":
			err = c.PauseContainer(ctx, e, in.Name)
		case "unpause":
			err = c.UnpauseContainer(ctx, e, in.Name)
		}
		if err != nil {
			return agent.Result{}, engineErr(e, err)
		}
		return agent.Changed(effect), nil
	},
})

// surelyStopped reports whether a container that an engine couldn't be asked
// about, for the error given, can't be running: there is none, the engine
// isn't installed, or it is an account's, which its containers stop with.
// Those of an engine of the server that should run may go on without it.
func surelyStopped(ctx context.Context, env *agent.Env, e system.EngineRef, err error) (bool, error) {
	switch {
	case errors.Is(err, system.ErrNotFound):
		return true, nil
	case !errors.Is(err, system.ErrEngineStopped):
		return false, nil
	case e.Rootless():
		return true, nil
	}
	_, service := engineUnits(e.Runtime)
	st, err := env.System.Units.Status(ctx, service)
	return err == nil && st.LoadState == "not-found", err
}

// NetworkInput is a network as it should be.
type NetworkInput struct {
	Engine  system.EngineRef            `json:"engine" doc:"The engine"`
	Name    string                      `json:"name" doc:"The network's name"`
	Network system.ContainerNetworkSpec `json:"network" doc:"The network's settings"`
}

var parentPattern = ifacePattern

// Validate implements agent.Input.
func (in NetworkInput) Validate() error {
	if err := checkEngine(in.Engine); err != nil {
		return err
	}
	if in.Name != in.Network.Name {
		return errors.New("the name must be the network's")
	}
	if err := in.Network.Validate(); err != nil {
		return err
	}
	if in.Network.Driver != "bridge" {
		if in.Engine.Rootless() {
			return errors.New("an account's Podman makes bridge networks only")
		}
		if !parentPattern.MatchString(in.Network.Options["parent"]) {
			return errors.New("a LAN network needs the interface it sits on")
		}
	}
	return nil
}

// EnsureNetwork makes a network be as its settings say.
var EnsureNetwork = agent.Register(agent.Def[NetworkInput, agent.Result]{
	Name:    "containers.EnsureNetwork",
	Summary: "Make a container network",
	Description: "Creates a network in an engine, or creates it again when its settings changed and no container is on it; " +
		"a network that is as asked is left as it is.",
	Effects: func(in NetworkInput) []system.Effect {
		return []system.Effect{{Type: system.EffectNetwork, Action: "create", Target: "container network " + in.Name}}
	},
	Run: func(ctx context.Context, env *agent.Env, in NetworkInput) (agent.Result, error) {
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return agent.Result{}, err
		}
		c := env.System.Containers
		effect := system.Effect{Type: system.EffectNetwork, Action: "create", Target: "container network " + in.Name, Detail: in.Network.Driver}
		list, err := c.Networks(ctx, e)
		if err != nil {
			if env.Check && errors.Is(err, system.ErrEngineStopped) {
				return agent.Changed(effect), nil
			}
			return agent.Result{}, engineErr(e, err)
		}
		i := slices.IndexFunc(list, func(n system.NetworkInfo) bool { return n.Name == in.Name })
		if i >= 0 {
			if in.Network.Matches(list[i]) {
				return agent.Unchanged(), nil
			}
			if len(list[i].Containers) > 0 {
				return agent.Result{}, fmt.Errorf("the network %s has %s on it and can't change: %w", in.Name, strings.Join(list[i].Containers, ", "), system.ErrExists)
			}
			effect.Action = "recreate"
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if i >= 0 {
			if err := c.RemoveNetwork(ctx, e, in.Name); err != nil {
				return agent.Result{}, engineErr(e, err)
			}
		}
		if err := c.CreateNetwork(ctx, e, in.Network); err != nil {
			return agent.Result{}, engineErr(e, err)
		}
		return agent.Changed(effect), nil
	},
})

// RemoveNetworkInput names a network.
type RemoveNetworkInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine"`
	Name   string           `json:"name" doc:"The network"`
	// IfUnused leaves a network that still has containers on it, rather
	// than refuse, as when what else uses it goes later.
	IfUnused bool `json:"ifUnused,omitempty" doc:"Leave the network as it is while containers are on it"`
}

// Validate implements agent.Input.
func (in RemoveNetworkInput) Validate() error {
	if err := checkEngine(in.Engine); err != nil {
		return err
	}
	if !system.ValidContainerName(in.Name) {
		return fmt.Errorf("network name %q", in.Name)
	}
	return nil
}

// RemoveNetwork removes a network no container is on.
var RemoveNetwork = agent.Register(agent.Def[RemoveNetworkInput, agent.Result]{
	Name:        "containers.RemoveNetwork",
	Summary:     "Remove a container network",
	Description: "Removes a network of an engine once no container is on it. An engine that doesn't run has no network to remove.",
	Effects: func(in RemoveNetworkInput) []system.Effect {
		return []system.Effect{{Type: system.EffectNetwork, Action: "remove", Target: "container network " + in.Name}}
	},
	Run: func(ctx context.Context, env *agent.Env, in RemoveNetworkInput) (agent.Result, error) {
		if in.Engine.Rootless() {
			if _, err := env.System.Users.LookupUser(ctx, in.Engine.User); errors.Is(err, system.ErrNotFound) {
				return agent.Unchanged(), nil
			}
		}
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return agent.Result{}, err
		}
		c := env.System.Containers
		list, err := c.Networks(ctx, e)
		if err != nil {
			if errors.Is(err, system.ErrEngineStopped) {
				return agent.Unchanged(), nil
			}
			return agent.Result{}, engineErr(e, err)
		}
		i := slices.IndexFunc(list, func(n system.NetworkInfo) bool { return n.Name == in.Name })
		if i < 0 {
			return agent.Unchanged(), nil
		}
		if len(list[i].Containers) > 0 {
			if in.IfUnused {
				return agent.Unchanged(), nil
			}
			return agent.Result{}, fmt.Errorf("the network %s still has %s on it: %w", in.Name, strings.Join(list[i].Containers, ", "), system.ErrExists)
		}
		effect := system.Effect{Type: system.EffectNetwork, Action: "remove", Target: "container network " + in.Name}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := c.RemoveNetwork(ctx, e, in.Name); err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, engineErr(e, err)
		}
		return agent.Changed(effect), nil
	},
})

// NetworkOutput is a network as the engine reports it.
type NetworkOutput struct {
	Network system.NetworkInfo `json:"network,omitzero" doc:"The network; empty when it isn't there"`
}

// InspectNetwork reads a network as the engine reports it.
var InspectNetwork = agent.Register(agent.Def[RemoveNetworkInput, NetworkOutput]{
	Name:        "containers.InspectNetwork",
	Summary:     "Read a container network",
	Description: "Reads a network of an engine: its ranges, options and the containers on it.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in RemoveNetworkInput) (NetworkOutput, error) {
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return NetworkOutput{}, err
		}
		list, err := env.System.Containers.Networks(ctx, e)
		if errors.Is(err, system.ErrEngineStopped) {
			return NetworkOutput{}, nil
		}
		if err != nil {
			return NetworkOutput{}, engineErr(e, err)
		}
		for _, n := range list {
			if n.Name == in.Name {
				return NetworkOutput{Network: n}, nil
			}
		}
		return NetworkOutput{}, nil
	},
})

// DirInput names a directory apps' data directories are kept in.
type DirInput struct {
	Path string `json:"path" doc:"The directory"`
}

var accountAppsPattern = lazyregexp.New(`^/srv/racksail/accounts/[a-z][a-z0-9]{2,15}/apps$`)

// Validate implements agent.Input.
func (in DirInput) Validate() error {
	p := in.Path
	switch {
	case p == serverAppsDir, accountAppsPattern.MatchString(p):
		return nil
	case under(p, system.DataDisksDir) && path.Clean(p) == p && strings.Count(strings.TrimPrefix(p, system.DataDisksDir+"/"), "/") >= 1:
		return nil
	}
	return fmt.Errorf("%s isn't a directory apps' data is kept in", p)
}

// RemoveEmptyDir removes a directory that held apps' data once nothing is
// left in it.
var RemoveEmptyDir = agent.Register(agent.Def[DirInput, agent.Result]{
	Name:        "containers.RemoveEmptyDir",
	Summary:     "Remove an empty data directory",
	Description: "Removes the directory apps' data directories were kept in, once it is empty; one that isn't is left as it is.",
	Effects: func(in DirInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: in.Path, Detail: "once it is empty"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in DirInput) (agent.Result, error) {
		files := env.System.Files
		entries, err := files.ReadDir(ctx, in.Path)
		if errors.Is(err, system.ErrNotFound) {
			return agent.Unchanged(), nil
		}
		if err != nil {
			return agent.Result{}, err
		}
		if len(entries) > 0 {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "delete", Target: in.Path}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := files.Remove(ctx, in.Path); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// InspectInput names containers of an engine, or every one an owner has.
type InspectInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine"`
	Names  []string         `json:"names,omitempty" maxItems:"128" doc:"The containers; those of the owner when left out"`
	// Owner lists the containers labelled as an owner's.
	Owner string `json:"owner,omitempty" doc:"The resource whose containers to list"`
}

// Validate implements agent.Input.
func (in InspectInput) Validate() error {
	if err := checkEngine(in.Engine); err != nil {
		return err
	}
	if len(in.Names) > 128 {
		return errors.New("at most 128 containers at once")
	}
	for _, n := range in.Names {
		if !system.ValidContainerName(n) {
			return fmt.Errorf("container name %q", n)
		}
	}
	if in.Owner != "" && !labelValuePattern.MatchString(in.Owner) {
		return fmt.Errorf("owner %q", in.Owner)
	}
	return nil
}

var labelValuePattern = lazyregexp.New(`^[a-zA-Z0-9_.-]{1,128}$`)

// InspectOutput lists containers as the engine reports them.
type InspectOutput struct {
	Running    bool                   `json:"running" doc:"Whether the engine answered"`
	Containers []system.ContainerInfo `json:"containers" doc:"The containers there are"`
}

// InspectContainers reads containers as the engine reports them.
var InspectContainers = agent.Register(agent.Def[InspectInput, InspectOutput]{
	Name:        "containers.InspectContainers",
	Summary:     "Read containers",
	Description: "Reads how containers are: their state, health, image, ports and addresses. Containers that aren't there are left out, and an engine that doesn't run answers so.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in InspectInput) (InspectOutput, error) {
		if in.Engine.Rootless() {
			if _, err := env.System.Users.LookupUser(ctx, in.Engine.User); errors.Is(err, system.ErrNotFound) {
				return InspectOutput{Containers: []system.ContainerInfo{}}, nil
			}
		}
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return InspectOutput{}, err
		}
		c := env.System.Containers
		out := InspectOutput{Running: true, Containers: []system.ContainerInfo{}}
		if len(in.Names) == 0 {
			labels := map[string]string{}
			if in.Owner != "" {
				labels[system.LabelOwner] = in.Owner
			}
			list, err := c.ListContainers(ctx, e, labels)
			if errors.Is(err, system.ErrEngineStopped) {
				return InspectOutput{Containers: []system.ContainerInfo{}}, nil
			}
			if err != nil {
				return out, engineErr(e, err)
			}
			out.Containers = list
			return out, nil
		}
		for _, n := range in.Names {
			info, err := c.InspectContainer(ctx, e, n)
			switch {
			case errors.Is(err, system.ErrEngineStopped):
				return InspectOutput{Containers: []system.ContainerInfo{}}, nil
			case errors.Is(err, system.ErrNotFound):
				continue
			case err != nil:
				return out, engineErr(e, err)
			}
			out.Containers = append(out.Containers, info)
		}
		return out, nil
	},
})

// LogsInput asks for a container's output.
type LogsInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine"`
	Name   string           `json:"name" doc:"The container"`
	Tail   int              `json:"tail,omitempty" doc:"How many of the last lines"`
	Since  time.Time        `json:"since,omitzero" doc:"Lines after this time only"`
}

// Validate implements agent.Input.
func (in LogsInput) Validate() error {
	if err := (ContainerInput{Engine: in.Engine, Name: in.Name}).Validate(); err != nil {
		return err
	}
	if in.Tail < 0 || in.Tail > maxLogTail {
		return fmt.Errorf("a tail of at most %d lines", maxLogTail)
	}
	return nil
}

// LogsOutput is a container's output.
type LogsOutput struct {
	Lines []system.LogLine `json:"lines" doc:"The lines, oldest first"`
}

// ContainerLogs reads a container's output.
var ContainerLogs = agent.Register(agent.Def[LogsInput, LogsOutput]{
	Name:        "containers.ContainerLogs",
	Summary:     "Read a container's output",
	Description: "Reads the lines a container wrote to its standard output and error, as the engine keeps them.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in LogsInput) (LogsOutput, error) {
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return LogsOutput{}, err
		}
		tail := in.Tail
		if tail == 0 {
			tail = 500
		}
		lines, err := env.System.Containers.Logs(ctx, e, in.Name, system.LogOptions{Tail: tail, Since: in.Since})
		if err != nil {
			return LogsOutput{}, engineErr(e, err)
		}
		if lines == nil {
			lines = []system.LogLine{}
		}
		return LogsOutput{Lines: lines}, nil
	},
})

// StatsInput names containers to measure.
type StatsInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine"`
	Names  []string         `json:"names" minItems:"1" maxItems:"64" doc:"The containers"`
}

// Validate implements agent.Input.
func (in StatsInput) Validate() error {
	if err := checkEngine(in.Engine); err != nil {
		return err
	}
	if len(in.Names) == 0 || len(in.Names) > 64 {
		return errors.New("measure between 1 and 64 containers at once")
	}
	for _, n := range in.Names {
		if !system.ValidContainerName(n) {
			return fmt.Errorf("container name %q", n)
		}
	}
	return nil
}

// StatsOutput is what containers use, by name.
type StatsOutput struct {
	Stats map[string]system.ContainerStats `json:"stats" doc:"What each container uses, by name; containers that don't run are left out"`
}

// ContainerStats measures what containers use now.
var ContainerStats = agent.Register(agent.Def[StatsInput, StatsOutput]{
	Name:        "containers.ContainerStats",
	Summary:     "Measure what containers use",
	Description: "Reads the CPU, memory, network, disk and processes containers use now.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in StatsInput) (StatsOutput, error) {
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return StatsOutput{}, err
		}
		out := StatsOutput{Stats: map[string]system.ContainerStats{}}
		for _, n := range in.Names {
			s, err := env.System.Containers.Stats(ctx, e, n)
			switch {
			case errors.Is(err, system.ErrNotFound), errors.Is(err, system.ErrEngineStopped):
				continue
			case err != nil:
				return out, engineErr(e, err)
			}
			out.Stats[n] = s
		}
		return out, nil
	},
})

// DigestsInput asks registries about images.
type DigestsInput struct {
	Engine system.EngineRef     `json:"engine" doc:"The engine whose images are compared"`
	Images []string             `json:"images" minItems:"1" maxItems:"64" doc:"The images, by reference"`
	Auth   *system.RegistryAuth `json:"auth,omitempty" doc:"How to sign in to their registry"`
}

// Validate implements agent.Input.
func (in DigestsInput) Validate() error {
	if err := checkEngine(in.Engine); err != nil {
		return err
	}
	if len(in.Images) == 0 || len(in.Images) > 64 {
		return errors.New("ask about between 1 and 64 images at once")
	}
	for _, i := range in.Images {
		if _, err := system.ParseImageRef(i); err != nil {
			return err
		}
	}
	return nil
}

// ImageDigest is what a registry and the engine say of an image.
type ImageDigest struct {
	Image string `json:"image" doc:"The image"`
	// Latest is what its tag points to in the registry, and Local the
	// digests the engine has the image by.
	Latest string   `json:"latest,omitempty" doc:"The digest its tag points to in the registry"`
	Local  []string `json:"local,omitempty" doc:"The digests the engine has the image by: one, or a multi-arch image's list's and platform's as Podman keeps it"`
	Error  string   `json:"error,omitempty" doc:"Why the registry couldn't be asked"`
}

// DigestsOutput is what ImageDigests found.
type DigestsOutput struct {
	Images []ImageDigest `json:"images" doc:"Each image, in the order asked"`
}

// ImageDigests asks images' registries which digest their tags point to,
// to tell whether newer images are out.
var ImageDigests = agent.Register(agent.Def[DigestsInput, DigestsOutput]{
	Name:    "containers.ImageDigests",
	Summary: "Check images for newer versions",
	Description: "Asks each image's registry which digest its tag points to now, without pulling anything, " +
		"and says which digest the engine has, so a newer image can be told apart.",
	ReadOnly:  true,
	Sensitive: true,
	Run: func(ctx context.Context, env *agent.Env, in DigestsInput) (DigestsOutput, error) {
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return DigestsOutput{}, err
		}
		c := env.System.Containers
		out := DigestsOutput{Images: []ImageDigest{}}
		for _, image := range in.Images {
			r, _ := system.ParseImageRef(image)
			d := ImageDigest{Image: image}
			latest, err := c.RegistryDigest(ctx, e, image, authFor(image, in.Auth))
			if err != nil {
				d.Error = err.Error()
			}
			d.Latest = latest
			if img, err := c.InspectImage(ctx, e, r.Tagged()); err == nil {
				d.Local = img.Digests(r.Repository())
			}
			out.Images = append(out.Images, d)
		}
		return out, nil
	},
})

// authFor is the login an image's registry gets: only the registry the
// login is for ever sees it.
func authFor(image string, auth *system.RegistryAuth) *system.RegistryAuth {
	if auth == nil {
		return nil
	}
	r, err := system.ParseImageRef(image)
	if err != nil || registryHost(r.Domain) != registryHost(auth.Server) {
		return nil
	}
	return auth
}

// registryHost is a registry's host, Docker Hub's under one name.
func registryHost(host string) string {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://"), "/"))
	switch host {
	case "docker.io", "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com":
		return "docker.io"
	}
	return host
}

// ImagesOutput lists an engine's images.
type ImagesOutput struct {
	Running bool                    `json:"running" doc:"Whether the engine answered"`
	Images  []system.ContainerImage `json:"images" doc:"The images the engine keeps"`
}

// ListImages lists the images an engine keeps.
var ListImages = agent.Register(agent.Def[EngineInput, ImagesOutput]{
	Name:        "containers.ListImages",
	Summary:     "List an engine's images",
	Description: "Lists the images an engine keeps, with their tags, digests and sizes, and how many containers use each.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in EngineInput) (ImagesOutput, error) {
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return ImagesOutput{}, err
		}
		list, err := env.System.Containers.Images(ctx, e)
		if errors.Is(err, system.ErrEngineStopped) {
			return ImagesOutput{Images: []system.ContainerImage{}}, nil
		}
		if err != nil {
			return ImagesOutput{}, engineErr(e, err)
		}
		if list == nil {
			list = []system.ContainerImage{}
		}
		return ImagesOutput{Running: true, Images: list}, nil
	},
})

// EngineInfoOutput says how an engine is.
type EngineInfoOutput struct {
	Running bool              `json:"running" doc:"Whether the engine answers"`
	Info    system.EngineInfo `json:"info,omitzero" doc:"What it is and holds, when it answers"`
}

// EngineInfo says whether an engine runs, and what it holds.
var EngineInfo = agent.Register(agent.Def[EngineInput, EngineInfoOutput]{
	Name:        "containers.EngineInfo",
	Summary:     "Describe a container engine",
	Description: "Says whether an engine runs, its version, and how many containers and images it has.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in EngineInput) (EngineInfoOutput, error) {
		if in.Engine.Rootless() {
			if _, err := env.System.Users.LookupUser(ctx, in.Engine.User); errors.Is(err, system.ErrNotFound) {
				return EngineInfoOutput{}, nil
			}
		}
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return EngineInfoOutput{}, err
		}
		info, err := env.System.Containers.Ping(ctx, e)
		if errors.Is(err, system.ErrEngineStopped) {
			return EngineInfoOutput{}, nil
		}
		if err != nil {
			return EngineInfoOutput{}, engineErr(e, err)
		}
		return EngineInfoOutput{Running: true, Info: info}, nil
	},
})

// PruneInput removes images nothing needs.
type PruneInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine"`
	// Keep are images apps keep to roll back to, by ID or reference.
	Keep []string `json:"keep,omitempty" maxItems:"4096" doc:"Images to keep although no container uses them, by ID or reference"`
}

// Validate implements agent.Input.
func (in PruneInput) Validate() error {
	if err := checkEngine(in.Engine); err != nil {
		return err
	}
	for _, k := range in.Keep {
		if len(k) > 512 || strings.ContainsAny(k, " \n\x00") {
			return fmt.Errorf("image %q", k)
		}
	}
	return nil
}

// PruneOutput says what pruning removed.
type PruneOutput struct {
	agent.Result
	Removed        []string `json:"removed" doc:"The images removed"`
	ReclaimedBytes int64    `json:"reclaimedBytes" doc:"The disk they took, in bytes"`
}

// keeps reports whether an image is one to keep.
func keeps(img system.ContainerImage, keep []string) bool {
	for _, k := range keep {
		if k == img.ID || slices.Contains(img.RepoDigests, k) || slices.Contains(img.RepoTags, k) {
			return true
		}
		for _, d := range img.RepoDigests {
			if _, digest, ok := strings.Cut(d, "@"); ok && digest == k {
				return true
			}
		}
	}
	return false
}

// PruneImages removes the images of an engine no container uses and none
// of the images to keep.
var PruneImages = agent.Register(agent.Def[PruneInput, PruneOutput]{
	Name:        "containers.PruneImages",
	Summary:     "Remove images nothing uses",
	Description: "Removes the images an engine keeps that no container uses, except those to keep, such as the ones apps can roll back to.",
	Effects: func(in PruneInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: "the unused images of " + engineName(in.Engine)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PruneInput) (PruneOutput, error) {
		e, err := resolve(ctx, env, in.Engine)
		if err != nil {
			return PruneOutput{}, err
		}
		c := env.System.Containers
		images, err := c.Images(ctx, e)
		if errors.Is(err, system.ErrEngineStopped) {
			return PruneOutput{Removed: []string{}}, nil
		}
		if err != nil {
			return PruneOutput{}, engineErr(e, err)
		}
		containers, err := c.ListContainers(ctx, e, nil)
		if err != nil {
			return PruneOutput{}, engineErr(e, err)
		}
		used := map[string]bool{}
		for _, ctr := range containers {
			used[ctr.ImageID] = true
		}
		out := PruneOutput{Removed: []string{}}
		for _, img := range images {
			if used[img.ID] || keeps(img, in.Keep) {
				continue
			}
			name := img.ID
			if len(img.RepoTags) > 0 {
				name = img.RepoTags[0]
			}
			if !env.Check {
				if err := c.RemoveImage(ctx, e, img.ID); err != nil {
					if errors.Is(err, system.ErrExists) || errors.Is(err, system.ErrNotFound) {
						continue
					}
					return out, engineErr(e, err)
				}
			}
			out.Removed = append(out.Removed, name)
			out.ReclaimedBytes += img.SizeBytes
		}
		if len(out.Removed) > 0 {
			out.Result = agent.Changed(system.Effect{Type: system.EffectFile, Action: "delete", Target: fmt.Sprintf("%d unused images of %s", len(out.Removed), engineName(e)), DiskBytes: -out.ReclaimedBytes, Destructive: false})
		}
		return out, nil
	},
})
