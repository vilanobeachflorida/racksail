package cluster

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A join token works only before it expires, and only one the cluster
// made does.
func TestRedeemRefusesExpiredTokens(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	token, kept, _, err := newToken(time.Hour, time.Now().Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	id := store.NewID(Server.Info().Prefix)
	applyGranted(t, e, changeset.Request{Title: "Add web9", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Server.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ServerSpec{Name: "web9"}), Secrets: map[string]string{"joinToken": kept},
	}}})
	if _, err := m.redeem(ctx, token, "web9.example.net"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("redeeming an expired token = %v", err)
	}
	if _, err := m.redeem(ctx, strings.Repeat("0", 64), "web9.example.net"); err == nil {
		t.Error("a token the cluster didn't make was redeemed")
	}
	s, err := Server.Get(ctx, e.Store, id)
	if err != nil || s.Status.JoinedAt != nil {
		t.Errorf("web9 = %+v, %v; want it still waiting to join", s.Status, err)
	}
}

// The health report says nothing while the cluster has no servers, and
// names each joined server whose agent isn't connected.
func TestHealthChecks(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	checks := map[string]func() error{}
	for _, c := range m.HealthChecks() {
		check := c.Check
		checks[c.Name] = func() error { return check(ctx, e.Services) }
	}
	for name, check := range checks {
		if err := check(); err != nil {
			t.Errorf("%s with no servers = %v", name, err)
		}
	}
	storeServer(t, e, ServerSpec{Name: "web2", Address: "10.0.0.12"}, true)
	storeServer(t, e, ServerSpec{Name: "web3", Address: "10.0.0.13"}, false)
	err := checks["servers"]()
	if !ErrServerOffline.Is(err) || !strings.Contains(err.Error(), "web2") || strings.Contains(err.Error(), "web3") {
		t.Errorf("servers with web2 disconnected = %v", err)
	}
}

