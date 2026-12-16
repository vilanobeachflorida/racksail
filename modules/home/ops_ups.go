package home

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// Where Network UPS Tools lives on Debian 13.
const (
	nutDir          = "/etc/nut"
	nutGroup        = "nut"
	nutSpoolParent  = "/var/lib/racksail-nut"
	nutServerUnit   = "nut-server.service"
	nutMonitorUnit  = "nut-monitor.service"
	nutDriverTarget = "nut-driver.target"
	progUpsc        = "/usr/bin/upsc"
	progUpsmon      = "/usr/sbin/upsmon"
	progUpsdrvctl   = "/usr/sbin/upsdrvsvcctl"
)

func init() {
	agent.AllowRead(nutDir)
	agent.AllowUnit(nutServerUnit)
	agent.AllowUnit(nutMonitorUnit)
	agent.AllowUnit(nutDriverTarget)
	agent.AllowUnit("nut-driver@*.service")
}

// NUTInput is NUT's whole configuration, rendered by the agent.
type NUTInput struct {
	Config NUTConfig `json:"config" doc:"Every UPS this server watches and how"`
}

// Validate implements agent.Input.
func (in NUTInput) Validate() error {
	if in.Config.Mode() == NUTNone {
		return errors.New("NUT needs a UPS to watch; remove its configuration instead")
	}
	return in.Config.check()
}

// nutWrites are the files of a configuration, with upssched handing
// events to the racksail binary at program. They hold passwords, so only
// root and NUT's group read them.
func nutWrites(c NUTConfig, program string) ([]fileWrite, error) {
	files, err := c.Render(program)
	if err != nil {
		return nil, err
	}
	var out []fileWrite
	for _, name := range nutFiles {
		if data, ok := files[name]; ok {
			out = append(out, fileWrite{path: nutDir + "/" + name, data: data, mode: 0o640, owner: system.Owner{Group: nutGroup}})
		}
	}
	return out, nil
}

// racksailProgram finds the racksail binary on the server: where its
// package or where install.sh put it, which never both have one.
func racksailProgram(ctx context.Context, files system.Files) (string, error) {
	for _, p := range racksailPrograms {
		info, err := files.Stat(ctx, p)
		if err == nil && info.Mode.IsRegular() {
			return p, nil
		}
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return "", err
		}
	}
	return "", fmt.Errorf("the racksail binary isn't at %s: %w", strings.Join(racksailPrograms, " or "), system.ErrNotFound)
}

