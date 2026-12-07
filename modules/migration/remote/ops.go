package remote

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

const (
	// User is the system user everything that reaches a source runs as,
	// so a program a source answers can't reach beyond the migration's
	// own directories.
	User = "racksail-migration"
	// StagingRoot holds what migrations copy, each in a directory of its
	// own that only User reaches.
	StagingRoot = "/srv/racksail/migration"
	// callRoot holds the private directory of each call, with the key,
	// password and host key it uses, which goes when the call ends.
	callRoot = system.RunDir + "/migration"
)

// StagingDir is a migration's own directory under StagingRoot.
func StagingDir(id store.ID) string { return StagingRoot + "/" + string(id) }

// Limits of what the operations take and keep.
const (
	maxArgs         = 256
	maxArg          = 64 << 10
	maxKey          = 64 << 10
	maxPassword     = 1024
	defaultOutput   = 8 << 20
	maxOutput       = 32 << 20
	maxZoneFile     = 1 << 20
	connectTimeout  = 2 * time.Minute
	runTimeout      = 10 * time.Minute
	copyTimeout     = 12 * time.Hour
	keyscanDeadline = 30 * time.Second
)

var userPattern = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_.-]{0,31}$`)

// Conn is how an operation reaches a source over SSH: an address the panel
// checked, the host key pinned to its fingerprint, and the key or password
// it signs in with.
type Conn struct {
	Addr netip.Addr `json:"addr" doc:"The source's address, as the panel checked it"`
	Port int        `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Its SSH port; 22 when left out"`
	User string     `json:"user" doc:"The user to sign in as" example:"root"`
	// HostKey is the key the source answered with whose fingerprint was
	// pinned; known_hosts keeps it and ssh refuses any other.
	HostKey     string `json:"hostKey" doc:"The source's host key, as known_hosts writes it after the host"`
	Fingerprint string `json:"fingerprint" doc:"The SHA256 fingerprint the host key must have"`
	Key         string `json:"key,omitempty" doc:"The private key it signs in with, without a passphrase"`
	Password    string `json:"password,omitempty" doc:"The password it signs in with"`
}

// Validate checks a connection before anything runs.
func (c Conn) Validate() error {
	switch {
	case !c.Addr.IsValid():
		return errors.New("the source needs an address")
	case c.Addr.Zone() != "":
		return errors.New("the source's address names an interface")
	case c.Port < 0 || c.Port > 65535:
		return fmt.Errorf("%d isn't a port", c.Port)
	case !userPattern.MatchString(c.User):
		return fmt.Errorf("%q isn't a user name", c.User)
	case (c.Key == "") == (c.Password == ""):
		return errors.New("the source is signed in to with a key or a password, one of them")
	case len(c.Key) > maxKey:
		return errors.New("the key is too long")
	case len(c.Password) > maxPassword || strings.ContainsAny(c.Password, "\r\n\x00"):
		return errors.New("the password is one line of up to 1024 bytes")
	}
	if err := hooks.SourceAddress(c.Addr, nil); err != nil {
		return err
	}
	if err := checkKnown(c.HostKey, c.Fingerprint); err != nil {
		return err
	}
	if c.Key != "" {
		if _, err := ssh.ParseRawPrivateKey([]byte(c.Key)); err != nil {
			return errors.New("the key isn't a private key without a passphrase that ssh reads")
		}
	}
	return nil
}

// checkOwn refuses an address of this server's own, which a source never
// is, whatever the panel checked.
func checkOwn(ctx context.Context, env *agent.Env, addr netip.Addr) error {
	ifaces, err := env.System.Network.Interfaces(ctx)
	if err != nil {
		return fmt.Errorf("reading this server's addresses: %w", err)
	}
	var own []netip.Addr
	for _, i := range ifaces {
		for _, a := range i.Addresses {
			if p, err := netip.ParsePrefix(a.CIDR); err == nil {
				own = append(own, p.Addr())
			} else if ip, err := netip.ParseAddr(a.CIDR); err == nil {
				own = append(own, ip)
			}
		}
	}
	return hooks.SourceAddress(addr, own)
}

// missing reports whether err says a file isn't there, as both backends
// say it.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, system.ErrNotFound)
}

// exists reports an error that says something is there already, as the
// system adapters say it.
func exists(err error) bool {
	return errors.Is(err, fs.ErrExist) || errors.Is(err, system.ErrExists)
}

// call is a call's private directory: the files ssh, sshpass and mbsync
// read, which only User reaches and which go when the call ends.
type call struct {
	files system.Files
	dir   string
}

// write keeps a file in the call's directory, which only User reads.
func (cl *call) write(ctx context.Context, name string, data []byte) error {
	return cl.files.WriteFile(ctx, cl.dir+"/"+name, data, 0o600, system.Owner{User: User})
}

// openCall makes the private directory of a call with the connection's
// host key, key or password, and the extra files given.
func openCall(ctx context.Context, env *agent.Env, c *Conn, extra map[string][]byte) (*call, error) {
	files := env.System.Files.Beneath(system.RunDir)
	if _, err := files.Stat(ctx, callRoot); missing(err) {
		if err := files.Mkdir(ctx, callRoot, 0o711, system.Owner{}); err != nil && !exists(err) {
			return nil, fmt.Errorf("making %s: %w", callRoot, err)
		}
	} else if err != nil {
		return nil, err
	}
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	cl := &call{files: files, dir: callRoot + "/" + hex.EncodeToString(b[:])}
	if err := files.Mkdir(ctx, cl.dir, 0o700, system.Owner{User: User}); err != nil {
		return nil, fmt.Errorf("making the call's directory: %w", err)
	}
	var err error
	if c != nil {
		err = cl.write(ctx, knownHostsFile, knownHosts(c.HostKey))
		if err == nil && c.Key != "" {
			key := c.Key
			if !strings.HasSuffix(key, "\n") {
				key += "\n"
			}
			err = cl.write(ctx, keyFile, []byte(key))
		}
		if err == nil && c.Password != "" {
			err = cl.write(ctx, passwordFile, []byte(c.Password+"\n"))
		}
	}
	for name, data := range extra {
		if err == nil {
			err = cl.write(ctx, name, data)
		}
	}
	if err != nil {
		cl.close(ctx)
		return nil, fmt.Errorf("preparing the call: %w", err)
	}
	return cl, nil
}

// close removes the call's directory, whatever happened.
func (cl *call) close(ctx context.Context) {
	_ = cl.files.RemoveAll(context.WithoutCancel(ctx), cl.dir)
}

