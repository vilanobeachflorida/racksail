package stick_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/stick"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/usb"
	"github.com/vilanobeachflorida/racksail/modules/storage"
)

// releases are the images there are to install, without the downloads.
type releases struct {
	t      *testing.T
	server *sim.Machine
	// newest is the version of the newest image, and broken why nobody can
	// tell.
	newest string
	broken error
	policy updates.ImagePolicy
	looks  int
	// fails is why none goes onto the stick.
	fails error
}

func (r *releases) image(version string) updates.SystemImage {
	day, err := time.Parse("20060102", usb.DebianDate(version))
	if err != nil {
		r.t.Fatal(err)
	}
	return updates.SystemImage{Tag: "v" + version, Version: version, Racksail: usb.RacksailVersion(version), Channel: updates.Stable, Built: day, DownloadBytes: 1000}
}

func (r *releases) FindImage(_ context.Context, st agent.StickState) (*updates.SystemImage, error) {
	r.looks++
	if r.broken != nil || r.newest == "" || r.newest == st.Image || r.newest == st.Next {
		return nil, r.broken
	}
	i := r.image(r.newest)
	return &i, nil
}

func (r *releases) PlanImage(_ context.Context, i updates.SystemImage, _ bool) ([]system.Effect, error) {
	return []system.Effect{{Type: system.EffectStorage, Action: "write", Target: "usb stick", Detail: i.Version}}, nil
}

func (r *releases) InstallImage(ctx context.Context, i updates.SystemImage, keepRacksail bool, _ agent.CallOptions) error {
	if r.fails != nil {
		return r.fails
	}
	version := i.Version
	if keepRacksail {
		version = r.policy.Running + "+" + usb.DebianDate(i.Version)
	}
	return r.server.PutImage(ctx, version)
}

func (r *releases) ImagePolicy(context.Context) (updates.ImagePolicy, error) { return r.policy, nil }

// newKept is a panel whose server has its data on a pool, and runs
// Racksail 1.0.0 on the Debian of 15 December.
func newKept(t *testing.T) *panel {
	t.Helper()
	p := newPanel(t, sim.Options{Stick: true})
	p.keep()
	return p
}

// keep puts the server's data on a pool.
func (p *panel) keep() {
	p.t.Helper()
	p.images.server, p.images.policy.Running = p.Machine, "1.0.0"
	p.TurnOn(p.t, "storage")
	tank := p.makePool(storage.PoolSpec{Name: "tank", Type: storage.TypeBtrfs, Layout: "raid1", Disks: []storage.PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	if _, err := p.usePool(tank); err != nil {
		p.t.Fatal(err)
	}
	p.look()
	if st := p.status(); st.Data != stick.DataPool || st.Image != "1.0.0+20261215" {
		p.t.Fatalf("the server is %+v", st)
	}
}

func (p *panel) status() stick.USBStickStatus {
	p.t.Helper()
	return p.sticks()[0].Status
}

// turn has the panel do what it does every minute, later than before by d.
func (p *panel) turn(d time.Duration) {
	p.t.Helper()
	p.now = p.now.Add(d)
	p.service.Look(p.t.Context())
	p.Settle(p.t)
}

func (p *panel) act(action string, input any) (*changeset.ChangeSet, error) {
	p.t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		p.t.Fatal(err)
	}
	return p.Submit(p.t, changeset.Request{Title: action, Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: stick.Kind.Name(), ID: p.sticks()[0].ID, Action: action, Input: raw,
	}}})
}

// A server looks for an image every day, and takes it when its update
// settings say so.
func TestImagesInstallThemselves(t *testing.T) {
	p := newKept(t)
	p.turn(0)
	if p.images.looks != 1 || p.status().CheckedAt == nil || p.status().Available != nil {
		t.Fatalf("after %d looks the stick is %+v", p.images.looks, p.status())
	}
	p.images.newest = "1.0.0+20261222"
	p.turn(time.Hour)
	if p.images.looks != 1 {
		t.Error("looked again an hour later")
	}
	p.turn(imageDay)
	if a := p.status().Available; p.images.looks != 2 || a == nil || a.Version != "1.0.0+20261222" || p.status().Next != "" {
		t.Fatalf("after %d looks the stick is %+v", p.images.looks, p.status())
	}
	if got := p.said(); !slices.Contains(got, "image_found") {
		t.Errorf("nobody heard of it: %v", got)
	}

	p.images.policy.Install = true
	p.turn(time.Minute)
	if st := p.status(); st.Next != "1.0.0+20261222" || st.Available != nil {
		t.Fatalf("the stick is %+v", st)
	}
	if got := p.said(); !slices.Contains(got, "image_ready") {
		t.Errorf("nobody heard of it: %v", got)
	}
}

