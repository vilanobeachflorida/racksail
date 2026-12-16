package databases

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// refFor returns a server's reference as its spec has it, or, with
// applied, as its data was made, which differs while it switches engines.
func refFor(ctx context.Context, rd store.Reader, srv *store.Object[ServerSpec, ServerStatus], applied bool) (ServerRef, error) {
	slug, err := accountSlug(ctx, rd, srv.Scope)
	if err != nil {
		return ServerRef{}, fmt.Errorf("the account of %s: %w", srv.Spec.Name, err)
	}
	engineID, version := srv.Spec.Engine, srv.Spec.Version
	if applied && srv.Status.Engine != "" {
		engineID, version = srv.Status.Engine, srv.Status.Version
	}
	return ServerRef{Name: srv.Spec.Name, Engine: engineID, Version: version, Account: slug, Port: srv.Spec.Port}, nil
}

// serverOf reads the server a database or user is on and its reference.
func serverOf(ctx context.Context, rd store.Reader, id store.ID) (*store.Object[ServerSpec, ServerStatus], ServerRef, error) {
	srv, err := Server.Get(ctx, rd, id)
	if err != nil {
		return nil, ServerRef{}, err
	}
	ref, err := refFor(ctx, rd, srv, false)
	return srv, ref, err
}

// installSteps install a server's engine version the first time it is
// needed; every step does nothing once it is there.
func (m *Module) installSteps(ctx context.Context, rd store.Reader, ref ServerRef) ([]agent.Step, error) {
	e := ref.engine()
	v, _ := e.version(ref.Version)
	switch e.sourceOf(v) {
	case sourceDebian:
		steps, err := modules.InstallSteps(ctx, rd, m.Manifest(), e.Upstream, modules.Install{Packages: v.Packages})
		if err != nil {
			return nil, err
		}
		switch ref.Engine {
		case engineMariaDB:
			steps = append(steps, StopDistroUnit.Step(DistroUnitInput{Unit: "mariadb.service"}))
		case engineMemcached:
			steps = append(steps, StopDistroUnit.Step(DistroUnitInput{Unit: "memcached.service"}))
		case engineValkey:
			steps = append(steps, StopDistroUnit.Step(DistroUnitInput{Unit: "valkey-server.service"}))
		}
		return steps, nil
	case sourcePGDG:
		pkgs := make([]system.PackageRequest, len(v.Packages))
		for i, p := range v.Packages {
			pkgs[i] = system.PackageRequest{Name: p}
		}
		return []agent.Step{
			InstallVendorKey.Titled("Fetch the PostgreSQL repository's key", VendorKeyInput{Key: "pgdg"}),
			EnsurePostgresRepository.Titled("Add the PostgreSQL package repository", RepositoryInput{}),
			agent.InstallPackages.Titled("Install PostgreSQL "+ref.Version, agent.InstallPackagesInput{Packages: pkgs}),
		}, nil
	case sourceArchive:
		r := v.Release
		// The vendors' builds link against a few of Debian's libraries,
		// and MariaDB's are administered with Debian's client.
		steps, err := modules.InstallSteps(ctx, rd, m.Manifest(), "engine-libraries", modules.Install{Packages: engineLibraries})
		if err != nil {
			return nil, err
		}
		if ref.Engine == engineMariaDB {
			client, err := modules.InstallSteps(ctx, rd, m.Manifest(), e.Upstream, modules.Install{Packages: []string{"mariadb-client"}})
			if err != nil {
				return nil, err
			}
			steps = append(steps, client...)
		}
		if r.Verify == verifySignature {
			steps = append(steps, InstallVendorKey.Titled("Fetch the "+vendorKeys[r.Key].Title+" key", VendorKeyInput{Key: r.Key}))
		}
		return append(steps, InstallRelease.Titled("Install "+engineTitle(ref.Engine, ref.Version), ReleaseInput{Engine: ref.Engine, Version: ref.Version})), nil
	}
	return nil, fmt.Errorf("%s comes from nowhere Racksail installs from", e.Title)
}

