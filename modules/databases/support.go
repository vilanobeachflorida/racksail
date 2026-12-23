package databases

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Backups implements modules.BackupProvider. A database's data is a dump
// made with its engine, which loads back with it; a server keeps its
// configuration, and a Valkey server its snapshot of the cache. Users hold
// nothing beyond their settings and passwords, which the panel keeps.
func (m *Module) Backups() []modules.Backup {
	return []modules.Backup{
		{
			Kind:     Database.Name(),
			DumpLast: true,
			Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
				return nil, nil
			},
			Dump: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
				db, ref, err := m.databaseRef(ctx, r)
				if err != nil {
					return nil, err
				}
				return []agent.Step{DumpDatabase.Titled("Dump "+db.Spec.Name, DumpOpInput{
					Server: ref, Database: db.Spec.Name, To: FilePlace{Place: placeDir, Path: dir + "/" + db.Spec.Name + ".sql"},
				})}, nil
			},
			Restore: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
				db, ref, err := m.databaseRef(ctx, r)
				if err != nil {
					return nil, err
				}
				in := databaseInput(ref, db.Spec)
				return []agent.Step{LoadDump.Titled("Load the dump of "+db.Spec.Name, LoadInput{
					Server: ref, Database: db.Spec.Name, From: FilePlace{Place: placeDir, Path: dir + "/" + db.Spec.Name + ".sql"},
					Replace: true, Charset: in.Charset, Collation: in.Collation,
				})}, nil
			},
		},
		{
			Kind: Server.Name(),
			Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
				srv, err := Server.Decode(r)
				if err != nil {
					return nil, err
				}
				ref := ServerRef{Name: srv.Spec.Name, Engine: srv.Spec.Engine, Version: srv.Spec.Version}
				paths := []string{ref.ConfigDir()}
				if srv.Spec.Engine == engineValkey && srv.Spec.Persistence != "" && srv.Spec.Persistence != "none" {
					paths = append(paths, ref.DataDir())
				}
				return paths, nil
			},
		},
	}
}

// databaseRef reads a database's server, for work outside a reconcile.
func (m *Module) databaseRef(ctx context.Context, r *store.Resource) (*store.Object[DatabaseSpec, DatabaseStatus], ServerRef, error) {
	db, err := Database.Decode(r)
	if err != nil {
		return nil, ServerRef{}, err
	}
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil, ServerRef{}, errors.New("the databases module isn't started")
	}
	_, ref, err := serverOf(ctx, svc.Store, db.Spec.Server)
	return db, ref, err
}

// HealthChecks implements modules.HealthProvider: every server the module
// runs is running, and none failed its last reconcile.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{{
		Name: "servers",
		Check: func(ctx context.Context, svc *modules.Services) error {
			var failing []string
			if err := eachServer(ctx, svc.Store, func(s *store.Object[ServerSpec, ServerStatus]) {
				if s.Status.Phase == store.PhaseFailed {
					failing = append(failing, s.Spec.Name)
				}
			}); err != nil {
				return err
			}
			if len(failing) > 0 {
				return fmt.Errorf("database servers that failed: %s", strings.Join(failing, ", "))
			}
			return nil
		},
	}}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Server.Name(), Description: "A database server runs one engine at one version. Shared servers serve every account; a dedicated one, owned by an account, runs as that account. Databases and users live on a server. " +
			"MariaDB 11.8 comes from Debian, its 11.4 and 10.11 from MariaDB's archives on amd64 machines, and Percona Server runs on amd64 machines alone; " +
			"getDatabasesEngines lists every engine and version with the architectures it runs on. " +
			"A shared Valkey server, or one on a port, makes its clients sign in with its password. Memcached runs without a sign-in, as few of its clients speak its SASL or authentication file, " +
			"so an account's own stays on its socket and a shared one is open to every account.",
			Examples: []string{"Create a PostgreSQL 17 server called reports", "Create a MariaDB 10.11 server called legacy for an old app", "Give the main MariaDB server 2 GB of memory", "Let the main server take remote clients"}},
		{Kind: Server.Name(), Action: "switch_engine", Description: "Moves a server to another MySQL-family engine or a newer PostgreSQL. Check what blocks it first with checkDatabasesServerCompatibility.",
			Examples: []string{"Switch the main server from MariaDB to MySQL 8.4", "Upgrade the reports server to PostgreSQL 18"}},
		{Kind: Server.Name(), Action: "restart", Description: "Stops and starts a server, which ends every connection to it for a moment.",
			Examples: []string{"Restart the main database server"}},
		{Kind: Database.Name(), Description: "A database on a server. On a shared server its name starts with the account's name and an underscore. A quota locks its writes when it grows past it, unless keepWritable is set. " +
			"Copy it for staging with cloneDatabasesDatabase, and open it in Adminer with openDatabasesDatabaseInAdminer.",
			Examples: []string{"Create a database acme_shop on the main server", "Give acme_shop a 2 GB quota", "How big is acme_shop?", "Make a staging copy of acme_shop"}},
		{Kind: Database.Name(), Action: "import", Description: "Loads an SQL file from the account's directory; replace empties the database first.",
			Examples: []string{"Import imports/shop.sql.gz into acme_shop"}},
		{Kind: Database.Name(), Action: "export", Description: "Writes a gzip-compressed dump into the account's directory.",
			Examples: []string{"Export acme_shop to databases/shop.sql.gz"}},
		{Kind: Database.Name(), Action: "dump", Description: "Keeps a dump on the server as a restore point, with a label saying why; the newest ten are kept.",
			Examples: []string{"Dump acme_shop before I upgrade the shop"}},
		{Kind: Database.Name(), Action: "restore", Description: "Puts the database back as one of its dumps, which its status lists, has it, after keeping a dump of how it is now.",
			Examples: []string{"Restore acme_shop to yesterday's dump"}},
		{Kind: Database.Name(), Action: "optimize", Description: "Rebuilds the database's tables, giving back unused space, and refreshes the statistics query plans are made from.",
			Examples: []string{"Optimize acme_shop"}},
		{Kind: Database.Name(), Action: "measure", Description: "Measures the database now and checks it against its quota, which otherwise happens every few minutes.",
			Examples: []string{"How big is acme_shop right now?"}},
		{Kind: User.Name(), Description: "A user of a server with access to databases: all, readwrite or readonly. remoteHosts lets it connect from other machines; the firewall follows. Rotate its password with rotateDatabasesUserPassword.",
			Examples: []string{"Give acme_shop read-only access to acme_reports", "Let acme_shop connect from 203.0.113.7", "Rotate the password of acme_shop", "Stop acme_shop's queries after 30 seconds"}},
	}
}

