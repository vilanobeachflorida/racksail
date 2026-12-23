package backups

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// remote makes a destination the servers of the cluster reach over the
// network: a repository on a rest-server.
func (te *testEnv) remote(t *testing.T, name string) *store.Object[DestinationSpec, DestinationStatus] {
	t.Helper()
	id := store.NewID(Destination.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Add " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Destination.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, DestinationSpec{Name: name, Type: TypeREST, REST: &RESTTarget{URL: "https://backup.example.com:8000/" + name}}),
	}}})
	d, err := Destination.Get(ctx, te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status.Phase != store.PhaseReady || d.Status.Repository == "" {
		t.Fatalf("destination %s = %+v", name, d.Status)
	}
	return d
}

// move has resources run on another server of the cluster, as moving
// them there leaves them.
func (te *testEnv) move(t *testing.T, server store.ID, ids ...store.ID) {
	t.Helper()
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		for _, id := range ids {
			r, err := tx.Get(ctx, id)
			if err != nil {
				return err
			}
			r.Server = server
			if err := tx.Update(ctx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// accountOn opens an account that runs on another server of the cluster,
// whose directory is a subvolume of its own there.
func (te *testEnv) accountOn(t *testing.T, server store.ID, client agent.Client) (store.Scope, string) {
	t.Helper()
	scope := te.Account(t)
	slug := slugOf(ctx, te.Store, scope)
	te.move(t, server, scope.ID)
	te.home(t, client, slug)
	return scope, slug
}

// siteOn makes a site that runs on another server of the cluster, with
// its files there.
func (te *testEnv) siteOn(t *testing.T, scope store.Scope, server store.ID, client agent.Client, name string, files map[string]string) store.ID {
	t.Helper()
	id := store.NewID(siteKind.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Add " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: siteKind.Name(), ID: id, Scope: scope, Server: server, Spec: modulestest.JSON(t, siteSpec{Name: name}),
	}}})
	writeOn(t, client, siteDir(slugOf(ctx, te.Store, scope), name), files)
	return id
}

// databaseOn makes a database that runs on another server of the
// cluster.
func (te *testEnv) databaseOn(t *testing.T, scope store.Scope, server store.ID, name string) store.ID {
	t.Helper()
	id := store.NewID(dbKind.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Add " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: dbKind.Name(), ID: id, Scope: scope, Server: server, Spec: modulestest.JSON(t, dbSpec{Name: name}),
	}}})
	return id
}

// moduleServers lists the other servers of the cluster the module ran
// something on, which removing it reaches.
func (te *testEnv) moduleServers(t *testing.T) []store.ID {
	t.Helper()
	rid, _ := te.Manager.Resource("backups")
	obj, err := modules.Kind.Get(ctx, te.Store, rid)
	if err != nil {
		t.Fatal(err)
	}
	return obj.Status.Servers
}

// readOn reads a file of the server client reaches, empty when it isn't
// there.
func readOn(t *testing.T, client agent.Client, p string) string {
	t.Helper()
	res, err := agent.ReadFile.Call(ctx, client, agent.ReadFileInput{Path: p, MaxBytes: 1 << 20}, agent.CallOptions{})
	if err != nil {
		return ""
	}
	return string(res.Content)
}

// existsOn reports whether a path is on the server client reaches.
func existsOn(t *testing.T, client agent.Client, p string) bool {
	t.Helper()
	st, err := agent.StatPath.Call(ctx, client, agent.PathInput{Path: p}, agent.CallOptions{})
	return err == nil && st.Exists
}

// downable is the agent of a server that stops answering while the test
// has the server down.
type downable struct {
	agent.Client
	down atomic.Bool
}

func (d *downable) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if d.down.Load() {
		return nil, errors.New("the server doesn't answer")
	}
	return d.Client.Call(ctx, op, input, opts)
}

// unsteady joins a server to the cluster that the test can take down.
func (te *testEnv) unsteady(name string) (store.ID, *downable) {
	m := newMachine()
	client := &downable{Client: agent.NewLocal(m.Backend(), quiet)}
	te.answers(client, m)
	return te.join(name, te.nextAddress(), client), client
}

