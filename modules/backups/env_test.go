package backups

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/netip"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

var ctx = context.Background()

// siteSpec is a site, as far as the tests need one: a directory of an
// account's that holds its files.
type siteSpec struct {
	Name string `json:"name" doc:"The site's name"`
	// Note is a setting that isn't data, which restores put back.
	Note string `json:"note,omitempty" doc:"A note about the site"`
}

type siteStatus struct {
	store.Status
}

// siteKind stands in for the web module's sites, whose data is their
// directory, its cache left out.
var siteKind = store.Define[siteSpec, siteStatus](store.KindInfo{
	Name: "web.site", Prefix: "tsite", Scope: store.ScopeAccount, Title: "Site", Plural: "sites", Description: "A site the tests make.",
	UI: store.UIHints{TitleField: "name"},
})

// dbSpec is a database, whose data is a dump, and files beside it when it has
// any, as a mailbox does.
type dbSpec struct {
	Name  string `json:"name" doc:"The database's name"`
	Files bool   `json:"files,omitempty" doc:"Whether it has files of its own"`
}

type dbStatus struct {
	store.Status
}

// dbKind stands in for the databases module's databases.
var dbKind = store.Define[dbSpec, dbStatus](store.KindInfo{
	Name: "databases.database", Prefix: "tdb", Scope: store.ScopeAccount, Title: "Database", Plural: "databases", Description: "A database the tests make.",
	UI: store.UIHints{TitleField: "name"},
})

// planSpec is a hosting plan, as far as the tests need one.
type planSpec struct {
	Name string `json:"name" doc:"The plan's name"`
}

type planStatus struct {
	store.Status
}

// planKind stands in for the hosting module's plans, whose accounts
// policies can take.
var planKind = store.Define[planSpec, planStatus](store.KindInfo{
	Name: capabilities.PlanKind, Prefix: "tplan", Scope: store.ScopeServer, Title: "Hosting plan", Plural: "plans", Description: "A plan the tests make.",
	UI: store.UIHints{TitleField: "name"},
})

const fakeHostingManifest = `id: hosting
name: Hosting
description: Puts accounts on plans in the backups' tests.
version: 0.0.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}
upstream: []
capabilities: {provides: [hosting.plans, hosting.usage]}
`

// fakeHosting keeps plans, puts accounts on them as the tests say, and
// measures the space their files take.
type fakeHosting struct {
	modules.Base
	plans *capabilitiestest.Plans
	disk  *diskUsage
}

func (fakeHosting) Kinds() []store.Kind { return []store.Kind{planKind} }

func (h fakeHosting) Capabilities(*modules.Services) []capabilities.Provision {
	return []capabilities.Provision{capabilities.Plans.Provide(h.plans), capabilities.Usage.Provide(h.disk)}
}

const fakeWebManifest = `id: web
name: Web
description: Keeps sites in the backups' tests.
version: 0.0.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}
upstream: []
capabilities: {provides: [accounts.archive]}
`

const fakeDatabasesManifest = `id: databases
name: Databases
description: Keeps databases in the backups' tests.
version: 0.0.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}
upstream: []
`

// slugOf reads an account's slug through the store.
func slugOf(ctx context.Context, rd store.Reader, scope store.Scope) string {
	acct, err := account.Kind.Get(ctx, rd, scope.ID)
	if err != nil {
		return ""
	}
	return acct.Spec.Slug
}

// siteDir is where a site's files are.
func siteDir(slug, name string) string { return accountHome(slug) + "/sites/" + name }

// fakeWeb keeps sites: their data is their directory, and each is an item
// of an account's archive.
type fakeWeb struct {
	modules.Base
	archive  *capabilitiestest.Archive
	st       func() store.Reader
	caps     func() *capabilities.Registry
	pauses   *pauses
	programs *programs
}

// pauses has sites pause for snapshots, once a test turns it on, as apps do.
type pauses struct {
	mu sync.Mutex
	on bool
	// before is told which site is about to pause.
	before func(ctx context.Context, name string)
}

