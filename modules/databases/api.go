package databases

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var tags = []string{"Databases"}

// EngineVersion is a version of an engine servers can run.
type EngineVersion struct {
	Version string `json:"version" doc:"The version" example:"11.8"`
	Default bool   `json:"default,omitempty" doc:"Whether new servers of the engine get it when they name no version"`
	// Installed says a server of the version runs on this machine.
	Installed bool `json:"installed,omitempty" doc:"Whether a server of the version runs already, so making another downloads nothing"`
	// Source is where the version comes from, which for MariaDB differs
	// between Debian's version and the others.
	Source string `json:"source" enum:"debian,pgdg,archive" doc:"Where the version's software comes from: Debian, the PostgreSQL project's repository, or the vendor's archives"`
	// Architectures are the machines it runs on.
	Architectures []string `json:"architectures" doc:"The machine architectures the version runs on, such as amd64 and arm64" example:"[\"amd64\",\"arm64\"]"`
}

// EngineInfo is an engine servers can run.
type EngineInfo struct {
	ID     string                      `json:"id" doc:"The engine's id" example:"mariadb"`
	Title  string                      `json:"title" doc:"The engine's name" example:"MariaDB"`
	Family capabilities.DatabaseFamily `json:"family" enum:"mysql,postgresql,keyvalue" doc:"What its clients speak"`
	// Source is where its default version comes from.
	Source   string          `json:"source" enum:"debian,pgdg,archive" doc:"Where its default version's software comes from: Debian, the PostgreSQL project's repository, or the vendor's archives"`
	Port     int             `json:"port" doc:"The engine's usual port"`
	Versions []EngineVersion `json:"versions" doc:"The versions servers can run, newest first"`
	// Default is the engine a family's databases get when they name none.
	Default bool `json:"default,omitempty" doc:"Whether databases of its family get it when they name no engine"`
}

// engineCatalog describes every engine and version servers can run,
// marking those a server runs already, which running holds by engine and
// version.
func engineCatalog(running map[string]bool) []EngineInfo {
	out := make([]EngineInfo, 0, len(engines))
	for _, e := range engines {
		info := EngineInfo{
			ID: e.ID, Title: e.Title, Family: e.Family, Source: e.sourceOf(e.defaultVersion()), Port: e.Port,
			Default: familyDefaults[e.Family] == e.ID,
		}
		for _, v := range e.Versions {
			info.Versions = append(info.Versions, EngineVersion{
				Version: v.Version, Default: v.Default, Installed: running[e.ID+" "+v.Version],
				Source: e.sourceOf(v), Architectures: v.architectures(),
			})
		}
		out = append(out, info)
	}
	return out
}

type enginesOutput struct {
	Body struct {
		Engines []EngineInfo `json:"engines" doc:"Every engine Racksail runs"`
	}
}

type compatibilityInput struct {
	ID      store.ID `path:"id" doc:"The server's ID"`
	Engine  string   `query:"engine" required:"true" enum:"mariadb,mysql,percona,postgresql" doc:"The engine to check a switch to"`
	Version string   `query:"version" required:"true" doc:"The version to check a switch to"`
}

type compatibilityOutput struct {
	Body Compatibility
}

type rotateInput struct {
	api.ChangeParams
	ID   store.ID `path:"id" doc:"The user's ID"`
	Body *struct {
		// Password is the new password; one is made when it is left out.
		Password string `json:"password,omitempty" minLength:"12" maxLength:"512" doc:"The new password, at least 12 characters; a strong one is made when left out"`
	}
}

type cloneInput struct {
	api.ChangeParams
	ID   store.ID `path:"id" doc:"The database to copy"`
	Body struct {
		Name string `json:"name" doc:"The copy's name on its server; on a shared server it starts with the account's name" example:"acme_shop_staging"`
		// Server is where the copy goes; the original's server when left
		// out.
		Server store.ID `json:"server,omitempty" doc:"The server the copy goes on, of the same family; the original's when left out"`
		// CopyGrants gives the original's users the same access to the
		// copy.
		CopyGrants bool `json:"copyGrants,omitempty" doc:"Whether the original's users get the same access to the copy"`
	}
}

type adminerInput struct {
	api.KeyedParams
	ID   store.ID `path:"id" doc:"The database to open"`
	Body *struct {
		User store.ID `json:"user,omitempty" doc:"The database user to sign in as; one with all access to the database when left out"`
	}
}

