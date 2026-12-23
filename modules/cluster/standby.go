package cluster

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A standby pair keeps a warm copy of a server on another one: every few
// minutes the primary's data subvolumes go to the standby with Btrfs send
// and receive, only what changed since the last copy. The primary's
// MariaDB and PostgreSQL servers keep replicas on the standby that follow
// every change, and the copies carry a dump of each other database the
// primary serves. Failing over has the primary's accounts and database
// servers run on the standby from the last copy and the replicas, and
// sends their traffic there, by DNS or by moving a failover address;
// failing back copies what changed on the standby back and returns them.

// Standby states.
const (
	StateStandingBy  = "standing-by"
	StateFailingOver = "failing-over"
	StateFailedOver  = "failed-over"
	StateFailingBack = "failing-back"
)

// Failover methods.
const (
	FailoverDNS        = "dns"
	FailoverFloatingIP = "floating-ip"
)

// StandbySpec pairs a server with a warm standby.
type StandbySpec struct {
	Name string `json:"name" pattern:"^[a-z0-9][a-z0-9-]{0,62}$" doc:"What the pair is called" example:"web1-standby"`
	// Primary is the server copied; empty for the panel's own.
	Primary store.ID `json:"primary,omitempty" doc:"The server whose accounts and databases are copied; the panel's own when left out. It can't be changed."`
	Standby store.ID `json:"standby" doc:"The server that keeps the copies and takes over. It can't be changed."`
	Every   int      `json:"everyMinutes,omitempty" minimum:"5" maximum:"1440" doc:"How often a copy is made, in minutes; each sends only what changed since the last. 15 when left out"`
	Keep    int      `json:"keep,omitempty" minimum:"1" maximum:"30" doc:"How many copies the standby keeps; 3 when left out"`
	Paused  bool     `json:"paused,omitempty" doc:"Stop making copies until resumed"`
	// Destination is added to new backup policies, so backups reach the
	// standby's side too.
	Destination store.ID     `json:"destination,omitempty" doc:"A backups destination new backup policies also send to, such as a repository the standby keeps"`
	Failover    FailoverSpec `json:"failover,omitzero" doc:"How traffic reaches the standby once it takes over"`
}

// FailoverSpec is how a pair fails over.
type FailoverSpec struct {
	Method string `json:"method,omitempty" enum:"dns,floating-ip" doc:"dns points the accounts' DNS records at the standby, and keeps their TTLs at 300 seconds at most while the pair stands, so resolvers soon follow; floating-ip moves a failover address to it through its provider. dns when left out"`
	// Address and Provider are for floating-ip.
	Address  store.ID `json:"address,omitempty" doc:"For floating-ip, the failover address that moves to the standby"`
	Provider store.ID `json:"provider,omitempty" doc:"For floating-ip, the failover provider entry that routes the address to the standby"`
	// Automatic fails over when the primary stops answering.
	Automatic bool `json:"automatic,omitempty" doc:"Fail over on its own once the primary hasn't answered for afterMinutes, unless the standby still reaches its sites"`
	After     int  `json:"afterMinutes,omitempty" minimum:"2" maximum:"1440" doc:"How long the primary may not answer before an automatic failover, in minutes; 5 when left out"`
}

// StandbyStatus is how a pair stands.
type StandbyStatus struct {
	store.Status
	State      string            `json:"state,omitempty" enum:"standing-by,failing-over,failed-over,failing-back" doc:"standing by with copies, failing over, failed over (the standby serves), or failing back"`
	LastCopy   *time.Time        `json:"lastCopy,omitempty" doc:"When the last copy was made"`
	NextCopy   *time.Time        `json:"nextCopy,omitempty" doc:"When the next copy is due"`
	Bytes      int64             `json:"bytes,omitempty" doc:"What the last copy sent, in bytes"`
	Copy       string            `json:"copy,omitempty" doc:"Where the last copy is on the standby"`
	Subvolumes []CopiedSubvolume `json:"subvolumes,omitempty" doc:"The subvolumes copied, with the last copy of each"`
	Databases  []store.ID        `json:"databases,omitempty" doc:"The databases whose dumps the last copy holds, which a failover loads: those of database servers that keep no replica on the standby, or whose replica doesn't follow them"`
	// Replicas are how the replicas the primary's database servers keep on
	// the standby stand, and while the pair fails back, those the standby's
	// keep on the primary.
	Replicas   []capabilities.DatabaseReplica `json:"replicas,omitempty" doc:"How the replicas the primary's database servers keep on the standby stand, as the last copy left them and as read every minute since; while the pair fails back, those kept on the primary"`
	Resources  []store.ID                     `json:"resources,omitempty" doc:"What runs on the standby since it took over"`
	FailedOver *time.Time                     `json:"failedOver,omitempty" doc:"When the standby took over"`
	// Down is when the primary was first seen not answering.
	Down *time.Time `json:"down,omitempty" doc:"Since when the primary hasn't answered"`
	// Reached is when the standby was first found to reach the websites
	// of the primary, which doesn't answer the panel.
	Reached *time.Time `json:"reached,omitempty" doc:"Since when the standby reaches the sites of the primary, which doesn't answer the panel, so the pair doesn't fail over on its own"`
	// Unchecked is why the standby couldn't tell whether the primary's
	// websites answer, which holds an automatic failover too.
	Unchecked string `json:"unchecked,omitempty" doc:"Why the standby couldn't tell whether the sites of the primary, which doesn't answer the panel, still answer, so the pair doesn't fail over on its own"`
	// Unfrozen is why freezing what the primary ran for the accounts the
	// standby serves last failed.
	Unfrozen string `json:"unfrozen,omitempty" doc:"Why freezing what the primary still runs for the accounts the standby serves failed, while the primary answers"`
	// Provider is the address's provider before a failover moved it.
	Provider store.ID `json:"provider,omitempty" doc:"The failover address's provider entry before the failover, which failing back gives back"`
	Error    string   `json:"error,omitempty" doc:"Why the last copy, failover or failback failed"`
}

// CopiedSubvolume is a subvolume of the primary and its last copy.
type CopiedSubvolume struct {
	Source   string `json:"source" doc:"The subvolume on the primary" example:"/srv/racksail"`
	Snapshot string `json:"snapshot" doc:"Its last snapshot on the primary, which the next copy is sent from"`
	Copy     string `json:"copy" doc:"Its last copy on the standby"`
}

// FailoverInput is what failing over may do first.
type FailoverInput struct {
	// CopyFirst makes one last copy before the failover, while the primary
	// still answers, as before taking it down.
	CopyFirst bool `json:"copyFirst,omitempty" doc:"Make one last copy first, while the primary still answers, so the standby misses only what changes while it fails over. For a failover you plan, such as to take the primary down; not when the primary's data went bad, which the copy would bring along"`
}

