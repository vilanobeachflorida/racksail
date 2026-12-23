package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// pageKind is a kind of an account's with files of its own, the way a
// site has, for the flows that copy what accounts hold.
var pageKind = store.Define[pageSpec, store.Status](store.KindInfo{
	Name: "notes.page", Prefix: "npage", Scope: store.ScopeAccount,
	Title: "Page", Plural: "pages", Description: "A page of notes, for the cluster's tests.",
})

type pageSpec struct {
	Name string `json:"name"`
}

// floatingKind stands in for the network module's addresses, which the
// cluster moves through network.addresses and places where they are routed.
var floatingKind = store.Define[pageSpec, store.Status](store.KindInfo{
	Name: "notes.floating", Prefix: "nfloat", Scope: store.ScopeServer,
	Title: "Floating address", Plural: "floating-addresses", Description: "A failover address, for the cluster's tests.",
})

func pageDir(id store.ID) string { return "/srv/racksail/notes/" + string(id) }

type readyPage struct{}

func (readyPage) Plan(ctx context.Context, obj *store.Object[pageSpec, store.Status], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (readyPage) Apply(ctx context.Context, obj *store.Object[pageSpec, store.Status], plan reconcile.Plan, ex reconcile.Executor) (store.Status, error) {
	st := obj.Status
	return st, reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st, time.Now())
}

// readyAccount stands in for the accounts' own reconciler, which isn't
// part of these tests.
type readyAccount struct{}

func (readyAccount) Plan(ctx context.Context, obj *store.Object[account.AccountSpec, account.AccountStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (readyAccount) Apply(ctx context.Context, obj *store.Object[account.AccountSpec, account.AccountStatus], plan reconcile.Plan, ex reconcile.Executor) (account.AccountStatus, error) {
	st := obj.Status
	return st, reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
}

type pagesModule struct{ modules.Base }

func (pagesModule) Kinds() []store.Kind { return []store.Kind{pageKind, floatingKind} }

func (pagesModule) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{reconcile.Typed(pageKind, readyPage{}), reconcile.Typed(floatingKind, readyPage{})}
}

// Backups says where a page's files are, which is what moves and standby
// pairs copy.
func (pagesModule) Backups() []modules.Backup {
	return []modules.Backup{{Kind: pageKind.Name(), Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
		return []string{pageDir(r.ID)}, nil
	}}}
}

func newPagesModule() pagesModule {
	return pagesModule{modules.NewBase([]byte(`id: notes
name: Notes
description: Pages of notes, for the cluster's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: apps
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 4, diskMB: 1}
upstream: []
`))}
}

// clusterOfTwo is a panel with the module and the pages module on, and
// web2 joined through the module's real hub, a simulated server behind its
// agent.
func clusterOfTwo(t *testing.T) (*modulestest.Env, *Module, store.ID, *sim.Machine) {
	t.Helper()
	return clusterOfTwoWith(t, nil, nil)
}

// withStandIns adds a stand-in for each module the cluster works with that
// a test doesn't register, so the registry knows every module it names.
func withStandIns(mods []modules.Module) []modules.Module {
	have := map[string]bool{}
	for _, mod := range mods {
		have[mod.Manifest().ID] = true
	}
	for _, id := range testModule().Manifest().Dependencies.Uses {
		if !have[id] {
			mods = append(mods, modulestest.StandIn(id))
		}
	}
	return mods
}

// clusterOfTwoWith is clusterOfTwo with more of what the network and DNS
// modules provide, and more modules, which may take the place of the
// network and DNS modules.
func clusterOfTwoWith(t *testing.T, network, dns []capabilities.Provision, more ...modules.Module) (*modulestest.Env, *Module, store.ID, *sim.Machine) {
	t.Helper()
	return clusterOfTwoOn(t, updates.Build().Version, modulestest.Options{}, network, dns, more...)
}

// clusterOfTwoOn is clusterOfTwoWith with web2's agent on the given
// release, which may be one the panel's doesn't work with: every reading
// of web2 then says so, as it would of such a server. The panel has more
// of its own: the core kinds opts names, and the reconcilers it builds,
// which may fill in what the panel provides itself, such as its publishing
// through the edge.
func clusterOfTwoOn(t *testing.T, release string, opts modulestest.Options, network, dns []capabilities.Provision, more ...modules.Module) (*modulestest.Env, *Module, store.ID, *sim.Machine) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m := testModule()
	network = append([]capabilities.Provision{capabilities.Firewall.Provide(capabilitiestest.NewFirewall())}, network...)
	var mods []modules.Module
	for _, standIn := range []modules.Module{modulestest.StandIn("network", network...), modulestest.StandIn("dns", dns...)} {
		id := standIn.Manifest().ID
		if !slices.ContainsFunc(more, func(mod modules.Module) bool { return mod.Manifest().ID == id }) {
			mods = append(mods, standIn)
		}
	}
	mods = append(mods, newPagesModule(), m)
	core := opts.Reconcilers
	opts.Reconcilers = func(svc *modules.Services) []reconcile.Reconciler {
		// The panel's own server's edge.
		svc.Edge = edge.NewTable()
		out := []reconcile.Reconciler{reconcile.Typed(account.Kind, readyAccount{})}
		if core != nil {
			out = append(out, core(svc)...)
		}
		return out
	}
	e := modulestest.New(t, opts, withStandIns(append(mods, more...))...)
	e.TurnOn(t, "network")
	if len(dns) > 0 {
		e.TurnOn(t, "dns")
	}
	e.TurnOn(t, "cluster")
	e.TurnOn(t, "notes")

	id := store.NewID(Server.Info().Prefix)
	token := addServer(t, e, id, ServerSpec{Name: "web2", Roles: []string{RoleWeb}, Address: "10.0.0.12"})
	_, addr := m.running()
	m.hub.mu.Lock()
	fingerprint := m.hub.ca.Fingerprint()
	m.hub.mu.Unlock()
	creds, err := agent.Join(ctx, addr, token, fingerprint, "web2.example.net")
	if err != nil {
		t.Fatal(err)
	}
	machine := sim.New(sim.Options{Hostname: "web2"})
	conn := &agent.Connector{Addr: addr, Credentials: creds, Server: agent.NewServer(machine.Backend(), release, nil), Conns: 4}
	go func() { _ = conn.Run(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if ok, _ := m.online(id); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("web2's agent never connected")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	// What moves between servers is reconciled from the runner's queue, as
	// the panel works it. Its first pass reconciles web2 again, which reads
	// the release from web2's agent, so the test starts once that pass is
	// done: a reconcile of it would put back a release the test gave web2.
	go e.Runner.Run(ctx, time.Hour)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if st := e.Runner.Stats(); st.Resyncs > 0 && st.Queued == 0 && st.Running == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the queue never finished its first pass: %+v", e.Runner.Stats())
		}
	}
	return e, m, id, machine
}

