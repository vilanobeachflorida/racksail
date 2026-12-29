package changeset

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Error codes.
var (
	ErrConflicts         = i18n.Define("changeset.conflicts", http.StatusConflict, "The change has {count} conflicting contributions from hooks. Resolve them before applying it.")
	ErrNotApplied        = i18n.Define("changeset.not_applied", http.StatusConflict, "Only applied changes can be undone.")
	ErrUnknownAction     = i18n.Define("changeset.unknown_action", http.StatusNotFound, "{kind} has no action called {action}.")
	ErrEmpty             = i18n.Define("changeset.empty", http.StatusUnprocessableEntity, "The request doesn't ask for any changes.")
	ErrNothingToUndo     = i18n.Define("changeset.nothing_to_undo", http.StatusConflict, "{title} can't be undone because it didn't change any settings.")
	ErrUndoing           = i18n.Define("changeset.undoing", http.StatusConflict, "{title} is already being undone.")
	ErrUndoKindGone      = i18n.Define("changeset.undo_kind_gone", http.StatusConflict, "{title} can't be undone: it would put back resources of {kind}, a kind the panel no longer has, since the add-on that adds it was removed. Installing the add-on again brings the kind back, though not what was removed with the add-on.")
	ErrDuplicateRequest  = i18n.Define("changeset.duplicate_request", http.StatusConflict, "A request with the same Idempotency-Key is still being processed. Try again in a moment.")
	ErrNotPreview        = i18n.Define("changeset.not_preview", http.StatusConflict, "{title} isn't a preview, so it can't be applied again.")
	ErrPreviewHasSecrets = i18n.Define("changeset.preview_has_secrets", http.StatusConflict, "{title} carried secret values, which previews don't keep. Send the change again to apply it.")
	ErrPreviewStale      = i18n.Define("changeset.preview_stale", http.StatusConflict, "{title} would now do something other than its preview showed. Look at the new preview, {preview}, and apply that instead.")
	ErrApplying          = i18n.Define("changeset.applying", http.StatusConflict, "{title} is already being applied.")
	ErrNotRetryable      = i18n.Define("changeset.not_retryable", http.StatusConflict, "Only a change that failed can be carried out again, and {title} is {state}.")
	ErrActionNotRepeated = i18n.Define("changeset.action_not_repeated", http.StatusConflict, "{title} stopped while running {action}, which a retry doesn't run a second time. Run {action} again instead.")
	ErrConfirmCreate     = i18n.Define("changeset.confirm_create", http.StatusUnprocessableEntity, "Creating the {kind} {expected} removes data that is there now. Type {expected} to confirm it.")
)

// ApplyJob is the job type that carries out applied change sets, and
// StopJob the one for those that restart the server or shut it down.
const (
	ApplyJob = "changeset.apply"
	StopJob  = "changeset.stop"
)

// Options are the dependencies of an Engine. Hooks, Authorizer, Runner,
// Events, Audit and Secrets may be nil; the corresponding stages are then
// skipped, and changes carrying secret values are refused.
type Options struct {
	Store      store.Store
	Kinds      *store.KindRegistry
	Runner     *reconcile.Runner
	Jobs       jobs.Queue
	Events     events.Bus
	Audit      events.AuditLog
	Hooks      Hooks
	Authorizer auth.Authorizer
	// Secrets keeps the values of sensitive fields.
	Secrets secrets.Store
	// Storage keeps change sets; nil keeps them in memory.
	Storage Storage
	// DB is the panel database, when the store, the change set storage, the
	// job queue and the audit log all keep their records in it. Applying a
	// change set then writes the settings, the change set, its job and its
	// audit records in one transaction, so they are all there or none is.
	// NewEngine takes it from the store when the store and the change set
	// storage live in the same database.
	DB        *store.DB
	Retention Retention
	// Place chooses the cluster server a new resource goes on when its
	// change names none, as the cluster's placement does; an empty answer,
	// or no Place, keeps it on the panel's own server. rd is the state the
	// change set leaves so far.
	Place func(ctx context.Context, rd store.Reader, r *store.Resource) (store.ID, error)
	// Passing are the snapshots taken before something risky that no
	// record keeps, such as an update's: how long each is kept, by how its
	// label starts. The collection deletes them after that.
	Passing map[string]time.Duration
	Log     *slog.Logger
	Now     func() time.Time
}

// Engine is the default Pipeline.
type Engine struct {
	opts      Options
	storage   Storage
	retention Retention

	mu sync.Mutex
	// claims are the change sets an undo or the apply of a preview is
	// working on, which no other may start on and retention keeps.
	claims map[store.ID]bool
	// taking counts, by change set, the applies that are taking snapshots
	// for it or haven't recorded it yet, whose snapshots the collection
	// leaves alone.
	taking map[store.ID]int
}

var _ Pipeline = (*Engine)(nil)