// The health report says when a standby stops keeping up: the standby
// panel's replica not arriving for ten minutes, Litestream not running on
// the panel's server, and a pair that hasn't copied for three of its
// intervals, unless it is paused or its standby serves already. It also
// says when a pair's standby serves while its primary answers, and why
// what the primary ran for the accounts couldn't be frozen there.
// Monitoring gets how long ago each last arrived.
func TestStandbysBehind(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	check := func() error {
		for _, c := range m.HealthChecks() {
			if c.Name == "standby" {
				return c.Check(ctx, e.Services)
			}
		}
		t.Fatal("there is no standby check")
		return nil
	}
	if err := check(); err != nil {
		t.Errorf("with no standbys = %v", err)
	}
	web2 := storeServer(t, e, ServerSpec{Name: "web2", Address: "10.0.0.12"}, true)
	now := time.Now().UTC()
	put := func(kind, prefix string, spec, status any) store.ID {
		t.Helper()
		id := store.NewID(prefix)
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
			return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: kind, Scope: store.ServerScope()},
				Spec: modulestest.JSON(t, spec), Status: modulestest.JSON(t, status)})
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	recent, stale, old := now.Add(-5*time.Minute), now.Add(-30*time.Minute), now.Add(-2*time.Hour)
	panelStandby := put(PanelStandby.Name(), PanelStandby.Info().Prefix, PanelStandbySpec{Server: web2}, PanelStandbyStatus{Shipped: &stale})
	put(Standby.Name(), Standby.Info().Prefix, StandbySpec{Name: "behind", Standby: web2}, StandbyStatus{State: StateStandingBy, LastCopy: &old})
	put(Standby.Name(), Standby.Info().Prefix, StandbySpec{Name: "daily", Standby: web2, Every: 1440}, StandbyStatus{State: StateStandingBy, LastCopy: &old})
	put(Standby.Name(), Standby.Info().Prefix, StandbySpec{Name: "paused", Standby: web2, Paused: true}, StandbyStatus{State: StateStandingBy, LastCopy: &old})
	// Freezing what the primaries ran for the accounts failed.
	const stuck = "the slice is stuck"
	put(Standby.Name(), Standby.Info().Prefix, StandbySpec{Name: "serving", Standby: web2}, StandbyStatus{State: StateFailedOver, LastCopy: &old, Unfrozen: stuck})
	put(Standby.Name(), Standby.Info().Prefix, StandbySpec{Name: "silent", Primary: web2, Standby: "srv_other"}, StandbyStatus{State: StateFailedOver, LastCopy: &old, Unfrozen: stuck})
	// One fails back, which thaws what the panel's server ran for its
	// accounts.
	put(Standby.Name(), Standby.Info().Prefix, StandbySpec{Name: "back", Standby: web2}, StandbyStatus{State: StateFailingBack, Error: "web2 didn't answer", LastCopy: &old, Unfrozen: stuck})
	put(Standby.Name(), Standby.Info().Prefix, StandbySpec{Name: "fresh", Standby: web2}, StandbyStatus{State: StateStandingBy, LastCopy: &recent})
	put(Standby.Name(), Standby.Info().Prefix, StandbySpec{Name: "held", Primary: web2, Standby: "srv_other", Failover: FailoverSpec{Automatic: true}},
		StandbyStatus{State: StateStandingBy, LastCopy: &recent, Down: &recent, Reached: &recent})

	err := check()
	if !ErrPanelStandbyBehind.Is(err) || !strings.Contains(err.Error(), "web2 for 30 minutes") {
		t.Errorf("a replica half an hour old = %v", err)
	}
	if !ErrStandbyBehind.Is(err) || !strings.Contains(err.Error(), "behind hasn't copied for 120 minutes") {
		t.Errorf("a pair two hours behind = %v", err)
	}
	for _, name := range []string{"daily", "paused", "serving", "silent", "fresh"} {
		if strings.Contains(err.Error(), "pair "+name+" ") {
			t.Errorf("the pair %s counts as behind: %v", name, err)
		}
	}
	if !ErrStandbyPrimaryUp.Is(err) || !strings.Contains(err.Error(), "pair serving, the panel's server, answers") {
		t.Errorf("a pair whose standby serves while the panel's server answers = %v", err)
	}
	if strings.Contains(err.Error(), "pair silent,") {
		t.Errorf("a pair whose primary doesn't answer counts as answering: %v", err)
	}
	if !ErrStandbyNotFrozen.Is(err) || !strings.Contains(err.Error(), "the panel's server, the primary of the standby pair serving, may still run") ||
		strings.Count(err.Error(), "freezing it there failed: "+stuck) != 1 {
		t.Errorf("a pair whose primary answers but couldn't be frozen = %v", err)
	}
	if !ErrStandbyHeld.Is(err) || !strings.Contains(err.Error(), "doesn't reach web2, the primary of the standby pair held,") ||
		strings.Count(err.Error(), "the standby reaches its sites") != 1 {
		t.Errorf("a pair whose standby reaches the websites of the primary the panel lost = %v", err)
	}
	if ErrLitestreamDown.Is(err) {
		t.Errorf("Litestream counts as down while it isn't asked to run: %v", err)
	}

	samples, err := monitoringTargets{m: m}.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ages := map[string]float64{}
	for _, s := range samples {
		ages[s.Name+" "+s.Labels["pair"]+s.Labels["server"]] = s.Value
	}
	for key, want := range map[string]float64{
		"racksail_cluster_panel_standby_replica_age_seconds web2": 1800,
		"racksail_cluster_standby_copy_age_seconds behind":        7200,
		"racksail_cluster_standby_copy_age_seconds fresh":         300,
	} {
		if got, ok := ages[key]; !ok || math.Abs(got-want) > 60 {
			t.Errorf("%s = %v, want about %v", key, got, want)
		}
	}

	// Once the standby panel was set up, Litestream's service on the panel's
	// server that stopped counts when it hasn't run for a minute, and no
	// more once it runs again.
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.UpdateStatus(ctx, panelStandby, modulestest.JSON(t, PanelStandbyStatus{Shipped: &stale, Version: litestreamRelease.Version}))
	}); err != nil {
		t.Fatal(err)
	}
	if err := check(); ErrLitestreamDown.Is(err) {
		t.Errorf("Litestream counts as down before its service could be installed: %v", err)
	}
	backend := e.Machine.Backend()
	mkdirs(t, backend.Files, LitestreamDir(), system.Owner{})
	write(t, backend.Files, LitestreamBinary(), "litestream", 0o755, system.Owner{})
	if _, err := EnsureLitestream.Call(ctx, e.Services.Agent, LitestreamInput{Version: litestreamRelease.Version, SyncSeconds: 1}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := check(); ErrLitestreamDown.Is(err) {
		t.Errorf("Litestream counts as down while it runs: %v", err)
	}
	e.Machine.CrashUnit(LitestreamUnit)
	if err := check(); ErrLitestreamDown.Is(err) {
		t.Errorf("Litestream counts as down at once: %v", err)
	}
	m.litestreamMu.Lock()
	m.litestreamDown = now.Add(-3 * time.Minute)
	m.litestreamMu.Unlock()
	if err := check(); !ErrLitestreamDown.Is(err) || !strings.Contains(err.Error(), "for 3 minutes") || !strings.Contains(err.Error(), "its service is failed") {
		t.Errorf("Litestream down for three minutes = %v", err)
	}
	if _, err := agent.StartUnit.Call(ctx, e.Services.Agent, agent.UnitInput{Name: LitestreamUnit}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := check(); ErrLitestreamDown.Is(err) {
		t.Errorf("Litestream counts as down once it runs again: %v", err)
	}
}
