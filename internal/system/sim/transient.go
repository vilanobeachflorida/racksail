package sim

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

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
	Timer   []string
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
	u, err := parseSystemdRun(cmd.Args)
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

// parseSystemdRun reads systemd-run's arguments: its options, then the
// command after them or after --.
func parseSystemdRun(args []string) (TransientUnit, error) {
	u := TransientUnit{Properties: map[string][]string{}}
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
			"on-active", "on-boot", "on-startup", "on-unit-active", "on-unit-inactive", "on-calendar", "timer-property", "setenv", "E"}, name)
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
		case "on-active", "on-boot", "on-startup", "on-unit-active", "on-unit-inactive", "on-calendar":
			u.Timer = append(u.Timer, "--"+name+"="+value)
		}
	}
	u.Command = args[i:]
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

func systemdRun(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	u, err := parseSystemdRun(cmd.Args)
	if err != nil {
		return exitWith(1, "Failed to parse arguments: %v", err)
	}
	quiet := slices.Contains(cmd.Args, "--quiet") || slices.Contains(cmd.Args, "-q")
	if len(u.Timer) > 0 {
		timer := strings.TrimSuffix(u.Unit, ".service") + ".timer"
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
