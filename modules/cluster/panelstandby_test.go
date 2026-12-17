package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The standby panel ships the replica and the panel's secrets to web2
// every time, and the panel's key once, sealed there under a name of its
// own beside web2's own panel's key; removing the standby panel takes all
// of it off web2.
func TestShipPanel(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	panel, standby := e.Machine.Backend().Files, machine.Backend().Files
	web2Agent := agent.NewLocal(machine.Backend(), nil)
	seal := func(c agent.Client, name string, key []byte) {
		t.Helper()
		if _, err := agent.SealCredential.Call(ctx, c, agent.SealCredentialInput{Name: name, Value: key}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	unseal := func(c agent.Client, name string) []byte {
		t.Helper()
		v, err := agent.UnsealCredential.Call(ctx, c, agent.CredentialInput{Name: name}, agent.CallOptions{})
		if err != nil {
			t.Fatalf("credential %s: %v", name, err)
		}
		return v.Value
	}

	key, ownKey, staleKey := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{3}, 32)
	seal(e.Services.Agent, system.SecretsCredential, key)
	seal(web2Agent, system.SecretsCredential, ownKey)
	// web2 stood by for another panel before.
	seal(web2Agent, KeyCredential, staleKey)
	secrets := system.StateDir + "/secrets"
	replica := panelReplica(system.StateDir)
	mkdirs(t, panel, replica+"/ltx", system.Owner{})
	mkdirs(t, panel, secrets+"/acct_1", system.Owner{})
	write(t, panel, replica+"/ltx/0001.ltx", "replica", 0o600, system.Owner{})
	write(t, panel, secrets+"/key-check", "check", 0o600, system.Owner{})
	write(t, panel, secrets+"/acct_1/password", "v1", 0o600, system.Owner{})
	mkdirs(t, standby, secrets, system.Owner{})
	write(t, standby, secrets+"/key-check", "web2's own", 0o600, system.Owner{})
	// Litestream is already on web2, so shipping doesn't download it.
	mkdirs(t, standby, LitestreamDir(), system.Owner{})
	write(t, standby, LitestreamBinary(), "litestream", 0o755, system.Owner{})

	id := store.NewID(PanelStandby.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: id, Kind: PanelStandby.Name(), Scope: store.ServerScope()}, Spec: modulestest.JSON(t, PanelStandbySpec{Server: web2}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if !litestreamRuns(t, e) {
		t.Fatal("Litestream doesn't run on the panel's server")
	}

	m.shipPanel(ctx)
	ps, err := PanelStandby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if ps.Status.Error != "" || ps.Status.Shipped == nil || ps.Status.Bytes == 0 || !ps.Status.KeyCopied || ps.Status.KeyServer != web2 {
		t.Fatalf("after shipping: %+v", ps.Status)
	}
	if got := read(t, standby, ReplicaDir+"/ltx/0001.ltx"); got != "replica" {
		t.Errorf("the replica on web2 holds %q", got)
	}
	if got := read(t, standby, SecretsDir+"/acct_1/password"); got != "v1" {
		t.Errorf("the secrets on web2 hold %q", got)
	}
	if got := read(t, standby, secrets+"/key-check"); got != "web2's own" {
		t.Errorf("web2's own panel's secrets were overwritten: %q", got)
	}
	if got := unseal(web2Agent, KeyCredential); !bytes.Equal(got, key) {
		t.Errorf("web2 keeps %x for the panel's key, want the panel's", got)
	}
	if got := unseal(web2Agent, system.SecretsCredential); !bytes.Equal(got, ownKey) {
		t.Errorf("web2's own panel's key became %x", got)
	}

	// Litestream's service that stopped and stays down, which systemd
	// would have started again, makes the standby panel say so; once it
	// runs again the next shipment clears that.
	e.Machine.CrashUnit(LitestreamUnit)
	m.shipPanel(ctx)
	if ps, err := PanelStandby.Get(ctx, e.Store, id); err != nil || ps.Status.Error != "" {
		t.Errorf("Litestream down a moment: %+v, %v; want nothing said yet", ps.Status, err)
	}
	m.litestreamMu.Lock()
	m.litestreamDown = time.Now().Add(-3 * time.Minute)
	m.litestreamMu.Unlock()
	m.shipPanel(ctx)
	if ps, err := PanelStandby.Get(ctx, e.Store, id); err != nil || ps.Status.Phase != store.PhaseDegraded || !strings.Contains(ps.Status.Error, "Litestream isn't running") {
		t.Errorf("Litestream down three minutes: %+v, %v", ps.Status, err)
	}
	if _, err := agent.StartUnit.Call(ctx, e.Services.Agent, agent.UnitInput{Name: LitestreamUnit}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	m.shipPanel(ctx)
	if ps, err := PanelStandby.Get(ctx, e.Store, id); err != nil || ps.Status.Error != "" || ps.Status.Phase != store.PhaseReady {
		t.Errorf("Litestream running again: %+v, %v", ps.Status, err)
	}

	// A secret that changes reaches web2 with the next shipment, and of
	// the replica only the files Litestream added: one web2 has, of the
	// same size, isn't sent again.
	write(t, panel, secrets+"/acct_1/password", "v2", 0o600, system.Owner{})
	write(t, standby, ReplicaDir+"/ltx/0001.ltx", "REPLICA", 0o600, system.Owner{})
	write(t, panel, replica+"/ltx/0002.ltx", "more", 0o600, system.Owner{})
	m.shipPanel(ctx)
	if got := read(t, standby, SecretsDir+"/acct_1/password"); got != "v2" {
		t.Errorf("after the secret changed web2 holds %q", got)
	}
	if got := read(t, standby, ReplicaDir+"/ltx/0001.ltx"); got != "REPLICA" {
		t.Errorf("a file of the replica web2 had was sent again: %q", got)
	}
	if got := read(t, standby, ReplicaDir+"/ltx/0002.ltx"); got != "more" {
		t.Errorf("a new file of the replica on web2 holds %q", got)
	}
	// What Litestream deletes goes from web2 too, here at once with Ship
	// now.
	if err := panel.Remove(ctx, replica+"/ltx/0001.ltx"); err != nil {
		t.Fatal(err)
	}
	write(t, panel, replica+"/ltx/0003.ltx", "now", 0o600, system.Owner{})
	e.MustApply(t, changeset.Request{Title: "Ship the panel's replica now", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: PanelStandby.Name(), ID: id, Action: "ship",
	}}})
	if _, err := standby.Stat(ctx, ReplicaDir+"/ltx/0001.ltx"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a file Litestream deleted is still on web2: %v", err)
	}
	if got := read(t, standby, ReplicaDir+"/ltx/0003.ltx"); got != "now" {
		t.Errorf("Ship now left web2 with %q", got)
	}

	ps, err = PanelStandby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Remove the standby panel", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: PanelStandby.Name(), ID: id, Revision: ps.Revision,
	}}})
	if _, err := standby.Stat(ctx, path.Dir(ReplicaDir)); err == nil {
		t.Error("the replica and the secrets stayed on web2")
	}
	if _, err := agent.UnsealCredential.Call(ctx, web2Agent, agent.CredentialInput{Name: KeyCredential}, agent.CallOptions{}); !agent.ErrNotFound.Is(err) {
		t.Errorf("the panel's key on web2 after removing the standby panel: %v", err)
	}
	if got := unseal(web2Agent, system.SecretsCredential); !bytes.Equal(got, ownKey) {
		t.Errorf("web2's own panel's key became %x", got)
	}
	if _, err := e.Machine.Backend().Units.ReadUnit(ctx, LitestreamUnit); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("Litestream's service stayed on the panel's server: %v", err)
	}
	if _, err := panel.Stat(ctx, litestreamConfigPath(system.StateDir)); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("Litestream's configuration stayed on the panel's server: %v", err)
	}
}

