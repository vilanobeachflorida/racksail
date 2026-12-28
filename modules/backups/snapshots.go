package backups

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// PointFile describes a snapshot taken on request, kept beside its dumps,
// so the restore point is there once the steps that took it ran, whoever
// ran them.
type PointFile struct {
	Resource   store.ID    `json:"resource" doc:"The resource whose data the snapshot holds"`
	Kind       string      `json:"kind" doc:"Its kind"`
	Scope      store.Scope `json:"scope" doc:"Whose it is"`
	Title      string      `json:"title,omitempty" doc:"What it is called"`
	Reason     string      `json:"reason" doc:"Why the snapshot was taken"`
	Generation int64       `json:"generation" doc:"The resource's generation when it was asked for"`
	// Keep is how long the snapshot is kept, in seconds.
	Keep  int64    `json:"keepSeconds" doc:"How long the snapshot is kept, in seconds"`
	Paths []string `json:"paths,omitempty" doc:"The directories and files that hold the resource's data"`
	Dumps string   `json:"dumps,omitempty" doc:"Where its dumps were written, for data that isn't files"`
	// What taking it found, which the operation fills in.
	Taken       time.Time        `json:"taken,omitzero" doc:"When the snapshot was taken"`
	Expires     time.Time        `json:"expires,omitzero" doc:"When it goes"`
	Mounts      []agent.Snapshot `json:"mounts,omitempty" doc:"The snapshots of the subvolumes that hold its paths"`
	Unprotected []string         `json:"unprotected,omitempty" doc:"Paths no snapshot covers, such as those that aren't on Btrfs"`
}

// TakeSnapshotInput takes the snapshots of a restore point and describes
// it.
type TakeSnapshotInput struct {
	Label string    `json:"label" doc:"The restore point's label, which names its snapshots and its directory"`
	Point PointFile `json:"point" doc:"What the restore point holds"`
}

var requestLabelPattern = lazyregexp.New(`^bkreq_[a-z0-9_]{1,57}$`)

// Validate implements agent.Input.
func (in TakeSnapshotInput) Validate() error {
	if !requestLabelPattern.MatchString(in.Label) {
		return fmt.Errorf("label %q", in.Label)
	}
	for _, p := range in.Point.Paths {
		if err := checkPath(p); err != nil {
			return err
		}
	}
	if in.Point.Dumps != "" && in.Point.Dumps != pointDir(in.Label)+"/dumps" {
		return fmt.Errorf("a restore point's dumps are in its own directory")
	}
	if len(in.Point.Reason) > 300 || !printableUTF8(in.Point.Reason) || len(in.Point.Title) > 300 || !printableUTF8(in.Point.Title) {
		return fmt.Errorf("the reason and the title are one line of up to 300 characters")
	}
	if in.Point.Keep < 0 {
		return fmt.Errorf("keep must not be negative")
	}
	return nil
}

// printableUTF8 reports whether s is one line without control characters.
func printableUTF8(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	return true
}

// SnapshotTaken is what taking a restore point found.
type SnapshotTaken struct {
	agent.Result
	Point PointFile `json:"point" doc:"The restore point as it was described"`
}

