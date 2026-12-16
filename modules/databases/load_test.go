package databases

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestLoadCommandNeverRunsAsTheSuperuser(t *testing.T) {
	for _, tc := range []struct {
		ref    ServerRef
		osUser string
		guard  string
	}{
		{ServerRef{Name: "main", Engine: engineMariaDB, Version: "11.8"}, "nobody", "--sandbox"},
		{ServerRef{Name: "old", Engine: engineMariaDB, Version: "10.11"}, "nobody", "--sandbox"},
		{ServerRef{Name: "my", Engine: engineMySQL, Version: "8.4"}, "nobody", "--system-command=OFF"},
		{ServerRef{Name: "pc", Engine: enginePercona, Version: "8.0", Account: "acme"}, "acme", "--system-command=OFF"},
		{ServerRef{Name: "pg", Engine: enginePostgreSQL, Version: "17"}, "nobody", ""},
	} {
		cmd := loadCommand(tc.ref, "acme_shop", "/var/lib/racksail/databases/main/staging/load.sql", "pw")
		args := strings.Join(cmd.Args, " ")
		if cmd.User != tc.osUser || cmd.StdinFile == "" || len(cmd.Stdin) > 0 {
			t.Errorf("%s runs as %q reading %q", tc.ref.Engine, cmd.User, cmd.StdinFile)
		}
		if strings.Contains(args, "root") || strings.Contains(args, tc.ref.Superuser()) || strings.Contains(args, "source") || strings.Contains(args, "--file") {
			t.Errorf("%s signs in as %s", tc.ref.Engine, args)
		}
		if !strings.Contains(args, loaderName(tc.ref, "acme_shop")) {
			t.Errorf("%s doesn't sign in as the loader: %s", tc.ref.Engine, args)
		}
		if tc.ref.engine().mysqlFamily() && (!slices.Contains(cmd.Args, "--binary-mode") || !slices.Contains(cmd.Args, tc.guard)) {
			t.Errorf("%s leaves the client's commands on: %s", tc.ref.Engine, args)
		}
		if err := cmd.Validate(); err != nil {
			t.Error(err)
		}
		// Neither the loader's client nor root's sends a local file or
		// waits for a password, whatever listens on the socket.
		for _, c := range []system.Command{cmd, clientCommand(tc.ref, "acme_shop", nil), dumpCommand(tc.ref, "acme_shop", "/tmp/x.sql")} {
			guard := "--no-password"
			if tc.ref.engine().mysqlFamily() {
				guard = "--local-infile=0"
			}
			if c.Path != binariesOf(tc.ref.Engine, tc.ref.Version).Dump || !tc.ref.engine().mysqlFamily() {
				if !slices.Contains(c.Args, guard) {
					t.Errorf("%s runs %s without %s", tc.ref.Engine, c.Path, guard)
				}
			}
		}
	}
}

// MariaDB's clients need a server with TLS unless told otherwise, which
// those before version 11.4 aren't, and repeat a statement that fails. psql
// says of one what the rows were that it failed on. None of that is asked
// of the other engines' clients, which don't know the options.
func TestClientsTakeAServerAsItIs(t *testing.T) {
	for _, e := range engines {
		if !e.sql() {
			continue
		}
		for _, v := range e.Versions {
			s := ServerRef{Name: "main", Engine: e.ID, Version: v.Version}
			load, client, dump := loadCommand(s, "acme_shop", "/staging/load.sql", "pw"), clientCommand(s, "acme_shop", nil), dumpCommand(s, "acme_shop", "/staging/x.sql")
			maria := e.ID == engineMariaDB
			for _, c := range []system.Command{load, client, dump} {
				if slices.Contains(c.Args, "--skip-ssl") != maria {
					t.Errorf("%s %s runs %s with %v", e.ID, v.Version, c.Path, c.Args)
				}
			}
			for _, c := range []system.Command{load, client} {
				if slices.Contains(c.Args, "--skip-print-query-on-error") != maria {
					t.Errorf("%s %s runs %s with %v", e.ID, v.Version, c.Path, c.Args)
				}
			}
			if slices.Contains(load.Args, "--set=VERBOSITY=terse") != (e.ID == enginePostgreSQL) {
				t.Errorf("%s %s loads with %v", e.ID, v.Version, load.Args)
			}
		}
	}
}

