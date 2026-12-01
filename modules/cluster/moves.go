package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A move takes an account to another server of the cluster while it keeps
// running where it is: its files are copied to the new server, as often as
// asked, while the TTLs of its DNS records are kept short; the cutover
// copies them a last time, has the account's resources run on the new
// server, puts the files in place there and points the records at it. The
// old server keeps its copy, still serving whoever cached the old
// addresses, until finishing the move removes the account from it.
//
// Directories that are Btrfs subvolumes of their own, as the files of an
// account with a disk quota are, go as snapshots, each copy after the
// first sending only what changed since the one before, so the last copy
// a cutover makes is short; the others go as archives, whole each time.

// DataDir is where the cluster keeps what moves and standby copies bring
// to a server, on the filesystem accounts' data is on.
const DataDir = dataMount + "/cluster"

// Move stages.
const (
	StageCopying    = "copying"
	StageReady      = "ready"
	StageCuttingOut = "cutting-over"
	StageCutOver    = "cut-over"
	StageFinished   = "finished"
	StageFailed     = "failed"
)

// Cutover modes.
const (
	CutoverManual = "manual"
	CutoverAuto   = "auto"
)

// MoveSpec moves an account to another server of the cluster.
type MoveSpec struct {
	Account store.ID `json:"account" doc:"The account that moves. It can't be changed."`
	// To is the server it goes to; empty for the panel's own.
	To store.ID `json:"to,omitempty" doc:"The server the account moves to; the panel's own when left out. It can't be changed."`
	// TTL is what the TTLs of the account's DNS records are lowered to
	// while it moves.
	TTL int `json:"ttl,omitempty" minimum:"30" maximum:"3600" doc:"How long resolvers may keep the account's DNS records while it moves, in seconds, so they soon learn the new server; 300 when left out"`
	// Cutover says whether the move waits for the cutover action.
	Cutover string `json:"cutover,omitempty" enum:"manual,auto" doc:"manual waits for the cutover action once the files are copied, so you can check them and copy again first; auto cuts over as soon as the first copy is done. manual when left out"`
}

// MoveStatus is how far a move got.
type MoveStatus struct {
	store.Status
	// From is the server the account ran on when the move began.
	From       store.ID          `json:"from,omitempty" doc:"The server the account ran on when the move began; empty for the panel's own"`
	Stage      string            `json:"stage,omitempty" enum:"copying,ready,cutting-over,cut-over,finished,failed" doc:"copying the files, ready for the cutover, cutting over, cut over (the old server still has its copy), finished (the old copy is gone), or failed"`
	Copies     int               `json:"copies" doc:"How many times the files were copied"`
	LastCopy   *time.Time        `json:"lastCopy,omitempty" doc:"When the files were last copied"`
	Bytes      int64             `json:"bytes,omitempty" doc:"What the last copy sent, in bytes"`
	Resources  []store.ID        `json:"resources,omitempty" doc:"The account's resources that run on the new server once it cuts over"`
	Paths      []string          `json:"paths,omitempty" doc:"The files and directories copied"`
	Subvolumes []CopiedSubvolume `json:"subvolumes,omitempty" doc:"The paths that are Btrfs subvolumes of their own, sent as snapshots, with the last copy of each on the new server; the other paths go as archives"`
	Lowered    bool              `json:"lowered,omitempty" doc:"Whether the TTLs of the account's DNS records are kept short"`
	CutOver    *time.Time        `json:"cutOver,omitempty" doc:"When the account began running on the new server"`
	Error      string            `json:"error,omitempty" doc:"Why the last step failed"`
}

