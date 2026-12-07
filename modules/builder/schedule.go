package builder

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Builds compile one at a time, or as many at once as the build cache's
// settings allow, so they leave the panel's job queue room for everything
// else. Recipes with the same hash share one build. A recipe whose build
// can't start yet waits; when a build ends, the waiting recipes get the
// free slots, the accounts that have recipes waiting taking turns, so one
// account's many builds don't hold up another's.

// ErrBuildingAlready refuses a rebuild while a build of the hash runs.
var ErrBuildingAlready = i18n.Define("builder.building_already", 409, "{what} is being built already; the recipe switches to the build once it is done.")

// keyedLocks serializes work by a key, such as a recipe's ID or a build
// root's name.
type keyedLocks struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	ch   chan struct{}
	refs int
}

// lock takes the key's lock, waiting while someone holds it, and returns
// what releases it.
func (k *keyedLocks) lock(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]*keyedLock{}
	}
	l := k.locks[key]
	if l == nil {
		l = &keyedLock{ch: make(chan struct{}, 1)}
		k.locks[key] = l
	}
	l.refs++
	k.mu.Unlock()
	select {
	case l.ch <- struct{}{}:
		return func() { k.release(key, l, true) }, nil
	case <-ctx.Done():
		k.release(key, l, false)
		return nil, ctx.Err()
	}
}