// readPrograms are the programs a source may be asked to run while it is
// read: none of them changes anything there with the arguments checkRead
// lets through.
var readPrograms = map[string]bool{}

func init() {
	for _, p := range []string{
		"cat", "head", "grep", "find", "du", "ls", "stat", "readlink", "getent", "uname", "hostname", "id", "df",
		"mysql", "mariadb", "psql", "crontab", "runuser", "php",
	} {
		readPrograms["/usr/bin/"+p] = true
		readPrograms["/bin/"+p] = true
	}
	readPrograms["/usr/sbin/runuser"] = true
	readPrograms["/sbin/runuser"] = true
	readPrograms["/usr/local/bin/php"] = true
	readPrograms["/usr/sbin/plesk"] = true
}

// sideEffects are the functions a statement that selects can still call
// to do more than read, which a source isn't read with: to signal another
// session or the server, change a setting, move a sequence, wait or take a
// lock, read or write the server's files, large objects or write-ahead
// log, reset statistics, or run another statement, through another
// connection or a query in a string. An entry ending in * names those
// starting with it, such as the variants of pg_sleep.
var sideEffects = []string{
	// PostgreSQL's.
	"pg_terminate_backend", "pg_cancel_backend", "pg_reload_conf", "pg_rotate_logfile*", "pg_promote",
	"pg_switch_wal", "pg_switch_xlog", "pg_start_backup", "pg_stop_backup", "pg_backup_start", "pg_backup_stop",
	"pg_log_backend_memory_contexts", "pg_log_standby_snapshot", "pg_notify", "pg_import_system_collations",
	"pg_truncate_visibility_map", "pg_sleep*", "pg_advisory*", "pg_try_advisory*", "pg_create*", "pg_drop*",
	"pg_copy*", "pg_replication*", "pg_sync_replication_slots", "pg_logical*", "pg_wal_replay*", "pg_xlog_replay*",
	"pg_stat_reset*", "pg_stat_statements_reset", "pg_read_file", "pg_read_binary_file", "pg_ls*", "pg_stat_file",
	"pg_file*", "pg_set*", "pg_clear*", "pg_restore*", "pg_prewarm*", "pg_buffercache_evict*", "binary_upgrade*",
	"lo_*", "loread", "lowrite", "set_config", "nextval", "setval", "txid_current", "pg_current_xact_id",
	"dblink*", "query_to_xml*", "cursor_to_xml*", "table_to_xml*", "schema_to_xml*", "database_to_xml*", "ts_stat",
	// MySQL's and MariaDB's.
	"load_file", "sleep", "benchmark", "get_lock", "release_lock", "release_all_locks", "master_pos_wait",
	"source_pos_wait", "master_gtid_wait", "wait_for_executed_gtid_set", "wait_until_sql_thread_after_gtids",
	"sys_exec", "sys_eval",
}

// sideEffectNames matches the names of sideEffects.
func sideEffectNames() string {
	names := make([]string, len(sideEffects))
	for i, f := range sideEffects {
		if prefix, ok := strings.CutSuffix(f, "*"); ok {
			names[i] = regexp.QuoteMeta(prefix) + `\w*`
		} else {
			names[i] = regexp.QuoteMeta(f) + `\b`
		}
	}
	return strings.Join(names, "|")
}

var (
	dbNamePattern = lazyregexp.New(`^[A-Za-z0-9_$-]{1,64}$`)
	readSQL       = lazyregexp.New(`(?is)^\s*(select|show)\s`)
	// writeSQL is what a statement that selects does more than read with:
	// a call of one of sideEffects, by its name quoted or not; writing a
	// file, a table or a variable; locking the rows it reads; or what
	// would hide one of those, a comment or an escaped identifier.
	writeSQL = lazyregexp.New(`(?is)"?\b(` + sideEffectNames() + `)"?\s*\(|\binto\b|\bnext\s+value\s+for\b|` +
		`\bfor\s+(update|share|no\s+key\s+update|key\s+share)\b|\block\s+in\s+share\s+mode\b|/\*|--|#|\bu&|\buescape\b`)
	findWrites   = []string{"-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls"}
	phpReadFlags = []string{"-v", "-m", "-i", "--version"}
	// hostnameFlags only print: hostname with a name, or -F and -b, sets
	// the host's name.
	hostnameFlags = []string{"-f", "--fqdn", "--long", "-s", "--short", "-d", "--domain", "-A", "--all-fqdns", "-i", "--ip-address", "-I", "--all-ip-addresses"}
	sqlEnd        = lazyregexp.New(`;\s*\S`)
)

// checkRead holds what a source runs while it is read to the programs and
// arguments that only read: queries that select or show, and only one,
// finds that print, crontabs that are listed, and the other programs as
// they are.
func checkRead(argv []string) error {
	if len(argv) == 0 || len(argv) > maxArgs {
		return fmt.Errorf("a command has 1 to %d arguments", maxArgs)
	}
	for _, a := range argv {
		if len(a) > maxArg || !utf8.ValidString(a) || strings.ContainsFunc(a, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) {
			return errors.New("an argument has control characters or is too long")
		}
	}
	prog := argv[0]
	if !readPrograms[prog] {
		return fmt.Errorf("%s isn't a program a source is read with", prog)
	}
	args := argv[1:]
	switch path.Base(prog) {
	case "mysql", "mariadb":
		return checkMySQLRead(args)
	case "psql":
		return checkPsqlRead(args)
	case "runuser":
		if len(args) < 4 || args[0] != "-u" || args[1] != "postgres" || args[2] != "--" {
			return errors.New("runuser only runs PostgreSQL's programs as postgres")
		}
		if path.Base(args[3]) != "psql" {
			return errors.New("runuser only runs psql while the source is read")
		}
		return checkRead(args[3:])
	case "find":
		for _, a := range args {
			if slices.Contains(findWrites, a) {
				return fmt.Errorf("find with %s changes things", a)
			}
		}
	case "crontab":
		if len(args) == 0 || args[0] != "-l" || (len(args) != 1 && (len(args) != 3 || args[1] != "-u" || !userPattern.MatchString(args[2]))) {
			return errors.New("crontab only lists while the source is read")
		}
	case "php":
		if len(args) != 1 || !slices.Contains(phpReadFlags, args[0]) {
			return errors.New("php only says what it is while the source is read")
		}
	case "hostname":
		if len(args) > 1 || len(args) == 1 && !slices.Contains(hostnameFlags, args[0]) {
			return errors.New("hostname only prints the host's name while the source is read")
		}
	case "plesk":
		return checkPleskRead(args)
	}
	return nil
}

