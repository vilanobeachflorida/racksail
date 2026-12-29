package stick_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/stick"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/usb"
	"github.com/vilanobeachflorida/racksail/modules/storage"
)

// panel is a panel with the storage module on a simulated server.
type panel struct {
	*modulestest.Env
	t       *testing.T
	service *stick.Service
	images  *releases
	copier  *capabilitiestest.PanelCopies
	// state is the panel's state directory.
	state string
	// broken is what is wrong with the panel itself.
	broken error
	now    time.Time
	// asked counts how often the service asked what the server is.
	asked atomic.Int32
	// under is what a restart breaks into.
	under []system.Effect
}

// stops checks that something that restarts the server names what that
// breaks into, and is refused before anyone confirms it while the server's
// packages change.
func (p *panel) stops(action string, input any) {
	p.t.Helper()
	p.under = []system.Effect{{Type: system.EffectProcess, Action: "interrupt", Target: "Build the parity of the pool media"}}
	defer func() { p.under = nil }()
	preview := changeset.Request{DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: stick.Kind.Name(), ID: p.sticks()[0].ID, Action: action, Input: modulestest.JSON(p.t, input),
	}}}
	cs, err := p.Submit(p.t, preview)
	if err != nil || !slices.ContainsFunc(cs.Effects, func(e system.Effect) bool { return e.Action == "interrupt" && e.Target == p.under[0].Target }) {
		p.t.Errorf("the preview of %s: %+v (%v)", action, cs, err)
	}
	p.Machine.SetPackagesChanging(true)
	defer p.Machine.SetPackagesChanging(false)
	if cs, err := p.Submit(p.t, preview); !agent.ErrPackagesChanging.Is(err) {
		p.t.Errorf("%s while packages change: %+v (%v)", action, cs, err)
	}
}

func newPanel(t *testing.T, server sim.Options) *panel {
	t.Helper()
	p := &panel{t: t, images: &releases{t: t}, copier: capabilitiestest.NewPanelCopies("1a2b-3c4d", "of this server"), state: t.TempDir(), now: time.Now()}
	p.Env = modulestest.New(t, modulestest.Options{
		Machine: sim.New(server), Kinds: []store.Kind{stick.Kind},
		Capabilities: map[string][]capabilities.Provision{"backups": {capabilities.PanelCopies.Provide(p.copier)}},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			p.service = stick.New(stick.Options{
				OnStick: server.Stick, Store: svc.Store, Agent: svc.Agent, Capabilities: svc.Capabilities, Events: svc.Events, Audit: svc.Audit,
				Facts: func(ctx context.Context) (system.MachineFacts, error) {
					p.asked.Add(1)
					return agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
				},
				Submit: func(ctx context.Context, req changeset.Request) (*changeset.ChangeSet, error) {
					return svc.Pipeline.Submit(ctx, req)
				},
				HashPassword: installer.HashPassword, Images: p.images, Healthy: func(context.Context) error { return p.broken },
				StateDir: p.state, Now: func() time.Time { return p.now },
				Interrupts: func(context.Context, store.Reader) ([]system.Effect, error) { return p.under, nil },
			})
			return []reconcile.Reconciler{p.service.Reconciler()}
		},
	}, storage.New())
	p.copier.NoKey = errKey.New()
	if err := p.service.Boot(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.Settle(t)
	p.look()
	return p
}

// look has the panel look at the stick now.
func (p *panel) look() {
	p.t.Helper()
	if err := p.service.Refresh(p.t.Context()); err != nil {
		p.t.Fatal(err)
	}
}

func (p *panel) sticks() []*store.Object[stick.USBStickSpec, stick.USBStickStatus] {
	p.t.Helper()
	list, _, err := stick.Kind.List(p.t.Context(), p.Store, store.Query{})
	if err != nil {
		p.t.Fatal(err)
	}
	return list
}

// said lists the stick's events so far.
func (p *panel) said() []string {
	p.t.Helper()
	list, _, err := p.Events.QueryEvents(p.t.Context(), events.Query{Limit: 1000})
	if err != nil {
		p.t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		if name, ok := strings.CutPrefix(e.Type, "core.usb_stick."); ok && !slices.Contains([]string{"created", "updated", "deleted", "reconciled"}, name) {
			out = append(out, name)
		}
	}
	return out
}

// inbox lists the codes of what the stick puts in the inbox.
func (p *panel) inbox() []string {
	p.t.Helper()
	items, err := p.service.Items(p.t.Context(), inbox.Query{Now: time.Now()})
	if err != nil {
		p.t.Fatal(err)
	}
	var out []string
	for _, i := range items {
		out = append(out, i.Code)
	}
	return out
}

