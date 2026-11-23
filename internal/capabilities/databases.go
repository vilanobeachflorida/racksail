package capabilities

import (
	"context"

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