// NewEngine returns an engine and registers its jobs on the queue.
//
// An apply job that the panel stopped under isn't run again when the panel
// starts: its change set is marked failed, the resync carries out the
// settings it stored, and a retry of the job finishes it. A retry carries on
// from the change that didn't finish, and never runs what an action does
// once a second time, since the retry doesn't go through authorization and
// the validate hooks again.
//
// What stops the server has a job type of its own, so that it doesn't wait
// for hours behind other work, and is never left for the panel's next start
// to carry out. The panel stops under it by its own doing, which is no
// failure once its last change is done.
func NewEngine(opts Options) (*Engine, error) {
	if opts.Store == nil || opts.Kinds == nil || opts.Jobs == nil {
		return nil, errors.New("changeset: an engine needs a store, kinds and a job queue")
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Storage == nil {
		opts.Storage = NewMemoryStorage()
	}
	if opts.DB == nil {
		if st, ok := opts.Store.(*store.SQLite); ok {
			if kept, ok := opts.Storage.(*SQLStorage); ok && kept.db == st.DB() {
				opts.DB = st.DB()
			}
		}
	}
	e := &Engine{opts: opts, storage: opts.Storage, retention: opts.Retention.withDefaults(), claims: map[store.ID]bool{}, taking: map[store.ID]int{}}
	for _, t := range []jobs.Type{
		{Name: ApplyJob, Timeout: applyTimeout, Run: e.runApply, Ended: e.applyEnded, Retryable: e.retryable},
		{Name: StopJob, Timeout: applyTimeout, Run: e.runApply, Ended: e.applyEnded, Retryable: e.retryable, Workers: 1, Finished: e.carriedOut, Lapses: true},
	} {
		if err := opts.Jobs.Handle(t); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// applyTimeout bounds carrying out one change set. The commands its steps run
// have limits of their own. All of them together take hours when they copy
// the disks of several machines, as bringing over another server's does.
const applyTimeout = 72 * time.Hour

// replans is how many times a request that names no revision is planned
// before a change that keeps landing first makes it fail.
const replans = 3

// Submit implements Pipeline. A change is written only at the revision it
// was planned against, so a change that lands meanwhile is never undone.
// When that happens to a request that names no revision, which asks for the
// change whatever is there, it is planned again from what landed, the way
// it would have been planned had it come a moment later. A request that
// names a revision fails with core.conflict instead, as it asked.
func (e *Engine) Submit(ctx context.Context, req Request) (*ChangeSet, error) {
	var key string
	if !req.DryRun {
		key = idempotencyKey(CallSubmit, req.Actor, req.IdempotencyKey)
		if earlier, err := e.reserve(ctx, key); earlier != nil || err != nil {
			return earlier, err
		}
	}
	named := slices.ContainsFunc(req.Changes, func(c Change) bool { return c.Revision != 0 })
	for attempt := 1; ; attempt++ {
		p, err := e.plan(ctx, req, "", "")
		if err != nil {
			e.settle(ctx, key, "")
			return nil, err
		}
		cs, err := e.finish(ctx, p, req, key, !named && attempt < replans)
		if !errors.Is(err, errReplan) {
			return cs, err
		}
	}
}

// Get implements Pipeline.
func (e *Engine) Get(ctx context.Context, id store.ID) (*ChangeSet, error) {
	return e.storage.Get(ctx, id)
}

// List implements Pipeline.
func (e *Engine) List(ctx context.Context, q ListQuery) ([]*ChangeSet, string, error) {
	return e.storage.List(ctx, q)
}

// draft is a change set being planned: what it will change, the planned
// state of every resource it touches, and the secret values it carries.
type draft struct {
	cs      *ChangeSet
	view    *store.Overlay
	secrets map[secrets.Ref][]byte
	titles  []string
	// undoOf is the change set the draft undoes, whose deleted resources it
	// may bring back under their IDs.
	undoOf store.ID
	dryRun bool
	// recorded says the audit log already has why the request didn't go
	// through.
	recorded bool
	// planned is what was planned for each requested change, in order, so
	// a change whose spec a modify hook rewrote can be planned again.
	planned []plannedChange
	// requested are the request's changes, which a change made for others
	// looks ahead to (madeForOwners).
	requested []Change
	// madeFor are the resources of the change set an undo reverts that were
	// changed for others, as modules' hooks change them.
	madeFor map[store.ID]bool
}

// plannedChange is what planning one requested change found: the state it
// leaves its resource in, and the effects of the action's own plan, of the
// resource's reconcile and of the action's steps, which the change set lists
// in that order.
type plannedChange struct {
	state *store.Resource
	// rec is the kind's reconciler, nil for kinds without one.
	rec                   reconcile.Reconciler
	action, plan, actions []system.Effect
}

func (p *draft) reader(base secrets.Store) secrets.Reader {
	if base == nil {
		return pending{values: p.secrets}
	}
	return pending{values: p.secrets, base: base}
}

// plan runs the validate and plan stages for every change of a request. id
// is the change set's ID, or empty for a new one; undoOf is the change set
// the request undoes, if it is an undo.
func (e *Engine) plan(ctx context.Context, req Request, id, undoOf store.ID) (*draft, error) {
	if len(req.Changes) == 0 {
		return nil, ErrEmpty.New()
	}
	if id == "" {
		id = store.NewID(store.PrefixChangeSet)
	}
	now := e.opts.Now().UTC()
	p := &draft{
		// Hooks see a preview as one while it is planned, so what they
		// record of a change, such as a refusal, isn't recorded for it.
		cs: &ChangeSet{
			ID: id, Actor: req.Actor, Risk: store.RiskRead, DryRun: req.DryRun,
			State: StatePlanned, CreatedAt: now, Effects: []system.Effect{},
		},
		view:      store.NewOverlay(e.opts.Store, e.opts.Kinds),
		secrets:   map[secrets.Ref][]byte{},
		undoOf:    undoOf,
		dryRun:    req.DryRun,
		requested: req.Changes,
	}
	p.cs.UndoOf = undoOf
	if undoOf != "" {
		orig, err := e.Get(ctx, undoOf)
		if err != nil {
			return nil, err
		}
		if p.madeFor, err = e.madeForOthers(ctx, orig); err != nil {
			return nil, err
		}
	}
	for i, ch := range req.Changes {
		if err := e.planChange(ctx, p, req.Actor, ch, now); err != nil {
			return nil, atChange(err, i, len(req.Changes))
		}
	}
	cs := p.cs
	if e.opts.Hooks != nil {
		// What hooks contribute is validated as the actor's own changes are.
		ctx := planContext(ctx, req.Actor, e.opts.Authorizer, p.view)
		requested := make([]ResourceChange, len(cs.Changes))
		for i, c := range cs.Changes {
			requested[i] = c.Clone()
		}
		effects := slices.Clone(cs.Effects)
		for _, pc := range pointsOf(requested, StagePlan) {
			if err := e.opts.Hooks.Modify(ctx, pc.point, cs, pc.changes); err != nil {
				e.failed(ctx, p, requested, err)
				return nil, err
			}
		}
		if err := e.recheck(ctx, p, req.Actor, requested, effects); err != nil {
			e.failed(ctx, p, requested, err)
			return nil, err
		}
		e.confirmLast(cs, len(requested))
	}
	// Only what a filesystem holds can be kept by a snapshot: a disk that is
	// formatted or wiped whole can't, so a change that destroys nothing else
	// promises no restore.
	if len(snapshotPaths(cs.Effects)) > 0 {
		cs.Snapshot = true
	}
	if cs.Snapshot {
		e.previewSnapshots(ctx, cs)
	}
	cs.Summarize()
	cs.Title = req.Title
	if cs.Title == "" {
		cs.Title = p.titles[0]
		switch n := len(p.titles); {
		case n == 2:
			cs.Title += " and " + midSentence(p.titles[1])
		case n > 2:
			cs.Title += fmt.Sprintf(" and %d more changes", n-1)
		}
	}
	return p, nil
}

// atChange points the field errors of a change in a request with several
// changes at that change.
func atChange(err error, i, n int) error {
	var e *i18n.Error
	if n == 1 || !errors.As(err, &e) || len(e.Fields) == 0 {
		return err
	}
	c := *e
	c.Fields = make([]i18n.FieldError, len(e.Fields))
	for j, f := range e.Fields {
		f.Path = fmt.Sprintf("changes[%d].%s", i, f.Path)
		c.Fields[j] = f
	}
	return &c
}

// planChange validates one change, adds it to the plan with its effects and
// records the resource's planned state, so later changes see it. A change
// the actor isn't allowed, or that stops after being allowed, is recorded in
// the audit log.
func (e *Engine) planChange(ctx context.Context, p *draft, actor *auth.Actor, ch Change, now time.Time) (err error) {
	ctx = planContext(ctx, actor, e.opts.Authorizer, p.view)
	kind, ok := e.opts.Kinds.Get(ch.Kind)
	if !ok {
		return i18n.ErrUnknownName.New("what", "kind", "name", ch.Kind)
	}
	info := kind.Info()
	var old, next *store.Resource
	var action store.Action
	// unfit is why the kind couldn't fill in the defaults of a new
	// resource or of new settings, such as a spec whose fields have the
	// wrong types. It stops the change only once the authorizer has
	// answered, so the attempt is recorded, denied or failed, as one the
	// kind's validation refuses.
	var unfit error
	risk := info.Risks.Update
	// A change to a resource no earlier change of the draft touched is
	// planned against its stored version.
	stored := !p.view.Planned(ch.ID)
	switch ch.Op {
	case OpCreate:
		risk = info.Risks.Create
		next = &store.Resource{
			Meta: store.Meta{ID: ch.ID, Kind: info.Name, Scope: ch.Scope, Server: ch.Server, Labels: maps.Clone(ch.Labels)},
			Spec: bytes.Clone(ch.Spec),
		}
		if next.ID == "" {
			next.ID = store.NewID(info.Prefix)
		} else if err := e.checkReuse(ctx, p, next); err != nil {
			return err
		}
		if p.view.Planned(next.ID) {
			return store.ErrExists.New("what", string(next.ID))
		}
		if len(next.Spec) == 0 {
			next.Spec = json.RawMessage("{}")
		}
		// What an undo brings back goes where it was, which its change
		// names; none is the panel's own server, as it was then.
		if unfit = kind.Default(ctx, next); unfit == nil && next.Server == "" && e.opts.Place != nil && p.undoOf == "" {
			server, err := e.opts.Place(ctx, p.view, next)
			if err != nil {
				return err
			}
			next.Server = server
		}
	case OpUpdate, OpDelete, OpAction:
		r, err := p.view.Get(ctx, ch.ID)
		if err != nil {
			return err
		}
		if r.Kind != info.Name || r.Deleted() {
			return store.ErrNotFound.New("what", string(ch.ID))
		}
		old, next = r, r.Clone()
		switch ch.Op {
		case OpUpdate:
			if ch.Spec != nil {
				// New settings get the kind's defaults as a new resource's
				// do, so a field left out means for an update what its
				// description says it means.
				next.Spec = bytes.Clone(ch.Spec)
				unfit = kind.Default(ctx, next)
			}
			if ch.Labels != nil {
				next.Labels = maps.Clone(ch.Labels)
			}
		case OpDelete:
			risk = info.Risks.Delete
			next.DeletedAt = &now
		case OpAction:
			a, ok := info.Action(ch.Action)
			if !ok {
				return ErrUnknownAction.New("kind", info.Title, "action", ch.Action)
			}
			if err := store.ValidateActionInput(a, ch.Input); err != nil {
				return err
			}
			action, risk = a, a.Risk
		}
	default:
		return i18n.ErrBadRequest.New("reason", fmt.Sprintf("unknown operation %q", ch.Op))
	}
	if !risk.Valid() {
		risk = store.RiskMedium
	}
	title := changeTitle(info, ch.Op, action)

	operation := string(ch.Op)
	if ch.Op == OpAction {
		operation = ch.Action
	}
	target := auth.Target{Scope: next.Scope, Object: next.ID}
	if ch.Op == OpCreate {
		target.Object = ""
	}
	perm := auth.KindPermission(info.Name, operation)
	if e.opts.Authorizer != nil {
		if err := e.opts.Authorizer.Authorize(ctx, actor, perm, target); err != nil && !e.madeForOwners(ctx, p, actor, kind, RequestSource, next, old) {
			p.recorded = true
			e.denied(ctx, actor, perm, next, err, title)
			if old != nil && i18n.ErrForbidden.Is(err) && e.opts.Authorizer.Authorize(ctx, actor, auth.KindPermission(info.Name, "read"), target) != nil {
				// As with reads, a resource the actor may not see answers
				// as if it didn't exist.
				return store.ErrNotFound.New("what", string(ch.ID))
			}
			return err
		}
	}
	// From here on the change is allowed, so whatever stops it is recorded.
	defer func() {
		if err != nil {
			e.refusal(ctx, p, actor, perm, next, err, title)
		}
	}()
	if unfit != nil {
		return unfit
	}
	if len(ch.Secrets) > 0 {
		if ch.Op != OpCreate && ch.Op != OpUpdate {
			return i18n.Invalid(i18n.Field("secrets", i18n.ErrBadValue, "reason", "only creating or updating a resource sets secrets"))
		}
		if err := e.takeSecrets(p, info, next, ch.Secrets); err != nil {
			return err
		}
	}
	if ch.Op == OpCreate || ch.Op == OpUpdate {
		if err := validate(ctx, kind, next, old); err != nil {
			return err
		}
	}
	if ch.Op == OpCreate {
		if err := e.checkOwner(ctx, p.view, next); err != nil {
			return err
		}
		if info.Singleton {
			if err := checkSingleton(ctx, p.view, info, next); err != nil {
				return err
			}
		}
	}

	change := ResourceChange{
		Op: ch.Op, Action: ch.Action, Kind: info.Name, ID: next.ID, Scope: next.Scope, Server: next.Server,
		Revision: ch.Revision, Labels: next.Labels, After: next.Spec, Input: ch.Input, Source: RequestSource,
	}
	if old != nil {
		change.Before = old.Spec
		if ch.Op != OpDelete {
			change.LabelsBefore = old.Labels
		}
		// The spec written is the one planned from this version, so a write
		// that lands in between makes the change fail rather than be lost.
		if ch.Op != OpDelete && change.Revision == 0 && stored {
			change.Revision = old.Revision
		}
	}
	var pc plannedChange
	rec, hasReconciler := e.reconciler(info.Name)
	if hasReconciler {
		pc.rec = rec
	}
	if planner, ok := rec.(reconcile.ActionPlanner); ok && hasReconciler && ch.Op == OpAction {
		actionPlan, err := planner.PlanAction(ctx, reconcile.ActionRequest{Request: e.request(ctx, p, old), Action: ch.Action, Input: ch.Input})
		if err != nil {
			return err
		}
		if actionPlan.Spec != nil {
			next.Spec = actionPlan.Spec
			change.After = actionPlan.Spec
			if err := validate(ctx, kind, next, old); err != nil {
				return err
			}
		}
		change.Steps = actionPlan.Plan.Steps
		change.Checks = actionPlan.Plan.Checks
		pc.action = slices.Clone(actionPlan.Plan.Effects)
	}
	if ch.Op != OpDelete {
		diff, err := Diff(change.Before, change.After)
		if err != nil {
			return err
		}
		change.Diff = Redact(diff, store.SensitiveFields(info))
	}

	cs := p.cs
	cs.Changes = append(cs.Changes, change)
	if e.opts.Hooks != nil {
		if err := e.opts.Hooks.Validate(ctx, HookPoint(info.Name, operation, StageValidate), cs, &cs.Changes[len(cs.Changes)-1]); err != nil {
			return err
		}
	}
	p.view.Put(next)
	if reconciles(pc.rec, change) {
		if pc.plan, err = e.planEffects(ctx, p, p.view, pc.rec, next); err != nil {
			return err
		}
	}
	if err := confirmCreate(info, ch, next, pc.plan); err != nil {
		return err
	}
	pc.action = onServer(pc.action, next.Server)
	pc.actions = onServer(e.stepEffects(ctx, change.Steps, next.ID, next.Server), next.Server)
	pc.state = next.Clone()
	p.planned = append(p.planned, pc)
	cs.Effects = append(cs.Effects, pc.effects()...)
	cs.Risk = store.MaxRisk(cs.Risk, risk)
	p.titles = append(p.titles, title)
	return nil
}

// confirmCreate refuses a create that removes data, as making a pool
// formats its disks, unless whoever asked for it typed the value of the
// field its kind names again, as the change's Confirm. Previews are held
// to it too, so applying one never asks for what it didn't carry.
func confirmCreate(info *store.KindInfo, ch Change, r *store.Resource, plan []system.Effect) error {
	if ch.Op != OpCreate || info.ConfirmCreate == "" || !slices.ContainsFunc(plan, func(e system.Effect) bool { return e.Destructive }) {
		return nil
	}
	var fields map[string]json.RawMessage
	var want string
	if json.Unmarshal(r.Spec, &fields) == nil {
		json.Unmarshal(fields[info.ConfirmCreate], &want)
	}
	if ch.Confirm != want || want == "" {
		return ErrConfirmCreate.New("kind", midSentence(info.Title), "expected", want)
	}
	return nil
}

// effects lists what a planned change does to the machine, in the order the
// change set lists it.
func (pc plannedChange) effects() []system.Effect {
	return slices.Concat(pc.action, pc.plan, pc.actions)
}

// reconciles reports whether applying a change reconciles its resource: every
// change of a kind with a reconciler, but an action that keeps the settings,
// whose own plan says what it does.
func reconciles(rec reconcile.Reconciler, c ResourceChange) bool {
	return rec != nil && (c.Op != OpAction || !bytes.Equal(c.Before, c.After))
}

// planEffects asks a resource's reconciler what bringing the machine in line
// with r does, with the steps' effects as the agent's check mode finds them.
// view is the state the change set leaves when r is planned.
func (e *Engine) planEffects(ctx context.Context, p *draft, view store.Reader, rec reconcile.Reconciler, r *store.Resource) ([]system.Effect, error) {
	plan, err := rec.Plan(ctx, reconcile.Request{Resource: r, Read: view, Facts: e.facts(ctx, r.Server), Secrets: p.reader(e.opts.Secrets)})
	if err != nil {
		return nil, err
	}
	return onServer(append(slices.Clone(plan.Effects), e.stepEffects(ctx, plan.Steps, r.ID, r.Server)...), r.Server), nil
}

// onServer marks effects as happening on the cluster server a resource is
// placed on.
func onServer(effects []system.Effect, server store.ID) []system.Effect {
	if server == "" {
		return effects
	}
	for i := range effects {
		effects[i].Server = string(server)
	}
	return effects
}

// planContext is the context a change is validated in. A kind's
// validation can ask what the actor may do, such as whether they may
// create an account for the reseller it names, and read the state the
// change set leaves, such as the other users a change of roles affects.
func planContext(ctx context.Context, actor *auth.Actor, authorizer auth.Authorizer, view *store.Overlay) context.Context {
	ctx = auth.WithAuthorizer(auth.WithActor(ctx, actor), authorizer)
	return store.WithReader(ctx, planned{view})
}

// planned lets validation read a draft's planned state and nothing more.
type planned struct{ view *store.Overlay }

func (p planned) Get(ctx context.Context, id store.ID) (*store.Resource, error) {
	return p.view.Get(ctx, id)
}

func (p planned) List(ctx context.Context, q store.Query) (*store.Page, error) {
	return p.view.List(ctx, q)
}

// changeTitle describes a change for people, such as "Update site" or
// "Deploy site". An action's title of more than a verb, such as "Check now",
// doesn't take the kind's name after it, so such an action has a change title
// of its own, or else its summary says what the change does.
func changeTitle(info *store.KindInfo, op Op, action store.Action) string {
	verb := map[Op]string{OpCreate: "Create", OpUpdate: "Update", OpDelete: "Delete"}[op]
	if op == OpAction {
		if action.ChangeTitle != "" {
			return action.ChangeTitle
		}
		verb = action.Title
		if verb == "" {
			verb = strings.ToUpper(action.Name[:1]) + strings.ReplaceAll(action.Name[1:], "_", " ")
		}
		if strings.Contains(verb, " ") && action.Summary != "" {
			return strings.TrimSuffix(action.Summary, ".")
		}
	}
	return verb + " " + midSentence(info.Title)
}

// midSentence writes a title as it goes in the middle of a sentence:
// lowercased, unless its first word is a name or an abbreviation, such as
// OpenID or DNS.
func midSentence(title string) string {
	r, size := utf8.DecodeRuneInString(title)
	if rest, _, _ := strings.Cut(title[size:], " "); size == 0 || strings.ContainsFunc(rest, unicode.IsUpper) {
		return title
	}
	return string(unicode.ToLower(r)) + title[size:]
}

// checkReuse refuses a chosen ID that a purged resource had, unless the
// draft undoes the change set that deleted it; the store refuses it too, but
// this says so before anything is planned.
func (e *Engine) checkReuse(ctx context.Context, p *draft, r *store.Resource) error {
	if r.Scope.Level == "" {
		// The scope is checked later; the kind's own fills it in.
		return nil
	}
	history, err := e.opts.Store.History(ctx, r.ID)
	switch {
	case store.ErrNotFound.Is(err):
		return nil
	case err != nil:
		return err
	}
	if last := history[len(history)-1]; !last.Deleted {
		return store.ErrExists.New("what", string(r.ID))
	}
	return store.CheckReuse(history, r, p.undoOf)
}

// checkOwner makes sure the account or reseller a new resource belongs to
// exists: stored and not being removed, or created by an earlier change of
// the change set. Otherwise the resource would sit outside every account,
// seen only by the server's admins and left out of the account's archive,
// and an account made later with that ID would inherit it. Owners belong to
// themselves, so a new account names itself. A server's resources have no
// owner to check. While no kind keeps the owners of a level, as resellers
// until the module that keeps them is built in, nothing can belong there,
// and the refusal says so rather than that one owner is missing.
func (e *Engine) checkOwner(ctx context.Context, view store.Reader, r *store.Resource) error {
	level := r.Scope.Level
	if level != store.ScopeAccount && level != store.ScopeReseller {
		return nil
	}
	owners, known := e.opts.Kinds.OwnerKind(level)
	if !known {
		return i18n.Invalid(i18n.Field("scope.level", i18n.ErrBadValue, "reason", "this panel keeps no "+string(level)+"s for it to belong to"))
	}
	if r.Kind == owners.Info().Name && r.Scope.ID == r.ID {
		return nil
	}
	owner, err := view.Get(ctx, r.Scope.ID)
	switch {
	case err != nil && !store.ErrNotFound.Is(err):
		return err
	case err == nil && owner.Kind == owners.Info().Name && !owner.Deleted():
		return nil
	}
	what := strings.ToUpper(string(level[:1])) + string(level[1:]) + " " + string(r.Scope.ID)
	return i18n.Invalid(i18n.Field("scope.id", i18n.ErrNotFound, "what", what))
}

// checkSingleton refuses a second resource of a kind that has one per scope
// when it's planned, as the store would when it's written, so no hook plans
// for it and dry runs answer as applying would.
func checkSingleton(ctx context.Context, view store.Reader, info *store.KindInfo, r *store.Resource) error {
	page, err := view.List(ctx, store.Query{Kind: info.Name, Scope: &r.Scope})
	if err != nil {
		return err
	}
	for _, other := range page.Items {
		if other.ID != r.ID && !other.Deleted() {
			return store.ErrExists.New("what", info.Title)
		}
	}
	return nil
}

// validate runs a kind's validation and checks its secret fields.
func validate(ctx context.Context, kind store.Kind, next, old *store.Resource) error {
	if err := kind.Validate(ctx, next, old); err != nil {
		return err
	}
	return checkSecretRefs(kind.Info(), next)
}

// pointChanges is a hook point and the changes it is about.
type pointChanges struct {
	point   string
	changes []int
}

// pointsOf groups changes by the hook point of a stage, in the order the
// points first appear.
func pointsOf(changes []ResourceChange, stage Stage) []pointChanges {
	var out []pointChanges
	index := map[string]int{}
	for i, c := range changes {
		op := string(c.Op)
		if c.Op == OpAction {
			op = c.Action
		}
		point := HookPoint(c.Kind, op, stage)
		j, ok := index[point]
		if !ok {
			j = len(out)
			index[point] = j
			out = append(out, pointChanges{point: point})
		}
		out[j].changes = append(out[j].changes, i)
	}
	return out
}

func (e *Engine) reconciler(kind string) (reconcile.Reconciler, bool) {
	if e.opts.Runner == nil || e.opts.Runner.Registry == nil {
		return nil, false
	}
	return e.opts.Runner.Registry.For(kind)
}

// request is what a reconciler plans a preview against: the planned state of
// the change set, the facts of the machine and the secrets it carries.
func (e *Engine) request(ctx context.Context, p *draft, r *store.Resource) reconcile.Request {
	return reconcile.Request{Resource: r, Read: p.view, Facts: e.facts(ctx, r.Server), Secrets: p.reader(e.opts.Secrets)}
}

func (e *Engine) facts(ctx context.Context, server store.ID) system.MachineFacts {
	if e.opts.Runner == nil || e.opts.Runner.Facts == nil {
		return system.MachineFacts{}
	}
	f, err := e.opts.Runner.Facts(ctx, server)
	if err != nil {
		e.opts.Log.Warn("reading machine facts for a preview", "error", err)
	}
	return f
}

// stepEffects asks the agent what each step would change. Steps that can't
// be checked yet, because an earlier step must run first, fall back to the
// operation's own description.
func (e *Engine) stepEffects(ctx context.Context, steps []agent.Step, owner, server store.ID) []system.Effect {
	var out []system.Effect
	var client agent.Client
	if e.opts.Runner != nil && e.opts.Runner.Agent != nil {
		// A server that can't be reached is described from the steps alone.
		client, _ = e.opts.Runner.AgentFor(ctx, server)
	}
	for _, s := range steps {
		if client != nil {
			results, err := agent.Execute(ctx, client, []agent.Step{s}, agent.CallOptions{Check: true, Owner: owner}, nil)
			if err == nil {
				if len(results) == 1 && results[0].Result != nil {
					out = append(out, results[0].Result.Effects...)
				}
				continue
			}
		}
		static, err := agent.PlannedEffects([]agent.Step{s})
		if err != nil {
			e.opts.Log.Warn("describing a step", "op", s.Op, "error", err)
			continue
		}
		out = append(out, static...)
	}
	return out
}

// storedRequest keeps what applying a preview by its ID needs: the changes
// as asked for, with the IDs the plan chose for new resources and without
// secret values, and whether they came from outside the panel's own code,
// so applying them holds them to what such changes may do as their preview
// was (store.WithOutsideChanges).
func storedRequest(ctx context.Context, req Request, cs *ChangeSet) *StoredRequest {
	out := &StoredRequest{Title: req.Title, Changes: make([]Change, len(req.Changes)), Outside: store.OutsideChanges(ctx)}
	for i, ch := range req.Changes {
		c := ch.clone()
		if len(c.Secrets) > 0 {
			out.HadSecrets = true
		}
		c.Secrets = nil
		if c.Op == OpCreate && c.ID == "" && i < len(cs.Changes) {
			c.ID = cs.Changes[i].ID
		}
		out.Changes[i] = c
	}
	return out
}

// errReplan says a request is to be planned again: another change of a
// resource it changes landed between its planning and its writes.
var errReplan = errors.New("changeset: planned against a version that changed meanwhile")

// finish returns a planned change set as a preview, or applies it. With
// replan, a conflict with a change that landed meanwhile is errReplan, and
// nothing about the attempt is recorded.
func (e *Engine) finish(ctx context.Context, p *draft, req Request, key string, replan bool) (*ChangeSet, error) {
	cs := p.cs
	cs.DryRun = req.DryRun
	if req.DryRun {
		if err := e.checkWrites(ctx, cs); err != nil {
			return nil, err
		}
		if err := e.save(ctx, cs, storedRequest(ctx, req, cs)); err != nil {
			return nil, err
		}
		return cs.Clone(), nil
	}
	if len(cs.Conflicts) > 0 {
		err := ErrConflicts.New("count", len(cs.Conflicts))
		e.failed(ctx, p, cs.Changes, err)
		e.settle(ctx, key, "")
		return cs.Clone(), err
	}
	if req.Confirm != nil {
		if err := req.Confirm(ctx, cs.Clone()); err != nil {
			e.settle(ctx, key, "")
			return nil, err
		}
	}
	written, err := e.apply(ctx, cs, p.secrets, key)
	if !written {
		if replan && store.ErrConflict.Is(err) {
			return nil, errReplan
		}
		e.failed(ctx, p, cs.Changes, err)
		e.settle(ctx, key, "")
		return nil, err
	}
	// The answer is the change set as kept, even when the client that asked
	// went away meanwhile.
	if kept, getErr := e.Get(context.WithoutCancel(ctx), cs.ID); getErr == nil {
		cs = kept
	}
	return cs, err
}

// errRollback ends the transaction of a dry run without writing anything.
var errRollback = errors.New("changeset: dry run")

// checkWrites makes the store writes of a change set in a transaction that
// is thrown away, so a preview reports what applying it would run into,
// such as a name another resource already uses.
func (e *Engine) checkWrites(ctx context.Context, cs *ChangeSet) error {
	err := e.opts.Store.Write(ctx, writeMeta(cs), func(tx store.Tx) error {
		if err := writeChanges(ctx, tx, cs.Changes); err != nil {
			return err
		}
		return errRollback
	})
	if errors.Is(err, errRollback) {
		return nil
	}
	return err
}

// apply takes the snapshots a risky change set needs and stores the secret
// values, then writes every change, keeps the change set, queues the job
// that carries out the system changes, settles the idempotency key and
// records each change in the audit log. In the panel database (Options.DB)
// that is one transaction: either all of it is there or none of it is, and
// the job starts once it commits. Otherwise each write commits on its own,
// and when one fails after the settings were written, the change set is
// kept as failed and the reconcile queue (reconcile.Runner.Run) carries the
// changes out. It reports whether the settings were written.
func (e *Engine) apply(ctx context.Context, cs *ChangeSet, values map[secrets.Ref][]byte, key string) (bool, error) {
	// What a change that didn't happen left behind goes, whether or not the
	// client is still there.
	cleanup := context.WithoutCancel(ctx)
	// Snapshots come first, so nothing changes when they can't be taken.
	if cs.Snapshot {
		defer e.holdSnapshots(cs.ID)()
		if err := e.takeSnapshots(ctx, cs); err != nil {
			return false, err
		}
	}
	var stored []secrets.Ref
	if len(values) > 0 {
		var err error
		if stored, err = e.putSecrets(ctx, values); err != nil {
			e.dropSnapshots(cleanup, cs.Snapshots)
			return false, err
		}
	}
	// Once the writes start they finish, even when the client that asked
	// goes away meanwhile; before that, nothing is written for a client that
	// is gone.
	if err := ctx.Err(); err != nil {
		e.dropSecrets(cleanup, stored)
		e.dropSnapshots(cleanup, cs.Snapshots)
		return false, err
	}
	var wrote bool
	var undone *ChangeSet
	var was State
	err := e.atomically(context.WithoutCancel(ctx), func(ctx context.Context) error {
		// An undo goes through only with the change set it undoes marked,
		// which a retry carrying that one out again meanwhile prevents. It
		// is marked before anything is written, so a refusal leaves nothing
		// written, even where each write commits on its own.
		if cs.UndoOf != "" {
			var err error
			if undone, was, err = e.markUndone(ctx, cs.UndoOf); err != nil {
				return err
			}
		}
		err := e.opts.Store.Write(ctx, writeMeta(cs), func(tx store.Tx) error {
			return writeChanges(ctx, tx, cs.Changes)
		})
		if err != nil {
			return err
		}
		wrote = true
		return e.record(ctx, cs, key, undone)
	})
	switch {
	case err == nil:
		return true, nil
	case wrote && e.opts.DB == nil:
		// The settings are written and stay, and so does the mark on the
		// change set an undo undoes; what couldn't be recorded is logged,
		// and the change set is kept as failed.
		e.opts.Log.Error("recording an applied change set", "changeSet", cs.ID, "error", err)
		cs.State, cs.Error = StateFailed, i18n.From(err).Message
		if saveErr := e.save(cleanup, cs, nil); saveErr != nil {
			e.opts.Log.Error("keeping an applied change set", "changeSet", cs.ID, "error", saveErr)
		}
		e.settle(cleanup, key, cs.ID)
		return true, err
	case undone != nil && e.opts.DB == nil:
		// Nothing was written, and no transaction takes the mark back.
		e.unmarkUndone(cleanup, cs.UndoOf, was)
	}
	cs.State, cs.Job = StatePlanned, ""
	e.dropSecrets(cleanup, stored)
	e.dropSnapshots(cleanup, cs.Snapshots)
	return false, err
}

// record keeps a change set whose settings were just written, queues its
// job, settles the request's idempotency key, says that the change set it
// undoes, which apply marked as undone, is undone, and records each change
// in the audit log.
func (e *Engine) record(ctx context.Context, cs *ChangeSet, key string, undone *ChangeSet) error {
	if undone != nil {
		e.afterCommit(ctx, func() { e.publishSet(ctx, events.ChangeSetUndone, undone, cs.ID) })
	}
	// The change set is kept before its job is queued: a queue outside the
	// panel database may start the job right away, and the job reads it.
	cs.State = StateApplying
	if err := e.save(ctx, cs, nil); err != nil {
		return err
	}
	typ := ApplyJob
	if slices.ContainsFunc(cs.Changes, e.stopsServer) {
		typ = StopJob
	}
	job, err := e.opts.Jobs.Enqueue(ctx, typ, cs.ID, jobs.Options{Title: cs.Title, Actor: cs.Actor, ChangeSet: cs.ID, Scope: cs.Owner()})
	if err != nil {
		return err
	}
	cs.Job = job.ID
	// The job may already have started and claimed the change set.
	if _, err := e.storage.Update(ctx, cs.ID, func(s *ChangeSet) error {
		if s.Job == "" {
			s.Job = job.ID
		}
		return nil
	}); err != nil {
		return err
	}
	if key != "" {
		if err := e.storage.SettleKey(ctx, key, cs.ID, e.opts.Now()); err != nil {
			return err
		}
	}
	for _, c := range cs.Changes {
		r := &store.Resource{Meta: store.Meta{ID: c.ID, Kind: c.Kind, Scope: c.Scope}}
		if err := e.auditRecord(ctx, cs.Actor, string(changePermission(c)), r, cs.ID, events.OutcomeSuccess, nil, cs.Title); err != nil {
			return err
		}
	}
	return nil
}

// stopsServer reports whether a change restarts the server or shuts it
// down.
func (e *Engine) stopsServer(c ResourceChange) bool {
	if c.Op != OpAction {
		return false
	}
	k, ok := e.opts.Kinds.Get(c.Kind)
	if !ok {
		return false
	}
	a, ok := k.Info().Action(c.Action)
	return ok && a.StopsServer
}

// carriedOut reports whether every change of a job's change set is done,
// which a job that stopped the server may not have got to say.
func (e *Engine) carriedOut(ctx context.Context, job *jobs.Job) bool {
	var id store.ID
	if err := json.Unmarshal(job.Args, &id); err != nil {
		return false
	}
	cs, err := e.Get(ctx, id)
	return err == nil && !slices.ContainsFunc(cs.Changes, func(c ResourceChange) bool { return c.State != ChangeDone })
}

// atomically runs fn so that the writes it makes commit together, when the
// engine has the panel database; otherwise each write commits on its own.
func (e *Engine) atomically(ctx context.Context, fn func(ctx context.Context) error) error {
	if e.opts.DB == nil {
		return fn(ctx)
	}
	return e.opts.DB.Atomic(ctx, fn)
}

// afterCommit runs fn once what was written with ctx is committed, which is
// at once outside a transaction.
func (e *Engine) afterCommit(ctx context.Context, fn func()) {
	if e.opts.DB == nil {
		fn()
		return
	}
	e.opts.DB.AfterCommit(ctx, fn)
}

// writeMeta is what the store records with the writes of a change set.
func writeMeta(cs *ChangeSet) store.WriteMeta {
	return store.WriteMeta{ChangeSet: cs.ID, Actor: cs.Actor.String(), UndoOf: cs.UndoOf}
}

func writeChanges(ctx context.Context, tx store.Tx, changes []ResourceChange) error {
	for _, c := range changes {
		if err := writeChange(ctx, tx, c); err != nil {
			return err
		}
	}
	return nil
}

func writeChange(ctx context.Context, tx store.Tx, c ResourceChange) error {
	switch c.Op {
	case OpCreate:
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: c.ID, Kind: c.Kind, Scope: c.Scope, Server: c.Server, Labels: c.Labels}, Spec: c.After})
	case OpDelete:
		return tx.Delete(ctx, c.ID, c.Revision)
	case OpUpdate, OpAction:
		if c.Op == OpAction && bytes.Equal(c.Before, c.After) {
			return nil
		}
		cur, err := tx.Get(ctx, c.ID)
		if err != nil {
			return err
		}
		cur.Spec, cur.Labels, cur.Revision = c.After, c.Labels, c.Revision
		return tx.Update(ctx, cur)
	}
	return fmt.Errorf("unknown operation %q", c.Op)
}