// buildFor refuses an engine version whose vendor builds none for the
// machine's architecture, so the preview says so before anything is
// downloaded. A machine whose architecture isn't known yet is let through;
// the install says so then.
func buildFor(ref ServerRef, arch string) error {
	v, ok := ref.engine().version(ref.Version)
	if !ok || arch == "" || slices.Contains(v.architectures(), arch) {
		return nil
	}
	return ErrNoBuild.New("engine", engineTitle(ref.Engine, ref.Version), "arch", arch)
}

// Config points other modules patch servers' settings at.
const (
	configMySQL      = "mariadb"
	configPostgreSQL = "postgresql"
)

// serverConfig works out a server's configuration from its settings, its
// users' remote access, the sites and apps that use it from other servers
// of a cluster, and what system hooks patch into it.
func (m *Module) serverConfig(ctx context.Context, rd store.Reader, sec secrets.Reader, srv *store.Object[ServerSpec, ServerStatus], ref ServerRef) (ServerConfig, *hooks.PatchResult, error) {
	s := srv.Spec
	cfg := ServerConfig{
		Server: ref, Remote: s.RemoteAccess, MemoryMB: s.MemoryMB, MaxConnections: s.MaxConnections,
		Persistence: s.Persistence, Eviction: s.Eviction,
	}
	cluster := m.cluster(ctx, rd)
	clients, err := cluster.clients(ctx, rd, srv)
	if err != nil {
		return cfg, nil, err
	}
	if len(clients) > 0 && ref.Port > 0 {
		// Sites and apps on other servers reach it over the network, as
		// remote clients do.
		cfg.Remote = true
	}
	if r := cluster.replication(srv); r != nil {
		// So does its replica, from the server of the cluster it runs on.
		cfg.Remote, cfg.Replication = true, r
	}
	if ref.engine().sql() && !s.SlowQueries.Disabled {
		cfg.SlowQueryMS = s.SlowQueries.ThresholdMS
		if cfg.SlowQueryMS == 0 {
			cfg.SlowQueryMS = defaultSlowQueryMS
		}
	}
	if len(s.Settings) > 0 {
		cfg.Settings = map[string]string{}
		for k, v := range s.Settings {
			cfg.Settings[k] = v
		}
	}
	if ref.Engine == engineValkey {
		pwRef, err := m.valkeyPassword(ctx, srv)
		if err != nil {
			return cfg, nil, err
		}
		if pwRef != "" {
			if sec == nil {
				return cfg, nil, fmt.Errorf("the password of %s can't be read here", s.Name)
			}
			pw, err := sec.Get(ctx, pwRef)
			if err != nil {
				return cfg, nil, fmt.Errorf("the password of %s: %w", s.Name, err)
			}
			cfg.Password = string(pw)
		}
	}
	if ref.Engine == enginePostgreSQL {
		rules, err := remoteRules(ctx, rd, srv.ID)
		if err != nil {
			return cfg, nil, err
		}
		more, err := cluster.rules(ctx, rd, srv)
		if err != nil {
			return cfg, nil, err
		}
		for _, r := range more {
			if !slices.Contains(rules, r) {
				rules = append(rules, r)
			}
		}
		cfg.Rules = rules
	}
	svc := m.services()
	service := ""
	switch {
	case ref.engine().mysqlFamily():
		service = configMySQL
	case ref.Engine == enginePostgreSQL:
		service = configPostgreSQL
	}
	if service == "" || svc == nil || svc.Hooks == nil {
		return cfg, nil, nil
	}
	doc := map[string]any{"engine": ref.Engine, "version": ref.Version, "server": ref.Name, "settings": settingsDoc(cfg.Settings)}
	result, err := svc.Hooks.PatchConfig(ctx, service, "server", doc)
	if err != nil {
		return cfg, nil, err
	}
	if patched, ok := result.Config["settings"].(map[string]any); ok {
		cfg.Settings = map[string]string{}
		for k, v := range patched {
			cfg.Settings[k] = fmt.Sprint(v)
		}
	}
	return cfg, result, nil
}

