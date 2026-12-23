package backups

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// scopeWork is what a backup or a snapshot takes of one account, or of the
// server.
type scopeWork struct {
	Scope store.Scope
	// Slug is the account's, or "server".
	Slug      string
	Resources []workResource
	// Paths are further directories, of the server's.
	Paths []string
	// Panel says the panel's own state goes with it.
	Panel bool
	// Lacks is what it should take but can't, which it goes without.
	Lacks []lacking
	// Server is the other server of a cluster the work's resources run
	// on, once byServer split it; empty for the panel's own.
	Server store.ID
}

// workResource is one resource whose data is taken, with what its module
// says that data is.
type workResource struct {
	Resource *store.Resource
	Title    string
	Backup   capabilities.Backup
	Paths    []string
	// NoDump says that its dump failed, so the backup goes without it.
	NoDump bool
}

// dumpDir is where a resource's dumps go in its scope's staging.
func dumpDir(scope store.Scope, id store.ID) string {
	return stagingOf(scope) + "/dumps/" + idPart(id)
}

// allPaths are the paths a scope's work reads: its resources', its own
// and its staging.
func (w scopeWork) allPaths(withStaging bool) []string {
	var out []string
	if withStaging {
		out = append(out, stagingOf(w.Scope))
	}
	for _, r := range w.Resources {
		out = append(out, r.Paths...)
	}
	out = append(out, w.Paths...)
	return dedupe(out)
}

// excludes are the patterns of what the work leaves out: the policy's own
// and those each module says aren't worth keeping, below each of the
// resource's directories.
func (w scopeWork) excludes(own []string) []string {
	out := slices.Clone(own)
	for _, r := range w.Resources {
		for _, x := range r.Backup.Exclude {
			for _, p := range r.Paths {
				out = append(out, path.Join(patternOf(p), x))
			}
		}
	}
	return dedupe(out)
}

// dumped are the resources that are dumped, in the order a backup does it:
// those whose dumps name files of others, such as databases, come last, right
// before the files are snapshotted.
func (w scopeWork) dumped() []*workResource {
	var out []*workResource
	for i := range w.Resources {
		if w.Resources[i].Backup.Dump != nil {
			out = append(out, &w.Resources[i])
		}
	}
	slices.SortStableFunc(out, func(a, b *workResource) int { return boolCmp(a.Backup.DumpLast, b.Backup.DumpLast) })
	return out
}

