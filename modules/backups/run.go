package backups

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// runArgs are what a backup job runs.
type runArgs struct {
	Policy    store.ID `json:"policy"`
	Frequency string   `json:"frequency"`
	Manual    bool     `json:"manual,omitempty"`
	Run       store.ID `json:"run"`
	// Scopes keeps the backup to some of what the policy takes, as when
	// an account's people back their account up now.
	Scopes []store.Scope `json:"scopes,omitempty"`
}

// Hook points of backups, beside those of the module's kinds.
const (
	pointRunBefore hooks.Point = "backups.run.before"
	pointRunAfter  hooks.Point = "backups.run.after"
)

// RunHookData is what hooks at backups.run.before and .after are given.
type RunHookData struct {
	Run       store.ID      `json:"run" doc:"The backup's ID"`
	Policy    store.ID      `json:"policy" doc:"The policy it runs for"`
	Name      string        `json:"name" doc:"The policy's name"`
	Frequency string        `json:"frequency" doc:"Which of the policy's frequencies it runs at"`
	Manual    bool          `json:"manual,omitempty" doc:"Whether someone started it"`
	Scopes    []store.Scope `json:"scopes" doc:"What it backs up: the server and the accounts"`
	// Destinations are where it goes; Record, after it ran, how it went.
	Destinations []store.ID `json:"destinations" doc:"Where it goes"`
	Record       *RunRecord `json:"record,omitempty" doc:"How it went, once it ran"`
}

// enqueueRun starts a backup of a policy at one of its frequencies.
func (m *Module) enqueueRun(ctx context.Context, svc *modules.Services, pol *store.Object[PolicySpec, PolicyStatus], frequency string, manual bool, actor *auth.Actor) (*jobs.Job, error) {
	return m.enqueueRunOf(ctx, svc, pol, frequency, manual, actor, nil)
}

// enqueueRunOf starts a backup of a policy at one of its frequencies,
// kept to some scopes of what it takes when they are given.
func (m *Module) enqueueRunOf(ctx context.Context, svc *modules.Services, pol *store.Object[PolicySpec, PolicyStatus], frequency string, manual bool, actor *auth.Actor, scopes []store.Scope) (*jobs.Job, error) {
	if svc == nil || svc.Jobs == nil {
		return nil, i18n.ErrUnavailable.New("what", "The job queue")
	}
	if j, ok := running(ctx, svc.Jobs, jobRun, pol.ID); ok {
		if manual {
			return j, nil
		}
		return nil, ErrRunning.New("what", "backup")
	}
	if actor == nil {
		actor = auth.System("backups")
	}
	args := runArgs{Policy: pol.ID, Frequency: frequency, Manual: manual, Run: store.NewID(prefixRun), Scopes: scopes}
	opts := jobs.Options{Title: "Back up " + pol.Spec.Name, Actor: actor, Resource: pol.ID}
	if len(scopes) == 1 {
		opts.Scope = scopes[0]
	}
	return svc.Jobs.Enqueue(ctx, jobRun, args, opts)
}