// What is said of a statement that failed is the client's last error, not
// what it printed before that: notices, and from an older client of
// MariaDB's the statement itself, with the rows it holds.
func TestSQLErrorKeepsToTheError(t *testing.T) {
	maria, pg := ServerRef{Name: "main", Engine: engineMariaDB, Version: "11.8"}, ServerRef{Name: "main", Engine: enginePostgreSQL, Version: "17"}
	for _, tc := range []struct {
		name   string
		ref    ServerRef
		stderr string
		want   string
		down   bool
	}{
		{"a repeated statement", maria, "--------------\nINSERT INTO t VALUES ('ann@example.com',\n'ERROR: no')\n--------------\n\nERROR 1062 (23000) at line 7: Duplicate entry '1' for key 'PRIMARY'\n",
			"MariaDB 11.8: ERROR 1062 (23000) at line 7: Duplicate entry '1' for key 'PRIMARY'", false},
		{"a statement about a missing file", maria, "--------------\nINSERT INTO t VALUES ('No such file or directory')\n--------------\n\nERROR 1146 (42S02) at line 1: Table 'a.t' doesn't exist\n",
			"MariaDB 11.8: ERROR 1146 (42S02) at line 1: Table 'a.t' doesn't exist", false},
		{"an error of more lines", maria, "ERROR 1064 (42000) at line 1: You have an error in your SQL syntax near 'a\nb' at line 2\n",
			"MariaDB 11.8: ERROR 1064 (42000) at line 1: You have an error in your SQL syntax near 'a\nb' at line 2", false},
		{"notices", pg, "NOTICE:  table \"a\" does not exist, skipping\nNOTICE:  table \"b\" does not exist, skipping\nERROR:  type \"geometry\" does not exist at character 31\n",
			"PostgreSQL 17: ERROR:  type \"geometry\" does not exist at character 31", false},
		{"a file's line", pg, "psql:<stdin>:3: NOTICE:  x\npsql:<stdin>:4: ERROR:  relation \"b\" already exists\n", "PostgreSQL 17: psql:<stdin>:4: ERROR:  relation \"b\" already exists", false},
		{"no server", maria, "ERROR 2002 (HY000): Can't connect to local server through socket '/run/x.sock' (2)\n", "Can't connect to local server", true},
		{"no server to dump", maria, "mariadb-dump: Got error: 2002: \"Can't connect to local server through socket '/run/x.sock' (2)\" when trying to connect\n", "mariadb-dump: Got error: 2002", true},
		{"no PostgreSQL server", pg, "psql: error: connection to server on socket \"/run/x/.s.PGSQL.5432\" failed: No such file or directory\n\tIs the server running locally?\n", "connection to server on socket", true},
		{"the client itself", maria, "mariadb: unknown option '--sandbox'\n", "MariaDB 11.8: mariadb: unknown option '--sandbox'", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := sqlError(tc.ref, fmt.Errorf("running it: %w", &system.ExitError{Program: "/usr/bin/client", ExitCode: 1, Stderr: tc.stderr}))
			if ErrNotRunning.Is(err) != tc.down {
				t.Errorf("the server isn't running: %v", err)
			}
			if tc.down {
				if cause := errors.Unwrap(err); cause == nil || !strings.Contains(cause.Error(), tc.want) {
					t.Errorf("a server that isn't running, for %v", cause)
				}
			} else if err.Error() != tc.want {
				t.Errorf("said %q, want %q", err, tc.want)
			}
		})
	}
	if err := sqlError(maria, system.ErrNotInstalled); !errors.Is(err, system.ErrNotInstalled) {
		t.Errorf("a missing client became %v", err)
	}
}

