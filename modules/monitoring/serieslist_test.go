package monitoring

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// siteOf makes a website of an account.
func (e *testEnv) siteOf(t *testing.T, scope store.Scope, name string) *store.Resource {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Title: "Create " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: webSiteKind, Scope: scope, Spec: modulestest.JSON(t, testSiteSpec{Name: name}),
	}}})
	r, err := e.Store.Get(context.Background(), cs.Changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// seriesWorld is series about the server, the test account's sites,
// another account's site and a resource that is gone.
type seriesWorld struct {
	ours, theirs []seriesKey
	server       []seriesKey
	gone         seriesKey
}

func writeSeriesWorld(t *testing.T, e *testEnv) seriesWorld {
	t.Helper()
	ctx := context.Background()
	other := e.Account(t)
	shop, blog := e.siteOf(t, e.scope, "shop"), e.siteOf(t, e.scope, "blog")
	elsewhere := e.siteOf(t, other, "elsewhere")
	var w seriesWorld
	var samples []sample
	add := func(into *[]seriesKey, key seriesKey, scope store.Scope, resource store.ID) {
		*into = append(*into, key)
		samples = append(samples, sample{Key: key, Scope: scope, Resource: resource, Value: 1})
	}
	for _, name := range []string{MetricCPU, MetricLoad} {
		add(&w.server, seriesKey{Name: name}, store.ServerScope(), "")
	}
	for _, site := range []*store.Resource{shop, blog, elsewhere} {
		into := &w.ours
		if site == elsewhere {
			into = &w.theirs
		}
		for _, name := range []string{MetricResMemory, MetricResCPU, MetricResTasks} {
			add(into, seriesKey{Name: name, Target: string(site.ID)}, site.Scope, site.ID)
		}
		for _, pool := range []string{"php", "static"} {
			add(into, seriesKey{Name: "racksail_web_workers", Target: string(site.ID), Labels: labelString(map[string]string{"pool": pool})}, site.Scope, site.ID)
		}
	}
	gone := store.NewID("tsite")
	w.gone = seriesKey{Name: MetricResMemory, Target: string(gone)}
	samples = append(samples, sample{Key: w.gone, Scope: e.scope, Resource: gone, Value: 1})
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.metrics.Write(ctx, start, samples); err != nil {
		t.Fatal(err)
	}
	return w
}

// sortedKeys orders keys as the list does: by metric, target and labels.
func sortedKeys(groups ...[]seriesKey) []seriesKey {
	out := slices.Concat(groups...)
	slices.SortFunc(out, func(a, b seriesKey) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Target, b.Target), cmp.Compare(a.Labels, b.Labels))
	})
	return out
}

