package web

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// siteReconciler keeps sites running as their specs say. It implements the
// untyped interface, since applying a site needs the store and the secrets
// again to work out its routes once it knows what the machine said.
type siteReconciler struct{ m *Module }

var _ reconcile.Notifier = (*siteReconciler)(nil)

func (r *siteReconciler) Kind() string { return Site.Name() }

// Notify has the uploaded certificates the site took up or let go
// reconciled again, so their status lists the sites that serve them, which
// a change to one of them reconciles.
func (r *siteReconciler) Notify(_ context.Context, before *store.Resource, applied json.RawMessage) []reconcile.Dependent {
	var was, now struct {
		Certificates []store.ID `json:"certificates"`
	}
	if len(before.Status) > 0 {
		if err := json.Unmarshal(before.Status, &was); err != nil {
			return nil
		}
	}
	if err := json.Unmarshal(applied, &now); err != nil {
		return nil
	}
	var out []reconcile.Dependent
	for _, id := range was.Certificates {
		if !slices.Contains(now.Certificates, id) {
			out = append(out, reconcile.Dependent{ID: id, Reason: "a site that served it no longer does"})
		}
	}
	for _, id := range now.Certificates {
		if !slices.Contains(was.Certificates, id) {
			out = append(out, reconcile.Dependent{ID: id, Reason: "a site serves it now"})
		}
	}
	return out
}

// Sites reconcile a few at a time: deploys and measuring take a while.
func (r *siteReconciler) Concurrency() int { return 4 }

// measureEvery is how often a site's files are added up.
const measureEvery = 6 * time.Hour

// gather reads what resolving a site needs besides its spec.
func (r *siteReconciler) gather(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request) (siteInputs, error) {
	in := siteInputs{Runtimes: map[string]*resolvedRuntime{}, Now: time.Now(), FQDN: factsFQDN(req), PanelHost: r.m.panelHost(), Binary: req.Facts.Racksail()}
	acct, err := account.Kind.Get(ctx, req.Read, obj.Scope.ID)
	if err != nil {
		return in, fmt.Errorf("the site's account: %w", err)
	}
	in.Account = acct.Spec.Slug
	in.Theme, in.Brand = r.m.hostLook(ctx, req.Read, acct.Spec.Reseller)
	if in.Certificates, err = accountCertificates(ctx, req.Read, obj.Scope, in.Now); err != nil {
		return in, fmt.Errorf("the account's certificates: %w", err)
	}
	refs := []string{}
	if buildsRuntime(obj.Spec) {
		rt, err := r.m.builtRuntime(ctx, req.Read, obj)
		if err != nil {
			return in, fmt.Errorf("the site's runtime build: %w", err)
		}
		in.Runtimes[siteRuntimeRef(obj.Spec)] = rt
	} else if name := runtimeNameOf(obj.Spec); name != "" {
		refs = append(refs, runtimeRef(name, obj.Spec.Runtime.Version, obj.Spec.Runtime.Build))
	}
	p, _ := presetByID(obj.Spec.Framework)
	for _, t := range siteTools(obj.Spec, &p) {
		refs = append(refs, runtimeRef(t.Name, t.Version, ""))
	}
	wanted := needed([]*store.Object[SiteSpec, SiteStatus]{obj})
	for _, ref := range refs {
		rt, err := findRuntime(ctx, req.Read, ref)
		if err != nil {
			return in, err
		}
		if rt == nil || !rt.Status.Installed {
			if spec, ok := wanted[ref]; ok {
				in.Missing = append(in.Missing, spec)
			}
		}
		if rt == nil {
			continue
		}
		resolved := stockRuntime(rt.Spec.Name, rt.Spec.Version, rt.Spec.Build, in.Now)
		resolved.Patch = rt.Status.Patch
		in.Runtimes[ref] = resolved
	}
	if req.Secrets != nil {
		if ref := obj.Spec.Secrets; ref != "" {
			data, err := req.Secrets.Get(ctx, secrets.Ref(ref))
			if err != nil {
				return in, fmt.Errorf("the site's encrypted variables: %w", err)
			}
			if err := json.Unmarshal(data, &in.Secrets); err != nil {
				return in, fmt.Errorf("the site's encrypted variables can't be read: %w", err)
			}
		}
		if ref := obj.Spec.Rules.Credentials; ref != "" {
			data, err := req.Secrets.Get(ctx, secrets.Ref(ref))
			if err != nil {
				return in, fmt.Errorf("the protected paths' passwords: %w", err)
			}
			if in.Credentials, err = parseCredentials(data); err != nil {
				return in, err
			}
		}
	}
	if obj.Spec.Database != "" {
		env, _, err := r.databaseEnv(ctx, req, obj)
		if err != nil {
			return in, err
		}
		in.Database = env
	}
	in.Address = r.address(ctx, req.Read, capabilities.OwnerOf(&store.Resource{ID: obj.ID, Kind: Site.Name(), Scope: obj.Scope}))
	return in, nil
}

// factsFQDN is the name of the server a site runs on, which its temporary
// address is under.
func factsFQDN(req reconcile.Request) string {
	if req.Facts.FQDN != "" {
		return req.Facts.FQDN
	}
	return req.Facts.Hostname
}

// hostLook is how whoever hosts an account's sites presents the pages
// their visitors see instead of them: the theme of the account's reseller,
// else the server's, else Racksail's, with the templates and logo of its
// package, and the host's name.
func (m *Module) hostLook(ctx context.Context, rd store.Reader, reseller store.ID) (*theme.Package, string) {
	host := store.ServerScope()
	if reseller != "" {
		host = store.ResellerScope(reseller)
	}
	if svc := m.svc(); svc != nil && svc.Themes != nil {
		pkg, brand, err := svc.Themes.Package(ctx, rd, host)
		if err == nil {
			return pkg, brand
		}
		m.log().Warn("reading the theme of a site's host", "host", host.String(), "error", err)
	}
	// Without the themes' files, the tokens alone still give the pages
	// the host's colors and name.
	scopes := []store.Scope{host}
	if reseller != "" {
		scopes = append(scopes, store.ServerScope())
	}
	for _, scope := range scopes {
		obj, err := themes.Of(ctx, rd, scope)
		if err != nil || obj == nil {
			continue
		}
		t, err := theme.Parse(obj.Spec.Theme)
		if err != nil {
			continue
		}
		return &theme.Package{Theme: *t}, obj.Spec.BrandName
	}
	return &theme.Package{Theme: theme.Default()}, ""
}

// findRuntime finds the runtime of a ref, if it is there.
func findRuntime(ctx context.Context, rd store.Reader, ref string) (*store.Object[RuntimeSpec, RuntimeStatusFull], error) {
	list, _, err := Runtime.List(ctx, rd, store.Query{Kind: Runtime.Name(), Index: map[string]string{"ref": ref}, Limit: 1})
	if err != nil {
		return nil, err
	}
	for _, rt := range list {
		if !rt.Deleted() {
			return rt, nil
		}
	}
	return nil, nil
}