// A look that failed, such as one as the server starts before its network
// is up, is tried again an hour later rather than the next day.
func TestAFailedLookIsTriedAgainSoon(t *testing.T) {
	p := newKept(t)
	p.images.broken = errors.New("lookup api.github.com: server misbehaving")
	p.turn(0)
	if st := p.status(); p.images.looks != 1 || st.CheckedAt == nil || st.CheckError == "" {
		t.Fatalf("after %d looks the stick is %+v", p.images.looks, st)
	}
	p.turn(30 * time.Minute)
	if p.images.looks != 1 {
		t.Error("looked again half an hour later")
	}
	p.images.broken, p.images.newest = nil, "1.0.0+20261222"
	p.turn(30 * time.Minute)
	if st := p.status(); p.images.looks != 2 || st.CheckError != "" || st.Available == nil || st.Available.Version != "1.0.0+20261222" {
		t.Fatalf("after %d looks the stick is %+v", p.images.looks, st)
	}
	p.turn(time.Hour)
	if p.images.looks != 2 {
		t.Error("looked again an hour after a look that worked")
	}
}

// Racksail's own updates stay with whoever does them, though Debian's
// install themselves.
func TestImagesKeepRacksail(t *testing.T) {
	p := newKept(t)
	p.images.policy.Install = true
	// The same Debian with a newer Racksail is nothing for the server to
	// do by itself.
	p.images.newest = "1.1.0+20261215"
	p.turn(0)
	if st := p.status(); st.Available == nil || st.Next != "" {
		t.Fatalf("the stick is %+v", st)
	}
	p.images.newest = "1.1.0+20261222"
	p.turn(imageDay)
	if st := p.status(); st.Next != "1.0.0+20261222" || st.Available == nil || st.Available.Version != "1.1.0+20261222" {
		t.Fatalf("the stick is %+v", st)
	}
	// With the same Debian system on the stick, it's done.
	p.turn(imageDay)
	if st := p.status(); st.Next != "1.0.0+20261222" {
		t.Errorf("the stick is %+v", st)
	}
	// Unless it may.
	p.images.policy.Racksail = true
	p.turn(imageDay)
	if st := p.status(); st.Next != "1.1.0+20261222" || st.Available != nil {
		t.Errorf("the stick is %+v", st)
	}
}

// A Racksail that was rolled back doesn't come back in an image either, and
// neither does one that someone went back from with the image before.
func TestImagesLeaveOutARacksailThatWasLeft(t *testing.T) {
	p := newKept(t)
	p.images.policy = updates.ImagePolicy{Install: true, Racksail: true, Running: "1.0.0", RolledBack: "1.1.0"}
	p.images.newest = "1.1.0+20261215"
	p.turn(0)
	if st := p.status(); st.Next != "" || st.Available == nil {
		t.Fatalf("the stick is %+v", st)
	}
	p.images.newest = "1.1.0+20261222"
	p.turn(imageDay)
	if st := p.status(); st.Next != "1.0.0+20261222" || st.Available == nil || st.Available.Version != "1.1.0+20261222" {
		t.Fatalf("the stick is %+v", st)
	}
	// The release after it is welcome.
	p.images.newest = "1.2.0+20261222"
	p.turn(imageDay)
	if st := p.status(); st.Next != "1.2.0+20261222" {
		t.Fatalf("the stick is %+v", st)
	}
	p.Machine.Reboot()
	p.images.policy.Running, p.images.policy.RolledBack = "1.2.0", ""
	p.turn(time.Minute)
	if cs, err := p.act("go_back", struct{}{}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("going back: %+v, %v", cs, err)
	}
	p.Machine.Reboot()
	p.images.policy.Running = "1.0.0"
	p.images.newest = "1.2.0+20261229"
	p.turn(imageDay)
	if st := p.status(); st.Image != "1.0.0+20261215" || st.Next != "1.0.0+20261229" {
		t.Errorf("the stick is %+v", st)
	}
	p.images.newest = "1.3.0+20261229"
	p.turn(imageDay)
	if st := p.status(); st.Next != "1.3.0+20261229" {
		t.Errorf("the stick is %+v", st)
	}
}

