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
		case Server.Name(), Move.Name(), Standby.Name():
			if !merges || !acts {
				t.Errorf("%s merges %v, has actions %v", rec.Kind(), merges, acts)
			}
		case PanelStandby.Name():
			if !merges {
				t.Errorf("%s doesn't merge its status", rec.Kind())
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
		modulestest.JSON(t, PanelStandbyStatus{Status: ready, Version: LitestreamVersion, Shipped: &early, Bytes: 4}))
	var ps PanelStandbyStatus
	if err == nil {
		err = json.Unmarshal(raw, &ps)
	}
	if err != nil || !again || ps.PromotedServer != "srv_web2" || !ps.Shipped.Equal(late) || ps.Bytes != 9 ||
		ps.Version != LitestreamVersion || ps.Status.ObservedGeneration != 3 {
		t.Errorf("merged standby panel = %+v, again %v, %v", ps, again, err)
	}
	raw, again, err = panel.MergeStatus(ctx, resource(PanelStandby.Name(), PanelStandbyStatus{Shipped: &late}),
		modulestest.JSON(t, PanelStandbyStatus{Status: ready, Version: LitestreamVersion, Shipped: &late}))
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
