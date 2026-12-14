package web

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
)

// A command loses the redirections it ends with that throw its output away
// or send one stream along with the other, which only a shell acts on, and
// nothing else.
func TestWithoutDiscards(t *testing.T) {
	for in, want := range map[string]string{
		"/usr/bin/php /srv/cron.php >/dev/null 2>&1":           "/usr/bin/php /srv/cron.php",
		"/usr/bin/php /srv/cron.php > /dev/null 2>&1":          "/usr/bin/php /srv/cron.php",
		"wget -q -O- https://example.com/cron 2>&1 >/dev/null": "wget -q -O- https://example.com/cron",
		"php cron.php &>/dev/null":                             "php cron.php",
		"php cron.php >>/dev/null 2>>/dev/null":                "php cron.php",
		"php cron.php 1>/dev/null 2>/dev/null ":                "php cron.php",
		"php cron.php>/dev/null":                               "php cron.php",
		"php cron.php >& /dev/null":                            "php cron.php",
		// A number written up against the command is part of its last
		// word, not a stream's.
		"php cron2>/dev/null": "php cron2",
		"php cron2>&1":        "php cron2>&1",
		// Other redirections, and what isn't at the end, stay.
		"php cron.php >> /home/acme/cron.log 2>&1": "php cron.php >> /home/acme/cron.log",
		"php cron.php >/dev/null | logger":         "php cron.php >/dev/null | logger",
		"echo '>/dev/null'":                        "echo '>/dev/null'",
		">/dev/null":                               ">/dev/null",
	} {
		if got := withoutDiscards(in); got != want {
			t.Errorf("withoutDiscards(%q) = %q, want %q", in, got, want)
		}
	}
}

