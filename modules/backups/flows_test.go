package backups

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// actionJob runs an action that starts a job of the module's and waits
// for that job.
func (te *testEnv) actionJob(t *testing.T, kind, action string, id store.ID) store.ID {
	t.Helper()
	job := te.actionStarts(t, kind, action, id)
	if j := te.wait(t, job); j.Error != nil {
		t.Fatalf("%s's job failed: %s", action, j.Error.Message)
	}
	return job
}

// actionStarts runs an action that starts a job of the module's.
func (te *testEnv) actionStarts(t *testing.T, kind, action string, id store.ID) store.ID {
	t.Helper()
	cs, err := te.Submit(t, changeset.Request{Title: action, Changes: []changeset.Change{{Op: changeset.OpAction, Action: action, Kind: kind, ID: id}}})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("%s = %+v, %v", action, cs, err)
	}
	var out RunOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Job == "" {
		t.Fatalf("%s answered %s, %v", action, cs.Changes[0].Output, err)
	}
	return out.Job
}

// A snapshot schedule takes read-only snapshots of an account's data,
// lists them as restore points, keeps as many as it says, and a file comes
// back from one; deleting the schedule deletes its snapshots.
func TestSnapshotSchedule(t *testing.T) {
	te := newEnv(t)
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	id := store.NewID(Schedule.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot hourly", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Schedule.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ScheduleSpec{Name: "hourly", Target: Target{Accounts: []store.ID{scope.ID}}, Keep: Retention{Last: 2}}),
	}}})
	for range 3 {
		te.actionJob(t, Schedule.Name(), "snapshot", id)
		te.advance(time.Hour)
	}
	points := te.points(t, PointFilter{Source: SourceSnapshot, Origin: id})
	if len(points) != 2 {
		t.Fatalf("the schedule keeps %d snapshots: %+v", len(points), points)
	}
	statusOf(t, te, Schedule, id, "the schedule's snapshots in its status", func(st ScheduleStatus) bool {
		return st.Snapshots == 2 && !st.Last.IsZero() && st.Next.After(st.Last)
	})
	p := points[0]
	if p.Scope != scope || len(p.Mounts) == 0 {
		t.Fatalf("the snapshot = %+v", p)
	}
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "broken"})
	r := te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: []string{siteDir(slug, "blog") + "/index.html"}, Replace: true}, owner(scope))
	if r.Status.State != StateDone || te.read(t, siteDir(slug, "blog")+"/index.html") != "v1" {
		t.Fatalf("the restore = %+v, index.html = %q", r.Status, te.read(t, siteDir(slug, "blog")+"/index.html"))
	}
	mounts := p.Mounts
	te.MustApply(t, changeset.Request{Title: "Delete hourly", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Schedule.Name(), ID: id}}})
	for _, mt := range mounts {
		if te.exists(mt.Path) {
			t.Errorf("the snapshot %s stayed after its schedule went", mt.Path)
		}
	}
	if left := te.points(t, PointFilter{Source: SourceSnapshot, Origin: id}); len(left) != 0 {
		t.Errorf("restore points of a deleted schedule: %+v", left)
	}
}