// runApply is the job that carries out a change set: each change that isn't
// done yet, in order, until one fails. A change is marked as started before
// it runs and as done once it is in place, so a retry carries on from the
// change that didn't finish.
func (e *Engine) runApply(ctx context.Context, job *jobs.Job, args json.RawMessage, r jobs.Reporter) (any, error) {
	var id store.ID
	if err := json.Unmarshal(args, &id); err != nil {
		return nil, err
	}
	cs, err := e.claim(ctx, id, job)
	if err != nil {
		return nil, err
	}
	// Records outlive the job's context, so a canceled job still says how
	// its change set ended.
	record := context.WithoutCancel(ctx)
	total := int64(len(cs.Changes))
	var failure error
	for i, c := range cs.Changes {
		if c.State == ChangeDone {
			continue
		}
		r.Progress(int64(i), total, "Applying "+cs.Title)
		if err := e.markChange(record, cs.ID, job.ID, i, ChangeStarted, nil); err != nil {
			failure = err
			break
		}
		output, err := e.applyChange(ctx, c, laterThan(cs.Changes, i), r)
		if stopped := jobs.Stopped(ctx); stopped != nil && (err != nil || !e.stopsServer(c)) {
			if jobs.ErrInterrupted.Is(stopped) {
				// The panel is stopping: the job is reported as interrupted
				// when it starts again, which marks the change set failed.
				return nil, stopped
			}
			// Canceled or out of time; whatever the change got to is
			// unknown, so it doesn't count as done.
			err = stopped
		}
		eventType, severity, msg := e.eventType(c), events.SeverityInfo, e.eventMessage(c)
		if err != nil {
			eventType, severity, msg = c.Kind+".failed", events.SeverityError, i18n.From(err).Message
			r.Log(slog.LevelError, "applying failed", "resource", c.ID, "error", msg)
		}
		e.publish(record, events.Event{
			Type: eventType, Severity: severity, Subject: c.ID, Kind: c.Kind, Scope: c.Scope,
			Actor: cs.Actor, ChangeSet: cs.ID, Job: job.ID, Message: msg, Data: output,
		})
		if err != nil {
			failure = err
			if len(output) > 0 {
				e.update(record, cs.ID, func(s *ChangeSet) { s.Changes[i].Output = output })
			}
			break
		}
		if err := e.markChange(record, cs.ID, job.ID, i, ChangeDone, output); err != nil {
			// The change is in place; only a retry would run it again.
			e.opts.Log.Warn("recording a change as done", "changeSet", cs.ID, "change", i, "error", err)
		}
	}
	now := e.opts.Now().UTC()
	final, err := e.storage.Update(record, cs.ID, func(s *ChangeSet) error {
		if s.State != StateApplying || s.Job != job.ID {
			return errNotClaimed
		}
		if failure != nil {
			s.State, s.Error = StateFailed, i18n.From(failure).Message
		} else {
			s.State, s.Error, s.AppliedAt = StateApplied, "", &now
		}
		return nil
	})
	if err != nil {
		e.opts.Log.Error("recording how a change set ended", "changeSet", cs.ID, "error", err)
		return nil, err
	}
	setEvent := events.ChangeSetApplied
	if failure != nil {
		setEvent = events.ChangeSetFailed
	}
	e.publishSet(record, setEvent, final, "")
	if failure == nil && e.opts.Hooks != nil {
		for _, pc := range pointsOf(final.Changes, StageApplied) {
			e.opts.Hooks.Applied(record, pc.point, final.Clone(), pc.changes)
		}
	}
	r.Progress(total, total, "Done")
	result := map[string]any{"changeSet": cs.ID, "state": final.State}
	outputs := map[int]json.RawMessage{}
	for i, c := range final.Changes {
		if len(c.Output) > 0 {
			outputs[i] = c.Output
		}
	}
	if len(outputs) > 0 {
		result["outputs"] = outputs
	}
	return result, failure
}

