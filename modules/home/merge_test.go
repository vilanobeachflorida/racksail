package home

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// mergeStatus merges what a reconcile returned into a resource as stored,
// as the runner does, and decodes the result.
func mergeStatus[S, T any](t *testing.T, rec reconcile.Reconciler, kind *store.KindOf[S, T], stored *store.Object[S, T], applied T) (T, bool) {
	t.Helper()
	merger, ok := rec.(reconcile.StatusMerger)
	if !ok {
		t.Fatalf("the reconciler of %s doesn't merge its status", kind.Name())
	}
	res, err := kind.Encode(stored)
	if err != nil {
		t.Fatal(err)
	}
	raw, again, err := merger.MergeStatus(context.Background(), res, modulestest.JSON(t, applied))
	if err != nil {
		t.Fatal(err)
	}
	var got T
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got, again
}

// What the module's background work and waking a machine recorded while
// a reconcile of the same resource ran stays when the reconcile's status
// is stored, beside what the reconcile itself says, and the reconcilers
// keep their actions and limits.
func TestStatusKeepsWhatWasSeenMeanwhile(t *testing.T) {
	recs := map[string]reconcile.Reconciler{}
	for _, rec := range New().Reconcilers() {
		recs[rec.Kind()] = rec
	}
	for kind, want := range map[string]struct{ plans, applies bool }{
		UPS.Name(): {plans: true}, VPNPeer.Name(): {}, WakeDevice.Name(): {plans: true, applies: true}, Sensors.Name(): {},
	} {
		_, plans := recs[kind].(reconcile.ActionPlanner)
		_, applies := recs[kind].(reconcile.ActionApplier)
		if plans != want.plans || applies != want.applies {
			t.Errorf("the reconciler of %s plans actions %v and applies them %v", kind, plans, applies)
		}
	}
	for _, kind := range []string{UPS.Name(), VPNPeer.Name()} {
		if l, ok := recs[kind].(reconcile.Limiter); !ok || l.Concurrency() != 1 {
			t.Errorf("%s is no longer reconciled one at a time", kind)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	ready := store.Status{Phase: store.PhaseReady, ObservedGeneration: 2}

	ups := UPS.New(store.ServerScope(), UPSSpec{Name: "rack"})
	// The reconcile read the UPS before the power went out.
	charge := 87.0
	ups.Status.OnBattery, ups.Status.PowerLostAt, ups.Status.ShutdownAt = true, now, now.Add(5*time.Minute)
	ups.Status.Flags, ups.Status.Charge, ups.Status.LastEvent, ups.Status.LastEventAt = []string{"OB", "DISCHRG"}, &charge, "onbatt", now
	got, again := mergeStatus(t, recs[UPS.Name()], UPS, ups, UPSStatus{Status: ready, Flags: []string{"OL"}})
	if again || !got.OnBattery || !got.PowerLostAt.Equal(now) || !got.ShutdownAt.Equal(now.Add(5*time.Minute)) || got.LastEvent != "onbatt" ||
		got.Charge == nil || *got.Charge != 87 || len(got.Flags) != 2 {
		t.Errorf("what NUT said was lost: %+v, again %v", got, again)
	}
	if got.Phase != store.PhaseReady || got.ObservedGeneration != 2 {
		t.Errorf("what the reconcile said was lost: %+v", got.Status)
	}

	peer := VPNPeer.New(store.ServerScope(), VPNPeerSpec{Name: "Ann's phone"})
	peer.Status.Connected, peer.Status.Endpoint, peer.Status.LastHandshake, peer.Status.CheckedAt = true, "198.51.100.20:51000", now, now
	peer.Status.ReceivedBytes, peer.Status.SentBytes = 4096, 8192
	pgot, again := mergeStatus(t, recs[VPNPeer.Name()], VPNPeer, peer, VPNPeerStatus{Status: ready, Address: "10.8.0.2"})
	if again || !pgot.Connected || pgot.Endpoint != "198.51.100.20:51000" || !pgot.LastHandshake.Equal(now) || pgot.SentBytes != 8192 || pgot.ReceivedBytes != 4096 {
		t.Errorf("what WireGuard said was lost: %+v, again %v", pgot, again)
	}
	if pgot.Address != "10.8.0.2" || pgot.Phase != store.PhaseReady {
		t.Errorf("what the reconcile said was lost: %+v", pgot)
	}

	sensors := Sensors.New(store.ServerScope(), SensorsSpec{})
	sensors.Status.Sensors, sensors.Status.CheckedAt = 6, now
	sensors.Status.Alerting = []SensorState{{Chip: "coretemp-isa-0000", Label: "Package id 0", Value: 48, Limit: 40, Since: now}}
	sgot, again := mergeStatus(t, recs[Sensors.Name()], Sensors, sensors, SensorsStatus{Status: ready, Installed: true})
	if again || len(sgot.Alerting) != 1 || !sgot.Alerting[0].Since.Equal(now) || sgot.Sensors != 6 || !sgot.CheckedAt.Equal(now) {
		t.Errorf("what the sensors said was lost: %+v, again %v", sgot, again)
	}
	if !sgot.Installed || sgot.Phase != store.PhaseReady {
		t.Errorf("what the reconcile said was lost: %+v", sgot)
	}

	pc := WakeDevice.New(store.ServerScope(), WakeDeviceSpec{Name: "Desktop"})
	pc.Status.LastWokenAt, pc.Status.Sent = now, 6
	wgot, again := mergeStatus(t, recs[WakeDevice.Name()], WakeDevice, pc, WakeDeviceStatus{Status: ready, Sent: 3})
	if again || !wgot.LastWokenAt.Equal(now) || wgot.Sent != 6 || wgot.Phase != store.PhaseReady {
		t.Errorf("the wake-ups were lost: %+v, again %v", wgot, again)
	}
}

// A name keeps the address its last check found when a reconcile that
// published another is stored, and is reconciled again to publish it.
func TestNameKeepsTheAddressChecked(t *testing.T) {
	var rec reconcile.Reconciler
	for _, r := range New().Reconcilers() {
		if r.Kind() == DynamicDNS.Name() {
			rec = r
		}
	}
	_, plans := rec.(reconcile.ActionPlanner)
	_, applies := rec.(reconcile.ActionApplier)
	if !plans || !applies {
		t.Fatal("names can no longer be checked")
	}
	now := time.Now().UTC().Truncate(time.Second)
	name := DynamicDNS.New(store.ServerScope(), DynamicDNSSpec{Name: "vpn.example.net", Provider: "cloudflare-dns"})
	name.Status.IPv4, name.Status.CheckedAt, name.Status.ChangedAt = "198.51.100.20", now, now
	applied := DynamicDNSStatus{Status: store.Status{Phase: store.PhaseReady, ObservedGeneration: 1}, IPv4: "203.0.113.10", Zone: "example.net", CheckedAt: now.Add(-time.Minute)}
	got, again := mergeStatus(t, rec, DynamicDNS, name, applied)
	if !again || got.IPv4 != "198.51.100.20" || !got.CheckedAt.Equal(now) || !got.ChangedAt.Equal(now) {
		t.Errorf("a name checked meanwhile: %+v, again %v", got, again)
	}
	if got.Zone != "example.net" || got.Phase != store.PhaseReady {
		t.Errorf("what the reconcile said was lost: %+v", got)
	}
	// Published at the address the last check found, it needs nothing more.
	applied.IPv4 = "198.51.100.20"
	if got, again := mergeStatus(t, rec, DynamicDNS, name, applied); again || got.IPv4 != "198.51.100.20" {
		t.Errorf("a name published where it was checked: %+v, again %v", got, again)
	}
}
