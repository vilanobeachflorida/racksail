package cluster

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// An upgrade's preview lists what it does on the server: the download,
// the snapshots, the binary it replaces and the agent's restart. A server
// that hasn't joined has nothing to upgrade, and a panel on a development
// build has no release to install.
func TestUpgradePlan(t *testing.T) {
	r := &serverReconciler{m: New()}
	plan := func(action string, st ServerStatus) (reconcile.ActionPlan, error) {
		spec, err := json.Marshal(ServerSpec{Name: "web2"})
		if err != nil {
			t.Fatal(err)
		}
		status, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		res := &store.Resource{Meta: store.Meta{ID: "srv_01k70000000000000000000001", Kind: Server.Name(), Scope: store.ServerScope()}, Spec: spec, Status: status}
		return r.PlanAction(t.Context(), reconcile.ActionRequest{Request: reconcile.Request{Resource: res}, Action: action})
	}
	now := time.Now()
	if p, err := plan("refresh", ServerStatus{JoinedAt: &now}); err != nil || len(p.Plan.Effects) != 0 {
		t.Errorf("checking now = %+v, %v; want nothing to preview", p, err)
	}
	if _, err := updates.ParseVersion(updates.Build().Version); err != nil {
		if _, err := plan("upgrade", ServerStatus{JoinedAt: &now}); !ErrUpgrade.Is(err) {
			t.Errorf("upgrading from a development build = %v", err)
		}
	} else if _, err := plan("upgrade", ServerStatus{}); !ErrServerOffline.Is(err) {
		t.Errorf("upgrading a server that hasn't joined = %v", err)
	}

	effects := upgradeEffects("srv_01k70000000000000000000001", "1.5.0")
	want := []struct {
		typ    system.EffectType
		action string
		target string
	}{
		{system.EffectDownload, "download", "racksail"},
		{system.EffectStorage, "snapshot", updates.SnapshotLabel(updates.LabelServer, "1.5.0")},
		{system.EffectFile, "replace", updates.Binaries[0]},
		{system.EffectService, "restart", system.AgentUnit},
	}
	if len(effects) != len(want) {
		t.Fatalf("effects = %+v", effects)
	}
	for i, w := range want {
		e := effects[i]
		if e.Type != w.typ || e.Action != w.action || e.Target != w.target || e.Server != "srv_01k70000000000000000000001" {
			t.Errorf("effect %d = %+v, want %s %s %s on the server", i, e, w.typ, w.action, w.target)
		}
	}
}