// address is where the world reaches a site, for its temporary name when
// the server has no fully qualified one.
func (r *siteReconciler) address(ctx context.Context, rd store.Reader, owner capabilities.Owner) string {
	list, err := r.m.reachedAt(ctx, rd, owner)
	if err != nil {
		return ""
	}
	for _, ip := range list {
		if ip.Is4() {
			return ip.String()
		}
	}
	if len(list) > 0 {
		return list[0].String()
	}
	return ""
}

// databaseEnv is how a site's processes reach its database, as the usual
// environment variables, with the password resolved where it's used. Only
// a database of the site's own account is reached, whatever a site saved
// before validation held it to that says.
func (r *siteReconciler) databaseEnv(ctx context.Context, req reconcile.Request, obj *store.Object[SiteSpec, SiteStatus]) (map[string]string, *DatabaseSummary, error) {
	provider, err := capabilities.Databases.Get(r.m.caps())
	if err != nil {
		// Without the databases module the site runs without its
		// database's variables.
		return nil, nil, nil
	}
	db := obj.Spec.Database
	if err := ownDatabase(ctx, req.Read, obj, db); err != nil {
		return nil, nil, err
	}
	conn, err := provider.Connection(ctx, req.Read, db)
	if err != nil {
		return nil, nil, fmt.Errorf("the site's database: %w", err)
	}
	password := ""
	if conn.Password != "" && req.Secrets != nil {
		data, err := req.Secrets.Get(ctx, conn.Password)
		if err != nil {
			return nil, nil, fmt.Errorf("the site's database password: %w", err)
		}
		password = string(data)
	}
	return connectionEnv(conn, password), &DatabaseSummary{Engine: conn.Engine, Version: conn.Version, Database: conn.Database, Username: conn.Username}, nil
}

// ownDatabase refuses a database that isn't one of the site's account.
func ownDatabase(ctx context.Context, rd store.Reader, site *store.Object[SiteSpec, SiteStatus], db store.ID) error {
	r, err := rd.Get(ctx, db)
	if err != nil {
		return fmt.Errorf("the database of %s: %w", site.Spec.Name, err)
	}
	if r.Kind != databaseKind {
		return fmt.Errorf("%s, which %s names as its database, isn't a database", db, site.Spec.Name)
	}
	if r.Scope != site.Scope {
		return ErrDatabaseElsewhere.New("database", string(db))
	}
	return nil
}

// connectionEnv names a database's connection the way frameworks look for
// it: Laravel's and Django's variables and a URL.
func connectionEnv(c capabilities.DatabaseConnection, password string) map[string]string {
	scheme, driver := "mysql", "mysql"
	switch c.Family {
	case capabilities.DatabasePostgreSQL:
		scheme, driver = "postgresql", "pgsql"
	case capabilities.DatabaseKeyValue:
		scheme, driver = "redis", "redis"
	}
	env := map[string]string{"DB_CONNECTION": driver, "DB_DATABASE": c.Database, "DB_USERNAME": c.Username, "DB_PASSWORD": password}
	host := c.Host
	if c.Socket != "" {
		env["DB_SOCKET"] = c.Socket
		if host == "" {
			host = "localhost"
		}
	}
	env["DB_HOST"] = host
	if c.Port > 0 {
		env["DB_PORT"] = strconv.Itoa(c.Port)
	}
	userinfo := c.Username
	if password != "" {
		userinfo += ":" + urlEscape(password)
	}
	url := scheme + "://" + userinfo + "@" + host
	if c.Port > 0 {
		url += ":" + strconv.Itoa(c.Port)
	}
	url += "/" + c.Database
	switch {
	case c.Socket == "" && c.TLS:
		// A database server on another server of a cluster takes the site
		// over TLS alone, which DB_SSLMODE asks for, as Laravel's does,
		// and libpq's URLs carry.
		env["DB_SSLMODE"] = "require"
		if c.Family == capabilities.DatabasePostgreSQL {
			url += "?sslmode=require"
		}
	case c.Socket == "":
	case c.Family == capabilities.DatabasePostgreSQL:
		// libpq and the drivers that read its URLs refuse a socket
		// parameter, and take the socket's directory as the host, which
		// a server with a TCP address doesn't need.
		if c.Host == "" {
			url += "?host=" + c.Socket
		}
	default:
		url += "?socket=" + c.Socket
	}
	env["DATABASE_URL"] = url
	return env
}

// urlEscape escapes a password for a URL's user information.
func urlEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// config works out a site's configuration from the request.
func (r *siteReconciler) config(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request) (*siteConfig, siteInputs, error) {
	in, err := r.gather(ctx, obj, req)
	if err != nil {
		return nil, in, err
	}
	c, err := resolveSite(obj.ID, obj.Spec, obj.Status, in)
	if err != nil {
		return nil, in, err
	}
	c.IncusAddress = obj.Status.IncusAddress
	return c, in, nil
}

// readsFiles reports whether the edge reads a site's files itself.
func readsFiles(c *siteConfig) bool {
	return c.Stack == StackStatic || c.Stack == StackPHP || len(c.Static) > 0
}

// edgeAccess plans what lets the edge read a site's files. Few servers have
// the tools that set access control lists, so they are installed first.
func (m *Module) edgeAccess(ctx context.Context, rd store.Reader, site SiteDir) ([]agent.Step, error) {
	steps, err := modules.InstallSteps(ctx, rd, m.Manifest(), "acl", modules.Install{})
	if err != nil {
		return nil, err
	}
	return append(steps, EnsureEdgeAccess.Step(EdgeAccessInput{Site: site})), nil
}