// TakeSnapshot takes read-only snapshots of the subvolumes that hold a
// resource's data, once, and writes beside its dumps what the restore
// point holds and where its snapshots are. Taken again with the same label
// it changes nothing.
var TakeSnapshot = agent.Register(agent.Def[TakeSnapshotInput, SnapshotTaken]{
	Name:    "backups.TakeSnapshot",
	Summary: "Take a resource's restore point",
	Description: "Takes read-only Btrfs snapshots of the subvolumes that hold a resource's data, once per label, and writes what the restore point holds, " +
		"its dumps included, and where its snapshots are, so it is listed as a restore point.",
	Effects: func(in TakeSnapshotInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "snapshot", Target: pointDir(in.Label), Detail: in.Point.Reason}}
	},
	Run: func(ctx context.Context, env *agent.Env, in TakeSnapshotInput) (SnapshotTaken, error) {
		files := env.System.Files.Beneath(system.StateDir)
		file := pointDir(in.Label) + "/point.json"
		if data, err := files.ReadFile(ctx, file, 1<<20); err == nil {
			var p PointFile
			if json.Unmarshal(data, &p) == nil && !p.Taken.IsZero() {
				return SnapshotTaken{Point: p}, nil
			}
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "snapshot", Target: pointDir(in.Label), Detail: in.Point.Reason}
		if env.Check {
			return SnapshotTaken{Result: agent.Changed(effect), Point: in.Point}, nil
		}
		p := in.Point
		if len(p.Paths) > 0 {
			raw, _ := json.Marshal(agent.SnapshotPathsInput{Paths: p.Paths, Label: in.Label})
			out, err := agent.SnapshotPaths.Invoke(ctx, env, raw)
			if err != nil {
				return SnapshotTaken{}, err
			}
			var res agent.SnapshotResult
			if err := json.Unmarshal(out, &res); err != nil {
				return SnapshotTaken{}, err
			}
			p.Mounts, p.Unprotected = res.Snapshots, res.Unprotected
		}
		p.Taken = time.Now().UTC()
		if p.Keep > 0 {
			p.Expires = p.Taken.Add(time.Duration(p.Keep) * time.Second)
		}
		if err := ensureDir(ctx, files, pointDir(in.Label), 0o700); err != nil {
			return SnapshotTaken{}, err
		}
		data, err := json.MarshalIndent(p, "", "  ")
		if err != nil {
			return SnapshotTaken{}, err
		}
		if err := files.WriteFile(ctx, file, data, 0o600, system.Owner{}); err != nil {
			return SnapshotTaken{}, err
		}
		return SnapshotTaken{Result: agent.Changed(effect), Point: p}, nil
	},
})

// requestLabel names a snapshot taken on request: the same for the same
// resource, generation and reason, so a preview and its apply plan one,
// and steps run again take no second one.
func requestLabel(id store.ID, generation int64, reason string) string {
	sum := sha256.Sum256([]byte(string(id) + "\x00" + strconv.FormatInt(generation, 10) + "\x00" + reason))
	return labelRequest + hex.EncodeToString(sum[:12])
}

// snapshotRequests is backups.snapshots.
type snapshotRequests struct{ m *Module }

var _ capabilities.SnapshotRequests = (*snapshotRequests)(nil)

// Before implements capabilities.SnapshotRequests: writes are paused as
// the resource's module says, its dumps are written and the subvolumes
// that hold its files snapshotted, and the restore point is described,
// before writes resume, which they do whether or not all that worked.
func (s *snapshotRequests) Before(ctx context.Context, rd store.Reader, req capabilities.SnapshotRequest) ([]agent.Step, error) {
	m := s.m
	svc := m.services()
	if req.Resource == nil || strings.TrimSpace(req.Reason) == "" {
		return nil, errors.New("a snapshot needs the resource whose data it takes and a reason")
	}
	if svc == nil {
		return nil, errors.New("the backups module isn't started")
	}
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return nil, err
	}
	b, ok := data.Backup(req.Resource.Kind)
	if !ok {
		return nil, nil
	}
	label := requestLabel(req.Resource.ID, req.Resource.Generation, req.Reason)
	keep := req.Keep
	if keep <= 0 {
		keep = time.Duration(m.settingsOf(ctx).SnapshotKeepDays) * 24 * time.Hour
	}
	point := PointFile{
		Resource: req.Resource.ID, Kind: req.Resource.Kind, Scope: req.Resource.Scope, Title: lineOf(titleOf(svc.Kinds, req.Resource), 300),
		Reason: lineOf(req.Reason, 300), Generation: req.Resource.Generation, Keep: int64(keep / time.Second),
	}
	if b.Paths != nil {
		paths, err := b.Paths(ctx, req.Resource)
		if err != nil {
			return nil, err
		}
		for _, p := range paths {
			if checkPath(p) == nil {
				point.Paths = append(point.Paths, p)
			}
		}
	}
	var steps []agent.Step
	if b.Quiesce != nil {
		q, err := b.Quiesce(ctx, req.Resource)
		if err != nil {
			return nil, err
		}
		steps = append(steps, q...)
	}
	if b.Dump != nil {
		dir := pointDir(label) + "/dumps"
		point.Dumps = dir
		steps = append(steps, agent.EnsureDir.Titled("Make the snapshot's directory", agent.EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}))
		d, err := b.Dump(ctx, req.Resource, dir)
		if err != nil {
			return nil, err
		}
		steps = append(steps, d...)
	}
	steps = append(steps, TakeSnapshot.Titled("Take a snapshot: "+point.Reason, TakeSnapshotInput{Label: label, Point: point}))
	if b.Resume != nil {
		r, err := b.Resume(ctx, req.Resource)
		if err != nil {
			return nil, err
		}
		steps = append(steps, agent.Always(r)...)
	}
	return steps, nil
}

