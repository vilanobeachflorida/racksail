package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func TestPatterns(t *testing.T) {
	for _, tc := range []struct {
		pattern, point Point
		match          bool
	}{
		{"web.site.*.validate", "web.site.create.validate", true},
		{"web.site.*.validate", "web.site.deploy.validate", true},
		{"web.site.*.validate", "web.site.create.plan", false},
		{"*.*.create.plan", "dns.zone.create.plan", true},
		{"*.*.create.plan", "core.boot", false},
		{"web.*.create.validate", "web.site.create.validate", true},
		{"web.*.create.validate", "mail.mailbox.create.validate", false},
		// A wildcard stays within its segment.
		{"web.*.validate", "web.site.create.validate", false},
		{"web.site.re*.validate", "web.site.restart.validate", true},
		{"web.site.create.validate", "web.site.create.validate", true},
	} {
		if got := MatchPoint(tc.pattern, tc.point); got != tc.match {
			t.Errorf("MatchPoint(%s, %s) = %v", tc.pattern, tc.point, got)
		}
	}
	if KindPattern("", "create", "plan") != "*.*.create.plan" || KindPattern("web.site", "", "validate") != "web.site.*.validate" {
		t.Error("kind patterns")
	}
	if k, op, st, ok := ParseKindPoint("core.module.turn_on.applied"); !ok || k != "core.module" || op != "turn_on" || st != "applied" {
		t.Errorf("parse = %s %s %s %v", k, op, st, ok)
	}
	if _, _, _, ok := ParseKindPoint("system.caddy.config"); ok {
		t.Error("a configuration point isn't a point of the change pipeline")
	}

	r := newRegistry()
	var order []string
	add := func(owner string, p Point, prio int) {
		if err := r.Register(Registration{Point: p, Kind: Validate, Owner: owner, Priority: prio,
			OnValidate: func(context.Context, *Context) error { order = append(order, owner); return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	add("rule:everything", "*.*.*.validate", 5)
	add("addon:site-guard", "web.site.create.validate", 1)
	add("addon:deploys", "web.site.deploy.validate", 1)
	cs := testChangeSet()
	if err := (&Runner{Registry: r}).Validate(context.Background(), "web.site.create.validate", cs, &cs.Changes[0]); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "addon:site-guard,rule:everything" {
		t.Errorf("order = %v", order)
	}
	for _, bad := range []Registration{
		{Point: "mail.*.*.validate", Kind: Validate, Owner: "addon:x", OnValidate: func(context.Context, *Context) error { return nil }},
		{Point: "system.*.config", Kind: System, Owner: "addon:x", OnConfig: func(context.Context, *ConfigPatch) error { return nil }},
		{Point: "*", Kind: Observe, Owner: "addon:x", OnObserve: func(context.Context, *Context) {}},
	} {
		if err := r.Register(bad); err == nil {
			t.Errorf("registration should fail: %s %s", bad.Kind, bad.Point)
		}
	}
	if got := r.Matching("web.site.*.applied"); len(got) != 4 {
		t.Errorf("matching = %v", got)
	}
	r.Unregister("rule:everything")
	if len(r.For("web.site.create.validate", Validate)) != 1 {
		t.Error("unregistering removes pattern hooks too")
	}
}

func TestOwnersAndOverride(t *testing.T) {
	r := newRegistry()
	ok := func(context.Context, *Context) error { return nil }
	if err := r.Register(Registration{Point: "web.site.create.validate", Kind: Validate, Owner: "core:modules", OnValidate: ok}); err != nil {
		t.Errorf("the core registers hooks of its own: %v", err)
	}
	if err := r.Register(Registration{Point: "web.site.create.validate", Kind: Validate, Owner: "rule:pol_x", Override: true, OnValidate: ok}); err == nil {
		t.Error("rules can't hold core.override")
	}
	if err := r.Register(Registration{Point: "web.site.create.validate", Kind: Validate, Owner: "core:", OnValidate: ok}); err == nil {
		t.Error("owners need a name")
	}
	if got := r.Owners(); len(got) != 1 || got[0] != "core:modules" {
		t.Errorf("owners = %v", got)
	}
}

func TestBreakerPersistsAndNotifies(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"memory", "sql"} {
		t.Run(kind, func(t *testing.T) {
			var st BreakerStore = NewMemoryBreakers()
			if kind == "sql" {
				db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "state.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				if st, err = NewSQLBreakers(ctx, db); err != nil {
					t.Fatal(err)
				}
			}
			r := newRegistry()
			if err := r.UseBreakerStore(ctx, st, nil); err != nil {
				t.Fatal(err)
			}
			if err := r.Register(Registration{Point: "web.site.*.plan", Kind: Modify, Owner: "addon:flaky",
				OnModify: func(context.Context, *Context) error { return errors.New("the backend is down") }}); err != nil {
				t.Fatal(err)
			}
			bus := events.NewMemory(10)
			sub := bus.Subscribe(events.Filter{Types: []string{"core.hook.disabled"}}, 2)
			defer sub.Close()
			runner := &Runner{Registry: r, Events: bus, Audit: bus}
			for range BreakerThreshold {
				if err := runner.Modify(ctx, "web.site.create.plan", testChangeSet(), []int{0}); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case e := <-sub.C:
				var data HookDisabledData
				if err := json.Unmarshal(e.Data, &data); err != nil || data.Owner != "addon:flaky" || data.Point != "web.site.*.plan" || data.Failures != BreakerThreshold || data.Reason != "the backend is down" {
					t.Errorf("event data = %s, %v", e.Data, err)
				}
			case <-time.After(time.Second):
				t.Fatal("no event about the switched-off hook")
			}
			if audit, _, _ := bus.QueryAudit(ctx, events.Query{Types: []string{"core.hook.disable"}}); len(audit) != 1 {
				t.Errorf("audit = %+v", audit)
			}

			// A registry that starts over with the same store keeps the hook
			// off, and so does registering the hook again.
			again := newRegistry()
			if err := again.UseBreakerStore(ctx, st, nil); err != nil {
				t.Fatal(err)
			}
			if err := again.Register(Registration{Point: "web.site.*.plan", Kind: Modify, Owner: "addon:flaky", OnModify: func(context.Context, *Context) error { return nil }}); err != nil {
				t.Fatal(err)
			}
			if len(again.For("web.site.create.plan", Modify)) != 0 || len(again.Disabled()) != 1 {
				t.Error("a hook the breaker switched off stays off after a restart")
			}
			if err := again.Enable(ctx, "addon:flaky", "web.site.*.plan"); err != nil {
				t.Fatal(err)
			}
			if err := again.Enable(ctx, "addon:flaky", "web.site.*.plan"); !errors.Is(err, ErrNotDisabled) {
				t.Errorf("enabling twice: %v", err)
			}
			if len(again.For("web.site.create.plan", Modify)) != 1 {
				t.Error("an admin switches it back on")
			}
			if left, _ := st.Disabled(ctx); len(left) != 0 {
				t.Errorf("the store still has %+v", left)
			}
		})
	}
}

// caddyConfig declares a configuration point whose check refuses documents
// without a listen address and whose invariants protect the sandbox.
func caddyConfig(t *testing.T, r *Registry, checks *atomic.Int32) {
	t.Helper()
	if err := r.DeclareConfig(ConfigService{
		Point: "system.caddy.config", Description: "Caddy's configuration.",
		Check: func(ctx context.Context, doc map[string]any) error {
			checks.Add(1)
			if _, ok := doc["listen"]; !ok {
				return errors.New("caddy: no listen address")
			}
			return nil
		},
		Invariants: []Invariant{
			KeepTrue("sandbox.noNewPrivileges", "Processes can't gain privileges."),
			AtMost("limits.memoryMB", "The memory limit."),
			AtLeast("tls.minVersion", "The oldest TLS version."),
			KeepItems("sandbox.deny", "Addresses the service may not reach."),
			KeepValue("admin", "The admin endpoint."),
		},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestConfigChecksInvariantsAndOverride(t *testing.T) {
	ctx := context.Background()
	base := func() map[string]any {
		return map[string]any{
			"listen":  ":443",
			"admin":   "off",
			"sandbox": map[string]any{"noNewPrivileges": true, "deny": []any{"10.0.0.0/8", "127.0.0.1"}},
			"limits":  map[string]any{"memoryMB": 256},
			"tls":     map[string]any{"minVersion": 1.2},
		}
	}
	patch := func(owner string, override bool, fn func(doc map[string]any)) Registration {
		return Registration{Point: "system.caddy.config", Kind: System, Owner: owner, Override: override,
			OnConfig: func(ctx context.Context, p *ConfigPatch) error { fn(p.Config); return nil }}
	}
	for name, tc := range map[string]struct {
		reg     Registration
		applied bool
		code    i18n.Code
	}{
		"stricter is fine": {reg: patch("addon:strict", false, func(d map[string]any) {
			d["limits"].(map[string]any)["memoryMB"] = 128
			d["tls"].(map[string]any)["minVersion"] = 1.3
			d["sandbox"].(map[string]any)["deny"] = []any{"10.0.0.0/8", "127.0.0.1", "192.168.0.0/16"}
		}), applied: true},
		"turning a protection off": {reg: patch("addon:loose", false, func(d map[string]any) {
			d["sandbox"].(map[string]any)["noNewPrivileges"] = "no"
		}), code: ErrInvariant.Code},
		"raising a limit": {reg: patch("addon:loose", false, func(d map[string]any) {
			d["limits"].(map[string]any)["memoryMB"] = 4096
		}), code: ErrInvariant.Code},
		"taking a limit away": {reg: patch("addon:loose", false, func(d map[string]any) {
			delete(d, "limits")
		}), code: ErrInvariant.Code},
		"lowering a minimum": {reg: patch("addon:loose", false, func(d map[string]any) {
			d["tls"].(map[string]any)["minVersion"] = 1.0
		}), code: ErrInvariant.Code},
		"dropping a denied address": {reg: patch("addon:loose", false, func(d map[string]any) {
			d["sandbox"].(map[string]any)["deny"] = []any{"10.0.0.0/8"}
		}), code: ErrInvariant.Code},
		"changing a protected value": {reg: patch("addon:loose", false, func(d map[string]any) {
			d["admin"] = "localhost:2019"
		}), code: ErrInvariant.Code},
		"a document the service refuses": {reg: patch("addon:broken", false, func(d map[string]any) {
			delete(d, "listen")
		}), code: ErrConfigCheck.Code},
		"loosening with core.override": {reg: patch("addon:trusted", true, func(d map[string]any) {
			d["limits"].(map[string]any)["memoryMB"] = 1024
		}), applied: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRegistry()
			var checks atomic.Int32
			caddyConfig(t, r, &checks)
			if err := r.Register(tc.reg); err != nil {
				t.Fatal(err)
			}
			audit := events.NewMemory(10)
			res, err := (&Runner{Registry: r, Audit: audit}).PatchConfig(ctx, "caddy", "config", base())
			if err != nil {
				t.Fatal(err)
			}
			if tc.applied {
				if len(res.Applied) != 1 || len(res.Refused) != 0 {
					t.Fatalf("result = %+v", res)
				}
				if checks.Load() != 1 {
					t.Error("every patched document is checked")
				}
				records, _, _ := audit.QueryAudit(ctx, events.Query{Types: []string{"core.override"}})
				if tc.reg.Override && (len(res.Applied[0].Loosened) != 1 || len(records) != 1 || records[0].Actor.Name != "trusted") {
					t.Errorf("an override is shown and recorded: %+v, %+v", res.Applied, records)
				}
				if !tc.reg.Override && len(records) != 0 {
					t.Errorf("records = %+v", records)
				}
				return
			}
			if len(res.Applied) != 0 || len(res.Refused) != 1 || res.Refused[0].Code != tc.code {
				t.Fatalf("result = %+v", res)
			}
			if fmt.Sprint(res.Config) != fmt.Sprint(base()) {
				t.Errorf("a refused patch is rolled back: %v", res.Config)
			}
			if r.Failures(tc.reg.Owner, "system.caddy.config") != 1 {
				t.Error("a refused patch counts as a failure of its hook")
			}
		})
	}

	// A blocking hook whose patch is refused stops the change.
	r := newRegistry()
	var checks atomic.Int32
	caddyConfig(t, r, &checks)
	blocking := patch("addon:strict", false, func(d map[string]any) { delete(d, "listen") })
	blocking.Failure = Block
	if err := r.Register(blocking); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Runner{Registry: r}).PatchConfig(ctx, "caddy", "config", base()); !errors.Is(err, ErrHookFailed) || !errors.Is(err, ErrConfigCheck) {
		t.Errorf("a blocking hook: %v", err)
	}

	// Effects label the file with every contributor.
	res := &PatchResult{Applied: []PatchContribution{{Owner: "addon:cdn", Changed: []string{"encode"}}}}
	if effs := res.Effects("/etc/racksail/generated/caddy.json"); len(effs) != 1 || effs[0].Contributor != "addon:cdn" || effs[0].Target != "/etc/racksail/generated/caddy.json" {
		t.Errorf("effects = %+v", effs)
	}
}

// edgeSpec and edgeKind are a resource whose reconciler writes Caddy's
// configuration with its system hooks' patches, for the rollback test.
type edgeSpec struct {
	Listen string `json:"listen"`
}

var edgeKind = store.Define[edgeSpec, store.Status](store.KindInfo{
	Name: "test.edge", Prefix: "edge", Scope: store.ScopeServer, Title: "Edge", Plural: "edges",
	Description: "Caddy's configuration, for testing configuration patches.",
})

const edgeFile = "/etc/racksail/generated/caddy.json"

type edgeReconciler struct{ hooks *Runner }

func (e edgeReconciler) Plan(ctx context.Context, obj *store.Object[edgeSpec, store.Status], req reconcile.Request) (reconcile.Plan, error) {
	res, err := e.hooks.PatchConfig(ctx, "caddy", "config", map[string]any{"listen": obj.Spec.Listen})
	if err != nil {
		return reconcile.Plan{}, err
	}
	raw, err := json.Marshal(res.Config)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Steps: []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: filepath.Dir(edgeFile), Mode: 0o755}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: edgeFile, Content: raw, Mode: 0o644}),
	}, Checks: []reconcile.HealthCheck{{Name: "edge", Type: reconcile.CheckUnit, Target: "racksail-edge.service"}}}, nil
}

