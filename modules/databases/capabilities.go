package databases

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

type monitoring struct{ m *Module }

// Targets implements capabilities.MonitoringTargets: every server and
// Adminer, with their units and the databases they serve.
func (t *monitoring) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	var out []capabilities.MonitoringTarget
	var errs []error
	err := eachServer(ctx, rd, func(s *store.Object[ServerSpec, ServerStatus]) {
		ref, err := refFor(ctx, rd, s, true)
		if err != nil {
			errs = append(errs, err)
			return
		}
		slice := serversSlice
		if ref.Account != "" {
			slice = ""
		}
		out = append(out, capabilities.MonitoringTarget{
			Name: engineTitle(ref.Engine, ref.Version) + " " + s.Spec.Name, Resource: s.ID, Kind: Server.Name(), Scope: s.Scope,
			Units: []string{ref.Unit()}, Slice: slice,
			Checks: []reconcile.HealthCheck{{Name: s.Spec.Name + " runs", Type: reconcile.CheckUnit, Target: ref.Unit()}},
		})
	})
	if err != nil {
		return nil, err
	}
	if len(errs) > 0 {
		return nil, errs[0]
	}
	adminers, _, err := Adminer.List(ctx, rd, store.Query{Limit: 1})
	if err != nil {
		return nil, err
	}
	for _, a := range adminers {
		if !a.Deleted() {
			out = append(out, capabilities.MonitoringTarget{
				Name: "Adminer", Resource: a.ID, Kind: Adminer.Name(), Scope: a.Scope, Units: []string{adminerUnit},
				Checks: []reconcile.HealthCheck{{Name: "Adminer runs", Type: reconcile.CheckUnit, Target: adminerUnit}},
			})
		}
	}
	return out, nil
}