type applyingKey struct{}

// applying is the change a change set's job carries out, and the resources
// the changes it carries out next are of.
type applying struct {
	id    store.ID
	op    Op
	later map[store.ID]bool
}

// laterThan returns the resources of the changes after the i-th that
// aren't done yet.
func laterThan(changes []ResourceChange, i int) map[store.ID]bool {
	later := map[store.ID]bool{}
	for _, c := range changes[i+1:] {
		if c.State != ChangeDone {
			later[c.ID] = true
		}
	}
	return later
}

// Applying returns the resource and the operation of the change a change
// set's job carries out in ctx, as its reconcile sees it, for work that
// only the change that asked for it does, whether the change set first
// applies or a retry carries it on, and never the resync.
func Applying(ctx context.Context) (store.ID, Op, bool) {
	a, ok := ctx.Value(applyingKey{}).(applying)
	return a.id, a.op, ok
}

// AppliesLater reports whether the change set's job carrying out a change
// in ctx carries out a change of the resource id after it, and so
// reconciles the resource then: what the resource waits for needn't have
// it reconciled on its own.
func AppliesLater(ctx context.Context, id store.ID) bool {
	a, ok := ctx.Value(applyingKey{}).(applying)
	return ok && a.later[id]
}

// errNotClaimed is the update of a change set a job no longer carries out.
var errNotClaimed = errors.New("changeset: the change set isn't this job's to carry out")

