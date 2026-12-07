package modules_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// joined stands in for a cluster: the panel's own server and the others,
// each a simulated machine of its own, which can leave it.
type joined struct {
	mu       sync.Mutex
	servers  []capabilities.ClusterServer
	machines map[store.ID]*sim.Machine
	// down are the servers whose agents the panel doesn't reach.
	down map[store.ID]bool
}

func (j *joined) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]capabilities.ClusterServer{{Name: "panel", Online: true}}, j.servers...), nil
}

func (j *joined) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	m, ok := j.machines[server]
	if !ok {
		return nil, fmt.Errorf("no server %s in the cluster", server)
	}
	if j.down[server] {
		return unanswered{}, nil
	}
	return agent.NewLocal(m.Backend(), slog.New(slog.DiscardHandler)), nil
}

// setDown has the panel reach a server's agent or not.
func (j *joined) setDown(id store.ID, down bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.down == nil {
		j.down = map[store.ID]bool{}
	}
	j.down[id] = down
}

// unanswered is the agent of a server that doesn't answer, as the cluster
// gives it while the server's connections are gone.
type unanswered struct{}

func (unanswered) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	err := errors.New("dial tcp 10.0.0.12:7443: i/o timeout")
	return nil, agent.ErrUnreachable.Wrap(err, "reason", err.Error())
}

func (j *joined) Moved(ctx context.Context, resource, server store.ID) error { return nil }

// join adds a server with a machine of its own.
func (j *joined) join(name string) (store.ID, *sim.Machine) {
	j.mu.Lock()
	defer j.mu.Unlock()
	id, m := store.NewID("srv"), sim.New(sim.Options{})
	j.servers = append(j.servers, capabilities.ClusterServer{ID: id, Name: name, Address: netip.MustParseAddr("10.0.0.12"), Online: true})
	j.machines[id] = m
	return id, m
}

// leave takes a server out of the cluster.
func (j *joined) leave(id store.ID) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.servers = slices.DeleteFunc(j.servers, func(s capabilities.ClusterServer) bool { return s.ID == id })
	delete(j.machines, id)
}

// clusterEnv is a panel whose web module serves pages on web2, a server
// of its cluster, as well as on its own.
func clusterEnv(t *testing.T, web modules.Module) (*modulestest.Env, *joined, store.ID, *sim.Machine) {
	t.Helper()
	cluster := &joined{machines: map[store.ID]*sim.Machine{}}
	web2, machine := cluster.join("web2")
	e := modulestest.New(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{"cluster": {capabilities.Servers.Provide(cluster)}}}, newNet(), web)
	e.TurnOn(t, "web")
	return e, cluster, web2, machine
}

// pageOn is a new page on a server of the cluster.
func pageOn(t testing.TB, server store.ID, path, content string) changeset.Change {
	c := page(t, path, content)
	c.Server = server
	return c
}

// serverWeb is the web module stopping, starting and removing what it
// runs on the other servers of a cluster as it does on the panel's own.
type serverWeb struct{ *webModule }

func (w serverWeb) PlanServerTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	return w.PlanTransition(ctx, req)
}

