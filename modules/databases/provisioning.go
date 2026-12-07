package databases

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// derivedID returns the same ID every time it is asked with the same
// parts, so asking a capability again for the same owner and name answers
// with the same database, and a preview plans what its apply does. It
// keeps the time of the resource it is derived from, so IDs still sort by
// age.
func derivedID(prefix string, from store.ID, parts ...string) store.ID {
	sum := sha256.Sum256([]byte(prefix + "\x00" + string(from) + "\x00" + strings.Join(parts, "\x00")))
	var u uuid.UUID
	if base, err := from.UUID(); err == nil {
		copy(u[:6], base[:6])
	} else {
		copy(u[:6], sum[16:22])
	}
	copy(u[6:], sum[:10])
	u[6] = u[6]&0x0f | 0x70
	u[8] = u[8]&0x3f | 0x80
	return store.FromUUID(prefix, u)
}

// newPassword makes a password for a user nobody typed one for.
func newPassword() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// generatedRef is where the module keeps a password it made for a user or
// a Valkey server.
func generatedRef(id store.ID) secrets.Ref { return secrets.NewRef(id, "password") }

// generatedIndex is the module's list of the passwords it made, by the
// resource they are for, with when each resource was first found gone, so
// the passwords of resources that never came or were deleted for good are
// removed.
const generatedIndex = "generated-passwords"

// ensurePassword makes a resource's password the first time it is needed,
// before the resource exists, so the change set that makes it and the app
// that uses it both read it.
func (m *Module) ensurePassword(ctx context.Context, user store.ID) (secrets.Ref, error) {
	svc := m.services()
	if svc == nil || svc.Secrets == nil {
		return "", fmt.Errorf("the databases module can't keep passwords before it starts")
	}
	ref := generatedRef(user)
	if _, err := svc.Secrets.Get(ctx, ref); err == nil {
		return ref, nil
	} else if !secrets.ErrNotFound.Is(err) {
		return "", err
	}
	pw, err := newPassword()
	if err != nil {
		return "", err
	}
	if err := svc.Secrets.Put(ctx, ref, []byte(pw)); err != nil {
		return "", err
	}
	return ref, m.noteGenerated(ctx, user)
}

// passwordOf is the reference of the password a Valkey server's clients
// sign in with: the one its settings name, or the one the module keeps for
// a server others than its account could reach. It is empty for a server
// whose clients don't sign in.
func passwordOf(srv *store.Object[ServerSpec, ServerStatus]) secrets.Ref {
	switch {
	case srv.Spec.Engine != engineValkey:
		return ""
	case srv.Spec.Password != "":
		return secrets.Ref(srv.Spec.Password)
	case needsPassword(srv.Spec.Engine, srv.Scope, srv.Spec.Port):
		return generatedRef(srv.ID)
	}
	return ""
}

// valkeyPassword returns the reference of a Valkey server's password, as
// passwordOf does, making the module's own the first time it is needed.
func (m *Module) valkeyPassword(ctx context.Context, srv *store.Object[ServerSpec, ServerStatus]) (secrets.Ref, error) {
	ref := passwordOf(srv)
	if ref == "" || ref != generatedRef(srv.ID) {
		return ref, nil
	}
	return m.ensurePassword(ctx, srv.ID)
}

// indexRef is where the list of made passwords is kept.
func (m *Module) indexRef() (secrets.Ref, bool) {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return "", false
	}
	id, ok := svc.Modules.Resource("databases")
	if !ok {
		return "", false
	}
	return secrets.NewRef(id, generatedIndex), true
}