// runBackup backs up what a policy takes at one of its frequencies, to
// each of its destinations, and forgets what its retention no longer
// keeps there. When the panel stops under it, its next start goes on with what
// isn't backed up yet.
func (m *Module) runBackup(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args runArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("the backups module isn't started")
	}
	pol, err := Policy.Get(ctx, svc.Store, args.Policy)
	if err != nil {
		return nil, err
	}
	release, pol, err := m.acquirePolicy(ctx, svc, pol, r)
	if err != nil {
		return nil, err
	}
	defer release()
	// A job that is tried again is another one, which backs up everything.
	rec, err := m.records().Run(ctx, args.Run)
	again := err == nil && rec.Job == job.ID
	switch {
	case err != nil && !store.ErrNotFound.Is(err):
		return nil, err
	case again && rec.Outcome != OutcomeRunning:
		// All that is missing is how the job ended.
		m.policyFinished(ctx, pol.ID, rec)
		return RunOutcome{Run: rec.ID, Outcome: rec.Outcome}, nil
	case !again:
		rec = RunRecord{ID: args.Run, Policy: pol.ID, Frequency: args.Frequency, Manual: args.Manual, Job: job.ID, Started: m.clock(), Outcome: OutcomeRunning}
		if err := m.records().PutRun(ctx, rec); err != nil {
			return nil, err
		}
	}
	m.policyRunning(ctx, pol.ID, job.ID, rec)
	out, err := m.backup(ctx, svc, pol, args, &rec, again, job, r)
	if (err != nil || rec.Outcome != OutcomeSucceeded) && m.stopping(ctx) {
		rec.Outcome, rec.Message = OutcomeRunning, ""
		_ = m.records().PutRun(context.WithoutCancel(ctx), rec)
		return nil, jobs.Stopped(ctx)
	}
	if stopped := jobs.Stopped(ctx); err != nil && stopped != nil {
		err = stopped
	}
	rec.Finished = m.clock()
	if err != nil {
		rec.Outcome = OutcomeFailed
		if rec.Message == "" {
			rec.Message = i18n.From(err).Message
		}
	}
	if perr := m.records().PutRun(context.WithoutCancel(ctx), rec); perr != nil && svc.Log != nil {
		svc.Log.Error("recording a backup", "run", rec.ID, "error", perr)
	}
	m.policyFinished(ctx, pol.ID, rec)
	m.publishRun(context.WithoutCancel(ctx), svc, pol, rec, job.Actor)
	data := RunHookData{Run: rec.ID, Policy: pol.ID, Name: pol.Spec.Name, Frequency: rec.Frequency, Manual: rec.Manual, Scopes: rec.Scopes, Destinations: pol.Spec.Destinations, Record: &rec}
	if svc.Hooks != nil {
		svc.Hooks.Notify(context.WithoutCancel(ctx), pointRunAfter, job.Actor, data)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// acquirePolicy waits until a policy can be backed up, and returns the policy
// as it is then, since that may take days. release lets other work go on.
func (m *Module) acquirePolicy(ctx context.Context, svc *modules.Services, pol *store.Object[PolicySpec, PolicyStatus], r jobs.Reporter) (release func(), now *store.Object[PolicySpec, PolicyStatus], err error) {
	for {
		uses := []use{alone("policy", pol.ID)}
		for _, id := range pol.Spec.Destinations {
			uses = append(uses, shared("destination", id))
		}
		release, err := m.acquire(ctx, r, uses...)
		if err != nil {
			return nil, nil, err
		}
		now, err := Policy.Get(ctx, svc.Store, pol.ID)
		if err != nil {
			release()
			return nil, nil, err
		}
		if slices.Equal(now.Spec.Destinations, pol.Spec.Destinations) {
			return release, now, nil
		}
		release()
		pol = now
	}
}

// backupEnded records a backup that didn't get to go on after the panel stopped
// under it, or one canceled before it ran, so its policy doesn't look busy.
func (m *Module) backupEnded(ctx context.Context, job *jobs.Job) {
	if job.State == jobs.StateSucceeded || job.State == jobs.StateFailed && job.StartedAt != nil && job.Error != nil && job.Error.Code != jobs.ErrInterrupted.Code {
		return
	}
	var args runArgs
	if json.Unmarshal(job.Args, &args) != nil || args.Run == "" {
		return
	}
	svc := m.services()
	if svc == nil {
		return
	}
	rec, err := m.records().Run(ctx, args.Run)
	if err != nil || rec.Outcome != OutcomeRunning {
		if store.ErrNotFound.Is(err) {
			rec = RunRecord{ID: args.Run, Policy: args.Policy, Frequency: args.Frequency, Manual: args.Manual, Job: job.ID, Started: m.clock()}
		} else {
			return
		}
	}
	marker, err := m.restoredFrom(ctx, svc)
	if err == nil && marker != nil && rec.Outcome == OutcomeRunning && rec.Policy == marker.Policy && rec.Started.Before(marker.Time) {
		var dest *store.Object[DestinationSpec, DestinationStatus]
		if id, err := destinationOf(ctx, svc, marker); err == nil && id != "" {
			dest, _ = Destination.Get(ctx, svc.Store, id)
		}
		rec.tookServer(marker, dest)
	} else {
		rec.Outcome, rec.Finished = OutcomeFailed, m.clock()
		if job.Error != nil {
			rec.Message = job.Error.Message
		} else {
			rec.Message = "The backup was canceled."
		}
	}
	_ = m.records().PutRun(ctx, rec)
	m.policyFinished(ctx, args.Policy, rec)
}

// tookServer ends the record of the run that a server was restored from, which
// was still running when the panel's state was saved: the server's own backup
// comes last. That one is at dest, unless this panel doesn't know where it is.
func (rec *RunRecord) tookServer(marker *ServerRestoreMarker, dest *store.Object[DestinationSpec, DestinationStatus]) {
	at := -1
	if dest != nil {
		at = slices.IndexFunc(rec.Destinations, func(d DestinationRun) bool { return d.Destination == dest.ID })
		if at < 0 {
			at = len(rec.Destinations)
			rec.Destinations = append(rec.Destinations, DestinationRun{Destination: dest.ID, Name: dest.Spec.Name, Outcome: OutcomeRunning})
		}
	}
	for i := range rec.Destinations {
		d := &rec.Destinations[i]
		if i != at {
			if d.Outcome != OutcomeFailed {
				d.Outcome, d.Message = OutcomePartial, "The server was restored from this backup, whose state doesn't say how it ended here."
			}
			continue
		}
		d.Snapshots++
		for _, l := range marker.Server.Lacks {
			d.Problems = appendProblem(d.Problems, "server: without "+l.What)
		}
		if d.Outcome = OutcomeSucceeded; len(d.Problems) > 0 {
			d.Outcome = OutcomePartial
		}
	}
	rec.Finished = marker.Time
	rec.conclude()
}

// RunOutcome is what a backup job answers with.
type RunOutcome struct {
	Run     store.ID `json:"run" doc:"The backup's ID"`
	Outcome string   `json:"outcome" doc:"How it went"`
}

// destinationAccess is a destination a run goes to, with how restic
// reaches it.
type destinationAccess struct {
	Object *store.Object[DestinationSpec, DestinationStatus]
	Repo   Repo
	Run    *DestinationRun
	// lost are the servers it stopped answering during the run.
	lost map[store.ID]bool
}

// saved is a part of a run that is backed up: whose data, which server it was
// read on and the destination it is at.
type saved struct {
	destination store.ID
	scope       store.Scope
	server      store.ID
}

// savedIn are the parts of a run that are backed up.
func (m *Module) savedIn(ctx context.Context, run store.ID) (map[saved]bool, error) {
	out := map[saved]bool{}
	f := PointFilter{Source: SourceBackup, Run: run, Limit: maxPage}
	for {
		points, next, err := m.records().Points(ctx, f)
		if err != nil {
			return nil, err
		}
		for _, p := range points {
			out[saved{p.Destination, p.Scope, p.Server}] = true
		}
		if f.Cursor = next; next == "" {
			return out, nil
		}
	}
}

// goOnWith has a run at a destination go on from how it was when the panel
// stopped.
func (d *DestinationRun) goOnWith(was []DestinationRun, done map[saved]bool) {
	for s := range done {
		if s.destination == d.Destination {
			d.Snapshots++
		}
	}
	for _, w := range was {
		if w.Destination == d.Destination {
			d.Added, d.Processed, d.Files, d.Problems = w.Added, w.Processed, w.Files, slices.Clone(w.Problems)
		}
	}
	d.tryAgain(forgetting)
}

// tryAgain forgets what went wrong with a part of a run, which is what its
// problems start with, before the panel stopped.
func (d *DestinationRun) tryAgain(part string) {
	d.Problems = slices.DeleteFunc(d.Problems, func(p string) bool { return strings.HasPrefix(p, part) })
}

// forgetting is how a problem starts that kept old backups from going.
const forgetting = "forgetting old backups: "

// backup does the work of a backup run. again is whether the panel stopped
// under it before, and what it had backed up by then stays as it is.
func (m *Module) backup(ctx context.Context, svc *modules.Services, pol *store.Object[PolicySpec, PolicyStatus], args runArgs, rec *RunRecord, again bool, job *jobs.Job, r jobs.Reporter) (RunOutcome, error) {
	out := RunOutcome{Run: rec.ID}
	was := rec.Destinations
	rec.Destinations, rec.Scopes, rec.Added, rec.Processed = nil, nil, 0, 0
	var done map[saved]bool
	if again {
		var err error
		if done, err = m.savedIn(ctx, rec.ID); err != nil {
			return out, err
		}
		r.Log(slog.LevelInfo, "Going on with the backup from where it was when the panel stopped", "saved", len(done))
	}
	if pol.Deleted() || (pol.Spec.Paused && !args.Manual && !again) {
		rec.Outcome, rec.Message = OutcomeFailed, "The policy is paused or being deleted."
		out.Outcome = rec.Outcome
		return out, nil
	}
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return out, err
	}
	work, keep, err := m.planRun(ctx, svc, pol, args.Frequency, data)
	if err != nil {
		return out, err
	}
	if len(args.Scopes) > 0 {
		work = slices.DeleteFunc(work, func(w scopeWork) bool { return !slices.Contains(args.Scopes, w.Scope) })
	}
	for _, w := range work {
		rec.Scopes = append(rec.Scopes, w.Scope)
	}
	if len(work) == 0 {
		rec.Outcome, rec.Message = OutcomeSucceeded, "There was nothing to back up at this frequency."
		out.Outcome = rec.Outcome
		return out, nil
	}
	if err := m.withRestic(ctx, svc, "", svc.Agent); err != nil {
		return out, err
	}
	acc := access{rd: svc.Store, sec: svc.Secrets, hooks: hooksRegistry(svc), caps: svc.Capabilities}
	// open are those of the destinations whose repository opens.
	var dests, open []*destinationAccess
	for _, id := range pol.Spec.Destinations {
		d, err := Destination.Get(ctx, svc.Store, id)
		if err != nil {
			continue
		}
		da := &destinationAccess{Object: d, Run: &DestinationRun{Destination: d.ID, Name: d.Spec.Name, Outcome: OutcomeRunning}, lost: map[store.ID]bool{}}
		da.Run.goOnWith(was, done)
		rec.Destinations = append(rec.Destinations, *da.Run)
		repo, _, err := acc.repo(ctx, d, false)
		if err == nil {
			err = m.opens(ctx, svc.Agent, d, repo, r)
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if err != nil {
			da.Run.Outcome, da.Run.Message = OutcomeFailed, m.said(err)
			if da.Run.Snapshots > 0 {
				da.Run.Outcome = OutcomePartial
			}
			r.Log(slog.LevelWarn, "Skipping a destination that can't be reached", "destination", d.Spec.Name, "error", da.Run.Message)
		} else {
			da.Repo = repo
			open = append(open, da)
		}
		dests = append(dests, da)
	}
	syncDests := func() {
		rec.Destinations = rec.Destinations[:0]
		for _, d := range dests {
			rec.Destinations = append(rec.Destinations, *d.Run)
		}
	}
	defer syncDests()
	// A run that got as far as its destinations was let through.
	if svc.Hooks != nil && len(was) == 0 {
		hookData := RunHookData{Run: rec.ID, Policy: pol.ID, Name: pol.Spec.Name, Frequency: args.Frequency, Manual: args.Manual, Scopes: rec.Scopes, Destinations: pol.Spec.Destinations}
		if err := svc.Hooks.Check(ctx, pointRunBefore, job.Actor, hookData); err != nil {
			rec.Outcome, rec.Message = OutcomeHeld, m.said(err)
			out.Outcome = rec.Outcome
			r.Log(slog.LevelInfo, "A hook held the backup back", "reason", rec.Message)
			return out, nil
		}
		svc.Hooks.Notify(ctx, pointRunBefore, job.Actor, hookData)
	}
	own := m.ownDirs(ctx, svc)
	// Accounts go first and the server last, so the copy of the panel's
	// state the server's backup holds lists every account's backup of
	// this run.
	slices.SortStableFunc(work, func(a, b scopeWork) int {
		return boolCmp(a.Scope.Level == store.ScopeServer, b.Scope.Level == store.ScopeServer)
	})
	// Each scope is backed up on every server its resources run on, as a
	// backup of its own there.
	var parts []scopeWork
	for _, w := range work {
		parts = append(parts, byServer(w)...)
	}
	if len(open) == 0 {
		// Nothing is dumped or paused for backups that go nowhere.
		parts = nil
	}
	total := int64(len(parts) * len(open))
	step := int64(0)
	// Work that turns out to hold nothing, such as the server's on a
	// server whose panel keeps its state elsewhere, is left out.
	empty := 0
	problem := func(d *destinationAccess, p string) {
		d.Run.Problems = appendProblem(d.Run.Problems, p)
		if d.Run.Outcome == OutcomeRunning {
			d.Run.Outcome = OutcomePartial
		}
	}
	hosts, cleared := map[store.ID]string{}, map[store.ID]bool{}
	names := serverNames(ctx, svc)
	// The copy of the panel's state in the server's backup says what is known
	// by then of the run that takes it, which a panel restored from it goes by.
	syncDests()
	_ = m.records().PutRun(ctx, *rec)
	for _, w := range parts {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		// about is what the part's problems start with.
		about := w.Slug + ": "
		if w.Server != "" {
			about = w.Slug + " on " + firstNonEmpty(names[w.Server], string(w.Server)) + ": "
		}
		left := slices.DeleteFunc(slices.Clone(open), func(d *destinationAccess) bool { return done[saved{d.Object.ID, w.Scope, w.Server}] })
		step += int64(len(open) - len(left))
		if len(left) == 0 {
			continue
		}
		for _, d := range left {
			d.Run.tryAgain(about)
		}
		client, err := m.reach(ctx, svc, w.Server)
		if err == nil {
			err = m.withRestic(ctx, svc, w.Server, client)
		}
		// What fails once the run is over isn't a problem of the part's.
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if err != nil {
			why := m.said(err)
			for _, d := range left {
				problem(d, about+why)
			}
			r.Log(slog.LevelError, "Couldn't back up what runs on another server of the cluster", "of", w.Slug, "server", serverName(ctx, svc, w.Server), "error", why)
			step += int64(len(left))
			continue
		}
		// What runs on another server goes to the destinations it reaches.
		var to []*destinationAccess
		for _, d := range left {
			switch {
			case w.Server != "" && d.Object.Spec.Type == TypeLocal:
				for _, res := range w.Resources {
					problem(d, about+i18n.From(localElsewhere(ctx, svc, kindTitle(svc.Kinds, res.Resource.Kind)+" "+res.Title, w.Server, d.Object.Spec.Name)).Message)
				}
				r.Log(slog.LevelWarn, "Leaving what runs on another server of the cluster out of a local destination", "of", w.Slug,
					"server", serverName(ctx, svc, w.Server), "destination", d.Object.Spec.Name)
			case d.lost[w.Server]:
				problem(d, about+"not backed up, since the destination stopped answering")
			default:
				to = append(to, d)
				continue
			}
			step++
		}
		if len(to) == 0 {
			continue
		}
		if again && !cleared[w.Server] {
			// A server that lost its power has the snapshots that were taken for
			// the run still, and would take none of the same names again.
			cleared[w.Server] = true
			if err := dropRun(ctx, client, rec.ID); err != nil {
				r.Log(slog.LevelWarn, "Couldn't look for snapshots from before the panel stopped", "error", m.said(err))
			}
		}
		host, ok := hosts[w.Server]
		if !ok {
			host = hostnameOf(ctx, client)
			hosts[w.Server] = host
		}
		label := runLabel(rec.ID) + strings.ReplaceAll(w.Slug, "-", "_")
		took, err := m.prepare(ctx, svc, client, &w, label, r)
		if err := ctx.Err(); err != nil {
			m.cleanup(ctx, svc, client, w, took.Binds)
			return out, err
		}
		if err != nil {
			why := m.said(err)
			for _, d := range to {
				problem(d, about+why)
			}
			r.Log(slog.LevelError, "Couldn't prepare a backup", "of", w.Slug, "error", why)
			m.cleanup(ctx, svc, client, w, took.Binds)
			step += int64(len(to))
			continue
		}
		for _, l := range w.Lacks {
			why := m.said(l.Err)
			for _, d := range to {
				problem(d, about+"without "+l.What+": "+why)
			}
			r.Log(slog.LevelError, "The backup goes without something that couldn't be read", "of", w.Slug, "what", l.What, "error", why)
		}
		paths := w.allPaths(took.Staged)
		if len(paths) == 0 {
			r.Log(slog.LevelInfo, "Nothing to back up", "of", w.Slug)
			m.cleanup(ctx, svc, client, w, took.Binds)
			step += int64(len(to))
			if len(w.Lacks) == 0 {
				empty++
			}
			continue
		}
		for _, d := range to {
			step++
			r.Progress(step, total, "Backing up "+w.Slug+" to "+d.Object.Spec.Name)
			res, err := Backup.Call(ctx, client, BackupInput{
				Repo: d.Repo, Paths: paths, Exclude: slices.Concat(w.excludes(pol.Spec.Target.Exclude), own, took.Leave),
				Tags: append(runTags(pol.ID, w.Scope, w.Server), w.lacksTags(took)...), Host: host, Binds: took.Binds,
			}, agent.CallOptions{Owner: pol.ID})
			if err != nil && ctx.Err() != nil {
				break
			}
			if err != nil {
				why := m.said(err)
				d.Run.Problems = appendProblem(d.Run.Problems, about+why)
				r.Log(slog.LevelError, "A backup failed", "of", w.Slug, "to", d.Object.Spec.Name, "error", why)
				if err := m.opens(ctx, client, d.Object, d.Repo, r); err != nil {
					d.lost[w.Server] = true
					r.Log(slog.LevelError, "The destination stopped answering, so the rest isn't backed up there", "destination", d.Object.Spec.Name, "error", m.said(err))
				}
				continue
			}
			d.Run.Snapshots++
			d.Run.Added += res.Summary.DataAddedPacked
			d.Run.Processed += res.Summary.TotalBytesProcessed
			d.Run.Files += res.Summary.TotalFilesProcessed
			for _, p := range res.Problems {
				d.Run.Problems = appendProblem(d.Run.Problems, about+p)
			}
			point := Point{
				ID: backupPointID(d.Object.ID, res.Summary.SnapshotID), Source: SourceBackup, Time: m.clock(), Scope: w.Scope,
				Origin: pol.ID, Destination: d.Object.ID, Run: rec.ID, Snapshot: res.Summary.SnapshotID, SizeBytes: res.Summary.DataAddedPacked,
				Resources: w.points(true), Paths: w.Paths, Manifest: took.Manifest, Panel: took.Panel, Lacks: w.lacks(), Server: w.Server,
			}
			// What is saved counts even when the run is over just then: the
			// next one, or this one when it goes on, builds on it.
			over := context.WithoutCancel(ctx)
			if err := m.records().PutPoints(over, []Point{point}); err != nil {
				m.cleanup(ctx, svc, client, w, took.Binds)
				return out, err
			}
			syncDests()
			_ = m.records().PutRun(over, *rec)
			r.Log(slog.LevelInfo, "Backed up", "of", w.Slug, "to", d.Object.Spec.Name, "files", res.Summary.TotalFilesProcessed, "added", res.Summary.DataAddedPacked)
		}
		m.cleanup(ctx, svc, client, w, took.Binds)
		syncDests()
		_ = m.records().PutRun(ctx, *rec)
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	// Each destination keeps what the policy's retention, or an
	// account's plan, says.
	for _, d := range open {
		if d.Run.Snapshots == 0 {
			continue
		}
		if m.others(shared("destination", d.Object.ID)) {
			// restic only forgets while nothing else uses the repository. The
			// next backup, or the destination's next prune, does it.
			r.Log(slog.LevelInfo, "Keeping old backups until the next one, since something else uses the destination", "destination", d.Object.Spec.Name)
			m.destinationBackedUp(ctx, d.Object.ID)
			continue
		}
		groups := forgetGroups(pol.ID, work, pol.Spec.Keep, keep)
		res, err := Forget.Call(ctx, svc.Agent, ForgetInput{Repo: d.Repo, Groups: groups}, agent.CallOptions{Owner: pol.ID})
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if err != nil {
			d.Run.Problems = appendProblem(d.Run.Problems, forgetting+m.said(err))
			continue
		}
		var gone []string
		for _, id := range res.Removed {
			gone = append(gone, backupPointID(d.Object.ID, id))
		}
		if err := m.records().DeletePoints(ctx, gone); err != nil {
			return out, err
		}
		m.destinationBackedUp(ctx, d.Object.ID)
	}
	for _, d := range dests {
		switch {
		case d.Run.Outcome == OutcomeFailed:
		case d.Run.Snapshots == 0 && empty == len(parts) && len(d.Run.Problems) > 0:
			d.Run.Outcome = OutcomePartial
		case d.Run.Snapshots == 0 && empty == len(parts):
			d.Run.Outcome = OutcomeSucceeded
		case d.Run.Snapshots == 0:
			d.Run.Outcome = OutcomeFailed
			if d.Run.Message == "" && len(d.Run.Problems) > 0 {
				d.Run.Message = d.Run.Problems[0]
			}
		case d.Run.Snapshots < len(parts)-empty || len(d.Run.Problems) > 0:
			d.Run.Outcome = OutcomePartial
		default:
			d.Run.Outcome = OutcomeSucceeded
		}
		rec.Added += d.Run.Added
		rec.Processed += d.Run.Processed
	}
	syncDests()
	rec.conclude()
	out.Outcome = rec.Outcome
	return out, nil
}

// conclude says how a run went as a whole from how it went at each
// destination, and why it didn't all work.
func (rec *RunRecord) conclude() {
	rec.Outcome = overall(rec.Destinations)
	if rec.Outcome == OutcomeSucceeded || rec.Message != "" {
		return
	}
	for _, d := range rec.Destinations {
		if d.Message != "" {
			rec.Message = d.Name + ": " + d.Message
			return
		}
		if len(d.Problems) > 0 {
			rec.Message = d.Name + ": " + d.Problems[0]
			return
		}
	}
}

// OutcomeHeld is a backup a hook held back, which runs at its next time.
const OutcomeHeld = "held"

// overall is how a run went from how it went at each destination.
func overall(dests []DestinationRun) string {
	succeeded, failed := 0, 0
	for _, d := range dests {
		switch d.Outcome {
		case OutcomeSucceeded:
			succeeded++
		case OutcomeFailed:
			failed++
		}
	}
	switch {
	case len(dests) > 0 && succeeded == len(dests):
		return OutcomeSucceeded
	case len(dests) == 0 || failed == len(dests):
		return OutcomeFailed
	}
	return OutcomePartial
}

func appendProblem(list []string, p string) []string {
	if len(list) >= 100 {
		return list
	}
	return append(list, p)
}

func boolCmp(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// opens checks that a destination's repository is there and opens with the
// key, which a backup asks before it does anything else. restic tries for many
// minutes to reach a server that doesn't answer, which is long enough once.
// What the last look at the destination found doesn't count: a disk that was
// out, or a server that was off, may be back since.
func (m *Module) opens(ctx context.Context, client agent.Client, d *store.Object[DestinationSpec, DestinationStatus], repo Repo, r jobs.Reporter) error {
	if d.Status.Repository == "" {
		return ErrNotSetUp.New("reason", d.Status.Message)
	}
	if dir := repo.LocalDir(); dir != "" {
		p, err := m.poolsFor(ctx, m.services(), "", client, []string{dir}, r)
		if err == nil {
			// Some of its files may be on a disk that is missing.
			_, err = p.away(dir)
		}
		if err != nil {
			return err
		}
	}
	res, err := InitRepository.Call(ctx, client, InitInput{Repo: repo}, agent.CallOptions{Check: true, Owner: d.ID})
	if err == nil && res.Changed {
		err = ErrNoRepository.New("destination", d.Spec.Name)
	}
	return err
}

// ready reports whether a destination was set up and works.
func (s DestinationStatus) ready() bool { return s.Repository != "" && s.Phase == store.PhaseReady }

// backupPointID names the restore point of a backup at a destination.
func backupPointID(dest store.ID, snapshot string) string {
	return SourceBackup + ":" + string(dest) + ":" + snapshot
}

// runTags are the tags of a policy's backup of a scope, which keep each
// account's backups apart for retention, and what of it runs on each
// server of a cluster apart too.
func runTags(policy store.ID, scope store.Scope, server store.ID) []string {
	tags := []string{"racksail", tag("policy", string(policy)), tag("scope", scopeTag(scope))}
	if server != "" {
		tags = append(tags, tag("server", idPart(server)))
	}
	return tags
}

// forgetGroups are the groups of a policy's backups of the scopes of work
// at a destination, one for each retention they are kept by: the policy's
// own, and those accounts' plans give them.
func forgetGroups(policy store.ID, work []scopeWork, own Retention, plans map[store.Scope]Retention) []ForgetGroup {
	var groups []ForgetGroup
	index := map[Retention]int{}
	for _, w := range work {
		keep := own
		if k, ok := plans[w.Scope]; ok {
			keep = k
		}
		i, ok := index[keep]
		if !ok {
			i = len(groups)
			index[keep] = i
			groups = append(groups, ForgetGroup{Tags: []string{"racksail", tag("policy", string(policy))}, Keep: keep})
		}
		groups[i].Scopes = append(groups[i].Scopes, scopeTag(w.Scope))
	}
	return groups
}

// scopeTag is the value of a scope's tag on its backups.
func scopeTag(scope store.Scope) string {
	if scope.Level == store.ScopeAccount {
		return string(scope.ID)
	}
	return "server"
}

// planRun works out what a backup of a policy at one frequency takes: the
// server, single resources and paths at the policy's own frequency, and
// each account at its plan's when the policy follows plans, or the
// policy's. keep is the retention of accounts their plans keep apart.
func (m *Module) planRun(ctx context.Context, svc *modules.Services, pol *store.Object[PolicySpec, PolicyStatus], frequency string, data capabilities.DataContributions) ([]scopeWork, map[store.Scope]Retention, error) {
	res := newResolver(svc, data)
	all, err := res.resolve(ctx, pol.Spec.Target)
	if err != nil {
		return nil, nil, err
	}
	plans := m.planPolicies(ctx, svc, pol, all)
	keep := map[store.Scope]Retention{}
	var out []scopeWork
	for _, w := range all {
		freq := pol.Spec.Frequency
		if p, ok := plans[w.Scope]; ok {
			if p.Frequency == capabilities.BackupNone {
				continue
			}
			freq = p.Frequency
			keep[w.Scope] = p.Keep
		}
		if freq == frequency {
			out = append(out, w)
		}
	}
	return out, keep, nil
}

// planPolicy is how a plan backs an account up.
type planPolicy struct {
	Frequency string
	Keep      Retention
}

// planPolicies reads how the plans of the accounts a policy backs up have
// them backed up: as their plan says when the policy follows plans, and
// otherwise as the policy says, kept to what their plan allows. Accounts
// without hosting follow the policy.
func (m *Module) planPolicies(ctx context.Context, svc *modules.Services, pol *store.Object[PolicySpec, PolicyStatus], work []scopeWork) map[store.Scope]planPolicy {
	out := map[store.Scope]planPolicy{}
	plans, err := capabilities.Plans.Get(svc.Capabilities)
	if err != nil {
		return out
	}
	for _, w := range work {
		if w.Scope.Level != store.ScopeAccount {
			continue
		}
		p, has, err := plans.Plan(ctx, svc.Store, w.Scope.ID)
		if err != nil || !has {
			continue
		}
		b := p.Backups
		if !pol.Spec.FollowPlans {
			freq, keep := within(pol.Spec.Frequency, pol.Spec.Keep, b)
			out[w.Scope] = planPolicy{Frequency: freq, Keep: keep}
			continue
		}
		freq := b.Frequency
		if freq == "" {
			freq = pol.Spec.Frequency
		}
		keep, ok := planRetention(b)
		if !ok {
			keep = pol.Spec.Keep
		}
		out[w.Scope] = planPolicy{Frequency: freq, Keep: keep}
	}
	return out
}

// prepared is what a scope's backup reads beside its files, and how.
type prepared struct {
	// Staged says the scope's staging directory holds something to back up,
	// Manifest that the settings of an account's resources are there, and
	// Panel that the panel's state is. NoPanel says that the panel's state
	// should be there but isn't.
	Staged, Manifest, Panel, NoPanel bool
	// Binds are the snapshots the backup reads in the place of their
	// subvolumes.
	Binds []agent.Snapshot
	// Leave are the patterns of what is in read-only subvolumes below the
	// scope's data: other snapshots, which hold the same files once more.
	Leave []string
}

// prepare puts together what a scope's backup takes beside its files: the
// dumps of what isn't plain files, the settings of an account's resources and
// the panel's state. It then takes read-only snapshots of the subvolumes the
// scope's data is on, which the backup reads in their place. All of it happens
// on the server the work's resources run on, through client. What can't be
// read is left out, which w then says, and doesn't keep the rest from being
// backed up.
func (m *Module) prepare(ctx context.Context, svc *modules.Services, client agent.Client, w *scopeWork, label string, r jobs.Reporter) (prepared, error) {
	var out prepared
	p, err := m.poolsFor(ctx, svc, w.Server, client, w.allPaths(false), r)
	if err == nil {
		err = w.onlyMounted(ctx, svc, client, p)
	}
	var o outstanding
	if err == nil {
		o, err = m.outstanding(ctx, svc.Store, "")
	}
	if err != nil {
		return out, err
	}
	w.onlyBack(svc, o)
	dir := stagingOf(w.Scope)
	steps := []agent.Step{
		agent.RemovePath.Titled("Clear the staging of "+w.Slug, agent.RemovePathInput{Path: dir, Recursive: true}),
		agent.EnsureDir.Titled("Make the staging of "+w.Slug, agent.EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}),
	}
	if _, err := agent.Execute(ctx, client, steps, agent.CallOptions{}, nil); err != nil {
		return out, err
	}
	// The dumps come before the snapshots, so the files that a database
	// names are there with it, and take as long as they take with nothing
	// paused for them.
	for _, res := range w.dumped() {
		into := dumpDir(w.Scope, res.Resource.ID)
		dump, err := res.Backup.Dump(ctx, res.Resource, into)
		if err == nil {
			dump = append([]agent.Step{agent.EnsureDir.Titled("Make the dumps' directory of "+res.Title, agent.EnsureDirInput{Path: into, Mode: 0o700, Parents: true})}, dump...)
			_, err = agent.Execute(ctx, client, dump, agent.CallOptions{}, nil)
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if err == nil {
			out.Staged = true
			continue
		}
		res.NoDump = true
		what := kindTitle(svc.Kinds, res.Resource.Kind) + " " + res.Title
		if len(res.Paths) > 0 {
			what = "the dump of " + what
		}
		w.without(Lack{Resource: res.Resource.ID, What: what}, w.Server, err)
		// Half a dump would only take room.
		_, _ = agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: into, Recursive: true}, agent.CallOptions{})
	}
	if w.Scope.Level == store.ScopeAccount {
		left, err := m.writeManifest(ctx, svc, client, *w, dir)
		if err != nil {
			w.without(Lack{What: "the settings of its resources"}, w.Server, err)
		} else {
			out.Staged, out.Manifest = true, true
		}
		for _, l := range left {
			if l.meant() {
				r.Log(slog.LevelInfo, "The settings of something that can't leave the server aren't kept", "of", w.Slug, "what", l.What, "reason", m.said(l.Err))
				continue
			}
			w.without(Lack{What: "the settings of " + l.What}, w.Server, l.Err)
		}
	}
	if w.Panel && m.hasPanelState(svc) {
		data := ServerData{Resources: w.points(true), Paths: w.Paths, Lacks: w.lacks()}
		if err := m.stagePanel(ctx, svc, dir, data); err != nil {
			out.NoPanel = true
			w.without(Lack{What: "the panel's state"}, w.Server, err)
		} else {
			out.Staged, out.Panel = true, true
		}
	}
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	var snaps agent.SnapshotResult
	if paths := w.allPaths(false); len(paths) > 0 && labelPattern.MatchString(label) {
		var err error
		if snaps, err = m.snapshotPaused(ctx, svc, client, *w, agent.SnapshotPathsInput{Paths: paths, Label: label}, r); err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			r.Log(slog.LevelWarn, "Couldn't snapshot the files, so they are read as they are", "of", w.Slug, "error", m.said(err))
			snaps = agent.SnapshotResult{Unprotected: paths}
		}
	}
	// What isn't read from its snapshot is read live, so the snapshot goes
	// at once rather than pin what it holds.
	var rest []agent.Snapshot
	out.Binds, rest = shownSnapshots(snaps)
	dropSnapshots(context.WithoutCancel(ctx), client, rest, "")
	live := slices.Clone(snaps.Unprotected)
	for _, s := range rest {
		live = append(live, s.Source)
	}
	if live = dedupe(live); len(live) > 0 {
		slices.Sort(live)
		r.Log(slog.LevelInfo, "Reading files as they are, not from a snapshot", "of", w.Slug, "folders", len(live), "in", strings.Join(live[:min(len(live), 20)], ", "))
	}
	for _, p := range snaps.Left {
		out.Leave = append(out.Leave, patternOf(p)+"/*")
	}
	return out, nil
}

