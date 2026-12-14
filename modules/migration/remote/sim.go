package remote

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A simulated machine has no network, so the servers migrations import
// from are simulated too: a SimSource answers ssh, ssh-keyscan, rsync,
// openssl s_client and mbsync from its files, as a real server would, for
// tests and racksail dev.

// SimOutput is what a program on a simulated source printed.
type SimOutput struct {
	Stdout, Stderr []byte
	Code           int
}

// SimMailbox is a mailbox a simulated source serves over IMAP.
type SimMailbox struct {
	Password string
	// Maildir is where its mail is among the source's files.
	Maildir string
}

// SimSource is a server a simulated machine reaches.
type SimSource struct {
	// HostKeys are its host keys, as known_hosts writes them after the host.
	HostKeys []string
	// Passwords and AuthorizedKeys say who signs in, by user.
	Passwords      map[string]string
	AuthorizedKeys map[string][]string
	// Hostname is what hostname prints.
	Hostname string
	// Files are its files, by their paths without the leading slash.
	Files fs.FS
	// Links are its symbolic links, by their absolute paths, to what each
	// points at; reads follow them as the source's own programs would.
	// find and du see a link at a path Files lacks as a link, and one at a
	// path Files has as what a scan saw there before it was swapped for
	// the link.
	Links map[string]string
	// Owners say who owns its files, by path: an entry is that path's and
	// what is below it, unless one below says otherwise, and root owns
	// what no entry names.
	Owners map[string]string
	// Modes are paths' permissions, in octal such as 750, each for that
	// path alone: 755 for a directory and 644 for a file with none. A
	// user other than root reads what they allow it, as runuser does.
	Modes map[string]string
	// Failing are directories that can't be read, by their absolute
	// paths, as on a failing disk or a mount gone stale: find and du say
	// so of each, go on past what is in it and exit with 1.
	Failing []string
	// Exec answers the programs the simulation doesn't know itself, such
	// as database clients and dumps; handled is false for others.
	Exec func(argv []string, stdin []byte) (out SimOutput, handled bool)
	// Mail are the mailboxes its IMAP server has, by user.
	Mail map[string]SimMailbox
	// Certificate is the certificate its IMAP server shows, in PEM, which
	// the simulated machine's authorities vouch for for TLSNames, names
	// and addresses alike.
	Certificate []byte
	TLSNames    []string

	// made are files made when the source was loaded, such as
	// certificates' keys, which reading finds but listing doesn't.
	made []simFile

	mu      sync.Mutex
	written map[string][]byte
	removed map[string]bool
	ran     [][]string
}

type simFile struct {
	path string
	data []byte
}

// Written returns what was written to a file of the source, such as a
// zone a cutover changed.
func (s *SimSource) Written(p string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.written[p]
	return data, ok
}

// Ran returns the commands the source ran, in order.
func (s *SimSource) Ran() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ran)
}

// resolve follows the source's links on the way to p, as readlink -m
// does: every component, whether or not what it leads to exists.
func (s *SimSource) resolve(p string) string {
	p = path.Clean("/" + p)
	if len(s.Links) == 0 {
		return p
	}
	for range 40 {
		changed := false
		parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
		for i := range parts {
			prefix := "/" + strings.Join(parts[:i+1], "/")
			target, ok := s.Links[prefix]
			if !ok {
				continue
			}
			if !path.IsAbs(target) {
				target = path.Join(path.Dir(prefix), target)
			}
			p = path.Clean(target + "/" + strings.Join(parts[i+1:], "/"))
			changed = true
			break
		}
		if !changed {
			return p
		}
	}
	return p
}

// owner is who owns a path, which is resolved already.
func (s *SimSource) owner(p string) string {
	best, user := "", "root"
	for k, v := range s.Owners {
		if (p == k || strings.HasPrefix(p, strings.TrimSuffix(k, "/")+"/")) && len(k) > len(best) {
			best, user = k, v
		}
	}
	return user
}

// uid is the number of a user of the source: 0 for root, and from 1000 in
// the order of their names for the others.
func (s *SimSource) uid(user string) int {
	if user == "root" {
		return 0
	}
	var names []string
	for _, v := range s.Owners {
		if v != "root" && !slices.Contains(names, v) {
			names = append(names, v)
		}
	}
	slices.Sort(names)
	return 1000 + slices.Index(names, user)
}

// mode is a resolved path's permissions, with the set-ID and sticky bits.
func (s *SimSource) mode(p string, dir bool) int64 {
	if m, ok := s.Modes[p]; ok {
		if n, err := strconv.ParseInt(m, 8, 32); err == nil {
			return n
		}
	}
	if dir {
		return 0o755
	}
	return 0o644
}

// isDir reports whether a resolved path is a directory of the source.
func (s *SimSource) isDir(p string) bool {
	if s.Files == nil {
		return false
	}
	rel := strings.TrimPrefix(path.Clean(p), "/")
	if rel == "" {
		rel = "."
	}
	info, err := fs.Stat(s.Files, rel)
	return err == nil && info.IsDir()
}

// listed reports whether the source's files have a path, no link followed.
func (s *SimSource) listed(p string) bool {
	if s.Files == nil {
		return false
	}
	rel := strings.TrimPrefix(path.Clean(p), "/")
	if rel == "" {
		rel = "."
	}
	_, err := fs.Stat(s.Files, rel)
	return err == nil
}

// from is where find or du given p starts among the source's files: p
// itself when they have it, as a scan sees a path before it is swapped for
// a link, and otherwise where the links on its way lead, its own too when
// follow says so, as a slash after it does for find and -D for du.
func (s *SimSource) from(p string, follow bool) string {
	c := path.Clean("/" + p)
	switch {
	case s.listed(c):
		return c
	case follow:
		return s.resolve(c)
	}
	return path.Join(s.resolve(path.Dir(c)), path.Base(c))
}

// linksIn are the links Links has in a directory, a resolved path, that
// the files lack, as find lists them; the others stand for paths a scan
// saw before they were swapped for links.
func (s *SimSource) linksIn(dir string) []simLink {
	var out []simLink
	for _, p := range slices.Sorted(maps.Keys(s.Links)) {
		if path.Dir(p) == path.Clean(dir) && p != "/" && !s.listed(p) {
			out = append(out, simLink{name: path.Base(p), target: s.Links[p]})
		}
	}
	return out
}

