package capabilities

import (
	"context"
	"errors"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Databases is databases.provisioning: a database and its user made for a
// site or an app, on a database server of the engine it needs, which is
// installed the first time one is asked for. The databases module provides
// it; web, containers and migration use it.
var Databases = Define[DatabaseProvisioning](Info{
	Name: "databases.provisioning", Title: "Database provisioning",
	Description: "Makes a database with its user for a site or an app, on a server of the engine it needs, and says how to connect to it.",
})

// DatabaseProvisioning makes databases for the resources that need them.
type DatabaseProvisioning interface {
	// Engines lists the engines and versions databases can be made with on
	// this server: those running, and those that would be installed on
	// first use.
	Engines(ctx context.Context, rd store.Reader) ([]DatabaseEngine, error)
	// Provision returns the changes that make a database and a user who
	// may use it for an owner, on the shared server of the engine asked
	// for or the account's own, starting one when there is none. The
	// user's password is generated and kept by the databases module, so
	// the changes carry no secret values and a modify hook can contribute
	// them. Asking again for the same owner and name changes what is there.
	Provision(ctx context.Context, rd store.Reader, req DatabaseRequest) (DatabasePlan, error)
	// Release returns the changes that remove the databases and users made
	// for an owner, with their data.
	Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error)
	// Connection says how an owner's processes reach a database: where its
	// server listens and as whom.
	Connection(ctx context.Context, rd store.Reader, database store.ID) (DatabaseConnection, error)
}

// DatabaseCopies is what databases.provisioning also does when it can copy
// one database's tables and data into another, as a staging site's
// database is filled from production's and pushed back to it.
type DatabaseCopies interface {
	// CopySteps returns the steps that replace what the database to holds
	// with a copy of what from holds. Both are databases of the same family
	// on database servers of the same machine; to keeps its users and
	// settings, and is emptied only once from's dump has been read whole.
	CopySteps(ctx context.Context, rd store.Reader, from, to store.ID) ([]agent.Step, error)
}

// DatabaseFamily is what clients speak to a database engine.
type DatabaseFamily string

// Database families.
const (
	// DatabaseMySQL is spoken by MariaDB, MySQL and Percona Server.
	DatabaseMySQL      DatabaseFamily = "mysql"
	DatabasePostgreSQL DatabaseFamily = "postgresql"
	// DatabaseKeyValue is Valkey and Memcached, used as object caches.
	DatabaseKeyValue DatabaseFamily = "keyvalue"
)

// Database engines.
const (
	EngineMariaDB    = "mariadb"
	EngineMySQL      = "mysql"
	EnginePercona    = "percona"
	EnginePostgreSQL = "postgresql"
	EngineValkey     = "valkey"
	EngineMemcached  = "memcached"
)

// DatabaseEngine is an engine and version databases can be made with.
type DatabaseEngine struct {
	// Engine is mariadb, mysql, percona, postgresql, valkey or memcached.
	Engine  string         `json:"engine" enum:"mariadb,mysql,percona,postgresql,valkey,memcached" doc:"The database engine"`
	Family  DatabaseFamily `json:"family" enum:"mysql,postgresql,keyvalue" doc:"What its clients speak"`
	Version string         `json:"version" doc:"The engine's version" example:"11.4"`
	// Installed says a server of it runs already; otherwise making a
	// database installs it.
	Installed bool `json:"installed" doc:"Whether a server of the engine runs already; otherwise the first database installs it"`
	// Default is the engine and version a family's databases get when the
	// request names neither.
	Default bool `json:"default,omitempty" doc:"Whether databases of its family get it when no engine is asked for"`
}

// DatabaseRequest asks for a database.
type DatabaseRequest struct {
	Owner Owner
	// Name tells the owner's databases apart and names the database, such
	// as "wordpress"; the provider makes the real name unique on the
	// server, as hosting panels do with the account's name in front.
	Name string
	// Family alone takes the server's default engine of the family;
	// Engine and Version choose one.
	Family  DatabaseFamily
	Engine  string
	Version string
	// Server is the cluster server the owner runs on, when the caller
	// knows it; the account's is taken otherwise. A shared server there is
	// preferred, and the owner reaches one on another server over the
	// network, from there alone.
	Server store.ID
	// Dedicated asks for a server of the account's own rather than the
	// shared one, as plans with their own database server have.
	Dedicated bool
	// Charset is the default character set, such as utf8mb4; the engine's
	// default when empty.
	Charset string
}

// DatabasePlan is what Provision answers.
type DatabasePlan struct {
	Changes []changeset.Change
	// Database and User are the resources that will hold the database and
	// its user, with IDs chosen up front so the owner's spec can name them.
	Database store.ID
	User     store.ID
	// Connection is what Connection will answer once the changes apply.
	Connection DatabaseConnection
}