func settingsDoc(settings map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range settings {
		out[k] = v
	}
	return out
}

// remoteRules are the networks a PostgreSQL server's users may connect
// from, to the databases they may use.
func remoteRules(ctx context.Context, rd store.Reader, server store.ID) ([]RemoteRule, error) {
	users, err := listOf(ctx, rd, User, map[string]string{"onServer": string(server)})
	if err != nil {
		return nil, err
	}
	var rules []RemoteRule
	for _, u := range users {
		if len(u.Spec.RemoteHosts) == 0 {
			continue
		}
		prefixes, err := remotePrefixes(u.Spec.RemoteHosts)
		if err != nil {
			return nil, err
		}
		for _, g := range u.Spec.Grants {
			db, err := Database.Get(ctx, rd, g.Database)
			if err != nil || db.Deleted() {
				continue
			}
			for _, p := range prefixes {
				rules = append(rules, RemoteRule{Database: db.Spec.Name, User: u.Spec.Username, Network: p.String()})
			}
		}
	}
	sort.Slice(rules, func(i, j int) bool {
		a, b := rules[i], rules[j]
		if a.User != b.User {
			return a.User < b.User
		}
		if a.Database != b.Database {
			return a.Database < b.Database
		}
		return a.Network < b.Network
	})
	return rules, nil
}

// unitLimits are a server's resource limits as its unit sets them.
func unitLimits(s ServerSpec) system.ResourceLimits {
	return system.ResourceLimits{
		MemoryMaxBytes:  int64(s.Limits.MemoryMaxMB) << 20,
		CPUQuotaPercent: s.Limits.CPUQuotaPercent,
	}
}

type serverReconciler struct{ m *Module }

// Concurrency keeps one server's software from installing twice at once.
func (r *serverReconciler) Concurrency() int { return 1 }

