package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Endpoint is a source as a migration's settings describe it, with the
// values of its secrets resolved.
type Endpoint struct {
	Host string
	Port int
	User string
	// Fingerprint is the SHA256 fingerprint of the host key the person
	// confirmed, which every connection checks.
	Fingerprint string
	Key         string
	Password    string
}

// Resolver finds the addresses of a host name.
type Resolver func(ctx context.Context, host string) ([]netip.Addr, error)

// SystemResolver resolves names as the system does.
func SystemResolver(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// Session reaches one source for a migration: every call goes through the
// agent's operations, to the address the session checked, with the host
// key the person confirmed.
type Session struct {
	client agent.Client
	owner  store.ID
	conn   Conn
}

// Address checks a host a source is reached at and returns the address to
// connect to: its own when it is one, or the first its name resolves to
// that isn't this server.
func Address(ctx context.Context, host string, own []netip.Addr, resolve Resolver) (netip.Addr, error) {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap(), hooks.SourceAddress(addr, own)
	}
	if resolve == nil {
		resolve = SystemResolver
	}
	addrs, err := resolve(ctx, host)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("%w: %s doesn't resolve: %v", ErrUnreachable, host, err)
	}
	// IPv4 first, as most sources answer there.
	slices.SortStableFunc(addrs, func(a, b netip.Addr) int {
		switch {
		case a.Unmap().Is4() && !b.Unmap().Is4():
			return -1
		case !a.Unmap().Is4() && b.Unmap().Is4():
			return 1
		}
		return 0
	})
	var last error
	for _, a := range addrs {
		if err := hooks.SourceAddress(a, own); err != nil {
			last = err
			continue
		}
		return a.Unmap(), nil
	}
	if last == nil {
		last = fmt.Errorf("%w: %s has no address", ErrUnreachable, host)
	}
	return netip.Addr{}, last
}

// OwnAddresses asks the agent for this server's addresses.
func OwnAddresses(ctx context.Context, client agent.Client) ([]netip.Addr, error) {
	st, err := agent.GetNetworkState.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, i := range st.Interfaces {
		for _, a := range i.Addresses {
			if p, err := netip.ParsePrefix(a.CIDR); err == nil {
				out = append(out, p.Addr())
			}
		}
	}
	return out, nil
}

// LookupHostKeys asks a server for its host keys, for the person to
// confirm one before a migration pins it.
func LookupHostKeys(ctx context.Context, client agent.Client, host string, port int, resolve Resolver) (netip.Addr, []HostKey, error) {
	own, err := OwnAddresses(ctx, client)
	if err != nil {
		return netip.Addr{}, nil, err
	}
	addr, err := Address(ctx, host, own, resolve)
	if err != nil {
		return netip.Addr{}, nil, err
	}
	out, err := HostKeys.Call(ctx, client, HostKeysInput{Addr: addr, Port: port}, agent.CallOptions{})
	if err != nil {
		return addr, nil, err
	}
	return addr, out.Keys, nil
}

// ErrHostKeyChanged reports a source whose host key isn't the one pinned.
var ErrHostKeyChanged = errors.New("the source's host key isn't the one confirmed for this migration")

// Dial checks a source's address and that it still has the host key the
// person confirmed, and returns a session for the migration owner.
func Dial(ctx context.Context, client agent.Client, owner store.ID, ep Endpoint, resolve Resolver) (*Session, error) {
	if !hooks.ValidHostKey(ep.Fingerprint) {
		return nil, errors.New("the source has no host key confirmed")
	}
	addr, keys, err := LookupHostKeys(ctx, client, ep.Host, ep.Port, resolve)
	if err != nil {
		return nil, err
	}
	key, ok := MatchKey(keys, ep.Fingerprint)
	if !ok {
		return nil, fmt.Errorf("%w: it answers with %s", ErrHostKeyChanged, fingerprints(keys))
	}
	s := &Session{client: client, owner: owner, conn: Conn{
		Addr: addr, Port: ep.Port, User: ep.User, HostKey: key.Key, Fingerprint: key.Fingerprint, Key: ep.Key, Password: ep.Password,
	}}
	if err := s.conn.Validate(); err != nil {
		return nil, err
	}
	return s, nil
}

func fingerprints(keys []HostKey) string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k.Fingerprint
	}
	return strings.Join(out, ", ")
}

// Addr is the address the session reaches the source at.
func (s *Session) Addr() netip.Addr { return s.conn.Addr }

func (s *Session) opts() agent.CallOptions { return agent.CallOptions{Owner: s.owner} }

// Run runs a command that only reads on the source and returns what it
// printed, whatever its exit status.
func (s *Session) Run(ctx context.Context, argv ...string) (RunOutput, error) {
	return Run.Call(ctx, s.client, RunInput{Conn: s.conn, Argv: argv}, s.opts())
}

// ExitError is a command on the source that exited with another status
// than zero.
type ExitError struct {
	Argv   []string
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	msg := fmt.Sprintf("%s on the source exited with %d", e.Argv[0], e.Code)
	if e.Stderr != "" {
		msg += ": " + e.Stderr
	}
	return msg
}