// generatedUsers reads the list of made passwords.
func (m *Module) generatedUsers(ctx context.Context) (map[store.ID]time.Time, error) {
	out := map[store.ID]time.Time{}
	ref, ok := m.indexRef()
	if !ok {
		return out, nil
	}
	raw, err := m.services().Secrets.Get(ctx, ref)
	if secrets.ErrNotFound.Is(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	return out, json.Unmarshal(raw, &out)
}

func (m *Module) saveGenerated(ctx context.Context, users map[store.ID]time.Time) error {
	ref, ok := m.indexRef()
	if !ok {
		return nil
	}
	raw, err := json.Marshal(users)
	if err != nil {
		return err
	}
	return m.services().Secrets.Put(ctx, ref, raw)
}

func (m *Module) noteGenerated(ctx context.Context, user store.ID) error {
	m.gen.Lock()
	defer m.gen.Unlock()
	users, err := m.generatedUsers(ctx)
	if err != nil {
		return err
	}
	if _, ok := users[user]; !ok {
		users[user] = time.Time{}
	}
	return m.saveGenerated(ctx, users)
}

// keepGenerated removes the passwords of users gone for longer than change
// sets are kept, past which no undo can bring them back.
func (m *Module) keepGenerated(ctx context.Context, now time.Time) error {
	svc := m.services()
	if svc == nil || svc.Secrets == nil {
		return nil
	}
	m.gen.Lock()
	defer m.gen.Unlock()
	users, err := m.generatedUsers(ctx)
	if err != nil {
		return err
	}
	changed := false
	for id, gone := range users {
		_, err := svc.Store.Get(ctx, id)
		switch {
		case err == nil:
			if !gone.IsZero() {
				users[id], changed = time.Time{}, true
			}
		case !store.ErrNotFound.Is(err):
			return err
		case gone.IsZero():
			users[id], changed = now, true
		case now.Sub(gone) > 31*24*time.Hour:
			if err := svc.Secrets.Delete(ctx, generatedRef(id)); err != nil && !secrets.ErrNotFound.Is(err) {
				return err
			}
			delete(users, id)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return m.saveGenerated(ctx, users)
}

type provisioning struct{ m *Module }

var (
	_ capabilities.DatabaseProvisioning = (*provisioning)(nil)
	_ capabilities.DatabaseCopies       = (*provisioning)(nil)
)

var provisionNamePattern = lazyregexp.New(`^[a-z][a-z0-9_]{0,23}$`)

// Engines implements capabilities.DatabaseProvisioning.
func (p *provisioning) Engines(ctx context.Context, rd store.Reader) ([]capabilities.DatabaseEngine, error) {
	running := map[string]bool{}
	defaults := map[capabilities.DatabaseFamily]string{}
	if err := eachServer(ctx, rd, func(s *store.Object[ServerSpec, ServerStatus]) {
		key := s.Spec.Engine + " " + s.Spec.Version
		running[key] = running[key] || s.Status.Phase == store.PhaseReady
		if s.Spec.Default && s.Scope.Level == store.ScopeServer {
			defaults[familyOf(s.Spec.Engine)] = key
		}
	}); err != nil {
		return nil, err
	}
	var out []capabilities.DatabaseEngine
	for _, e := range engines {
		for _, v := range e.Versions {
			key := e.ID + " " + v.Version
			def, ok := defaults[e.Family]
			if !ok {
				def = familyDefaults[e.Family] + " " + mustEngine(familyDefaults[e.Family]).defaultVersion().Version
			}
			out = append(out, capabilities.DatabaseEngine{
				Engine: e.ID, Family: e.Family, Version: v.Version, Installed: running[key], Default: def == key,
			})
		}
	}
	return out, nil
}

func mustEngine(id string) engine {
	e, _ := engineByID(id)
	return e
}

// choice is the engine and version a request gets.
func (p *provisioning) choice(ctx context.Context, rd store.Reader, req capabilities.DatabaseRequest) (string, string, error) {
	if req.Engine != "" {
		e, ok := engineByID(req.Engine)
		if !ok {
			return "", "", ErrNoEngine.New("engine", req.Engine)
		}
		v := req.Version
		if v == "" {
			v = e.defaultVersion().Version
		}
		if _, ok := e.version(v); !ok {
			return "", "", ErrNoEngine.New("engine", engineTitle(req.Engine, v))
		}
		return e.ID, v, nil
	}
	family := req.Family
	if family == "" {
		family = capabilities.DatabaseMySQL
	}
	engineID, ok := familyDefaults[family]
	if !ok {
		return "", "", ErrNoEngine.New("engine", string(family))
	}
	version := mustEngine(engineID).defaultVersion().Version
	// The default server of the family is one for the whole cluster.
	err := eachServer(ctx, rd, func(s *store.Object[ServerSpec, ServerStatus]) {
		if s.Spec.Default && s.Scope.Level == store.ScopeServer && familyOf(s.Spec.Engine) == family {
			engineID, version = s.Spec.Engine, s.Spec.Version
		}
	})
	return engineID, version, err
}

// ownerServer is the server of a cluster a request's owner runs on: the
// one the request names, or its account's.
func ownerServer(ctx context.Context, rd store.Reader, req capabilities.DatabaseRequest) store.ID {
	if req.Server != "" || req.Owner.Scope.Level != store.ScopeAccount {
		return req.Server
	}
	if r, err := rd.Get(ctx, req.Owner.Scope.ID); err == nil {
		return r.Server
	}
	return ""
}

// shortEngine names an engine and version in a server's name.
func shortEngine(engineID, version string) string {
	short := map[string]string{
		engineMariaDB: "mariadb", engineMySQL: "mysql", enginePercona: "percona", enginePostgreSQL: "pg",
		engineValkey: "valkey", engineMemcached: "memcached",
	}[engineID]
	return short + strings.ReplaceAll(version, ".", "")
}

// serverFor finds the server a request's database goes on: the account's
// own for a dedicated one, or the shared one of its engine and version,
// preferring one on the server the owner runs on, then the default; it
// makes one when there is none, which the cluster's placement puts on a
// server with the databases role.
func (p *provisioning) server(ctx context.Context, rd store.Reader, req capabilities.DatabaseRequest, engineID, version, slug string) (*store.Object[ServerSpec, ServerStatus], []changeset.Change, error) {
	scope := store.ServerScope()
	if req.Dedicated && req.Owner.Scope.Level == store.ScopeAccount {
		scope = req.Owner.Scope
	}
	from := ownerServer(ctx, rd, req)
	rank := func(s *store.Object[ServerSpec, ServerStatus]) int {
		n := 0
		if s.Server == from {
			n += 2
		}
		if s.Spec.Default {
			n++
		}
		return n
	}
	var best *store.Object[ServerSpec, ServerStatus]
	names := map[string]bool{}
	defaultTaken := false
	if err := eachServer(ctx, rd, func(s *store.Object[ServerSpec, ServerStatus]) {
		names[s.Spec.Name] = true
		if s.Spec.Default && sameFamily(s.Spec.Engine, engineID) && s.Scope.Level == store.ScopeServer {
			defaultTaken = true
		}
		if s.Scope != scope || s.Spec.Engine != engineID || s.Spec.Version != version || s.Labels[capabilities.OwnerLabel] != "" {
			return
		}
		if best == nil || rank(s) > rank(best) {
			best = s
		}
	}); err != nil {
		return nil, nil, err
	}
	if best != nil {
		return best, nil, nil
	}
	name := shortEngine(engineID, version)
	if scope.Level == store.ScopeAccount {
		name = truncate(slug, 11) + "-" + name
	}
	for i := 2; names[name]; i++ {
		name = strings.TrimSuffix(truncate(name, 17), "-") + fmt.Sprintf("-%d", i)
	}
	spec := ServerSpec{Name: name, Engine: engineID, Version: version, Default: scope.Level == store.ScopeServer && !defaultTaken}
	anchor := store.ID("")
	if scope.Level == store.ScopeAccount {
		anchor = scope.ID
	}
	id := derivedID(Server.Info().Prefix, anchor, "server", engineID, version, string(req.Server))
	obj := &store.Object[ServerSpec, ServerStatus]{Meta: store.Meta{ID: id, Kind: Server.Name(), Scope: scope, Server: req.Server}, Spec: spec}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, nil, err
	}
	return obj, []changeset.Change{{Op: changeset.OpCreate, Kind: Server.Name(), ID: id, Scope: scope, Server: req.Server, Spec: raw}}, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// freeName returns base, or base with part of the owner's ID added when
// another resource of the server has it, so two owners asking for the
// same name get different ones.
func freeName(base string, max int, taken func(string) bool, owner store.ID) string {
	name := truncate(base, max)
	if !taken(name) {
		return name
	}
	sum := sha256.Sum256([]byte(owner))
	suffix := "_" + hex.EncodeToString(sum[:3])
	return truncate(base, max-len(suffix)) + suffix
}

// Provision implements capabilities.DatabaseProvisioning.
func (p *provisioning) Provision(ctx context.Context, rd store.Reader, req capabilities.DatabaseRequest) (capabilities.DatabasePlan, error) {
	if err := req.Owner.Validate(); err != nil {
		return capabilities.DatabasePlan{}, err
	}
	if !provisionNamePattern.MatchString(req.Name) {
		return capabilities.DatabasePlan{}, fmt.Errorf("the database's name %q: use up to 24 lowercase letters, digits and underscores, starting with a letter", req.Name)
	}
	engineID, version, err := p.choice(ctx, rd, req)
	if err != nil {
		return capabilities.DatabasePlan{}, err
	}
	slug, err := accountSlug(ctx, rd, req.Owner.Scope)
	if err != nil {
		return capabilities.DatabasePlan{}, err
	}
	labels := req.Owner.Labels(nil)
	if !mustEngine(engineID).sql() {
		return p.cache(ctx, rd, req, engineID, version, slug, labels)
	}
	srv, changes, err := p.server(ctx, rd, req, engineID, version, slug)
	if err != nil {
		return capabilities.DatabasePlan{}, err
	}
	dbID := derivedID(Database.Info().Prefix, req.Owner.ID, "database", req.Name)
	userID := derivedID(User.Info().Prefix, req.Owner.ID, "user", req.Name)
	prefix := slug
	if prefix == "" {
		prefix = req.Owner.ID.Prefix()
	}
	existingDB, err := Database.Get(ctx, rd, dbID)
	if err != nil && !store.ErrNotFound.Is(err) {
		return capabilities.DatabasePlan{}, err
	}
	existingUser, err := User.Get(ctx, rd, userID)
	if err != nil && !store.ErrNotFound.Is(err) {
		return capabilities.DatabasePlan{}, err
	}
	if existingDB != nil && !existingDB.Deleted() {
		srv, err = Server.Get(ctx, rd, existingDB.Spec.Server)
		if err != nil {
			return capabilities.DatabasePlan{}, err
		}
		changes = nil
	}
	var dbName, username string
	if existingDB != nil && !existingDB.Deleted() {
		dbName = existingDB.Spec.Name
	} else {
		others, err := listOf(ctx, rd, Database, map[string]string{"onServer": string(srv.ID)})
		if err != nil {
			return capabilities.DatabasePlan{}, err
		}
		dbName = freeName(prefix+"_"+req.Name, 48, func(n string) bool {
			return slices.ContainsFunc(others, func(o *store.Object[DatabaseSpec, DatabaseStatus]) bool { return o.Spec.Name == n && o.ID != dbID })
		}, req.Owner.ID)
		charset := req.Charset
		if charset == "" && mysqlLike(engineID) {
			charset = "utf8mb4"
		}
		if !mysqlLike(srv.Spec.Engine) {
			charset = ""
		}
		raw, err := json.Marshal(DatabaseSpec{Server: srv.ID, Name: dbName, Charset: charset, Description: "For " + string(req.Owner.ID)})
		if err != nil {
			return capabilities.DatabasePlan{}, err
		}
		changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: Database.Name(), ID: dbID, Scope: req.Owner.Scope, Server: srv.Server, Spec: raw, Labels: maps.Clone(labels)})
	}
	pwRef, err := p.m.ensurePassword(ctx, userID)
	if err != nil {
		return capabilities.DatabasePlan{}, err
	}
	if existingUser != nil && !existingUser.Deleted() {
		// A user kept as a hash alone, as one from an archive may be, has
		// no password to hand out.
		username = existingUser.Spec.Username
		pwRef = secrets.Ref(existingUser.Spec.Password)
	} else {
		others, err := listOf(ctx, rd, User, map[string]string{"onServer": string(srv.ID)})
		if err != nil {
			return capabilities.DatabasePlan{}, err
		}
		username = freeName(dbName, 32, func(n string) bool {
			return slices.ContainsFunc(others, func(o *store.Object[UserSpec, UserStatus]) bool { return o.Spec.Username == n && o.ID != userID })
		}, req.Owner.ID)
		raw, err := json.Marshal(UserSpec{
			Server: srv.ID, Username: username, Password: string(pwRef),
			Grants: []Grant{{Database: dbID, Access: accessAll}}, Description: "For " + string(req.Owner.ID),
		})
		if err != nil {
			return capabilities.DatabasePlan{}, err
		}
		changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: User.Name(), ID: userID, Scope: req.Owner.Scope, Server: srv.Server, Spec: raw, Labels: maps.Clone(labels)})
	}
	ref, err := refFor(ctx, rd, srv, false)
	if err != nil {
		return capabilities.DatabasePlan{}, err
	}
	conn := connectionOf(ref, dbName, username, pwRef)
	return capabilities.DatabasePlan{Changes: changes, Database: dbID, User: userID, Connection: conn}, nil
}