// Move is the cluster.move kind.
var Move = store.Define[MoveSpec, MoveStatus](store.KindInfo{
	Name: "cluster.move", Prefix: "move", Scope: store.ScopeServer,
	Title: "Account move", Plural: "moves",
	Description: "Moves an account to another server of the cluster while it keeps running: its files are copied there, as often as you like, " +
		"with the TTLs of its DNS records kept short; the cutover copies them once more, runs the account's sites and apps on the new server and points its records there. " +
		"The new server's edge serves its websites and published apps from then on, while the old server keeps its copy for whoever still has the old addresses until you finish the move. " +
		"Databases stay on their database server. An account with an app behind the panel's sign-in moves only to the panel's own server, whose edge can ask the panel about each request.",
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskLow, Delete: store.RiskMedium},
	Actions: []store.Action{
		{
			Name: "sync", Title: "Copy again", Summary: "Copy the account's files to the new server again",
			Description: "Copies the account's files to the new server again, so the cutover starts from a recent copy.",
			Risk:        store.RiskLow, Long: true, Past: "copied", ChangeTitle: "Copy an account's files to its new server again",
		},
		{
			Name: "cutover", Title: "Cut over", Summary: "Run the account on the new server",
			Description: "Copies the account's files a last time, has its resources run on the new server, puts the files in place there and points its DNS records at the new server, " +
				"giving back their TTLs. The old server keeps serving the old copy to whoever cached the old addresses until you finish the move.",
			Risk: store.RiskHigh, Long: true, Past: "cut_over", ChangeTitle: "Cut an account over to its new server",
		},
		{
			Name: "finish", Title: "Finish", Summary: "Remove the account's old copy",
			Description: "Removes what the account had on the old server, its files and its sites' configuration, and the copies the move made on the new one. " +
				"Do it once the TTLs have run out and nobody reaches the old server any more.",
			Risk: store.RiskHigh, Long: true, Past: "finished", ChangeTitle: "Finish an account move",
		},
	},
	UI: store.UIHints{
		Icon: "move", TitleField: "account",
		Columns: []store.Column{{Field: "spec.account"}, {Field: "spec.to"}, {Field: "status.stage", Format: "badge"}, {Field: "status.lastCopy", Format: "date"}},
		Fields:  map[string]store.FieldHint{"cutover": {Widget: "select"}},
	},
	// What it copies is the account's, whose resources' kinds contribute it.
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(func(ctx context.Context, obj, old *store.Object[MoveSpec, MoveStatus]) error {
	var f fields
	if !obj.Spec.Account.Valid() {
		f.bad("account", "name the account that moves")
	}
	if obj.Spec.To != "" && !obj.Spec.To.Valid() {
		f.bad("to", "name a server of the cluster, or leave it out for the panel's own")
	}
	if old != nil && (old.Spec.Account != obj.Spec.Account || old.Spec.To != obj.Spec.To) {
		f.bad("to", "a move keeps its account and server; remove it and start another")
	}
	return f.err()
})

func (s MoveSpec) ttl() uint32 {
	if s.TTL <= 0 {
		return 300
	}
	return uint32(s.TTL)
}

// jobMove copies a move's files and, when asked, cuts it over.
const jobMove = "cluster.move"

type moveArgs struct {
	Move    store.ID `json:"move"`
	Cutover bool     `json:"cutover,omitempty"`
}

// checkMove refuses a move that can't happen: of an account that isn't
// there, to the server it is on, to a server that can't take it or runs an
// older release than the panel, or while another move of it is unfinished.
func (m *Module) checkMove(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != Move.Name() {
		return nil
	}
	rd := readerOf(ctx, m.services())
	if rd == nil {
		return nil
	}
	var spec MoveSpec
	if err := json.Unmarshal(ch.After, &spec); err != nil {
		return err
	}
	account, err := rd.Get(ctx, spec.Account)
	if err != nil || account.Kind != "core.account" || account.Deleted() {
		return ErrMoveAccount.New("account", string(spec.Account))
	}
	if account.Server == spec.To {
		return ErrMoveSame.New("account", string(spec.Account))
	}
	// A database server of the account's own runs beside its files, and
	// its data can't be copied as files are while it runs.
	if name, err := m.ownDatabaseServer(ctx, rd, spec.Account, account.Server); err != nil {
		return err
	} else if name != "" {
		return ErrMoveDatabaseServer.New("account", string(spec.Account), "server", name)
	}
	moves, _, err := Move.List(ctx, rd, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	for _, mv := range moves {
		if mv.ID != ch.ID && !mv.Deleted() && mv.Spec.Account == spec.Account && mv.Status.Stage != StageFinished {
			return ErrMoveBusy.New("account", string(spec.Account))
		}
	}
	// A pair failing over or back moves the accounts between its servers
	// itself.
	if name, err := pairInMotion(ctx, rd, account.Server, spec.To); err != nil {
		return err
	} else if name != "" {
		return ErrMoveFailover.New("account", string(spec.Account), "name", name)
	}
	if spec.To == "" {
		return nil
	}
	srv, err := Server.Get(ctx, rd, spec.To)
	if err != nil || srv.Deleted() || srv.Status.JoinedAt == nil {
		return ErrNoServer.New("server", string(spec.To))
	}
	cands, err := m.candidates(ctx, rd)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(cands, func(c Candidate) bool { return c.ID == spec.To })
	if i < 0 {
		return ErrNoServer.New("server", srv.Spec.Name)
	}
	// A move is chosen by hand: the placement settings' panel rule and
	// labels don't apply, the server's drain, health and room do.
	p, err := placementPolicy(ctx, rd)
	if err != nil {
		return err
	}
	p.IncludePanel, p.Labels = true, nil
	if r := refusal(p, RoleWeb, cands[i]); r != nil {
		return ErrNotPlaceable.New("server", srv.Spec.Name, "reason", r.String())
	}
	// The new server puts the copies in place with the cluster's own agent
	// operation, which an older release doesn't take a move's copies to.
	if cands[i].Skew == SkewBehind {
		return ErrNotPlaceable.New("server", srv.Spec.Name, "reason", "it runs an older Racksail release than the panel, which can't put a moving account's files in place; upgrade it first")
	}
	// The panel's sign-in in front of a published app needs an edge that
	// reaches the panel to ask about requests, which only the panel's own
	// server's does.
	if host, err := m.signedInPublication(ctx, rd, spec.Account); err != nil {
		return err
	} else if host != "" {
		return ErrMoveServed.New("account", string(spec.Account), "server", srv.Spec.Name, "host", host)
	}
	// The builder builds and keeps the runtimes it makes on the panel's
	// own server alone.
	if site, err := m.builtSite(ctx, rd, spec.Account); err != nil {
		return err
	} else if site != "" {
		return ErrMoveBuilt.New("account", string(spec.Account), "server", srv.Spec.Name, "site", site)
	}
	return nil
}

// pairInMotion names a standby pair of one of servers, the panel's own for
// "", that is failing over or failing back now, or whose failback stopped
// half way, leaving the accounts on both servers until it is tried again.
// One whose failover failed waits to be tried again and moves nothing
// meanwhile.
func pairInMotion(ctx context.Context, rd store.Reader, servers ...store.ID) (string, error) {
	pairs, _, err := Standby.List(ctx, rd, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return "", err
	}
	for _, p := range pairs {
		moving := p.Status.State == StateFailingOver && p.Status.Error == "" || p.Status.State == StateFailingBack
		if p.Deleted() || !moving {
			continue
		}
		if slices.Contains(servers, p.Spec.Primary) || slices.Contains(servers, p.Spec.Standby) {
			return p.Spec.Name, nil
		}
	}
	return "", nil
}

// webSiteKind is web hosting's websites.
const webSiteKind = "web.site"

// builtRuntime reports whether a site's spec has it run on a runtime from
// the builder, a build it names or one the builder makes for it, and says
// what the site is called.
func builtRuntime(spec json.RawMessage) (string, bool) {
	var s struct {
		Name    string `json:"name"`
		Runtime struct {
			Build   string `json:"build"`
			Builder bool   `json:"builder"`
		} `json:"runtime"`
	}
	if json.Unmarshal(spec, &s) != nil {
		return "", false
	}
	return s.Name, s.Runtime.Builder || s.Runtime.Build != ""
}

// builtSite returns the name of one of an account's sites that runs on a
// runtime from the builder, or "" when none does.
func (m *Module) builtSite(ctx context.Context, rd store.Reader, account store.ID) (string, error) {
	if _, ok := m.services().Kinds.Get(webSiteKind); !ok {
		return "", nil
	}
	scope := store.AccountScope(account)
	q := store.Query{Kind: webSiteKind, Scope: &scope, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return "", err
		}
		for _, r := range page.Items {
			if name, built := builtRuntime(r.Spec); built && !r.Deleted() {
				return name, nil
			}
		}
		if page.Next == "" {
			return "", nil
		}
		q.Cursor = page.Next
	}
}

// checkBuilt refuses a site on another server of the cluster that would
// run on a runtime from the builder, which builds and keeps runtimes on
// the panel's own server alone.
func (m *Module) checkBuilt(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Server == "" || (ch.Op != changeset.OpCreate && ch.Op != changeset.OpUpdate) {
		return nil
	}
	name, built := builtRuntime(ch.After)
	if !built {
		return nil
	}
	server := string(ch.Server)
	if rd := readerOf(ctx, m.services()); rd != nil {
		server = serverLabel(ctx, rd, ch.Server)
	}
	return ErrBuiltElsewhere.New("site", name, "server", server)
}

// ownDatabaseServer returns the name of one of an account's own database
// servers on the server it runs on, other than its caches.
func (m *Module) ownDatabaseServer(ctx context.Context, rd store.Reader, account, server store.ID) (string, error) {
	if _, ok := m.services().Kinds.Get(databaseServerKind); !ok {
		return "", nil
	}
	scope := store.AccountScope(account)
	q := store.Query{Kind: databaseServerKind, Scope: &scope, Server: &server, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return "", err
		}
		for _, r := range page.Items {
			if own, cache := accountDatabaseServer(r); own && !cache && !r.Deleted() && r.Server == server {
				var spec struct {
					Name string `json:"name"`
				}
				_ = json.Unmarshal(r.Spec, &spec)
				return spec.Name, nil
			}
		}
		if page.Next == "" {
			return "", nil
		}
		q.Cursor = page.Next
	}
}