// Snapshots implements capabilities.SnapshotRequests: the snapshots taken
// on request of a resource, its scheduled snapshots and its backups,
// newest first.
func (s *snapshotRequests) Snapshots(ctx context.Context, rd store.Reader, resource store.ID) ([]capabilities.DataSnapshot, error) {
	m := s.m
	svc := m.services()
	if svc == nil {
		return nil, errors.New("the backups module isn't started")
	}
	if err := m.syncRequests(ctx, svc); err != nil && svc.Log != nil {
		svc.Log.Warn("reading the snapshots taken on request", "error", err)
	}
	points, _, err := m.records().Points(ctx, PointFilter{Resource: resource, Limit: maxPage})
	if err != nil {
		return nil, err
	}
	out := make([]capabilities.DataSnapshot, 0, len(points))
	for _, p := range points {
		out = append(out, capabilities.DataSnapshot{ID: p.ID, Resource: resource, Reason: pointReason(p), Taken: p.Time, Expires: p.Expires, SizeBytes: p.SizeBytes})
	}
	return out, nil
}

// pointReason says why a restore point was taken.
func pointReason(p Point) string {
	switch {
	case p.Reason != "":
		return p.Reason
	case p.Source == SourceBackup:
		return "Backup"
	case p.Source == SourceSnapshot:
		return "Scheduled snapshot"
	}
	return "Snapshot"
}

// Restore implements capabilities.SnapshotRequests: the change that makes
// a restore of the resource from the restore point, in the resource's
// scope.
func (s *snapshotRequests) Restore(ctx context.Context, rd store.Reader, snapshot string) ([]changeset.Change, error) {
	m := s.m
	p, err := m.records().Point(ctx, snapshot)
	if err != nil {
		return nil, err
	}
	if len(p.Resources) == 0 {
		return nil, ErrNotInPoint.New("point", snapshot, "what", "a resource's data")
	}
	var res []RestoreResource
	scope := p.Scope
	for _, r := range p.Resources {
		got, err := rd.Get(ctx, r.ID)
		if err != nil || got.Deleted() {
			continue
		}
		res = append(res, RestoreResource{ID: r.ID})
		scope = got.Scope
	}
	if len(res) == 0 {
		return nil, ErrNotInPoint.New("point", snapshot, "what", "a resource that is still there")
	}
	spec, err := json.Marshal(RestoreSpec{Point: snapshot, Resources: res, Replace: true, Description: "Back to " + pointReason(p)})
	if err != nil {
		return nil, err
	}
	return []changeset.Change{{Op: changeset.OpCreate, Kind: Restore.Name(), ID: store.NewID(Restore.Info().Prefix), Scope: scope, Spec: spec}}, nil
}