// Standby is the cluster.standby kind.
var Standby = store.Define[StandbySpec, StandbyStatus](store.KindInfo{
	Name: "cluster.standby", Prefix: "standby", Scope: store.ScopeServer,
	Title: "Standby pair", Plural: "standby-pairs",
	Description: "Keeps a warm copy of a server on another one: its data subvolumes go to the standby with Btrfs send and receive every few minutes, " +
		"only what changed. Its MariaDB and PostgreSQL servers keep replicas on the standby that follow every change, and each copy carries a dump of every other database it serves. " +
		"Failing over runs its accounts and database servers on the standby from the last copy and the replicas, and sends their traffic there by DNS or by moving a failover address; " +
		"failing back copies what changed back and returns them.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, Fold: true, Conflict: ErrStandbyTaken}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	Actions: []store.Action{
		{
			Name: "copy", Title: "Copy now", Summary: "Copy the primary to the standby now",
			Description: "Makes a copy now rather than when the next is due: what changed since the last copy, and fresh dumps of the databases no replica keeps. " +
				"A database server's replica that doesn't follow it is seeded anew.",
			Risk: store.RiskLow, Long: true, Past: "copied", ChangeTitle: "Copy a server to its standby",
		},
		{
			Name: "failover", Title: "Fail over", Summary: "Run the primary's accounts on the standby",
			Description: "Runs the primary's accounts and database servers on the standby from the last copy, promoting the database servers' replicas " +
				"and loading the other databases' dumps, and sends their traffic to the standby. A primary that still answers stops taking writes first, " +
				"and each replica catches up with it. What changed in the primary's files and other databases since the last copy isn't on the standby, " +
				"unless the failover makes one last copy first, while the primary still answers.",
			Risk: store.RiskHigh, Long: true, Past: "failed_over", ChangeTitle: "Fail a server over to its standby", Input: FailoverInput{},
		},
		{
			Name: "failback", Title: "Fail back", Summary: "Return the accounts to the primary",
			Description: "Copies what the accounts and databases are now on the standby back to the primary, runs them there again and sends their traffic back. " +
				"The database servers that keep replicas have them seeded on the primary, and promoted there once the standby's servers stop taking writes. " +
				"The standby then keeps copies again.",
			Risk: store.RiskHigh, Long: true, Past: "failed_back", ChangeTitle: "Fail a server back from its standby",
		},
	},
	UI: store.UIHints{
		Icon: "copy", TitleField: "name",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.standby"}, {Field: "status.state", Format: "badge"}, {Field: "status.lastCopy", Format: "date"}},
		Fields:  map[string]store.FieldHint{"failover.method": {Widget: "select"}},
	},
	// The standby's copies are of data the server's resources' kinds contribute.
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(func(ctx context.Context, obj, old *store.Object[StandbySpec, StandbyStatus]) error {
	var f fields
	s := obj.Spec
	if !s.Standby.Valid() {
		f.bad("standby", "name the server that keeps the copies")
	}
	if s.Standby == s.Primary {
		f.bad("standby", "the standby is another server than the primary")
	}
	if s.Failover.Method == FailoverFloatingIP && (s.Failover.Address == "" || s.Failover.Provider == "") {
		f.bad("failover.address", "a floating-ip failover names the failover address and the provider entry that routes it to the standby")
	}
	if old != nil && (old.Spec.Primary != s.Primary || old.Spec.Standby != s.Standby) {
		f.bad("standby", "a pair keeps its servers; remove it and make another")
	}
	return f.err()
})

func (s StandbySpec) every() time.Duration {
	if s.Every <= 0 {
		return 15 * time.Minute
	}
	return time.Duration(s.Every) * time.Minute
}

func (s StandbySpec) keep() int {
	if s.Keep <= 0 {
		return 3
	}
	return s.Keep
}

func (f FailoverSpec) after() time.Duration {
	if f.After <= 0 {
		return 5 * time.Minute
	}
	return time.Duration(f.After) * time.Minute
}

// Standby jobs.
const (
	jobStandbyCopy     = "cluster.standby.copy"
	jobStandbyFailover = "cluster.standby.failover"
)

type standbyArgs struct {
	Standby store.ID `json:"standby"`
}

// checkStandbyRemoval refuses removing a pair while it copies, fails over
// or fails back: removing it deletes the copies a failover puts in place,
// and the record of what runs on the standby that a failback takes back.
func (m *Module) checkStandbyRemoval(ctx context.Context, c *hooks.Context) error {
	if c.Change == nil || c.Change.Kind != Standby.Name() || c.Change.Op != changeset.OpDelete {
		return nil
	}
	if _, running := m.moving.Load(c.Change.ID); running {
		return ErrStandbyState.New("state", "busy")
	}
	return nil
}

// checkStandby refuses a pair whose servers can't be one: the standby must
// be a joined server, and a server is in one pair at most. One that fails
// over by floating IP must name a failover address.
func (m *Module) checkStandby(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != Standby.Name() {
		return nil
	}
	rd := readerOf(ctx, m.services())
	if rd == nil {
		return nil
	}
	var spec StandbySpec
	if err := json.Unmarshal(ch.After, &spec); err != nil {
		return err
	}
	srv, err := Server.Get(ctx, rd, spec.Standby)
	if err != nil || srv.Deleted() || srv.Status.JoinedAt == nil {
		return ErrNoServer.New("server", string(spec.Standby))
	}
	if spec.Primary != "" {
		if p, err := Server.Get(ctx, rd, spec.Primary); err != nil || p.Deleted() || p.Status.JoinedAt == nil {
			return ErrNoServer.New("server", string(spec.Primary))
		}
	}
	// A pair fails over by floating IP only to an address a provider
	// routes.
	if spec.Failover.Method == FailoverFloatingIP {
		if fo, err := m.addressFailover(); err == nil {
			if _, ok, err := fo.FailoverProvider(ctx, rd, spec.Failover.Address); err != nil || !ok {
				return ErrStandbyAddress.New("address", string(spec.Failover.Address))
			}
		}
	}
	pairs, _, err := Standby.List(ctx, rd, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	for _, p := range pairs {
		if p.ID == ch.ID || p.Deleted() {
			continue
		}
		if p.Spec.Primary == spec.Primary || p.Spec.Standby == spec.Primary || p.Spec.Primary == spec.Standby || p.Spec.Standby == spec.Standby {
			return ErrStandbyPaired.New("name", p.Spec.Name)
		}
	}
	return nil
}

// standbyDestinations adds the destination standby pairs name to a new
// backup policy, so the backups it makes reach the standby's side too.
func (m *Module) standbyDestinations(ctx context.Context, c *hooks.Context) error {
	rd := readerOf(ctx, m.services())
	if rd == nil {
		return nil
	}
	pairs, _, err := Standby.List(ctx, rd, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	var wanted []store.ID
	for _, p := range pairs {
		if !p.Deleted() && p.Spec.Destination != "" && !slices.Contains(wanted, p.Spec.Destination) {
			wanted = append(wanted, p.Spec.Destination)
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	for _, i := range c.Changes {
		after, err := addStandbyDestination(c.ChangeSet.Changes[i].After, wanted)
		if err != nil {
			return err
		}
		c.ChangeSet.Changes[i].After = after
	}
	return nil
}

// maxPolicyDestinations is how many destinations a backup policy has at
// most.
const maxPolicyDestinations = 8

// addStandbyDestination adds destinations to a backup policy's spec,
// keeping every other field as it is.
func addStandbyDestination(raw json.RawMessage, add []store.ID) (json.RawMessage, error) {
	var spec map[string]json.RawMessage
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	var have []store.ID
	if d, ok := spec["destinations"]; ok {
		if err := json.Unmarshal(d, &have); err != nil {
			return nil, err
		}
	}
	changed := false
	for _, id := range add {
		// A policy goes to eight destinations at most; one that has them
		// all keeps them.
		if !slices.Contains(have, id) && len(have) < maxPolicyDestinations {
			have, changed = append(have, id), true
		}
	}
	if !changed {
		return raw, nil
	}
	d, err := json.Marshal(have)
	if err != nil {
		return nil, err
	}
	spec["destinations"] = d
	return json.Marshal(spec)
}

// standbyReconciler schedules a pair's first copy and clears its copies
// once it is removed.
type standbyReconciler struct{ m *Module }

func (r *standbyReconciler) Plan(ctx context.Context, obj *store.Object[StandbySpec, StandbyStatus], req reconcile.Request) (reconcile.Plan, error) {
	// Copies run as jobs between two servers' agents.
	return reconcile.Plan{}, nil
}

func (r *standbyReconciler) Apply(ctx context.Context, obj *store.Object[StandbySpec, StandbyStatus], plan reconcile.Plan, ex reconcile.Executor) (StandbyStatus, error) {
	m := r.m
	svc := m.services()
	st := obj.Status
	if fresh, err := Standby.Get(ctx, svc.Store, obj.ID); err == nil {
		st = fresh.Status
	}
	st.Status.ObservedGeneration = obj.Generation
	if obj.Deleted() {
		m.dropStandby(ctx, obj, st)
		return st, nil
	}
	if st.State == "" {
		st.State = StateStandingBy
		now := time.Now().UTC()
		st.NextCopy = &now
	}
	st.Status.Phase, st.Status.Message = standbyPhase(obj.Spec, st)
	return st, nil
}

// standbyPhase is the phase a pair's state shows as.
func standbyPhase(spec StandbySpec, st StandbyStatus) (store.Phase, string) {
	switch {
	case (st.State == StateFailingOver || st.State == StateFailingBack) && st.Error != "":
		return store.PhaseFailed, st.Error
	case st.State == StateFailingOver || st.State == StateFailingBack:
		return store.PhaseApplying, ""
	case st.Error != "":
		return store.PhaseDegraded, st.Error
	case st.State == StateStandingBy && st.Down != nil && st.Reached != nil:
		return store.PhaseDegraded, "The panel doesn't reach the primary, but the standby reaches its sites, so the pair doesn't fail over on its own."
	case st.State == StateStandingBy && st.Down != nil && st.Unchecked != "":
		return store.PhaseDegraded, "The panel doesn't reach the primary, and the standby couldn't tell whether its sites answer, so the pair doesn't fail over on its own: " + st.Unchecked
	case st.State == StateFailedOver:
		return store.PhaseDegraded, "The standby serves the primary's accounts."
	case st.LastCopy == nil && !spec.Paused:
		return store.PhasePending, "Waiting for the first copy."
	}
	return store.PhaseReady, ""
}

// PlanAction implements reconcile.ActionPlanner: the work spans the two
// servers, so the plan lists it as effects on each.
func (r *standbyReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Standby.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	copies := path.Join(DataDir, "standby", string(obj.ID))
	if req.Read != nil {
		if gone := goneServer(ctx, req.Read, obj.Spec); gone != "" {
			return reconcile.ActionPlan{}, ErrNoServer.New("server", serverLabel(ctx, req.Read, gone))
		}
	}
	var effects []system.Effect
	switch req.Action {
	case "copy":
		if !canCopy(obj.Status) {
			return reconcile.ActionPlan{}, ErrStandbyState.New("state", obj.Status.State)
		}
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "receive", Target: copies, Server: string(obj.Spec.Standby)})
	case "failover":
		in, err := failoverInput(req.Input)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		if !canFailOver(obj.Status) {
			return reconcile.ActionPlan{}, ErrStandbyState.New("state", obj.Status.State)
		}
		if in.CopyFirst {
			if obj.Status.State != StateStandingBy {
				return reconcile.ActionPlan{}, ErrStandbyCopyFirst.New("name", obj.Spec.Name)
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "receive", Target: copies, Server: string(obj.Spec.Standby)})
		}
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "restore", Target: "the primary's accounts and databases", Server: string(obj.Spec.Standby), Destructive: true})
	case "failback":
		if !canFailBack(obj.Status) {
			return reconcile.ActionPlan{}, ErrStandbyState.New("state", obj.Status.State)
		}
		effects = append(effects,
			system.Effect{Type: system.EffectFile, Action: "restore", Target: "the accounts and databases", Server: string(obj.Spec.Primary), Destructive: true},
			system.Effect{Type: system.EffectFile, Action: "remove", Target: "the accounts' files", Server: string(obj.Spec.Standby), Destructive: true})
	default:
		return reconcile.ActionPlan{}, fmt.Errorf("unknown action %s", req.Action)
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: effects}}, nil
}

