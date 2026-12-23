package shares

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// network stands in for the network module, which is on whatever else is,
// with a fake of its firewall.
type network struct {
	modules.Base
	firewall *capabilitiestest.Firewall
}

const networkManifest = `id: network
name: Network
description: Takes the place of the network module in the shares module's tests.
version: 0.0.0
license: AGPL-3.0-or-later
category: operations
required: true
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}
upstream: []
capabilities: {provides: [network.firewall]}
`

func newNetwork() *network {
	return &network{Base: modules.NewBase([]byte(networkManifest)), firewall: capabilitiestest.NewFirewall()}
}

func (n *network) Capabilities(*modules.Services) []capabilities.Provision {
	return []capabilities.Provision{capabilities.Firewall.Provide(n.firewall)}
}

// storage is the storage module's fake, which also says what the shares'
// volumes take, as the storage module measures them.
type storage struct {
	*capabilitiestest.Storage
	mu   sync.Mutex
	used map[store.ID]int64
}

// SetUsed says what an owner's volumes take.
func (s *storage) SetUsed(owner store.ID, bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used[owner] = bytes
}

// Volumes implements capabilities.StorageAllocation.
func (s *storage) Volumes(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.StorageVolume, error) {
	vols, err := s.Storage.Volumes(ctx, rd, owner)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range vols {
		vols[i].UsedBytes = s.used[owner]
	}
	return vols, err
}

// testEnv is a panel with the shares module on, the network module's
// firewall, the storage module's pools and the edge standing in for
// theirs.
type testEnv struct {
	*modulestest.Env
	m       *Module
	net     *network
	storage *storage
	edge    *capabilitiestest.Edge
}

func newEnv(t *testing.T, pools ...capabilities.StoragePool) *testEnv {
	t.Helper()
	return newEnvWith(t, modulestest.Options{}, nil, pools...)
}

// newEnvWith is newEnv with fakes of other modules' capabilities besides
// the edge, and other modules besides those the shares need.
func newEnvWith(t *testing.T, opts modulestest.Options, others []modules.Module, pools ...capabilities.StoragePool) *testEnv {
	t.Helper()
	te := &testEnv{m: New(), net: newNetwork(), storage: &storage{Storage: capabilitiestest.NewStorage(pools...), used: map[store.ID]int64{}}, edge: capabilitiestest.NewEdge()}
	te.edge.Hostname = "nas.example.com"
	if opts.Capabilities == nil {
		opts.Capabilities = map[string][]capabilities.Provision{}
	}
	opts.Capabilities[capabilities.Core] = append(opts.Capabilities[capabilities.Core], capabilities.Edge.Provide(te.edge))
	mods := append([]modules.Module{te.net, modulestest.StandIn("storage", capabilities.Storage.Provide(te.storage)), te.m}, others...)
	te.Env = modulestest.New(t, opts, mods...)
	te.TurnOn(t, "shares")
	return te
}