// Plan implements reconcile.Reconciler.
func (r *siteReconciler) Plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
	obj, err := Site.Decode(req.Resource)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if obj.Deleted() {
		return r.planDelete(ctx, obj, req)
	}
	c, in, err := r.config(ctx, obj, req)
	if err != nil {
		return reconcile.Plan{}, err
	}
	// stale are the patches of runtimes a site on another server of the
	// cluster replaces there.
	var stale []agent.Step
	if obj.Server != "" {
		missing, replaced, err := r.missingOn(ctx, obj, req, in.Missing)
		if err != nil {
			return reconcile.Plan{}, err
		}
		in.Missing, stale = append(in.Missing, missing...), replaced
	}
	out, hookEffects, err := r.m.render(ctx, c)
	if err != nil {
		return reconcile.Plan{}, err
	}
	site := c.siteDir()
	owner := system.Owner{User: c.Account, Group: c.Account}
	// runsNow says the plan runs the site's runtime itself: it builds a
	// release or starts the site's processes.
	runsNow := false
	// A site whose runtime the builder makes has its services set up
	// before its first build is in place, and started as the builder
	// switches to it.
	waiting := c.Runtime.waiting()
	// One whose files a restore or an import puts in place is set up, and
	// goes on once they are: nothing of it starts, and what is live stays.
	held, err := r.m.awaitsData(ctx, req.Read, obj.ID)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps := []agent.Step{
		agent.SetSysctl.Titled("Keep the ports sites and apps are given", agent.SysctlInput{Name: "ports", Values: system.KeepGivenPorts()}),
		agent.EnsureDir.Titled("Make the site's directory", agent.EnsureDirInput{Path: c.Dir, Mode: 0o750, Owner: owner, Parents: true}),
	}
	for _, d := range []string{"releases", "shared", "logs", "tmp", ".home", ".racksail"} {
		mode := agent.Mode(0o750)
		if d == ".racksail" || d == ".home" {
			mode = 0o700
		}
		steps = append(steps, agent.EnsureDir.Step(agent.EnsureDirInput{Path: path.Join(c.Dir, d), Mode: mode, Owner: owner}))
	}
	if c.Source == SourceDirect {
		steps = append(steps, agent.EnsureDir.Titled("Make the site's files' directory", agent.EnsureDirInput{Path: c.Live, Mode: 0o750, Owner: owner}))
	}
	steps = append(steps, settingsSteps(c, out.Files, "Write the site's environment")...)
	if key := obj.Spec.Source.Git.DeployKey; key != "" && req.Secrets != nil {
		data, err := req.Secrets.Get(ctx, secrets.Ref(key))
		if err != nil {
			return reconcile.Plan{}, fmt.Errorf("the site's deploy key: %w", err)
		}
		steps = append(steps, WriteSecretFile.Titled("Write the site's deploy key", SecretFileInput{Path: path.Join(c.Dir, ".racksail", "deploy_key"), Content: data, Account: c.Account}))
	}
	if readsFiles(c) {
		access, err := r.m.edgeAccess(ctx, req.Read, site)
		if err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(steps, access...)
	}
	if c.Source != SourceDirect && c.Release != "" && !held {
		steps = append(steps, SwitchRelease.Titled("Make release "+c.Release+" live", SwitchInput{Site: site, Release: c.Release, IfReady: true}))
	}
	if a := obj.Spec.Source.Archive; a != nil && !held {
		switch {
		case c.Source == SourceDirect && !obj.Status.Filled:
			steps = append(steps, FetchRelease.Titled("Fill the site's files from "+path.Base(a.URL), FetchReleaseInput{
				Site: site, Archive: *a, Dest: "files", OnlyIfEmpty: true,
			}))
		case c.Source == SourceArchive && obj.Spec.Release == "":
			// The site runs its app's release: the newest release built
			// from it, or a new one when there is none.
			built := releaseOf(obj.Status.Releases, a.SHA256)
			deploys := built == "" && obj.Status.Attempted != a.SHA256 && !waiting
			as := obj
			if deploys {
				// Files put back since the site was looked at, or before it
				// first was, may hold one, and others whose numbers are taken.
				if as, err = r.withReleases(ctx, obj, site); err != nil {
					return reconcile.Plan{}, err
				}
				built = releaseOf(as.Status.Releases, a.SHA256)
			}
			switch {
			case built != "":
				steps = append(steps, SwitchRelease.Titled("Make release "+built+" live", SwitchInput{Site: site, Release: built, IfReady: true}))
			case deploys:
				deploy, _, err := r.deploySteps(ctx, as, req, c, DeployInput{}, false)
				if err != nil {
					return reconcile.Plan{}, err
				}
				steps = append(steps, deploy...)
				runsNow = true
			}
		}
	}
	var container *ContainerUnitInput
	if c.Stack == StackContainer && !c.Suspended {
		// The container's own unit takes the place of the sandboxed one
		// rendered for it, which Podman can't run in.
		in := containerUnitInput(c, site, 0)
		container = &in
		delete(out.Units, in.Unit)
	}
	units := slices.Sorted(maps.Keys(out.Units))
	for _, name := range units {
		steps = append(steps, agent.EnsureUnit.Step(agent.EnsureUnitInput{Name: name, Content: out.Units[name]}))
	}
	wanted := slices.Clone(units)
	if container != nil {
		steps = append(steps, EnsureContainerUnit.Step(*container))
		wanted = append(wanted, container.Unit)
	}
	apacheSteps, apacheUnits, err := r.planApache(ctx, obj, req, c, !held)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps = append(steps, apacheSteps...)
	wanted = append(wanted, apacheUnits...)
	for _, u := range obj.Status.Units {
		if !slices.Contains(wanted, u) {
			steps = append(steps, agent.RemoveUnit.Step(agent.UnitInput{Name: u}))
		}
	}
	if len(out.Enable) > 0 && !held {
		steps = append(steps, agent.EnableUnits.Step(agent.UnitsInput{Names: out.Enable}))
	}
	for _, u := range out.Start {
		if waiting || held {
			continue
		}
		steps = append(steps, agent.StartUnit.Step(agent.UnitInput{Name: u}))
		runsNow = runsNow || strings.HasSuffix(u, ".service")
	}
	var waitEffects []system.Effect
	switch {
	case held && len(out.Start) > 0:
		waitEffects = append(waitEffects, system.Effect{Type: system.EffectService, Action: "start", Target: c.Base, Detail: "once its files are back"})
	case waiting && len(out.Start) > 0:
		waitEffects = append(waitEffects, system.Effect{Type: system.EffectService, Action: "start", Target: c.Base,
			Detail: "once the first build of " + runtimeTitle(c.Runtime) + " the builder makes for the site is in place"})
	}
	if obj.Spec.Staging != nil && !obj.Status.Cloned && !waiting && !held {
		clone, err := r.planClone(ctx, obj, req, c, false)
		if err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(steps, clone...)
		runsNow = true
	}
	if (runsNow || obj.Server != "") && len(in.Missing) > 0 {
		// The runtimes come in the same change as the site, after it: the
		// site installs them first, and their own reconcile finds them in
		// place. On another server of the cluster, nothing else installs
		// them.
		install, err := missingRuntimes(in.Missing, req.Facts.Arch)
		if err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(append(install, stale...), steps...)
	}
	steps = append(steps, r.observeSteps(obj, c, site)...)
	effects := append(append(routeEffects(out.Routes), hookEffects...), waitEffects...)
	return reconcile.Plan{Steps: steps, Effects: effects}, nil
}