// litestreamRuns reports whether Litestream's service runs on the panel's
// server, as the panel's user.
func litestreamRuns(t *testing.T, e *modulestest.Env) bool {
	t.Helper()
	backend := e.Machine.Backend()
	st, err := backend.Units.Status(t.Context(), LitestreamUnit)
	if err != nil || !st.Active() {
		return false
	}
	procs, err := backend.Processes.List(t.Context())
	procs = slices.DeleteFunc(procs, func(p system.Process) bool { return p.Unit != LitestreamUnit })
	return err == nil && len(procs) == 1 && procs[0].User == panelUser
}

// On a standby that promoting made the panel, the standby panel restored
// with the database names this very server: once the panel starts there it
// ships nothing more to it and says so, until it names another server.
func TestPromotedPanel(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	panel, standby := e.Machine.Backend().Files, machine.Backend().Files
	replica := panelReplica(system.StateDir)
	mkdirs(t, panel, replica+"/ltx", system.Owner{})
	write(t, panel, replica+"/ltx/0001.ltx", "replica", 0o600, system.Owner{})
	id := store.NewID(PanelStandby.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: id, Kind: PanelStandby.Name(), Scope: store.ServerScope()}, Spec: modulestest.JSON(t, PanelStandbySpec{Server: web2}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	// The panel's server runs Litestream for it.
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if ps, err := PanelStandby.Get(ctx, e.Store, id); err != nil || ps.Status.Phase == store.PhaseFailed || ps.Status.Version != litestreamRelease.Version {
		t.Fatalf("the standby panel's reconcile: %+v, %v", ps.Status, err)
	}
	if got := read(t, panel, litestreamConfigPath(system.StateDir)); !strings.Contains(got, `"`+replica+`"`) {
		t.Errorf("Litestream's configuration doesn't stream into %s:\n%s", replica, got)
	}
	// Litestream runs as the panel's user, which writes the replica.
	if info, err := panel.Stat(ctx, replica); err != nil || info.Owner != panelUser {
		t.Errorf("the replica's directory: %+v, %v", info, err)
	}
	if !litestreamRuns(t, e) {
		t.Error("Litestream doesn't run on the panel's server")
	}
	// Litestream is already on web2, so shipping there wouldn't download it.
	mkdirs(t, standby, LitestreamDir(), system.Owner{})
	write(t, standby, LitestreamBinary(), "litestream", 0o755, system.Owner{})
	marker := system.StateDir + "/" + PromotedFile
	write(t, panel, marker, "2026-11-16T23:00:00Z\n", 0o600, system.Owner{})

	m.promotedPanel(ctx)
	ps, err := PanelStandby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if ps.Status.PromotedServer != web2 || ps.Status.Phase != store.PhaseDegraded || !strings.Contains(ps.Status.Message, "2026-11-16T23:00:00Z") {
		t.Fatalf("after starting on the promoted standby: %+v", ps.Status)
	}
	if _, err := panel.Stat(ctx, marker); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the note is still there: %v", err)
	}
	m.shipPanel(ctx)
	if _, err := standby.Stat(ctx, ReplicaDir); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the replica was shipped to the server that is the panel now: %v", err)
	}
	// Nor does Ship now, which says why.
	if _, err := e.Submit(t, changeset.Request{Title: "Ship the panel's replica now", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: PanelStandby.Name(), ID: id, Action: "ship",
	}}}); !ErrPanelPromoted.Is(err) {
		t.Errorf("Ship now on the standby panel naming the panel: %v", err)
	}
	if promotedHere(PanelStandbySpec{Server: "srv_other"}, ps.Status) {
		t.Error("a standby panel naming another server would still ship nothing")
	}

	// Once it names a server that isn't the panel, it ships again.
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		st := ps.Status
		st.PromotedServer = "srv_lost"
		return tx.UpdateStatus(ctx, id, modulestest.JSON(t, st))
	}); err != nil {
		t.Fatal(err)
	}
	m.shipPanel(ctx)
	if _, err := standby.Stat(ctx, ReplicaDir+"/ltx/0001.ltx"); err != nil {
		ps, _ := PanelStandby.Get(ctx, e.Store, id)
		t.Fatalf("the replica didn't reach web2: %v; the standby panel shows %+v", err, ps.Status)
	}
	if got := read(t, standby, ReplicaDir+"/ltx/0001.ltx"); got != "replica" {
		t.Errorf("the replica on web2 holds %q", got)
	}
}

