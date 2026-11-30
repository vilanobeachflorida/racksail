package databases

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	file := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v (run go test ./modules/databases -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from what is rendered now; run go test ./modules/databases -update after an intended change:\n%s", file, got)
	}
}

// TestRenderConfig keeps every engine's configuration files as golden
// files.
func TestRenderConfig(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  ServerConfig
	}{
		{"mariadb-shared", ServerConfig{Server: ServerRef{Name: "main", Engine: engineMariaDB, Version: "11.8", Port: 3306}, MemoryMB: 1024, SlowQueryMS: 1000}},
		{"mariadb-archive", ServerConfig{Server: ServerRef{Name: "legacy", Engine: engineMariaDB, Version: "10.11", Port: 3307}, SlowQueryMS: 2000}},
		{"mysql-remote", ServerConfig{
			Server: ServerRef{Name: "legacy", Engine: engineMySQL, Version: "8.0", Port: 3307}, Remote: true, MemoryMB: 512, MaxConnections: 300,
			SlowQueryMS: 250, Settings: map[string]string{"max_allowed_packet": "64M", "sql_mode": "STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION"},
		}},
		{"percona-dedicated", ServerConfig{Server: ServerRef{Name: "acme-percona84", Engine: enginePercona, Version: "8.4", Account: "acme", Port: 3308}}},
		{"postgresql-remote", ServerConfig{
			Server: ServerRef{Name: "reports", Engine: enginePostgreSQL, Version: "17", Port: 5432}, Remote: true, MemoryMB: 2048, SlowQueryMS: 500,
			Settings: map[string]string{"work_mem": "16MB"},
			Rules:    []RemoteRule{{Database: "acme_stats", User: "acme_read", Network: "203.0.113.0/24"}, {User: "acme_admin", Network: "2001:db8::/32"}},
		}},
		{"postgresql-socket", ServerConfig{Server: ServerRef{Name: "quiet", Engine: enginePostgreSQL, Version: "16", Account: "acme"}}},
		{"valkey-shared", ServerConfig{Server: ServerRef{Name: "cache", Engine: engineValkey, Version: "8.1", Port: 6379}, MemoryMB: 128, Persistence: "snapshot", Password: "shared-secret"}},
		{"valkey-site", ServerConfig{Server: ServerRef{Name: "cache-0a1b2c3d4e", Engine: engineValkey, Version: "8.1", Account: "acme"}, MemoryMB: 64, Eviction: "allkeys-lfu"}},
		{"mariadb-primary", ServerConfig{
			Server: ServerRef{Name: "main", Engine: engineMariaDB, Version: "11.8", Port: 3306}, Remote: true,
			Replication: &Replication{ID: 1729, Replicas: []string{"10.0.0.13"}},
		}},
		{"mariadb-replica", ServerConfig{
			Server:      ServerRef{Name: "main", Engine: engineMariaDB, Version: "11.8", Port: 3306},
			Replication: &Replication{ID: 4104, Source: &ReplicaSource{Host: "10.0.0.10", Port: 3306, Password: "replica-password-0123456789"}},
		}},
		{"postgresql-primary", ServerConfig{
			Server: ServerRef{Name: "reports", Engine: enginePostgreSQL, Version: "17", Port: 5432}, Remote: true,
			Rules:       []RemoteRule{{Database: "acme_stats", User: "acme_read", Network: "10.0.0.12/32"}},
			Replication: &Replication{ID: 1729, Replicas: []string{"10.0.0.13", "2001:db8::13"}},
		}},
		{"postgresql-replica", ServerConfig{
			Server: ServerRef{Name: "acme-reports", Engine: enginePostgreSQL, Version: "17", Account: "acme", Port: 5433, Replica: true},
			Replication: &Replication{ID: 4104, Source: &ReplicaSource{
				Host: "2001:db8::10", Port: 5433, Password: "replica-password-0123456789", Slot: "racksail_acme_reports",
			}},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			files, err := renderConfig(c.cfg)
			if err != nil {
				t.Fatal(err)
			}
			var b bytes.Buffer
			for _, f := range files {
				b.WriteString("==> " + f.Path + "\n")
				b.Write(f.Content)
			}
			golden(t, "config-"+c.name+".golden", b.Bytes())
		})
	}
}