// simLink is a link as find lists it, which it doesn't go into.
type simLink struct{ name, target string }

func (l simLink) Name() string               { return l.name }
func (l simLink) IsDir() bool                { return false }
func (l simLink) Type() fs.FileMode          { return fs.ModeSymlink }
func (l simLink) Info() (fs.FileInfo, error) { return l, nil }
func (l simLink) Size() int64                { return int64(len(l.target)) }
func (l simLink) Mode() fs.FileMode          { return fs.ModeSymlink | 0o777 }
func (l simLink) ModTime() time.Time         { return time.Time{} }
func (l simLink) Sys() any                   { return nil }

// typeOf is an entry's type as find's -type and %y name it: d, l or f.
func typeOf(d fs.DirEntry) string {
	switch {
	case d.IsDir():
		return "d"
	case d.Type()&fs.ModeSymlink != 0:
		return "l"
	}
	return "f"
}

// exists reports whether a resolved path is a file or directory of the
// source.
func (s *SimSource) exists(p string) bool {
	if s.isDir(p) {
		return true
	}
	_, err := s.readFile(p)
	return err == nil
}

// allows reports whether user may do what bits ask of a resolved path:
// the owner's bits for its owner, the others' for anyone else.
func (s *SimSource) allows(user, p string, dir bool, bits int64) bool {
	m := s.mode(p, dir)
	if s.owner(p) == user {
		return m&(bits<<6) == bits<<6
	}
	return m&bits == bits
}

// readable reports whether user reads p on the source, links followed:
// root reads anything, and anyone else needs to search every directory on
// the way and read p, and search it too when it is a directory.
func (s *SimSource) readable(user, p string) bool {
	if user == "" || user == "root" {
		return true
	}
	r := s.resolve(p)
	for dir := path.Dir(r); ; dir = path.Dir(dir) {
		if !s.allows(user, dir, true, 0o1) {
			return false
		}
		if dir == "/" {
			break
		}
	}
	if s.isDir(r) {
		return s.allows(user, r, true, 0o5)
	}
	return s.allows(user, r, false, 0o4)
}

func (s *SimSource) readFile(p string) ([]byte, error) {
	p = s.resolve(p)
	s.mu.Lock()
	data, ok := s.written[p]
	gone := s.removed[p]
	s.mu.Unlock()
	if ok {
		return data, nil
	}
	if gone {
		return nil, fs.ErrNotExist
	}
	for _, f := range s.made {
		if f.path == path.Clean(p) {
			return f.data, nil
		}
	}
	if s.Files == nil {
		return nil, fs.ErrNotExist
	}
	return fs.ReadFile(s.Files, strings.TrimPrefix(path.Clean(p), "/"))
}

var (
	simMu      sync.RWMutex
	simSources = map[netip.Addr]*simulated{}
)

// simulated is a source simulated machines reach, loaded the first time
// one does.
type simulated struct{ load func() *SimSource }

// SimulateSource has every simulated machine reach src at addr, until the
// function it returns is called.
func SimulateSource(addr netip.Addr, src *SimSource) func() {
	return simulate(addr, func() *SimSource { return src })
}

// SimulateSourceFunc is SimulateSource for a source loaded the first time a
// simulated machine reaches it: modules simulate sources in every process
// the binary starts, and only simulated machines reach them. A source that
// loads as nil can't be reached.
func SimulateSourceFunc(addr netip.Addr, load func() *SimSource) func() {
	return simulate(addr, sync.OnceValue(load))
}

func simulate(addr netip.Addr, load func() *SimSource) func() {
	simMu.Lock()
	defer simMu.Unlock()
	addr = addr.Unmap()
	s := &simulated{load: load}
	simSources[addr] = s
	return func() {
		simMu.Lock()
		defer simMu.Unlock()
		if simSources[addr] == s {
			delete(simSources, addr)
		}
	}
}

func simSource(host string) (*SimSource, bool) {
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return nil, false
	}
	simMu.RLock()
	s, ok := simSources[addr.Unmap()]
	simMu.RUnlock()
	if !ok {
		return nil, false
	}
	src := s.load()
	return src, src != nil
}

func init() {
	sim.RegisterProgram(programKeyscan, simKeyscan)
	sim.RegisterProgram(programSSH, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		return simSSH(ctx, m, cmd.Args, "", cmd.Stdin), nil
	})
	sim.RegisterProgram(programSSHPass, simSSHPass)
	sim.RegisterProgram(programRsync, simRsync)
	sim.RegisterProgram(programMbsync, simMbsync)
	sim.RegisterProgram(programOpenSSL, simOpenSSL)
}

func fail(code int, format string, args ...any) system.Output {
	return system.Output{ExitCode: code, Stderr: []byte(fmt.Sprintf(format, args...) + "\n")}
}

func simKeyscan(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
	host := ""
	if i := slices.Index(cmd.Args, "--"); i >= 0 && i+1 < len(cmd.Args) {
		host = cmd.Args[i+1]
	}
	src, ok := simSource(host)
	if !ok {
		// ssh-keyscan prints nothing for a host that doesn't answer.
		return system.Output{}, nil
	}
	var b bytes.Buffer
	for _, k := range src.HostKeys {
		fmt.Fprintf(&b, "%s %s\n", host, k)
	}
	return system.Output{Stdout: b.Bytes()}, nil
}

// sshCall is how a simulated ssh was asked to connect.
type sshCall struct {
	port     int
	user     string
	host     string
	command  []string
	options  map[string]string
	identity string
}

func parseSSH(args []string) (sshCall, error) {
	c := sshCall{port: 22, options: map[string]string{}}
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-F", "-p", "-o", "-l", "-i":
			if i+1 >= len(args) {
				return c, fmt.Errorf("%s needs a value", a)
			}
			i++
			v := args[i]
			switch a {
			case "-p":
				n, err := strconv.Atoi(v)
				if err != nil {
					return c, err
				}
				c.port = n
			case "-o":
				k, val, _ := strings.Cut(v, "=")
				c.options[strings.ToLower(k)] = val
			case "-l":
				c.user = v
			case "-i":
				c.identity = v
			}
			continue
		case "-n", "-T", "-q":
			continue
		case "--":
			i++
		}
		break
	}
	if i >= len(args) {
		return c, errors.New("no host")
	}
	c.host = args[i]
	if u, h, ok := strings.Cut(c.host, "@"); ok {
		c.user, c.host = u, h
	}
	c.command = args[i+1:]
	if c.identity == "" {
		c.identity = c.options["identityfile"]
	}
	return c, nil
}