// ApplyAction implements reconcile.ActionApplier: copies, failovers and
// failbacks move data between two servers' agents through the panel, the
// only one that reaches both.
func (r *standbyReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	switch req.Action {
	case "copy":
		return nil, r.m.copyStandby(ctx, req.Resource.ID, nil)
	case "failover":
		in, err := failoverInput(req.Input)
		if err != nil {
			return nil, err
		}
		return nil, r.m.failoverWith(ctx, req.Resource.ID, in, nil)
	case "failback":
		return nil, r.m.failback(ctx, req.Resource.ID, nil)
	}
	return nil, fmt.Errorf("unknown action %s", req.Action)
}

// failoverInput reads the failover action's input, which may be left out.
func failoverInput(raw json.RawMessage) (FailoverInput, error) {
	var in FailoverInput
	if len(raw) == 0 || string(raw) == "null" {
		return in, nil
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, i18n.Invalid(i18n.Field("input", i18n.ErrBadValue, "reason", err.Error()))
	}
	return in, nil
}

// runStandbyCopy is the jobStandbyCopy handler.
func (m *Module) runStandbyCopy(ctx context.Context, job *jobs.Job, raw json.RawMessage, rep jobs.Reporter) (any, error) {
	var args standbyArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	return nil, m.copyStandby(ctx, args.Standby, rep)
}

// runStandbyFailover is the jobStandbyFailover handler, for automatic
// failovers.
func (m *Module) runStandbyFailover(ctx context.Context, job *jobs.Job, raw json.RawMessage, rep jobs.Reporter) (any, error) {
	var args standbyArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	return nil, m.failover(ctx, args.Standby, rep)
}

// writeStandby changes some fields of a pair's status, keeping the rest.
func (m *Module) writeStandby(ctx context.Context, id store.ID, fn func(st *StandbyStatus)) error {
	svc := m.services()
	return svc.Store.Write(ctx, store.WriteMeta{Actor: "module:cluster"}, func(tx store.Tx) error {
		p, err := Standby.Get(ctx, tx, id)
		if err != nil {
			return err
		}
		st := p.Status
		fn(&st)
		st.Status.Phase, st.Status.Message = standbyPhase(p.Spec, st)
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, raw)
	})
}

// canFailOver reports whether a pair can fail over: standing by with a
// copy, or after a failover that failed, to try it again.
func canFailOver(st StandbyStatus) bool {
	return copied(st) && (st.State == StateStandingBy || st.State == StateFailingOver && st.Error != "")
}

// copied reports whether a pair made a copy. One of a primary with nothing
// to send, but database servers whose replicas hold what they keep, sends
// nothing to the standby, where a failover promotes the replicas.
func copied(st StandbyStatus) bool { return st.Copy != "" || st.LastCopy != nil }

// canFailBack reports whether a pair can fail back: failed over, or after
// a failback the panel stopped in the middle of, to try it again.
func canFailBack(st StandbyStatus) bool {
	return st.State == StateFailedOver || st.State == StateFailingBack && st.Error != ""
}

// canCopy reports whether a pair can make a copy: not while its standby
// serves the primary's accounts, nor while a failover or failback is under
// way or waits to be tried again.
func canCopy(st StandbyStatus) bool {
	return st.State != StateFailedOver && st.State != StateFailingOver && st.State != StateFailingBack
}

// interruptedStandbys marks the failovers and failbacks the panel stopped
// in the middle of, which nothing runs any more, so they can be tried
// again.
func (m *Module) interruptedStandbys(ctx context.Context) {
	svc := m.services()
	pairs, _, err := Standby.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return
	}
	for _, p := range pairs {
		var msg string
		if _, running := m.moving.Load(p.ID); running {
			continue
		}
		switch {
		case p.Deleted() || p.Status.Error != "":
			continue
		case p.Status.State == StateFailingOver:
			msg = "The panel stopped while the pair was failing over; fail over again."
		case p.Status.State == StateFailingBack:
			msg = "The panel stopped while the pair was failing back; fail back again."
		default:
			continue
		}
		_ = m.writeStandby(ctx, p.ID, func(st *StandbyStatus) { st.Error = msg })
	}
}

// busy keeps two copies, failovers or failbacks of one pair from running
// at once.
func (m *Module) busy(id store.ID) (release func(), err error) {
	if _, taken := m.moving.LoadOrStore(id, true); taken {
		return nil, ErrStandbyState.New("state", "busy")
	}
	return func() { m.moving.Delete(id) }, nil
}

// primaryResources lists what runs on a pair's primary and moves to the
// standby on a failover: every account placed there with what runs beside
// its files, and the database servers there with their databases and
// users.
func (m *Module) primaryResources(ctx context.Context, primary store.ID) ([]*store.Resource, []*store.Resource, error) {
	svc := m.services()
	var out, databases []*store.Resource
	each := func(kind string, fn func(r *store.Resource) error) error {
		cursor := ""
		for {
			page, err := svc.Store.List(ctx, store.Query{Kind: kind, Server: &primary, Cursor: cursor, Limit: store.MaxLimit})
			if err != nil {
				return err
			}
			for _, r := range page.Items {
				if !r.Deleted() && r.Server == primary {
					if err := fn(r); err != nil {
						return err
					}
				}
			}
			if page.Next == "" {
				return nil
			}
			cursor = page.Next
		}
	}
	if err := each("core.account", func(r *store.Resource) error {
		list, err := m.movable(ctx, r.ID, primary)
		out = append(out, list...)
		return err
	}); err != nil {
		return nil, nil, err
	}
	for _, kind := range []string{"databases.server", "databases.database", "databases.user"} {
		if _, ok := svc.Kinds.Get(kind); !ok {
			continue
		}
		if err := each(kind, func(r *store.Resource) error {
			out = append(out, r)
			if kind == "databases.database" {
				databases = append(databases, r)
			}
			return nil
		}); err != nil {
			return nil, nil, err
		}
	}
	return out, databases, nil
}

// dumpDir is where a database's dump goes on the primary before each
// copy, inside the subvolume the copy sends.
func dumpDir(pair, database store.ID) string {
	return path.Join(DataDir, "dumps", string(pair), string(database))
}

// copyStandby makes one copy of a pair's primary on its standby.
func (m *Module) copyStandby(ctx context.Context, id store.ID, rep jobs.Reporter) (err error) {
	svc := m.services()
	if svc == nil {
		return ErrHubUnavailable.New("reason", "the cluster module hasn't started")
	}
	release, err := m.busy(id)
	if err != nil {
		return err
	}
	defer release()
	pair, err := Standby.Get(ctx, svc.Store, id)
	if err != nil {
		return err
	}
	if !canCopy(pair.Status) {
		return ErrStandbyState.New("state", pair.Status.State)
	}
	defer func() {
		next := time.Now().UTC().Add(pair.Spec.every())
		msg := ""
		if err != nil {
			msg = err.Error()
			m.publishStandby(context.WithoutCancel(ctx), pair, EventStandbyFailed, "A copy to the standby "+pair.Spec.Name+" failed: "+msg)
		}
		_ = m.writeStandby(context.WithoutCancel(ctx), id, func(st *StandbyStatus) { st.Error, st.NextCopy = msg, &next })
	}()
	return m.copyOnce(ctx, pair, rep)
}