// accountWithPage makes an account on the panel's own server with a page
// whose file holds content, both reconciled.
func accountWithPage(t *testing.T, e *modulestest.Env, content string) (store.Scope, store.ID) {
	t.Helper()
	ctx := t.Context()
	scope := e.Account(t)
	page := store.NewID(pageKind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: page, Kind: pageKind.Name(), Scope: scope}, Spec: modulestest.JSON(t, pageSpec{Name: "home"})})
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []store.ID{scope.ID, page} {
		if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	e.Settle(t)
	files := e.Machine.Backend().Files
	mkdirs(t, files, pageDir(page), system.Owner{})
	write(t, files, pageDir(page)+"/home.md", content, 0o644, system.Owner{})
	return scope, page
}

// The snapshots of copies that were cut off go on every server once no copy
// can be at them any more, and the one the next copy is sent from stays.
func TestSnapshotsOfCutOffCopiesAreDeleted(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	_, page := accountWithPage(t, e, "# v1\n")
	e.MustApply(t, changeset.Request{Title: "Pair the panel's server with web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Standby.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, StandbySpec{Name: "panel-standby", Standby: web2, Paused: true}),
	}}})
	pairs, _, err := Standby.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(pairs) != 1 {
		t.Fatalf("pairs = %v, %v", pairs, err)
	}
	if err := m.copyStandby(ctx, pairs[0].ID, nil); err != nil {
		t.Fatal(err)
	}
	pair, err := Standby.Get(ctx, e.Store, pairs[0].ID)
	if err != nil || len(pair.Status.Subvolumes) == 0 {
		t.Fatalf("after the first copy: %+v, %v", pair, err)
	}
	remote, err := m.agentOf(ctx, web2)
	if err != nil {
		t.Fatal(err)
	}
	mkdirs(t, machine.Backend().Files, pageDir(page), system.Owner{})
	snapshot := func(client agent.Client, label string) string {
		t.Helper()
		res, err := agent.SnapshotPaths.Call(ctx, client, agent.SnapshotPathsInput{Paths: []string{pageDir(page)}, Label: label}, agent.CallOptions{})
		if err != nil || len(res.Snapshots) == 0 {
			t.Fatalf("the snapshot %s = %+v, %v", label, res, err)
		}
		return res.Snapshots[0].Path
	}
	type left struct {
		server store.ID
		files  system.Files
		path   string
		goes   bool
	}
	here, there := e.Machine.Backend().Files, machine.Backend().Files
	snapshots := []left{
		{"", here, pair.Status.Subvolumes[0].Snapshot, false},
		{"", here, snapshot(e.Agent, labelStandby+strings.ToLower(idPart(pair.ID))+"_20261001t040000"), true},
		{"", here, snapshot(e.Agent, "bksched_nightly"), false},
		{web2, there, snapshot(remote, labelMove+"01jd3v0w3e_20261001t040000"), true},
		{web2, there, snapshot(remote, "bksched_nightly"), false},
	}
	for _, later := range []time.Duration{0, longestCopy, longestCopy + 25*time.Hour} {
		over := later > longestCopy+24*time.Hour
		for _, server := range []store.ID{"", web2} {
			want := 0
			if over {
				want = 1
			}
			if n, err := m.dropCutOff(ctx, server, time.Now().Add(later)); err != nil || n != want {
				t.Errorf("after %s, deleted %d snapshots on %q, not %d: %v", later, n, server, want, err)
			}
		}
		for _, s := range snapshots {
			_, err := s.files.Stat(ctx, s.path)
			if there := err == nil; there != !(s.goes && over) {
				t.Errorf("after %s, %s is there on %q: %v", later, s.path, s.server, there)
			}
		}
	}
	if _, err := here.Stat(ctx, path.Dir(snapshots[1].path)); err == nil {
		t.Error("the directory of a cut-off copy's snapshot stayed")
	}
}

// A standby pair copies the panel's server to web2 with Btrfs send and
// receive, each copy from the last one's snapshot; failing over runs the
// account and its page on web2 from the last copy, and failing back copies
// what changed there back and runs them on the panel's server again.
func TestStandbyCopyFailoverAndFailback(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	scope, page := accountWithPage(t, e, "# v1\n")
	panelFiles, standbyFiles := e.Machine.Backend().Files, machine.Backend().Files
	dir := pageDir(page)
	// Part of the page is in a subvolume of its own, which a copy of the one
	// around it holds as an empty directory.
	photos := dir + "/photos"
	if err := e.Machine.Backend().Btrfs.CreateSubvolume(ctx, photos); err != nil {
		t.Fatal(err)
	}
	write(t, panelFiles, photos+"/beach.jpg", "sand", 0o644, system.Owner{})

	// Paused, the pair copies only when asked, which keeps the test's
	// copies its own.
	e.MustApply(t, changeset.Request{Title: "Pair the panel's server with web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Standby.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, StandbySpec{Name: "panel-standby", Standby: web2, Paused: true}),
	}}})
	pairs, _, err := Standby.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(pairs) != 1 {
		t.Fatalf("pairs = %v, %v", pairs, err)
	}
	id := pairs[0].ID

	if err := m.copyStandby(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if pair.Status.LastCopy == nil || pair.Status.Copy == "" || len(pair.Status.Subvolumes) != 2 || pair.Status.Bytes == 0 {
		t.Fatalf("after the first copy: %+v", pair.Status)
	}
	if got := read(t, standbyFiles, inCopy(pair.Status.Subvolumes, dir+"/home.md")); got != "# v1\n" {
		t.Errorf("the first copy holds %q", got)
	}
	if got := read(t, standbyFiles, inCopy(pair.Status.Subvolumes, photos+"/beach.jpg")); got != "sand" {
		t.Errorf("the first copy holds a photo of %q", got)
	}
	first := pair.Status.Subvolumes[0].Snapshot

	write(t, panelFiles, dir+"/home.md", "# v2\n", 0o644, system.Owner{})
	if err := m.copyStandby(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	pair, err = Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, standbyFiles, inCopy(pair.Status.Subvolumes, dir+"/home.md")); got != "# v2\n" {
		t.Errorf("the second copy holds %q", got)
	}
	if pair.Status.Subvolumes[0].Snapshot == first {
		t.Error("the second copy kept the first one's snapshot")
	}
	// Only the newest snapshot stays on the panel's server, to send the
	// next copy from.
	if _, err := panelFiles.Stat(ctx, first); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the first copy's snapshot is still there: %v", err)
	}

	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	pair, err = Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if pair.Status.State != StateFailedOver || pair.Status.FailedOver == nil || len(pair.Status.Resources) != 2 {
		t.Fatalf("after failing over: %+v", pair.Status)
	}
	for _, rid := range []store.ID{scope.ID, page} {
		if r, err := e.Store.Get(ctx, rid); err != nil || r.Server != web2 {
			t.Errorf("%s runs on %q after failing over, %v", rid, r.Server, err)
		}
	}
	if got := read(t, standbyFiles, dir+"/home.md"); got != "# v2\n" {
		t.Errorf("the page on the standby = %q", got)
	}
	if got := read(t, standbyFiles, photos+"/beach.jpg"); got != "sand" {
		t.Errorf("the photo on the standby = %q", got)
	}
	// A pair that failed over makes no copies until it fails back.
	if err := m.copyStandby(ctx, id, nil); !ErrStandbyState.Is(err) {
		t.Errorf("copying while failed over = %v", err)
	}

	write(t, standbyFiles, dir+"/home.md", "# v3\n", 0o644, system.Owner{})
	// A page deleted while the standby served stays deleted.
	write(t, panelFiles, dir+"/old.md", "# old\n", 0o644, system.Owner{})
	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := panelFiles.Stat(ctx, dir+"/old.md"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a page the standby doesn't have came back on the panel's server: %v", err)
	}
	pair, err = Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if pair.Status.State != StateStandingBy || pair.Status.Resources != nil || pair.Status.Subvolumes != nil {
		t.Fatalf("after failing back: %+v", pair.Status)
	}
	for _, rid := range []store.ID{scope.ID, page} {
		if r, err := e.Store.Get(ctx, rid); err != nil || r.Server != "" {
			t.Errorf("%s runs on %q after failing back, %v", rid, r.Server, err)
		}
	}
	if got := read(t, panelFiles, dir+"/home.md"); got != "# v3\n" {
		t.Errorf("the page on the panel's server after failing back = %q", got)
	}
	if got := read(t, panelFiles, photos+"/beach.jpg"); got != "sand" {
		t.Errorf("the photo on the panel's server after failing back = %q", got)
	}
}