func requireUnitOn(t *testing.T, m *sim.Machine, name, want string) {
	t.Helper()
	st, err := m.Backend().Units.Status(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	if st.ActiveState != want {
		t.Fatalf("%s on web2 is %s, not %s", name, st.ActiveState, want)
	}
}

func installed(t *testing.T, m *sim.Machine, name string) bool {
	t.Helper()
	pkgs, err := m.Backend().Packages.Installed(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return len(pkgs) > 0
}

func exists(m *sim.Machine, path string) bool {
	_, err := m.Backend().Files.Stat(context.Background(), path)
	return err == nil
}

func moduleStatus(t *testing.T, e *modulestest.Env, id string) modules.ModuleStatus {
	t.Helper()
	rid, _ := e.Manager.Resource(id)
	obj, err := modules.Kind.Get(context.Background(), e.Store, rid)
	if err != nil {
		t.Fatal(err)
	}
	return obj.Status
}

// A module whose resources run on another server of the cluster, and which
// can't stop them there, refuses to be turned off or removed keeping its
// data, naming them; removed with its data, its resources go from that
// server and its software is uninstalled there.
func TestTransitionsRefuseWhatRunsElsewhere(t *testing.T) {
	ctx := context.Background()
	e, _, web2, machine := clusterEnv(t, newWeb())
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{pageOn(t, web2, "index.html", "Hi")}})
	e.RequireState(t, "web", modules.StateActive)
	requireUnitOn(t, machine, "webd.service", "active")
	if !installed(t, machine, "webd") || installed(t, e.Machine, "webd") {
		t.Fatal("the page's software is installed where it runs alone")
	}
	if got := moduleStatus(t, e, "web").Servers; !slices.Equal(got, []store.ID{web2}) {
		t.Errorf("web ran something on %v", got)
	}

	for _, keep := range []bool{false, true} {
		var req changeset.Request
		var err error
		if keep {
			req, err = e.Manager.RemoveRequest(ctx, "web", "web", true)
		} else {
			req, err = e.Manager.TurnOffRequest("web")
		}
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.Submit(t, req)
		if !errors.Is(err, modules.ErrElsewhere) || !strings.Contains(i18n.From(err).Message, "page index.html on web2") {
			t.Errorf("%s: %v", req.Title, err)
		}
	}
	requireUnitOn(t, machine, "webd.service", "active")

	e.Remove(t, "web", false)
	if installed(t, machine, "webd") {
		t.Error("removing web left webd installed on web2")
	}
	if exists(machine, pagesDir+"/index.html") {
		t.Error("the page is still on web2")
	}
	if got := moduleStatus(t, e, "web").Servers; len(got) != 0 {
		t.Errorf("after removing it, web ran something on %v", got)
	}
}

// A module that stops what it runs on other servers of the cluster does so
// as it is turned off, previewing it, starts it as it is turned on, and
// removing it uninstalls its software there, the pages kept.
func TestTransitionsReachOtherServers(t *testing.T) {
	ctx := context.Background()
	e, _, web2, machine := clusterEnv(t, serverWeb{newWeb()})
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{pageOn(t, web2, "index.html", "Hi"), page(t, "about.html", "About")}})
	e.RequireState(t, "web", modules.StateActive)
	requireUnitOn(t, machine, "webd.service", "active")
	e.RequireUnit(t, "webd.service", "active")

	req, err := e.Manager.TurnOffRequest("web")
	if err != nil {
		t.Fatal(err)
	}
	req.DryRun = true
	preview, err := e.Submit(t, req)
	if err != nil {
		t.Fatal(err)
	}
	on := map[string]bool{}
	for _, eff := range preview.Effects {
		on[eff.Server+": "+string(eff.Type)+" "+eff.Action+" "+eff.Target] = true
	}
	for _, want := range []string{
		": service stop webd.service", string(web2) + ": service stop webd.service", string(web2) + ": port close tcp/443",
	} {
		if !on[want] {
			t.Errorf("the preview doesn't list %q: %v", want, on)
		}
	}

	e.TurnOff(t, "web")
	requireUnitOn(t, machine, "webd.service", "inactive")
	e.RequireUnit(t, "webd.service", "inactive")
	// The resync doesn't start it there again.
	objs, _, _ := pageKind.List(ctx, e.Store, store.Query{})
	for _, o := range objs {
		if err := e.Runner.Reconcile(ctx, o.ID, nil); err != nil {
			t.Fatal(err)
		}
	}
	requireUnitOn(t, machine, "webd.service", "inactive")

	e.TurnOn(t, "web")
	e.RequireState(t, "web", modules.StateActive)
	e.Settle(t)
	requireUnitOn(t, machine, "webd.service", "active")

	e.Remove(t, "web", true)
	if installed(t, machine, "webd") || exists(machine, pagesDir) {
		t.Error("removing web left its software or its pages' directory on web2")
	}
	if objs, _, _ := pageKind.List(ctx, e.Store, store.Query{}); len(objs) != 2 {
		t.Errorf("removing web keeping its data kept %d pages", len(objs))
	}
}