// Another module asks for a snapshot before something risky: the steps it
// is given dump and snapshot the resource's data once, however often they
// run, the snapshot is a restore point of the resource, and restoring it is
// a change the module makes as asked.
func TestSnapshotRequests(t *testing.T) {
	te := newEnv(t)
	scope, slug := te.account(t)
	site := te.site(t, scope, "shop", map[string]string{"index.php": "v1"})
	res, err := te.Store.Get(ctx, site)
	if err != nil {
		t.Fatal(err)
	}
	snaps, err := capabilities.Snapshots.Get(te.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	req := capabilities.SnapshotRequest{Resource: res, Reason: "Before updating to 2.0"}
	steps, err := snaps.Before(ctx, te.Store, req)
	if err != nil || len(steps) == 0 {
		t.Fatalf("steps = %v, %v", steps, err)
	}
	again, _ := snaps.Before(ctx, te.Store, req)
	same := func(a, b agent.Step) bool {
		x, _ := json.Marshal(a.Input)
		y, _ := json.Marshal(b.Input)
		return a.Op == b.Op && string(x) == string(y)
	}
	if !slices.EqualFunc(steps, again, same) {
		t.Error("asking twice for one snapshot planned two")
	}
	for range 2 {
		if _, err := agent.Execute(ctx, te.Agent, steps, agent.CallOptions{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	list, err := snaps.Snapshots(ctx, te.Store, site)
	if err != nil || len(list) != 1 || list[0].Reason != "Before updating to 2.0" || list[0].Expires.IsZero() {
		t.Fatalf("snapshots = %+v, %v", list, err)
	}
	te.write(t, siteDir(slug, "shop"), map[string]string{"index.php": "v2 broke it"})
	changes, err := snaps.Restore(ctx, te.Store, list[0].ID)
	if err != nil || len(changes) != 1 || changes[0].Kind != Restore.Name() || changes[0].Scope != scope {
		t.Fatalf("the restore's changes = %+v, %v", changes, err)
	}
	te.MustApply(t, changeset.Request{Title: "Undo the update", Changes: changes})
	r, err := Restore.Get(ctx, te.Store, changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	te.wait(t, r.Status.Job)
	if got := te.read(t, siteDir(slug, "shop")+"/index.php"); got != "v1" {
		t.Errorf("index.php = %q", got)
	}
}

// Replacing the backup key moves every destination's repository to the new
// key: backups go on, the new key opens them, and the old one doesn't.
func TestKeyRotation(t *testing.T) {
	te := newEnv(t)
	old := te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the first backup = %+v", rec)
	}
	newKey := te.key(t)
	if newKey == old {
		t.Fatal("the ceremony made the same key twice")
	}
	eventually(t, "the destination's move to the new key", func() bool {
		d, err := Destination.Get(ctx, te.Store, dest.ID)
		return err == nil && d.Status.Key == keyFingerprint(newKey)
	})
	eventually(t, "the key's count of the destinations moved", func() bool {
		st, err := te.m.keyState(ctx, te.Services)
		return err == nil && !st.Replacing && slices.Contains(st.Destinations, dest.ID)
	})
	st, err := te.m.keyState(ctx, te.Services)
	if err != nil || st.Fingerprint != keyFingerprint(newKey) || st.Replacing || !slices.Contains(st.Destinations, dest.ID) {
		t.Errorf("the key's state = %+v, %v", st, err)
	}
	repo, err := te.m.repoOf(ctx, te.Services, dest.ID, nil)
	if err != nil || repo.Password != newKey {
		t.Fatalf("the destination is reached with the old key: %v", err)
	}
	if _, err := ListSnapshots.Call(ctx, te.Agent, SnapshotsInput{Repo: repo}, agent.CallOptions{}); err != nil {
		t.Errorf("the new key doesn't open the repository: %v", err)
	}
	repo.Password = old
	if _, err := ListSnapshots.Call(ctx, te.Agent, SnapshotsInput{Repo: repo}, agent.CallOptions{}); !ErrWrongKey.Is(err) {
		t.Errorf("the old key still opens the repository: %v", err)
	}
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Errorf("a backup with the new key = %+v", rec)
	}
	// The key can't be written by hand, only by the ceremony.
	keys, _, _ := Key.List(ctx, te.Store, store.Query{Limit: 1})
	spec := keys[0].Spec
	spec.Fingerprint = "0000-0000"
	_, err = te.Pipeline.Submit(store.WithOutsideChanges(ctx), changeset.Request{Actor: te.Admin, Title: "Edit the key", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Key.Name(), ID: keys[0].ID, Spec: modulestest.JSON(t, spec),
	}}})
	if err == nil {
		t.Error("a key written by hand was kept")
	}
}

// A key that counted the destinations before one's move to it was saved
// counts it once the destination is reconciled again, which the key asks
// for, rather than at the next resync.
func TestKeyCountsAMoveItMissed(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	te.key(t)
	counted := func() bool {
		st, err := te.m.keyState(ctx, te.Services)
		return err == nil && !st.Replacing && slices.Contains(st.Destinations, dest.ID)
	}
	eventually(t, "the destination's move to the new key", counted)
	keys, _, err := Key.List(ctx, te.Store, store.Query{Limit: 1})
	if err != nil || len(keys) == 0 {
		t.Fatalf("keys = %v, %v", keys, err)
	}
	// What the key keeps when it looks while the destination's status
	// still says the key before.
	missed := keys[0].Status
	missed.Destinations, missed.Pending = nil, []store.ID{dest.ID}
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.UpdateStatus(ctx, keys[0].ID, modulestest.JSON(t, missed))
	}); err != nil {
		t.Fatal(err)
	}
	if err := te.Runner.Reconcile(ctx, dest.ID, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the key's count of the destination", counted)
}

