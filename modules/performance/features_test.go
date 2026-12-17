package performance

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
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func siteDoc(t *testing.T, e *env, id store.ID) map[string]any {
	t.Helper()
	r, err := e.Store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := decodeDoc(r.Spec)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func valueAt(doc map[string]any, p string) string {
	return string(rawOf(getPath(doc, p)))
}

// The WooCommerce preset gives a shop what it asks for within the
// account, keeps what the shop had, measures the change, and puts the shop
// back when it is removed.
func TestPresetAppliedAndRemoved(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "shop", map[string]any{"framework": "wordpress", "php": map[string]any{"memoryLimitMB": 256, "workers": 4}})
	checkFiles := true
	spec := PresetSpec{Site: s.ID, App: "woocommerce",
		PHP:       PresetPHP{MemoryLimitMB: 512, MaxInputVars: 10000, OPcacheMB: 256, OPcacheMaxFiles: 32531, OPcacheCheckFiles: &checkFiles},
		PageCache: pageCacheFor("woocommerce")}
	id := store.NewID(Preset.Info().Prefix)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Preset.Name(), ID: id, Scope: e.scope, Spec: modulestest.JSON(t, spec)}}})

	doc := siteDoc(t, e, s.ID)
	for path, want := range map[string]string{
		"php.memoryLimitMB": "512", "php.maxInputVars": "10000", "php.opcache.memoryMB": "256", "php.opcache.maxFiles": "32531",
		"php.opcache.checkFiles": "true", "rules.cache.enabled": "true", "php.workers": "4",
	} {
		if got := valueAt(doc, path); got != want {
			t.Errorf("%s is %s, not %s", path, got, want)
		}
	}
	if !strings.Contains(valueAt(doc, "rules.cache.bypassCookies"), "woocommerce_cart_hash") {
		t.Errorf("bypass cookies: %s", valueAt(doc, "rules.cache.bypassCookies"))
	}
	p, err := Preset.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if string(p.Spec.Previous["php.memoryLimitMB"]) != "256" || string(p.Spec.Previous["php.maxInputVars"]) != "null" {
		t.Errorf("previous: %v", p.Spec.Previous)
	}
	if len(p.Status.HeldBack) != 0 || string(p.Status.Applied["php.memoryLimitMB"]) != "512" {
		t.Errorf("status: %+v", p.Status)
	}
	cmps := e.comparisonsOf(t, s.ID)
	if len(cmps) != 1 || cmps[0].Spec.Source != SourcePreset || !slices.Contains(cmps[0].Spec.Resources, id) {
		t.Fatalf("comparisons: %+v", cmps)
	}

	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Preset.Name(), ID: id}}})
	doc = siteDoc(t, e, s.ID)
	if valueAt(doc, "php.memoryLimitMB") != "256" || valueAt(doc, "php.maxInputVars") != "" || valueAt(doc, "rules.cache.enabled") != "" {
		t.Errorf("after removing the preset the site has %v", doc)
	}
}

// A preset never raises what the account may use: memory the account
// can't give every worker is held back, and so is the page cache of a plan
// without it.
func TestPresetHeldBackByAccountAndPlan(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.limitAccount(t, account.AccountLimits{MemoryMax: 1 << 30})
	e.plans.Put(e.scope.ID, capabilities.AccountPlan{ID: "plan_small", Name: "Small", Isolation: capabilities.IsolationSandbox})
	s := e.site(t, "store", map[string]any{"php": map[string]any{"workers": 4}})
	id := store.NewID(Preset.Info().Prefix)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Preset.Name(), ID: id, Scope: e.scope,
		Spec: modulestest.JSON(t, PresetSpec{Site: s.ID, App: "magento", PHP: PresetPHP{MemoryLimitMB: 2048, OPcacheMB: 512, MaxExecutionS: 600}, PageCache: pageCacheFor("magento")})}}})
	doc := siteDoc(t, e, s.ID)
	if valueAt(doc, "php.memoryLimitMB") != "" || valueAt(doc, "rules.cache.enabled") != "" || valueAt(doc, "php.opcache.memoryMB") == "512" {
		t.Errorf("the account was given more than it has: %v", doc)
	}
	if valueAt(doc, "php.maxExecutionSeconds") != "600" {
		t.Errorf("what fits wasn't applied: %v", doc)
	}
	p, err := Preset.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, held := range []string{"php.memoryLimitMB", "php.opcache.memoryMB", "rules.cache"} {
		if !slices.Contains(p.Status.HeldBack, held) {
			t.Errorf("%s isn't held back: %v", held, p.Status.HeldBack)
		}
	}
}