func (r *serverReconciler) Plan(ctx context.Context, obj *store.Object[ServerSpec, ServerStatus], req reconcile.Request) (reconcile.Plan, error) {
	ref, err := refFor(ctx, req.Read, obj, false)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if obj.Deleted() {
		return removeServer(ref), nil
	}
	if err := buildFor(ref, req.Facts.Arch); err != nil {
		return reconcile.Plan{}, err
	}
	var steps []agent.Step
	switching := obj.Status.Engine != "" && (obj.Status.Engine != obj.Spec.Engine || obj.Status.Version != obj.Spec.Version)
	if switching {
		old, err := refFor(ctx, req.Read, obj, true)
		if err != nil {
			return reconcile.Plan{}, err
		}
		in := SwitchInput{Server: old, Generation: obj.Generation}
		steps = append(steps,
			CheckSwitch.Titled("Check that "+old.Name+" can switch to "+engineTitle(ref.Engine, ref.Version),
				CheckSwitchInput{Server: old, Engine: ref.Engine, Version: ref.Version, Generation: obj.Generation}),
			DumpAll.Titled("Dump the databases of "+old.Name+" with "+engineTitle(old.Engine, old.Version), in),
			RetireData.Titled("Keep the data of "+engineTitle(old.Engine, old.Version)+" aside", in),
		)
	}
	install, err := r.m.installSteps(ctx, req.Read, ref)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps = append(steps, install...)
	if ref.dedicated() {
		// A replica of the server that took over here ran as a system user
		// of its own.
		steps = append(steps, HandOver.Titled("Give the data of "+ref.Name+" to the account", ServerInput{Server: ref}))
	}
	owner := system.Owner{User: ref.OSUser(), Group: ref.OSUser()}
	if ref.Account == "" {
		steps = append(steps,
			agent.EnsureUser.Titled("Make the user "+ref.Name+" runs as", agent.EnsureUserInput{
				Name: ref.OSUser(), System: true, Home: "/nonexistent", Locked: true, Comment: "Racksail database server " + ref.Name,
			}),
		)
	}
	steps = append(steps,
		agent.EnsureDir.Titled("Make the directory of "+ref.Name, agent.EnsureDirInput{Path: ref.Root(), Mode: 0o755, Parents: true}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: ref.DataDir(), Mode: 0o700, Owner: owner}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: ref.LogDir(), Mode: 0o750, Owner: owner}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: ref.DumpDir(), Mode: 0o700}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: ref.StagingDir(), Mode: 0o700}),
	)
	if ref.Account == "" {
		slice, err := sliceUnit()
		if err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(steps, agent.EnsureUnit.Titled("Install the database servers' slice", agent.EnsureUnitInput{Name: serversSlice, Content: slice}))
	}
	cfg, patch, err := r.m.serverConfig(ctx, req.Read, req.Secrets, obj, ref)
	if err != nil {
		return reconcile.Plan{}, err
	}
	unit, err := serverUnit(cfg, unitLimits(obj.Spec))
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps = append(steps,
		ConfigureServer.Titled("Configure "+ref.Name, ConfigureInput{Config: cfg}),
		InitServer.Titled("Make the data directory of "+ref.Name, ServerInput{Server: ref}),
		agent.EnsureUnit.Titled("Install the unit of "+ref.Name, agent.EnsureUnitInput{Name: ref.Unit(), Content: unit}),
		agent.EnableUnits.Step(agent.UnitsInput{Names: []string{ref.Unit()}}),
		agent.StartUnit.Titled("Start "+ref.Name, agent.UnitInput{Name: ref.Unit()}),
		PrepareServer.Titled("Wait for "+ref.Name+" to answer", ServerInput{Server: ref}),
	)
	more, err := r.m.replicationSteps(ctx, req.Secrets, obj, ref, cfg.Replication, r.m.cluster(ctx, req.Read).joined())
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps = append(steps, more...)
	if switching {
		more, err := r.m.rebuildSteps(ctx, req.Read, req.Secrets, obj.ID, ref)
		if err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(steps, more...)
		steps = append(steps, LoadAll.Titled("Load the databases into "+engineTitle(ref.Engine, ref.Version), SwitchInput{Server: ref, Generation: obj.Generation}))
	}
	plan := reconcile.Plan{
		Steps:  steps,
		Checks: []reconcile.HealthCheck{{Name: ref.Name + " runs", Type: reconcile.CheckUnit, Target: ref.Unit()}},
		Effects: []system.Effect{{
			Type: system.EffectProcess, Action: "run", Target: engineTitle(ref.Engine, ref.Version) + " " + ref.Name,
			MemoryBytes: int64(obj.Spec.MemoryMB) << 20,
		}},
	}
	if patch != nil {
		for _, f := range mustRender(cfg) {
			plan.Effects = append(plan.Effects, patch.Effects(f.Path)...)
		}
	}
	return plan, nil
}

func mustRender(cfg ServerConfig) []ConfigFile {
	files, _ := renderConfig(cfg)
	return files
}

// rebuildSteps make every database and user of a server again, as a
// switch to a new engine needs before the dumps load.
func (m *Module) rebuildSteps(ctx context.Context, rd store.Reader, sec secrets.Reader, server store.ID, ref ServerRef) ([]agent.Step, error) {
	var steps []agent.Step
	dbs, err := listOf(ctx, rd, Database, map[string]string{"onServer": string(server)})
	if err != nil {
		return nil, err
	}
	for _, db := range dbs {
		steps = append(steps, EnsureDatabase.Titled("Make the database "+db.Spec.Name, databaseInput(ref, db.Spec)))
	}
	users, err := listOf(ctx, rd, User, map[string]string{"onServer": string(server)})
	if err != nil {
		return nil, err
	}
	srv, err := Server.Get(ctx, rd, server)
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		in, err := m.userInput(ctx, rd, sec, ref, srv, u, true)
		if err != nil {
			return nil, err
		}
		steps = append(steps, EnsureUser.Titled("Make the user "+u.Spec.Username, in))
	}
	return steps, nil
}