// What runs on another server of the cluster is backed up there, through
// its agent, to the destinations that server reaches over the network,
// and restored there, a site's files and a database's dump alike. A local
// destination, a directory of the panel's own server, takes only what
// runs on the panel's own server and says what it left out. An account
// that moved is restored where it runs now, from what reaches it there,
// and removing the module deletes what it left on the other server.
func TestBackupAndRestoreOnAnotherServer(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	srv, web2 := te.standby(t, "web2")
	te.key(t)
	here := te.destination(t, "here")
	offsite := te.remote(t, "offsite")
	scope, slug := te.account(t)
	shop := te.site(t, scope, "shop", map[string]string{"index.php": "shop v1"})
	away, awaySlug := te.accountOn(t, srv, web2)
	blog := te.siteOn(t, away, srv, web2, "blog", map[string]string{"index.php": "blog v1"})
	blogdb := te.databaseOn(t, away, srv, "blogdb")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{here.ID, offsite.ID}})

	rec := te.run(t, pol)
	runs := map[store.ID]DestinationRun{}
	for _, d := range rec.Destinations {
		runs[d.Destination] = d
	}
	if rec.Outcome != OutcomePartial {
		t.Errorf("the backup = %+v", rec)
	}
	if d := runs[offsite.ID]; d.Outcome != OutcomeSucceeded || d.Snapshots != 2 || len(d.Problems) > 0 {
		t.Errorf("at offsite = %+v", d)
	}
	d := runs[here.ID]
	if d.Outcome != OutcomePartial || d.Snapshots != 1 || len(d.Problems) != 2 {
		t.Errorf("at here = %+v", d)
	}
	for _, want := range []string{
		"Site blog runs on web2, and here keeps its backups on the panel's own server",
		"Database blogdb runs on web2, and here keeps its backups on the panel's own server",
	} {
		if !slices.ContainsFunc(d.Problems, func(p string) bool { return strings.Contains(p, want) }) {
			t.Errorf("the problems at here %q don't say %q", d.Problems, want)
		}
	}
	if !existsOn(t, web2, resticDir()) {
		t.Error("restic isn't installed on web2")
	}
	if got := te.moduleServers(t); !slices.Equal(got, []store.ID{srv}) {
		t.Errorf("the module ran something on %v", got)
	}
	points := te.points(t, PointFilter{Scopes: []store.Scope{away}, Source: SourceBackup})
	if len(points) != 1 || points[0].Destination != offsite.ID || points[0].Server != srv {
		t.Fatalf("the restore points of what runs on web2 = %+v", points)
	}
	p := points[0]
	if _, ok := p.Holds(blog); !ok {
		t.Error("the point doesn't hold the site")
	}
	dump, ok := p.Holds(blogdb)
	if !ok || dump.Dumps == "" {
		t.Errorf("the point holds the database as %+v", dump)
	}

	// Both come back on web2.
	writeOn(t, web2, siteDir(awaySlug, "blog"), map[string]string{"index.php": "blog v2 broke it"})
	r := te.restore(t, away, RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: blog}, {ID: blogdb}}, Replace: true}, owner(away))
	if r.Status.State != StateDone {
		t.Fatalf("the restore = %+v", r.Status)
	}
	if got := readOn(t, web2, siteDir(awaySlug, "blog")+"/index.php"); got != "blog v1" {
		t.Errorf("the site's index.php on web2 = %q", got)
	}
	if got := readOn(t, web2, loadedFrom(awaySlug, "blogdb")); got == "" || !strings.HasSuffix(got, dump.Dumps) {
		t.Errorf("the database on web2 was loaded from %q", got)
	}
	if te.exists(loadedFrom(awaySlug, "blogdb")) || te.exists(siteDir(awaySlug, "blog")) {
		t.Error("the restore wrote on the panel's own server")
	}
	// What the restore replaced was kept on web2 first.
	if err := te.m.syncRequests(ctx, te.Services); err != nil {
		t.Fatal(err)
	}
	before, err := te.m.records().Point(ctx, r.Status.Snapshot)
	if err != nil || before.Server != srv || len(before.Mounts) == 0 || before.Mounts[0].Server != string(srv) {
		t.Fatalf("the snapshot before the restore = %+v, %v", before, err)
	}
	if !existsOn(t, web2, before.Mounts[0].Path) {
		t.Errorf("the snapshot %s isn't on web2", before.Mounts[0].Path)
	}

	// The other account moves to web2 with its site. The local
	// destination doesn't reach it there; its backup offsite comes back
	// there.
	te.move(t, srv, scope.ID, shop)
	te.home(t, web2, slug)
	writeOn(t, web2, siteDir(slug, "shop"), map[string]string{"index.php": "shop v2 broke it"})
	te.write(t, siteDir(slug, "shop"), map[string]string{"index.php": "left on the panel's own server"})
	var local, far Point
	for _, p := range te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup}) {
		switch p.Destination {
		case here.ID:
			local = p
		case offsite.ID:
			far = p
		}
	}
	if local.ID == "" || far.ID == "" || local.Server != "" || far.Server != "" {
		t.Fatalf("the restore points of the panel's own server = %+v, %+v", local, far)
	}
	r = te.restore(t, scope, RestoreSpec{Point: local.ID, Resources: []RestoreResource{{ID: shop}}, Replace: true}, owner(scope))
	if r.Status.State != StateFailed || !strings.Contains(r.Status.Error, "Site shop runs on web2, and here keeps its backups on the panel's own server") {
		t.Errorf("restoring a site on web2 from here = %+v", r.Status)
	}
	r = te.restore(t, scope, RestoreSpec{Point: far.ID, Paths: []string{siteDir(slug, "shop")}, Replace: true}, owner(scope))
	if r.Status.State != StateDone {
		t.Fatalf("restoring the files of a site on web2 from offsite = %+v", r.Status)
	}
	if got := readOn(t, web2, siteDir(slug, "shop")+"/index.php"); got != "shop v1" {
		t.Errorf("the moved site's index.php on web2 = %q", got)
	}
	if got := te.read(t, siteDir(slug, "shop")+"/index.php"); got != "left on the panel's own server" {
		t.Errorf("a restore wrote on the panel's own server: %q", got)
	}
	if _, err := te.m.planImport(ctx, te.Services, scope, ImportRequest{Path: accountHome(slug) + "/shop.tar.zst"}); !ErrImportAway.Is(err) {
		t.Errorf("importing into an account on web2 = %v", err)
	}

	te.Remove(t, "backups", false)
	for _, p := range []string{before.Mounts[0].Path, PointsDir, WorkDir, resticDir()} {
		if existsOn(t, web2, p) {
			t.Errorf("removing the module left %s on web2", p)
		}
	}
}