// claim makes a change set the job's to carry out: the one it was queued
// for, or, when the job retries an earlier one, a change set that failed and
// can be carried on with. Only one job carries out a change set at a time,
// and one that was undone or applied never runs again.
func (e *Engine) claim(ctx context.Context, id store.ID, job *jobs.Job) (*ChangeSet, error) {
	return e.storage.Update(context.WithoutCancel(ctx), id, func(s *ChangeSet) error {
		switch {
		case s.State == StateApplying && (s.Job == "" || s.Job == job.ID):
			// The job it was queued with, which may start before the change
			// set records it.
		case s.State == StateFailed && job.RetryOf != "":
			if e.claimed(id) {
				return ErrUndoing.New("title", s.Title)
			}
			if err := e.canCarryOn(s); err != nil {
				return err
			}
			s.Error = ""
		default:
			return ErrNotRetryable.New("title", s.Title, "state", string(s.State))
		}
		s.State, s.Job = StateApplying, job.ID
		return nil
	})
}

// markChange records how far carrying out one change got, and its output.
func (e *Engine) markChange(ctx context.Context, id, job store.ID, i int, state ChangeState, output json.RawMessage) error {
	_, err := e.storage.Update(ctx, id, func(s *ChangeSet) error {
		if s.State != StateApplying || s.Job != job || i >= len(s.Changes) {
			return errNotClaimed
		}
		s.Changes[i].State = state
		if len(output) > 0 {
			s.Changes[i].Output = output
		}
		return nil
	})
	return err
}

