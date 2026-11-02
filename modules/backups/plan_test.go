package backups

import (
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// basic is a plan that backs its accounts up daily and keeps a week of
// daily backups and four weekly ones.
var basic = capabilities.AccountPlan{ID: "plan_basic", Name: "Basic", Backups: capabilities.PlanBackups{
	Frequency: capabilities.BackupDaily, KeepDaily: 7, KeepWeekly: 4,
}}

// planRefusals returns the fields a change was refused at because the
// account's plan leaves out what they ask for, with what each says.
func planRefusals(t *testing.T, err error) map[string]i18n.FieldError {
	t.Helper()
	if err == nil {
		t.Fatal("the change went through")
	}
	out := map[string]i18n.FieldError{}
	for _, f := range i18n.From(err).Fields {
		if f.Code == capabilities.ErrNotInPlan.Code {
			out[f.Path] = f
		}
	}
	if len(out) == 0 {
		t.Fatalf("the change was refused for something else: %v %+v", err, i18n.From(err).Fields)
	}
	return out
}

// refusedFor reports whether a field was refused for a feature of a plan.
func refusedFor(fields map[string]i18n.FieldError, path, feature, plan string) bool {
	f, ok := fields[path]
	return ok && f.Params["feature"] == feature && f.Params["plan"] == plan
}

// Accounts on a hosting plan are backed up no more often, and kept no
// longer, than their plan says: a policy asking for more is refused with
// capabilities.not_in_plan at what asks for it, and one that follows the
// plans asks for what they say.
func TestPoliciesStayWithinPlans(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	te.plans.Put(scope.ID, basic)
	submit := func(spec PolicySpec) error {
		_, err := te.Submit(t, changeset.Request{Title: "Add " + spec.Name, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Policy.Name(), ID: store.NewID(Policy.Info().Prefix), Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		}}})
		return err
	}

	f := planRefusals(t, submit(PolicySpec{Name: "hourly", Target: Target{Accounts: []store.ID{scope.ID}}, Frequency: FrequencyHourly,
		Keep: Retention{Daily: 7}, Destinations: []store.ID{dest.ID}}))
	if len(f) != 1 || !refusedFor(f, "spec.frequency", "hourly_backups", "Basic") {
		t.Errorf("hourly backups of a daily plan's account: %+v", f)
	}

	f = planRefusals(t, submit(PolicySpec{Name: "longer", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily,
		Keep: Retention{Daily: 30, Weekly: 4, Yearly: 1}, Destinations: []store.ID{dest.ID}}))
	if len(f) != 2 || !refusedFor(f, "spec.keep.daily", "backup_retention", "Basic") || !refusedFor(f, "spec.keep.yearly", "backup_retention", "Basic") {
		t.Errorf("keeping more than the plan does: %+v", f)
	}

	// Within the plan, or following plans, policies go through.
	if err := submit(PolicySpec{Name: "within", Target: Target{Accounts: []store.ID{scope.ID}}, Frequency: FrequencyWeekly,
		Keep: Retention{Weekly: 4}, Destinations: []store.ID{dest.ID}}); err != nil {
		t.Errorf("a policy within the plan: %v", err)
	}
	if err := submit(PolicySpec{Name: "plans", Target: Target{AllAccounts: true}, Frequency: FrequencyHourly, FollowPlans: true,
		Keep: Retention{Hourly: 48}, Destinations: []store.ID{dest.ID}}); err != nil {
		t.Errorf("a policy that follows the plans: %v", err)
	}

	// A plan without backups takes none: the account can't be named.
	other, _ := te.account(t)
	te.plans.Put(other.ID, capabilities.AccountPlan{ID: "plan_free", Name: "Free", Backups: capabilities.PlanBackups{Frequency: capabilities.BackupNone}})
	f = planRefusals(t, submit(PolicySpec{Name: "free", Target: Target{Accounts: []store.ID{scope.ID, other.ID}}, Frequency: FrequencyWeekly,
		Keep: Retention{Weekly: 2}, Destinations: []store.ID{dest.ID}}))
	if len(f) != 1 || !refusedFor(f, "spec.target.accounts[1]", "backups", "Free") {
		t.Errorf("backups of an account whose plan takes none: %+v", f)
	}

	// Accounts without hosting are held to nothing.
	free, _ := te.account(t)
	if err := submit(PolicySpec{Name: "unhosted", Target: Target{Accounts: []store.ID{free.ID}}, Frequency: FrequencyHourly,
		Keep: Retention{Hourly: 100, Yearly: 5}, Destinations: []store.ID{dest.ID}}); err != nil {
		t.Errorf("an account without hosting: %v", err)
	}
}