// connect signs in to a simulated source as a real ssh would: the host
// key must be the one known_hosts pins, and the password or key the one
// the source takes.
func connect(ctx context.Context, m *sim.Machine, c sshCall, password string) (*SimSource, system.Output, bool) {
	src, ok := simSource(c.host)
	if !ok {
		return nil, fail(unreachable, "ssh: connect to host %s port %d: No route to host", c.host, c.port), false
	}
	files := m.Backend().Files
	known, err := files.ReadFile(ctx, c.options["userknownhostsfile"], 1<<20)
	if c.options["stricthostkeychecking"] != "yes" || err != nil {
		return nil, fail(unreachable, "Host key verification failed."), false
	}
	pinned := false
	for line := range strings.SplitSeq(string(known), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		if slices.Contains(src.HostKeys, f[1]+" "+f[2]) {
			pinned = true
		}
	}
	if !pinned {
		return nil, fail(unreachable, "@@@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @@@\nHost key verification failed."), false
	}
	if password != "" {
		if want, ok := src.Passwords[c.user]; ok && want == password {
			return src, system.Output{}, true
		}
		return nil, fail(unreachable, "%s@%s: Permission denied (publickey,password).", c.user, c.host), false
	}
	raw, err := files.ReadFile(ctx, c.identity, 1<<20)
	if err == nil {
		if key, err := ssh.ParseRawPrivateKey(raw); err == nil {
			if signer, err := ssh.NewSignerFromKey(key); err == nil {
				pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
				for _, k := range src.AuthorizedKeys[c.user] {
					if f := strings.Fields(k); len(f) >= 2 && f[0]+" "+f[1] == pub {
						return src, system.Output{}, true
					}
				}
			}
		}
	}
	return nil, fail(unreachable, "%s@%s: Permission denied (publickey).", c.user, c.host), false
}

func simSSHPass(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	args := cmd.Args
	if len(args) < 3 || args[0] != "-f" || args[2] != programSSH {
		return fail(2, "sshpass: unexpected arguments"), nil
	}
	pw, err := m.Backend().Files.ReadFile(ctx, args[1], 4096)
	if err != nil {
		return fail(2, "sshpass: Failed to open password file"), nil
	}
	password, _, _ := strings.Cut(string(pw), "\n")
	return simSSH(ctx, m, args[3:], password, cmd.Stdin), nil
}

func simSSH(ctx context.Context, m *sim.Machine, args []string, password string, stdin []byte) system.Output {
	c, err := parseSSH(args)
	if err != nil {
		return fail(unreachable, "ssh: %v", err)
	}
	src, out, ok := connect(ctx, m, c, password)
	if !ok {
		return out
	}
	argv, err := ParseRemoteCommand(strings.Join(c.command, " "))
	if err != nil {
		return fail(127, "sh: %v", err)
	}
	res := src.run(argv, stdin)
	return system.Output{Stdout: res.Stdout, Stderr: res.Stderr, ExitCode: res.Code}
}

// run runs a command on the simulated source.
func (s *SimSource) run(argv []string, stdin []byte) SimOutput {
	s.mu.Lock()
	s.ran = append(s.ran, slices.Clone(argv))
	s.mu.Unlock()
	if s.Exec != nil {
		if out, ok := s.Exec(argv, stdin); ok {
			return out
		}
	}
	args := argv[1:]
	switch path.Base(argv[0]) {
	case "cat":
		return s.cat(args)
	case "grep":
		return s.grep(args)
	case "find":
		return s.find(args)
	case "du":
		return s.du(args)
	case "tee":
		return s.tee(args, stdin)
	case "cp", "mv", "rm":
		return s.change(path.Base(argv[0]), args)
	case "hostname":
		return SimOutput{Stdout: []byte(s.Hostname + "\n")}
	case "readlink":
		return s.readlink(args)
	case "stat":
		return s.stat(args)
	}
	return SimOutput{Code: 127, Stderr: []byte("sh: " + argv[0] + ": command not found\n")}
}

// stat answers stat -c with a format of %u, %U, %a, %F and %n, for each
// path the line the format makes, as stat prints them: about the path
// itself, a link rather than what it leads to.
func (s *SimSource) stat(args []string) SimOutput {
	var out SimOutput
	format := ""
	i := 0
	for ; i < len(args) && args[i] != "--"; i++ {
		switch a := args[i]; {
		case a == "-c" && i+1 < len(args):
			i++
			format = args[i]
		case strings.HasPrefix(a, "--format="):
			format = strings.TrimPrefix(a, "--format=")
		default:
			return SimOutput{Code: 1, Stderr: []byte("stat: unexpected argument " + a + "\n")}
		}
	}
	if i < len(args) {
		i++
	}
	if format == "" {
		return SimOutput{Code: 1, Stderr: []byte("stat: the simulation answers stat -c alone\n")}
	}
	for _, p := range args[i:] {
		full := "/"
		if c := path.Clean("/" + p); c != "/" {
			full = path.Join(s.resolve(path.Dir(c)), path.Base(c))
		}
		owner, typ, mode := s.owner(full), "directory", int64(0)
		switch _, link := s.Links[full]; {
		case link:
			typ, mode = "symbolic link", 0o777
		case s.isDir(full):
			mode = s.mode(full, true)
		case s.exists(full):
			typ, mode = "regular file", s.mode(full, false)
		default:
			out.Stderr = append(out.Stderr, "stat: cannot statx '"+p+"': No such file or directory\n"...)
			out.Code = 1
			continue
		}
		line := strings.NewReplacer("%u", strconv.Itoa(s.uid(owner)), "%U", owner, "%a", strconv.FormatInt(mode, 8), "%F", typ, "%n", p).Replace(format)
		out.Stdout = append(out.Stdout, line+"\n"...)
	}
	return out
}

// readlink prints where paths lead, as readlink -m does, each ended with
// a NUL with -z.
func (s *SimSource) readlink(args []string) SimOutput {
	end := "\n"
	var out SimOutput
	paths := false
	for _, a := range args {
		switch {
		case paths:
			out.Stdout = append(out.Stdout, s.resolve(a)+end...)
		case a == "--":
			paths = true
		case a == "-z":
			end = "\x00"
		case a == "-m" || a == "-f":
		default:
			return SimOutput{Code: 1, Stderr: []byte("readlink: invalid option -- '" + a + "'\n")}
		}
	}
	return out
}