// copyOnce makes one copy of a pair's primary on its standby, for a copy
// or failover that holds the pair.
func (m *Module) copyOnce(ctx context.Context, pair *store.Object[StandbySpec, StandbyStatus], rep jobs.Reporter) error {
	id := pair.ID
	progress := func(done, total int64, msg string) {
		if rep != nil {
			rep.Progress(done, total, msg)
		}
	}
	from, err := m.agentOf(ctx, pair.Spec.Primary)
	if err != nil {
		return err
	}
	to, err := m.agentOf(ctx, pair.Spec.Standby)
	if err != nil {
		return err
	}
	_, ok := from.(agent.Streamer)
	_, ok2 := to.(agent.Streamer)
	if !ok || !ok2 {
		return errors.New("the servers' agents can't stream snapshots here")
	}
	resources, databases, err := m.primaryResources(ctx, pair.Spec.Primary)
	if err != nil {
		return err
	}
	paths, err := m.dataPaths(ctx, resources)
	if err != nil {
		return err
	}
	// The databases of the servers whose replica doesn't follow them now
	// go into the copy as dumps, and only once the copy landed are those
	// replicas seeded: a seed empties a replica first, so one that fails
	// leaves the copy's dumps to fail over from.
	reps, withReplicas := m.databaseReplicas()
	var kept []store.ID
	var replicas []capabilities.DatabaseReplica
	if withReplicas {
		progress(0, 6, "Keeping the database servers' replicas on the standby")
		if kept, err = m.keepReplicas(ctx, reps, pair, databaseServers(resources, pair.Spec.Primary), pair.Spec.Standby); err != nil {
			return err
		}
		replicas = m.replicaStates(ctx, reps, id, kept, pair.Spec.Standby)
	}
	progress(1, 6, "Dumping the databases")
	databases = toDump(databases, following(replicas))
	if err := m.pruneDumps(ctx, from, id, databases); err != nil {
		return err
	}
	dumped, err := m.dumpDatabases(ctx, from, id, databases)
	if err != nil {
		return err
	}
	if len(dumped) > 0 {
		paths = append(paths, path.Join(DataDir, "dumps", string(id)))
	}
	if len(paths) == 0 {
		now := time.Now().UTC()
		if err := m.writeStandby(ctx, id, func(st *StandbyStatus) { st.LastCopy, st.Bytes, st.Databases, st.Replicas = &now, 0, nil, replicas }); err != nil {
			return err
		}
	} else {
		landed, err := m.sendCopy(ctx, pair, from, to, paths, progress)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if err := m.writeStandby(ctx, id, func(st *StandbyStatus) {
			st.LastCopy, st.Bytes, st.Copy, st.Subvolumes, st.Databases, st.Replicas = &now, landed.sent, landed.dest, landed.copied, dumped, replicas
		}); err != nil {
			return err
		}
		m.publishStandby(ctx, pair, EventStandbyCopied, "A copy went to the standby "+pair.Spec.Name+".")
	}
	if len(kept) > 0 && slices.ContainsFunc(replicas, func(r capabilities.DatabaseReplica) bool { return r.State != capabilities.ReplicaFollowing }) {
		progress(5, 6, "Seeding the database servers' replicas that don't follow them")
		replicas = m.seedReplicas(ctx, reps, id, kept, pair.Spec.Standby)
		if err := m.writeStandby(ctx, id, func(st *StandbyStatus) { st.Replicas = replicas }); err != nil {
			return err
		}
	}
	progress(6, 6, "Done")
	return nil
}

// landedCopy is what a copy sent to the standby, and where it went.
type landedCopy struct {
	dest   string
	sent   int64
	copied []CopiedSubvolume
}

// sendCopy snapshots paths on the primary and sends each snapshot to the
// standby, only what changed since the last copy's, then keeps only the
// newest snapshot of each on the primary and as many copies on the
// standby as the pair says.
func (m *Module) sendCopy(ctx context.Context, pair *store.Object[StandbySpec, StandbyStatus], from, to agent.Client, paths []string, progress func(done, total int64, msg string)) (landedCopy, error) {
	id := pair.ID
	src, ok := from.(agent.Streamer)
	dst, ok2 := to.(agent.Streamer)
	if !ok || !ok2 {
		return landedCopy{}, errors.New("the servers' agents can't stream snapshots here")
	}
	progress(2, 6, "Taking the snapshots to copy")
	stamp := copyStamp(time.Now().UTC(), path.Base(pair.Status.Copy))
	label := labelStandby + strings.ToLower(idPart(id)) + "_" + strings.ToLower(stamp)
	snaps, err := agent.SnapshotPaths.Call(ctx, from, agent.SnapshotPathsInput{Paths: paths, Label: label}, agent.CallOptions{Owner: id})
	if err != nil {
		return landedCopy{}, err
	}
	if svc := m.services(); len(snaps.Unprotected) > 0 && svc != nil && svc.Log != nil {
		svc.Log.Warn("the copy on a standby goes without what isn't on Btrfs", "pair", id, "paths", snaps.Unprotected)
	}
	base := path.Join(DataDir, "standby", string(id))
	dest := path.Join(base, stamp)
	if _, err := agent.EnsureDir.Call(ctx, to, agent.EnsureDirInput{Path: dest, Mode: 0o700, Parents: true}, agent.CallOptions{Owner: id}); err != nil {
		dropSnaps(context.WithoutCancel(ctx), from, snaps.Snapshots, id)
		return landedCopy{}, err
	}
	progress(3, 6, "Sending what changed to the standby")
	var sent int64
	var copied []CopiedSubvolume
	for _, s := range snaps.Snapshots {
		parent := ""
		for _, p := range pair.Status.Subvolumes {
			if p.Source == s.Source && p.Snapshot != "" {
				if st, err := agent.StatPath.Call(ctx, from, agent.PathInput{Path: p.Snapshot}, agent.CallOptions{}); err == nil && st.Exists {
					parent = p.Snapshot
				}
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
			dropSnaps(context.WithoutCancel(ctx), from, snaps.Snapshots, id)
			_ = dropCopy(context.WithoutCancel(ctx), to, dest, id)
			return landedCopy{}, err
		}
		sent += c.n
		copied = append(copied, CopiedSubvolume{Source: s.Source, Snapshot: s.Path, Copy: path.Join(dest, path.Base(s.Path))})
	}
	progress(4, 6, "Keeping as many copies as the pair says")
	// Here only the newest snapshot of each subvolume stays, to send the
	// next copy from.
	var old []agent.Snapshot
	for _, p := range pair.Status.Subvolumes {
		if p.Snapshot != "" && !slices.ContainsFunc(copied, func(c CopiedSubvolume) bool { return c.Snapshot == p.Snapshot }) {
			old = append(old, agent.Snapshot{Source: p.Source, Path: p.Snapshot})
		}
	}
	dropSnaps(ctx, from, old, id)
	if err := pruneCopies(ctx, to, base, pair.Spec.keep(), id); err != nil {
		return landedCopy{}, err
	}
	return landedCopy{dest: dest, sent: sent, copied: copied}, nil
}

// copyStamp names a copy by when it is made, to the millisecond, and
// always after the last copy, which one made right after it can share the
// millisecond with.
func copyStamp(at time.Time, last string) string {
	stamp := func(t time.Time) string {
		return t.Format("20060102T150405") + fmt.Sprintf("%03d", t.Nanosecond()/int(time.Millisecond))
	}
	s := stamp(at)
	if len(last) == len(s) && s <= last {
		t, err := time.Parse("20060102T150405", last[:15])
		ms, err2 := strconv.Atoi(last[15:])
		if err == nil && err2 == nil {
			s = stamp(t.Add(time.Duration(ms+1) * time.Millisecond))
		}
	}
	return s
}

// dumpDatabases writes a dump of each database under the pair's dump
// directory on the server it runs on, through the databases module's own
// dump steps, and lists those it dumped.
func (m *Module) dumpDatabases(ctx context.Context, client agent.Client, pair store.ID, databases []*store.Resource) ([]store.ID, error) {
	if len(databases) == 0 {
		return nil, nil
	}
	svc := m.services()
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return nil, err
	}
	var out []store.ID
	for _, db := range databases {
		b, ok := data.Backup(db.Kind)
		if !ok || b.Dump == nil {
			continue
		}
		dir := dumpDir(pair, db.ID)
		if _, err := agent.EnsureDir.Call(ctx, client, agent.EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}, agent.CallOptions{Owner: pair}); err != nil {
			return nil, err
		}
		steps, err := b.Dump(ctx, db, dir)
		if err != nil {
			return nil, err
		}
		if _, err := agent.Execute(ctx, client, steps, agent.CallOptions{Owner: pair}, nil); err != nil {
			return nil, err
		}
		out = append(out, db.ID)
	}
	return out, nil
}

// pruneDumps deletes the dumps a pair made before of databases it doesn't
// dump any more, as once their server's replica follows it, so copies
// don't carry them along.
func (m *Module) pruneDumps(ctx context.Context, client agent.Client, pair store.ID, databases []*store.Resource) error {
	dir := path.Join(DataDir, "dumps", string(pair))
	list, err := agent.ListDir.Call(ctx, client, agent.PathInput{Path: dir}, agent.CallOptions{Owner: pair})
	if errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range list.Entries {
		name := path.Base(e.Path)
		if slices.ContainsFunc(databases, func(db *store.Resource) bool { return string(db.ID) == name }) {
			continue
		}
		if _, err := agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: path.Join(dir, name), Recursive: true}, agent.CallOptions{Owner: pair}); err != nil {
			return err
		}
	}
	return nil
}

// restoreDatabases loads each database's dump from dir(database) on the
// server it runs on now.
func (m *Module) restoreDatabases(ctx context.Context, client agent.Client, owner store.ID, ids []store.ID, dir func(store.ID) string) error {
	svc := m.services()
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return err
	}
	for _, id := range ids {
		db, err := svc.Store.Get(ctx, id)
		if err != nil {
			continue
		}
		b, ok := data.Backup(db.Kind)
		if !ok || b.Restore == nil {
			continue
		}
		steps, err := b.Restore(ctx, db, dir(id))
		if err != nil {
			return err
		}
		if _, err := agent.Execute(ctx, client, steps, agent.CallOptions{Owner: owner}, nil); err != nil {
			return ErrStandbyDatabase.New("database", string(id), "reason", err.Error())
		}
	}
	return nil
}

