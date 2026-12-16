package stick

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// The shares, users and apps people set up are in the panel's database, on
// the data pool. The stick has a copy for the day that pool is lost, and
// people can download one. The backup key opens both.

const (
	// copyEvery is how often the stick gets a copy at most, since writing
	// wears it out, and copyAgain how soon a copy that failed is tried anew.
	copyEvery = 24 * time.Hour
	copyAgain = time.Hour
	// copyDir is where the agent and the panel pass copies to each other.
	copyDir = system.StateDir + "/usb-stick"
	// uploadedCopy is the file in the panel's state directory with a copy
	// someone uploaded.
	uploadedCopy = "usb-stick-copy.age"
)

// keepCopy has the stick keep a copy of the panel's settings that is at
// most a day behind them.
func (s *Service) keepCopy(ctx context.Context) {
	obj, err := s.get(ctx)
	if err != nil || obj == nil || obj.Status.Data != DataPool || !obj.Status.Present || obj.Status.Trial {
		return
	}
	note := func(change func(st *USBStickStatus)) {
		if err := s.update(ctx, change); err != nil && ctx.Err() == nil {
			s.opts.Logger.Warn("noting the copy of the panel's settings", "error", err)
		}
	}
	last, lastKey := obj.Status.CopiedAt, obj.Status.CopyKey
	if !s.listed {
		// The database doesn't know of a stick that took the place of
		// another.
		list, err := agent.ListPanelCopies.Call(ctx, s.opts.Agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			s.opts.Logger.Warn("looking for copies of the panel's settings on the USB stick", "error", err)
			return
		}
		s.listed = true
		if err := os.Remove(filepath.Join(s.opts.StateDir, uploadedCopy)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.opts.Logger.Warn("forgetting an uploaded copy of a panel's settings", "error", err)
		}
		if last = nil; len(list.Copies) > 0 {
			last = &list.Copies[0].Time
		}
		note(func(st *USBStickStatus) { st.CopiedAt = last })
	}
	copier, err := capabilities.PanelCopies.Get(s.opts.Capabilities)
	key := ""
	if err == nil {
		key, err = copier.Key(ctx, s.opts.Store)
	}
	if err != nil {
		note(func(st *USBStickStatus) { st.CopyProblem = problemOf(err) })
		return
	}
	now := s.opts.Now().UTC()
	if last != nil && lastKey == key {
		changed := false
		if now.Sub(*last) >= copyEvery {
			if changed, err = s.changedSince(ctx, *last); err != nil {
				s.opts.Logger.Warn("looking for changes since the last copy of the panel's settings", "error", err)
				return
			}
		}
		if !changed {
			note(func(st *USBStickStatus) { st.CopyProblem = nil })
			return
		}
	}
	if now.Sub(s.copied) < copyAgain {
		return
	}
	s.copied = now
	if err := s.putCopy(ctx, copier, now); err != nil {
		if ctx.Err() == nil {
			s.opts.Logger.Warn("copying the panel's settings to the USB stick", "error", err)
			note(func(st *USBStickStatus) { st.CopyProblem = problemOf(err) })
		}
		return
	}
	note(func(st *USBStickStatus) { st.CopiedAt, st.CopyKey, st.CopyProblem = &now, key, nil })
}

// changedSince reports whether anyone, or the panel itself, changed
// something since t. Signing in is no change.
func (s *Service) changedSince(ctx context.Context, t time.Time) (bool, error) {
	if s.opts.Audit == nil {
		return true, nil
	}
	q := events.Query{Since: t, Outcome: events.OutcomeSuccess, Limit: store.MaxLimit}
	for {
		list, next, err := s.opts.Audit.QueryAudit(ctx, q)
		if err != nil {
			return false, err
		}
		for _, r := range list {
			if !strings.HasPrefix(r.Action, "auth.") {
				return true, nil
			}
		}
		if next == "" {
			return false, nil
		}
		q.Cursor = next
	}
}

// putCopy writes a copy of the panel's settings to the stick.
func (s *Service) putCopy(ctx context.Context, copier capabilities.PanelCopier, now time.Time) error {
	streamer, ok := s.opts.Agent.(agent.Streamer)
	if !ok {
		return errors.New("the agent can't take files here")
	}
	if _, err := agent.EnsureDir.Call(ctx, s.opts.Agent, agent.EnsureDirInput{Path: copyDir, Mode: 0o700}, agent.CallOptions{}); err != nil {
		return err
	}
	file := path.Join(copyDir, "to-stick.age")
	from, to := io.Pipe()
	go func() { to.CloseWithError(copier.Write(ctx, to)) }()
	err := streamer.Upload(ctx, agent.UploadInput{Path: file, Mode: 0o600}, from)
	from.CloseWithError(err)
	if err != nil {
		return err
	}
	if _, err := agent.PutPanelCopy.Call(ctx, s.opts.Agent, agent.PanelCopyInput{File: file, Made: now}, agent.CallOptions{}); err != nil {
		_, rerr := agent.RemovePath.Call(context.WithoutCancel(ctx), s.opts.Agent, agent.RemovePathInput{Path: file}, agent.CallOptions{})
		return errors.Join(err, rerr)
	}
	return nil
}

// Copies lists the copies of a panel's settings on the stick, the newest
// first.
func (s *Service) Copies(ctx context.Context) ([]usb.PanelCopy, error) {
	if _, err := s.onStick(ctx); err != nil {
		return nil, err
	}
	list, err := agent.ListPanelCopies.Call(ctx, s.opts.Agent, agent.Empty{}, agent.CallOptions{})
	return list.Copies, err
}

