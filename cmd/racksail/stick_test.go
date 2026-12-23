package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/stick"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
	"github.com/vilanobeachflorida/racksail/modules/storage"
)

// stickServer is racksail dev on a simulated server that runs from a USB
// stick.
type stickServer struct {
	*devServer
	t   *testing.T
	dir string
	cfg config.Config
	on  devMachine
}

func newStickServer(t *testing.T) *stickServer {
	t.Helper()
	return newServerOn(t, devMachine{stick: true})
}

// newServerOn is the same on another kind of server.
func newServerOn(t *testing.T, on devMachine) *stickServer {
	t.Helper()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	s := &stickServer{t: t, dir: dir, cfg: cfg, on: on}
	s.start()
	t.Cleanup(func() { s.close(context.Background()) })
	return s
}

// start starts the panel, the first time with a new server.
func (s *stickServer) start() {
	s.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s.t.Cleanup(cancel)
	d, err := newDevServerOn(ctx, s.cfg, s.dir, s.on, slog.New(slog.DiscardHandler))
	if err != nil {
		s.t.Fatal(err)
	}
	s.devServer = d
}

// restart starts the panel again, as the server it runs on does.
func (s *stickServer) restart() {
	s.t.Helper()
	s.close(context.Background())
	s.start()
}

func (s *stickServer) submit(change changeset.Change) error {
	s.t.Helper()
	final, err := s.try(change)
	if err != nil {
		return err
	}
	if final.State != changeset.StateApplied {
		s.t.Fatalf("the change ended %s: %s", final.State, final.Error)
	}
	return nil
}

// try submits a change that may fail while it is applied, and returns how
// it ended.
func (s *stickServer) try(change changeset.Change) (*changeset.ChangeSet, error) {
	s.t.Helper()
	ctx := s.t.Context()
	admin := &auth.Actor{Type: auth.ActorUser, ID: "usr_admin", Name: "admin", Source: auth.SourceUI, Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
	cs, err := s.core.services.Pipeline.Submit(ctx, changeset.Request{Actor: admin, Changes: []changeset.Change{change}})
	if err != nil {
		return nil, err
	}
	if _, err := s.core.queue.Wait(ctx, cs.Job); err != nil {
		return nil, err
	}
	return s.core.services.Pipeline.Get(ctx, cs.ID)
}

func (s *stickServer) must(change changeset.Change) {
	s.t.Helper()
	if err := s.submit(change); err != nil {
		s.t.Fatal(err)
	}
}

// stick returns the resource that follows the server's stick.
func (s *stickServer) stick() *store.Object[stick.USBStickSpec, stick.USBStickStatus] {
	s.t.Helper()
	list, _, err := stick.Kind.List(s.t.Context(), s.core.services.Store, store.Query{})
	if err != nil || len(list) != 1 {
		s.t.Fatalf("the panel has %d sticks to follow (%v)", len(list), err)
	}
	return list[0]
}

// wait waits until something is so. The panel looks at its stick once a
// minute, so what it isn't ready for at its first look takes that long.
func (s *stickServer) wait(what string, ok func() bool) {
	s.t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("still waiting for %s", what)
		}
	}
}

