package databases

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Problem is something that stands in the way of a server moving to
// another engine or version.
type Problem struct {
	// Blocking problems stop the switch; the others are warnings it goes
	// on in spite of when asked.
	Blocking bool   `json:"blocking,omitempty" doc:"Whether the problem stops the switch"`
	Code     string `json:"code" doc:"What the problem is, for translations" example:"aria_tables"`
	Message  string `json:"message" doc:"The problem, in English"`
	Count    int    `json:"count,omitempty" doc:"How many tables, columns or extensions it is about"`
}

// Compatibility is what the check found for a switch.
type Compatibility struct {
	From     string    `json:"from" doc:"The engine and version the server runs"`
	To       string    `json:"to" doc:"The engine and version it would switch to"`
	Problems []Problem `json:"problems" doc:"What stands in the way, blocking problems first"`
}

// Blocked reports whether a blocking problem stops the switch.
func (c Compatibility) Blocked() bool {
	return slices.ContainsFunc(c.Problems, func(p Problem) bool { return p.Blocking })
}

// Summary lists the problems in one line.
func (c Compatibility) Summary(blockingOnly bool) string {
	var parts []string
	for _, p := range c.Problems {
		if !blockingOnly || p.Blocking {
			parts = append(parts, p.Message)
		}
	}
	return strings.Join(parts, "; ")
}

// compatibility checks whether a server with what facts says can move from
// one engine and version to another on a machine of the architecture arch,
// which may be unknown.
func compatibility(fromEngine, fromVersion, toEngine, toVersion string, facts ServerFacts, arch string) Compatibility {
	c := Compatibility{From: engineTitle(fromEngine, fromVersion), To: engineTitle(toEngine, toVersion), Problems: []Problem{}}
	add := func(blocking bool, code, msg string, count int) {
		c.Problems = append(c.Problems, Problem{Blocking: blocking, Code: code, Message: msg, Count: count})
	}
	if err := switchProblem(fromEngine, fromVersion, toEngine, toVersion); err != nil {
		add(true, "family", fmt.Sprintf("%s can't move to %s", c.From, c.To), 0)
		return c
	}
	if fromEngine == toEngine && fromVersion == toVersion {
		add(true, "same", "the server runs "+c.To+" already", 0)
		return c
	}
	// The preview of the switch refuses such a target too; saying so here
	// keeps the check from clearing it.
	if buildFor(ServerRef{Engine: toEngine, Version: toVersion}, arch) != nil {
		add(true, "no_build", fmt.Sprintf("%s has no build for %s servers", c.To, arch), 0)
	}
	if fromEngine == enginePostgreSQL {
		for _, ext := range facts.Extensions {
			if !slices.Contains(contribExtensions, ext) {
				add(false, "extension", fmt.Sprintf("the extension %s has to be installed for PostgreSQL %s before its databases load", ext, toVersion), 1)
			}
		}
		sortProblems(c.Problems)
		return c
	}
	// Storage engines only some MySQL-family engines have.
	for engine, n := range facts.Engines {
		switch {
		case engine == "innodb" || engine == "memory" || engine == "csv" || engine == "blackhole" || engine == "archive":
		case engine == "myisam" || engine == "mrg_myisam":
			add(false, "myisam_tables", fmt.Sprintf("%d MyISAM tables move as they are, without transactions", n), n)
		case engine == "aria" && toEngine != engineMariaDB:
			add(true, "aria_tables", fmt.Sprintf("%d Aria tables need converting to InnoDB first; only MariaDB has Aria", n), n)
		case engine == "columnstore" || engine == "rocksdb" || engine == "spider" || engine == "connect" || engine == "s3" || engine == "sequence":
			if toEngine != engineMariaDB {
				add(true, "engine_"+engine, fmt.Sprintf("%d tables use the %s storage engine, which only MariaDB has", n, engine), n)
			}
		case toEngine == engineMariaDB && (engine == "ndbcluster" || engine == "federated"):
			add(true, "engine_"+engine, fmt.Sprintf("%d tables use the %s storage engine, which MariaDB doesn't have", n, engine), n)
		case engine != "aria":
			add(false, "engine_"+engine, fmt.Sprintf("%d tables use the %s storage engine; check that %s has it", n, engine, c.To), n)
		}
	}
	for feature, n := range facts.Features {
		kind, value, _ := strings.Cut(feature, ":")
		switch {
		case kind == "table_type" && value == "sequence" && toEngine != engineMariaDB:
			add(true, "sequences", fmt.Sprintf("%d sequences need replacing first; only MariaDB has them", n), n)
		case kind == "table_type" && value == "system versioned" && toEngine != engineMariaDB:
			add(true, "system_versioned", fmt.Sprintf("%d system-versioned tables need their history dropped first; only MariaDB keeps it", n), n)
		case kind == "column_type" && (value == "inet6" || value == "inet4" || value == "uuid") && toEngine != engineMariaDB:
			add(true, "column_type_"+value, fmt.Sprintf("%d columns of the %s type need another type first; only MariaDB has it", n, strings.ToUpper(value)), n)
		case kind == "column_type" && value == "json" && toEngine == engineMariaDB:
			add(false, "json_columns", fmt.Sprintf("%d JSON columns become text with a JSON check in MariaDB", n), n)
		case kind == "column_type" && (value == "geometry" || value == "point" || value == "polygon"):
			add(false, "spatial_columns", fmt.Sprintf("%d spatial columns move; check queries that use spatial functions", n), n)
		case kind == "collation" && strings.Contains(value, "uca1400") && toEngine != engineMariaDB:
			add(true, "uca1400_collations", fmt.Sprintf("%d columns use MariaDB's UCA 14.0 collations, which need changing to utf8mb4_unicode_ci first", n), n)
		case kind == "collation" && strings.Contains(value, "_0900_") && toEngine == engineMariaDB && !mariaDBHas0900(toVersion):
			add(true, "0900_collations", fmt.Sprintf("%d columns use MySQL 8's 0900 collations, which MariaDB %s doesn't have", n, toVersion), n)
		}
	}
	if fromEngine == engineMySQL && toEngine == engineMariaDB || fromEngine == enginePercona && toEngine == engineMariaDB {
		add(false, "mysql_to_mariadb", "views and routines written for MySQL 8, such as ones using JSON_TABLE or window functions MariaDB lacks, may need changes", 0)
	}
	if v := majorMinor(toVersion); fromEngine == toEngine && v < majorMinor(fromVersion) {
		add(true, "downgrade", fmt.Sprintf("%s can't go back to the older %s", c.From, c.To), 0)
	}
	sortProblems(c.Problems)
	return c
}