// cache makes a key-value server of an owner's own, reached on its socket
// by the owner alone.
func (p *provisioning) cache(ctx context.Context, rd store.Reader, req capabilities.DatabaseRequest, engineID, version, slug string, labels map[string]string) (capabilities.DatabasePlan, error) {
	id := derivedID(Server.Info().Prefix, req.Owner.ID, "cache", req.Name)
	existing, err := Server.Get(ctx, rd, id)
	if err != nil && !store.ErrNotFound.Is(err) {
		return capabilities.DatabasePlan{}, err
	}
	if existing != nil && !existing.Deleted() {
		ref, err := refFor(ctx, rd, existing, false)
		if err != nil {
			return capabilities.DatabasePlan{}, err
		}
		return capabilities.DatabasePlan{Database: id, Connection: connectionOf(ref, "", "", passwordOf(existing))}, nil
	}
	ownAccount := req.Owner.Scope.Level == store.ScopeAccount
	if !ownAccount && engineID == engineMemcached {
		// Every process on the machine could reach it, and Memcached runs
		// without a sign-in: few of the clients sites use speak its SASL or
		// its authentication file.
		return capabilities.DatabasePlan{}, ErrCacheNoSignIn.New("owner", string(req.Owner.ID))
	}
	sum := sha256.Sum256([]byte(string(req.Owner.ID) + "\x00" + req.Name))
	spec := ServerSpec{
		Name: "cache-" + hex.EncodeToString(sum[:5]), Engine: engineID, Version: version, MemoryMB: defaultCacheMB,
		Description: "Object cache for " + string(req.Owner.ID),
	}
	if engineID == engineValkey {
		spec.Persistence = "none"
	}
	if !ownAccount {
		// A cache of the server's own is reached on loopback, since no
		// account owns its socket, and its clients sign in.
		port, err := freePort(ctx, rd, mustEngine(engineID).Port, id)
		if err != nil {
			return capabilities.DatabasePlan{}, err
		}
		spec.Port = port
	}
	if needsPassword(engineID, req.Owner.Scope, spec.Port) {
		pw, err := p.m.ensurePassword(ctx, id)
		if err != nil {
			return capabilities.DatabasePlan{}, err
		}
		spec.Password = string(pw)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return capabilities.DatabasePlan{}, err
	}
	ref := ServerRef{Name: spec.Name, Engine: engineID, Version: version, Account: slug, Port: spec.Port}
	return capabilities.DatabasePlan{
		Changes:    []changeset.Change{{Op: changeset.OpCreate, Kind: Server.Name(), ID: id, Scope: req.Owner.Scope, Server: req.Server, Spec: raw, Labels: labels}},
		Database:   id,
		Connection: connectionOf(ref, "", "", secrets.Ref(spec.Password)),
	}, nil
}