// What runs on a server the panel can't reach isn't backed up, and the
// backup says why; the rest is.
func TestBackupOutOfReach(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	te.key(t)
	offsite := te.remote(t, "offsite")
	scope, _ := te.account(t)
	te.site(t, scope, "shop", map[string]string{"index.php": "shop v1"})
	gone := store.NewID("srv")
	away, _ := te.account(t)
	blog := te.site(t, away, "blog", map[string]string{"index.php": "blog v1"})
	te.move(t, gone, away.ID, blog)
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{offsite.ID}})

	rec := te.run(t, pol)
	if rec.Outcome != OutcomePartial || len(rec.Destinations) != 1 {
		t.Fatalf("the backup = %+v", rec)
	}
	d := rec.Destinations[0]
	if d.Snapshots != 1 || len(d.Problems) != 1 || !strings.Contains(d.Problems[0], string(gone)+" can't be reached") {
		t.Errorf("at offsite = %+v", d)
	}
	if got := te.points(t, PointFilter{Scopes: []store.Scope{away}}); len(got) != 0 {
		t.Errorf("restore points of what runs out of reach = %+v", got)
	}
}

// What of the server's runs on another server of the cluster is backed up
// there, apart: a backup of it isn't offered to restore the panel's own
// server from.
func TestServerBackupsLeaveOtherServersOut(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	te.m.panelState = fakePanel{}
	srv, web2 := te.standby(t, "web2")
	key := te.key(t)
	offsite := te.remote(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "server", Target: Target{Server: true}, Frequency: FrequencyDaily, Destinations: []store.ID{offsite.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	// A backup of the server's databases on web2, as a run takes them.
	if err := te.m.withRestic(ctx, te.Services, srv, web2); err != nil {
		t.Fatal(err)
	}
	writeOn(t, web2, stagingOf(store.ServerScope())+"/dumps/db", map[string]string{"dump.sql": "a dump"})
	repo, err := te.m.repoOf(ctx, te.Services, offsite.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Backup.Call(ctx, web2, BackupInput{
		Repo: repo, Paths: []string{stagingOf(store.ServerScope())}, Tags: runTags(pol.ID, store.ServerScope(), srv), Host: "web2",
	}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	backups, _, err := te.m.serverBackups(ctx, te.Services, ServerSource{Destination: offsite.Spec, Key: strings.ToLower(key)})
	if err != nil || len(backups) != 1 || backups[0].Host == "web2" {
		t.Errorf("server backups = %+v, %v", backups, err)
	}
}

// A restored panel puts back the data of what ran on its own server from
// the backups of the same run. What runs on the cluster's other servers
// is still there, and isn't put back over with what a backup took of it.
func TestServerRestoreLeavesOtherServersBe(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	srv, web2 := te.standby(t, "web2")
	te.key(t)
	offsite := te.remote(t, "offsite")
	scope, slug := te.account(t)
	te.site(t, scope, "shop", map[string]string{"index.php": "shop v1"})
	te.home(t, web2, slug)
	te.siteOn(t, scope, srv, web2, "blog", map[string]string{"index.php": "blog v1"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{offsite.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	if len(points) != 2 {
		t.Fatalf("restore points = %+v", points)
	}
	// The backup on web2 is the newer.
	for _, p := range points {
		if p.Server == srv {
			p.Time = p.Time.Add(time.Minute)
			if err := te.m.records().PutPoints(ctx, []Point{p}); err != nil {
				t.Fatal(err)
			}
		}
	}
	te.write(t, siteDir(slug, "shop"), map[string]string{"index.php": "shop v2"})
	writeOn(t, web2, siteDir(slug, "blog"), map[string]string{"index.php": "blog v2"})
	te.advance(time.Hour)
	marker, err := json.Marshal(ServerRestoreMarker{Snapshot: "0123abcd", Location: display(offsite.Spec), Time: te.clock(), Started: te.clock()})
	if err != nil {
		t.Fatal(err)
	}
	te.write(t, path.Dir(markerFile), map[string]string{path.Base(markerFile): string(marker)})

	te.m.finishServerRestore(ctx, te.Services)
	eventually(t, "the shop's data back", func() bool { return te.read(t, siteDir(slug, "shop")+"/index.php") == "shop v1" })
	restores, err := listAll(ctx, te.Store, Restore.Name(), nil)
	if err != nil || len(restores) != 1 {
		t.Fatalf("the restores = %+v, %v", restores, err)
	}
	// The job can put the data back before the reconcile that queued it
	// stores the restore's status, which names the job.
	st := statusOf(t, te, Restore, restores[0].ID, "the restore's job in its status", func(s RestoreStatus) bool { return s.Job != "" })
	te.wait(t, st.Job)
	if got := readOn(t, web2, siteDir(slug, "blog")+"/index.php"); got != "blog v2" {
		t.Errorf("the blog's index.php on web2 = %q", got)
	}
}

// An account's archive takes the data of what runs on another server of
// the cluster there and brings it into the archive on the panel's own
// server, leaving nothing behind.
func TestArchiveOnAnotherServer(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	srv, web2 := te.standby(t, "web2")
	te.key(t)
	scope, _ := te.accountOn(t, srv, web2)
	blog := te.siteOn(t, scope, srv, web2, "blog", map[string]string{"index.php": "blog v1"})
	arc := store.NewID(Archive.Info().Prefix)
	const files = "data/web/blog.example.com.tar.zst"
	te.archive.Exported(blog, capabilities.ArchiveExport{
		Items: []capabilities.ArchiveItem{{
			Type: capabilities.ItemSite, Key: "site:blog.example.com", Title: "blog", Resource: blog,
			Site: &capabilities.SiteItem{Domain: "blog.example.com", Runtime: "static"},
			Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}},
		}},
		Contents: []capabilities.ArchiveContent{{
			Type: capabilities.ContentFiles, Resource: blog, Item: "site:blog.example.com", Name: "files", Path: files, Format: capabilities.FormatTar,
		}},
		Steps: []agent.Step{
			agent.EnsureDir.Step(agent.EnsureDirInput{Path: path.Dir(archiveDir(arc) + "/" + files), Mode: 0o700, Parents: true}),
			agent.WriteFile.Step(agent.WriteFileInput{Path: archiveDir(arc) + "/" + files, Content: []byte("the blog's files"), Mode: 0o600}),
		},
	})
	te.MustApply(t, changeset.Request{Title: "Archive the account", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Archive.Name(), ID: arc, Scope: scope, Spec: modulestest.JSON(t, ArchiveSpec{Secrets: SecretsOmit}),
	}}})
	st := statusOf(t, te, Archive, arc, "the archive in its status", func(st ArchiveStatus) bool { return st.State == StateDone || st.State == StateFailed })
	if st.State != StateDone || len(st.Skipped) > 0 {
		t.Fatalf("the archive = %+v", st)
	}
	data, err := te.Machine.Backend().Files.ReadFile(ctx, archiveFile(arc), 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range unpackEntries(t, data) {
		got[e.name] = string(e.body)
	}
	if got[files] != "the blog's files" {
		t.Errorf("the archive holds %q at %s", got[files], files)
	}
	var man capabilities.ArchiveManifest
	if err := json.Unmarshal([]byte(got[capabilities.ManifestFile]), &man); err != nil || len(man.Contents) != 1 || man.Contents[0].Size != int64(len("the blog's files")) {
		t.Errorf("the manifest = %+v, %v", man, err)
	}
	if existsOn(t, web2, archiveDir(arc)) {
		t.Error("the archive left its directory on web2")
	}
}

// A snapshot schedule takes the snapshots of what runs on another server
// of the cluster there, as restore points of that server's: those it no
// longer keeps go there, a file comes back from one there, and deleting
// the schedule deletes them there.
func TestSnapshotsOnAnotherServer(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	srv, web2 := te.standby(t, "web2")
	scope, _ := te.account(t)
	te.site(t, scope, "shop", map[string]string{"index.php": "shop v1"})
	away, awaySlug := te.accountOn(t, srv, web2)
	te.siteOn(t, away, srv, web2, "blog", map[string]string{"index.php": "blog v1"})
	id := store.NewID(Schedule.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot hourly", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Schedule.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ScheduleSpec{Name: "hourly", Target: Target{AllAccounts: true}, Keep: Retention{Last: 1}}),
	}}})
	pointOf := func(scope store.Scope) Point {
		t.Helper()
		points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceSnapshot, Origin: id})
		if len(points) != 1 {
			t.Fatalf("the schedule keeps %+v", points)
		}
		return points[0]
	}
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	first := pointOf(away)
	if first.Server != srv || len(first.Mounts) == 0 {
		t.Fatalf("the snapshot of what runs on web2 = %+v", first)
	}
	for _, mt := range first.Mounts {
		if mt.Server != string(srv) || !existsOn(t, web2, mt.Path) || te.exists(mt.Path) {
			t.Errorf("the snapshot %+v isn't on web2 alone", mt)
		}
	}
	if p := pointOf(scope); p.Server != "" || len(p.Mounts) == 0 || !te.exists(p.Mounts[0].Path) {
		t.Errorf("the snapshot of what runs on the panel's own server = %+v", p)
	}

	te.advance(time.Hour)
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	for _, mt := range first.Mounts {
		if existsOn(t, web2, mt.Path) {
			t.Errorf("the snapshot %s stayed on web2 once the schedule no longer kept it", mt.Path)
		}
	}
	p := pointOf(away)
	writeOn(t, web2, siteDir(awaySlug, "blog"), map[string]string{"index.php": "broken"})
	r := te.restore(t, away, RestoreSpec{Point: p.ID, Paths: []string{siteDir(awaySlug, "blog") + "/index.php"}, Replace: true}, owner(away))
	if r.Status.State != StateDone || readOn(t, web2, siteDir(awaySlug, "blog")+"/index.php") != "blog v1" {
		t.Fatalf("the restore = %+v, index.php = %q", r.Status, readOn(t, web2, siteDir(awaySlug, "blog")+"/index.php"))
	}

	te.MustApply(t, changeset.Request{Title: "Delete hourly", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Schedule.Name(), ID: id}}})
	for _, mt := range p.Mounts {
		if existsOn(t, web2, mt.Path) {
			t.Errorf("the snapshot %s stayed on web2 after its schedule went", mt.Path)
		}
	}
	if left := te.points(t, PointFilter{Source: SourceSnapshot, Origin: id}); len(left) != 0 {
		t.Errorf("restore points of a deleted schedule: %+v", left)
	}
}