// A transition that has to run on a server the panel doesn't reach waits
// for it, after running what it does on the panel's own server: the module
// keeps its state, its status names the server, and the transition goes
// through once the server answers again.
func TestTransitionsWaitForServersThatDontAnswer(t *testing.T) {
	ctx := context.Background()
	e, cluster, web2, machine := clusterEnv(t, serverWeb{newWeb()})
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{pageOn(t, web2, "index.html", "Hi"), page(t, "about.html", "About")}})
	e.RequireState(t, "web", modules.StateActive)
	cluster.setDown(web2, true)

	req, err := e.Manager.TurnOffRequest("web")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Submit(t, req); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	e.RequireUnit(t, "webd.service", "inactive")
	requireUnitOn(t, machine, "webd.service", "active")
	st := moduleStatus(t, e, "web")
	want := "Web can't finish changing until the panel reaches web2. The agent isn't reachable: dial tcp 10.0.0.12:7443: i/o timeout. It tries again until then, or until the server is removed from the cluster."
	if st.State != modules.StateActive || st.Code != modules.ErrUnreachable.Code || st.Message != want {
		t.Errorf("web is %s, with %s: %q", st.State, st.Code, st.Message)
	}
	// The modules' page says so on the module's card.
	if info, err := e.Manager.Info(ctx, "web"); err != nil || info.Unfinished != want || info.Error != "" {
		t.Errorf("web's info says %+v, %v", info, err)
	}

	cluster.setDown(web2, false)
	rid, _ := e.Manager.Resource("web")
	if err := e.Runner.Reconcile(ctx, rid, nil); err != nil {
		t.Fatal(err)
	}
	e.RequireState(t, "web", modules.StateOff)
	requireUnitOn(t, machine, "webd.service", "inactive")
	if st := moduleStatus(t, e, "web"); st.Code != "" || st.Message != "" {
		t.Errorf("once web2 answers, web is off with %s: %q", st.Code, st.Message)
	}
	if info, err := e.Manager.Info(ctx, "web"); err != nil || info.Unfinished != "" {
		t.Errorf("once web2 answers, web's info says %+v, %v", info, err)
	}
}

// Removing a module uninstalls its software from the servers it ran
// something on before, but not from one that left the cluster.
func TestRemovingReachesWhereItRan(t *testing.T) {
	ctx := context.Background()
	e, cluster, web2, machine := clusterEnv(t, newWeb())
	web3, other := cluster.join("web3")
	cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{pageOn(t, web2, "a.html", "A"), pageOn(t, web3, "b.html", "B")}})
	var deletes []changeset.Change
	for _, c := range cs.Changes {
		deletes = append(deletes, changeset.Change{Op: changeset.OpDelete, Kind: c.Kind, ID: c.ID})
	}
	e.MustApply(t, changeset.Request{Changes: deletes})
	cluster.leave(web3)
	if !installed(t, machine, "webd") || !installed(t, other, "webd") {
		t.Fatal("deleting the pages uninstalls nothing")
	}

	req, err := e.Manager.RemoveRequest(ctx, "web", "web", false)
	if err != nil {
		t.Fatal(err)
	}
	req.DryRun = true
	preview, err := e.Submit(t, req)
	if err != nil {
		t.Fatal(err)
	}
	var where []string
	for _, eff := range preview.Effects {
		if eff.Type == system.EffectPackage && eff.Action == "remove" && eff.Target == "webd" {
			where = append(where, eff.Server)
		}
	}
	// The panel's own server never had it.
	if !slices.Equal(where, []string{string(web2)}) {
		t.Errorf("the preview uninstalls webd on %q", where)
	}
	e.Remove(t, "web", false)
	if installed(t, machine, "webd") {
		t.Error("webd is still installed on web2")
	}
	if !installed(t, other, "webd") {
		t.Error("removing web reached a server that left the cluster")
	}
}

