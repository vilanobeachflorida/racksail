package web

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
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