// While a server of the cluster is down, a snapshot schedule takes the
// other servers' snapshots and says what it went without. The snapshots
// it no longer keeps go, but those on that server, with their restore
// points, wait for it to answer again.
func TestSnapshotsWhileAServerIsDown(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	srv, web2 := te.unsteady("web2")
	scope, _ := te.account(t)
	te.site(t, scope, "shop", map[string]string{"index.php": "shop v1"})
	away, _ := te.accountOn(t, srv, web2)
	te.siteOn(t, away, srv, web2, "blog", map[string]string{"index.php": "blog v1"})
	id := store.NewID(Schedule.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot hourly", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Schedule.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ScheduleSpec{Name: "hourly", Target: Target{AllAccounts: true}, Keep: Retention{Last: 1}}),
	}}})
	pointOf := func(scope store.Scope) Point {
		t.Helper()
		points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceSnapshot, Origin: id})
		if len(points) != 1 {
			t.Fatalf("the schedule keeps %+v", points)
		}
		return points[0]
	}
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	first, firstHere := pointOf(away), pointOf(scope)

	web2.down.Store(true)
	te.advance(time.Hour)
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	statusOf(t, te, Schedule, id, "web2 in the schedule's error", func(st ScheduleStatus) bool { return strings.HasPrefix(st.Error, "web2: ") })
	for _, mt := range firstHere.Mounts {
		if te.exists(mt.Path) {
			t.Errorf("the snapshot %s the schedule no longer keeps stayed", mt.Path)
		}
	}
	if p := pointOf(scope); p.ID == firstHere.ID {
		t.Errorf("the panel's own server went without its new snapshot: %+v", p)
	}
	if p := pointOf(away); p.ID != first.ID {
		t.Errorf("web2 kept %+v rather than its first snapshot", p)
	}

	web2.down.Store(false)
	te.advance(time.Hour)
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	statusOf(t, te, Schedule, id, "the schedule without an error", func(st ScheduleStatus) bool { return st.Error == "" })
	for _, mt := range first.Mounts {
		if existsOn(t, web2, mt.Path) {
			t.Errorf("the snapshot %s stayed on web2 once it answered again", mt.Path)
		}
	}
	if p := pointOf(away); p.ID == first.ID || len(p.Mounts) == 0 {
		t.Errorf("web2's snapshot = %+v", p)
	}
}

