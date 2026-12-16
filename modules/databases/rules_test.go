package databases

import (
	"context"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestNames(t *testing.T) {
	for name, ok := range map[string]bool{
		"acme_shop": true, "a": true, strings.Repeat("a", 48): true,
		strings.Repeat("a", 49): false, "Acme": false, "1shop": false, "shop-1": false, "shop`": false, "": false,
		"mysql": false, "postgres": false, "template1": false, "pg_shop": false, "acme__owner": false,
	} {
		if err := checkDatabaseName(name); (err == nil) != ok {
			t.Errorf("database %q: %v", name, err)
		}
	}
	for name, ok := range map[string]bool{
		"acme_app": true, strings.Repeat("u", 32): true,
		strings.Repeat("u", 33): false, "root": false, "mariadb_sys": false, "pg_read_all_data": false, "racksail_agent": false,
		"public": false, "a__b": false, "user@host": false, "o'brien": false,
	} {
		if err := checkUserName(name); (err == nil) != ok {
			t.Errorf("user %q: %v", name, err)
		}
	}
	if _, err := sqlString("a\x00b"); err == nil {
		t.Error("a NUL byte was quoted")
	}
	if q, _ := sqlString(`it's \' a test`); q != `'it''s \'' a test'` {
		t.Errorf("quoting: %s", q)
	}
}

func TestRemoteHosts(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.0/24":      "203.0.113.0/255.255.255.0",
		"203.0.113.9/24":      "203.0.113.0/255.255.255.0",
		"10.0.0.0/8":          "10.0.0.0/255.0.0.0",
		"198.51.100.7":        "198.51.100.7",
		"198.51.100.7/32":     "198.51.100.7",
		"::ffff:198.51.100.7": "198.51.100.7",
		"2001:db8::1":         "2001:db8::1",
		"2001:db8::1/128":     "2001:db8::1",
		"2001:db8::/32":       "",
		"db.example.com":      "",
		"%":                   "",
		"10.0.0.0/33":         "",
	} {
		got, err := mysqlHost(in)
		if want == "" {
			if err == nil {
				t.Errorf("%q was taken as %q", in, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	hosts, err := mysqlHosts([]string{"198.51.100.7", "198.51.100.7/32", "127.0.0.1"})
	if err != nil || strings.Join(hosts, " ") != "localhost 127.0.0.1 ::1 198.51.100.7" {
		t.Errorf("hosts: %v %v", hosts, err)
	}
	prefixes, err := remotePrefixes([]string{"203.0.113.9/24", "203.0.113.0/24", "2001:db8::1"})
	if err != nil || len(prefixes) != 2 || prefixes[0].String() != "2001:db8::1/128" || prefixes[1].String() != "203.0.113.0/24" {
		t.Errorf("prefixes: %v %v", prefixes, err)
	}
}

func TestServerSettings(t *testing.T) {
	ref := func(engineID, version string) ServerRef {
		return ServerRef{Name: "main", Engine: engineID, Version: version, Port: 3306}
	}
	for _, c := range []struct {
		name string
		cfg  ServerConfig
		ok   bool
	}{
		{"an allowed setting", ServerConfig{Server: ref(engineMariaDB, "11.8"), Settings: map[string]string{"max_allowed_packet": "64M"}}, true},
		{"a setting off the list", ServerConfig{Server: ref(engineMariaDB, "11.8"), Settings: map[string]string{"local_infile": "ON"}}, false},
		{"a setting that reads as two", ServerConfig{Server: ref(engineMySQL, "8.4"), Settings: map[string]string{"sql_mode": "ANSI\ninit_file=/etc/shadow"}}, false},
		{"a quoted value", ServerConfig{Server: ref(engineMySQL, "8.4"), Settings: map[string]string{"sql_mode": "'ANSI'"}}, false},
		{"PostgreSQL's settings", ServerConfig{Server: ref(enginePostgreSQL, "17"), Settings: map[string]string{"work_mem": "16MB"}}, true},
		{"a MySQL setting on PostgreSQL", ServerConfig{Server: ref(enginePostgreSQL, "17"), Settings: map[string]string{"max_allowed_packet": "64M"}}, false},
		{"PostgreSQL's preload", ServerConfig{Server: ref(enginePostgreSQL, "17"), Settings: map[string]string{"shared_preload_libraries": "evil"}}, false},
		{"Valkey's threads", ServerConfig{Server: ref(engineValkey, "8.1"), Settings: map[string]string{"io-threads": "4"}}, true},
		{"Memcached's threads on Valkey", ServerConfig{Server: ref(engineValkey, "8.1"), Settings: map[string]string{"threads": "4"}}, false},
		{"Valkey's commands", ServerConfig{Server: ref(engineValkey, "8.1"), Settings: map[string]string{"rename-command": "CONFIG"}}, false},
		{"Memcached's threads", ServerConfig{Server: ref(engineMemcached, "1.6"), Settings: map[string]string{"threads": "4"}}, true},
		{"a password with a space", ServerConfig{Server: ref(engineValkey, "8.1"), Password: "two words"}, false},
		{"a persistence mode", ServerConfig{Server: ref(engineValkey, "8.1"), Persistence: "sometimes"}, false},
		{"a rule for a reserved user", ServerConfig{Server: ref(enginePostgreSQL, "17"), Rules: []RemoteRule{{User: "postgres", Network: "10.0.0.0/8"}}}, false},
		{"a rule from a host name", ServerConfig{Server: ref(enginePostgreSQL, "17"), Rules: []RemoteRule{{User: "acme_app", Network: "db.example.com"}}}, false},
		{"an unknown version", ServerConfig{Server: ref(engineMySQL, "5.7")}, false},
	} {
		if err := c.cfg.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}

	// Patches through the configuration points are checked the same way,
	// and may not turn loading files from clients back on.
	services := configServices()
	if len(services) != 2 {
		t.Fatalf("configuration points: %+v", services)
	}
	ctx := context.Background()
	mysql := services[0]
	if err := mysql.Check(ctx, map[string]any{"settings": map[string]any{"max_allowed_packet": "64M"}}); err != nil {
		t.Errorf("an allowed patch: %v", err)
	}
	if err := mysql.Check(ctx, map[string]any{"settings": map[string]any{"init_file": "/tmp/x.sql"}}); err == nil {
		t.Error("a patch set a setting off the list")
	}
	looser := mysql.Invariants[0].Looser
	if !looser(nil, "ON") || !looser("OFF", 1) || looser(nil, "OFF") || looser(nil, nil) {
		t.Error("local_infile's invariant")
	}
	if err := services[1].Check(ctx, map[string]any{"settings": map[string]any{"archive_command": "curl evil"}}); err == nil {
		t.Error("a PostgreSQL patch set a setting off the list")
	}
}

func TestQuotaState(t *testing.T) {
	for _, c := range []struct {
		size, quota    int64
		keep           bool
		percent        int
		warning, write bool
	}{
		{size: 10, quota: 0, percent: 0},
		{size: 79, quota: 100, percent: 79},
		{size: 80, quota: 100, percent: 80, warning: true},
		{size: 99, quota: 100, percent: 99, warning: true},
		{size: 100, quota: 100, percent: 100, write: true},
		{size: 150, quota: 100, keep: true, percent: 150, warning: true},
		{size: 1 << 40, quota: 1, percent: 999, write: true},
	} {
		percent, warning, lock := quotaState(c.size, c.quota, c.keep, 80)
		if percent != c.percent || warning != c.warning || lock != c.write {
			t.Errorf("%d of %d (keep writable %v): %d%% warning %v lock %v", c.size, c.quota, c.keep, percent, warning, lock)
		}
	}
}

func TestCompatibility(t *testing.T) {
	codes := func(c Compatibility) string {
		var out []string
		for _, p := range c.Problems {
			code := p.Code
			if p.Blocking {
				code = "!" + code
			}
			out = append(out, code)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		name     string
		from, to [2]string
		facts    ServerFacts
		want     string
	}{
		{"MariaDB's own tables to MySQL", [2]string{engineMariaDB, "11.8"}, [2]string{engineMySQL, "8.4"},
			ServerFacts{Engines: map[string]int{"innodb": 10, "aria": 2}, Features: map[string]int{"table_type:sequence": 1, "column_type:json": 3, "column_type:inet6": 1}},
			"!aria_tables !column_type_inet6 !sequences"},
		{"MyISAM to MariaDB", [2]string{engineMySQL, "8.0"}, [2]string{engineMariaDB, "11.8"},
			ServerFacts{Engines: map[string]int{"myisam": 4}, Features: map[string]int{"collation:utf8mb4_0900_ai_ci": 6, "column_type:json": 2}},
			"json_columns myisam_tables mysql_to_mariadb"},
		{"MySQL to Percona", [2]string{engineMySQL, "8.0"}, [2]string{enginePercona, "8.4"}, ServerFacts{Engines: map[string]int{"innodb": 5}}, ""},
		{"UCA 14.0 collations to Percona", [2]string{engineMariaDB, "11.8"}, [2]string{enginePercona, "8.4"},
			ServerFacts{Features: map[string]int{"collation:utf8mb4_uca1400_ai_ci": 3}}, "!uca1400_collations"},
		{"back to an older MySQL", [2]string{engineMySQL, "8.4"}, [2]string{engineMySQL, "8.0"}, ServerFacts{}, "!downgrade"},
		{"the same version", [2]string{engineMySQL, "8.4"}, [2]string{engineMySQL, "8.4"}, ServerFacts{}, "!same"},
		{"PostgreSQL upwards", [2]string{enginePostgreSQL, "16"}, [2]string{enginePostgreSQL, "17"},
			ServerFacts{Extensions: []string{"pg_trgm", "postgis"}}, "extension"},
		{"PostgreSQL downwards", [2]string{enginePostgreSQL, "17"}, [2]string{enginePostgreSQL, "16"}, ServerFacts{}, "!family"},
		{"PostgreSQL to MySQL", [2]string{enginePostgreSQL, "17"}, [2]string{engineMySQL, "8.4"}, ServerFacts{}, "!family"},
		{"Valkey to Memcached", [2]string{engineValkey, "8.1"}, [2]string{engineMemcached, "1.6"}, ServerFacts{}, "!family"},
	} {
		got := compatibility(c.from[0], c.from[1], c.to[0], c.to[1], c.facts, "amd64")
		if codes(got) != c.want || got.Blocked() != strings.HasPrefix(c.want, "!") {
			t.Errorf("%s: %q, want %q", c.name, codes(got), c.want)
		}
	}
	// A version its vendor builds nothing of for the machine stops the
	// switch, whatever the databases hold; on a machine not known yet, the
	// install says so.
	for _, c := range []struct {
		from, to   [2]string
		arch, want string
	}{
		{[2]string{engineMySQL, "8.0"}, [2]string{enginePercona, "8.4"}, "arm64", "!no_build"},
		{[2]string{engineMySQL, "8.4"}, [2]string{engineMariaDB, "11.4"}, "arm64", "!no_build mysql_to_mariadb"},
		{[2]string{engineMySQL, "8.0"}, [2]string{engineMySQL, "8.4"}, "arm64", ""},
		{[2]string{engineMySQL, "8.0"}, [2]string{enginePercona, "8.4"}, "", ""},
	} {
		got := compatibility(c.from[0], c.from[1], c.to[0], c.to[1], ServerFacts{}, c.arch)
		if codes(got) != c.want {
			t.Errorf("%s %s to %s %s on %q: %q, want %q", c.from[0], c.from[1], c.to[0], c.to[1], c.arch, codes(got), c.want)
		}
		if c.want != "" && got.Summary(true) != got.To+" has no build for arm64 servers" {
			t.Errorf("the problem says %q", got.Summary(true))
		}
	}
}

func TestCatalog(t *testing.T) {
	for _, e := range engines {
		defaults := 0
		for _, v := range e.Versions {
			if v.Default {
				defaults++
			}
			if (len(v.Packages) == 0) == (v.Release == nil) {
				t.Errorf("%s %s comes from packages or an archive, not both or neither", e.ID, v.Version)
			}
			if v.Release != nil {
				if err := v.Release.check(); err != nil {
					t.Error(err)
				}
				for arch, f := range v.Release.Files {
					for _, u := range []string{f.URL, f.Signature} {
						if u != "" && !strings.HasPrefix(u, "https://") {
							t.Errorf("%s %s for %s is fetched from %s", e.ID, v.Version, arch, u)
						}
					}
				}
				if _, ok := v.Release.Files["amd64"]; !ok {
					t.Errorf("%s %s has no archive for amd64", e.ID, v.Version)
				}
				for arch := range v.Release.Files {
					if !slices.Contains(machineArchitectures, arch) {
						t.Errorf("%s %s has an archive for %s, which Racksail doesn't run on", e.ID, v.Version, arch)
					}
				}
				if got := v.architectures(); len(got) != len(v.Release.Files) {
					t.Errorf("%s %s runs on %v", e.ID, v.Version, got)
				}
			} else if !slices.Equal(v.architectures(), machineArchitectures) {
				t.Errorf("%s %s from packages runs on %v", e.ID, v.Version, v.architectures())
			}
			if b := binariesOf(e.ID, v.Version); b.Server == "" || (e.sql() && (b.Client == "" || b.Dump == "")) {
				t.Errorf("%s %s's programs: %+v", e.ID, v.Version, b)
			}
		}
		if defaults != 1 {
			t.Errorf("%s has %d default versions", e.ID, defaults)
		}
	}
	for name, k := range vendorKeys {
		if !fingerprintPattern.MatchString(k.Fingerprint) || !strings.HasPrefix(k.URL, "https://") || k.Name != name {
			t.Errorf("the vendor key %s: %+v", name, k)
		}
	}
	if releaseOf(engineMySQL, "8.4") == nil || releaseOf(engineMariaDB, "11.8") != nil || releaseOf(engineMariaDB, "11.4") == nil {
		t.Error("finding releases")
	}
}

// TestManifestNamesTheSoftware checks that every engine version installs
// software its manifest describes, from where the manifest says.
func TestManifestNamesTheSoftware(t *testing.T) {
	man := New().Manifest()
	upstream := func(id string) *modules.Upstream {
		for i := range man.Upstream {
			if man.Upstream[i].ID == id {
				return &man.Upstream[i]
			}
		}
		return nil
	}
	want := map[string]string{sourceDebian: "debian", sourcePGDG: "apt-repository", sourceArchive: "vendor-archive"}
	largest := map[string]int64{}
	for _, e := range engines {
		for _, v := range e.Versions {
			id := e.Upstream
			if v.Release != nil {
				id = v.Release.Upstream
			}
			u := upstream(id)
			if u == nil {
				t.Errorf("%s %s installs %s, which the manifest doesn't describe", e.ID, v.Version, id)
				continue
			}
			if u.Source.Type != want[e.sourceOf(v)] {
				t.Errorf("%s %s comes from %s, but the manifest says %s", e.ID, v.Version, e.sourceOf(v), u.Source.Type)
			}
			if v.Release == nil {
				continue
			}
			for arch, f := range v.Release.Files {
				largest[id] = max(largest[id], f.Size)
				if !strings.HasPrefix(f.URL, u.Source.URL) {
					t.Errorf("%s %s for %s comes from %s, but the manifest says %s", e.ID, v.Version, arch, f.URL, u.Source.URL)
				}
			}
		}
	}
	for id, size := range largest {
		if said := int64(upstream(id).DownloadMB) << 20; said < size || said > size+size/10 {
			t.Errorf("the manifest says %s is a download of %d MB, and its largest archive has %d bytes", id, said>>20, size)
		}
	}
	libs := upstream("engine-libraries")
	if libs == nil {
		t.Fatal("the manifest doesn't describe the vendors' libraries")
	}
	for _, p := range engineLibraries {
		allowed := false
		for _, pattern := range libs.Source.Packages {
			if ok, _ := path.Match(pattern, p); ok && pattern != p {
				allowed = true
			}
		}
		if !allowed {
			t.Errorf("%s isn't named by a pattern, so removing the module would uninstall it from under other software", p)
		}
	}
}

// TestVendorKeys checks that only the pinned key is trusted on a real
// server, and on a simulated one the simulation's own key besides.
func TestVendorKeys(t *testing.T) {
	linux := &agent.Env{System: &system.Backend{Name: "linux"}}
	simulated := &agent.Env{System: &system.Backend{Name: "sim"}}
	mysql := vendorKeys["mysql"]
	if trusted(linux, mysql, strings.Repeat("0", 40)) || trusted(linux, mysql, vendorKeys["pgdg"].Fingerprint) {
		t.Error("another key was trusted")
	}
	if !trusted(linux, mysql, mysql.Fingerprint) || !trusted(simulated, mysql, mysql.Fingerprint) {
		t.Error("the pinned key wasn't trusted")
	}
	fp, err := fingerprintOf(simVendor.armored)
	if err != nil || fp != simVendor.fingerprint || !fingerprintPattern.MatchString(fp) {
		t.Errorf("the simulation's key: %q %v", fp, err)
	}
	if trusted(linux, mysql, simVendor.fingerprint) || !trusted(simulated, mysql, simVendor.fingerprint) {
		t.Error("the simulation's key is trusted where it shouldn't be, or not where it should")
	}
	if trusted(simulated, mysql, strings.Repeat("A", 40)) {
		t.Error("a simulated server trusted a key that is neither the vendor's nor the simulation's")
	}
	if _, err := fingerprintOf([]byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nnot a key\n-----END PGP PUBLIC KEY BLOCK-----\n")); err == nil {
		t.Error("garbage read as a key")
	}
}

func TestAdminerTickets(t *testing.T) {
	expires := time.Now().Add(ticketLifetime).Unix()
	for _, c := range []struct {
		ref  ServerRef
		want string
	}{
		{ServerRef{Name: "main", Engine: engineMariaDB, Version: "11.8", Port: 3306}, "localhost:/run/racksail-db/main/mysqld.sock"},
		{ServerRef{Name: "acme-mysql84", Engine: engineMySQL, Version: "8.4", Account: "acme", Port: 3310}, "127.0.0.1:3310"},
		{ServerRef{Name: "reports", Engine: enginePostgreSQL, Version: "17", Port: 5433}, "/run/racksail-db/reports:5433"},
		{ServerRef{Name: "acme-pg17", Engine: enginePostgreSQL, Version: "17", Account: "acme", Port: 5434}, "127.0.0.1:5434"},
	} {
		driver, server := adminerServer(c.ref)
		if server != c.want {
			t.Errorf("Adminer reaches %s at %q, want %q", c.ref.Name, server, c.want)
		}
		in := TicketInput{ID: strings.Repeat("A", 43), Driver: driver, Server: server, Username: "acme_app", Password: "secret", Database: "acme_shop", Expires: expires}
		if err := in.Validate(); err != nil {
			t.Errorf("a ticket for %s: %v", c.ref.Name, err)
		}
	}
	bad := TicketInput{ID: strings.Repeat("A", 43), Driver: "server", Server: "db.example.com:3306", Username: "acme_app", Password: "secret", Database: "acme_shop", Expires: expires}
	if bad.Validate() == nil {
		t.Error("a ticket sent Adminer to another host")
	}
	bad.Server, bad.Expires = "127.0.0.1:3306", time.Now().Add(time.Hour).Unix()
	if bad.Validate() == nil {
		t.Error("a ticket lasts an hour")
	}
}

func TestDerivedID(t *testing.T) {
	from := store.NewID("site")
	a, b := derivedID("db", from, "wordpress"), derivedID("db", from, "wordpress")
	if a != b || a == derivedID("db", from, "matomo") || a == derivedID("dbuser", from, "wordpress") || a == derivedID("db", store.NewID("site"), "wordpress") {
		t.Errorf("derived IDs: %s %s", a, b)
	}
	if !strings.HasPrefix(string(a), "db") {
		t.Errorf("%s doesn't name its kind", a)
	}
}

// TestHints checks that the assistant's hints name the module's kinds and
// their actions, and that every action has one.
func TestHints(t *testing.T) {
	hinted := map[string]bool{}
	for _, h := range New().Hints() {
		i := slices.IndexFunc(kinds, func(k store.Kind) bool { return k.Info().Name == h.Kind })
		if i < 0 {
			t.Errorf("a hint is about %q, which isn't one of the module's kinds", h.Kind)
			continue
		}
		if h.Description == "" || len(h.Examples) == 0 {
			t.Errorf("the hint about %s %s has no description or examples", h.Kind, h.Action)
		}
		if h.Action != "" {
			if !slices.ContainsFunc(kinds[i].Info().Actions, func(a store.Action) bool { return a.Name == h.Action }) {
				t.Errorf("a hint is about %s's action %q, which it doesn't have", h.Kind, h.Action)
			}
			hinted[h.Kind+" "+h.Action] = true
		}
	}
	for _, k := range kinds {
		for _, a := range k.Info().Actions {
			if !hinted[k.Info().Name+" "+a.Name] {
				t.Errorf("%s's action %s has no hint", k.Info().Name, a.Name)
			}
		}
	}
}