// A new image counts once the panel works and people can reach it.
func TestAnImageProvesItself(t *testing.T) {
	p := newKept(t)
	p.images.newest = "1.0.0+20261222"
	p.turn(0)
	if _, err := p.act("install_image", stick.UseImageInput{Version: "1.0.0+20261221"}); !updates.ErrStaleCheck.Is(err) {
		t.Errorf("installing another than the one found: %v", err)
	}
	if cs, err := p.act("install_image", stick.UseImageInput{Version: "1.0.0+20261222"}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("installing the image: %+v, %v", cs, err)
	}
	p.Machine.PullStick(true)
	p.turn(time.Minute)
	if _, err := p.act("restart", struct{}{}); !stick.ErrAway.Is(err) {
		t.Errorf("a server without its stick restarts: %v", err)
	}
	p.Machine.PullStick(false)
	p.turn(time.Minute)
	p.stops("restart", struct{}{})
	if cs, err := p.act("restart", struct{}{}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("restarting: %+v, %v", cs, err)
	}
	p.Machine.Reboot()
	p.broken = errors.New("database: it can't be opened")
	p.turn(time.Minute)
	if st := p.status(); st.Image != "1.0.0+20261222" || !st.Trial {
		t.Fatalf("the server is %+v", st)
	}
	if _, err := p.act("install_image", stick.UseImageInput{}); !stick.ErrTrial.Is(err) {
		t.Errorf("installing another during the trial: %v", err)
	}
	if _, err := p.act("make_spare", stick.MakeSpareInput{Stick: "usb-other"}); !stick.ErrTrial.Is(err) {
		t.Errorf("making a spare stick during the trial: %v", err)
	}
	p.broken = nil
	p.turn(time.Minute)
	if st := p.status(); st.Trial || st.Previous != "1.0.0+20261215" {
		t.Errorf("the server is %+v", st)
	}
	if got := p.said(); !slices.Contains(got, "image_works") {
		t.Errorf("nobody heard of it: %v", got)
	}
	p.Machine.Reboot()
	p.turn(time.Minute)
	if st := p.status(); st.Image != "1.0.0+20261222" || st.Trial || st.WentBack != nil {
		t.Errorf("after a restart the server is %+v", st)
	}

	p.stops("go_back", struct{}{})
	if cs, err := p.act("go_back", struct{}{}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("going back: %+v, %v", cs, err)
	}
	p.Machine.Reboot()
	p.turn(time.Minute)
	if st := p.status(); st.Image != "1.0.0+20261215" || st.WentBack == nil || !st.WentBack.ByHand {
		t.Errorf("after going back the server is %+v", st)
	}
	if got := p.inbox(); len(got) != 0 {
		t.Errorf("the inbox has %v after what someone did", got)
	}
}

// An image that someone picks in the stick's menu runs once, unless they
// keep it.
func TestAnImageSomeonePicked(t *testing.T) {
	p := newKept(t)
	p.images.newest, p.images.policy.Install = "1.0.0+20261222", true
	p.turn(0)
	p.Machine.Reboot()
	p.turn(time.Minute)
	if _, err := p.act("keep_image", struct{}{}); !stick.ErrNotPicked.Is(err) {
		t.Errorf("keeping the image the stick starts anyway: %v", err)
	}
	p.Machine.PickImage("1.0.0+20261215")
	p.Machine.Reboot()
	p.turn(time.Minute)
	if st := p.status(); st.Image != "1.0.0+20261215" || !st.Chosen || st.Previous != "1.0.0+20261222" {
		t.Fatalf("the server is %+v", st)
	}
	if got := p.inbox(); !slices.Equal(got, []string{"usb_stick_image_picked"}) {
		t.Errorf("the inbox has %v", got)
	}
	if cs, err := p.act("keep_image", struct{}{}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("keeping the image: %+v, %v", cs, err)
	}
	if st := p.status(); st.Chosen || st.Previous != "1.0.0+20261222" || st.WentBack == nil || !st.WentBack.ByHand {
		t.Errorf("the server is %+v", st)
	}
	p.Machine.Reboot()
	p.turn(imageDay)
	if st := p.status(); st.Image != "1.0.0+20261215" || st.Chosen || st.Next != "" {
		t.Errorf("after a restart the server is %+v", st)
	}
}

