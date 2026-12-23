package shares

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The housekeeping takes a share's scheduled snapshots and prunes them,
// lets go of what the recycle bin kept long enough, and says once when a
// share takes most of its quota.
func TestHousekeeping(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	docs := store.NewID("share")
	te.apply(t, "Share Docs", create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", QuotaBytes: 100,
		Snapshots: Snapshots{Enabled: true, Schedule: ScheduleHourly, Keep: 2}, RecycleBin: RecycleBin{Enabled: true, KeepDays: 7}}, nil))
	te.makeVolumes(t, docs)
	dir := te.share(t, docs).Status.Path
	files := te.Machine.Backend().Files
	bin := path.Join(dir, recycleDir, "ann")
	for _, d := range []string{path.Join(dir, recycleDir), bin} {
		if err := files.Mkdir(ctx, d, 0o770, shareFiles); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, bin+"/old.txt", []byte("gone"), 0o660, shareFiles); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	if err := te.m.housekeepOnce(ctx, now); err != nil {
		t.Fatal(err)
	}
	s := te.share(t, docs)
	if len(s.Status.Snapshots) != 1 || s.Status.SnapshotTriedAt.IsZero() || s.Status.SnapshotError != "" {
		t.Fatalf("after the first look: %+v", s.Status)
	}
	if s.Status.RecycleFiles != 1 {
		t.Errorf("the bin holds %d files, though nothing in it is a week old", s.Status.RecycleFiles)
	}
	// Nothing is due a minute later.
	if err := te.m.housekeepOnce(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if s = te.share(t, docs); len(s.Status.Snapshots) != 1 {
		t.Errorf("a snapshot that wasn't due was taken: %+v", s.Status.Snapshots)
	}
	if got := te.events(t, docs); !slices.Contains(got, EventSnapshotTaken) {
		t.Errorf("events = %v", got)
	}

	// The share fills up: told once.
	if err := files.WriteFile(ctx, dir+"/big.bin", make([]byte, 95), 0o660, shareFiles); err != nil {
		t.Fatal(err)
	}
	te.storage.SetUsed(docs, 95)
	for _, at := range []time.Duration{11 * time.Minute, 22 * time.Minute} {
		if err := te.m.housekeepOnce(ctx, now.Add(at)); err != nil {
			t.Fatal(err)
		}
	}
	reached := 0
	for _, e := range te.events(t, docs) {
		if e == EventQuotaReached {
			reached++
		}
	}
	if s = te.share(t, docs); reached != 1 || !s.Status.QuotaWarned || s.Status.UsedBytes != 95 {
		t.Errorf("quota warnings: %d, status %+v", reached, s.Status)
	}

	// Room again: told once too.
	te.storage.SetUsed(docs, 40)
	for _, at := range []time.Duration{33 * time.Minute, 44 * time.Minute} {
		if err := te.m.housekeepOnce(ctx, now.Add(at)); err != nil {
			t.Fatal(err)
		}
	}
	cleared := 0
	for _, e := range te.events(t, docs) {
		if e == EventQuotaCleared {
			cleared++
		}
	}
	if s = te.share(t, docs); cleared != 1 || s.Status.QuotaWarned || s.Status.UsedBytes != 40 {
		t.Errorf("told %d times that the share has room again, status %+v", cleared, s.Status)
	}
}