// checkPleskRead holds Plesk's command-line tool to what only reads: its
// version, the PHP handlers it lists, and one statement that selects or
// shows, through plesk db, which signs in to Plesk's database as its admin.
func checkPleskRead(args []string) error {
	switch {
	case len(args) == 1 && args[0] == "version":
		return nil
	case len(args) == 3 && args[0] == "bin" && args[1] == "php_handler" && args[2] == "--list":
		return nil
	case len(args) == 5 && args[0] == "db" && args[1] == "-B" && args[2] == "-N" && args[3] == "-e":
		return checkQuery(args[4])
	}
	return errors.New("plesk only says its version, lists its PHP handlers and runs one statement that reads while the source is read")
}

func checkMySQLRead(args []string) error {
	statement := false
	db := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--batch" || a == "--skip-column-names" || a == "-N" || a == "-B" || a == "--default-character-set=utf8mb4":
		case a == "-e" || a == "--execute":
			if i+1 >= len(args) || statement {
				return errors.New("mysql runs one statement")
			}
			i++
			if err := checkQuery(args[i]); err != nil {
				return err
			}
			statement = true
		case !strings.HasPrefix(a, "-") && dbNamePattern.MatchString(a) && !db:
			db = true
		default:
			return fmt.Errorf("mysql with %q isn't how a source is read", a)
		}
	}
	if !statement {
		return errors.New("mysql runs one statement")
	}
	return nil
}

func checkPsqlRead(args []string) error {
	statement := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-X" || a == "-A" || a == "-t" || a == "-q" || a == "-XAt" || a == "--no-psqlrc":
		case a == "-F" || a == "-d":
			if i+1 >= len(args) || (a == "-d" && !dbNamePattern.MatchString(args[i+1])) || (a == "-F" && len(args[i+1]) != 1) {
				return fmt.Errorf("psql's %s takes a database or a separator", a)
			}
			i++
		case a == "-c":
			if i+1 >= len(args) || statement {
				return errors.New("psql runs one statement")
			}
			i++
			if err := checkQuery(args[i]); err != nil {
				return err
			}
			statement = true
		default:
			return fmt.Errorf("psql with %q isn't how a source is read", a)
		}
	}
	if !statement {
		return errors.New("psql runs one statement")
	}
	return nil
}

// checkQuery lets one statement through that selects or shows, without
// writing anything, holding the server up or calling what does more than
// read. The clients read a backslash as one of their own commands, which
// run programs or read files, so a statement has none.
func checkQuery(q string) error {
	switch {
	case strings.Contains(q, "\\"):
		return errors.New("a statement that reads a source has no backslashes")
	case !readSQL.MatchString(q):
		return errors.New("a source is only read with statements that select or show")
	case sqlEnd.MatchString(q):
		return errors.New("a source is read with one statement at a time")
	case writeSQL.MatchString(q):
		return errors.New("the statement does more than read")
	}
	return nil
}

// dumpPrograms are what a dump runs on the source.
var dumpPrograms = map[string]bool{
	"/usr/bin/mysqldump": true, "/bin/mysqldump": true, "/usr/bin/mariadb-dump": true, "/bin/mariadb-dump": true,
	"/usr/bin/pg_dump": true, "/bin/pg_dump": true, "/usr/sbin/runuser": true, "/sbin/runuser": true,
	"/usr/sbin/plesk": true,
}

// dumpRefused are options that would have a dump write on the source, or
// read a configuration other than the user's own.
var dumpRefused = []string{"-r", "--result-file", "-T", "--tab", "-f", "--file", "--defaults-file", "--defaults-extra-file", "--plugin-dir", "-o"}

// pleskDumpOptions are the options plesk db dump may pass on to mysqldump:
// those that dump in one transaction rather than with the tables locked,
// with the routines, triggers and events, and nothing but to the output.
var pleskDumpOptions = []string{"--single-transaction", "--quick", "--routines", "--triggers", "--events", "--hex-blob",
	"--default-character-set=utf8mb4", "--no-tablespaces"}

// checkDump holds a dump to mysqldump and pg_dump writing to their output.
func checkDump(argv []string) error {
	if len(argv) == 0 || len(argv) > maxArgs {
		return fmt.Errorf("a dump has 1 to %d arguments", maxArgs)
	}
	if !dumpPrograms[argv[0]] {
		return fmt.Errorf("%s isn't a program a dump runs", argv[0])
	}
	args := argv[1:]
	if path.Base(argv[0]) == "plesk" {
		// plesk db dump runs mysqldump as Plesk's own admin, of one
		// database and to its output, passing on the options that follow
		// the database's name, as Plesk's reference writes them: only
		// those of pleskDumpOptions, each once.
		if len(args) < 3 || args[0] != "db" || args[1] != "dump" {
			return errors.New("plesk only runs plesk db dump of one database in a dump")
		}
		db, opts := args[2], args[3:]
		if !dbNamePattern.MatchString(db) || strings.HasPrefix(db, "-") {
			return errors.New("plesk only runs plesk db dump of one database in a dump")
		}
		for i, o := range opts {
			if !slices.Contains(pleskDumpOptions, o) || slices.Contains(opts[:i], o) {
				return fmt.Errorf("plesk db dump with %q isn't how a source's database is dumped", o)
			}
		}
		return nil
	}
	if path.Base(argv[0]) == "runuser" {
		if len(args) < 4 || args[0] != "-u" || args[1] != "postgres" || args[2] != "--" || path.Base(args[3]) != "pg_dump" {
			return errors.New("runuser only runs pg_dump as postgres in a dump")
		}
		args = args[4:]
	}
	positional := 0
	for _, a := range args {
		if len(a) > maxArg || !utf8.ValidString(a) || strings.ContainsFunc(a, unicode.IsControl) {
			return errors.New("an argument has control characters or is too long")
		}
		name, _, _ := strings.Cut(a, "=")
		if slices.Contains(dumpRefused, name) {
			return fmt.Errorf("a dump with %s writes somewhere other than its output", name)
		}
		if !strings.HasPrefix(a, "-") {
			if !dbNamePattern.MatchString(a) {
				return fmt.Errorf("%q isn't a database's name", a)
			}
			positional++
		}
	}
	if positional != 1 {
		return errors.New("a dump is of one database")
	}
	return nil
}

