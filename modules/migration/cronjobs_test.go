package migration

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/hosting"
	"github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	"github.com/vilanobeachflorida/racksail/modules/web"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// A CWP account's cron jobs come over to the web module itself. The one
// that runs WordPress's scheduled tasks with its output thrown away comes
// over with its site, without the redirections, which only a shell acts
// on. The one of no site stays behind, as the plan says before the import
// and the import's record says after it, by the job's own key.
func TestCronJobsComeOverWithTheirSites(t *testing.T) {
	ctx := context.Background()
	f := newFlowWith(t, "192.0.2.113", fixtures.CWP(), cwp.Queries,
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())), web.New())
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)

	mig := f.get(t, id)
	var jobs []string
	for _, a := range mig.Status.Inventory.Accounts {
		for _, it := range a.Items {
			switch it.Type {
			case capabilities.ItemCronJob:
				jobs = append(jobs, it.Key)
			case capabilities.ItemDatabase, capabilities.ItemDatabaseUser:
				// The databases' importer stands in and makes none, which
				// the sites can't name.
				mig.Spec.Selection.Skip = append(mig.Spec.Selection.Skip, it.Key)
			}
		}
	}
	if !slices.Equal(jobs, []string{"cron_job:acme-1", "cron_job:acme-2"}) {
		t.Fatalf("the scan's jobs = %q", jobs)
	}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	mig = f.get(t, id)
	var left []Warning
	for _, w := range mig.Status.Plan.Warnings {
		if w.Code == "item_left_out" {
			left = append(left, w)
		}
	}
	if len(left) != 1 || left[0].Item != "cron_job:acme-2" || left[0].Account != "acme" {
		t.Errorf("the plan says these stay behind: %+v", left)
	}

	f.act(t, id, ActionSync, nil)
	f.importAll(t, id, "acme")
	mig = f.get(t, id)
	var skipped []string
	for _, rec := range mig.Status.Imports {
		for _, s := range rec.Skipped {
			if slices.Contains(jobs, s.Key) {
				skipped = append(skipped, s.Key)
			}
		}
	}
	if !slices.Equal(skipped, []string{"cron_job:acme-2"}) {
		t.Errorf("the import left out %q", skipped)
	}
	sites, _, err := web.Site.List(ctx, f.Store, store.Query{Kind: web.Site.Name(), Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	var schedules []string
	for _, s := range sites {
		for _, j := range s.Spec.Schedules {
			schedules = append(schedules, s.Spec.Name+": "+j.When+" "+j.Command)
		}
	}
	if len(schedules) != 1 || schedules[0] != "example: */15 * * * * /usr/local/bin/php /home/acme/public_html/wp-cron.php" {
		t.Errorf("the sites' jobs = %q", schedules)
	}
}

// With the hosting module on, a CWP account's cron jobs come over with
// its sites onto the copy of its package, which includes scheduled jobs
// since the account brings them; on a plan here that doesn't include
// them, they stay behind with the plan's reason, as the plan says before
// the import, and the account comes over without them.
func TestCronJobsComeOverOnTheirAccountsPlans(t *testing.T) {
	ctx := context.Background()
	run := func(t *testing.T, addr string, plan func(*flow) store.ID) (*flow, store.ID) {
		t.Helper()
		f := newFlowWith(t, addr, fixtures.CWP(), cwp.Queries,
			modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())), web.New(), hosting.New(), modulestest.StandIn("ai"))
		id := f.create(t, CutoverSettings{})
		f.act(t, id, ActionScan, nil)
		mig := f.get(t, id)
		for _, a := range mig.Status.Inventory.Accounts {
			for _, it := range a.Items {
				if it.Type == capabilities.ItemDatabase || it.Type == capabilities.ItemDatabaseUser {
					mig.Spec.Selection.Skip = append(mig.Spec.Selection.Skip, it.Key)
				}
			}
		}
		if plan != nil {
			mig.Spec.Selection.Plans = map[string]store.ID{"plan:business": plan(f)}
		}
		f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
		return f, id
	}
	leftOut := func(t *testing.T, f *flow, id store.ID) map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, w := range f.get(t, id).Status.Plan.Warnings {
			if w.Code == "item_left_out" {
				out[w.Item] = w.Params["reason"]
			}
		}
		return out
	}
	imported := func(t *testing.T, f *flow, id store.ID) (map[string]string, []string) {
		t.Helper()
		f.act(t, id, ActionSync, nil)
		f.importAll(t, id, "acme")
		skipped := map[string]string{}
		for _, rec := range f.get(t, id).Status.Imports {
			for _, s := range rec.Skipped {
				skipped[s.Key] = s.Reason
			}
		}
		sites, _, err := web.Site.List(ctx, f.Store, store.Query{Kind: web.Site.Name(), Limit: store.MaxLimit})
		if err != nil {
			t.Fatal(err)
		}
		var jobs []string
		for _, s := range sites {
			for _, j := range s.Spec.Schedules {
				jobs = append(jobs, s.Spec.Name+": "+j.Command)
			}
		}
		return skipped, jobs
	}
	// The job of no site stays behind whatever the plan.
	noSite := "a scheduled job comes over with its site"

	t.Run("the copy of its package", func(t *testing.T) {
		f, id := run(t, "192.0.2.116", nil)
		if left := leftOut(t, f, id); len(left) != 1 || !strings.HasPrefix(left["cron_job:acme-2"], noSite) {
			t.Errorf("the plan says these stay behind: %+v", left)
		}
		skipped, jobs := imported(t, f, id)
		if _, ok := skipped["cron_job:acme-1"]; ok || !slices.Equal(jobs, []string{"example: /usr/local/bin/php /home/acme/public_html/wp-cron.php"}) {
			t.Errorf("the sites' jobs = %q, left out %+v", jobs, skipped)
		}
		plans, _, err := hosting.Plan.List(ctx, f.Store, store.Query{Kind: hosting.Plan.Name(), Limit: store.MaxLimit})
		if err != nil {
			t.Fatal(err)
		}
		if len(plans) != 1 || !slices.Contains(plans[0].Spec.Features, capabilities.FeatureCron) {
			t.Errorf("the copied plans: %+v", plans)
		}
	})

	t.Run("a plan here without scheduled jobs", func(t *testing.T) {
		f, id := run(t, "192.0.2.117", func(f *flow) store.ID {
			cs := f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: hosting.Plan.Name(), Scope: store.ServerScope(),
				Spec: modulestest.JSON(t, hosting.PlanSpec{Name: "Basic", Code: "basic"})}}})
			return cs.Changes[0].ID
		})
		reason := capabilities.AccountPlan{Name: "Basic"}.NotInPlan(capabilities.FeatureCron).Message
		left := leftOut(t, f, id)
		if len(left) != 2 || left["cron_job:acme-1"] != reason || !strings.HasPrefix(left["cron_job:acme-2"], noSite) {
			t.Errorf("the plan says these stay behind: %+v", left)
		}
		skipped, jobs := imported(t, f, id)
		if skipped["cron_job:acme-1"] != reason || len(jobs) != 0 {
			t.Errorf("the sites' jobs = %q, left out %+v", jobs, skipped)
		}
	})
}