func (k *keyedLocks) release(key string, l *keyedLock, held bool) {
	if held {
		<-l.ch
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if l.refs--; l.refs == 0 {
		delete(k.locks, key)
	}
}

// pendingBuilds returns the build jobs queued or running, by the hash each
// builds, a running one rather than one that is queued, and how many there
// are.
func (m *Module) pendingBuilds(ctx context.Context) (map[string]*jobs.Job, int, error) {
	svc := m.services()
	byHash := map[string]*jobs.Job{}
	seen := map[store.ID]bool{}
	// A job goes from queued to running and never back, so the queued ones
	// are listed first: a job that starts between the two lists is in
	// both, and counts once, where the other way round it would be in
	// neither.
	for _, state := range []jobs.State{jobs.StateQueued, jobs.StateRunning} {
		cursor := ""
		for {
			list, next, err := svc.Jobs.List(ctx, jobs.Filter{Type: BuildJob, State: state, Limit: 100, Cursor: cursor})
			if err != nil {
				return nil, 0, err
			}
			for _, j := range list {
				var args buildArgs
				if json.Unmarshal(j.Args, &args) != nil || !ValidHash(args.Hash) {
					continue
				}
				seen[j.ID] = true
				if b, ok := byHash[args.Hash]; !ok || (j.State == jobs.StateRunning && b.State != jobs.StateRunning) {
					byHash[args.Hash] = j
				}
			}
			if next == "" || len(list) == 0 {
				break
			}
			cursor = next
		}
	}
	return byHash, len(seen), nil
}

// joined is the build of a recipe whose hash a job builds.
func joined(run *BuildRun, j *jobs.Job) *BuildRun {
	out := *run
	out.Job, out.State = j.ID, BuildQueued
	if j.State == jobs.StateRunning {
		out.State = BuildRunning
		if j.StartedAt != nil {
			out.Started = j.StartedAt.UTC()
		}
	}
	return &out
}

// startBuild asks for a recipe's hash to be compiled here: it joins the
// build of the hash when one is queued or running, starts one when a
// build slot is free, and otherwise leaves the recipe waiting for one.
// replace builds the hash again although it is installed, for a rebuild,
// which can't join a build that runs already.
func (m *Module) startBuild(ctx context.Context, obj *store.Object[RecipeSpec, RecipeStatus], hash string, replace bool) (*BuildRun, error) {
	m.buildMu.Lock()
	defer m.buildMu.Unlock()
	svc := m.services()
	if svc == nil || svc.Jobs == nil {
		return nil, i18n.ErrUnavailable.New("what", "The builder")
	}
	c := obj.Spec.Content()
	rel, _ := LookupRelease(c.Runtime, c.Version)
	deb, _ := Debian(rel.Debian)
	run := &BuildRun{Hash: hash, Source: "local", Root: deb.Codename, Generation: obj.Generation, Asked: time.Now().UTC(), Rebuild: replace}
	pending, n, err := m.pendingBuilds(ctx)
	if err != nil {
		return nil, err
	}
	if j, ok := pending[hash]; ok {
		if replace {
			return nil, ErrBuildingAlready.New("what", recipeTitle(c))
		}
		return joined(run, j), nil
	}
	spec, _, err := cacheSettings(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	if n >= spec.slots() {
		run.State = BuildWaiting
		return run, nil
	}
	job, err := m.queueBuild(ctx, obj, hash, replace)
	if err != nil {
		return nil, err
	}
	m.lastScope = scopeKey(obj.Scope)
	run.Job, run.State = job.ID, BuildQueued
	return run, nil
}

func scopeKey(s store.Scope) string { return string(s.Level) + ":" + string(s.ID) }

// waiter is a recipe waiting for a build slot.
type waiter struct {
	obj  *store.Object[RecipeSpec, RecipeStatus]
	hash string
}

// waitingRecipes lists the recipes whose build waits for a slot and still
// stands for what they ask for.
func (m *Module) waitingRecipes(ctx context.Context) ([]waiter, error) {
	svc := m.services()
	var out []waiter
	err := eachRecipe(ctx, svc.Store, func(obj *store.Object[RecipeSpec, RecipeStatus]) {
		b := obj.Status.Build
		if b == nil || b.State != BuildWaiting {
			return
		}
		if hash := obj.Spec.Hash(); hash == b.Hash {
			out = append(out, waiter{obj: obj, hash: hash})
		}
	})
	return out, err
}

// eachRecipe calls fn with every recipe that isn't being deleted.
func eachRecipe(ctx context.Context, rd store.Reader, fn func(*store.Object[RecipeSpec, RecipeStatus])) error {
	q := store.Query{Kind: Recipe.Name(), Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			if r.Deleted() {
				continue
			}
			obj, err := Recipe.Decode(r)
			if err != nil {
				return err
			}
			fn(obj)
		}
		if page.Next == "" {
			return nil
		}
		q.Cursor = page.Next
	}
}

// nextWaiting picks the waiting recipe to build next: the oldest of the
// first owner, server or account, after the one served last, so owners
// take turns.
func (m *Module) nextWaiting(waiting []waiter) int {
	byScope := map[string][]int{}
	var scopes []string
	for i, w := range waiting {
		k := scopeKey(w.obj.Scope)
		if _, ok := byScope[k]; !ok {
			scopes = append(scopes, k)
		}
		byScope[k] = append(byScope[k], i)
	}
	slices.Sort(scopes)
	pick := scopes[0]
	for _, k := range scopes {
		if strings.Compare(k, m.lastScope) > 0 {
			pick = k
			break
		}
	}
	best := -1
	for _, i := range byScope[pick] {
		if best < 0 || waiting[i].obj.Status.Build.Asked.Before(waiting[best].obj.Status.Build.Asked) {
			best = i
		}
	}
	m.lastScope = pick
	return best
}

// kick starts the builds that wait while there are free slots, and joins
// waiting recipes to the builds of their hash that run already.
func (m *Module) kick(ctx context.Context) {
	m.buildMu.Lock()
	defer m.buildMu.Unlock()
	svc := m.services()
	if svc == nil || svc.Jobs == nil || svc.Store == nil {
		return
	}
	warn := func(msg string, err error) {
		if svc.Log != nil {
			svc.Log.Warn(msg, "error", err)
		}
	}
	waiting, err := m.waitingRecipes(ctx)
	if err != nil {
		warn("listing the builds that wait", err)
		return
	}
	if len(waiting) == 0 {
		return
	}
	pending, n, err := m.pendingBuilds(ctx)
	if err != nil {
		warn("listing the builds that run", err)
		return
	}
	spec, _, err := cacheSettings(ctx, svc.Store)
	if err != nil {
		warn("reading the build cache's settings", err)
		return
	}
	join := func(w waiter, j *jobs.Job) {
		err := m.updateRecipeStatus(ctx, w.obj.ID, func(st *RecipeStatus) {
			if st.Build != nil && st.Build.State == BuildWaiting && st.Build.Hash == w.hash {
				st.Build = joined(st.Build, j)
			}
		})
		if err != nil {
			warn("recording a build that started", err)
		}
	}
	// One hash is never built twice at once: a recipe whose hash a job
	// builds shares it, and a rebuild waits for it to end.
	var left []waiter
	for _, w := range waiting {
		if j, ok := pending[w.hash]; ok {
			if !w.obj.Status.Build.Rebuild {
				join(w, j)
			}
			continue
		}
		left = append(left, w)
	}
	for n < spec.slots() && len(left) > 0 {
		i := m.nextWaiting(left)
		w := left[i]
		left = slices.Delete(left, i, i+1)
		job, err := m.queueBuild(ctx, w.obj, w.hash, w.obj.Status.Build.Rebuild)
		if err != nil {
			warn("starting a build that waited", err)
			continue
		}
		pending[w.hash] = job
		n++
		join(w, job)
		left = slices.DeleteFunc(left, func(o waiter) bool {
			if o.hash != w.hash {
				return false
			}
			if !o.obj.Status.Build.Rebuild {
				join(o, job)
			}
			return true
		})
	}
}