// inCopy is where a path of the primary is in the last copy on the
// standby, or "" when no copied subvolume holds it.
func inCopy(subvolumes []CopiedSubvolume, p string) string {
	best := -1
	for i, s := range subvolumes {
		if (p == s.Source || strings.HasPrefix(p, strings.TrimSuffix(s.Source, "/")+"/")) && (best < 0 || len(s.Source) > len(subvolumes[best].Source)) {
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	s := subvolumes[best]
	return path.Join(s.Copy, strings.TrimPrefix(p, s.Source))
}

// copiesOf is what puts a path of the primary in place from the last copy on
// the standby: the copy of the subvolume that held it, and then those of the
// subvolumes that were below it, which the first has as empty directories.
func copiesOf(subvolumes []CopiedSubvolume, p string) []PlaceCopyInput {
	from := inCopy(subvolumes, p)
	if from == "" {
		return nil
	}
	out := []PlaceCopyInput{{From: from, To: p}}
	for _, s := range subvolumes {
		if strings.HasPrefix(s.Source, p+"/") {
			out = append(out, PlaceCopyInput{From: s.Copy, To: s.Source})
		}
	}
	slices.SortFunc(out, func(a, b PlaceCopyInput) int { return strings.Compare(a.To, b.To) })
	return out
}

// failover runs a pair's primary's accounts and database servers on the
// standby from the last copy and sends their traffic there.
func (m *Module) failover(ctx context.Context, id store.ID, rep jobs.Reporter) error {
	return m.failoverWith(ctx, id, FailoverInput{}, rep)
}

// failoverWith is failover, making one last copy first when asked. A copy
// that fails leaves the pair standing by.
func (m *Module) failoverWith(ctx context.Context, id store.ID, in FailoverInput, rep jobs.Reporter) (err error) {
	svc := m.services()
	if svc == nil {
		return ErrHubUnavailable.New("reason", "the cluster module hasn't started")
	}
	release, err := m.busy(id)
	if err != nil {
		return err
	}
	defer release()
	pair, err := Standby.Get(ctx, svc.Store, id)
	if err != nil {
		return err
	}
	if !canFailOver(pair.Status) {
		return ErrStandbyState.New("state", pair.Status.State)
	}
	if in.CopyFirst {
		// A failover tried again may run accounts on the standby already,
		// which a copy of the primary no longer holds.
		if pair.Status.State != StateStandingBy {
			return ErrStandbyCopyFirst.New("name", pair.Spec.Name)
		}
		if rep != nil {
			rep.Progress(0, 5, "Making one last copy of the primary")
		}
		if err := m.copyOnce(ctx, pair, nil); err != nil {
			return err
		}
		if pair, err = Standby.Get(ctx, svc.Store, id); err != nil {
			return err
		}
	} else if pair.Status.State == StateStandingBy {
		// Running a server from a replica that took over in a failover that
		// stopped would lose what the server took since; while the primary
		// answers, a copy first brings that along.
		if names := m.divergedReplicas(ctx, pair); len(names) > 0 {
			return ErrStandbyDiverged.New("servers", strings.Join(names, ", "), "name", pair.Spec.Name)
		}
	}
	// split is whether some of the primary's accounts may run on the
	// standby already. A failover that stops once it recorded what moves
	// stays failing over, and the one that tries it again takes that along;
	// one that stops before leaves the pair standing by, as it was.
	split := pair.Status.State == StateFailingOver
	_ = m.writeStandby(ctx, id, func(st *StandbyStatus) { st.State, st.Error = StateFailingOver, "" })
	defer func() {
		if err != nil {
			msg := err.Error()
			_ = m.writeStandby(context.WithoutCancel(ctx), id, func(st *StandbyStatus) {
				if !split {
					st.State = StateStandingBy
				}
				st.Error = msg
			})
			m.publishStandby(context.WithoutCancel(ctx), pair, EventStandbyFailed, "Failing over to the standby "+pair.Spec.Name+" failed: "+msg)
		}
	}()
	progress := func(done, total int64, msg string) {
		if rep != nil {
			rep.Progress(done, total, msg)
		}
	}
	standby, err := m.agentOf(ctx, pair.Spec.Standby)
	if err != nil {
		return err
	}
	resources, _, err := m.primaryResources(ctx, pair.Spec.Primary)
	if err != nil {
		return err
	}
	// A failover tried again takes along what the one that failed already
	// ran on the standby.
	for _, rid := range pair.Status.Resources {
		if slices.ContainsFunc(resources, func(r *store.Resource) bool { return r.ID == rid }) {
			continue
		}
		if r, err := svc.Store.Get(ctx, rid); err == nil && !r.Deleted() && r.Server == pair.Spec.Standby {
			resources = append(resources, r)
		}
	}
	paths, err := m.dataPaths(ctx, resources)
	if err != nil {
		return err
	}
	ids := make([]store.ID, len(resources))
	for i, r := range resources {
		ids[i] = r.ID
	}
	// Each database server that keeps a replica on the standby runs on from
	// it there, so the replica takes over before the server runs there. A
	// primary that still answers stops taking writes first, so nothing
	// written to it is lost, and takes them again should the failover stop
	// before it runs anything on the standby. The last copy's dumps of a
	// server whose replica holds more aren't loaded.
	restore := pair.Status.Databases
	var promoted []store.ID
	if reps, ok := m.databaseReplicas(); ok && len(pair.Status.Replicas) > 0 {
		progress(0, 5, "Promoting the database servers' replicas on the standby")
		var held map[store.ID]bool
		promoted, held, err = m.promoteReplicas(ctx, reps, pair.Status.Replicas, pair.Spec.Primary, pair.Status.LastCopy)
		defer func() {
			if err != nil && !split {
				m.unlockServers(context.WithoutCancel(ctx), reps, id, promoted)
			}
		}()
		if err != nil {
			return err
		}
		restore = slices.DeleteFunc(slices.Clone(restore), func(db store.ID) bool {
			r, err := svc.Store.Get(ctx, db)
			return err == nil && held[serverOf(r)]
		})
	}
	// What moves is recorded first, so a failover that stops half way can
	// be tried again and take it all, with the dumps it loads.
	if err := m.writeStandby(ctx, id, func(st *StandbyStatus) {
		st.Resources, st.Databases = ids, restore
		st.Replicas = markPromoted(st.Replicas, promoted, time.Now().UTC())
	}); err != nil {
		return err
	}
	split = true
	progress(1, 5, "Running the accounts and databases on the standby")
	moved := &servers{m: m}
	for _, rid := range ids {
		if err := moved.Moved(ctx, rid, pair.Spec.Standby); err != nil {
			return err
		}
		svc.Modules.Enqueue(rid, "its server failed over to a standby")
	}
	m.reconnect(ctx, resources)
	if err := m.waitPlaced(ctx, ids, 10*time.Minute); err != nil {
		return err
	}
	progress(2, 5, "Putting the last copy's files in place")
	for _, p := range paths {
		for _, c := range copiesOf(pair.Status.Subvolumes, p) {
			if st, err := agent.StatPath.Call(ctx, standby, agent.PathInput{Path: c.From}, agent.CallOptions{Owner: id}); err != nil || !st.Exists {
				continue
			}
			if _, err := PlaceCopy.Call(ctx, standby, c, agent.CallOptions{Owner: id}); err != nil {
				return err
			}
		}
	}
	progress(3, 5, "Loading the databases' dumps")
	if err := m.restoreDatabases(ctx, standby, id, restore, func(db store.ID) string {
		return inCopy(pair.Status.Subvolumes, dumpDir(id, db))
	}); err != nil {
		return err
	}
	m.reapplyHosting(resources)
	progress(4, 5, "Sending the traffic to the standby")
	provider, err := m.sendTraffic(ctx, pair, resources, pair.Spec.Primary, pair.Spec.Standby, pair.Spec.Failover.Provider)
	if err != nil {
		return err
	}
	// A primary that still answers, as in a failover you plan, stops
	// serving the accounts' websites to whoever still reaches it, since
	// what they changed there would be lost when the pair fails back, and
	// what it runs for them is frozen; one that doesn't answer has them
	// taken off its edge, and frozen, once it does.
	primaryUp := pair.Spec.Primary == ""
	if !primaryUp {
		primaryUp, _ = m.online(pair.Spec.Primary)
	}
	if primaryUp {
		m.dropRoutes(ctx, pair.Spec.Primary, ids)
		m.freezeFailedOver(ctx, id, pair.Spec.Primary, ids, pair.Status.Unfrozen)
	}
	now := time.Now().UTC()
	if err := m.writeStandby(ctx, id, func(st *StandbyStatus) {
		st.State, st.FailedOver, st.Provider, st.Down, st.Reached, st.Unchecked = StateFailedOver, &now, provider, nil, nil, ""
	}); err != nil {
		return err
	}
	m.publishStandby(ctx, pair, EventStandbyFailedOver, "The standby "+pair.Spec.Name+" took over from its primary.")
	progress(5, 5, "Done")
	return nil
}

// failback copies what the accounts and databases are now on the standby
// back to the primary, runs them there again and sends their traffic back.
func (m *Module) failback(ctx context.Context, id store.ID, rep jobs.Reporter) (err error) {
	svc := m.services()
	if svc == nil {
		return ErrHubUnavailable.New("reason", "the cluster module hasn't started")
	}
	release, err := m.busy(id)
	if err != nil {
		return err
	}
	defer release()
	pair, err := Standby.Get(ctx, svc.Store, id)
	if err != nil {
		return err
	}
	if !canFailBack(pair.Status) {
		return ErrStandbyState.New("state", pair.Status.State)
	}
	// split is whether some of what goes back may run on the primary
	// already. A failback that stops once it moved anything stays failing
	// back, and the one that tries it again takes that along too; one that
	// stops before leaves the pair failed over.
	split := pair.Status.State == StateFailingBack
	_ = m.writeStandby(ctx, id, func(st *StandbyStatus) { st.State, st.Error = StateFailingBack, "" })
	defer func() {
		if err != nil {
			msg := err.Error()
			_ = m.writeStandby(context.WithoutCancel(ctx), id, func(st *StandbyStatus) {
				if !split {
					st.State = StateFailedOver
				}
				st.Error = msg
			})
			m.publishStandby(context.WithoutCancel(ctx), pair, EventStandbyFailed, "Failing back from the standby "+pair.Spec.Name+" failed: "+msg)
		}
	}()
	progress := func(done, total int64, msg string) {
		if rep != nil {
			rep.Progress(done, total, msg)
		}
	}
	primary, err := m.agentOf(ctx, pair.Spec.Primary)
	if err != nil {
		return err
	}
	standby, err := m.agentOf(ctx, pair.Spec.Standby)
	if err != nil {
		return err
	}
	resources, databases, err := m.failedOver(ctx, pair)
	if err != nil {
		return err
	}
	paths, err := m.dataPaths(ctx, resources)
	if err != nil {
		return err
	}
	ids := make([]store.ID, len(resources))
	for i, r := range resources {
		ids[i] = r.ID
	}
	// The database servers that failed over keep replicas on the primary,
	// seeded there from the standby in place of what the primary had, which
	// take over from them before they run there again, so nothing written
	// on the standby is lost. What ran on the primary under their names
	// stops for the replicas, and what runs in a frozen slice doesn't stop,
	// so what the primary ran for the accounts thaws first.
	reps, withReplicas := m.databaseReplicas()
	var replicas []capabilities.DatabaseReplica
	if servers := databaseServers(resources, pair.Spec.Standby); withReplicas && len(servers) > 0 {
		if err := m.thawOldCopies(ctx, primary, id, ids); err != nil {
			return err
		}
		progress(0, 6, "Seeding the database servers' replicas on the primary")
		kept, err := m.keepReplicas(ctx, reps, pair, servers, pair.Spec.Primary)
		if err != nil {
			return err
		}
		replicas = m.seedReplicas(ctx, reps, id, kept, pair.Spec.Primary)
		if err := m.writeStandby(ctx, id, func(st *StandbyStatus) { st.Replicas = replicas }); err != nil {
			return err
		}
	}
	held := following(replicas)
	progress(1, 6, "Dumping the databases on the standby")
	back := path.Join(DataDir, "failback", string(id))
	databases = toDump(databases, held)
	if err := m.pruneDumps(ctx, standby, id, databases); err != nil {
		return err
	}
	dumped, err := m.dumpDatabases(ctx, standby, id, databases)
	if err != nil {
		return err
	}
	if len(dumped) > 0 {
		paths = append(paths, path.Join(DataDir, "dumps", string(id)))
	}
	progress(2, 6, "Copying the accounts' files back to the primary")
	if _, err := copyPaths(ctx, standby, primary, paths, back, id); err != nil {
		return err
	}
	progress(3, 6, "Running the accounts and databases on the primary again")
	// What the primary ran for the accounts stayed frozen while the
	// standby served them, and what runs in a frozen slice doesn't start.
	if err := m.thawOldCopies(ctx, primary, id, ids); err != nil {
		return err
	}
	// The replicas take over last, as the standby's servers stop taking
	// writes until they run on the primary; should the failback stop before
	// then, they take writes again.
	var promoted []store.ID
	defer func() {
		if err != nil && !split && len(promoted) > 0 {
			m.unlockServers(context.WithoutCancel(ctx), reps, id, promoted)
		}
	}()
	for _, r := range replicas {
		if !held[r.Server] {
			continue
		}
		got, err := reps.PromoteReplica(ctx, svc.Store, r.Server)
		if err != nil {
			return err
		}
		promoted = append(promoted, r.Server)
		if got.State != capabilities.ReplicaFollowing {
			// It stopped following since it was seeded, so it lacks what the
			// server wrote after; the next failback seeds it anew.
			return ErrStandbyReplicaBroke.New("server", cmp.Or(got.Name, r.Name, string(r.Server)), "name", pair.Spec.Name)
		}
	}
	// What goes back is recorded first, so a failback that stops half way
	// can be tried again and take it all.
	if err := m.writeStandby(ctx, id, func(st *StandbyStatus) {
		st.Resources = ids
		st.Replicas = markPromoted(st.Replicas, promoted, time.Now().UTC())
	}); err != nil {
		return err
	}
	split = true
	moved := &servers{m: m}
	for _, rid := range ids {
		if err := moved.Moved(ctx, rid, pair.Spec.Primary); err != nil {
			return err
		}
		svc.Modules.Enqueue(rid, "it failed back to its server")
	}
	m.reconnect(ctx, resources)
	if err := m.waitPlaced(ctx, ids, 10*time.Minute); err != nil {
		return err
	}
	progress(4, 6, "Putting the files and databases in place")
	// What the primary still has from before the failover makes way for
	// what the accounts have now, so files deleted meanwhile don't come
	// back.
	if err := clearPaths(ctx, primary, paths, back, id); err != nil {
		return err
	}
	if err := placePaths(ctx, standby, primary, paths, back, id); err != nil {
		return err
	}
	if err := m.restoreDatabases(ctx, primary, id, dumped, func(db store.ID) string { return dumpDir(id, db) }); err != nil {
		return err
	}
	m.reapplyHosting(resources)
	progress(5, 6, "Sending the traffic back")
	if _, err := m.sendTraffic(ctx, pair, resources, pair.Spec.Standby, pair.Spec.Primary, pair.Status.Provider); err != nil {
		return err
	}
	// The standby keeps copies again, not a running second set, and its
	// edge no longer serves them.
	for _, rid := range ids {
		if err := svc.Modules.Unplace(ctx, rid, pair.Spec.Standby); err != nil && !errors.Is(err, store.ErrNotFound) && svc.Log != nil {
			svc.Log.Warn("removing a failed-back resource from the standby", "resource", rid, "error", err)
		}
	}
	m.dropRoutes(ctx, pair.Spec.Standby, ids)
	_, _ = agent.RemovePath.Call(ctx, primary, agent.RemovePathInput{Path: back, Recursive: true}, agent.CallOptions{Owner: id})
	now := time.Now().UTC()
	if err := m.writeStandby(ctx, id, func(st *StandbyStatus) {
		st.State, st.FailedOver, st.Resources, st.Provider, st.NextCopy, st.Unfrozen, st.Replicas = StateStandingBy, nil, nil, "", &now, "", nil
		// The primary's snapshots no longer match what it has; the next
		// copy sends everything again.
		st.Subvolumes = nil
	}); err != nil {
		return err
	}
	m.publishStandby(ctx, pair, EventStandbyFailedBack, "The accounts of "+pair.Spec.Name+" run on their primary again.")
	progress(6, 6, "Done")
	return nil
}

// failedOver is what a failed-over pair runs on its standby, which failing
// back takes to the primary: what the failover ran there, and what its
// accounts and database servers gained there since, such as a site or a
// database added meanwhile. What moved on to another server since stays
// where it runs. After a failback that stopped half way, it is what that
// one took, which may run on the primary already, and what the standby
// still runs for them.
func (m *Module) failedOver(ctx context.Context, pair *store.Object[StandbySpec, StandbyStatus]) (resources, databases []*store.Resource, err error) {
	svc := m.services()
	standby := pair.Spec.Standby
	split := pair.Status.State == StateFailingBack
	on := func(r *store.Resource) bool {
		return r.Server == standby || split && r.Server == pair.Spec.Primary
	}
	seen := map[store.ID]bool{}
	add := func(r *store.Resource) {
		if seen[r.ID] || r.Deleted() || !on(r) {
			return
		}
		seen[r.ID] = true
		resources = append(resources, r)
		if r.Kind == "databases.database" {
			databases = append(databases, r)
		}
	}
	hosts := map[store.ID]bool{}
	for _, rid := range pair.Status.Resources {
		r, err := svc.Store.Get(ctx, rid)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if r.Deleted() || !on(r) {
			continue
		}
		add(r)
		switch r.Kind {
		case "core.account":
			list, err := m.movable(ctx, r.ID, standby)
			if err != nil {
				return nil, nil, err
			}
			for _, x := range list {
				add(x)
			}
		case databaseServerKind:
			hosts[r.ID] = true
		}
	}
	// The databases and users of the database servers that failed over
	// are where those run.
	for _, kind := range []string{"databases.database", "databases.user"} {
		if len(hosts) == 0 {
			break
		}
		if _, ok := svc.Kinds.Get(kind); !ok {
			continue
		}
		cursor := ""
		for {
			page, err := svc.Store.List(ctx, store.Query{Kind: kind, Server: &standby, Cursor: cursor, Limit: store.MaxLimit})
			if err != nil {
				return nil, nil, err
			}
			for _, r := range page.Items {
				var spec struct {
					Server store.ID `json:"server"`
				}
				if json.Unmarshal(r.Spec, &spec) == nil && hosts[spec.Server] {
					add(r)
				}
			}
			if page.Next == "" {
				break
			}
			cursor = page.Next
		}
	}
	return resources, databases, nil
}

// clearPaths empties each path that has an archive under dir to take its
// place, keeping the directory itself with its owner and mode.
func clearPaths(ctx context.Context, c agent.Client, paths []string, dir string, owner store.ID) error {
	for i, p := range paths {
		if st, err := agent.StatPath.Call(ctx, c, agent.PathInput{Path: path.Join(dir, archiveName(i))}, agent.CallOptions{Owner: owner}); err != nil || !st.Exists {
			continue
		}
		list, err := agent.ListDir.Call(ctx, c, agent.PathInput{Path: p}, agent.CallOptions{Owner: owner})
		if agent.ErrNotFound.Is(err) {
			continue
		}
		if err != nil {
			return err
		}
		for _, e := range list.Entries {
			in := agent.RemovePathInput{Path: path.Join(p, path.Base(e.Path)), Recursive: true}
			if _, err := agent.RemovePath.Call(ctx, c, in, agent.CallOptions{Owner: owner}); err != nil {
				return err
			}
		}
	}
	return nil
}

// sendTraffic points what moved from one server to the other: the
// accounts' DNS records, or the pair's failover address, which moves to
// the server with the provider entry that routes it there. It returns the
// address's provider entry before the move.
func (m *Module) sendTraffic(ctx context.Context, pair *store.Object[StandbySpec, StandbyStatus], resources []*store.Resource, from, to, provider store.ID) (store.ID, error) {
	svc := m.services()
	if pair.Spec.Failover.Method != FailoverFloatingIP {
		moves, ok := m.dnsMoves()
		if !ok {
			return "", nil
		}
		fromAddrs, toAddrs := m.serverAddrs(ctx, from), m.serverAddrs(ctx, to)
		var changes []changeset.Change
		var accounts []store.ID
		for _, r := range resources {
			if r.Kind != "core.account" {
				continue
			}
			c, err := moves.Repoint(ctx, svc.Store, r.ID, fromAddrs, toAddrs)
			if err != nil {
				return "", err
			}
			changes = append(changes, c...)
			accounts = append(accounts, r.ID)
		}
		if len(changes) > 0 {
			if _, err := svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("cluster"), Title: "Point the accounts' DNS records at " + serverLabel(ctx, svc.Store, to), Changes: changes}); err != nil {
				return "", err
			}
		}
		// Pointing the records elsewhere gave them back their own TTLs;
		// short again, they move back as soon when the pair fails back,
		// or over again.
		m.shortenTTLs(ctx, pair, accounts, time.Now().UTC())
		return "", nil
	}
	fo, err := m.addressFailover()
	if err != nil {
		return "", err
	}
	address := pair.Spec.Failover.Address
	before, ok, err := fo.FailoverProvider(ctx, svc.Store, address)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrStandbyAddress.New("address", string(address))
	}
	if provider != "" && provider != before {
		changes, err := fo.Route(ctx, svc.Store, address, provider)
		if err != nil {
			return "", err
		}
		if len(changes) > 0 {
			if _, err := svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("cluster"), Title: "Route the failover address through " + serverLabel(ctx, svc.Store, to), Changes: changes}); err != nil {
				return "", err
			}
		}
	}
	if err := (&servers{m: m}).Moved(ctx, address, to); err != nil {
		return "", err
	}
	svc.Modules.Enqueue(address, "its server failed over")
	takeOver, err := fo.TakeOver(ctx, svc.Store, address)
	if err != nil {
		return "", err
	}
	if len(takeOver) > 0 {
		if _, err := svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("cluster"), Title: "Move the failover address to " + serverLabel(ctx, svc.Store, to), Changes: takeOver}); err != nil {
			return "", err
		}
	}
	return before, nil
}