// syncRequests lists the snapshots taken on request as restore points,
// from what each describes beside its dumps, on the panel's own server
// and on every other server of the cluster, where those of what runs
// there are taken.
func (m *Module) syncRequests(ctx context.Context, svc *modules.Services) error {
	if err := m.syncRequestsOn(ctx, svc, "", svc.Agent); err != nil {
		return err
	}
	for _, server := range joinedServers(ctx, svc) {
		client, err := agentOn(ctx, svc, server)
		if err == nil {
			err = m.syncRequestsOn(ctx, svc, server, client)
		}
		if err != nil && svc.Log != nil {
			svc.Log.Warn("reading the snapshots taken on request on another server", "server", server, "error", err)
		}
	}
	return nil
}

// syncRequestsOn lists the snapshots taken on request on one server.
func (m *Module) syncRequestsOn(ctx context.Context, svc *modules.Services, server store.ID, client agent.Client) error {
	list, err := agent.ListDir.Call(ctx, client, agent.PathInput{Path: PointsDir}, agent.CallOptions{})
	if err != nil {
		if errors.Is(err, system.ErrNotFound) || store.ErrNotFound.Is(err) || strings.Contains(err.Error(), "not found") {
			return nil
		}
		return err
	}
	var points []Point
	for _, e := range list.Entries {
		label := path.Base(e.Path)
		if !e.IsDir() || !requestLabelPattern.MatchString(label) {
			continue
		}
		id := SourceRequest + ":" + label
		if _, err := m.records().Point(ctx, id); err == nil {
			continue
		}
		raw, err := agent.ReadFile.Call(ctx, client, agent.ReadFileInput{Path: pointDir(label) + "/point.json", MaxBytes: 1 << 20}, agent.CallOptions{})
		if err != nil {
			continue
		}
		var pf PointFile
		if json.Unmarshal(raw.Content, &pf) != nil || pf.Taken.IsZero() {
			continue
		}
		p := Point{
			ID: id, Source: SourceRequest, Time: pf.Taken, Scope: pf.Scope, Origin: pf.Resource, Snapshot: label, Expires: pf.Expires, Reason: pf.Reason,
			Mounts: onServer(pf.Mounts, server), Unprotected: pf.Unprotected, Server: server,
		}
		if pf.Resource != "" {
			p.Resources = []PointResource{{ID: pf.Resource, Kind: pf.Kind, Title: pf.Title, Paths: pf.Paths, Dumps: pf.Dumps}}
		} else {
			// What a restore replaced is no one resource's.
			p.Paths = pf.Paths
		}
		points = append(points, p)
	}
	if len(points) == 0 {
		return nil
	}
	// Removing the module deletes them there too.
	if server != "" {
		if err := svc.Modules.RanOn(ctx, m.Manifest().ID, server); err != nil && svc.Log != nil {
			svc.Log.Warn("recording a server backups run something on", "server", server, "error", err)
		}
	}
	return m.records().PutPoints(ctx, points)
}

// snapshotArgs are what a snapshot job takes.
type snapshotArgs struct {
	Schedule store.ID `json:"schedule"`
	Manual   bool     `json:"manual,omitempty"`
}

// enqueueSnapshot starts a schedule's snapshot.
func (m *Module) enqueueSnapshot(ctx context.Context, svc *modules.Services, sch *store.Object[ScheduleSpec, ScheduleStatus], manual bool, actor *auth.Actor) (*jobs.Job, error) {
	if j, ok := running(ctx, svc.Jobs, jobSnapshot, sch.ID); ok {
		return j, nil
	}
	if actor == nil {
		actor = auth.System("backups")
	}
	return svc.Jobs.Enqueue(ctx, jobSnapshot, snapshotArgs{Schedule: sch.ID, Manual: manual}, jobs.Options{Title: "Snapshot " + sch.Spec.Name, Actor: actor, Resource: sch.ID})
}