// A change is held only to what it asks for anew: once the account moved
// to a smaller plan, its policy's other changes still go through, and its
// backups follow the smaller plan meanwhile.
func TestPlansHoldWhatIsAskedAnew(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Accounts: []store.ID{scope.ID}}, Frequency: FrequencyDaily,
		Keep: Retention{Daily: 14}, Destinations: []store.ID{dest.ID}})

	// The account moves to a weekly plan.
	te.plans.Put(scope.ID, capabilities.AccountPlan{ID: "plan_small", Name: "Small", Backups: capabilities.PlanBackups{Frequency: capabilities.BackupWeekly, KeepWeekly: 2}})
	spec := pol.Spec
	spec.Description = "Every night"
	if _, err := te.Submit(t, changeset.Request{Title: "Describe nightly", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Policy.Name(), ID: pol.ID, Spec: modulestest.JSON(t, spec),
	}}}); err != nil {
		t.Errorf("a change that asks for nothing new: %v", err)
	}
	spec.Keep.Daily = 30
	f := planRefusals(t, func() error {
		_, err := te.Submit(t, changeset.Request{Title: "Keep longer", Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: Policy.Name(), ID: pol.ID, Spec: modulestest.JSON(t, spec),
		}}})
		return err
	}())
	if len(f) != 1 || !refusedFor(f, "spec.keep.daily", "backup_retention", "Small") {
		t.Errorf("keeping longer than the smaller plan: %+v", f)
	}

	// The policy's daily backups leave the account out; it is backed up
	// weekly, as the plan says, and kept as the plan keeps.
	pol, _ = Policy.Get(ctx, te.Store, pol.ID)
	freqs := te.m.frequencies(ctx, te.Services, pol)
	if !slices.Equal(freqs, []string{FrequencyDaily, FrequencyWeekly}) {
		t.Errorf("frequencies = %v", freqs)
	}
	data, err := capabilities.Data.Get(te.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	daily, _, err := te.m.planRun(ctx, te.Services, pol, FrequencyDaily, data)
	if err != nil || len(daily) != 0 {
		t.Errorf("the daily backup takes %+v, %v", daily, err)
	}
	weekly, keep, err := te.m.planRun(ctx, te.Services, pol, FrequencyWeekly, data)
	if err != nil || len(weekly) != 1 || keep[scope] != (Retention{Weekly: 2}) {
		t.Errorf("the weekly backup takes %+v, keeping %+v, %v", weekly, keep, err)
	}
	groups := forgetGroups(pol.ID, weekly, pol.Spec.Keep, keep)
	if len(groups) != 1 || groups[0].Keep != (Retention{Weekly: 2}) || !slices.Equal(groups[0].Scopes, []string{string(scope.ID)}) {
		t.Errorf("forget groups = %+v", groups)
	}
}

// An account's people back it up now only as its plan allows.
func TestBackingAnAccountUpNow(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	if _, err := te.m.backUpAccount(ctx, te.Services, scope, false); !ErrNoPolicy.Is(err) {
		t.Errorf("without a policy: %v", err)
	}
	te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Keep: Retention{Daily: 7}, Destinations: []store.ID{dest.ID}})
	jobs, err := te.m.backUpAccount(ctx, te.Services, scope, false)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("backing up now = %v, %v", jobs, err)
	}
	rec := te.runOf(t, jobs[0])
	if rec.Outcome != OutcomeSucceeded || !slices.Equal(rec.Scopes, []store.Scope{scope}) {
		t.Errorf("the backup = %+v", rec)
	}

	// A daily plan lets the account's people ask for one backup a day,
	// counting the one just made, while the server's admins aren't held
	// to it.
	te.plans.Put(scope.ID, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic", Backups: capabilities.PlanBackups{Frequency: capabilities.BackupDaily, KeepDaily: 7}})
	te.advance(time.Hour)
	_, err = te.m.backUpAccount(ctx, te.Services, scope, false)
	if e := i18n.From(err); !ErrTooSoon.Is(err) || e.Params["next"] != rec.Started.Add(24*time.Hour).UTC().Format(whenFormat) {
		t.Errorf("a second backup the same day: %v", err)
	}
	if _, err := te.m.backUpAccount(ctx, te.Services, scope, true); !ErrTooSoon.Is(err) {
		t.Errorf("checking a second backup the same day: %v", err)
	}
	if jobs, err := te.m.backUpAccount(auth.WithActor(ctx, te.Admin), te.Services, scope, true); err != nil || len(jobs) != 0 {
		t.Errorf("an admin checking a backup of the account = %v, %v", jobs, err)
	}
	te.advance(23 * time.Hour)
	jobs, err = te.m.backUpAccount(ctx, te.Services, scope, false)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("a backup the next day = %v, %v", jobs, err)
	}
	te.runOf(t, jobs[0])
	te.plans.Put(scope.ID, capabilities.AccountPlan{ID: "plan_pro", Name: "Pro", Backups: capabilities.PlanBackups{Frequency: capabilities.BackupHourly, KeepHourly: 24}})
	te.advance(61 * time.Minute)
	if jobs, err := te.m.backUpAccount(ctx, te.Services, scope, false); err != nil || len(jobs) != 1 {
		t.Errorf("an hourly plan's backup an hour later = %v, %v", jobs, err)
	}

	te.plans.Put(scope.ID, capabilities.AccountPlan{ID: "plan_free", Name: "Free", Backups: capabilities.PlanBackups{Frequency: capabilities.BackupNone}})
	_, err = te.m.backUpAccount(ctx, te.Services, scope, false)
	if e := i18n.From(err); e == nil || e.Code != capabilities.ErrNotInPlan.Code || e.Params["feature"] != "backups" {
		t.Errorf("an account whose plan takes no backups: %v", err)
	}
}
