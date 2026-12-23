package sim

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/debian"
)

// Program simulates an external program. It may read and change the
// machine through m.Backend(); it must not hold on to cmd after returning.
// A non-zero ExitCode is reported as an *system.ExitError.
type Program func(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error)

var (
	programsMu sync.RWMutex
	programs   = map[string]Program{}
)

// RegisterProgram simulates the program at path on every machine. Modules
// call it from init functions in their simulation code.
func RegisterProgram(path string, p Program) {
	programsMu.Lock()
	defer programsMu.Unlock()
	programs[path] = p
}

// SetProgram simulates the program at path on this machine only, taking
// precedence over RegisterProgram. Tests use it to script failures.
func (m *Machine) SetProgram(path string, p Program) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.programs[path] = p
}

type simExec struct{ m *Machine }

// brings reports whether a program is on the machine: Debian has it on
// every server, or a package that is installed brings it.
func (m *Machine) brings(program string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hasProgram(program)
}

// hasProgram is brings for a caller that holds m.mu.
func (m *Machine) hasProgram(program string) bool {
	return debian.Brings(program, maps.Keys(m.packages))
}

func (e simExec) Run(ctx context.Context, cmd system.Command) (system.Output, error) {
	return system.RunWaiting(ctx, simUnits(e), cmd, e.run)
}

func (e simExec) run(ctx context.Context, cmd system.Command) (system.Output, error) {
	if err := cmd.Validate(); err != nil {
		return system.Output{}, err
	}
	m := e.m
	if err := m.lock(ctx); err != nil {
		return system.Output{}, err
	}
	err := m.record("exec", "run", cmd.Path)
	p, ok := m.programs[cmd.Path]
	if cmd.User != "" {
		if _, known := m.users[cmd.User]; !known && err == nil {
			err = notFound("user " + cmd.User)
		}
	}
	m.mu.Unlock()
	if err != nil {
		return system.Output{}, err
	}
	if !ok {
		// A transient unit a module simulates runs as that module says,
		// whichever simulated systemd-run was registered last.
		p, ok = transientProgram(cmd)
	}
	if !ok {
		programsMu.RLock()
		p, ok = programs[cmd.Path]
		programsMu.RUnlock()
		if ok && !m.brings(cmd.Path) {
			return system.Output{}, fmt.Errorf("%s: %w", cmd.Path, system.ErrNotInstalled)
		}
	}
	if !ok {
		return system.Output{}, fmt.Errorf("%s: %w", cmd.Path, ErrNotSimulated)
	}
	if cmd.StdinFile != "" {
		// Programs see the file's contents as the agent hands them over.
		data, err := (simFiles{m}).ReadFile(ctx, cmd.StdinFile, 0)
		if err != nil {
			return system.Output{}, fmt.Errorf("opening %s for %s: %w", cmd.StdinFile, cmd.Path, err)
		}
		cmd.Stdin = data
	}
	ctx, cancel := context.WithTimeout(ctx, cmd.EffectiveTimeout())
	defer cancel()
	out, err := m.waitFor(ctx, cmd, p)
	if err != nil {
		return out, err
	}
	if cmd.Stdout != nil {
		// The writer gets the whole output, as the program's own descriptor
		// would hand it over, whatever the program's exit status.
		if len(out.Stdout) > 0 {
			if _, err := cmd.Stdout.Write(out.Stdout); err != nil {
				return system.Output{}, fmt.Errorf("writing %s's output: %w", cmd.Path, err)
			}
		}
		out.Stdout = nil
	}
	limit := cmd.EffectiveMaxOutput()
	if len(out.Stdout) > limit {
		out.Stdout = out.Stdout[:limit]
	}
	if len(out.Stderr) > limit {
		out.Stderr = out.Stderr[:limit]
	}
	if out.ExitCode != 0 {
		return out, &system.ExitError{Program: cmd.Path, ExitCode: out.ExitCode, Stderr: string(out.Stderr)}
	}
	return out, nil
}

type simFacts struct{ m *Machine }

func (f simFacts) Facts(ctx context.Context) (system.MachineFacts, error) {
	m := f.m
	if err := m.lock(ctx); err != nil {
		return system.MachineFacts{}, err
	}
	defer m.mu.Unlock()
	m.syncHugepages()
	facts := m.facts
	facts.CPU.Flags = slices.Clone(m.facts.CPU.Flags)
	facts.PCI, facts.USB = slices.Clone(m.facts.PCI), slices.Clone(m.facts.USB)
	facts.Hostname = m.hostname
	if fqdn := m.hostsName(); fqdn != "" {
		facts.FQDN = fqdn
	}
	for _, d := range m.disks {
		facts.Disks = append(facts.Disks, d.Fact())
	}
	slices.SortFunc(facts.Disks, func(a, b system.DiskFact) int { return strings.Compare(a.Name, b.Name) })
	for _, ifc := range m.ifaces {
		if ifc.Type != "ether" {
			continue
		}
		facts.NICs = append(facts.NICs, system.NICFact{Name: ifc.Name, MAC: ifc.MAC, Driver: "virtio_net", SpeedMbps: ifc.SpeedMbps, Up: ifc.Up})
	}
	facts.Stick = m.stickFact()
	facts.CollectedAt = m.now()
	return facts, nil
}