// The server's data may lie directly on a disk of its own, in no subvolume.
// A standby has it all the same, each copy sent from the last one's snapshot.
func TestStandbyCopiesADiskWithoutSubvolumes(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	b := e.Machine.Backend()
	if err := e.Machine.AddDisk(system.Disk{Name: "sdx", Model: "SIM DISK", Serial: "S-X", SizeBytes: 1 << 40}); err != nil {
		t.Fatal(err)
	}
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "btrfs", Devices: []string{"/dev/sdx"}, Profiles: system.BtrfsProfiles{Data: "single", Metadata: "dup"}}); err != nil {
		t.Fatal(err)
	}
	notes := path.Dir(pageDir(""))
	mkdirs(t, b.Files, notes, system.Owner{})
	if err := b.Mounts.Mount(ctx, system.Mount{Source: "/dev/sdx", Target: notes, FSType: "btrfs"}); err != nil {
		t.Fatal(err)
	}
	_, page := accountWithPage(t, e, "# v1\n")
	e.MustApply(t, changeset.Request{Title: "Pair the panel's server with web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Standby.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, StandbySpec{Name: "panel-standby", Standby: web2, Paused: true}),
	}}})
	pairs, _, err := Standby.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(pairs) != 1 {
		t.Fatalf("pairs = %v, %v", pairs, err)
	}
	for _, content := range []string{"# v1\n", "# v2\n"} {
		write(t, b.Files, pageDir(page)+"/home.md", content, 0o644, system.Owner{})
		if err := m.copyStandby(ctx, pairs[0].ID, nil); err != nil {
			t.Fatal(err)
		}
		pair, err := Standby.Get(ctx, e.Store, pairs[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(pair.Status.Subvolumes) != 1 || pair.Status.Subvolumes[0].Source != notes {
			t.Fatalf("the standby has %+v", pair.Status.Subvolumes)
		}
		if got := read(t, machine.Backend().Files, inCopy(pair.Status.Subvolumes, pageDir(page)+"/home.md")); got != content {
			t.Errorf("the copy of %q holds %q", content, got)
		}
	}
}

// A move copies an account's page to web2 when it is applied and again
// when asked, cuts over by running the account and its page there with the
// last copy in place, and finishing removes the copies it kept there.
func TestMoveCopyCutoverAndFinish(t *testing.T) {
	ctx := t.Context()
	e, _, web2, machine := clusterOfTwo(t)
	scope, page := accountWithPage(t, e, "# v1\n")
	standbyFiles := machine.Backend().Files
	dir := pageDir(page)

	e.MustApply(t, changeset.Request{Title: "Move the account to web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Move.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, MoveSpec{Account: scope.ID, To: web2}),
	}}})
	e.Settle(t)
	moves, _, err := Move.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(moves) != 1 {
		t.Fatalf("moves = %v, %v", moves, err)
	}
	mv := moves[0]
	if mv.Status.Stage != StageReady || mv.Status.Copies != 1 || mv.Status.From != "" || len(mv.Status.Paths) != 1 || mv.Status.Paths[0] != dir {
		t.Fatalf("after the first copy: %+v", mv.Status)
	}
	staging := DataDir + "/moves/" + string(mv.ID)
	if _, err := standbyFiles.Stat(ctx, staging+"/"+archiveName(0)); err != nil {
		t.Errorf("the copy isn't on web2: %v", err)
	}
	if r, _ := e.Store.Get(ctx, page); r.Server != "" {
		t.Errorf("the page runs on %q before the cutover", r.Server)
	}

	// A second move of the account is refused while this one is unfinished.
	if _, err := e.Submit(t, changeset.Request{Title: "Move the account again", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Move.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, MoveSpec{Account: scope.ID, To: web2}),
	}}}); err == nil {
		t.Error("a second move of the same account was accepted")
	}

	write(t, e.Machine.Backend().Files, dir+"/home.md", "# v2\n", 0o644, system.Owner{})
	e.MustApply(t, changeset.Request{Title: "Cut the move over", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Move.Name(), ID: mv.ID, Action: "cutover",
	}}})
	mv, err = Move.Get(ctx, e.Store, mv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if mv.Status.Stage != StageCutOver || mv.Status.CutOver == nil || mv.Status.Copies != 2 {
		t.Fatalf("after the cutover: %+v", mv.Status)
	}
	for _, rid := range []store.ID{scope.ID, page} {
		if r, err := e.Store.Get(ctx, rid); err != nil || r.Server != web2 {
			t.Errorf("%s runs on %q after the cutover, %v", rid, r.Server, err)
		}
	}
	if got := read(t, standbyFiles, dir+"/home.md"); got != "# v2\n" {
		t.Errorf("the page on web2 = %q", got)
	}

	e.MustApply(t, changeset.Request{Title: "Finish the move", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Move.Name(), ID: mv.ID, Action: "finish",
	}}})
	mv, err = Move.Get(ctx, e.Store, mv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if mv.Status.Stage != StageFinished {
		t.Fatalf("after finishing: %+v", mv.Status)
	}
	if _, err := standbyFiles.Stat(ctx, staging); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the move's copies are still on web2: %v", err)
	}
	if got := read(t, standbyFiles, dir+"/home.md"); got != "# v2\n" {
		t.Errorf("the page on web2 after finishing = %q", got)
	}
}