// pages lists every series an actor may see, limit at a time, following
// the cursors.
func pages(t *testing.T, e *testEnv, actor *auth.Actor, limit int) (got []seriesKey, sizes []int) {
	t.Helper()
	a := e.api(t, actor)
	cursor := ""
	for range 100 {
		q := url.Values{"limit": {fmt.Sprint(limit)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		resp := a.Get("/api/v1/monitoring/series?" + q.Encode())
		if resp.Code != http.StatusOK {
			t.Fatalf("listing series = %d %s", resp.Code, resp.Body)
		}
		page := decode[SeriesList](t, resp.Body.Bytes())
		sizes = append(sizes, len(page.Series))
		for _, s := range page.Series {
			got = append(got, seriesKey{Name: s.Name, Target: s.Target, Labels: labelString(s.Labels)})
		}
		if page.Next == "" {
			return got, sizes
		}
		cursor = page.Next
	}
	t.Fatal("the cursors never ended")
	return nil, nil
}

func TestSeriesListPagesThroughWhatTheCallerMaySee(t *testing.T) {
	e := newTestEnv(t)
	w := writeSeriesWorld(t, e)

	// An admin sees every series but the gone resource's, each once, in
	// order, with every page full but the last.
	got, sizes := pages(t, e, e.Admin, 4)
	if want := sortedKeys(w.server, w.ours, w.theirs); !slices.Equal(got, want) {
		t.Errorf("the admin's series =\n%v\nwant\n%v", got, want)
	}
	for i, n := range sizes[:len(sizes)-1] {
		if n != 4 {
			t.Errorf("page %d of the admin's has %d series, want 4: %v", i+1, n, sizes)
		}
	}

	// The account's owner sees only the series of its own sites, though
	// the pages read past the others' and the server's.
	got, sizes = pages(t, e, e.owner(), 3)
	if want := sortedKeys(w.ours); !slices.Equal(got, want) {
		t.Errorf("the owner's series =\n%v\nwant\n%v", got, want)
	}
	for i, n := range sizes[:len(sizes)-1] {
		if n != 3 {
			t.Errorf("page %d of the owner's has %d series, want 3: %v", i+1, n, sizes)
		}
	}

	// Someone with no grants sees nothing.
	if got, _ := pages(t, e, nobody(), 10); len(got) != 0 {
		t.Errorf("someone with no grants sees %v", got)
	}

	// Without a limit, a page holds up to seriesPage.
	resp := e.api(t, e.Admin).Get("/api/v1/monitoring/series")
	if page := decode[SeriesList](t, resp.Body.Bytes()); resp.Code != http.StatusOK || len(page.Series) != len(w.server)+len(w.ours)+len(w.theirs) || page.Next != "" {
		t.Errorf("the default page = %d %s", resp.Code, resp.Body)
	}

	// The filters still apply, a page at a time.
	resp = e.api(t, e.Admin).Get("/api/v1/monitoring/series?" + url.Values{"prefix": {"racksail_"}, "limit": {"1"}}.Encode())
	if page := decode[SeriesList](t, resp.Body.Bytes()); len(page.Series) != 1 || page.Series[0].Name != "racksail_web_workers" || page.Next == "" {
		t.Errorf("the first page of the modules' series = %s", resp.Body)
	}

	for _, cursor := range []string{"not base64!", encodeSeriesCursor(seriesKey{})[:2], "W10"} {
		resp := e.api(t, e.Admin).Get("/api/v1/monitoring/series?" + url.Values{"cursor": {cursor}}.Encode())
		if resp.Code != http.StatusBadRequest {
			t.Errorf("the cursor %q = %d %s", cursor, resp.Code, resp.Body)
		}
	}
}

// countingStore counts the reads of single resources and of lists.
type countingStore struct {
	store.Store
	mu         sync.Mutex
	gets       int
	listsKinds []string
}

func (c *countingStore) Get(ctx context.Context, id store.ID) (*store.Resource, error) {
	c.mu.Lock()
	c.gets++
	c.mu.Unlock()
	return c.Store.Get(ctx, id)
}

func (c *countingStore) List(ctx context.Context, q store.Query) (*store.Page, error) {
	c.mu.Lock()
	c.listsKinds = append(c.listsKinds, q.Kind)
	c.mu.Unlock()
	return c.Store.List(ctx, q)
}

// Deciding who may see series reads the resources of a batch together, a
// kind at a time, and each resource once however many series it has.
func TestSeriesAccessReadsEachResourceOnce(t *testing.T) {
	e := newTestEnv(t)
	w := writeSeriesWorld(t, e)
	ds, err := e.m.store(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	all, err := ds.metrics.Series(context.Background(), seriesFilter{})
	if err != nil {
		t.Fatal(err)
	}
	// The module gets services of its own: the module manager reads the
	// others' store meanwhile.
	counting := &countingStore{Store: e.Store}
	svc := *e.Services
	svc.Store = counting
	e.m.bind(&svc)

	ctx := auth.WithActor(context.Background(), e.owner())
	access := e.m.newSeriesAccess()
	readable, err := access.readable(ctx, all)
	if err != nil {
		t.Fatal(err)
	}
	// The three sites and the gone one are of one kind, listed together.
	if counting.gets != 0 || !slices.Equal(counting.listsKinds, []string{webSiteKind}) {
		t.Errorf("deciding read %d resources one by one and listed %v, want one list of sites", counting.gets, counting.listsKinds)
	}
	// The owner may see the series of the account's own sites alone: not
	// the server's, another account's or those of a site that is gone.
	for i, s := range all {
		if want := slices.Contains(w.ours, s.key()); readable[i] != want {
			t.Errorf("%s about %s: readable = %v, want %v", s.Name, s.Target, readable[i], want)
		}
	}

	// What was decided isn't asked again.
	if _, err := access.readable(ctx, all); err != nil {
		t.Fatal(err)
	}
	if counting.gets != 0 || len(counting.listsKinds) != 1 {
		t.Errorf("deciding again read %d resources and listed %v", counting.gets, counting.listsKinds)
	}

	// A resource whose kind no module defines is read on its own, and one
	// that is gone is no one's to see.
	stray := SeriesInfo{Name: MetricResMemory, Target: "x", Resource: store.NewID("nokind"), Scope: e.scope}
	readable, err = e.m.newSeriesAccess().readable(auth.WithActor(context.Background(), e.Admin), []SeriesInfo{stray})
	if err != nil || readable[0] || counting.gets != 1 {
		t.Errorf("a resource of no kind: readable = %v, %v after %d reads", readable, err, counting.gets)
	}
}

func TestSeriesCursorsRoundTrip(t *testing.T) {
	for _, key := range []seriesKey{
		{Name: MetricCPU},
		{Name: "racksail_web_workers", Target: "tsite_01", Labels: "pool=php,zone=a b"},
		{Name: "check.up", Target: "svc:site_01:http"},
	} {
		got, err := decodeSeriesCursor(encodeSeriesCursor(key))
		if err != nil || got != key {
			t.Errorf("%+v came back as %+v, %v", key, got, err)
		}
	}
}
