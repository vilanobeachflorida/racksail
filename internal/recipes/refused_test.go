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

// An upgrade the installation refused, its new upstream file out of reach,
// leaves what it changes as it was until its change set is retried: the
// resync applies none of the resources' new settings and takes none of the
// snapshots the upgrade takes first, and the retry takes them before
// anything of the upgrade applies.
func TestRefusedUpgradesWaitForTheirRetry(t *testing.T) {
	ctx := context.Background()
	v1, v2 := []byte("wordpress 6.8.3 release"), []byte("wordpress 6.9.0 release")
	upstream := newUpstream(t)
	upstream.serve("/wordpress-6.8.3.tar.gz", v1)
	upstream.serve("/wordpress-6.9.0.tar.gz", v2)
	srv := healthServer(t)
	c := newCatalogServer(t)
	recipe := strings.Replace(checkedRecipe(srv), "upgrade: {strategy: in-place}", "upgrade: {strategy: snapshot-then-replace}", 1)
	c.add(recipe+"downloads:\n"+upstream.pin("/wordpress-6.8.3.tar.gz", v1), nil)
	p := newPanel(t, func(o *EngineOptions) {
		o.Verifier = &Verifier{HTTP: upstream.Client(), Dir: t.TempDir()}
		o.DataPaths = func(_ context.Context, r *store.Resource) ([]string, error) {
			return []string{"/srv/databases/" + string(r.ID)}, nil
		}
	})
	var db store.ID
	ag := &snapshotAgent{applied: func() int64 {
		r, err := p.store.Get(ctx, db)
		if err != nil {
			return -1
		}
		st, _ := r.CommonStatus()
		return st.ObservedGeneration
	}}
	p.runner.Agent = ag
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
	inst := req.Changes[0].ID
	for _, ch := range req.Changes {
		if ch.Kind == "databases.database" {
			db = ch.ID
		}
	}

	// 6.9.0 renames the database and adds a cache in front of the site.
	next := strings.Replace(recipe, `version: "6.8.3"`, `version: "6.9.0"`, 1)
	next = strings.Replace(next, "spec: {name: wordpress,", "spec: {name: wordpress69,", 1)
	next = strings.Replace(next, "resources:\n", "resources:\n  - name: cache\n    kind: web.site\n    dependsOn: [db]\n    spec: {domains: [\"cache.${inputs.domain}\"], php: \"8.4\", workers: 1, database: \"${resources.db.id}\"}\n", 1)
	c.add(next+"downloads:\n"+upstream.pin("/wordpress-6.9.0.tar.gz", v2), nil)
	if _, err := p.catalogs.Sync(ctx, cat); err != nil {
		t.Fatal(err)
	}
	up, err := p.recipes.UpgradeRequest(ctx, inst, UpgradeInput{})
	if err != nil {
		t.Fatal(err)
	}
	upstream.setDown(true)
	cs := p.submit(t, up)
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "Nothing of WordPress 6.9.0 was installed") {
		t.Fatalf("an upgrade whose file is out of reach: %s %s", cs.State, cs.Error)
	}
	var cache store.ID
	for _, ch := range up.Changes {
		if ch.Op == changeset.OpCreate && ch.Kind == "web.site" {
			cache = ch.ID
		}
	}
	unchanged := func(when string) {
		t.Helper()
		if st, gen := p.statusOf(t, db); gen != 2 || st.ObservedGeneration != 1 || !waits(st) {
			t.Errorf("%s, the database = generation %d, %+v", when, gen, st)
		}
		if st, _ := p.statusOf(t, cache); st.ObservedGeneration != 0 || !waits(st) {
			t.Errorf("%s, the cache = %+v", when, st)
		}
		if got := ag.snapshots(); len(got) != 0 {
			t.Errorf("%s, snapshots were taken: %v", when, got)
		}
		obj, _ := InstallationKind.Get(ctx, p.store, inst)
		if obj.Status.Applied != "6.8.3" || obj.Status.Phase != store.PhaseFailed {
			t.Errorf("%s, the installation = %+v", when, obj.Status)
		}
	}

	p.resync(t)
	unchanged("after the resync")
	upstream.setDown(false)
	p.resync(t)
	unchanged("after the resync once the file is back")

	if cs = p.retry(t, cs); cs.State != changeset.StateApplied {
		t.Fatalf("the retry: %s %s", cs.State, cs.Error)
	}
	// The snapshot came first, while the database was as 6.8.3 left it.
	if got := ag.snapshots(); !slices.Equal(got, []int64{1}) {
		t.Errorf("snapshots taken with the database at generations %v, want [1]", got)
	}
	if st, gen := p.statusOf(t, db); st.Phase != store.PhaseReady || st.ObservedGeneration != gen {
		t.Errorf("the database once retried = %+v", st)
	}
	if obj, _ := InstallationKind.Get(ctx, p.store, inst); obj.Status.Applied != "6.9.0" {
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