// runQueue runs the reconcile queue until the test ends, as the panel
// does, so what the module asks to have reconciled again is.
func (te *testEnv) runQueue(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		te.Runner.Run(ctx, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// eventually waits for something the module does in the background.
func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func spec(t testing.TB, v any) json.RawMessage {
	if t == nil {
		return mustJSON(v)
	}
	return modulestest.JSON(t, v)
}

// mustJSON encodes a spec where no test is at hand to fail.
func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func create(t testing.TB, kind string, id store.ID, scope store.Scope, s any, secrets map[string]string) changeset.Change {
	return changeset.Change{Op: changeset.OpCreate, Kind: kind, ID: id, Scope: scope, Spec: spec(t, s), Secrets: secrets}
}

func change(t testing.TB, kind string, id store.ID, s any, secrets map[string]string) changeset.Change {
	return changeset.Change{Op: changeset.OpUpdate, Kind: kind, ID: id, Spec: spec(t, s), Secrets: secrets}
}

func remove(kind string, id store.ID) changeset.Change {
	return changeset.Change{Op: changeset.OpDelete, Kind: kind, ID: id}
}

func action(kind string, id store.ID, name string, input any) changeset.Change {
	var raw json.RawMessage
	if input != nil {
		raw, _ = json.Marshal(input)
	}
	return changeset.Change{Op: changeset.OpAction, Kind: kind, ID: id, Action: name, Input: raw}
}

func (te *testEnv) apply(t *testing.T, title string, changes ...changeset.Change) *changeset.ChangeSet {
	t.Helper()
	return te.MustApply(t, changeset.Request{Title: title, Changes: changes})
}

// refused submits changes that must be refused, and returns why.
func (te *testEnv) refused(t *testing.T, changes ...changeset.Change) error {
	t.Helper()
	cs, err := te.Submit(t, changeset.Request{Changes: changes})
	if err == nil && cs.State == changeset.StateApplied {
		t.Fatalf("%s was applied", cs.Title)
	}
	te.Settle(t)
	if err == nil {
		return i18n.ErrInternal.New()
	}
	return err
}

// makeVolumes does what the storage module does once a share's volume
// change applies: it makes the volume's directory, and reconciles the
// shares again, as their change set's observe hooks have them.
func (te *testEnv) makeVolumes(t *testing.T, shares ...store.ID) {
	t.Helper()
	ctx := context.Background()
	for _, id := range shares {
		vols, err := te.storage.Volumes(ctx, te.Store, id)
		if err != nil || len(vols) != 1 {
			t.Fatalf("the volumes of %s: %v, %v", id, vols, err)
		}
		makeShareDir(t, te.Machine, te.local(), vols[0].Path)
	}
	for _, id := range shares {
		if err := te.Runner.Reconcile(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	te.Settle(t)
}

func (te *testEnv) local() *agent.Local {
	return te.Agent.(*agent.Local)
}

func (te *testEnv) share(t *testing.T, id store.ID) *store.Object[ShareSpec, ShareStatus] {
	t.Helper()
	s, err := Share.Get(context.Background(), te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (te *testEnv) user(t *testing.T, id store.ID) *store.Object[UserSpec, UserStatus] {
	t.Helper()
	u, err := User.Get(context.Background(), te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (te *testEnv) read(t *testing.T, path string) string {
	t.Helper()
	data, err := te.Machine.Backend().Files.ReadFile(context.Background(), path, 0)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return string(data)
}

// sambaSettings are the settings of one section of an smb.conf, by key;
// nil when it has no such section.
func sambaSettings(conf, section string) map[string]string {
	i := strings.Index(conf, "["+section+"]\n")
	if i < 0 {
		return nil
	}
	out := map[string]string{}
	for _, line := range strings.Split(conf[i:], "\n")[1:] {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			break
		}
		if key, value, ok := strings.Cut(line, " = "); ok {
			out[key] = value
		}
	}
	return out
}

func (te *testEnv) exists(path string) bool {
	_, err := te.Machine.Backend().Files.Stat(context.Background(), path)
	return err == nil
}

func (te *testEnv) installed(t *testing.T, pkg string) bool {
	t.Helper()
	got, err := te.Machine.Backend().Packages.Installed(context.Background(), pkg)
	if err != nil {
		t.Fatal(err)
	}
	return len(got) > 0
}

func (te *testEnv) active(t *testing.T, unit string) bool {
	t.Helper()
	st, err := te.Machine.Backend().Units.Status(context.Background(), unit)
	return err == nil && st.Active()
}

// openings are the ports the firewall lets in for the module.
func (te *testEnv) openings(t *testing.T) []uint16 {
	t.Helper()
	id, ok := te.Manager.Resource(moduleID)
	if !ok {
		t.Fatal("the module has no resource")
	}
	list, err := te.net.firewall.Openings(context.Background(), te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	var ports []uint16
	for _, o := range list {
		ports = append(ports, o.Port)
	}
	slices.Sort(ports)
	return ports
}

// events lists the types of the events published, in order.
func (te *testEnv) events(t *testing.T, subject store.ID) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	list, _, err := te.Events.QueryEvents(ctx, events.Query{Subject: subject, Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Type)
	}
	return out
}