// TestRenderUnits keeps the servers' and Adminer's units as golden files,
// and checks them as the agent does before it installs them.
func TestRenderUnits(t *testing.T) {
	for _, c := range []struct {
		name   string
		cfg    ServerConfig
		limits system.ResourceLimits
	}{
		{"mariadb-shared", ServerConfig{Server: ServerRef{Name: "main", Engine: engineMariaDB, Version: "11.8", Port: 3306}}, system.ResourceLimits{MemoryMaxBytes: 2 << 30, CPUQuotaPercent: 200}},
		{"mysql-dedicated", ServerConfig{Server: ServerRef{Name: "acme-mysql84", Engine: engineMySQL, Version: "8.4", Account: "acme", Port: 3310}}, system.ResourceLimits{}},
		{"mariadb-archive", ServerConfig{Server: ServerRef{Name: "legacy", Engine: engineMariaDB, Version: "10.11", Port: 3307}}, system.ResourceLimits{}},
		{"percona-shared", ServerConfig{Server: ServerRef{Name: "percona", Engine: enginePercona, Version: "8.0", Port: 3309}}, system.ResourceLimits{MemoryMaxBytes: 1 << 30}},
		{"postgresql-shared", ServerConfig{Server: ServerRef{Name: "reports", Engine: enginePostgreSQL, Version: "17", Port: 5432}}, system.ResourceLimits{}},
		{"valkey-site", ServerConfig{Server: ServerRef{Name: "cache-0a1b2c3d4e", Engine: engineValkey, Version: "8.1", Account: "acme"}}, system.ResourceLimits{}},
		{"memcached-shared", ServerConfig{Server: ServerRef{Name: "memo", Engine: engineMemcached, Version: "1.6", Port: 11211}, MemoryMB: 128, Settings: map[string]string{"threads": "4"}}, system.ResourceLimits{}},
		{"memcached-site", ServerConfig{Server: ServerRef{Name: "cache-memo", Engine: engineMemcached, Version: "1.6", Account: "acme"}}, system.ResourceLimits{}},
		// An account's server's replica runs as a system user of its own,
		// in the servers' slice, under the server's name.
		{"postgresql-replica", ServerConfig{Server: ServerRef{Name: "acme-reports", Engine: enginePostgreSQL, Version: "17", Account: "acme", Port: 5433, Replica: true}}, system.ResourceLimits{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			unit, err := serverUnit(c.cfg, c.limits)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := system.CheckUnitFile(c.cfg.Server.Unit(), unit, system.UnitRules{}); err != nil {
				t.Errorf("the agent would refuse the unit: %v", err)
			}
			golden(t, "unit-"+c.name+".golden", unit)
		})
	}
	unit, err := adminerUnitFile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := system.CheckUnitFile(adminerUnit, unit, system.UnitRules{}); err != nil {
		t.Errorf("the agent would refuse Adminer's unit: %v", err)
	}
	golden(t, "unit-adminer.golden", unit)
	slice, err := sliceUnit()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "unit-slice.golden", slice)
	golden(t, "adminer-index.php.golden", renderAdminerEntry())
	golden(t, "adminer-router.php.golden", []byte(adminerRouter))
}

// TestRenderSQL keeps the statements users and databases are made with as
// golden files, for each engine family.
func TestRenderSQL(t *testing.T) {
	var b strings.Builder
	write := func(title, script string) {
		b.WriteString("==> " + title + "\n" + script)
	}
	write("mysql create database", mysqlScriptHeader+mysqlCreateDatabase("acme_shop", "utf8mb4", "utf8mb4_unicode_ci"))
	hosts, _ := mysqlHosts([]string{"203.0.113.0/24", "198.51.100.7"})
	script, _, err := mysqlUserScript(engineMariaDB, mysqlUserSpec{
		Name: "acme_shop", Hosts: hosts, Password: "it's a secret", MaxConnections: 10, MaxStatementSeconds: 30,
		Grants: map[string]string{"acme_shop": accessAll, "acme_reports": accessReadOnly},
	}, mysqlCurrentUser{Hosts: map[string]mysqlLimits{}, Privileges: map[string]map[string][]string{}})
	if err != nil {
		t.Fatal(err)
	}
	write("mariadb new user", script)
	script, _, err = mysqlUserScript(engineMySQL, mysqlUserSpec{
		Name: "acme_shop", Hosts: []string{"localhost", "127.0.0.1", "::1"}, MaxConnections: 10,
		Grants: map[string]string{"acme_shop": accessAll}, Locked: map[string]bool{"acme_shop": true},
	}, mysqlCurrentUser{
		Hosts:      map[string]mysqlLimits{"localhost": {MaxConnections: 10}, "127.0.0.1": {MaxConnections: 10}, "::1": {MaxConnections: 10}, "10.0.0.5": {}},
		Privileges: map[string]map[string][]string{"localhost": {"acme_shop": mysqlPrivilegesFor(accessAll, false), "acme_old": {"SELECT"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	write("mysql user over its quota", script)
	write("postgresql create database", postgresScriptHeader+postgresCreateRoles("acme_stats")+postgresCreateDatabase("acme_stats")+postgresSetupDatabase("acme_stats"))
	script, _, err = postgresUserScript(postgresUserSpec{
		Name: "acme_app", Password: "it's a secret", MaxConnections: -1, StatementSeconds: 30,
		Grants: map[string]string{"acme_stats": accessAll, "acme_reports": accessReadWrite},
	}, postgresCurrentUser{StartRoles: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	write("postgresql new user", script)
	script, _, err = postgresUserScript(postgresUserSpec{
		Name: "acme_app", MaxConnections: 5, Grants: map[string]string{"acme_stats": accessAll}, Locked: map[string]bool{"acme_stats": true},
	}, postgresCurrentUser{Exists: true, MaxConnections: -1, StatementTimeout: "30s", Roles: []string{"acme_reports__write", "acme_stats__owner", "unrelated"}, StartRoles: map[string]string{"acme_stats": "acme_stats__owner"}})
	if err != nil {
		t.Fatal(err)
	}
	write("postgresql user over its quota", script)
	write("postgresql drop database", postgresDropDatabase("acme_stats"))
	write("postgresql release user", postgresReleaseUser("acme_stats", "acme_app")+postgresDropUser("acme_app"))
	write("mysql drop user", mysqlDropUser("acme_shop", []string{"localhost", "127.0.0.1"}))
	golden(t, "sql.golden", []byte(b.String()))
}