// DatabaseConnection says how to reach a database.
type DatabaseConnection struct {
	Engine  string         `json:"engine" doc:"The database engine"`
	Family  DatabaseFamily `json:"family" enum:"mysql,postgresql,keyvalue" doc:"What its clients speak"`
	Version string         `json:"version" doc:"The engine's version"`
	// Host and Port are where the server listens for the owner, or Socket
	// when the owner runs on the same server.
	Host   string `json:"host,omitempty" doc:"The address the database server listens on for the owner"`
	Port   int    `json:"port,omitempty" doc:"The port the database server listens on"`
	Socket string `json:"socket,omitempty" doc:"The Unix socket the database server listens on, for owners on the same server"`
	// TLS says the owner connects over TLS, which the server asks of
	// clients on other machines, as an owner on another server of a
	// cluster is.
	TLS bool `json:"tls,omitempty" doc:"Whether the owner must connect over TLS, as it does to a database server on another server"`
	// Database is the database's name on the server, and Username its
	// user's.
	Database string `json:"database" doc:"The database's name on the server"`
	Username string `json:"username,omitempty" doc:"The user the owner connects as"`
	// Password refers to the user's password, which the owner's reconciler
	// resolves with its request's Secrets when it writes the password into
	// the app's configuration, and never copies into a spec.
	Password secrets.Ref `json:"password,omitempty" doc:"A reference to the user's password, resolved where it's used"`
}

// DatabaseReplicas is what databases.provisioning also does when its
// database servers can keep a replica on another server of a cluster, as
// standby pairs have each server of their primary keep one on their
// standby: MariaDB servers by GTID replication and PostgreSQL ones by
// streaming replication. A replica runs under its server's own name, so
// once it is promoted the server runs on from it where it is placed next.
// The databases of servers that keep none are dumped with each copy.
type DatabaseReplicas interface {
	// ReplicaChanges returns the changes that have each of the database
	// servers given keep its replica on the cluster server on, the panel's
	// own for an empty one, with those that keep one there: one that can't
	// keep one, or runs there itself, keeps none. Any other database server
	// that keeps its replica there keeps none any more, as one moved off
	// the server whose servers keep theirs there. A server's own reconcile
	// removes a replica it doesn't keep any more from where it ran. Only
	// standby pairs place replicas, so the change pipeline refuses the
	// changes unless a pair joins each server's server and on
	// (ClusterStandby), and the panel's own code submits them as they are.
	ReplicaChanges(ctx context.Context, rd store.Reader, servers []store.ID, on store.ID) ([]changeset.Change, []store.ID, error)
	// NoReplicaChanges returns the changes that have every database server
	// that keeps its replica on the cluster server on keep none.
	NoReplicaChanges(ctx context.Context, rd store.Reader, on store.ID) ([]changeset.Change, error)
	// SyncReplica has a database server's replica follow it on the server
	// its spec names, seeding the replica anew when there is none or it
	// stopped following, and says how it stands. A server that keeps no
	// replica is refused (ErrNoReplica).
	SyncReplica(ctx context.Context, rd store.Reader, server store.ID) (DatabaseReplica, error)
	// ReplicaState says how a database server's replica stands, without
	// seeding it.
	ReplicaState(ctx context.Context, rd store.Reader, server store.ID) (DatabaseReplica, error)
	// PromoteReplica has a database server's replica stop following and
	// take writes, and says how it stood just before: following when it
	// held all the server wrote, and otherwise only what it had when it
	// stopped following. A server that still answers stops taking writes
	// first, and a replica that follows it, or reaches it again, catches up
	// with it, so nothing written to it is lost; one that doesn't within two
	// minutes isn't promoted, and the server takes writes again. A replica
	// that was never seeded, or of a server that keeps none, is refused
	// (ErrNoReplica).
	PromoteReplica(ctx context.Context, rd store.Reader, server store.ID) (DatabaseReplica, error)
	// UnlockServer lets a database server that stopped taking writes for
	// its replica's promotion take them again, as when what the promotion
	// was for stopped half way.
	UnlockServer(ctx context.Context, rd store.Reader, server store.ID) error
}

// How a database server's replica stands.
const (
	// ReplicaFollowing replicas apply what their server writes as it does.
	ReplicaFollowing = "following"
	// ReplicaConnecting replicas were seeded but don't reach their server
	// now, and catch up once they do.
	ReplicaConnecting = "connecting"
	// ReplicaBroken replicas stopped following; the next copy seeds them
	// anew.
	ReplicaBroken = "broken"
	// ReplicaMissing replicas weren't seeded yet.
	ReplicaMissing = "missing"
	// ReplicaPromoted replicas took over from their server.
	ReplicaPromoted = "promoted"
)

// DatabaseReplica is how a database server's replica stands.
type DatabaseReplica struct {
	Server store.ID `json:"server" doc:"The database server"`
	Name   string   `json:"name" doc:"The database server's name"`
	Engine string   `json:"engine" doc:"The database server's engine"`
	// On is the server of the cluster the replica runs on; empty for the
	// panel's own.
	On    store.ID `json:"on,omitempty" doc:"The server of the cluster the replica runs on; empty for the panel's own"`
	State string   `json:"state" enum:"following,connecting,broken,missing,promoted" doc:"following applies what the server writes as it does; connecting was seeded but doesn't reach the server now; broken stopped following and is seeded anew with the next copy; missing wasn't seeded yet; promoted took over from the server"`
	// LagSeconds is how far behind its server the replica is.
	LagSeconds int64 `json:"lagSeconds,omitempty" doc:"How many seconds behind its server the replica is"`
	// Error says why a replica doesn't follow.
	Error     string    `json:"error,omitempty" doc:"Why the replica doesn't follow its server"`
	CheckedAt time.Time `json:"checkedAt,omitzero" doc:"When the replica was last looked at"`
}

// ErrNoReplica is what working on a replica that was never seeded, or of a
// server that keeps none, wraps.
var ErrNoReplica = errors.New("the database server has no replica there")