func (p *pauses) turnOn(before func(ctx context.Context, name string)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.on, p.before = true, before
}

// programs has sites run a program, once a test turns it on, as apps do. It
// has the site's files open, and may write elsewhere too.
type programs struct {
	mu sync.Mutex
	on bool
	// writes are the directories sites' programs write to besides their own,
	// by the sites' names.
	writes map[string][]string
	// reads are the directories they only read, by the sites' names.
	reads map[string][]string
	// needs are the databases they work with, by the sites' names.
	needs map[string][]store.ID
	// restored is told whose files a restore put back.
	restored func(name string) error
	// stopped are the sites whose programs a person stopped.
	stopped map[string]bool
}

func (p *programs) turnOn(writes map[string][]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.on, p.writes, p.stopped = true, writes, map[string]bool{}
}

// shows has sites' programs show what is in some directories, by the sites'
// names.
func (p *programs) shows(reads map[string][]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads = reads
}

// needsData has sites' programs work with some databases, by the sites' names.
func (p *programs) needsData(needs map[string][]store.ID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.needs = needs
}

// setRight has a test told whose files a restore put back.
func (p *programs) setRight(restored func(name string) error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.restored = restored
}

// stop is a person stopping a site's program, whose reconcile does it.
func (p *programs) stop(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped[name] = true
}

// runs is whether a site's program should run, and whether sites have any.
func (p *programs) runs(name string) (runs, any bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.on && !p.stopped[name], p.on
}

// runningFile is there for as long as a site's program runs, and isn't among
// its files.
func runningFile(slug, name string) string { return accountHome(slug) + "/running-" + name }

// start starts a site's program, and stop stops it.
func (p *programs) startStep(slug, name string) agent.Step {
	return agent.WriteFile.Titled("Start "+name, agent.WriteFileInput{Path: runningFile(slug, name), Mode: 0o600})
}

func (p *programs) stopStep(slug, name string) agent.Step {
	return agent.RemovePath.Titled("Stop "+name, agent.RemovePathInput{Path: runningFile(slug, name)})
}

// unknownSite is a site whose folder can't be told, and homelessSite one that
// has none.
const (
	unknownSite  = "unknown"
	homelessSite = "homeless"
)

// pausedFile is among a site's files for as long as it is paused.
const pausedFile = "paused"

func (fakeWeb) Kinds() []store.Kind { return []store.Kind{siteKind} }

func (w fakeWeb) Backups() []modules.Backup {
	return []modules.Backup{{
		Kind: siteKind.Name(), Exclude: []string{"cache"},
		Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
			s, err := siteKind.Decode(r)
			if err != nil {
				return nil, err
			}
			switch s.Spec.Name {
			case unknownSite:
				return nil, i18n.ErrNotFound.New("what", "The site's folder")
			case homelessSite:
				return nil, nil
			}
			return []string{siteDir(slugOf(ctx, w.st(), r.Scope), s.Spec.Name)}, nil
		},
		Quiesce: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) {
			return w.control(ctx, r, func(name, file string) agent.Step {
				return agent.WriteFile.Titled("Pause "+name, agent.WriteFileInput{Path: file, Mode: 0o600})
			}, true)
		},
		Resume: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) {
			return w.control(ctx, r, func(name, file string) agent.Step {
				return agent.RemovePath.Titled("Have "+name+" go on", agent.RemovePathInput{Path: file})
			}, false)
		},
		Stop: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) {
			return w.program(ctx, r, w.programs.stopStep)
		},
		Start: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) {
			return w.program(ctx, r, w.programs.startStep)
		},
		Uses: func(ctx context.Context, r *store.Resource) ([]string, error) {
			s, err := siteKind.Decode(r)
			if err != nil {
				return nil, err
			}
			w.programs.mu.Lock()
			defer w.programs.mu.Unlock()
			return w.programs.writes[s.Spec.Name], nil
		},
		Reads: func(ctx context.Context, r *store.Resource) ([]string, error) {
			s, err := siteKind.Decode(r)
			if err != nil {
				return nil, err
			}
			w.programs.mu.Lock()
			defer w.programs.mu.Unlock()
			return w.programs.reads[s.Spec.Name], nil
		},
		Needs: func(ctx context.Context, r *store.Resource) ([]store.ID, error) {
			s, err := siteKind.Decode(r)
			if err != nil {
				return nil, err
			}
			w.programs.mu.Lock()
			defer w.programs.mu.Unlock()
			return w.programs.needs[s.Spec.Name], nil
		},
		Restored: func(ctx context.Context, r *store.Resource) error {
			s, err := siteKind.Decode(r)
			if err != nil {
				return err
			}
			w.programs.mu.Lock()
			restored := w.programs.restored
			w.programs.mu.Unlock()
			if restored == nil {
				return nil
			}
			return restored(s.Spec.Name)
		},
	}}
}

