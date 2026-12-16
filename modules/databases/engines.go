package databases

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// Engine ids, as servers name them.
const (
	engineMariaDB    = capabilities.EngineMariaDB
	engineMySQL      = capabilities.EngineMySQL
	enginePercona    = capabilities.EnginePercona
	enginePostgreSQL = capabilities.EnginePostgreSQL
	engineValkey     = capabilities.EngineValkey
	engineMemcached  = capabilities.EngineMemcached
)

// Where an engine's software comes from.
const (
	sourceDebian  = "debian"
	sourcePGDG    = "pgdg"
	sourceArchive = "archive"
)

// engine is a database engine Racksail can run, with the versions it
// offers. Servers of every version run side by side, each with a unit, a
// data directory and a port of its own.
type engine struct {
	ID    string
	Title string
	// Family is what clients speak, which decides which servers a
	// database or a user can move between.
	Family capabilities.DatabaseFamily
	// Upstream is the software's id in the manifest.
	Upstream string
	// Port is the engine's usual port, which the first server of the
	// engine gets.
	Port int
	// Source is where its software comes from.
	Source   string
	Versions []engineVersion
}

// engineVersion is one version of an engine that servers can run.
type engineVersion struct {
	Version string
	// Default is the version new servers of the engine get.
	Default bool
	// Packages install the version, from Debian or the vendor's
	// repository.
	Packages []string
	// Release is the vendor archive of the version, for versions that come
	// as one: every version of MySQL and Percona Server, and the versions
	// of MariaDB Debian doesn't ship.
	Release *release
}

// sourceOf says where an engine version's software comes from.
func (e engine) sourceOf(v engineVersion) string {
	if v.Release != nil {
		return sourceArchive
	}
	return e.Source
}

// architectures lists the machine architectures a version runs on: every
// one Racksail runs on, or those its vendor builds archives for.
func (v engineVersion) architectures() []string {
	if v.Release == nil {
		return slices.Clone(machineArchitectures)
	}
	var out []string
	for _, arch := range machineArchitectures {
		if _, ok := v.Release.Files[arch]; ok {
			out = append(out, arch)
		}
	}
	return out
}

// machineArchitectures are the architectures Racksail runs on, by Go's
// names, as the manifest's hardware lists them.
var machineArchitectures = []string{"amd64", "arm64"}

// engines is every engine and version Racksail offers. MariaDB is the
// default engine of the MySQL family because Debian ships it, and its
// other long-term versions come from MariaDB's own archives; MySQL and
// Percona Server come as the vendors' own builds, and PostgreSQL from the
// PostgreSQL project's repository, each version beside the others.
var engines = []engine{
	{
		ID: engineMariaDB, Title: "MariaDB", Family: capabilities.DatabaseMySQL, Upstream: "mariadb", Port: 3306, Source: sourceDebian,
		Versions: []engineVersion{
			{Version: "11.8", Default: true, Packages: []string{"mariadb-server", "mariadb-client"}},
			{Version: "11.4", Release: releaseOf(engineMariaDB, "11.4")},
			{Version: "10.11", Release: releaseOf(engineMariaDB, "10.11")},
		},
	},
	{
		ID: engineMySQL, Title: "MySQL", Family: capabilities.DatabaseMySQL, Upstream: "mysql", Port: 3306, Source: sourceArchive,
		Versions: []engineVersion{
			{Version: "8.4", Default: true, Release: releaseOf(engineMySQL, "8.4")},
			{Version: "8.0", Release: releaseOf(engineMySQL, "8.0")},
		},
	},
	{
		ID: enginePercona, Title: "Percona Server", Family: capabilities.DatabaseMySQL, Upstream: "percona-server", Port: 3306, Source: sourceArchive,
		Versions: []engineVersion{
			{Version: "8.4", Default: true, Release: releaseOf(enginePercona, "8.4")},
			{Version: "8.0", Release: releaseOf(enginePercona, "8.0")},
		},
	},
	{
		ID: enginePostgreSQL, Title: "PostgreSQL", Family: capabilities.DatabasePostgreSQL, Upstream: "postgresql", Port: 5432, Source: sourcePGDG,
		Versions: []engineVersion{
			{Version: "18", Packages: postgresPackages("18")},
			{Version: "17", Default: true, Packages: postgresPackages("17")},
			{Version: "16", Packages: postgresPackages("16")},
			{Version: "15", Packages: postgresPackages("15")},
			{Version: "14", Packages: postgresPackages("14")},
		},
	},
	{
		ID: engineValkey, Title: "Valkey", Family: capabilities.DatabaseKeyValue, Upstream: "valkey", Port: 6379, Source: sourceDebian,
		Versions: []engineVersion{{Version: "8.1", Default: true, Packages: []string{"valkey-server"}}},
	},
	{
		ID: engineMemcached, Title: "Memcached", Family: capabilities.DatabaseKeyValue, Upstream: "memcached", Port: 11211, Source: sourceDebian,
		Versions: []engineVersion{{Version: "1.6", Default: true, Packages: []string{"memcached"}}},
	},
}

// familyDefaults are the engines a family's databases get when nobody
// names one.
var familyDefaults = map[capabilities.DatabaseFamily]string{
	capabilities.DatabaseMySQL:      engineMariaDB,
	capabilities.DatabasePostgreSQL: enginePostgreSQL,
	capabilities.DatabaseKeyValue:   engineValkey,
}

func postgresPackages(version string) []string {
	return []string{"postgresql-" + version, "postgresql-client-" + version}
}