// InboxSources implements modules.InboxProvider: databases near or over
// their quotas, and servers with index suggestions for slow queries.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.use(svc)
	return []inbox.Registration{
		// A database close to or over its quota is one item for as long as
		// it lasts, which stands for the events that said so.
		{Name: "databases.quotas", Owner: "databases", Covers: []string{EventQuotaWarning, EventWriteLocked}, Source: inbox.SourceFunc(func(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
			return quotaItems(ctx, svc, q)
		})},
		{Name: "databases.slow_queries", Owner: "databases", Source: inbox.SourceFunc(func(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
			return slowItems(ctx, svc, q)
		})},
	}
}

// scopesOf lists what an inbox query covers.
func scopesOf(q inbox.Query) []store.Scope {
	if q.All {
		return nil
	}
	return q.Scopes
}

func quotaItems(ctx context.Context, svc *modules.Services, q inbox.Query) ([]inbox.Item, error) {
	if !q.All && len(q.Scopes) == 0 {
		return nil, nil
	}
	var out []inbox.Item
	query := store.Query{Scopes: scopesOf(q), Limit: store.MaxLimit}
	for {
		dbs, next, err := Database.List(ctx, svc.Store, query)
		if err != nil {
			return nil, err
		}
		for _, db := range dbs {
			st := db.Status
			if db.Deleted() || (!st.WriteLocked && !st.Warning) {
				continue
			}
			code, sev := "quota_warning", events.SeverityWarning
			title := db.Spec.Name + " is close to its quota"
			if st.WriteLocked {
				code, sev, title = "write_locked", events.SeverityError, db.Spec.Name+" is over its quota, and writes to it are locked"
			}
			meta := db.Meta
			out = append(out, inbox.Item{
				ID: "databases." + code + "." + string(db.ID), Category: inbox.CategoryResource, Severity: sev, Code: code,
				Params: map[string]string{"database": db.Spec.Name, "percent": strconv.Itoa(st.QuotaPercent)},
				Title:  title, Message: "Delete what it doesn't need or raise its quota.",
				Time: st.MeasuredAt, Subject: db.ID, Kind: Database.Name(), Scope: db.Scope,
				Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the database", Target: string(db.ID)}},
				Version: code + strconv.Itoa(st.QuotaPercent/10), Access: inbox.Access{Resource: &meta},
			})
		}
		if next == "" {
			return out, nil
		}
		query.Cursor = next
	}
}

func slowItems(ctx context.Context, svc *modules.Services, q inbox.Query) ([]inbox.Item, error) {
	var out []inbox.Item
	err := eachServer(ctx, svc.Store, func(s *store.Object[ServerSpec, ServerStatus]) {
		suggestions := 0
		for _, d := range s.Status.SlowQueries {
			suggestions += len(d.Suggestions)
		}
		if suggestions == 0 {
			return
		}
		meta := s.Meta
		out = append(out, inbox.Item{
			ID: "databases.index_suggestions." + string(s.ID), Category: inbox.CategorySuggestion, Severity: events.SeverityNotice,
			Code: "index_suggestions", Params: map[string]string{"server": s.Spec.Name, "count": strconv.Itoa(suggestions)},
			Title:   "Slow queries on " + s.Spec.Name + " could use indexes",
			Message: "Indexes are suggested for the slowest queries; adding them can make them much faster.",
			Time:    s.Status.SlowCheckedAt, Subject: s.ID, Kind: Server.Name(), Scope: s.Scope,
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "See the slow queries", Target: string(s.ID)}},
			Version: strconv.Itoa(suggestions), Access: inbox.Access{Resource: &meta},
		})
	})
	return out, err
}

// audit records in the audit log what someone did outside a change set,
// such as opening a database in Adminer.
func audit(ctx context.Context, svc *modules.Services, actor *auth.Actor, action string, subject *store.Object[DatabaseSpec, DatabaseStatus], summary string) {
	if svc == nil || svc.Audit == nil || actor == nil {
		return
	}
	rec := events.AuditRecord{
		Time: time.Now().UTC(), Actor: *actor, Action: action, Kind: Database.Name(), Subject: subject.ID, Scope: subject.Scope,
		Outcome: events.OutcomeSuccess, Summary: summary,
	}
	if err := svc.Audit.Record(ctx, rec); err != nil && svc.Log != nil {
		svc.Log.Error("writing an audit record", "action", action, "error", err)
	}
}