// What the housekeeping records of a share while the share is reconciled
// stays: the share that takes most of its quota is told so once.
func TestHousekeepingWhileAShareIsReconciled(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	docs := store.NewID("share")
	te.apply(t, "Share Docs", create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", QuotaBytes: 100}, nil))
	te.makeVolumes(t, docs)
	te.storage.SetUsed(docs, 95)

	// The share's reconcile looks at what the share holds last, and holds
	// there until the housekeeping has measured it.
	inspecting, measured := make(chan struct{}), make(chan struct{})
	var once sync.Once
	done := make(chan error, 1)
	go func() {
		done <- te.Runner.Reconcile(ctx, docs, func(_ store.ID, _ int, s agent.Step) {
			if s.Op == InspectShare.Name() {
				once.Do(func() {
					close(inspecting)
					<-measured
				})
			}
		})
	}()
	<-inspecting
	now := time.Now().UTC()
	if err := te.m.housekeepOnce(ctx, now); err != nil {
		t.Fatal(err)
	}
	close(measured)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s := te.share(t, docs); !s.Status.QuotaWarned || !s.Status.MeasuredAt.Equal(now) {
		t.Errorf("after the reconcile: %+v", s.Status)
	}
	if err := te.m.housekeepOnce(ctx, now.Add(11*time.Minute)); err != nil {
		t.Fatal(err)
	}
	reached := 0
	for _, e := range te.events(t, docs) {
		if e == EventQuotaReached {
			reached++
		}
	}
	if reached != 1 {
		t.Errorf("told %d times that the share takes most of its quota", reached)
	}
}

// A share's reconcile stores the status it worked out but for what the
// housekeeping records, which stays as stored. When the housekeeping took
// a snapshot or emptied the recycle bin meanwhile, the share is reconciled
// again, to look at what it holds since.
func TestShareStatusKeepsWhatTheHousekeepingRecorded(t *testing.T) {
	ctx := context.Background()
	var merger reconcile.StatusMerger
	for _, rec := range New().Reconcilers() {
		if rec.Kind() != Share.Name() {
			continue
		}
		mg, merges := rec.(reconcile.StatusMerger)
		_, plans := rec.(reconcile.ActionPlanner)
		_, applies := rec.(reconcile.ActionApplier)
		l, limited := rec.(reconcile.Limiter)
		if !merges || !plans || !applies || !limited || l.Concurrency() != 1 {
			t.Fatalf("the shares' reconciler merges %v, plans actions %v, applies them %v, is limited %v", merges, plans, applies, limited)
		}
		merger = mg
	}
	if merger == nil {
		t.Fatal("no reconciler for shares")
	}
	obj := Share.New(store.ServerScope(), ShareSpec{Name: "Docs", QuotaBytes: 100})
	before := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	obj.Status.MeasuredAt, obj.Status.SnapshotTriedAt, obj.Status.RecycleCleanedAt = before, before, before
	// What the reconcile returned, from the status it read.
	applied := obj.Status
	applied.Phase, applied.ObservedGeneration, applied.UsedBytes, applied.Suspended = store.PhaseReady, 1, 95, true
	merge := func() (ShareStatus, bool) {
		t.Helper()
		stored, err := Share.Encode(obj)
		if err != nil {
			t.Fatal(err)
		}
		raw, again, err := merger.MergeStatus(ctx, stored, modulestest.JSON(t, applied))
		if err != nil {
			t.Fatal(err)
		}
		var got ShareStatus
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got, again
	}

	// The housekeeping recorded nothing meanwhile.
	if got, again := merge(); again || got.Phase != store.PhaseReady || got.UsedBytes != 95 || !got.Suspended || !got.MeasuredAt.Equal(before) {
		t.Errorf("with nothing recorded since: %+v, again %v", got, again)
	}

	// It measured the share, which takes most of its quota.
	now := before.Add(time.Hour)
	obj.Status.MeasuredAt, obj.Status.QuotaWarned = now, true
	if got, again := merge(); again || !got.MeasuredAt.Equal(now) || !got.QuotaWarned || got.UsedBytes != 95 || got.Phase != store.PhaseReady {
		t.Errorf("what the measure recorded was lost: %+v, again %v", got, again)
	}

	// It tried a scheduled snapshot, which failed.
	obj.Status.SnapshotTriedAt, obj.Status.SnapshotError = now, "The pool is full."
	if got, again := merge(); !again || !got.SnapshotTriedAt.Equal(now) || got.SnapshotError != "The pool is full." || !got.QuotaWarned {
		t.Errorf("what the snapshot recorded was lost: %+v, again %v", got, again)
	}

	// It emptied the recycle bin.
	obj.Status.SnapshotTriedAt, obj.Status.SnapshotError, obj.Status.RecycleCleanedAt = before, "", now
	if got, again := merge(); !again || !got.RecycleCleanedAt.Equal(now) || got.SnapshotError != "" {
		t.Errorf("what the clean recorded was lost: %+v, again %v", got, again)
	}
}

// A file deleted over SMB stays in the bin as many days as the bin keeps
// files, counted from when it was deleted, however long ago it last
// changed; Samba keeps its modification time when it moves it there.
func TestHousekeepingKeepsWhatWasDeletedLately(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
	te := newEnvWith(t, modulestest.Options{Machine: sim.New(sim.Options{Hostname: "nas", Clock: clock})}, nil)
	ctx := context.Background()
	docs := store.NewID("share")
	te.apply(t, "Share Docs", create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", RecycleBin: RecycleBin{Enabled: true, KeepDays: 30}}, nil))
	te.makeVolumes(t, docs)
	dir := te.share(t, docs).Status.Path
	files := te.Machine.Backend().Files
	bin := path.Join(dir, recycleDir, "ann")
	for _, d := range []string{path.Join(dir, recycleDir), bin} {
		if err := files.Mkdir(ctx, d, 0o770, shareFiles); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, dir+"/taxes.pdf", []byte("2025"), 0o660, shareFiles); err != nil {
		t.Fatal(err)
	}
	if err := te.Machine.SetModTime(dir+"/taxes.pdf", clock().Add(-365*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Deleted at 12:01; the housekeeping looks at 18:00.
	advance(time.Minute)
	if err := files.Rename(ctx, dir+"/taxes.pdf", bin+"/taxes.pdf"); err != nil {
		t.Fatal(err)
	}
	advance(6*time.Hour - time.Minute)
	if err := te.m.housekeepOnce(ctx, clock()); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Stat(ctx, bin+"/taxes.pdf"); err != nil {
		t.Fatalf("a file deleted hours ago is gone from the bin: %v", err)
	}
	if s := te.share(t, docs); s.Status.RecycleFiles != 1 || s.Status.RecycleCleanedAt.IsZero() {
		t.Fatalf("after the first clean: %+v", s.Status)
	}
	if slices.Contains(te.events(t, docs), EventRecycleCleaned) {
		t.Error("the bin says it removed files it kept")
	}
	// Thirty days after it was deleted, it goes.
	advance(30 * 24 * time.Hour)
	if err := te.m.housekeepOnce(ctx, clock()); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Stat(ctx, bin+"/taxes.pdf"); err == nil {
		t.Error("the bin kept a file past its 30 days")
	}
	if s := te.share(t, docs); s.Status.RecycleFiles != 0 {
		t.Errorf("after 30 days the bin holds %d files", s.Status.RecycleFiles)
	}
	if !slices.Contains(te.events(t, docs), EventRecycleCleaned) {
		t.Errorf("events = %v", te.events(t, docs))
	}
}

// Monitoring lists each share with the services that serve it, and the
// module's own metrics.
func TestMonitoring(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	te.apply(t, "Share Docs", create(t, Share.Name(), "", store.ServerScope(), ShareSpec{Name: "Docs", Protocols: Protocols{SMB: true, WebDAV: true}, QuotaBytes: 1 << 30}, nil))
	mon := &monitoring{m: te.m}
	targets, err := mon.Targets(ctx, te.Store)
	if err != nil || len(targets) != 2 || !slices.Equal(targets[0].Units, []string{smbdUnit, webdavUnits[0]}) || len(targets[0].Checks) != 2 {
		t.Fatalf("targets = %+v, %v", targets, err)
	}
	if !slices.Equal(targets[1].Units, announcerUnits) || targets[1].Resource != "" {
		t.Errorf("what announces the server = %+v", targets[1])
	}
	// A check is named by a short noun, as the alert of one that fails
	// says "Docs is down: its smbd check fails".
	for _, tg := range targets {
		for _, c := range tg.Checks {
			if strings.Contains(c.Name, " ") || strings.HasSuffix(c.Name, ".service") {
				t.Errorf("%s is down: its %s check fails: reads badly", tg.Name, c.Name)
			}
		}
	}
	samples, err := mon.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]float64{}
	for _, s := range samples {
		if err := s.Validate(); err != nil {
			t.Error(err)
		}
		names[s.Name+" "+s.Labels["service"]] = s.Value
	}
	for _, want := range []string{"racksail_shares_share_used_bytes ", "racksail_shares_share_quota_bytes ", "racksail_shares_users "} {
		if _, ok := names[want]; !ok {
			t.Errorf("no %s in %v", want, names)
		}
	}
	for _, service := range []string{"smbd", "avahi-daemon", "racksail-wsdd"} {
		if names["racksail_shares_service_up "+service] != 1 {
			t.Errorf("%s isn't up: %v", service, names)
		}
	}
	for _, check := range te.m.HealthChecks() {
		if err := check.Check(ctx, te.Services); err != nil {
			t.Errorf("health %s: %v", check.Name, err)
		}
	}
	if _, err := agent.StopUnit.Call(ctx, te.Agent, agent.UnitInput{Name: smbdUnit}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, check := range te.m.HealthChecks() {
		if err := check.Check(ctx, te.Services); (err != nil) != (check.Name == "samba") {
			t.Errorf("health %s with smbd stopped: %v", check.Name, err)
		}
	}
}

// A share's data is its volume, less its recycle bin.
func TestBackups(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	docs := store.NewID("share")
	te.apply(t, "Share Docs", create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs"}, nil))
	backups := te.m.Backups()
	if len(backups) != 1 || backups[0].Kind != Share.Name() || !slices.Equal(backups[0].Exclude, []string{recycleDir}) {
		t.Fatalf("backups = %+v", backups)
	}
	r, err := te.Store.Get(ctx, docs)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := backups[0].Paths(ctx, r)
	vols, _ := te.storage.Volumes(ctx, te.Store, docs)
	if err != nil || len(paths) != 1 || paths[0] != vols[0].Path {
		t.Errorf("the share's data = %v, %v", paths, err)
	}
}

// A share user, their group and a share go into an account's archive with
// the user's password, the group's members and the share's files, and
// come back from it.
func TestArchive(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	acct := te.Account(t)
	jo, staff, shop := store.NewID("shuser"), store.NewID("shgroup"), store.NewID("share")
	te.apply(t, "Jo and Shop",
		create(t, Group.Name(), staff, acct, GroupSpec{Name: "staff", Description: "The shop's staff"}, nil),
		create(t, User.Name(), jo, acct, UserSpec{Name: "jo", FullName: "Jo Smith", Groups: []store.ID{staff}}, map[string]string{"password": "jo's password"}),
		create(t, Share.Name(), shop, acct, ShareSpec{Name: "Shop", Protocols: Protocols{SMB: true, WebDAV: true},
			Access: []Grant{{User: jo, Access: AccessWrite}, {Group: staff, Access: AccessRead}}}, nil))
	te.makeVolumes(t, shop)
	dir := te.share(t, shop).Status.Path
	if err := te.Machine.Backend().Files.WriteFile(ctx, dir+"/price-list.txt", []byte("apples"), 0o660, shareFiles); err != nil {
		t.Fatal(err)
	}
	a := &archive{m: te.m}
	archiveDir := "/var/lib/racksail/archives/a1"
	ur, _ := te.Store.Get(ctx, jo)
	userExport, err := a.Export(ctx, te.Store, ur, archiveDir)
	if err != nil || len(userExport.Items) != 1 || userExport.Items[0].ShareUser.Username != "jo" || len(userExport.Secrets) != 1 || userExport.Secrets[0].Value != "jo's password" {
		t.Fatalf("the user's export = %+v, %v", userExport, err)
	}
	gr, _ := te.Store.Get(ctx, staff)
	groupExport, err := a.Export(ctx, te.Store, gr, archiveDir)
	if err != nil || len(groupExport.Items) != 1 || !slices.Equal(groupExport.Items[0].ShareGroup.Members, []string{"share_user:jo"}) {
		t.Fatalf("the group's export = %+v, %v", groupExport, err)
	}
	sr, _ := te.Store.Get(ctx, shop)
	shareExport, err := a.Export(ctx, te.Store, sr, archiveDir)
	if err != nil || len(shareExport.Items) != 1 || shareExport.Items[0].Share.Users["share_user:jo"] != AccessWrite ||
		shareExport.Items[0].Share.Groups["share_group:staff"] != AccessRead || len(shareExport.Steps) != 1 {
		t.Fatalf("the share's export = %+v, %v", shareExport, err)
	}
	for _, it := range slices.Concat(userExport.Items, groupExport.Items, shareExport.Items) {
		if err := it.Validate(); err != nil {
			t.Errorf("item %s: %v", it.Key, err)
		}
	}
	if _, err := agent.Execute(ctx, te.Agent, shareExport.Steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	packed := path.Join(archiveDir, shareExport.Contents[0].Path)
	if !te.exists(packed) {
		t.Fatalf("the share's files weren't packed to %s", packed)
	}

	// Into another server, where a jo is taken already.
	other := newEnv(t)
	target := other.Account(t)
	other.apply(t, "Another jo", create(t, User.Name(), "", target, UserSpec{Name: "jo"}, map[string]string{"password": "their own password"}))
	if err := other.Machine.Backend().Files.Mkdir(ctx, "/var/lib/racksail/imports", 0o750, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	data, err := te.Machine.Backend().Files.ReadFile(ctx, packed, 0)
	if err != nil {
		t.Fatal(err)
	}
	staged := "/var/lib/racksail/imports/shop.tar.gz"
	if err := other.Machine.Backend().Files.WriteFile(ctx, staged, data, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	items := slices.Concat(userExport.Items, groupExport.Items, shareExport.Items)
	capabilities.SortItems(items)
	req := capabilities.ArchiveImport{
		Scope: target, Source: capabilities.ArchiveSource{Product: capabilities.ProductRacksail},
		Items: items,
		Resources: map[store.ID]capabilities.ArchivedResource{
			staff: {Kind: Group.Name(), ID: staff, Spec: gr.Spec},
		},
		Data:    []capabilities.ImportData{{Item: shareKey("Shop"), Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar, Path: staged}},
		Secrets: userExport.Secrets,
	}
	plan, err := (&archive{m: other.m}).Import(ctx, other.Store, req)
	if err != nil || len(plan.Changes) != 3 || len(plan.Steps) != 1 || len(plan.Skipped) != 0 {
		t.Fatalf("the import = %+v, %v", plan, err)
	}
	other.apply(t, "Import", plan.Changes...)
	newJo := other.user(t, plan.IDs[userKey("jo")])
	newStaff := plan.IDs[groupKey("staff")]
	if newJo.Spec.Name != "jo2" || newJo.Spec.FullName != "Jo Smith" || newJo.Spec.Disabled || !slices.Equal(newJo.Spec.Groups, []store.ID{newStaff}) {
		t.Errorf("the imported user = %+v", newJo.Spec)
	}
	if g, err := Group.Get(ctx, other.Store, newStaff); err != nil || g.Spec.Name != "staff" || g.Spec.Description != "The shop's staff" || g.Scope != target {
		t.Errorf("the imported group = %+v, %v", g, err)
	}
	newShop := plan.IDs[shareKey("Shop")]
	other.makeVolumes(t, newShop)
	if _, err := agent.Execute(ctx, other.Agent, plan.Steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	got := other.read(t, other.share(t, newShop).Status.Path+"/price-list.txt")
	if got != "apples" {
		t.Errorf("the imported share's file holds %q", got)
	}
	if s := other.share(t, newShop); !slices.Equal(s.Spec.Access, []Grant{{User: newJo.ID, Access: AccessWrite}, {Group: newStaff, Access: AccessRead}}) {
		t.Errorf("the imported share lets in %+v", s.Spec.Access)
	}
	if !strings.Contains(other.read(t, simPassdb), unixUser("jo2")+":U:jo's password") {
		t.Error("the imported user can't sign in with their password")
	}
}

// A share a migration takes in place keeps its files where they are on
// disks that came from another server: the directory becomes its volume,
// in that pool, and the share stays read-only while the pool does.
func TestArchiveInPlace(t *testing.T) {
	tank := capabilities.StoragePool{ID: store.NewID("pool"), Name: "tank", Type: "btrfs", Mount: "/mnt/racksail/tank",
		SizeBytes: 4 << 40, FreeBytes: 3 << 40, Default: true, Snapshots: true, Quotas: true, Healthy: true}
	array := capabilities.StoragePool{ID: store.NewID("pool"), Name: "array", Type: "parity", Mount: "/mnt/racksail/array",
		SizeBytes: 8 << 40, FreeBytes: 2 << 40, Healthy: true, ReadOnly: true}
	te := newEnv(t, tank, array)
	ctx := context.Background()
	dir := "/mnt/racksail/array/Media"
	makeShareDir(t, te.Machine, te.local(), dir)
	item := func(name string) capabilities.ArchiveItem {
		return capabilities.ArchiveItem{Type: capabilities.ItemShare, Key: shareKey(name), Title: name,
			Share: &capabilities.ShareItem{Name: name, Protocols: []string{"smb"}, TimeMachine: true},
			Data:  []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}},
		}
	}
	inPlace := func(name, at string) capabilities.ImportData {
		return capabilities.ImportData{Item: shareKey(name), Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar,
			Path: at, Unpacked: true, InPlace: true}
	}
	req := capabilities.ArchiveImport{
		Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: "unraid"},
		Items: []capabilities.ArchiveItem{item("Media"), item("Lost")},
		Data:  []capabilities.ImportData{inPlace("Media", dir), inPlace("Lost", "/srv/elsewhere/Lost")},
	}
	plan, err := (&archive{m: te.m}).Import(ctx, te.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	// Files on a read-only pool are read as they are, so nothing waits to
	// be done to them, and files on no pool of this server's can't be taken.
	if len(plan.Steps) != 0 || len(plan.Skipped) != 1 || plan.Skipped[0].Key != shareKey("Lost") {
		t.Fatalf("the import = %+v", plan)
	}
	if reqs := te.storage.Requests(); len(reqs) != 1 || reqs[0].Existing != dir || reqs[0].Pool != array.ID {
		t.Fatalf("the storage module was asked for %+v", reqs)
	}
	te.apply(t, "Import Media", plan.Changes...)
	id := plan.IDs[shareKey("Media")]
	if reqs := te.storage.Requests(); len(reqs) != 1 {
		t.Errorf("the share asked for another volume: %+v", reqs[1:])
	}
	te.makeVolumes(t, id)
	s := te.share(t, id)
	if s.Spec.Pool != array.ID || !s.Spec.ReadOnly || s.Spec.TimeMachine.Enabled {
		t.Errorf("the share is %+v", s.Spec)
	}
	if s.Status.Path != dir || s.Status.Phase != store.PhaseReady {
		t.Errorf("the share's status is %+v", s.Status)
	}
	if conf := te.read(t, sambaConfFile); !strings.Contains(conf, "path = "+dir+"\n") || !strings.Contains(conf, "read only = yes") {
		t.Errorf("smb.conf doesn't serve %s read-only:\n%s", dir, conf)
	}

	// A new share still needs the pool writable.
	if err := te.refused(t, create(t, Share.Name(), "", store.ServerScope(), ShareSpec{Name: "New", Pool: array.ID, Protocols: Protocols{SMB: true}}, nil)); !ErrPoolReadOnly.Is(err) {
		t.Errorf("a new share in a read-only pool: %v", err)
	}
}

// A migration finds the files of an old pool of one disk on the disk
// itself. The share uses them where the pool has them, with those of disks
// the pool gets later.
func TestArchiveInPlaceOnOneDisk(t *testing.T) {
	cache := capabilities.StoragePool{ID: store.NewID("pool"), Name: "cache", Type: "parity", Mount: "/mnt/racksail/cache",
		DiskMounts: []string{"/mnt/racksail/cache.disk1"}, SizeBytes: 1 << 40, FreeBytes: 1 << 39, Healthy: true, ReadOnly: true}
	te := newEnv(t, cache)
	key := shareKey("appdata")
	plan, err := (&archive{m: te.m}).Import(context.Background(), te.Store, capabilities.ArchiveImport{
		Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: "unraid"},
		Items: []capabilities.ArchiveItem{{Type: capabilities.ItemShare, Key: key, Title: "appdata",
			Share: &capabilities.ShareItem{Name: "appdata", Protocols: []string{"smb"}, OpenFiles: true},
			Data:  []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}}}},
		Data: []capabilities.ImportData{{Item: key, Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar,
			Path: "/mnt/racksail/cache.disk1/appdata", Unpacked: true, InPlace: true}},
	})
	if err != nil || len(plan.Skipped) != 0 || plan.IDs[key] == "" {
		t.Fatalf("the import = %+v, %v", plan, err)
	}
	if reqs := te.storage.Requests(); len(reqs) != 1 || reqs[0].Existing != "/mnt/racksail/cache/appdata" || reqs[0].Pool != cache.ID {
		t.Errorf("the storage module was asked for %+v", reqs)
	}
}

// A share whose files came from elsewhere is given to the shares' group.
func TestAdoptShareFiles(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	dir := tankShares + "share_old/data"
	makeShareDir(t, m, c, dir)
	files := m.Backend().Files
	if _, err := agent.EnsureGroup.Call(ctx, c, agent.EnsureGroupInput{Name: "racksail-old", System: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	old := system.Owner{User: "root", Group: "racksail-old"}
	if err := files.Chown(ctx, dir, old); err != nil {
		t.Fatal(err)
	}
	if err := files.Mkdir(ctx, dir+"/photos", 0o755, old); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, dir+"/photos/cat.jpg", []byte("cat"), 0o644, old); err != nil {
		t.Fatal(err)
	}
	res, err := AdoptShareFiles.Call(ctx, c, SharePathInput{Path: dir}, agent.CallOptions{})
	if err != nil || !res.Changed || res.Files != 3 {
		t.Fatalf("adopting = %+v, %v", res, err)
	}
	for p, want := range map[string]string{dir + "/photos": "-rwxrwx---", dir + "/photos/cat.jpg": "-rw-rw----"} {
		info, err := files.Stat(ctx, p)
		if err != nil || info.Group != sharesGroup || info.Perm().String() != want {
			t.Errorf("%s = %s %s, %v", p, info.Group, info.Perm(), err)
		}
	}
	if again, err := AdoptShareFiles.Call(ctx, c, SharePathInput{Path: dir}, agent.CallOptions{}); err != nil || again.Changed {
		t.Errorf("again = %+v, %v", again, err)
	}
}

// The WebDAV server's configuration and sign-ins.
func TestWebDAVOps(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	install(t, c, "apache2")
	if _, err := agent.EnsureGroup.Call(ctx, c, agent.EnsureGroupInput{Name: sharesGroup, System: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	in := WebDAVConfigInput{Config: renderWebDAV([]webdavShare{{Name: "Docs", Path: tankShares + "d/data", WriteUsers: []string{"ann"}}})}
	for i, want := range []bool{true, false} {
		res, err := ApplyWebDAV.Call(ctx, c, in, agent.CallOptions{})
		if err != nil || res.Changed != want {
			t.Fatalf("apply %d = %+v, %v", i, res, err)
		}
	}
	// The shares' group, which every share user is in, never reads the
	// sign-ins: root alone until the WebDAV server has its user, then that
	// user too.
	info, err := m.Backend().Files.Stat(ctx, webdavUsersFile)
	if err != nil || info.Owner != "root" || info.Group != "root" || info.Perm() != 0o400 {
		t.Errorf("the sign-ins file = %+v, %v; only root reads it", info, err)
	}
	if _, err := agent.EnsureUser.Call(ctx, c, agent.EnsureUserInput{Name: webdavUser, System: true, Locked: true, Home: "/nonexistent", Groups: []string{sharesGroup}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err := ApplyWebDAV.Call(ctx, c, in, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("apply with the WebDAV server's user = %+v, %v", res, err)
	}
	for _, f := range []string{webdavUsersFile, webdavGroupsFile} {
		info, err := m.Backend().Files.Stat(ctx, f)
		if err != nil || info.Owner != webdavUser || info.Group != "root" || info.Perm() != 0o400 {
			t.Errorf("%s = %+v, %v; only the WebDAV server's user and root read it", f, info, err)
		}
	}
	if _, err := ApplyWebDAV.Call(ctx, c, WebDAVConfigInput{Config: append(in.Config, []byte("LoadModule cgi_module /x.so\n")...)}, agent.CallOptions{}); err == nil {
		t.Error("a configuration loading a module was accepted")
	}
	for _, bad := range []WebDAVUserInput{
		{User: "Ann", Password: "x"},
		{User: "ann", Password: "colon:and\nline"},
		{User: "ann", Password: strings.Repeat("x", 73)},
		{User: "ann"},
	} {
		if bad.Validate() == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	// Sign-ins made when Apache is installed, for those who have none.
	users := WebDAVUsersInput{Users: []WebDAVUserInput{{User: "ann", Password: "ann's password"}, {User: "ben", Password: "ben's password", Disabled: true}}}
	for i, want := range []bool{true, false} {
		res, err := EnsureWebDAVUsers.Call(ctx, c, users, agent.CallOptions{})
		if err != nil || res.Changed != want {
			t.Fatalf("sign-ins %d = %+v, %v", i, res, err)
		}
	}
	entries, err := readSignIns(ctx, m.Backend().Files)
	if _, ann := entries.get("ann"); err != nil || !ann || len(entries) != 1 {
		t.Errorf("the sign-ins = %v, %v; a user turned off has none", entries, err)
	}
	groups := WebDAVGroupsInput{Groups: []WebDAVGroup{{Name: "family", Members: []string{"ann"}}}}
	if res, err := ApplyWebDAVGroups.Call(ctx, c, groups, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("groups = %+v, %v", res, err)
	}
	if got, _ := m.Backend().Files.ReadFile(ctx, webdavGroupsFile, 0); !strings.Contains(string(got), "family: ann\n") {
		t.Errorf("the groups file holds %q", got)
	}
	if (WebDAVGroupsInput{Groups: []WebDAVGroup{{Name: "family", Members: []string{"ann:x"}}}}).Validate() == nil {
		t.Error("a member's name with a colon was accepted")
	}
	// No share over WebDAV removes the configuration and keeps the
	// sign-ins; removing the module removes them too.
	if res, err := RemoveWebDAV.Call(ctx, c, RemoveWebDAVInput{}, agent.CallOptions{}); err != nil || !res.Changed || fileThere(ctx, m, webdavConf) || !fileThere(ctx, m, webdavUsersFile) {
		t.Errorf("removing the configuration = %+v, %v", res, err)
	}
	if res, err := RemoveWebDAV.Call(ctx, c, RemoveWebDAVInput{SignIns: true}, agent.CallOptions{}); err != nil || !res.Changed || fileThere(ctx, m, webdavUsersFile) {
		t.Errorf("removing the sign-ins = %+v, %v", res, err)
	}
	// The general file operations don't reach the WebDAV server's files.
	if _, err := agent.WriteFile.Call(ctx, c, agent.WriteFileInput{Path: webdavConf, Content: []byte("LoadModule cgi_module /x.so\n"), Mode: 0o644}, agent.CallOptions{}); err == nil {
		t.Error("the general file operation wrote Apache's configuration")
	}
}

// Without Apache there are no WebDAV sign-ins to keep: the first share
// reached over WebDAV makes them.
func TestWebDAVSignInsWaitForApache(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	in := WebDAVUserInput{User: "ann", Password: "ann's password", SetPassword: true}
	if res, err := EnsureWebDAVUser.Call(ctx, c, in, agent.CallOptions{}); err != nil || res.Changed {
		t.Fatalf("a sign-in without Apache = %+v, %v", res, err)
	}
	if fileThere(ctx, m, webdavDir) {
		t.Error("the WebDAV server's directory was made without Apache")
	}
}

func fileThere(ctx context.Context, m interface{ Backend() *system.Backend }, p string) bool {
	_, err := m.Backend().Files.Stat(ctx, p)
	return err == nil
}