// ConfigureNUT writes NUT's configuration and restarts what reads what
// changed.
var ConfigureNUT = agent.Register(agent.Def[NUTInput, agent.Result]{
	Name:    "home.ConfigureNUT",
	Summary: "Configure Network UPS Tools",
	Description: "Renders NUT's configuration for the UPSes this server watches into /etc/nut, readable only by root and NUT's group since it holds passwords, " +
		"with upssched handing every event to racksail ups-event, run from wherever the racksail binary is installed, and shutting the server down where asked. " +
		"Drivers, upsd and upsmon are restarted only when what they read changed.",
	Sensitive: true,
	Effects: func(in NUTInput) []system.Effect {
		out := []system.Effect{{Type: system.EffectFile, Action: "write", Target: nutDir}}
		if in.Config.Mode() != NUTNetClient {
			out = append(out, system.Effect{Type: system.EffectService, Action: "start", Target: nutServerUnit})
		}
		return append(out, system.Effect{Type: system.EffectService, Action: "start", Target: nutMonitorUnit})
	},
	Run: func(ctx context.Context, env *agent.Env, in NUTInput) (agent.Result, error) {
		files := env.System.Files
		program, err := racksailProgram(ctx, files)
		if err != nil {
			return agent.Result{}, err
		}
		writes, err := nutWrites(in.Config, program)
		if err != nil {
			return agent.Result{}, err
		}
		changed := map[string]bool{}
		var effects []system.Effect
		for _, w := range writes {
			pending, err := w.pending(ctx, files)
			if err != nil {
				return agent.Result{}, err
			}
			if pending {
				changed[path.Base(w.path)] = true
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: w.path})
			}
		}
		local := in.Config.Mode() != NUTNetClient
		// NUT's user leaves events in the spool, which only it and root
		// reach.
		nut := system.Owner{Group: nutGroup}
		for _, d := range []struct {
			dir  string
			mode fs.FileMode
		}{{nutSpoolParent, 0o750}, {nutSpoolDir, 0o770}} {
			pending, err := dirPending(ctx, files, d.dir, d.mode, nut)
			if err != nil {
				return agent.Result{}, err
			}
			if pending {
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "create", Target: d.dir})
			}
		}
		if !env.Check {
			// NUT's package makes its directory; a server whose was removed
			// gets it back as the package has it.
			if _, err := files.Stat(ctx, nutDir); errors.Is(err, system.ErrNotFound) {
				if err := files.Mkdir(ctx, nutDir, 0o750, nut); err != nil {
					return agent.Result{}, err
				}
			}
			if err := ensureDir(ctx, files, "/var/lib", nutSpoolParent, 0o750, nut); err != nil {
				return agent.Result{}, err
			}
			if err := ensureDir(ctx, files, "/var/lib", nutSpoolDir, 0o770, nut); err != nil {
				return agent.Result{}, err
			}
			for _, w := range writes {
				if changed[path.Base(w.path)] {
					if err := w.write(ctx, files); err != nil {
						return agent.Result{}, err
					}
				}
			}
			// Drivers follow ups.conf: one service per UPS, which NUT's
			// enumerator adds and removes.
			if local && changed[upsConf] {
				if _, err := env.System.Exec.Run(ctx, system.Command{Path: progUpsdrvctl, Args: []string{"resync"}}); err != nil {
					return agent.Result{}, fmt.Errorf("starting the UPS drivers: %s", exitMessage(err))
				}
			}
		}
		every := changed[nutConf]
		if local {
			more, err := keepRunning(ctx, env, nutServerUnit, every || changed[upsConf] || changed[upsdConf] || changed[upsdUsers])
			if err != nil {
				return agent.Result{}, err
			}
			effects = append(effects, more...)
		} else {
			for _, unit := range []string{nutServerUnit, nutDriverTarget} {
				more, err := keepStopped(ctx, env, unit)
				if err != nil {
					return agent.Result{}, err
				}
				effects = append(effects, more...)
			}
		}
		more, err := keepRunning(ctx, env, nutMonitorUnit, every || changed[upsmonConf] || changed[upsschedConf] || changed[upsdUsers])
		if err != nil {
			return agent.Result{}, err
		}
		return result(append(effects, more...)), nil
	},
})

// NoInput takes nothing.
type NoInput struct{}

// Validate implements agent.Input.
func (NoInput) Validate() error { return nil }

// RemoveNUT turns NUT off once no UPS is left.
var RemoveNUT = agent.Register(agent.Def[NoInput, agent.Result]{
	Name:    "home.RemoveNUT",
	Summary: "Stop Network UPS Tools",
	Description: "Stops and disables NUT's services, sets its mode to none and removes the configuration Racksail wrote and the events nobody collected, " +
		"for when no UPS is set up any more. The package stays until the module is removed.",
	Effects: func(NoInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectService, Action: "stop", Target: nutMonitorUnit},
			{Type: system.EffectService, Action: "stop", Target: nutServerUnit},
			{Type: system.EffectFile, Action: "remove", Target: nutDir},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, _ NoInput) (agent.Result, error) {
		files := env.System.Files
		var effects []system.Effect
		for _, unit := range []string{nutMonitorUnit, nutServerUnit, nutDriverTarget} {
			more, err := keepStopped(ctx, env, unit)
			if err != nil {
				return agent.Result{}, err
			}
			effects = append(effects, more...)
		}
		none := fileWrite{path: nutDir + "/" + nutConf, data: []byte(nutHeader + "MODE=none\n"), mode: 0o640, owner: system.Owner{Group: nutGroup}}
		if _, err := files.Stat(ctx, nutDir); err == nil {
			pending, err := none.pending(ctx, files)
			if err != nil {
				return agent.Result{}, err
			}
			if pending {
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: none.path, Detail: "MODE=none"})
				if !env.Check {
					if err := none.write(ctx, files); err != nil {
						return agent.Result{}, err
					}
				}
			}
		}
		for _, name := range nutFiles[1:] {
			p := nutDir + "/" + name
			if _, err := files.Stat(ctx, p); err == nil {
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "remove", Target: p})
				if !env.Check {
					if err := files.Remove(ctx, p); err != nil {
						return agent.Result{}, err
					}
				}
			}
		}
		if _, err := files.Stat(ctx, nutSpoolParent); err == nil {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "remove", Target: nutSpoolParent})
			if !env.Check {
				if err := files.RemoveAll(ctx, nutSpoolParent); err != nil {
					return agent.Result{}, err
				}
			}
		}
		return result(effects), nil
	},
})