// settingsSteps write what is rendered for a site or a preview to its
// settings directory, which its account may read. env titles the step that
// writes the environment.
func settingsSteps(c *siteConfig, files []renderedFile, env string) []agent.Step {
	ensure := func(dir string) agent.Step {
		return agent.EnsureDir.Step(agent.EnsureDirInput{Path: dir, Mode: 0o750, Owner: system.Owner{Group: c.Account}, Parents: true})
	}
	steps := []agent.Step{ensure(c.ConfigDir)}
	for _, f := range files {
		if f.Path == c.envFilePath() {
			steps = append(steps, WriteSecretFile.Titled(env, SecretFileInput{Path: f.Path, Content: f.Content}))
			continue
		}
		if dir := path.Dir(f.Path); dir != c.ConfigDir {
			steps = append(steps, ensure(dir))
		}
		steps = append(steps, agent.WriteFile.Step(agent.WriteFileInput{Path: f.Path, Content: f.Content, Mode: agent.Mode(f.Mode), Owner: system.Owner{Group: f.Group}}))
	}
	return steps
}

// missingOn lists the runtimes and tools a site on another server of the
// cluster needs that aren't installed there, besides those known to be
// missing, with the steps that remove the patches they replace: their own
// reconcile installs and updates them on the panel's own server alone, so
// the site installs them there, at the patch the panel's own server runs.
// Builds of a runtime come from the builder.
func (r *siteReconciler) missingOn(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request, known []RuntimeSpec) ([]RuntimeSpec, []agent.Step, error) {
	wanted := needed([]*store.Object[SiteSpec, SiteStatus]{obj})
	if len(wanted) == 0 {
		return nil, nil, nil
	}
	client, err := r.m.agentOf(ctx, r.m.svc(), obj.Server)
	if err != nil {
		return nil, nil, err
	}
	var out []RuntimeSpec
	var stale []agent.Step
	for _, ref := range slices.Sorted(maps.Keys(wanted)) {
		spec := wanted[ref]
		if spec.Build != "" || slices.ContainsFunc(known, func(k RuntimeSpec) bool { return k.Ref == ref }) {
			continue
		}
		info, ok := runtimeInfo(spec.Name)
		if !ok {
			return nil, nil, fmt.Errorf("unknown runtime %s", spec.Name)
		}
		if info.Source == "archive" || info.Source == "file" {
			rt, err := findRuntime(ctx, req.Read, ref)
			if err != nil {
				return nil, nil, err
			}
			if rt != nil {
				spec.Patch = patchOf(rt.Spec, rt.Status)
			} else {
				spec.Patch = patchOf(spec, RuntimeStatusFull{})
			}
		}
		there, old, err := runtimeInPlace(ctx, client, spec)
		if err != nil {
			return nil, nil, err
		}
		if there {
			continue
		}
		out = append(out, spec)
		if old != "" && path.Base(old) == old && old != "." && old != ".." {
			stale = append(stale, agent.RemovePath.Titled("Remove "+info.Title+" "+old, agent.RemovePathInput{Path: runtimeDir(spec.Name, old), Recursive: true}))
		}
	}
	return out, stale, nil
}

// runtimeTitle names a runtime and its version, such as PHP 8.4.
func runtimeTitle(rt *resolvedRuntime) string {
	info, _ := runtimeInfo(rt.Name)
	return info.Title + " " + rt.Version
}

// missingRuntimes are the steps that install runtimes and tools a site
// needs now, the runtimes first, as their own change set orders them.
func missingRuntimes(missing []RuntimeSpec, arch string) ([]agent.Step, error) {
	ordered := slices.Clone(missing)
	slices.SortStableFunc(ordered, func(a, b RuntimeSpec) int {
		ta, tb := isTool(a.Name), isTool(b.Name)
		switch {
		case ta == tb:
			return strings.Compare(a.Ref, b.Ref)
		case ta:
			return 1
		}
		return -1
	})
	var steps []agent.Step
	for _, spec := range ordered {
		s, err := runtimeInstallSteps(spec, RuntimeStatusFull{}, arch)
		if err != nil {
			return nil, err
		}
		steps = append(steps, s...)
	}
	return steps, nil
}

