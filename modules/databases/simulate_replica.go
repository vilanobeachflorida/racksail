package databases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A simulated replica follows its server as a real one does, over a
// network of simulated machines: a machine is on it at an address once put
// there (simNetwork), and a replica on one reaches a database server of
// another by that address and the server's port. The replica catches up
// whenever it is used, from what its server last saved, signing in as real
// replicas do, with their user, password and TLS, through what the
// server's configuration, host rules and grants let in. A machine that
// isn't on the network reaches no other.

// simNetwork holds the simulated machines on the network, by address.
var simNetwork sync.Map

// simMachineAt returns the simulated machine at an address, or nil.
func simMachineAt(host string) *sim.Machine {
	if v, ok := simNetwork.Load(host); ok {
		return v.(*sim.Machine)
	}
	return nil
}

// simAddressOf returns the address of a simulated machine on the network,
// or "" when it isn't on it.
func simAddressOf(m *sim.Machine) string {
	addr := ""
	simNetwork.Range(func(k, v any) bool {
		if v.(*sim.Machine) == m {
			addr = k.(string)
			return false
		}
		return true
	})
	return addr
}

// simSource is where a simulated replica follows its server, and how it
// signs in there.
type simSource struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	SSL      bool   `json:"ssl,omitempty"`
	Slot     string `json:"slot,omitempty"`
}

// simContent is what replication copies of a simulated server: what it
// holds, not how it runs or replicates.
type simContent struct {
	Databases map[string]*simDB   `json:"databases"`
	Users     map[string]*simUser `json:"users"`
	Grants    map[string]simPrivs `json:"grants"`
	Roles     map[string]*simRole `json:"roles"`
	Members   map[string][]string `json:"members"`
	Start     map[string]string   `json:"start"`
	Owners    map[string]string   `json:"owners,omitempty"`
	Extension bool                `json:"extension,omitempty"`
}

// content returns what a simulated server holds, the same for the same
// contents.
func (st *simState) content() []byte {
	data, err := json.Marshal(simContent{
		Databases: st.Databases, Users: st.Users, Grants: st.Grants, Roles: st.Roles,
		Members: st.Members, Start: st.Start, Owners: st.Owners, Extension: st.Extension,
	})
	if err != nil {
		panic(err)
	}
	return data
}

// setContent has a simulated server hold a copy of content.
func (st *simState) setContent(content []byte) error {
	var c simContent
	if err := json.Unmarshal(content, &c); err != nil {
		return err
	}
	st.Databases, st.Users, st.Grants, st.Roles = c.Databases, c.Users, c.Grants, c.Roles
	st.Members, st.Start, st.Owners, st.Extension = c.Members, c.Start, c.Owners, c.Extension
	if st.Databases == nil {
		st.Databases = map[string]*simDB{}
	}
	for _, db := range st.Databases {
		if db.Tables == nil {
			db.Tables = map[string]*simTable{}
		}
	}
	if st.Users == nil {
		st.Users = map[string]*simUser{}
	}
	if st.Grants == nil {
		st.Grants = map[string]simPrivs{}
	}
	if st.Roles == nil {
		st.Roles = map[string]*simRole{}
	}
	if st.Members == nil {
		st.Members = map[string][]string{}
	}
	if st.Start == nil {
		st.Start = map[string]string{}
	}
	if st.Owners == nil {
		st.Owners = map[string]string{}
	}
	return nil
}

// simGTID is the GTID position of a simulated MariaDB server that took
// seq writes, empty before the first, as MariaDB has it.
func simGTID(seq int64) string {
	if seq == 0 {
		return ""
	}
	return "0-1-" + strconv.FormatInt(seq, 10)
}

// simSeqOfGTID is how many writes a GTID position stands for.
func simSeqOfGTID(pos string) int64 {
	if pos == "" {
		return 0
	}
	_, n, _ := strings.Cut(pos[strings.LastIndex(pos, ",")+1:], "-")
	_, n, _ = strings.Cut(n, "-")
	seq, _ := strconv.ParseInt(n, 10, 64)
	return seq
}