// An account whose files are a subvolume of their own moves as snapshots:
// only the newest snapshot stays on the panel's server and the newest copy
// on web2, a copy is made whole again when web2 lost the last one, the
// cutover puts the last copy in place and finishing drops the snapshots on
// both servers.
func TestMoveSendsSubvolumes(t *testing.T) {
	ctx := t.Context()
	e, _, web2, machine := clusterOfTwo(t)
	panel, standby := e.Machine.Backend(), machine.Backend()
	scope, page := accountWithPage(t, e, "# v1\n")
	dir := pageDir(page)
	// The page's files become a subvolume of their own, as the files of an
	// account with a disk quota are.
	if err := panel.Files.RemoveAll(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if err := panel.Btrfs.CreateSubvolume(ctx, dir); err != nil {
		t.Fatal(err)
	}
	write(t, panel.Files, dir+"/home.md", "# v1\n", 0o644, system.Owner{})

	e.MustApply(t, changeset.Request{Title: "Move the account to web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Move.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, MoveSpec{Account: scope.ID, To: web2}),
	}}})
	e.Settle(t)
	moves, _, err := Move.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(moves) != 1 {
		t.Fatalf("moves = %v, %v", moves, err)
	}
	mv := moves[0]
	if mv.Status.Stage != StageReady || len(mv.Status.Subvolumes) != 1 || mv.Status.Subvolumes[0].Source != dir || mv.Status.Bytes == 0 {
		t.Fatalf("after the first copy: %+v", mv.Status)
	}
	staging := moveStaging(mv.ID)
	if _, err := standby.Files.Stat(ctx, staging+"/"+archiveName(0)); err == nil {
		t.Error("the subvolume went as an archive too")
	}
	if got := read(t, standby.Files, inCopy(mv.Status.Subvolumes, dir+"/home.md")); got != "# v1\n" {
		t.Errorf("the first copy holds %q", got)
	}
	first := mv.Status.Subvolumes[0]

	copyAgain := func(content string) CopiedSubvolume {
		t.Helper()
		write(t, panel.Files, dir+"/home.md", content, 0o644, system.Owner{})
		e.MustApply(t, changeset.Request{Title: "Copy the account again", Changes: []changeset.Change{{
			Op: changeset.OpAction, Kind: Move.Name(), ID: mv.ID, Action: "sync",
		}}})
		mv, err = Move.Get(ctx, e.Store, mv.ID)
		if err != nil || mv.Status.Stage != StageReady || len(mv.Status.Subvolumes) != 1 {
			t.Fatalf("after copying again: %+v, %v", mv.Status, err)
		}
		c := mv.Status.Subvolumes[0]
		if got := read(t, standby.Files, c.Copy+"/home.md"); got != content {
			t.Errorf("the copy holds %q, want %q", got, content)
		}
		copies, err := standby.Files.ReadDir(ctx, staging+"/snapshots")
		if err != nil || len(copies) != 1 {
			t.Errorf("web2 keeps %v, %v; want only the newest copy", copies, err)
		}
		return c
	}
	second := copyAgain("# v2\n")
	if second.Snapshot == first.Snapshot || second.Copy == first.Copy {
		t.Fatalf("the second copy is the first: %+v", second)
	}
	if _, err := panel.Files.Stat(ctx, first.Snapshot); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the first copy's snapshot is still on the panel's server: %v", err)
	}
	// Without the last copy on web2, the next one goes whole.
	if err := standby.Btrfs.DeleteSubvolume(ctx, second.Copy); err != nil {
		t.Fatal(err)
	}
	copyAgain("# v3\n")

	write(t, panel.Files, dir+"/home.md", "# v4\n", 0o644, system.Owner{})
	e.MustApply(t, changeset.Request{Title: "Cut the move over", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Move.Name(), ID: mv.ID, Action: "cutover",
	}}})
	mv, err = Move.Get(ctx, e.Store, mv.ID)
	if err != nil || mv.Status.Stage != StageCutOver || len(mv.Status.Subvolumes) != 1 {
		t.Fatalf("after the cutover: %+v, %v", mv.Status, err)
	}
	if got := read(t, standby.Files, dir+"/home.md"); got != "# v4\n" {
		t.Errorf("the page on web2 = %q", got)
	}
	last := mv.Status.Subvolumes[0]

	e.MustApply(t, changeset.Request{Title: "Finish the move", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Move.Name(), ID: mv.ID, Action: "finish",
	}}})
	if _, err := standby.Files.Stat(ctx, staging); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the move's copies are still on web2: %v", err)
	}
	if _, err := panel.Files.Stat(ctx, last.Snapshot); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the last copy's snapshot is still on the panel's server: %v", err)
	}
	if got := read(t, standby.Files, dir+"/home.md"); got != "# v4\n" {
		t.Errorf("the page on web2 after finishing = %q", got)
	}
}

// A cutover the panel stopped in the middle of, after running the page on
// web2 but before putting its files there, can be tried again and still
// puts them there.
func TestMoveCutoverAgainAfterFailing(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	scope, page := accountWithPage(t, e, "# v1\n")
	dir := pageDir(page)
	e.MustApply(t, changeset.Request{Title: "Move the account to web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Move.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, MoveSpec{Account: scope.ID, To: web2}),
	}}})
	e.Settle(t)
	moves, _, err := Move.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(moves) != 1 || moves[0].Status.Stage != StageReady {
		t.Fatalf("moves = %v, %v", moves, err)
	}
	id := moves[0].ID

	// The cutover ran the page on web2, then the panel stopped.
	if err := (&servers{m: m}).Moved(ctx, page, web2); err != nil {
		t.Fatal(err)
	}
	if err := m.writeMove(ctx, id, func(st *MoveStatus) { st.Stage = StageCuttingOut }); err != nil {
		t.Fatal(err)
	}
	m.interruptedMoves(ctx)
	if mv, err := Move.Get(ctx, e.Store, id); err != nil || mv.Status.Stage != StageFailed || mv.Status.Error == "" {
		t.Fatalf("after the panel stopped while cutting over: %+v, %v", mv.Status, err)
	}

	write(t, e.Machine.Backend().Files, dir+"/home.md", "# v2\n", 0o644, system.Owner{})
	e.MustApply(t, changeset.Request{Title: "Cut the move over again", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Move.Name(), ID: id, Action: "cutover",
	}}})
	mv, err := Move.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if mv.Status.Stage != StageCutOver || !slices.Contains(mv.Status.Resources, page) {
		t.Fatalf("after cutting over again: %+v", mv.Status)
	}
	if got := read(t, machine.Backend().Files, dir+"/home.md"); got != "# v2\n" {
		t.Errorf("the page on web2 = %q", got)
	}
}

