package containers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What an app's database variables can hold.
var databaseFields = []string{"host", "port", "database", "username", "password", "url"}

// defaultDatabaseEnv is where the connection goes when an app names no
// variables of its own: the names frameworks look for.
var defaultDatabaseEnv = map[string]string{
	"DB_HOST": "host", "DB_PORT": "port", "DB_DATABASE": "database", "DB_USERNAME": "username", "DB_PASSWORD": "password", "DATABASE_URL": "url",
}

// provisionDatabases asks the databases module for the database each app
// of the change set wants, in the same change set, and names it in the
// app's settings; an app that no longer wants one gives it back.
func (m *Module) provisionDatabases(ctx context.Context, c *hooks.Context, i int) error {
	ch := c.ChangeSet.Changes[i]
	var spec, before AppSpec
	if err := json.Unmarshal(ch.After, &spec); err != nil {
		return err
	}
	if len(ch.Before) > 0 {
		if err := json.Unmarshal(ch.Before, &before); err != nil {
			return err
		}
	}
	if spec.Database == nil && before.Database == nil {
		return nil
	}
	svc := m.services()
	if svc == nil {
		return nil
	}
	rd, _ := store.ReaderFrom(ctx)
	provider, err := capabilities.Databases.Get(svc.Capabilities)
	if err != nil {
		if spec.Database == nil {
			// Nothing is left to give back without the module.
			return nil
		}
		return ErrDatabasesOff.New("name", spec.Name)
	}
	if spec.Database == nil {
		changes, err := provider.Release(ctx, rd, ch.ID)
		if err != nil {
			return err
		}
		return capabilities.Contribute(c.ChangeSet, changes)
	}
	db := spec.Database
	if before.Database != nil && db.ID == before.Database.ID && db.ID != "" && sameDatabase(*db, *before.Database) {
		return nil
	}
	plan, err := provider.Provision(ctx, rd, capabilities.DatabaseRequest{
		Owner: ownerOf(ch), Name: db.Name, Family: capabilities.DatabaseFamily(db.Family), Engine: db.Engine, Version: db.Version,
	})
	if err != nil {
		return err
	}
	if err := capabilities.Contribute(c.ChangeSet, plan.Changes); err != nil {
		return err
	}
	if db.ID == plan.Database {
		return nil
	}
	db.ID = plan.Database
	after, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	// The rest of the change set reads the settings as written.
	c.ChangeSet.Changes[i].After = after
	return nil
}

// sameDatabase reports whether two settings ask for the same database.
func sameDatabase(a, b AppDatabase) bool {
	return a.Name == b.Name && a.Family == b.Family && a.Engine == b.Engine && a.Version == b.Version
}

// releaseDatabases gives back the databases made for an app going away.
func (m *Module) releaseDatabases(ctx context.Context, c *hooks.Context, id store.ID) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	provider, err := capabilities.Databases.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	rd, _ := store.ReaderFrom(ctx)
	changes, err := provider.Release(ctx, rd, id)
	if err != nil {
		return err
	}
	return capabilities.Contribute(c.ChangeSet, changes)
}

// databaseConnection is how an app reaches its database: the variables
// that say where it is and as whom, below the app's own. A container
// reaches its database server over the network only: a server's socket
// would let a container that runs as root, or as the server's own user,
// in as the database's administrator. Without the databases module the
// app runs without them.
func (m *Module) databaseConnection(ctx context.Context, req reconcile.Request, name string, db *AppDatabase) (map[string]string, error) {
	if db == nil || db.ID == "" {
		return nil, nil
	}
	svc := m.services()
	if svc == nil {
		return nil, nil
	}
	provider, err := capabilities.Databases.Get(svc.Capabilities)
	if err != nil {
		return nil, nil
	}
	conn, err := provider.Connection(ctx, req.Read, db.ID)
	if err != nil {
		return nil, fmt.Errorf("the app's database: %w", err)
	}
	if conn.Host == "" {
		return nil, ErrDatabaseUnreachable.New("name", name)
	}
	password := ""
	if conn.Password != "" && req.Secrets != nil {
		value, err := req.Secrets.Get(ctx, conn.Password)
		if err != nil {
			return nil, fmt.Errorf("the app's database password: %w", err)
		}
		password = string(value)
	}
	names := db.Env
	if len(names) == 0 {
		names = defaultDatabaseEnv
	}
	values := connectionValues(conn, password)
	env := map[string]string{}
	for name, what := range names {
		env[name] = values[what]
	}
	return env, nil
}

// connectionValues are what an app's database variables can hold.
func connectionValues(c capabilities.DatabaseConnection, password string) map[string]string {
	scheme := "mysql"
	switch c.Family {
	case capabilities.DatabasePostgreSQL:
		scheme = "postgresql"
	case capabilities.DatabaseKeyValue:
		scheme = "redis"
	}
	host := c.Host
	u := url.URL{Scheme: scheme, Host: host, Path: "/" + c.Database}
	if c.Port > 0 {
		u.Host += ":" + strconv.Itoa(c.Port)
	}
	if password != "" {
		u.User = url.UserPassword(c.Username, password)
	} else if c.Username != "" {
		u.User = url.User(c.Username)
	}
	port := ""
	if c.Port > 0 {
		port = strconv.Itoa(c.Port)
	}
	return map[string]string{
		"host": host, "port": port, "database": c.Database, "username": c.Username, "password": password, "url": u.String(),
	}
}