// onKey waits until a destination's repository opens with a key.
func (te *testEnv) onKey(t *testing.T, id store.ID, key, what string) {
	t.Helper()
	eventually(t, what, func() bool {
		d, err := Destination.Get(ctx, te.Store, id)
		return err == nil && d.Status.Key == keyFingerprint(key)
	})
}

// opens reports whether a key opens a destination's repository.
func (te *testEnv) opens(t *testing.T, id store.ID, key string) bool {
	t.Helper()
	repo, err := te.m.repoOf(ctx, te.Services, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	repo.Password = key
	_, err = ListSnapshots.Call(ctx, te.Agent, SnapshotsInput{Repo: repo}, agent.CallOptions{})
	if err != nil && !ErrWrongKey.Is(err) {
		t.Fatal(err)
	}
	return err == nil
}

// A destination that was away through two ceremonies opens with neither
// key they left: once it is back it moves from the key it still opens
// with, which the panel kept, and meanwhile the key's state says which
// key that is, so its saved copy is kept too.
func TestDestinationAwayThroughTwoKeyCeremonies(t *testing.T) {
	te := newEnv(t)
	first := te.key(t)
	offsite := te.destination(t, "offsite")
	usb := te.destination(t, "usb")
	// The disk is away: the repository isn't there, nor can one be made
	// in its place.
	files := te.Machine.Backend().Files
	repo, away := localRepository("usb"), localRepository("usb")+"-unplugged"
	te.idleQueue(t)
	if err := files.Rename(ctx, repo, away); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, repo, []byte("not a disk"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	second := te.key(t)
	te.onKey(t, offsite.ID, second, "offsite's move to the second key")
	third := te.key(t)
	te.onKey(t, offsite.ID, third, "offsite's move to the third key")
	eventually(t, "the key's count of the destination away", func() bool {
		st, err := te.m.keyState(ctx, te.Services)
		return err == nil && slices.Contains(st.Pending, usb.ID) && slices.Contains(st.Destinations, offsite.ID)
	})
	st, err := te.m.keyState(ctx, te.Services)
	if err != nil || !st.Replacing || st.PendingKeys[usb.ID] != keyFingerprint(first) || len(st.PendingKeys) != 1 {
		t.Fatalf("the key's state while usb is away = %+v, %v", st, err)
	}
	te.idleQueue(t)
	if err := files.Remove(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if err := files.Rename(ctx, away, repo); err != nil {
		t.Fatal(err)
	}
	if err := te.Runner.Reconcile(ctx, usb.ID, nil); err != nil {
		t.Fatalf("usb's move once it is back: %v", err)
	}
	te.onKey(t, usb.ID, third, "usb's move to the third key")
	if !te.opens(t, usb.ID, third) {
		t.Error("the third key doesn't open usb")
	}
	for _, old := range []string{first, second} {
		if te.opens(t, usb.ID, old) {
			t.Errorf("the key %s still opens usb", keyFingerprint(old))
		}
	}
	eventually(t, "the key's count of every destination", func() bool {
		st, err := te.m.keyState(ctx, te.Services)
		return err == nil && !st.Replacing && len(st.PendingKeys) == 0 && slices.Contains(st.Destinations, usb.ID)
	})
}

// Undoing a ceremony keeps the key it made, which the destinations that
// moved to it open with until they move back to the key before.
func TestUndoingAKeyCeremonyKeepsItsKey(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	second := te.key(t)
	third, cs := te.keyChange(t)
	te.onKey(t, dest.ID, third, "the destination's move to the third key")
	undo, err := te.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: te.Admin, ChangeSet: cs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := te.Queue.Wait(ctx, undo.Job); err != nil {
		t.Fatal(err)
	}
	te.Settle(t)
	key, err := currentKey(ctx, te.Store, te.Services.Secrets)
	if err != nil || key.Key != second || !slices.Contains(key.Retired, third) {
		t.Fatalf("the key once the ceremony is undone is %s, with %d replaced keys: %v", key.Fingerprint, len(key.Retired), err)
	}
	te.onKey(t, dest.ID, second, "the destination's move back to the second key")
	if !te.opens(t, dest.ID, second) || te.opens(t, dest.ID, third) {
		t.Error("the destination doesn't open with the second key alone")
	}
}

// The secrets a backup kept under a key two ceremonies ago still open:
// restoring the account from it hands them to the module that makes its
// resources again.
func TestSecretsOfABackupTwoKeysAgo(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	site := te.site(t, scope, "shop", map[string]string{"index.php": "v1"})
	te.archive.Exported(site, capabilities.ArchiveExport{
		Items: []capabilities.ArchiveItem{{
			Type: capabilities.ItemSite, Key: "site:shop.example.com", Title: "shop", Resource: site,
			Site: &capabilities.SiteItem{Domain: "shop.example.com", Runtime: "static"},
		}},
		Secrets: []capabilities.ArchiveSecret{{Item: "site:shop.example.com", Name: "spec.password", Value: "correct horse"}},
	})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	te.key(t)
	last := te.key(t)
	te.onKey(t, dest.ID, last, "the destination's move to the last key")
	points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	if len(points) != 1 || !points[0].Manifest {
		t.Fatalf("points = %+v", points)
	}
	te.MustApply(t, changeset.Request{Title: "Delete shop", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: siteKind.Name(), ID: site}}})
	if _, err := te.m.accountRestoreRequest(ctx, te.Services, scope, AccountRestore{Point: points[0].ID}); err != nil {
		t.Fatal(err)
	}
	imports := te.archive.Imports()
	if len(imports) != 1 || !slices.ContainsFunc(imports[0].Secrets, func(s capabilities.ArchiveSecret) bool { return s.Value == "correct horse" }) {
		t.Errorf("the imports asked for = %+v", imports)
	}
}

// The monthly check reads the repository's data back and restores a
// sample of the newest backup; each result is kept with the destination.
func TestCheckAndRestoreTest(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello", "about.html": "about"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	te.actionJob(t, Destination.Name(), "check", dest.ID)
	tests, _, err := te.m.records().Tests(ctx, dest.ID, 10, "")
	if err != nil || len(tests) != 2 {
		t.Fatalf("tests = %+v, %v", tests, err)
	}
	for _, tr := range tests {
		if !tr.Passed || tr.Finished.IsZero() || !tr.Manual {
			t.Errorf("the %s = %+v", tr.Kind, tr)
		}
	}
	statusOf(t, te, Destination, dest.ID, "the check and the test in the destination's status", func(st DestinationStatus) bool {
		return st.Check != nil && st.Check.Passed && st.Test != nil && st.Test.Passed
	})
	items, err := te.m.inboxItems(ctx, inbox.Query{All: true, Now: te.clock()})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.Code == "check_failed" || it.Code == "test_failed" {
			t.Errorf("the inbox has %+v", it)
		}
	}
}