func (s *SimSource) cat(args []string) SimOutput {
	var out SimOutput
	for _, p := range args {
		if p == "--" {
			continue
		}
		data, err := s.readFile(p)
		if err != nil {
			out.Stderr = append(out.Stderr, "cat: "+p+": No such file or directory\n"...)
			out.Code = 1
			continue
		}
		out.Stdout = append(out.Stdout, data...)
	}
	return out
}

// grep answers grep -aH "" -- files, which is how files are read in
// batches, and grep -r with --include and --exclude-dir, which reads the
// files below directories by their names without following a link below
// them.
func (s *SimSource) grep(args []string) SimOutput {
	var out SimOutput
	i := slices.Index(args, "--")
	if i < 0 {
		return SimOutput{Code: 2, Stderr: []byte("grep: unexpected arguments\n")}
	}
	files := args[i+1:]
	var include, excludeDir []string
	recursive := false
	for _, a := range args[:i] {
		switch {
		case strings.HasPrefix(a, "--include="):
			include = append(include, strings.TrimPrefix(a, "--include="))
		case strings.HasPrefix(a, "--exclude-dir="):
			excludeDir = append(excludeDir, strings.TrimPrefix(a, "--exclude-dir="))
		case a == "-r" || a == "--recursive":
			recursive = true
		}
	}
	if recursive {
		files = s.grepTree(files, include, excludeDir)
	}
	printed := false
	for _, p := range files {
		data, err := s.readFile(p)
		if err != nil {
			out.Stderr = append(out.Stderr, "grep: "+p+": No such file or directory\n"...)
			out.Code = 2
			continue
		}
		for len(data) > 0 {
			line, rest, _ := bytes.Cut(data, []byte{'\n'})
			data = rest
			out.Stdout = append(out.Stdout, p+":"...)
			out.Stdout = append(out.Stdout, line...)
			out.Stdout = append(out.Stdout, '\n')
			printed = true
		}
	}
	if out.Code == 0 && !printed {
		out.Code = 1
	}
	return out
}

// grepTree is what grep -r reads below dirs: the files whose names match
// one of include, or all with none, in no directory below whose name
// matches one of exclude. It opens nothing below a directory through a
// link, so a path Links has, which a file listed before may have been
// swapped for, is left out.
func (s *SimSource) grepTree(dirs, include, exclude []string) []string {
	matches := func(globs []string, name string) bool {
		return slices.ContainsFunc(globs, func(g string) bool { ok, _ := path.Match(g, name); return ok })
	}
	var out []string
	for _, dir := range dirs {
		_ = s.walk(dir, func(p string, d fs.DirEntry, depth int) error {
			_, link := s.Links[p]
			switch {
			case depth > 0 && link && d.IsDir():
				return fs.SkipDir
			case depth > 0 && link:
			case d.IsDir() && depth > 0 && matches(exclude, d.Name()):
				return fs.SkipDir
			case !d.IsDir() && (len(include) == 0 || matches(include, d.Name())):
				out = append(out, p)
			}
			return nil
		})
	}
	return out
}

func (s *SimSource) tee(args []string, stdin []byte) SimOutput {
	i := slices.Index(args, "--")
	if i < 0 || i+1 >= len(args) {
		return SimOutput{Code: 1, Stderr: []byte("tee: missing file\n")}
	}
	s.put(args[i+1], slices.Clone(stdin))
	return SimOutput{Stdout: stdin}
}

// put writes a file of the source.
func (s *SimSource) put(p string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.written == nil {
		s.written = map[string][]byte{}
	}
	s.written[p] = data
	delete(s.removed, p)
}

// remove removes a file of the source.
func (s *SimSource) remove(p string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.removed == nil {
		s.removed = map[string]bool{}
	}
	delete(s.written, p)
	s.removed[p] = true
}

// change answers cp -p, mv -f and rm -f of files, each with -- before the
// paths, as a zone is replaced.
func (s *SimSource) change(prog string, args []string) SimOutput {
	i := slices.Index(args, "--")
	if i < 0 {
		return SimOutput{Code: 1, Stderr: []byte(prog + ": unexpected arguments\n")}
	}
	paths := args[i+1:]
	switch {
	case prog == "rm" && len(paths) == 1:
		s.remove(paths[0])
		return SimOutput{}
	case (prog == "cp" || prog == "mv") && len(paths) == 2:
		data, err := s.readFile(paths[0])
		if err != nil {
			return SimOutput{Code: 1, Stderr: []byte(prog + ": cannot stat '" + paths[0] + "': No such file or directory\n")}
		}
		s.put(paths[1], slices.Clone(data))
		if prog == "mv" {
			s.remove(paths[0])
		}
		return SimOutput{}
	}
	return SimOutput{Code: 1, Stderr: []byte(prog + ": unexpected arguments\n")}
}

// walk visits what is below dir among the source's files, with each
// entry's depth below it.
func (s *SimSource) walk(dir string, fn func(p string, d fs.DirEntry, depth int) error) error {
	root := strings.TrimPrefix(path.Clean(dir), "/")
	if root == "" {
		root = "."
	}
	if s.Files == nil {
		return fs.ErrNotExist
	}
	if _, err := fs.Stat(s.Files, root); err != nil {
		return err
	}
	return fs.WalkDir(s.Files, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p, root), "/")
		depth := 0
		if rel != "" {
			depth = strings.Count(rel, "/") + 1
		}
		return fn("/"+strings.TrimPrefix(p, "./"), d, depth)
	})
}

