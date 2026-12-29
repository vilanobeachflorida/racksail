package updates

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore/sigstoretest"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// publishImage adds the files of a system image to a release, as the
// release workflow does. A tag with a day after a plus is a release of
// nothing but an image.
func (g *github) publishImage(tag, version string) usb.Image {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	rel, err := imageTag(tag)
	if err != nil {
		g.t.Fatal(err)
	}
	id, err := rel.identity()
	if err != nil {
		g.t.Fatal(err)
	}
	image := sim.SystemImage(version)
	base := "/dl/" + tag + "/"
	for _, f := range image.Files() {
		g.put(base+usb.ReleaseFile("amd64", f), sim.ImageFile(version, f.Name))
	}
	desc, err := image.Encode()
	if err != nil {
		g.t.Fatal(err)
	}
	g.put(base+usb.ReleaseImage("amd64", false), desc)
	g.put(base+usb.ReleaseImage("amd64", false)+BundleSuffix, g.sig.Sign(desc, id.Subject, id.Issuer, sigstoretest.Options{}))
	if !slices.Contains(g.tags, tag) {
		g.tags = append(g.tags, tag)
	}
	return image
}

// running makes the agent one of a version of Racksail, as the panel is.
func running(t *testing.T, v string) {
	t.Helper()
	was := version
	version = v
	t.Cleanup(func() { version = was })
}