// canCarryOn says whether a retry may carry on with a change set that
// failed. Changes before the one that failed are done and later ones never
// started, so only the one that failed may have done something already; a
// retry runs it again unless it is an action that may already have done what
// it does once.
func (e *Engine) canCarryOn(cs *ChangeSet) error {
	for _, c := range cs.Changes {
		switch {
		case c.State == ChangeDone:
			continue
		case c.State == ChangeStarted && c.Op == OpAction && e.runsOnce(c):
			title := c.Action
			if k, ok := e.opts.Kinds.Get(c.Kind); ok {
				if a, ok := k.Info().Action(c.Action); ok && a.Title != "" {
					title = a.Title
				}
			}
			return ErrActionNotRepeated.New("title", cs.Title, "action", title)
		}
		return nil
	}
	return nil
}

// runsOnce reports whether an action's change does something besides
// bringing the resource in line with its settings: steps of its own, or work
// in the panel.
func (e *Engine) runsOnce(c ResourceChange) bool {
	if len(c.Steps) > 0 {
		return true
	}
	rec, ok := e.reconciler(c.Kind)
	if !ok {
		return false
	}
	_, applies := rec.(reconcile.ActionApplier)
	return applies
}

// retryable is the apply job's check before a retry: its change set must
// have failed in a way a retry can carry on from.
func (e *Engine) retryable(ctx context.Context, job *jobs.Job) error {
	var id store.ID
	if err := json.Unmarshal(job.Args, &id); err != nil {
		return err
	}
	cs, err := e.Get(ctx, id)
	if err != nil {
		return err
	}
	if cs.State != StateFailed {
		return ErrNotRetryable.New("title", cs.Title, "state", string(cs.State))
	}
	if e.claimed(cs.ID) {
		return ErrUndoing.New("title", cs.Title)
	}
	return e.canCarryOn(cs)
}

// applyEnded keeps a change set in line with its job when the job couldn't
// say how it ended itself: canceled before it started, or cut short by the
// panel stopping, which the next start reports.
func (e *Engine) applyEnded(ctx context.Context, job *jobs.Job) {
	var id store.ID
	if err := json.Unmarshal(job.Args, &id); err != nil {
		return
	}
	now := e.opts.Now().UTC()
	cs, err := e.storage.Update(ctx, id, func(s *ChangeSet) error {
		if s.State != StateApplying || (s.Job != "" && s.Job != job.ID) {
			return errNotClaimed
		}
		s.Job = job.ID
		switch {
		case job.State == jobs.StateSucceeded:
			s.State, s.AppliedAt = StateApplied, &now
		case job.Error != nil:
			s.State, s.Error = StateFailed, job.Error.Message
		default:
			s.State, s.Error = StateFailed, i18n.ErrInternal.New().Message
		}
		return nil
	})
	switch {
	case errors.Is(err, errNotClaimed) || store.ErrNotFound.Is(err):
		return
	case err != nil:
		e.opts.Log.Error("recording how a change set's job ended", "changeSet", id, "job", job.ID, "error", err)
		return
	}
	t := events.ChangeSetFailed
	if cs.State == StateApplied {
		t = events.ChangeSetApplied
	}
	e.publishSet(ctx, t, cs, "")
}

// applyChange carries out one change: an action's own steps, then the
// resource's reconcile, which verifies its result with the plan's checks,
// then the panel's own part of an action, then the checks of the action.
// It returns the action's output. An action that stops the server is only
// its steps: there are moments left to say that it is done.
func (e *Engine) applyChange(ctx context.Context, c ResourceChange, later map[store.ID]bool, r jobs.Reporter) (json.RawMessage, error) {
	runner := e.opts.Runner
	ctx = context.WithValue(ctx, applyingKey{}, applying{id: c.ID, op: c.Op, later: later})
	// The change's steps are numbered in the order they run, the action's
	// own first and then those of every plan the reconcile runs, so steps
	// with the same title in different plans still read apart in the log.
	step := 0
	progress := func(id store.ID, _ int, s agent.Step) {
		step++
		title := s.Title
		if title == "" {
			title = s.Op
		}
		r.Log(slog.LevelInfo, title, "resource", id, "step", step)
	}
	if len(c.Steps) > 0 {
		if runner == nil || runner.Agent == nil {
			return nil, errors.New("changeset: there is no agent to run the action's steps")
		}
		client, err := runner.AgentFor(ctx, c.Server)
		if err != nil {
			return nil, err
		}
		if _, err := agent.Execute(ctx, client, c.Steps, agent.CallOptions{Owner: c.ID}, func(i int, s agent.Step) { progress(c.ID, i, s) }); err != nil {
			return nil, err
		}
	}
	if e.stopsServer(c) {
		return nil, nil
	}
	rec, hasReconciler := e.reconciler(c.Kind)
	switch {
	case hasReconciler:
		if err := runner.Reconcile(ctx, c.ID, progress); err != nil && !e.purgedAlready(ctx, c) {
			return nil, err
		}
	case c.Op == OpDelete:
		if err := e.opts.Store.Write(ctx, store.WriteMeta{Actor: "system:changeset"}, func(tx store.Tx) error { return tx.Purge(ctx, c.ID) }); err != nil && !e.purgedAlready(ctx, c) {
			return nil, err
		}
	default:
		if err := e.markStored(ctx, c.ID); err != nil {
			return nil, err
		}
	}
	var output json.RawMessage
	if applier, ok := rec.(reconcile.ActionApplier); ok && c.Op == OpAction {
		res, err := e.opts.Store.Get(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		req := reconcile.Request{Resource: res, Read: e.opts.Store, Secrets: e.opts.Secrets}
		if runner != nil {
			req.Facts = e.facts(ctx, res.Server)
		}
		out, err := applier.ApplyAction(ctx, reconcile.ActionRequest{Request: req, Action: c.Action, Input: c.Input})
		if err != nil {
			return nil, err
		}
		if out != nil {
			if output, err = json.Marshal(out); err != nil {
				return nil, err
			}
		}
	}
	if len(c.Checks) > 0 && runner != nil {
		r.Log(slog.LevelInfo, "Checking the result", "resource", c.ID, "checks", len(c.Checks))
		if err := runner.Verify(ctx, c.Server, c.Checks); err != nil {
			return output, err
		}
	}
	return output, nil
}

// purgedAlready reports whether a delete is done although carrying it out
// failed: its resource is gone from the store, which only happens once what
// it set up is removed, as when the resync got to the resource before this
// job did and purged it.
func (e *Engine) purgedAlready(ctx context.Context, c ResourceChange) bool {
	if c.Op != OpDelete {
		return false
	}
	_, err := e.opts.Store.Get(context.WithoutCancel(ctx), c.ID)
	return store.ErrNotFound.Is(err)
}

// markStored records that a resource of a kind without a reconciler is in
// place: such kinds only keep settings, so storing them is all applying
// them does.
func (e *Engine) markStored(ctx context.Context, id store.ID) error {
	return e.opts.Store.Write(ctx, store.WriteMeta{Actor: "system:changeset"}, func(tx store.Tx) error {
		res, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		raw, err := reconcile.WithCommonStatus(res.Status, func(st *store.Status) {
			st.Phase, st.Message, st.Code, st.Params, st.ObservedGeneration = store.PhaseReady, "", "", nil, res.Generation
			st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Stored", ObservedGeneration: res.Generation}, e.opts.Now())
		})
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, raw)
	})
}

// eventType names the event emitted after a change succeeds.
func (e *Engine) eventType(c ResourceChange) string {
	switch c.Op {
	case OpCreate:
		return c.Kind + ".created"
	case OpUpdate:
		return c.Kind + ".updated"
	case OpDelete:
		return c.Kind + ".deleted"
	}
	if k, ok := e.opts.Kinds.Get(c.Kind); ok {
		if a, ok := k.Info().Action(c.Action); ok {
			return a.EventName(c.Kind)
		}
	}
	return store.Action{Name: c.Action}.EventName(c.Kind)
}

// eventMessage says what a change that went through did to its resource,
// in the past tense and naming it, such as "Site example.com created." or
// "Pool tank: disk added.". The change set's own event says what was
// asked for, in its title.
func (e *Engine) eventMessage(c ResourceChange) string {
	what := c.Kind + " " + string(c.ID)
	if k, ok := e.opts.Kinds.Get(c.Kind); ok {
		spec := c.After
		if len(spec) == 0 {
			spec = c.Before
		}
		info := k.Info()
		what = info.Title + " " + info.TitleOf(c.ID, spec)
	}
	switch c.Op {
	case OpCreate:
		return what + " created."
	case OpUpdate:
		return what + " changed."
	case OpDelete:
		return what + " deleted."
	}
	// An action's event names what it did, such as deployed or
	// disk_added; one word reads as a sentence after the resource.
	past := strings.Split(strings.TrimPrefix(e.eventType(c), c.Kind+"."), "_")
	if len(past) == 1 {
		return what + " " + past[0] + "."
	}
	return what + ": " + strings.Join(past, " ") + "."
}

func (e *Engine) publish(ctx context.Context, ev events.Event) {
	if e.opts.Events == nil {
		return
	}
	if err := e.opts.Events.Publish(ctx, ev); err != nil {
		e.opts.Log.Warn("publishing an event", "type", ev.Type, "error", err)
	}
}