// compacting is an agent whose files Litestream deletes between a listing
// and their download.
type compacting struct {
	*agent.Local
	before func(path string)
}

func (c compacting) Download(ctx context.Context, p string, w io.Writer) error {
	c.before(p)
	return c.Local.Download(ctx, p, w)
}

// A replica file Litestream compacts away while it ships is left out, and
// goes from the standby too, rather than failing the shipment.
func TestShipReplicaSkipsCompacted(t *testing.T) {
	ctx := t.Context()
	e, _, _, machine := clusterOfTwo(t)
	panel, standby := e.Machine.Backend().Files, machine.Backend().Files
	src, dst := "/var/lib/racksail/replica", ReplicaDir
	mkdirs(t, panel, src+"/ltx/0", system.Owner{})
	write(t, panel, src+"/ltx/0/1-1.ltx", "one", 0o600, system.Owner{})
	write(t, panel, src+"/ltx/0/2-2.ltx", "two", 0o600, system.Owner{})
	mkdirs(t, standby, dst+"/ltx/0", system.Owner{})
	write(t, standby, dst+"/ltx/0/2-2.ltx", "2", 0o600, system.Owner{})
	from := compacting{Local: agent.NewLocal(e.Machine.Backend(), nil), before: func(p string) {
		if strings.HasSuffix(p, "/2-2.ltx") {
			_ = panel.Remove(ctx, p)
		}
	}}
	sent, err := shipReplica(ctx, from, agent.NewLocal(machine.Backend(), nil), src, dst, "panelstandby_test")
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, standby, dst+"/ltx/0/1-1.ltx"); got != "one" || sent != 3 {
		t.Errorf("web2 got %q, %d bytes sent", got, sent)
	}
	if _, err := standby.Stat(ctx, dst+"/ltx/0/2-2.ltx"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a file compacted away is still on web2: %v", err)
	}
}