// checkStaging checks a path a copy writes to: clean, absolute and in a
// migration's staging directory.
func checkStaging(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || !strings.HasPrefix(p, StagingRoot+"/") {
		return fmt.Errorf("%q isn't in a migration's staging directory", p)
	}
	rel := strings.TrimPrefix(p, StagingRoot+"/")
	id, _, _ := strings.Cut(rel, "/")
	if !store.ID(id).Valid() {
		return fmt.Errorf("%q isn't in a migration's staging directory", p)
	}
	if strings.ContainsFunc(p, unicode.IsControl) {
		return fmt.Errorf("%q has control characters", p)
	}
	return nil
}

// stagingParents makes the directories above dest that are missing, in
// the migration's staging directory, owned by User.
func stagingParents(ctx context.Context, files system.Files, dest string) error {
	rel := strings.TrimPrefix(path.Dir(dest), StagingRoot+"/")
	dir := StagingRoot
	for part := range strings.SplitSeq(rel, "/") {
		dir += "/" + part
		info, err := files.Stat(ctx, dir)
		if missing(err) {
			err = files.Mkdir(ctx, dir, 0o700, system.Owner{User: User})
			if err == nil {
				continue
			}
			// A call beside this one made it first, as the copies of a
			// scan run side by side; it has to be a directory all the same.
			if exists(err) {
				info, err = files.Stat(ctx, dir)
			}
		}
		switch {
		case err != nil:
			return err
		case !info.IsDir() || info.IsSymlink():
			return fmt.Errorf("%s isn't a directory", dir)
		}
	}
	return nil
}

// exitOf returns the exit status of a program that ran, or the error that
// kept it from running.
func exitOf(out system.Output, err error) (int, error) {
	var exit *system.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode, nil
	}
	if err != nil {
		return 0, err
	}
	return out.ExitCode, nil
}

// unreachable is the status ssh exits with when it couldn't reach the
// source or sign in, rather than the remote command's own.
const unreachable = 255

// ErrUnreachable reports a source ssh couldn't reach or sign in to.
var ErrUnreachable = errors.New("the source can't be reached")

func reachError(stderr []byte) error {
	msg := strings.TrimSpace(string(stderr))
	if len(msg) > 400 {
		msg = msg[:400]
	}
	if msg == "" {
		return ErrUnreachable
	}
	return fmt.Errorf("%w: %s", ErrUnreachable, msg)
}

// HostKeysInput names a server whose SSH host keys are looked up.
type HostKeysInput struct {
	Addr netip.Addr `json:"addr" doc:"The server's address"`
	Port int        `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Its SSH port; 22 when left out"`
}

// Validate implements agent.Input.
func (in HostKeysInput) Validate() error {
	if !in.Addr.IsValid() || in.Addr.Zone() != "" {
		return errors.New("the server needs an address")
	}
	if in.Port < 0 || in.Port > 65535 {
		return fmt.Errorf("%d isn't a port", in.Port)
	}
	return hooks.SourceAddress(in.Addr, nil)
}

// HostKeysOutput are the keys a server answered with.
type HostKeysOutput struct {
	Keys []HostKey `json:"keys" doc:"The host keys the server answered with"`
}

// HostKeys looks up a server's host keys.
var HostKeys = agent.Register(agent.Def[HostKeysInput, HostKeysOutput]{
	Name:    "migration.HostKeys",
	Summary: "Look up a server's SSH host keys",
	Description: "Asks a server for its SSH host keys with ssh-keyscan, as an unprivileged user, so the person starting a migration " +
		"can check the fingerprint the migration then pins.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in HostKeysInput) (HostKeysOutput, error) {
		if err := checkOwn(ctx, env, in.Addr); err != nil {
			return HostKeysOutput{}, err
		}
		port := in.Port
		if port == 0 {
			port = 22
		}
		out, err := env.System.Exec.Run(ctx, system.Command{
			Path: programKeyscan, Args: []string{"-T", "10", "-p", strconv.Itoa(port), "-t", "ed25519,ecdsa,rsa", "--", in.Addr.Unmap().String()},
			User: "nobody", Timeout: keyscanDeadline, MaxOutput: 256 << 10,
		})
		if _, err := exitOf(out, err); err != nil {
			return HostKeysOutput{}, err
		}
		keys := ParseKeyscan(out.Stdout)
		if len(keys) == 0 {
			return HostKeysOutput{}, fmt.Errorf("%w: %s answered with no SSH host key on port %d", ErrUnreachable, in.Addr, port)
		}
		return HostKeysOutput{Keys: keys}, nil
	},
})

// RunInput runs one command on a source that only reads.
type RunInput struct {
	Conn Conn     `json:"conn" doc:"How the source is reached"`
	Argv []string `json:"argv" doc:"The program on the source and its arguments"`
	// MaxOutput bounds what is kept of the command's output.
	MaxOutput int `json:"maxOutput,omitempty" minimum:"0" doc:"The most of the output kept, in bytes; 8 MiB when left out, 32 MiB at most"`
}

// Validate implements agent.Input.
func (in RunInput) Validate() error {
	if err := in.Conn.Validate(); err != nil {
		return err
	}
	if in.MaxOutput < 0 || in.MaxOutput > maxOutput {
		return fmt.Errorf("the output kept is at most %d bytes", maxOutput)
	}
	return checkRead(in.Argv)
}

// RunOutput is what the command printed and how it exited.
type RunOutput struct {
	Stdout   []byte `json:"stdout" doc:"What the command printed"`
	Stderr   string `json:"stderr,omitempty" doc:"What it printed as errors"`
	ExitCode int    `json:"exitCode" doc:"How it exited"`
}

// Run runs a command on a source that only reads.
var Run = agent.Register(agent.Def[RunInput, RunOutput]{
	Name:    "migration.Run",
	Summary: "Read a source over SSH",
	Description: "Runs one program on a server a migration imports from, over SSH with its host key pinned, as the migration's own " +
		"user here: one that only reads there, such as cat, find or a database query that selects.",
	ReadOnly:  true,
	Sensitive: true,
	Run: func(ctx context.Context, env *agent.Env, in RunInput) (RunOutput, error) {
		limit := in.MaxOutput
		if limit == 0 {
			limit = defaultOutput
		}
		out, code, err := runSSH(ctx, env, &in.Conn, in.Argv, nil, limit, runTimeout)
		if err != nil {
			return RunOutput{}, err
		}
		return RunOutput{Stdout: out.Stdout, Stderr: trimStderr(out.Stderr), ExitCode: code}, nil
	},
})