// simLSN is the WAL location of a simulated PostgreSQL server that took
// seq writes.
func simLSN(seq int64) string { return fmt.Sprintf("0/%X", 0x3000000+seq*0x28) }

// simSeqOfLSN is how many writes a WAL location stands for.
func simSeqOfLSN(lsn string) int64 {
	_, low, _ := strings.Cut(lsn, "/")
	n, _ := strconv.ParseInt(low, 16, 64)
	return (n - 0x3000000) / 0x28
}

var simPort = lazyregexp.New(`(?m)^port = '?(\d+)'?$`)

// simServerOnPort finds the database server listening on a port of a
// simulated machine, with its configuration.
func simServerOnPort(ctx context.Context, m *sim.Machine, port int, pg bool) (string, string) {
	entries, err := m.Backend().Files.ReadDir(ctx, configRoot)
	if err != nil {
		return "", ""
	}
	file := "my.cnf"
	if pg {
		file = "postgresql.conf"
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		data, err := m.Backend().Files.ReadFile(ctx, e.Path+"/"+file, 0)
		if err != nil {
			continue
		}
		if match := simPort.FindSubmatch(data); match != nil && string(match[1]) == strconv.Itoa(port) {
			return e.Path[strings.LastIndex(e.Path, "/")+1:], string(data)
		}
	}
	return "", ""
}

// simReach signs in to the server a replica follows, or a copy of it is
// made from, as its replicas do: it returns the server's contents as it
// last saved them, or why it can't be reached, as the engine says.
func simReach(ctx context.Context, m *sim.Machine, src simSource, pg bool) (*simState, string) {
	refused := fmt.Sprintf("Can't connect to server on '%s' (111 \"Connection refused\")", src.Host)
	if pg {
		refused = fmt.Sprintf("connection to server at \"%s\", port %d failed: Connection refused", src.Host, src.Port)
	}
	from, there := simAddressOf(m), simMachineAt(src.Host)
	if from == "" || there == nil {
		return nil, refused
	}
	name, conf := simServerOnPort(ctx, there, src.Port, pg)
	if name == "" {
		return nil, refused
	}
	if st, err := there.Backend().Units.Status(ctx, "racksail-db-"+name+".service"); err != nil || !st.Active() {
		return nil, refused
	}
	st, err := loadState(ctx, there, dataDirOf(name))
	if err != nil {
		return nil, refused
	}
	if pg {
		if !strings.Contains(conf, "\nlisten_addresses = '*'\n") {
			return nil, refused
		}
		if !strings.Contains(conf, "\nssl = 'on'\n") || !src.SSL {
			return nil, "server does not support SSL, but SSL was required"
		}
		hba, _ := there.Backend().Files.ReadFile(ctx, configRoot+"/"+name+"/pg_hba.conf", 0)
		if !slices.Contains(strings.Split(string(hba), "\n"), "hostssl replication "+src.User+" "+from+"/32 "+pgPasswordMethod) {
			return nil, fmt.Sprintf("FATAL:  no pg_hba.conf entry for replication connection from host \"%s\", user \"%s\", SSL encryption", from, src.User)
		}
		u, role := st.Users[src.User], st.Roles[src.User]
		if u == nil || role == nil || !role.Login || u.Password != src.Password {
			return nil, fmt.Sprintf("FATAL:  password authentication failed for user \"%s\"", src.User)
		}
		if !role.Replication {
			return nil, "FATAL:  must be superuser or replication role to start walsender"
		}
		if _, ok := st.Slots[src.Slot]; !ok {
			return nil, fmt.Sprintf("ERROR:  replication slot \"%s\" does not exist", src.Slot)
		}
		return st, ""
	}
	if !strings.Contains(conf, "\nbind_address = *\n") {
		return nil, refused
	}
	if src.SSL && !strings.Contains(conf, "\nssl_cert = ") {
		return nil, "SSL connection error: SSL is required, but the server does not support it"
	}
	key := src.User + "@" + from
	if u := st.Users[key]; u == nil || u.Password != src.Password || (u.SSL && !src.SSL) {
		return nil, fmt.Sprintf("Access denied for user '%s'@'%s' (using password: YES)", src.User, from)
	}
	if !slices.Contains(st.Grants[key]["*"], "REPLICATION SLAVE") {
		return nil, "Access denied; you need (at least one of) the REPLICATION SLAVE privilege(s) for this operation"
	}
	return st, ""
}

