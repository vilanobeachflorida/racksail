package sim

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A service can be made exactly as asked and still not start: its program
// refuses its configuration, or can't open a file it names. A ServiceCheck
// says so for a program the simulator knows, so what wouldn't start on a real
// server doesn't start on a simulated one either.

// ServiceStart is a service that is about to start.
type ServiceStart struct {
	// Unit is its unit, which has no content when a package ships it.
	Unit    string
	content []byte
	m       *Machine
}

// Args are the program the service runs and its arguments, none when its
// unit comes with a package.
func (s ServiceStart) Args() []string {
	return strings.Fields(strings.TrimLeft(s.Directive("ExecStart"), "-@:+!"))
}

// Directive is a directive of its unit's, such as User.
func (s ServiceStart) Directive(key string) string { return unitDirective(s.content, key) }

// ReadFile reads a file of the machine.
func (s ServiceStart) ReadFile(name string) ([]byte, error) {
	if n, ok := s.m.files[path.Clean(name)]; ok && n.mode.IsRegular() {
		return n.data, nil
	}
	return nil, notFound("file " + name)
}

// WriteFile writes a file, as what runs before the service does, with the
// owner its directory has.
func (s ServiceStart) WriteFile(name string, data []byte, mode fs.FileMode) {
	s.m.addPackageDirs([]string{path.Dir(name)})
	dir := s.m.files[path.Dir(name)]
	s.m.files[name] = &node{mode: mode, modTime: s.m.now(), data: data, uid: dir.uid, gid: dir.gid}
}

// ServiceCheck returns what keeps a service from starting, as its program
// says it, or nil when nothing does or the service isn't the check's.
type ServiceCheck func(s ServiceStart) error

var (
	serviceChecksMu sync.RWMutex
	serviceChecks   []ServiceCheck
)

// RegisterServiceCheck has every machine ask a check before it starts a
// service. Modules call it from init functions in their simulation code.
func RegisterServiceCheck(c ServiceCheck) {
	serviceChecksMu.Lock()
	defer serviceChecksMu.Unlock()
	serviceChecks = append(serviceChecks, c)
}

// checkService asks the checks about a service. The caller holds m.mu.
func (m *Machine) checkService(unit string, content []byte) error {
	serviceChecksMu.RLock()
	defer serviceChecksMu.RUnlock()
	for _, c := range serviceChecks {
		if err := c(ServiceStart{Unit: unit, content: content, m: m}); err != nil {
			m.logLocked(unit, identifierOf(unit), 0, system.PriorityError, err.Error())
			return fmt.Errorf("starting %s failed: %w", unit, err)
		}
	}
	return nil
}

// LeadsToJournal reports whether a path stands for the output a program was
// started with. A service's leads to the journal through a socket, which
// can't be opened by its path: the service has to write to the output it has,
// or to syslog.
func LeadsToJournal(name string) bool {
	return strings.HasPrefix(name, "/proc/self/fd/") || strings.HasPrefix(name, "/dev/fd/") || name == "/dev/stderr" || name == "/dev/stdout"
}