// removeServer is what deleting a server does: its unit goes, and its
// configuration and data with it.
func removeServer(ref ServerRef) reconcile.Plan {
	steps := []agent.Step{
		agent.RemoveUnit.Titled("Remove the unit of "+ref.Name, agent.UnitInput{Name: ref.Unit()}),
		agent.RemovePath.Titled("Remove the configuration of "+ref.Name, agent.RemovePathInput{Path: ref.ConfigDir(), Recursive: true}),
		agent.RemovePath.Titled("Remove the data of "+ref.Name, agent.RemovePathInput{Path: ref.Root(), Recursive: true}),
	}
	if !ref.dedicated() {
		steps = append(steps,
			agent.DeleteUser.Titled("Remove the user "+ref.Name+" ran as", agent.DeleteUserInput{Name: ref.OSUser()}),
			agent.DeleteGroup.Step(agent.NameInput{Name: ref.OSUser()}),
		)
	}
	return reconcile.Plan{Steps: steps, Effects: []system.Effect{{
		Type: system.EffectStorage, Action: "delete", Target: ref.Root(), Detail: "the data of " + engineTitle(ref.Engine, ref.Version) + " " + ref.Name, Destructive: true,
	}}}
}

func (r *serverReconciler) Apply(ctx context.Context, obj *store.Object[ServerSpec, ServerStatus], plan reconcile.Plan, ex reconcile.Executor) (ServerStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err == nil {
		st.Replica = r.m.dropReplicas(ctx, obj, ex)
	}
	if err == nil && !obj.Deleted() {
		ref := ServerRef{Name: obj.Spec.Name, Engine: obj.Spec.Engine, Version: obj.Spec.Version, Port: obj.Spec.Port}
		st.Engine, st.Version = obj.Spec.Engine, obj.Spec.Version
		st.Unit, st.Port, st.Running = ref.Unit(), obj.Spec.Port, true
		if obj.Scope.Level == store.ScopeAccount {
			// The socket's path doesn't depend on the account.
			ref.Account = "x"
		}
		st.Socket = ref.Socket()
	}
	return st, err
}

// PlanAction implements reconcile.ActionPlanner for servers.
func (r *serverReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Server.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	ref, err := refFor(ctx, req.Read, obj, true)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	switch req.Action {
	case "restart":
		return reconcile.ActionPlan{Plan: reconcile.Plan{
			Steps:  []agent.Step{agent.RestartUnit.Titled("Restart "+ref.Name, agent.UnitInput{Name: ref.Unit()}), PrepareServer.Step(ServerInput{Server: ref})},
			Checks: []reconcile.HealthCheck{{Name: ref.Name + " runs", Type: reconcile.CheckUnit, Target: ref.Unit()}},
		}}, nil
	case "switch_engine":
		var in SwitchEngineInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if err := switchProblem(ref.Engine, ref.Version, in.Engine, in.Version); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if _, _, err := checkEngine(in.Engine, in.Version); err != nil {
			return reconcile.ActionPlan{}, err
		}
		spec := obj.Spec
		spec.Engine, spec.Version = in.Engine, in.Version
		raw, err := marshal(spec)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		// The check and the dumps run before the new settings are carried
		// out, by the generation they get.
		gen := obj.Generation + 1
		return reconcile.ActionPlan{Spec: raw, Plan: reconcile.Plan{Steps: []agent.Step{
			CheckSwitch.Titled("Check that "+ref.Name+" can switch to "+engineTitle(in.Engine, in.Version),
				CheckSwitchInput{Server: ref, Engine: in.Engine, Version: in.Version, AcceptWarnings: in.AcceptWarnings, Generation: gen}),
			DumpAll.Titled("Dump the databases of "+ref.Name, SwitchInput{Server: ref, Generation: gen}),
		}}}, nil
	}
	return reconcile.ActionPlan{}, fmt.Errorf("databases.server has no action %q", req.Action)
}