// onStick returns the server's facts when it runs from a stick.
func (s *Service) onStick(ctx context.Context) (system.MachineFacts, error) {
	facts, err := s.opts.Facts(ctx)
	if err == nil && facts.Stick == nil {
		err = ErrNoStick.New()
	}
	return facts, err
}

// CopyFile is a copy of the panel's settings to download.
type CopyFile struct {
	io.ReadCloser
	Name      string
	SizeBytes int64
}

// MakeCopy makes a copy of the panel's settings as they are now.
func (s *Service) MakeCopy(ctx context.Context, actor *auth.Actor) (*CopyFile, error) {
	facts, err := s.onStick(ctx)
	if err != nil {
		return nil, err
	}
	copier, err := capabilities.PanelCopies.Get(s.opts.Capabilities)
	if err != nil {
		return nil, err
	}
	if _, err := copier.Key(ctx, s.opts.Store); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(s.opts.StateDir, ".copy-*.age")
	if err != nil {
		return nil, err
	}
	// It goes away with the last one who has it open.
	err = os.Remove(f.Name())
	if err == nil {
		err = copier.Write(ctx, f)
	}
	size := int64(0)
	if err == nil {
		size, err = f.Seek(0, io.SeekCurrent)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	s.audit(ctx, actor, "download_copy", events.OutcomeSuccess, "", "Download an encrypted copy of the panel's settings")
	return &CopyFile{ReadCloser: f, Name: facts.Hostname + "-settings-" + s.opts.Now().UTC().Format("20060102-150405") + ".age", SizeBytes: size}, nil
}

// TakeCopy keeps a copy of a panel's settings that someone uploaded, until
// it is restored or the server restarts.
func (s *Service) TakeCopy(ctx context.Context, data []byte) error {
	if err := s.canRestore(ctx); err != nil {
		return err
	}
	if len(data) == 0 {
		return ErrNoCopy.New()
	}
	return os.WriteFile(filepath.Join(s.opts.StateDir, uploadedCopy), data, 0o600)
}

// canRestore refuses to replace the settings of a server that keeps its
// own: what they set up would be left without an owner.
func (s *Service) canRestore(ctx context.Context) error {
	facts, err := s.onStick(ctx)
	if err == nil && facts.Stick.Phase != system.StickNew {
		err = ErrHasData.New()
	}
	return err
}

// Where a copy to restore is.
const (
	CopyOnStick  = "stick"
	CopyUploaded = "upload"
)

// RestoreCopyInput names a copy of a panel's settings and opens it.
type RestoreCopyInput struct {
	From string `json:"from" enum:"stick,upload" doc:"Where the copy is: the newest one on the USB stick, or the file uploaded last"`
	Key  string `json:"key" minLength:"1" maxLength:"200" doc:"The backup key of the server the copy is from, as it was saved. It isn't kept until the restored settings bring it back."`
}

// RestoreCopy puts the settings of a copy in the place of a new server's,
// whose panel restarts with them. With check it only makes sure that it
// can.
func (s *Service) RestoreCopy(ctx context.Context, actor *auth.Actor, in RestoreCopyInput, check bool) error {
	if err := s.canRestore(ctx); err != nil {
		return err
	}
	copier, err := capabilities.PanelCopies.Get(s.opts.Capabilities)
	if err != nil {
		return err
	}
	copied, err := s.openCopy(ctx, in.From)
	if err != nil {
		return err
	}
	defer copied.Close()
	err = copier.Restore(ctx, copied, in.Key, check)
	if check {
		return err
	}
	outcome, reason := events.OutcomeSuccess, ""
	if err != nil {
		outcome, reason = events.OutcomeFailed, i18n.From(err).Message
	}
	s.audit(ctx, actor, "restore_copy", outcome, reason, "Bring back a panel's settings from an encrypted copy")
	if err == nil && in.From == CopyUploaded {
		err = os.Remove(filepath.Join(s.opts.StateDir, uploadedCopy))
	}
	return err
}

func (s *Service) openCopy(ctx context.Context, from string) (io.ReadCloser, error) {
	if from == CopyUploaded {
		f, err := os.Open(filepath.Join(s.opts.StateDir, uploadedCopy))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNoCopy.New()
		}
		return f, err
	}
	streamer, ok := s.opts.Agent.(agent.Streamer)
	if !ok {
		return nil, errors.New("the agent can't send files here")
	}
	list, err := s.Copies(ctx)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrNoCopy.New()
	}
	if _, err := agent.EnsureDir.Call(ctx, s.opts.Agent, agent.EnsureDirInput{Path: copyDir, Mode: 0o700}, agent.CallOptions{}); err != nil {
		return nil, err
	}
	file := path.Join(copyDir, "from-stick.age")
	if _, err := agent.TakePanelCopy.Call(ctx, s.opts.Agent, agent.TakePanelCopyInput{File: file}, agent.CallOptions{}); err != nil {
		return nil, err
	}
	r, w := io.Pipe()
	go func() {
		err := streamer.Download(ctx, file, w)
		_, rerr := agent.RemovePath.Call(context.WithoutCancel(ctx), s.opts.Agent, agent.RemovePathInput{Path: file}, agent.CallOptions{})
		w.CloseWithError(errors.Join(err, rerr))
	}()
	return r, nil
}
