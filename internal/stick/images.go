package stick

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// Images finds system images among Racksail's releases and has the agent
// put them on the stick. The updater does.
type Images interface {
	// FindImage returns the newest image the server should have, or nil.
	FindImage(ctx context.Context, st agent.StickState) (*updates.SystemImage, error)
	// PlanImage and InstallImage put one on the stick. With keepRacksail
	// only its Debian system is used.
	PlanImage(ctx context.Context, i updates.SystemImage, keepRacksail bool) ([]system.Effect, error)
	InstallImage(ctx context.Context, i updates.SystemImage, keepRacksail bool, opts agent.CallOptions) error
	// ImagePolicy is what the update settings let the server do by itself.
	ImagePolicy(ctx context.Context) (updates.ImagePolicy, error)
}

// imageEvery is how often the server looks for a new image and, if the
// last attempt failed, puts it on the stick. A look that failed, such as
// one as the server starts, before its network is up, is tried again
// after imageAgain instead of a day later.
const (
	imageEvery = 24 * time.Hour
	imageAgain = time.Hour
)

// CheckImage looks for a newer image now.
func (s *Service) CheckImage(ctx context.Context) (FoundImage, error) {
	st, err := agent.StickStatus.Call(ctx, s.opts.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return FoundImage{}, err
	}
	found, err := s.opts.Images.FindImage(ctx, st)
	if updates.ErrDevBuild.Is(err) {
		// It has no releases to look among, which is no trouble.
		return FoundImage{}, err
	}
	now := s.opts.Now().UTC()
	serr := s.update(ctx, func(was *USBStickStatus) {
		was.CheckedAt, was.CheckError = &now, ""
		if err != nil {
			was.CheckError = updates.ReasonOf(err)
			return
		}
		was.Available = found
	})
	if err != nil {
		return FoundImage{}, err
	}
	return FoundImage{Running: st.Image, Available: found}, serr
}

// follow keeps the server's image up to date: it looks for a new one every
// day, and puts it on the stick when the update settings have the server
// install Debian's security updates, which come no other way here.
func (s *Service) follow(ctx context.Context) {
	obj, err := s.get(ctx)
	if err != nil || obj == nil || s.opts.Images == nil || obj.Status.Data != DataPool {
		return
	}
	now := s.opts.Now()
	every := imageEvery
	if obj.Status.CheckError != "" {
		every = imageAgain
	}
	if at := obj.Status.CheckedAt; now.Sub(s.checked) >= every && (at == nil || now.Sub(*at) >= every) {
		s.checked = now
		if _, err := s.CheckImage(ctx); err != nil {
			if !updates.ErrDevBuild.Is(err) {
				s.opts.Logger.Warn("looking for a new system image", "error", err)
			}
			return
		}
		if obj, err = s.get(ctx); err != nil || obj == nil {
			return
		}
	}
	st := obj.Status
	if st.Available == nil || st.Trial || !st.Present || now.Sub(s.queued) < imageEvery {
		return
	}
	policy, err := s.opts.Images.ImagePolicy(ctx)
	if err != nil {
		s.opts.Logger.Warn("reading whether new system images install themselves", "error", err)
		return
	}
	in, ok := wanted(st, policy)
	if !ok {
		return
	}
	s.queued = now
	raw, _ := json.Marshal(in)
	if _, err := s.opts.Submit(ctx, changeset.Request{
		Actor: systemActor, Title: "Put the system image of " + st.Available.Built.UTC().Format("2 January 2006") + " on the USB stick",
		Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Kind.Name(), ID: obj.ID, Action: "install_image", Input: raw}},
	}); err != nil {
		s.opts.Logger.Warn("putting a new system image on the USB stick", "error", err)
	}
}