// addressFailover is how failover addresses move: through network.addresses,
// which the network module, always on, provides.
func (m *Module) addressFailover() (capabilities.AddressFailover, error) {
	svc := m.services()
	addrs, err := capabilities.Addresses.Get(svc.Capabilities)
	if err != nil {
		return nil, fmt.Errorf("moving a failover address: %w", err)
	}
	fo, ok := addrs.(capabilities.AddressFailover)
	if !ok {
		return nil, fmt.Errorf("moving a failover address: %s doesn't move failover addresses", capabilities.Addresses.Info().Name)
	}
	return fo, nil
}

// serverLabel names a server for titles: its name, or the panel's.
func serverLabel(ctx context.Context, rd store.Reader, id store.ID) string {
	if id == "" {
		return "the panel's server"
	}
	if s, err := Server.Get(ctx, rd, id); err == nil {
		return s.Spec.Name
	}
	return string(id)
}

// dropStandby deletes a removed pair's copies on the standby and the
// snapshots and dumps it kept on the primary, and has the database servers
// keep no replicas there. A server that doesn't answer keeps them.
func (m *Module) dropStandby(ctx context.Context, obj *store.Object[StandbySpec, StandbyStatus], st StandbyStatus) {
	m.failedOverAlone.Delete(obj.ID)
	m.giveBackTTLs(ctx, obj, st)
	m.dropReplicas(ctx, obj)
	if to, err := m.agentOf(ctx, obj.Spec.Standby); err == nil {
		_ = pruneCopies(ctx, to, path.Join(DataDir, "standby", string(obj.ID)), 0, obj.ID)
	}
	if from, err := m.agentOf(ctx, obj.Spec.Primary); err == nil {
		var snaps []agent.Snapshot
		for _, s := range st.Subvolumes {
			snaps = append(snaps, agent.Snapshot{Source: s.Source, Path: s.Snapshot})
		}
		dropSnaps(ctx, from, snaps, obj.ID)
		_, _ = agent.RemovePath.Call(ctx, from, agent.RemovePathInput{Path: path.Join(DataDir, "dumps", string(obj.ID)), Recursive: true}, agent.CallOptions{Owner: obj.ID})
	}
}

