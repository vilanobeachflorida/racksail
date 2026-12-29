package sim

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The simulated systemd-run runs a command as a transient unit, as the
// real one does for Racksail: a unit it waits for, one it starts and
// leaves running, or a timer that runs the command later. Modules simulate
// what their own transient units do with RegisterTransient, by the start
// of the unit's name; a unit no module simulates runs its command as the
// machine runs programs, with what the command prints going to the
// journal under the unit.

// TransientUnit is a command systemd-run was asked to run as a unit of
// its own.
type TransientUnit struct {
	// Unit is the unit's name, with .service added when it was given
	// without a type.
	Unit        string
	Description string
	// Wait says systemd-run waits for the unit and exits with its status.
	Wait bool
	// Pipe says what the command prints goes to systemd-run's own output
	// rather than to the journal.
	Pipe  bool
	Slice string
	UID   string
	GID   string
	// Properties are the --property values by name, in the order given.
	Properties map[string][]string
	// Timer holds the --on-* options of a unit that runs later rather
	// than now.
	Timer []string
	// Command is what the unit runs, with what systemd makes of a $ in it
	// unless it was told to leave the command alone.
	Command []string
}

// Property returns the last value given for a property, which is the one
// systemd keeps for properties that take one value.
func (u TransientUnit) Property(name string) string {
	values := u.Properties[name]
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}

// Transient simulates what a transient unit does.
type Transient func(ctx context.Context, m *Machine, u TransientUnit) (system.Output, error)

var (
	transientsMu sync.RWMutex
	transients   = map[string]Transient{}
)

// RegisterTransient simulates the transient units whose names start with
// prefix, such as racksail-build-, on every machine. The longest prefix
// that matches wins. A nil t stops simulating them, as a test does when
// it ends.
func RegisterTransient(prefix string, t Transient) {
	transientsMu.Lock()
	defer transientsMu.Unlock()
	if t == nil {
		delete(transients, prefix)
		return
	}
	transients[prefix] = t
}

func transientFor(unit string) (Transient, bool) {
	transientsMu.RLock()
	defer transientsMu.RUnlock()
	best := ""
	var found Transient
	for prefix, t := range transients {
		if strings.HasPrefix(unit, prefix) && len(prefix) >= len(best) {
			best, found = prefix, t
		}
	}
	return found, found != nil
}

const systemdRunPath = "/usr/bin/systemd-run"

func init() {
	RegisterProgram(systemdRunPath, systemdRun)
}

// transientProgram returns the simulated systemd-run for a command that
// runs a unit some module simulates with RegisterTransient. Modules may
// register their own systemd-run for the units they start, and the last
// one registered wins; units with a simulation of their own must reach it
// whichever that is.
func transientProgram(cmd system.Command) (Program, bool) {
	if cmd.Path != systemdRunPath {
		return nil, false
	}
	u, err := ParseSystemdRun(cmd.Args)
	if err == nil && isolates(u.Command) {
		return systemdRun, true
	}
	if err != nil || len(u.Timer) > 0 {
		return nil, false
	}
	if _, ok := transientFor(u.Unit); !ok {
		return nil, false
	}
	return systemdRun, true
}

// waitFor runs a program. The unit that systemd-run --wait waits for is there
// for as long as it runs, and stays when systemd-run is ended before it, until
// it is stopped.
func (m *Machine) waitFor(ctx context.Context, cmd system.Command, p Program) (system.Output, error) {
	if cmd.Path != systemdRunPath {
		return p(ctx, m, cmd)
	}
	u, err := ParseSystemdRun(cmd.Args)
	if err != nil || !u.Wait {
		return p(ctx, m, cmd)
	}
	m.mu.Lock()
	_, there := m.transient[u.Unit]
	if !there {
		m.transient[u.Unit] = u
	}
	m.mu.Unlock()
	if there {
		return exitWith(1, "Failed to start transient service unit: Unit %s was already loaded or has a fragment file.", u.Unit)
	}
	out, err := p(ctx, m, cmd)
	if ctx.Err() == nil {
		m.mu.Lock()
		delete(m.transient, u.Unit)
		m.mu.Unlock()
	}
	return out, err
}

// setTimer notes a timer that goes off a while from now, which is there
// until then, and reports whether there was none of its name.
func (m *Machine) setTimer(name string, when []string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if at, ok := m.timers[name]; ok && now.Before(at) {
		return false
	}
	for _, w := range when {
		if after, ok := strings.CutPrefix(w, "--on-active="); ok {
			if d, err := time.ParseDuration(after); err == nil {
				m.timers[name] = now.Add(d)
			}
		}
	}
	return true
}

// state is the unit's while it runs.
func (u TransientUnit) state() system.UnitState {
	st := system.UnitState{Name: u.Unit, Description: u.Description, LoadState: "loaded", ActiveState: "active", SubState: "running", Slice: u.Slice}
	if st.Slice == "" {
		st.Slice = "system.slice"
	}
	return st
}