// withReleases is a site with the releases that are on its server now,
// rather than those it had when it was last looked at.
func (r *siteReconciler) withReleases(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], site SiteDir) (*store.Object[SiteSpec, SiteStatus], error) {
	client, err := r.m.agentOf(ctx, r.m.svc(), obj.Server)
	if err != nil {
		return nil, err
	}
	there, err := ListReleases.Call(ctx, client, ListReleasesInput{Site: site}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	now := *obj
	now.Status.Releases, now.Status.Release = there.Releases, there.Live
	return &now, nil
}

// releaseOf is the newest complete release built from an app's release,
// by its checksum, or "".
func releaseOf(releases []Release, sha string) string {
	best := ""
	for _, r := range releases {
		if r.Ready && r.Source == "archive" && r.Ref == sha && releaseNumber(r.ID) > releaseNumber(best) {
			best = r.ID
		}
	}
	return best
}

// fetched records what the plan's releases of an app did: a site edited in
// place is filled once, and a release tried isn't tried again by itself.
// done steps ran; with runErr, the one after them failed. A release the run
// never reached, as when its runtime couldn't be installed first, is left
// for the next reconcile.
func fetched(st *SiteStatus, steps []agent.Step, done int, runErr error) {
	for i, step := range steps {
		reached := i < done || (runErr != nil && i == done)
		if step.Op != FetchRelease.Name() || !reached {
			continue
		}
		var in FetchReleaseInput
		if b, err := json.Marshal(step.Input); err != nil || json.Unmarshal(b, &in) != nil {
			continue
		}
		if in.Dest == "files" {
			st.Filled = st.Filled || i < done
		} else {
			st.Attempted = in.Archive.SHA256
		}
	}
}

// observeSteps read what Apply records in the status.
func (r *siteReconciler) observeSteps(obj *store.Object[SiteSpec, SiteStatus], c *siteConfig, site SiteDir) []agent.Step {
	var steps []agent.Step
	if c.Source != SourceDirect {
		steps = append(steps, ListReleases.Step(ListReleasesInput{Site: site}))
	}
	steps = append(steps, Inspect.Step(InspectInput{Site: site}))
	if obj.Status.MeasuredAt == nil || time.Since(*obj.Status.MeasuredAt) > measureEvery {
		steps = append(steps, Measure.Step(MeasureInput{Site: site}))
	}
	if main := mainUnit(c); main != "" && !c.Runtime.waiting() {
		steps = append(steps, agent.UnitStatus.Step(agent.UnitStatusInput{Name: main}))
	}
	if c.Stack == StackIncus && c.Incus.Instance != "" {
		steps = append(steps, IncusAddress.Step(IncusInput{Instance: c.Incus.Instance}))
	}
	return steps
}

// mainUnit is the unit whose state says whether a site runs: the socket of
// a sleeping site, which systemd holds while it sleeps, or the service of
// one that is always on.
func mainUnit(c *siteConfig) string {
	switch {
	case c.Suspended || c.Stack == StackStatic || c.Stack == StackIncus:
		return ""
	case c.Stack == StackApache:
		return apacheBase(c.Account) + ".socket"
	case c.AlwaysOn:
		return c.Base + ".service"
	}
	return c.Base + ".socket"
}

// containerUnitInput is the container service of a container site.
func containerUnitInput(c *siteConfig, site SiteDir, instance int) ContainerUnitInput {
	var names []string
	for k := range c.Env {
		if k != "PATH" && k != "HOME" && k != "TMPDIR" {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	var command []string
	if c.Container.Command != "" {
		command, _ = checkCommand(c.Container.Command)
	}
	inner := c.Container.Port
	if inner == 0 {
		inner = 8080
	}
	return ContainerUnitInput{
		Site: site, Unit: c.unitName(procConfig{Type: ProcessWeb}, instance) + ".service", Description: "Site " + c.Name + " of " + c.Account,
		Image: c.Container.Image, Port: c.portOf(instance), InnerPort: inner, EnvFile: c.envFilePath(), EnvNames: names,
		Command: command, MemoryMB: int(c.Limits.MemoryMaxBytes >> 20), CPUPercent: c.Limits.CPUQuotaPercent,
	}
}

// routeEffects describe a site's routes in its preview.
func routeEffects(routes []edge.Route) []system.Effect {
	var out []system.Effect
	for _, r := range routes {
		target := strings.Join(r.Hosts, ", ")
		if r.Path != "" {
			target += " " + r.Path
		}
		out = append(out, system.Effect{Type: system.EffectNetwork, Action: "route", Target: target, Detail: string(r.Handler.Type)})
	}
	return out
}

// planApache plans the account's Apache when the site is an .htaccess
// site, or was one: its configuration covers every such site of the
// account, and it goes with the last of them. A site that mustn't start yet
// leaves starting it out.
func (r *siteReconciler) planApache(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request, self *siteConfig, start bool) ([]agent.Step, []string, error) {
	wasApache := slices.Contains(obj.Status.Units, apacheBase(self.Account)+".socket")
	if self.Stack != StackApache && !wasApache {
		return nil, nil, nil
	}
	sites, err := r.apacheSites(ctx, req, obj.Scope, self)
	if err != nil {
		return nil, nil, err
	}
	base := apacheBase(self.Account)
	names := []string{base + ".socket", base + "-proxy.service", base + ".service"}
	if len(sites) == 0 {
		var steps []agent.Step
		for _, u := range names {
			steps = append(steps, agent.RemoveUnit.Step(agent.UnitInput{Name: u}))
		}
		steps = append(steps, agent.RemovePath.Step(agent.RemovePathInput{Path: path.Dir(apacheConfPath(self.Account)), Recursive: true}))
		return steps, nil, nil
	}
	if self.Stack != StackApache {
		// Another site keeps the account's Apache; it plans it.
		return nil, nil, nil
	}
	a := apacheConfig{Account: self.Account, Port: apachePort(sites), Sites: sites, Binary: self.Binary}
	units, enable, err := apacheUnits(a)
	if err != nil {
		return nil, nil, err
	}
	steps := []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: path.Dir(apacheConfPath(self.Account)), Mode: 0o750, Owner: system.Owner{Group: self.Account}, Parents: true}),
		agent.WriteFile.Titled("Write the account's Apache configuration", agent.WriteFileInput{Path: apacheConfPath(self.Account), Content: renderApacheConf(a), Mode: 0o640, Owner: system.Owner{Group: self.Account}}),
	}
	for _, name := range slices.Sorted(maps.Keys(units)) {
		steps = append(steps, agent.EnsureUnit.Step(agent.EnsureUnitInput{Name: name, Content: units[name]}))
	}
	if start {
		steps = append(steps, agent.EnableUnits.Step(agent.UnitsInput{Names: enable}))
		for _, u := range enable {
			steps = append(steps, agent.StartUnit.Step(agent.UnitInput{Name: u}))
		}
	}
	return steps, names, nil
}

// apacheSites resolves the account's .htaccess sites that aren't being
// deleted or suspended, the site being planned as it is now.
func (r *siteReconciler) apacheSites(ctx context.Context, req reconcile.Request, scope store.Scope, self *siteConfig) ([]*siteConfig, error) {
	list, _, err := Site.List(ctx, req.Read, store.Query{Kind: Site.Name(), Scope: &scope, Index: map[string]string{"stack": string(StackApache)}, Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	var out []*siteConfig
	for _, s := range list {
		switch {
		case s.ID == self.ID:
			if !req.Resource.Deleted() && self.Stack == StackApache && !self.Suspended {
				out = append(out, self)
			}
			continue
		case s.Deleted() || s.Spec.Suspended != nil:
			continue
		}
		c, err := resolveSite(s.ID, s.Spec, s.Status, siteInputs{Account: self.Account, Runtimes: map[string]*resolvedRuntime{}, Now: time.Now(), FQDN: factsFQDN(req), PanelHost: r.m.panelHost(), Binary: self.Binary})
		if err != nil {
			continue
		}
		out = append(out, c)
	}
	sortSites(out)
	return out, nil
}

// planDelete removes everything a site put on the server, its files
// included; the change pipeline snapshots them first where it can.
func (r *siteReconciler) planDelete(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request) (reconcile.Plan, error) {
	acct, err := account.Kind.Get(ctx, req.Read, obj.Scope.ID)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return reconcile.Plan{}, nil
		}
		return reconcile.Plan{}, err
	}
	slug := acct.Spec.Slug
	var steps []agent.Step
	for _, u := range obj.Status.Units {
		if strings.HasPrefix(u, apacheBase(slug)) {
			continue
		}
		steps = append(steps, agent.RemoveUnit.Step(agent.UnitInput{Name: u}))
	}
	self := &siteConfig{ID: obj.ID, Account: slug, Name: obj.Spec.Name, Stack: obj.Spec.Stack}
	apache, _, err := r.planApache(ctx, obj, req, self, true)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps = append(steps, apache...)
	steps = append(steps,
		agent.RemovePath.Step(agent.RemovePathInput{Path: configDirOf(obj.ID), Recursive: true}),
		agent.RemovePath.Titled("Remove the site's files", agent.RemovePathInput{Path: siteDirOf(slug, obj.Spec.Name), Recursive: true}),
		PruneEmpty.Step(EmptyDirsInput{Paths: []string{generatedDir, path.Dir(siteDirOf(slug, obj.Spec.Name))}}),
	)
	return reconcile.Plan{Steps: steps}, nil
}

