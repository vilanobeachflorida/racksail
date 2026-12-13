package databases

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// replicaPasswordPattern is what the password replicas sign in with may
// hold: it goes into SQL and PostgreSQL's connection string as it is.
var replicaPasswordPattern = lazyregexp.New(`^[A-Za-z0-9_-]{16,128}$`)

func checkReplicaPassword(pw string) error {
	if !replicaPasswordPattern.MatchString(pw) {
		return errors.New("the replicas' password is 16 to 128 letters, digits, hyphens and underscores")
	}
	return nil
}

// seedingMark is what the replica mark holds while a replica is seeded.
const seedingMark = "seeding"

// replicates checks that a server's engine keeps replicas.
func replicates(s ServerRef) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if !s.engine().replicates() {
		return fmt.Errorf("%s servers don't keep replicas", s.engine().Title)
	}
	return nil
}

// ReplicationInput is who may follow a server as its replicas.
type ReplicationInput struct {
	Server ServerRef `json:"server" doc:"The server"`
	// Hosts are where the replicas connect from; none lets no replica in
	// any more.
	Hosts    []string `json:"hosts,omitempty" doc:"The addresses its replicas connect from; none lets no replica in any more"`
	Password string   `json:"password,omitempty" doc:"The password its replicas sign in with"`
	Slot     string   `json:"slot,omitempty" doc:"The replication slot a PostgreSQL server keeps its replica's WAL in"`
}

// Validate implements agent.Input.
func (in ReplicationInput) Validate() error {
	if err := replicates(in.Server); err != nil {
		return err
	}
	for _, h := range in.Hosts {
		if _, err := netip.ParseAddr(h); err != nil {
			return fmt.Errorf("replica address %q", h)
		}
	}
	if len(in.Hosts) > 0 {
		if err := checkReplicaPassword(in.Password); err != nil {
			return err
		}
	}
	if in.Server.Engine == enginePostgreSQL && !slotPattern.MatchString(in.Slot) {
		return fmt.Errorf("replication slot %q", in.Slot)
	}
	return nil
}

func replicationEffect(in ReplicationInput) system.Effect {
	if len(in.Hosts) == 0 {
		return system.Effect{Type: system.EffectService, Action: "stop letting replicas in", Target: in.Server.Unit()}
	}
	return system.Effect{Type: system.EffectService, Action: "let replicas in", Target: in.Server.Unit(), Detail: "from " + strings.Join(in.Hosts, ", ")}
}