// connectionOf says how an owner reaches a database.
func connectionOf(ref ServerRef, database, username string, password secrets.Ref) capabilities.DatabaseConnection {
	e := ref.engine()
	conn := capabilities.DatabaseConnection{
		Engine: ref.Engine, Family: e.Family, Version: ref.Version, Socket: ref.Socket(),
		Database: database, Username: username, Password: password,
	}
	if ref.Port > 0 {
		conn.Host, conn.Port = "127.0.0.1", ref.Port
	}
	if ref.Engine == enginePostgreSQL {
		conn.Port = ref.postgresPort()
	}
	return conn
}

// Release implements capabilities.DatabaseProvisioning: the owner's users,
// databases and caches go. Shared and dedicated servers stay, for the
// others on them.
func (p *provisioning) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	return capabilities.ReleaseOwned(ctx, rd, owner, User.Name(), Database.Name(), Server.Name())
}

// CopySteps implements capabilities.DatabaseCopies: the copy reaches both
// servers on their sockets, as a clone's does.
func (p *provisioning) CopySteps(ctx context.Context, rd store.Reader, from, to store.ID) ([]agent.Step, error) {
	src, err := Database.Get(ctx, rd, from)
	if err != nil {
		return nil, fmt.Errorf("the database copied: %w", err)
	}
	dst, err := Database.Get(ctx, rd, to)
	if err != nil {
		return nil, fmt.Errorf("the database copied into: %w", err)
	}
	srcServer, fromRef, err := serverOf(ctx, rd, src.Spec.Server)
	if err != nil {
		return nil, err
	}
	dstServer, toRef, err := serverOf(ctx, rd, dst.Spec.Server)
	if err != nil {
		return nil, err
	}
	if srcServer.Server != dstServer.Server {
		return nil, ErrCopyElsewhere.New("source", src.Spec.Name, "database", dst.Spec.Name,
			"from", p.m.placeName(ctx, rd, srcServer.Server), "to", p.m.placeName(ctx, rd, dstServer.Server))
	}
	in := databaseInput(toRef, dst.Spec)
	return []agent.Step{CopyDatabase.Titled("Copy "+src.Spec.Name+" into "+dst.Spec.Name, CopyInput{
		From: fromRef, FromDatabase: src.Spec.Name, To: toRef, ToDatabase: dst.Spec.Name,
		Replace: true, Charset: in.Charset, Collation: in.Collation,
	})}, nil
}