// databaseInput is a database as EnsureDatabase takes it.
func databaseInput(ref ServerRef, s DatabaseSpec) DatabaseInput {
	in := DatabaseInput{Server: ref, Database: s.Name}
	if ref.engine().mysqlFamily() {
		in.Charset, in.Collation = s.Charset, s.Collation
	}
	return in
}

type databaseReconciler struct{ m *Module }

func (r *databaseReconciler) Plan(ctx context.Context, obj *store.Object[DatabaseSpec, DatabaseStatus], req reconcile.Request) (reconcile.Plan, error) {
	srv, ref, err := serverOf(ctx, req.Read, obj.Spec.Server)
	if obj.Deleted() {
		if store.ErrNotFound.Is(err) || (err == nil && srv.Deleted()) {
			// The server's own removal takes its databases.
			return reconcile.Plan{}, nil
		}
		if err != nil {
			return reconcile.Plan{}, err
		}
		return reconcile.Plan{Steps: []agent.Step{
			DropDatabase.Titled("Delete the database "+obj.Spec.Name, DatabaseInput{Server: ref, Database: obj.Spec.Name}),
		}}, nil
	}
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps := []agent.Step{EnsureDatabase.Titled("Make the database "+obj.Spec.Name, databaseInput(ref, obj.Spec))}
	if src := obj.Spec.Source; src != nil && !obj.Status.Copied {
		source, err := Database.Get(ctx, req.Read, src.Database)
		if err != nil {
			return reconcile.Plan{}, fmt.Errorf("the database copied: %w", err)
		}
		srcServer, from, err := serverOf(ctx, req.Read, source.Spec.Server)
		if err != nil {
			return reconcile.Plan{}, err
		}
		// The copy reaches both servers on their sockets.
		if srcServer.Server != srv.Server {
			return reconcile.Plan{}, ErrCopyElsewhere.New("source", source.Spec.Name, "database", obj.Spec.Name,
				"from", r.m.placeName(ctx, req.Read, srcServer.Server), "to", r.m.placeName(ctx, req.Read, srv.Server))
		}
		steps = append(steps, CopyDatabase.Titled("Copy "+source.Spec.Name+" into "+obj.Spec.Name,
			CopyInput{From: from, FromDatabase: source.Spec.Name, To: ref, ToDatabase: obj.Spec.Name}))
	}
	return reconcile.Plan{Steps: steps}, nil
}

func (r *databaseReconciler) Apply(ctx context.Context, obj *store.Object[DatabaseSpec, DatabaseStatus], plan reconcile.Plan, ex reconcile.Executor) (DatabaseStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err == nil && obj.Spec.Source != nil {
		st.Copied = true
	}
	return st, err
}

// userInput is a user as EnsureUser takes it, with its password resolved
// and its access to databases whose writes are locked narrowed.
func userInput(ctx context.Context, rd store.Reader, sec secrets.Reader, ref ServerRef, u *store.Object[UserSpec, UserStatus], setPassword bool) (UserInput, error) {
	in := UserInput{
		Server: ref, Username: u.Spec.Username, RemoteHosts: u.Spec.RemoteHosts,
		MaxConnections: u.Spec.MaxConnections, MaxQuerySeconds: u.Spec.MaxQuerySeconds, SetPassword: setPassword,
	}
	if sec != nil {
		switch {
		case u.Spec.Password != "":
			pw, err := sec.Get(ctx, secrets.Ref(u.Spec.Password))
			if err != nil {
				return in, fmt.Errorf("the password of %s: %w", u.Spec.Username, err)
			}
			in.Password = string(pw)
		case u.Spec.PasswordHash != "":
			hash, err := sec.Get(ctx, secrets.Ref(u.Spec.PasswordHash))
			if err != nil {
				return in, fmt.Errorf("the password hash of %s: %w", u.Spec.Username, err)
			}
			in.PasswordHash = string(hash)
		}
	}
	for _, g := range u.Spec.Grants {
		db, err := Database.Get(ctx, rd, g.Database)
		if store.ErrNotFound.Is(err) {
			continue
		}
		if err != nil {
			return in, err
		}
		if db.Deleted() {
			continue
		}
		in.Grants = append(in.Grants, UserGrant{Database: db.Spec.Name, Access: g.Access, Locked: db.Status.WriteLocked && !db.Spec.KeepWritable})
	}
	sort.Slice(in.Grants, func(i, j int) bool { return in.Grants[i].Database < in.Grants[j].Database })
	return in, nil
}

