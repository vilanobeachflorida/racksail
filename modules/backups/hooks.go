package backups

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

const hookOwner = "module:backups"

// Hooks implements modules.HookProvider: accounts' backups stay within
// what their hosting plans allow, the backup key changes only through the
// key ceremony, restores put back the settings of what they restore as
// well as its data, and the snapshots the change pipeline takes before
// risky changes are listed as restore points.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	var regs []hooks.Registration
	for _, op := range []string{"create", "update"} {
		regs = append(regs,
			hooks.Registration{
				Point: hooks.KindPoint(Policy.Name(), op, changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner, Label: "Backups",
				Failure: hooks.Block, Deadline: 5 * time.Second, OnValidate: m.checkPlans,
			},
			hooks.Registration{
				Point: hooks.KindPoint(Key.Name(), op, changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner, Label: "Backups",
				Security: true, Failure: hooks.Block, OnValidate: checkKeyCeremony,
			},
		)
	}
	for _, op := range []string{"create", "update", "delete"} {
		regs = append(regs, hooks.Registration{
			Point: hooks.KindPoint(Destination.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner, Label: "Backups",
			Failure: hooks.Block, Deadline: 5 * time.Second,
			OnModify: func(ctx context.Context, c *hooks.Context) error { return m.destinationVolumes(ctx, c, op) },
		})
	}
	regs = append(regs, hooks.Registration{
		Point: hooks.KindPoint(Restore.Name(), "create", changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner, Label: "Backups",
		Failure: hooks.Block, Deadline: hooks.MaxDeadline, OnModify: m.restoreSettings,
	}, hooks.Registration{
		Point: hooks.KindPoint(Key.Name(), "update", changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner, Label: "Backups",
		Failure: hooks.Block, Deadline: 5 * time.Second, OnModify: keepReplacedKeys,
	})
	regs = append(regs, hooks.Registration{
		Point: hooks.KindPattern("", "", string(changeset.StageApplied)), Kind: hooks.Observe, Owner: hookOwner, Label: "Backups",
		OnObserve: func(ctx context.Context, c *hooks.Context) {
			m.recordChangeSnapshots(ctx, c)
			m.volumesMade(ctx, c)
		},
	})
	return regs
}

// destinationVolumes adds to a destination's change the volume a local
// destination on a storage pool keeps its repository in, with its quota,
// and takes it back with the destination: its data stays on the pool, as
// the storage module's kept volumes, since its backups may be all that is
// left of something.
func (m *Module) destinationVolumes(ctx context.Context, c *hooks.Context, op string) error {
	svc := m.services()
	rd, ok := store.ReaderFrom(ctx)
	if svc == nil || !ok || c.ChangeSet == nil {
		return nil
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		if op == "delete" {
			alloc, err := capabilities.Storage.Get(svc.Capabilities)
			if err != nil {
				// Without the storage module nothing of a pool can be
				// taken back; the volume and its data stay as they are.
				continue
			}
			changes, err := alloc.Release(ctx, rd, ch.ID, true)
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
			continue
		}
		var spec DestinationSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil || !onPool(spec) {
			continue
		}
		alloc, err := capabilities.Storage.Get(svc.Capabilities)
		if err != nil {
			return ErrStorageNeeded.New("reason", reasonOf(err))
		}
		plan, err := alloc.Allocate(ctx, rd, volumeRequest(ch.ID, ch.Scope, spec))
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, plan.Changes); err != nil {
			return err
		}
	}
	return nil
}

// restoreSettings adds to a restore asked for from outside the panel's
// own code, as the API's are, the changes that put the settings of the
// resources it restores into themselves back as the backup has them, such
// as a zone's records, which their data alone leaves as they are now. The
// panel's own restores build those changes themselves, as a whole
// account's does, or need none, as a restored server's.
func (m *Module) restoreSettings(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	rd, ok := store.ReaderFrom(ctx)
	if svc == nil || !ok || c.ChangeSet == nil {
		return nil
	}
	restorers := settingsRestorers(svc)
	if len(restorers) == 0 {
		return nil
	}
	for _, i := range c.Changes {
		ch := &c.ChangeSet.Changes[i]
		var spec RestoreSpec
		if hooks.FromPanel(ctx, ch) || json.Unmarshal(ch.After, &spec) != nil {
			continue
		}
		var there []*store.Resource
		for _, rr := range spec.Resources {
			if rr.Into != "" && rr.Into != rr.ID {
				continue
			}
			if res, err := rd.Get(ctx, rr.ID); err == nil && !res.Deleted() && restorers[res.Kind] != nil {
				there = append(there, res)
			}
		}
		if len(there) == 0 {
			continue
		}
		point, err := m.pointOf(ctx, svc, rd, spec.Point)
		if err != nil {
			return err
		}
		// Only an account's backups keep the settings of its resources.
		if point.Source != SourceBackup || !point.Manifest || point.Scope != ch.Scope {
			continue
		}
		man, _, err := m.manifestOf(ctx, svc, ch.Scope, point)
		if err != nil {
			return err
		}
		changes, err := settingsBack(ctx, rd, restorers, ch.Scope, man, there, spec.Replace)
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// volumesMade has the destinations whose volumes a change set made or
// changed reconciled again, as they wait for them to make their
// repositories.
func (m *Module) volumesMade(ctx context.Context, c *hooks.Context) {
	if c.ChangeSet == nil {
		return
	}
	prefix := Destination.Info().Prefix + "_"
	for _, ch := range c.ChangeSet.Changes {
		if owner := ch.Labels[capabilities.OwnerLabel]; strings.HasPrefix(owner, prefix) && ch.Kind != Destination.Name() {
			m.refresh(store.ID(owner), "its volume on a storage pool was made")
		}
	}
}

// keepReplacedKeys keeps every key the backup key had in a change to it
// that would drop one, such as undoing a ceremony: the destinations that
// moved to the key undone open only with it until they move back, and the
// secrets of the backups made meanwhile are sealed to it.
func keepReplacedKeys(ctx context.Context, c *hooks.Context) error {
	if c.ChangeSet == nil {
		return nil
	}
	for _, i := range c.Changes {
		ch := &c.ChangeSet.Changes[i]
		var before, after KeySpec
		if json.Unmarshal(ch.Before, &before) != nil || json.Unmarshal(ch.After, &after) != nil || after.Key == "" {
			continue
		}
		kept := append([]string{after.Key}, after.retired()...)
		var dropped []string
		for _, ref := range append([]string{before.Key}, before.retired()...) {
			if ref != "" && !slices.Contains(kept, ref) && !slices.Contains(dropped, ref) {
				dropped = append(dropped, ref)
			}
		}
		if len(dropped) == 0 {
			continue
		}
		refs := append(after.retired(), dropped...)
		after.Previous, after.Older = refs[0], refs[1:]
		raw, err := json.Marshal(after)
		if err != nil {
			return err
		}
		ch.After = raw
	}
	return nil
}

// checkKeyCeremony refuses a backup key that doesn't come from the key
// ceremony, which is the panel's own code: a key someone writes in a
// change was never shown to anyone to keep.
func checkKeyCeremony(ctx context.Context, c *hooks.Context) error {
	if c.Change == nil || hooks.FromPanel(ctx, c.Change) {
		return nil
	}
	return ErrKeyManaged.New()
}

// Plan features as the not_in_plan message names them: no backups at
// all, backups more often than the plan's, and keeping more of them.
const (
	featureBackups         = "backups"
	featureHourlyBackups   = "hourly-backups"
	featureDailyBackups    = "daily-backups"
	featureBackupRetention = "backup-retention"
)

// frequencyRank orders how often accounts are backed up, none the least.
func frequencyRank(f string) int {
	switch f {
	case FrequencyWeekly:
		return 1
	case FrequencyDaily:
		return 2
	case FrequencyHourly:
		return 3
	}
	return 0
}

// planRetention is the retention a plan's backup policy gives, and
// whether it gives one at all.
func planRetention(b capabilities.PlanBackups) (Retention, bool) {
	r := Retention{Hourly: b.KeepHourly, Daily: b.KeepDaily, Weekly: b.KeepWeekly, Monthly: b.KeepMonthly}
	return r, !r.Empty()
}

// within is what a policy asks for an account on a plan, kept to what the
// plan allows: no more often than the plan's frequency, and no more of
// each period than the plan keeps, which keeps none it doesn't name. When
// none of what the policy keeps is left, as for a policy that keeps daily
// backups of an account whose plan keeps weekly ones, the plan's own
// retention is kept. A plan without a retention keeps the policy's.
func within(freq string, keep Retention, plan capabilities.PlanBackups) (string, Retention) {
	switch {
	case plan.Frequency == capabilities.BackupNone:
		return capabilities.BackupNone, Retention{}
	case plan.Frequency != "" && frequencyRank(freq) > frequencyRank(plan.Frequency):
		freq = plan.Frequency
	}
	if limit, ok := planRetention(plan); ok {
		keep = Retention{
			Hourly: min(keep.Hourly, limit.Hourly), Daily: min(keep.Daily, limit.Daily),
			Weekly: min(keep.Weekly, limit.Weekly), Monthly: min(keep.Monthly, limit.Monthly),
		}
		if keep.Empty() {
			keep = limit
		}
	}
	return freq, keep
}

// excess says what of a policy's frequency and retention a plan doesn't
// allow: the feature, the field that asks for it, and how much it asks,
// so a change that asks for no more than before is told apart from one
// that asks for more.
type excess struct {
	feature, field string
	amount         int
}

func excesses(freq string, keep Retention, plan capabilities.PlanBackups) []excess {
	if plan.Frequency == capabilities.BackupNone {
		return []excess{{featureBackups, "spec.target", 1}}
	}
	var out []excess
	if plan.Frequency != "" && frequencyRank(freq) > frequencyRank(plan.Frequency) {
		feature := featureDailyBackups
		if freq == FrequencyHourly {
			feature = featureHourlyBackups
		}
		out = append(out, excess{feature, "spec.frequency", frequencyRank(freq)})
	}
	if limit, ok := planRetention(plan); ok {
		for _, f := range []struct {
			name       string
			have, give int
		}{
			{"last", keep.Last, 0}, {"hourly", keep.Hourly, limit.Hourly}, {"daily", keep.Daily, limit.Daily},
			{"weekly", keep.Weekly, limit.Weekly}, {"monthly", keep.Monthly, limit.Monthly}, {"yearly", keep.Yearly, 0},
		} {
			if f.have > f.give {
				out = append(out, excess{featureBackupRetention, "spec.keep." + f.name, f.have})
			}
		}
	}
	return out
}

// askedAnew keeps what a change asks beyond a plan that it didn't ask as
// much of before.
func askedAnew(now, before []excess) []excess {
	var out []excess
	for _, e := range now {
		had := false
		for _, b := range before {
			if b.feature == e.feature && b.field == e.field && b.amount >= e.amount {
				had = true
				break
			}
		}
		if !had {
			out = append(out, e)
		}
	}
	return out
}

// policyAccounts lists the accounts a policy's target takes, in the order
// its fields name them, with the field that names each.
func policyAccounts(ctx context.Context, rd store.Reader, plans capabilities.AccountPlans, t Target) ([]store.ID, map[store.ID]string, error) {
	var ids []store.ID
	fields := map[store.ID]string{}
	add := func(id store.ID, field string) {
		if _, ok := fields[id]; !ok {
			ids = append(ids, id)
			fields[id] = field
		}
	}
	if t.AllAccounts {
		all, err := listAll(ctx, rd, account.Kind.Name(), nil)
		if err != nil {
			return nil, nil, err
		}
		for _, a := range all {
			if !a.Deleted() {
				add(a.ID, "spec.target.allAccounts")
			}
		}
	}
	err := planAccounts(ctx, rd, plans, t.Plans, func(id store.ID, i int) { add(id, "spec.target.plans["+strconv.Itoa(i)+"]") })
	if err != nil {
		return nil, nil, err
	}
	for i, id := range t.Accounts {
		add(id, "spec.target.accounts["+strconv.Itoa(i)+"]")
	}
	for i, id := range t.Resources {
		if r, err := rd.Get(ctx, id); err == nil && r.Scope.Level == store.ScopeAccount {
			add(r.Scope.ID, "spec.target.resources["+strconv.Itoa(i)+"]")
		}
	}
	return ids, fields, nil
}

// checkPlans refuses a policy that would back an account up more often,
// or keep more of its backups, than the account's hosting plan allows. A
// policy that follows plans asks for what they say, and asks nothing
// beyond them. A change is held only to what it asks for anew: accounts a
// policy took before, at a frequency and retention it had, keep them until
// someone changes them.
func (m *Module) checkPlans(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op == changeset.OpDelete || len(ch.After) == 0 {
		return nil
	}
	svc := m.services()
	if svc == nil {
		return nil
	}
	plans, err := capabilities.Plans.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var after, before PolicySpec
	if err := json.Unmarshal(ch.After, &after); err != nil {
		return err
	}
	if after.FollowPlans {
		return nil
	}
	var took map[store.ID]string
	if len(ch.Before) > 0 {
		if err := json.Unmarshal(ch.Before, &before); err != nil {
			return err
		}
		if _, took, err = policyAccounts(ctx, rd, plans, before.Target); err != nil {
			return err
		}
	}
	ids, fields, err := policyAccounts(ctx, rd, plans, after.Target)
	if err != nil {
		return err
	}
	var first *i18n.Error
	var marked []i18n.FieldError
	seen := map[string]bool{}
	for _, id := range ids {
		plan, has, err := plans.Plan(ctx, rd, id)
		if err != nil {
			return err
		}
		if !has {
			continue
		}
		asked := excesses(after.Frequency, after.Keep, plan.Backups)
		if _, had := took[id]; had && !before.FollowPlans {
			// What the policy asked before for the account stands; asking
			// more of it is held to the plan.
			asked = askedAnew(asked, excesses(before.Frequency, before.Keep, plan.Backups))
		}
		for _, e := range asked {
			field := e.field
			if e.feature == featureBackups {
				field = fields[id]
			}
			refusal := plan.NotInPlan(e.feature)
			if first == nil {
				first = refusal
			}
			if !seen[field] {
				seen[field] = true
				marked = append(marked, refusal.At(field))
			}
		}
	}
	if first == nil {
		return nil
	}
	first.Fields = marked
	return first
}

// recordChangeSnapshots lists the snapshots a change set took before it
// was applied as a restore point, for as long as the change set is kept,
// which deletes them with it.
func (m *Module) recordChangeSnapshots(ctx context.Context, c *hooks.Context) {
	cs := c.ChangeSet
	if cs == nil || len(cs.Snapshots) == 0 || cs.State != changeset.StateApplied {
		return
	}
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	p, err := changePoint(ctx, svc, svc.Store, cs.ID)
	if err != nil {
		return
	}
	keep := time.Duration(svc.Config.Retention.ChangeSets)
	if keep <= 0 {
		keep = 30 * 24 * time.Hour
	}
	p.Expires = cs.CreatedAt.Add(keep)
	if err := m.records().PutPoints(ctx, []Point{p}); err != nil && svc.Log != nil {
		svc.Log.Warn("listing a change's snapshots as a restore point", "changeSet", cs.ID, "error", err)
	}
}