// An object cache is turned on only where the account's plan includes it,
// and gives the site its server, the connection and the PHP extension;
// removing it puts the site back.
func TestObjectCacheFollowsThePlan(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "app", map[string]any{"framework": "laravel", "env": map[string]any{"APP_ENV": "production", "CACHE_STORE": "file"},
		"php": map[string]any{"extensions": []string{"intl"}}})
	e.plans.Put(e.scope.ID, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic", Isolation: capabilities.IsolationSandbox,
		Features: []string{capabilities.FeaturePageCache}})
	req, err := objectCacheRequest(ctx, e.Store, s.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Submit(t, req)
	if !capabilities.ErrNotInPlan.Is(err) {
		t.Fatalf("a plan without the object cache let one in: %v", err)
	}
	if msg := i18n.From(err).Message; !strings.Contains(msg, "Basic") || !strings.Contains(msg, "object cache") {
		t.Errorf("refusal: %s", msg)
	}

	e.plans.Put(e.scope.ID, capabilities.AccountPlan{ID: "plan_pro", Name: "Pro", Isolation: capabilities.IsolationSandbox,
		Features: []string{capabilities.FeatureObjectCache}})
	req, err = objectCacheRequest(ctx, e.Store, s.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	caches, err := listIndexed(ctx, e.Store, ObjectCache, "site", string(s.ID))
	if err != nil || len(caches) != 1 {
		t.Fatalf("caches: %v, %v", caches, err)
	}
	c := caches[0]
	if c.Spec.Server == "" || len(c.Spec.Previous) == 0 {
		t.Fatalf("cache: %+v", c.Spec)
	}
	if reqs := e.db.Requests(); len(reqs) == 0 || reqs[len(reqs)-1].Engine != engineValkey || reqs[len(reqs)-1].Owner.ID != c.ID {
		t.Errorf("the databases module was asked %+v", reqs)
	}
	doc := siteDoc(t, e, s.ID)
	if valueAt(doc, "env.CACHE_STORE") != `"redis"` || valueAt(doc, "env.REDIS_HOST") != `"127.0.0.1"` || valueAt(doc, "env.APP_ENV") != `"production"` {
		t.Errorf("env: %v", doc["env"])
	}
	if !strings.Contains(valueAt(doc, "php.extensions"), "redis") {
		t.Errorf("extensions: %s", valueAt(doc, "php.extensions"))
	}
	cmps := e.comparisonsOf(t, s.ID)
	if len(cmps) != 1 || !slices.Contains(cmps[0].Spec.Resources, c.ID) {
		t.Fatalf("comparisons: %+v", cmps)
	}
	// What an account had before it moved to a smaller plan keeps working.
	e.plans.Put(e.scope.ID, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic", Isolation: capabilities.IsolationSandbox})
	c.Spec.MemoryMB = 128
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: ObjectCache.Name(), ID: c.ID, Spec: modulestest.JSON(t, c.Spec)}}})

	// Rolling the change back removes the cache and puts the site back.
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Comparison.Name(), ID: cmps[0].ID, Action: "roll_back"}}})
	if left, _ := listIndexed(ctx, e.Store, ObjectCache, "site", string(s.ID)); len(left) != 0 {
		t.Errorf("the cache is still there: %+v", left)
	}
	doc = siteDoc(t, e, s.ID)
	if valueAt(doc, "env.CACHE_STORE") != `"file"` || valueAt(doc, "env.REDIS_HOST") != "" || valueAt(doc, "php.extensions") != `["intl"]` {
		t.Errorf("the site wasn't put back: %v", doc)
	}
}

// Without the databases module there is nothing to run a cache on, which
// the preview says.
func TestObjectCacheNeedsTheDatabasesModule(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "app", nil)
	e.SetAvailable(t, "databases", false)
	req, err := objectCacheRequest(ctx, e.Store, s.ID, engineMemcached, 64)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Submit(t, req); !capabilities.ErrUnavailable.Is(err) {
		t.Fatalf("an object cache without the databases module: %v", err)
	}
}

// An object cache removed while the databases module is off leaves its
// server, which only that module can remove, until it is on again: the
// next round then releases it.
func TestCacheServerReleasedOnceDatabasesIsBack(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "app", map[string]any{"framework": "laravel"})
	req, err := objectCacheRequest(ctx, e.Store, s.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	caches, err := listIndexed(ctx, e.Store, ObjectCache, "site", string(s.ID))
	if err != nil || len(caches) != 1 {
		t.Fatalf("caches: %v, %v", caches, err)
	}
	c := caches[0]
	// The server the databases module runs the cache on, which names the
	// cache as its owner.
	srv := e.server(t, e.scope, serverSpec{Name: "cache", Engine: engineValkey, Version: "8.1"})
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, srv.ID)
		if err != nil {
			return err
		}
		r.Labels = map[string]string{capabilities.OwnerLabel: string(c.ID)}
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	released := func() bool {
		_, err := e.db.Connection(ctx, e.Store, c.Spec.Server)
		return store.ErrNotFound.Is(err)
	}

	e.SetAvailable(t, "databases", false)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: ObjectCache.Name(), ID: c.ID}}})
	e.round(t)
	if released() {
		t.Fatal("the cache's server was released while the databases module was off")
	}
	e.SetAvailable(t, "databases", true)
	e.round(t)
	if !released() {
		t.Error("the server of a cache that is gone wasn't released once the databases module was on again")
	}
}