func (p *panel) usePool(pool store.ID) (*changeset.ChangeSet, error) {
	p.t.Helper()
	return p.act("use_pool", stick.UsePoolInput{Pool: pool})
}

func (p *panel) makePool(spec storage.PoolSpec) store.ID {
	p.t.Helper()
	id := store.NewID(storage.Pool.Info().Prefix)
	p.MustApply(p.t, changeset.Request{Title: "Make " + spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: storage.Pool.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(p.t, spec), Confirm: spec.Name,
	}}})
	return id
}

// The server's data goes to the pool someone chooses, and to no pool that
// can't have it.
func TestUsePool(t *testing.T) {
	p := newPanel(t, sim.Options{Stick: true})
	if st := p.sticks()[0].Status; st.Data != stick.DataMemory || !st.Present || st.Image == "" || st.Pool != "" {
		t.Fatalf("a new server's stick: %+v", st)
	}
	if got := p.inbox(); !slices.Equal(got, []string{"usb_stick_no_pool"}) {
		t.Errorf("the inbox has %v", got)
	}
	if _, err := p.service.Pools(t.Context()); !stick.ErrNoStorage.Is(err) {
		t.Errorf("pools without the storage module: %v", err)
	}
	if _, err := p.usePool(store.NewID("pool")); !stick.ErrNoStorage.Is(err) {
		t.Errorf("moving without the storage module: %v", err)
	}
	p.TurnOn(t, "storage")
	if _, err := p.usePool(store.NewID("pool")); !stick.ErrNoPool.Is(err) {
		t.Errorf("moving to a pool that isn't there: %v", err)
	}
	if _, err := p.usePool(""); !i18n.ErrInvalid.Is(err) {
		t.Errorf("moving to no pool: %v", err)
	}

	array := p.makePool(storage.PoolSpec{Name: "array", Type: storage.TypeParity, Disks: []storage.PoolDisk{
		{Serial: "H0001", Role: storage.RoleData, Slot: "d1"}, {Serial: "H0002", Role: storage.RoleData, Slot: "d2"},
	}})
	if _, err := p.usePool(array); !storage.ErrDataJoined.Is(err) {
		t.Errorf("moving to disks side by side: %v", err)
	}
	pools, err := p.service.Pools(t.Context())
	if err != nil || len(pools) != 1 || pools[0].Usable || pools[0].Problem == nil || pools[0].Problem.Code != "storage.server_data_joined" || pools[0].Problem.Params["pool"] != "array" {
		t.Fatalf("the pools: %+v (%v)", pools, err)
	}
	p.MustApply(t, changeset.Request{Title: "Delete array", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: storage.Pool.Name(), ID: array, Confirm: "array"}}})

	tank := p.makePool(storage.PoolSpec{Name: "tank", Type: storage.TypeBtrfs, Layout: "raid1", Disks: []storage.PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	p.stops("use_pool", stick.UsePoolInput{Pool: tank})
	cs, err := p.usePool(tank)
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("moving to tank: %+v (%v)", cs, err)
	}
	p.look()
	if st := p.sticks()[0].Status; st.Data != stick.DataPool || st.Pool != "tank" || st.PoolID != tank {
		t.Errorf("after the move: %+v", st)
	}
	if got := p.said(); !slices.Contains(got, "data_moved") {
		t.Errorf("nobody heard of the move: %v", got)
	}
	if got := p.inbox(); len(got) != 0 {
		t.Errorf("the inbox still has %v", got)
	}
	if _, err := p.usePool(tank); !stick.ErrSamePool.Is(err) {
		t.Errorf("moving where the data is: %v", err)
	}
}

// leave puts the data of a server that ran from another stick on a pool, as
// it is when that stick broke. version is the Racksail it had; without
// settings, they are lost.
func (p *panel) leave(pool, name, version string, settings bool) {
	p.t.Helper()
	files, data := p.Machine.Backend().Files, "/mnt/racksail/"+pool+"/"+usb.DataFolder
	write := func(name string, content []byte) {
		p.t.Helper()
		if err := files.WriteFile(p.t.Context(), data+"/"+name, content, 0o600, system.Owner{}); err != nil {
			p.t.Fatal(err)
		}
	}
	for _, dir := range []string{data, data + "/settings"} {
		if err := files.Mkdir(p.t.Context(), dir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			p.t.Fatal(err)
		}
	}
	write("versions.json", []byte(`{"database": "`+version+`"}`))
	if !settings {
		return
	}
	cfg, err := usb.Config{Admin: "anna", Pool: &usb.Pool{Name: pool, Type: usb.PoolBtrfs, FSType: "btrfs", UUID: "0c3f5a6e-1111-4222-8333-444455556666"}}.Encode()
	if err != nil {
		p.t.Fatal(err)
	}
	packed, err := usb.Pack([]usb.Entry{{Path: "/etc/hostname", Mode: 0o644, Data: []byte(name + "\n")}, {Path: usb.ConfigFile, Mode: 0o644, Data: cfg}})
	if err != nil {
		p.t.Fatal(err)
	}
	write("settings/"+usb.Named(3, packed), packed)
}