// An import that fails says why, and nothing of what the file holds.
func TestAFailedImportKeepsItsRowsToItself(t *testing.T) {
	for _, engineID := range []string{engineMariaDB, engineMySQL} {
		t.Run(engineID, func(t *testing.T) {
			f := newFixture(t, engineID, "")
			f.writeFile(t, system.AccountDir(f.slug)+"/app.sql", sqlFile(map[string]int{"customers": 2})+"CREATE USER 'x'@'%' IDENTIFIED BY 'open sesame';\n", system.Owner{User: f.slug, Group: f.slug})
			cs, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{action(f.db, Database.Name(), "import", ImportInput{Path: "app.sql"})}})
			if err != nil || cs.State == changeset.StateApplied {
				t.Fatalf("importing a user = %v, %v", cs.State, err)
			}
			f.Settle(t)
			said := string(modulestest.JSON(t, cs))
			if !strings.Contains(said, "CREATE USER privilege") {
				t.Errorf("the import doesn't say why it failed: %s", said)
			}
			if strings.Contains(said, "sesame") || strings.Contains(said, "someone@example.com") {
				t.Errorf("the import repeats the file: %s", said)
			}
		})
	}
}

func TestLoaderNames(t *testing.T) {
	my := loaderName(ServerRef{Engine: engineMySQL}, "acme_a_rather_long_database_name_for_a_shop_xyz")
	if len(my) > 32 || !strings.HasPrefix(my, "racksail_") || checkUserName(my) == nil {
		t.Errorf("MySQL-family loader %q", my)
	}
	if other := loaderName(ServerRef{Engine: engineMySQL}, "acme_other"); other == my {
		t.Error("two databases share a loader")
	}
	if pg := loaderName(ServerRef{Engine: enginePostgreSQL}, "acme_stats"); pg != "acme_stats__load" || isDatabaseRole(pg) {
		t.Errorf("PostgreSQL loader %q", pg)
	}
}

func TestMySQLDefiners(t *testing.T) {
	in := strings.Join([]string{
		"/*!50001 CREATE ALGORITHM=UNDEFINED */",
		"/*!50013 DEFINER=`acme_wp`@`localhost` SQL SECURITY DEFINER */",
		"/*!50001 VIEW `v` AS select 1 */;",
		"/*!50003 CREATE*/ /*!50017 DEFINER=`root`@`%`*/ /*!50003 TRIGGER t BEFORE INSERT ON x FOR EACH ROW SET NEW.a = 1 */;;",
		"CREATE DEFINER='admin'@'10.0.0.%' PROCEDURE p() SELECT 1;",
		"CREATE definer = root@localhost FUNCTION f() RETURNS INT RETURN 1;",
		"CREATE DEFINER=CURRENT_USER() EVENT e ON SCHEDULE EVERY 1 DAY DO SELECT 1;",
		"INSERT INTO posts VALUES ('see DEFINER=`root`@`localhost` here', \"DEFINER=root\", 'it\\'s DEFINER=x');",
		"-- DEFINER=`root`@`localhost` stays in a comment",
		"# DEFINER=root too",
		"/* DEFINER=root and this */ SELECT 1;",
		"SELECT `DEFINER=root` FROM t; SELECT undefiner=1;",
	}, "\n")
	want := strings.Join([]string{
		"/*!50001 CREATE ALGORITHM=UNDEFINED */",
		"/*!50013 DEFINER=CURRENT_USER() SQL SECURITY DEFINER */",
		"/*!50001 VIEW `v` AS select 1 */;",
		"/*!50003 CREATE*/ /*!50017 DEFINER=CURRENT_USER()*/ /*!50003 TRIGGER t BEFORE INSERT ON x FOR EACH ROW SET NEW.a = 1 */;;",
		"CREATE DEFINER=CURRENT_USER() PROCEDURE p() SELECT 1;",
		"CREATE DEFINER=CURRENT_USER() FUNCTION f() RETURNS INT RETURN 1;",
		"CREATE DEFINER=CURRENT_USER() EVENT e ON SCHEDULE EVERY 1 DAY DO SELECT 1;",
		"INSERT INTO posts VALUES ('see DEFINER=`root`@`localhost` here', \"DEFINER=root\", 'it\\'s DEFINER=x');",
		"-- DEFINER=`root`@`localhost` stays in a comment",
		"# DEFINER=root too",
		"/* DEFINER=root and this */ SELECT 1;",
		"SELECT `DEFINER=root` FROM t; SELECT undefiner=1;",
	}, "\n")
	var out bytes.Buffer
	if err := mysqlDefiners(strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != want {
		t.Errorf("definers rewritten as\n%s", out.String())
	}
}

func TestPostgresRestricted(t *testing.T) {
	in := strings.Join([]string{
		`\restrict AbC123`,
		"SET statement_timeout = 0;",
		"COPY public.t (a) FROM stdin;",
		`\restrict notmine`,
		`\.`,
		`\unrestrict AbC123`,
		`\! id`,
		"",
	}, "\n")
	var out bytes.Buffer
	if err := postgresRestricted(strings.NewReader(in), &out, "Key42"); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		`\restrict Key42`,
		"SET statement_timeout = 0;",
		"COPY public.t (a) FROM stdin;",
		`\restrict notmine`,
		`\.`,
		`\! id`,
		"",
	}, "\n")
	if out.String() != want {
		t.Errorf("readied for psql as\n%s", out.String())
	}
	// A line longer than the reader's buffer goes through whole.
	long := strings.Repeat("x", 3<<20)
	out.Reset()
	if err := postgresRestricted(strings.NewReader("SELECT '"+long+"';\n"), &out, "k"); err != nil || out.String() != "\\restrict k\nSELECT '"+long+"';\n" {
		t.Errorf("a long line: %d bytes, %v", out.Len(), err)
	}
}