// snapshotPaused takes the snapshots of a scope's paths. What their modules
// can pause, such as apps, is paused for just as long, and goes on whatever
// comes of the snapshots, also when the backup is stopped meanwhile. Nothing
// is paused whose files no snapshot holds, as on a disk that isn't Btrfs: those
// are read later, while they are in use.
func (m *Module) snapshotPaused(ctx context.Context, svc *modules.Services, client agent.Client, w scopeWork, in agent.SnapshotPathsInput, r jobs.Reporter) (agent.SnapshotResult, error) {
	pausing := slices.DeleteFunc(slices.Clone(w.Resources), func(res workResource) bool { return res.Backup.Quiesce == nil })
	if len(pausing) > 0 {
		would, err := agent.SnapshotPaths.Call(ctx, client, in, agent.CallOptions{Check: true})
		if err != nil {
			return would, err
		}
		pausing = slices.DeleteFunc(pausing, func(res workResource) bool {
			return !slices.ContainsFunc(res.Paths, func(p string) bool {
				return slices.ContainsFunc(would.Snapshots, func(s agent.Snapshot) bool {
					_, holds := snapshotLocation(s, p)
					return holds || strings.HasPrefix(s.Source, p+"/")
				})
			})
		})
	}
	for _, res := range pausing {
		if res.Backup.Resume != nil {
			defer m.goOn(ctx, svc, client, res, r)
		}
		steps, err := res.Backup.Quiesce(ctx, res.Resource)
		if err == nil {
			_, err = agent.Execute(ctx, client, steps, agent.CallOptions{}, nil)
		}
		if ctx.Err() != nil {
			return agent.SnapshotResult{}, ctx.Err()
		}
		if err != nil {
			// Its files are those of one moment all the same, as after a
			// power cut.
			r.Log(slog.LevelWarn, "Couldn't pause what writes to files while they are snapshotted", "of", res.Title, "error", m.said(err))
		}
	}
	return agent.SnapshotPaths.Call(ctx, client, in, agent.CallOptions{})
}