func (edgeReconciler) Apply(ctx context.Context, obj *store.Object[edgeSpec, store.Status], plan reconcile.Plan, ex reconcile.Executor) (store.Status, error) {
	st := obj.Status
	return st, reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st, time.Now())
}

// edgeChecker says the edge works unless the file it reads has a setting
// it can't serve with, or always fails when down is set.
type edgeChecker struct {
	m    *sim.Machine
	down bool
}

func (c edgeChecker) Check(ctx context.Context, _ store.ID, hc reconcile.HealthCheck) error {
	data, _ := c.m.Backend().Files.ReadFile(ctx, edgeFile, 0)
	if c.down || strings.Contains(string(data), "broken") {
		return reconcile.ErrCheckFailed.New("check", hc.Name, "reason", "the edge doesn't answer")
	}
	return nil
}

// A patch the service's own check passes, but which the service doesn't
// come back healthy with, is rolled back: the configuration is written
// again without it, and its hook is switched off at the point, with an
// event for admins, who may switch it back on. The patches that work stay,
// whichever hook's comes first, and so does a patch that wasn't to blame,
// as when the service fails without it too.
func TestPatchesThatBreakAServiceAreRolledBack(t *testing.T) {
	ctx := context.Background()
	kinds := store.NewKindRegistry()
	if err := kinds.Register(edgeKind); err != nil {
		t.Fatal(err)
	}
	st := store.NewMemory(kinds)
	m := sim.New(sim.Options{})
	bus := events.NewMemory(10)
	reg := newRegistry()
	var checks atomic.Int32
	caddyConfig(t, reg, &checks)
	hooks := &Runner{Registry: reg, Events: bus, Audit: bus}
	recs := reconcile.NewRegistry()
	if err := recs.Register(reconcile.Typed(edgeKind, edgeReconciler{hooks: hooks})); err != nil {
		t.Fatal(err)
	}
	checker := &edgeChecker{m: m}
	runner := &reconcile.Runner{Store: st, Agent: agent.NewLocal(m.Backend(), nil), Registry: recs, Checker: checker}
	patch := func(owner, setting string) Registration {
		return Registration{Point: "system.caddy.config", Kind: System, Owner: owner,
			OnConfig: func(ctx context.Context, p *ConfigPatch) error { p.Config[setting] = true; return nil }}
	}
	for _, r := range []Registration{patch("addon:cdn", "encode"), patch("addon:fancy", "broken")} {
		if err := reg.Register(r); err != nil {
			t.Fatal(err)
		}
	}
	obj, _ := edgeKind.Encode(edgeKind.New(store.ServerScope(), edgeSpec{Listen: ":443"}))
	if err := st.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(ctx, obj) }); err != nil {
		t.Fatal(err)
	}
	file := func() map[string]any {
		data, _ := m.Backend().Files.ReadFile(ctx, edgeFile, 0)
		var doc map[string]any
		_ = json.Unmarshal(data, &doc)
		return doc
	}

	if err := runner.Reconcile(ctx, obj.ID, nil); err != nil {
		t.Fatalf("the patches that break the edge are rolled back, and the edge works: %v", err)
	}
	if doc := file(); doc["broken"] != nil || doc["encode"] != true || doc["listen"] != ":443" {
		t.Errorf("the configuration after the rollback = %v", doc)
	}
	got, _ := edgeKind.Get(ctx, st, obj.ID)
	if got.Status.Phase != store.PhaseReady {
		t.Errorf("the edge is %s: %s", got.Status.Phase, got.Status.Message)
	}
	disabled := reg.Disabled()
	if len(disabled) != 1 || disabled[0].Owner != "addon:fancy" || disabled[0].Failures != 1 ||
		disabled[0].Reason != "The service caddy didn't work with the new configuration, so the previous one was put back: The edge health check didn't pass: the edge doesn't answer." {
		t.Fatalf("the hooks switched off = %+v", disabled)
	}
	evs, _, _ := bus.QueryEvents(ctx, events.Query{Types: []string{events.HookDisabled.Name}})
	if len(evs) != 1 || !strings.HasPrefix(evs[0].Message, "addon:fancy was switched off on system.caddy.config: The service caddy didn't work") {
		t.Errorf("events = %+v", evs)
	}

	// A broken patch whose hook comes before one that works goes, and
	// the one that works stays.
	if err := reg.Register(patch("addon:alpha", "broken")); err != nil {
		t.Fatal(err)
	}
	if err := runner.Reconcile(ctx, obj.ID, nil); err != nil {
		t.Fatal(err)
	}
	if doc := file(); doc["encode"] != true || doc["broken"] != nil {
		t.Errorf("the configuration = %v", doc)
	}
	if disabled := reg.Disabled(); len(disabled) != 2 || disabled[0].Owner != "addon:fancy" || disabled[1].Owner != "addon:alpha" {
		t.Errorf("the hooks switched off = %+v", disabled)
	}

	// When no patch alone is to blame, they all go.
	if err := reg.Enable(ctx, "addon:fancy", "system.caddy.config"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Enable(ctx, "addon:alpha", "system.caddy.config"); err != nil {
		t.Fatal(err)
	}
	if err := runner.Reconcile(ctx, obj.ID, nil); err != nil {
		t.Fatal(err)
	}
	if doc := file(); doc["encode"] != nil || doc["broken"] != nil {
		t.Errorf("the configuration = %v", doc)
	}
	if disabled := reg.Disabled(); len(disabled) != 3 {
		t.Errorf("the hooks switched off = %+v", disabled)
	}
	if err := reg.Enable(ctx, "addon:cdn", "system.caddy.config"); err != nil {
		t.Fatal(err)
	}
	if err := runner.Reconcile(ctx, obj.ID, nil); err != nil || file()["encode"] != true {
		t.Errorf("a patch that works, switched back on, stays: %v, %v", file(), err)
	}

	// When the edge fails without the patch too, the patch wasn't to
	// blame: the reconcile fails and the hook stays on.
	checker.down = true
	if err := runner.Reconcile(ctx, obj.ID, nil); !errors.Is(err, reconcile.ErrCheckFailed) {
		t.Errorf("an edge that's down: %v", err)
	}
	if len(reg.For("system.caddy.config", System)) != 1 {
		t.Errorf("a hook that wasn't to blame was switched off: %+v", reg.Disabled())
	}
	checker.down = false
	if err := runner.Reconcile(ctx, obj.ID, nil); err != nil || file()["encode"] != true {
		t.Errorf("once the edge is back, the patch is in its configuration again: %v, %v", file(), err)
	}

	// A preview, outside any reconcile, keeps every patch.
	res, err := hooks.PatchConfig(ctx, "caddy", "config", map[string]any{"listen": ":443"})
	if err != nil || len(res.Applied) != 1 {
		t.Errorf("a preview = %+v, %v", res, err)
	}
}