func (s *stickServer) mounted(target string) bool {
	mounts, err := s.machine.Backend().Mounts.List(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	return slices.ContainsFunc(mounts, func(m system.Mount) bool { return m.Target == target })
}

// storageModule turns the storage module on and returns its resource.
func (s *stickServer) storageModule() store.ID {
	s.t.Helper()
	id, ok := s.core.services.Modules.Resource("storage")
	if !ok {
		s.t.Fatal("there is no storage module")
	}
	if s.core.manager.State("storage") == modules.StateOff {
		s.must(changeset.Change{Op: changeset.OpAction, Kind: modules.Kind.Name(), ID: id, Action: "turn_on"})
	}
	return id
}

// makePool makes a Btrfs pool of the server's two disks.
func (s *stickServer) makePool() store.ID {
	s.t.Helper()
	return s.makePoolOf(storage.PoolSpec{Name: "tank", Type: storage.TypeBtrfs, Layout: "raid1"}, s.disks()...)
}

// disks returns the serial numbers of the server's disks without its stick.
func (s *stickServer) disks() []string {
	s.t.Helper()
	disks, err := s.machine.Backend().Disks.List(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	var serials []string
	for _, d := range disks {
		if d.Transport != "usb" {
			serials = append(serials, d.Serial)
		}
	}
	return serials
}

func (s *stickServer) makePoolOf(spec storage.PoolSpec, serials ...string) store.ID {
	s.t.Helper()
	s.storageModule()
	change := s.newPool(spec, serials...)
	s.must(change)
	return change.ID
}

// newPool is the change that makes a pool.
func (s *stickServer) newPool(spec storage.PoolSpec, serials ...string) changeset.Change {
	s.t.Helper()
	for _, serial := range serials {
		spec.Disks = append(spec.Disks, storage.PoolDisk{Serial: serial})
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		s.t.Fatal(err)
	}
	return changeset.Change{Op: changeset.OpCreate, Kind: storage.Pool.Name(), ID: store.NewID(storage.Pool.Info().Prefix), Scope: store.ServerScope(), Spec: raw, Confirm: spec.Name}
}

// usePool moves the server's data to a pool, which it restarts for.
func (s *stickServer) usePool(pool store.ID, name string) {
	s.t.Helper()
	input, err := json.Marshal(stick.UsePoolInput{Pool: pool})
	if err != nil {
		s.t.Fatal(err)
	}
	s.must(changeset.Change{Op: changeset.OpAction, Kind: stick.Kind.Name(), ID: s.stick().ID, Action: "use_pool", Input: input})
	s.wait("the server to move its data to "+name, func() bool { return s.facts().DataPool() == name })
	s.restart()
}

func (s *stickServer) facts() system.MachineFacts {
	s.t.Helper()
	f, err := agent.GetFacts.Call(s.t.Context(), s.core.agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		s.t.Fatal(err)
	}
	return f
}

// setUp reports whether the panel has set everything up since the server
// started.
func (s *stickServer) setUp() bool {
	boot, image := lastSetUp(s.cfg.Paths.State)
	f := s.facts()
	return boot == f.BootID && image == f.Stick.Image
}

// A new server that runs from a stick keeps nothing until someone chooses a
// pool for its data. From then on it starts with everything it had, which
// the panel sets up again, and nothing of it counts as changed by hand.
func TestAServerRunsFromAStick(t *testing.T) {
	s := newStickServer(t)
	ctx := t.Context()
	s.wait("the first look at the stick", func() bool { return s.stick().Status.Image != "" })
	if st := s.stick().Status; st.Data != stick.DataMemory || !st.Present || st.Pool != "" {
		t.Fatalf("a new server's stick is %+v", st)
	}
	svc := s.core.services.Stick
	if err := svc.SetLogin(ctx, nil, stick.ServerLogin{Username: "anna", Password: "correct horse battery"}, false); err != nil {
		t.Fatal(err)
	}
	pool := s.makePool()
	choices, err := svc.Pools(ctx)
	if err != nil || len(choices) != 1 || !choices[0].Usable || choices[0].Current || choices[0].ID != pool {
		t.Fatalf("the data could go to %+v (%v)", choices, err)
	}
	input, _ := json.Marshal(stick.UsePoolInput{Pool: pool})
	move := changeset.Change{Op: changeset.OpAction, Kind: stick.Kind.Name(), ID: s.stick().ID, Action: "use_pool", Input: input}
	s.must(move)
	before := s.facts().BootID
	s.wait("the server to move its data and restart", func() bool { return s.facts().DataPool() == "tank" })
	if s.mounted("/mnt/racksail/tank") {
		t.Fatal("the pool is in its place before the panel put it there")
	}

	s.restart()
	if after := s.facts().BootID; after == before {
		t.Error("the server didn't restart")
	}
	if !s.mounted("/mnt/racksail/tank") {
		t.Error("the panel runs, and the pool isn't in its place")
	}
	noted := filepath.Join(s.cfg.Paths.State, setUpFile)
	s.wait("everything to be set up again", s.setUp)
	s.wait("the panel to notice", func() bool { return s.stick().Status.Pool == "tank" })
	if st := s.stick().Status; st.Data != stick.DataPool || st.PoolID != pool || st.Admin != "anna" || st.MoveProblem != "" {
		t.Errorf("the stick is %+v", st)
	}
	if _, err := s.machine.Backend().Users.LookupUser(ctx, "anna"); err != nil {
		t.Errorf("the administrator's login is gone: %v", err)
	}
	if drift, err := agent.CheckDrift.Call(ctx, s.core.agent, agent.Empty{}, agent.CallOptions{}); err != nil || len(drift.Drift) > 0 {
		t.Errorf("what the server set up again counts as changed: %+v (%v)", drift.Drift, err)
	}

	// It is on that pool now, which can't go away under it.
	move.ID = s.stick().ID
	if err := s.submit(move); !stick.ErrSamePool.Is(err) {
		t.Errorf("moving the data to the pool it is on: %v", err)
	}
	if err := s.submit(changeset.Change{Op: changeset.OpDelete, Kind: storage.Pool.Name(), ID: pool, Confirm: "tank"}); !storage.ErrServerData.Is(err) {
		t.Errorf("deleting the pool with the server's data: %v", err)
	}

	// A panel that starts again on a server that didn't has nothing to do.
	was, err := os.Stat(noted)
	if err != nil {
		t.Fatal(err)
	}
	s.restart()
	time.Sleep(time.Second)
	if now, err := os.Stat(noted); err != nil || !now.ModTime().Equal(was.ModTime()) {
		t.Errorf("everything was set up again though the server hadn't restarted (%v)", err)
	}

	// The first start of a new image is like any other, but that the
	// package lists are from the time of the one before. Once all is back,
	// the image has proved itself.
	listed := func() (n int) {
		for _, c := range s.machine.Calls() {
			if c.Area == "packages" && c.Op == "update_index" {
				n++
			}
		}
		return n
	}
	lists := listed()
	if err := s.machine.PutImage(ctx, "1.0.0+20261222"); err != nil {
		t.Fatal(err)
	}
	s.machine.Reboot()
	s.restart()
	if f := s.facts(); f.Stick.Image != "1.0.0+20261222" {
		t.Fatalf("the server runs %+v", f.Stick)
	}
	s.wait("everything to be set up on the new image", s.setUp)
	if n := listed() - lists; n != 1 {
		t.Errorf("the package lists were downloaded %d times for the new image", n)
	}
	s.restart()
	s.wait("the new image to prove itself", func() bool { st := s.stick().Status; return st.Image == "1.0.0+20261222" && !st.Trial })
	if st, _, err := usb.ReadState(ctx, s.machine.Backend().Files); err != nil || st.Trial {
		t.Errorf("the server is %+v (%v)", st, err)
	}
}

// ZFS becomes part of the server's image, so that its data can move to a ZFS
// pool, and every image after that one has ZFS before it starts.
func TestAStickServerOnZFS(t *testing.T) {
	s := newStickServer(t)
	ctx := t.Context()
	disks := s.disks()
	s.usePool(s.makePoolOf(storage.PoolSpec{Name: "first", Type: storage.TypeBtrfs, Layout: "single"}, disks[0]), "first")

	module, err := modules.Kind.Get(ctx, s.core.services.Store, s.storageModule())
	if err != nil {
		t.Fatal(err)
	}
	module.Spec.OptIn = []string{"zfs"}
	spec, err := json.Marshal(module.Spec)
	if err != nil {
		t.Fatal(err)
	}
	s.must(changeset.Change{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: module.ID, Spec: spec})
	zfs := func() agent.ZFSState {
		t.Helper()
		st, err := agent.ZFSStatus.Call(ctx, s.core.agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// The first pool that needs ZFS installs it. Secure Boot loads its module
	// once the server's key is enrolled.
	deep := s.newPool(storage.PoolSpec{Name: "deep", Type: storage.TypeZFS, Layout: "single"}, disks[1])
	if cs, err := s.try(deep); err != nil || cs.State == changeset.StateApplied {
		t.Fatalf("a ZFS pool without ZFS's module ended %+v (%v)", cs, err)
	}
	if st := zfs(); !st.Installed || st.Loaded || !st.SecureBoot {
		t.Fatalf("once a pool needs it, ZFS is %+v", st)
	}
	if _, err := agent.EnrollModuleKey.Call(ctx, s.core.agent, agent.EnrollKeyInput{Password: "only for this once"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	layers := func() []string {
		t.Helper()
		st, _, err := usb.ReadState(ctx, s.machine.Backend().Files)
		if err != nil || st.Phase != usb.PhaseReady {
			t.Fatalf("the server is %+v (%v)", st, err)
		}
		if !st.Has(usb.LayerZFS) {
			t.Errorf("the image %s has no ZFS: %v", st.Image, st.Layers)
		}
		return st.Layers
	}
	s.machine.Reboot()
	s.restart()
	was := layers()
	if st := zfs(); !st.Installed || !st.Loaded || !st.KeyEnrolled {
		t.Fatalf("after a restart ZFS is %+v", st)
	}

	s.wait("the panel to make the pool", func() bool { return s.mounted("/mnt/racksail/deep") })
	s.usePool(deep.ID, "deep")
	s.wait("the panel to notice", func() bool { return s.stick().Status.Pool == "deep" })
	if st := s.stick().Status; st.MoveProblem != "" || !s.mounted("/mnt/racksail/deep") {
		t.Errorf("the server's data is on ZFS, and the stick is %+v", st)
	}

	// The module of one kernel does nothing for another.
	if err := s.machine.PutImage(ctx, "1.0.0+20261222"); err != nil {
		t.Fatal(err)
	}
	s.machine.Reboot()
	s.restart()
	if now := layers(); slices.Equal(now, was) {
		t.Errorf("the new image has the layers of the one before: %v", now)
	}
	s.wait("everything to be set up on the new image", s.setUp)
	s.restart()
	s.wait("the new image to prove itself", func() bool { st := s.stick().Status; return st.Image == "1.0.0+20261222" && !st.Trial })
	if st := zfs(); !st.Loaded || len(st.Pools) != 1 || !s.mounted("/mnt/racksail/deep") {
		t.Errorf("in the new image ZFS is %+v", st)
	}
	if drift, err := agent.CheckDrift.Call(ctx, s.core.agent, agent.Empty{}, agent.CallOptions{}); err != nil || len(drift.Drift) > 0 {
		t.Errorf("what the server set up again counts as changed: %+v (%v)", drift.Drift, err)
	}
}

// The settings of a server whose data is lost, brought back on a new one,
// set nothing up but pools until that one's own data has a place: apps and
// their data would fill its memory. After that everything is as it was.
func TestRestoredSettingsWaitForAPool(t *testing.T) {
	ctx := t.Context()
	old := newStickServer(t)
	disks := old.disks()
	old.usePool(old.makePoolOf(storage.PoolSpec{Name: "lost", Type: storage.TypeBtrfs, Layout: "single"}, disks[0]), "lost")
	shares, ok := old.core.services.Modules.Resource("shares")
	if !ok {
		t.Fatal("there is no shares module")
	}
	old.must(changeset.Change{Op: changeset.OpAction, Kind: modules.Kind.Name(), ID: shares, Action: "turn_on"})
	name := agent.CredentialInput{Name: secrets.CredentialName}
	key, err := agent.UnsealCredential.Call(ctx, old.core.agent, name, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	old.close(ctx)

	// What a restore does: it notes where the settings are from, seals the
	// old panel's key for this machine, and puts that panel's state in the
	// place of the new one's.
	s := newStickServer(t)
	if isNew, err := usb.NoteRestored(ctx, s.machine.Backend().Files); err != nil || !isNew {
		t.Fatalf("the server counts as new: %t (%v)", isNew, err)
	}
	if _, err := agent.RemoveCredential.Call(ctx, s.core.agent, name, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.SealCredential.Call(ctx, s.core.agent, agent.SealCredentialInput{Name: name.Name, Value: key.Value}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	s.close(ctx)
	if err := os.RemoveAll(s.cfg.Paths.State); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(s.cfg.Paths.State, os.DirFS(old.cfg.Paths.State)); err != nil {
		t.Fatal(err)
	}
	s.start()

	installed := func() (names []string) {
		for _, c := range s.machine.Calls() {
			if c.Area == "packages" && c.Op == "install" {
				names = append(names, c.Target)
			}
		}
		return names
	}
	if state := s.core.manager.State("shares"); state != modules.StateOn {
		t.Errorf("the shares module is %s", state)
	}
	// What the settings say of the lost pool is how it was.
	choices, err := s.core.services.Stick.Pools(ctx)
	if err != nil || len(choices) != 1 || choices[0].Name != "lost" || choices[0].Usable || choices[0].Problem == nil || choices[0].Problem.Code != stick.ErrNotThere.Code {
		t.Fatalf("the data could go to %+v (%v)", choices, err)
	}
	lost, _ := json.Marshal(stick.UsePoolInput{Pool: choices[0].ID})
	if err := s.submit(changeset.Change{Op: changeset.OpAction, Kind: stick.Kind.Name(), ID: s.stick().ID, Action: "use_pool", Input: lost}); !stick.ErrNotThere.Is(err) {
		t.Errorf("moving the data to a pool that isn't there: %v", err)
	}
	fresh := s.makePoolOf(storage.PoolSpec{Name: "fresh", Type: storage.TypeBtrfs, Layout: "single"}, disks[1])
	s.wait("the panel to say where its settings are from", func() bool { return s.stick().Status.Restored })
	if st := s.stick().Status; st.Data != stick.DataMemory {
		t.Errorf("the stick is %+v", st)
	}
	if s.setUp() || len(installed()) > 0 {
		t.Errorf("the server set up %v before its data had a pool", installed())
	}

	s.usePool(fresh, "fresh")
	s.wait("everything to be set up", s.setUp)
	if !s.mounted("/mnt/racksail/fresh") || len(installed()) == 0 {
		t.Errorf("the server set up %v", installed())
	}
	s.wait("the panel to notice", func() bool { st := s.stick().Status; return st.Pool == "fresh" && !st.Restored })
}

// The panel waits for its pools, but not for ever.
func TestHeadStart(t *testing.T) {
	var work sync.WaitGroup
	if done, inTime := headStart(work.Go, time.Minute, func() {}); !inTime {
		t.Error("what is done at once takes a minute")
	} else {
		<-done
	}
	release := make(chan struct{})
	done, inTime := headStart(work.Go, 10*time.Millisecond, func() { <-release })
	select {
	case <-done:
		t.Error("it is done before it is")
	default:
	}
	if inTime {
		t.Error("what takes long is in time")
	}
	close(release)
	<-done
	work.Wait()
}

// A new image isn't one that works while a part of the panel doesn't, or
// before everything had time to come back.
func TestWhatAnImageNeedsToWork(t *testing.T) {
	dir := t.TempDir()
	f := system.MachineFacts{BootID: "now", BootTime: time.Now(), Stick: &system.StickFact{Image: "1.0.0+20261222"}}
	var broken error
	works := imageWorks(func(context.Context) error { return broken }, func(context.Context) (system.MachineFacts, error) { return f, nil }, dir)
	if err := works(t.Context()); err == nil || !strings.Contains(err.Error(), "set up again") {
		t.Errorf("right after the start: %v", err)
	}
	// What can't be set up doesn't count for ever.
	f.BootTime = time.Now().Add(-settleTime - time.Second)
	if err := works(t.Context()); err != nil {
		t.Errorf("after a while: %v", err)
	}
	f.BootTime = time.Now()
	if err := os.WriteFile(filepath.Join(dir, setUpFile), []byte("now\n1.0.0+20261222\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := works(t.Context()); err != nil {
		t.Errorf("with everything back: %v", err)
	}
	if broken = errors.New("database: it can't be opened"); !errors.Is(works(t.Context()), broken) {
		t.Error("the panel is broken, and the image works")
	}
}

// panelOfStick runs racksail panel on a server whose start from its USB
// stick left files behind, by their names in its folder. It returns the
// panel's state folder and address, and a channel with how the panel ended.
func panelOfStick(t *testing.T, files map[string]string) (state, addr string, ended chan error, stop context.CancelFunc) {
	t.Helper()
	dir := shortTemp(t)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: freeAddr(t), EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	// A certificate of the server's own is on the pool that is missing. No
	// agent answers either.
	cfg.Panel.Insecure, cfg.Panel.TLSCert, cfg.Panel.TLSKey = false, filepath.Join(dir, "pool/nas.crt"), filepath.Join(dir, "pool/nas.key")
	was := stickRunDir
	stickRunDir = filepath.Join(dir, "stick")
	t.Cleanup(func() { stickRunDir = was })
	for _, d := range []string{stickRunDir, cfg.Paths.State} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(stickRunDir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	ended = make(chan error, 1)
	go func() { ended <- runPanel(ctx, cfg, io.Discard, slog.New(slog.DiscardHandler)) }()
	return cfg.Paths.State, cfg.Panel.Listen, ended, stop
}

// Without the pool with its data, a server that runs from a stick has a
// page about that in its panel's place, and nothing that would make it a
// new server, whether or not the agent answers.
func TestThePanelWaitsForItsData(t *testing.T) {
	waits, err := json.Marshal(usb.State{Phase: usb.PhaseWaiting, Pool: &usb.Pool{Name: "tank", Disks: []usb.PoolDisk{{Serial: "WD-WX12D5000123", Model: "WDC WD80EFAX"}}}})
	if err != nil {
		t.Fatal(err)
	}
	state, addr, ended, stop := panelOfStick(t, map[string]string{"state.json": string(waits)})
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, Timeout: 5 * time.Second}
	var page string
	for deadline := time.Now().Add(20 * time.Second); page == ""; time.Sleep(20 * time.Millisecond) {
		resp, err := client.Get("https://" + addr + "/")
		if err != nil {
			select {
			case err := <-ended:
				t.Fatalf("the panel ended: %v", err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("no page answers: %v", err)
			}
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("the page answers %d", resp.StatusCode)
		}
		page = string(body)
	}
	if !strings.Contains(page, "tank") || !strings.Contains(page, "serial number ending in 0123") {
		t.Errorf("the page says:\n%s", page)
	}
	stop()
	if err := <-ended; err != nil {
		t.Errorf("the panel ended with %v", err)
	}
	var made []string
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		made = append(made, e.Name())
	}
	if !slices.Equal(made, []string{"tls", installer.WaitingCodeFile}) {
		t.Errorf("the panel made %q", made)
	}
	if info, err := os.Stat(filepath.Join(state, installer.WaitingCodeFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the page's code is there for others to read: %v, %v", info, err)
	}
	// The stick keeps the certificate that browsers were told to trust.
	for _, name := range []string{"panel.crt", "panel.key"} {
		if _, err := os.Stat(filepath.Join(state, "tls", name)); err != nil {
			t.Error(err)
		}
	}
}

// A start that went so wrong that it says nothing, or nothing that can be
// read, stops the panel.
func TestThePanelNeedsToKnowWhatTheStartFound(t *testing.T) {
	for name, files := range map[string]map[string]string{"nothing": {"image": ""}, "nonsense": {"image": "", "state.json": "{"}} {
		state, _, ended, _ := panelOfStick(t, files)
		select {
		case err := <-ended:
			if err == nil {
				t.Errorf("%s: the panel ended without saying why", name)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: the panel runs", name)
		}
		if entries, err := os.ReadDir(state); err != nil || len(entries) > 0 {
			t.Errorf("%s: the panel made %v (%v)", name, entries, err)
		}
	}
}

// A server with a system disk knows nothing of sticks.
func TestAnInstalledServerHasNoStick(t *testing.T) {
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	if list, _, err := stick.Kind.List(ctx, d.core.services.Store, store.Query{}); err != nil || len(list) != 0 {
		t.Errorf("it follows %d sticks (%v)", len(list), err)
	}
	if _, err := d.core.services.Stick.Pools(ctx); !stick.ErrNoStick.Is(err) {
		t.Errorf("it offers pools for its own data: %v", err)
	}
	if err := d.core.services.Stick.SetLogin(ctx, nil, stick.ServerLogin{Username: "anna", Password: "correct horse battery"}, false); !stick.ErrNoStick.Is(err) {
		t.Errorf("it made a login: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Paths.State, setUpFile)); err == nil {
		t.Error("it noted that it was set up after a start")
	}
}