// AdminerLink is a one-time link that opens a database in Adminer.
type AdminerLink struct {
	URL string `json:"url,omitempty" doc:"The link, which signs in once; empty for a dry run, and where Adminer has a port in place of a host name"`
	// Port and Path are the link where Adminer has no host name: which name
	// or address of the server it starts with is for whoever opens it.
	Port      int       `json:"port,omitempty" doc:"The port of the server the link is at, when Adminer has no host name: it opens over HTTPS at any name or address the server is reached at" example:"62000"`
	Path      string    `json:"path,omitempty" doc:"The link's path and query at that port, which sign in once"`
	ExpiresAt time.Time `json:"expiresAt,omitzero" doc:"When the link stops working if nobody used it"`
	Username  string    `json:"username" doc:"The database user Adminer signs in as"`
}

type adminerOutput struct {
	Body AdminerLink
}

// Placement is a server new databases of an account can go on, as those
// who make them see it: an account's people can't read the shared servers
// themselves.
type Placement struct {
	ID      store.ID `json:"id" doc:"The server's ID"`
	Name    string   `json:"name" doc:"The server's name" example:"main"`
	Engine  string   `json:"engine" enum:"mariadb,mysql,percona,postgresql" doc:"The engine it runs"`
	Version string   `json:"version" doc:"The engine's version" example:"11.8"`
	// Shared says the server is the machine's, which every account uses,
	// rather than one dedicated to the account.
	Shared  bool `json:"shared,omitempty" doc:"Whether every account on this machine uses the server, rather than this account alone"`
	Default bool `json:"default,omitempty" doc:"Whether new databases go to it when they name no server"`
}

type placementsInput struct {
	Account store.ID `query:"account" doc:"The account the databases are for; the server's own databases when left out"`
}

type placementsOutput struct {
	Body struct {
		Servers []Placement `json:"servers" doc:"The servers, the default first"`
	}
}