func TestArchivePlaces(t *testing.T) {
	for p, ok := range map[string]bool{
		"/var/lib/racksail/archives/a1/data/databases/shop.sql": true,
		"/srv/racksail/transfer/shop.sql":                       true,
		"/mnt/racksail/pool/backups/shop.sql":                   true,
		"/var/lib/racksail/secrets/racksail-secrets-key":        false,
		"/var/lib/racksail/state.db":                            false,
		"/var/lib/racksail/state.db-wal":                        false,
		"/etc/racksail/databases/main/my.cnf":                   false,
		"/var/lib/racksail/../racksail-agent/ledger":            false,
	} {
		if _, got := rootOf(p); got != ok {
			t.Errorf("%s may hold dumps: %v", p, got)
		}
	}
}

// TestLoadsStayWithinTheirLimit refuses SQL that decompresses past what a
// load may take before any of it loads.
func TestLoadsStayWithinTheirLimit(t *testing.T) {
	f := newFixture(t, engineMariaDB, "11.8")
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(sqlFile(map[string]int{"posts": 2000}))); err != nil {
		t.Fatal(err)
	}
	zw.Close()
	f.writeFile(t, system.AccountDir(f.slug)+"/big.sql.gz", buf.String(), system.Owner{User: f.slug, Group: f.slug})
	_, ref, err := serverOf(f.ctx, f.Store, f.srv)
	if err != nil {
		t.Fatal(err)
	}
	in := LoadInput{Server: ref, Database: f.dbName(), From: FilePlace{Place: placeAccount, Account: f.slug, Path: "big.sql.gz"}, MaxBytes: int64(buf.Len())}
	if _, err := LoadDump.Call(f.ctx, f.Services.Agent, in, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("loading more SQL than the limit: %v", err)
	}
	if tables := f.state(t, f.name).Databases[f.dbName()].Tables; tables["posts"] != nil {
		t.Errorf("past its limit the load made %v", tables)
	}
	in.MaxBytes = 0
	if _, err := LoadDump.Call(f.ctx, f.Services.Agent, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		account bool
		quota   int64
		want    int64
	}{
		{true, 0, accountSQLBytes},
		{false, 0, maxSQLBytes},
		{true, 1 << 30, 3 << 30},
		{false, 1 << 10, minSQLBytes},
		{true, 1 << 40, maxSQLBytes},
	} {
		if got := sqlLimit(c.account, c.quota); got != c.want {
			t.Errorf("sqlLimit(%v, %d) = %d, want %d", c.account, c.quota, got, c.want)
		}
	}
}