// wanted says how the server takes the image that was found by itself, if
// it does: whole, or without its Racksail when that is newer and people
// want to update Racksail themselves, or went back from that one. An image
// the server went back from isn't tried again unless someone asks for it.
func wanted(st USBStickStatus, policy updates.ImagePolicy) (UseImageInput, bool) {
	have := st.Image
	if st.Next != "" {
		have = st.Next
	}
	in, target := UseImageInput{Version: st.Available.Version}, st.Available.Version
	if r := st.Available.Racksail; r != policy.Running && (!policy.Racksail || r == policy.RolledBack || st.WentBack.Left(r)) {
		in.KeepRacksail = true
		target = policy.Running + "+" + usb.DebianDate(st.Available.Version)
		if usb.DebianDate(target) <= usb.DebianDate(have) {
			return in, false
		}
	}
	return in, policy.Install && (st.WentBack == nil || st.WentBack.Image != target)
}

// prove says that the image the server tries works, once the panel does.
// Until then the server keeps why it doesn't, for the guard that restarts
// it into the image before.
func (s *Service) prove(ctx context.Context) {
	obj, err := s.get(ctx)
	if err != nil || obj == nil || !obj.Status.Trial || s.opts.Healthy == nil {
		return
	}
	var in agent.ConfirmImageInput
	if err := cmp.Or(s.opts.Healthy(ctx), s.reachable(ctx)); err != nil {
		if ctx.Err() != nil {
			return
		}
		in.Problem = err.Error()
		if len(in.Problem) > 500 {
			in.Problem = strings.ToValidUTF8(in.Problem[:500], "")
		}
		s.opts.Logger.Warn("the new system image hasn't proved itself yet", "image", obj.Status.Image, "reason", in.Problem)
	}
	if _, err := agent.ConfirmImage.Call(ctx, s.opts.Agent, in, agent.CallOptions{Owner: obj.ID}); err != nil {
		s.opts.Logger.Warn("confirming the new system image", "error", err)
		return
	}
	if in.Problem == "" {
		if err := s.Refresh(ctx); err != nil {
			s.opts.Logger.Warn("looking at the USB stick", "error", err)
		}
	}
}

// reachable says whether the network works as far as the server can tell:
// one of its network cards, or what they are part of, has a link and an
// address. Someone who can't reach the server can't send it back to the
// image before either.
func (s *Service) reachable(ctx context.Context) error {
	facts, err := s.opts.Facts(ctx)
	if err != nil {
		return err
	}
	state, err := agent.GetNetworkState.Call(ctx, s.opts.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return err
	}
	linked := map[string]bool{}
	for _, nic := range facts.NICs {
		if nic.Up {
			linked[nic.Name] = true
		}
	}
	if len(linked) == 0 {
		return errors.New("no network card has a link")
	}
	// A card can be part of a bond, and that of a bridge.
	for range 2 {
		for _, i := range state.Interfaces {
			if linked[i.Name] && i.Master != "" {
				linked[i.Master] = true
			}
		}
	}
	if !slices.ContainsFunc(state.Interfaces, func(i system.Interface) bool {
		return (linked[i.Name] || i.Type == "vlan") && slices.ContainsFunc(i.Addresses, func(a system.Address) bool { return a.Scope == "global" })
	}) {
		return errors.New("no network card has an address")
	}
	return nil
}

// update changes the status in one go, since a reconcile may write it too,
// and announces what changed.
func (s *Service) update(ctx context.Context, change func(st *USBStickStatus)) error {
	obj, err := s.get(ctx)
	if err != nil || obj == nil {
		return err
	}
	var before, after USBStickStatus
	err = s.opts.Store.Write(ctx, store.WriteMeta{Actor: "system:usb-stick"}, func(tx store.Tx) error {
		obj, err := Kind.Get(ctx, tx, obj.ID)
		if err != nil {
			return err
		}
		before, after = obj.Status, obj.Status
		if change(&after); same(before, after) {
			return nil
		}
		raw, err := json.Marshal(after)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, obj.ID, raw)
	})
	if err == nil && !same(before, after) {
		s.announce(ctx, obj.ID, before, after)
	}
	return err
}

func same(a, b USBStickStatus) bool {
	ra, err1 := json.Marshal(a)
	rb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && slices.Equal(ra, rb)
}