// A standby panel goes only on a joined server of the cluster: not on one
// still waiting to join, nor on one that isn't there.
func TestPanelStandbyNeedsJoinedServer(t *testing.T) {
	e, _ := apiEnv(t)
	waiting := storeServer(t, e, ServerSpec{Name: "web3", Address: "10.0.0.13", Roles: []string{RoleWeb}}, false)
	joined := storeServer(t, e, ServerSpec{Name: "web2", Address: "10.0.0.12", Roles: []string{RoleWeb}}, true)
	gone := store.NewID(Server.Info().Prefix)
	for server, ok := range map[store.ID]bool{waiting: false, gone: false, joined: true} {
		_, err := e.Submit(t, changeset.Request{Title: "Set up a standby panel", DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: PanelStandby.Name(), Scope: store.ServerScope(),
			Spec: modulestest.JSON(t, PanelStandbySpec{Server: server}),
		}}})
		if ok != (err == nil) || (!ok && !ErrNoServer.Is(err)) {
			t.Errorf("a standby panel on %s: %v", server, err)
		}
	}
}

// racksail dev keeps the panel's state in its data directory, where the
// agent writes nothing, so the standby panel's replica and Litestream's
// configuration go in the platform's state directory all the same, and
// setting one up there works. Litestream's service, which the agent
// renders from typed input alone, streams the platform's database, where
// an installed panel keeps it.
func TestPanelStandbyInDev(t *testing.T) {
	ctx := t.Context()
	e, _, web2, _ := clusterOfTwo(t)
	e.Services.Config.Paths.State = "/home/dev/racksail/devdata/state"
	id := store.NewID(PanelStandby.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: id, Kind: PanelStandby.Name(), Scope: store.ServerScope()}, Spec: modulestest.JSON(t, PanelStandbySpec{Server: web2}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	ps, err := PanelStandby.Get(ctx, e.Store, id)
	if err != nil || ps.Status.Phase == store.PhaseFailed || ps.Status.Version != litestreamRelease.Version {
		t.Fatalf("the standby panel in racksail dev: %+v, %v", ps.Status, err)
	}
	panel := e.Machine.Backend().Files
	got := read(t, panel, litestreamConfigPath(system.StateDir))
	if !strings.Contains(got, `"`+panelReplica(system.StateDir)+`"`) || !strings.Contains(got, `"/var/lib/racksail/state.db"`) {
		t.Errorf("Litestream's configuration in racksail dev:\n%s", got)
	}
}

// older is the agent of a server that isn't upgraded since the panel was: the
// Racksail there has another release of everything.
type older struct{ *agent.Local }

func (o older) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if op == agent.InstallArchive.Name() {
		return nil, agent.ErrInvalidInput.New("op", op, "reason", "only an archive Racksail pins for it is unpacked there")
	}
	return o.Local.Call(ctx, op, input, opts)
}

// A standby is upgraded after the panel. In between it keeps the Litestream
// it has, which promoting it restores with, so the replica still goes there.
// One that has none yet waits for its upgrade.
func TestLitestreamOnAnOlderStandby(t *testing.T) {
	ctx := t.Context()
	machine := sim.New(sim.Options{Hostname: "web2"})
	web2 := older{agent.NewLocal(machine.Backend(), nil)}
	srv := &store.Object[ServerSpec, ServerStatus]{Spec: ServerSpec{Name: "web2"}, Status: ServerStatus{Arch: "amd64", Version: "1.2.0"}}
	err := putLitestream(ctx, web2, srv, "panelstandby_test")
	if !ErrSkew.Is(err) || !strings.Contains(err.Error(), "web2 runs Racksail 1.2.0") || !strings.Contains(err.Error(), "upgrade it first") {
		t.Errorf("without a Litestream there: %v", err)
	}
	before := path.Dir(LitestreamDir()) + "/0.5.1"
	mkdirs(t, machine.Backend().Files, before, system.Owner{})
	write(t, machine.Backend().Files, before+"/litestream", "litestream", 0o755, system.Owner{})
	if err := putLitestream(ctx, web2, srv, "panelstandby_test"); err != nil {
		t.Errorf("with the Litestream it has: %v", err)
	}
	// Once it's upgraded, it gets the panel's.
	if err := putLitestream(ctx, web2.Local, srv, "panelstandby_test"); err != nil {
		t.Fatal(err)
	}
	if _, err := machine.Backend().Files.Stat(ctx, LitestreamDir()); err != nil {
		t.Errorf("the panel's Litestream isn't on web2: %v", err)
	}
}