// MaxStderr is how much of what a command prints as errors Run keeps: the
// first so many bytes.
const MaxStderr = 4096

func trimStderr(b []byte) string {
	s := strings.ToValidUTF8(strings.TrimSpace(string(b)), "?")
	if len(s) > MaxStderr {
		s = s[:MaxStderr]
	}
	return s
}

// runSSH runs argv on the source in a call of its own.
func runSSH(ctx context.Context, env *agent.Env, c *Conn, argv []string, stdin []byte, limit int, timeout time.Duration) (system.Output, int, error) {
	if err := checkOwn(ctx, env, c.Addr); err != nil {
		return system.Output{}, 0, err
	}
	cl, err := openCall(ctx, env, c, nil)
	if err != nil {
		return system.Output{}, 0, err
	}
	defer cl.close(ctx)
	prog, args := sshArgs(cl.dir, c.Port, c.Password != "", c.User, c.Addr, argv)
	out, err := env.System.Exec.Run(ctx, system.Command{
		Path: prog, Args: args, Stdin: stdin, User: User, Env: []string{"HOME=" + cl.dir},
		Timeout: timeout, MaxOutput: limit,
	})
	code, err := exitOf(out, err)
	if err != nil {
		return out, 0, err
	}
	if code == unreachable {
		return out, code, reachError(out.Stderr)
	}
	return out, code, nil
}

// PullInput copies a directory or file from a source into a migration's
// staging directory.
type PullInput struct {
	Conn Conn `json:"conn" doc:"How the source is reached"`
	// Source is the absolute path on the source.
	Source string `json:"source" doc:"The directory or file on the source" example:"/home/acme/public_html"`
	// Dest is where it goes, in the migration's staging directory.
	Dest string `json:"dest" doc:"Where it goes, in the migration's staging directory"`
	// Directory mirrors a directory's contents into Dest, removing what
	// the source no longer has.
	Directory bool     `json:"directory,omitempty" doc:"Whether a directory's contents are mirrored"`
	Exclude   []string `json:"exclude,omitempty" doc:"Patterns of what is left out"`
	// BandwidthKiB caps the copy, in KiB a second.
	BandwidthKiB int `json:"bandwidthKiB,omitempty" minimum:"0" doc:"The most the copy takes, in KiB a second; no cap when left out"`
	// As has rsync read on the source as another user, with runuser, so
	// the copy brings nothing that user couldn't read there, whatever
	// links it made on the way: an account's site, or its own file named
	// by something the account wrote. Only a source signed in to as root
	// runs it. A directory's files that user can't read stay behind, and
	// the copy says how many.
	As string `json:"as,omitempty" doc:"The user on the source the copy reads as; the user signed in as when left out" example:"acme"`
	// MaxBytes stops a copy that would write more than the room the
	// migration has before it writes anything: a dry run first says what
	// the copy would bring, measured as the source has it then rather
	// than when it was scanned.
	MaxBytes int64 `json:"maxBytes,omitempty" minimum:"0" doc:"The most the copy may write, in bytes, as a dry run measures it first; no cap when left out"`
}

// Validate implements agent.Input.
func (in PullInput) Validate() error {
	if err := in.Conn.Validate(); err != nil {
		return err
	}
	if !path.IsAbs(in.Source) || path.Clean(in.Source) != in.Source || strings.ContainsFunc(in.Source, unicode.IsControl) || len(in.Source) > 4096 {
		return fmt.Errorf("%q isn't a clean absolute path on the source", in.Source)
	}
	if in.BandwidthKiB < 0 {
		return errors.New("the bandwidth cap is negative")
	}
	if in.MaxBytes < 0 {
		return errors.New("the most a copy writes is negative")
	}
	if in.As != "" && (!userPattern.MatchString(in.As) || in.Conn.User != "root") {
		return fmt.Errorf("a copy reads as %q only on a source signed in to as root", in.As)
	}
	if len(in.Exclude) > 256 {
		return errors.New("a copy leaves out at most 256 patterns")
	}
	for _, x := range in.Exclude {
		if x == "" || len(x) > 1024 || strings.ContainsFunc(x, unicode.IsControl) {
			return fmt.Errorf("%q isn't a pattern", x)
		}
	}
	return checkStaging(in.Dest)
}

// Pull copies from a source with rsync.
var Pull = agent.Register(agent.Def[PullInput, PullStats]{
	Name:    "migration.Pull",
	Summary: "Copy files from a source",
	Description: "Copies a directory or file from a server a migration imports from into the migration's staging directory with " +
		"rsync over SSH, as the migration's own user, keeping links that stay inside and leaving out devices and set-ID bits. " +
		"On a source signed in to as root, it can read there as another user, such as the account whose files they are, " +
		"so the copy brings nothing that user couldn't read. Copying again only brings what changed. " +
		"Given the room the migration has, it has a dry run say first what the copy would write, and copies nothing when that doesn't fit.",
	Sensitive: true,
	Effects: func(in PullInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "copy", Target: in.Dest, Source: in.Source}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PullInput) (PullStats, error) {
		if env.Check {
			return PullStats{}, nil
		}
		if err := checkOwn(ctx, env, in.Conn.Addr); err != nil {
			return PullStats{}, err
		}
		files := env.System.Files.Beneath(StagingRoot)
		if err := stagingParents(ctx, files, in.Dest); err != nil {
			return PullStats{}, err
		}
		cl, err := openCall(ctx, env, &in.Conn, nil)
		if err != nil {
			return PullStats{}, err
		}
		defer cl.close(ctx)
		args := rsyncArgs(PullSpec{
			Dir: cl.dir, Port: in.Conn.Port, Password: in.Conn.Password != "", User: in.Conn.User, Addr: in.Conn.Addr,
			Source: in.Source, Dest: in.Dest, Directory: in.Directory, Exclude: in.Exclude, BandwidthKiB: in.BandwidthKiB, As: in.As,
		})
		rsync := func(extra ...string) (PullStats, error) {
			out, err := env.System.Exec.Run(ctx, system.Command{
				Path: programRsync, Args: append(extra, args...), User: User, Env: []string{"HOME=" + cl.dir}, Timeout: copyTimeout, MaxOutput: 1 << 20,
			})
			code, err := exitOf(out, err)
			stats := ParseRsyncStats(out.Stdout)
			switch {
			case err != nil:
				return PullStats{}, err
			case code == unreachable:
				return PullStats{}, reachError(out.Stderr)
			// 23 is files rsync couldn't read: a directory read as another
			// user leaves behind those that user can't read, and the rest
			// came over, unless the directory itself couldn't be read.
			case code == partialCopy && in.As != "" && in.Directory:
				unreadable, skipped := ParseUnreadable(out.Stderr, in.Source)
				if unreadable == 0 {
					return PullStats{}, fmt.Errorf("copying %s as %s failed (rsync %d): %s", in.Source, in.As, code, trimStderr(out.Stderr))
				}
				stats.Unreadable, stats.Skipped = unreadable, skipped
			// 24 is files that went away while they were copied, which a
			// live server has.
			case code != 0 && code != 24:
				return PullStats{}, fmt.Errorf("copying %s failed (rsync %d): %s", in.Source, code, trimStderr(out.Stderr))
			}
			return stats, nil
		}
		if in.MaxBytes > 0 {
			// rsync has no cap of its own, so a dry run says first what the
			// copy would write: every file it would bring whole, as rsync
			// writes a changed file anew beside the old one.
			planned, err := rsync("--dry-run")
			if err != nil {
				return PullStats{}, err
			}
			if planned.Sent > in.MaxBytes {
				return PullStats{}, fmt.Errorf("copying %s would write %d bytes, more than the %d bytes the migration has room for: %w",
					in.Source, planned.Sent, in.MaxBytes, ErrNoRoom)
			}
		}
		return rsync()
	},
})