// passwordRef is the reference of the password a user signs in with.
func passwordRef(s UserSpec) string {
	if s.Password != "" {
		return s.Password
	}
	return s.PasswordHash
}

type userReconciler struct{ m *Module }

func (r *userReconciler) Plan(ctx context.Context, obj *store.Object[UserSpec, UserStatus], req reconcile.Request) (reconcile.Plan, error) {
	srv, ref, err := serverOf(ctx, req.Read, obj.Spec.Server)
	if obj.Deleted() {
		if store.ErrNotFound.Is(err) || (err == nil && srv.Deleted()) {
			return reconcile.Plan{}, nil
		}
		if err != nil {
			return reconcile.Plan{}, err
		}
		var dbs []string
		for _, g := range obj.Spec.Grants {
			if db, err := Database.Get(ctx, req.Read, g.Database); err == nil {
				dbs = append(dbs, db.Spec.Name)
			}
		}
		slices.Sort(dbs)
		steps := []agent.Step{DropUser.Titled("Delete the database user "+obj.Spec.Username, DropUserInput{Server: ref, Username: obj.Spec.Username, Databases: dbs})}
		if ref.Engine == enginePostgreSQL && len(obj.Spec.RemoteHosts) > 0 {
			cfg, _, err := r.m.serverConfig(ctx, req.Read, req.Secrets, srv, ref)
			if err != nil {
				return reconcile.Plan{}, err
			}
			steps = append(steps, ConfigureServer.Titled("Stop letting "+obj.Spec.Username+" in from elsewhere", ConfigureInput{Config: cfg}))
		}
		return reconcile.Plan{Steps: steps}, nil
	}
	if err != nil {
		return reconcile.Plan{}, err
	}
	in, err := r.m.userInput(ctx, req.Read, req.Secrets, ref, srv, obj, obj.Status.PasswordApplied != passwordRef(obj.Spec))
	if err != nil {
		return reconcile.Plan{}, err
	}
	var steps []agent.Step
	if ref.Engine == enginePostgreSQL {
		// PostgreSQL lets users in from elsewhere by its host rules, which
		// the server's configuration holds.
		cfg, _, err := r.m.serverConfig(ctx, req.Read, req.Secrets, srv, ref)
		if err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(steps, ConfigureServer.Titled("Keep where "+obj.Spec.Username+" may connect from", ConfigureInput{Config: cfg}))
	}
	steps = append(steps, EnsureUser.Titled("Make the database user "+obj.Spec.Username, in))
	return reconcile.Plan{Steps: steps}, nil
}

func (r *userReconciler) Apply(ctx context.Context, obj *store.Object[UserSpec, UserStatus], plan reconcile.Plan, ex reconcile.Executor) (UserStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err == nil && !obj.Deleted() {
		if ref := passwordRef(obj.Spec); st.PasswordApplied != ref {
			if st.PasswordApplied != "" {
				st.RotatedAt = time.Now().UTC()
			}
			st.PasswordApplied = ref
		}
		st.Hosts = slices.Clone(obj.Spec.RemoteHosts)
	}
	return st, err
}
