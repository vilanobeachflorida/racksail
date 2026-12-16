package shares

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestRenderAnnouncements(t *testing.T) {
	golden(t, "bonjour/server.service", renderBonjour(nil))
	golden(t, "bonjour/time-machine.service", renderBonjour([]string{"Backups", "Laptops"}))
	unit, err := wsddUnitFile("HOME")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "racksail-wsdd.service", unit)
	if def, err := wsddUnitFile(""); err != nil || !strings.Contains(string(def), "--workgroup WORKGROUP") {
		t.Errorf("without a workgroup wsdd announces %s, %v", def, err)
	}
}

// Macs are told of the Time Machine shares they may back up to; hidden
// ones stay out of the announcement as they do of the browse list.
func TestBonjourShares(t *testing.T) {
	w := homeWorld()
	if got := w.bonjourShares(); len(got) != 0 {
		t.Errorf("a hidden Time Machine share is announced: %v", got)
	}
	w.Shares[1].Spec.Hidden = false
	w.Shares = append(w.Shares, shareView{ID: "share_01k7000000000000000000000007", Path: tankShares + "share_laptops/data", Spec: ShareSpec{
		Name: "Laptops", Protocols: Protocols{SMB: true}, TimeMachine: TimeMachine{Enabled: true},
	}})
	if got := w.bonjourShares(); !slices.Equal(got, []string{"Laptops", "TimeMachine"}) {
		t.Errorf("the Time Machine shares announced = %v", got)
	}
	for _, bad := range []BonjourInput{
		{TimeMachine: []string{"Back ups"}},
		{TimeMachine: []string{"Laptops", "laptops"}},
		{TimeMachine: []string{"x</txt-record>"}},
	} {
		if bad.Validate() == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}

// Avahi gets the module's service and reads it again once it changes;
// wsdd's unit names the workgroup, and wsdd starts again when it changes.
func TestAnnouncingOps(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	install(t, c, "avahi-daemon")
	install(t, c, pythonPackage)
	in := BonjourInput{TimeMachine: []string{"Backups"}}
	for i, want := range []bool{true, false} {
		res, err := ApplyBonjour.Call(ctx, c, in, agent.CallOptions{})
		if err != nil || res.Changed != want {
			t.Fatalf("announcing %d = %+v, %v", i, res, err)
		}
	}
	got, err := m.Backend().Files.ReadFile(ctx, avahiServiceFile, 0)
	if err != nil || !strings.Contains(string(got), "dk0=adVN=Backups,adVF=0x82") {
		t.Fatalf("Avahi's service = %s, %v", got, err)
	}
	for i, want := range []bool{true, false} {
		res, err := RemoveBonjour.Call(ctx, c, agent.Empty{}, agent.CallOptions{})
		if err != nil || res.Changed != want {
			t.Fatalf("removing %d = %+v, %v", i, res, err)
		}
	}

	steps := []agent.Step{
		agent.EnsureUser.Step(agent.EnsureUserInput{Name: wsddUser, System: true, Locked: true, Home: "/nonexistent"}),
		ApplyWSDD.Step(WSDDInput{Workgroup: "HOME"}),
		agent.StartUnit.Step(agent.UnitInput{Name: wsddUnit}),
	}
	if _, err := agent.Execute(ctx, c, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if again, err := ApplyWSDD.Call(ctx, c, WSDDInput{Workgroup: "HOME"}, agent.CallOptions{}); err != nil || again.Changed {
		t.Errorf("the same workgroup again = %+v, %v", again, err)
	}
	res, err := ApplyWSDD.Call(ctx, c, WSDDInput{Workgroup: "OFFICE"}, agent.CallOptions{})
	if err != nil || !slices.ContainsFunc(res.Effects, func(e system.Effect) bool { return e.Action == "restart" && e.Target == wsddUnit }) {
		t.Errorf("a new workgroup = %+v, %v; wsdd starts again with it", res, err)
	}
	unit, err := m.Backend().Units.ReadUnit(ctx, wsddUnit)
	if err != nil || !strings.Contains(string(unit), "--workgroup OFFICE") {
		t.Errorf("wsdd's unit = %s, %v", unit, err)
	}
	if (WSDDInput{Workgroup: "-x --chroot /"}).Validate() == nil {
		t.Error("a workgroup that is an option was accepted")
	}
}

// wsdd is its pinned release, checked against the pinned SHA-256, and takes
// the place of the release before.
func TestInstallWSDD(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	files := m.Backend().Files
	older := modules.RuntimeDir(upstreamWSDD, "0.8")
	if err := files.Mkdir(ctx, modules.RuntimeDir(upstreamWSDD, ""), 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.Mkdir(ctx, older, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	res, err := InstallWSDD.Call(ctx, c, agent.Empty{}, agent.CallOptions{Check: true})
	if err != nil || len(res.Effects) != 3 || res.Effects[0].Source != wsddRelease.URL || res.Effects[0].DownloadBytes != wsddRelease.Size {
		t.Errorf("the preview = %+v, %v", res, err)
	}
	if fileThere(ctx, m, wsddScript()) || !fileThere(ctx, m, older) {
		t.Fatal("the preview installed the release, or removed the one before")
	}
	for i, want := range []bool{true, false} {
		if res, err := InstallWSDD.Call(ctx, c, agent.Empty{}, agent.CallOptions{}); err != nil || res.Changed != want {
			t.Fatalf("installing %d = %+v, %v", i, res, err)
		}
	}
	marker, err := files.ReadFile(ctx, path.Dir(wsddScript())+"/.racksail-archive", 0)
	if err != nil || !strings.Contains(string(marker), "sha256="+wsddRelease.SHA256) {
		t.Errorf("the release was checked as %s, %v", marker, err)
	}
	if !fileThere(ctx, m, wsddScript()) || fileThere(ctx, m, older) {
		t.Error("the release isn't there, or the one before still is")
	}
	// Nothing but the operation puts a program where wsdd runs from.
	if agent.CheckWrite(wsddScript()) == nil {
		t.Error("the panel could write what runs as wsdd")
	}
	// The manifest tells people the release that is installed, and the
	// checksum it is held to.
	for _, u := range New().Manifest().Upstream {
		if u.ID == upstreamWSDD && (!strings.HasSuffix(u.Source.URL, "/v"+wsddRelease.Version) ||
			!strings.Contains(u.Source.Verification, "release "+wsddRelease.Version+"'s") ||
			!strings.Contains(u.Source.Verification, "("+wsddRelease.SHA256[:8]+"…)")) {
			t.Errorf("the manifest's wsdd is %+v, not release %s with checksum %s", u.Source, wsddRelease.Version, wsddRelease.SHA256)
		}
	}
}

// setSettings changes the module's settings, as its settings page does.
func (te *testEnv) setSettings(t *testing.T, set map[string]any) {
	t.Helper()
	ctx := context.Background()
	id := mustResource(t, te)
	mod, err := modules.Kind.Get(ctx, te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := mod.Spec
	spec.Settings = set
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	te.apply(t, "The shares' settings", changeset.Change{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: raw})
}

// A wsdd someone installed as a package, from another release of Debian,
// holds the ports the module's own needs, so it is stopped for good.
func TestDebianWSDDStaysStopped(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	units := te.Machine.Backend().Units
	if err := units.WriteUnit(ctx, debianWSDDUnit, []byte("[Service]\nExecStart=/usr/bin/wsdd --shortlog\n\n[Install]\nWantedBy=multi-user.target\n")); err != nil {
		t.Fatal(err)
	}
	for _, do := range []func() error{
		func() error { return units.DaemonReload(ctx) },
		func() error { return units.Enable(ctx, debianWSDDUnit) },
		func() error { return units.Start(ctx, debianWSDDUnit) },
	} {
		if err := do(); err != nil {
			t.Fatal(err)
		}
	}
	docs, alice := store.NewID("share"), store.NewID("shuser")
	te.apply(t, "Documents",
		create(t, User.Name(), alice, store.ServerScope(), UserSpec{Name: "alice"}, map[string]string{"password": "correct horse"}),
		create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Documents", Protocols: Protocols{SMB: true},
			Access: []Grant{{User: alice, Access: AccessWrite}}}, nil))
	te.makeVolumes(t, docs)
	st, err := units.Status(ctx, debianWSDDUnit)
	if err != nil || st.Active() || st.UnitFileState == "enabled" {
		t.Errorf("Debian's wsdd is %s and %s, %v", st.ActiveState, st.UnitFileState, err)
	}
	if s := te.share(t, docs); s.Status.Phase != store.PhaseReady || !te.active(t, wsddUnit) {
		t.Errorf("the share is %s, and the module's wsdd runs: %v", s.Status.Phase, te.active(t, wsddUnit))
	}
}

// Both announcements are on unless the settings turn them off, which
// stops what announces the server and closes its ports.
func TestAnnouncingSettings(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	backups := store.NewID("share")
	alice := store.NewID("shuser")
	te.apply(t, "Backups",
		create(t, User.Name(), alice, store.ServerScope(), UserSpec{Name: "alice"}, map[string]string{"password": "correct horse"}),
		create(t, Share.Name(), backups, store.ServerScope(), ShareSpec{Name: "Backups", Protocols: Protocols{SMB: true},
			Access: []Grant{{User: alice, Access: AccessWrite}}, TimeMachine: TimeMachine{Enabled: true}}, nil))
	te.makeVolumes(t, backups)
	if service := te.read(t, avahiServiceFile); !strings.Contains(service, "<type>_adisk._tcp</type>") || !strings.Contains(service, "adVN=Backups") {
		t.Errorf("Macs aren't told of the Time Machine share:\n%s", service)
	}
	unit, err := te.Machine.Backend().Units.ReadUnit(ctx, wsddUnit)
	if err != nil || !strings.Contains(string(unit), "--workgroup WORKGROUP") {
		t.Errorf("wsdd's unit = %s, %v", unit, err)
	}

	reconcileShares := func() {
		t.Helper()
		if err := te.Runner.Reconcile(ctx, backups, nil); err != nil {
			t.Fatal(err)
		}
		te.Settle(t)
	}
	te.setSettings(t, map[string]any{"mdns": false, "workgroup": "HOME"})
	reconcileShares()
	if te.active(t, avahiUnit) || te.exists(avahiServiceFile) {
		t.Error("Avahi still announces the shares")
	}
	if got := te.openings(t); !slices.Equal(got, []uint16{445, wsdPort, wsdHTTPPort}) {
		t.Errorf("with Bonjour off the firewall opens %v", got)
	}
	if unit, _ := te.Machine.Backend().Units.ReadUnit(ctx, wsddUnit); !strings.Contains(string(unit), "--workgroup HOME") || !te.active(t, wsddUnit) {
		t.Errorf("wsdd doesn't announce the server in the new workgroup:\n%s", unit)
	}

	te.setSettings(t, map[string]any{"mdns": true, "wsDiscovery": false})
	reconcileShares()
	if !te.active(t, avahiUnit) || !te.exists(avahiServiceFile) {
		t.Error("Avahi doesn't announce the shares again")
	}
	if te.exists(system.UnitDir+"/"+wsddUnit) || te.active(t, wsddUnit) {
		t.Error("wsdd still announces the server")
	}
	if _, err := te.Machine.Backend().Users.LookupUser(ctx, wsddUser); err == nil {
		t.Error("wsdd's user is still there")
	}
	if got := te.openings(t); !slices.Equal(got, []uint16{445, mdnsPort}) {
		t.Errorf("with WS-Discovery off the firewall opens %v", got)
	}
}

// Racksail notes that it installs Avahi, and stops it once it announces
// nothing only then, and only while no other service is announced through
// it.
func TestAvahiOwnership(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	for i, want := range []bool{true, false} {
		if res, err := ClaimAvahi.Call(ctx, c, agent.Empty{}, agent.CallOptions{}); err != nil || res.Changed != want {
			t.Fatalf("claiming %d = %+v, %v", i, res, err)
		}
	}
	install(t, c, "avahi-daemon")
	if !fileThere(ctx, m, avahiClaim) || !fileThere(ctx, m, avahiServices) {
		t.Fatal("installing Avahi lost the note, or Avahi has no services' directory")
	}
	if _, err := ApplyBonjour.Call(ctx, c, BonjourInput{}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// Someone else announces through Avahi too.
	ssh := avahiServices + "/ssh.service"
	if err := m.Backend().Files.WriteFile(ctx, ssh, []byte("<service-group/>\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if res, err := ReleaseAvahi.Call(ctx, c, agent.Empty{}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("releasing Avahi that announces SSH = %+v, %v", res, err)
	}
	if err := m.Backend().Files.Remove(ctx, ssh); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, false} {
		if res, err := ReleaseAvahi.Call(ctx, c, agent.Empty{}, agent.CallOptions{}); err != nil || res.Changed != want {
			t.Fatalf("releasing %d = %+v, %v", i, res, err)
		}
	}
	if st, _ := m.Backend().Units.Status(ctx, avahiUnit); st.Active() || st.UnitFileState == "enabled" {
		t.Errorf("Avahi is %s and %s", st.ActiveState, st.UnitFileState)
	}

	// An Avahi that was there first is someone else's.
	other, oc := newSim(t)
	install(t, oc, "avahi-daemon")
	if res, err := ClaimAvahi.Call(ctx, oc, agent.Empty{}, agent.CallOptions{}); err != nil || res.Changed || fileThere(ctx, other, avahiClaim) {
		t.Errorf("claiming Avahi installed before = %+v, %v", res, err)
	}
	if res, err := ReleaseAvahi.Call(ctx, oc, agent.Empty{}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("releasing Avahi installed before = %+v, %v", res, err)
	}
}

// Turning the announcements to Macs off stops announcing the shares, and
// leaves running an Avahi the admin installed before the first share.
func TestAvahiTheAdminInstalled(t *testing.T) {
	te := newEnv(t)
	install(t, te.local(), "avahi-daemon")
	backups, alice := store.NewID("share"), store.NewID("shuser")
	te.apply(t, "Backups",
		create(t, User.Name(), alice, store.ServerScope(), UserSpec{Name: "alice"}, map[string]string{"password": "correct horse"}),
		create(t, Share.Name(), backups, store.ServerScope(), ShareSpec{Name: "Backups", Protocols: Protocols{SMB: true},
			Access: []Grant{{User: alice, Access: AccessWrite}}}, nil))
	te.makeVolumes(t, backups)
	if !te.exists(avahiServiceFile) || te.exists(avahiClaim) {
		t.Fatal("the shares aren't announced, or Racksail claims the admin's Avahi")
	}
	te.setSettings(t, map[string]any{"mdns": false})
	if err := te.Runner.Reconcile(context.Background(), backups, nil); err != nil {
		t.Fatal(err)
	}
	te.Settle(t)
	if te.exists(avahiServiceFile) || !te.active(t, avahiUnit) {
		t.Error("the shares are still announced, or the admin's Avahi was stopped")
	}
}

// printing stands in for another module that runs Avahi.
type printing struct{ modules.Base }

const printingManifest = `id: printing
name: Printing
description: Takes the place of a module that announces printers through Avahi in the shares module's tests.
version: 0.0.0
license: AGPL-3.0-or-later
category: operations
required: true
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}
services:
  - {unit: avahi-daemon.service, description: Announces the printers.}
upstream: []
`

// An Avahi another module runs keeps running when the shares stop being
// announced, though Racksail installed it for the shares.
func TestAvahiAnotherModuleRuns(t *testing.T) {
	te := newEnvWith(t, modulestest.Options{}, []modules.Module{&printing{Base: modules.NewBase([]byte(printingManifest))}})
	backups, alice := store.NewID("share"), store.NewID("shuser")
	te.apply(t, "Backups",
		create(t, User.Name(), alice, store.ServerScope(), UserSpec{Name: "alice"}, map[string]string{"password": "correct horse"}),
		create(t, Share.Name(), backups, store.ServerScope(), ShareSpec{Name: "Backups", Protocols: Protocols{SMB: true},
			Access: []Grant{{User: alice, Access: AccessWrite}}}, nil))
	te.makeVolumes(t, backups)
	if !te.exists(avahiClaim) {
		t.Fatal("Racksail installed Avahi without noting it")
	}
	te.setSettings(t, map[string]any{"mdns": false})
	preview, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{change(t, Share.Name(), backups, ShareSpec{Name: "Backups",
		Protocols: Protocols{SMB: true}, Description: "Macs", Access: []Grant{{User: alice, Access: AccessWrite}}}, nil)}})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range preview.Effects {
		if e.Type == system.EffectService && e.Target == avahiUnit && e.Action == "stop" {
			t.Errorf("the preview stops Avahi, which another module runs: %+v", e)
		}
	}
	if err := te.Runner.Reconcile(context.Background(), backups, nil); err != nil {
		t.Fatal(err)
	}
	te.Settle(t)
	if te.exists(avahiServiceFile) || !te.active(t, avahiUnit) {
		t.Error("the shares are still announced, or Avahi was stopped though another module runs it")
	}
}