// A new stick takes the place of one that broke: the server whose data is on
// a pool comes back, or a new one begins beside its data.
func TestBringBack(t *testing.T) {
	for _, tt := range []struct {
		name string
		// version is what the server had, and settings whether they are there.
		version  string
		settings bool
		refused  i18n.Code
	}{
		{"works", "1.0.0", true, ""},
		{"newer", "99.0.0", true, "stick.server_newer"},
		{"damaged", "1.0.0", false, "stick.server_damaged"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newPanel(t, sim.Options{Stick: true})
			p.TurnOn(t, "storage")
			tank := p.makePool(storage.PoolSpec{Name: "tank", Type: storage.TypeBtrfs, Layout: "raid1", Disks: []storage.PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
			bring := func() (*changeset.ChangeSet, error) {
				return p.act("bring_back", stick.BringBackInput{Pool: tank})
			}
			if _, err := bring(); !stick.ErrNoServer.Is(err) {
				t.Errorf("bringing nobody back: %v", err)
			}
			p.leave("tank", "nas", tt.version, tt.settings)
			pools, err := p.service.Pools(t.Context())
			if err != nil || len(pools) != 1 || pools[0].Server == nil || pools[0].Usable || pools[0].Problem == nil || pools[0].Problem.Code != "stick.other_server" {
				t.Fatalf("the pools: %+v (%v)", pools, err)
			}
			if tt.settings && pools[0].Server.Name != "nas" {
				t.Errorf("the pool has the data of %+v", pools[0].Server)
			}
			if _, err := p.usePool(tank); !stick.ErrOther.Is(err) {
				t.Errorf("taking the place of another server: %v", err)
			}

			if tt.refused == "" {
				p.stops("bring_back", stick.BringBackInput{Pool: tank})
			}
			cs, err := bring()
			if tt.refused != "" {
				if e := i18n.From(err); err == nil || e.Code != tt.refused {
					t.Errorf("bringing it back: %v", err)
				}
				// A new server can begin all the same.
				cs, err := p.act("use_pool", stick.UsePoolInput{Pool: tank, Instead: true})
				if err != nil || cs.State != changeset.StateApplied {
					t.Fatalf("beginning beside it: %+v (%v)", cs, err)
				}
				p.look()
				if st := p.sticks()[0].Status; st.Data != stick.DataPool || st.Pool != "tank" {
					t.Errorf("after the move: %+v", st)
				}
				return
			}
			if err != nil || cs.State != changeset.StateApplied {
				t.Fatalf("bringing it back: %+v (%v)", cs, err)
			}
			p.Machine.Reboot()
			p.look()
			if st := p.sticks()[0].Status; st.Data != stick.DataPool || st.Pool != "tank" || st.Admin != "anna" {
				t.Errorf("the next start: %+v", st)
			}
			if _, err := bring(); !stick.ErrHasData.Is(err) {
				t.Errorf("bringing it back again: %v", err)
			}
		})
	}
}

// A move that didn't work says why, until the next one.
func TestAMoveThatFailed(t *testing.T) {
	p := newPanel(t, sim.Options{Stick: true})
	state, err := json.Marshal(usb.State{Phase: usb.PhaseNew, Stick: "4A1B-22C3", Image: "1.0.0+20261215", MoveProblem: "the pool tank is full"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Machine.Backend().Files.WriteFile(t.Context(), system.StickStateFile, state, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	p.look()
	p.look()
	if got := p.said(); !slices.Equal(got, []string{"move_failed"}) {
		t.Errorf("the events: %v", got)
	}
	items, err := p.service.Items(t.Context(), inbox.Query{Now: time.Now()})
	if err != nil || len(items) != 2 || items[1].Code != "usb_stick_move_failed" || items[1].Params["reason"] != "the pool tank is full" {
		t.Errorf("the inbox: %+v (%v)", items, err)
	}
}

// People hear once that the stick is gone, and that it's back.
func TestAStickThatIsPulledOut(t *testing.T) {
	p := newPanel(t, sim.Options{Stick: true})
	p.Machine.PullStick(true)
	p.look()
	p.look()
	if got := p.said(); !slices.Equal(got, []string{"missing"}) {
		t.Errorf("the events: %v", got)
	}
	if got := p.inbox(); !slices.Contains(got, "usb_stick_missing") {
		t.Errorf("the inbox: %v", got)
	}
	// The server wouldn't start again without it.
	if err := p.service.CanStart(t.Context()); !stick.ErrAway.Is(err) {
		t.Errorf("starting again without the stick: %v", err)
	}
	// What changes meanwhile waits for it.
	if err := p.service.SetLogin(t.Context(), p.Admin, stick.ServerLogin{Username: "anna", Password: "correct horse battery"}, false); err != nil {
		t.Fatal(err)
	}
	p.Machine.PullStick(false)
	p.look()
	if st := p.sticks()[0].Status; !st.Present {
		t.Errorf("the stick is plugged in, and the panel has %+v", st)
	}
	if err := p.service.CanStart(t.Context()); err != nil {
		t.Errorf("starting again with the stick: %v", err)
	}
	p.look()
	got := p.said()
	slices.Sort(got)
	if !slices.Equal(got, []string{"back", "missing"}) {
		t.Errorf("the events: %v", got)
	}
}

// The administrator's login is checked like any other, and its password
// shows nowhere.
func TestSetLogin(t *testing.T) {
	const password = "correct horse battery"
	p := newPanel(t, sim.Options{Stick: true})
	ctx := t.Context()
	for _, c := range []struct {
		name  string
		login stick.ServerLogin
		want  *i18n.Def
	}{
		{"nothing to sign in with", stick.ServerLogin{Username: "anna"}, stick.ErrLogin},
		{"a weak password", stick.ServerLogin{Username: "anna", Password: "anna"}, i18n.ErrInvalid},
	} {
		if err := p.service.SetLogin(ctx, p.Admin, c.login, false); !c.want.Is(err) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if err := p.service.SetLogin(ctx, p.Admin, stick.ServerLogin{Username: "anna", Password: password}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Machine.Backend().Users.LookupUser(ctx, "anna"); err == nil {
		t.Fatal("a dry run made the login")
	}
	if err := p.service.SetLogin(ctx, p.Admin, stick.ServerLogin{Username: "anna", Password: password}, false); err != nil {
		t.Fatal(err)
	}
	if got := p.sticks()[0].Status.Admin; got != "anna" {
		t.Errorf("the administrator is %q", got)
	}
	hash := p.Machine.PasswordHash("anna")
	if !strings.HasPrefix(hash, "$y$") {
		t.Errorf("the login's password is kept as %q", hash)
	}
	trail, _, err := p.Events.QueryAudit(ctx, events.Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	set := 0
	for _, r := range trail {
		if r.Action == "core.usb_stick.set_login" && r.Actor.ID == p.Admin.ID && r.Outcome == events.OutcomeSuccess {
			set++
		}
	}
	if set != 1 {
		t.Errorf("the audit log has %d records of it, want 1", set)
	}
	everything, err := json.Marshal([]any{trail, p.sticks(), p.said()})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(everything), password) || strings.Contains(string(everything), hash) {
		t.Error("the password or its hash shows")
	}
}

// A server with a system disk has no stick to look after, which takes it no
// questions to the agent, and settings that came from one that has lose it.
func TestAnInstalledServer(t *testing.T) {
	p := newPanel(t, sim.Options{})
	if list := p.sticks(); len(list) != 0 {
		t.Fatalf("it looks after %d sticks", len(list))
	}
	if _, err := p.service.Pools(t.Context()); !stick.ErrNoStick.Is(err) {
		t.Errorf("its pools for the server's data: %v", err)
	}
	if err := p.service.SetLogin(t.Context(), p.Admin, stick.ServerLogin{Username: "anna", Password: "correct horse battery"}, false); !stick.ErrNoStick.Is(err) {
		t.Errorf("setting the login: %v", err)
	}
	if got := p.inbox(); len(got) != 0 {
		t.Errorf("the inbox has %v", got)
	}
	if err := p.service.CanStart(t.Context()); err != nil {
		t.Errorf("starting again, for which it needs no stick: %v", err)
	}

	if err := p.Store.Write(t.Context(), store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(t.Context(), &store.Resource{Meta: store.Meta{ID: store.NewID("usb"), Kind: stick.Kind.Name(), Scope: store.ServerScope()}, Spec: json.RawMessage("{}")})
	}); err != nil {
		t.Fatal(err)
	}
	if err := p.service.Boot(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.Settle(t)
	if list := p.sticks(); len(list) != 0 {
		t.Errorf("it still looks after another server's stick: %+v", list[0])
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if p.service.Run(ctx); ctx.Err() != nil {
		t.Error("it follows a stick it doesn't have")
	}
	if n := p.asked.Load(); n != 0 {
		t.Errorf("it asked the agent %d times what the server is", n)
	}
}