// A replication sends what runs on another server of the cluster from
// there to the standby, which keeps those copies apart from the panel's
// own server's; deleting it deletes them, and the snapshot on that server
// the next copy would have been sent from.
func TestReplicationFromAnotherServer(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	srv, web2 := te.standby(t, "web2")
	to, standbyAgent := te.standby(t, "web3")
	scope, _ := te.account(t)
	te.site(t, scope, "shop", map[string]string{"index.php": "shop v1"})
	away, _ := te.accountOn(t, srv, web2)
	te.siteOn(t, away, srv, web2, "blog", map[string]string{"index.php": "blog v1"})
	id := store.NewID(Replication.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Replicate", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Replication.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ReplicationSpec{Name: "standby", To: to, Target: Target{AllAccounts: true}}),
	}}})
	te.actionJob(t, Replication.Name(), "replicate", id)
	st := statusOf(t, te, Replication, id, "the copies in the replication's status", func(st ReplicationStatus) bool {
		return !st.Last.IsZero() && len(st.Subvolumes) == 2 && st.Error == ""
	})
	var fromWeb2 ReplicaState
	for _, s := range st.Subvolumes {
		if s.Server == srv {
			fromWeb2 = s
		}
	}
	if fromWeb2.Copy == "" || !existsOn(t, web2, fromWeb2.Copy) || te.exists(fromWeb2.Copy) {
		t.Fatalf("the snapshot on web2 the next copy goes from = %+v", fromWeb2)
	}
	facts, _, err := factsOf[replicationFacts](ctx, te.m.records(), id)
	if err != nil || facts.Dir == "" || facts.dirOf(srv) == "" || facts.Dir == facts.dirOf(srv) {
		t.Fatalf("where the standby keeps the copies: %+v, %v", facts, err)
	}
	for _, dir := range facts.allDirs() {
		list, err := agent.ListDir.Call(ctx, standbyAgent, agent.PathInput{Path: dir}, agent.CallOptions{})
		if err != nil || len(list.Entries) != 1 {
			t.Errorf("the standby keeps %+v in %s: %v", list.Entries, dir, err)
		}
	}

	te.MustApply(t, changeset.Request{Title: "Stop replicating", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Replication.Name(), ID: id}}})
	if existsOn(t, web2, fromWeb2.Copy) {
		t.Errorf("the snapshot %s stayed on web2 after its replication went", fromWeb2.Copy)
	}
	for _, dir := range facts.allDirs() {
		if existsOn(t, standbyAgent, dir) {
			t.Errorf("the standby kept %s after the replication went", dir)
		}
	}
}