// goOn has a resource go on that was paused for a snapshot. If it doesn't,
// its own reconcile is asked for, which starts it again or says why not.
func (m *Module) goOn(ctx context.Context, svc *modules.Services, client agent.Client, res workResource, r jobs.Reporter) {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer stop()
	steps, err := res.Backup.Resume(ctx, res.Resource)
	if err == nil {
		_, err = agent.Execute(ctx, client, agent.Always(steps), agent.CallOptions{}, nil)
	}
	if err == nil {
		return
	}
	r.Log(slog.LevelError, "Couldn't have it go on after its files were snapshotted", "of", res.Title, "error", m.said(err))
	if svc.Modules != nil {
		svc.Modules.Enqueue(res.Resource.ID, "it was paused for a backup and didn't go on")
	}
}

// shownSnapshots splits the snapshots of a backup's paths into those restic
// reads in the place of their subvolumes and the rest, whose subvolumes it
// reads live. Snapshots of the system's own subvolumes are kept from it, and
// one of a subvolume whose path a unit's properties would read otherwise,
// such as one with a space, can't be shown to it. A snapshot has an empty
// directory where another subvolume or filesystem is, so whatever holds
// something that is read live is read live as well, or the backup would go
// without it.
func shownSnapshots(res agent.SnapshotResult) (shown, rest []agent.Snapshot) {
	live := slices.Clone(res.Unprotected)
	for _, s := range res.Snapshots {
		if checkBinds([]agent.Snapshot{s}) != nil {
			live = append(live, s.Source)
		}
	}
	for _, s := range res.Snapshots {
		if slices.ContainsFunc(live, func(p string) bool { _, holds := snapshotLocation(s, p); return holds }) {
			rest = append(rest, s)
		} else {
			shown = append(shown, s)
		}
	}
	return shown, rest
}

