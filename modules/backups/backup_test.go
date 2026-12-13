package backups

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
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

// What a resource's data would be holds nothing until something is there,
// as a mailbox's Sieve scripts before it has any: a backup goes on without
// it and works in full, and one with nothing there at all makes no backup.
func TestBackUpWhatIsThere(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	te.site(t, scope, "shop", map[string]string{"index.php": "v1"})
	te.site(t, scope, "blog", nil)
	if te.exists(siteDir(slug, "blog")) {
		t.Fatal("the blog has a directory")
	}
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})

	rec := te.run(t, pol)
	if rec.Outcome != OutcomeSucceeded || len(rec.Destinations) != 1 || len(rec.Destinations[0].Problems) != 0 {
		t.Fatalf("the backup = %+v", rec)
	}
	points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	if len(points) != 1 {
		t.Fatalf("restore points = %+v", points)
	}
	files, _, err := te.m.pointFiles(ctx, te.Services, points[0], siteDir(slug, "shop"), 100)
	if err != nil || len(files) != 1 || files[0].Name != "index.php" {
		t.Errorf("the shop's files = %+v, %v", files, err)
	}

	repo, err := te.m.repoOf(ctx, te.Services, dest.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Backup.Call(ctx, te.Agent, BackupInput{
		Repo: repo, Paths: []string{siteDir(slug, "blog")}, Tags: runTags(pol.ID, scope, ""), Host: "web1",
	}, agent.CallOptions{})
	if !ErrRestic.Is(err) {
		t.Errorf("a backup of nothing there = %v", err)
	}
}

// keptKeys is kept private, as the VPN keeps the server's private keys:
// no operation reaches it by path but the backups' own.
const keptKeys = system.ConfigDir + "/kept-keys"

func init() { agent.KeepPrivate(keptKeys) }

// Backups keep a secret the server made with the rest of its data, and a
// restore puts it back, although the agent's file operations can neither
// read nor replace it.
func TestBackUpAndRestorePrivateDirectories(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	files := te.Machine.Backend().Files
	key := keptKeys + "/wg0.key"
	if err := files.Mkdir(ctx, keptKeys, 0o750, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, key, []byte("the server's key\n"), 0o640, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	repo, err := te.m.repoOf(ctx, te.Services, dest.ID)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Backup.Call(ctx, te.Agent, BackupInput{Repo: repo, Paths: []string{keptKeys}, Tags: []string{"racksail"}, Host: "web1"}, agent.CallOptions{})
	if err != nil || res.Summary.SnapshotID == "" {
		t.Fatalf("backing the keys up = %+v, %v", res, err)
	}
	if err := files.WriteFile(ctx, key, []byte("lost\n"), 0o640, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	staging := StagingDir + "/kept-keys"
	if _, err := RestoreFiles.Call(ctx, te.Agent, RestoreInput{Repo: repo, Snapshot: res.Summary.SnapshotID, Include: []string{keptKeys}, Target: staging}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := PlaceFiles.Call(ctx, te.Agent, PlaceInput{From: staging + keptKeys, To: keptKeys, Replace: true}, agent.CallOptions{}); err != nil {
		t.Fatalf("putting the keys back: %v", err)
	}
	if got := te.read(t, key); got != "the server's key\n" {
		t.Errorf("the key is back as %q", got)
	}
	if _, err := agent.ReadFile.Call(ctx, te.Agent, agent.ReadFileInput{Path: key}, agent.CallOptions{}); !errors.Is(err, agent.ErrInvalidInput) {
		t.Errorf("reading the key with the file operations: %v", err)
	}
}
