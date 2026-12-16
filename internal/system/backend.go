package system

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// Backend is one implementation of every adapter area for one machine.
type Backend struct {
	// Name is "linux" or "sim".
	Name     string
	Facts    Facts
	Users    Users
	Files    Files
	Units    Units
	Packages Packages
	Btrfs    Btrfs
	Mounts   Mounts
	Disks    Disks
	// RAID, ZFS, Crypt and Tasks are the storage module's: software RAID
	// arrays, ZFS pools, the LUKS containers encrypted disks keep their
	// filesystems in, and work that outlasts a call, such as burn-in tests
	// and parity syncs.
	RAID      RAID
	ZFS       ZFS
	Crypt     Crypt
	Tasks     StorageTasks
	Firewall  Firewall
	Network   Network
	Sysctl    Sysctl
	Processes Processes
	Certs     Certificates
	Journal   Journal
	Metrics   Metrics
	Exec      Exec
	// Virt runs virtual machines and system containers with Incus.
	Virt  Virt
	Probe Probe
	// Containers reaches the container engines, and Pins holds what the
	// server's engines mount into containers.
	Containers Containers
	Pins       Pins
	// Logins and Terminals are how people reach accounts' files and
	// shells: the SSH logins that share an account's IDs, and the shells of
	// the panel's web terminal.
	Logins    Logins
	Terminals Terminals
	// Edge is the edge's admin API, which the panel of a cluster reaches
	// through the agents of its other servers.
	Edge Edge
}

// Check reports areas the backend doesn't provide. The agent refuses to start
// with an incomplete backend.
func (b *Backend) Check() error {
	if b == nil {
		return errors.New("system: no backend")
	}
	var missing []string
	v := reflect.ValueOf(b).Elem()
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := v.Field(i)
		if f.Kind() == reflect.Interface && f.IsNil() {
			missing = append(missing, strings.ToLower(t.Field(i).Name))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("system: the %s backend has no adapter for %s", b.Name, strings.Join(missing, ", "))
	}
	return nil
}

// Errors adapters wrap to describe common failures. Wrap them with context:
//
//	fmt.Errorf("user %q: %w", name, system.ErrNotFound)
var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
	ErrNotEmpty = errors.New("not empty")
	ErrInvalid  = errors.New("invalid argument")
	ErrTooLarge = errors.New("too large")
	// ErrNotInstalled is what running a program that isn't on the server
	// fails with.
	ErrNotInstalled = errors.New("not installed")
	// ErrDenied is what a view reading for a user who isn't root refuses
	// what the user may not reach, list or read with, as ReadingAs
	// describes; the kernel's own refusals are never it.
	ErrDenied = errors.New("permission denied")
)

// Owner names the user and group that own a file. Empty fields mean root.
type Owner struct {
	User  string `json:"user,omitempty" doc:"The user; root when empty"`
	Group string `json:"group,omitempty" doc:"The group; the user's own when empty"`
}

// Signal names a process signal without the SIG prefix, such as "TERM".
type Signal string

// Signals the agent may send.
const (
	SIGTERM Signal = "TERM"
	SIGKILL Signal = "KILL"
	SIGHUP  Signal = "HUP"
	SIGINT  Signal = "INT"
	SIGUSR1 Signal = "USR1"
	SIGUSR2 Signal = "USR2"
)

// SIGQUIT is how a service may ask to be stopped (ServiceSpec.StopSignal).
// The agent doesn't send it itself.
const SIGQUIT Signal = "QUIT"

// Valid reports whether s is one of the allowed signals.
func (s Signal) Valid() bool {
	switch s {
	case SIGTERM, SIGKILL, SIGHUP, SIGINT, SIGUSR1, SIGUSR2:
		return true
	}
	return false
}