// A load or a copy that replaces what a database holds empties it first,
// as pushing a staging site's database to production does, so previews
// and reviews say it destroys what is there; one that adds to it doesn't.
func TestReplacingADatabasesDataIsDestructive(t *testing.T) {
	f := newFixture(t, engineMariaDB, "11.8")
	_, ref, err := serverOf(f.ctx, f.Store, f.srv)
	if err != nil {
		t.Fatal(err)
	}
	copyID := store.NewID(Database.Info().Prefix)
	f.apply(t, "Create the copy", create(t, Database.Name(), copyID, f.scope, DatabaseSpec{Server: f.srv, Name: f.slug + "_copy"}, nil))
	for _, replace := range []bool{false, true} {
		cp := CopyInput{From: ref, FromDatabase: f.dbName(), To: ref, ToDatabase: f.slug + "_copy", Replace: replace}
		load := LoadInput{Server: ref, Database: f.dbName(), From: FilePlace{Place: placeDumps, Name: "20261206-120000"}, Replace: replace}
		planned, err := agent.PlannedEffects([]agent.Step{CopyDatabase.Step(cp), LoadDump.Step(load)})
		if err != nil {
			t.Fatal(err)
		}
		checked, err := CopyDatabase.Call(f.ctx, f.Services.Agent, cp, agent.CallOptions{Check: true})
		if err != nil {
			t.Fatal(err)
		}
		effects := append(planned, checked.Effects...)
		if len(effects) != 3 {
			t.Fatalf("replacing %v: %+v", replace, effects)
		}
		for _, e := range effects {
			if e.Destructive != replace {
				t.Errorf("replacing %v: %s of %s says destructive %v", replace, e.Action, e.Target, e.Destructive)
			}
		}
	}
}

// FuzzMySQLDefiners checks the definer rewrite reads any SQL without
// failing, leaves SQL without definers as it is, and settles: what it
// rewrote it rewrites to the same again.
func FuzzMySQLDefiners(f *testing.F) {
	for _, s := range []string{
		"CREATE DEFINER=`root`@`%` VIEW v AS SELECT 1;",
		"/*!50017 DEFINER='a'@'b'*/ TRIGGER t",
		"SELECT 'DEFINER=x@y', `definer`, \"d\\\"q\" -- DEFINER=a@b\n# definer=c@d\n",
		"/* DEFINER=z@z */ definer = CURRENT_USER ( ) definer=`a``b`@localhost",
		"DEFINER=`x`y DEFINER=",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, sql []byte) {
		var out bytes.Buffer
		if err := mysqlDefiners(bytes.NewReader(sql), &out); err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(bytes.ToLower(sql), []byte("efiner")) && !bytes.Equal(out.Bytes(), sql) {
			t.Fatalf("%q became %q", sql, out.Bytes())
		}
		var twice bytes.Buffer
		if err := mysqlDefiners(bytes.NewReader(out.Bytes()), &twice); err != nil || !bytes.Equal(twice.Bytes(), out.Bytes()) {
			t.Fatalf("%q became %q, then %q (%v)", sql, out.Bytes(), twice.Bytes(), err)
		}
	})
}

// FuzzPostgresRestricted checks any SQL comes out behind the restricted
// mode's key alone, with nothing else changed but pg_dump's own lines.
func FuzzPostgresRestricted(f *testing.F) {
	for _, s := range []string{
		"\\restrict abc\nSELECT 1;\n\\unrestrict abc\n",
		"COPY t (a) FROM stdin;\n\\restrict x\n\\.\n\\unrestrict y\n",
		"SELECT '\\restrict x';\n\\! ls\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, sql []byte) {
		var out bytes.Buffer
		if err := postgresRestricted(bytes.NewReader(sql), &out, "k3y"); err != nil {
			t.Fatal(err)
		}
		head := "\\restrict k3y\n"
		if !strings.HasPrefix(out.String(), head) || out.Len() > len(head)+len(sql) {
			t.Fatalf("%q became %q", sql, out.String())
		}
		if !bytes.Contains(sql, []byte("restrict")) && out.String() != head+string(sql) {
			t.Fatalf("%q became %q", sql, out.String())
		}
	})
}