// newStickServer is a server that runs from a stick with version 1.0.0 and
// Debian of 15 December, and has its data on a pool.
func newStickServer(t *testing.T, g *github) *server {
	t.Helper()
	running(t, "1.0.0")
	m := sim.New(sim.Options{Stick: true})
	ctx, c := t.Context(), agent.NewLocal(m.Backend(), slog.New(slog.DiscardHandler))
	if _, err := agent.EnsureFilesystem.Call(ctx, c, agent.FilesystemInput{Devices: []string{"/dev/disk/by-id/ata-SIM_HDD_4TB_H0001"}, Type: "btrfs", Label: "tank"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.EnsurePoolMount.Call(ctx, c, agent.PoolMountInput{Name: "tank", Description: "Racksail pool tank", Source: "/dev/disk/by-id/ata-SIM_HDD_4TB_H0001", FSType: "btrfs", Options: []string{"noatime"}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.MoveServerData.Call(ctx, c, agent.MoveServerDataInput{ServerDataInput: agent.ServerDataInput{Pool: "tank"}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	s := newServerOn(t, g, m, "1.0.0", nil)
	if st := s.stick(t); st.Phase != usb.PhaseReady || st.Image != "1.0.0+20261215" {
		t.Fatalf("the server is %+v", st)
	}
	return s
}

func (s *server) stick(t *testing.T) agent.StickState {
	t.Helper()
	st, err := agent.StickStatus.Call(t.Context(), s.agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (s *server) find(t *testing.T) *SystemImage {
	t.Helper()
	found, err := s.updater.FindImage(t.Context(), s.stick(t))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestImageTag(t *testing.T) {
	for tag, want := range map[string]imageRelease{
		"v1.2.3":                         {channel: Stable},
		"v1.2.3+20261222":                {channel: Stable, day: "20261222"},
		"v1.3.0-beta.1+20261222":         {channel: Beta, day: "20261222"},
		"v1.3.0-rc.1":                    {channel: Beta},
		"v1.3.0-rc.1.nightly.20261015.7": {channel: Nightly},
	} {
		got, err := imageTag(tag)
		if err != nil || got.channel != want.channel || got.day != want.day || got.tag != tag {
			t.Errorf("%s is %+v, %v", tag, got, err)
		}
	}
	for _, tag := range []string{"1.2.3", "v1.2.3+build", "v1.2.3+19991231", "v1.2", "v1.3.0-preview.1", "v1.3.0-preview.1+20261222", "catalog-2026", ""} {
		if got, err := imageTag(tag); err == nil {
			t.Errorf("%q passes for the release %+v", tag, got)
		}
	}
	release, _ := imageTag("v1.2.3")
	rebuild, _ := imageTag("v1.2.3+20261222")
	if id, err := release.identity(); err != nil || id.Subject != Workflow+"@refs/tags/v1.2.3" {
		t.Errorf("a release is signed by %+v, %v", id, err)
	}
	if id, err := rebuild.identity(); err != nil || id.Subject != Workflow+"@refs/heads/main" {
		t.Errorf("an image made later is signed by %+v, %v", id, err)
	}
}

func TestFindImage(t *testing.T) {
	g := newGitHub(t, release{"v1.0.0", []byte("racksail 1.0.0")})
	s := newStickServer(t, g)
	if found := s.find(t); found != nil {
		t.Errorf("a release without an image has %+v", found)
	}
	// The one it runs is no news, and neither is an older one.
	g.publishImage("v1.0.0", "1.0.0+20261215")
	g.publishImage("v0.9.0+20261220", "0.9.0+20261220")
	if found := s.find(t); found != nil {
		t.Errorf("found %+v", found)
	}
	// Debian fixed something.
	g.publishImage("v1.0.0+20261222", "1.0.0+20261222")
	found := s.find(t)
	if found == nil || found.Version != "1.0.0+20261222" || found.Tag != "v1.0.0+20261222" || found.Racksail != "1.0.0" || found.Built.Format(time.DateOnly) != "2026-12-22" {
		t.Fatalf("found %+v", found)
	}
	// The server has its Racksail.
	whole := sim.SystemImage("1.0.0+20261222")
	if l, _ := whole.Layer(usb.LayerRacksail); found.DownloadBytes != whole.Size()-l.Size {
		t.Errorf("%d of %d bytes are to download", found.DownloadBytes, whole.Size())
	}
	// A newer Racksail is better still, even when its image couldn't be
	// made for a few releases.
	g.publish("v1.1.0", []byte("racksail 1.1.0"))
	g.publishImage("v1.1.0", "1.1.0+20261221")
	g.publish("v1.1.1", []byte("racksail 1.1.1"))
	if found = s.find(t); found == nil || found.Version != "1.1.0+20261221" {
		t.Errorf("found %+v", found)
	}
	// Another channel's is none for this server.
	g.publishImage("v1.2.0-beta.1", "1.2.0-beta.1+20261223")
	if found = s.find(t); found == nil || found.Version != "1.1.0+20261221" {
		t.Errorf("a stable server found %+v", found)
	}
	// What the next start tries needs no finding again.
	st := s.stick(t)
	st.Next = "1.1.0+20261221"
	if found, err := s.updater.FindImage(t.Context(), st); err != nil || found != nil {
		t.Errorf("found %+v though the stick has it, %v", found, err)
	}
	// Installed servers know nothing of releases with only an image.
	if found, err := s.updater.Check(t.Context()); err != nil || found.Available == nil || found.Available.Version != "1.1.1" {
		t.Errorf("a check for releases found %+v, %v", found, err)
	}
}

func TestInstallImage(t *testing.T) {
	g := newGitHub(t, release{"v1.0.0", []byte("racksail 1.0.0")})
	s := newStickServer(t, g)
	g.publishImage("v1.0.0", "1.0.0+20261215")
	image := g.publishImage("v1.1.0", "1.1.0+20261222")
	found := s.find(t)
	if found == nil || found.Version != "1.1.0+20261222" {
		t.Fatalf("found %+v", found)
	}
	effects, err := s.updater.PlanImage(t.Context(), *found, false)
	if err != nil || len(effects) != 2 || effects[0].DownloadBytes != found.DownloadBytes {
		t.Errorf("the plan is %+v, %v", effects, err)
	}
	if err := s.updater.InstallImage(t.Context(), *found, false, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	st := s.stick(t)
	if st.Next != "1.1.0+20261222" || st.Image != "1.0.0+20261215" {
		t.Errorf("the stick is %+v", st)
	}
	files := s.machine.Backend().Files
	if _, err := files.Stat(t.Context(), usb.Downloads); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the downloads are still there: %v", err)
	}
	for _, l := range image.Layers {
		if _, err := files.Stat(t.Context(), usb.StickDir+"/layers/"+l.Name()); err != nil {
			t.Errorf("the stick lacks %s: %v", l.Name(), err)
		}
	}
	// The settings don't let the server restart by itself, so it says that
	// it needs to.
	if set, err := s.updater.Settings(t.Context()); err != nil || set.Status.OS == nil || !set.Status.OS.RebootRequired || set.Status.OS.RebootAt != nil ||
		!slices.Contains(set.Status.OS.RebootReasons, "the image 1.1.0+20261222 is on the USB stick") {
		t.Errorf("the server says %+v, %v", set.Status.OS, err)
	}

	// The next start tries it, and it stays once it works.
	s.machine.Reboot()
	if st = s.stick(t); st.Image != "1.1.0+20261222" || !st.Trial || st.Next != "" || st.Previous != "1.0.0+20261215" {
		t.Fatalf("after a restart the server is %+v", st)
	}
	// Once stopped it would start the one before, which is for who wants that.
	tryStop := func(op *agent.Op[agent.Empty, agent.Result]) error {
		_, err := op.Call(t.Context(), s.agent, agent.Empty{}, agent.CallOptions{Check: true})
		return err
	}
	for _, op := range []*agent.Op[agent.Empty, agent.Result]{agent.RestartServer, agent.ShutDownServer} {
		if err := tryStop(op); !agent.ErrImageProving.Is(err) {
			t.Errorf("%s while the image is tried: %v", op.Name(), err)
		}
	}
	if err := tryStop(agent.GoBackToImage); err != nil {
		t.Errorf("going back while the image is tried: %v", err)
	}
	if _, err := agent.ConfirmImage.Call(t.Context(), s.agent, agent.ConfirmImageInput{}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, op := range []*agent.Op[agent.Empty, agent.Result]{agent.RestartServer, agent.ShutDownServer} {
		if err := tryStop(op); err != nil {
			t.Errorf("%s once the image works: %v", op.Name(), err)
		}
	}
	s.machine.Reboot()
	if st = s.stick(t); st.Image != "1.1.0+20261222" || st.Trial || st.WentBack != nil {
		t.Errorf("after proving itself the server is %+v", st)
	}
	s.machine.SetPackagesChanging(true)
	if _, err := agent.GoBackToImage.Call(t.Context(), s.agent, agent.Empty{}, agent.CallOptions{}); !agent.ErrPackagesChanging.Is(err) {
		t.Errorf("going back while packages change: %v", err)
	}
	s.machine.SetPackagesChanging(false)
	if _, err := agent.GoBackToImage.Call(t.Context(), s.agent, agent.Empty{}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	s.machine.Reboot()
	if st = s.stick(t); st.Image != "1.0.0+20261215" || st.WentBack == nil || st.WentBack.Image != "1.1.0+20261222" || !st.WentBack.ByHand {
		t.Errorf("after going back the server is %+v", st)
	}
}

// An image that doesn't work is started once.
func TestImageThatFails(t *testing.T) {
	g := newGitHub(t)
	s := newStickServer(t, g)
	g.publishImage("v1.1.0", "1.1.0+20261222")
	if err := s.updater.InstallImage(t.Context(), *s.find(t), false, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	s.machine.Reboot()
	s.machine.Reboot()
	if st := s.stick(t); st.Image != "1.0.0+20261215" || st.Failed != "1.1.0+20261222" || st.WentBack == nil || st.WentBack.ByHand {
		t.Errorf("after an image that failed the server is %+v", st)
	}
}

// Debian's updates don't bring a new Racksail to whoever updates that
// themselves.
func TestInstallImageKeepsRacksail(t *testing.T) {
	g := newGitHub(t)
	s := newStickServer(t, g)
	g.publishImage("v1.1.0", "1.1.0+20261222")
	if err := s.updater.InstallImage(t.Context(), *s.find(t), true, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if st := s.stick(t); st.Next != "1.0.0+20261222" {
		t.Errorf("the stick is %+v", st)
	}
	s.machine.Reboot()
	if st := s.stick(t); st.Image != "1.0.0+20261222" || !st.Trial || len(st.Layers) != 2 ||
		!slices.ContainsFunc(sim.SystemImage("1.0.0+20261215").Layers, func(l usb.Layer) bool { return l.Kind == usb.LayerRacksail && slices.Contains(st.Layers, l.Name()) }) {
		t.Errorf("the server is %+v", st)
	}
	// The whole image is still there to have, but no other part of it.
	found := s.find(t)
	if found == nil || found.Version != "1.1.0+20261222" {
		t.Fatalf("found %+v", found)
	}
	if _, err := agent.ConfirmImage.Call(t.Context(), s.agent, agent.ConfirmImageInput{}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.updater.InstallImage(t.Context(), *found, true, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "no newer") {
		t.Errorf("the Debian system that runs: %v", err)
	}
}

// A server that uses ZFS says that it compiles it for a new Debian system,
// and does so before the image is on the stick.
func TestInstallImageWithZFS(t *testing.T) {
	g := newGitHub(t)
	s := newStickServer(t, g)
	zfs := []system.PackageRequest{{Name: "zfs-dkms"}, {Name: "zfsutils-linux"}}
	if _, err := agent.InstallPackages.Call(t.Context(), s.agent, agent.InstallPackagesInput{Packages: zfs}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	was := s.stick(t).Layers
	if len(was) != 3 {
		t.Fatalf("the server has the layers %v", was)
	}
	// The same Debian system with another Racksail keeps its ZFS.
	same := sim.SystemImage("1.1.0+20261215")
	if usb.CompilesZFS(s.stick(t).State, same) {
		t.Errorf("ZFS is compiled again for %+v", same)
	}
	g.publishImage("v1.1.0", "1.1.0+20261222")
	found := s.find(t)
	if found == nil || !found.CompilesZFS {
		t.Fatalf("found %+v", found)
	}
	effects, err := s.updater.PlanImage(t.Context(), *found, false)
	if err != nil || !slices.ContainsFunc(effects, func(e system.Effect) bool { return e.Action == "compile" && e.Target == "zfs-dkms" }) {
		t.Errorf("the plan is %+v, %v", effects, err)
	}
	if err := s.updater.InstallImage(t.Context(), *found, false, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	s.machine.Reboot()
	st := s.stick(t)
	if st.Image != "1.1.0+20261222" || !st.Has(usb.LayerZFS) || len(st.Layers) != 3 || slices.ContainsFunc(st.Layers, func(l string) bool { return slices.Contains(was, l) }) {
		t.Errorf("after a restart the server is %+v, and had the layers %v", st, was)
	}
}

func TestInstallImageRefuses(t *testing.T) {
	g := newGitHub(t)
	s := newStickServer(t, g)
	g.publishImage("v1.1.0", "1.1.0+20261222")
	found := *s.find(t)
	base := "/dl/v1.1.0/"
	refused := func(what, want string) {
		t.Helper()
		err := s.updater.InstallImage(t.Context(), found, false, agent.CallOptions{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", what, err)
		}
		if st := s.stick(t); st.Next != "" {
			t.Errorf("%s: the stick is %+v", what, st)
		}
	}
	serve := func(name string, data []byte) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.put(base+name, data)
	}
	name := usb.ReleaseImage("amd64", false)
	desc := g.files[base+name]
	bundle := g.files[base+name+BundleSuffix]

	// Someone else's signature, and someone else's image under ours.
	serve(name+BundleSuffix, g.sig.Sign(desc, "https://github.com/someone/else/.github/workflows/release.yml@refs/tags/v1.1.0", Issuer, sigstoretest.Options{}))
	refused("a stranger's signature", "isn't signed by Racksail's release workflow")
	serve(name+BundleSuffix, bundle)
	other, _ := sim.SystemImage("1.1.0+20261223").Encode()
	serve(name, other)
	refused("another description", "isn't signed by Racksail's release workflow")
	serve(name, desc)

	// A layer that isn't what the description says.
	image := sim.SystemImage("1.1.0+20261222")
	l, _ := image.Layer(usb.LayerDebian)
	layer := usb.ReleaseFile("amd64", usb.File{Name: l.Name(), SHA256: l.SHA256, Size: l.Size})
	serve(layer, []byte("something else"))
	refused("another layer", "downloading "+l.Name())
	serve(layer, sim.ImageFile("1.1.0+20261222", l.Name()))

	s.machine.PullStick(true)
	refused("without the stick", "plugged in")
	s.machine.PullStick(false)

	old := found
	old.Tag, old.Version = "v1.0.0", "1.0.0+20261215"
	if err := s.updater.InstallImage(t.Context(), old, false, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "no newer") {
		t.Errorf("the image that runs: %v", err)
	}
	if err := s.updater.InstallImage(t.Context(), found, false, agent.CallOptions{}); err != nil {
		t.Errorf("after all that: %v", err)
	}
}

// clock is the time a server has.
type clock struct{ atomic.Pointer[time.Time] }

func (s *server) clock(day, hour int) *clock {
	c := &clock{}
	c.set(day, hour)
	s.updater.opts.Now = func() time.Time { return *c.Load() }
	return c
}

func (c *clock) set(day, hour int) {
	at := time.Date(2026, time.December, day, hour, 30, 0, 0, time.UTC)
	c.Store(&at)
}

// updateTo installs the release there is on a server that runs from a stick,
// and has the panel start again on it and confirm it. The stick gets it
// then, as the stick's own service sees to.
func (s *server) updateTo(t *testing.T, g *github, version string) *server {
	t.Helper()
	noteScheduled(s.machine)
	if _, err := s.action(t, "check", nil); err != nil {
		t.Fatal(err)
	}
	if cs, err := s.action(t, "install", UpdateInput{Version: version}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("update: %v %s", err, mustJSON(cs))
	}
	running(t, version)
	next := s.restartAs(t, g, version, nil)
	if err := next.updater.Confirm(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.machine.SetProgram(usb.DataDir+"/programs/racksail-"+version, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		return system.Output{}, m.Backend().Files.Mkdir(ctx, cmd.Args[len(cmd.Args)-1], 0o755, system.Owner{})
	})
	s.keep(t)
	return next
}

// startAgain turns a server that runs from a stick off and on, into an
// image with the version of Racksail given.
func (s *server) startAgain(t *testing.T, version string) {
	t.Helper()
	s.machine.Reboot()
	files := s.machine.Backend().Files
	if err := errors.Join(mkdirAll(t.Context(), files, "/usr/local/bin"),
		files.WriteFile(t.Context(), binaryPath, []byte("racksail "+version), 0o755, system.Owner{})); err != nil {
		t.Fatal(err)
	}
	running(t, version)
}

func (s *server) keep(t *testing.T) {
	t.Helper()
	if err := usb.Keep(t.Context(), s.machine.Backend()); err != nil {
		t.Fatal(err)
	}
}

// A release that was rolled back stays away: neither the image the stick
// got of it nor the settings that let releases install bring it back.
func TestRollBackOnAStick(t *testing.T) {
	g := newGitHub(t, release{"v1.1.0", []byte("racksail 1.1.0")})
	s := newStickServer(t, g)
	now := s.clock(22, 12)
	updated := s.updateTo(t, g, "1.1.0")
	if st := s.stick(t); st.Next != "1.1.0+20261215" {
		t.Fatalf("the stick is %+v", st)
	}
	if cs, err := updated.action(t, "rollback", nil); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("rollback: %v %s", err, mustJSON(cs))
	}
	if st := s.stick(t); st.Next != "" || st.Pending || st.WentBack == nil || *st.WentBack != (usb.WentBack{Image: "1.1.0+20261215", ByHand: true}) {
		t.Errorf("the stick is %+v", st)
	}
	if rolled, err := Guard(t.Context(), s.machine.Backend(), true); err != nil || !rolled {
		t.Fatalf("guard: %v, %v", rolled, err)
	}
	s.keep(t)
	s.startAgain(t, "1.0.0")
	if st := s.stick(t); st.Image != "1.0.0+20261215" || st.Trial || st.Failed != "" {
		t.Errorf("after a restart the server is %+v", st)
	}
	old := s.restartAs(t, g, "1.0.0", nil)
	if err := old.updater.Confirm(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p, err := old.updater.ImagePolicy(t.Context()); err != nil || p.Running != "1.0.0" || p.RolledBack != "1.1.0" || !p.Racksail {
		t.Errorf("new images come as %+v, %v", p, err)
	}

	// An admin who wants it after all gets it, on the stick too.
	now.set(22, 13)
	s.updateTo(t, g, "1.1.0")
	if st := s.stick(t); st.Next != "1.1.0+20261215" || st.WentBack != nil {
		t.Errorf("the stick is %+v", st)
	}
}

// Whoever goes back to an image with an earlier Racksail doesn't find the
// newer one installed the next morning.
func TestGoingBackToAnImageKeepsItsRacksail(t *testing.T) {
	g := newGitHub(t, release{"v1.1.0", []byte("racksail 1.1.0")})
	s := newStickServer(t, g)
	now := s.clock(22, 12)
	updated := s.updateTo(t, g, "1.1.0")
	set, err := updated.updater.Settings(t.Context())
	if err != nil || !set.Status.CanRollBack {
		t.Fatalf("the server can't roll the update back: %+v, %v", set.Status, err)
	}
	s.startAgain(t, "1.1.0")
	if _, err := agent.ConfirmImage.Call(t.Context(), s.agent, agent.ConfirmImageInput{}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	s.machine.SetPackagesChanging(true)
	if _, err := agent.GoBackToImage.Call(t.Context(), s.agent, agent.Empty{}, agent.CallOptions{}); !agent.ErrPackagesChanging.Is(err) {
		t.Errorf("going back while packages change: %v", err)
	}
	s.machine.SetPackagesChanging(false)
	if _, err := agent.GoBackToImage.Call(t.Context(), s.agent, agent.Empty{}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	s.startAgain(t, "1.0.0")
	if st := s.stick(t); st.Image != "1.0.0+20261215" || st.WentBack == nil || !st.WentBack.ByHand {
		t.Fatalf("the server is %+v", st)
	}
	// The panel has its database from before the update again, which knows
	// nothing of it.
	if err := updated.updater.setStatus(t.Context(), func(st *SettingsStatus) { st.Reported = "" }); err != nil {
		t.Fatal(err)
	}
	told := func() int {
		return len(slices.DeleteFunc(s.eventTypes(), func(t string) bool { return t != EventInstalled.Name }))
	}
	was := told()
	now.set(23, 3)
	old := s.restartAs(t, g, "1.0.0", nil)
	if err := old.updater.Confirm(t.Context()); err != nil {
		t.Fatal(err)
	}
	if was != 1 || told() != was {
		t.Errorf("a server that went back says %d times that it was updated, after %d", told(), was)
	}
	if out, err := old.updater.Check(t.Context()); err != nil || out.Available == nil || out.Available.Version != "1.1.0" {
		t.Fatalf("found %+v, %v", out.Available, err)
	}
	if set, err = old.updater.Settings(t.Context()); err != nil || !set.Spec.Automatic || !set.Spec.Window.Open(*now.Load()) || set.Status.CanRollBack {
		t.Fatalf("the settings are %+v, and the status is %+v, %v", set.Spec, set.Status, err)
	}
	installs := func() int { return strings.Count(s.journal(t), "--unit="+RestartUnit) }
	before := installs()
	tonight := func() {
		t.Helper()
		old.updater.automatic(t.Context())
		waitFor(t, "the change set is done", func() bool {
			list, _, err := s.jobs.List(t.Context(), jobs.Filter{})
			return err == nil && !slices.ContainsFunc(list, func(j *jobs.Job) bool { return !j.State.Done() })
		})
	}
	if tonight(); installs() != before {
		t.Error("the Racksail that was left is installed again by itself")
	}
	// The release after it does.
	g.publish("v1.1.1", []byte("racksail 1.1.1"))
	if _, err := old.updater.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if tonight(); installs() != before+1 {
		t.Error("the release after it isn't installed")
	}
}

// A server that was installed to a disk has no use for images.
func TestInstalledServersTakeNoImages(t *testing.T) {
	g := newGitHub(t, release{"v1.0.0", []byte("racksail 1.0.0")})
	s := newServer(t, g, "1.0.0", nil)
	g.publishImage("v1.1.0+20261222", "1.1.0+20261222")
	if out, err := s.updater.Check(context.Background()); err != nil || out.Available != nil {
		t.Errorf("found %+v, %v", out.Available, err)
	}
	in := InstallImageInput{Tag: "v1.1.0+20261222", Image: "1.1.0+20261222", Arch: "amd64", Folders: []string{g.srv.URL + "/dl/v1.1.0+20261222"}, TrustedRootURLs: g.client(nil).TrustedRootURLs()}
	if _, err := InstallImage.Call(t.Context(), s.agent, in, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "runs from a disk") {
		t.Errorf("putting an image on no stick: %v", err)
	}
}

// TestDebianStays checks that nobody is offered to upgrade the Debian system
// of an image in place.
func TestDebianStays(t *testing.T) {
	s := newStickServer(t, newGitHub(t, release{"v1.0.0", []byte("racksail 1.0.0")}))
	if err := s.updater.RefreshOS(t.Context()); err != nil {
		t.Fatal(err)
	}
	set, err := s.updater.Settings(t.Context())
	if err != nil || set == nil {
		t.Fatalf("the update settings are %v, %v", set, err)
	}
	if os := set.Status.OS; os == nil || os.Codename != "trixie" || os.Next != "" {
		t.Errorf("the server's Debian is %+v", os)
	}
	if _, err := s.action(t, "upgrade_os", UpgradeOSInput{To: "forky"}); err == nil || !strings.Contains(err.Error(), "new system image") {
		t.Errorf("upgrading Debian in place says %v", err)
	}
}