// What an image breaks is known after the server went back from it, and it
// isn't tried again by itself.
func TestAnImageFails(t *testing.T) {
	p := newKept(t)
	p.images.newest, p.images.policy.Install = "1.0.0+20261222", true
	p.turn(0)
	p.Machine.Reboot()
	p.broken = errors.New("database: it can't be opened")
	p.turn(time.Minute)
	sys := p.Machine.Backend()
	if err := usb.RejectImage(t.Context(), sys, "it didn't prove itself within 15 minutes"); err != nil {
		t.Fatal(err)
	}
	p.broken = nil
	p.Machine.Reboot()
	p.turn(time.Minute)
	st := p.status()
	if st.Image != "1.0.0+20261215" || st.Trial || st.WentBack == nil || st.WentBack.ByHand || !strings.HasSuffix(st.WentBack.Reason, "database: it can't be opened") {
		t.Fatalf("the server is %+v, went back %+v", st, st.WentBack)
	}
	if got := p.said(); !slices.Contains(got, "image_failed") {
		t.Errorf("nobody heard of it: %v", got)
	}
	items, err := p.service.Items(t.Context(), inbox.Query{Now: p.now})
	if err != nil || len(items) != 1 || items[0].Code != "usb_stick_image_failed_reason" || items[0].Params["image"] != "1.0.0+20261222" {
		t.Errorf("the inbox has %+v, %v", items, err)
	}
	p.turn(imageDay)
	if st := p.status(); st.Next != "" || st.Available == nil {
		t.Errorf("the server is %+v", st)
	}
	// The next one is worth a try.
	p.images.newest = "1.0.0+20261229"
	p.turn(imageDay)
	if st := p.status(); st.Next != "1.0.0+20261229" {
		t.Errorf("the server is %+v", st)
	}
}

func TestImagesNobodyCanHave(t *testing.T) {
	p := newPanel(t, sim.Options{Stick: true})
	if _, err := p.act("install_image", stick.UseImageInput{}); !stick.ErrNotKept.Is(err) {
		t.Errorf("a server that keeps nothing: %v", err)
	}
	if _, err := p.act("restart", struct{}{}); !stick.ErrNotKept.Is(err) {
		t.Errorf("a server without a pool restarts: %v", err)
	}
	if _, err := p.act("go_back", struct{}{}); !stick.ErrNotKept.Is(err) {
		t.Errorf("a server that keeps nothing: %v", err)
	}
	p = newKept(t)
	if _, err := p.act("install_image", stick.UseImageInput{}); !updates.ErrNothingToInstall.Is(err) {
		t.Errorf("nothing found: %v", err)
	}
	if _, err := p.act("go_back", struct{}{}); !stick.ErrNoOther.Is(err) {
		t.Errorf("no other image: %v", err)
	}
	p.images.broken = errors.New("the mirror is down")
	if cs, err := p.act("check_image", struct{}{}); err == nil && cs.State == changeset.StateApplied {
		t.Error("looked where there is nothing")
	}
	if st := p.status(); !strings.Contains(st.CheckError, "the mirror is down") || st.CheckedAt == nil {
		t.Errorf("the server is %+v", st)
	}
	p.images.broken, p.images.newest = nil, "1.1.0+20261222"
	if _, err := p.act("check_image", struct{}{}); err != nil {
		t.Fatal(err)
	}
	p.Machine.PullStick(true)
	p.look()
	if _, err := p.act("install_image", stick.UseImageInput{}); !stick.ErrAway.Is(err) {
		t.Errorf("without the stick: %v", err)
	}
	p.Machine.PullStick(false)
	p.look()
	p.images.fails = errors.New("the stick is full")
	if cs, err := p.act("install_image", stick.UseImageInput{}); err == nil && cs.State == changeset.StateApplied {
		t.Error("an image that can't be written is on the stick")
	}
	if st := p.status(); st.Available == nil || st.Next != "" || st.CheckError != "" {
		t.Errorf("the server is %+v", st)
	}
}

const imageDay = 24 * time.Hour