// program is a step for a site's program, none for one that a person
// stopped.
func (w fakeWeb) program(ctx context.Context, r *store.Resource, step func(slug, name string) agent.Step) ([]agent.Step, error) {
	s, err := siteKind.Decode(r)
	if err != nil {
		return nil, err
	}
	if runs, _ := w.programs.runs(s.Spec.Name); !runs {
		return nil, nil
	}
	return []agent.Step{step(slugOf(ctx, w.st(), r.Scope), s.Spec.Name)}, nil
}

func (w fakeWeb) control(ctx context.Context, r *store.Resource, step func(name, file string) agent.Step, pause bool) ([]agent.Step, error) {
	w.pauses.mu.Lock()
	on, before := w.pauses.on, w.pauses.before
	w.pauses.mu.Unlock()
	if !on {
		return nil, nil
	}
	s, err := siteKind.Decode(r)
	if err != nil {
		return nil, err
	}
	if pause && before != nil {
		before(ctx, s.Spec.Name)
	}
	return []agent.Step{step(s.Spec.Name, siteDir(slugOf(ctx, w.st(), r.Scope), s.Spec.Name)+"/"+pausedFile)}, nil
}

func (w fakeWeb) Capabilities(*modules.Services) []capabilities.Provision {
	return []capabilities.Provision{capabilities.Archive.Provide(siteArchive{w.archive})}
}

// siteArchive is the web module's part of the portable archive in the
// tests: the fake's, which also makes again each site it imports, and
// writes where each site's data was found once the import's job unpacked
// it, as importedFrom says.
type siteArchive struct{ *capabilitiestest.Archive }

// importedFrom is where an imported site says where its data was.
func importedFrom(slug, name string) string { return accountHome(slug) + "/imported-" + name }

func (a siteArchive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	plan, err := a.Archive.Import(ctx, rd, req)
	if err != nil {
		return plan, err
	}
	for _, it := range req.Items {
		if _, ok := plan.IDs[it.Key]; !ok || it.Site == nil {
			continue
		}
		id := store.NewID(siteKind.Info().Prefix)
		plan.IDs[it.Key] = id
		name := strings.TrimSuffix(it.Site.Domain, ".example.com")
		plan.Changes = append(plan.Changes, changeset.Change{
			Op: changeset.OpCreate, Kind: siteKind.Name(), ID: id, Scope: req.Scope, Spec: mustJSON(siteSpec{Name: name}),
		})
		for _, d := range req.Data {
			if d.Item == it.Key {
				plan.Steps = append(plan.Steps, agent.WriteFile.Step(agent.WriteFileInput{
					Path: importedFrom(slugOf(ctx, rd, req.Scope), name), Content: []byte(d.Path), Mode: 0o600,
				}))
			}
		}
	}
	return plan, nil
}