// ErrNoRoom is a copy that would write more than the room the migration
// has, which stops before writing anything.
var ErrNoRoom = errors.New("there isn't room for the copy; free some space on this server, then copy again")

// partialCopy is the status rsync exits with when it couldn't read some
// of what it copies.
const partialCopy = 23

// maxSkipped is how many of the files a copy couldn't read it names.
const maxSkipped = 20

// ParseUnreadable reads what rsync said of the files it couldn't read
// under src: how many, and the first of them. Whatever it says of src
// itself means the copy read nothing, which counts none, so the copy
// fails rather than keeping what an earlier copy brought as if it were
// current.
func ParseUnreadable(stderr []byte, src string) (int64, []string) {
	src = strings.TrimSuffix(src, "/")
	var n int64
	var skipped []string
	for line := range strings.SplitSeq(string(stderr), "\n") {
		if !strings.Contains(line, "Permission denied (13)") {
			continue
		}
		_, quoted, ok := strings.Cut(line, `"`)
		p, _, closed := strings.Cut(quoted, `"`)
		if !ok || !closed {
			continue
		}
		p = strings.TrimSuffix(strings.TrimSuffix(p, "/."), "/")
		if p == src || p == "." || p == "" {
			return 0, nil
		}
		n++
		if len(skipped) < maxSkipped {
			skipped = append(skipped, strings.ToValidUTF8(p, "?"))
		}
	}
	return n, skipped
}

// DumpInput keeps what a dump command on a source prints.
type DumpInput struct {
	Conn Conn     `json:"conn" doc:"How the source is reached"`
	Argv []string `json:"argv" doc:"The dump command on the source, such as mysqldump with its options and the database"`
	// Dest is the file the dump goes to, in the migration's staging
	// directory.
	Dest string `json:"dest" doc:"The file the dump goes to, in the migration's staging directory"`
	// BandwidthKiB caps the dump, which then reaches the agent no faster
	// and holds the dump on the source back.
	BandwidthKiB int `json:"bandwidthKiB,omitempty" minimum:"0" doc:"The most the dump takes, in KiB a second; no cap when left out"`
}

// Validate implements agent.Input.
func (in DumpInput) Validate() error {
	if err := in.Conn.Validate(); err != nil {
		return err
	}
	if err := checkDump(in.Argv); err != nil {
		return err
	}
	if in.BandwidthKiB < 0 {
		return fmt.Errorf("a cap of %d KiB a second: %w", in.BandwidthKiB, system.ErrInvalid)
	}
	return checkStaging(in.Dest)
}

// errDumpFailed ends the file of a dump that failed, which then isn't
// kept.
var errDumpFailed = errors.New("the dump failed")

// DumpOutput is what a dump wrote.
type DumpOutput struct {
	SizeBytes int64 `json:"sizeBytes" doc:"The dump's size, in bytes"`
}

// Dump keeps a database's dump made on the source.
var Dump = agent.Register(agent.Def[DumpInput, DumpOutput]{
	Name:    "migration.Dump",
	Summary: "Dump a source's database",
	Description: "Runs mysqldump or pg_dump on a server a migration imports from, over SSH, and keeps what it prints in a file of " +
		"the migration's staging directory, which the agent writes itself through a view of the directory that follows no link, " +
		"streaming so the dump never passes through memory, and which takes its place only once the dump is whole.",
	Sensitive: true,
	Effects: func(in DumpInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Dest, Detail: "a database's dump"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in DumpInput) (DumpOutput, error) {
		if env.Check {
			return DumpOutput{}, nil
		}
		if err := checkOwn(ctx, env, in.Conn.Addr); err != nil {
			return DumpOutput{}, err
		}
		files := env.System.Files.Beneath(StagingRoot)
		if err := stagingParents(ctx, files, in.Dest); err != nil {
			return DumpOutput{}, err
		}
		if info, err := files.Stat(ctx, in.Dest); err == nil && (info.IsSymlink() || !info.Mode.IsRegular()) {
			return DumpOutput{}, fmt.Errorf("%s isn't a file", in.Dest)
		}
		cl, err := openCall(ctx, env, &in.Conn, nil)
		if err != nil {
			return DumpOutput{}, err
		}
		defer cl.close(ctx)
		// The dump streams into its file through the staging directory's
		// view, which the agent opens itself and follows no link in, and
		// the file takes its place once the dump is whole: one that fails
		// leaves what was there.
		pr, pw := io.Pipe()
		wrote := make(chan error, 1)
		go func() {
			err := files.WriteFrom(ctx, in.Dest, pr, 0o600, system.Owner{})
			// A file that can't be written stops the dump.
			pr.CloseWithError(err)
			wrote <- err
		}()
		prog, args := sshArgs(cl.dir, in.Conn.Port, in.Conn.Password != "", in.Conn.User, in.Conn.Addr, in.Argv)
		out, err := env.System.Exec.Run(ctx, system.Command{
			Path: prog, Args: args, User: User, Env: []string{"HOME=" + cl.dir}, Stdout: pw, StdoutRate: int64(in.BandwidthKiB) << 10,
			Timeout: copyTimeout,
		})
		code, err := exitOf(out, err)
		var failed error
		switch {
		case err != nil:
			failed = err
		case code == unreachable:
			failed = reachError(out.Stderr)
		case code != 0:
			failed = fmt.Errorf("the dump failed (%d): %s", code, trimStderr(out.Stderr))
		}
		if failed != nil {
			pw.CloseWithError(errDumpFailed)
		} else {
			pw.Close()
		}
		switch werr := <-wrote; {
		case werr != nil && !errors.Is(werr, errDumpFailed):
			return DumpOutput{}, fmt.Errorf("the dump couldn't be kept: %w", werr)
		case failed != nil:
			return DumpOutput{}, failed
		}
		info, err := files.Stat(ctx, in.Dest)
		if err != nil {
			return DumpOutput{}, err
		}
		return DumpOutput{SizeBytes: info.Size}, nil
	},
})

