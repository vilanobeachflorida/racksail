package remote

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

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
	Links map[string]string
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
	simSources = map[netip.Addr]*SimSource{}
)

// SimulateSource has every simulated machine reach src at addr, until the
// function it returns is called.
func SimulateSource(addr netip.Addr, src *SimSource) func() {
	simMu.Lock()
	defer simMu.Unlock()
	addr = addr.Unmap()
	simSources[addr] = src
	return func() {
		simMu.Lock()
		defer simMu.Unlock()
		if simSources[addr] == src {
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
	defer simMu.RUnlock()
	s, ok := simSources[addr.Unmap()]
	return s, ok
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
	}
	return SimOutput{Code: 127, Stderr: []byte("sh: " + argv[0] + ": command not found\n")}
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

// grep answers grep -aH ” -- files, which is how files are read in
// batches.
func (s *SimSource) grep(args []string) SimOutput {
	var out SimOutput
	i := slices.Index(args, "--")
	if i < 0 {
		return SimOutput{Code: 2, Stderr: []byte("grep: unexpected arguments\n")}
	}
	printed := false
	for _, p := range args[i+1:] {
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

// find answers the forms of find the importers use: start directories,
// then -mindepth, -maxdepth, -type, -name, -size -Nk and -print0.
func (s *SimSource) find(args []string) SimOutput {
	var dirs []string
	i := 0
	for ; i < len(args) && !strings.HasPrefix(args[i], "-"); i++ {
		dirs = append(dirs, args[i])
	}
	minDepth, maxDepth, typ, name, maxSize, sep := 0, 1<<30, "", "", int64(-1), "\n"
	for ; i < len(args); i++ {
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch args[i] {
		case "-mindepth":
			minDepth, _ = strconv.Atoi(next())
		case "-maxdepth":
			maxDepth, _ = strconv.Atoi(next())
		case "-type":
			typ = next()
		case "-name":
			name = next()
		case "-size":
			v := strings.TrimSuffix(strings.TrimPrefix(next(), "-"), "k")
			n, _ := strconv.ParseInt(v, 10, 64)
			maxSize = n << 10
		case "-print0":
			sep = "\x00"
		}
	}
	var out SimOutput
	for _, dir := range dirs {
		err := s.walk(dir, func(p string, d fs.DirEntry, depth int) error {
			if depth > maxDepth {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if depth < minDepth || typ == "f" && d.IsDir() || typ == "d" && !d.IsDir() {
				return nil
			}
			if name != "" {
				if ok, _ := path.Match(name, path.Base(p)); !ok {
					return nil
				}
			}
			if maxSize >= 0 && !d.IsDir() {
				info, err := d.Info()
				if err != nil || info.Size() >= maxSize {
					return nil
				}
			}
			out.Stdout = append(out.Stdout, p+sep...)
			return nil
		})
		if err != nil {
			out.Stderr = append(out.Stderr, "find: '"+dir+"': No such file or directory\n"...)
			out.Code = 1
		}
	}
	return out
}

func (s *SimSource) du(args []string) SimOutput {
	var out SimOutput
	for _, p := range args {
		if strings.HasPrefix(p, "-") {
			continue
		}
		var total int64
		err := s.walk(p, func(_ string, d fs.DirEntry, _ int) error {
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
// ssh would, and prints its statistics.
func simRsync(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	var rsh, as string
	var excludes []string
	i := 0
	for ; i < len(cmd.Args) && cmd.Args[i] != "--"; i++ {
		a := cmd.Args[i]
		switch {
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
	if as != "" {
		if c.user != "root" {
			return fail(12, "runuser: may not be used by non-root users"), nil
		}
		// An account's user reads its own home and nothing that is only
		// root's or another account's.
		if r := source.resolve(src); !strings.HasPrefix(r, "/home/"+as+"/") {
			return fail(23, "rsync: [sender] send_files failed to open %q: Permission denied (13)", src), nil
		}
	}
	stats, err := source.copyTo(ctx, m.Backend().Files, src, dest, excludes)
	if err != nil {
		return fail(23, "rsync: %v", err), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\nNumber of files: %d (reg: %d, dir: %d)\n", stats.Files, stats.Files-stats.dirs, stats.dirs)
	fmt.Fprintf(&b, "Number of regular files transferred: %d\n", stats.Transferred)
	fmt.Fprintf(&b, "Total file size: %d bytes\n", stats.Bytes)
	fmt.Fprintf(&b, "Total transferred file size: %d bytes\n", stats.Sent)
	return system.Output{Stdout: []byte(b.String())}, nil
}

type copyStats struct {
	PullStats
	dirs int64
}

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
// into dest on the machine, owned by User.
func (s *SimSource) copyTo(ctx context.Context, files system.Files, src, dest string, excludes []string) (copyStats, error) {
	var st copyStats
	owner := system.Owner{User: User}
	directory := strings.HasSuffix(src, "/")
	src, dest = s.resolve(src), path.Clean(dest)
	if !directory {
		data, err := s.readFile(src)
		if err != nil {
			return st, fmt.Errorf("link_stat %q failed: No such file or directory", src)
		}
		st.Files, st.Bytes = 1, int64(len(data))
		old, err := files.ReadFile(ctx, dest, int64(len(data))+1)
		if err != nil || !bytes.Equal(old, data) {
			if err := files.WriteFile(ctx, dest, data, 0o600, owner); err != nil {
				return st, err
			}
			st.Transferred, st.Sent = 1, int64(len(data))
		}
		return st, nil
	}
	ensureDir := func(p string) error {
		if info, err := files.Stat(ctx, p); err == nil && info.IsDir() {
			return nil
		}
		return files.Mkdir(ctx, p, 0o755, owner)
	}
	if err := ensureDir(dest); err != nil {
		return st, err
	}
	keep := map[string]bool{}
	err := s.walk(src, func(p string, d fs.DirEntry, depth int) error {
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
		st.Transferred++
		st.Sent += int64(len(data))
		return files.WriteFile(ctx, target, data, info.Mode().Perm()&0o777, owner)
	})
	if err != nil {
		return st, err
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
	return st, prune(dest)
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