// Restore puts a site's settings back as the backup has them, where
// they changed and the restore replaces what is there.
func (a siteArchive) Restore(ctx context.Context, rd store.Reader, req capabilities.ArchiveRestore) ([]changeset.Change, error) {
	held, ok := req.Resources[req.Resource.ID]
	if !ok || !req.Replace {
		return nil, nil
	}
	var was, is siteSpec
	if err := json.Unmarshal(held.Spec, &was); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(req.Resource.Spec, &is); err != nil {
		return nil, err
	}
	if was == is {
		return nil, nil
	}
	return []changeset.Change{{Op: changeset.OpUpdate, Kind: siteKind.Name(), ID: req.Resource.ID, Scope: req.Resource.Scope, Spec: mustJSON(was)}}, nil
}

// fakeDatabases keeps databases, which are dumped to a file and loaded
// back by writing what the dump held where the tests look.
type fakeDatabases struct {
	modules.Base
	st    func() store.Reader
	loads *loads
}

// loads tells a test which database a restore is about to load.
type loads struct {
	mu     sync.Mutex
	before func(ctx context.Context, name string)
}

func (l *loads) turnOn(before func(ctx context.Context, name string)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.before = before
}

func (l *loads) load(ctx context.Context, name string) {
	l.mu.Lock()
	before := l.before
	l.mu.Unlock()
	if before != nil {
		before(ctx, name)
	}
}

func (fakeDatabases) Kinds() []store.Kind { return []store.Kind{dbKind} }

// loadedFrom is where loading a database's dump says what it loaded.
func loadedFrom(slug, name string) string { return accountHome(slug) + "/loaded-" + name }

// filesOf is where the files of a database that has any are.
func filesOf(slug, name string) string { return accountHome(slug) + "/files-" + name }

func (d fakeDatabases) Backups() []modules.Backup {
	return []modules.Backup{{
		Kind: dbKind.Name(),
		Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
			db, err := dbKind.Decode(r)
			if err != nil || !db.Spec.Files {
				return nil, err
			}
			return []string{filesOf(slugOf(ctx, d.st(), r.Scope), db.Spec.Name)}, nil
		},
		Dump: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
			db, err := dbKind.Decode(r)
			if err != nil {
				return nil, err
			}
			return []agent.Step{agent.WriteFile.Step(agent.WriteFileInput{Path: dir + "/dump.sql", Content: []byte("dump of " + db.Spec.Name), Mode: 0o600})}, nil
		},
		Restore: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
			db, err := dbKind.Decode(r)
			if err != nil {
				return nil, err
			}
			d.loads.load(ctx, db.Spec.Name)
			slug := slugOf(ctx, d.st(), r.Scope)
			return []agent.Step{agent.WriteFile.Step(agent.WriteFileInput{Path: loadedFrom(slug, db.Spec.Name), Content: []byte(dir), Mode: 0o600})}, nil
		},
	}}
}

// testEnv is a panel with the backups module on, sites and databases to
// back up, hosting plans, a cluster and a clock the tests move.
type testEnv struct {
	*modulestest.Env
	m       *Module
	plans   *capabilitiestest.Plans
	disk    *diskUsage
	cluster *capabilitiestest.Cluster
	archive *capabilitiestest.Archive
	pauses  *pauses
	runs    *programs
	loads   *loads
	// lan is the network of the panel's own server, which the servers
	// that join the cluster join too.
	lan *sim.LAN

	mu   sync.Mutex
	now  time.Time
	uids int
	// joined counts the servers that joined the cluster.
	joined int
	// machines are the simulated servers that joined, by their agents.
	machines map[agent.Client]*sim.Machine
}

func newEnv(t *testing.T) *testEnv { return newEnvWith(t, nil) }

