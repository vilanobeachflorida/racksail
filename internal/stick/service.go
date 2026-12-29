package stick

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// Options configure a Service.
type Options struct {
	// OnStick says that the server runs from a stick. On any other the
	// service does nothing by itself.
	OnStick      bool
	Store        store.Store
	Agent        agent.Client
	Facts        func(ctx context.Context) (system.MachineFacts, error)
	Capabilities *capabilities.Registry
	// Submit makes changes as the system: the kind's one resource.
	Submit func(ctx context.Context, req changeset.Request) (*changeset.ChangeSet, error)
	Events events.Bus
	Audit  events.AuditLog
	// StateDir is the panel's state directory.
	StateDir string
	// HashPassword makes of a password what a login's is kept as in
	// /etc/shadow, as the installer does.
	HashPassword func(password string) (string, error)
	// Images finds and installs new system images.
	Images Images
	// Interrupts lists the work under way that a restart of the server
	// breaks into.
	Interrupts func(ctx context.Context, rd store.Reader) ([]system.Effect, error)
	// Healthy says what still speaks against an image the server tries.
	Healthy func(ctx context.Context) error
	Logger  *slog.Logger
	Now     func() time.Time
	// Every is how often the stick is looked at; a minute by default.
	Every time.Duration
}

// Service looks after the stick a server runs from.
type Service struct {
	opts Options
	// checked and queued are when Run last looked for an image and asked
	// for one to be installed.
	checked, queued time.Time
	// listed says that Run has looked for copies of the panel's settings on
	// the stick, and copied is when it last tried to put one there.
	listed bool
	copied time.Time
}

// New builds a Service.
func New(opts Options) *Service {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Every <= 0 {
		opts.Every = time.Minute
	}
	return &Service{opts: opts}
}

var systemActor = auth.System("usb-stick")

// OnStick reports whether the server runs from a stick. A panel without the
// service, as in tests, is on one that doesn't.
func (s *Service) OnStick() bool { return s != nil && s.opts.OnStick }

// facts returns what the server is, when it runs from a stick.
func (s *Service) facts(ctx context.Context) (system.MachineFacts, error) {
	if !s.opts.OnStick {
		return system.MachineFacts{}, ErrNoStick.New()
	}
	facts, err := s.opts.Facts(ctx)
	if err == nil && facts.Stick == nil {
		err = ErrNoStick.New()
	}
	return facts, err
}

// get returns the kind's one resource, or nil on a server without a stick.
func (s *Service) get(ctx context.Context) (*store.Object[USBStickSpec, USBStickStatus], error) {
	page, _, err := Kind.List(ctx, s.opts.Store, store.Query{Limit: 1})
	if err != nil || len(page) == 0 {
		return nil, err
	}
	return page[0], nil
}

// Boot makes the resource on a server that runs from a stick, the first
// time the panel starts there. Settings that came from such a server to one
// with a system disk lose it.
func (s *Service) Boot(ctx context.Context) error {
	obj, err := s.get(ctx)
	if err != nil || (obj != nil) == s.opts.OnStick {
		return err
	}
	change, title := changeset.Change{Op: changeset.OpCreate, Kind: Kind.Name(), Scope: store.ServerScope(), Spec: json.RawMessage("{}")}, "Look after the USB stick"
	if obj != nil {
		change, title = changeset.Change{Op: changeset.OpDelete, Kind: Kind.Name(), ID: obj.ID}, "Forget the USB stick another server ran from"
	}
	_, err = s.opts.Submit(ctx, changeset.Request{Actor: systemActor, Title: title, Changes: []changeset.Change{change}})
	return err
}