// placements lists where new databases of a scope can go.
func placements(ctx context.Context, rd store.Reader, scope store.Scope) ([]Placement, error) {
	places, err := placesFor(ctx, rd, scope)
	if err != nil {
		return nil, err
	}
	def := defaultPlace(places)
	out := make([]Placement, 0, len(places))
	for _, s := range places {
		out = append(out, Placement{
			ID: s.ID, Name: s.Spec.Name, Engine: s.Spec.Engine, Version: s.Spec.Version,
			Shared: s.Scope.Level != store.ScopeAccount, Default: s.ID == def,
		})
	}
	slices.SortStableFunc(out, func(a, b Placement) int { return cmpBool(!a.Default, !b.Default) })
	return out, nil
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)

	op := huma.Operation{
		OperationID: "getDatabasesEngines", Method: http.MethodGet, Path: api.Prefix + "/databases/engines", Tags: tags, Security: api.Protected,
		Summary: "List the database engines",
		Description: "Lists every engine and version database servers can run, where its software comes from, the machines it runs on, " +
			"and which run on this machine already, so making another server of them downloads nothing.",
	}
	api.Describe(&op, api.Info{Kind: Server.Name(), Operation: "engines", Permission: string(auth.KindPermission(Server.Name(), "read")), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*enginesOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Server.Name(), "read"), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		out := &enginesOutput{}
		running := map[string]bool{}
		if err := eachServer(ctx, svc.Store, func(s *store.Object[ServerSpec, ServerStatus]) {
			running[s.Spec.Engine+" "+s.Spec.Version] = true
		}); err != nil {
			return nil, err
		}
		out.Body.Engines = engineCatalog(running)
		return out, nil
	})

	op = huma.Operation{
		OperationID: "listDatabasesPlacements", Method: http.MethodGet, Path: api.Prefix + "/databases/placements", Tags: tags, Security: api.Protected,
		Summary: "List the servers new databases can go on",
		Description: "Lists the database servers an account's new databases and users can go on, the default one first: the servers every account " +
			"shares and those dedicated to the account. Anyone who may make databases for the account may list them, without reading the servers themselves.",
	}
	api.Describe(&op, api.Info{Kind: Database.Name(), Operation: "placements", Permission: string(auth.KindPermission(Database.Name(), "create")), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *placementsInput) (*placementsOutput, error) {
		scope := store.ServerScope()
		if in.Account != "" {
			scope = store.AccountScope(in.Account)
		}
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Database.Name(), "create"), auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		out := &placementsOutput{}
		var err error
		out.Body.Servers, err = placements(ctx, svc.Store, scope)
		return out, err
	})

	op = huma.Operation{
		OperationID: "checkDatabasesServerCompatibility", Method: http.MethodGet, Path: api.Prefix + "/databases/servers/{id}/compatibility", Tags: tags, Security: api.Protected,
		Summary: "Check whether a server can switch engines",
		Description: "Inspects what a running server's databases use, such as storage engines, column types and collations, and lists what " +
			"stands in the way of switching it to another engine or version: blocking problems first, then warnings a switch can accept.",
	}
	api.Describe(&op, api.Info{Kind: Server.Name(), Operation: "compatibility", Permission: string(auth.KindPermission(Server.Name(), "read")), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *compatibilityInput) (*compatibilityOutput, error) {
		srv, err := Server.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, srv.Meta); err != nil {
			return nil, err
		}
		if _, _, err := checkEngine(in.Engine, in.Version); err != nil {
			return nil, i18n.Invalid(i18n.Field("version", i18n.ErrBadValue, "reason", err.Error()))
		}
		ref, err := refFor(ctx, svc.Store, srv, true)
		if err != nil {
			return nil, err
		}
		client, err := m.agentOn(ctx, srv.Server)
		if err != nil {
			return nil, err
		}
		facts, err := InspectServer.Call(ctx, client, ServerInput{Server: ref}, agent.CallOptions{Owner: srv.ID})
		if err != nil {
			return nil, err
		}
		machine, err := agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{Owner: srv.ID})
		if err != nil {
			return nil, err
		}
		return &compatibilityOutput{Body: compatibility(ref.Engine, ref.Version, in.Engine, in.Version, facts, machine.Arch)}, nil
	})

	op = huma.Operation{
		OperationID: "rotateDatabasesUserPassword", Method: http.MethodPost, Path: api.Prefix + "/databases/users/{id}/rotate-password", Tags: tags, Security: api.Protected,
		Summary: "Rotate a database user's password",
		Description: "Gives a database user a new password, the one sent or a strong one made for it, as a change of the user you can preview and undo. " +
			"The server takes it over its own protocol; apps the user was made for pick it up, and databases.user.password_rotated says it changed.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the settings; its job sets the password on the server"),
	}
	api.Describe(&op, api.Info{Kind: User.Name(), Operation: "rotate_password", Permission: string(auth.KindPermission(User.Name(), "update")), Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *rotateInput) (*api.ChangeSetOutput, error) {
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			u, err := User.Get(ctx, svc.Store, in.ID)
			if err != nil {
				return changeset.Request{}, err
			}
			pw := ""
			if in.Body != nil {
				pw = in.Body.Password
			}
			if pw == "" {
				if pw, err = newPassword(); err != nil {
					return changeset.Request{}, err
				}
			}
			spec := u.Spec
			spec.PasswordHash = ""
			raw, err := json.Marshal(spec)
			if err != nil {
				return changeset.Request{}, err
			}
			return changeset.Request{
				Title: "Rotate the password of " + u.Spec.Username,
				Changes: []changeset.Change{{
					Op: changeset.OpUpdate, Kind: User.Name(), ID: u.ID, Revision: u.Revision, Spec: raw, Labels: maps.Clone(u.Labels),
					Secrets: map[string]string{"password": pw},
				}},
			}, nil
		})
	})

	op = huma.Operation{
		OperationID: "cloneDatabasesDatabase", Method: http.MethodPost, Path: api.Prefix + "/databases/databases/{id}/clone", Tags: tags, Security: api.Protected,
		Summary: "Copy a database for staging",
		Description: "Makes a new database that starts as a copy of another, on the same server or another of the same family, as a clone for staging. " +
			"Its users can get the same access to the copy. The copy is a change you can preview and undo.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the settings; its job makes the copy"),
	}
	api.Describe(&op, api.Info{Kind: Database.Name(), Operation: "clone", Permission: string(auth.KindPermission(Database.Name(), "create")), Risk: store.RiskLow, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *cloneInput) (*api.ChangeSetOutput, error) {
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			return cloneRequest(ctx, svc, in.ID, in.Body.Name, in.Body.Server, in.Body.CopyGrants)
		})
	})

	op = huma.Operation{
		OperationID: "openDatabasesDatabaseInAdminer", Method: http.MethodPost, Path: api.Prefix + "/databases/databases/{id}/adminer", Tags: tags, Security: api.Protected,
		Summary: "Open a database in Adminer",
		Description: "Answers with a one-time link that opens a database in Adminer, signed in as one of its users with all access to it, or the one named. " +
			"The link works once, within two minutes; Adminer takes no passwords of its own. Opening is recorded in the audit log.",
	}
	api.Describe(&op, api.Info{Kind: Database.Name(), Operation: "adminer", Permission: string(PermAdminer), Risk: store.RiskMedium})
	huma.Register(a, op, func(ctx context.Context, in *adminerInput) (*adminerOutput, error) {
		return api.Keyed(ctx, "openDatabasesDatabaseInAdminer", in.KeyedParams, func() (*adminerOutput, error) {
			var user store.ID
			if in.Body != nil {
				user = in.Body.User
			}
			link, err := m.openAdminer(ctx, svc, in.ID, user, in.DryRun)
			if err != nil {
				return nil, err
			}
			return &adminerOutput{Body: link}, nil
		})
	})
}