// newEnvWith is newEnv with storage pools, which a stand-in of the storage
// module provides when storage isn't nil.
func newEnvWith(t *testing.T, storage *capabilitiestest.Storage) *testEnv {
	t.Helper()
	te := &testEnv{m: New(), plans: capabilitiestest.NewPlans(), disk: &diskUsage{}, archive: capabilitiestest.NewArchive([]string{siteKind.Name()}, capabilities.ItemSite),
		pauses: &pauses{}, runs: &programs{}, loads: &loads{}, now: time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)}
	te.m.now, te.m.poolsWithin, te.m.lastMoment = te.clock, 0, 0
	var st store.Reader
	read := func() store.Reader { return st }
	web := fakeWeb{Base: modules.NewBase([]byte(fakeWebManifest)), archive: te.archive, st: read, pauses: te.pauses, programs: te.runs,
		caps: func() *capabilities.Registry { return te.Services.Capabilities }}
	dbs := fakeDatabases{Base: modules.NewBase([]byte(fakeDatabasesManifest)), st: read, loads: te.loads}
	machine := newMachine()
	te.lan = sim.NewLAN()
	te.lan.Join("10.0.0.1", machine)
	te.cluster = capabilitiestest.NewCluster(capabilities.ClusterServer{Name: "panel", Online: true}, agent.NewLocal(machine.Backend(), quiet))
	pools := modulestest.StandIn("storage")
	if storage != nil {
		pools = modulestest.StandIn("storage", capabilities.Storage.Provide(storage))
	}
	te.Env = modulestest.New(t, modulestest.Options{Machine: machine},
		pools, fakeHosting{Base: modules.NewBase([]byte(fakeHostingManifest)), plans: te.plans, disk: te.disk},
		modulestest.StandIn("cluster", capabilities.Servers.Provide(te.cluster)), web, dbs, te.m)
	st = te.Store
	// The reconcile queue runs as in the panel, for what is reconciled
	// when something it depends on changes, such as the destinations once
	// the backup key is replaced.
	queue, stop := context.WithCancel(context.Background())
	go te.Runner.Run(queue, time.Hour)
	t.Cleanup(stop)
	// Hosting plans hold accounts' backups back; the tests that need the
	// cluster turn it on themselves.
	on := []string{"web", "databases", "hosting", "backups"}
	if storage != nil {
		on = append(on, "storage")
	}
	for _, id := range on {
		te.TurnOn(t, id)
	}
	t.Cleanup(func() { _ = te.m.Stop(context.Background()) })
	return te
}

// diskUsage measures the space accounts' files take, as the hosting
// module does, at what the tests set.
type diskUsage struct {
	mu   sync.Mutex
	used map[store.ID]int64
}

func (d *diskUsage) set(acct store.ID, used int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.used == nil {
		d.used = map[store.ID]int64{}
	}
	d.used[acct] = used
}

func (d *diskUsage) Meters() []capabilities.UsageMeter {
	return []capabilities.UsageMeter{{Name: diskMeter, Title: "Disk space", Unit: capabilities.UsageBytes}}
}

func (d *diskUsage) Usage(_ context.Context, _ store.Reader, acct store.ID) ([]capabilities.UsageMeasurement, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return []capabilities.UsageMeasurement{{Meter: diskMeter, Value: d.used[acct], At: time.Now()}}, nil
}

// newMachine is a simulated server.
func newMachine() *sim.Machine { return sim.New(sim.Options{}) }

// quiet is a logger that keeps what it is told to itself.
var quiet = slog.New(slog.DiscardHandler)

func (te *testEnv) clock() time.Time {
	te.mu.Lock()
	defer te.mu.Unlock()
	return te.now
}

// advance moves the module's clock.
func (te *testEnv) advance(d time.Duration) {
	te.mu.Lock()
	defer te.mu.Unlock()
	te.now = te.now.Add(d)
}

// key makes the backup key through the key ceremony and returns it.
func (te *testEnv) key(t *testing.T) string {
	t.Helper()
	key, _ := te.keyChange(t)
	return key
}

// keyChange is key with the change set that kept the key.
func (te *testEnv) keyChange(t *testing.T) (string, *changeset.ChangeSet) {
	t.Helper()
	actor := te.Admin.String()
	id, cer, err := te.m.ceremonies.begin(actor, te.clock())
	if err != nil {
		t.Fatal(err)
	}
	key, err := te.m.ceremonies.take(id, actor, strings.ToLower(strings.ReplaceAll(cer.Key, "-", " ")), te.clock())
	if err != nil {
		t.Fatal(err)
	}
	req, err := te.m.keyRequest(ctx, te.Services, key)
	if err != nil {
		t.Fatal(err)
	}
	return key, te.MustApply(t, req)
}