// Apply implements reconcile.Reconciler.
func (r *siteReconciler) Apply(ctx context.Context, req reconcile.Request, plan reconcile.Plan, ex reconcile.Executor) (any, error) {
	obj, err := Site.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	st := obj.Status
	now := time.Now()
	results, runErr := ex.Run(ctx, plan.Steps)
	if obj.Deleted() {
		if runErr == nil {
			r.dropRoutes(ctx, obj.Server, obj.ID)
			st.Certificates = nil
		}
		err := reconcile.ApplySteps(ctx, obj.Generation, reconcile.Plan{}, failedRun{runErr}, &st.Status, now)
		return st, err
	}
	wasDown := obj.Status.Unreachable
	fetched(&st, plan.Steps, len(results), runErr)
	// A staging copy is filled once, by the plan that copies the files.
	if runErr == nil && obj.Spec.Staging != nil && slices.ContainsFunc(plan.Steps, func(s agent.Step) bool { return s.Op == CopyTree.Name() }) {
		st.Cloned = true
	}
	waiting := false
	if buildsRuntime(obj.Spec) {
		if rt, err := r.m.builtRuntime(ctx, req.Read, obj); err == nil {
			waiting = rt.waiting()
		}
	}
	var down *SiteDown
	// held is whether the site waits for its files, and idle whether it has
	// nothing to answer with meanwhile.
	held, idle := false, false
	if runErr == nil {
		var files bool
		down, files = r.observe(&st, results, now)
		if held, err = r.m.awaitsData(ctx, req.Read, obj.ID); err != nil {
			return st, err
		}
		if down != nil && !starts(plan.Steps, down.Unit) {
			held = true
		}
		if held && down != nil {
			st.Unreachable = wasDown
		}
		idle = down != nil || obj.Spec.Stack != StackIncus && (released(obj.Spec) && st.Release == "" || !released(obj.Spec) && !files)
		// Nothing runs before the build is in place; the builder starts the
		// site's services on it.
		if !waiting {
			if err := r.restartIfChanged(ctx, obj, req.Read, results, ex); err != nil {
				runErr = err
			}
		}
	}
	// A zone that went up unheard since the site last asked gets the
	// site's records before its domains are checked, which it then
	// verifies. One that failed is asked about again next time.
	since := zonesSince(obj, now)
	st.ZonesCheckedAt = &now
	if err := r.m.fillRecords(ctx, obj, since); err != nil {
		st.ZonesCheckedAt = &since
		if ctx.Err() == nil {
			r.m.log().Warn("adding a site's records to the zones that hold none of them", "site", obj.ID, "error", err)
		}
	}
	if runErr == nil {
		runErr = r.finish(ctx, obj, req, &st, now)
	}
	err = reconcile.ApplySteps(ctx, obj.Generation, reconcile.Plan{}, failedRun{runErr}, &st.Status, now)
	switch {
	case err != nil:
	case held && idle:
		e := i18n.From(ErrAwaitsData.New("name", obj.Spec.Name))
		st.Phase, st.Message, st.Code, st.Params = store.PhasePending, e.Message, e.Code, e.Params
	case waiting && st.Runtime != nil:
		e := ErrBuildPending.New("runtime", st.Runtime.Title())
		st.Phase, st.Message, st.Code, st.Params = store.PhasePending, e.Message, e.Code, e.Params
	case down != nil:
		e := ErrSiteDown.New("unit", down.Unit, "state", down.State)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseDegraded, e.Message, e.Code, e.Params
	case st.Phase == store.PhaseReady && released(obj.Spec) && st.Release == "" && obj.Spec.Stack != StackIncus:
		st.Phase, st.Message, st.Code, st.Params = store.PhaseDegraded, "Nothing has been deployed yet. Deploy the site to put it online.", ErrNothingDeployed.Code, nil
	}
	if down != nil && !held && !wasDown {
		r.m.publish(ctx, eventUnreachable, events.Event{Subject: obj.ID, Kind: Site.Name(), Scope: obj.Scope,
			Message: siteTitle(obj.Spec) + " isn't running: " + down.Unit + " is " + down.State + "."}, down)
	}
	if unit := runningUnit(results); wasDown && down == nil && runErr == nil && unit != "" {
		r.m.publish(ctx, eventReachable, events.Event{Subject: obj.ID, Kind: Site.Name(), Scope: obj.Scope,
			Message: siteTitle(obj.Spec) + " runs again: " + unit + " is active."}, SiteUp{Unit: unit})
	}
	return st, err
}

// released reports whether a site runs releases, rather than one copy of its
// files that people edit in place.
func released(spec SiteSpec) bool {
	return spec.Source.Type != SourceDirect && spec.Source.Type != ""
}

// runningUnit is the unit that answers the site's visitors when the plan
// read it and found it up, and "" otherwise.
func runningUnit(results []agent.StepResult) string {
	for _, res := range results {
		var u system.UnitState
		if res.Step.Op != agent.UnitStatus.Name() || json.Unmarshal(res.Output, &u) != nil || !unitUp(u) {
			continue
		}
		var in agent.UnitStatusInput
		if b, err := json.Marshal(res.Step.Input); err == nil && json.Unmarshal(b, &in) == nil && in.Name != "" {
			return in.Name
		}
	}
	return ""
}

// unitUp says whether a unit that answers a site's visitors counts as up.
// One that is starting up again does: a sleeping site's service wakes
// that way, and restarts pass through it.
func unitUp(u system.UnitState) bool { return u.Active() || u.ActiveState == "activating" }

// ErrNothingDeployed is what a site says before its first deploy.
var ErrNothingDeployed = i18n.Define("web.nothing_deployed", 409, "Nothing has been deployed yet. Deploy the site to put it online.")

// ErrSiteDown is what a site says when what answers its visitors stopped.
var ErrSiteDown = i18n.Define("web.site_down", 503, "The site isn't running: {unit} is {state}. Its log says why.")

// failedRun is an executor that reports how running the plan ended, so
// ApplySteps records the outcome of work done before it.
type failedRun struct{ err error }

func (f failedRun) Run(context.Context, []agent.Step) ([]agent.StepResult, error) { return nil, f.err }

// observe records what the plan's reads found, and returns the unit that
// answers the site's visitors when it isn't running, and whether the site has
// files.
func (r *siteReconciler) observe(st *SiteStatus, results []agent.StepResult, now time.Time) (down *SiteDown, files bool) {
	st.Unreachable = false
	for _, res := range results {
		switch res.Step.Op {
		case ListReleases.Name():
			var list ReleaseList
			if json.Unmarshal(res.Output, &list) == nil {
				st.Releases, st.Release = list.Releases, list.Live
			}
		case Inspect.Name():
			var in Inspection
			if json.Unmarshal(res.Output, &in) == nil && in.Found {
				files = true
				st.Detected = in.Detection.Framework
				st.EntryPoints = in.Detection.Hints
			}
		case Measure.Name():
			var m Measurement
			if json.Unmarshal(res.Output, &m) == nil {
				st.DiskBytes = m.Bytes
				t := now.UTC()
				st.MeasuredAt = &t
			}
		case agent.UnitStatus.Name():
			var u system.UnitState
			if json.Unmarshal(res.Output, &u) == nil {
				up := unitUp(u)
				st.Uptime = addUptime(st.Uptime, now, up)
				if !up {
					var in agent.UnitStatusInput
					if b, err := json.Marshal(res.Step.Input); err == nil {
						_ = json.Unmarshal(b, &in)
					}
					st.Unreachable = true
					down = &SiteDown{Unit: in.Name, State: u.ActiveState}
				}
			}
		case IncusAddress.Name():
			var a IncusAddresses
			if json.Unmarshal(res.Output, &a) == nil && len(a.Addresses) > 0 {
				st.IncusAddress = a.Addresses[0]
			}
		case SwitchRelease.Name():
			var s SwitchResult
			if json.Unmarshal(res.Output, &s) == nil && s.Live != "" {
				st.Release = s.Live
			}
		}
	}
	return down, files
}