// engineByID returns an engine.
func engineByID(id string) (engine, bool) {
	i := slices.IndexFunc(engines, func(e engine) bool { return e.ID == id })
	if i < 0 {
		return engine{}, false
	}
	return engines[i], true
}

// version returns one of the engine's versions.
func (e engine) version(v string) (engineVersion, bool) {
	i := slices.IndexFunc(e.Versions, func(ev engineVersion) bool { return ev.Version == v })
	if i < 0 {
		return engineVersion{}, false
	}
	return e.Versions[i], true
}

// defaultVersion returns the version new servers of the engine get.
func (e engine) defaultVersion() engineVersion {
	for _, v := range e.Versions {
		if v.Default {
			return v
		}
	}
	return e.Versions[0]
}

// versions lists the engine's versions, newest first as the catalog has
// them.
func (e engine) versionNames() []string {
	out := make([]string, len(e.Versions))
	for i, v := range e.Versions {
		out[i] = v.Version
	}
	return out
}

// sql reports whether the engine keeps databases and users, rather than
// being a key-value cache.
func (e engine) sql() bool { return e.Family != capabilities.DatabaseKeyValue }

// mysqlFamily reports whether the engine speaks MySQL's protocol.
func (e engine) mysqlFamily() bool { return e.Family == capabilities.DatabaseMySQL }

// replicates reports whether the engine's servers keep replicas on other
// servers of a cluster: MariaDB's by GTID replication, PostgreSQL's by
// streaming replication.
func (e engine) replicates() bool { return e.ID == engineMariaDB || e.ID == enginePostgreSQL }

// engineTitle names an engine and version for people, such as "MariaDB 11.8".
func engineTitle(id, version string) string {
	e, ok := engineByID(id)
	if !ok {
		return id + " " + version
	}
	return e.Title + " " + version
}

// engineIDs lists every engine's id.
func engineIDs() []string {
	out := make([]string, len(engines))
	for i, e := range engines {
		out[i] = e.ID
	}
	return out
}

// checkEngine checks an engine and version and returns them.
func checkEngine(id, version string) (engine, engineVersion, error) {
	e, ok := engineByID(id)
	if !ok {
		return engine{}, engineVersion{}, fmt.Errorf("%q isn't an engine Racksail runs; use %s", id, strings.Join(engineIDs(), ", "))
	}
	v, ok := e.version(version)
	if !ok {
		return engine{}, engineVersion{}, fmt.Errorf("%s comes in versions %s, not %q", e.Title, strings.Join(e.versionNames(), ", "), version)
	}
	return e, v, nil
}

// binaries are the programs of an engine's version.
type binaries struct {
	// Server is the server program, and Init what creates a data
	// directory: the server itself for MySQL and Percona Server.
	Server string
	Init   string
	// Client runs SQL, Dump writes a database as SQL, and Basedir is the
	// version's installation, which MySQL-family servers need to find
	// their files.
	Client  string
	Dump    string
	Basedir string
	// BaseBackup copies a PostgreSQL server over the network, which seeds
	// a replica.
	BaseBackup string
	// Libraries is where a vendor's build finds the libraries Debian
	// names differently from the distributions it was made for; empty for
	// Debian's own builds.
	Libraries string
}

// env is what the version's programs run with.
func (b binaries) env() []string {
	if b.Libraries == "" {
		return nil
	}
	return []string{"LD_LIBRARY_PATH=" + b.Libraries}
}

// binariesOf returns where an engine version's programs are.
func binariesOf(engineID, version string) binaries {
	switch engineID {
	case engineMariaDB:
		debian := binaries{
			Server: "/usr/sbin/mariadbd", Init: "/usr/bin/mariadb-install-db", Client: "/usr/bin/mariadb",
			Dump: "/usr/bin/mariadb-dump", Basedir: "/usr",
		}
		r := releaseOf(engineMariaDB, version)
		if r == nil {
			return debian
		}
		// A version from MariaDB's archives runs its own server, and is
		// administered with Debian's client and dump tool, which speak to
		// every version and don't depend on the libraries the archive's
		// own were built against.
		base := modules.RuntimeDir(r.Upstream, version)
		return binaries{
			Server: base + "/bin/mariadbd", Init: base + "/scripts/mariadb-install-db", Client: debian.Client,
			Dump: debian.Dump, Basedir: base, Libraries: libraryDir(r.Upstream),
		}
	case engineMySQL, enginePercona:
		e, _ := engineByID(engineID)
		base := modules.RuntimeDir(e.Upstream, version)
		return binaries{
			Server: base + "/bin/mysqld", Init: base + "/bin/mysqld", Client: base + "/bin/mysql",
			Dump: base + "/bin/mysqldump", Basedir: base, Libraries: libraryDir(e.Upstream),
		}
	case enginePostgreSQL:
		dir := "/usr/lib/postgresql/" + version + "/bin"
		return binaries{
			Server: dir + "/postgres", Init: dir + "/initdb", Client: dir + "/psql", Dump: dir + "/pg_dump",
			Basedir: path.Dir(dir), BaseBackup: dir + "/pg_basebackup",
		}
	case engineValkey:
		return binaries{Server: "/usr/bin/valkey-server", Client: "/usr/bin/valkey-cli", Basedir: "/usr"}
	case engineMemcached:
		return binaries{Server: "/usr/bin/memcached", Basedir: "/usr"}
	}
	return binaries{}
}

// mysqlLike reports whether a target engine can take a MySQL-family
// server's databases: MariaDB, MySQL and Percona Server move between each
// other.
func mysqlLike(id string) bool {
	e, ok := engineByID(id)
	return ok && e.mysqlFamily()
}