// destination makes a local destination in its own directory.
func (te *testEnv) destination(t *testing.T, name string) *store.Object[DestinationSpec, DestinationStatus] {
	t.Helper()
	id := store.NewID(Destination.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Add " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Destination.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, DestinationSpec{Name: name, Type: TypeLocal}),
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

// idleQueue waits until the reconcile queue has nothing to do but what
// waits for a later time, as a retry does. A destination that was just made
// or moved to another key may be in it again, as the backup key's count of
// its destinations asks for those it doesn't find on it yet, and that would
// make a repository in the place of one a test takes away.
func (te *testEnv) idleQueue(t *testing.T) {
	t.Helper()
	eventually(t, "the reconcile queue to have nothing to do", func() bool {
		st := te.Runner.Stats()
		return st.Resyncs > 0 && st.Queued == st.Waiting && st.Running == 0
	})
}

// policy makes a policy.
func (te *testEnv) policy(t *testing.T, spec PolicySpec) *store.Object[PolicySpec, PolicyStatus] {
	t.Helper()
	id := store.NewID(Policy.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Add " + spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Policy.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
	}}})
	p, err := Policy.Get(ctx, te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// account opens an account whose directory is a subvolume of its own,
// as the accounts' area has them.
func (te *testEnv) account(t *testing.T) (store.Scope, string) {
	t.Helper()
	scope := te.Account(t)
	slug := slugOf(ctx, te.Store, scope)
	te.home(t, te.Agent, slug)
	return scope, slug
}

// home makes an account's user and group, and its directory as a
// subvolume of its own, on the server client reaches.
func (te *testEnv) home(t *testing.T, client agent.Client, slug string) {
	t.Helper()
	te.mu.Lock()
	te.uids++
	uid := system.AccountUIDMin + te.uids
	te.mu.Unlock()
	if _, err := agent.EnsureGroup.Call(ctx, client, agent.EnsureGroupInput{Name: slug, GID: uid}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.EnsureUser.Call(ctx, client, agent.EnsureUserInput{Name: slug, UID: uid, GID: uid, Home: accountHome(slug)}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// Hosting makes an account's directory a subvolume of its own when it
	// sets the account's quota; these tests run without hosting.
	if err := te.machineOf(t, client).Backend().Btrfs.CreateSubvolume(ctx, accountHome(slug)); err != nil {
		t.Fatal(err)
	}
}

// site makes a site with files.
func (te *testEnv) site(t *testing.T, scope store.Scope, name string, files map[string]string) store.ID {
	t.Helper()
	id := store.NewID(siteKind.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Add " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: siteKind.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, siteSpec{Name: name}),
	}}})
	te.write(t, siteDir(slugOf(ctx, te.Store, scope), name), files)
	return id
}

// plan makes a hosting plan and returns what it gives the accounts on it,
// backing them up as backups says, which the tests put accounts on with
// te.plans.Put.
func (te *testEnv) plan(t *testing.T, name string, backups capabilities.PlanBackups) capabilities.AccountPlan {
	t.Helper()
	id := store.NewID(planKind.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Add " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: planKind.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, planSpec{Name: name}),
	}}})
	return capabilities.AccountPlan{ID: id, Name: name, Backups: backups}
}

// database makes a database.
func (te *testEnv) database(t *testing.T, scope store.Scope, name string) store.ID {
	t.Helper()
	return te.databaseOf(t, scope, dbSpec{Name: name})
}

func (te *testEnv) databaseOf(t *testing.T, scope store.Scope, spec dbSpec) store.ID {
	t.Helper()
	id := store.NewID(dbKind.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Add " + spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: dbKind.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, spec),
	}}})
	return id
}

// write writes files below a directory.
func (te *testEnv) write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	writeOn(t, te.Agent, dir, files)
}