// Collect implements capabilities.MonitoringTargets: the module's own
// metrics, from what measuring found last.
func (t *monitoring) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := t.m.services()
	if svc == nil {
		return nil, nil
	}
	var out []capabilities.MetricSample
	err := eachServer(ctx, svc.Store, func(s *store.Object[ServerSpec, ServerStatus]) {
		labels := map[string]string{"server": s.Spec.Name, "engine": s.Spec.Engine}
		up := 0.0
		if s.Status.Running && s.Status.Phase == store.PhaseReady {
			up = 1
		}
		out = append(out,
			capabilities.MetricSample{Name: "racksail_databases_server_up", Help: "Whether the database server runs.", Labels: labels, Value: up, Resource: s.ID},
			capabilities.MetricSample{Name: "racksail_databases_server_connections", Help: "Clients connected to the database server.", Labels: labels, Value: float64(s.Status.Connections), Resource: s.ID},
			capabilities.MetricSample{Name: "racksail_databases_server_size_bytes", Help: "What the database server's databases take.", Labels: labels, Value: float64(s.Status.SizeBytes), Resource: s.ID},
			capabilities.MetricSample{Name: "racksail_databases_slow_query_kinds", Help: "Kinds of query the database server ran slowly in the last week.", Labels: labels, Value: float64(len(s.Status.SlowQueries)), Resource: s.ID},
		)
	})
	if err != nil {
		return nil, err
	}
	q := store.Query{Limit: store.MaxLimit}
	for {
		dbs, next, err := Database.List(ctx, svc.Store, q)
		if err != nil {
			return nil, err
		}
		for _, db := range dbs {
			if db.Deleted() {
				continue
			}
			labels := map[string]string{"database": db.Spec.Name}
			out = append(out, capabilities.MetricSample{Name: "racksail_databases_database_size_bytes", Help: "What the database takes.", Labels: labels, Value: float64(db.Status.SizeBytes), Resource: db.ID})
			if db.Spec.QuotaBytes > 0 {
				out = append(out, capabilities.MetricSample{Name: "racksail_databases_database_quota_bytes", Help: "The database's quota.", Labels: labels, Value: float64(db.Spec.QuotaBytes), Resource: db.ID})
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

type usage struct{ m *Module }

// Meters implements capabilities.UsageReporter.
func (u *usage) Meters() []capabilities.UsageMeter {
	return []capabilities.UsageMeter{
		{Name: "databases.databases", Title: "Databases", Unit: capabilities.UsageCount, Kind: Database.Name()},
		{Name: "databases.users", Title: "Database users", Unit: capabilities.UsageCount, Kind: User.Name()},
		{Name: "databases.servers", Title: "Dedicated database servers", Description: "Servers of the account's own, caches for its sites included.", Unit: capabilities.UsageCount, Kind: Server.Name()},
		{Name: "databases.storage", Title: "Database storage", Description: "What the account's databases take, as last measured.", Unit: capabilities.UsageBytes},
	}
}

// Usage implements capabilities.UsageReporter.
func (u *usage) Usage(ctx context.Context, rd store.Reader, account store.ID) ([]capabilities.UsageMeasurement, error) {
	scope := store.AccountScope(account)
	now := time.Now().UTC()
	count := func(kind string) (int64, error) {
		var n int64
		q := store.Query{Kind: kind, Scope: &scope, Limit: store.MaxLimit}
		for {
			page, err := rd.List(ctx, q)
			if err != nil {
				return 0, err
			}
			for _, r := range page.Items {
				if !r.Deleted() {
					n++
				}
			}
			if page.Next == "" {
				return n, nil
			}
			q.Cursor = page.Next
		}
	}
	var out []capabilities.UsageMeasurement
	for _, m := range []struct{ meter, kind string }{{"databases.databases", Database.Name()}, {"databases.users", User.Name()}, {"databases.servers", Server.Name()}} {
		n, err := count(m.kind)
		if err != nil {
			return nil, err
		}
		out = append(out, capabilities.UsageMeasurement{Meter: m.meter, Value: n, At: now})
	}
	var size int64
	at := time.Time{}
	q := store.Query{Scope: &scope, Limit: store.MaxLimit}
	for {
		dbs, next, err := Database.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, db := range dbs {
			if !db.Deleted() {
				size += db.Status.SizeBytes
				if db.Status.MeasuredAt.After(at) {
					at = db.Status.MeasuredAt
				}
			}
		}
		if next == "" {
			break
		}
		q.Cursor = next
	}
	if at.IsZero() {
		at = now
	}
	return append(out, capabilities.UsageMeasurement{Meter: "databases.storage", Value: size, At: at}), nil
}

type archive struct{ m *Module }

// Kinds implements capabilities.AccountArchive.
func (a *archive) Kinds() []string { return []string{Database.Name(), User.Name()} }

// Types implements capabilities.AccountArchive.
func (a *archive) Types() []capabilities.ItemType {
	return []capabilities.ItemType{capabilities.ItemDatabase, capabilities.ItemDatabaseUser}
}

func databaseKey(name string) string { return "database:" + name }

// privilegesOf writes an access level as privileges every engine knows.
func privilegesOf(access string) []string {
	switch access {
	case accessAll:
		return []string{"ALL"}
	case accessReadWrite:
		return []string{"SELECT", "INSERT", "UPDATE", "DELETE"}
	}
	return []string{"SELECT"}
}

// accessOf reads privileges as an access level.
func accessOf(privileges []string) string {
	upper := make([]string, len(privileges))
	for i, p := range privileges {
		upper[i] = strings.ToUpper(strings.TrimSpace(p))
	}
	switch {
	case slices.Contains(upper, "ALL") || slices.Contains(upper, "ALL PRIVILEGES") || slices.Contains(upper, "CREATE") || slices.Contains(upper, "ALTER"):
		return accessAll
	case slices.Contains(upper, "INSERT") || slices.Contains(upper, "UPDATE") || slices.Contains(upper, "DELETE"):
		return accessReadWrite
	}
	return accessReadOnly
}

// Export implements capabilities.AccountArchive: a database is an item
// with its dump; a user an item with its grants and its password.
func (a *archive) Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	switch r.Kind {
	case Database.Name():
		db, err := Database.Decode(r)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		_, ref, err := serverOf(ctx, rd, db.Spec.Server)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		key := databaseKey(db.Spec.Name)
		engineText := ref.Engine + " " + ref.Version
		path := "data/databases/" + db.Spec.Name + ".sql"
		return capabilities.ArchiveExport{
			Items: []capabilities.ArchiveItem{{
				Type: capabilities.ItemDatabase, Key: key, Title: db.Spec.Name, Resource: db.ID,
				Data:     []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL, Engine: engineText, SizeBytes: db.Status.SizeBytes}},
				Database: &capabilities.DatabaseItem{Engine: ref.Engine, Version: ref.Version, Name: db.Spec.Name, Charset: db.Spec.Charset},
			}},
			Contents: []capabilities.ArchiveContent{{
				Type: capabilities.ContentDatabase, Resource: db.ID, Item: key, Name: "dump", Path: path, Format: capabilities.FormatSQL, Engine: engineText,
			}},
			Steps: []agent.Step{DumpDatabase.Titled("Dump "+db.Spec.Name, DumpOpInput{
				Server: ref, Database: db.Spec.Name, To: FilePlace{Place: placeDir, Path: dir + "/" + path},
			})},
		}, nil
	case User.Name():
		u, err := User.Decode(r)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		_, ref, err := serverOf(ctx, rd, u.Spec.Server)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		key := "database_user:" + u.Spec.Username
		item := capabilities.ArchiveItem{
			Type: capabilities.ItemDatabaseUser, Key: key, Title: u.Spec.Username, Resource: u.ID,
			DatabaseUser: &capabilities.DatabaseUserItem{Engine: ref.Engine, Username: u.Spec.Username, Hosts: slices.Clone(u.Spec.RemoteHosts)},
		}
		for _, g := range u.Spec.Grants {
			db, err := Database.Get(ctx, rd, g.Database)
			if err != nil {
				continue
			}
			item.DatabaseUser.Grants = append(item.DatabaseUser.Grants, capabilities.DatabaseGrant{Database: databaseKey(db.Spec.Name), Privileges: privilegesOf(g.Access)})
		}
		export := capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{item}}
		if svc := a.m.services(); svc != nil && svc.Secrets != nil {
			if u.Spec.Password != "" {
				if pw, err := svc.Secrets.Get(ctx, secrets.Ref(u.Spec.Password)); err == nil {
					export.Secrets = append(export.Secrets, capabilities.ArchiveSecret{Item: key, Name: "spec.password", Value: string(pw)})
				}
			} else if u.Spec.PasswordHash != "" {
				if hash, err := svc.Secrets.Get(ctx, secrets.Ref(u.Spec.PasswordHash)); err == nil {
					export.Secrets = append(export.Secrets, capabilities.ArchiveSecret{Item: key, Name: "passwordHash", Value: string(hash)})
				}
			}
		}
		return export, nil
	}
	return capabilities.ArchiveExport{}, fmt.Errorf("the databases module doesn't archive %s", r.Kind)
}

