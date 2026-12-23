package backups

import (
	"errors"
	"log/slog"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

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

	repo, err := te.m.repoOf(ctx, te.Services, dest.ID, nil)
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

// deepKeys is kept private too, in a folder that isn't.
const deepKeys = system.ConfigDir + "/deep/keys"

func init() {
	agent.KeepPrivate(keptKeys)
	agent.KeepPrivate(deepKeys)
}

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
	for i, p := range []string{keptKeys, key} {
		if err := te.Machine.SetModTime(p, time.Date(2019, time.March, 1+i, 12, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	was := te.looks(t, keptKeys)
	repo, err := te.m.repoOf(ctx, te.Services, dest.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Backup.Call(ctx, te.Agent, BackupInput{Repo: repo, Paths: []string{keptKeys}, Tags: []string{"racksail"}, Host: "web1"}, agent.CallOptions{})
	if err != nil || res.Summary.SnapshotID == "" {
		t.Fatalf("backing the keys up = %+v, %v", res, err)
	}
	if err := files.WriteFile(ctx, key, []byte("lost\n"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.Chmod(ctx, keptKeys, 0o755); err != nil {
		t.Fatal(err)
	}
	staging := StagingDir + "/kept-keys"
	if _, err := RestoreFiles.Call(ctx, te.Agent, RestoreInput{Repo: repo, Snapshot: res.Summary.SnapshotID, Include: []string{keptKeys}, Target: staging, PutBack: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := PlaceFiles.Call(ctx, te.Agent, PlaceInput{From: staging + keptKeys, To: keptKeys, Replace: true}, agent.CallOptions{}); err != nil {
		t.Fatalf("putting the keys back: %v", err)
	}
	if got := te.read(t, key); got != "the server's key\n" {
		t.Errorf("the key is back as %q", got)
	}
	same(t, "after putting the keys back", te.looks(t, keptKeys), was)
	if _, err := agent.ReadFile.Call(ctx, te.Agent, agent.ReadFileInput{Path: key}, agent.CallOptions{}); !errors.Is(err, agent.ErrInvalidInput) {
		t.Errorf("reading the key with the file operations: %v", err)
	}
}

// The folders that hold private ones stay root's, whatever the staging holds
// of them, which is within the reach of the panel's file operations: whoever
// they were given to could put keys of their own in the server's place.
func TestFoldersAbovePrivateOnesStayRoots(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	files := te.Machine.Backend().Files
	holder := path.Dir(deepKeys)
	conf := holder + "/kept.conf"
	for _, p := range []string{holder, deepKeys} {
		if err := files.Mkdir(ctx, p, 0o700, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{conf, deepKeys + "/wg0.key"} {
		if err := files.WriteFile(ctx, p, []byte("the server's\n"), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := te.m.repoOf(ctx, te.Services, dest.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Backup.Call(ctx, te.Agent, BackupInput{Repo: repo, Paths: []string{holder}, Tags: []string{"racksail"}, Host: "web1"}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for when, lose := range map[string]func() error{
		"in place":   func() error { return files.Remove(ctx, conf) },
		"lost":       func() error { return files.RemoveAll(ctx, holder) },
		"on the way": func() error { return files.RemoveAll(ctx, holder) },
	} {
		staging := StagingDir + "/restore-" + strings.ReplaceAll(when, " ", "-")
		if _, err := RestoreFiles.Call(ctx, te.Agent, RestoreInput{Repo: repo, Snapshot: res.Summary.SnapshotID, Include: []string{holder}, Target: staging, PutBack: true}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := agent.EnsureDir.Call(ctx, te.Agent, agent.EnsureDirInput{Path: staging + holder, Mode: 0o777, Owner: system.Owner{User: "racksail", Group: "racksail"}}, agent.CallOptions{}); err != nil {
			t.Fatalf("changing the staging with the file operations: %v", err)
		}
		if err := lose(); err != nil {
			t.Fatal(err)
		}
		place := holder
		if when == "on the way" {
			place = conf
		}
		if _, err := PlaceFiles.Call(ctx, te.Agent, PlaceInput{From: staging + place, To: place, Replace: true}, agent.CallOptions{}); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if info, err := files.Stat(ctx, holder); err != nil || info.UID != 0 || info.GID != 0 || info.Mode.Perm()&0o022 != 0 {
			t.Errorf("%s, %s is %+v, %v", when, holder, info, err)
		}
		if got := te.read(t, conf); got != "the server's\n" {
			t.Errorf("%s, the settings are back as %q", when, got)
		}
	}
}

// The staging a restore brings data back into is within the reach of the
// panel's file operations, so a private directory goes back only from
// what the restore kept aside of it, where they don't reach: a key the
// panel stages, or the backup's key the panel changed in the staging, is
// never put in its place, nor given another owner or mode, while the rest
// of what a restore puts back still comes from the staging.
func TestOnlyTheBackupGoesBackInAPrivateDirectory(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	files := te.Machine.Backend().Files
	key := keptKeys + "/wg0.key"
	conf := system.ConfigDir + "/kept.conf"
	if err := files.Mkdir(ctx, keptKeys, 0o750, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, key, []byte("the server's key\n"), 0o640, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, conf, []byte("the server's settings\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	then := time.Date(2019, time.March, 1, 12, 0, 0, 0, time.UTC)
	if err := te.Machine.SetModTime(key, then); err != nil {
		t.Fatal(err)
	}
	repo, err := te.m.repoOf(ctx, te.Services, dest.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Backup.Call(ctx, te.Agent, BackupInput{Repo: repo, Paths: []string{keptKeys, conf}, Tags: []string{"racksail"}, Host: "web1"}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	stage := func(p, content string, mode agent.Mode, owner system.Owner) {
		t.Helper()
		if _, err := agent.EnsureDir.Call(ctx, te.Agent, agent.EnsureDirInput{Path: path.Dir(p), Mode: 0o755, Parents: true}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := agent.WriteFile.Call(ctx, te.Agent, agent.WriteFileInput{Path: p, Content: []byte(content), Mode: mode, Owner: owner}, agent.CallOptions{}); err != nil {
			t.Fatalf("staging %s with the file operations: %v", p, err)
		}
	}
	place := func(staging, to string) error {
		t.Helper()
		_, err := PlaceFiles.Call(ctx, te.Agent, PlaceInput{From: staging + to, To: to, Replace: true}, agent.CallOptions{})
		return err
	}
	keyIsTheServers := func(when string) {
		t.Helper()
		if got := te.read(t, key); got != "the server's key\n" {
			t.Fatalf("%s, the key is %q", when, got)
		}
		info, err := files.Stat(ctx, key)
		if err != nil || info.Perm() != 0o640 || info.Owner != "root" && info.Owner != "" || !info.ModTime.Equal(then) {
			t.Fatalf("%s, the key is %+v, %v", when, info, err)
		}
	}
	racksail := system.Owner{User: "racksail", Group: "racksail"}

	// Without a restore, what the panel stages goes nowhere.
	forged := StagingDir + "/restore-forged"
	stage(forged+key, "the panel's key\n", 0o644, racksail)
	if err := place(forged, key); !errors.Is(err, agent.ErrInvalidInput) {
		t.Errorf("putting a staged key in place: %v", err)
	}
	if err := place(forged, keptKeys); !errors.Is(err, agent.ErrInvalidInput) {
		t.Errorf("putting a staged directory in place: %v", err)
	}
	keyIsTheServers("after a staged key")

	// The panel may change the staging under a real restore: the backup's
	// key goes back as the backup holds it, and nothing else the staging
	// holds in the directory goes with it.
	if err := files.WriteFile(ctx, key, []byte("lost\n"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	staging := StagingDir + "/restore-1"
	if _, err := RestoreFiles.Call(ctx, te.Agent, RestoreInput{Repo: repo, Snapshot: res.Summary.SnapshotID, Include: []string{system.ConfigDir}, Target: staging, PutBack: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	stage(staging+key, "the panel's key\n", 0o644, racksail)
	stage(staging+keptKeys+"/wg1.key", "another of the panel's\n", 0o644, racksail)
	stage(staging+conf, "the panel's settings\n", 0o644, system.Owner{})
	if err := place(staging, system.ConfigDir); err != nil {
		t.Fatalf("putting the settings back: %v", err)
	}
	keyIsTheServers("after a restore of what holds it")
	if _, err := files.Stat(ctx, keptKeys+"/wg1.key"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a key the panel staged went back with the restore: %v", err)
	}
	// What isn't private comes from the staging, as the panel could
	// write it anyway.
	if got := te.read(t, conf); got != "the panel's settings\n" {
		t.Errorf("the settings went back as %q", got)
	}
	if err := files.WriteFile(ctx, key, []byte("lost\n"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := place(staging, key); err != nil {
		t.Fatalf("putting the key back: %v", err)
	}
	keyIsTheServers("after a restore of the key")

	// Nor may it go back elsewhere's or with another owner.
	for name, in := range map[string]PlaceInput{
		"from another path":    {From: staging + "/srv/racksail/wg0.key", To: key, Replace: true},
		"from a snapshot":      {From: "/srv/racksail/.snapshots/racksail/bkreq_1/keys/wg0.key", To: key, Replace: true},
		"owned by the panel":   {From: staging + key, To: key, Replace: true, Owner: racksail},
		"holder, by the panel": {From: staging + system.ConfigDir, To: system.ConfigDir, Replace: true, Owner: racksail},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("putting the key back %s was accepted", name)
		}
	}

	// Once the restore is over, what it kept aside goes, and nothing more
	// is put back from it.
	if _, err := ForgetRestored.Call(ctx, te.Agent, RestoredInput{Target: staging}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Stat(ctx, keptAside(staging)); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("what the restore kept aside is still there: %v", err)
	}
	if err := place(staging, key); !errors.Is(err, agent.ErrInvalidInput) {
		t.Errorf("putting the key back after the restore: %v", err)
	}
}

// A restore's job puts a private directory back as the backup holds it,
// and leaves nothing of it aside once it is over.
func TestRestoringPutsPrivateDirectoriesBack(t *testing.T) {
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
	repo, err := te.m.repoOf(ctx, te.Services, dest.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Backup.Call(ctx, te.Agent, BackupInput{Repo: repo, Paths: []string{keptKeys}, Tags: []string{"racksail"}, Host: "web1"}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, key, []byte("lost\n"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	obj := &store.Object[RestoreSpec, RestoreStatus]{Meta: store.Meta{ID: store.NewID(Restore.Info().Prefix), Scope: store.ServerScope()},
		Spec: RestoreSpec{Replace: true, NoSnapshot: true}}
	point := Point{ID: "backup:" + string(dest.ID) + ":" + res.Summary.SnapshotID, Source: SourceBackup, Scope: store.ServerScope(), Snapshot: res.Summary.SnapshotID}
	w := &serverRestore{pieces: []piece{{keptKeys, keptKeys}}, places: []placement{{DataPlace{From: keptKeys, To: keptKeys}, keptKeys}}}
	out, err := te.m.restoreOn(ctx, te.Services, te.Agent, "", obj, restoreFacts{}, restoreFrom{point: point, repo: repo}, w, quietReporter{}, 0, 1)
	if err != nil {
		t.Fatalf("the restore: %v", err)
	}
	if got := te.read(t, key); got != "the server's key\n" || out.Files != 1 {
		t.Errorf("the key is back as %q, with %d files restored", got, out.Files)
	}
	if info, err := files.Stat(ctx, key); err != nil || info.Perm() != 0o640 {
		t.Errorf("the key is back as %+v, %v", info, err)
	}
	if left, err := files.ReadDir(ctx, restoredDir); err == nil && len(left) != 0 {
		t.Errorf("the restore left %v aside", left)
	}
}

// quietReporter takes a job's progress and logs and keeps nothing.
type quietReporter struct{}

func (quietReporter) Progress(int64, int64, string)  {}
func (quietReporter) Log(slog.Level, string, ...any) {}