// runLabel is what the labels of a run's snapshots start with.
func runLabel(run store.ID) string { return labelRun + idPart(run) + "_" }

// dropRun deletes the snapshots a run took on a server and didn't get to
// delete.
func dropRun(ctx context.Context, client agent.Client, run store.ID) error {
	taken, err := agent.TakenSnapshots(ctx, client)
	if err != nil {
		return err
	}
	var snaps []agent.Snapshot
	for _, s := range taken {
		if strings.HasPrefix(s.Label, runLabel(run)) {
			snaps = append(snaps, agent.Snapshot{Path: s.Path})
		}
	}
	dropSnapshots(ctx, client, snaps, "")
	return nil
}

// cleanup deletes the snapshots a scope's backup took and empties its
// staging, which dumps make large, on the server it ran on.
func (m *Module) cleanup(ctx context.Context, svc *modules.Services, client agent.Client, w scopeWork, binds []agent.Snapshot) {
	ctx = context.WithoutCancel(ctx)
	dropSnapshots(ctx, client, binds, "")
	steps := []agent.Step{agent.RemovePath.Titled("Clear the staging of "+w.Slug, agent.RemovePathInput{Path: stagingOf(w.Scope), Recursive: true})}
	if _, err := agent.Execute(ctx, client, steps, agent.CallOptions{}, nil); err != nil && svc.Log != nil {
		svc.Log.Warn("cleaning up after a backup", "of", w.Slug, "error", err)
	}
}