// upsTarget is a UPS as upsc names it: name@host, with the port after the
// host and IPv6 addresses in brackets.
var upsTarget = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}@([A-Za-z0-9][A-Za-z0-9.-]{0,252}|\[[0-9A-Fa-f:.]{2,45}\])(:[0-9]{1,5})?$`)

// UPSTargetInput names a UPS to read.
type UPSTargetInput struct {
	Target string `json:"target" doc:"The UPS as upsc names it, such as rack@localhost or ups@nas.home.arpa"`
}

// Validate implements agent.Input.
func (in UPSTargetInput) Validate() error {
	if !upsTarget.MatchString(in.Target) {
		return fmt.Errorf("%q isn't a UPS as upsc names it", in.Target)
	}
	return nil
}

// UPSReading is what a UPS answered.
type UPSReading struct {
	Reachable bool             `json:"reachable" doc:"Whether the UPS answered"`
	Status    system.UPSStatus `json:"status,omitzero" doc:"What it reported"`
	Error     string           `json:"error,omitempty" doc:"Why it didn't answer"`
}

// ReadUPS asks NUT for a UPS's status.
var ReadUPS = agent.Register(agent.Def[UPSTargetInput, UPSReading]{
	Name:        "home.ReadUPS",
	Summary:     "Read a UPS's status",
	Description: "Runs upsc for a UPS and reads what it reports: whether it runs on battery, the battery's charge and runtime, the load and the voltages.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in UPSTargetInput) (UPSReading, error) {
		out, err := env.System.Exec.Run(ctx, system.Command{Path: progUpsc, Args: []string{in.Target}, Timeout: 15 * time.Second})
		if err != nil {
			if errors.Is(err, system.ErrNotInstalled) {
				return UPSReading{Error: "Network UPS Tools isn't installed"}, nil
			}
			return UPSReading{Error: exitMessage(err)}, nil
		}
		st, err := system.ParseUPSC(out.Stdout)
		if err != nil {
			return UPSReading{Error: err.Error()}, nil
		}
		return UPSReading{Reachable: true, Status: st}, nil
	},
})

// UPSEvent is one event NUT handed racksail ups-event.
type UPSEvent struct {
	UPS   string    `json:"ups" doc:"The UPS's name in Racksail"`
	Event string    `json:"event" doc:"What happened: onbatt, online, lowbatt, fsd, commok, commbad, shutdown, replbatt, nocomm, or shutdown once a UPS's timer ran out"`
	Time  time.Time `json:"time" doc:"When it happened"`
}

var (
	eventWord = lazyregexp.New(`^[a-z]{2,16}$`)
	spoolName = lazyregexp.New(`^[0-9]{1,20}-[0-9]{1,10}\.json$`)
)

// Valid reports whether an event is one racksail ups-event writes.
func (e UPSEvent) Valid() bool {
	return nutName.MatchString(e.UPS) && eventWord.MatchString(e.Event) && !e.Time.IsZero()
}

// UPSEvents are the events taken from the spool.
type UPSEvents struct {
	Events []UPSEvent `json:"events" doc:"The events, oldest first"`
}

// maxSpooled bounds how many events one call takes.
const maxSpooled = 500

// TakeUPSEvents reads the events racksail ups-event left and removes them.
var TakeUPSEvents = agent.Register(agent.Def[NoInput, UPSEvents]{
	Name:    "home.TakeUPSEvents",
	Summary: "Collect the UPS events NUT reported",
	Description: "Reads the events racksail ups-event left in " + nutSpoolDir + " when NUT reported them, oldest first, and removes them, so the panel turns each into one alert. " +
		"Files that aren't events are removed unread.",
	Run: func(ctx context.Context, env *agent.Env, _ NoInput) (UPSEvents, error) {
		out := UPSEvents{Events: []UPSEvent{}}
		files := env.System.Files.Beneath(nutSpoolDir)
		entries, err := files.ReadDir(ctx, nutSpoolDir)
		if errors.Is(err, system.ErrNotFound) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
		for _, e := range entries {
			if len(out.Events) >= maxSpooled {
				break
			}
			name := path.Base(e.Path)
			if !e.Mode.IsRegular() || !spoolName.MatchString(name) {
				// racksail ups-event writes an event under a hidden name
				// before it renames it, so a young one is still being
				// written.
				young := strings.HasPrefix(name, ".event-") && time.Since(e.ModTime) < time.Minute
				if !env.Check && !young {
					_ = files.RemoveAll(ctx, e.Path)
				}
				continue
			}
			raw, err := files.ReadFile(ctx, e.Path, 4<<10)
			var ev UPSEvent
			if err == nil && json.Unmarshal(raw, &ev) == nil && ev.Valid() {
				out.Events = append(out.Events, ev)
			}
			if !env.Check {
				if err := files.Remove(ctx, e.Path); err != nil && !errors.Is(err, system.ErrNotFound) {
					return out, err
				}
			}
		}
		sort.SliceStable(out.Events, func(i, j int) bool { return out.Events[i].Time.Before(out.Events[j].Time) })
		return out, nil
	},
})

// ForceShutdown starts the shutdown a low battery would.
var ForceShutdown = agent.Register(agent.Def[NoInput, agent.Result]{
	Name:    "home.ForceShutdown",
	Summary: "Shut down as if the UPS's battery ran low",
	Description: "Runs upsmon -c fsd: upsmon raises the forced shutdown on the UPSes plugged into this server that power it, waits for the machines watching them to shut down, " +
		"then shuts this server down, and those UPSes turn their outlets off once their delay passes. UPSes that power other equipment carry on.",
	Effects: func(NoInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "shutdown", Target: "this server", Detail: "upsmon -c fsd"}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ NoInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectService, Action: "shutdown", Target: "this server", Detail: "upsmon -c fsd"}
		active, _, err := unitActive(ctx, env.System.Units, nutMonitorUnit)
		if err != nil {
			return agent.Result{}, err
		}
		if !active {
			return agent.Result{}, fmt.Errorf("upsmon isn't running, so it can't shut the server down: %w", system.ErrInvalid)
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if _, err := env.System.Exec.Run(ctx, system.Command{Path: progUpsmon, Args: []string{"-c", "fsd"}, Timeout: 30 * time.Second}); err != nil {
			return agent.Result{}, fmt.Errorf("upsmon refused the shutdown: %s", exitMessage(err))
		}
		return agent.Changed(effect), nil
	},
})

// localTarget is how upsc names a UPS plugged into this server.
func localTarget(name string) string { return name + "@localhost" }

// remoteTarget is how upsc names a UPS of another machine's NUT server.
func remoteTarget(r RemoteUPS) string { return r.RemoteName + "@" + nutHostPort(r.Host, r.Port) }

// upsUnits are the units NUT runs for a configuration.
func upsUnits(c NUTConfig) []string {
	if c.Mode() == NUTNone {
		return nil
	}
	units := []string{nutMonitorUnit}
	if c.Mode() != NUTNetClient {
		units = append([]string{nutServerUnit}, units...)
		for _, u := range c.UPS {
			units = append(units, "nut-driver@"+u.Name+".service")
		}
	}
	return slices.Clip(units)
}

// eventFromArg reads what upssched hands racksail ups-event: a UPS's
// Racksail name and the event, joined by a dot.
func eventFromArg(arg string) (UPSEvent, bool) {
	ups, event, ok := strings.Cut(strings.TrimSpace(arg), ".")
	ev := UPSEvent{UPS: ups, Event: event, Time: time.Now().UTC()}
	return ev, ok && ev.Valid()
}