// signedInPublication returns the host of one of an account's
// publications with the panel's sign-in in front, or "" when it has none.
func (m *Module) signedInPublication(ctx context.Context, rd store.Reader, account store.ID) (string, error) {
	svc := m.services()
	if _, ok := svc.Kinds.Get(publicationKind); !ok {
		return "", nil
	}
	scope := store.AccountScope(account)
	q := store.Query{Kind: publicationKind, Scope: &scope, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return "", err
		}
		for _, r := range page.Items {
			var spec struct {
				Host   string                  `json:"host"`
				Access capabilities.EdgeAccess `json:"access"`
			}
			if !r.Deleted() && json.Unmarshal(r.Spec, &spec) == nil && spec.Access == capabilities.EdgePanel {
				return spec.Host, nil
			}
		}
		if page.Next == "" {
			return "", nil
		}
		q.Cursor = page.Next
	}
}

// moveReconciler starts a new move's first copy and clears what a removed
// move left on the new server.
type moveReconciler struct{ m *Module }

func (r *moveReconciler) Plan(ctx context.Context, obj *store.Object[MoveSpec, MoveStatus], req reconcile.Request) (reconcile.Plan, error) {
	// The copies run as jobs between two servers' agents, which a plan for
	// one server can't describe.
	return reconcile.Plan{}, nil
}

func (r *moveReconciler) Apply(ctx context.Context, obj *store.Object[MoveSpec, MoveStatus], plan reconcile.Plan, ex reconcile.Executor) (MoveStatus, error) {
	m := r.m
	svc := m.services()
	st := obj.Status
	if fresh, err := Move.Get(ctx, svc.Store, obj.ID); err == nil {
		st = fresh.Status
	}
	st.Status.ObservedGeneration = obj.Generation
	if obj.Deleted() {
		m.dropMoveCopies(ctx, obj, st)
		if st.Lowered && st.CutOver == nil {
			// The account stays where it is, so its records keep pointing
			// there, with their own TTLs again.
			if err := m.repoint(ctx, obj, nil, nil); err != nil && svc.Log != nil {
				svc.Log.Warn("giving back the TTLs of a move", "move", obj.ID, "error", err)
			}
		}
		return st, nil
	}
	if st.Stage == "" {
		account, err := svc.Store.Get(ctx, obj.Spec.Account)
		if err != nil {
			st.Stage, st.Error = StageFailed, err.Error()
			st.Status.Phase, st.Status.Message = store.PhaseFailed, "The account to move isn't there."
			return st, nil
		}
		st.From, st.Stage = account.Server, StageCopying
		// The job copies from where the account runs, which it reads from
		// the move, so that is stored before the job can start.
		if err := m.writeMove(ctx, obj.ID, func(s *MoveStatus) { s.From, s.Stage = st.From, st.Stage }); err != nil {
			return st, err
		}
		if _, err := svc.Jobs.Enqueue(ctx, jobMove, moveArgs{Move: obj.ID, Cutover: obj.Spec.Cutover == CutoverAuto},
			jobs.Options{Title: "Copy an account to its new server", Actor: auth.System("cluster"), Resource: obj.ID}); err != nil {
			return st, err
		}
	}
	st.Status.Phase, st.Status.Message = movePhase(st)
	return st, nil
}

// movePhase is the phase a move's stage shows as.
func movePhase(st MoveStatus) (store.Phase, string) {
	switch st.Stage {
	case StageCopying, StageCuttingOut:
		return store.PhaseApplying, ""
	case StageFailed:
		return store.PhaseFailed, st.Error
	}
	return store.PhaseReady, ""
}