// older is the agent of a server that isn't upgraded since the panel was: the
// Racksail there has another release of everything.
type older struct{ *agent.Local }

func (o older) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if op == agent.InstallArchive.Name() {
		return nil, agent.ErrInvalidInput.New("op", op, "reason", "only an archive Racksail pins for it is unpacked there")
	}
	return o.Local.Call(ctx, op, input, opts)
}

// A server of the cluster is upgraded after the panel. What runs there is
// backed up and restored in between too, with the restic it has, and where it
// has none the run says why that can't be.
func TestBackupsOnAServerWithAnOlderRacksail(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	m, addr := newMachine(), te.nextAddress()
	te.lan.Join(addr.String(), m)
	web2 := older{agent.NewLocal(m.Backend(), quiet)}
	te.answers(web2, m)
	srv := te.join("web2", addr, web2)
	te.key(t)
	offsite := te.remote(t, "offsite")
	scope, slug := te.accountOn(t, srv, web2)
	te.siteOn(t, scope, srv, web2, "blog", map[string]string{"index.php": "blog v1"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{offsite.ID}})

	want := slug + ": web2 runs an older Racksail than the panel and has no restic yet, so nothing is backed up or restored there until it is upgraded."
	if rec := te.run(t, pol); len(rec.Destinations) != 1 || rec.Destinations[0].Snapshots != 0 || !slices.Equal(rec.Destinations[0].Problems, []string{want}) {
		t.Errorf("without restic there, the backup = %+v", rec)
	}

	a, err := resticArchive("amd64")
	if err != nil {
		t.Fatal(err)
	}
	a.Dest = resticDir()
	if _, err := agent.InstallArchive.Call(ctx, web2.Local, agent.InstallArchiveInput{Archive: *a}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("with the restic it has, the backup = %+v", rec)
	}
	points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	if len(points) != 1 || points[0].Server != srv {
		t.Fatalf("restore points = %+v", points)
	}
	file := siteDir(slug, "blog")
	writeOn(t, web2, file, map[string]string{"index.php": "blog v2"})
	if r := te.restore(t, scope, RestoreSpec{Point: points[0].ID, Paths: []string{file}, Replace: true}, owner(scope)); r.Status.State != StateDone {
		t.Errorf("the restore = %+v", r.Status)
	}
	if got := readOn(t, web2, file+"/index.php"); got != "blog v1" {
		t.Errorf("the restored site says %q", got)
	}
}