// PullMailInput copies a mailbox from an IMAP server into a Maildir in a
// migration's staging directory.
type PullMailInput struct {
	Addr     netip.Addr `json:"addr" doc:"The IMAP server's address, as the panel checked it"`
	Name     string     `json:"name,omitempty" doc:"The server's name: the certificate it shows for it is checked, then the only one the copy takes" example:"mail.example.com"`
	Port     int        `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Its port; 993 when left out, or 143 with STARTTLS"`
	STARTTLS bool       `json:"starttls,omitempty" doc:"Whether it speaks plain IMAP and upgrades"`
	Username string     `json:"username" doc:"The mailbox's user"`
	Password string     `json:"password" doc:"The mailbox's password"`
	// Dest is the Maildir the mail goes to.
	Dest string `json:"dest" doc:"The Maildir the mail goes to, in the migration's staging directory"`
}

var hostNamePattern = lazyregexp.New(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)*[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// Validate implements agent.Input.
func (in PullMailInput) Validate() error {
	switch {
	case !in.Addr.IsValid() || in.Addr.Zone() != "":
		return errors.New("the IMAP server needs an address")
	case in.Name != "" && (len(in.Name) > 253 || !hostNamePattern.MatchString(in.Name)):
		return fmt.Errorf("%q isn't a host name", in.Name)
	case in.Port < 0 || in.Port > 65535:
		return fmt.Errorf("%d isn't a port", in.Port)
	case in.Username == "" || len(in.Username) > 255 || strings.ContainsFunc(in.Username, unicode.IsControl) || strings.HasPrefix(in.Username, "-"):
		return errors.New("the mailbox's user is one line that doesn't start with -")
	case in.Password == "" || len(in.Password) > maxPassword || strings.ContainsFunc(in.Password, unicode.IsControl):
		return errors.New("the mailbox's password is one line of up to 1024 bytes")
	}
	if err := hooks.SourceAddress(in.Addr, nil); err != nil {
		return err
	}
	return checkStaging(in.Dest)
}

// MailStats are what a copy of a mailbox found.
type MailStats struct {
	Messages int `json:"messages" doc:"Messages the Maildir has once the copy is done"`
}

// PullMail copies a mailbox with mbsync.
var PullMail = agent.Register(agent.Def[PullMailInput, MailStats]{
	Name:    "migration.PullMail",
	Summary: "Copy a mailbox from an IMAP server",
	Description: "Copies every folder of a mailbox from another server's IMAP into a Maildir in a migration's staging directory " +
		"with mbsync, as the migration's own user, deleting nothing on either side. Copying again only brings what arrived since. " +
		"mbsync connects to the address the panel checked; with the server's name, the certificate the server shows for it is " +
		"checked with openssl first and then the only one mbsync takes.",
	Sensitive: true,
	Effects: func(in PullMailInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "copy", Target: in.Dest, Source: "imap://" + in.Username}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PullMailInput) (MailStats, error) {
		if env.Check {
			return MailStats{}, nil
		}
		if err := checkOwn(ctx, env, in.Addr); err != nil {
			return MailStats{}, err
		}
		files := env.System.Files.Beneath(StagingRoot)
		if err := stagingParents(ctx, files, in.Dest+"/new"); err != nil {
			return MailStats{}, err
		}
		cl, err := openCall(ctx, env, nil, nil)
		if err != nil {
			return MailStats{}, err
		}
		defer cl.close(ctx)
		spec := IMAPSpec{Addr: in.Addr, Port: in.Port, Username: in.Username, Password: in.Password, STARTTLS: in.STARTTLS, Dest: in.Dest}
		if in.Name != "" {
			cert, err := serverCertificate(ctx, env, in)
			if err != nil {
				return MailStats{}, err
			}
			if err := cl.write(ctx, certFile, cert); err != nil {
				return MailStats{}, fmt.Errorf("preparing the call: %w", err)
			}
			spec.CertFile = cl.dir + "/" + certFile
		}
		if err := cl.write(ctx, mbsyncFile, mbsyncConfig(spec)); err != nil {
			return MailStats{}, fmt.Errorf("preparing the call: %w", err)
		}
		out, err := env.System.Exec.Run(ctx, system.Command{
			Path: programMbsync, Args: []string{"--config", cl.dir + "/" + mbsyncFile, "--quiet", "mail"},
			User: User, Env: []string{"HOME=" + cl.dir}, Timeout: copyTimeout, MaxOutput: 1 << 20,
		})
		code, err := exitOf(out, err)
		if err != nil {
			return MailStats{}, err
		}
		if code != 0 {
			return MailStats{}, fmt.Errorf("copying %s's mail failed: %s", in.Username, trimStderr(out.Stderr))
		}
		return MailStats{Messages: countMaildir(ctx, files, in.Dest)}, nil
	},
})

// certTimeout bounds fetching an IMAP server's certificate.
const certTimeout = time.Minute

// serverCertificate fetches the certificate the IMAP server at the checked
// address shows for its name, once the system's authorities vouch for it
// and the name. mbsync then takes that certificate alone: it connects to
// the address, which the certificate doesn't name.
func serverCertificate(ctx context.Context, env *agent.Env, in PullMailInput) ([]byte, error) {
	out, err := env.System.Exec.Run(ctx, system.Command{
		Path: programOpenSSL, Args: certArgs(in.Addr, in.Port, in.STARTTLS, in.Name),
		User: User, Timeout: certTimeout, MaxOutput: 256 << 10,
	})
	code, err := exitOf(out, err)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("%s at %s didn't show a certificate for its name that this server trusts: %s", in.Name, in.Addr, trimStderr(out.Stderr))
	}
	return ParseServerCertificate(out.Stdout)
}