// hostnameOf is a server's name, which backups are taken as.
func hostnameOf(ctx context.Context, client agent.Client) string {
	facts, err := agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	if err == nil && hostnamePattern.MatchString(facts.Hostname) {
		return facts.Hostname
	}
	return "racksail"
}

// hooksRegistry is the registry of the panel's hooks, or nil.
func hooksRegistry(svc *modules.Services) *hooks.Registry {
	if svc == nil || svc.Hooks == nil {
		return nil
	}
	return svc.Hooks.Registry
}

// policyRunning records that a policy backs up now.
func (m *Module) policyRunning(ctx context.Context, id, job store.ID, rec RunRecord) {
	found(ctx, m, id, func(f *policyFacts) {
		f.Job = job
		sum := summary(rec)
		f.Last = &sum
	})
}

// policyFinished records how a policy's backup went.
func (m *Module) policyFinished(ctx context.Context, id store.ID, rec RunRecord) {
	found(ctx, m, id, func(f *policyFacts) {
		if f.Job == rec.Job {
			f.Job = ""
		}
		sum := summary(rec)
		f.Last = &sum
		if rec.Outcome == OutcomeSucceeded {
			f.LastSuccess = rec.Finished
		}
		if rec.Outcome != OutcomeHeld && !rec.Manual {
			if f.Ran == nil {
				f.Ran = map[string]time.Time{}
			}
			f.Ran[rec.Frequency] = rec.Started
		}
	})
}