// PlanAction implements reconcile.ActionPlanner. The work spans two
// servers, so the plan lists it as effects on each, and ApplyAction does it
// from the panel, which reaches both agents.
func (r *moveReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Move.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	var effects []system.Effect
	staging := path.Join(DataDir, "moves", string(obj.ID))
	switch req.Action {
	case "sync":
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: staging, Server: string(obj.Spec.To)})
	case "cutover":
		if obj.Status.Stage != StageReady && obj.Status.Stage != StageFailed {
			return reconcile.ActionPlan{}, ErrMoveStage.New("stage", obj.Status.Stage)
		}
		effects = append(effects,
			system.Effect{Type: system.EffectFile, Action: "write", Target: staging, Server: string(obj.Spec.To)},
			system.Effect{Type: system.EffectFile, Action: "unpack", Target: "the account's files", Server: string(obj.Spec.To)})
	case "finish":
		if obj.Status.Stage != StageCutOver {
			return reconcile.ActionPlan{}, ErrMoveStage.New("stage", obj.Status.Stage)
		}
		effects = append(effects,
			system.Effect{Type: system.EffectFile, Action: "remove", Target: "the account's files", Server: string(obj.Status.From), Destructive: true},
			system.Effect{Type: system.EffectFile, Action: "remove", Target: staging, Server: string(obj.Spec.To), Destructive: true})
	default:
		return reconcile.ActionPlan{}, fmt.Errorf("unknown action %s", req.Action)
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: effects}}, nil
}

// ApplyAction implements reconcile.ActionApplier: the copies and the
// cutover move data between two servers' agents through the panel, which
// is the only one that reaches both.
func (r *moveReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Move.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	switch req.Action {
	case "sync":
		return nil, r.m.runMove(ctx, obj.ID, false, nil)
	case "cutover":
		return nil, r.m.runMove(ctx, obj.ID, true, nil)
	case "finish":
		return nil, r.m.finishMove(ctx, obj.ID)
	}
	return nil, fmt.Errorf("unknown action %s", req.Action)
}

// runMoveJob is the jobMove handler.
func (m *Module) runMoveJob(ctx context.Context, job *jobs.Job, raw json.RawMessage, rep jobs.Reporter) (any, error) {
	var args moveArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	return nil, m.runMove(ctx, args.Move, args.Cutover, rep)
}

// writeMove changes some fields of a move's status, keeping the rest.
func (m *Module) writeMove(ctx context.Context, id store.ID, fn func(st *MoveStatus)) error {
	svc := m.services()
	return svc.Store.Write(ctx, store.WriteMeta{Actor: "module:cluster"}, func(tx store.Tx) error {
		mv, err := Move.Get(ctx, tx, id)
		if err != nil {
			return err
		}
		st := mv.Status
		fn(&st)
		st.Status.Phase, st.Status.Message = movePhase(st)
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, raw)
	})
}

// runMove copies a move's files and, with cutover, cuts it over.
func (m *Module) runMove(ctx context.Context, id store.ID, cutover bool, rep jobs.Reporter) (err error) {
	svc := m.services()
	if svc == nil {
		return ErrHubUnavailable.New("reason", "the cluster module hasn't started")
	}
	if _, busy := m.moving.LoadOrStore(id, true); busy {
		return ErrMoveStage.New("stage", StageCopying)
	}
	defer m.moving.Delete(id)
	mv, err := Move.Get(ctx, svc.Store, id)
	if err != nil {
		return err
	}
	if mv.Status.Stage == StageCutOver || mv.Status.Stage == StageFinished {
		return ErrMoveStage.New("stage", mv.Status.Stage)
	}
	stage := StageCopying
	if cutover {
		stage = StageCuttingOut
	}
	_ = m.writeMove(ctx, id, func(st *MoveStatus) { st.Stage, st.Error = stage, "" })
	defer func() {
		if err != nil {
			msg := err.Error()
			_ = m.writeMove(context.WithoutCancel(ctx), id, func(st *MoveStatus) { st.Stage, st.Error = StageFailed, msg })
			m.publishMove(context.WithoutCancel(ctx), mv, EventMoveFailed, "Moving an account failed: "+msg)
		}
	}()
	progress := func(done, total int64, msg string) {
		if rep != nil {
			rep.Progress(done, total, msg)
		}
	}
	from, to, err := m.moveAgents(ctx, mv)
	if err != nil {
		return err
	}
	resources, err := m.movable(ctx, mv.Spec.Account, mv.Status.From)
	if err != nil {
		return err
	}
	// A cutover that failed half way already runs some of them on the new
	// server; their files still come from the old one.
	for _, rid := range mv.Status.Resources {
		if slices.ContainsFunc(resources, func(r *store.Resource) bool { return r.ID == rid }) {
			continue
		}
		if r, err := svc.Store.Get(ctx, rid); err == nil && !r.Deleted() && r.Server == mv.Spec.To {
			resources = append(resources, r)
		}
	}
	paths, err := m.dataPaths(ctx, resources)
	if err != nil {
		return err
	}
	if !mv.Status.Lowered {
		progress(0, 4, "Keeping the account's DNS records' TTLs short")
		if err := m.lowerTTLs(ctx, mv); err != nil {
			return err
		}
		_ = m.writeMove(ctx, id, func(st *MoveStatus) { st.Lowered = true })
	}
	progress(1, 4, "Copying the account's files to the new server")
	sent, copied, archived, err := m.sendMove(ctx, from, to, mv, paths)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	ids := make([]store.ID, len(resources))
	for i, r := range resources {
		ids[i] = r.ID
	}
	_ = m.writeMove(ctx, id, func(st *MoveStatus) {
		st.Copies++
		st.LastCopy, st.Bytes, st.Paths, st.Resources, st.Stage = &now, sent, paths, ids, StageReady
		st.Subvolumes = copied
	})
	if !cutover {
		m.publishMove(ctx, mv, EventMoveCopied, "The account's files were copied to its new server.")
		return nil
	}
	_ = m.writeMove(ctx, id, func(st *MoveStatus) { st.Stage = StageCuttingOut })
	// The new server must be able to put the snapshots in place before
	// anything runs there, or the account would run there without its
	// files: an agent of an older release only places a standby's copies.
	for _, c := range copied {
		if _, err := PlaceCopy.Call(ctx, to, PlaceCopyInput{From: c.Copy, To: c.Source}, agent.CallOptions{Owner: id, Check: true}); err != nil {
			return err
		}
	}
	// The new server may keep an old copy of the account, frozen, as the
	// primary of a pair that failed over does, and what runs in a frozen
	// slice doesn't start.
	if err := m.thawOldCopies(ctx, to, id, []store.ID{mv.Spec.Account}); err != nil {
		return err
	}
	progress(2, 4, "Running the account's resources on the new server")
	servers := &servers{m: m}
	for _, r := range resources {
		if err := servers.Moved(ctx, r.ID, mv.Spec.To); err != nil {
			return err
		}
		svc.Modules.Enqueue(r.ID, "it moved to another server of the cluster")
	}
	m.reconnect(ctx, resources)
	if err := m.waitPlaced(ctx, ids, 5*time.Minute); err != nil {
		return err
	}
	progress(3, 4, "Putting the account's files in place")
	for _, c := range copied {
		if _, err := PlaceCopy.Call(ctx, to, PlaceCopyInput{From: c.Copy, To: c.Source}, agent.CallOptions{Owner: id}); err != nil {
			return err
		}
	}
	m.reapplyHosting(resources)
	if err := placePaths(ctx, from, to, archived, moveStaging(id), id); err != nil {
		return err
	}
	if err := m.repoint(ctx, mv, m.recordAddrs(ctx, mv.Spec.Account, mv.Status.From), m.recordAddrs(ctx, mv.Spec.Account, mv.Spec.To)); err != nil {
		return err
	}
	cut := time.Now().UTC()
	_ = m.writeMove(ctx, id, func(st *MoveStatus) { st.Stage, st.CutOver, st.Lowered = StageCutOver, &cut, false })
	m.publishMove(ctx, mv, EventMoveCutOver, "The account runs on its new server now.")
	progress(4, 4, "Done")
	return nil
}