// reloadingAgent writes the edge's configuration as the edge reloads it,
// which refuses one with a setting it can't serve with, after the
// service's own check passed it.
type reloadingAgent struct{ agent.Client }

func (a reloadingAgent) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	var in agent.WriteFileInput
	if op == agent.WriteFile.Name() && !opts.Check && json.Unmarshal(input, &in) == nil && in.Path == edgeFile && strings.Contains(string(in.Content), "broken") {
		return nil, agent.ErrFailed.New("op", op, "reason", "caddy refused to reload with it")
	}
	return a.Client.Call(ctx, op, input, opts)
}

// A patch the service won't reload with, though its own check passed it,
// is rolled back as one it fails its health checks with is: the
// configuration is written without it, and its hook is switched off.
func TestPatchesAServiceWontReloadWithAreRolledBack(t *testing.T) {
	ctx := context.Background()
	kinds := store.NewKindRegistry()
	if err := kinds.Register(edgeKind); err != nil {
		t.Fatal(err)
	}
	st := store.NewMemory(kinds)
	m := sim.New(sim.Options{})
	bus := events.NewMemory(10)
	reg := newRegistry()
	var checks atomic.Int32
	caddyConfig(t, reg, &checks)
	hooks := &Runner{Registry: reg, Events: bus, Audit: bus}
	recs := reconcile.NewRegistry()
	if err := recs.Register(reconcile.Typed(edgeKind, edgeReconciler{hooks: hooks})); err != nil {
		t.Fatal(err)
	}
	runner := &reconcile.Runner{Store: st, Agent: reloadingAgent{agent.NewLocal(m.Backend(), nil)}, Registry: recs, Checker: &edgeChecker{m: m}}
	for _, setting := range []string{"encode", "broken"} {
		if err := reg.Register(Registration{Point: "system.caddy.config", Kind: System, Owner: "addon:" + setting,
			OnConfig: func(ctx context.Context, p *ConfigPatch) error { p.Config[setting] = true; return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	obj, _ := edgeKind.Encode(edgeKind.New(store.ServerScope(), edgeSpec{Listen: ":443"}))
	if err := st.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(ctx, obj) }); err != nil {
		t.Fatal(err)
	}
	if err := runner.Reconcile(ctx, obj.ID, nil); err != nil {
		t.Fatalf("the patch the edge won't reload with is rolled back, and the edge works: %v", err)
	}
	data, _ := m.Backend().Files.ReadFile(ctx, edgeFile, 0)
	var doc map[string]any
	_ = json.Unmarshal(data, &doc)
	if doc["broken"] != nil || doc["encode"] != true {
		t.Errorf("the configuration after the rollback = %v", doc)
	}
	disabled := reg.Disabled()
	if len(disabled) != 1 || disabled[0].Owner != "addon:broken" ||
		disabled[0].Reason != "The service caddy didn't work with the new configuration, so the previous one was put back: The WriteFile operation failed: caddy refused to reload with it." {
		t.Errorf("the hooks switched off = %+v", disabled)
	}
}

func TestAppliedRecordsContributions(t *testing.T) {
	ctx := context.Background()
	audit := events.NewMemory(10)
	r := newRegistry()
	if err := r.Register(Registration{Point: "web.site.*.applied", Kind: Observe, Owner: "addon:cdn", Label: "CDN 2.0",
		OnObserve: func(context.Context, *Context) {}}); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{Registry: r, Audit: audit}
	cs := testChangeSet()
	cs.Title = "Create site"
	cs.Actor = &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Source: auth.SourceUI}
	zone := store.NewID("zone")
	cs.Changes = append(cs.Changes, changeset.ResourceChange{Op: changeset.OpCreate, Kind: "dns.zone", ID: zone,
		Source: changeset.Source{Type: "addon", Name: "dns-helper", Hook: "web.site.create.plan"}})
	cs.Effects = append(cs.Effects,
		system.Effect{Type: system.EffectService, Action: "reload", Target: "knot.service", Contributor: "addon:dns-helper"},
		system.Effect{Type: system.EffectFile, Action: "patch", Target: "/etc/racksail/generated/caddy.json", Contributor: "addon:cdn"})
	cs.Contributions = []changeset.Contribution{{
		Source: changeset.Source{Type: "addon", Name: "dns-helper", Hook: "web.site.create.plan"}, Summary: "addon:dns-helper changed the plan",
		Changes: []int{1}, Effects: []int{0},
	}}
	runner.Applied(ctx, "web.site.create.applied", cs, []int{0})
	runner.Applied(ctx, "dns.zone.create.applied", cs, []int{1})
	records, _, err := audit.QueryAudit(ctx, events.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %+v", records)
	}
	byActor := map[string]events.AuditRecord{}
	for _, rec := range records {
		byActor[rec.Actor.Name] = rec
	}
	helper := byActor["dns-helper"]
	if helper.Actor.Type != auth.ActorAddon || helper.Actor.User != cs.Actor.ID || helper.Subject != zone || helper.ChangeSet != cs.ID || helper.Action != "web.site.create.plan" {
		t.Errorf("the add-on's contribution = %+v", helper)
	}
	// The patch's record names the add-on the way people know it.
	if cdn := byActor["cdn"]; cdn.Action != "core.hook.contribute" || !strings.Contains(string(cdn.Details), "caddy.json") || !strings.Contains(string(cdn.Details), `"label":"CDN 2.0"`) {
		t.Errorf("the configuration patch = %+v %s", cdn, cdn.Details)
	}
}

func TestDescribe(t *testing.T) {
	r := newRegistry()
	var checks atomic.Int32
	caddyConfig(t, r, &checks)
	if err := r.Register(Registration{Point: "web.site.*.validate", Kind: Validate, Owner: "rule:pol_1", Label: "No .invalid domains",
		OnValidate: func(context.Context, *Context) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	points := r.Describe("web.site.create")
	if len(points) != 3 {
		t.Fatalf("points = %+v", points)
	}
	for _, p := range points {
		if p.Kind != "web.site" || p.Operation != "create" {
			t.Errorf("point = %+v", p)
		}
		if p.Stage == "validate" && (len(p.Hooks) != 1 || p.Hooks[0].Label != "No .invalid domains" || p.Hooks[0].Point != "web.site.*.validate") {
			t.Errorf("hooks at %s = %+v", p.Point, p.Hooks)
		}
	}
	// Each point says what happens there.
	for _, c := range []struct{ op, stage, want string }{
		{"create", "validate", "Site: creating one is checked; validate hooks can refuse it."},
		{"delete", "plan", "Site: deleting one is planned; modify hooks can add to the change."},
		{"update", "applied", "Site: one was changed."},
		{"deploy", "applied", "Site: its deploy action was carried out."},
	} {
		if got := describeKindPoint("Site", c.op, c.stage); got != c.want {
			t.Errorf("%s %s = %q, want %q", c.op, c.stage, got, c.want)
		}
	}
	caddy := r.Describe("system.caddy")
	if len(caddy) != 1 || !caddy[0].Config || !caddy[0].Checked || len(caddy[0].Invariants) != 5 {
		t.Errorf("configuration point = %+v", caddy)
	}
	if hooks := r.Hooks(); len(hooks) != 1 || hooks[0].Owner != "rule:pol_1" {
		t.Errorf("hooks = %+v", hooks)
	}
}