// cloneRequest builds the change set that copies a database.
func cloneRequest(ctx context.Context, svc *modules.Services, id store.ID, name string, server store.ID, copyGrants bool) (changeset.Request, error) {
	src, err := Database.Get(ctx, svc.Store, id)
	if err != nil {
		return changeset.Request{}, err
	}
	if server == "" {
		server = src.Spec.Server
	}
	// The copy takes the quota of a database already over it.
	if src.Status.WriteLocked && !src.Spec.KeepWritable {
		return changeset.Request{}, ErrWriteLocked.New("database", src.Spec.Name)
	}
	if err := checkCopy(ctx, svc, src, server); err != nil {
		return changeset.Request{}, err
	}
	copyID := store.NewID(Database.Info().Prefix)
	spec := DatabaseSpec{
		Server: server, Name: name, Charset: src.Spec.Charset, Collation: src.Spec.Collation, QuotaBytes: src.Spec.QuotaBytes,
		KeepWritable: src.Spec.KeepWritable, Source: &DatabaseSource{Database: src.ID}, Description: "Copy of " + src.Spec.Name,
	}
	if target, err := Server.Get(ctx, svc.Store, server); err == nil && !mysqlLike(target.Spec.Engine) {
		spec.Charset, spec.Collation = "", ""
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return changeset.Request{}, err
	}
	changes := []changeset.Change{{Op: changeset.OpCreate, Kind: Database.Name(), ID: copyID, Scope: src.Scope, Server: src.Server, Spec: raw}}
	if copyGrants {
		users, err := usersOf(ctx, svc.Store, src.ID)
		if err != nil {
			return changeset.Request{}, err
		}
		for _, u := range users {
			if u.Spec.Server != server {
				continue
			}
			i := slices.IndexFunc(u.Spec.Grants, func(g Grant) bool { return g.Database == src.ID })
			us := u.Spec
			us.Grants = append(slices.Clone(us.Grants), Grant{Database: copyID, Access: us.Grants[i].Access})
			raw, err := json.Marshal(us)
			if err != nil {
				return changeset.Request{}, err
			}
			changes = append(changes, changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: u.ID, Revision: u.Revision, Spec: raw, Labels: maps.Clone(u.Labels)})
		}
	}
	return changeset.Request{Title: "Copy " + src.Spec.Name + " as " + name, Changes: changes}, nil
}

// checkCopy checks what a database uses against the engine and version of
// the server it is copied to, so a copy its engine can't take stops in its
// preview. The copy's job checks again before it dumps anything; a source
// that doesn't answer now is left to that.
func checkCopy(ctx context.Context, svc *modules.Services, src *store.Object[DatabaseSpec, DatabaseStatus], server store.ID) error {
	srcServer, from, err := serverOf(ctx, svc.Store, src.Spec.Server)
	if err != nil {
		return err
	}
	_, to, err := serverOf(ctx, svc.Store, server)
	if err != nil || !sameFamily(from.Engine, to.Engine) || (from.Engine == to.Engine && from.Version == to.Version) {
		// Validating the copy says what is wrong with its server.
		return nil
	}
	client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, srcServer.Server)
	if err != nil {
		return nil
	}
	facts, err := InspectDatabase.Call(ctx, client, DatabaseInput{Server: from, Database: src.Spec.Name}, agent.CallOptions{Owner: src.ID})
	if err != nil {
		return nil
	}
	if c := compatibility(from.Engine, from.Version, to.Engine, to.Version, facts, ""); c.Blocked() {
		return ErrCloneBlocked.New("source", src.Spec.Name, "target", c.To, "problems", c.Summary(true))
	}
	return nil
}