// One click turns a WordPress site's page cache on with WordPress's
// cookies, measured before and after.
func TestPageCacheOneClick(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "blog", map[string]any{"framework": "wordpress"})
	req, err := pageCacheRequest(ctx, e.Store, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	doc := siteDoc(t, e, s.ID)
	if valueAt(doc, "rules.cache.enabled") != "true" || !strings.Contains(valueAt(doc, "rules.cache.bypassCookies"), "wordpress_logged_in_") {
		t.Fatalf("cache: %v", doc["rules"])
	}
	if cmps := e.comparisonsOf(t, s.ID); len(cmps) != 1 || cmps[0].Spec.Source != SourceOneClick {
		t.Fatalf("comparisons: %+v", cmps)
	}
	if _, err := pageCacheRequest(ctx, e.Store, s.ID); !ErrPageCacheOn.Is(err) {
		t.Errorf("turning it on twice: %v", err)
	}
}

// A capacity test loads its site through the edge on this server, step by
// step, and records the most it answered within the thresholds.
func TestCapacityTestRuns(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "shop", nil)
	_, err := e.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: CapacityTest.Name(), Scope: e.scope,
		Spec: modulestest.JSON(t, CapacityTestSpec{Site: s.ID, Host: "elsewhere.example.com"})}}})
	if fields := i18n.From(err).Fields; len(fields) != 1 || fields[0].Code != "performance.no_host" || fields[0].Path != "spec.host" {
		t.Fatalf("a test of a name the site isn't served at: %v %+v", err, fields)
	}
	id := store.NewID(CapacityTest.Info().Prefix)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: CapacityTest.Name(), ID: id, Scope: e.scope,
		Spec: modulestest.JSON(t, CapacityTestSpec{Site: s.ID, Path: "/shop", MaxConcurrency: 200, Steps: 4, StepSeconds: 5, LatencyMS: 500})}}})
	preview, err := e.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpAction, Kind: CapacityTest.Name(), ID: id, Action: "run"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(preview.Effects, func(eff system.Effect) bool {
		return eff.Type == system.EffectDownload && strings.Contains(eff.Source, "oha")
	}) {
		t.Errorf("the preview doesn't say oha is downloaded: %+v", preview.Effects)
	}
	cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: CapacityTest.Name(), ID: id, Action: "run"}}})
	var run CapacityRun
	if err := json.Unmarshal(cs.Changes[0].Output, &run); err != nil {
		t.Fatal(err)
	}
	if run.URL != "https://shop.example.com/shop" || len(run.Steps) == 0 || run.CapacityRPS <= 0 || run.Tool != "oha "+ohaRelease.Version {
		t.Fatalf("run: %+v", run)
	}
	if run.LimitedBy != "latency" && run.LimitedBy != "errors" {
		t.Errorf("a ramp to 200 at once never saturated the simulated site: %+v", run)
	}
	obj, err := CapacityTest.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Status.Last == nil || len(obj.Status.History) != 1 || obj.Status.History[0].CapacityRPS != run.CapacityRPS {
		t.Fatalf("status: %+v", obj.Status)
	}
	// oha runs in a unit of its own for each step, against the edge on the
	// loopback address.
	var ran, inUnit bool
	for _, c := range e.Machine.Calls() {
		switch {
		case c.Area == "exec" && c.Target == ohaPath(ohaRelease.Version):
			ran = true
		case c.Area == "exec" && c.Target == progSystemdRun:
			inUnit = true
		}
	}
	if !ran || !inUnit {
		t.Errorf("oha ran %v, in a unit %v", ran, inUnit)
	}
}

// listeningEdge is an edge that says where it listens, as racksail dev's
// does for a port left to the system.
type listeningEdge struct {
	*fakeEdge
	https string
}

func (l listeningEdge) Listening(context.Context) (httpAddr, httpsAddr string, err error) {
	return "", l.https, nil
}

