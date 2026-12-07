package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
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

// Archive returns the file at p in the migration's staging directory,
// such as a backup pulled from the source, as an archive to read.
func (s *Session) Archive(p string) (*Archive, error) {
	return OpenArchive(context.Background(), s.client, s.owner, p)
}

// Staged lists dir, a directory of the migration's staging directory,
// such as one a source keeps what it copied in from one job to the next,
// with when each entry was last written; nothing when dir isn't there.
func (s *Session) Staged(ctx context.Context, dir string) ([]system.FileInfo, error) {
	if err := checkStaging(dir); err != nil {
		return nil, err
	}
	st, err := agent.StatPath.Call(ctx, s.client, agent.PathInput{Path: dir}, s.opts())
	if err != nil || !st.Exists {
		return nil, err
	}
	list, err := agent.ListDir.Call(ctx, s.client, agent.PathInput{Path: dir}, s.opts())
	return list.Entries, err
}

// Unstage removes p, a file of the migration's staging directory, such
// as one a source keeps what it copied in from one job to the next and
// shouldn't keep after all; nothing when it isn't there.
func (s *Session) Unstage(ctx context.Context, p string) error {
	if err := checkStaging(p); err != nil {
		return err
	}
	_, err := agent.RemovePath.Call(ctx, s.client, agent.RemovePathInput{Path: p}, s.opts())
	return err
}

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

// MaxOutput is the most of a command's output a read of the source keeps.
const MaxOutput = maxOutput

// ErrOutputCut says a command on the source printed as much as was kept
// of its output, so what came back may have been cut short.
var ErrOutputCut = errors.New("printed as much as is kept of a command's output, so what came back may be cut short")

// OutputUpTo runs a command on the source like Output, keeping up to limit
// bytes of what it printed, at most MaxOutput, and fails with ErrOutputCut
// when it printed that much: what was cut short would otherwise read as
// all there is, without the lines past the cut.
func (s *Session) OutputUpTo(ctx context.Context, limit int, argv ...string) ([]byte, error) {
	if limit <= 0 {
		limit = defaultOutput
	}
	res, err := Run.Call(ctx, s.client, RunInput{Conn: s.conn, Argv: argv, MaxOutput: limit}, s.opts())
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return res.Stdout, &ExitError{Argv: argv, Code: res.ExitCode, Stderr: res.Stderr}
	}
	if len(res.Stdout) >= limit {
		return nil, fmt.Errorf("%s on the source %w", argv[0], ErrOutputCut)
	}
	return res.Stdout, nil
}

// readBatch is how many files ReadFiles reads with one command.
const readBatch = 100

// ErrFileTooLarge says a file of the source is more than ReadFiles reads
// of one file.
var ErrFileTooLarge = errors.New("larger than a text file the migration reads")