// openAdminer checks that someone may open a database in Adminer and
// leaves Adminer a ticket for it.
func (m *Module) openAdminer(ctx context.Context, svc *modules.Services, id, userID store.ID, dryRun bool) (AdminerLink, error) {
	db, err := Database.Get(ctx, svc.Store, id)
	if err != nil {
		return AdminerLink{}, err
	}
	if err := api.AuthorizeRead(ctx, svc.Authorizer, db.Meta); err != nil {
		return AdminerLink{}, err
	}
	if err := api.Authorize(ctx, svc.Authorizer, PermAdminer, auth.Target{Scope: db.Scope, Object: db.ID}); err != nil {
		return AdminerLink{}, err
	}
	actor, err := api.Actor(ctx)
	if err != nil {
		return AdminerLink{}, err
	}
	srv, ref, err := serverOf(ctx, svc.Store, db.Spec.Server)
	if err != nil {
		return AdminerLink{}, err
	}
	// Adminer reaches the servers beside it on their sockets.
	if srv.Server != "" {
		return AdminerLink{}, ErrAdminerElsewhere.New("database", db.Spec.Name, "server", m.placeName(ctx, svc.Store, srv.Server))
	}
	if !capabilities.Edge.Available(svc.Capabilities) {
		return AdminerLink{}, ErrAdminerNoEdge.New()
	}
	adminers, _, err := Adminer.List(ctx, svc.Store, store.Query{Limit: 1})
	if err != nil {
		return AdminerLink{}, err
	}
	if len(adminers) == 0 || adminers[0].Deleted() || adminers[0].Status.Phase != store.PhaseReady {
		return AdminerLink{}, ErrAdminerNotReady.New()
	}
	base, port, _ := m.adminerAt(ctx, adminers[0].ID)
	if base == "" && port == 0 {
		return AdminerLink{}, ErrAdminerNotReady.New()
	}
	user, password, err := adminerUser(ctx, svc, actor, db, userID)
	if err != nil {
		return AdminerLink{}, err
	}
	link := AdminerLink{Username: user.Spec.Username}
	if dryRun {
		return link, nil
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return AdminerLink{}, err
	}
	ticket := base64.RawURLEncoding.EncodeToString(raw)
	expires := time.Now().Add(ticketLifetime).UTC()
	driver, server := adminerServer(ref)
	if _, err := IssueAdminerTicket.Call(ctx, svc.Agent, TicketInput{
		ID: ticket, Driver: driver, Server: server, Username: user.Spec.Username, Password: password,
		Database: db.Spec.Name, Expires: expires.Unix(),
	}, agent.CallOptions{Owner: db.ID}); err != nil {
		return AdminerLink{}, err
	}
	audit(ctx, svc, actor, string(PermAdminer), db, "Opened "+db.Spec.Name+" in Adminer as "+user.Spec.Username)
	publish(ctx, svc, events.Event{
		Type: EventAdminerOpened, Severity: events.SeverityInfo, Subject: db.ID, Kind: Database.Name(), Scope: db.Scope, Actor: actor,
		Message: actor.Name + " opened " + db.Spec.Name + " in Adminer.",
	}, AdminerOpened{Database: db.Spec.Name, Username: user.Spec.Username})
	link.ExpiresAt = expires
	if signIn := "?racksail-ticket=" + ticket; port != 0 {
		link.Port, link.Path = port, "/"+signIn
	} else {
		link.URL = base + signIn
	}
	return link, nil
}

// adminerUser picks the user Adminer signs in as: the one asked for, or
// one with all access to the database, whose password the panel keeps.
// Only users the person may read are taken, those of the database's own
// scope first: Adminer reaches every database its user does, and a user of
// the server's own may reach other accounts' databases.
func adminerUser(ctx context.Context, svc *modules.Services, actor *auth.Actor, db *store.Object[DatabaseSpec, DatabaseStatus], want store.ID) (*store.Object[UserSpec, UserStatus], string, error) {
	users, err := usersOf(ctx, svc.Store, db.ID)
	if err != nil {
		return nil, "", err
	}
	slices.SortStableFunc(users, func(a, b *store.Object[UserSpec, UserStatus]) int {
		return cmpBool(a.Scope != db.Scope, b.Scope != db.Scope)
	})
	for _, u := range users {
		if u.Spec.Password == "" || (want != "" && u.ID != want) {
			continue
		}
		if svc.Authorizer == nil || svc.Authorizer.Authorize(ctx, actor, auth.KindPermission(User.Name(), "read"), auth.Target{Scope: u.Scope, Object: u.ID}) != nil {
			continue
		}
		if want == "" && !slices.ContainsFunc(u.Spec.Grants, func(g Grant) bool { return g.Database == db.ID && g.Access == accessAll }) {
			continue
		}
		pw, err := svc.Secrets.Get(ctx, secrets.Ref(u.Spec.Password))
		if err != nil {
			return nil, "", err
		}
		return u, string(pw), nil
	}
	return nil, "", ErrNoUserForAdminer.New("database", db.Spec.Name)
}

// cmpBool orders false before true.
func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}