// runSnapshot takes a schedule's snapshots, lists them as restore points
// for each account and the server, and deletes those its retention no
// longer keeps.
func (m *Module) runSnapshot(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args snapshotArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("the backups module isn't started")
	}
	sch, err := Schedule.Get(ctx, svc.Store, args.Schedule)
	if err != nil {
		return nil, err
	}
	if sch.Deleted() || (sch.Spec.Paused && !args.Manual) {
		return nil, nil
	}
	now := m.clock()
	ev := SnapshotEvent{Schedule: sch.Spec.Name}
	fail := func(err error) (any, error) {
		if m.stopping(ctx) {
			// It is taken once the panel is back.
			return nil, jobs.Stopped(ctx)
		}
		msg := i18n.From(err).Message
		ev.Message = msg
		found(ctx, m, sch.ID, func(f *scheduleFacts) { f.Error, f.Tried = msg, now })
		publish(ctx, svc, events.Event{Type: EventSnapshotFailed, Severity: events.SeverityError, Subject: sch.ID, Kind: Schedule.Name(), Scope: sch.Scope,
			Actor: job.Actor, Message: "The snapshot of " + sch.Spec.Name + " failed: " + msg}, ev)
		return nil, err
	}
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return fail(err)
	}
	work, err := newResolver(svc, data).resolve(ctx, sch.Spec.Target)
	if err != nil {
		return fail(err)
	}
	var failed []string
	var firstErr error
	var parts []scopeWork
	for _, w := range work {
		parts = append(parts, byServer(w)...)
	}
	type reached struct {
		client agent.Client
		err    error
	}
	servers := map[store.ID]reached{}
	for server, dirs := range pathsByServer(parts, true) {
		client, err := m.reach(ctx, svc, server)
		var p pools
		if err == nil {
			p, err = m.poolsFor(ctx, svc, server, client, dirs, r)
		}
		for i := range parts {
			if err == nil && parts[i].Server == server {
				err = parts[i].onlyMounted(ctx, svc, client, p)
			}
		}
		servers[server] = reached{client, err}
	}
	for _, w := range parts {
		for _, l := range w.Lacks {
			if firstErr == nil {
				firstErr = l.Err
			}
			why := m.said(l.Err)
			failed = append(failed, l.What+": "+why)
			r.Log(slog.LevelError, "Couldn't find what to snapshot", "of", l.What, "error", why)
		}
	}
	paths := pathsByServer(parts, true)
	switch {
	case len(paths) > 0:
	case firstErr != nil:
		return fail(firstErr)
	default:
		return fail(ErrNothing.New("what", "schedule"))
	}
	label := labelSchedule + idPart(sch.ID) + "_" + now.Format("200601021504")
	ev.Label = label
	r.Progress(0, 2, "Taking the snapshots")
	// Each server takes the snapshots of what is on it. One that can't be
	// reached leaves the others' snapshots be, and the schedule says why
	// it went without its own.
	taken := map[store.ID][]agent.Snapshot{}
	without := map[store.ID][]string{}
	var unprotected []string
	for _, server := range sortedServers(paths) {
		client, err := servers[server].client, servers[server].err
		var res agent.SnapshotResult
		if err == nil {
			res, err = agent.SnapshotPaths.Call(ctx, client, agent.SnapshotPathsInput{Paths: paths[server], Label: label}, agent.CallOptions{Owner: sch.ID})
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			why := m.said(err)
			failed = append(failed, serverName(ctx, svc, server)+": "+why)
			r.Log(slog.LevelError, "Couldn't take the snapshots of a server", "server", serverName(ctx, svc, server), "error", why)
			continue
		}
		taken[server], without[server] = onServer(res.Snapshots, server), res.Unprotected
		ev.Snapshots += len(res.Snapshots)
		unprotected = append(unprotected, res.Unprotected...)
	}
	if len(taken) == 0 {
		return fail(firstErr)
	}
	ev.Skipped = unprotected
	var points []Point
	for _, part := range parts {
		mounts, ok := taken[part.Server]
		if !ok {
			continue
		}
		id := SourceSnapshot + ":" + label + "_" + scopePart(part.Scope)
		if part.Server != "" {
			id += "_" + idPart(part.Server)
		}
		points = append(points, Point{
			ID: id, Source: SourceSnapshot, Time: now, Scope: part.Scope, Origin: sch.ID,
			Snapshot: label, Resources: part.points(false), Paths: part.Paths, Mounts: mounts, Server: part.Server,
			Unprotected: around(without[part.Server], part.allPaths(false)), Lacks: part.lacks(),
		})
	}
	if err := m.records().PutPoints(ctx, points); err != nil {
		return fail(err)
	}
	r.Progress(1, 2, "Deleting the snapshots the schedule no longer keeps")
	removed, err := m.expireSchedule(ctx, svc, sch)
	if err != nil {
		// The snapshots were taken. Those it no longer keeps on a server
		// that can't be reached go the next time.
		why := m.said(err)
		failed = append(failed, why)
		r.Log(slog.LevelError, "Couldn't delete the snapshots the schedule no longer keeps", "error", why)
	}
	ev.Removed = removed
	kept, err := m.scheduleLabels(ctx, sch.ID)
	if err != nil {
		return fail(err)
	}
	problem := strings.Join(failed, "; ")
	found(ctx, m, sch.ID, func(f *scheduleFacts) {
		f.Last, f.Tried, f.Error, f.Unprotected, f.Snapshots = now, now, problem, unprotected, len(kept)
	})
	if problem != "" {
		ev.Message = problem
		publish(ctx, svc, events.Event{Type: EventSnapshotFailed, Severity: events.SeverityError, Subject: sch.ID, Kind: Schedule.Name(), Scope: sch.Scope,
			Actor: job.Actor, Message: "The snapshot of " + sch.Spec.Name + " failed in part: " + problem}, ev)
	} else {
		publish(ctx, svc, events.Event{Type: EventSnapshotTaken, Severity: events.SeverityInfo, Subject: sch.ID, Kind: Schedule.Name(), Scope: sch.Scope,
			Actor: job.Actor, Message: "Snapshots of " + sch.Spec.Name + " were taken."}, ev)
	}
	r.Progress(2, 2, "Done")
	return ev, nil
}