// The health check that restic is installed passes once a destination
// installed it, in the simulation as on a server, and fails without it.
func TestResticHealthCheck(t *testing.T) {
	te := newEnv(t)
	if err := te.m.checkRestic(ctx, te.Services); err != nil {
		t.Fatalf("with no destination: %v", err)
	}
	te.key(t)
	te.destination(t, "offsite")
	if err := te.m.checkRestic(ctx, te.Services); err != nil {
		t.Errorf("with a destination: %v", err)
	}
	if err := te.Machine.Backend().Files.Remove(ctx, resticBinary()); err != nil {
		t.Fatal(err)
	}
	if err := te.m.checkRestic(ctx, te.Services); err == nil {
		t.Error("restic is gone and the check passes")
	}
}

// An account's archive holds its resources and their data in the portable
// format; imported into another account, each module makes them again.
func TestArchiveExportAndImport(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, _ := te.account(t)
	te.site(t, scope, "shop", map[string]string{"index.php": "hello"})
	id := store.NewID(Archive.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Archive acme", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Archive.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, ArchiveSpec{Secrets: SecretsOmit}),
	}}})
	statusOf(t, te, Archive, id, "the archive in its status", func(st ArchiveStatus) bool {
		return st.State == StateDone && st.SizeBytes > 0 && len(st.SHA256) == 64 && !st.Expires.IsZero()
	})
	if !te.exists(archiveFile(id)) {
		t.Fatal("the archive's file isn't there")
	}

	other, otherSlug := te.account(t)
	upload := accountHome(otherSlug) + "/shop.tar.zst"
	data, err := te.Machine.Backend().Files.ReadFile(ctx, archiveFile(id), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := te.Machine.Backend().Files.WriteFile(ctx, upload, data, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	// What a module makes otherwise than the archive has it comes back
	// with the import, for the screen to say.
	te.archive.Note = "came_otherwise"
	plan, err := te.m.planImport(ctx, te.Services, other, ImportRequest{Path: upload})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, ch := range plan.Request.Changes {
		kinds = append(kinds, ch.Kind)
		if ch.Scope != other {
			t.Errorf("a change of the import goes to %v", ch.Scope)
		}
	}
	if !slices.Contains(kinds, siteKind.Name()) {
		t.Errorf("the import makes %v", kinds)
	}
	if reqs := te.archive.Imports(); len(reqs) == 0 {
		t.Error("the web module wasn't asked to import the archive's site")
	}
	if len(plan.Notes) == 0 || !slices.ContainsFunc(plan.Notes, func(n capabilities.ItemNote) bool {
		return n.Code == "came_otherwise" && strings.HasPrefix(n.Key, "site:")
	}) {
		t.Errorf("the import's notes = %+v", plan.Notes)
	}
}

// Replication sends the subvolumes that hold an account's data to a
// standby server of the cluster, and only what changed after the first.
// Deleting it deletes the snapshot here the next copy would have been sent
// from, and the copies the standby keeps.
func TestReplication(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	srv, standbyAgent := te.standby(t, "web2")
	id := store.NewID(Replication.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Replicate", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Replication.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ReplicationSpec{Name: "standby", To: srv, Target: Target{Accounts: []store.ID{scope.ID}}}),
	}}})
	te.actionJob(t, Replication.Name(), "replicate", id)
	st := statusOf(t, te, Replication, id, "the first copy in the replication's status", func(st ReplicationStatus) bool {
		return !st.Last.IsZero() && len(st.Subvolumes) > 0 && st.Error == "" && st.Sent > 0
	})
	firstCopies := st.Subvolumes
	facts, _, err := factsOf[replicationFacts](ctx, te.m.records(), id)
	if err != nil || !strings.HasPrefix(facts.Dir, ReplicasDir+"/") {
		t.Fatalf("where the standby keeps the copies: %+v, %v", facts, err)
	}
	copies := func() []string {
		list, err := agent.ListDir.Call(ctx, standbyAgent, agent.PathInput{Path: facts.Dir}, agent.CallOptions{})
		if err != nil {
			return nil
		}
		var out []string
		for _, e := range list.Entries {
			out = append(out, e.Path)
		}
		return out
	}
	if len(copies()) != 1 {
		t.Fatalf("the standby has %v", copies())
	}
	te.write(t, siteDir(slug, "blog"), map[string]string{"new.html": "new"})
	te.advance(time.Hour)
	te.actionJob(t, Replication.Name(), "replicate", id)
	st = statusOf(t, te, Replication, id, "the second copy in the replication's status", func(st ReplicationStatus) bool {
		return len(st.Subvolumes) == len(firstCopies) && st.Subvolumes[0].Copy != firstCopies[0].Copy
	})
	// Here only the newest snapshot of each subvolume stays, to send the
	// next copy from, and the first one's label goes with it; the standby
	// keeps both copies.
	for _, c := range firstCopies {
		if te.exists(c.Copy) || te.exists(path.Dir(c.Copy)) {
			t.Errorf("the snapshot %s the second copy was sent from stayed", c.Copy)
		}
	}
	if len(copies()) != 2 {
		t.Errorf("the standby keeps %v", copies())
	}

	te.MustApply(t, changeset.Request{Title: "Stop replicating", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Replication.Name(), ID: id}}})
	for _, c := range st.Subvolumes {
		if te.exists(c.Copy) || te.exists(path.Dir(c.Copy)) {
			t.Errorf("the snapshot %s stayed after its replication went", c.Copy)
		}
	}
	if left := copies(); len(left) > 0 {
		t.Errorf("the standby kept %v after the replication went", left)
	}
	if st, err := agent.StatPath.Call(ctx, standbyAgent, agent.PathInput{Path: facts.Dir}, agent.CallOptions{}); err != nil || st.Exists {
		t.Errorf("the standby kept %s: %v", facts.Dir, err)
	}
	if _, ok, _ := factsOf[replicationFacts](ctx, te.m.records(), id); ok {
		t.Error("the facts of a replication that went stayed")
	}

	// Without the cluster, a replication can't be planned.
	te.SetAvailable(t, "cluster", false)
	_, err = te.Submit(t, changeset.Request{Title: "Another", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Replication.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ReplicationSpec{Name: "other", To: srv, Target: Target{Accounts: []store.ID{scope.ID}}}),
	}}})
	if !ErrNoServers.Is(err) {
		t.Errorf("a replication without the cluster: %v", err)
	}
}