// find answers find as the importers and Readers use it: start
// directories, then an expression of -type, -name, -size -Nk, -uid, -gid
// and -perm -MODE tests, joined by -a, -o, ! and parentheses, with
// -mindepth and -maxdepth, and the -print, -print0, -printf and -prune
// actions; -print when the expression has none. It starts where a
// directory given leads, and lists the links in a directory it reads,
// which it doesn't go into.
func (s *SimSource) find(args []string) SimOutput {
	var dirs []string
	i := 0
	for ; i < len(args) && !strings.HasPrefix(args[i], "-") && args[i] != "(" && args[i] != "!"; i++ {
		dirs = append(dirs, args[i])
	}
	f := &simFind{s: s, args: args[i:], maxDepth: 1 << 30}
	expr, err := f.or()
	if err == nil && f.pos < len(f.args) {
		err = fmt.Errorf("unexpected %s", f.args[f.pos])
	}
	if err != nil {
		return SimOutput{Code: 1, Stderr: []byte("find: " + err.Error() + "\n")}
	}
	if !f.acts {
		inner := expr
		expr = func(e simEntry) bool {
			if inner(e) {
				f.out = append(f.out, e.path+"\n"...)
			}
			return true
		}
	}
	var out SimOutput
	for _, dir := range dirs {
		// What find prints is below the directory as given, wherever it
		// leads.
		start := s.from(dir, strings.HasSuffix(dir, "/"))
		shown := func(p string) string {
			return path.Join("/"+dir, strings.TrimPrefix(strings.TrimPrefix(p, start), "/"))
		}
		err := s.walk(start, func(p string, d fs.DirEntry, depth int) error {
			if depth > f.maxDepth {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			f.prune = false
			if depth >= f.minDepth {
				expr(simEntry{path: shown(p), real: p, d: d, start: dir})
			}
			if f.prune && d.IsDir() {
				return fs.SkipDir
			}
			// find reads a directory it goes into, which it doesn't below
			// -maxdepth.
			if d.IsDir() && depth < f.maxDepth && slices.Contains(s.Failing, p) {
				out.Stderr = append(out.Stderr, "find: '"+p+"': Input/output error\n"...)
				out.Code = 1
				return fs.SkipDir
			}
			if d.IsDir() && depth < f.maxDepth && depth+1 >= f.minDepth {
				for _, l := range s.linksIn(p) {
					link := path.Join(p, l.name)
					expr(simEntry{path: shown(link), real: link, d: l, start: dir})
				}
			}
			return nil
		})
		if err != nil {
			out.Stderr = append(out.Stderr, "find: '"+dir+"': No such file or directory\n"...)
			out.Code = 1
		}
	}
	out.Stdout = f.out
	return out
}

// simEntry is what find looks at: a path of the source as find prints
// it, below the starting point it was found under, and where that is
// among the source's files, and its entry.
type simEntry struct {
	path, real string
	d          fs.DirEntry
	start      string
}

// simFind parses and runs one find expression.
type simFind struct {
	s                  *SimSource
	args               []string
	pos                int
	minDepth, maxDepth int
	// acts says the expression has an action of its own; prune that the
	// entry looked at last is pruned.
	acts, prune bool
	out         []byte
}

type simTest func(simEntry) bool

func (f *simFind) or() (simTest, error) {
	left, err := f.and()
	for err == nil && f.pos < len(f.args) && f.args[f.pos] == "-o" {
		f.pos++
		var right simTest
		if right, err = f.and(); err == nil {
			l := left
			left = func(e simEntry) bool { return l(e) || right(e) }
		}
	}
	return left, err
}

func (f *simFind) and() (simTest, error) {
	left, err := f.unary()
	for err == nil && f.pos < len(f.args) && f.args[f.pos] != "-o" && f.args[f.pos] != ")" {
		if f.args[f.pos] == "-a" {
			f.pos++
		}
		var right simTest
		if right, err = f.unary(); err == nil {
			l := left
			left = func(e simEntry) bool { return l(e) && right(e) }
		}
	}
	return left, err
}

func (f *simFind) unary() (simTest, error) {
	if f.pos >= len(f.args) {
		return nil, errors.New("expected an expression")
	}
	switch f.args[f.pos] {
	case "!":
		f.pos++
		t, err := f.unary()
		if err != nil {
			return nil, err
		}
		return func(e simEntry) bool { return !t(e) }, nil
	case "(":
		f.pos++
		t, err := f.or()
		if err != nil {
			return nil, err
		}
		if f.pos >= len(f.args) || f.args[f.pos] != ")" {
			return nil, errors.New("expected )")
		}
		f.pos++
		return t, nil
	}
	return f.primary()
}

func (f *simFind) primary() (simTest, error) {
	op := f.args[f.pos]
	f.pos++
	arg := func() (string, error) {
		if f.pos >= len(f.args) {
			return "", fmt.Errorf("missing argument to %s", op)
		}
		f.pos++
		return f.args[f.pos-1], nil
	}
	always := func(simEntry) bool { return true }
	switch op {
	case "-print", "-print0":
		f.acts = true
		sep := "\n"
		if op == "-print0" {
			sep = "\x00"
		}
		return func(e simEntry) bool { f.out = append(f.out, e.path+sep...); return true }, nil
	case "-prune":
		return func(simEntry) bool { f.prune = true; return true }, nil
	}
	v, err := arg()
	if err != nil {
		return nil, err
	}
	switch op {
	case "-mindepth", "-maxdepth":
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil, err
		}
		if op == "-mindepth" {
			f.minDepth = n
		} else {
			f.maxDepth = n
		}
		return always, nil
	case "-type":
		return func(e simEntry) bool { return typeOf(e.d) == v }, nil
	case "-name":
		return func(e simEntry) bool { ok, _ := path.Match(v, path.Base(e.path)); return ok }, nil
	case "-size":
		n, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(v, "-"), "k"), 10, 64)
		if err != nil {
			return nil, err
		}
		return func(e simEntry) bool {
			info, err := e.d.Info()
			return e.d.IsDir() || err == nil && info.Size() < n<<10
		}, nil
	case "-uid", "-gid":
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil, err
		}
		// A user's group is their own, with the number of the user.
		return func(e simEntry) bool { return f.s.uid(f.s.owner(e.real)) == n }, nil
	case "-perm":
		bits, err := strconv.ParseInt(strings.TrimPrefix(v, "-"), 8, 32)
		if err != nil || !strings.HasPrefix(v, "-") {
			return nil, fmt.Errorf("the simulation answers -perm -MODE alone")
		}
		return func(e simEntry) bool { return f.s.modeOf(e)&bits == bits }, nil
	case "-printf":
		f.acts = true
		return func(e simEntry) bool { f.out = append(f.out, f.printf(v, e)...); return true }, nil
	}
	return nil, fmt.Errorf("unknown predicate %s", op)
}

// modeOf is an entry's permissions: a link's are all of them.
func (s *SimSource) modeOf(e simEntry) int64 {
	if typeOf(e.d) == "l" {
		return 0o777
	}
	return s.mode(e.real, e.d.IsDir())
}