// uptimeHours is how many hours of uptime a site keeps.
const uptimeHours = 24 * 30

// addUptime adds a check to the hour it fell in.
func addUptime(samples []UptimeSample, now time.Time, up bool) []UptimeSample {
	hour := now.UTC().Truncate(time.Hour)
	if n := len(samples); n > 0 && samples[n-1].Hour.Equal(hour) {
		samples[n-1].Total++
		if up {
			samples[n-1].Up++
		}
	} else {
		s := UptimeSample{Hour: hour, Total: 1}
		if up {
			s.Up = 1
		}
		samples = append(samples, s)
	}
	cutoff := hour.Add(-uptimeHours * time.Hour)
	for len(samples) > 0 && samples[0].Hour.Before(cutoff) {
		samples = samples[1:]
	}
	return samples
}

// restartIfChanged restarts the site's processes when what they run with
// changed: their units, their environment, PHP's settings or the live
// release. Copies restart one at a time, and PHP and Apache reload unless
// the environment or a unit changed, so requests keep being answered.
func (r *siteReconciler) restartIfChanged(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], rd store.Reader, results []agent.StepResult, ex reconcile.Executor) error {
	changed, environment := false, false
	var services []string
	for _, res := range results {
		if res.Result == nil || !res.Result.Changed {
			continue
		}
		switch res.Step.Op {
		case agent.EnsureUnit.Name():
			var in agent.EnsureUnitInput
			if b, err := json.Marshal(res.Step.Input); err == nil && json.Unmarshal(b, &in) == nil && strings.HasSuffix(in.Name, ".service") {
				services = append(services, in.Name)
			}
		case WriteSecretFile.Name():
			changed = true
			var in SecretFileInput
			if b, err := json.Marshal(res.Step.Input); err == nil && json.Unmarshal(b, &in) == nil && in.Account == "" {
				environment = true
			}
		case agent.WriteFile.Name(), SwitchRelease.Name(), EnsureContainerUnit.Name():
			changed = true
		}
	}
	if !changed && len(services) == 0 {
		return nil
	}
	acct, err := accountSlug(ctx, rd, obj.Scope.ID)
	if err != nil {
		return err
	}
	base, stack := unitBase(acct, obj.Spec.Name), obj.Spec.Stack
	// answers reports whether a service of a PHP site's answers visitors, as
	// PHP-FPM and the Apache in front of it do, and workers don't.
	answers := func(name string) bool {
		return (stack == StackPHP || stack == StackApache) && roleOf(base, name) != roleWorker
	}
	// An account's Apache starts its sites' PHP again with itself, and has
	// requests wait for both, so PHP that has to start again leaves it to
	// Apache.
	together := stack == StackApache && (environment || slices.ContainsFunc(services, answers))
	var units, reload []string
	for _, res := range results {
		if res.Step.Op != agent.EnsureUnit.Name() && res.Step.Op != EnsureContainerUnit.Name() {
			continue
		}
		b, _ := json.Marshal(res.Step.Input)
		var in struct {
			Name string `json:"name"`
			Unit string `json:"unit"`
		}
		_ = json.Unmarshal(b, &in)
		name := in.Name + in.Unit
		role := roleOf(base, name)
		switch {
		case !strings.HasSuffix(name, ".service"), role == roleProxy, role == roleJob:
			continue
		case together && answers(name):
			if strings.HasPrefix(name, "racksail-apache-") {
				units = append(units, name)
			}
		case !changed && !slices.Contains(services, name):
			continue
		case answers(name) && !slices.Contains(services, name) && !environment:
			// PHP picks up new settings and files by reloading, but starts
			// itself again with the environment it has.
			reload = append(reload, name)
		default:
			units = append(units, name)
		}
	}
	if len(units) == 0 && len(reload) == 0 {
		return nil
	}
	_, err = ex.Run(ctx, []agent.Step{RestartRolling.Titled("Restart the site's processes", RestartInput{Units: units, Reload: reload})})
	return err
}

// finish records the site's state and gives the edge its routes, after
// checking its domains.
func (r *siteReconciler) finish(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request, st *SiteStatus, now time.Time) error {
	if checked, ok := r.m.verifyNow.LoadAndDelete(obj.ID); ok {
		st.Domains = checked.([]DomainStatus)
	}
	st.Domains = r.verifyDomains(ctx, obj, req, st.Domains, now, false)
	for _, d := range st.Domains {
		before := slices.IndexFunc(obj.Status.Domains, func(p DomainStatus) bool { return p.Name == d.Name && p.Verified })
		if d.Verified && before < 0 {
			r.m.publish(ctx, eventDomainVerified, events.Event{Subject: obj.ID, Kind: Site.Name(), Scope: obj.Scope,
				Message: d.Name + " is verified for " + obj.Spec.Name + "."}, DomainVerified{Domain: d.Name, Method: d.Method})
		}
	}
	probe := *obj
	probe.Status = *st
	c, in, err := r.config(ctx, &probe, req)
	if err != nil {
		return err
	}
	out, _, err := r.m.render(ctx, c)
	if err != nil {
		return err
	}
	if err := r.setRoutes(ctx, obj.Server, obj.ID, out.Routes); err != nil {
		return err
	}
	st.Certificates = servedCertificates(c.Certificates, out.Routes)
	st.URL = "https://" + c.Temp
	st.Hosts = append(append(slices.Clone(c.Hosts.Serve), c.Hosts.ServeAsk...), append(c.Hosts.Redirect, c.Hosts.RedirectAsk...)...)
	st.Dir = c.Dir
	st.Units = r.wantedUnits(c, out)
	st.Legacy, st.Suspended, st.Framework = c.Legacy, c.Suspended, c.Framework
	if rt := c.Runtime; rt != nil {
		st.Runtime = &RuntimeStatus{Name: rt.Name, Version: rt.Version, Patch: rt.Patch, Path: rt.Dir, EOL: rt.EOL}
		if rt.Recipe != "" {
			st.Runtime.Recipe, st.Runtime.Build, st.Runtime.Active = rt.Recipe, rt.Build, rt.Active
		}
	} else {
		st.Runtime = nil
	}
	st.Database = nil
	if obj.Spec.Database != "" {
		if _, summary, err := r.databaseEnv(ctx, req, obj); err == nil {
			st.Database = summary
		}
	}
	_ = in
	return nil
}