// Output runs a command on the source and returns what it printed, or an
// *ExitError when it failed.
func (s *Session) Output(ctx context.Context, argv ...string) ([]byte, error) {
	out, err := s.Run(ctx, argv...)
	if err != nil {
		return nil, err
	}
	if out.ExitCode != 0 {
		return out.Stdout, &ExitError{Argv: argv, Code: out.ExitCode, Stderr: out.Stderr}
	}
	return out.Stdout, nil
}

// readBatch is how many files ReadFiles reads with one command.
const readBatch = 100

// ReadFiles reads text files of the source, a hundred at a time, and
// returns those that exist and aren't empty, by path. Missing files are
// left out rather than failing the rest.
func (s *Session) ReadFiles(ctx context.Context, paths []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	// A path with a colon or a line break couldn't be told from the lines
	// grep prints, so it isn't read.
	paths = slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return strings.ContainsAny(p, ":\n\r") || p == "" })
	for start := 0; start < len(paths); start += readBatch {
		batch := paths[start:min(start+readBatch, len(paths))]
		argv := append([]string{"/usr/bin/grep", "-aH", "", "--"}, batch...)
		res, err := s.Run(ctx, argv...)
		if err != nil {
			return nil, err
		}
		// grep exits with 1 when nothing matched, as for empty files,
		// and with 2 when a file is missing; what it did read is there.
		if res.ExitCode > 2 {
			return nil, &ExitError{Argv: argv[:1], Code: res.ExitCode, Stderr: res.Stderr}
		}
		for p, data := range ParseGrepFiles(res.Stdout, batch) {
			out[p] = data
		}
	}
	return out, nil
}

// ReadFile reads one text file of the source; ok is false when it is
// missing or empty.
func (s *Session) ReadFile(ctx context.Context, p string) ([]byte, bool, error) {
	files, err := s.ReadFiles(ctx, []string{p})
	if err != nil {
		return nil, false, err
	}
	data, ok := files[p]
	return data, ok, nil
}

// ParseGrepFiles reads what grep -aH ” printed for the files of paths:
// each line of each file after its path and a colon. A path is matched
// whole, the longest first, so one that is the start of another can't
// take its lines.
func ParseGrepFiles(out []byte, paths []string) map[string][]byte {
	sorted := slices.Clone(paths)
	slices.SortFunc(sorted, func(a, b string) int { return len(b) - len(a) })
	files := map[string]*bytes.Buffer{}
	for len(out) > 0 {
		line, rest, _ := bytes.Cut(out, []byte{'\n'})
		out = rest
		for _, p := range sorted {
			if len(line) > len(p) && string(line[:len(p)]) == p && line[len(p)] == ':' {
				b := files[p]
				if b == nil {
					b = &bytes.Buffer{}
					files[p] = b
				}
				b.Write(line[len(p)+1:])
				b.WriteByte('\n')
				break
			}
		}
	}
	res := make(map[string][]byte, len(files))
	for p, b := range files {
		res[p] = b.Bytes()
	}
	return res
}

// User is the user the session signs in to the source as.
func (s *Session) User() string { return s.conn.User }

// Resolve returns where each path leads on the source, with every
// symbolic link on the way followed, as readlink -m says; a path that
// doesn't exist resolves as far as it does.
func (s *Session) Resolve(ctx context.Context, paths ...string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	out, err := s.Output(ctx, append([]string{programReadlink, "-m", "-z", "--"}, paths...)...)
	if err != nil {
		return nil, err
	}
	resolved := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(resolved) != len(paths) {
		return nil, fmt.Errorf("readlink on the source resolved %d of %d paths", len(resolved), len(paths))
	}
	return resolved, nil
}

// PullFile copies one file from the source into the migration's staging
// directory, read as the user as names on the source when it isn't empty.
func (s *Session) PullFile(ctx context.Context, as, src, dest string, bandwidthKiB int) (PullStats, error) {
	return Pull.Call(ctx, s.client, PullInput{Conn: s.conn, Source: src, Dest: dest, BandwidthKiB: bandwidthKiB, As: as}, s.opts())
}

// Pull copies a directory's contents or a file from the source into the
// migration's staging directory.
func (s *Session) Pull(ctx context.Context, src, dest string, directory bool, exclude []string, bandwidthKiB int) (PullStats, error) {
	return Pull.Call(ctx, s.client, PullInput{Conn: s.conn, Source: src, Dest: dest, Directory: directory, Exclude: exclude, BandwidthKiB: bandwidthKiB}, s.opts())
}

// Dump keeps the output of a dump command on the source in dest, at no
// more than bandwidthKiB a second when it isn't zero.
func (s *Session) Dump(ctx context.Context, argv []string, dest string, bandwidthKiB int) (int64, error) {
	out, err := Dump.Call(ctx, s.client, DumpInput{Conn: s.conn, Argv: argv, Dest: dest, BandwidthKiB: bandwidthKiB}, s.opts())
	return out.SizeBytes, err
}

// UpdateZone writes a zone file on the source and has it loaded.
func (s *Session) UpdateZone(ctx context.Context, zone, file string, content []byte) error {
	_, err := UpdateZone.Call(ctx, s.client, UpdateZoneInput{Conn: s.conn, Zone: zone, Path: file, Content: content}, s.opts())
	return err
}