// printf writes an entry as find's -printf does, with %p, %P, %u, %U, %g,
// %G, %m, %s, %y and %Y, and the escapes \n, \t and \0.
func (f *simFind) printf(format string, e simEntry) string {
	owner := f.s.owner(e.real)
	id := strconv.Itoa(f.s.uid(owner))
	var b strings.Builder
	for i := 0; i < len(format); i++ {
		c := format[i]
		if (c != '%' && c != '\\') || i+1 == len(format) {
			b.WriteByte(c)
			continue
		}
		i++
		switch format[i-1 : i+1] {
		case "%p":
			b.WriteString(e.path)
		case "%P":
			// The path below the starting point, which is itself empty.
			b.WriteString(strings.TrimPrefix(strings.TrimPrefix(e.path, path.Clean("/"+e.start)), "/"))
		case "%u", "%g":
			b.WriteString(owner)
		case "%U", "%G":
			b.WriteString(id)
		case "%m":
			b.WriteString(strconv.FormatInt(f.s.modeOf(e), 8))
		case "%s":
			var size int64
			if info, err := e.d.Info(); err == nil && !e.d.IsDir() {
				size = info.Size()
			}
			b.WriteString(strconv.FormatInt(size, 10))
		case "%y":
			b.WriteString(typeOf(e.d))
		case "%Y":
			// What a link leads to, N when it leads nowhere.
			switch to := f.s.resolve(e.real); {
			case typeOf(e.d) != "l":
				b.WriteString(typeOf(e.d))
			case f.s.isDir(to):
				b.WriteString("d")
			case f.s.exists(to):
				b.WriteString("f")
			default:
				b.WriteString("N")
			}
		case "\\n":
			b.WriteByte('\n')
		case "\\t":
			b.WriteByte('\t')
		case "\\0":
			b.WriteByte(0)
		default:
			b.WriteString(format[i-1 : i+1])
		}
	}
	return b.String()
}

// du answers du -sb: the bytes of the files below each path, through the
// links on its way, and through a path that is a link itself only with
// -D, -H or -L, without which it is the link's own few bytes.
func (s *SimSource) du(args []string) SimOutput {
	var out SimOutput
	follow := false
	for _, a := range args {
		short := strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--")
		if short && strings.ContainsAny(a, "DHL") || a == "--dereference-args" || a == "--dereference" {
			follow = true
		}
	}
	for _, p := range args {
		if strings.HasPrefix(p, "-") {
			continue
		}
		start := s.from(p, follow)
		if target, link := s.Links[start]; link && !s.listed(start) {
			out.Stdout = append(out.Stdout, strconv.Itoa(len(target))+"\t"+p+"\n"...)
			continue
		}
		var total int64
		err := s.walk(start, func(q string, d fs.DirEntry, _ int) error {
			if d.IsDir() && slices.Contains(s.Failing, q) {
				out.Stderr = append(out.Stderr, "du: cannot read directory '"+q+"': Input/output error\n"...)
				out.Code = 1
				return fs.SkipDir
			}
			if !d.IsDir() {
				if info, err := d.Info(); err == nil {
					total += info.Size()
				}
			}
			return nil
		})
		if err != nil {
			out.Stderr = append(out.Stderr, "du: cannot access '"+p+"': No such file or directory\n"...)
			out.Code = 1
			continue
		}
		out.Stdout = append(out.Stdout, strconv.FormatInt(total, 10)+"\t"+p+"\n"...)
	}
	return out
}

// simRsync copies from a simulated source into the machine, as rsync over
// ssh would, and prints its statistics. With --out-format, it prints a
// line of rsyncItems before each file it writes and each directory it
// makes, on the output the agent reads as it is written, and stops when
// the agent stops reading it, as rsync stops when it is killed.
func simRsync(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	var rsh, as string
	var excludes []string
	var items strings.Builder
	var emit func(item string, size int64) error
	i := 0
	for ; i < len(cmd.Args) && cmd.Args[i] != "--"; i++ {
		a := cmd.Args[i]
		switch {
		case strings.HasPrefix(a, "--out-format="):
			if f := strings.TrimPrefix(a, "--out-format="); f != rsyncItems {
				return fail(1, "rsync: unexpected output format %q", f), nil
			}
			emit = func(item string, size int64) error {
				line := item + " " + strconv.FormatInt(size, 10) + "\n"
				if cmd.Stdout == nil {
					items.WriteString(line)
					return nil
				}
				_, err := io.WriteString(cmd.Stdout, line)
				return err
			}
		case strings.HasPrefix(a, "--rsh="):
			rsh = strings.TrimPrefix(a, "--rsh=")
		case strings.HasPrefix(a, "--exclude="):
			excludes = append(excludes, strings.TrimPrefix(a, "--exclude="))
		case strings.HasPrefix(a, "--rsync-path="):
			w := strings.Fields(strings.TrimPrefix(a, "--rsync-path="))
			if len(w) != 5 || w[0] != programRunuser || w[1] != "-u" || w[3] != "--" || w[4] != "rsync" {
				return fail(1, "rsync: unexpected remote rsync %q", a), nil
			}
			as = w[2]
		}
	}
	if i+2 >= len(cmd.Args) {
		return fail(1, "rsync: unexpected arguments"), nil
	}
	remote, dest := cmd.Args[i+1], cmd.Args[i+2]
	userHost, src, ok := strings.Cut(remote, ":")
	if !ok {
		return fail(1, "rsync: the source isn't remote"), nil
	}
	words := strings.Fields(rsh)
	password := ""
	if len(words) > 2 && words[0] == programSSHPass && words[1] == "-f" {
		pw, err := m.Backend().Files.ReadFile(ctx, words[2], 4096)
		if err != nil {
			return fail(unreachable, "sshpass: Failed to open password file"), nil
		}
		password, _, _ = strings.Cut(string(pw), "\n")
		words = words[3:]
	}
	if len(words) == 0 || words[0] != programSSH {
		return fail(1, "rsync: unexpected remote shell"), nil
	}
	c, err := parseSSH(append(words[1:], "--", userHost))
	if err != nil {
		return fail(unreachable, "ssh: %v", err), nil
	}
	source, out, ok := connect(ctx, m, c, password)
	if !ok {
		return out, nil
	}
	if as != "" && c.user != "root" {
		return fail(12, "runuser: may not be used by non-root users"), nil
	}
	// What the user rsync reads as can't read stays behind, as on a real
	// server: a file asked for alone fails the copy.
	if !strings.HasSuffix(src, "/") && !source.readable(as, src) {
		return fail(23, "rsync: [sender] send_files failed to open \"%s\": Permission denied (13)", src), nil
	}
	if emit == nil {
		emit = func(string, int64) error { return nil }
	}
	stats, denied, err := source.copyTo(ctx, m.Backend().Files, as, src, dest, excludes, emit)
	var stopped *stoppedError
	if errors.As(err, &stopped) {
		return system.Output{}, stopped.err
	}
	if err != nil {
		return fail(23, "rsync: %v", err), nil
	}
	var b strings.Builder
	b.WriteString(items.String())
	fmt.Fprintf(&b, "\nNumber of files: %d (reg: %d, dir: %d)\n", stats.Files, stats.Files-stats.dirs, stats.dirs)
	fmt.Fprintf(&b, "Number of regular files transferred: %d\n", stats.Transferred)
	fmt.Fprintf(&b, "Total file size: %d bytes\n", stats.Bytes)
	fmt.Fprintf(&b, "Total transferred file size: %d bytes\n", stats.Sent)
	res := system.Output{Stdout: []byte(b.String())}
	if len(denied) > 0 {
		res.ExitCode = 23
		for _, d := range denied {
			res.Stderr = append(res.Stderr, d+"\n"...)
		}
		res.Stderr = append(res.Stderr, "rsync error: some files/attrs were not transferred (see previous errors) (code 23)\n"...)
	}
	return res, nil
}