// Run follows the stick until ctx ends, on a server that runs from one.
func (s *Service) Run(ctx context.Context) {
	if !s.opts.OnStick {
		return
	}
	tick := time.NewTicker(s.opts.Every)
	defer tick.Stop()
	for {
		s.turn(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Data says where the server keeps its own data: DataMemory, DataPool, or
// nothing on a server with a system disk.
func (s *Service) Data(ctx context.Context) (string, error) {
	obj, err := s.get(ctx)
	if err != nil || obj == nil {
		return "", err
	}
	return obj.Status.Data, nil
}

// CanStart says what keeps the server from starting again: that the stick it
// starts from isn't plugged in. A server with a system disk needs none.
func (s *Service) CanStart(ctx context.Context) error {
	obj, err := s.get(ctx)
	if err != nil || obj == nil || obj.Status.Present {
		return err
	}
	return ErrAway.New()
}

func (s *Service) turn(ctx context.Context) {
	if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
		s.opts.Logger.Warn("looking at the USB stick", "error", err)
	}
	s.prove(ctx)
	s.follow(ctx)
	s.keepCopy(ctx)
}

// Refresh looks at the stick now, and notes and announces what changed.
func (s *Service) Refresh(ctx context.Context) error {
	if obj, err := s.get(ctx); err != nil || obj == nil {
		return err
	}
	seen, err := s.look(ctx)
	if err != nil {
		return err
	}
	return s.update(ctx, func(st *USBStickStatus) { *st = seen.over(*st) })
}

// over takes over from the status before what a look at the stick doesn't
// say: which image there is to install, and what it has of the panel's
// settings.
func (st USBStickStatus) over(was USBStickStatus) USBStickStatus {
	st.Status, st.Available, st.CheckedAt, st.CheckError = was.Status, was.Available, was.CheckedAt, was.CheckError
	st.CopiedAt, st.CopyKey, st.CopyProblem = was.CopiedAt, was.CopyKey, was.CopyProblem
	// What is on the stick, or runs, needs no installing any more.
	if a := st.Available; a != nil && (a.Version == st.Image || a.Version == st.Next) {
		st.Available = nil
	}
	return st
}

// look asks the agent how the stick is doing.
func (s *Service) look(ctx context.Context) (USBStickStatus, error) {
	st, err := agent.StickStatus.Call(ctx, s.opts.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return USBStickStatus{}, err
	}
	out := USBStickStatus{
		Image: st.Image, Data: dataOf(st.Phase), Restored: st.Restored, Degraded: st.Degraded, MoveProblem: st.MoveProblem,
		Admin: st.Admin, Present: st.Present, Pending: st.Pending,
		Next: st.Next, Previous: st.Previous, Trial: st.Trial, Chosen: st.Chosen, WentBack: st.WentBack,
	}
	if st.Pool != nil {
		out.Pool = st.Pool.Name
		if storage, err := capabilities.Storage.Get(s.opts.Capabilities); err == nil {
			pools, err := storage.Pools(ctx, s.opts.Store)
			if err != nil {
				return USBStickStatus{}, err
			}
			if i := slices.IndexFunc(pools, func(p capabilities.StoragePool) bool { return p.Name == out.Pool }); i >= 0 {
				out.PoolID = pools[i].ID
			}
		}
	}
	return out, nil
}

// announce publishes what people should know of a change between two looks
// at the stick. The first look has nothing before it.
func (s *Service) announce(ctx context.Context, id store.ID, before, after USBStickStatus) {
	if s.opts.Events == nil || before.Image == "" {
		return
	}
	publish := func(t events.Type, message string) {
		data, err := json.Marshal(after)
		if err != nil {
			return
		}
		s.opts.Events.Publish(ctx, events.Event{
			Type: t.Name, Severity: t.Severity, Scope: store.ServerScope(), Kind: Kind.Name(), Subject: id, Actor: systemActor, Message: message, Data: data,
		})
	}
	if before.Present && !after.Present {
		publish(EventMissing, "The USB stick was pulled out. The server goes on, and needs the stick to start again.")
	}
	if !before.Present && after.Present {
		publish(EventBack, "The USB stick is back.")
	}
	if after.Pool != "" && before.Pool != after.Pool {
		publish(EventMoved, "The server keeps its own data on the pool "+after.Pool+" now.")
	}
	if after.MoveProblem != "" && before.MoveProblem != after.MoveProblem {
		publish(EventStayed, "The server's own data couldn't be moved: "+after.MoveProblem)
	}
	if a := after.Available; a != nil && (before.Available == nil || before.Available.Version != a.Version) {
		publish(EventFound, "The system image "+a.Version+" is available.")
	}
	if after.Next != "" && before.Next != after.Next {
		publish(EventReady, "The system image "+after.Next+" is on the USB stick, and the next start tries it.")
	}
	if before.Trial && !after.Trial && before.Image == after.Image {
		publish(EventWorks, "The system image "+after.Image+" works.")
	}
	if w := after.WentBack; w != nil && !w.ByHand && (before.WentBack == nil || before.WentBack.Image != w.Image) {
		message := "The system image " + w.Image + " didn't work, so the server went back to " + after.Image + "."
		if w.Reason != "" {
			message = "The system image " + w.Image + " didn't work, so the server went back to " + after.Image + ": " + w.Reason
		}
		publish(EventFailed, message)
	}
}

// StickProblem says why something can't be done, as an error does.
type StickProblem struct {
	Code    i18n.Code      `json:"code" doc:"The stable code of the problem, as an error's"`
	Message string         `json:"message" doc:"The problem, in English"`
	Params  map[string]any `json:"params,omitempty" doc:"What fills in the message in other languages"`
}

func problemOf(err error) *StickProblem {
	e := i18n.From(err)
	return &StickProblem{Code: e.Code, Message: e.Message, Params: e.Params}
}

// PoolChoice is a pool as a place for the server's own data.
type PoolChoice struct {
	ID        store.ID `json:"id" doc:"The pool's resource"`
	Name      string   `json:"name" doc:"The pool's name" example:"tank"`
	Type      string   `json:"type" enum:"btrfs,zfs,mdadm,parity" doc:"How the pool keeps its data"`
	SizeBytes int64    `json:"sizeBytes" doc:"The pool's usable size, in bytes"`
	FreeBytes int64    `json:"freeBytes" doc:"The space left in it, in bytes"`
	Current   bool     `json:"current,omitempty" doc:"Whether the server's own data is on it now"`
	Usable    bool     `json:"usable" doc:"Whether the server can keep its own data on it"`
	// Problem says why not.
	Problem *StickProblem `json:"problem,omitempty" doc:"Why the server can't keep its own data on it"`
	// Server is another one whose data is there.
	Server *usb.FoundServer `json:"server,omitempty" doc:"The server that ran from a USB stick and has its data on the pool: one to bring back, or whose data is set aside first"`
	// Rotational and ReadOnly are no reason against it, but worth knowing
	// before.
	Rotational bool `json:"rotational,omitempty" doc:"Whether the pool has hard disks, which the server's own data keeps awake"`
	ReadOnly   bool `json:"readOnly,omitempty" doc:"Whether the pool is read-only for everything else, as one taken in from another server is at first; the server's own data gets one folder on it"`
}

// Pools lists the server's pools as places for its own data.
func (s *Service) Pools(ctx context.Context) ([]PoolChoice, error) {
	facts, err := s.facts(ctx)
	if err != nil {
		return nil, err
	}
	list, err := s.pools(ctx, s.opts.Store, facts)
	if err != nil {
		return nil, err
	}
	out := make([]PoolChoice, 0, len(list))
	for _, p := range list {
		c := PoolChoice{
			ID: p.ID, Name: p.Name, Type: p.Type, SizeBytes: p.SizeBytes, FreeBytes: p.FreeBytes,
			Current: p.Name == facts.DataPool(), Usable: p.Refused == nil, Rotational: p.Rotational, ReadOnly: p.ReadOnly,
		}
		refused := p.Refused
		if c.Usable && !c.Current {
			found, err := s.serverOn(ctx, p)
			switch {
			case ErrNotThere.Is(err):
				c.Usable, refused = false, err
			case err != nil:
				return nil, err
			case found != nil:
				c.Server, c.Usable, refused = found, false, ErrOther.New("pool", p.Name)
			}
		}
		if refused != nil {
			c.Problem = problemOf(refused)
		}
		out = append(out, c)
	}
	return out, nil
}

// serverOn returns the server whose data is on a pool that isn't this
// one's, or nil.
func (s *Service) serverOn(ctx context.Context, p capabilities.ServerDataPool) (*usb.FoundServer, error) {
	out, err := agent.FindServer.Call(ctx, s.opts.Agent, agent.ServerDataInput{Pool: p.Name, Mount: p.Place}, agent.CallOptions{})
	if agent.ErrConflict.Is(err) {
		// What the panel knows of the pool is from before the server
		// started, as in settings that came back without it.
		return nil, ErrNotThere.New("pool", p.Name)
	}
	return out.Server, err
}

// pools returns the server's pools with what speaks against each.
func (s *Service) pools(ctx context.Context, rd store.Reader, facts system.MachineFacts) ([]capabilities.ServerDataPool, error) {
	if facts.Stick == nil {
		return nil, ErrNoStick.New()
	}
	storage, err := capabilities.Storage.Get(s.opts.Capabilities)
	if err != nil {
		return nil, ErrNoStorage.Wrap(err)
	}
	places, ok := storage.(capabilities.ServerDataPools)
	if !ok {
		return nil, ErrNoStorage.New()
	}
	return places.ServerDataPools(ctx, rd, facts.Disks)
}

// ServerLogin is the login of whoever administers the server over SSH and
// at its screen. It has nothing to do with the panel's users.
type ServerLogin struct {
	Username string   `json:"username" minLength:"1" maxLength:"32" pattern:"^[a-z][a-z0-9_-]{0,31}$" doc:"The login name, in lowercase letters, digits, hyphens and underscores" example:"anna"`
	Password string   `json:"password,omitempty" maxLength:"128" doc:"The password, which sudo asks for too. Without one, the login needs an SSH key and sudo doesn't ask. Only its hash is kept."`
	SSHKeys  []string `json:"sshKeys,omitempty" maxItems:"32" doc:"SSH public keys that sign in, one each, as a key's .pub file has it; those the login has stay when there are none here"`
}

// SetLogin makes the login that administers the server, or changes it. It
// goes past the change pipeline, whose previews and history would show the
// password's hash. With dryRun it only checks.
func (s *Service) SetLogin(ctx context.Context, actor *auth.Actor, in ServerLogin, dryRun bool) error {
	_, err := s.facts(ctx)
	if err != nil {
		return err
	}
	if in.Password == "" && len(in.SSHKeys) == 0 {
		return ErrLogin.New()
	}
	login := agent.ServerLoginInput{Username: in.Username, SSHKeys: in.SSHKeys}
	if in.Password != "" {
		if err := auth.CheckPasswordStrength(in.Password, in.Username); err != nil {
			return i18n.Invalid(i18n.Field("password", auth.ErrWeakPassword, "reason", i18n.From(err).Params["reason"]))
		}
		if login.PasswordHash, err = s.opts.HashPassword(in.Password); err != nil {
			return err
		}
	}
	_, err = agent.SetServerLogin.Call(ctx, s.opts.Agent, login, agent.CallOptions{Check: dryRun})
	if dryRun {
		return err
	}
	outcome, reason := events.OutcomeSuccess, ""
	if err != nil {
		outcome, reason = events.OutcomeFailed, i18n.From(err).Message
	}
	s.audit(ctx, actor, "set_login", outcome, reason, "Set the login "+in.Username+" that administers the server")
	if err != nil {
		return err
	}
	return s.Refresh(ctx)
}

func (s *Service) audit(ctx context.Context, actor *auth.Actor, action string, outcome events.Outcome, reason, summary string) {
	if s.opts.Audit == nil {
		return
	}
	var a auth.Actor
	if actor != nil {
		a = *actor
	}
	rec := events.AuditRecord{Actor: a, Action: Kind.Name() + "." + action, Kind: Kind.Name(), Scope: store.ServerScope(), Outcome: outcome, Reason: reason, Summary: summary}
	if err := s.opts.Audit.Record(ctx, rec); err != nil {
		s.opts.Logger.Error("writing an audit record", "action", rec.Action, "error", err)
	}
}

// Items implements inbox.Source: what someone has to do for a server that
// runs from a stick.
func (s *Service) Items(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
	if !s.opts.OnStick {
		return nil, nil
	}
	obj, err := s.get(ctx)
	if err != nil || obj == nil {
		return nil, err
	}
	st := obj.Status
	item := func(code string, severity events.Severity, title, message string, params map[string]string) inbox.Item {
		return inbox.Item{
			ID: "usb-stick:" + code, Category: inbox.CategoryAlert, Severity: severity, Code: "usb_stick_" + code, Params: params, Title: title, Message: message,
			Time: q.Now, Subject: obj.ID, Kind: Kind.Name(), Scope: store.ServerScope(), Version: code + " " + st.Pool + " " + st.MoveProblem,
			Access: inbox.Access{Permission: inbox.PermServerRead, Scope: store.ServerScope()},
			Actions: []inbox.Action{
				{Type: inbox.ActionOpenResource, Title: "Open the USB stick's settings", Target: string(obj.ID)},
				{Type: inbox.ActionDocs, Title: "Running from a USB stick", Target: "install/usb-stick"},
			},
		}
	}
	var out []inbox.Item
	if st.Data == DataMemory {
		out = append(out, item("no_pool", events.SeverityWarning, "Nothing on this server is kept yet",
			"It runs from its USB stick and forgets everything when it restarts. Choose a pool for its own data.", nil))
	}
	if st.MoveProblem != "" {
		out = append(out, item("move_failed", events.SeverityError, "The server's own data couldn't be moved", st.MoveProblem, map[string]string{"reason": st.MoveProblem}))
	}
	if p := st.CopyProblem; st.Data == DataPool && p != nil {
		out = append(out, item("no_copy", events.SeverityInfo, "The USB stick gets no copy of the panel's settings",
			"With one, they come back even if the pool with the server's data is lost. "+p.Message, map[string]string{"reason": p.Message}))
	}
	if st.Image != "" && !st.Present {
		message := "The server goes on without it, and needs it to start again."
		code := "missing"
		if st.Pending {
			code, message = "missing_pending", "The server goes on without it, and needs it to start again. Settings have changed that the stick doesn't have yet."
		}
		out = append(out, item(code, events.SeverityWarning, "The USB stick is missing", message, nil))
	}
	if st.Chosen {
		out = append(out, item("image_picked", events.SeverityInfo, "The server runs an image picked in its stick's menu",
			"The next start uses "+st.Previous+" again. To go on with "+st.Image+", keep it.", map[string]string{"image": st.Image, "next": st.Previous}))
	}
	if w := st.WentBack; w != nil && !w.ByHand {
		code, message, params := "image_failed", "The new system image "+w.Image+" didn't work, so the server runs "+st.Image+" again.", map[string]string{"image": w.Image, "running": st.Image}
		if w.Reason != "" {
			code, message, params["reason"] = "image_failed_reason", message+" The reason: "+w.Reason, w.Reason
		}
		it := item(code, events.SeverityWarning, "The server went back to the image before", message, params)
		it.Version = code + " " + w.Image
		out = append(out, it)
	}
	return out, nil
}

// errNoAction says a reconciler was asked for an action the kind lacks.
var errNoAction = errors.New("stick: there is no such action")