// interruptedMoves marks the moves the panel stopped in the middle of
// copying or cutting over, which nothing runs any more, as failed, so they
// can be copied or cut over again.
func (m *Module) interruptedMoves(ctx context.Context) {
	svc := m.services()
	moves, _, err := Move.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return
	}
	for _, mv := range moves {
		if _, running := m.moving.Load(mv.ID); running || mv.Deleted() {
			continue
		}
		var msg string
		switch mv.Status.Stage {
		case StageCopying:
			msg = "The panel stopped while the move was copying; copy again."
		case StageCuttingOut:
			msg = "The panel stopped while the move was cutting over; cut over again."
		default:
			continue
		}
		_ = m.writeMove(ctx, mv.ID, func(st *MoveStatus) { st.Stage, st.Error = StageFailed, msg })
	}
}

// finishMove removes what a cut-over move's account left on the old
// server, and the copies the move made on the new one.
func (m *Module) finishMove(ctx context.Context, id store.ID) error {
	svc := m.services()
	mv, err := Move.Get(ctx, svc.Store, id)
	if err != nil {
		return err
	}
	if mv.Status.Stage != StageCutOver {
		return ErrMoveStage.New("stage", mv.Status.Stage)
	}
	// What runs beside the account's files goes before the account, which
	// owns them.
	ids := slices.Clone(mv.Status.Resources)
	slices.SortStableFunc(ids, func(a, b store.ID) int {
		ra, rb := strings.HasPrefix(string(a), "acct"), strings.HasPrefix(string(b), "acct")
		switch {
		case ra == rb:
			return 0
		case rb:
			return -1
		}
		return 1
	})
	for _, rid := range ids {
		if err := svc.Modules.Unplace(ctx, rid, mv.Status.From); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	// The old server's edge served the old copy until now.
	m.dropRoutes(ctx, mv.Status.From, ids)
	m.dropMoveCopies(ctx, mv, mv.Status)
	if err := m.writeMove(ctx, id, func(st *MoveStatus) { st.Stage, st.Error = StageFinished, "" }); err != nil {
		return err
	}
	m.publishMove(ctx, mv, EventMoveFinished, "The account's old copy was removed.")
	return nil
}

// moveAgents are the agents of the servers a move goes from and to.
func (m *Module) moveAgents(ctx context.Context, mv *store.Object[MoveSpec, MoveStatus]) (agent.Client, agent.Client, error) {
	from, err := m.agentOf(ctx, mv.Status.From)
	if err != nil {
		return nil, nil, err
	}
	to, err := m.agentOf(ctx, mv.Spec.To)
	if err != nil {
		return nil, nil, err
	}
	return from, to, nil
}

// movable lists the resources a move takes along: the account and what
// runs beside its files on its server.
func (m *Module) movable(ctx context.Context, account, from store.ID) ([]*store.Resource, error) {
	svc := m.services()
	acct, err := svc.Store.Get(ctx, account)
	if err != nil {
		return nil, err
	}
	out := []*store.Resource{acct}
	scope := store.AccountScope(account)
	for _, k := range svc.Kinds.All() {
		info := k.Info()
		if !followsAccount(info.Name) && info.Name != databaseServerKind {
			continue
		}
		cursor := ""
		for {
			page, err := svc.Store.List(ctx, store.Query{Kind: info.Name, Scope: &scope, Server: &from, Cursor: cursor, Limit: store.MaxLimit})
			if err != nil {
				return nil, err
			}
			for _, r := range page.Items {
				// Of the account's own database servers, its caches
				// move with it; checkMove refuses the others.
				if _, cache := accountDatabaseServer(r); info.Name == databaseServerKind && !cache {
					continue
				}
				if !r.Deleted() && r.Server == from {
					out = append(out, r)
				}
			}
			if page.Next == "" {
				break
			}
			cursor = page.Next
		}
	}
	// What the edge publishes for them goes along, served by the edge of
	// the server they run on.
	for _, r := range slices.Clone(out) {
		pubs, err := m.publicationsOf(ctx, svc.Store, r)
		if err != nil {
			return nil, err
		}
		for _, pub := range pubs {
			if pub.Server == from && !slices.ContainsFunc(out, func(o *store.Resource) bool { return o.ID == pub.ID }) {
				out = append(out, pub)
			}
		}
	}
	return out, nil
}

// dataPaths are the files and directories that hold resources' data, as
// their modules say, those under the cluster's data filesystem.
func (m *Module) dataPaths(ctx context.Context, resources []*store.Resource) ([]string, error) {
	svc := m.services()
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range resources {
		b, ok := data.Backup(r.Kind)
		if !ok || b.Paths == nil {
			continue
		}
		paths, err := b.Paths(ctx, r)
		if err != nil {
			return nil, err
		}
		for _, p := range paths {
			p = path.Clean(p)
			if !strings.HasPrefix(p, dataMount+"/") || strings.HasPrefix(p, DataDir+"/") || slices.Contains(out, p) {
				continue
			}
			out = append(out, p)
		}
	}
	slices.Sort(out)
	// A path inside another one copied goes with it.
	return slices.DeleteFunc(out, func(p string) bool {
		return slices.ContainsFunc(out, func(q string) bool { return q != p && strings.HasPrefix(p, q+"/") })
	}), nil
}

// moveStaging is where a move keeps its copies on the new server.
func moveStaging(id store.ID) string { return path.Join(DataDir, "moves", string(id)) }

// sendMove copies a move's paths to the new server: those that are
// subvolumes of their own as snapshots, the others as archives. It returns
// what went over, the subvolumes copied and the paths sent as archives,
// which the cutover puts in place each in its own way.
func (m *Module) sendMove(ctx context.Context, from, to agent.Client, mv *store.Object[MoveSpec, MoveStatus], paths []string) (int64, []CopiedSubvolume, []string, error) {
	sent, copied, err := sendSubvolumes(ctx, from, to, mv, ownSubvolumes(ctx, from, paths))
	if err != nil {
		return 0, nil, nil, err
	}
	// Kept at once, so the snapshots are found to send the next copy from,
	// and to drop, even if the archives fail.
	if len(copied) > 0 || len(mv.Status.Subvolumes) > 0 {
		if err := m.writeMove(ctx, mv.ID, func(st *MoveStatus) { st.Subvolumes = copied }); err != nil {
			return 0, nil, nil, err
		}
	}
	var archived []string
	for _, p := range paths {
		if inCopy(copied, p) == "" {
			archived = append(archived, p)
		}
	}
	n, err := copyPaths(ctx, from, to, archived, moveStaging(mv.ID), mv.ID)
	return sent + n, copied, archived, err
}

// ownSubvolumes are the paths that are writable Btrfs subvolumes of their
// own on a server, with no other subvolume inside them, so a snapshot
// holds all of what is in them and nothing else; an account without a
// disk quota has its files in the subvolume all accounts share, which
// isn't sent for one of them.
func ownSubvolumes(ctx context.Context, c agent.Client, paths []string) []string {
	list, err := agent.ListSubvolumes.Call(ctx, c, agent.MountPointInput{Mount: dataMount}, agent.CallOptions{})
	if err != nil {
		return nil
	}
	var own []string
	for _, p := range paths {
		is, nested := false, false
		for _, sv := range list.Subvolumes {
			switch {
			case sv.Path == p:
				is = !sv.ReadOnly
			case strings.HasPrefix(sv.Path, p+"/"):
				nested = true
			}
		}
		if is && !nested {
			own = append(own, p)
		}
	}
	return own
}

// sendSubvolumes snapshots subvolumes on the old server and receives the
// snapshots on the new one, each sending only what changed since the last
// copy when both servers still have that copy's snapshot. Only the newest
// snapshot of each subvolume stays on the old server and only the newest
// copy on the new one, to send the next copy from.
func sendSubvolumes(ctx context.Context, from, to agent.Client, mv *store.Object[MoveSpec, MoveStatus], subvolumes []string) (int64, []CopiedSubvolume, error) {
	id := mv.ID
	base := path.Join(moveStaging(id), "snapshots")
	last := ""
	if len(mv.Status.Subvolumes) > 0 {
		last = path.Base(path.Dir(mv.Status.Subvolumes[0].Copy))
	}
	stamp := copyStamp(time.Now().UTC(), last)
	var mine []agent.Snapshot
	if len(subvolumes) > 0 {
		label := "cluster_move_" + strings.ToLower(idPart(id)) + "_" + strings.ToLower(stamp)
		snaps, err := agent.SnapshotPaths.Call(ctx, from, agent.SnapshotPathsInput{Paths: subvolumes, Label: label}, agent.CallOptions{Owner: id})
		if err != nil {
			return 0, nil, err
		}
		var others []agent.Snapshot
		for _, s := range snaps.Snapshots {
			if slices.Contains(subvolumes, s.Source) {
				mine = append(mine, s)
			} else {
				others = append(others, s)
			}
		}
		dropSnaps(ctx, from, others, id)
	}
	if len(mine) == 0 {
		// Nothing goes as a snapshot any more, so what earlier copies sent
		// that way isn't needed to send from.
		if len(mv.Status.Subvolumes) > 0 {
			dropSnaps(ctx, from, staleSnapshots(mv.Status.Subvolumes, nil), id)
			_ = pruneCopies(ctx, to, base, 0, id)
		}
		return 0, nil, nil
	}
	src, ok := from.(agent.Streamer)
	dst, ok2 := to.(agent.Streamer)
	if !ok || !ok2 {
		dropSnaps(context.WithoutCancel(ctx), from, mine, id)
		return 0, nil, errors.New("the servers' agents can't stream snapshots here")
	}
	exists := func(c agent.Client, p string) bool {
		st, err := agent.StatPath.Call(ctx, c, agent.PathInput{Path: p}, agent.CallOptions{Owner: id})
		return err == nil && st.Exists
	}
	dest := path.Join(base, stamp)
	if _, err := agent.EnsureDir.Call(ctx, to, agent.EnsureDirInput{Path: dest, Mode: 0o700, Parents: true}, agent.CallOptions{Owner: id}); err != nil {
		dropSnaps(context.WithoutCancel(ctx), from, mine, id)
		return 0, nil, err
	}
	var sent int64
	var copied []CopiedSubvolume
	for _, s := range mine {
		parent := ""
		for _, p := range mv.Status.Subvolumes {
			if p.Source == s.Source && p.Snapshot != "" && exists(from, p.Snapshot) && exists(to, p.Copy) {
				parent = p.Snapshot
			}
		}
		pr, pw := io.Pipe()
		c := &counter{r: pr}
		go func() {
			pw.CloseWithError(src.SendSnapshot(ctx, agent.SnapshotStreamInput{Snapshot: s.Path, Parent: parent}, pw))
		}()
		err := dst.ReceiveSnapshot(ctx, dest, c)
		pr.CloseWithError(err)
		if err != nil {
			dropSnaps(context.WithoutCancel(ctx), from, mine, id)
			_ = dropCopy(context.WithoutCancel(ctx), to, dest, id)
			return 0, nil, err
		}
		sent += c.n
		copied = append(copied, CopiedSubvolume{Source: s.Source, Snapshot: s.Path, Copy: path.Join(dest, path.Base(s.Path))})
	}
	// A copy that can't be dropped yet only costs space until the next
	// copy, or the end of the move, drops it.
	dropSnaps(ctx, from, staleSnapshots(mv.Status.Subvolumes, copied), id)
	_ = pruneCopies(ctx, to, base, 1, id)
	return sent, copied, nil
}

// staleSnapshots are the snapshots earlier copies were sent from that
// kept doesn't hold.
func staleSnapshots(earlier, kept []CopiedSubvolume) []agent.Snapshot {
	var old []agent.Snapshot
	for _, p := range earlier {
		if p.Snapshot != "" && !slices.ContainsFunc(kept, func(c CopiedSubvolume) bool { return c.Snapshot == p.Snapshot }) {
			old = append(old, agent.Snapshot{Source: p.Source, Path: p.Snapshot})
		}
	}
	return old
}

// archiveName is where a path's archive goes in a move's or standby's
// directory on the receiving server.
func archiveName(i int) string { return "data-" + strconv.Itoa(i) + ".tar.zst" }

// copyPaths packs each path on the sending server, streams the archive to
// the receiving one through the panel and keeps it there, under dir; it
// returns how many bytes went over. Missing paths are skipped.
func copyPaths(ctx context.Context, from, to agent.Client, paths []string, dir string, owner store.ID) (int64, error) {
	src, ok := from.(agent.Streamer)
	dst, ok2 := to.(agent.Streamer)
	if !ok || !ok2 {
		return 0, errors.New("the servers' agents can't stream files here")
	}
	if _, err := agent.EnsureDir.Call(ctx, to, agent.EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}, agent.CallOptions{Owner: owner}); err != nil {
		return 0, err
	}
	var sent int64
	for i, p := range paths {
		info, err := agent.StatPath.Call(ctx, from, agent.PathInput{Path: p}, agent.CallOptions{Owner: owner})
		if err != nil {
			return sent, err
		}
		if !info.Exists || !info.Info.IsDir() {
			continue
		}
		name := ".racksail-copy-" + string(owner) + ".tar.zst"
		root := path.Dir(p)
		if _, err := agent.CreateArchive.Call(ctx, from, agent.CreateArchiveInput{
			Root: root, Source: path.Base(p), Dest: name, Format: system.FormatTarZst, Mode: 0o600,
		}, agent.CallOptions{Owner: owner}); err != nil {
			return sent, err
		}
		archive := path.Join(root, name)
		pr, pw := io.Pipe()
		counted := &counter{r: pr}
		go func() { pw.CloseWithError(src.Download(ctx, archive, pw)) }()
		err = dst.Upload(ctx, agent.UploadInput{Path: path.Join(dir, archiveName(i)), Mode: 0o600}, counted)
		pr.CloseWithError(err)
		_, _ = agent.RemovePath.Call(context.WithoutCancel(ctx), from, agent.RemovePathInput{Path: archive}, agent.CallOptions{Owner: owner})
		if err != nil {
			return sent, err
		}
		sent += counted.n
	}
	return sent, nil
}

