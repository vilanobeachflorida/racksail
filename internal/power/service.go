package power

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
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Options configure a Service.
type Options struct {
	Store store.Store
	Agent agent.Client
	Facts func(ctx context.Context) (system.MachineFacts, error)
	Jobs  jobs.Queue
	// Capabilities have the modules' work that goes on beside the jobs.
	Capabilities *capabilities.Registry
	// CanStart says what keeps the server from starting again, such as that
	// the USB stick it starts from isn't plugged in.
	CanStart func(ctx context.Context) error
	// Submit makes changes as the system: the kind's one resource.
	Submit func(ctx context.Context, req changeset.Request) (*changeset.ChangeSet, error)
	Logger *slog.Logger
	Now    func() time.Time
}

// Service keeps the kind's one resource, and plans its actions.
type Service struct{ opts Options }

// New builds a Service.
func New(opts Options) *Service {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Service{opts: opts}
}

var systemActor = auth.System("server")

func (s *Service) get(ctx context.Context) (*store.Object[ServerSpec, ServerStatus], error) {
	page, _, err := Kind.List(ctx, s.opts.Store, store.Query{Limit: 1})
	if err != nil || len(page) == 0 {
		return nil, err
	}
	return page[0], nil
}

// ID names the resource, which what the server has of its own belongs to.
func (s *Service) ID(ctx context.Context) (store.ID, error) {
	obj, err := s.get(ctx)
	if err != nil {
		return "", err
	}
	if obj == nil {
		return "", errors.New("the server has no resource yet")
	}
	return obj.ID, nil
}

// Boot makes the resource the first time the panel starts, and notes when
// the server started: a restart of the server starts the panel too.
func (s *Service) Boot(ctx context.Context) error {
	obj, err := s.get(ctx)
	if err != nil {
		return err
	}
	if obj == nil {
		_, err := s.opts.Submit(ctx, changeset.Request{Actor: systemActor, Title: "Look after the server", Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Kind.Name(), Scope: store.ServerScope(), Spec: json.RawMessage("{}"),
		}}})
		return err
	}
	facts, err := s.opts.Facts(ctx)
	if err != nil {
		return err
	}
	return s.opts.Store.Write(ctx, store.WriteMeta{Actor: systemActor.String()}, func(tx store.Tx) error {
		obj, err := Kind.Get(ctx, tx, obj.ID)
		if err != nil || !obj.Status.started(facts) {
			return err
		}
		raw, err := json.Marshal(obj.Status)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, obj.ID, raw)
	})
}

// Retry does what Boot couldn't until it has, such as once the agent, which
// starts as the panel does, answers.
func (s *Service) Retry(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if s.Boot(ctx) == nil {
			return
		}
	}
}

// started notes when the server started, and reports whether that is news.
// What the kernel says of it moves with the clock, which is set right a
// little at a time, or by hours soon after a start.
func (st *ServerStatus) started(facts system.MachineFacts) bool {
	if facts.BootTime.IsZero() || facts.BootTime.Sub(st.StartedAt).Abs() < time.Minute {
		return false
	}
	st.StartedAt = facts.BootTime.UTC().Truncate(time.Second)
	return true
}

// Reconciler returns the reconciler of core.server.
func (s *Service) Reconciler() reconcile.Reconciler {
	return reconcile.Typed(Kind, reconciler{s})
}

type reconciler struct{ s *Service }

// Plan has nothing to do: there is nothing to set.
func (r reconciler) Plan(ctx context.Context, obj *store.Object[ServerSpec, ServerStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r reconciler) Apply(ctx context.Context, obj *store.Object[ServerSpec, ServerStatus], plan reconcile.Plan, ex reconcile.Executor) (ServerStatus, error) {
	st := obj.Status
	if facts, err := r.s.opts.Facts(ctx); err == nil {
		st.started(facts)
	}
	return st, reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.s.opts.Now())
}

func (r reconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	op, title := agent.ShutDownServer, "Shut down the server"
	if req.Action == ActionRestart {
		op, title = agent.RestartServer, "Restart the server"
		if err := r.s.opts.CanStart(ctx); err != nil {
			return reconcile.ActionPlan{}, err
		}
	}
	// What the server refuses, as while its packages change, is refused
	// before anyone confirms it.
	if _, err := op.Call(ctx, r.s.opts.Agent, agent.Empty{}, agent.CallOptions{Check: true}); err != nil {
		return reconcile.ActionPlan{}, err
	}
	effects, err := r.s.Interrupts(ctx, req.Read)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if st := req.Facts.Stick; st != nil && st.Phase == system.StickNew {
		effects = append([]system.Effect{{
			Type: system.EffectStorage, Action: "forget", Target: "everything set up on this server so far", Destructive: true,
			Detail: "the server keeps it in its memory until its own data has a pool",
		}}, effects...)
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{op.Titled(title, agent.Empty{})}, Effects: effects}}, nil
}

// Interrupts lists the work under way that stopping the server breaks into,
// with what becomes of each, for the preview of whatever stops it.
func (s *Service) Interrupts(ctx context.Context, rd store.Reader) ([]system.Effect, error) {
	work, err := capabilities.AllUnderWay(ctx, s.opts.Capabilities, rd)
	if err != nil {
		return nil, err
	}
	running, _, err := s.opts.Jobs.List(ctx, jobs.Filter{State: jobs.StateRunning, Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	for _, j := range running {
		if slices.ContainsFunc(work, func(w capabilities.Work) bool { return w.Job == j.ID }) {
			continue
		}
		w := capabilities.Work{Title: j.Title, After: capabilities.WorkEnds}
		if s.opts.Jobs.Resumes(j.Type) {
			w.After = capabilities.WorkGoesOn
		}
		work = append(work, w)
	}
	var out []system.Effect
	for _, w := range work {
		out = append(out, system.Effect{Type: system.EffectProcess, Action: "interrupt", Target: w.Title, Detail: w.After})
	}
	return out, nil
}
