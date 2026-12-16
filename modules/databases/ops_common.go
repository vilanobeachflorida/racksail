package databases

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func init() {
	// Servers keep everything under Racksail's own roots. createcluster.d,
	// where PostgreSQL's packages read whether and where to make a cluster
	// of their own as root, is no write root: only
	// EnsurePostgresRepository and RemoveClusterConfig change it, and only
	// Racksail's own file there.
	//
	// The vendor keys releases are checked with, and the releases
	// themselves, whose clients root runs: only the module's own
	// operations put anything there, and only they change a key.
	agent.GuardFiles(keyDir)
	for _, r := range releases {
		agent.Guard(modules.RuntimeDir(r.Upstream, ""))
	}
	// The packages start servers of their own when they're installed,
	// which Racksail stops: every server is one of its units.
	agent.AllowUnit("mariadb.service")
	agent.AllowUnit("memcached.service")
	agent.AllowUnit("valkey-server.service")
	agent.AllowUnit("postgresql.service")
	agent.AllowUnit("postgresql@*.service")
}

// sqlTimeout bounds a statement the agent runs; dumps and loads get
// longer.
const (
	sqlTimeout  = 5 * time.Minute
	bulkTimeout = 6 * time.Hour
)

// socketArgs are how a MySQL-family client reaches a server, over its
// socket, as one of its users. MariaDB's clients insist on TLS, which a
// server has no certificate for before version 11.4, and which a socket has
// no use for.
func socketArgs(s ServerRef, user string) []string {
	args := []string{"--no-defaults", "--protocol=socket", "--socket=" + s.Socket(), "--user=" + user}
	if s.Engine == engineMariaDB {
		args = append(args, "--skip-ssl")
	}
	return args
}

// scriptArgs are how a MySQL-family client runs a script on a server: never
// sending a file of this machine's when the server asks for one, and never
// repeating a statement that fails, as MariaDB's client otherwise does,
// since it may hold rows of a database or someone's new password.
func scriptArgs(s ServerRef, user string) []string {
	args := append(socketArgs(s, user), "--batch", "--default-character-set=utf8mb4", "--local-infile=0")
	if s.Engine == engineMariaDB {
		args = append(args, "--skip-print-query-on-error")
	}
	return args
}

// clientCommand is the command that runs SQL on a server as its
// superuser, over its socket. Scripts come on standard input, never as
// arguments, so passwords don't show in the process list. A dedicated
// server's socket is in a directory its account owns, which could put a
// listener of its own there, so clients never send a local file when asked
// for one and never wait for a password.
func clientCommand(s ServerRef, database string, stdin []byte) system.Command {
	bin := binariesOf(s.Engine, s.Version)
	if s.engine().mysqlFamily() {
		args := append(scriptArgs(s, "root"), "--raw", "--skip-column-names")
		if database != "" {
			args = append(args, "--database="+database)
		}
		return system.Command{Path: bin.Client, Args: args, Stdin: stdin, Timeout: sqlTimeout, Env: bin.env()}
	}
	if database == "" {
		database = "postgres"
	}
	return system.Command{
		Path: bin.Client,
		Args: []string{"--no-psqlrc", "--no-align", "--tuples-only", "--quiet", "--field-separator=\t",
			"--set=ON_ERROR_STOP=1", "--no-password", "--host=" + s.Socket(), "--port=" + strconv.Itoa(s.postgresPort()),
			"--username=" + s.Superuser(), "--dbname=" + database},
		Stdin: stdin, Timeout: sqlTimeout,
	}
}

// runSQL runs a script on a server and returns what it printed.
func runSQL(ctx context.Context, env *agent.Env, s ServerRef, database, script string) (string, error) {
	out, err := env.System.Exec.Run(ctx, clientCommand(s, database, []byte(script)))
	if err != nil {
		return "", sqlError(s, err)
	}
	return string(out.Stdout), nil
}

// clientError finds where a client says what ended it, such as ERROR 1146
// (42S02) at line 2: or psql's ERROR: and FATAL:, the last time it does.
var clientError = lazyregexp.New(`(?s)^.*(?:^|\n)((?:psql:[^\n]*? )?(?:ERROR|FATAL|PANIC)\b[^:\n]*: .*)$`)

// sqlError turns a client's failure into what happened on the server: the
// error that ended it, without the warnings and notices before that.
func sqlError(s ServerRef, err error) error {
	var exit *system.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	msg := strings.TrimSpace(exit.Stderr)
	if end := clientError.FindStringSubmatch(msg); end != nil {
		msg = end[1]
	}
	if strings.Contains(msg, "Can't connect") || strings.Contains(msg, "No such file or directory") || strings.Contains(msg, "connection to server") {
		said := *exit
		said.Stderr = msg
		return ErrNotRunning.Wrap(&said, "server", s.Name)
	}
	return fmt.Errorf("%s: %s", engineTitle(s.Engine, s.Version), msg)
}