// writeOn writes files below a directory of the server client reaches.
func writeOn(t *testing.T, client agent.Client, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := path.Join(dir, name)
		if _, err := agent.EnsureDir.Call(ctx, client, agent.EnsureDirInput{Path: path.Dir(p), Mode: 0o755, Parents: true}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := agent.WriteFile.Call(ctx, client, agent.WriteFileInput{Path: p, Content: []byte(content), Mode: 0o644}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

// read reads a file of the server, empty when it isn't there.
func (te *testEnv) read(t *testing.T, p string) string {
	t.Helper()
	data, err := te.Machine.Backend().Files.ReadFile(ctx, p, 0)
	if err != nil {
		return ""
	}
	return string(data)
}

// exists reports whether a path is on the server.
func (te *testEnv) exists(p string) bool {
	_, err := te.Machine.Backend().Files.Stat(ctx, p)
	return err == nil
}

// run runs a policy now and waits for it, returning how it went.
func (te *testEnv) run(t *testing.T, pol *store.Object[PolicySpec, PolicyStatus]) RunRecord {
	t.Helper()
	cs := te.MustApply(t, changeset.Request{Title: "Back up " + pol.Spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpAction, Action: "run", Kind: Policy.Name(), ID: pol.ID,
	}}})
	var out RunOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Job == "" {
		t.Fatalf("running %s = %s, %v", pol.Spec.Name, cs.Changes[0].Output, err)
	}
	return te.runOf(t, out.Job)
}

// runOf waits for a backup's job and returns its record.
func (te *testEnv) runOf(t *testing.T, job store.ID) RunRecord {
	t.Helper()
	j := te.wait(t, job)
	var args runArgs
	if err := json.Unmarshal(j.Args, &args); err != nil {
		t.Fatal(err)
	}
	rec, err := te.m.records().Run(ctx, args.Run)
	if err != nil {
		t.Fatalf("the record of %s: %v (job %s %v)", job, err, j.State, j.Error)
	}
	return rec
}

// wait waits for a job to end.
func (te *testEnv) wait(t *testing.T, id store.ID) *jobs.Job {
	t.Helper()
	c, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	j, err := te.Queue.Wait(c, id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// points lists restore points.
func (te *testEnv) points(t *testing.T, f PointFilter) []Point {
	t.Helper()
	f.Limit = maxPage
	list, _, err := te.m.records().Points(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// restore makes a restore and waits for it to end.
func (te *testEnv) restore(t *testing.T, scope store.Scope, spec RestoreSpec, actor *auth.Actor) *store.Object[RestoreSpec, RestoreStatus] {
	t.Helper()
	id := store.NewID(Restore.Info().Prefix)
	te.MustApply(t, changeset.Request{Actor: actor, Title: "Restore", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Restore.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, spec),
	}}})
	obj, err := Restore.Get(ctx, te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Status.Job == "" || obj.Status.State == "" {
		t.Fatalf("the restore started no job: %+v", obj.Status)
	}
	te.wait(t, obj.Status.Job)
	// The restore's status shows what its job recorded once it is
	// reconciled again.
	eventually(t, "the restore's end in its status", func() bool {
		obj, err = Restore.Get(ctx, te.Store, id)
		return err == nil && (obj.Status.State == StateDone || obj.Status.State == StateFailed)
	})
	return obj
}

// statusOf waits for a resource's status to show what its jobs recorded.
func statusOf[S, T any](t *testing.T, te *testEnv, kind *store.KindOf[S, T], id store.ID, what string, ok func(T) bool) T {
	t.Helper()
	var st T
	eventually(t, what, func() bool {
		obj, err := kind.Get(ctx, te.Store, id)
		if err != nil {
			return false
		}
		st = obj.Status
		return ok(st)
	})
	return st
}

// owner is an account's owner.
func owner(scope store.Scope) *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
}

// standby joins a server of its own to the cluster, whose agent the tests
// reach as the panel would.
func (te *testEnv) standby(t *testing.T, name string) (store.ID, *agent.Local) {
	t.Helper()
	m := newMachine()
	addr := te.nextAddress()
	// On the panel's network it reaches the same remote destinations as
	// the panel's own server.
	te.lan.Join(addr.String(), m)
	client := agent.NewLocal(m.Backend(), quiet)
	te.answers(client, m)
	return te.join(name, addr, client), client
}

// answers records the simulated server an agent answers for.
func (te *testEnv) answers(client agent.Client, m *sim.Machine) {
	te.mu.Lock()
	defer te.mu.Unlock()
	if te.machines == nil {
		te.machines = map[agent.Client]*sim.Machine{}
	}
	te.machines[client] = m
}

// machineOf is the simulated server an agent answers for.
func (te *testEnv) machineOf(t *testing.T, client agent.Client) *sim.Machine {
	t.Helper()
	if client == te.Agent {
		return te.Machine
	}
	te.mu.Lock()
	defer te.mu.Unlock()
	m, ok := te.machines[client]
	if !ok {
		t.Fatal("no simulated server answers to the agent")
	}
	return m
}

// nextAddress is where the next server to join the cluster is reached:
// the panel's own server is at 10.0.0.1, and the others follow it.
func (te *testEnv) nextAddress() netip.Addr {
	te.mu.Lock()
	defer te.mu.Unlock()
	te.joined++
	return netip.AddrFrom4([4]byte{10, 0, 0, byte(1 + te.joined)})
}

// join joins a server at an address to the cluster with the agent that
// answers for it.
func (te *testEnv) join(name string, addr netip.Addr, client agent.Client) store.ID {
	id := store.NewID("srv")
	te.cluster.Join(capabilities.ClusterServer{ID: id, Name: name, Address: addr, Online: true}, client)
	return id
}

// mustJSON encodes a spec for a change.
func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

// eventually waits for a condition the reconcile queue brings about.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s didn't happen", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// fakePanel stands in for the panel's state, which a backup of the server
// holds.
type fakePanel struct{ statePanel }

func (fakePanel) Save(ctx context.Context, w io.Writer) error {
	_, err := io.WriteString(w, "the panel's state")
	return err
}

// siteReconciler removes a deleted site's files, as the web module does,
// which the change pipeline snapshots first. One left paused goes on, and its
// program runs unless it waits for its data, as an app does.
type siteReconciler struct{ web fakeWeb }

func (r siteReconciler) Plan(ctx context.Context, s *store.Object[siteSpec, siteStatus], req reconcile.Request) (reconcile.Plan, error) {
	slug := slugOf(ctx, req.Read, s.Scope)
	dir := siteDir(slug, s.Spec.Name)
	var steps []agent.Step
	runs, any := r.web.programs.runs(s.Spec.Name)
	if any && (s.Deleted() || !runs) {
		steps = append(steps, r.web.programs.stopStep(slug, s.Spec.Name))
	}
	if s.Deleted() {
		return reconcile.Plan{Steps: append(steps, agent.RemovePath.Step(agent.RemovePathInput{Path: dir, Recursive: true}))}, nil
	}
	r.web.pauses.mu.Lock()
	defer r.web.pauses.mu.Unlock()
	if r.web.pauses.on {
		steps = append(steps, agent.RemovePath.Step(agent.RemovePathInput{Path: dir + "/" + pausedFile}))
	}
	if runs {
		waits, err := capabilities.AwaitsData(ctx, r.web.caps(), req.Read, s.ID)
		if err != nil {
			return reconcile.Plan{}, err
		}
		if !waits {
			steps = append(steps, r.web.programs.startStep(slug, s.Spec.Name))
		}
	}
	return reconcile.Plan{Steps: steps}, nil
}

func (r siteReconciler) Apply(ctx context.Context, s *store.Object[siteSpec, siteStatus], plan reconcile.Plan, ex reconcile.Executor) (siteStatus, error) {
	st := s.Status
	err := reconcile.ApplySteps(ctx, s.Generation, plan, ex, &st.Status, time.Now())
	return st, err
}

func (w fakeWeb) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{reconcile.Typed(siteKind, siteReconciler{web: w})}
}