// placePaths unpacks the archives copyPaths kept under dir into the
// paths they came from, owned as those are on the sending server.
func placePaths(ctx context.Context, from, to agent.Client, paths []string, dir string, owner store.ID) error {
	for i, p := range paths {
		archive := path.Join(dir, archiveName(i))
		var who system.Owner
		if info, err := agent.StatPath.Call(ctx, from, agent.PathInput{Path: p}, agent.CallOptions{Owner: owner}); err == nil && info.Exists {
			who = system.Owner{User: info.Info.Owner, Group: info.Info.Group}
		}
		if err := placeArchive(ctx, to, archive, p, who, owner); err != nil {
			return err
		}
	}
	return nil
}

// placeArchive unpacks an archive copyPaths kept into dest, both under the
// data filesystem. The archive holds what is inside the path it was made
// from, so it unpacks into dest itself. A missing archive places nothing.
func placeArchive(ctx context.Context, to agent.Client, archive, dest string, who system.Owner, owner store.ID) error {
	if st, err := agent.StatPath.Call(ctx, to, agent.PathInput{Path: archive}, agent.CallOptions{Owner: owner}); err != nil || !st.Exists {
		return nil
	}
	if _, err := agent.EnsureDir.Call(ctx, to, agent.EnsureDirInput{Path: path.Dir(dest), Mode: 0o755, Parents: true}, agent.CallOptions{Owner: owner}); err != nil {
		return err
	}
	rel := func(s string) string { return strings.TrimPrefix(strings.TrimPrefix(s, dataMount), "/") }
	_, err := agent.ExtractArchive.Call(ctx, to, agent.ExtractArchiveInput{
		Root: dataMount, Archive: rel(archive), Dest: rel(dest), Format: system.FormatTarZst, Owner: who, Merge: true,
	}, agent.CallOptions{Owner: owner})
	return err
}