// publishSet publishes one of the events about a change set as a whole.
func (e *Engine) publishSet(ctx context.Context, t events.Type, cs *ChangeSet, undoneBy store.ID) {
	data := events.ChangeSetData{Title: cs.Title, UndoneBy: undoneBy, Resources: []store.ID{}}
	for _, c := range cs.Changes {
		if !slices.Contains(data.Resources, c.ID) {
			data.Resources = append(data.Resources, c.ID)
		}
	}
	raw, _ := json.Marshal(data)
	// A title says what was asked for, as a command, so the message says
	// what became of it, as the panel's own words do.
	var message string
	switch t.Name {
	case events.ChangeSetApplied.Name:
		message = "Applied: " + cs.Title
	case events.ChangeSetUndone.Name:
		message = "Undone: " + cs.Title
	default:
		message = "Couldn't apply: " + cs.Title
		if cs.Error != "" {
			message += ". " + cs.Error
		}
	}
	e.publish(ctx, events.Event{Type: t.Name, Severity: t.Severity, Scope: cs.Owner(), Actor: cs.Actor, ChangeSet: cs.ID, Job: cs.Job, Message: message, Data: raw})
}

// auditRecord records in the audit log what an actor did, or tried to: a
// change to the resource r, with why it didn't go through when cause isn't
// nil.
func (e *Engine) auditRecord(ctx context.Context, actor *auth.Actor, action string, r *store.Resource, cs store.ID, outcome events.Outcome, cause error, summary string) error {
	if e.opts.Audit == nil {
		return nil
	}
	rec := events.AuditRecord{Action: action, Kind: r.Kind, Subject: r.ID, Scope: r.Scope, ChangeSet: cs, Outcome: outcome, Summary: summary}
	if cause != nil {
		rec.Reason = i18n.From(cause).Message
	}
	if actor != nil {
		rec.Actor = *actor
	}
	return e.opts.Audit.Record(ctx, rec)
}

// audit is auditRecord for records whose loss shouldn't stop anything else,
// such as those of attempts that didn't go through.
func (e *Engine) audit(ctx context.Context, actor *auth.Actor, action string, r *store.Resource, cs store.ID, outcome events.Outcome, cause error, summary string) {
	if err := e.auditRecord(ctx, actor, action, r, cs, outcome, cause, summary); err != nil {
		e.opts.Log.Error("writing an audit record", "action", action, "error", err)
	}
}

// denied records that the authorizer refused actor a change of r, under
// r's scope only when the actor is one of its people (events.RefusalScope).
func (e *Engine) denied(ctx context.Context, actor *auth.Actor, perm auth.Permission, r *store.Resource, cause error, summary string) {
	at := &store.Resource{Meta: r.Meta}
	at.Scope = events.RefusalScope(ctx, e.opts.Authorizer, actor, r.Scope)
	e.audit(ctx, actor, string(perm), at, "", events.OutcomeDenied, cause, summary)
}

// refusal records a change that was allowed but didn't go through: denied
// when a policy refused it, as a validate hook does, and failed otherwise,
// as for settings that aren't valid. A preview that fails changes nothing
// and answers at once, so of previews only refusals are recorded.
func (e *Engine) refusal(ctx context.Context, p *draft, actor *auth.Actor, perm auth.Permission, r *store.Resource, cause error, summary string) {
	outcome := events.OutcomeFailed
	if i18n.From(cause).Status == http.StatusForbidden {
		outcome = events.OutcomeDenied
	} else if p.dryRun {
		return
	}
	p.recorded = true
	e.audit(ctx, actor, string(perm), r, "", outcome, cause, summary)
}

// failed records the changes of a request that would have been applied as
// failed, with the reason, unless the audit log already has why the
// request stopped.
func (e *Engine) failed(ctx context.Context, p *draft, changes []ResourceChange, cause error) {
	if p.dryRun || p.recorded {
		return
	}
	p.recorded = true
	for i, c := range changes {
		summary := p.cs.Title
		if summary == "" && i < len(p.titles) {
			summary = p.titles[i]
		}
		e.audit(ctx, p.cs.Actor, string(changePermission(c)), &store.Resource{Meta: store.Meta{ID: c.ID, Kind: c.Kind, Scope: c.Scope}}, "",
			events.OutcomeFailed, cause, summary)
	}
}

// changePermission is the permission a change needs, such as web.site.update
// or web.site.deploy.
func changePermission(c ResourceChange) auth.Permission {
	op := string(c.Op)
	if c.Op == OpAction {
		op = c.Action
	}
	return auth.KindPermission(c.Kind, op)
}

// Undo implements Pipeline. The idempotency key is reserved before anything
// is read, so a retry gets the first undo although the change set it undid
// is undone by then.
func (e *Engine) Undo(ctx context.Context, req UndoRequest) (*ChangeSet, error) {
	var key string
	if !req.DryRun {
		key = idempotencyKey(CallUndo, req.Actor, req.IdempotencyKey)
		if earlier, err := e.reserve(ctx, key); earlier != nil || err != nil {
			return earlier, err
		}
	}
	refuse := func(err error) (*ChangeSet, error) {
		e.settle(ctx, key, "")
		return nil, err
	}
	orig, err := e.Get(ctx, req.ChangeSet)
	if err != nil {
		return refuse(err)
	}
	if !undoable(orig) {
		return refuse(notUndoable(orig))
	}
	if !req.DryRun {
		// Claimed, the change set is safe from retries too (claim).
		if !e.claimSet(orig.ID) {
			return refuse(ErrUndoing.New("title", orig.Title))
		}
		defer e.release(orig.ID)
		// Another undo may have finished, or a retry started, between
		// reading the change set and claiming it.
		if orig, err = e.Get(ctx, req.ChangeSet); err != nil {
			return refuse(err)
		}
		if !undoable(orig) {
			return refuse(notUndoable(orig))
		}
	}
	changes, err := e.undoChanges(ctx, orig)
	if err == nil && len(changes) == 0 {
		err = ErrNothingToUndo.New("title", orig.Title)
	}
	if err != nil {
		return refuse(err)
	}
	request := Request{Actor: req.Actor, Title: "Undo: " + orig.Title, Changes: changes, DryRun: req.DryRun, Confirm: req.Confirm}
	p, err := e.plan(ctx, request, "", orig.ID)
	if err != nil {
		return refuse(err)
	}
	p.cs.ChangedSince = changedSince(orig, p.cs)
	return e.finish(ctx, p, request, key, false)
}

// undoable reports whether a change set can be undone: it was applied, or
// failed part way, and isn't a preview.
func undoable(cs *ChangeSet) bool {
	return !cs.DryRun && (cs.State == StateApplied || cs.State == StateFailed)
}

// notUndoable says why a change set can't be undone. One being carried
// out, as by a retry, says so, whether the undo is asked for or applied
// from its preview.
func notUndoable(cs *ChangeSet) error {
	if cs.State == StateApplying {
		return ErrApplying.New("title", cs.Title)
	}
	return ErrNotApplied.New()
}

// markUndone marks a change set as undone, for an undo about to be
// written, and returns it as marked and the state it had. Only one that was
// applied or failed becomes undone, so a change set is undone once, and not
// while a retry carries it out again. record says so once the undo is
// written.
func (e *Engine) markUndone(ctx context.Context, id store.ID) (*ChangeSet, State, error) {
	var was State
	undone, err := e.storage.Update(context.WithoutCancel(ctx), id, func(s *ChangeSet) error {
		switch s.State {
		case StateApplied, StateFailed:
			was, s.State = s.State, StateUndone
		case StateApplying:
			return ErrApplying.New("title", s.Title)
		default:
			return ErrNotApplied.New()
		}
		return nil
	})
	return undone, was, err
}

// unmarkUndone puts back the state of a change set an undo marked as
// undone and then didn't write, where nothing took the mark back with the
// writes. The undo still has the change set claimed, so nothing else
// changed it meanwhile.
func (e *Engine) unmarkUndone(ctx context.Context, id store.ID, was State) {
	_, err := e.storage.Update(ctx, id, func(s *ChangeSet) error {
		if s.State == StateUndone {
			s.State = was
		}
		return nil
	})
	if err != nil {
		e.opts.Log.Error("putting back a change set an undo didn't undo", "changeSet", id, "error", err)
	}
}

// claimSet claims a change set for an undo or for applying a preview, and
// reports whether nothing else had it.
func (e *Engine) claimSet(id store.ID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.claims[id] {
		return false
	}
	e.claims[id] = true
	return true
}

func (e *Engine) release(id store.ID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.claims, id)
}

// claimed reports whether an undo or an apply is working on a change set,
// which retention then keeps.
func (e *Engine) claimed(id store.ID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.claims[id]
}