// contribExtensions ship with every PostgreSQL version, so they are there
// after a switch.
var contribExtensions = []string{
	"adminpack", "amcheck", "autoinc", "bloom", "btree_gin", "btree_gist", "citext", "cube", "dblink", "dict_int", "earthdistance",
	"file_fdw", "fuzzystrmatch", "hstore", "insert_username", "intagg", "intarray", "isn", "lo", "ltree", "moddatetime", "pageinspect",
	"pg_buffercache", "pg_freespacemap", "pg_prewarm", "pg_stat_statements", "pg_surgery", "pg_trgm", "pg_visibility", "pg_walinspect",
	"pgcrypto", "pgrowlocks", "pgstattuple", "postgres_fdw", "refint", "seg", "sslinfo", "tablefunc", "tcn", "tsm_system_rows",
	"tsm_system_time", "unaccent", "uuid-ossp", "xml2",
}

// mariaDBHas0900 reports whether a MariaDB version reads MySQL 8's 0900
// collations, which it does from 11.4.5 as aliases.
func mariaDBHas0900(version string) bool { return majorMinor(version) >= 11004 }

// majorMinor orders versions such as 8.4 and 11.8.
func majorMinor(v string) int {
	major, minor, _ := strings.Cut(v, ".")
	a, _ := strconv.Atoi(major)
	b, _ := strconv.Atoi(minor)
	return a*1000 + b
}

// sortProblems puts blocking problems first, then by code.
func sortProblems(p []Problem) {
	sort.SliceStable(p, func(i, j int) bool {
		if p[i].Blocking != p[j].Blocking {
			return p[i].Blocking
		}
		return p[i].Code < p[j].Code
	})
}