// counter counts what goes through it.
type counter struct {
	r io.Reader
	n int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// dropMoveCopies removes what a move kept: its copies on the new server,
// the snapshots it received there among them, and the snapshots it sent
// them from on the old one.
func (m *Module) dropMoveCopies(ctx context.Context, mv *store.Object[MoveSpec, MoveStatus], st MoveStatus) {
	if to, err := m.agentOf(ctx, mv.Spec.To); err == nil {
		staging := moveStaging(mv.ID)
		_ = pruneCopies(ctx, to, path.Join(staging, "snapshots"), 0, mv.ID)
		_, _ = agent.RemovePath.Call(ctx, to, agent.RemovePathInput{Path: staging, Recursive: true}, agent.CallOptions{Owner: mv.ID})
	}
	if len(st.Subvolumes) == 0 {
		return
	}
	if from, err := m.agentOf(ctx, st.From); err == nil {
		dropSnaps(ctx, from, staleSnapshots(st.Subvolumes, nil), mv.ID)
	}
}

// reapplyHosting has the hosting of moved accounts applied again once
// their files are in place on the server they run on now and their sites
// are served there: the disk quota goes to the subvolumes put in place, and
// the suspension page in front of the routes their sites have on that
// server's edge.
func (m *Module) reapplyHosting(resources []*store.Resource) {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return
	}
	for _, r := range resources {
		if r.Kind == hostingCustomerKind {
			svc.Modules.Enqueue(r.ID, "its account's files and sites are in place on the server it runs on now")
		}
	}
}