// undoChanges builds the changes that revert a change set, last change
// first: creates become deletes, updates and actions put the previous spec
// and labels back, and deletes become creates with the same ID, placement,
// labels and spec. An update that changed nothing has nothing to revert,
// but when what modules' hooks made for others was made for its resource,
// the undo updates the resource again as it is now: the reverts of what
// was made for it stand only as made for a resource the undo changes too
// (decision D8), as the change set had to change it for them to stand.
func (e *Engine) undoChanges(ctx context.Context, orig *ChangeSet) ([]Change, error) {
	created := map[store.ID]bool{}
	reverted := map[store.ID]bool{}
	for _, c := range orig.Changes {
		switch {
		case c.Op == OpCreate:
			created[c.ID] = true
		case !unchanged(c):
			reverted[c.ID] = true
		}
	}
	madeFor, err := e.ownersOfMade(ctx, orig)
	if err != nil {
		return nil, err
	}
	guarded := map[store.ID]bool{}
	var out []Change
	for i := len(orig.Changes) - 1; i >= 0; i-- {
		c := orig.Changes[i]
		cur, err := e.opts.Store.Get(ctx, c.ID)
		if err != nil && !store.ErrNotFound.Is(err) {
			return nil, err
		}
		exists := err == nil
		switch c.Op {
		case OpCreate:
			if exists && !cur.Deleted() {
				out = append(out, Change{Op: OpDelete, Kind: c.Kind, ID: c.ID})
			}
		case OpUpdate, OpAction:
			// Reverting an update of a resource whose creation is undone too
			// would only be thrown away.
			if created[c.ID] {
				continue
			}
			if unchanged(c) {
				// Another revert of the resource changes it already, and a
				// resource that is gone is no one's to make anything for.
				if !madeFor[c.ID] || reverted[c.ID] || guarded[c.ID] || !exists || cur.Deleted() {
					continue
				}
				ch := Change{Op: OpUpdate, Kind: cur.Kind, ID: c.ID, Spec: cur.Spec, Labels: maps.Clone(cur.Labels), Revision: cur.Revision}
				if ch.Labels == nil {
					ch.Labels = map[string]string{}
				}
				guarded[c.ID] = true
				out = append(out, ch)
				continue
			}
			if !exists || cur.Deleted() {
				return nil, store.ErrNotFound.New("what", string(c.ID))
			}
			labels := maps.Clone(c.LabelsBefore)
			if labels == nil {
				labels = map[string]string{}
			}
			ch := Change{Op: OpUpdate, Kind: c.Kind, ID: c.ID, Spec: c.Before, Labels: labels}
			// Only the first revert of a resource can check its revision;
			// later ones see the revision the first one writes.
			if !guarded[c.ID] {
				ch.Revision, guarded[c.ID] = cur.Revision, true
			}
			out = append(out, ch)
		case OpDelete:
			// A resource still being removed, as one whose removal a gate
			// holds back, comes back in its place, its removal left off
			// (store.Tx.Create); a purged one comes back under its ID.
			// Kinds that come and go, as add-ons' do, may have gone with
			// what was removed.
			if _, ok := e.opts.Kinds.Get(c.Kind); !ok {
				return nil, ErrUndoKindGone.New("title", orig.Title, "kind", c.Kind)
			}
			out = append(out, Change{Op: OpCreate, Kind: c.Kind, ID: c.ID, Scope: c.Scope, Server: c.Server, Spec: c.Before, Labels: c.Labels})
		}
	}
	// What the change set changed with a resource whose kind leads waits
	// for that resource, so its reverts go first. The sort is stable, and a
	// resource's reverts are of one kind, so they keep their order and the
	// first of them still checks the revision.
	slices.SortStableFunc(out, func(a, b Change) int {
		la, lb := e.leads(a.Kind), e.leads(b.Kind)
		switch {
		case la && !lb:
			return -1
		case lb && !la:
			return 1
		}
		return 0
	})
	return out, nil
}

// leads reports whether what a change set changes with a resource of the
// kind waits for it (store.KindInfo.Leads).
func (e *Engine) leads(kind string) bool {
	k, ok := e.opts.Kinds.Get(kind)
	return ok && k.Info().Leads
}

// unchanged reports whether an update or an action left its resource's
// spec and labels as they were.
func unchanged(c ResourceChange) bool {
	return (c.Op == OpUpdate || c.Op == OpAction) && bytes.Equal(c.Before, c.After) && maps.Equal(c.Labels, c.LabelsBefore)
}

// changedSince lists the resources an undo puts back or deletes whose
// settings or labels aren't the ones the change set it undoes left them
// with: the undo replaces what changed since too, which its preview says.
// An update that keeps its resource as it is replaces nothing.
func changedSince(orig, undo *ChangeSet) []store.ID {
	left := map[store.ID]ResourceChange{}
	for _, c := range orig.Changes {
		left[c.ID] = c
	}
	var out []store.ID
	for _, c := range undo.Changes {
		was, ok := left[c.ID]
		if !ok || c.Source != RequestSource || slices.Contains(out, c.ID) || unchanged(c) {
			continue
		}
		labels := c.LabelsBefore
		switch c.Op {
		case OpUpdate:
		case OpDelete:
			labels = c.Labels
		default:
			continue
		}
		if !sameJSON(was.After, c.Before) || !maps.Equal(was.Labels, labels) {
			out = append(out, c.ID)
		}
	}
	return out
}

// Apply implements Pipeline. Applies of one preview are taken one at a
// time, so two requests that arrive together, as from a double click, apply
// it once; the other is told it is already being applied, or that it is no
// longer a preview. A dry run plans the preview again and returns it when
// applying it would still do what it shows, changing nothing.
func (e *Engine) Apply(ctx context.Context, req ApplyRequest) (*ChangeSet, error) {
	// A retry with the key answers with what the first request applied,
	// although the preview has become that change set.
	var key string
	if !req.DryRun {
		key = idempotencyKey(CallApply, req.Actor, req.IdempotencyKey)
		if earlier, err := e.reserve(ctx, key); earlier != nil || err != nil {
			return earlier, err
		}
	}
	refuse := func(err error) (*ChangeSet, error) {
		e.settle(ctx, key, "")
		return nil, err
	}
	preview, err := e.Get(ctx, req.ChangeSet)
	if err != nil {
		return refuse(err)
	}
	if !preview.DryRun {
		return refuse(ErrNotPreview.New("title", preview.Title))
	}
	if !req.DryRun {
		if !e.claimSet(preview.ID) {
			return refuse(ErrApplying.New("title", preview.Title))
		}
		defer e.release(preview.ID)
		// Another apply may have finished between reading the preview and
		// claiming it.
		if preview, err = e.Get(ctx, req.ChangeSet); err != nil {
			return refuse(err)
		}
		if !preview.DryRun {
			return refuse(ErrNotPreview.New("title", preview.Title))
		}
	}
	stored, err := e.storage.Request(ctx, preview.ID)
	if err != nil {
		return refuse(err)
	}
	if stored.HadSecrets {
		return refuse(ErrPreviewHasSecrets.New("title", preview.Title))
	}
	var orig *ChangeSet
	if preview.UndoOf != "" {
		if orig, err = e.Get(ctx, preview.UndoOf); err != nil {
			return refuse(err)
		}
		if !req.DryRun {
			if !e.claimSet(orig.ID) {
				return refuse(ErrUndoing.New("title", orig.Title))
			}
			defer e.release(orig.ID)
			if orig, err = e.Get(ctx, preview.UndoOf); err != nil {
				return refuse(err)
			}
		}
		if !undoable(orig) {
			return refuse(notUndoable(orig))
		}
	}
	if stored.Outside {
		ctx = store.WithOutsideChanges(ctx)
	}
	request := Request{Actor: req.Actor, Title: stored.Title, Changes: stored.Changes, DryRun: req.DryRun, Confirm: req.Confirm}
	p, err := e.plan(ctx, request, preview.ID, preview.UndoOf)
	if err != nil {
		return refuse(err)
	}
	if orig != nil {
		p.cs.ChangedSince = changedSince(orig, p.cs)
	}
	if !samePlan(preview, p.cs) {
		e.settle(ctx, key, "")
		// The new plan becomes a preview of its own, for the person to look
		// at before applying it.
		fresh := p.cs
		fresh.ID, fresh.DryRun = store.NewID(store.PrefixChangeSet), true
		if err := e.checkWrites(ctx, fresh); err != nil {
			return nil, err
		}
		if err := e.save(ctx, fresh, storedRequest(ctx, Request{Title: stored.Title, Changes: stored.Changes}, fresh)); err != nil {
			return nil, err
		}
		return nil, ErrPreviewStale.New("title", preview.Title, "preview", string(fresh.ID))
	}
	if req.DryRun {
		// The writes are made and thrown away, so the answer also says what
		// applying would run into since, such as a name taken meanwhile.
		if err := e.checkWrites(ctx, p.cs); err != nil {
			return nil, err
		}
		return preview, nil
	}
	return e.finish(ctx, p, request, key, false)
}

// samePlan reports whether a new plan does what a preview showed: the same
// changes to the same resources, the same specs, and the same effects on the
// machine. The IDs hooks chose for the resources they add differ every time,
// so they are compared by their place among those resources, wherever they
// appear: a certificate a hook adds for a server it adds names the server.
func samePlan(preview, now *ChangeSet) bool {
	return bytes.Equal(fingerprint(preview), fingerprint(now))
}

// addedIDs replaces the IDs of the resources hooks add with their place
// among them.
func addedIDs(cs *ChangeSet) *strings.Replacer {
	var pairs []string
	for _, c := range cs.Changes {
		if c.Source != RequestSource && c.Op == OpCreate && c.ID != "" {
			pairs = append(pairs, string(c.ID), fmt.Sprintf("added-%d", len(pairs)/2))
		}
	}
	return strings.NewReplacer(pairs...)
}

func fingerprint(cs *ChangeSet) []byte {
	type change struct {
		Op, Action, Kind string
		ID               store.ID
		Scope            store.Scope
		Server           store.ID
		Labels           map[string]string
		After, Input     any
		Source           Source
		Steps            any
	}
	type effect struct {
		Type                       system.EffectType
		Action, Target, Detail     string
		Contributor                string
		Destructive                bool
		Download, Disk, MemoryUsed int64
	}
	var changes []change
	for _, c := range cs.Changes {
		after, _ := decodeAny(c.After)
		input, _ := decodeAny(c.Input)
		steps, _ := decodeAny(c.Steps)
		changes = append(changes, change{
			Op: string(c.Op), Action: c.Action, Kind: c.Kind, ID: c.ID, Scope: c.Scope, Server: c.Server,
			Labels: c.Labels, After: after, Input: input, Source: c.Source, Steps: steps,
		})
	}
	effects := make([]effect, 0, len(cs.Effects))
	for _, eff := range cs.Effects {
		effects = append(effects, effect{
			Type: eff.Type, Action: eff.Action, Target: eff.Target, Detail: eff.Detail, Contributor: eff.Contributor,
			Destructive: eff.Destructive, Download: eff.DownloadBytes, Disk: eff.DiskBytes, MemoryUsed: eff.MemoryBytes,
		})
	}
	raw, _ := json.Marshal(struct {
		Changes   []change
		Effects   []effect
		Conflicts int
	}{changes, effects, len(cs.Conflicts)})
	// IDs are letters, digits and underscores, which JSON leaves as they are.
	return []byte(addedIDs(cs).Replace(string(raw)))
}