// A failover that failed after running the account and its page on web2
// can be tried again, and puts the page's files from the last copy in
// place there; a failback the panel stopped in the middle of can be tried
// again too.
func TestFailoverAndFailbackAgain(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	scope, page := accountWithPage(t, e, "# v1\n")
	dir := pageDir(page)
	e.MustApply(t, changeset.Request{Title: "Pair the panel's server with web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Standby.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, StandbySpec{Name: "panel-standby", Standby: web2, Paused: true}),
	}}})
	pairs, _, err := Standby.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(pairs) != 1 {
		t.Fatalf("pairs = %v, %v", pairs, err)
	}
	id := pairs[0].ID
	if err := m.copyStandby(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	action := func(title, name string) {
		t.Helper()
		e.MustApply(t, changeset.Request{Title: title, Changes: []changeset.Change{{
			Op: changeset.OpAction, Kind: Standby.Name(), ID: id, Action: name,
		}}})
	}

	// The failover ran the account and its page on web2, then failed.
	for _, rid := range []store.ID{scope.ID, page} {
		if err := (&servers{m: m}).Moved(ctx, rid, web2); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.writeStandby(ctx, id, func(st *StandbyStatus) {
		st.State, st.Error, st.Resources = StateFailingOver, "web2 didn't answer", []store.ID{scope.ID, page}
	}); err != nil {
		t.Fatal(err)
	}
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil || pair.Status.Phase != store.PhaseFailed || pair.Status.Message != "web2 didn't answer" {
		t.Fatalf("after the failover failed: %+v, %v", pair.Status, err)
	}
	action("Fail over again", "failover")
	pair, err = Standby.Get(ctx, e.Store, id)
	if err != nil || pair.Status.State != StateFailedOver || pair.Status.Error != "" || !slices.Contains(pair.Status.Resources, page) {
		t.Fatalf("after failing over again: %+v, %v", pair.Status, err)
	}
	if got := read(t, machine.Backend().Files, dir+"/home.md"); got != "# v1\n" {
		t.Errorf("the page on web2 = %q", got)
	}

	// The panel stopped while the pair was failing back.
	if err := m.writeStandby(ctx, id, func(st *StandbyStatus) { st.State = StateFailingBack }); err != nil {
		t.Fatal(err)
	}
	m.interruptedStandbys(ctx)
	pair, err = Standby.Get(ctx, e.Store, id)
	if err != nil || pair.Status.Error == "" || pair.Status.Phase != store.PhaseFailed {
		t.Fatalf("after the panel stopped while failing back: %+v, %v", pair.Status, err)
	}
	action("Fail back again", "failback")
	pair, err = Standby.Get(ctx, e.Store, id)
	if err != nil || pair.Status.State != StateStandingBy || pair.Status.Error != "" {
		t.Fatalf("after failing back again: %+v, %v", pair.Status, err)
	}
	if r, err := e.Store.Get(ctx, page); err != nil || r.Server != "" {
		t.Errorf("the page runs on %q after failing back, %v", r.Server, err)
	}
}

// A pair whose server was removed from the cluster stops copying, and its
// primary being gone never fails it over, however long it has been down.
func TestPairWithServerRemoved(t *testing.T) {
	e, m, web2, _ := clusterOfTwo(t)
	ctx := t.Context()
	long := time.Now().UTC().Add(-time.Hour)
	pair := func(primary, standby store.ID) store.ID {
		id := store.NewID(Standby.Info().Prefix)
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
			return tx.Create(ctx, &store.Resource{
				Meta: store.Meta{ID: id, Kind: Standby.Name(), Scope: store.ServerScope()},
				Spec: modulestest.JSON(t, StandbySpec{Name: "pair-" + string(id), Primary: primary, Standby: standby, Paused: true,
					Failover: FailoverSpec{Automatic: true}}),
				Status: modulestest.JSON(t, StandbyStatus{State: StateStandingBy, Copy: "copy", LastCopy: &long, Down: &long}),
			})
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	lostPrimary, lostStandby, whole := pair("srv_gone", web2), pair(web2, "srv_lost"), pair("", web2)
	for _, id := range []store.ID{lostPrimary, lostStandby, whole} {
		if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	e.Settle(t)
	m.watchStandbys(ctx)
	for id, want := range map[store.ID]string{lostPrimary: "srv_gone", lostStandby: "srv_lost"} {
		p, err := Standby.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(p.Status.Error, "The server "+want+" was removed") || p.Status.Down != nil || p.Status.Phase != store.PhaseDegraded {
			t.Errorf("a pair whose server %s is gone shows %+v", want, p.Status)
		}
		if p.Status.State != StateStandingBy {
			t.Errorf("a pair whose server %s is gone went %s", want, p.Status.State)
		}
	}
	if p, _ := Standby.Get(ctx, e.Store, whole); p.Status.Error != "" {
		t.Errorf("a pair with both servers says %q", p.Status.Error)
	}
	// Nor does it copy, fail over or fail back when asked.
	for _, action := range []string{"copy", "failover", "failback"} {
		p, _ := Standby.Get(ctx, e.Store, lostPrimary)
		_, err := e.Submit(t, changeset.Request{Title: "Act on the pair", DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpAction, Kind: Standby.Name(), ID: lostPrimary, Action: action, Revision: p.Revision,
		}}})
		if !ErrNoServer.Is(err) {
			t.Errorf("%s on a pair whose primary is gone: %v", action, err)
		}
	}
}

// A server whose agent speaks another major version of the agent protocol
// gets no calls but the upgrade, even on a release the panel otherwise
// works with, and the refusal says why.
func TestServerOfAnotherProtocolGetsNoCalls(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	web2 := store.NewID(Server.Info().Prefix)
	joined := time.Now().UTC()
	version := updates.Build().Version
	skew, reason := SkewOf(version, version, "2.2.0")
	if skew != SkewUnsupported {
		t.Fatalf("a server of the panel's release whose agent speaks protocol 2.2.0 stands %q", skew)
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta:   store.Meta{ID: web2, Kind: Server.Name(), Scope: store.ServerScope()},
			Spec:   modulestest.JSON(t, ServerSpec{Name: "web2", Address: "10.0.0.12", Roles: []string{RoleWeb}}),
			Status: modulestest.JSON(t, ServerStatus{JoinedAt: &joined, Online: true, Version: version, Protocol: "2.2.0", Skew: skew}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	_, err := m.agentOf(ctx, web2)
	if !ErrSkew.Is(err) || !strings.Contains(err.Error(), reason) || !strings.Contains(reason, "agent protocol") {
		t.Errorf("calling a server whose agent speaks another protocol: %v", err)
	}
}

// An account moves only to a server on the panel's release, which can put
// its copies in place.
func TestMoveRefusesServerBehind(t *testing.T) {
	ctx := t.Context()
	e, _ := apiEnv(t)
	web2 := store.NewID(Server.Info().Prefix)
	joined := time.Now().UTC()
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta:   store.Meta{ID: web2, Kind: Server.Name(), Scope: store.ServerScope()},
			Spec:   modulestest.JSON(t, ServerSpec{Name: "web2", Address: "10.0.0.12", Roles: []string{RoleWeb}}),
			Status: modulestest.JSON(t, ServerStatus{JoinedAt: &joined, Online: true, Version: "0.1.0", Skew: SkewBehind}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	scope := e.Account(t)
	_, err := e.Submit(t, changeset.Request{Title: "Move the account to web2", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Move.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, MoveSpec{Account: scope.ID, To: web2}),
	}}})
	if !ErrNotPlaceable.Is(err) || !strings.Contains(err.Error(), "older Racksail release") {
		t.Errorf("moving an account to a server a release behind: %v", err)
	}
}

// A new move stores where the account runs before its copy job can start,
// since the job copies from there.
func TestMoveStoresWhereItComesFrom(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	web2 := storeServer(t, e, ServerSpec{Name: "web2", Address: "10.0.0.12", Roles: []string{RoleWeb}}, true)
	acct := store.NewID(account.Kind.Info().Prefix)
	mv := store.NewID(Move.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		if err := tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: acct, Kind: account.Kind.Name(), Scope: store.AccountScope(acct), Server: web2},
			Spec: modulestest.JSON(t, account.AccountSpec{Slug: "away", Name: "Away"}),
		}); err != nil {
			return err
		}
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: mv, Kind: Move.Name(), Scope: store.ServerScope()},
			Spec: modulestest.JSON(t, MoveSpec{Account: acct}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	obj, err := Move.Get(ctx, e.Store, mv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&moveReconciler{m: m}).Apply(ctx, obj, reconcile.Plan{}, nil); err != nil {
		t.Fatal(err)
	}
	// What the runner would store from Apply isn't stored yet.
	stored, err := Move.Get(ctx, e.Store, mv)
	if err != nil || stored.Status.From != web2 || stored.Status.Stage == "" {
		t.Errorf("before the reconcile's status is stored, the move holds %+v, %v", stored.Status, err)
	}
}