// waitPlaced waits for resources that moved to be reconciled on their new
// server, so what their files go into is there.
func (m *Module) waitPlaced(ctx context.Context, ids []store.ID, limit time.Duration) error {
	svc := m.services()
	deadline := time.Now().Add(limit)
	for {
		pending := ""
		for _, id := range ids {
			r, err := svc.Store.Get(ctx, id)
			if err != nil {
				return err
			}
			st, err := r.CommonStatus()
			if err != nil {
				return err
			}
			switch st.Phase {
			case store.PhaseFailed:
				return ErrMoveResource.New("resource", string(id), "reason", st.Message)
			case store.PhaseReady, store.PhaseDegraded:
				if st.ObservedGeneration >= r.Generation {
					continue
				}
			}
			pending = string(id)
		}
		if pending == "" {
			return nil
		}
		if time.Now().After(deadline) {
			return ErrMoveResource.New("resource", pending, "reason", "it isn't ready on the new server yet")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// serverAddrs are a server's addresses the account's records may hold:
// its cluster address and, for the panel's own, every address it has.
func (m *Module) serverAddrs(ctx context.Context, server store.ID) []netip.Addr {
	svc := m.services()
	if server == "" {
		if svc == nil || svc.Agent == nil {
			return nil
		}
		state, err := agent.GetNetworkState.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			return nil
		}
		var out []netip.Addr
		for _, nic := range state.Interfaces {
			for _, a := range nic.Addresses {
				if p, err := netip.ParsePrefix(a.CIDR); err == nil && !p.Addr().IsLoopback() && !p.Addr().IsLinkLocalUnicast() {
					out = append(out, p.Addr())
				}
			}
		}
		return publicFirst(out)
	}
	s, err := Server.Get(ctx, svc.Store, server)
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, v := range s.Spec.PublicAddresses {
		if a, err := netip.ParseAddr(v); err == nil {
			out = append(out, a)
		}
	}
	if a, err := netip.ParseAddr(s.Spec.Address); err == nil {
		out = append(out, a)
	}
	return out
}

// recordAddrs are the addresses the records of an account on server
// point at, for repointing them as it moves: the failover address of the
// standby pair it follows there first, which its records point at, and
// then the server's own.
func (m *Module) recordAddrs(ctx context.Context, account, server store.ID) []netip.Addr {
	addrs := m.serverAddrs(ctx, server)
	svc := m.services()
	if server == "" || svc == nil {
		return addrs
	}
	a, ok, err := (&servers{m: m}).failoverAddress(ctx, svc.Store, account, server)
	if err != nil || !ok {
		return addrs
	}
	return append([]netip.Addr{a}, slices.DeleteFunc(addrs, func(b netip.Addr) bool { return b == a })...)
}

// publicFirst orders addresses so the public ones come first: records
// pointed at a server get the first of each family.
func publicFirst(addrs []netip.Addr) []netip.Addr {
	slices.SortStableFunc(addrs, func(a, b netip.Addr) int {
		switch {
		case a.IsPrivate() == b.IsPrivate():
			return 0
		case b.IsPrivate():
			return -1
		}
		return 1
	})
	return addrs
}

// lowerTTLs keeps the account's records' TTLs short, through the DNS
// module, as one change set.
func (m *Module) lowerTTLs(ctx context.Context, mv *store.Object[MoveSpec, MoveStatus]) error {
	moves, ok := m.dnsMoves()
	if !ok {
		return nil
	}
	svc := m.services()
	changes, err := moves.LowerTTLs(ctx, svc.Store, mv.Spec.Account, mv.Spec.ttl())
	if err != nil || len(changes) == 0 {
		return err
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("cluster"), Title: "Keep an account's DNS records short while it moves", Changes: changes})
	return err
}

// repoint points the account's records holding from's addresses at to's
// and gives back their TTLs; with no addresses it only gives back the
// TTLs.
func (m *Module) repoint(ctx context.Context, mv *store.Object[MoveSpec, MoveStatus], from, to []netip.Addr) error {
	moves, ok := m.dnsMoves()
	if !ok {
		return nil
	}
	svc := m.services()
	changes, err := moves.Repoint(ctx, svc.Store, mv.Spec.Account, from, to)
	if err != nil || len(changes) == 0 {
		return err
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("cluster"), Title: "Point a moved account's DNS records at its new server", Changes: changes})
	return err
}

// dnsMoves is the DNS module's part of moves, while it is on.
func (m *Module) dnsMoves() (capabilities.DNSMoves, bool) {
	svc := m.services()
	if svc == nil || svc.Capabilities == nil {
		return nil, false
	}
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		return nil, false
	}
	moves, ok := dns.(capabilities.DNSMoves)
	return moves, ok
}

// publishMove records one of the module's events about a move.
func (m *Module) publishMove(ctx context.Context, mv *store.Object[MoveSpec, MoveStatus], t, message string) {
	m.publishAbout(ctx, t, mv.ID, Move.Name(), mv.Scope, message, MoveData{Move: mv.ID, Account: mv.Spec.Account, From: mv.Status.From, To: mv.Spec.To})
}