// Capacity tests send their requests to where the edge listens on the
// loopback address: the port it got when its address left the port to the
// system, which only the edge can say, and otherwise the port configured.
func TestCapacityTestsFindTheEdgesPort(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	// An edge that doesn't say where it listens, as one in another process
	// doesn't, leaves the address configured.
	for _, c := range []struct {
		config, listening string
		says              bool
		want, code        string
	}{
		{config: "", want: "127.0.0.1:443"},
		{config: "[::]:443", want: "127.0.0.1:443"},
		{config: "127.0.0.1:7443", listening: "127.0.0.1:7443", says: true, want: "127.0.0.1:7443"},
		{config: "127.0.0.1:0", listening: "127.0.0.1:54321", says: true, want: "127.0.0.1:54321"},
		{config: "[::]:0", listening: "[::]:54321", says: true, want: "127.0.0.1:54321"},
		{config: "127.0.0.1:0", says: true, code: "performance.edge_not_listening"},
		{config: "127.0.0.1:0", code: "performance.edge_not_listening"},
		{config: "203.0.113.5:443", code: "performance.edge_not_local"},
	} {
		e.Services.Config.Edge.HTTPS = c.config
		e.Services.Edge = e.edge
		if c.says {
			e.Services.Edge = listeningEdge{fakeEdge: e.edge, https: c.listening}
		}
		got, err := e.m.edgeHTTPS(ctx)
		if c.code != "" {
			if string(i18n.From(err).Code) != c.code {
				t.Errorf("%q listening on %q: %q, %v", c.config, c.listening, got, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%q listening on %q: %q, %v; want %q", c.config, c.listening, got, err, c.want)
		}
	}

	// A test runs against an edge whose port the system picked.
	e.Services.Config.Edge.HTTPS = "127.0.0.1:0"
	e.Services.Edge = listeningEdge{fakeEdge: e.edge, https: "127.0.0.1:54321"}
	s := e.site(t, "shop", nil)
	id := store.NewID(CapacityTest.Info().Prefix)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: CapacityTest.Name(), ID: id, Scope: e.scope,
		Spec: modulestest.JSON(t, CapacityTestSpec{Site: s.ID, MaxConcurrency: 20, Steps: 2, StepSeconds: 5})}}})
	cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: CapacityTest.Name(), ID: id, Action: "run"}}})
	var run CapacityRun
	if err := json.Unmarshal(cs.Changes[0].Output, &run); err != nil {
		t.Fatal(err)
	}
	if len(run.Steps) == 0 || run.CapacityRPS <= 0 {
		t.Errorf("run against an edge on a port the system picked: %+v", run)
	}
}

// Each step of a capacity test runs oha as nobody in a unit of its own,
// within the slice of the site's account and with limits of its own, able
// to reach the machine's own addresses only. A test runs alone on its
// server: one asked for while another runs is refused, whether the other
// is the agent's own or a step left running from before it restarted.
func TestCapacityTestRunsAloneInItsAccount(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	in := LoadTestInput{Version: ohaRelease.Version, Account: e.slug, URL: "https://shop.example.com/", Address: "127.0.0.1:443",
		Steps: []int{10}, StepSeconds: 5, LatencyMS: 1000, ErrorPercent: 2}
	var mu sync.Mutex
	var units [][]string
	started, release := make(chan struct{}, 1), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)
	// The first step waits until it is let go, so the test it belongs to
	// is still running when the next is asked for.
	e.Machine.SetProgram(progSystemdRun, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		mu.Lock()
		units = append(units, slices.Clone(cmd.Args))
		first := len(units) == 1
		mu.Unlock()
		if first {
			started <- struct{}{}
			<-release
		}
		i := slices.Index(cmd.Args, "--")
		if i < 0 || i+1 >= len(cmd.Args) {
			return system.Output{ExitCode: 1, Stderr: []byte("no command\n")}, nil
		}
		return simOha(ctx, m, system.Command{Path: cmd.Args[i+1], Args: cmd.Args[i+2:]})
	})
	done := make(chan error, 1)
	go func() {
		_, err := RunLoadTest.Call(ctx, e.Agent, in, agent.CallOptions{})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("the test ran no unit: %v", err)
	}
	_, err := RunLoadTest.Call(ctx, e.Agent, in, agent.CallOptions{})
	refusedWith(t, err, ErrLoadTestRunning.Code)
	releaseOnce()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := RunLoadTest.Call(ctx, e.Agent, in, agent.CallOptions{}); err != nil {
		t.Fatalf("a test once the one before it finished: %v", err)
	}
	mu.Lock()
	ran := slices.Clone(units)
	mu.Unlock()
	if len(ran) != 2 {
		t.Fatalf("%d steps ran; want 2", len(ran))
	}
	for _, args := range ran {
		i := slices.Index(args, "--")
		if i < 0 || args[i+1] != ohaPath(ohaRelease.Version) {
			t.Fatalf("the unit runs %v", args)
		}
		for _, want := range []string{
			"--uid=nobody", "--slice=" + system.AccountSlice(e.slug), "--property=ProtectSystem=strict", "--property=InaccessiblePaths=-" + system.RunDir,
			"--property=MemoryMax=512M", "--property=CPUQuota=200%", "--property=TasksMax=256", "--property=RuntimeMaxSec=65s",
			"--property=IPAddressDeny=any", "--property=IPAddressAllow=localhost",
		} {
			if !slices.Contains(args[:i], want) {
				t.Errorf("the step's unit has no %s: %v", want, args[:i])
			}
		}
	}

	// A step left running from before the agent restarted, until its
	// unit's time is up.
	systemd := e.Machine.Backend().Units
	left := loadUnitPrefix + e.slug + "-0a1b2c3d.service"
	if err := e.Machine.Backend().Files.WriteFile(ctx, path.Join(system.UnitDir, left), []byte("[Service]\nExecStart="+ohaPath(ohaRelease.Version)+"\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := systemd.Start(ctx, left); err != nil {
		t.Fatal(err)
	}
	_, err = RunLoadTest.Call(ctx, e.Agent, in, agent.CallOptions{})
	refusedWith(t, err, ErrLoadTestRunning.Code)
	if err := systemd.Stop(ctx, left); err != nil {
		t.Fatal(err)
	}
	if _, err := RunLoadTest.Call(ctx, e.Agent, in, agent.CallOptions{}); err != nil {
		t.Fatalf("a test once the step left running ended: %v", err)
	}
}