// running reports whether a server's unit is active.
func running(ctx context.Context, env *agent.Env, s ServerRef) (bool, error) {
	st, err := env.System.Units.Status(ctx, s.Unit())
	if err != nil {
		return false, err
	}
	return st.Active(), nil
}

// waitReady waits until a server that was just started answers.
func waitReady(ctx context.Context, env *agent.Env, s ServerRef) error {
	deadline := time.Now().Add(readyTimeout)
	probe := "SELECT 1;\n"
	for {
		_, err := runSQL(ctx, env, s, "", probe)
		if err == nil {
			return nil
		}
		if !ErrNotRunning.Is(err) || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// reachable reports whether a server's clients can reach it now, for
// check mode, which describes what would change without starting
// anything: a server that isn't running yet has nothing of what the step
// would make.
func reachable(ctx context.Context, env *agent.Env, s ServerRef) (bool, error) {
	up, err := running(ctx, env, s)
	if err != nil || !up {
		return false, err
	}
	if !env.Check {
		return true, waitReady(ctx, env, s)
	}
	return true, nil
}

// ensureDirs makes a directory and the ones above it that are missing,
// below root, owned by root.
func ensureDirs(ctx context.Context, files system.Files, root, dir string, mode fs.FileMode) error {
	if dir == root || !strings.HasPrefix(dir, root+"/") {
		return nil
	}
	if err := ensureDirs(ctx, files, root, path.Dir(dir), 0o755); err != nil {
		return err
	}
	err := files.Mkdir(ctx, dir, mode, system.Owner{})
	if errors.Is(err, system.ErrExists) {
		return nil
	}
	return err
}

// gzipMagic starts every gzip stream.
var gzipMagic = []byte{0x1f, 0x8b}

// openSQL opens an SQL file below root, never following a link, unpacking
// it on the way when it is compressed.
func openSQL(ctx context.Context, env *agent.Env, root, src string) (io.ReadCloser, error) {
	in, err := env.System.Files.Beneath(root).Open(ctx, src)
	if err != nil {
		return nil, err
	}
	br := bufio.NewReader(in)
	if head, _ := br.Peek(2); bytes.Equal(head, gzipMagic) {
		zr, err := gzip.NewReader(br)
		if err != nil {
			in.Close()
			return nil, fmt.Errorf("%s isn't a gzip file it looks like: %w", path.Base(src), err)
		}
		return readCloser{Reader: zr, close: func() error { zr.Close(); return in.Close() }}, nil
	}
	return readCloser{Reader: br, close: in.Close}, nil
}

type readCloser struct {
	io.Reader
	close func() error
}

func (r readCloser) Close() error { return r.close() }

// copyOut compresses a staged dump into place below root, owned by owner,
// never following a link on the way, and returns the written size.
func copyOut(ctx context.Context, env *agent.Env, staged, root, dest string, owner system.Owner) (int64, error) {
	files := env.System.Files.Beneath(root)
	in, err := env.System.Files.Open(ctx, staged)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	pr, pw := io.Pipe()
	go func() {
		zw := gzip.NewWriter(pw)
		_, err := io.Copy(zw, in)
		if cerr := zw.Close(); err == nil {
			err = cerr
		}
		pw.CloseWithError(err)
	}()
	counted := &countingReader{r: pr}
	if err := files.WriteFrom(ctx, dest, counted, 0o640, owner); err != nil {
		pr.CloseWithError(err)
		return 0, err
	}
	return counted.n, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// stamp names a dump by when it was made, in UTC.
func stamp(t time.Time) string { return t.UTC().Format("20060102-150405") }

// accountHome is an account's directory.
func accountHome(slug string) string { return "/srv/racksail/accounts/" + slug }

// cleanRelative checks a path inside an account's directory.
func cleanRelative(p string) (string, error) {
	if p == "" || path.IsAbs(p) || strings.ContainsRune(p, 0) || strings.ContainsRune(p, '\\') {
		return "", fmt.Errorf("use a path inside the account's directory")
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("the path leaves the account's directory")
	}
	return clean, nil
}

// archiveRoots are where archives and backups are made, which dumps may be
// written to and loaded from. Loads there take only files of root's, as the
// agent unpacks and dumps them, and dumps replace nothing else.
var archiveRoots = []string{system.StateDir, "/srv/racksail", system.DataDisksDir}

// keptFromDumps are what no dump goes near: the panel's secrets and its
// database.
var keptFromDumps = []string{system.StateDir + "/secrets", system.StateDir + "/state.db"}

// rootOf returns the archive root a path is in.
func rootOf(p string) (string, bool) {
	if !path.IsAbs(p) || path.Clean(p) != p {
		return "", false
	}
	for _, k := range keptFromDumps {
		if p == k || strings.HasPrefix(p, k) {
			return "", false
		}
	}
	for _, r := range archiveRoots {
		if strings.HasPrefix(p, r+"/") {
			return r, true
		}
	}
	return "", false
}