func summary(rec RunRecord) RunSummary {
	return RunSummary{Run: rec.ID, Started: rec.Started, Finished: rec.Finished, Outcome: rec.Outcome, Added: rec.Added, Processed: rec.Processed, Message: rec.Message}
}

// destinationBackedUp records when a backup last went to a destination.
func (m *Module) destinationBackedUp(ctx context.Context, id store.ID) {
	now := m.clock()
	found(ctx, m, id, func(f *destinationFacts) { f.LastBackup = now })
}

// publishRun publishes how a backup went.
func (m *Module) publishRun(ctx context.Context, svc *modules.Services, pol *store.Object[PolicySpec, PolicyStatus], rec RunRecord, actor *auth.Actor) {
	e := events.Event{Type: EventRunFinished, Severity: events.SeverityInfo, Subject: pol.ID, Kind: Policy.Name(), Scope: pol.Scope, Actor: actor,
		Message: "The backup of " + pol.Spec.Name + " finished."}
	switch rec.Outcome {
	case OutcomeFailed:
		e.Type, e.Severity, e.Message = EventRunFailed, events.SeverityError, "The backup of "+pol.Spec.Name+" failed: "+rec.Message
	case OutcomePartial:
		e.Type, e.Severity, e.Message = EventRunPartial, events.SeverityWarning, "The backup of "+pol.Spec.Name+" worked only in part: "+rec.Message
	case OutcomeHeld:
		e.Type, e.Severity, e.Message = EventRunHeld, events.SeverityNotice, "The backup of "+pol.Spec.Name+" was held back: "+rec.Message
	}
	publish(ctx, svc, e, RunEvent{Run: rec.ID, Policy: pol.Spec.Name, Frequency: rec.Frequency, Scopes: inOrder(rec.Scopes),
		Outcome: rec.Outcome, Added: rec.Added, Processed: rec.Processed, Message: rec.Message,
		Duration: rec.Finished.Sub(rec.Started).Round(time.Second).String()})
}

// inOrder are scopes in one order, so that backups of the same things say
// so alike.
func inOrder(scopes []store.Scope) []store.Scope {
	out := slices.Clone(scopes)
	slices.SortFunc(out, func(a, b store.Scope) int { return cmp.Or(cmp.Compare(a.Level, b.Level), cmp.Compare(a.ID, b.ID)) })
	return slices.Compact(out)
}