// oha is installed when its program isn't there, even where its release's
// directory is, as one emptied by hand; a program that can run is left as
// it is, and one without its mode gets it.
func TestLoadTesterInstalledAgain(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	files := e.Machine.Backend().Files
	bin, dest := ohaPath(ohaRelease.Version), path.Dir(ohaPath(ohaRelease.Version))
	install := func() bool {
		t.Helper()
		res, err := InstallLoadTester.Call(ctx, e.Agent, LoadTesterInput{Version: ohaRelease.Version}, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Changed
	}
	installs := func() int {
		n := 0
		for _, c := range e.Machine.Calls() {
			if c.Area == "packages" && c.Op == "install_archive" && c.Target == dest {
				n++
			}
		}
		return n
	}
	if !install() || installs() != 1 {
		t.Fatalf("installing oha: %d installs", installs())
	}
	if _, err := files.Stat(ctx, dest); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Stat(ctx, bin); err == nil {
		if err := files.Remove(ctx, bin); err != nil {
			t.Fatal(err)
		}
	}
	if !install() || installs() != 2 {
		t.Fatalf("a release's directory without its program counts as installed: %d installs", installs())
	}

	if err := files.WriteFile(ctx, bin, []byte("oha"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if !install() || installs() != 2 {
		t.Fatalf("a program without its mode: %d installs", installs())
	}
	if st, err := files.Stat(ctx, bin); err != nil || st.Mode&0o111 == 0 {
		t.Fatalf("oha's program: %+v %v", st, err)
	}
	if install() || installs() != 2 {
		t.Errorf("an installed oha was installed again: %d installs", installs())
	}
}

// A run of image optimization makes a site's images smaller as the
// account's user, writes WebP copies when asked, and looks only at images
// changed since the last run the next time.
func TestImagesOptimized(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "photos", map[string]any{"framework": "wordpress"})
	files := e.Machine.Backend().Files
	uploads := e.uploads(t, "photos", "a.jpg", "b.png", "notes.txt")
	req, err := imagesRequest(ctx, e.Store, s.ID, ImageOptimizationSpec{WebP: true, Schedule: "weekly"})
	if err != nil {
		t.Fatal(err)
	}
	cs := e.MustApply(t, req)
	var run ImageRun
	if err := json.Unmarshal(cs.Changes[len(cs.Changes)-1].Output, &run); err != nil {
		t.Fatal(err)
	}
	if run.Files != 2 || run.Optimized != 2 || run.WebP != 2 || run.BytesAfter >= run.BytesBefore {
		t.Fatalf("run: %+v", run)
	}
	if _, err := files.Stat(ctx, path.Join(uploads, "a.jpg.webp")); err != nil {
		t.Errorf("no WebP copy: %v", err)
	}
	list, _ := listIndexed(ctx, e.Store, ImageOptimization, "site", string(s.ID))
	if len(list) != 1 || list[0].Status.Runs != 1 || list[0].Status.SavedBytes <= 0 || list[0].Status.NextRun == nil || list[0].Status.Since == nil {
		t.Fatalf("status: %+v", list)
	}
	// The tools came from Debian's packages the first time.
	if pkgs, err := e.Machine.Backend().Packages.Installed(ctx, "jpegoptim", "optipng", "webp"); err != nil || len(pkgs) != 3 {
		t.Errorf("the tools aren't installed: %+v, %v", pkgs, err)
	}
	// Nothing changed since, so the next run has nothing to do.
	req, err = imagesRequest(ctx, e.Store, s.ID, list[0].Spec)
	if err != nil {
		t.Fatal(err)
	}
	cs = e.MustApply(t, req)
	if err := json.Unmarshal(cs.Changes[len(cs.Changes)-1].Output, &run); err != nil {
		t.Fatal(err)
	}
	if run.Files != 0 {
		t.Errorf("the second run looked at %d images again", run.Files)
	}
}

// Lossy recompression snapshots the site's files first where backups keep
// snapshots.
func TestLossyImagesSnapshotFirst(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "photos", nil)
	req, err := imagesRequest(ctx, e.Store, s.ID, ImageOptimizationSpec{Lossy: true, Quality: 75})
	if err != nil {
		t.Fatal(err)
	}
	req.DryRun = true
	preview, err := e.Submit(t, req)
	if err != nil {
		t.Fatal(err)
	}
	if preview.State != changeset.StatePlanned {
		t.Fatalf("preview: %+v", preview)
	}
	snaps, err := e.snaps.Snapshots(ctx, e.Store, s.ID)
	if err != nil || len(snaps) != 1 || !strings.Contains(snaps[0].Reason, "lossy") {
		t.Errorf("a lossy run doesn't snapshot the site first: %+v, %v", snaps, err)
	}
}

// With auto-tune on, a round applies a safe suggestion on its own, once,
// within the profile's bounds, and leaves the target alone while the
// change is measured.
func TestAutoTune(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "busy", map[string]any{"php": map[string]any{"workers": 4}})
	profile := store.NewID(Profile.Info().Prefix)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Profile.Name(), ID: profile, Scope: e.scope,
		Spec: modulestest.JSON(t, ProfileSpec{Target: s.ID, AutoTune: AutoTune{Enabled: true, MaxWorkers: 5}})}}})
	now := e.clock.Now()
	e.record(t, s.ID, now.Add(-2*time.Hour), now.Add(-time.Minute), saturated(4, 900))
	e.round(t)
	if got := phpWorkers(t, e, s.ID); got != 5 {
		t.Fatalf("auto-tune gave the site %d workers, past its bound of 5", got)
	}
	cmps := e.comparisonsOf(t, s.ID)
	if len(cmps) != 1 || cmps[0].Spec.Source != SourceAutoTune {
		t.Fatalf("comparisons: %+v", cmps)
	}
	p, _ := Profile.Get(ctx, e.Store, profile)
	if p.Status.AutoTuned == nil {
		t.Error("the profile doesn't say when auto-tune acted")
	}
	e.round(t)
	if len(e.comparisonsOf(t, s.ID)) != 1 {
		t.Error("auto-tune changed the site again while its change was measured")
	}
}

