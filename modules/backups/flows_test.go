package backups

import (
	"encoding/json"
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
	cs := te.MustApply(t, changeset.Request{Title: action, Changes: []changeset.Change{{Op: changeset.OpAction, Action: action, Kind: kind, ID: id}}})
	var out RunOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Job == "" {
		t.Fatalf("%s answered %s, %v", action, cs.Changes[0].Output, err)
	}
	j := te.wait(t, out.Job)
	if j.Error != nil {
		t.Fatalf("%s's job failed: %s", action, j.Error.Message)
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
	sch, err := Schedule.Get(ctx, te.Store, id)
	if err != nil || sch.Status.Snapshots != 2 || sch.Status.Last.IsZero() {
		t.Errorf("the schedule's status = %+v, %v", sch.Status, err)
	}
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
	repo, err := te.m.repoOf(ctx, te.Services, dest.ID)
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
	d, _ := Destination.Get(ctx, te.Store, dest.ID)
	if d.Status.Check == nil || !d.Status.Check.Passed || d.Status.Test == nil || !d.Status.Test.Passed {
		t.Errorf("the destination's status = %+v %+v", d.Status.Check, d.Status.Test)
	}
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
	arc, err := Archive.Get(ctx, te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if arc.Status.State != StateDone || arc.Status.SizeBytes == 0 || len(arc.Status.SHA256) != 64 || arc.Status.Expires.IsZero() {
		t.Fatalf("the archive's status = %+v", arc.Status)
	}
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
}

// Replication sends the subvolumes that hold an account's data to a
// standby server of the cluster, and only what changed after the first.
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
	rp, err := Replication.Get(ctx, te.Store, id)
	if err != nil || rp.Status.Last.IsZero() || len(rp.Status.Subvolumes) == 0 || rp.Status.Error != "" {
		t.Fatalf("the replication = %+v, %v", rp.Status, err)
	}
	first := rp.Status.Sent
	list, err := agent.ListDir.Call(ctx, standbyAgent, agent.PathInput{Path: ReplicasDir}, agent.CallOptions{})
	if err != nil || len(list.Entries) == 0 {
		t.Fatalf("the standby has %+v, %v", list, err)
	}
	firstCopies := rp.Status.Subvolumes
	if first == 0 {
		t.Error("the first copy sent nothing")
	}
	te.write(t, siteDir(slug, "blog"), map[string]string{"new.html": "new"})
	te.advance(time.Hour)
	te.actionJob(t, Replication.Name(), "replicate", id)
	rp, _ = Replication.Get(ctx, te.Store, id)
	if len(rp.Status.Subvolumes) != len(firstCopies) || rp.Status.Subvolumes[0].Copy == firstCopies[0].Copy {
		t.Errorf("the second copy = %+v, after %+v", rp.Status.Subvolumes, firstCopies)
	}
	// Here only the newest snapshot of each subvolume stays, to send the
	// next copy from; the standby keeps both copies.
	for _, c := range firstCopies {
		if te.exists(c.Copy) {
			t.Errorf("the snapshot %s the second copy was sent from stayed", c.Copy)
		}
	}
	list, _ = agent.ListDir.Call(ctx, standbyAgent, agent.PathInput{Path: list.Entries[0].Path}, agent.CallOptions{})
	if len(list.Entries) != 2 {
		t.Errorf("the standby keeps %d copies", len(list.Entries))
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
