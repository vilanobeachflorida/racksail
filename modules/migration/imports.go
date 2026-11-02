package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An import makes the source's chosen accounts here, with everything they
// have, as one change set: the plans they are on first, at the server or
// the reseller they go to, then each account with what the modules that
// keep its things make of its items, through the portable account
// archive's importers, from the copies in the staging directory. Its
// preview lists every account, site, database and mailbox it makes, and
// undoing it removes them all, which is how a migration rolls back. Once
// it is applied, a load job puts the data in place: files unpacked, dumps
// loaded and mail imported, with the steps the importers planned.

// importPlan is an import's change set request and what the migration
// keeps of it.
type importPlan struct {
	req    changeset.Request
	record ImportRecord
}

// overlayPut has a planned create seen by the importers that come after
// it in the same request.
func overlayPut(o *store.Overlay, ch changeset.Change) {
	if ch.Op != changeset.OpCreate || ch.ID == "" {
		return
	}
	o.Put(&store.Resource{Meta: store.Meta{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope, Labels: ch.Labels}, Spec: ch.Spec})
}

// importable are the accounts an import makes: those the selection keeps
// that weren't imported already, and of them those named when any are.
func importable(mig *store.Object[MigrationSpec, MigrationStatus], c chosen, names []string) []chosenAccount {
	done := map[string]bool{}
	for _, rec := range mig.Status.Imports {
		if rec.State == "rolled_back" || rec.State == "failed" {
			continue
		}
		for name := range rec.Accounts {
			done[name] = true
		}
	}
	var out []chosenAccount
	for _, a := range c.accounts {
		if done[a.source] || len(names) > 0 && !slices.Contains(names, a.source) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// buildImport plans the import of a migration's accounts, those named or
// every one not imported yet.
func (m *Module) buildImport(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], names []string) (*importPlan, error) {
	svc := m.services()
	st := mig.Status
	if st.Inventory == nil {
		return nil, ErrStage.New("action", "import", "reason", "scan the source first")
	}
	if st.Stage == StageFinished {
		return nil, ErrStage.New("action", "import", "reason", "it has finished")
	}
	if st.Plan != nil && st.Plan.Blocked {
		return nil, ErrBlocked.New("reason", firstBlocking(st.Plan))
	}
	if job, busy := m.busy(ctx, mig); busy {
		return nil, ErrBusy.New("job", string(job))
	}
	inv := st.Inventory
	c := choose(mig.Spec, inv)
	accounts := importable(mig, c, names)
	if len(accounts) == 0 {
		return nil, ErrNothingToCopy.New()
	}
	copied := map[string]TransferState{}
	for _, t := range st.Transfers {
		if t.Error == "" && !t.SyncedAt.IsZero() {
			copied[t.Item+" "+t.Data] = t
		}
	}
	provs := archiveProviders(svc.Capabilities)
	var off []string
	for _, a := range accounts {
		for _, it := range a.items {
			for _, d := range it.Data {
				if _, ok := copied[it.Key+" "+d.Name]; !ok {
					if id, _ := provs.moduleFor(it.Type); id != "" {
						return nil, ErrNotSynced.New("account", a.source)
					}
				}
			}
			if id, on := provs.moduleFor(it.Type); id != "" && !on && !slices.Contains(off, id) {
				off = append(off, id)
			}
		}
	}
	if len(off) > 0 {
		slices.Sort(off)
		return nil, ErrModulesOff.New("modules", strings.Join(off, ", "))
	}
	overlay := store.NewOverlay(svc.Store, svc.Kinds)
	p := &importPlan{record: ImportRecord{Accounts: map[string]store.ID{}, Resources: map[string]store.ID{}, State: "applying"}}
	ids := map[string]store.ID{}
	add := func(changes []changeset.Change) {
		for _, ch := range changes {
			overlayPut(overlay, ch)
		}
		p.req.Changes = append(p.req.Changes, changes...)
	}
	loads := map[string][]agent.Step{}
	var order []string
	run := func(module string, imp capabilities.AccountArchive, req capabilities.ArchiveImport) error {
		plan, err := imp.Import(ctx, overlay, req)
		if err != nil {
			return fmt.Errorf("the %s module's import: %w", module, err)
		}
		add(plan.Changes)
		maps.Copy(ids, plan.IDs)
		if len(plan.Steps) > 0 {
			if _, ok := loads[module]; !ok {
				order = append(order, module)
			}
			loads[module] = append(loads[module], plan.Steps...)
		}
		p.record.Skipped = append(p.record.Skipped, plan.Skipped...)
		return nil
	}

	// The plans the accounts are on, at whoever sells them.
	planScope := store.ServerScope()
	if r := mig.Spec.Selection.Reseller; r != "" {
		planScope = store.ResellerScope(r)
	}
	maps.Copy(ids, mig.Spec.Selection.Plans)
	var planItems []capabilities.ArchiveItem
	for _, it := range c.plans {
		if slices.ContainsFunc(accounts, func(a chosenAccount) bool { return a.plan == it.Key }) {
			planItems = append(planItems, it)
		}
	}
	hosting, hostingOn := providerOf(provs, capabilities.ItemPlan)
	if len(planItems) > 0 && hostingOn != "" {
		if err := run(hostingOn, hosting, capabilities.ArchiveImport{Scope: planScope, Source: inv.Source, Items: planItems}); err != nil {
			return nil, err
		}
	}

	secretsOf := m.sourceSecrets(ctx, mig.ID)
	for _, a := range accounts {
		id := store.NewID(account.Kind.Info().Prefix)
		name := a.source
		spec := account.AccountSpec{Slug: a.slug, Name: name, Reseller: mig.Spec.Selection.Reseller}
		raw, err := json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		scope := store.AccountScope(id)
		add([]changeset.Change{{Op: changeset.OpCreate, Kind: account.Kind.Name(), ID: id, Scope: scope, Spec: raw}})
		p.record.Accounts[a.source] = id

		// The account goes on its plan, which the hosting module's import
		// at the account makes its customer of.
		if hostingOn != "" && a.plan != "" && ids[a.plan] != "" {
			if err := run(hostingOn, hosting, capabilities.ArchiveImport{Scope: scope, Source: inv.Source, IDs: map[string]store.ID{a.plan: ids[a.plan]}}); err != nil {
				return nil, err
			}
		}
		var data []capabilities.ImportData
		keys := map[string]bool{}
		for _, it := range a.items {
			keys[it.Key] = true
			for _, d := range it.Data {
				t, ok := copied[it.Key+" "+d.Name]
				if !ok {
					continue
				}
				path, dir := dataPath(mig.ID, t.Account, it.Key, d)
				data = append(data, capabilities.ImportData{Item: it.Key, Name: d.Name, Type: d.Type, Format: d.Format, Engine: d.Engine, Path: path, Unpacked: dir})
			}
		}
		var secretsFor []capabilities.ArchiveSecret
		for _, s := range secretsOf {
			if keys[s.Item] {
				secretsFor = append(secretsFor, s)
			}
		}
		for _, module := range moduleOrder(provs) {
			imp := provs.on[module]
			var items []capabilities.ArchiveItem
			for _, it := range a.items {
				if slices.Contains(imp.Types(), it.Type) && it.Type != capabilities.ItemPlan {
					items = append(items, it)
				}
			}
			if len(items) == 0 {
				continue
			}
			req := capabilities.ArchiveImport{
				Scope: scope, Source: inv.Source, Items: items, Data: data, Secrets: secretsFor,
				IDs: maps.Clone(ids), Domains: mig.Spec.Selection.Domains,
			}
			if err := run(module, imp, req); err != nil {
				return nil, err
			}
		}
	}
	for key, id := range ids {
		if _, mapped := mig.Spec.Selection.Plans[key]; !mapped {
			p.record.Resources[key] = id
		}
	}
	for _, module := range order {
		p.record.Loads = append(p.record.Loads, ModuleLoad{Module: module, Steps: loads[module]})
	}
	p.req.Title = fmt.Sprintf("Import %d accounts from %s", len(accounts), mig.Spec.Name)
	if len(accounts) == 1 {
		p.req.Title = fmt.Sprintf("Import %s from %s", accounts[0].source, mig.Spec.Name)
	}
	return p, nil
}

// providerOf is the module on that imports a type, and its importer.
func providerOf(p providers, t capabilities.ItemType) (capabilities.AccountArchive, string) {
	for _, id := range slices.Sorted(maps.Keys(p.on)) {
		if slices.Contains(p.on[id].Types(), t) {
			return p.on[id], id
		}
	}
	return nil, ""
}

// moduleOrder is the order the modules' importers run in, by the first of
// their types in ItemOrder, so what an item refers to is made first.
func moduleOrder(p providers) []string {
	ids := slices.Collect(maps.Keys(p.on))
	first := func(id string) int {
		best := len(capabilities.ItemOrder)
		for _, t := range p.on[id].Types() {
			if i := slices.Index(capabilities.ItemOrder, t); i >= 0 && i < best {
				best = i
			}
		}
		return best
	}
	slices.SortFunc(ids, func(a, b string) int {
		if d := first(a) - first(b); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	return ids
}

// An import is kept as pending from the moment it is submitted, or its
// preview made, until its change set is applied, which promotes it to one
// of the migration's imports and starts the job that puts its data in
// place. The API promotes an import applied as it is asked for at once;
// the hook on applied accounts promotes one previewed first and applied
// from the changes screen later; and the reconciler promotes one whose
// hook didn't run, as when the panel stopped. Whichever comes first does
// it, once.

// maxPending is how many previews of imports a migration remembers; the
// oldest go first.
const maxPending = 20

// pendingFor is how long a preview of an import is remembered without its
// accounts being made.
const pendingFor = 24 * time.Hour

// accountIDs are the accounts an import makes.
func accountIDs(rec ImportRecord) []store.ID {
	return slices.Sorted(maps.Values(rec.Accounts))
}

// makes reports whether an import makes any of the accounts or items
// given, as its change set's creations name them.
func makes(rec ImportRecord, ids []store.ID) bool {
	for _, id := range ids {
		if slices.Contains(accountIDs(rec), id) || slices.Contains(slices.Collect(maps.Values(rec.Resources)), id) {
			return true
		}
	}
	return false
}

// addPending remembers an import until its change set is applied.
func (m *Module) addPending(ctx context.Context, id store.ID, rec ImportRecord) error {
	rec.State = "pending"
	if rec.At.IsZero() {
		rec.At = time.Now().UTC()
	}
	return m.setStatus(ctx, id, func(st *MigrationStatus) {
		st.Pending = slices.DeleteFunc(st.Pending, func(p ImportRecord) bool {
			return p.ChangeSet != "" && p.ChangeSet == rec.ChangeSet || makes(p, accountIDs(rec))
		})
		st.Pending = append(st.Pending, rec)
		if n := len(st.Pending); n > maxPending {
			st.Pending = slices.Clone(st.Pending[n-maxPending:])
		}
	})
}

// dropPending forgets an import that won't be applied.
func (m *Module) dropPending(ctx context.Context, id store.ID, rec ImportRecord) {
	_ = m.setStatus(ctx, id, func(st *MigrationStatus) {
		st.Pending = slices.DeleteFunc(st.Pending, func(p ImportRecord) bool { return makes(p, accountIDs(rec)) })
	})
}

// recordImport keeps an import applied as it was asked for, and starts the
// job that puts its data in place.
func (m *Module) recordImport(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], cs *changeset.ChangeSet, rec ImportRecord, actor *auth.Actor) error {
	rec.ChangeSet = cs.ID
	if err := m.addPending(ctx, mig.ID, rec); err != nil {
		return err
	}
	return m.promote(ctx, mig.ID, cs.ID, actor, accountIDs(rec))
}

// promote makes the pending import that made the accounts or items given
// one of the migration's imports, recorded under the change set that was
// applied, and starts the job that puts its data in place. It does
// nothing when another call promoted it first.
func (m *Module) promote(ctx context.Context, id, cs store.ID, actor *auth.Actor, made []store.ID) error {
	svc := m.services()
	var rec *ImportRecord
	err := m.setStatus(ctx, id, func(st *MigrationStatus) {
		rec = nil
		if importRecord(st, cs) != nil {
			return
		}
		i := slices.IndexFunc(st.Pending, func(p ImportRecord) bool { return p.ChangeSet == cs || makes(p, made) })
		if i < 0 {
			return
		}
		r := st.Pending[i]
		// Other previews of the same accounts can't be applied any more:
		// their names are taken.
		st.Pending = slices.DeleteFunc(slices.Delete(slices.Clone(st.Pending), i, i+1), func(p ImportRecord) bool {
			for name := range p.Accounts {
				if _, ok := r.Accounts[name]; ok {
					return true
				}
			}
			return false
		})
		r.ChangeSet, r.State, r.At = cs, "loading", time.Now().UTC()
		st.Imports = append(st.Imports, r)
		st.ImportedAt = r.At
		rec = &r
	})
	if err != nil || rec == nil {
		return err
	}
	if actor == nil {
		actor = auth.System(ID)
	}
	j, err := svc.Jobs.Enqueue(ctx, JobLoad, loadArgs{Migration: id, ChangeSet: cs}, jobs.Options{
		Title: "Put the imported data in place", Actor: actor, Scope: store.ServerScope(), Resource: id,
	})
	if err != nil {
		_ = m.setStatus(ctx, id, func(st *MigrationStatus) { setImport(st, cs, "failed", err.Error()) })
		return err
	}
	return m.setStatus(ctx, id, func(st *MigrationStatus) {
		if r := importRecord(st, cs); r != nil {
			r.Job = j.ID
		}
		// A job already working on the migration keeps it; the load waits
		// for that job before it starts.
		if st.Job == "" {
			st.Job, st.Work, st.Failed = j.ID, "load", ""
		}
	})
}

// accountsApplied promotes the pending imports whose accounts a change set
// made, whichever migration they belong to: the observer of
// core.account.create.applied.
func (m *Module) accountsApplied(ctx context.Context, hc *hooks.Context) {
	svc := m.services()
	if svc == nil || hc.ChangeSet == nil {
		return
	}
	var made []store.ID
	for _, i := range hc.Changes {
		if i >= 0 && i < len(hc.ChangeSet.Changes) {
			made = append(made, hc.ChangeSet.Changes[i].ID)
		}
	}
	var mine []store.ID
	err := eachMigration(ctx, svc.Store, func(mig *store.Object[MigrationSpec, MigrationStatus]) {
		if slices.ContainsFunc(mig.Status.Pending, func(p ImportRecord) bool { return makes(p, made) }) {
			mine = append(mine, mig.ID)
		}
	})
	if err != nil {
		m.log().Warn("finding the imports of applied accounts", "changeSet", hc.ChangeSet.ID, "err", err)
		return
	}
	for _, id := range mine {
		if err := m.promote(ctx, id, hc.ChangeSet.ID, hc.Actor, made); err != nil {
			m.log().Warn("recording an applied import", "migration", id, "changeSet", hc.ChangeSet.ID, "err", err)
		}
	}
}

// catchUpPending promotes the pending imports of a migration whose
// accounts exist, finding the change set that made them in their history,
// and forgets those whose previews are long gone.
func (m *Module) catchUpPending(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus]) error {
	svc := m.services()
	var stale []ImportRecord
	for _, p := range mig.Status.Pending {
		// The accounts an import makes are new; of the rest, only what
		// was made after the import was asked for is its own.
		ids := slices.Concat(accountIDs(p), slices.Sorted(maps.Values(p.Resources)))
		var cs store.ID
		for _, id := range ids {
			history, err := svc.Store.History(ctx, id)
			if err != nil || len(history) == 0 || history[0].ChangeSet == "" || history[0].Time.Before(p.At.Add(-time.Minute)) {
				continue
			}
			cs = history[0].ChangeSet
			break
		}
		switch {
		case cs != "":
			if err := m.promote(ctx, mig.ID, cs, nil, ids); err != nil {
				return err
			}
		case time.Since(p.At) > pendingFor:
			stale = append(stale, p)
		}
	}
	if len(stale) > 0 {
		return m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
			st.Pending = slices.DeleteFunc(st.Pending, func(p ImportRecord) bool {
				return slices.ContainsFunc(stale, func(s ImportRecord) bool { return makes(p, accountIDs(s)) })
			})
		})
	}
	return nil
}