// Import implements capabilities.AccountArchive: databases go on the
// account's shared server of their engine's family, preferring the engine
// they ran on, and load their dumps; users get their grants and their
// passwords back, or new ones.
func (a *archive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	slug, err := accountSlug(ctx, rd, req.Scope)
	if err != nil {
		return capabilities.ArchivePlan{}, err
	}
	p := &provisioning{m: a.m}
	// What earlier imports and this one make, by key.
	ids := maps.Clone(req.IDs)
	if ids == nil {
		ids = map[string]store.ID{}
	}
	// Databases and users take names on servers this import makes too.
	servers := map[store.ID]*store.Object[ServerSpec, ServerStatus]{}
	dbNames := map[store.ID]map[string]bool{}
	userNames := map[store.ID]map[string]bool{}
	names := func(set map[store.ID]map[string]bool, server store.ID) map[string]bool {
		if set[server] == nil {
			set[server] = map[string]bool{}
		}
		return set[server]
	}
	anchor := req.Scope.ID
	for _, it := range req.Items {
		switch it.Type {
		case capabilities.ItemDatabase:
			d := it.Database
			family := capabilities.DatabaseMySQL
			engineID := d.Engine
			if e, ok := engineByID(d.Engine); ok {
				family = e.Family
			} else {
				engineID = ""
			}
			if family == capabilities.DatabaseKeyValue {
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "key-value data isn't imported"})
				continue
			}
			// The version it ran on, when Racksail offers it from where the
			// engine's default comes, as PostgreSQL's versions all come from
			// its repository; the engine's default otherwise, as for an
			// older release a source ran, or a MariaDB version Debian
			// doesn't ship, whose databases load into Debian's, which every
			// machine runs.
			version := ""
			if e, ok := engineByID(engineID); ok {
				if v, offered := e.version(d.Version); offered && e.sourceOf(v) == e.sourceOf(e.defaultVersion()) {
					version = d.Version
				}
			}
			engineID, version, err := p.choice(ctx, rd, capabilities.DatabaseRequest{Family: family, Engine: engineID, Version: version})
			if err != nil {
				return capabilities.ArchivePlan{}, err
			}
			srv, changes, err := p.server(ctx, rd, capabilities.DatabaseRequest{Owner: capabilities.Owner{ID: anchor, Kind: "core.account", Scope: req.Scope}}, engineID, version, slug)
			if err != nil {
				return capabilities.ArchivePlan{}, err
			}
			if _, made := servers[srv.ID]; !made {
				servers[srv.ID] = srv
				plan.Changes = append(plan.Changes, changes...)
			}
			taken := names(dbNames, srv.ID)
			others, err := listOf(ctx, rd, Database, map[string]string{"onServer": string(srv.ID)})
			if err != nil {
				return capabilities.ArchivePlan{}, err
			}
			for _, o := range others {
				taken[o.Spec.Name] = true
			}
			base := d.Name
			if slug != "" && srv.Scope.Level == store.ScopeServer && !strings.HasPrefix(base, slug+"_") {
				base = slug + "_" + strings.TrimLeft(strings.ReplaceAll(strings.ToLower(base), "-", "_"), "_0123456789")
			}
			name := freeName(base, 48, func(n string) bool { return taken[n] }, store.ID(it.Key))
			if checkDatabaseName(name) != nil {
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: d.Name + " can't be a database's name here"})
				continue
			}
			taken[name] = true
			id := derivedID(Database.Info().Prefix, anchor, "import", it.Key)
			charset := d.Charset
			if !mysqlLike(engineID) || !charsetPattern.MatchString(charset) {
				charset = ""
			}
			if charset == "" && mysqlLike(engineID) {
				charset = "utf8mb4"
			}
			raw, err := json.Marshal(DatabaseSpec{Server: srv.ID, Name: name, Charset: charset})
			if err != nil {
				return capabilities.ArchivePlan{}, err
			}
			plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: Database.Name(), ID: id, Scope: req.Scope, Server: srv.Server, Spec: raw})
			ids[it.Key], plan.IDs[it.Key] = id, id
			if data, ok := req.DataOf(it.Key, "dump"); ok && !data.Unpacked {
				ref, err := refFor(ctx, rd, srv, false)
				if err != nil {
					return capabilities.ArchivePlan{}, err
				}
				if _, ok := rootOf(data.Path); !ok {
					return capabilities.ArchivePlan{}, ErrBadPath.New("path", data.Path, "reason", "imports load from where archives are unpacked")
				}
				plan.Steps = append(plan.Steps, LoadDump.Titled("Load "+name, LoadInput{
					Server: ref, Database: name, From: FilePlace{Place: placeDir, Path: data.Path}, Charset: charset,
				}))
			}
		case capabilities.ItemDatabaseUser:
			du := it.DatabaseUser
			var grants []Grant
			var server store.ID
			for _, g := range du.Grants {
				id, ok := ids[g.Database]
				if !ok {
					continue
				}
				db := databaseOf(plan.Changes, id)
				if db == nil {
					existing, err := Database.Get(ctx, rd, id)
					if err != nil {
						continue
					}
					db = &existing.Spec
				}
				if server == "" {
					server = db.Server
				}
				if db.Server == server {
					grants = append(grants, Grant{Database: id, Access: accessOf(g.Privileges)})
				}
			}
			if server == "" {
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "none of the user's databases was imported"})
				continue
			}
			taken := names(userNames, server)
			others, err := listOf(ctx, rd, User, map[string]string{"onServer": string(server)})
			if err != nil {
				return capabilities.ArchivePlan{}, err
			}
			for _, o := range others {
				taken[o.Spec.Username] = true
			}
			base := strings.ToLower(du.Username)
			srvObj := servers[server]
			if srvObj == nil {
				if s, err := Server.Get(ctx, rd, server); err == nil {
					srvObj = s
				}
			}
			if slug != "" && srvObj != nil && srvObj.Scope.Level == store.ScopeServer && !strings.HasPrefix(base, slug+"_") {
				base = slug + "_" + strings.TrimLeft(strings.ReplaceAll(base, "-", "_"), "_0123456789")
			}
			username := freeName(base, 32, func(n string) bool { return taken[n] }, store.ID(it.Key))
			if checkUserName(username) != nil {
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: du.Username + " can't be a user's name here"})
				continue
			}
			taken[username] = true
			id := derivedID(User.Info().Prefix, anchor, "import", it.Key)
			spec := UserSpec{Server: server, Username: username, Grants: grants}
			if srvObj != nil && srvObj.Spec.RemoteAccess {
				for _, h := range du.Hosts {
					if _, err := remotePrefixes([]string{h}); err == nil && !isLocalHost(h) {
						spec.RemoteHosts = append(spec.RemoteHosts, h)
					}
				}
			}
			change := changeset.Change{Op: changeset.OpCreate, Kind: User.Name(), ID: id, Scope: req.Scope, Server: changeServer(plan.Changes, server)}
			switch pw, hash := secretOf(req, it.Key, "spec.password"), secretOf(req, it.Key, "passwordHash"); {
			case pw != "":
				change.Secrets = map[string]string{"password": pw}
			case hash != "" && hashPattern.MatchString(hash):
				change.Secrets = map[string]string{"passwordHash": hash}
			default:
				ref, err := a.m.ensurePassword(ctx, id)
				if err != nil {
					return capabilities.ArchivePlan{}, err
				}
				spec.Password = string(ref)
			}
			raw, err := json.Marshal(spec)
			if err != nil {
				return capabilities.ArchivePlan{}, err
			}
			change.Spec = raw
			plan.Changes = append(plan.Changes, change)
			ids[it.Key], plan.IDs[it.Key] = id, id
		}
	}
	return plan, nil
}

// databaseOf finds a database a plan's changes make.
func databaseOf(changes []changeset.Change, id store.ID) *DatabaseSpec {
	for _, c := range changes {
		if c.ID == id && c.Kind == Database.Name() {
			var spec DatabaseSpec
			if json.Unmarshal(c.Spec, &spec) == nil {
				return &spec
			}
		}
	}
	return nil
}

// changeServer is the cluster server a database server is placed on, when
// a plan's changes make it.
func changeServer(changes []changeset.Change, server store.ID) store.ID {
	for _, c := range changes {
		if c.ID == server {
			return c.Server
		}
	}
	return ""
}

func secretOf(req capabilities.ArchiveImport, item, name string) string {
	v, _ := req.Secret(item, name)
	return v
}

// isLocalHost reports whether a host a source gave a user is this machine,
// which every user may connect from anyway.
func isLocalHost(h string) bool {
	a, err := netip.ParseAddr(h)
	return h == "localhost" || (err == nil && a.IsLoopback())
}
