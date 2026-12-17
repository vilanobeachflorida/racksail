package cluster

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What a reconcile stores keeps what jobs and the module's loops wrote
// while it ran, and takes from the reconcile only what it owns; it is
// reconciled again when it worked from what changed since.
func TestMergeStatus(t *testing.T) {
	ctx := t.Context()
	m := testModule()
	for _, rec := range m.Reconcilers() {
		_, merges := rec.(reconcile.StatusMerger)
		_, acts := rec.(reconcile.ActionPlanner)
		switch rec.Kind() {
		case Server.Name(), Move.Name(), Standby.Name(), PanelStandby.Name():
			if !merges || !acts {
				t.Errorf("%s merges %v, has actions %v", rec.Kind(), merges, acts)
			}
		}
	}
	resource := func(kind string, status any) *store.Resource {
		return &store.Resource{Meta: store.Meta{ID: "res_1", Kind: kind}, Spec: []byte(`{}`), Status: modulestest.JSON(t, status)}
	}
	early, late := time.Now().UTC().Add(-time.Minute), time.Now().UTC()
	ready := store.Status{Phase: store.PhaseReady, ObservedGeneration: 3}

	// The panel started after promote while a reconcile ran: the standby
	// panel still names the promoted server, and the newer shipment stays.
	panel := &panelStandbyReconciler{m: m}
	raw, again, err := panel.MergeStatus(ctx, resource(PanelStandby.Name(), PanelStandbyStatus{PromotedServer: "srv_web2", Shipped: &late, Bytes: 9}),
		modulestest.JSON(t, PanelStandbyStatus{Status: ready, Version: litestreamRelease.Version, Shipped: &early, Bytes: 4}))
	var ps PanelStandbyStatus
	if err == nil {
		err = json.Unmarshal(raw, &ps)
	}
	if err != nil || !again || ps.PromotedServer != "srv_web2" || !ps.Shipped.Equal(late) || ps.Bytes != 9 ||
		ps.Version != litestreamRelease.Version || ps.Status.ObservedGeneration != 3 {
		t.Errorf("merged standby panel = %+v, again %v, %v", ps, again, err)
	}
	raw, again, err = panel.MergeStatus(ctx, resource(PanelStandby.Name(), PanelStandbyStatus{Shipped: &late}),
		modulestest.JSON(t, PanelStandbyStatus{Status: ready, Version: litestreamRelease.Version, Shipped: &late}))
	if err != nil || again {
		t.Errorf("a standby panel nobody else wrote is reconciled again: %s, %v", raw, err)
	}

	// A copy job got further while a move was reconciled; a new move takes
	// where it starts from the reconcile.
	mv := &moveReconciler{m: m}
	raw, again, err = mv.MergeStatus(ctx, resource(Move.Name(), MoveStatus{From: "srv_a", Stage: StageReady, Bytes: 100}),
		modulestest.JSON(t, MoveStatus{Status: ready, From: "srv_a", Stage: StageCopying}))
	var ms MoveStatus
	if err == nil {
		err = json.Unmarshal(raw, &ms)
	}
	if err != nil || !again || ms.Stage != StageReady || ms.Bytes != 100 || ms.Status.ObservedGeneration != 3 {
		t.Errorf("merged move = %+v, again %v, %v", ms, again, err)
	}
	raw, again, err = mv.MergeStatus(ctx, resource(Move.Name(), MoveStatus{}),
		modulestest.JSON(t, MoveStatus{Status: ready, From: "srv_a", Stage: StageCopying}))
	ms = MoveStatus{}
	if err == nil {
		err = json.Unmarshal(raw, &ms)
	}
	if err != nil || again || ms.Stage != StageCopying || ms.From != "srv_a" {
		t.Errorf("merged new move = %+v, again %v, %v", ms, again, err)
	}

	// The watch saw the primary go down while the pair was reconciled.
	pair := &standbyReconciler{m: m}
	raw, again, err = pair.MergeStatus(ctx, resource(Standby.Name(), StandbyStatus{State: StateStandingBy, Down: &late, LastCopy: &early}),
		modulestest.JSON(t, StandbyStatus{Status: ready, State: StateStandingBy, LastCopy: &early}))
	var ss StandbyStatus
	if err == nil {
		err = json.Unmarshal(raw, &ss)
	}
	if err != nil || !again || ss.Down == nil || !ss.Down.Equal(late) || ss.Status.Phase != store.PhaseReady {
		t.Errorf("merged pair = %+v, again %v, %v", ss, again, err)
	}
	raw, again, err = pair.MergeStatus(ctx, resource(Standby.Name(), StandbyStatus{}),
		modulestest.JSON(t, StandbyStatus{Status: ready, State: StateStandingBy, NextCopy: &late}))
	ss = StandbyStatus{}
	if err == nil {
		err = json.Unmarshal(raw, &ss)
	}
	if err != nil || again || ss.State != StateStandingBy || ss.NextCopy == nil {
		t.Errorf("merged new pair = %+v, again %v, %v", ss, again, err)
	}

	// The phase follows what the others wrote, not the status the reconcile
	// worked out its phase from: a pair whose server went shows degraded,
	// and a standby panel the panel started on after promote too.
	removed := "The server srv_gone was removed from the cluster, so the pair neither copies nor fails over any more. Remove the pair."
	raw, again, err = pair.MergeStatus(ctx, resource(Standby.Name(), StandbyStatus{State: StateStandingBy, LastCopy: &early, Error: removed}),
		modulestest.JSON(t, StandbyStatus{Status: ready, State: StateStandingBy, LastCopy: &early}))
	ss = StandbyStatus{}
	if err == nil {
		err = json.Unmarshal(raw, &ss)
	}
	if err != nil || !again || ss.Status.Phase != store.PhaseDegraded || ss.Status.Message != removed || ss.Status.ObservedGeneration != 3 {
		t.Errorf("a pair whose server went while it was reconciled = %+v, again %v, %v", ss, again, err)
	}
	promoted := &store.Resource{Meta: store.Meta{ID: "res_1", Kind: PanelStandby.Name()}, Spec: modulestest.JSON(t, PanelStandbySpec{Server: "srv_web2"}),
		Status: modulestest.JSON(t, PanelStandbyStatus{PromotedServer: "srv_web2", Error: "The server this standby panel names became the panel."})}
	raw, again, err = panel.MergeStatus(ctx, promoted, modulestest.JSON(t, PanelStandbyStatus{
		Status: store.Status{Phase: store.PhasePending, Message: "Waiting for the replica to reach the standby."}, Version: litestreamRelease.Version,
	}))
	ps = PanelStandbyStatus{}
	if err == nil {
		err = json.Unmarshal(raw, &ps)
	}
	if err != nil || !again || ps.Status.Phase != store.PhaseDegraded || ps.Status.Message != ps.Error || ps.PromotedServer != "srv_web2" {
		t.Errorf("a standby panel promoted while it was reconciled = %+v, again %v, %v", ps, again, err)
	}
	// A reconcile whose steps failed still says so.
	raw, _, err = pair.MergeStatus(ctx, resource(Standby.Name(), StandbyStatus{State: StateStandingBy, Down: &late}),
		modulestest.JSON(t, StandbyStatus{Status: store.Status{Phase: store.PhaseFailed, Message: "The agent refused."}, State: StateStandingBy}))
	ss = StandbyStatus{}
	if err == nil {
		err = json.Unmarshal(raw, &ss)
	}
	if err != nil || ss.Status.Phase != store.PhaseFailed {
		t.Errorf("a pair whose reconcile failed = %+v, %v", ss, err)
	}

	// The server joined while it was reconciled as one waiting to join.
	srv := &serverReconciler{m: m}
	raw, again, err = srv.MergeStatus(ctx, resource(Server.Name(), ServerStatus{JoinedAt: &late, Hostname: "web2.example.net"}),
		modulestest.JSON(t, ServerStatus{Status: store.Status{Phase: store.PhasePending}, TokenExpires: &late, Accounts: 2}))
	var vs ServerStatus
	if err == nil {
		err = json.Unmarshal(raw, &vs)
	}
	if err != nil || !again || vs.JoinedAt == nil || vs.Hostname != "web2.example.net" || vs.TokenExpires != nil || vs.Accounts != 2 {
		t.Errorf("merged server = %+v, again %v, %v", vs, again, err)
	}
	// One that joined without a host name gets the one it reports.
	raw, again, err = srv.MergeStatus(ctx, resource(Server.Name(), ServerStatus{JoinedAt: &early}),
		modulestest.JSON(t, ServerStatus{Status: ready, JoinedAt: &early, Hostname: "web2", Online: true}))
	vs = ServerStatus{}
	if err == nil {
		err = json.Unmarshal(raw, &vs)
	}
	if err != nil || again || vs.Hostname != "web2" || !vs.Online {
		t.Errorf("merged joined server = %+v, again %v, %v", vs, again, err)
	}
}