// A replication sends subvolumes, so of a folder that lies directly on a
// pool's disk it would send all that does. It goes without the folder and says
// so, and leaves no snapshot of the disk behind. All of the pool goes when it
// is asked for, and so does the server's own data.
func TestReplicationOfWhatLiesDirectlyOnADisk(t *testing.T) {
	const pool, photos, volume, own = "/mnt/racksail/tank", "/mnt/racksail/tank/photos", "/mnt/racksail/tank/vol_01", "/srv/racksail/media"
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	te.btrfsPool(t, "sdx", pool, map[string]map[string]string{"photos": {"beach.jpg": "sand"}})
	te.btrfsPool(t, "sdy", own, map[string]map[string]string{"films": {"film.mkv": "a film"}})
	te.subvolumes(t, map[string]string{volume + "/disk.img": "a disk"})
	srv, _ := te.standby(t, "web2")
	for name, c := range map[string]struct {
		paths, sent []string
		left        string
	}{
		"a folder and a volume":     {[]string{photos, volume}, []string{volume}, photos},
		"all of the pool":           {[]string{pool}, []string{pool, volume}, ""},
		"a folder of the server's":  {[]string{own + "/films"}, []string{own}, ""},
		"the server's and a folder": {[]string{own, photos}, []string{own}, photos},
	} {
		id := store.NewID(Replication.Info().Prefix)
		te.MustApply(t, changeset.Request{Title: "Replicate " + name, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Replication.Name(), ID: id, Scope: store.ServerScope(),
			Spec: modulestest.JSON(t, ReplicationSpec{Name: "standby", To: srv, Target: Target{Paths: c.paths}}),
		}}})
		job := te.actionJob(t, Replication.Name(), "replicate", id)
		st := statusOf(t, te, Replication, id, "the copy of "+name+" in the replication's status", func(st ReplicationStatus) bool { return !st.Last.IsZero() })
		var sources, copies []string
		for _, sv := range st.Subvolumes {
			sources, copies = append(sources, sv.Source), append(copies, sv.Copy)
		}
		if slices.Sort(sources); !slices.Equal(sources, c.sent) {
			t.Errorf("of %s, the replication sent %v", name, sources)
		}
		for _, sv := range slices.Concat(te.snapshotsOn(t, pool), te.snapshotsOn(t, own)) {
			if !slices.Contains(copies, sv) {
				t.Errorf("the replication of %s left the snapshot %s", name, sv)
			}
		}
		lines, err := te.Services.Jobs.LogsAfter(ctx, job, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		left := ""
		for _, l := range lines {
			if in, ok := l.Attrs["in"].(string); ok {
				left = in
			}
		}
		if left != c.left {
			t.Errorf("the log of the replication of %s says that it left out %q, not %q", name, left, c.left)
		}
		te.MustApply(t, changeset.Request{Title: "Stop replicating", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Replication.Name(), ID: id}}})
	}
}