// wantedUnits lists the units a site has on the server.
func (r *siteReconciler) wantedUnits(c *siteConfig, out *rendered) []string {
	units := slices.Sorted(maps.Keys(out.Units))
	if c.Stack == StackContainer && !c.Suspended {
		units = append(units, containerUnitInput(c, c.siteDir(), 0).Unit)
	}
	if c.Stack == StackApache && !c.Suspended {
		base := apacheBase(c.Account)
		units = append(units, base+".socket", base+"-proxy.service", base+".service")
	}
	slices.Sort(units)
	return slices.Compact(units)
}

// setRoutes gives the edge of the server a site runs on its routes, when
// the panel runs one: the site's services are on that server, which only
// its own edge reaches.
func (r *siteReconciler) setRoutes(ctx context.Context, server, owner store.ID, routes []edge.Route) error {
	router, err := r.m.edgeOf(ctx, server)
	if err != nil {
		return fmt.Errorf("giving the edge the site's routes: %w", err)
	}
	if router == nil {
		return nil
	}
	if err := router.SetRoutes(ctx, owner, routes); err != nil {
		return fmt.Errorf("giving the edge the site's routes: %w", err)
	}
	return nil
}

// dropRoutes takes a site off the edge of the server it runs on.
func (r *siteReconciler) dropRoutes(ctx context.Context, server, owner store.ID) {
	router, err := r.m.edgeOf(ctx, server)
	if err == nil && router != nil {
		err = router.DeleteRoutes(ctx, owner)
	}
	if err != nil {
		r.m.log().Warn("taking a site off the edge", "site", owner, "error", err)
	}
}

// How long the check of a domain stands: one that isn't verified is
// checked again soon after, and where a verified one points now and then,
// since its records can move once it is verified.
const (
	recheckUnverified = 10 * time.Minute
	recheckPointing   = time.Hour
)

// verifyDomains checks the site's domains that aren't verified yet: a zone
// of the account's served here, a TXT record or a file proves control, and
// so does the domain pointing at the server the site runs on. Verified
// domains have where they point checked again. Checks go out from the
// panel as anyone's would; force checks verified domains again in full.
func (r *siteReconciler) verifyDomains(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request, prev []DomainStatus, now time.Time, force bool) []DomainStatus {
	own := r.ownAddresses(ctx, req.Read, obj.Scope)
	dns, _ := capabilities.DNS.Get(r.m.caps())
	var out []DomainStatus
	for _, d := range obj.Spec.Domains {
		token := verificationToken(obj.ID, d.Name)
		ds := DomainStatus{Name: d.Name, Token: token}
		if i := slices.IndexFunc(prev, func(p DomainStatus) bool { return p.Name == d.Name }); i >= 0 {
			ds = prev[i]
			ds.Token = token
		}
		if zoneHere(ctx, dns, req.Read, obj, d.Name) {
			// The zone's records say where the domain points without
			// asking anyone, so they are read at every reconcile. A name
			// they lead to outside the zones here is looked up as a
			// verified domain elsewhere is, once its last check is due,
			// and where it pointed stands until then.
			before := ds
			due := force || before.CheckedAt == nil || !before.Verified || now.Sub(*before.CheckedAt) >= recheckPointing
			var world domainChecker
			if due {
				world = r.m.checker
			}
			outside := pointedByZone(ctx, dns, req.Read, d.Name, own, &ds, world)
			if !ds.Verified {
				at := now.UTC()
				ds.Verified, ds.Method, ds.VerifiedAt = true, "zone", &at
			}
			if (outside && due) || force || before.CheckedAt == nil || !before.Verified || before.Pointing != ds.Pointing || !slices.Equal(before.Addresses, ds.Addresses) {
				checked := now.UTC()
				ds.CheckedAt = &checked
			}
			out = append(out, ds)
			continue
		}
		stands := recheckUnverified
		if ds.Verified {
			stands = recheckPointing
		}
		if ds.CheckedAt != nil && now.Sub(*ds.CheckedAt) < stands && !force {
			out = append(out, ds)
			continue
		}
		checked := now.UTC()
		ds.CheckedAt = &checked
		if ds.Verified && !force {
			r.m.checker.point(ctx, d.Name, own, &ds)
			out = append(out, ds)
			continue
		}
		method := r.m.checker.verify(ctx, d.Name, token, own, &ds)
		if method == "pointing" && claimedAbove(ctx, req.Read, obj, d.Name) {
			method = ""
		}
		if method != "" && !ds.Verified {
			ds.Verified, ds.Method = true, method
			at := now.UTC()
			ds.VerifiedAt = &at
		}
		out = append(out, ds)
	}
	return out
}

// zoneHere reports whether a zone of the site's own owner served here
// holds a domain, which proves control of it.
func zoneHere(ctx context.Context, dns capabilities.DNSRecords, rd store.Reader, site *store.Object[SiteSpec, SiteStatus], domain string) bool {
	if dns == nil {
		return false
	}
	zone, ok, err := dns.Zone(ctx, rd, domain)
	return err == nil && ok && zone.Scope == site.Scope
}

// claimedAbove reports whether another account's site serves a domain
// above this one, such as example.com above shop.example.com. That
// account's DNS may send every name below its domain here, so the name
// pointing here proves nothing, and only its TXT record or file verify it.
func claimedAbove(ctx context.Context, rd store.Reader, site *store.Object[SiteSpec, SiteStatus], domain string) bool {
	name := domain
	for {
		_, parent, ok := strings.Cut(name, ".")
		if !ok || !strings.Contains(parent, ".") {
			return false
		}
		name = parent
		page, err := rd.List(ctx, store.Query{Kind: siteKind, Index: map[string]string{"domain": name}, Limit: 10})
		if err != nil {
			// When it can't be told, the domain needs its proof.
			return true
		}
		for _, other := range page.Items {
			if other.Scope != site.Scope && !other.Deleted() {
				return true
			}
		}
	}
}

// ownAddresses are the addresses of the server a site of scope runs on, as
// the world reaches them: while its account runs on another server of the
// cluster, that server's, and otherwise every one of this server's.
func (r *siteReconciler) ownAddresses(ctx context.Context, rd store.Reader, scope store.Scope) []netip.Addr {
	if scope.Level == store.ScopeAccount {
		list, ok, err := capabilities.AccountAddressesOf(ctx, r.m.caps(), rd, scope.ID)
		if err != nil {
			return nil
		}
		if ok {
			return list
		}
	}
	addrs, err := capabilities.Addresses.Get(r.m.caps())
	if err != nil {
		return nil
	}
	list, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{})
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, a := range list {
		out = append(out, a.Reached(), a.IP)
	}
	return out
}