// New PHP sites and database servers that leave them out get the defaults
// measured for the server; with manual defaults, sites keep web hosting's.
func TestMeasuredDefaultsOfNewSitesAndServers(t *testing.T) {
	e := newEnv(t)
	d := e.m.currentDefaults(context.Background())
	if d.Workers < 2 || d.OPcacheMB == 0 || d.DatabaseMemoryMB < 128 || d.DatabaseConnections < 100 {
		t.Fatalf("defaults: %+v", d)
	}
	s := e.site(t, "fresh", nil)
	if s.Spec.PHP.Workers != d.Workers || s.Spec.PHP.OPcache.MemoryMB != d.OPcacheMB {
		t.Errorf("a new site got %+v, not the measured %d workers and %d MiB", s.Spec.PHP, d.Workers, d.OPcacheMB)
	}
	own := e.site(t, "own", map[string]any{"php": map[string]any{"workers": 3}})
	if own.Spec.PHP.Workers != 3 {
		t.Errorf("a site's own workers were replaced: %d", own.Spec.PHP.Workers)
	}
	srv := e.server(t, store.ServerScope(), serverSpec{Name: "main", Engine: engineMariaDB, Version: "11.8"})
	if srv.Spec.MemoryMB != d.DatabaseMemoryMB || srv.Spec.MaxConnections != d.DatabaseConnections {
		t.Errorf("a new server got %d MB and %d connections", srv.Spec.MemoryMB, srv.Spec.MaxConnections)
	}

	settings := map[string]any{"manualDefaults": true}
	id, _ := e.Manager.Resource(moduleID)
	mod, err := e.Store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := decodeDoc(mod.Spec)
	doc["settings"] = settings
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: mod.Kind, ID: id, Spec: mustJSON(doc)}}})
	manual := e.site(t, "manual", nil)
	if manual.Spec.PHP.Workers != 0 {
		t.Errorf("with manual defaults a site got %d workers", manual.Spec.PHP.Workers)
	}
}

