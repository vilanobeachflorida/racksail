package recipes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// resync has the reconcile queue go over every resource, as it does when
// the panel starts and every quarter of an hour, and waits until it has,
// leaving the retries of what failed for later.
func (p *panel) resync(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	before := p.runner.Stats().Resyncs
	go func() {
		defer close(done)
		p.runner.Run(ctx, time.Hour)
	}()
	quiet := 0
	for deadline := time.Now().Add(20 * time.Second); quiet < 5; {
		if time.Now().After(deadline) {
			t.Fatalf("the resync didn't finish: %+v", p.runner.Stats())
		}
		time.Sleep(20 * time.Millisecond)
		if s := p.runner.Stats(); s.Resyncs > before && s.Queued <= s.Retrying && s.Running == 0 {
			quiet++
		} else {
			quiet = 0
		}
	}
	cancel()
	<-done
}

// running starts the reconcile queue for the rest of the test, as the
// panel runs it, and waits until its first pass went over every resource;
// the next one is an hour away.
func (p *panel) running(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	before := p.runner.Stats().Resyncs
	go func() {
		defer close(done)
		p.runner.Run(ctx, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	quiet := 0
	for deadline := time.Now().Add(20 * time.Second); quiet < 5; {
		if time.Now().After(deadline) {
			t.Fatalf("the first pass didn't finish: %+v", p.runner.Stats())
		}
		time.Sleep(20 * time.Millisecond)
		if s := p.runner.Stats(); s.Resyncs > before && s.Queued <= s.Retrying && s.Running == 0 {
			quiet++
		} else {
			quiet = 0
		}
	}
}

// retry retries a change set's job, as the panel's retry does, and returns
// the change set once the retry ended.
func (p *panel) retry(t *testing.T, cs *changeset.ChangeSet) *changeset.ChangeSet {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	job, err := p.jobs.Retry(ctx, cs.Job, jobs.RetryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.jobs.Wait(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	final, err := p.engine.Get(ctx, cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	return final
}

// statusOf reads a resource's status as every kind has it, with its
// generation.
func (p *panel) statusOf(t *testing.T, id store.ID) (store.Status, int64) {
	t.Helper()
	r, err := p.store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	st, err := r.CommonStatus()
	if err != nil {
		t.Fatal(err)
	}
	return st, r.Generation
}

// upstreamFiles serves the files recipes pin, changed or not at all when
// asked to.
type upstreamFiles struct {
	*httptest.Server
	mu    sync.Mutex
	files map[string][]byte
	down  bool
}

func newUpstream(t *testing.T) *upstreamFiles {
	u := &upstreamFiles{files: map[string][]byte{}}
	u.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		defer u.mu.Unlock()
		data, ok := u.files[r.URL.Path]
		switch {
		case u.down:
			w.WriteHeader(http.StatusServiceUnavailable)
		case !ok:
			http.NotFound(w, r)
		default:
			w.Write(data)
		}
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstreamFiles) serve(path string, data []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.files[path] = data
}

func (u *upstreamFiles) setDown(down bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.down = down
}

// pin is the line of a recipe that pins a file of upstream's.
func (u *upstreamFiles) pin(path string, data []byte) string {
	sum := sha256.Sum256(data)
	return "  - {url: \"" + u.URL + path + "\", sha256: " + hex.EncodeToString(sum[:]) + ", size: " + strconv.Itoa(len(data)) + "}\n"
}

// snapshotAgent answers the steps installations run, and records, for each
// snapshot taken, the generation the database had applied by then.
type snapshotAgent struct {
	mu      sync.Mutex
	applied func() int64
	taken   []int64
}

func (a *snapshotAgent) Call(_ context.Context, op string, _ json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if op == agent.SnapshotPaths.Name() && !opts.Check {
		a.mu.Lock()
		a.taken = append(a.taken, a.applied())
		a.mu.Unlock()
	}
	return json.RawMessage(`{}`), nil
}

func (a *snapshotAgent) snapshots() []int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.taken)
}

// waits reports whether a resource waits for its installation, as a gate
// holding it back says.
func waits(st store.Status) bool {
	return st.Phase == store.PhasePending && st.Code == ErrNotApplied.Code
}

// An install the installation refused, its upstream file not the one the
// recipe pins, stays as its change set says: nothing of it is carried out
// by the resync, not even once the file checks out again, which would
// install it unseen and without its health checks. Retrying the change set
// carries it out.
func TestRefusedInstallsWaitForTheirRetry(t *testing.T) {
	ctx := context.Background()
	release := []byte("wordpress 6.8.3 release")
	upstream := newUpstream(t)
	upstream.serve("/wordpress.tar.gz", []byte("something else entirely"))
	srv := healthServer(t)
	c := newCatalogServer(t)
	c.add(checkedRecipe(srv)+"downloads:\n"+upstream.pin("/wordpress.tar.gz", release), nil)
	p := newPanel(t, func(o *EngineOptions) { o.Verifier = &Verifier{HTTP: upstream.Client(), Dir: t.TempDir()} })
	cat := p.addCatalog(t, c, c.srv.URL)
	if _, err := p.catalogs.Sync(ctx, cat); err != nil {
		t.Fatal(err)
	}
	req, err := p.recipes.InstallRequest(ctx, InstallInput{
		Source: Source{Catalog: cat, Item: "wordpress"}, Scope: p.newAccount(t),
		Inputs: map[string]any{"domain": "blog.example.com", "dbPassword": "correct horse"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cs := p.submit(t, req)
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "Nothing of WordPress 6.8.3 was installed") {
		t.Fatalf("a changed file: %s %s", cs.State, cs.Error)
	}
	inst := req.Changes[0].ID
	made := []store.ID{req.Changes[1].ID, req.Changes[2].ID}
	refused := func(when string) {
		t.Helper()
		if st, _ := p.statusOf(t, inst); st.Phase != store.PhaseFailed || !strings.Contains(st.Message, "Nothing of WordPress 6.8.3 was installed") {
			t.Errorf("%s, the installation = %+v", when, st)
		}
		for _, id := range made {
			if st, _ := p.statusOf(t, id); st.ObservedGeneration != 0 || !waits(st) {
				t.Errorf("%s, %s = %+v", when, id, st)
			}
		}
	}

	p.resync(t)
	refused("after the resync")
	// Nor once the file is the one the recipe pins.
	upstream.serve("/wordpress.tar.gz", release)
	p.resync(t)
	refused("after the resync once the file checks out")
	// Anything else that reconciles them, such as another change, is told
	// what they wait for.
	if err := p.runner.Reconcile(ctx, made[1], nil); !ErrNotApplied.Is(err) {
		t.Errorf("reconciling what a refused install made: %v", err)
	}
	if err := p.runner.Reconcile(ctx, inst, nil); !ErrNotApplied.Is(err) {
		t.Errorf("reconciling a refused installation: %v", err)
	}

	if cs = p.retry(t, cs); cs.State != changeset.StateApplied {
		t.Fatalf("the retry: %s %s", cs.State, cs.Error)
	}
	if st, _ := p.statusOf(t, inst); st.Phase != store.PhaseReady {
		t.Errorf("the installation once retried = %+v", st)
	}
	for _, id := range made {
		if st, gen := p.statusOf(t, id); st.Phase != store.PhaseReady || st.ObservedGeneration != gen {
			t.Errorf("%s once retried = %+v", id, st)
		}
	}
}

// upgrade is WordPress 6.8.3 installed from a catalog that now offers
// 6.9.0, which renames the database and adds a cache in front of the
// site, and whose recipe snapshots the data before it upgrades: the
// upgrade's request, and the snapshots taken, each with the generation the
// database had applied by then.
type upgrade struct {
	p        *panel
	upstream *upstreamFiles
	agent    *snapshotAgent
	inst, db store.ID
	// site is what 6.9.0 leaves as it was, cache what it adds, and stats
	// what it drops, when 6.8.3 has it.
	site, cache, stats store.ID
	req                changeset.Request
}

func newUpgrade(t *testing.T) *upgrade {
	t.Helper()
	return upgradeFrom(t, false)
}

// upgradeFrom is newUpgrade, with a site for statistics in 6.8.3, which
// 6.9.0 drops, when stats is set.
func upgradeFrom(t *testing.T, stats bool) *upgrade {
	t.Helper()
	ctx := context.Background()
	v1, v2 := []byte("wordpress 6.8.3 release"), []byte("wordpress 6.9.0 release")
	u := &upgrade{upstream: newUpstream(t)}
	u.upstream.serve("/wordpress-6.8.3.tar.gz", v1)
	u.upstream.serve("/wordpress-6.9.0.tar.gz", v2)
	srv := healthServer(t)
	c := newCatalogServer(t)
	recipe := strings.Replace(checkedRecipe(srv), "upgrade: {strategy: in-place}", "upgrade: {strategy: snapshot-then-replace}", 1)
	installed := recipe
	if stats {
		installed = strings.Replace(recipe, "resources:\n", "resources:\n  - name: stats\n    kind: web.site\n    dependsOn: [db]\n    spec: {domains: [\"stats.${inputs.domain}\"], php: \"8.4\", workers: 1, database: \"${resources.db.id}\"}\n", 1)
	}
	c.add(installed+"downloads:\n"+u.upstream.pin("/wordpress-6.8.3.tar.gz", v1), nil)
	p := newPanel(t, func(o *EngineOptions) {
		o.Verifier = &Verifier{HTTP: u.upstream.Client(), Dir: t.TempDir()}
		o.DataPaths = func(_ context.Context, r *store.Resource) ([]string, error) {
			return []string{"/srv/databases/" + string(r.ID)}, nil
		}
	})
	u.p = p
	u.agent = &snapshotAgent{applied: func() int64 {
		r, err := p.store.Get(ctx, u.db)
		if err != nil {
			return -1
		}
		st, _ := r.CommonStatus()
		return st.ObservedGeneration
	}}
	p.runner.Agent = u.agent
	cat := p.addCatalog(t, c, c.srv.URL)
	if _, err := p.catalogs.Sync(ctx, cat); err != nil {
		t.Fatal(err)
	}
	req, err := p.recipes.InstallRequest(ctx, InstallInput{
		Source: Source{Catalog: cat, Item: "wordpress"}, Scope: p.newAccount(t),
		Inputs: map[string]any{"domain": "blog.example.com", "dbPassword": "correct horse"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cs := p.submit(t, req); cs.State != changeset.StateApplied {
		t.Fatalf("install: %s %s", cs.State, cs.Error)
	}
	u.inst = req.Changes[0].ID
	for _, res := range u.installation(t).Spec.Resources {
		switch res.Name {
		case "db":
			u.db = res.ID
		case "site":
			u.site = res.ID
		}
	}

	next := strings.Replace(recipe, `version: "6.8.3"`, `version: "6.9.0"`, 1)
	next = strings.Replace(next, "spec: {name: wordpress,", "spec: {name: wordpress69,", 1)
	next = strings.Replace(next, "resources:\n", "resources:\n  - name: cache\n    kind: web.site\n    dependsOn: [db]\n    spec: {domains: [\"cache.${inputs.domain}\"], php: \"8.4\", workers: 1, database: \"${resources.db.id}\"}\n", 1)
	c.add(next+"downloads:\n"+u.upstream.pin("/wordpress-6.9.0.tar.gz", v2), nil)
	if _, err := p.catalogs.Sync(ctx, cat); err != nil {
		t.Fatal(err)
	}
	if u.req, err = p.recipes.UpgradeRequest(ctx, u.inst, UpgradeInput{}); err != nil {
		t.Fatal(err)
	}
	for _, ch := range u.req.Changes {
		switch {
		case ch.Op == changeset.OpCreate && ch.Kind == "web.site":
			u.cache = ch.ID
		case ch.Op == changeset.OpDelete:
			u.stats = ch.ID
		}
	}
	if u.db == "" || u.site == "" || stats != (u.stats != "") {
		t.Fatalf("the database is %q, the site %q, and the upgrade drops %q", u.db, u.site, u.stats)
	}
	return u
}

// installation reads the installation as it is now.
func (u *upgrade) installation(t *testing.T) *store.Object[InstallationSpec, InstallationStatus] {
	t.Helper()
	obj, err := InstallationKind.Get(context.Background(), u.p.store, u.inst)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// undo undoes a change set and returns the undo once its job ended.
func (p *panel) undo(t *testing.T, cs *changeset.ChangeSet) *changeset.ChangeSet {
	t.Helper()
	ctx := context.Background()
	undo, err := p.engine.Undo(ctx, changeset.UndoRequest{Actor: p.admin, ChangeSet: cs.ID})
	if err != nil {
		t.Fatalf("undoing %q: %v", cs.Title, err)
	}
	wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := p.jobs.Wait(wctx, undo.Job); err != nil {
		t.Fatal(err)
	}
	final, err := p.engine.Get(ctx, undo.ID)
	if err != nil {
		t.Fatal(err)
	}
	return final
}

// asBefore checks that the installation and what it made are as 6.8.3
// had them, in place: the installation at 6.8.3, its database by its
// first name, and no cache.
func (u *upgrade) asBefore(t *testing.T, when string) {
	t.Helper()
	ctx := context.Background()
	if obj := u.installation(t); obj.Spec.Version != "6.8.3" || obj.Status.Applied != "6.8.3" || obj.Status.Phase != store.PhaseReady || obj.Status.ObservedGeneration != obj.Generation {
		t.Errorf("%s, the installation = %s, %+v", when, obj.Spec.Version, obj.Status)
	}
	db, err := u.p.store.Get(ctx, u.db)
	if err != nil {
		t.Fatal(err)
	}
	var spec databaseSpec
	json.Unmarshal(db.Spec, &spec)
	if st, _ := db.CommonStatus(); spec.Name != "wordpress" || st.Phase != store.PhaseReady || st.ObservedGeneration != db.Generation {
		t.Errorf("%s, the database = %s, generation %d, %+v", when, spec.Name, db.Generation, st)
	}
	if r, err := u.p.store.Get(ctx, u.cache); err == nil && !r.Deleted() {
		t.Errorf("%s, the cache is there: %+v", when, r.Meta)
	}
}

// An upgrade the installation refused, its new upstream file out of reach,
// leaves what it changes as it was until its change set is retried: the
// resync applies none of the resources' new settings and takes none of the
// snapshots the upgrade takes first, and the retry takes them before
// anything of the upgrade applies.
func TestRefusedUpgradesWaitForTheirRetry(t *testing.T) {
	ctx := context.Background()
	u := newUpgrade(t)
	p, db, cache, inst := u.p, u.db, u.cache, u.inst
	u.upstream.setDown(true)
	cs := p.submit(t, u.req)
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "Nothing of WordPress 6.9.0 was installed") {
		t.Fatalf("an upgrade whose file is out of reach: %s %s", cs.State, cs.Error)
	}
	unchanged := func(when string) {
		t.Helper()
		if st, gen := p.statusOf(t, db); gen != 2 || st.ObservedGeneration != 1 || !waits(st) {
			t.Errorf("%s, the database = generation %d, %+v", when, gen, st)
		}
		if st, _ := p.statusOf(t, cache); st.ObservedGeneration != 0 || !waits(st) {
			t.Errorf("%s, the cache = %+v", when, st)
		}
		if got := u.agent.snapshots(); len(got) != 0 {
			t.Errorf("%s, snapshots were taken: %v", when, got)
		}
		if obj := u.installation(t); obj.Status.Applied != "6.8.3" || obj.Status.Phase != store.PhaseFailed {
			t.Errorf("%s, the installation = %+v", when, obj.Status)
		}
	}

	p.resync(t)
	unchanged("after the resync")
	u.upstream.setDown(false)
	p.resync(t)
	unchanged("after the resync once the file is back")

	if cs = p.retry(t, cs); cs.State != changeset.StateApplied {
		t.Fatalf("the retry: %s %s", cs.State, cs.Error)
	}
	// The snapshot came first, while the database was as 6.8.3 left it.
	if got := u.agent.snapshots(); !slices.Equal(got, []int64{1}) {
		t.Errorf("snapshots taken with the database at generations %v, want [1]", got)
	}
	if st, gen := p.statusOf(t, db); st.Phase != store.PhaseReady || st.ObservedGeneration != gen {
		t.Errorf("the database once retried = %+v", st)
	}
	if obj := u.installation(t); obj.Status.Applied != "6.9.0" {
		t.Errorf("the installation once retried = %+v", obj.Status)
	}
	if st, _ := p.statusOf(t, cache); st.Phase != store.PhaseReady {
		t.Errorf("the cache once retried = %+v", st)
	}

	// What an installation in place made doesn't wait for it.
	if code := i18n.CodeOf(p.recipes.Gate(ctx, p.store, &store.Resource{Meta: store.Meta{ID: db, Labels: map[string]string{"racksail.com/installation": string(inst)}}})); code != "" {
		t.Errorf("a resource of an installation in place waits: %s", code)
	}
}

// Undoing an upgrade puts the installation back first, as the upgrade
// changed it first, so what it made goes back with it rather than waiting
// for it: the undo ends applied, with the snapshot the way back takes
// before anything else changes, and the resync leaves it all as it is.
// Undoing the undo upgrades it again the same way.
func TestUndoingAnUpgradePutsItBack(t *testing.T) {
	u := newUpgrade(t)
	p := u.p
	upgraded := p.submit(t, u.req)
	if upgraded.State != changeset.StateApplied {
		t.Fatalf("upgrade: %s %s", upgraded.State, upgraded.Error)
	}
	if got := u.agent.snapshots(); !slices.Equal(got, []int64{1}) {
		t.Fatalf("the upgrade's snapshots = %v", got)
	}
	undo := p.undo(t, upgraded)
	if undo.State != changeset.StateApplied {
		t.Fatalf("the undo: %s %s", undo.State, undo.Error)
	}
	if first := undo.Changes[0]; first.ID != u.inst || first.Op != changeset.OpUpdate {
		t.Errorf("the undo starts with %s %s", first.Op, first.ID)
	}
	// The database was as 6.9.0 left it, generation 2, when the way back
	// took its snapshot.
	if got := u.agent.snapshots(); !slices.Equal(got, []int64{1, 2}) {
		t.Errorf("snapshots taken with the database at generations %v, want [1 2]", got)
	}
	u.asBefore(t, "once undone")
	if got, _ := p.engine.Get(context.Background(), upgraded.ID); got.State != changeset.StateUndone {
		t.Errorf("the upgrade = %s", got.State)
	}
	p.resync(t)
	u.asBefore(t, "after the resync")

	redo := p.undo(t, undo)
	if redo.State != changeset.StateApplied {
		t.Fatalf("undoing the undo: %s %s", redo.State, redo.Error)
	}
	if obj := u.installation(t); obj.Status.Applied != "6.9.0" || obj.Status.Phase != store.PhaseReady {
		t.Errorf("upgraded again, the installation = %+v", obj.Status)
	}
	if st, gen := p.statusOf(t, u.cache); st.Phase != store.PhaseReady || st.ObservedGeneration != gen {
		t.Errorf("upgraded again, the cache = %+v", st)
	}
	if got := u.agent.snapshots(); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Errorf("snapshots taken with the database at generations %v, want [1 2 3]", got)
	}
}

// Undoing an upgrade the installation refused, as its error suggests, puts
// back what the upgrade wrote and frees what it holds: the installation is
// in place at the version it had, with nothing to check or snapshot, so
// what the upgrade changed goes back and what it added goes, and the
// resync finds nothing waiting.
func TestUndoingARefusedUpgradePutsItBack(t *testing.T) {
	u := newUpgrade(t)
	p := u.p
	u.upstream.setDown(true)
	refused := p.submit(t, u.req)
	if refused.State != changeset.StateFailed {
		t.Fatalf("an upgrade whose file is out of reach: %s %s", refused.State, refused.Error)
	}
	undo := p.undo(t, refused)
	if undo.State != changeset.StateApplied {
		t.Fatalf("the undo: %s %s", undo.State, undo.Error)
	}
	u.asBefore(t, "once undone")
	if got := u.agent.snapshots(); len(got) != 0 {
		t.Errorf("snapshots were taken: %v", got)
	}
	u.upstream.setDown(false)
	p.resync(t)
	u.asBefore(t, "after the resync")
}

// What an upgrade the installation refused drops waits for it as the rest
// of the upgrade does, its removal held back, so undoing the upgrade, as
// its error suggests, puts it back in its place: as 6.8.3 had it, never
// removed, and the resync leaves it be.
func TestUndoingARefusedUpgradePutsBackWhatItDrops(t *testing.T) {
	ctx := context.Background()
	u := upgradeFrom(t, true)
	p := u.p
	u.upstream.setDown(true)
	refused := p.submit(t, u.req)
	if refused.State != changeset.StateFailed {
		t.Fatalf("an upgrade whose file is out of reach: %s %s", refused.State, refused.Error)
	}
	p.resync(t)
	if r, err := p.store.Get(ctx, u.stats); err != nil || !r.Deleted() {
		t.Fatalf("what the upgrade drops = %+v, %v", r, err)
	}
	if st, _ := p.statusOf(t, u.stats); !waits(st) {
		t.Errorf("the removal of what the upgrade drops = %+v", st)
	}

	undo := p.undo(t, refused)
	if undo.State != changeset.StateApplied {
		t.Fatalf("the undo: %s %s", undo.State, undo.Error)
	}
	u.asBefore(t, "once undone")
	stats := func(when string) {
		t.Helper()
		r, err := p.store.Get(ctx, u.stats)
		if err != nil || r.Deleted() || r.Labels["racksail.com/installation"] != string(u.inst) {
			t.Fatalf("%s, the stats site = %+v, %v", when, r, err)
		}
		if st, gen := p.statusOf(t, u.stats); st.Phase != store.PhaseReady || st.ObservedGeneration != gen {
			t.Errorf("%s, the stats site = generation %d, %+v", when, gen, st)
		}
		if !slices.ContainsFunc(u.installation(t).Spec.Resources, func(res InstalledResource) bool { return res.ID == u.stats }) {
			t.Errorf("%s, the installation doesn't list the stats site", when)
		}
	}
	stats("once undone")
	u.upstream.setDown(false)
	p.resync(t)
	u.asBefore(t, "after the resync")
	stats("after the resync")
}

// What an upgrade the installation refused leaves as it was, as the site,
// waits for the installation as the rest does, saying so in its status,
// but stops waiting as soon as the installation is in place again,
// whether the upgrade is undone or retried, rather than at the next
// resync: the undo leaves out an update that changed nothing, so nothing
// else would reconcile it.
func TestWhatARefusedUpgradeLeavesStopsWaiting(t *testing.T) {
	for _, way := range []string{"undone", "retried"} {
		t.Run(way, func(t *testing.T) {
			u := newUpgrade(t)
			p := u.p
			u.upstream.setDown(true)
			refused := p.submit(t, u.req)
			if refused.State != changeset.StateFailed {
				t.Fatalf("an upgrade whose file is out of reach: %s %s", refused.State, refused.Error)
			}
			p.running(t)
			if st, _ := p.statusOf(t, u.site); !waits(st) {
				t.Fatalf("the site while the upgrade is refused = %+v", st)
			}
			u.upstream.setDown(false)
			var cs *changeset.ChangeSet
			if way == "undone" {
				cs = p.undo(t, refused)
			} else {
				cs = p.retry(t, refused)
			}
			if cs.State != changeset.StateApplied {
				t.Fatalf("the upgrade %s: %s %s", way, cs.State, cs.Error)
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				st, gen := p.statusOf(t, u.site)
				if st.Phase == store.PhaseReady && st.ObservedGeneration == gen && st.Code == "" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the site once the upgrade was %s = %+v", way, st)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
