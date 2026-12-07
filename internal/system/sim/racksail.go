package sim

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// RacksailBinaries are where the racksail executable may be installed: by
// its package, and by the install script.
var RacksailBinaries = []string{"/usr/bin/racksail", "/usr/local/bin/racksail"}

var (
	commandsMu sync.RWMutex
	commands   = map[string]Program{}
)

// RegisterCommand simulates one command of the racksail binary, such as a
// helper a module's agent operations run as racksail <name> ..., without
// taking the binary's path from other modules that simulate commands of
// their own. The program gets the command line as it was run, its first
// argument being name. Modules call it from init functions in their
// simulation code.
func RegisterCommand(name string, p Program) {
	commandsMu.Lock()
	defer commandsMu.Unlock()
	commands[name] = p
}

func init() {
	for _, b := range RacksailBinaries {
		RegisterProgram(b, racksailCommand)
	}
}

// racksailCommand runs the simulated command its first argument names.
func racksailCommand(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) == 0 {
		return exitWith(1, "racksail needs a command.")
	}
	commandsMu.RLock()
	p, ok := commands[cmd.Args[0]]
	commandsMu.RUnlock()
	if !ok {
		return exitWith(1, "Error: unknown command %q for \"racksail\"", cmd.Args[0])
	}
	return p(ctx, m, cmd)
}

// MoveRacksail moves the racksail executable to another of the places it
// may be installed, as on a server the installer or install.sh set up
// rather than its package, making the directories on the way.
func (m *Machine) MoveRacksail(to string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var bin *node
	for _, p := range RacksailBinaries {
		if n := m.files[p]; n != nil && n.mode.IsRegular() {
			bin = n
			delete(m.files, p)
		}
	}
	if bin == nil {
		return fmt.Errorf("the racksail executable isn't installed: %w", system.ErrNotFound)
	}
	for dir := path.Dir(to); m.files[dir] == nil; dir = path.Dir(dir) {
		m.files[dir] = &node{mode: fs.ModeDir | 0o755, modTime: m.now()}
	}
	m.files[to] = bin
	return nil
}
