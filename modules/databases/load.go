package databases

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// SQL files come from accounts, archives and the databases' own dumps, so
// whatever they hold must stay inside the database they're loaded into. A
// load never runs as the server's superuser: the client runs as a user
// with no privileges on the machine, signs in as the database's loader,
// which can reach that database alone, and has its own commands turned off
// so a file can't run programs or touch files.

// loaderName is who a load signs in as. On MySQL-family engines it is an
// account of the database's own that stays between loads, unable to sign
// in, because what a load makes runs with its definer's privileges; on
// PostgreSQL it is a role beside the database's that starts as its owner
// and goes once the load is done, as everything it makes belongs to the
// owner. Names starting with racksail and names with two underscores are
// kept from users.
func loaderName(s ServerRef, database string) string {
	if s.engine().mysqlFamily() {
		sum := sha256.Sum256([]byte(database))
		return "racksail_" + hex.EncodeToString(sum[:])[:23]
	}
	return postgresRole(database, roleLoad)
}

// loadOSUser is who the client runs as on the machine: nobody for a shared
// server, and for a dedicated one the account it runs as, the only user
// besides root that can reach its socket.
func loadOSUser(s ServerRef) string {
	if s.Account != "" {
		return s.Account
	}
	return "nobody"
}

// randomToken is a random string of letters and digits, which every
// engine and psql's restricted mode take as they are.
func randomToken() (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// setLoader gives a database's loader a new password and all access to
// the database alone, making it when it is missing.
func setLoader(ctx context.Context, env *agent.Env, s ServerRef, database, password string) error {
	name := loaderName(s, database)
	grants := map[string]string{database: accessAll}
	var script string
	var changed bool
	if s.engine().mysqlFamily() {
		out, err := runSQL(ctx, env, s, "", mysqlUserQuery(s.Engine, name))
		if err != nil {
			return err
		}
		have, err := parseMySQLUser(out)
		if err != nil {
			return err
		}
		script, changed, err = mysqlUserScript(s.Engine, mysqlUserSpec{
			Name: name, Hosts: []string{"localhost"}, Password: password, SetPassword: true, Grants: grants,
		}, have)
		if err != nil {
			return err
		}
	} else {
		out, err := runSQL(ctx, env, s, "", postgresUserQuery(name))
		if err != nil {
			return err
		}
		have, err := parsePostgresUser(out)
		if err != nil {
			return err
		}
		script, changed, err = postgresUserScript(postgresUserSpec{
			Name: name, Password: password, SetPassword: true, MaxConnections: 1, Grants: grants,
		}, have)
		if err != nil {
			return err
		}
	}
	if !changed {
		return nil
	}
	_, err := runSQL(ctx, env, s, "", script)
	return err
}

// LoaderLockInput applies a database's write lock to its loader.
type LoaderLockInput struct {
	Server   ServerRef `json:"server" doc:"The server"`
	Database string    `json:"database" doc:"The database's name on the server"`
	Locked   bool      `json:"locked,omitempty" doc:"Whether the database's writes are locked because it is over its quota"`
}

// Validate implements agent.Input.
func (in LoaderLockInput) Validate() error {
	return DatabaseInput{Server: in.Server, Database: in.Database}.Validate()
}

// LockLoader narrows a MySQL-family database's loader while its writes are
// locked. Views, routines, triggers and events loaded from SQL files run as
// the loader, which keeps all access to the database between loads, so
// without this they would go on writing past the quota. PostgreSQL's loader
// goes once a load ends, handing what it made to the database's owner role.
var LockLoader = agent.Register(agent.Def[LoaderLockInput, agent.Result]{
	Name:    "databases.LockLoader",
	Summary: "Apply a database's write lock to its loader",
	Description: "Narrows the access of the user SQL files are loaded as, which loaded views, routines, triggers and events run as, " +
		"while a MySQL-family database's writes are locked over its quota, and gives it all access again once they're unlocked.",
	Effects: func(in LoaderLockInput) []system.Effect {
		return []system.Effect{loaderLockEffect(in)}
	},
	Run: func(ctx context.Context, env *agent.Env, in LoaderLockInput) (agent.Result, error) {
		s := in.Server
		if !s.engine().mysqlFamily() {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(loaderLockEffect(in)), nil
		}
		name := loaderName(s, in.Database)
		out, err := runSQL(ctx, env, s, "", mysqlUserQuery(s.Engine, name))
		if err != nil {
			return agent.Result{}, err
		}
		have, err := parseMySQLUser(out)
		if err != nil || len(have.Hosts) == 0 {
			return agent.Unchanged(), err
		}
		script, changed, err := mysqlUserScript(s.Engine, mysqlUserSpec{
			Name: name, Hosts: []string{"localhost"}, Grants: map[string]string{in.Database: accessAll}, Locked: map[string]bool{in.Database: in.Locked},
		}, have)
		if err != nil || !changed {
			return agent.Unchanged(), err
		}
		if _, err := runSQL(ctx, env, s, "", script); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(loaderLockEffect(in)), nil
	},
})

func loaderLockEffect(in LoaderLockInput) system.Effect {
	action := "unlock"
	if in.Locked {
		action = "lock"
	}
	return system.Effect{Type: system.EffectUser, Action: action, Target: "loader of database " + in.Database}
}

// releaseLoader ends a load: the MySQL-family loader gets a password
// nobody keeps, and PostgreSQL's hands what it made to the owner and goes.
func releaseLoader(ctx context.Context, env *agent.Env, s ServerRef, database string) error {
	if s.engine().mysqlFamily() {
		password, err := randomToken()
		if err != nil {
			return err
		}
		return setLoader(ctx, env, s, database, password)
	}
	name := loaderName(s, database)
	if _, err := runSQL(ctx, env, s, database, postgresReleaseUser(database, name)); err != nil {
		return err
	}
	_, err := runSQL(ctx, env, s, "", postgresDropUser(name))
	return err
}

// loadCommand loads a staged SQL file, read on standard input, into a
// database as its loader. MySQL-family clients take the file in binary
// mode, which leaves nothing but SQL and delimiters to them, with their
// shell command turned off besides; psql takes it in restricted mode, which
// the file starts with under a key it can't know.
func loadCommand(s ServerRef, database, staged, password string) system.Command {
	bin := binariesOf(s.Engine, s.Version)
	name := loaderName(s, database)
	if s.engine().mysqlFamily() {
		args := []string{"--no-defaults", "--protocol=socket", "--socket=" + s.Socket(), "--user=" + name,
			"--database=" + database, "--batch", "--binary-mode", "--default-character-set=utf8mb4", "--local-infile=0"}
		if s.Engine == engineMariaDB {
			args = append(args, "--sandbox")
		} else {
			args = append(args, "--system-command=OFF")
		}
		return system.Command{
			Path: bin.Client, Args: args, StdinFile: staged, User: loadOSUser(s), Timeout: bulkTimeout,
			Env: append(bin.env(), "MYSQL_PWD="+password),
		}
	}
	return system.Command{
		Path: bin.Client,
		Args: []string{"--no-psqlrc", "--quiet", "--set=ON_ERROR_STOP=1", "--no-password", "--host=" + s.Socket(),
			"--port=" + strconv.Itoa(s.postgresPort()), "--username=" + name, "--dbname=" + database},
		StdinFile: staged, User: loadOSUser(s), Timeout: bulkTimeout, Env: []string{"PGPASSWORD=" + password},
	}
}

// stageLoad copies SQL to a new staging file of root's alone, readied for
// the database's engine, and returns the file and how much SQL it read.
func stageLoad(ctx context.Context, env *agent.Env, s ServerRef, r io.Reader, limit int64) (string, int64, error) {
	if err := ensureStaging(ctx, env, s); err != nil {
		return "", 0, err
	}
	staged := stagingFile(s, "load")
	counted := &countingReader{r: io.LimitReader(r, limit+1)}
	pr, pw := io.Pipe()
	go func() {
		var err error
		if s.engine().mysqlFamily() {
			err = mysqlDefiners(counted, pw)
		} else {
			var key string
			if key, err = randomToken(); err == nil {
				err = postgresRestricted(counted, pw, key)
			}
		}
		pw.CloseWithError(err)
	}()
	err := env.System.Files.WriteFrom(ctx, staged, pr, 0o600, system.Owner{})
	pr.CloseWithError(err)
	if err == nil && counted.n > limit {
		err = fmt.Errorf("the file holds more than %d bytes of SQL: %w", limit, system.ErrTooLarge)
	}
	if err != nil {
		_ = env.System.Files.Remove(ctx, staged)
		return "", 0, err
	}
	return staged, counted.n, nil
}

// loadFile loads an SQL file of root's into a database as its loader. A
// non-nil empty runs once the file has been read whole, before it loads,
// so a file that can't be read leaves the database as it was.
func loadFile(ctx context.Context, env *agent.Env, s ServerRef, database, file string, empty func() error) error {
	f, err := env.System.Files.Open(ctx, file)
	if err != nil {
		return err
	}
	limit, err := roomToStage(ctx, env, s, maxSQLBytes)
	if err != nil {
		f.Close()
		return fmt.Errorf("loading into %s: %w", database, err)
	}
	staged, _, err := stageLoad(ctx, env, s, f, limit)
	f.Close()
	if err != nil {
		return fmt.Errorf("loading into %s: %w", database, err)
	}
	defer env.System.Files.Remove(context.WithoutCancel(ctx), staged)
	if empty != nil {
		if err := empty(); err != nil {
			return fmt.Errorf("emptying %s: %w", database, err)
		}
	}
	return loadStaged(ctx, env, s, database, staged)
}

// loadStaged loads a file stageLoad made into a database as its loader.
func loadStaged(ctx context.Context, env *agent.Env, s ServerRef, database, staged string) error {
	password, err := randomToken()
	if err != nil {
		return err
	}
	if err := setLoader(ctx, env, s, database, password); err != nil {
		return fmt.Errorf("loading into %s: %w", database, err)
	}
	_, err = env.System.Exec.Run(ctx, loadCommand(s, database, staged, password))
	if rerr := releaseLoader(context.WithoutCancel(ctx), env, s, database); err == nil && rerr != nil {
		err = rerr
	}
	if err != nil {
		return fmt.Errorf("loading into %s: %w", database, sqlError(s, err))
	}
	return nil
}

// MySQL-family definers, as files write them: a name, quoted or bare, and
// the host it is for, or the current user.
const mysqlAccountName = "(?:`(?:[^`]|``)*`|'(?:[^'\\\\]|\\\\.|'')*'|\"(?:[^\"\\\\]|\\\\.|\"\")*\"|[A-Za-z0-9_$.%:-]+)"

// definerClause follows the D of DEFINER, which has been read.
var definerClause = lazyregexp.New("^(?i:efiner)[ \t\r\n]*=[ \t\r\n]*(?:(?i:current_user)(?:[ \t\r\n]*\\([ \t\r\n]*\\))?|" +
	mysqlAccountName + "(?:[ \t\r\n]*@[ \t\r\n]*" + mysqlAccountName + ")?)")

// mysqlDefiners copies SQL with the definers of the views, triggers,
// routines and events it makes changed to the account loading it, which
// is all a load may give them: an engine refuses any other definer to an
// account without privileges over every account. It reads the SQL as the
// engine does, so strings, quoted names and comments go through as they
// are, and the bodies of versioned comments are read as SQL.
func mysqlDefiners(r io.Reader, w io.Writer) error {
	const (
		code = iota
		single
		double
		backtick
		lineComment
		blockComment
	)
	br := bufio.NewReaderSize(r, 64<<10)
	bw := bufio.NewWriterSize(w, 64<<10)
	state := code
	var prev byte = '\n'
	for {
		c, err := br.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch state {
		case code:
			switch {
			case c == '\'':
				state = single
			case c == '"':
				state = double
			case c == '`':
				state = backtick
			case c == '#':
				state = lineComment
			case c == '-':
				if next, _ := br.Peek(2); len(next) == 2 && next[0] == '-' && (next[1] == ' ' || next[1] == '\t' || next[1] == '\n' || next[1] == '\r') {
					state = lineComment
				}
			case c == '/':
				next, _ := br.Peek(3)
				if len(next) > 0 && next[0] == '*' && !bytes.HasPrefix(next, []byte("*!")) && !bytes.HasPrefix(next, []byte("*M!")) {
					// The opening star is part of the comment, so "/*/" doesn't
					// end it.
					state = blockComment
					_ = bw.WriteByte(c)
					c, _ = br.ReadByte()
				}
			case (c == 'D' || c == 'd') && !mysqlNameByte(prev):
				ahead, _ := br.Peek(1024)
				if m := definerClause.Find(ahead); m != nil && (len(m) == len(ahead) || !mysqlNameByte(ahead[len(m)]) || m[len(m)-1] == '`' || m[len(m)-1] == '\'' || m[len(m)-1] == '"' || m[len(m)-1] == ')') {
					if _, err := br.Discard(len(m)); err != nil {
						return err
					}
					// With its parentheses, which the engines take either way,
					// so a ( that follows can't join it when the SQL is read
					// again: the rewrite gives the same for its own output.
					if _, err := bw.WriteString("DEFINER=CURRENT_USER()"); err != nil {
						return err
					}
					prev = ')'
					continue
				}
			}
		case single, double:
			quote := byte('\'')
			if state == double {
				quote = '"'
			}
			if c == '\\' {
				_ = bw.WriteByte(c)
				if c, err = br.ReadByte(); err == io.EOF {
					return bw.Flush()
				} else if err != nil {
					return err
				}
			} else if c == quote {
				state = code
			}
		case backtick:
			if c == '`' {
				state = code
			}
		case lineComment:
			if c == '\n' {
				state = code
			}
		case blockComment:
			if next, _ := br.Peek(1); c == '*' && len(next) == 1 && next[0] == '/' {
				_ = bw.WriteByte(c)
				c, _ = br.ReadByte()
				state = code
			}
		}
		if err := bw.WriteByte(c); err != nil {
			return err
		}
		prev = c
	}
	return bw.Flush()
}

// mysqlNameByte reports whether a byte can be part of a bare name.
func mysqlNameByte(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c >= 0x80
}

var (
	// restrictLine is how pg_dump starts and ends its dumps, which can't
	// go into psql's restricted mode a second time.
	restrictLine = lazyregexp.New(`^\\(?:un)?restrict [A-Za-z0-9]+\r?\n?$`)
	// copyFromStdin starts the rows a COPY reads, up to a line of \. alone.
	copyFromStdin = lazyregexp.New(`(?i)^COPY .* FROM stdin;\s*$`)
)

// postgresRestricted copies SQL for psql to read in restricted mode, under
// a key the file can't know, which turns every psql command off. pg_dump
// writes such lines of its own around its dumps; they go, and the rows of
// COPY statements go through as they are.
func postgresRestricted(r io.Reader, w io.Writer, key string) error {
	br := bufio.NewReaderSize(r, 1<<20)
	bw := bufio.NewWriterSize(w, 64<<10)
	if _, err := bw.WriteString("\\restrict " + key + "\n"); err != nil {
		return err
	}
	inCopy, lineStart := false, true
	for {
		line, err := br.ReadSlice('\n')
		if len(line) > 0 {
			whole := err == nil || err == io.EOF
			switch {
			case !lineStart:
			case inCopy:
				if whole && (string(bytes.TrimRight(line, "\r\n")) == `\.`) {
					inCopy = false
				}
			case whole && restrictLine.Match(line):
				line = nil
			case whole && copyFromStdin.Match(bytes.TrimRight(line, "\r\n")):
				inCopy = true
			}
			if _, werr := bw.Write(line); werr != nil {
				return werr
			}
			lineStart = whole
		}
		switch {
		case err == io.EOF:
			return bw.Flush()
		case err == bufio.ErrBufferFull:
			lineStart = false
		case err != nil:
			return err
		}
	}
}