// Scheduled jobs come over with their sites: without the redirections that
// threw their output away, which a job here sends to the journal, and with
// their item's key when they stay behind, for a command that still needs a
// shell, a site that doesn't come over or none at all. A migration's plan
// learns the same of them before the import.
func TestImportedJobs(t *testing.T) {
	e := newTestEnv(t)
	site := func(key, domain string) capabilities.ArchiveItem {
		return capabilities.ArchiveItem{Type: capabilities.ItemSite, Key: key, Title: domain, Site: &capabilities.SiteItem{Domain: domain, Runtime: "static"}}
	}
	job := func(key, site, command string) capabilities.ArchiveItem {
		return capabilities.ArchiveItem{Type: capabilities.ItemCronJob, Key: key, Title: command,
			CronJob: &capabilities.CronJobItem{Schedule: "*/15 * * * *", Command: command, Site: site}}
	}
	items := []capabilities.ArchiveItem{
		site("site:shop.example.com", "shop.example.com"),
		job("cron_job:acme-1", "site:shop.example.com", "/usr/local/bin/php /home/acme/public_html/wp-cron.php >/dev/null 2>&1"),
		job("cron_job:acme-2", "site:shop.example.com", "/usr/local/bin/php /home/acme/report.php | mail -s Report jo@example.com"),
		job("cron_job:acme-3", "site:blog.example.com", "/usr/local/bin/php /home/acme/blog/cron.php"),
		job("cron_job:acme-4", "", "/home/acme/bin/backup.sh"),
	}
	plan, err := accountArchive{m: e.mod}.Import(context.Background(), e.Store, capabilities.ArchiveImport{
		Scope: e.scope, Source: capabilities.ArchiveSource{Product: "cwp"}, Items: items,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 {
		t.Fatalf("the import's changes = %+v, skipped %+v", plan.Changes, plan.Skipped)
	}
	var spec SiteSpec
	if err := json.Unmarshal(plan.Changes[0].Spec, &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Schedules) != 1 || spec.Schedules[0].Command != "/usr/local/bin/php /home/acme/public_html/wp-cron.php" || spec.Schedules[0].When != "*/15 * * * *" {
		t.Errorf("the site's jobs = %+v", spec.Schedules)
	}
	want := []capabilities.SkippedItem{
		{Key: "cron_job:acme-2", Reason: errJobShell.Error()},
		{Key: "cron_job:acme-3", Reason: errJobSiteLeft.Error()},
		{Key: "cron_job:acme-4", Reason: errJobWithoutSite.Error()},
	}
	byKey := func(a, b capabilities.SkippedItem) int { return cmp.Compare(a.Key, b.Key) }
	got := slices.SortedFunc(slices.Values(plan.Skipped), byKey)
	if !slices.Equal(got, want) {
		t.Errorf("left out = %+v, want %+v", got, want)
	}
	if checked := slices.SortedFunc(slices.Values(accountArchive{m: e.mod}.CheckItems(items)), byKey); !slices.Equal(checked, want) {
		t.Errorf("the check says %+v, the import %+v", checked, want)
	}
}

// The account's plan holds cron jobs back as it would a site's scheduled
// jobs: on a plan without them, or one that keeps what the account runs
// apart from the server, the jobs stay behind with the plan's reason and
// the site comes over without them, so the import goes through. The
// checks a migration's plan makes say the same before the import.
func TestImportedJobsFollowTheAccountsPlan(t *testing.T) {
	plans := capabilitiestest.NewPlans()
	e := newTestEnvWith(t, testEnvOptions{Plans: plans})
	arch := accountArchive{m: e.mod}
	items := []capabilities.ArchiveItem{
		{Type: capabilities.ItemSite, Key: "site:shop.example.com", Title: "shop.example.com", Site: &capabilities.SiteItem{Domain: "shop.example.com", Runtime: "static"}},
		{Type: capabilities.ItemCronJob, Key: "cron_job:acme-1", Title: "wp-cron", CronJob: &capabilities.CronJobItem{
			Schedule: "*/15 * * * *", Command: "/usr/local/bin/php /home/acme/public_html/wp-cron.php >/dev/null 2>&1", Site: "site:shop.example.com"}},
		{Type: capabilities.ItemCronJob, Key: "cron_job:acme-2", Title: "report", CronJob: &capabilities.CronJobItem{
			Schedule: "@daily", Command: "/usr/local/bin/php report.php | mail jo@example.com", Site: "site:shop.example.com"}},
	}
	shell := capabilities.SkippedItem{Key: "cron_job:acme-2", Reason: errJobShell.Error()}
	if got := arch.PlanFeatures(items); !slices.Equal(got, []string{capabilities.FeatureCron}) {
		t.Errorf("the jobs need %q of a plan", got)
	}
	if got := arch.PlanFeatures(items[2:]); got != nil {
		t.Errorf("a job that stays behind anyway needs %q of a plan", got)
	}

	imported := func(plan capabilities.AccountPlan) (SiteSpec, []capabilities.SkippedItem) {
		t.Helper()
		plans.Put(e.scope.ID, plan)
		out, err := arch.Import(context.Background(), e.Store, capabilities.ArchiveImport{
			Scope: e.scope, Source: capabilities.ArchiveSource{Product: "cwp"}, Items: items,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Changes) != 1 {
			t.Fatalf("the import's changes = %+v", out.Changes)
		}
		var spec SiteSpec
		if err := json.Unmarshal(out.Changes[0].Spec, &spec); err != nil {
			t.Fatal(err)
		}
		// What the import makes goes through the plan's checks.
		if got := planRefusals(t, e, out.Changes[0]); got != nil {
			t.Errorf("on %s the plan refuses the site: %v", plan.Name, got)
		}
		return spec, out.Skipped
	}
	byKey := func(a, b capabilities.SkippedItem) int { return cmp.Compare(a.Key, b.Key) }

	cron := capabilities.AccountPlan{ID: "plan_pro", Name: "Pro", Isolation: capabilities.IsolationSandbox, Features: []string{capabilities.FeatureCron}}
	spec, skipped := imported(cron)
	if len(spec.Schedules) != 1 || !slices.Equal(skipped, []capabilities.SkippedItem{shell}) {
		t.Errorf("on a plan with scheduled jobs: jobs %+v, left out %+v", spec.Schedules, skipped)
	}
	if got := arch.CheckPlanItems(cron, items); got != nil {
		t.Errorf("a plan with scheduled jobs holds back %+v", got)
	}

	for _, plan := range []capabilities.AccountPlan{
		{ID: "plan_basic", Name: "Basic", Isolation: capabilities.IsolationSandbox},
		{ID: "plan_kept", Name: "Kept apart", Isolation: capabilities.IsolationContainer, Features: []string{capabilities.FeatureCron}},
	} {
		reason := jobsOutsidePlan(plan)
		if reason == "" {
			t.Fatalf("%s holds no jobs back", plan.Name)
		}
		spec, skipped := imported(plan)
		want := []capabilities.SkippedItem{{Key: "cron_job:acme-1", Reason: reason}, shell}
		if got := slices.SortedFunc(slices.Values(skipped), byKey); len(spec.Schedules) != 0 || !slices.Equal(got, want) {
			t.Errorf("on %s: jobs %+v, left out %+v, want %+v", plan.Name, spec.Schedules, got, want)
		}
		if got := arch.CheckPlanItems(plan, items); !slices.Equal(got, want[:1]) {
			t.Errorf("on %s the check says %+v, the import %+v", plan.Name, got, want[:1])
		}
	}
	if reason := jobsOutsidePlan(capabilities.AccountPlan{Name: "Basic"}); !strings.Contains(reason, "scheduled jobs") {
		t.Errorf("a plan without scheduled jobs says %q", reason)
	}
}