// What the module keeps of a site goes once the site is deleted, in a
// change set of its own.
func TestSiteGoneTakesItsPerformance(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "old", nil)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: Profile.Name(), Scope: e.scope, Spec: modulestest.JSON(t, ProfileSpec{Target: s.ID})},
		{Op: changeset.OpCreate, Kind: CapacityTest.Name(), Scope: e.scope, Spec: modulestest.JSON(t, CapacityTestSpec{Site: s.ID})},
	}})
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: kindSite, ID: s.ID}}})
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.Settle(t)
		left := 0
		for _, k := range []string{Profile.Name(), CapacityTest.Name()} {
			page, err := e.Store.List(ctx, store.Query{Kind: k, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			left += len(page.Items)
		}
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of the site's performance resources are left", left)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A site whose PHP runs is measured on the simulated server: its pool, its
// OPcache, and what the edge answered for it.
func TestMeasuringASite(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "live", map[string]any{"php": map[string]any{"workers": 6}})
	e.round(t)
	if f := e.findings(t, s.ID); f.State != stateAsleep {
		t.Errorf("a site whose PHP doesn't run is %s", f.State)
	}
	e.runPHP(t, s, 6, 192)
	now := e.clock.Now()
	e.edge.answered(s.ID,
		edge.AccessEntry{Time: now.Add(10 * time.Second), Method: "GET", Path: "/", Status: 200, DurationMS: 120, Cache: "miss"},
		edge.AccessEntry{Time: now.Add(20 * time.Second), Method: "GET", Path: "/", Status: 200, DurationMS: 2, Cache: "hit"},
		edge.AccessEntry{Time: now.Add(30 * time.Second), Method: "GET", Path: "/style.css", Status: 200, DurationMS: 1},
		edge.AccessEntry{Time: now.Add(40 * time.Second), Method: "POST", Path: "/checkout", Status: 502, DurationMS: 2400},
	)
	e.clock.Add(time.Minute)
	e.round(t)
	f := e.findings(t, s.ID)
	if f.State != stateMeasured {
		t.Fatalf("state %s: %s", f.State, f.Error)
	}
	series, err := e.m.store().Series(ctx, s.ID, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	latest, _ := series.Latest()
	v := latest.Values
	if v[mWorkersLimit] != 6 || v[mOPcacheEnabled] != 1 || v[mOPcacheLimit] != 192 || v[mWorkersActive] < 1 {
		t.Errorf("PHP: %v", v)
	}
	if v[mEdgeRequests] != 4 || v[mPageHitRate] != 50 || v[mErrors] != 50 || v[mTimeMax] != 2400 {
		t.Errorf("edge: %v", v)
	}
	if !slices.ContainsFunc(f.SlowRequests, func(d RequestDigest) bool { return d.Path == "/checkout" && d.Method == "POST" }) {
		t.Errorf("slow requests: %+v", f.SlowRequests)
	}
	if _, err := e.Machine.Backend().Files.Stat(ctx, statusScriptPath); err != nil {
		t.Errorf("the OPcache's script isn't there: %v", err)
	}
}

// A database server is measured with its engine's own client on the
// simulated server.
func TestMeasuringServers(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.Machine.Backend().Packages.Install(ctx, system.PackageRequest{Name: "mariadb-server"}, system.PackageRequest{Name: "valkey-server"}); err != nil {
		t.Fatal(err)
	}
	// PostgreSQL's client comes from a repository of its own.
	e.Machine.SetProgram(progPsql, simPsql)
	main := e.server(t, store.ServerScope(), serverSpec{Name: "main", Engine: engineMariaDB, Version: "11.8"})
	cache := e.server(t, e.scope, serverSpec{Name: "cache-1", Engine: engineValkey, Version: "8.1"})
	pg := e.server(t, store.ServerScope(), serverSpec{Name: "reports", Engine: enginePostgreSQL, Version: "17"})
	e.round(t)
	if f := e.findings(t, main.ID); f.State != stateStopped {
		t.Errorf("a server that doesn't run is %s: %s", f.State, f.Error)
	}
	for _, name := range []string{"main", "cache-1", "reports"} {
		e.runServer(t, name)
	}
	e.clock.Add(5 * time.Minute)
	e.round(t)
	for _, id := range []store.ID{main.ID, cache.ID, pg.ID} {
		f := e.findings(t, id)
		if f.State != stateMeasured {
			t.Errorf("%s is %s: %s", id, f.State, f.Error)
			continue
		}
		series, err := e.m.store().Series(ctx, id, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		latest, _ := series.Latest()
		if _, ok := latest.Values[mConnections]; !ok {
			t.Errorf("%s: %v", id, latest.Values)
		}
	}
}

// The module's hooks act in a change set that turns the module on, which
// the core lets the module's own resources in with: a preset given with it
// applies and is measured, and a site created with it gets the measured
// defaults. A site created while the module is off gets web hosting's.
func TestHooksActInTheChangeSetThatTurnsTheModuleOn(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := e.m.currentDefaults(ctx)
	s := e.site(t, "shop", map[string]any{"framework": "wordpress", "php": map[string]any{"memoryLimitMB": 256, "workers": 4}})
	e.TurnOff(t, moduleID)
	if off := e.site(t, "quiet", nil); off.Spec.PHP.Workers != 0 || off.Spec.PHP.OPcache.MemoryMB != 0 {
		t.Errorf("a site created while the module is off got %+v", off.Spec.PHP)
	}

	req, err := e.Manager.TurnOnRequest(ctx, moduleID)
	if err != nil {
		t.Fatal(err)
	}
	preset, fresh := store.NewID(Preset.Info().Prefix), store.NewID("site")
	req.Changes = append(req.Changes,
		changeset.Change{Op: changeset.OpCreate, Kind: Preset.Name(), ID: preset, Scope: e.scope,
			Spec: modulestest.JSON(t, PresetSpec{Site: s.ID, App: "wordpress", PHP: PresetPHP{MemoryLimitMB: 512}})},
		changeset.Change{Op: changeset.OpCreate, Kind: kindSite, ID: fresh, Scope: e.scope,
			Spec: modulestest.JSON(t, map[string]any{"name": "fresh", "stack": "php"})},
	)
	e.MustApply(t, req)
	if got := valueAt(siteDoc(t, e, s.ID), "php.memoryLimitMB"); got != "512" {
		t.Errorf("the preset gave the shop %s MiB", got)
	}
	if cmps := e.comparisonsOf(t, s.ID); len(cmps) != 1 || !slices.Contains(cmps[0].Spec.Resources, preset) {
		t.Errorf("comparisons: %+v", cmps)
	}
	if got := e.getSite(t, fresh).Spec.PHP; got.Workers != d.Workers || got.OPcache.MemoryMB != d.OPcacheMB {
		t.Errorf("a site created with the module got %+v; want %d workers and %d MiB", got, d.Workers, d.OPcacheMB)
	}
}

// uploads gives a WordPress site's uploads folder files as its account's
// user wrote them, and returns the folder.
func (e *env) uploads(t *testing.T, site string, names ...string) string {
	t.Helper()
	ctx := context.Background()
	files := e.Machine.Backend().Files
	owner := system.Owner{User: e.slug, Group: e.slug}
	dir := siteDirOf(e.slug, site)
	uploads := path.Join(dir, "files", "wp-content", "uploads")
	for _, d := range []string{path.Dir(dir), dir, path.Join(dir, "files"), path.Join(dir, "files", "wp-content"), uploads} {
		if err := files.Mkdir(ctx, d, 0o750, owner); err != nil && !strings.Contains(err.Error(), "exist") {
			t.Fatal(err)
		}
	}
	image := make([]byte, 60<<10)
	for _, name := range names {
		if err := files.WriteFile(ctx, path.Join(uploads, name), image, 0o644, owner); err != nil {
			t.Fatal(err)
		}
	}
	return uploads
}

// noSteps runs the steps of a plan that has none.
type noSteps struct{}

func (noSteps) Run(context.Context, []agent.Step) ([]agent.StepResult, error) { return nil, nil }

// An object cache whose server can't be reached says why, and stops
// telling its site where a server that is gone was.
func TestObjectCacheSaysWhenItsServerIsGone(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "app", map[string]any{"framework": "laravel"})
	req, err := objectCacheRequest(ctx, e.Store, s.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	caches, err := listIndexed(ctx, e.Store, ObjectCache, "site", string(s.ID))
	if err != nil || len(caches) != 1 {
		t.Fatalf("caches: %v, %v", caches, err)
	}
	c := caches[0]
	rec := &objectCacheReconciler{m: e.m}
	st, err := rec.Apply(ctx, c, reconcile.Plan{}, noSteps{})
	if err != nil || st.Phase != store.PhaseReady || st.Socket != "127.0.0.1:6379" {
		t.Fatalf("with its server: %+v, %v", st, err)
	}
	c.Status = st
	if _, err := e.db.Release(ctx, e.Store, c.ID); err != nil {
		t.Fatal(err)
	}
	st, err = rec.Apply(ctx, c, reconcile.Plan{}, noSteps{})
	if err != nil || st.Phase != store.PhaseDegraded || st.Socket != "" || st.Code != store.ErrNotFound.Code || st.Message == "" {
		t.Errorf("without its server: %+v, %v", st, err)
	}
}
