package backups

import (
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A policy backs every account up to its destination: each account's
// sites' files, without their caches, and its databases' dumps, as one
// backup an account, each a restore point of its own. Files come back
// from it into their place, or into another directory, and a database's
// dump is loaded back into it.
func TestBackUpAndRestore(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	site := te.site(t, scope, "shop", map[string]string{"index.php": "v1", "cache/page": "stale", "wp-config.php": "secret v1"})
	db := te.database(t, scope, "shopdb")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})

	rec := te.run(t, pol)
	if rec.Outcome != OutcomeSucceeded || len(rec.Destinations) != 1 || rec.Destinations[0].Snapshots != 1 {
		t.Fatalf("the backup = %+v", rec)
	}
	points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	if len(points) != 1 {
		t.Fatalf("restore points = %+v", points)
	}
	p := points[0]
	if _, ok := p.Holds(site); !ok {
		t.Errorf("the point doesn't hold the site: %+v", p.Resources)
	}
	held, ok := p.Holds(db)
	if !ok || held.Dumps == "" {
		t.Errorf("the point doesn't hold the database's dump: %+v", p.Resources)
	}
	if !p.Manifest {
		t.Error("an account's backup keeps its resources' settings")
	}

	// The files the backup holds, as they were, without the cache.
	files, _, err := te.m.pointFiles(ctx, te.Services, p, siteDir(slug, "shop"), 100)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	slices.Sort(names)
	if strings.Join(names, ",") != "index.php,wp-config.php" {
		t.Errorf("the backup holds %v", names)
	}

	// A file changes and another goes; restoring the folder with replace
	// puts both back as they were.
	te.write(t, siteDir(slug, "shop"), map[string]string{"index.php": "v2"})
	if err := te.Machine.Backend().Files.Remove(ctx, siteDir(slug, "shop")+"/wp-config.php"); err != nil {
		t.Fatal(err)
	}
	r := te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: []string{siteDir(slug, "shop")}, Replace: true}, owner(scope))
	if r.Status.State != StateDone {
		t.Fatalf("the restore = %+v", r.Status)
	}
	if got := te.read(t, siteDir(slug, "shop")+"/index.php"); got != "v1" {
		t.Errorf("index.php = %q", got)
	}
	if got := te.read(t, siteDir(slug, "shop")+"/wp-config.php"); got != "secret v1" {
		t.Errorf("wp-config.php = %q", got)
	}
	if r.Status.Snapshot == "" {
		t.Error("what the restore replaced was snapshotted first")
	}

	// Into another directory of the account, keeping the paths below it.
	other := accountHome(slug) + "/restored"
	r = te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: []string{siteDir(slug, "shop") + "/index.php"}, To: other}, owner(scope))
	if r.Status.State != StateDone {
		t.Fatalf("the restore elsewhere = %+v", r.Status)
	}
	if got := te.read(t, other+"/sites/shop/index.php"); got != "v1" {
		t.Errorf("the copy = %q", got)
	}

	// The database's dump is loaded back.
	r = te.restore(t, scope, RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: db}}}, owner(scope))
	if r.Status.State != StateDone {
		t.Fatalf("the database's restore = %+v", r.Status)
	}
	if got := te.read(t, loadedFrom(slug, "shopdb")); got == "" {
		t.Error("the database's dump wasn't loaded")
	}

	statusOf(t, te, Policy, pol.ID, "the policy's last backup in its status", func(st PolicyStatus) bool {
		return st.Last != nil && st.Last.Outcome == OutcomeSucceeded && !st.LastSuccess.IsZero() && st.Job == ""
	})
	statusOf(t, te, Destination, dest.ID, "the destination's last backup in its status", func(st DestinationStatus) bool {
		return !st.LastBackup.IsZero()
	})
}