// siteKind stands in for web hosting's websites, which the edge of the
// server they run on serves, and which may run on a runtime from the
// builder.
var siteKind = store.Define[siteSpec, store.Status](store.KindInfo{
	Name: "web.site", Prefix: "site", Scope: store.ScopeAccount,
	Title: "Website", Plural: "websites", Description: "A website, for the cluster's tests.",
})

type siteSpec struct {
	Name    string `json:"name"`
	Runtime struct {
		Version string `json:"version,omitempty"`
		Build   string `json:"build,omitempty"`
		Builder bool   `json:"builder,omitempty"`
	} `json:"runtime,omitzero"`
}

type sitesModule struct {
	modules.Base
	svc *modules.Services
}

func (sitesModule) Kinds() []store.Kind { return []store.Kind{siteKind} }

func (s *sitesModule) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{reconcile.Typed(siteKind, servedSite{s})}
}

func (s *sitesModule) Start(ctx context.Context, svc *modules.Services) error {
	s.svc = svc
	return nil
}

// servedSite gives the edge of the server a site runs on its route, as web
// hosting does.
type servedSite struct{ m *sitesModule }

func (servedSite) Plan(ctx context.Context, obj *store.Object[siteSpec, store.Status], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (s servedSite) Apply(ctx context.Context, obj *store.Object[siteSpec, store.Status], plan reconcile.Plan, ex reconcile.Executor) (store.Status, error) {
	st := obj.Status
	svc := s.m.svc
	router, err := capabilities.EdgeOf(ctx, svc.Capabilities, svc.Edge, obj.Server)
	if err == nil {
		if obj.Deleted() {
			err = router.DeleteRoutes(ctx, obj.ID)
		} else {
			err = router.SetRoutes(ctx, obj.ID, []edge.Route{{ID: "web", Hosts: []string{obj.Spec.Name},
				Handler: edge.Handler{Type: edge.HandleRespond, Code: 200, Body: "served on " + string(obj.Server)}}})
		}
	}
	if err != nil {
		return st, err
	}
	return st, reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st, time.Now())
}

func newSitesModule() *sitesModule {
	return &sitesModule{Base: modules.NewBase([]byte(`id: web
name: Web hosting
description: Websites, for the cluster's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 4, diskMB: 1}
upstream: []
`))}
}

// publicationKindForTests stands in for the edge's publications, such as
// an app's web interface.
var publicationKindForTests = store.Define[publicationSpec, store.Status](store.KindInfo{
	Name: publicationKind, Prefix: "pub", Scope: store.ScopeAccount,
	Title: "Publication", Plural: "publications", Description: "A web interface the edge serves, for the cluster's tests.",
})

type publicationSpec struct {
	Owner  store.ID                `json:"owner"`
	Host   string                  `json:"host"`
	Access capabilities.EdgeAccess `json:"access"`
}

type publicationsModule struct{ modules.Base }

func (publicationsModule) Kinds() []store.Kind { return []store.Kind{publicationKindForTests} }

func (publicationsModule) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{reconcile.Typed(publicationKindForTests, readyPublication{})}
}

type readyPublication struct{}

func (readyPublication) Plan(ctx context.Context, obj *store.Object[publicationSpec, store.Status], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (readyPublication) Apply(ctx context.Context, obj *store.Object[publicationSpec, store.Status], plan reconcile.Plan, ex reconcile.Executor) (store.Status, error) {
	st := obj.Status
	return st, reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st, time.Now())
}

func newPublicationsModule() publicationsModule {
	return publicationsModule{modules.NewBase([]byte(`id: core
name: Publishing
description: The edge's publications, for the cluster's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 4, diskMB: 1}
upstream: []
`))}
}