// dropSnaps deletes snapshots and the directories of their labels once
// empty, and says how many. A snapshot that can't be deleted only costs
// space until dropCutOff finds it.
func dropSnaps(ctx context.Context, client agent.Client, snaps []agent.Snapshot, owner store.ID) int {
	n := 0
	var dirs []string
	for _, s := range snaps {
		if s.Path == "" {
			continue
		}
		if _, err := agent.DeleteSubvolume.Call(ctx, client, agent.SubvolumeInput{Path: s.Path}, agent.CallOptions{Owner: owner}); err != nil {
			continue
		}
		n++
		// The directories of the system's snapshots go with the last one in
		// them.
		if dir := path.Dir(s.Path); path.Dir(dir) != agent.SystemSnapshotDir && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	for _, dir := range dirs {
		_, _ = agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: dir}, agent.CallOptions{Owner: owner})
	}
	return n
}

// How the labels start of the snapshots that copies are sent from.
const (
	labelStandby = "cluster_standby_"
	labelMove    = "cluster_move_"
)

// longestCopy is how long the longest of the jobs that copy may run.
const longestCopy = 24 * time.Hour

// dropCutOff deletes the snapshots on a server that copies which were cut
// off left there, as when the server lost its power: those no standby and no
// move sends its next copy from, once no copy can be at them any more. It
// says how many.
func (m *Module) dropCutOff(ctx context.Context, server store.ID, now time.Time) (int, error) {
	client, err := m.agentOf(ctx, server)
	if err != nil {
		return 0, err
	}
	taken, err := agent.TakenSnapshots(ctx, client)
	if err != nil {
		return 0, err
	}
	var left []agent.Snapshot
	for _, s := range taken {
		copied := strings.HasPrefix(s.Label, labelStandby) || strings.HasPrefix(s.Label, labelMove)
		if copied && !s.Taken.IsZero() && now.Sub(s.Taken) > longestCopy+24*time.Hour {
			left = append(left, agent.Snapshot{Path: s.Path})
		}
	}
	if len(left) == 0 {
		return 0, nil
	}
	svc := m.services()
	kept := map[string]bool{}
	keep := func(subvolumes []CopiedSubvolume) {
		for _, c := range subvolumes {
			kept[c.Snapshot] = true
		}
	}
	for q := (store.Query{Limit: store.MaxLimit}); ; {
		pairs, next, err := Standby.List(ctx, svc.Store, q)
		if err != nil {
			return 0, err
		}
		for _, p := range pairs {
			keep(p.Status.Subvolumes)
		}
		if q.Cursor = next; next == "" {
			break
		}
	}
	for q := (store.Query{Limit: store.MaxLimit}); ; {
		moves, next, err := Move.List(ctx, svc.Store, q)
		if err != nil {
			return 0, err
		}
		for _, mv := range moves {
			keep(mv.Status.Subvolumes)
		}
		if q.Cursor = next; next == "" {
			break
		}
	}
	return dropSnaps(ctx, client, slices.DeleteFunc(left, func(s agent.Snapshot) bool { return kept[s.Path] }), ""), nil
}