// simStandby reports whether a simulated PostgreSQL server starts as a
// replica.
func simStandby(ctx context.Context, m *sim.Machine, dataDir string) (bool, error) {
	_, err := m.Backend().Files.Stat(ctx, dataDir+"/standby.signal")
	if errors.Is(err, system.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

var (
	simConninfo = lazyregexp.New(`(?m)^primary_conninfo = '([^']*)'$`)
	simSlotName = lazyregexp.New(`(?m)^primary_slot_name = '([^']*)'$`)
)

// simReplicaConf reads where a simulated PostgreSQL replica follows its
// server from.
func simReplicaConf(ctx context.Context, m *sim.Machine, name string) simSource {
	data, err := m.Backend().Files.ReadFile(ctx, ServerRef{Name: name}.replicaConf(), 0)
	if err != nil {
		return simSource{}
	}
	var src simSource
	if match := simConninfo.FindSubmatch(data); match != nil {
		for _, kv := range strings.Fields(string(match[1])) {
			k, v, _ := strings.Cut(kv, "=")
			switch k {
			case "host":
				src.Host = v
			case "port":
				src.Port, _ = strconv.Atoi(v)
			case "user":
				src.User = v
			case "password":
				src.Password = v
			case "sslmode":
				src.SSL = v == "require"
			}
		}
	}
	if match := simSlotName.FindSubmatch(data); match != nil {
		src.Slot = string(match[1])
	}
	return src
}

// simFollow has a simulated replica catch up with the server it follows,
// as a real one does all along, and records whether it reached it.
func simFollow(ctx context.Context, m *sim.Machine, name, dir string, st *simState, pg, standby bool) error {
	var src simSource
	switch {
	case pg && standby:
		src = simReplicaConf(ctx, m, name)
	case !pg && st.Source != nil && st.Following:
		src = *st.Source
	default:
		return nil
	}
	from, problem := simReach(ctx, m, src, pg)
	switch {
	case problem != "":
	case from.Seq < st.Applied:
		// The server lost writes its replica applied, which a replica
		// can't follow from.
		problem = "the server is behind its replica"
		if !pg {
			problem = "Got fatal error 1236 from master when reading data from binary log: 'the master is behind its slave'"
			st.Following = false
		}
	case from.Seq > st.Applied:
		if err := st.setContent(from.content()); err != nil {
			return err
		}
		st.Seq, st.Applied = from.Seq, from.Seq
	}
	st.Reached, st.Unreached = problem == "", problem
	return saveState(ctx, m, dir, st)
}

// simFullDump writes every database and user of a server with the
// position it was made at, as a dump of all of them for a replica does.
func simFullDump(st *simState) []byte {
	return fmt.Appendf(nil, "-- Racksail's simulated dump of every database (%s %s)\n-- position %d\n-- content %s\n", st.Engine, st.Version, st.Seq, st.content())
}

var reFullDump = lazyregexp.New(`^-- Racksail's simulated dump of every database \([^)]*\)\n-- position (\d+)\n-- content (.+)\n$`)

// parseFullDump reads a dump simFullDump wrote.
func parseFullDump(dump string) (int64, []byte, bool) {
	match := reFullDump.FindStringSubmatch(dump)
	if match == nil {
		return 0, nil, false
	}
	seq, _ := strconv.ParseInt(match[1], 10, 64)
	return seq, []byte(match[2]), true
}

// simRemoteDump dumps every database of a server on another machine, as
// a replica's seed does.
func simRemoteDump(ctx context.Context, m *sim.Machine, cmd system.Command, host string) (system.Output, error) {
	port, _ := strconv.Atoi(option(cmd.Args, "port"))
	src := simSource{Host: host, Port: port, User: option(cmd.Args, "user"), Password: envOf(cmd, "MYSQL_PWD"), SSL: slices.Contains(cmd.Args, "--ssl")}
	st, problem := simReach(ctx, m, src, false)
	if problem != "" {
		return fail(2, "mariadb-dump: Got error: %s when trying to connect", problem)
	}
	if !slices.Contains(cmd.Args, "--all-databases") {
		return fail(2, "mariadb-dump: the simulated engine dumps every database over the network, or none")
	}
	if !slices.Contains(st.Grants[src.User+"@"+simAddressOf(m)]["*"], "SELECT") {
		return fail(2, "mariadb-dump: Got error: 1044: \"Access denied for user '%s'\" when using LOCK TABLES", src.User)
	}
	return system.Output{}, m.Backend().Files.WriteFile(ctx, option(cmd.Args, "result-file"), simFullDump(st), 0o600, system.Owner{})
}

// simBaseBackup copies a PostgreSQL server on another machine into an
// empty data directory, as pg_basebackup does.
func simBaseBackup(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	dir := option(cmd.Args, "pgdata")
	if dir == "" {
		return fail(1, "pg_basebackup: error: no target directory specified")
	}
	if entries, err := m.Backend().Files.ReadDir(ctx, dir); err == nil && len(entries) > 0 {
		return fail(1, "pg_basebackup: error: directory \"%s\" exists but is not empty", dir)
	}
	port, _ := strconv.Atoi(option(cmd.Args, "port"))
	src := simSource{
		Host: option(cmd.Args, "host"), Port: port, User: option(cmd.Args, "username"), Password: envOf(cmd, "PGPASSWORD"),
		SSL: envOf(cmd, "PGSSLMODE") == "require", Slot: option(cmd.Args, "slot"),
	}
	st, problem := simReach(ctx, m, src, true)
	if problem != "" {
		return fail(1, "pg_basebackup: error: %s", problem)
	}
	if _, version := simEngineOf(cmd.Path); version != st.Version {
		return fail(1, "pg_basebackup: error: incompatible server version %s", st.Version)
	}
	// What ALTER SYSTEM set comes along, as postgresql.auto.conf does.
	cp := newState(st.Engine, st.Version)
	if err := cp.setContent(st.content()); err != nil {
		return system.Output{}, err
	}
	cp.Seq, cp.Applied, cp.ReadOnly = st.Seq, st.Seq, st.ReadOnly
	return system.Output{}, saveState(ctx, m, dir, cp)
}

var (
	reChangeMaster = lazyregexp.New(`MASTER_([A-Z_]+) = ('(?:[^']|'')*'|[A-Za-z0-9_]+)`)
	reGrantAll     = lazyregexp.New(`^GRANT (.+) ON \*\.\* TO (.+)$`)
	reGTIDWait     = lazyregexp.New(`^SELECT MASTER_GTID_WAIT\('([^']*)', (\d+)\)$`)
)

// simSlaveColumns are the columns of SHOW SLAVE STATUS the simulated
// engine answers.
var simSlaveColumns = []string{
	"Slave_IO_State", "Master_Host", "Master_User", "Master_Port", "Slave_IO_Running", "Slave_SQL_Running",
	"Last_IO_Error", "Last_SQL_Error", "Seconds_Behind_Master", "Using_Gtid", "Gtid_IO_Pos",
}

// mysqlReplica answers what replication sends a simulated MariaDB server,
// reporting whether it was such a statement.
func (s *simSession) mysqlReplica(stmt string) (bool, error) {
	st := s.st
	switch {
	case stmt == "SET GLOBAL read_only = ON", stmt == "SET GLOBAL read_only = OFF":
		st.ReadOnly = strings.HasSuffix(stmt, "ON")
	case stmt == "SELECT @@GLOBAL.gtid_binlog_pos":
		s.row(simGTID(st.Seq))
	case strings.HasPrefix(stmt, "SELECT 'replica', Host"):
		user := unquote(reQuoted.FindAllStringSubmatch(stmt, -1)[1][1])
		for _, key := range sortedKeys(st.Users) {
			u, host, _ := strings.Cut(key, "@")
			if u != user {
				continue
			}
			ssl, repl := "", "N"
			if st.Users[key].SSL {
				ssl = "ANY"
			}
			if slices.Contains(st.Grants[key]["*"], "REPLICATION SLAVE") {
				repl = "Y"
			}
			s.row("replica", host, ssl, repl)
		}
	case reGrantAll.MatchString(stmt):
		m := reGrantAll.FindStringSubmatch(stmt)
		acct := reAccount.FindStringSubmatch(m[2])
		key := unquote(acct[1]) + "@" + unquote(acct[2])
		if _, ok := st.Users[key]; !ok {
			return true, fmt.Errorf("unknown user %s", key)
		}
		if st.Grants[key] == nil {
			st.Grants[key] = simPrivs{}
		}
		st.Grants[key]["*"] = strings.Split(m[1], ", ")
	case strings.HasPrefix(stmt, "CHANGE MASTER TO "):
		src := &simSource{}
		for _, kv := range reChangeMaster.FindAllStringSubmatch(stmt, -1) {
			v := kv[2]
			if strings.HasPrefix(v, "'") {
				v = unquote(v[1 : len(v)-1])
			}
			switch kv[1] {
			case "HOST":
				src.Host = v
			case "PORT":
				src.Port, _ = strconv.Atoi(v)
			case "USER":
				src.User = v
			case "PASSWORD":
				src.Password = v
			case "SSL":
				src.SSL = v == "1"
			}
		}
		if st.Following {
			return true, errors.New("this operation cannot be performed as you have a running slave ''; run STOP SLAVE '' first")
		}
		st.Source, st.Reached, st.Unreached = src, false, ""
	case stmt == "START SLAVE":
		if st.Source == nil {
			return true, errors.New("misconfigured slave: MASTER_HOST was not set; fix in config file or with CHANGE MASTER TO")
		}
		st.Following = true
	case stmt == "STOP SLAVE":
		st.Following = false
	case stmt == "RESET SLAVE ALL":
		if st.Following {
			return true, errors.New("this operation cannot be performed as you have a running slave ''; run STOP SLAVE '' first")
		}
		st.Source, st.Reached, st.Unreached = nil, false, ""
	case stmt == "SHOW SLAVE STATUS":
		if st.Source == nil {
			break
		}
		fetching, applying, ioErr, lag := "No", "No", "", "NULL"
		switch {
		case st.Following && st.Reached:
			fetching, applying, lag = "Yes", "Yes", "0"
		case st.Following:
			fetching, applying = "Connecting", "Yes"
			ioErr = fmt.Sprintf("error connecting to master '%s@%s:%d' - retry-time: 60  maximum-retries: 100000  message: %s",
				st.Source.User, st.Source.Host, st.Source.Port, st.Unreached)
		default:
			ioErr = st.Unreached
		}
		if s.columns {
			s.row(anySlice(simSlaveColumns)...)
		}
		vals := []string{"", st.Source.Host, st.Source.User, strconv.Itoa(st.Source.Port), fetching, applying, ioErr, "", lag, "Slave_Pos", simGTID(st.Applied)}
		for i, v := range vals {
			if !s.raw {
				vals[i] = strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\t", `\t`).Replace(v)
			}
		}
		s.row(anySlice(vals)...)
	case reGTIDWait.MatchString(stmt):
		// The replica caught up as the session began, as far as it can.
		if simSeqOfGTID(reGTIDWait.FindStringSubmatch(stmt)[1]) <= st.Applied {
			s.row(0)
		} else {
			s.row(-1)
		}
	default:
		return false, nil
	}
	return true, nil
}

var (
	reReplSlot   = lazyregexp.New(`slot_name = '((?:[^']|'')*)'`)
	reSlotCall   = lazyregexp.New(`^SELECT pg_(create_physical|drop)_replication_slot\('((?:[^']|'')*)'`)
	reReplayWait = lazyregexp.New(`^SELECT pg_last_wal_replay_lsn\(\) >= '([^']*)'::pg_lsn$`)
	reRoleRepl   = lazyregexp.New(`^ALTER ROLE "([^"]+)" REPLICATION$`)
)

// postgresReplica answers what replication sends a simulated PostgreSQL
// server, reporting whether it was such a statement.
func (s *simSession) postgresReplica(stmt string) (bool, error) {
	st := s.st
	tf := func(b bool) string { return map[bool]string{true: "t", false: "f"}[b] }
	switch {
	case strings.HasPrefix(stmt, "SELECT 'role', rolreplication"):
		if r, ok := st.Roles[unquote(reRoleName.FindStringSubmatch(stmt)[1])]; ok {
			s.row("role", tf(r.Replication))
		}
	case strings.HasPrefix(stmt, "SELECT 'slot', count(*)"):
		_, ok := st.Slots[unquote(reReplSlot.FindStringSubmatch(stmt)[1])]
		s.row("slot", map[bool]int{true: 1, false: 0}[ok])
	case reRoleRepl.MatchString(stmt):
		name := reRoleRepl.FindStringSubmatch(stmt)[1]
		r, ok := st.Roles[name]
		if !ok {
			return true, fmt.Errorf("role %q does not exist", name)
		}
		r.Replication = true
	case reSlotCall.MatchString(stmt):
		m := reSlotCall.FindStringSubmatch(stmt)
		name := unquote(m[2])
		_, exists := st.Slots[name]
		switch {
		case m[1] == "drop" && !exists:
			return true, fmt.Errorf("replication slot %q does not exist", name)
		case m[1] == "drop":
			delete(st.Slots, name)
			s.row("")
		case exists:
			return true, fmt.Errorf("replication slot %q already exists", name)
		default:
			if st.Slots == nil {
				st.Slots = map[string]int64{}
			}
			st.Slots[name] = st.Seq
			s.row("(" + name + "," + simLSN(st.Seq) + ")")
		}
	case strings.HasPrefix(stmt, "SELECT pg_is_in_recovery(), COALESCE"):
		status := ""
		if s.standby && st.Reached {
			status = "streaming"
		}
		s.row(tf(s.standby), status, 0)
	case stmt == "SELECT pg_is_in_recovery()":
		s.row(tf(s.standby))
	case stmt == "SELECT pg_promote(true, 60)":
		if !s.standby {
			return true, errors.New("recovery is not in progress")
		}
		s.promote = true
		s.row("t")
	case stmt == "ALTER SYSTEM SET default_transaction_read_only = on", stmt == "ALTER SYSTEM RESET default_transaction_read_only":
		st.ReadOnly = strings.HasPrefix(stmt, "ALTER SYSTEM SET")
	case stmt == "SELECT pg_reload_conf()":
		s.row("t")
	case stmt == "SELECT pg_sleep(1)":
		s.row("")
	case stmt == "SELECT pg_current_wal_lsn()":
		if s.standby {
			return true, errors.New("recovery is in progress")
		}
		s.row(simLSN(st.Seq))
	case reReplayWait.MatchString(stmt):
		if !s.standby {
			s.row("")
			break
		}
		s.row(tf(simSeqOfLSN(reReplayWait.FindStringSubmatch(stmt)[1]) <= st.Applied))
	default:
		return false, nil
	}
	return true, nil
}

// changed reports whether a session changed what its server holds.
func (s *simSession) changed() bool { return !bytes.Equal(s.st.content(), s.before) }

// readOnly reports whether a session's server refuses changes to what it
// holds: a PostgreSQL replica, or a server that starts every transaction
// read-only. MariaDB lets root write whatever read_only says.
func (s *simSession) readOnly() bool { return s.pg && ((s.standby && !s.promote) || s.st.ReadOnly) }

// save saves what a session left its server holding, counting a write
// when it changed.
func (s *simSession) save(ctx context.Context) error {
	if s.changed() {
		s.st.Seq++
	}
	return saveState(ctx, s.m, s.dir, s.st)
}