// points describes the resources of the work as a restore point does. One
// whose dump failed is there with its files, if it has any.
func (w scopeWork) points(withDumps bool) []PointResource {
	out := make([]PointResource, 0, len(w.Resources))
	for _, r := range w.Resources {
		if r.NoDump && len(r.Paths) == 0 {
			continue
		}
		pr := PointResource{ID: r.Resource.ID, Kind: r.Resource.Kind, Title: r.Title, Paths: r.Paths}
		if withDumps && r.Backup.Dump != nil && !r.NoDump {
			pr.Dumps = dumpDir(w.Scope, r.Resource.ID)
		}
		out = append(out, pr)
	}
	return out
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	out := list[:0:0]
	for _, s := range list {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// resolver turns targets into the resources and paths they take.
type resolver struct {
	rd    store.Reader
	kinds *store.KindRegistry
	data  capabilities.DataContributions
	// plans says which plan each account is on; nil without hosting,
	// which puts no account on a plan.
	plans capabilities.AccountPlans
}

// newResolver resolves targets as the panel holds them now.
func newResolver(svc *modules.Services, data capabilities.DataContributions) resolver {
	r := resolver{rd: svc.Store, kinds: svc.Kinds, data: data}
	if plans, err := capabilities.Plans.Get(svc.Capabilities); err == nil {
		r.plans = plans
	}
	return r
}

// planAccounts calls on with each account on one of some hosting plans,
// going by what rd holds, and the index in ids of the plan it is on.
func planAccounts(ctx context.Context, rd store.Reader, plans capabilities.AccountPlans, ids []store.ID, on func(acct store.ID, plan int)) error {
	if len(ids) == 0 || plans == nil {
		return nil
	}
	all, err := listAll(ctx, rd, account.Kind.Name(), nil)
	if err != nil {
		return err
	}
	for _, a := range all {
		if a.Deleted() {
			continue
		}
		p, has, err := plans.Plan(ctx, rd, a.ID)
		if err != nil {
			return err
		}
		if i := slices.Index(ids, p.ID); has && i >= 0 {
			on(a.ID, i)
		}
	}
	return nil
}

// resolve lists what a target takes, by scope: the server first, then
// each account by its slug.
func (r resolver) resolve(ctx context.Context, t Target) ([]scopeWork, error) {
	byScope := map[store.Scope]*scopeWork{}
	get := func(scope store.Scope) (*scopeWork, error) {
		if w, ok := byScope[scope]; ok {
			return w, nil
		}
		slug := "server"
		if scope.Level == store.ScopeAccount {
			acct, err := account.Kind.Get(ctx, r.rd, scope.ID)
			if err != nil {
				return nil, err
			}
			slug = acct.Spec.Slug
		}
		w := &scopeWork{Scope: scope, Slug: slug}
		byScope[scope] = w
		return w, nil
	}
	if t.Server {
		w, err := get(store.ServerScope())
		if err != nil {
			return nil, err
		}
		w.Panel = true
		if err := r.addScope(ctx, w); err != nil {
			return nil, err
		}
	}
	var accounts []store.ID
	if t.AllAccounts {
		all, err := listAll(ctx, r.rd, account.Kind.Name(), nil)
		if err != nil {
			return nil, err
		}
		for _, a := range all {
			if !a.Deleted() {
				accounts = append(accounts, a.ID)
			}
		}
	}
	if err := planAccounts(ctx, r.rd, r.plans, t.Plans, func(id store.ID, _ int) { accounts = append(accounts, id) }); err != nil {
		return nil, err
	}
	accounts = append(accounts, t.Accounts...)
	for _, id := range dedupeIDs(accounts) {
		w, err := get(store.AccountScope(id))
		if store.ErrNotFound.Is(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := r.addScope(ctx, w); err != nil {
			return nil, err
		}
	}
	for _, id := range t.Resources {
		res, err := r.rd.Get(ctx, id)
		if store.ErrNotFound.Is(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if res.Deleted() {
			continue
		}
		w, err := get(res.Scope)
		if err != nil {
			return nil, err
		}
		if err := r.addResource(ctx, w, res); err != nil {
			return nil, err
		}
	}
	if len(t.Paths) > 0 {
		w, err := get(store.ServerScope())
		if err != nil {
			return nil, err
		}
		w.Paths = dedupe(append(w.Paths, t.Paths...))
	}
	out := make([]scopeWork, 0, len(byScope))
	for _, w := range byScope {
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Scope.Level == store.ScopeServer) != (b.Scope.Level == store.ScopeServer) {
			return a.Scope.Level == store.ScopeServer
		}
		return a.Slug < b.Slug
	})
	return out, nil
}

func dedupeIDs(list []store.ID) []store.ID {
	seen := map[store.ID]bool{}
	var out []store.ID
	for _, id := range list {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// addScope adds every resource of a scope that holds data.
func (r resolver) addScope(ctx context.Context, w *scopeWork) error {
	if r.data == nil {
		return nil
	}
	for _, kind := range r.data.Kinds() {
		scope := w.Scope
		list, err := listAll(ctx, r.rd, kind, &scope)
		if err != nil {
			return err
		}
		for _, res := range list {
			if res.Deleted() {
				continue
			}
			if err := r.addResource(ctx, w, res); err != nil {
				return err
			}
		}
	}
	return nil
}

// addResource adds a resource whose module says what data it holds. What
// was made for a destination, such as its volume on a storage pool, holds
// backups, which backups never take.
func (r resolver) addResource(ctx context.Context, w *scopeWork, res *store.Resource) error {
	if r.data == nil || slices.ContainsFunc(w.Resources, func(x workResource) bool { return x.Resource.ID == res.ID }) ||
		slices.ContainsFunc(w.Lacks, func(l lacking) bool { return l.Resource == res.ID }) {
		return nil
	}
	if strings.HasPrefix(res.Labels[capabilities.OwnerLabel], Destination.Info().Prefix+"_") {
		return nil
	}
	b, ok := r.data.Backup(res.Kind)
	if !ok {
		return nil
	}
	var paths []string
	if b.Paths != nil {
		p, err := b.Paths(ctx, res)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			w.without(Lack{Resource: res.ID, What: kindTitle(r.kinds, res.Kind) + " " + titleOf(r.kinds, res)}, res.Server, err)
			return nil
		}
		for _, x := range p {
			if path.IsAbs(x) && path.Clean(x) == x {
				paths = append(paths, x)
			}
		}
	}
	if len(paths) == 0 && b.Dump == nil {
		return nil
	}
	w.Resources = append(w.Resources, workResource{Resource: res, Title: titleOf(r.kinds, res), Backup: b, Paths: paths})
	return nil
}

// listAll lists every resource of a kind, of one scope when given.
func listAll(ctx context.Context, rd store.Reader, kind string, scope *store.Scope) ([]*store.Resource, error) {
	var out []*store.Resource
	q := store.Query{Kind: kind, Scope: scope, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.Next == "" {
			return out, nil
		}
		q.Cursor = page.Next
	}
}

// titleOf is what a resource is called, as its kind's screens name it.
func titleOf(kinds *store.KindRegistry, res *store.Resource) string {
	if kinds != nil {
		if k, ok := kinds.Get(res.Kind); ok {
			if f := k.Info().UI.TitleField; f != "" {
				var spec map[string]any
				if json.Unmarshal(res.Spec, &spec) == nil {
					var v any = spec
					for _, part := range strings.Split(f, ".") {
						m, ok := v.(map[string]any)
						if !ok {
							v = nil
							break
						}
						v = m[part]
					}
					if s, ok := v.(string); ok && s != "" {
						return s
					}
				}
			}
		}
	}
	return string(res.ID)
}

// checkTargetPaths checks the further paths of a target: under the
// accounts' area or on the data disks, and never Racksail's own work nor
// inside a repository, own being the local destinations' directories. A
// path that holds a repository is taken without it.
func checkTargetPaths(paths, own []string) error {
	for _, p := range paths {
		if checkPath(p) != nil || !underAny(p, restoreRoots) || p == system.DataDisksDir || underAny(p, append([]string{LocalRepositories, ReplicasDir}, own...)) {
			return ErrTargetPath.New("path", p)
		}
	}
	return nil
}

// plainLocalDir is the directory of a local destination that isn't on a
// storage pool, whose volume only the storage module knows; empty for
// any other.
func plainLocalDir(s DestinationSpec) string {
	switch {
	case s.Type != TypeLocal || onPool(s):
		return ""
	case s.Local != nil && s.Local.Path != "":
		return s.Local.Path
	}
	return localRepository(s.Name)
}

// ownDirs are the patterns of the directories this server's backups keep:
// where local repositories and replicas go, and every local destination's,
// which backups leave out of what they take.
func (m *Module) ownDirs(ctx context.Context, svc *modules.Services) []string {
	out := []string{LocalRepositories, ReplicasDir}
	list, err := listAll(ctx, svc.Store, Destination.Name(), nil)
	if err != nil {
		return out
	}
	acc := access{rd: svc.Store, sec: svc.Secrets, hooks: hooksRegistry(svc), caps: svc.Capabilities}
	for _, res := range list {
		d, err := Destination.Decode(res)
		if err != nil || d.Spec.Type != TypeLocal {
			continue
		}
		if dir, err := acc.localDir(ctx, d); err == nil {
			out = append(out, patternOf(dir))
		}
	}
	return dedupe(out)
}

// emptyTarget reports whether a target takes nothing.
func emptyTarget(t Target) bool {
	return !t.Server && !t.AllAccounts && len(t.Plans) == 0 && len(t.Accounts) == 0 && len(t.Resources) == 0 && len(t.Paths) == 0
}