// pruneCopies deletes the oldest copies in dir past keep, and with keep 0
// every copy and dir itself.
func pruneCopies(ctx context.Context, client agent.Client, dir string, keep int, owner store.ID) error {
	list, err := agent.ListDir.Call(ctx, client, agent.PathInput{Path: dir}, agent.CallOptions{Owner: owner})
	if errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var runs []string
	for _, e := range list.Entries {
		if e.IsDir() {
			runs = append(runs, e.Path)
		}
	}
	sort.Strings(runs)
	for len(runs) > keep {
		if err := dropCopy(ctx, client, runs[0], owner); err != nil {
			return err
		}
		runs = runs[1:]
	}
	if keep == 0 {
		_, err := agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: dir, Recursive: true}, agent.CallOptions{Owner: owner})
		return err
	}
	return nil
}

// dropCopy deletes one copy: the subvolumes it received, and its
// directory.
func dropCopy(ctx context.Context, client agent.Client, dir string, owner store.ID) error {
	subs, err := agent.ListDir.Call(ctx, client, agent.PathInput{Path: dir}, agent.CallOptions{Owner: owner})
	if errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, s := range subs.Entries {
		if s.IsDir() {
			if _, err := agent.DeleteSubvolume.Call(ctx, client, agent.SubvolumeInput{Path: s.Path}, agent.CallOptions{Owner: owner}); err != nil {
				return err
			}
		}
	}
	_, err = agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: dir, Recursive: true}, agent.CallOptions{Owner: owner})
	return err
}

// idPart is an ID without its prefix, for labels.
func idPart(id store.ID) string {
	s := string(id)
	if i := strings.IndexByte(s, '_'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// watchStandbys makes the copies that are due, reads how the replicas of
// the pairs that stand by stand, and fails a pair over on its own once its
// primary hasn't answered for as long as it says.
func (m *Module) watchStandbys(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Jobs == nil {
		return
	}
	pairs, _, err := Standby.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return
	}
	now := time.Now().UTC()
	for _, p := range pairs {
		if p.Deleted() {
			continue
		}
		if gone := goneServer(ctx, svc.Store, p.Spec); gone != "" {
			msg := "The server " + serverLabel(ctx, svc.Store, gone) + " was removed from the cluster, so the pair neither copies nor fails over any more. Remove the pair."
			if p.Status.Error != msg || p.Status.Down != nil || p.Status.Reached != nil || p.Status.Unchecked != "" {
				_ = m.writeStandby(ctx, p.ID, func(st *StandbyStatus) { st.Error, st.Down, st.Reached, st.Unchecked = msg, nil, nil, "" })
			}
			continue
		}
		m.keepTTLsShort(ctx, p, now)
		up := true
		if p.Spec.Primary != "" {
			up, _ = m.online(p.Spec.Primary)
		}
		switch {
		case p.Status.State == StateStandingBy && !up:
			if p.Status.Down == nil {
				_ = m.writeStandby(ctx, p.ID, func(st *StandbyStatus) { st.Down = &now })
				continue
			}
			if p.Spec.Failover.Automatic && copied(p.Status) && now.Sub(*p.Status.Down) >= p.Spec.Failover.after() {
				// Nothing runs on a standby the panel doesn't reach either,
				// as when the panel itself lost the network.
				if on, _ := m.online(p.Spec.Standby); !on && p.Spec.Standby != "" {
					continue
				}
				// A primary whose websites the standby still reaches serves
				// its visitors: only the panel lost it, and failing over
				// would leave both servers running the accounts.
				// One that can't tell holds the failover too: a brief hub
				// error, or a standby that can't run the check yet, must not
				// leave both servers running the accounts.
				reached, err := m.standbyReaches(ctx, p)
				if err != nil {
					if msg := err.Error(); p.Status.Unchecked != msg || p.Status.Reached != nil {
						_ = m.writeStandby(ctx, p.ID, func(st *StandbyStatus) { st.Unchecked, st.Reached = msg, nil })
					}
					continue
				}
				if reached {
					if p.Status.Reached == nil || p.Status.Unchecked != "" {
						_ = m.writeStandby(ctx, p.ID, func(st *StandbyStatus) {
							if st.Reached == nil {
								st.Reached = &now
							}
							st.Unchecked = ""
						})
					}
					continue
				}
				if p.Status.Reached != nil || p.Status.Unchecked != "" {
					_ = m.writeStandby(ctx, p.ID, func(st *StandbyStatus) { st.Reached, st.Unchecked = nil, "" })
				}
				// One that failed before it moved anything leaves the pair
				// standing by; it is tried again once as long has gone by
				// as the primary had to be down, not every minute.
				if last, ok := m.failedOverAlone.Load(p.ID); ok && now.Sub(last.(time.Time)) < p.Spec.Failover.after() {
					continue
				}
				m.failedOverAlone.Store(p.ID, now)
				_, _ = svc.Jobs.Enqueue(ctx, jobStandbyFailover, standbyArgs{Standby: p.ID},
					jobs.Options{Title: "Fail " + p.Spec.Name + " over to its standby", Actor: auth.System("cluster"), Resource: p.ID})
			}
		case p.Status.State == StateFailedOver && up:
			// What the primary ran for the accounts starts again with it.
			m.freezeFailedOver(ctx, p.ID, p.Spec.Primary, p.Status.Resources, p.Status.Unfrozen)
		case p.Status.State == StateStandingBy:
			m.failedOverAlone.Delete(p.ID)
			if p.Status.Down != nil || p.Status.Reached != nil || p.Status.Unchecked != "" {
				_ = m.writeStandby(ctx, p.ID, func(st *StandbyStatus) { st.Down, st.Reached, st.Unchecked = nil, nil, "" })
			}
			_, busy := m.moving.Load(p.ID)
			if !busy {
				m.readReplicas(ctx, p, now)
			}
			if !p.Spec.Paused && (p.Status.NextCopy == nil || !now.Before(*p.Status.NextCopy)) && !busy {
				_, _ = svc.Jobs.Enqueue(ctx, jobStandbyCopy, standbyArgs{Standby: p.ID},
					jobs.Options{Title: "Copy " + p.Spec.Name + " to its standby", Actor: auth.System("cluster"), Resource: p.ID})
			}
		}
	}
}

// standbyReaches reports whether a pair's standby reaches the websites of
// its primary at the addresses visitors reach it at: its public ones, or
// its address when it has none. An error means it can't tell.
func (m *Module) standbyReaches(ctx context.Context, p *store.Object[StandbySpec, StandbyStatus]) (bool, error) {
	svc := m.services()
	s, err := Server.Get(ctx, svc.Store, p.Spec.Primary)
	if err != nil {
		return false, err
	}
	var addrs []netip.Addr
	for _, v := range s.Spec.PublicAddresses {
		if a, err := netip.ParseAddr(v); err == nil {
			addrs = append(addrs, a)
		}
	}
	if a, err := netip.ParseAddr(s.Spec.Address); err == nil && len(addrs) == 0 {
		addrs = append(addrs, a)
	}
	if len(addrs) == 0 {
		return false, nil
	}
	if len(addrs) > maxReach {
		addrs = addrs[:maxReach]
	}
	c, err := m.agentOf(ctx, p.Spec.Standby)
	if err != nil {
		return false, err
	}
	res, err := Reach.Call(ctx, c, ReachInput{Addresses: addrs}, agent.CallOptions{Owner: p.ID})
	if err != nil {
		return false, err
	}
	return res.Reached != "", nil
}

// goneServer returns the server of a pair that was removed from the
// cluster, or "" while both are there. A primary that is gone doesn't
// count as down: failing over to the standby would bring nothing back.
func goneServer(ctx context.Context, rd store.Reader, spec StandbySpec) store.ID {
	for _, id := range []store.ID{spec.Primary, spec.Standby} {
		if id == "" {
			continue
		}
		s, err := Server.Get(ctx, rd, id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && s.Deleted()) {
			return id
		}
	}
	return ""
}

// publishStandby records one of the module's events about a pair.
func (m *Module) publishStandby(ctx context.Context, p *store.Object[StandbySpec, StandbyStatus], t, message string) {
	m.publishAbout(ctx, t, p.ID, Standby.Name(), p.Scope, message, StandbyData{Pair: p.ID, Name: p.Spec.Name, Primary: p.Spec.Primary, Standby: p.Spec.Standby})
}