type copyStats struct {
	PullStats
	dirs int64
}

// stoppedError is a simulated copy whose output was no longer read, which
// kills rsync.
type stoppedError struct{ err error }

func (e *stoppedError) Error() string { return "stopped: " + e.err.Error() }

func excluded(rel string, patterns []string) bool {
	for _, p := range patterns {
		p = strings.TrimSuffix(strings.TrimPrefix(p, "/"), "/")
		if ok, _ := path.Match(p, rel); ok {
			return true
		}
		if ok, _ := path.Match(p, path.Base(rel)); ok {
			return true
		}
	}
	return false
}

// copyTo mirrors src, a directory's contents when it ends with a slash,
// into dest on the machine, owned by User, read on the source as as: what
// that user can't read stays behind, and denied says what rsync would
// have said of each. emit is told of each file before it is written and
// each directory made, and stops the copy when it fails.
func (s *SimSource) copyTo(ctx context.Context, files system.Files, as, src, dest string, excludes []string, emit func(item string, size int64) error) (st copyStats, denied []string, err error) {
	announce := func(item string, size int64) error {
		if err := emit(item, size); err != nil {
			return &stoppedError{err}
		}
		return nil
	}
	owner := system.Owner{User: User}
	directory := strings.HasSuffix(src, "/")
	given := strings.TrimSuffix(src, "/")
	src, dest = s.resolve(src), path.Clean(dest)
	if directory && !s.readable(as, src) {
		return st, []string{"rsync: [sender] opendir \"" + given + "/.\" failed: Permission denied (13)"}, nil
	}
	if !directory {
		data, err := s.readFile(src)
		if err != nil {
			return st, nil, fmt.Errorf("link_stat %q failed: No such file or directory", src)
		}
		st.Files, st.Bytes = 1, int64(len(data))
		old, err := files.ReadFile(ctx, dest, int64(len(data))+1)
		if err != nil || !bytes.Equal(old, data) {
			item := ">f.st......"
			if err != nil {
				item = ">f+++++++++"
			}
			if err := announce(item, int64(len(data))); err != nil {
				return st, nil, err
			}
			if err := files.WriteFile(ctx, dest, data, 0o600, owner); err != nil {
				return st, nil, err
			}
			st.Transferred, st.Sent = 1, int64(len(data))
		}
		return st, nil, nil
	}
	// rsync runs as User, which writes in no directory of the copy that
	// another owns, such as one given the owners it has on the source.
	writable := func(dir string) error {
		if dir != dest && !strings.HasPrefix(dir, dest+"/") {
			return nil
		}
		if info, err := files.Stat(ctx, dir); err == nil && info.Owner != User {
			return fmt.Errorf("[receiver] mkstemp \"%s/.tmp\" failed: Permission denied (13)", dir)
		}
		return nil
	}
	ensureDir := func(p string) error {
		if info, err := files.Stat(ctx, p); err == nil && info.IsDir() {
			return nil
		}
		if err := writable(path.Dir(p)); err != nil {
			return err
		}
		if err := announce("cd+++++++++", 4096); err != nil {
			return err
		}
		return files.Mkdir(ctx, p, 0o755, owner)
	}
	if err := ensureDir(dest); err != nil {
		return st, nil, err
	}
	keep := map[string]bool{}
	err = s.walk(src, func(p string, d fs.DirEntry, depth int) error {
		if depth == 0 {
			return nil
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p, src), "/")
		if excluded(rel, excludes) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !s.readable(as, p) {
			if d.IsDir() {
				denied = append(denied, "rsync: [sender] opendir \""+given+"/"+rel+"\" failed: Permission denied (13)")
				return fs.SkipDir
			}
			denied = append(denied, "rsync: [sender] send_files failed to open \""+given+"/"+rel+"\": Permission denied (13)")
			return nil
		}
		target := dest + "/" + rel
		keep[target] = true
		st.Files++
		if d.IsDir() {
			st.dirs++
			return ensureDir(target)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := s.readFile(p)
		if err != nil {
			return err
		}
		st.Bytes += int64(len(data))
		old, err := files.ReadFile(ctx, target, int64(len(data))+1)
		if err == nil && bytes.Equal(old, data) {
			return nil
		}
		item := ">f.st......"
		if err != nil {
			item = ">f+++++++++"
		}
		if err := writable(path.Dir(target)); err != nil {
			return err
		}
		if err := announce(item, int64(len(data))); err != nil {
			return err
		}
		st.Transferred++
		st.Sent += int64(len(data))
		return files.WriteFile(ctx, target, data, info.Mode().Perm()&0o777, owner)
	})
	if err != nil {
		return st, nil, err
	}
	// rsync deletes nothing after a file it couldn't read.
	if len(denied) > 0 {
		return st, denied, nil
	}
	// What the source no longer has goes, as --delete does.
	var prune func(dir string) error
	prune = func(dir string) error {
		entries, err := files.ReadDir(ctx, dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			rel := strings.TrimPrefix(strings.TrimPrefix(e.Path, dest), "/")
			if !keep[e.Path] && !excluded(rel, excludes) {
				if err := writable(dir); err != nil {
					return err
				}
				if err := files.RemoveAll(ctx, e.Path); err != nil {
					return err
				}
				continue
			}
			if e.IsDir() && !e.IsSymlink() {
				if err := prune(e.Path); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return st, nil, prune(dest)
}

// unquoteMbsync reads a value mbsyncQuote wrote.
func unquoteMbsync(v string) string {
	v = strings.TrimSpace(v)
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return v
	}
	var b strings.Builder
	for i := 1; i < len(v)-1; i++ {
		if v[i] == '\\' && i+1 < len(v)-1 {
			i++
		}
		b.WriteByte(v[i])
	}
	return b.String()
}

// simOpenSSL answers openssl s_client as certArgs runs it: it prints the
// certificate a simulated source's IMAP server shows, once the name it is
// asked for is one the certificate is good for.
func simOpenSSL(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
	args := cmd.Args
	value := func(flag string) string {
		if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	if out, ok := simServerCertificate(args); ok {
		return out, nil
	}
	if len(args) == 0 || args[0] != "s_client" || !slices.Contains(args, "-verify_return_error") {
		return fail(1, "openssl: unexpected arguments"), nil
	}
	host, _, err := net.SplitHostPort(value("-connect"))
	if err != nil {
		return fail(1, "s_client: -connect: %v", err), nil
	}
	src, ok := simSource(host)
	if !ok || len(src.Certificate) == 0 {
		return fail(1, "connect:errno=113"), nil
	}
	name := value("-verify_hostname")
	if name == "" || value("-servername") != name {
		return fail(1, "openssl: unexpected arguments"), nil
	}
	if !slices.Contains(src.TLSNames, name) {
		return fail(1, "verify error:num=62:hostname mismatch"), nil
	}
	var b strings.Builder
	b.WriteString("CONNECTED(00000003)\n---\nServer certificate\n")
	b.Write(src.Certificate)
	b.WriteString("---\nVerify return code: 0 (ok)\n---\n")
	return system.Output{Stdout: []byte(b.String()), Stderr: []byte("DONE\n")}, nil
}

// simMbsync copies a simulated source's mailbox into a Maildir, bringing
// only messages the Maildir doesn't have. It refuses what isync refuses
// of the configurations the panel writes, and checks the server's
// certificate as mbsync does: one in CertificateFile is taken as it is,
// and the system's authorities vouch for the host connected to.
func simMbsync(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	i := slices.Index(cmd.Args, "--config")
	if i < 0 || i+1 >= len(cmd.Args) {
		return fail(1, "mbsync: no configuration"), nil
	}
	files := m.Backend().Files
	raw, err := files.ReadFile(ctx, cmd.Args[i+1], 1<<20)
	if err != nil {
		return fail(1, "mbsync: can't read the configuration"), nil
	}
	conf := map[string]string{}
	for line := range strings.SplitSeq(string(raw), "\n") {
		k, v, ok := strings.Cut(line, " ")
		if ok {
			if _, seen := conf[k]; !seen {
				conf[k] = unquoteMbsync(v)
			}
		}
	}
	if _, ok := conf["Path"]; ok && conf["SubFolders"] == "Maildir++" {
		return fail(1, "Maildir error: store 'near': Setting Path is incompatible with 'SubFolders Maildir++'"), nil
	}
	if conf["Inbox"] == "" {
		return fail(1, "Maildir error: store 'near' has neither Path nor Inbox"), nil
	}
	host := conf["Host"]
	if _, err := netip.ParseAddr(host); err != nil {
		return fail(1, "IMAP error: Cannot resolve server '%s'", host), nil
	}
	src, ok := simSource(host)
	if !ok {
		return fail(1, "Error: cannot connect to %s", host), nil
	}
	if !simTrusts(ctx, files, src, host, conf) {
		return fail(1, "Error: cannot connect to %s: certificate verify failed", host), nil
	}
	mb, ok := src.Mail[conf["User"]]
	if !ok || mb.Password != conf["Pass"] {
		return fail(1, "IMAP error: LOGIN failed"), nil
	}
	dest := path.Clean(conf["Inbox"])
	owner := system.Owner{User: User}
	// Create Near makes the inbox and the directories above it.
	var parts []string
	for d := dest; d != "/" && d != "."; d = path.Dir(d) {
		parts = append(parts, d)
	}
	for _, d := range slices.Backward(parts) {
		if info, err := files.Stat(ctx, d); err == nil && info.IsDir() {
			continue
		}
		if err := files.Mkdir(ctx, d, 0o700, owner); err != nil {
			return fail(1, "Maildir error: cannot create %s: %v", d, err), nil
		}
	}
	err = src.walk(mb.Maildir, func(p string, d fs.DirEntry, depth int) error {
		rel := strings.TrimPrefix(strings.TrimPrefix(p, path.Clean(mb.Maildir)), "/")
		if rel == "" {
			return nil
		}
		target := dest + "/" + rel
		if d.IsDir() {
			if info, err := files.Stat(ctx, target); err == nil && info.IsDir() {
				return nil
			}
			return files.Mkdir(ctx, target, 0o700, owner)
		}
		if _, err := files.Stat(ctx, target); err == nil {
			return nil
		}
		data, err := src.readFile(p)
		if err != nil {
			return err
		}
		return files.WriteFile(ctx, target, data, 0o600, owner)
	})
	if err != nil {
		return fail(1, "mbsync: %v", err), nil
	}
	return system.Output{}, nil
}

// simTrusts reports whether mbsync with conf takes the certificate src
// shows when it connects to host.
func simTrusts(ctx context.Context, files system.Files, src *SimSource, host string, conf map[string]string) bool {
	shown, _ := pem.Decode(src.Certificate)
	if shown == nil {
		return false
	}
	if file := conf["CertificateFile"]; file != "" {
		data, err := files.ReadFile(ctx, file, 1<<20)
		if err != nil {
			return false
		}
		for len(data) > 0 {
			block, rest := pem.Decode(data)
			if block == nil {
				break
			}
			if bytes.Equal(block.Bytes, shown.Bytes) {
				return true
			}
			data = rest
		}
	}
	return conf["SystemCertificates"] != "no" && slices.Contains(src.TLSNames, host)
}
