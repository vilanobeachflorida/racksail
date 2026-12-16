package system

import (
	"bytes"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// GeneratedHeader starts every configuration file Racksail renders.
const GeneratedHeader = "# Managed by Racksail. Changes made here are overwritten."

// UnitFile is a systemd unit file: sections of directives in order.
type UnitFile struct {
	Sections []UnitSection
}

// UnitSection is one [Section] of a unit file.
type UnitSection struct {
	Name    string
	Entries []UnitEntry
}

// UnitEntry is one Key=Value line.
type UnitEntry struct {
	Key   string
	Value string
}

// Section returns the named section, adding it at the end when missing.
func (u *UnitFile) Section(name string) *UnitSection {
	for i := range u.Sections {
		if u.Sections[i].Name == name {
			return &u.Sections[i]
		}
	}
	u.Sections = append(u.Sections, UnitSection{Name: name})
	return &u.Sections[len(u.Sections)-1]
}

// Add appends one line per value with the same key.
func (s *UnitSection) Add(key string, values ...string) *UnitSection {
	for _, v := range values {
		s.Entries = append(s.Entries, UnitEntry{Key: key, Value: v})
	}
	return s
}

// AddEntries appends entries in order.
func (s *UnitSection) AddEntries(entries ...UnitEntry) *UnitSection {
	s.Entries = append(s.Entries, entries...)
	return s
}

var (
	unitKeyPattern     = lazyregexp.New(`^[A-Za-z][A-Za-z0-9]*$`)
	unitSectionPattern = lazyregexp.New(`^[A-Za-z][A-Za-z0-9-]*$`)
)

// Render returns the text of the unit file. It refuses keys and values that
// systemd would read differently from what was meant, such as values with
// line breaks or a trailing backslash.
func (u *UnitFile) Render() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(GeneratedHeader)
	b.WriteByte('\n')
	for _, s := range u.Sections {
		if !unitSectionPattern.MatchString(s.Name) {
			return nil, fmt.Errorf("unit section %q: %w", s.Name, ErrInvalid)
		}
		fmt.Fprintf(&b, "\n[%s]\n", s.Name)
		for _, e := range s.Entries {
			if !unitKeyPattern.MatchString(e.Key) {
				return nil, fmt.Errorf("unit key %q: %w", e.Key, ErrInvalid)
			}
			if strings.ContainsAny(e.Value, "\r\n\x00") || strings.HasSuffix(e.Value, `\`) {
				return nil, fmt.Errorf("value of %s: %w", e.Key, ErrInvalid)
			}
			fmt.Fprintf(&b, "%s=%s\n", e.Key, e.Value)
		}
	}
	return b.Bytes(), nil
}

var (
	// bindRulePattern is systemd's SocketBindAllow syntax: an optional
	// address family and protocol, then a port, a port range or "any". It
	// only covers IP sockets; Unix sockets are guarded by file permissions.
	bindRulePattern = lazyregexp.New(`^((ipv4|ipv6):)?((tcp|udp):)?(any|[0-9]{1,5}(-[0-9]{1,5})?)$`)
	ipDenyPattern   = lazyregexp.New(`^(any|localhost|link-local|multicast|[0-9a-fA-F.:]+(/[0-9]{1,3})?)$`)
)

// Sandbox describes the confinement of an account workload such as a site or
// a worker. Its entries always include the minimum settings required by the
// security rules; nothing here can turn them off.
type Sandbox struct {
	User  string
	Group string
	// BindPaths are bound into the sandbox read-write: the account's own data.
	BindPaths []string
	// BindReadOnlyPaths are bound read-only: the runtime directory.
	BindReadOnlyPaths []string
	// Hidden are directories the sandbox replaces with an empty one it
	// can't write to, which bound paths may be inside of: one its user
	// can't reach, such as the panel's state, then neither stands in the
	// way of what is bound inside it nor shows anything else.
	Hidden []string
	// SocketBindAllow lists what the workload may bind, in systemd's syntax
	// ("tcp:8080"). Everything else is denied.
	SocketBindAllow []string
	// AnyFreePort lets the workload ask for whatever port is free, as the
	// steps of a build do to talk to each other, while the ports it names
	// itself stay denied. The kernel picks none of those Racksail gives out
	// (FirstGivenPort).
	AnyFreePort bool
	// IPAddressDeny blocks addresses the workload must not reach, such as a
	// cloud's metadata service. Nothing is denied by default. The agent's
	// socket and the edge's admin socket are Unix sockets in /run/racksail,
	// which InaccessiblePaths hides whatever the addresses. The panel's
	// ports answer only those who sign in, as they do for anyone on the
	// internet, and denying the server's own addresses would also cut a site
	// off from its database on the same server, since systemd can't deny
	// by port. A panel kept on a management address of its own is the case
	// for this: callers deny that address.
	IPAddressDeny []string
	// AllowWriteExecute turns off MemoryDenyWriteExecute for runtimes with a
	// JIT compiler, which can't run without the memory it denies.
	AllowWriteExecute bool
	// Legacy applies the strictest profile, for end-of-life runtimes.
	Legacy bool
}

// Entries returns the [Service] directives that confine the workload.
func (s Sandbox) Entries() ([]UnitEntry, error) {
	if s.User == "" || s.User == "root" || s.Group == "root" {
		return nil, fmt.Errorf("sandbox needs a non-root user: %w", ErrInvalid)
	}
	for _, p := range slices.Concat(s.BindPaths, s.BindReadOnlyPaths, s.Hidden) {
		if !path.IsAbs(p) || path.Clean(p) != p || strings.ContainsAny(p, " \t\r\n:") {
			return nil, fmt.Errorf("sandbox path %q: %w", p, ErrInvalid)
		}
	}
	for _, v := range s.SocketBindAllow {
		if !bindRulePattern.MatchString(v) {
			return nil, fmt.Errorf("socket bind rule %q: %w", v, ErrInvalid)
		}
	}
	for _, v := range s.IPAddressDeny {
		if !ipDenyPattern.MatchString(v) {
			return nil, fmt.Errorf("denied address %q: %w", v, ErrInvalid)
		}
	}
	e := []UnitEntry{{"User", s.User}}
	if s.Group != "" {
		e = append(e, UnitEntry{"Group", s.Group})
	}
	e = append(e,
		UnitEntry{"ProtectSystem", "strict"},
		UnitEntry{"ProtectHome", "tmpfs"},
		UnitEntry{"PrivateTmp", "yes"},
		UnitEntry{"PrivateDevices", "yes"},
		UnitEntry{"NoNewPrivileges", "yes"},
		UnitEntry{"ProtectKernelTunables", "yes"},
		UnitEntry{"ProtectKernelModules", "yes"},
		UnitEntry{"ProtectKernelLogs", "yes"},
		UnitEntry{"ProtectControlGroups", "yes"},
		UnitEntry{"ProtectClock", "yes"},
		UnitEntry{"ProtectHostname", "yes"},
		UnitEntry{"RestrictSUIDSGID", "yes"},
		UnitEntry{"RestrictNamespaces", "yes"},
		UnitEntry{"RestrictRealtime", "yes"},
		UnitEntry{"LockPersonality", "yes"},
		UnitEntry{"CapabilityBoundingSet", ""},
		UnitEntry{"SystemCallArchitectures", "native"},
		UnitEntry{"SystemCallFilter", "@system-service"},
		// The agent's socket, the edge's admin socket and the panel's
		// sockets live here.
		UnitEntry{"InaccessiblePaths", "-" + RunDir},
	)
	families := "AF_UNIX AF_INET AF_INET6"
	if !s.AllowWriteExecute {
		e = append(e, UnitEntry{"MemoryDenyWriteExecute", "yes"})
	} else {
		// These are the JavaScript runtimes above all, whose programs often
		// look up the server's addresses as they start, and end when they
		// can't.
		families += " AF_NETLINK"
	}
	if s.Legacy {
		e = append(e,
			UnitEntry{"ProtectProc", "invisible"},
			UnitEntry{"ProcSubset", "pid"},
			UnitEntry{"RestrictAddressFamilies", families},
			UnitEntry{"RemoveIPC", "yes"},
			UnitEntry{"UMask", "0027"},
		)
	}
	for _, p := range s.Hidden {
		e = append(e, UnitEntry{"TemporaryFileSystem", p + ":ro"})
	}
	for _, p := range s.BindPaths {
		e = append(e, UnitEntry{"BindPaths", p})
	}
	for _, p := range s.BindReadOnlyPaths {
		e = append(e, UnitEntry{"BindReadOnlyPaths", p})
	}
	// Asking for any free port is asking for port 0, which no rule can name.
	deny := "any"
	if s.AnyFreePort {
		deny = "1-65535"
	}
	e = append(e, UnitEntry{"SocketBindDeny", deny})
	for _, v := range s.SocketBindAllow {
		e = append(e, UnitEntry{"SocketBindAllow", v})
	}
	for _, v := range s.IPAddressDeny {
		e = append(e, UnitEntry{"IPAddressDeny", v})
	}
	return e, nil
}