// An account with websites moves to another server, whose edge serves
// them from then on; one with an app behind the panel's sign-in, which
// only the panel's own server's edge can put in front, moves only to the
// panel's server.
func TestMoveRefusesSignedInPublication(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwoWith(t, nil, nil, newSitesModule(), newPublicationsModule())
	e.TurnOn(t, "web")
	e.TurnOn(t, "core")
	move := func(acct, to store.ID) error {
		_, err := e.Submit(t, changeset.Request{Title: "Move the account", DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Move.Name(), Scope: store.ServerScope(),
			Spec: modulestest.JSON(t, MoveSpec{Account: acct, To: to}),
		}}})
		return err
	}
	create := func(r *store.Resource) {
		t.Helper()
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Create(ctx, r) }); err != nil {
			t.Fatal(err)
		}
	}
	served := e.Account(t)
	create(&store.Resource{
		Meta: store.Meta{ID: store.NewID(siteKind.Info().Prefix), Kind: siteKind.Name(), Scope: served},
		Spec: modulestest.JSON(t, pageSpec{Name: "example.com"}),
	})
	app := store.NewID(pageKind.Info().Prefix)
	create(&store.Resource{Meta: store.Meta{ID: app, Kind: pageKind.Name(), Scope: served}, Spec: modulestest.JSON(t, pageSpec{Name: "app"})})
	create(&store.Resource{
		Meta: store.Meta{ID: store.NewID("pub"), Kind: publicationKind, Scope: served, Labels: map[string]string{capabilities.OwnerLabel: string(app)}},
		Spec: modulestest.JSON(t, publicationSpec{Owner: app, Host: "app.example.com", Access: capabilities.EdgePublic}),
	})
	if err := move(served.ID, web2); err != nil {
		t.Fatalf("moving an account with a website and an app open to everyone: %v", err)
	}
	signedIn := e.Account(t)
	create(&store.Resource{
		Meta: store.Meta{ID: store.NewID("pub"), Kind: publicationKind, Scope: signedIn, Labels: map[string]string{capabilities.OwnerLabel: string(app)}},
		Spec: modulestest.JSON(t, publicationSpec{Owner: app, Host: "media.example.com", Access: capabilities.EdgePanel}),
	})
	if err := move(signedIn.ID, web2); !ErrMoveServed.Is(err) {
		t.Errorf("moving an account with an app behind the panel's sign-in to web2: %v", err)
	}
	if err := (&servers{m: m}).Moved(ctx, signedIn.ID, web2); err != nil {
		t.Fatal(err)
	}
	if err := move(signedIn.ID, ""); err != nil {
		t.Errorf("moving it back to the panel's server: %v", err)
	}
}

// edgeOwners lists the owners of the routes an edge serves.
func edgeOwners(t *testing.T, router edge.Router) []store.ID {
	t.Helper()
	routes, err := router.Routes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out []store.ID
	for _, r := range routes {
		if !slices.Contains(out, r.Owner) {
			out = append(out, r.Owner)
		}
	}
	return out
}

// simOwners lists the owners of the routes a simulated server's edge
// serves.
func simOwners(machine *sim.Machine) []store.ID {
	var out []store.ID
	for owner := range machine.EdgeRoutes() {
		out = append(out, store.ID(owner))
	}
	slices.Sort(out)
	return out
}

// A website follows its account: the panel's own edge serves it until the
// cutover, web2's edge from then on, and finishing takes it off the
// panel's.
func TestSiteServedByTheEdgeOfItsServer(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwoWith(t, nil, nil, newSitesModule())
	e.TurnOn(t, "web")
	panelEdge := e.Services.Edge
	scope, site := siteOnThePanel(t, e)

	e.MustApply(t, changeset.Request{Title: "Move the account to web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Move.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, MoveSpec{Account: scope.ID, To: web2}),
	}}})
	e.Settle(t)
	moves, _, err := Move.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(moves) != 1 {
		t.Fatalf("moves = %v, %v", moves, err)
	}
	mv := moves[0]
	e.MustApply(t, changeset.Request{Title: "Cut the move over", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Move.Name(), ID: mv.ID, Action: "cutover",
	}}})
	if r, err := e.Store.Get(ctx, site); err != nil || r.Server != web2 {
		t.Fatalf("the site runs on %q after the cutover, %v", r.Server, err)
	}
	if got := simOwners(machine); !slices.Equal(got, []store.ID{site}) {
		t.Errorf("web2's edge serves %v after the cutover", got)
	}
	var route struct {
		Hosts   []string `json:"hosts"`
		Handler struct {
			Body string `json:"body"`
		} `json:"handler"`
	}
	if raw := machine.EdgeRoutes()[string(site)]; len(raw) != 1 || json.Unmarshal(raw[0], &route) != nil ||
		!slices.Equal(route.Hosts, []string{"blog.example.com"}) || route.Handler.Body != "served on "+string(web2) {
		t.Errorf("web2's edge has the site's route as %s", raw)
	}
	// Until the move finishes, the old copy still answers whoever reaches
	// the panel's server.
	if got := edgeOwners(t, panelEdge); !slices.Equal(got, []store.ID{site}) {
		t.Errorf("the panel's edge serves %v before the move finishes", got)
	}
	e.MustApply(t, changeset.Request{Title: "Finish the move", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Move.Name(), ID: mv.ID, Action: "finish",
	}}})
	if got := edgeOwners(t, panelEdge); len(got) != 0 {
		t.Errorf("the panel's edge still serves %v once the move finished", got)
	}
	if got := simOwners(machine); !slices.Equal(got, []store.ID{site}) {
		t.Errorf("web2's edge serves %v once the move finished", got)
	}

	// Routes of what doesn't run on web2, such as a site removed while it
	// didn't answer, come off its edge; the site's own stay.
	gone := store.NewID(siteKind.Info().Prefix)
	if err := m.edgeLink(web2).SetRoutes(ctx, gone, []edge.Route{{ID: "web", Hosts: []string{"gone.example.com"},
		Handler: edge.Handler{Type: edge.HandleRespond, Code: 200}}}); err != nil {
		t.Fatal(err)
	}
	m.pruneEdges(ctx)
	if got := simOwners(machine); !slices.Equal(got, []store.ID{site}) {
		t.Errorf("web2's edge serves %v after pruning", got)
	}
}

// The edges of joined servers dress their own pages as the panel's edge
// does, in the server's theme: a server's link sends none while the
// panel's edge has none, starts with the look the panel's edge has, and
// the cluster passes on a change of it as it reads its servers.
func TestJoinedServersEdgesWearThePanelsLook(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwoWith(t, nil, nil)
	panel, ok := e.Services.Edge.(edge.LookKeeper)
	if !ok {
		t.Fatalf("the panel's edge %T keeps no look", e.Services.Edge)
	}
	owner := store.NewID(siteKind.Info().Prefix)
	routes := []edge.Route{{ID: "web", Hosts: []string{"shop.example.com"}, Handler: edge.Handler{Type: edge.HandleRespond, Code: 200}}}
	serve := func() {
		t.Helper()
		router, err := (&servers{m: m}).Edge(ctx, web2)
		if err != nil {
			t.Fatal(err)
		}
		if err := router.SetRoutes(ctx, owner, routes); err != nil {
			t.Fatal(err)
		}
	}
	serve()
	for _, c := range machine.Calls() {
		if c.Area == "edge" && c.Op == "set-look" {
			t.Errorf("web2's edge got a look while the panel's has none: %v", c)
		}
	}
	if got := simOwners(machine); !slices.Equal(got, []store.ID{owner}) {
		t.Errorf("web2's edge serves %v", got)
	}

	look := "<!doctype html><title>" + edge.MarkTitle + "</title><p>Acme Hosting</p>"
	if err := panel.SetLook(ctx, look); err != nil {
		t.Fatal(err)
	}
	m.followLook(ctx)
	if got := machine.EdgeLook(); got != look {
		t.Errorf("web2's edge has the look %q, not the panel's", got)
	}
	if err := panel.SetLook(ctx, ""); err != nil {
		t.Fatal(err)
	}
	m.followLook(ctx)
	if got := machine.EdgeLook(); got != "" {
		t.Errorf("web2's edge kept %q once the server's theme went", got)
	}

	// A link made again, as the module starts again, starts with the
	// panel's look and sends it with its first change.
	m.closeEdges(web2)
	newer := strings.Replace(look, "Acme Hosting", "Acme Cloud", 1)
	if err := panel.SetLook(ctx, newer); err != nil {
		t.Fatal(err)
	}
	serve()
	if got := machine.EdgeLook(); got != newer {
		t.Errorf("web2's edge has the look %q after its link was made again", got)
	}
}

