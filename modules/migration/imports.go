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
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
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
// that weren't imported already, and of them those named when any are. An
// import that failed may have made some of its accounts, so it is tried
// again or rolled back rather than made anew.
func importable(mig *store.Object[MigrationSpec, MigrationStatus], c chosen, names []string) []chosenAccount {
	done := map[string]bool{}
	for _, rec := range mig.Status.Imports {
		if rec.State == "rolled_back" {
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

// serverToImport are the source's own items an import brings: those the
// selection keeps that a module here imports and no import brought
// already. They come with the first import after they are chosen,
// whichever accounts it names.
func serverToImport(mig *store.Object[MigrationSpec, MigrationStatus], c chosen, provs providers) []capabilities.ArchiveItem {
	done := map[string]bool{}
	for _, rec := range mig.Status.Imports {
		if rec.State == "rolled_back" {
			continue
		}
		for _, key := range rec.ServerItems {
			done[key] = true
		}
	}
	var out []capabilities.ArchiveItem
	for _, it := range c.server {
		if !done[it.Key] && provs.imports(it.Type) {
			out = append(out, it)
		}
	}
	return out
}

// buildImport plans the import of a migration's accounts, those named or
// every one not imported yet, and of the source's own items no import
// brought yet.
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
	provs := archiveProviders(svc.Capabilities)
	accounts := importable(mig, c, names)
	server := serverToImport(mig, c, provs)
	if len(accounts) == 0 && len(server) == 0 {
		if slices.ContainsFunc(st.Imports, func(r ImportRecord) bool { return r.State == "failed" }) {
			return nil, ErrImportFailed.New()
		}
		return nil, ErrNothingToCopy.New()
	}
	copied := map[string]TransferState{}
	for _, t := range st.Transfers {
		if t.Error == "" && !t.SyncedAt.IsZero() {
			copied[t.Item+" "+t.Data] = t
		}
	}
	// What nothing here copies stays behind, as the plan warned.
	behind := map[string]bool{}
	for _, u := range st.Unsupported {
		behind[u.Item+" "+u.Data] = true
	}
	var off []string
	check := func(items []capabilities.ArchiveItem, notSynced func() error) error {
		for _, it := range items {
			id, on := provs.moduleFor(it.Type)
			if id == "" {
				continue
			}
			for _, d := range it.Data {
				// A site's password files are the migration's to place,
				// and a site comes over without them.
				if _, ok := copied[it.Key+" "+d.Name]; !ok && !isPasswordData(d.Name) && !behind[it.Key+" "+d.Name] {
					return notSynced()
				}
			}
			if !on && !slices.Contains(off, id) {
				off = append(off, id)
			}
		}
		return nil
	}
	if err := check(server, func() error { return ErrServerNotSynced.New() }); err != nil {
		return nil, err
	}
	for _, a := range accounts {
		if err := check(a.items, func() error { return ErrNotSynced.New("account", a.source) }); err != nil {
			return nil, err
		}
	}
	if len(off) > 0 {
		slices.Sort(off)
		return nil, ErrModulesOff.New("modules", strings.Join(off, ", "))
	}
	// The modules copy what was staged into place, mostly onto the same
	// disk.
	var size int64
	for _, a := range accounts {
		size += stagedSize(a.items, copied)
	}
	if err := m.stagingRoom(ctx).fits(size+stagedSize(server, copied), ErrNoRoomToImport); err != nil {
		return nil, err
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
		p.record.Notes = append(p.record.Notes, plan.Notes...)
		return nil
	}

	// The plans the accounts are on, at whoever sells them.
	planScope := planScopeOf(mig.Spec)
	maps.Copy(ids, mig.Spec.Selection.Plans)
	var planItems []capabilities.ArchiveItem
	for _, it := range c.copiedPlans(provs.on) {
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
	// dataOf is the copied data and the secrets of some items.
	dataOf := func(items []capabilities.ArchiveItem) ([]capabilities.ImportData, []capabilities.ArchiveSecret) {
		var data []capabilities.ImportData
		keys := map[string]bool{}
		for _, it := range items {
			keys[it.Key] = true
			for _, d := range it.Data {
				t, ok := copied[it.Key+" "+d.Name]
				if !ok || isPasswordData(d.Name) {
					continue
				}
				path, dir := dataPath(mig.ID, t.Account, it.Key, d)
				if t.InPlace != "" {
					path = t.InPlace
				}
				data = append(data, capabilities.ImportData{Item: it.Key, Name: d.Name, Type: d.Type, Format: d.Format, Engine: d.Engine, Path: path, Unpacked: dir, InPlace: t.InPlace != ""})
			}
		}
		var secrets []capabilities.ArchiveSecret
		for _, s := range secretsOf {
			if keys[s.Item] {
				secrets = append(secrets, s)
			}
		}
		return data, secrets
	}
	// importEach has each module on import the items of its types, at a
	// scope.
	importEach := func(scope store.Scope, items []capabilities.ArchiveItem, data []capabilities.ImportData, secrets []capabilities.ArchiveSecret) ([]string, error) {
		var keys []string
		for _, module := range moduleOrder(provs) {
			imp := provs.on[module]
			var mine []capabilities.ArchiveItem
			for _, it := range items {
				if slices.Contains(imp.Types(), it.Type) && it.Type != capabilities.ItemPlan {
					mine = append(mine, it)
					keys = append(keys, it.Key)
				}
			}
			if len(mine) == 0 {
				continue
			}
			req := capabilities.ArchiveImport{
				Scope: scope, Source: inv.Source, Items: mine, Data: data, Secrets: secrets,
				IDs: maps.Clone(ids), Domains: mig.Spec.Selection.Domains,
			}
			if err := run(module, imp, req); err != nil {
				return keys, err
			}
		}
		return keys, nil
	}

	// The source's own items, such as a home server's pools, shares and
	// virtual machines, come at the server before the accounts, whose
	// items may be on them.
	if len(server) > 0 {
		data, secrets := dataOf(server)
		keys, err := importEach(store.ServerScope(), server, data, secrets)
		if err != nil {
			return nil, err
		}
		p.record.ServerItems = keys
	}

	for _, a := range accounts {
		id := store.NewID(account.Kind.Info().Prefix)
		name := a.source
		spec := account.AccountSpec{Slug: a.slug, Name: name, Reseller: mig.Spec.Selection.Reseller}
		raw, err := json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		scope := store.AccountScope(id)
		// Its data goes on the panel's own server, so in a cluster it
		// starts there.
		add([]changeset.Change{{Op: changeset.OpCreate, Kind: account.Kind.Name(), ID: id, Scope: scope, Spec: raw,
			Labels: map[string]string{capabilities.PlaceOnPanelLabel: "true"}}})
		p.record.Accounts[a.source] = id
		owner, err := ownerOf(ctx, overlay, a, scope)
		if err != nil {
			return nil, err
		}
		add(owner)

		// The account goes on its plan, which the hosting module's import
		// at the account makes its customer of.
		if hostingOn != "" && a.plan != "" && ids[a.plan] != "" {
			if err := run(hostingOn, hosting, capabilities.ArchiveImport{Scope: scope, Source: inv.Source, IDs: map[string]store.ID{a.plan: ids[a.plan]}}); err != nil {
				return nil, err
			}
		}
		data, secrets := dataOf(a.items)
		_, mailOn := providerOf(provs, capabilities.ItemMailDomain)
		items, err := m.zonesPointedHere(ctx, mig, a.items, mailOn != "")
		if err != nil {
			return nil, err
		}
		if _, err := importEach(scope, items, data, secrets); err != nil {
			return nil, err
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
	switch len(accounts) {
	case 0:
		p.req.Title = fmt.Sprintf("Import %s's own items", mig.Spec.Name)
	case 1:
		p.req.Title = fmt.Sprintf("Import %s from %s", accounts[0].source, mig.Spec.Name)
	default:
		p.req.Title = fmt.Sprintf("Import %d accounts from %s", len(accounts), mig.Spec.Name)
	}
	return p, nil
}

// ownerOf is the user who signs in as an account's owner, made with the
// account when the source has the owner's email: called what the account
// is, unless a user here is called that already, whom the plan names.
func ownerOf(ctx context.Context, rd store.Reader, a chosenAccount, scope store.Scope) ([]changeset.Change, error) {
	if a.email == "" {
		return nil, nil
	}
	if taken, err := usernameTaken(ctx, rd, a.slug); err != nil || taken {
		return nil, err
	}
	raw, err := json.Marshal(identity.UserSpec{
		Username: a.slug, Name: a.source, Email: a.email, Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}},
	})
	if err != nil {
		return nil, err
	}
	return []changeset.Change{{Op: changeset.OpCreate, Kind: identity.KindUser, ID: store.NewID(identity.PrefixUser), Scope: scope, Spec: raw}}, nil
}

// usernameTaken reports whether a user here signs in with a name.
func usernameTaken(ctx context.Context, rd store.Reader, name string) (bool, error) {
	page, err := rd.List(ctx, store.Query{Kind: identity.KindUser, Index: map[string]string{"username": name}, Limit: 1})
	if err != nil {
		return false, err
	}
	return len(page.Items) > 0, nil
}

// stagedSize is how much of items' data the copies staged.
func stagedSize(items []capabilities.ArchiveItem, copied map[string]TransferState) int64 {
	var n int64
	for _, it := range items {
		for _, d := range it.Data {
			n += copied[it.Key+" "+d.Name].SizeBytes
		}
	}
	return n
}

// providerOf is the importer of a type among the modules that are on, and
// the module it is: the first by module ID when several import it.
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
// the module, following the events of applied change sets, promotes one
// previewed first and applied from the changes screen later; and the
// reconciler promotes one whose event was missed, as when the panel
// stopped. Whichever comes first does it, once.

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

// madeBy are the accounts an import makes and what it makes of the
// items, which find it again once its change set is applied, also when
// it brings only the source's own items and so makes no account.
func madeBy(rec ImportRecord) []store.ID {
	ids := slices.Concat(accountIDs(rec), slices.Collect(maps.Values(rec.Resources)))
	slices.Sort(ids)
	return slices.Compact(ids)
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
	rec.State, rec.Waiting = "pending", len(rec.Loads) > 0
	if rec.At.IsZero() {
		rec.At = time.Now().UTC()
	}
	return m.setStatus(ctx, id, func(st *MigrationStatus) {
		st.Pending = slices.DeleteFunc(st.Pending, func(p ImportRecord) bool {
			return p.ChangeSet != "" && p.ChangeSet == rec.ChangeSet || makes(p, madeBy(rec))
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
		st.Pending = slices.DeleteFunc(st.Pending, func(p ImportRecord) bool { return makes(p, madeBy(rec)) })
	})
}

// promote makes the pending import that made the accounts or items given
// one of the migration's imports, recorded under the change set that was
// applied, and starts the job that puts its data in place. It does
// nothing when another call promoted it first.
func (m *Module) promote(ctx context.Context, id, cs store.ID, actor *auth.Actor, made []store.ID) error {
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
		// Other previews of the same accounts can't be applied any more,
		// since their names are taken, and those of the same server items
		// would bring them twice.
		st.Pending = slices.DeleteFunc(slices.Delete(slices.Clone(st.Pending), i, i+1), func(p ImportRecord) bool {
			for name := range p.Accounts {
				if _, ok := r.Accounts[name]; ok {
					return true
				}
			}
			return slices.ContainsFunc(p.ServerItems, func(key string) bool { return slices.Contains(r.ServerItems, key) })
		})
		r.ChangeSet, r.State, r.At = cs, "loading", time.Now().UTC()
		st.Imports = append(st.Imports, r)
		st.ImportedAt = r.At
		rec = &r
	})
	if err != nil || rec == nil {
		return err
	}
	return m.load(ctx, id, cs, actor)
}

// load starts the job that puts the data of an import in place.
func (m *Module) load(ctx context.Context, id, cs store.ID, actor *auth.Actor) error {
	svc := m.services()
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
	if err := m.setStatus(ctx, id, func(st *MigrationStatus) {
		if r := importRecord(st, cs); r != nil {
			r.Job = j.ID
		}
		// A job already working on the migration keeps it; the load waits
		// for that job before it starts.
		if st.Job == "" {
			st.Job, st.Work, st.Failed = j.ID, "load", ""
		}
	}); err != nil {
		return err
	}
	// A load that ends at once, as one with nothing to put in place does,
	// may have recorded its end before the migration was marked busy with
	// it, which undid that; it is recorded again, as startJob does.
	if now, err := svc.Jobs.Get(ctx, j.ID); err == nil && now.State.Done() {
		_, _, err := m.recordEnd(ctx, now)
		return err
	}
	return nil
}

// followApplied promotes pending imports as their change sets are
// applied, from the events of applied change sets, which name everything
// they touched. Events a busy panel drops are caught up by the
// reconciler. A change set retried or undone from the changes screen has
// its import follow it too.
func (m *Module) followApplied(bus events.Bus) func() {
	sub := bus.Subscribe(events.Filter{Types: []string{events.ChangeSetApplied.Name}}, 256)
	go func() {
		for e := range sub.C {
			var data events.ChangeSetData
			if e.ChangeSet == "" || json.Unmarshal(e.Data, &data) != nil {
				continue
			}
			m.changeSetApplied(context.Background(), e.ChangeSet, e.Actor, data.Resources)
		}
	}()
	return sub.Close
}

// changeSetApplied promotes the pending imports an applied change set
// made, whichever migration they belong to. It puts the data in place of
// an import that failed and whose changes went on from the changes screen,
// and marks one as rolled back whose changes the change set undid.
func (m *Module) changeSetApplied(ctx context.Context, cs store.ID, actor *auth.Actor, made []store.ID) {
	svc := m.services()
	if svc == nil {
		return
	}
	var mine, again []store.ID
	imported := map[store.ID][]store.ID{}
	err := eachMigration(ctx, svc.Store, func(mig *store.Object[MigrationSpec, MigrationStatus]) {
		if slices.ContainsFunc(mig.Status.Pending, func(p ImportRecord) bool { return p.ChangeSet == cs || makes(p, made) }) {
			mine = append(mine, mig.ID)
		}
		for _, rec := range mig.Status.Imports {
			switch {
			case rec.State == "failed" && rec.ChangeSet == cs:
				again = append(again, mig.ID)
			case rec.State != "rolled_back":
				imported[rec.ChangeSet] = append(imported[rec.ChangeSet], mig.ID)
			}
		}
	})
	if err != nil {
		m.log().Warn("finding the imports of an applied change set", "changeSet", cs, "err", err)
		return
	}
	for _, id := range mine {
		if err := m.promote(ctx, id, cs, actor, made); err != nil {
			m.log().Warn("recording an applied import", "migration", id, "changeSet", cs, "err", err)
		}
	}
	for _, id := range again {
		err := m.setStatus(ctx, id, func(st *MigrationStatus) { setImport(st, cs, "loading", "") })
		if err == nil {
			err = m.load(ctx, id, cs, actor)
		}
		if err != nil {
			m.log().Warn("going on with an import whose changes are applied now", "migration", id, "changeSet", cs, "err", err)
		}
	}
	if len(imported) == 0 {
		return
	}
	undo, err := svc.Pipeline.Get(ctx, cs)
	if err != nil || undo.UndoOf == "" {
		return
	}
	for _, id := range imported[undo.UndoOf] {
		if err := m.setStatus(ctx, id, func(st *MigrationStatus) { setImport(st, undo.UndoOf, "rolled_back", "") }); err != nil {
			m.log().Warn("recording an import that was undone", "migration", id, "changeSet", undo.UndoOf, "err", err)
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
				return slices.ContainsFunc(stale, func(s ImportRecord) bool { return makes(p, madeBy(s)) })
			})
		})
	}
	return nil
}