// countMaildir counts the messages of a Maildir and its folders.
func countMaildir(ctx context.Context, files system.Files, dir string) int {
	n := 0
	var walk func(d string, depth int)
	walk = func(d string, depth int) {
		entries, err := files.ReadDir(ctx, d)
		if err != nil {
			return
		}
		for _, e := range entries {
			name := path.Base(e.Path)
			switch {
			case !e.IsDir() || e.IsSymlink():
				if strings.HasSuffix(path.Dir(e.Path), "/cur") || strings.HasSuffix(path.Dir(e.Path), "/new") {
					n++
				}
			case name == "cur" || name == "new":
				walk(e.Path, depth)
			case strings.HasPrefix(name, ".") && depth == 0:
				walk(e.Path, depth+1)
			}
		}
	}
	walk(dir, 0)
	return n
}

// zoneDirs are where name servers keep zone files that a cutover may
// change on the source, directly within them: not in a directory below,
// such as a chroot's, nor where BIND keeps its configuration and keys.
var zoneDirs = []string{"/var/named/", "/var/lib/bind/", "/var/cache/bind/"}

// bindFiles are the name server's own files in its directories, which no
// zone is written over whatever its name, with those starting with
// named.conf, such as named.conf.local.
var bindFiles = []string{
	"named.conf", "named.ca", "named.root", "named.empty", "named.localhost", "named.loopback", "named.rfc1912.zones",
	"named.root.key", "named.iscdlv.key", "rndc.key", "rndc.conf", "bind.keys", "managed-keys.bind",
}

// ZoneFileNames are the names a zone's file may have on a source: the
// zone's own, or it with .db after it or db. before it.
func ZoneFileNames(zone string) []string { return []string{zone, zone + ".db", "db." + zone} }

// bindFile reports whether a file's name is one of the name server's own.
func bindFile(name string) bool {
	return slices.Contains(bindFiles, name) || strings.HasPrefix(name, "named.conf") ||
		strings.HasPrefix(name, "managed-keys.bind") || strings.HasSuffix(name, ".jnl")
}

var zoneNamePattern = lazyregexp.New(`^([a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// UpdateZoneInput writes a zone file on a source and has its name server
// load it.
type UpdateZoneInput struct {
	Conn Conn   `json:"conn" doc:"How the source is reached"`
	Zone string `json:"zone" doc:"The zone's name" example:"example.com"`
	// Path is the zone's file on the source.
	Path    string `json:"path" doc:"The zone's file on the source: named as the zone, with .db after it or db. before it, directly in /var/named, /var/lib/bind or /var/cache/bind" example:"/var/named/example.com.db"`
	Content []byte `json:"content" doc:"What the file holds"`
}

// Validate implements agent.Input.
func (in UpdateZoneInput) Validate() error {
	if err := in.Conn.Validate(); err != nil {
		return err
	}
	switch {
	case !zoneNamePattern.MatchString(in.Zone):
		return fmt.Errorf("%q isn't a zone's name", in.Zone)
	case !path.IsAbs(in.Path) || path.Clean(in.Path) != in.Path || !slices.Contains(zoneDirs, path.Dir(in.Path)+"/"):
		return fmt.Errorf("%q isn't a zone file where name servers keep them", in.Path)
	case bindFile(path.Base(in.Path)):
		return fmt.Errorf("%s is the name server's own file, not a zone's", in.Path)
	case !slices.Contains(ZoneFileNames(in.Zone), path.Base(in.Path)):
		return fmt.Errorf("%s isn't the file of %s, which is named %s, %s.db or db.%s", in.Path, in.Zone, in.Zone, in.Zone, in.Zone)
	case len(in.Content) == 0 || len(in.Content) > maxZoneFile || !utf8.Valid(in.Content):
		return errors.New("a zone file is text of up to 1 MiB")
	}
	return nil
}

// UpdateZone changes a zone on the source, at a cutover that may.
var UpdateZone = agent.Register(agent.Def[UpdateZoneInput, agent.Result]{
	Name:    "migration.UpdateZone",
	Summary: "Change a zone on a source",
	Description: "Writes a zone file on a server a migration imports from and has its BIND reload the zone, for a cutover that " +
		"lowers the zone's TTLs or points its names at this server while the domain's name servers are still the old ones.",
	Sensitive: true,
	Effects: func(in UpdateZoneInput) []system.Effect {
		return []system.Effect{{Type: system.EffectNetwork, Action: "update", Target: in.Zone, Detail: "on the source, " + in.Path}}
	},
	Run: func(ctx context.Context, env *agent.Env, in UpdateZoneInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectNetwork, Action: "update", Target: in.Zone, Detail: "on the source, " + in.Path}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := replaceFile(ctx, env, &in.Conn, in.Path, in.Content); err != nil {
			return agent.Result{}, err
		}
		out, code, err := runSSH(ctx, env, &in.Conn, []string{"/usr/sbin/rndc", "reload", in.Zone}, nil, 64<<10, runTimeout)
		if err != nil {
			return agent.Result{}, err
		}
		if code != 0 {
			return agent.Result{}, fmt.Errorf("the source's name server didn't load %s: %s", in.Zone, trimStderr(out.Stderr))
		}
		return agent.Changed(effect), nil
	},
})

// newSuffix names the copy of a file on a source that replaces it.
const newSuffix = ".racksail-new"

// replaceFile writes a file on the source as a copy of it beside it, which
// keeps the file's owner and mode, and then renames the copy over it, so
// the name server never reads a file half written.
func replaceFile(ctx context.Context, env *agent.Env, c *Conn, p string, content []byte) error {
	tmp := p + newSuffix
	run := func(argv []string, stdin []byte) error {
		out, code, err := runSSH(ctx, env, c, argv, stdin, 64<<10, runTimeout)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("writing %s on the source failed: %s", p, trimStderr(out.Stderr))
		}
		return nil
	}
	err := run([]string{"/usr/bin/cp", "-p", "--", p, tmp}, nil)
	if err == nil {
		err = run([]string{"/usr/bin/tee", "--", tmp}, content)
	}
	if err == nil {
		err = run([]string{"/usr/bin/mv", "-f", "--", tmp, p}, nil)
	}
	if err != nil {
		_ = run([]string{"/usr/bin/rm", "-f", "--", tmp}, nil)
	}
	return err
}