// ReadFiles reads text files of the source, a hundred at a time, and
// returns those that exist and aren't empty, by path. Missing files are
// left out rather than failing the rest.
func (s *Session) ReadFiles(ctx context.Context, paths []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	// A path with a colon or a line break couldn't be told from the lines
	// grep prints, so it isn't read.
	paths = slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return strings.ContainsAny(p, ":\n\r") || p == "" })
	for start := 0; start < len(paths); start += readBatch {
		if err := s.readFiles(ctx, paths[start:min(start+readBatch, len(paths))], out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// readFiles reads a batch of files into out. Output that fills what is
// kept of it may have been cut short, so the batch is read again in
// halves, and a file read alone gets the most output a command may keep.
func (s *Session) readFiles(ctx context.Context, batch []string, out map[string][]byte) error {
	limit := defaultOutput
	if len(batch) == 1 {
		limit = maxOutput
	}
	argv := append([]string{"/usr/bin/grep", "-aH", "", "--"}, batch...)
	res, err := Run.Call(ctx, s.client, RunInput{Conn: s.conn, Argv: argv, MaxOutput: limit}, s.opts())
	if err != nil {
		return err
	}
	// grep exits with 1 when nothing matched, as for empty files, and
	// with 2 when a file is missing; what it did read is there.
	if res.ExitCode > 2 {
		return &ExitError{Argv: argv[:1], Code: res.ExitCode, Stderr: res.Stderr}
	}
	if len(res.Stdout) >= limit {
		if len(batch) == 1 {
			return fmt.Errorf("%s on the source is %w", batch[0], ErrFileTooLarge)
		}
		half := len(batch) / 2
		if err := s.readFiles(ctx, batch[:half], out); err != nil {
			return err
		}
		return s.readFiles(ctx, batch[half:], out)
	}
	for p, data := range ParseGrepFiles(res.Stdout, batch) {
		out[p] = data
	}
	return nil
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

// ParseGrepFiles reads what grep -aH "" printed for the files of paths:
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

// programStat and programFind run on the source, as readlink does.
const (
	programStat = "/usr/bin/stat"
	programFind = "/usr/bin/find"
)

// Reader is who a path of the source is read as, so that a copy brings
// nothing more than that user reads there: the owner of the first
// directory on the way that isn't root's, who can replace what is below it
// with a link to anything they read; or the user signed in as, when the
// path and every directory on the way is root's, which only root changes.
type Reader struct {
	// Path is where the path led, links followed, when it was read: the
	// copy reads it rather than the path, since a link on the way may be
	// another user's, who could have it lead elsewhere later.
	Path string
	// As is the user it is read as; the user signed in as when empty.
	As string
	// Shared is a directory of root's on the way, the path itself or one
	// below it that others may change, one whose owner has no name, or
	// one below it of a second user, which leaves no one user to read the
	// path as.
	Shared string
}

// statLine is what stat -c '%u %a %U %n' printed of a path.
type statLine struct {
	uid  int
	mode int64
	user string
}

// Readers works out who each path is read as, from where it leads now,
// who owns each directory on the way, and, for a path that is root's all
// the way, who owns or may change the directories below it.
func (s *Session) Readers(ctx context.Context, paths ...string) ([]Reader, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	resolved, err := s.Resolve(ctx, paths...)
	if err != nil {
		return nil, err
	}
	var all []string
	for _, r := range resolved {
		all = append(all, ancestry(r)...)
	}
	slices.Sort(all)
	all = slices.Compact(all)
	info := map[string]statLine{}
	for start := 0; start < len(all); start += 200 {
		batch := all[start:min(start+200, len(all))]
		// stat exits with 1 when a path isn't there, and prints the rest.
		res, err := s.Run(ctx, append([]string{programStat, "-c", "%u %a %U %n", "--"}, batch...)...)
		if err != nil {
			return nil, err
		}
		if res.ExitCode > 1 {
			return nil, &ExitError{Argv: []string{programStat}, Code: res.ExitCode, Stderr: res.Stderr}
		}
		for p, l := range ParseStat(res.Stdout) {
			info[p] = l
		}
	}
	out := make([]Reader, len(paths))
	var roots []int
	for i, r := range resolved {
		out[i] = readerOf(r, info)
		if out[i].As == "" && out[i].Shared == "" {
			roots = append(roots, i)
		}
	}
	// What is root's all the way may hold directories others own or may
	// change, below it; one find looks below a hundred.
	for start := 0; start < len(roots); start += readBatch {
		if err := s.treeReaders(ctx, out, roots[start:min(start+readBatch, len(roots))]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// treeReaders works out who reads the paths of rds at idx, whose ways are
// root's alone: root, unless directories below one are another user's, or
// others may change them, who could then swap one for a link while the
// copy reads it and have root read wherever it led. Output that fills
// what is kept of it may have been cut short, so the paths are looked at
// again in halves, and a path alone with that much below it is left to
// people to choose who reads it.
func (s *Session) treeReaders(ctx context.Context, rds []Reader, idx []int) error {
	argv := []string{programFind}
	for _, i := range idx {
		argv = append(argv, rds[i].Path)
	}
	// Root's group counts like anyone's, as readerOf has it on the way: a
	// directory of root's that its group may change is printed too.
	argv = append(argv, "-mindepth", "1", "-type", "d",
		"(", "!", "-uid", "0", "-o", "-perm", "-0020", "-o", "-perm", "-0002", ")",
		"-printf", `%u %g %G %m %p\n`)
	res, err := Run.Call(ctx, s.client, RunInput{Conn: s.conn, Argv: argv, MaxOutput: defaultOutput}, s.opts())
	if err != nil {
		return err
	}
	// find exits with 1 when a path isn't there, or a directory below one
	// couldn't be read, and prints the rest.
	if res.ExitCode > 1 {
		return &ExitError{Argv: argv[:1], Code: res.ExitCode, Stderr: res.Stderr}
	}
	if len(res.Stdout) >= defaultOutput {
		if len(idx) == 1 {
			rds[idx[0]].Shared = rds[idx[0]].Path
			return nil
		}
		half := len(idx) / 2
		if err := s.treeReaders(ctx, rds, idx[:half]); err != nil {
			return err
		}
		return s.treeReaders(ctx, rds, idx[half:])
	}
	for _, i := range idx {
		rds[i] = treeOf(rds[i], res.Stdout)
	}
	return nil
}

// treeOf reads what find printed of the directories below a path that
// others than root own or may change, as '%u %g %G %m %p' lines, of which
// those below other paths are left out: one user who owns or may change
// them all reads the path, and anyone else among them, or everyone,
// leaves no one to read it as. A directory of root's that its group may
// change is shared, whatever the group, as readerOf has one on the way:
// reading as the user named like the group would let the group's other
// members swap what is in it for what that user alone may read. A group
// that may change another user's directory counts as the user of its
// name, whose own group it usually is.
func treeOf(rd Reader, out []byte) Reader {
	below := strings.TrimSuffix(rd.Path, "/") + "/"
	for line := range strings.SplitSeq(string(out), "\n") {
		f := strings.SplitN(line, " ", 5)
		if len(f) != 5 || !strings.HasPrefix(f[4], below) {
			continue
		}
		mode, err := strconv.ParseInt(f[3], 8, 32)
		if err != nil {
			rd.As, rd.Shared = "", f[4]
			return rd
		}
		sticky := mode&0o1000 != 0
		groupWrites := mode&0o020 != 0 && !sticky
		rootGroup := f[2] == "0"
		if mode&0o002 != 0 && !sticky || groupWrites && f[0] == "root" {
			rd.As, rd.Shared = "", f[4]
			return rd
		}
		var names []string
		if f[0] != "root" {
			names = append(names, f[0])
		}
		if groupWrites && !rootGroup && f[1] != "root" {
			names = append(names, f[1])
		}
		for _, n := range names {
			// A number is an owner without a name.
			if !userPattern.MatchString(n) || rd.As != "" && n != rd.As {
				rd.As, rd.Shared = "", f[4]
				return rd
			}
			rd.As = n
		}
	}
	return rd
}

// readerOf walks from the root down to p.
func readerOf(p string, info map[string]statLine) Reader {
	rd := Reader{Path: p}
	for _, dir := range ancestry(p) {
		st, ok := info[dir]
		switch {
		case strings.ContainsAny(dir, "\n\r"):
			// stat's lines can't say who owns it.
			rd.Shared = dir
			return rd
		case !ok:
			// Nothing is there yet, so the copy finds nothing either.
			return rd
		case st.uid != 0 && (st.user == "UNKNOWN" || !userPattern.MatchString(st.user)):
			rd.Shared = dir
			return rd
		case st.uid != 0:
			rd.As = st.user
			return rd
		// Root's, and writable by others, who could replace what is in it:
		// unless it is sticky, as /tmp is, where only an entry's owner
		// removes it. The path's own counts too, as what the copy walks.
		case st.mode&0o022 != 0 && st.mode&0o1000 == 0:
			rd.Shared = dir
			return rd
		}
	}
	return rd
}

// ancestry is every directory from the root down to p, p included.
func ancestry(p string) []string {
	p = path.Clean("/" + p)
	out := []string{"/"}
	for i := 1; i < len(p); i++ {
		if p[i] == '/' {
			out = append(out, p[:i])
		}
	}
	if p != "/" {
		out = append(out, p)
	}
	return out
}

// ParseStat reads what stat -c '%u %a %U %n' printed, by path. Lines it
// can't read are left out, as are paths with line breaks, which a line
// can't hold.
func ParseStat(out []byte) map[string]statLine {
	res := map[string]statLine{}
	for line := range strings.SplitSeq(string(out), "\n") {
		f := strings.SplitN(line, " ", 4)
		if len(f) != 4 || f[3] == "" {
			continue
		}
		uid, err := strconv.Atoi(f[0])
		mode, merr := strconv.ParseInt(f[1], 8, 32)
		if err != nil || merr != nil || uid < 0 || f[2] == "" {
			continue
		}
		res[f[3]] = statLine{uid: uid, mode: mode, user: f[2]}
	}
	return res
}

// PullFile copies one file from the source into the migration's staging
// directory, read as the user as names on the source when it isn't empty,
// writing no more than maxBytes.
func (s *Session) PullFile(ctx context.Context, as, src, dest string, bandwidthKiB int, maxBytes int64) (PullStats, error) {
	return Pull.Call(ctx, s.client, PullInput{Conn: s.conn, Source: src, Dest: dest, BandwidthKiB: bandwidthKiB, MaxBytes: maxBytes, As: as}, s.opts())
}

// Pull copies a directory's contents or a file from the source into the
// migration's staging directory, read as the user as names on the source
// when it isn't empty, which the session signs in to as root, writing no
// more than maxBytes.
func (s *Session) Pull(ctx context.Context, as, src, dest string, directory bool, exclude []string, bandwidthKiB int, maxBytes int64) (PullStats, error) {
	return Pull.Call(ctx, s.client, PullInput{
		Conn: s.conn, Source: src, Dest: dest, Directory: directory, Exclude: exclude, BandwidthKiB: bandwidthKiB, MaxBytes: maxBytes, As: as,
	}, s.opts())
}

// Dump keeps the output of a dump command on the source in dest, at no
// more than bandwidthKiB a second when it isn't zero.
func (s *Session) Dump(ctx context.Context, argv []string, dest string, bandwidthKiB int) (int64, error) {
	out, err := Dump.Call(ctx, s.client, DumpInput{Conn: s.conn, Argv: argv, Dest: dest, BandwidthKiB: bandwidthKiB}, s.opts())
	return out.SizeBytes, err
}

// KeepOwners gives what a copy of src wrote at dest the owners its files
// have on the source, as find lists them there.
func (s *Session) KeepOwners(ctx context.Context, src, dest string) (OwnersStats, error) {
	conn := s.conn
	return KeepOwners.Call(ctx, s.client, KeepOwnersInput{Conn: &conn, Source: src, Dest: dest}, s.opts())
}

// UpdateZone writes a zone file on the source and has it loaded.
func (s *Session) UpdateZone(ctx context.Context, zone, file string, content []byte) error {
	_, err := UpdateZone.Call(ctx, s.client, UpdateZoneInput{Conn: s.conn, Zone: zone, Path: file, Content: content}, s.opts())
	return err
}