// EnsureReplication keeps what lets a server's replicas follow it.
var EnsureReplication = agent.Register(agent.Def[ReplicationInput, agent.Result]{
	Name:    "databases.EnsureReplication",
	Summary: "Let a database server's replicas follow it",
	Description: "Keeps the user a server's replicas sign in as, from their addresses alone and over TLS, with what replicating and seeding " +
		"a replica needs, and on PostgreSQL the replication slot that keeps the replica's WAL. With no addresses, the user and the slot go.",
	Sensitive: true,
	Effects:   func(in ReplicationInput) []system.Effect { return []system.Effect{replicationEffect(in)} },
	Run: func(ctx context.Context, env *agent.Env, in ReplicationInput) (agent.Result, error) {
		s := in.Server
		effect := replicationEffect(in)
		up, err := reachable(ctx, env, s)
		if err != nil {
			return agent.Result{}, err
		}
		if !up {
			if len(in.Hosts) == 0 {
				// A server that doesn't run lets no replica in.
				return agent.Unchanged(), nil
			}
			return notRunning(env, s, effect)
		}
		script := ""
		if s.Engine == enginePostgreSQL {
			script, err = postgresReplicationScript(ctx, env, in)
		} else {
			script, err = mysqlReplicationScript(ctx, env, in)
		}
		if err != nil {
			return agent.Result{}, err
		}
		if script == "" {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if _, err := runSQL(ctx, env, s, "", script); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// mysqlReplicaPrivileges are what a MariaDB replica's user may do:
// replicate, and read everything a dump of every database reads, which
// seeds the replica.
const mysqlReplicaPrivileges = "SELECT, RELOAD, LOCK TABLES, SHOW VIEW, EVENT, TRIGGER, REPLICATION SLAVE, BINLOG MONITOR"

// mysqlReplicationScript returns the statements that let a MariaDB
// server's replicas in from their hosts, over TLS, and from no other, or
// "" when nothing changes.
func mysqlReplicationScript(ctx context.Context, env *agent.Env, in ReplicationInput) (string, error) {
	out, err := runSQL(ctx, env, in.Server, "", "SELECT 'replica', Host, ssl_type, Repl_slave_priv FROM mysql.user WHERE User = "+mustString(replicationUser)+";\n")
	if err != nil {
		return "", err
	}
	// have says, by host, whether the user is all it should be there.
	have := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Split(line, "\t"); len(f) == 4 && f[0] == "replica" {
			have[f[1]] = f[2] != "" && f[3] == "Y"
		}
	}
	account := func(host string) string { return mustString(replicationUser) + "@" + mustString(host) }
	var b strings.Builder
	for _, host := range sortedKeys(have) {
		if !slices.Contains(in.Hosts, host) {
			b.WriteString("DROP USER IF EXISTS " + account(host) + ";\n")
		}
	}
	for _, host := range in.Hosts {
		complete, exists := have[host]
		switch {
		case !exists:
			b.WriteString("CREATE USER " + account(host) + " IDENTIFIED BY " + mustString(in.Password) + " REQUIRE SSL;\n")
		case !complete:
			b.WriteString("ALTER USER " + account(host) + " IDENTIFIED BY " + mustString(in.Password) + " REQUIRE SSL;\n")
		default:
			continue
		}
		b.WriteString("GRANT " + mysqlReplicaPrivileges + " ON *.* TO " + account(host) + ";\n")
	}
	if b.Len() == 0 {
		return "", nil
	}
	return mysqlScriptHeader + b.String() + "FLUSH PRIVILEGES;\n", nil
}

// postgresReplicationScript returns the statements that keep a PostgreSQL
// server's replication role and slot, or drop them with no hosts, or ""
// when nothing changes. Which hosts the role signs in from is the server's
// host rules'.
func postgresReplicationScript(ctx context.Context, env *agent.Env, in ReplicationInput) (string, error) {
	slot := mustString(in.Slot)
	out, err := runSQL(ctx, env, in.Server, "", "SELECT 'role', rolreplication FROM pg_roles WHERE rolname = "+mustString(replicationUser)+";\n"+
		"SELECT 'slot', count(*) FROM pg_replication_slots WHERE slot_name = "+slot+";\n")
	if err != nil {
		return "", err
	}
	role, replication, haveSlot := false, false, false
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		switch {
		case len(f) == 2 && f[0] == "role":
			role, replication = true, f[1] == "t"
		case len(f) == 2 && f[0] == "slot":
			haveSlot = f[1] != "0"
		}
	}
	user := pgIdent(replicationUser)
	var b strings.Builder
	if len(in.Hosts) == 0 {
		if haveSlot {
			b.WriteString("SELECT pg_terminate_backend(active_pid) FROM pg_replication_slots WHERE slot_name = " + slot + " AND active_pid IS NOT NULL;\n")
			b.WriteString("SELECT pg_drop_replication_slot(" + slot + ");\n")
		}
		if role {
			b.WriteString("DROP ROLE IF EXISTS " + user + ";\n")
		}
	} else {
		if !role {
			b.WriteString("CREATE ROLE " + user + " LOGIN PASSWORD " + mustString(in.Password) + " CONNECTION LIMIT 5;\n")
		} else if !replication {
			b.WriteString("ALTER ROLE " + user + " PASSWORD " + mustString(in.Password) + ";\n")
		}
		if !replication {
			b.WriteString("ALTER ROLE " + user + " REPLICATION;\n")
		}
		if !haveSlot {
			// The slot keeps WAL from now on, so a replica seeded from it
			// misses none.
			b.WriteString("SELECT pg_create_physical_replication_slot(" + slot + ", true);\n")
		}
	}
	if b.Len() == 0 {
		return "", nil
	}
	return postgresScriptHeader + b.String(), nil
}

// SeedInput seeds a replica from its server.
type SeedInput struct {
	Server ServerRef     `json:"server" doc:"The replica, under its server's name"`
	Source ReplicaSource `json:"source" doc:"The server it follows"`
}

// Validate implements agent.Input.
func (in SeedInput) Validate() error {
	if err := replicates(in.Server); err != nil {
		return err
	}
	// Seeding gives the replica's data to the user it runs as and runs
	// its initializer as them, which is a system user of the replica's
	// own, never an account's.
	if in.Server.dedicated() {
		return errors.New("a replica runs as a user of its own, not as its account's")
	}
	if in.Server.Port <= 0 {
		return errors.New("a replica listens on its server's port")
	}
	if err := in.Source.check(); err != nil {
		return err
	}
	if in.Server.Engine == enginePostgreSQL && in.Source.Slot == "" {
		return errors.New("a PostgreSQL replica follows its server from a replication slot")
	}
	return nil
}

func seedEffect(in SeedInput) system.Effect {
	return system.Effect{Type: system.EffectStorage, Action: "seed", Target: in.Server.DataDir(), Detail: "a replica of " + in.Server.Name + " on " + in.Source.Host, Destructive: true}
}

// SeedReplica seeds a replica anew from its server, over the network.
var SeedReplica = agent.Register(agent.Def[SeedInput, agent.Result]{
	Name:    "databases.SeedReplica",
	Summary: "Seed a database server's replica",
	Description: "Stops a replica and empties its data directory, then copies its server into it over the network, over TLS: a MariaDB " +
		"replica loads a dump of every database with the position it was made at and follows from there by GTID, and a PostgreSQL replica " +
		"is a base backup that streams its server's WAL from its slot. The replica then runs read-only, following its server.",
	Sensitive: true,
	Effects:   func(in SeedInput) []system.Effect { return []system.Effect{seedEffect(in)} },
	Run: func(ctx context.Context, env *agent.Env, in SeedInput) (agent.Result, error) {
		if env.Check {
			return agent.Changed(seedEffect(in)), nil
		}
		if err := seedReplica(ctx, env, in); err != nil {
			// What a seed that broke off left goes, so the replica reads
			// as missing rather than as half a copy.
			if cerr := clearReplica(context.WithoutCancel(ctx), env, in.Server); cerr != nil {
				err = errors.Join(err, cerr)
			}
			return agent.Result{}, err
		}
		return agent.Changed(seedEffect(in)), nil
	},
})

// clearReplica stops a replica and empties its data and logs, keeping
// the directories themselves for the user it runs as.
func clearReplica(ctx context.Context, env *agent.Env, s ServerRef) error {
	if up, err := running(ctx, env, s); err != nil {
		return err
	} else if up {
		if err := env.System.Units.Stop(ctx, s.Unit()); err != nil {
			return err
		}
	}
	files := serverFiles(env)
	if err := files.Remove(ctx, initializedFile(s)); err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	owner := system.Owner{User: s.OSUser(), Group: s.OSUser()}
	for _, dir := range []struct {
		path string
		mode fs.FileMode
	}{{s.DataDir(), 0o700}, {s.LogDir(), 0o750}} {
		if err := files.RemoveAll(ctx, dir.path); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
		if err := files.Mkdir(ctx, dir.path, dir.mode, owner); err != nil {
			return err
		}
	}
	return nil
}

// seedReplica empties a replica and copies its server into it.
func seedReplica(ctx context.Context, env *agent.Env, in SeedInput) error {
	s := in.Server
	files := serverFiles(env)
	// The mark says a seed runs before anything goes, so data left half
	// copied never reads as a replica that took over.
	if err := files.WriteFile(ctx, replicaMark(s), []byte(seedingMark+"\n"), 0o644, system.Owner{}); err != nil {
		return err
	}
	if err := clearReplica(ctx, env, s); err != nil {
		return err
	}
	var err error
	if s.Engine == enginePostgreSQL {
		err = seedPostgres(ctx, env, in)
	} else {
		err = seedMariaDB(ctx, env, in)
	}
	if err != nil {
		return err
	}
	return files.WriteFile(ctx, replicaMark(s), []byte(in.Source.addr()+"\n"), 0o644, system.Owner{})
}

// markInitialized records which engine made a replica's data, as
// InitServer does, so the server takes the data over once it runs there.
func markInitialized(ctx context.Context, env *agent.Env, s ServerRef) error {
	return serverFiles(env).WriteFile(ctx, initializedFile(s), []byte(engineMark(s)+"\n"), 0o644, system.Owner{})
}

// seedMariaDB makes a MariaDB replica's data directory, loads a dump of
// every database of its server, made in one transaction with the GTID
// position it was made at, and follows the server from there. The load
// stays out of the replica's own binary log.
func seedMariaDB(ctx context.Context, env *agent.Env, in SeedInput) error {
	s, src := in.Server, in.Source
	bin := binariesOf(s.Engine, s.Version)
	mkdata := mariadbInit(s)
	mkdata.Timeout, mkdata.Env = 10*time.Minute, bin.env()
	if _, err := env.System.Exec.Run(ctx, mkdata); err != nil {
		return fmt.Errorf("initializing the replica of %s: %w", s.Name, err)
	}
	if err := markInitialized(ctx, env, s); err != nil {
		return err
	}
	if err := env.System.Units.Start(ctx, s.Unit()); err != nil {
		return err
	}
	if err := waitReady(ctx, env, s); err != nil {
		return err
	}
	if err := ensureStaging(ctx, env, s); err != nil {
		return err
	}
	staged := stagingFile(s, "seed")
	defer env.System.Files.Remove(context.WithoutCancel(ctx), staged)
	// The server's certificate is its own, which clients take as it is,
	// as the sites on other servers do.
	dump := system.Command{Path: bin.Dump, Args: []string{
		"--no-defaults", "--host=" + src.Host, "--port=" + strconv.Itoa(src.Port), "--user=" + replicationUser,
		"--ssl", "--skip-ssl-verify-server-cert", "--all-databases", "--gtid", "--master-data=1", "--single-transaction", "--quick",
		"--routines", "--events", "--triggers", "--flush-privileges", "--hex-blob", "--default-character-set=utf8mb4",
		"--ignore-table=mysql.gtid_slave_pos", "--ignore-table=mysql.innodb_index_stats", "--ignore-table=mysql.innodb_table_stats",
		"--result-file=" + staged,
	}, Env: append(bin.env(), "MYSQL_PWD="+src.Password), Timeout: bulkTimeout}
	if _, err := env.System.Exec.Run(ctx, dump); err != nil {
		return fmt.Errorf("dumping %s on %s: %w", s.Name, src.Host, sqlError(s, err))
	}
	load := clientCommand(s, "", nil)
	load.Args = append(load.Args, "--binary-mode", "--sandbox", "--init-command=SET sql_log_bin = 0")
	load.StdinFile, load.Timeout = staged, bulkTimeout
	if _, err := env.System.Exec.Run(ctx, load); err != nil {
		return fmt.Errorf("loading %s into its replica: %w", s.Name, sqlError(s, err))
	}
	_, err := runSQL(ctx, env, s, "", "CHANGE MASTER TO MASTER_HOST = "+mustString(src.Host)+", MASTER_PORT = "+strconv.Itoa(src.Port)+
		", MASTER_USER = "+mustString(replicationUser)+", MASTER_PASSWORD = "+mustString(src.Password)+
		", MASTER_SSL = 1, MASTER_SSL_VERIFY_SERVER_CERT = 0, MASTER_USE_GTID = slave_pos;\nSTART SLAVE;\n")
	return err
}

// standbySignal is the file that has a PostgreSQL server start as a
// replica.
func standbySignal(s ServerRef) string { return s.DataDir() + "/standby.signal" }

// seedPostgres copies a PostgreSQL server into its replica's data
// directory with a base backup, which streams the WAL written meanwhile
// from the replica's slot, and starts the replica, which follows the
// server from the slot.
func seedPostgres(ctx context.Context, env *agent.Env, in SeedInput) error {
	s, src := in.Server, in.Source
	bin := binariesOf(s.Engine, s.Version)
	backup := system.Command{Path: bin.BaseBackup, User: s.OSUser(), Args: []string{
		"--pgdata=" + s.DataDir(), "--host=" + src.Host, "--port=" + strconv.Itoa(src.Port), "--username=" + replicationUser,
		"--no-password", "--wal-method=stream", "--checkpoint=fast", "--slot=" + src.Slot,
	}, Env: []string{"PGPASSWORD=" + src.Password, "PGSSLMODE=require", "PGAPPNAME=" + s.Name}, Timeout: bulkTimeout}
	if _, err := env.System.Exec.Run(ctx, backup); err != nil {
		return fmt.Errorf("copying %s from %s: %w", s.Name, src.Host, sqlError(s, err))
	}
	owner := system.Owner{User: s.OSUser(), Group: s.OSUser()}
	if err := serverFiles(env).WriteFile(ctx, standbySignal(s), nil, 0o600, owner); err != nil {
		return err
	}
	if err := markInitialized(ctx, env, s); err != nil {
		return err
	}
	if err := env.System.Units.Start(ctx, s.Unit()); err != nil {
		return err
	}
	return waitReady(ctx, env, s)
}

// ReplicaOutput is how a replica stands.
type ReplicaOutput struct {
	State string `json:"state" enum:"following,connecting,broken,missing,promoted" doc:"following applies what its server writes; connecting was seeded but doesn't reach its server now; broken stopped following; missing wasn't seeded; promoted took over from its server"`
	// Source is the address and port of the server it follows.
	Source     string `json:"source,omitempty" doc:"The address and port of the server it follows"`
	LagSeconds int64  `json:"lagSeconds,omitempty" doc:"How many seconds behind its server it is"`
	Error      string `json:"error,omitempty" doc:"Why it doesn't follow its server"`
}

// ReadReplica says how a replica stands.
var ReadReplica = agent.Register(agent.Def[ServerInput, ReplicaOutput]{
	Name:        "databases.ReadReplica",
	Summary:     "Read how a database server's replica stands",
	Description: "Says whether a replica follows its server, and how far behind it is, or why it doesn't: it wasn't seeded, it took over, or its replication stopped.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in ServerInput) (ReplicaOutput, error) {
		s := in.Server
		if err := replicates(s); err != nil {
			return ReplicaOutput{}, err
		}
		mark, err := initializedBy(ctx, env, s)
		if err != nil {
			return ReplicaOutput{}, err
		}
		if mark != engineMark(s) {
			return ReplicaOutput{State: capabilities.ReplicaMissing}, nil
		}
		source, err := serverFiles(env).ReadFile(ctx, replicaMark(s), 256)
		if errors.Is(err, system.ErrNotFound) {
			// The data is the server's own here: it took over, or runs here.
			return ReplicaOutput{State: capabilities.ReplicaPromoted}, nil
		}
		if err != nil {
			return ReplicaOutput{}, err
		}
		out := ReplicaOutput{Source: strings.TrimSpace(string(source))}
		if out.Source == seedingMark {
			return ReplicaOutput{State: capabilities.ReplicaMissing}, nil
		}
		up, err := running(ctx, env, s)
		if err != nil {
			return ReplicaOutput{}, err
		}
		if !up {
			out.State, out.Error = capabilities.ReplicaBroken, "the replica isn't running"
			return out, nil
		}
		if s.Engine == enginePostgreSQL {
			err = readPostgresReplica(ctx, env, s, &out)
		} else {
			err = readMariaDBReplica(ctx, env, s, &out)
		}
		if ErrNotRunning.Is(err) {
			out.State, out.Error = capabilities.ReplicaBroken, "the replica isn't answering"
			return out, nil
		}
		return out, err
	},
})

// readMariaDBReplica reads a MariaDB replica's replication threads: both
// run while it follows, and the one that fetches from the server keeps
// trying while it doesn't reach it.
func readMariaDBReplica(ctx context.Context, env *agent.Env, s ServerRef, out *ReplicaOutput) error {
	// The status comes with its column names, and values escaped, so an
	// error message can't break the lines.
	cmd := clientCommand(s, "", []byte("SHOW SLAVE STATUS;\n"))
	cmd.Args = slices.DeleteFunc(cmd.Args, func(a string) bool { return a == "--skip-column-names" || a == "--raw" })
	res, err := env.System.Exec.Run(ctx, cmd)
	if err != nil {
		return sqlError(s, err)
	}
	lines := strings.Split(strings.TrimRight(string(res.Stdout), "\n"), "\n")
	if len(lines) < 2 {
		out.State, out.Error = capabilities.ReplicaBroken, "the replica follows no server"
		return nil
	}
	cols, vals := strings.Split(lines[0], "\t"), strings.Split(lines[1], "\t")
	get := func(name string) string {
		if i := slices.Index(cols, name); i >= 0 && i < len(vals) && vals[i] != "NULL" {
			return unescapeBatch(vals[i])
		}
		return ""
	}
	problem := get("Last_SQL_Error")
	if problem == "" {
		problem = get("Last_IO_Error")
	}
	fetching, applying := get("Slave_IO_Running"), get("Slave_SQL_Running")
	switch {
	case fetching == "Yes" && applying == "Yes":
		out.State = capabilities.ReplicaFollowing
		out.LagSeconds, _ = strconv.ParseInt(get("Seconds_Behind_Master"), 10, 64)
	case fetching == "Connecting" && applying == "Yes":
		out.State, out.Error = capabilities.ReplicaConnecting, problem
	default:
		if problem == "" {
			problem = "the replica stopped following its server"
		}
		out.State, out.Error = capabilities.ReplicaBroken, problem
	}
	return nil
}

// unescapeBatch undoes how the MySQL client escapes values in batch mode.
func unescapeBatch(v string) string {
	if !strings.Contains(v, `\`) {
		return v
	}
	return strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\t`, "\t", `\0`, "\x00").Replace(v)
}

// postgresReplicaQuery reads whether a PostgreSQL server runs as a
// replica, whether it streams from its server, and how far behind it is:
// nothing while it applied all it received, or else since the last
// transaction it applied was written.
const postgresReplicaQuery = "SELECT pg_is_in_recovery(), COALESCE((SELECT status FROM pg_stat_wal_receiver), ''), " +
	"CASE WHEN pg_last_wal_receive_lsn() IS NULL OR pg_last_wal_receive_lsn() = pg_last_wal_replay_lsn() THEN 0 " +
	"ELSE COALESCE(EXTRACT(EPOCH FROM now() - pg_last_xact_replay_timestamp())::bigint, 0) END;\n"

// readPostgresReplica reads a PostgreSQL replica: it follows while its
// WAL receiver streams, and keeps trying while it doesn't reach its server.
func readPostgresReplica(ctx context.Context, env *agent.Env, s ServerRef, out *ReplicaOutput) error {
	res, err := runSQL(ctx, env, s, "", postgresReplicaQuery)
	if err != nil {
		return err
	}
	f := strings.Split(strings.TrimSpace(res), "\t")
	if len(f) != 3 {
		return fmt.Errorf("PostgreSQL described its replication as %q", res)
	}
	switch {
	case f[0] != "t":
		out.State = capabilities.ReplicaPromoted
	case f[1] == "streaming":
		out.State = capabilities.ReplicaFollowing
		out.LagSeconds, _ = strconv.ParseInt(f[2], 10, 64)
	default:
		out.State, out.Error = capabilities.ReplicaConnecting, "the replica doesn't reach its server"
	}
	return nil
}

// Promote has a replica stop following its server and take writes.
var Promote = agent.Register(agent.Def[ServerInput, agent.Result]{
	Name:    "databases.PromoteReplica",
	Summary: "Promote a database server's replica",
	Description: "Has a replica stop following its server and take writes: a MariaDB replica forgets its server and stops being read-only, " +
		"and a PostgreSQL replica is promoted and forgets where it followed from. A replica promoted already is left alone.",
	Effects: func(in ServerInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "promote", Target: in.Server.Unit()}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ServerInput) (agent.Result, error) {
		s := in.Server
		if err := replicates(s); err != nil {
			return agent.Result{}, err
		}
		files := serverFiles(env)
		if _, err := files.Stat(ctx, replicaMark(s)); errors.Is(err, system.ErrNotFound) {
			return agent.Unchanged(), nil
		} else if err != nil {
			return agent.Result{}, err
		}
		effect := system.Effect{Type: system.EffectService, Action: "promote", Target: s.Unit()}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if up, err := reachable(ctx, env, s); err != nil {
			return agent.Result{}, err
		} else if !up {
			return agent.Result{}, ErrNotRunning.New("server", s.Name)
		}
		if s.Engine == enginePostgreSQL {
			recovering, err := runSQL(ctx, env, s, "", "SELECT pg_is_in_recovery();\n")
			if err != nil {
				return agent.Result{}, err
			}
			if strings.TrimSpace(recovering) == "t" {
				done, err := runSQL(ctx, env, s, "", "SELECT pg_promote(true, 60);\n")
				if err != nil {
					return agent.Result{}, err
				}
				if strings.TrimSpace(done) != "t" {
					return agent.Result{}, fmt.Errorf("the replica of %s didn't finish taking over within a minute", s.Name)
				}
			}
			// A server that stopped taking writes for a promotion before
			// its data was copied takes them here.
			if _, err := runSQL(ctx, env, s, "", "ALTER SYSTEM RESET default_transaction_read_only;\nSELECT pg_reload_conf();\n"); err != nil {
				return agent.Result{}, err
			}
			if err := env.System.Files.Beneath(configRoot).Remove(ctx, s.replicaConf()); err != nil && !errors.Is(err, system.ErrNotFound) {
				return agent.Result{}, err
			}
		} else if _, err := runSQL(ctx, env, s, "", "STOP SLAVE;\nRESET SLAVE ALL;\nSET GLOBAL read_only = OFF;\n"); err != nil {
			return agent.Result{}, err
		}
		if err := files.Remove(ctx, replicaMark(s)); err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// HandOver gives a server's data to the user it is to run as, when it
// belongs to another, stopping the server first: the replica of an
// account's server runs as a system user of its own, and once it took
// over, it runs on as the account. The reconcile gives the directories
// themselves to the account next, so this comes before.
var HandOver = agent.Register(agent.Def[ServerInput, agent.Result]{
	Name:    "databases.HandOver",
	Summary: "Give a database server's data to the user it runs as",
	Description: "Stops a server whose data belongs to another user than the one it is to run as, as once the replica of an account's " +
		"server took over, and gives its data and logs to that user, so it starts again as them. A server whose data is its user's is left alone.",
	Effects: func(in ServerInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "take over", Target: in.Server.DataDir(), Detail: "for " + in.Server.OSUser()}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ServerInput) (agent.Result, error) {
		s := in.Server
		files := serverFiles(env)
		owner := system.Owner{User: s.OSUser(), Group: s.OSUser()}
		info, err := files.Stat(ctx, s.DataDir())
		if errors.Is(err, system.ErrNotFound) {
			return agent.Unchanged(), nil
		}
		if err != nil {
			return agent.Result{}, err
		}
		if err := notLinked(info); err != nil {
			return agent.Result{}, err
		}
		if info.Owner == owner.User && info.Group == owner.Group {
			return agent.Unchanged(), nil
		}
		// The server stops only once its user is there to take its data,
		// and is one it may run as.
		if err := checkServerUser(ctx, env, s); err != nil {
			return agent.Result{}, err
		}
		up, err := running(ctx, env, s)
		if err != nil {
			return agent.Result{}, err
		}
		effects := []system.Effect{{Type: system.EffectStorage, Action: "take over", Target: s.DataDir(), Detail: "for " + owner.User}}
		if up {
			effects = append([]system.Effect{{Type: system.EffectService, Action: "stop", Target: s.Unit(), Detail: "to run as " + owner.User}}, effects...)
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if up {
			if err := env.System.Units.Stop(ctx, s.Unit()); err != nil {
				return agent.Result{}, err
			}
		}
		// The data goes last: whose it is says whether this is done.
		for _, dir := range []string{s.LogDir(), s.DataDir()} {
			if err := chownTree(ctx, files, dir, owner); err != nil && !errors.Is(err, system.ErrNotFound) {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effects...), nil
	},
})

// LockInput stops a server taking writes, or lets it again.
type LockInput struct {
	Server ServerRef `json:"server" doc:"The server"`
	Locked bool      `json:"locked,omitempty" doc:"Whether it stops taking writes; false lets it take them again"`
}

// Validate implements agent.Input.
func (in LockInput) Validate() error { return replicates(in.Server) }

// LockOutput is where a server's log stood once it stopped taking writes.
type LockOutput struct {
	Position string `json:"position,omitempty" doc:"Where the server's log stood once it stopped taking writes: a GTID position on MariaDB, a WAL location on PostgreSQL"`
}

// LockWrites stops a server taking writes, so its replica catches up with
// all it wrote before taking over, or lets it take them again.
var LockWrites = agent.Register(agent.Def[LockInput, LockOutput]{
	Name:    "databases.LockWrites",
	Summary: "Stop a database server taking writes, or let it again",
	Description: "Has a server stop taking writes before its replica takes over, and says where its log stood then, which the replica " +
		"catches up to: MariaDB turns read-only, and PostgreSQL starts every transaction read-only and ends the sessions it had. " +
		"Unlocked, it takes writes again.",
	Run: func(ctx context.Context, env *agent.Env, in LockInput) (LockOutput, error) {
		s := in.Server
		if env.Check {
			return LockOutput{}, nil
		}
		if s.Engine == enginePostgreSQL {
			if !in.Locked {
				_, err := runSQL(ctx, env, s, "", "ALTER SYSTEM RESET default_transaction_read_only;\nSELECT pg_reload_conf();\n")
				return LockOutput{}, err
			}
			// Sessions started before the setting took hold end.
			if _, err := runSQL(ctx, env, s, "", "ALTER SYSTEM SET default_transaction_read_only = on;\nSELECT pg_reload_conf();\nSELECT pg_sleep(1);\n"+
				"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid();\n"); err != nil {
				return LockOutput{}, err
			}
			pos, err := runSQL(ctx, env, s, "", "SELECT pg_current_wal_lsn();\n")
			return LockOutput{Position: strings.TrimSpace(pos)}, err
		}
		if !in.Locked {
			_, err := runSQL(ctx, env, s, "", "SET GLOBAL read_only = OFF;\n")
			return LockOutput{}, err
		}
		pos, err := runSQL(ctx, env, s, "", "SET GLOBAL read_only = ON;\nSELECT @@GLOBAL.gtid_binlog_pos;\n")
		return LockOutput{Position: strings.TrimSpace(pos)}, err
	},
})

// maxCatchUpSeconds bounds how long a replica may be waited for.
const maxCatchUpSeconds = 300

// CatchUpInput waits for a replica to reach where its server's log stood.
type CatchUpInput struct {
	Server   ServerRef `json:"server" doc:"The replica"`
	Position string    `json:"position,omitempty" doc:"Where its server's log stood: a GTID position on MariaDB, a WAL location on PostgreSQL"`
	Seconds  int       `json:"seconds" minimum:"1" maximum:"300" doc:"How long it may take"`
}

// Validate implements agent.Input.
func (in CatchUpInput) Validate() error {
	if err := replicates(in.Server); err != nil {
		return err
	}
	if in.Seconds < 1 || in.Seconds > maxCatchUpSeconds {
		return fmt.Errorf("seconds %d", in.Seconds)
	}
	if in.Server.Engine == enginePostgreSQL {
		if !lsnPattern.MatchString(in.Position) {
			return fmt.Errorf("WAL location %q", in.Position)
		}
	} else if !gtidPattern.MatchString(in.Position) {
		return fmt.Errorf("GTID position %q", in.Position)
	}
	return nil
}

// CatchUp waits for a replica to apply all its server wrote up to where
// its log stood.
var CatchUp = agent.Register(agent.Def[CatchUpInput, agent.Result]{
	Name:        "databases.CatchUp",
	Summary:     "Wait for a database server's replica to catch up",
	Description: "Waits until a replica applied all its server wrote up to a position of its log, for as long as it may take, and fails once that is past.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in CatchUpInput) (agent.Result, error) {
		s := in.Server
		behind := fmt.Errorf("the replica of %s didn't reach %s within %d seconds", s.Name, in.Position, in.Seconds)
		if s.Engine != enginePostgreSQL {
			out, err := runSQL(ctx, env, s, "", "SELECT MASTER_GTID_WAIT("+mustString(in.Position)+", "+strconv.Itoa(in.Seconds)+");\n")
			if err != nil {
				return agent.Result{}, err
			}
			if strings.TrimSpace(out) != "0" {
				return agent.Result{}, behind
			}
			return agent.Unchanged(), nil
		}
		deadline := time.Now().Add(time.Duration(in.Seconds) * time.Second)
		for {
			out, err := runSQL(ctx, env, s, "", "SELECT pg_last_wal_replay_lsn() >= "+mustString(in.Position)+"::pg_lsn;\n")
			if err != nil {
				return agent.Result{}, err
			}
			if strings.TrimSpace(out) == "t" {
				return agent.Unchanged(), nil
			}
			if time.Now().After(deadline) {
				return agent.Result{}, behind
			}
			select {
			case <-ctx.Done():
				return agent.Result{}, ctx.Err()
			case <-time.After(time.Second):
			}
		}
	},
})