// An agent of a release before the edge took looks refuses one. The
// cluster doesn't ask it again with the same look each minute it reads its
// servers, only once the look changes or the server runs another release,
// whose agent then takes it; a failure of another kind is tried again the
// next minute.
func TestAnAgentThatRefusesTheLookIsntAskedEveryMinute(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwoWith(t, nil, nil)
	panel, ok := e.Services.Edge.(edge.LookKeeper)
	if !ok {
		t.Fatalf("the panel's edge %T keeps no look", e.Services.Edge)
	}
	router, err := (&servers{m: m}).Edge(ctx, web2)
	if err != nil {
		t.Fatal(err)
	}
	owner := store.NewID(siteKind.Info().Prefix)
	if err := router.SetRoutes(ctx, owner, []edge.Route{{ID: "web", Hosts: []string{"shop.example.com"},
		Handler: edge.Handler{Type: edge.HandleRespond, Code: 200}}}); err != nil {
		t.Fatal(err)
	}
	asked := func() int {
		n := 0
		for _, c := range machine.Calls() {
			if c.Area == "edge" && c.Op == "set-look" {
				n++
			}
		}
		return n
	}
	refuse := func() {
		machine.FailNext("edge.set-look", "look", fmt.Errorf("the agent doesn't pass PUT /look on to the edge: %w", system.ErrInvalid))
	}
	minutes := func(n int) {
		for range n {
			m.followLook(ctx)
		}
	}

	look := "<!doctype html><title>" + edge.MarkTitle + "</title><p>Acme Hosting</p>"
	refuse()
	if err := panel.SetLook(ctx, look); err != nil {
		t.Fatal(err)
	}
	minutes(3)
	if got := asked(); got != 1 || machine.EdgeLook() != "" {
		t.Errorf("web2's agent was asked %d times for a look it refuses, and its edge has %q", got, machine.EdgeLook())
	}
	newer := strings.Replace(look, "Acme Hosting", "Acme Cloud", 1)
	refuse()
	if err := panel.SetLook(ctx, newer); err != nil {
		t.Fatal(err)
	}
	minutes(3)
	if got := asked(); got != 2 {
		t.Errorf("web2's agent was asked %d times once the look changed, not twice", got)
	}

	// web2 is upgraded.
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, web2)
		if err != nil {
			return err
		}
		var st ServerStatus
		if err := json.Unmarshal(r.Status, &st); err != nil {
			return err
		}
		st.Version = "v9.9.9"
		return tx.UpdateStatus(ctx, web2, modulestest.JSON(t, st))
	}); err != nil {
		t.Fatal(err)
	}
	minutes(2)
	if got := asked(); got != 3 || machine.EdgeLook() != newer {
		t.Errorf("after web2's upgrade its agent was asked %d times in all and its edge has %q", got, machine.EdgeLook())
	}

	newest := strings.Replace(look, "Acme Hosting", "Acme Edge", 1)
	machine.FailNext("edge.set-look", "look", errors.New("the edge didn't answer in time"))
	if err := panel.SetLook(ctx, newest); err != nil {
		t.Fatal(err)
	}
	minutes(2)
	if got := asked(); got != 5 || machine.EdgeLook() != newest {
		t.Errorf("after a failure that isn't a refusal web2's agent was asked %d times in all and its edge has %q", got, machine.EdgeLook())
	}
}

// siteOnThePanel makes an account with a page and a website on the panel's
// own server, reconciled, which the panel's edge serves.
func siteOnThePanel(t *testing.T, e *modulestest.Env) (store.Scope, store.ID) {
	t.Helper()
	ctx := t.Context()
	scope, _ := accountWithPage(t, e, "# v1\n")
	site := store.NewID(siteKind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: site, Kind: siteKind.Name(), Scope: scope}, Spec: modulestest.JSON(t, pageSpec{Name: "blog.example.com"})})
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Runner.Reconcile(ctx, site, nil); err != nil {
		t.Fatal(err)
	}
	if got := edgeOwners(t, e.Services.Edge); !slices.Equal(got, []store.ID{site}) {
		t.Fatalf("the panel's edge serves %v", got)
	}
	return scope, site
}

// Failing the panel's server over to web2 has web2's edge serve its
// website rather than the panel's, and failing back the panel's again,
// with web2's left without it.
func TestSiteServedByTheStandbyAfterFailover(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwoWith(t, nil, nil, newSitesModule())
	e.TurnOn(t, "web")
	panelEdge := e.Services.Edge
	_, site := siteOnThePanel(t, e)
	e.MustApply(t, changeset.Request{Title: "Pair the panel's server with web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Standby.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, StandbySpec{Name: "panel-standby", Standby: web2, Paused: true}),
	}}})
	pairs, _, err := Standby.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(pairs) != 1 {
		t.Fatalf("pairs = %v, %v", pairs, err)
	}
	pair := pairs[0].ID
	if err := m.copyStandby(ctx, pair, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.failover(ctx, pair, nil); err != nil {
		t.Fatal(err)
	}
	if got := simOwners(machine); !slices.Equal(got, []store.ID{site}) {
		t.Errorf("web2's edge serves %v after failing over", got)
	}
	// The panel's server still answers, so its edge stops serving the site.
	if got := edgeOwners(t, panelEdge); len(got) != 0 {
		t.Errorf("the panel's edge serves %v after failing over", got)
	}
	if err := m.failback(ctx, pair, nil); err != nil {
		t.Fatal(err)
	}
	if got := simOwners(machine); len(got) != 0 {
		t.Errorf("web2's edge serves %v after failing back", got)
	}
	if got := edgeOwners(t, panelEdge); !slices.Equal(got, []store.ID{site}) {
		t.Errorf("the panel's edge serves %v after failing back", got)
	}
}