// Removing the module without its data deletes its replications, and with
// them the snapshots they keep here and their copies on the standby.
func TestRemovingTheModuleDeletesReplicas(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	srv, standbyAgent := te.standby(t, "web2")
	id := store.NewID(Replication.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Replicate", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Replication.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ReplicationSpec{Name: "standby", To: srv, Target: Target{Accounts: []store.ID{scope.ID}}}),
	}}})
	te.actionJob(t, Replication.Name(), "replicate", id)
	st := statusOf(t, te, Replication, id, "the copy in the replication's status", func(st ReplicationStatus) bool { return len(st.Subvolumes) > 0 })
	te.Remove(t, "backups", false)
	for _, c := range st.Subvolumes {
		if te.exists(c.Copy) {
			t.Errorf("the snapshot %s stayed after the module went", c.Copy)
		}
	}
	list, err := agent.ListDir.Call(ctx, standbyAgent, agent.PathInput{Path: ReplicasDir}, agent.CallOptions{})
	if err == nil {
		for _, e := range list.Entries {
			if inner, err := agent.ListDir.Call(ctx, standbyAgent, agent.PathInput{Path: e.Path}, agent.CallOptions{}); err == nil && len(inner.Entries) > 0 {
				t.Errorf("the standby kept %v after the module went", inner.Entries)
			}
		}
	}
}