// scopePart names a scope inside a restore point's ID.
func scopePart(scope store.Scope) string {
	if scope.Level == store.ScopeAccount {
		return idPart(scope.ID)
	}
	return "server"
}

// labelSet is one snapshot of a schedule: its label, when it was taken,
// and its points.
type labelSet struct {
	Label  string
	Time   time.Time
	Points []Point
}

// scheduleLabels lists a schedule's snapshots, newest first.
func (m *Module) scheduleLabels(ctx context.Context, schedule store.ID) ([]labelSet, error) {
	byLabel := map[string]*labelSet{}
	f := PointFilter{Source: SourceSnapshot, Origin: schedule, Limit: maxPage}
	for {
		page, next, err := m.records().Points(ctx, f)
		if err != nil {
			return nil, err
		}
		for _, p := range page {
			ls, ok := byLabel[p.Snapshot]
			if !ok {
				ls = &labelSet{Label: p.Snapshot, Time: p.Time}
				byLabel[p.Snapshot] = ls
			}
			ls.Points = append(ls.Points, p)
		}
		if next == "" {
			break
		}
		f.Cursor = next
	}
	out := make([]labelSet, 0, len(byLabel))
	for _, ls := range byLabel {
		out = append(out, *ls)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out, nil
}

// expireSchedule deletes the snapshots a schedule's retention no longer
// keeps, and their points.
func (m *Module) expireSchedule(ctx context.Context, svc *modules.Services, sch *store.Object[ScheduleSpec, ScheduleStatus]) (int, error) {
	sets, err := m.scheduleLabels(ctx, sch.ID)
	if err != nil {
		return 0, err
	}
	var all []dated
	for _, s := range sets {
		all = append(all, dated{ID: s.Label, Time: s.Time})
	}
	kept := keepOf(all, sch.Spec.Keep)
	removed := 0
	var errs []error
	for _, s := range sets {
		if kept[s.Label] {
			continue
		}
		if err := m.dropLabel(ctx, svc, s); err != nil {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// dropLabel deletes the snapshots of a label, and its points.
func (m *Module) dropLabel(ctx context.Context, svc *modules.Services, s labelSet) error {
	// Each server's restore points go with its snapshots, so one that
	// can't be reached keeps its own until it can.
	on := map[store.ID][]Point{}
	for _, p := range s.Points {
		on[p.Server] = append(on[p.Server], p)
	}
	var errs []error
	for _, server := range sortedServers(on) {
		var mounts []agent.Snapshot
		var ids []string
		for _, p := range on[server] {
			ids = append(ids, p.ID)
			mounts = append(mounts, p.Mounts...)
		}
		if err := m.dropMounts(ctx, svc, mounts, ""); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := m.records().DeletePoints(ctx, ids); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// dropMounts deletes snapshots on the servers they are on, and then the
// directories of their labels once those are empty. The snapshots of a
// server that left the cluster went with it; a server that can't be
// reached keeps them, which deleting them again once it can finishes,
// and holds back none of the others'.
func (m *Module) dropMounts(ctx context.Context, svc *modules.Services, mounts []agent.Snapshot, owner store.ID) error {
	by := mountsByServer(mounts)
	var names map[store.ID]string
	var errs []error
	for _, server := range sortedServers(by) {
		if server != "" {
			if names == nil {
				names = serverNames(ctx, svc)
			}
			if _, ok := names[server]; !ok {
				continue
			}
		}
		client, err := agentOn(ctx, svc, server)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var steps []agent.Step
		for _, mt := range by[server] {
			steps = append(steps, agent.DeleteSubvolume.Titled("Delete the snapshot of "+mt.Source, agent.SubvolumeInput{Path: mt.Path}))
		}
		if _, err := agent.Execute(ctx, client, steps, agent.CallOptions{Owner: owner}, nil); err != nil {
			errs = append(errs, err)
			continue
		}
		removeEmpty(ctx, client, snapshotDirs(by[server]), owner)
	}
	return errors.Join(errs...)
}

// dropPointDir deletes what describes a snapshot taken on request, with
// its dumps, on the server it was taken on; a server that left the cluster
// took them with it.
func (m *Module) dropPointDir(ctx context.Context, svc *modules.Services, p Point) error {
	if p.Server != "" {
		if _, ok := serverNames(ctx, svc)[p.Server]; !ok {
			return nil
		}
	}
	client, err := agentOn(ctx, svc, p.Server)
	if err != nil {
		return err
	}
	_, err = agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: pointDir(p.Snapshot), Recursive: true}, agent.CallOptions{})
	return err
}

// snapshotDirs are the directories of snapshots' labels.
func snapshotDirs(snaps []agent.Snapshot) []string {
	var dirs []string
	for _, s := range snaps {
		if dir := path.Dir(s.Path); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// expirePoints deletes the snapshots taken on request whose time came,
// with their dumps and points.
func (m *Module) expirePoints(ctx context.Context, svc *modules.Services) error {
	if err := m.syncRequests(ctx, svc); err != nil {
		return err
	}
	expired, err := m.records().Expired(ctx, m.clock())
	if err != nil {
		return err
	}
	// A point on a server that can't be reached stays until it can, and
	// holds back none of the others.
	var errs []error
	for _, p := range expired {
		if err := m.expirePoint(ctx, svc, p); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// expirePoint deletes a restore point past its time, with its snapshots.
func (m *Module) expirePoint(ctx context.Context, svc *modules.Services, p Point) error {
	// The snapshots of a change set go with it, as the change pipeline
	// deletes them; only the point is the module's.
	if p.Source != SourceChange {
		if err := m.dropMounts(ctx, svc, p.Mounts, ""); err != nil {
			return err
		}
	}
	if p.Source == SourceRequest {
		if err := m.dropPointDir(ctx, svc, p); err != nil {
			return err
		}
	}
	return m.records().DeletePoints(ctx, []string{p.ID})
}