// ParseSystemdRun reads systemd-run's arguments: its options, then the
// command after them or after --.
func ParseSystemdRun(args []string) (TransientUnit, error) {
	u := TransientUnit{Properties: map[string][]string{}}
	env, expand := map[string]string{}, true
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") {
			break
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		// Options that take a value accept it as the next argument too.
		takesValue := slices.Contains([]string{"unit", "u", "description", "slice", "uid", "gid", "property", "p", "service-type",
			"on-active", "on-boot", "on-startup", "on-unit-active", "on-unit-inactive", "on-calendar", "timer-property", "setenv", "E",
			"expand-environment"}, name)
		if takesValue && !hasValue {
			if i+1 >= len(args) {
				return u, fmt.Errorf("option --%s needs a value", name)
			}
			i++
			value = args[i]
		}
		switch name {
		case "unit", "u":
			u.Unit = value
		case "description":
			u.Description = value
		case "wait":
			u.Wait = true
		case "pipe", "P":
			u.Pipe = true
		case "slice":
			u.Slice = value
		case "uid":
			u.UID = value
		case "gid":
			u.GID = value
		case "property", "p":
			k, v, ok := strings.Cut(value, "=")
			if !ok {
				return u, fmt.Errorf("property %q has no value", value)
			}
			u.Properties[k] = append(u.Properties[k], v)
		case "setenv", "E":
			k, v, _ := strings.Cut(value, "=")
			env[k] = v
		case "expand-environment":
			expand = value != "no"
		case "on-active", "on-boot", "on-startup", "on-unit-active", "on-unit-inactive", "on-calendar":
			u.Timer = append(u.Timer, "--"+name+"="+value)
		}
	}
	u.Command = args[i:]
	if expand {
		u.Command = expandCommand(u.Command, env)
	}
	if len(u.Command) == 0 {
		return u, errors.New("no command given")
	}
	if u.Unit == "" {
		u.Unit = "run-u1"
	}
	if !strings.Contains(u.Unit, ".") {
		u.Unit += ".service"
	}
	if !system.ValidUnitName(u.Unit) {
		return u, fmt.Errorf("invalid unit name %q", u.Unit)
	}
	return u, nil
}

// expandCommand does to a command what systemd does before it runs one: an
// argument that starts with $ is taken for the name of a variable and
// replaced by the words of its value, ${NAME} is replaced by the value
// wherever it is, and $$ becomes $. A variable that isn't set, or a name no
// variable can have, leaves nothing. So code in an argument, such as that of
// php -r, doesn't reach its program in one piece unless systemd is told to
// leave the command alone.
func expandCommand(argv []string, env map[string]string) []string {
	var out []string
	for _, a := range argv {
		if name, ok := strings.CutPrefix(a, "$"); ok && !strings.HasPrefix(name, "{") && !strings.HasPrefix(name, "$") {
			out = append(out, strings.Fields(env[name])...)
			continue
		}
		var b strings.Builder
		for a != "" {
			before, after, found := strings.Cut(a, "$")
			b.WriteString(before)
			if !found {
				break
			}
			a = after
			name, rest, closed := strings.Cut(a, "}")
			switch {
			case strings.HasPrefix(a, "$"):
				b.WriteByte('$')
				a = a[1:]
			case strings.HasPrefix(a, "{") && closed:
				b.WriteString(env[name[1:]])
				a = rest
			default:
				b.WriteByte('$')
			}
		}
		out = append(out, b.String())
	}
	return out
}

func systemdRun(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	u, err := ParseSystemdRun(cmd.Args)
	if err != nil {
		return exitWith(1, "Failed to parse arguments: %v", err)
	}
	quiet := slices.Contains(cmd.Args, "--quiet") || slices.Contains(cmd.Args, "-q")
	if len(u.Timer) > 0 {
		timer := strings.TrimSuffix(u.Unit, ".service") + ".timer"
		if !m.setTimer(timer, u.Timer) {
			return exitWith(1, "Failed to start transient timer unit: Unit %s was already loaded or has a fragment file.", timer)
		}
		m.Log(timer, system.PriorityInfo, "Scheduled "+strings.Join(u.Command, " ")+" "+strings.Join(u.Timer, " "))
		if isolates(u.Command) {
			if err := m.isolateLater(ctx); err != nil {
				return system.Output{}, err
			}
		}
		if quiet {
			return system.Output{}, nil
		}
		return system.Output{Stdout: []byte("Running timer as unit: " + timer + "\nWill run service as unit: " + u.Unit + "\n")}, nil
	}
	var out system.Output
	if t, ok := transientFor(u.Unit); ok {
		out, err = t(ctx, m, u)
	} else {
		out, err = runCommand(ctx, m, u)
	}
	if err != nil {
		return out, err
	}
	if !u.Wait {
		// What the unit does is its own; systemd-run only says it started.
		if quiet {
			return system.Output{}, nil
		}
		return system.Output{Stdout: []byte("Running as unit: " + u.Unit + "\n")}, nil
	}
	if out.ExitCode != 0 && !quiet {
		out.Stderr = append(out.Stderr, []byte(fmt.Sprintf("Finished with result: exit-code\nMain processes terminated with: code=exited/status=%d\n", out.ExitCode))...)
	}
	return out, nil
}

// runCommand runs a transient unit's command as the machine runs
// programs, logging what it prints under the unit, or passing it back
// with --pipe.
func runCommand(ctx context.Context, m *Machine, u TransientUnit) (system.Output, error) {
	out, err := m.Backend().Exec.Run(ctx, system.Command{Path: u.Command[0], Args: u.Command[1:]})
	var exit *system.ExitError
	switch {
	case errors.As(err, &exit):
	case errors.Is(err, ErrNotSimulated):
		return exitWith(1, "Failed to start transient service unit: %s isn't simulated", u.Command[0])
	case err != nil:
		return out, err
	}
	if u.Pipe {
		return system.Output{Stdout: out.Stdout, Stderr: out.Stderr, ExitCode: out.ExitCode}, nil
	}
	for _, stream := range [][]byte{out.Stdout, out.Stderr} {
		for _, line := range strings.Split(strings.TrimRight(string(stream), "\n"), "\n") {
			if line != "" {
				m.Log(u.Unit, system.PriorityInfo, line)
			}
		}
	}
	return system.Output{ExitCode: out.ExitCode}, nil
}