// removalWeb clears its pages' directory on the other servers of a cluster
// as it does on the panel's own when it is removed with its data, but
// can't stop what it runs there.
type removalWeb struct{ *webModule }

func (w removalWeb) PlanServerRemoval(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	if req.Server == "" || !req.Remove {
		return reconcile.Plan{}, fmt.Errorf("asked to plan a removal on %q, remove %v", req.Server, req.Remove)
	}
	if req.KeepData {
		return reconcile.Plan{}, nil
	}
	return w.PlanTransition(ctx, req)
}

// A module that can't stop what it runs on another server of the cluster,
// but plans what its removal clears there, still refuses to be turned off
// while its resources run there. Removed with its data, it clears there,
// previewing it, what its removal clears on the panel's own server, and
// removed keeping its data, where none of its resources runs any more,
// it keeps the data there.
func TestRemovingClearsElsewhereWhatItClearsHere(t *testing.T) {
	ctx := context.Background()
	for _, keep := range []bool{false, true} {
		e, _, web2, machine := clusterEnv(t, removalWeb{newWeb()})
		cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{pageOn(t, web2, "a.html", "A"), page(t, "b.html", "B")}})
		off, err := e.Manager.TurnOffRequest("web")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Submit(t, off); !errors.Is(err, modules.ErrElsewhere) {
			t.Errorf("keep %v: turning web off with a page on web2: %v", keep, err)
		}
		if keep {
			// Kept data stays where it is, so what runs on web2 goes first.
			e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: cs.Changes[0].Kind, ID: cs.Changes[0].ID}}})
		}
		req, err := e.Manager.RemoveRequest(ctx, "web", "web", keep)
		if err != nil {
			t.Fatal(err)
		}
		req.DryRun = true
		preview, err := e.Submit(t, req)
		if err != nil {
			t.Fatalf("keep %v: %v", keep, err)
		}
		cleared := slices.ContainsFunc(preview.Effects, func(eff system.Effect) bool {
			return eff.Server == string(web2) && eff.Type == system.EffectFile && eff.Action == "delete" && eff.Target == pagesDir
		})
		if cleared == keep {
			t.Errorf("keep %v: the preview clears the pages' directory on web2: %v", keep, cleared)
		}

		e.Remove(t, "web", keep)
		if installed(t, machine, "webd") {
			t.Errorf("keep %v: webd is still installed on web2", keep)
		}
		if got := exists(machine, pagesDir); got != keep {
			t.Errorf("keep %v: the pages' directory is on web2: %v", keep, got)
		}
	}
}

// dataWeb keeps its pages' directory on the other servers of a cluster
// when it is removed keeping its data.
type dataWeb struct{ serverWeb }

func (w dataWeb) PlanServerTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	if req.Remove && req.KeepData {
		return reconcile.Plan{}, nil
	}
	return w.serverWeb.PlanServerTransition(ctx, req)
}

// Removing a module keeping its data keeps it on every server it ran
// something on, as on the panel's own, even where none of its resources
// runs any more; removing it with its data deletes it there too.
func TestRemovingKeepsDataElsewhere(t *testing.T) {
	for _, keep := range []bool{true, false} {
		e, _, web2, machine := clusterEnv(t, dataWeb{serverWeb{newWeb()}})
		cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{pageOn(t, web2, "a.html", "A"), page(t, "b.html", "B")}})
		e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: cs.Changes[0].Kind, ID: cs.Changes[0].ID}}})
		if !exists(machine, pagesDir) {
			t.Fatal("web2 has no pages' directory")
		}

		e.Remove(t, "web", keep)
		if installed(t, machine, "webd") {
			t.Errorf("keep %v: webd is still installed on web2", keep)
		}
		if got := exists(machine, pagesDir); got != keep {
			t.Errorf("keep %v: the pages' directory is on web2: %v", keep, got)
		}
	}
}