// A backup of the server can restore it: the installer lists it with the
// destination as the old server had it and the key as it was saved.
func TestServerBackupsToRestore(t *testing.T) {
	te := newEnv(t)
	te.m.panelState = fakePanel{}
	key := te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	pol := te.policy(t, PolicySpec{Name: "everything", Target: Target{Server: true, AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded || len(rec.Scopes) != 2 {
		t.Fatalf("the backup = %+v", rec)
	}
	src := ServerSource{Destination: DestinationSpec{Name: "offsite", Type: TypeLocal}, Key: strings.ToLower(key)}
	backups, _, err := te.m.serverBackups(ctx, te.Services, src)
	if err != nil || len(backups) != 1 || backups[0].Policy != string(pol.ID) {
		t.Fatalf("server backups = %+v, %v", backups, err)
	}
	out, err := te.m.startServerRestore(ctx, te.Services, src, backups[0].Snapshot[:8], true)
	if err != nil || out.Body.Job != "" || out.Body.Snapshot.Snapshot != backups[0].Snapshot || out.Status != 200 {
		t.Errorf("a dry run of the restore = %+v, %v", out, err)
	}
	src.Key = "0000-0000"
	if _, _, err := te.m.serverBackups(ctx, te.Services, src); !ErrCeremonyTyped.Is(err) {
		t.Errorf("a key typed wrong: %v", err)
	}
}

// Restoring a whole account makes again what was deleted since the backup,
// from the settings the backup kept, as one change.
func TestWholeAccountRestore(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	site := te.site(t, scope, "shop", map[string]string{"index.php": "v1"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	if len(points) != 1 || !points[0].Manifest {
		t.Fatalf("points = %+v", points)
	}
	te.MustApply(t, changeset.Request{Title: "Delete shop", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: siteKind.Name(), ID: site}}})
	req, err := te.m.accountRestoreRequest(ctx, te.Services, scope, AccountRestore{Point: points[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	// The web module is asked to make the site again from the settings
	// the backup kept, and its data goes into the site made in its place.
	imports := te.archive.Imports()
	if len(imports) != 1 || len(imports[0].Items) != 1 || imports[0].Items[0].Resource != site || imports[0].Scope != scope {
		t.Fatalf("the imports asked for = %+v", imports)
	}
	last := req.Changes[len(req.Changes)-1]
	var spec RestoreSpec
	if err := json.Unmarshal(last.Spec, &spec); err != nil || last.Kind != Restore.Name() {
		t.Fatalf("the last change = %+v, %v", last, err)
	}
	if len(spec.Resources) != 1 || spec.Resources[0].ID != site || spec.Resources[0].Into == "" || spec.Resources[0].Into == site {
		t.Errorf("the restore = %+v", spec)
	}
}

// Restoring resources that are still there puts their settings back as
// well as their data, where their modules do, as the DNS module does a
// zone's records: a whole account's restore asks for them as it builds its
// change, and a restore asked for through the API gets them from the
// module's hook, in its preview too.
func TestRestoresPutSettingsBack(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	site := te.site(t, scope, "shop", map[string]string{"index.php": "v1"})
	note := func(note string) {
		t.Helper()
		te.MustApply(t, changeset.Request{Title: "Note", Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: siteKind.Name(), ID: site, Scope: scope, Spec: modulestest.JSON(t, siteSpec{Name: "shop", Note: note}),
		}}})
	}
	noteOf := func(c changeset.Change) string {
		t.Helper()
		var s siteSpec
		if err := json.Unmarshal(c.Spec, &s); err != nil {
			t.Fatal(err)
		}
		return s.Note
	}
	note("as backed up")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	if len(points) != 1 || !points[0].Manifest {
		t.Fatalf("points = %+v", points)
	}
	note("changed since")

	req, err := te.m.accountRestoreRequest(ctx, te.Services, scope, AccountRestore{Point: points[0].ID, Replace: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Changes) != 2 || req.Changes[0].ID != site || req.Changes[0].Op != changeset.OpUpdate || noteOf(req.Changes[0]) != "as backed up" ||
		req.Changes[1].Kind != Restore.Name() {
		t.Errorf("the account's restore = %+v", req.Changes)
	}
	if req, err := te.m.accountRestoreRequest(ctx, te.Services, scope, AccountRestore{Point: points[0].ID}); err != nil || len(req.Changes) != 1 {
		t.Errorf("the account's restore without replace = %+v, %v", req.Changes, err)
	}

	restore := changeset.Change{Op: changeset.OpCreate, Kind: Restore.Name(), ID: store.NewID(Restore.Info().Prefix), Scope: scope,
		Spec: modulestest.JSON(t, RestoreSpec{Point: points[0].ID, Resources: []RestoreResource{{ID: site}}, Replace: true})}
	asked := changeset.Request{Actor: owner(scope), Title: "Restore shop", DryRun: true, Changes: []changeset.Change{restore}}
	outside := store.WithOutsideChanges(ctx)
	preview, err := te.Pipeline.Submit(outside, asked)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Changes) != 2 || preview.Changes[1].ID != site || preview.Changes[1].Source.Name != "backups" {
		t.Fatalf("the restore's preview = %+v", preview.Changes)
	}
	// The panel's own restores bring the settings they need themselves.
	if own, err := te.Pipeline.Submit(ctx, asked); err != nil || len(own.Changes) != 1 {
		t.Errorf("a restore the panel builds = %+v, %v", own, err)
	}
	asked.DryRun = false
	cs, err := te.Pipeline.Submit(outside, asked)
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := te.Queue.Wait(waitCtx, cs.Job); err != nil {
		t.Fatal(err)
	}
	te.Settle(t)
	if s, err := siteKind.Get(ctx, te.Store, site); err != nil || s.Spec.Note != "as backed up" {
		t.Errorf("the site after the restore = %+v, %v", s, err)
	}
}

// An account's people restore only into their own account.
func TestRestoresStayInTheirAccount(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	other, _ := te.account(t)
	te.site(t, scope, "shop", map[string]string{"index.php": "v1"})
	theirs := te.site(t, other, "theirs", map[string]string{"index.php": "theirs"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	mine := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	_, err := te.Submit(t, changeset.Request{Actor: owner(scope), Title: "Restore into theirs", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Restore.Name(), Scope: scope,
		Spec: modulestest.JSON(t, RestoreSpec{Point: mine[0].ID, Resources: []RestoreResource{{ID: mine[0].Resources[0].ID, Into: theirs}}}),
	}}})
	if err == nil {
		t.Error("an account's restore went into another account's site")
	}
	_, err = te.Submit(t, changeset.Request{Actor: owner(scope), Title: "Restore elsewhere", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Restore.Name(), Scope: scope,
		Spec: modulestest.JSON(t, RestoreSpec{Point: mine[0].ID, Paths: []string{mine[0].Resources[0].Paths[0]}, To: "/srv/racksail/elsewhere"}),
	}}})
	if f := i18n.From(err); f == nil || !slices.ContainsFunc(f.Fields, func(fe i18n.FieldError) bool { return fe.Path == "spec.to" }) {
		t.Errorf("an account's files restored outside its directory: %v", err)
	}
}

// The snapshots the change pipeline takes before a change removes data
// are restore points of what it removed, and files come back from them.
func TestChangeSnapshots(t *testing.T) {
	te := newEnv(t)
	scope, slug := te.account(t)
	site := te.site(t, scope, "old", map[string]string{"index.html": "keep me"})
	cs := te.MustApply(t, changeset.Request{Title: "Delete old", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: siteKind.Name(), ID: site}}})
	if len(cs.Snapshots) == 0 {
		t.Fatalf("deleting the site took no snapshot: %+v", cs.Effects)
	}
	if te.exists(siteDir(slug, "old") + "/index.html") {
		t.Fatal("the site's files are still there")
	}
	var p Point
	eventually(t, "the change's restore point", func() bool {
		points := te.points(t, PointFilter{Source: SourceChange, Resource: site})
		if len(points) == 1 {
			p = points[0]
		}
		return len(points) == 1
	})
	if p.Scope != scope || p.Reason != "Before Delete old" || p.Expires.IsZero() {
		t.Errorf("the point = %+v", p)
	}
	held, ok := p.Holds(site)
	if !ok || !slices.Contains(held.Paths, siteDir(slug, "old")) {
		t.Fatalf("the point holds %+v", p.Resources)
	}
	to := accountHome(slug) + "/restored"
	r := te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: []string{siteDir(slug, "old")}, To: to}, owner(scope))
	if r.Status.State != StateDone {
		t.Fatalf("the restore = %+v", r.Status)
	}
	if got := te.read(t, to+"/sites/old/index.html"); got != "keep me" {
		t.Errorf("the restored file = %q", got)
	}
}