// Connection implements capabilities.DatabaseProvisioning.
func (p *provisioning) Connection(ctx context.Context, rd store.Reader, database store.ID) (capabilities.DatabaseConnection, error) {
	r, err := rd.Get(ctx, database)
	if err != nil {
		return capabilities.DatabaseConnection{}, err
	}
	if r.Kind == Server.Name() {
		srv, err := Server.Decode(r)
		if err != nil {
			return capabilities.DatabaseConnection{}, err
		}
		ref, err := refFor(ctx, rd, srv, false)
		if err != nil {
			return capabilities.DatabaseConnection{}, err
		}
		return p.m.cluster(ctx, rd).reach(ctx, rd, connectionOf(ref, "", "", passwordOf(srv)), srv, srv.Meta)
	}
	db, err := Database.Get(ctx, rd, database)
	if err != nil {
		return capabilities.DatabaseConnection{}, err
	}
	srv, ref, err := serverOf(ctx, rd, db.Spec.Server)
	if err != nil {
		return capabilities.DatabaseConnection{}, err
	}
	users, err := usersOf(ctx, rd, db.ID)
	if err != nil {
		return capabilities.DatabaseConnection{}, err
	}
	owner := db.Labels[capabilities.OwnerLabel]
	var pick *store.Object[UserSpec, UserStatus]
	for _, u := range users {
		full := slices.ContainsFunc(u.Spec.Grants, func(g Grant) bool { return g.Database == db.ID && g.Access == accessAll })
		if !full {
			continue
		}
		if pick == nil || (owner != "" && u.Labels[capabilities.OwnerLabel] == owner) {
			pick = u
		}
	}
	conn := connectionOf(ref, db.Spec.Name, "", "")
	if pick != nil {
		conn = connectionOf(ref, db.Spec.Name, pick.Spec.Username, secrets.Ref(pick.Spec.Password))
	}
	return p.m.cluster(ctx, rd).reach(ctx, rd, conn, srv, db.Meta)
}
