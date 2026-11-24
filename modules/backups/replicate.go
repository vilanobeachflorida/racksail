package backups

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Replication keeps a standby server's copy of this server's subvolumes:
// each copy takes read-only snapshots here and sends the standby only what
// changed since the snapshot it has, with Btrfs send and receive, through
// the panel, which reaches both agents over their mutual TLS. Here the
// last snapshot stays, to send the next copy from; the standby keeps as
// many copies as the replication says, each in a directory of its own.

// replicateArgs are what a copy job copies.
type replicateArgs struct {
	Replication store.ID `json:"replication"`
}

// enqueueReplicate starts a copy to a standby.
func (m *Module) enqueueReplicate(ctx context.Context, svc *modules.Services, rp *store.Object[ReplicationSpec, ReplicationStatus], actor *auth.Actor) (*jobs.Job, error) {
	if j, ok := running(ctx, svc.Jobs, jobReplicate, rp.ID); ok {
		return j, nil
	}
	if actor == nil {
		actor = systemActor()
	}
	return svc.Jobs.Enqueue(ctx, jobReplicate, replicateArgs{Replication: rp.ID}, jobs.Options{Title: "Copy " + rp.Spec.Name + " to its standby", Actor: actor, Resource: rp.ID})
}

// standby finds the server copies go to among the cluster's: another
// server than the panel's own, which has the empty ID.
func standby(ctx context.Context, servers capabilities.ClusterServers, rd store.Reader, id store.ID) (capabilities.ClusterServer, error) {
	if id == "" {
		return capabilities.ClusterServer{}, ErrSameServer.New()
	}
	list, err := servers.Servers(ctx, rd)
	if err != nil {
		return capabilities.ClusterServer{}, err
	}
	for _, s := range list {
		if s.ID == id {
			return s, nil
		}
	}
	return capabilities.ClusterServer{}, ErrNoStandby.New("server", string(id))
}

// replicaDir is where a standby keeps a replication's copies from a
// server, one directory per copy.
func replicaDir(from string, replication store.ID) string {
	return ReplicasDir + "/" + from + "/" + idPart(replication)
}

// runReplicate makes one copy to a standby.
func (m *Module) runReplicate(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args replicateArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("the backups module isn't started")
	}
	rp, err := Replication.Get(ctx, svc.Store, args.Replication)
	if err != nil {
		return nil, err
	}
	release, err := m.acquire(ctx, r, "replication:"+string(rp.ID))
	if err != nil {
		return nil, err
	}
	defer release()
	started := m.clock()
	sent, states, err := m.replicate(ctx, svc, rp, r)
	now := m.clock()
	ev := ReplicaEvent{Replication: rp.Spec.Name, Sent: sent}
	if err != nil {
		msg := i18n.From(err).Message
		ev.Message = msg
		found(ctx, m, rp.ID, func(f *replicationFacts) { f.Error, f.Tried = msg, started })
		publish(context.WithoutCancel(ctx), svc, events.Event{Type: EventReplicaFailed, Severity: events.SeverityError, Subject: rp.ID, Kind: Replication.Name(),
			Scope: rp.Scope, Actor: job.Actor, Message: "The copy of " + rp.Spec.Name + " to its standby failed: " + msg}, ev)
		return nil, err
	}
	found(ctx, m, rp.ID, func(f *replicationFacts) {
		f.Last, f.Tried, f.Sent, f.Error, f.Subvolumes = now, started, sent, "", states
	})
	publish(ctx, svc, events.Event{Type: EventReplicaSent, Severity: events.SeverityInfo, Subject: rp.ID, Kind: Replication.Name(), Scope: rp.Scope,
		Actor: job.Actor, Message: "A copy of " + rp.Spec.Name + " went to its standby."}, ev)
	return ev, nil
}

// replicateEnded records a copy that never ran.
func (m *Module) replicateEnded(ctx context.Context, job *jobs.Job) {
	if job.State == jobs.StateSucceeded || job.StartedAt != nil {
		return
	}
	var args replicateArgs
	if json.Unmarshal(job.Args, &args) != nil {
		return
	}
	found(ctx, m, args.Replication, func(f *replicationFacts) { f.Error = "The copy was canceled before it started." })
}

// replicate sends what changed since the last copy of each subvolume to
// the standby, and keeps the copies its retention says.
func (m *Module) replicate(ctx context.Context, svc *modules.Services, rp *store.Object[ReplicationSpec, ReplicationStatus], r jobs.Reporter) (int64, []ReplicaState, error) {
	servers, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return 0, nil, ErrNoServers.New()
	}
	target, err := standby(ctx, servers, svc.Store, rp.Spec.To)
	if err != nil {
		return 0, nil, err
	}
	remote, err := servers.Agent(ctx, target.ID)
	if err != nil {
		return 0, nil, err
	}
	from, ok := svc.Agent.(agent.Streamer)
	to, ok2 := remote.(agent.Streamer)
	if !ok || !ok2 {
		return 0, nil, errors.New("the agents can't stream snapshots here")
	}
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return 0, nil, err
	}
	work, err := resolver{rd: svc.Store, kinds: svc.Kinds, data: data}.resolve(ctx, rp.Spec.Target)
	if err != nil {
		return 0, nil, err
	}
	logLeftOut(r, leaveOut(ctx, svc, work))
	prev, _, err := factsOf[replicationFacts](ctx, m.records(), rp.ID)
	if err != nil {
		return 0, nil, err
	}
	var paths []string
	for _, w := range work {
		paths = append(paths, w.allPaths(false)...)
	}
	paths = dedupe(paths)
	if len(paths) == 0 {
		return 0, nil, ErrNothing.New("what", "replication")
	}
	now := m.clock()
	stamp := now.Format("20060102T150405")
	label := labelReplica + idPart(rp.ID) + "_" + strings.ToLower(stamp)
	r.Progress(0, 3, "Taking the snapshots to copy")
	snaps, err := agent.SnapshotPaths.Call(ctx, svc.Agent, agent.SnapshotPathsInput{Paths: paths, Label: label}, agent.CallOptions{Owner: rp.ID})
	if err != nil {
		return 0, nil, err
	}
	// Snapshots of the system's own subvolumes can't be sent, so they go
	// at once rather than pin what the system holds.
	var sealed []agent.Snapshot
	snaps.Snapshots = slices.DeleteFunc(snaps.Snapshots, func(s agent.Snapshot) bool {
		if agent.CheckRead(s.Path) != nil {
			sealed = append(sealed, s)
			return true
		}
		return false
	})
	dropSnapshots(ctx, svc.Agent, sealed, rp.ID)
	if len(snaps.Snapshots) == 0 {
		return 0, nil, ErrNothing.New("what", "replication")
	}
	base := prev.Dir
	if base == "" {
		base = replicaDir(hostnameOf(ctx, svc), rp.ID)
	}
	// Until the standby has the copy, it is where the next copy goes from.
	found(ctx, m, rp.ID, func(f *replicationFacts) { f.Dir = base })
	dest := base + "/" + stamp
	if _, err := agent.EnsureDir.Call(ctx, remote, agent.EnsureDirInput{Path: dest, Mode: 0o700, Parents: true}, agent.CallOptions{Owner: rp.ID}); err != nil {
		return 0, nil, err
	}
	var sent int64
	var states []ReplicaState
	limit := int64(rp.Spec.UploadKiB) << 10
	for i, s := range snaps.Snapshots {
		r.Progress(int64(i), int64(len(snaps.Snapshots)), "Sending "+s.Source)
		parent := ""
		for _, p := range prev.Subvolumes {
			if p.Source == s.Source && p.Copy != "" {
				parent = p.Copy
			}
		}
		if parent != "" {
			if st, err := agent.StatPath.Call(ctx, svc.Agent, agent.PathInput{Path: parent}, agent.CallOptions{}); err != nil || !st.Exists {
				parent = ""
			}
		}
		pr, pw := io.Pipe()
		counted := &countingReader{r: throttled(ctx, pr, limit)}
		go func() {
			pw.CloseWithError(from.SendSnapshot(ctx, agent.SnapshotStreamInput{Snapshot: s.Path, Parent: parent}, pw))
		}()
		err := to.ReceiveSnapshot(ctx, dest, counted)
		pr.CloseWithError(err)
		if err != nil {
			// The copy goes, here and what the standby received of it;
			// the last copy's snapshots stay to send the next from.
			dropSnapshots(context.WithoutCancel(ctx), svc.Agent, snaps.Snapshots, rp.ID)
			_ = dropCopy(context.WithoutCancel(ctx), remote, dest, rp.ID)
			return sent, nil, err
		}
		sent += counted.n
		states = append(states, ReplicaState{Source: s.Source, Copy: s.Path, Taken: now})
	}
	r.Progress(1, 3, "Deleting what the next copy no longer needs")
	// Here only the newest snapshot of each subvolume stays, to send the
	// next copy from.
	var old []agent.Snapshot
	for _, p := range prev.Subvolumes {
		if p.Copy != "" && !slices.ContainsFunc(states, func(st ReplicaState) bool { return st.Copy == p.Copy }) {
			old = append(old, agent.Snapshot{Source: p.Source, Path: p.Copy})
		}
	}
	dropSnapshots(ctx, svc.Agent, old, rp.ID)
	r.Progress(2, 3, "Keeping as many copies on the standby as the replication says")
	keep := rp.Spec.Keep
	if keep <= 0 {
		keep = 3
	}
	if err := pruneReplicas(ctx, remote, base, keep, rp.ID); err != nil {
		return sent, states, err
	}
	r.Progress(3, 3, "Done")
	return sent, states, nil
}

// dropSnapshots deletes snapshots and then the directories of their labels
// once those are empty. A snapshot that can't be deleted only costs space
// until the next try.
func dropSnapshots(ctx context.Context, client agent.Client, snaps []agent.Snapshot, owner store.ID) {
	var dirs []string
	for _, s := range snaps {
		if _, err := agent.DeleteSubvolume.Call(ctx, client, agent.SubvolumeInput{Path: s.Path}, agent.CallOptions{Owner: owner}); err != nil {
			continue
		}
		if dir := path.Dir(s.Path); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	removeEmpty(ctx, client, dirs, owner)
}

// removeEmpty removes the directories that are empty, such as those of
// snapshots' labels once their snapshots are gone, and leaves the others.
func removeEmpty(ctx context.Context, client agent.Client, dirs []string, owner store.ID) {
	for _, dir := range dirs {
		_, _ = agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: dir}, agent.CallOptions{Owner: owner})
	}
}

// pruneReplicas deletes the oldest copies on a standby past keep, every
// copy and the directory that held them when keep is zero.
func pruneReplicas(ctx context.Context, remote agent.Client, dir string, keep int, owner store.ID) error {
	list, err := agent.ListDir.Call(ctx, remote, agent.PathInput{Path: dir}, agent.CallOptions{Owner: owner})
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
		if err := dropCopy(ctx, remote, runs[0], owner); err != nil {
			return err
		}
		runs = runs[1:]
	}
	if keep == 0 {
		_, err := agent.RemovePath.Call(ctx, remote, agent.RemovePathInput{Path: dir, Recursive: true}, agent.CallOptions{Owner: owner})
		return err
	}
	return nil
}

// dropCopy deletes one copy on a standby: the subvolumes it received, and
// its directory.
func dropCopy(ctx context.Context, remote agent.Client, dir string, owner store.ID) error {
	subs, err := agent.ListDir.Call(ctx, remote, agent.PathInput{Path: dir}, agent.CallOptions{Owner: owner})
	if errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, s := range subs.Entries {
		if !s.IsDir() {
			continue
		}
		if _, err := agent.DeleteSubvolume.Call(ctx, remote, agent.SubvolumeInput{Path: s.Path}, agent.CallOptions{Owner: owner}); err != nil {
			return err
		}
	}
	_, err = agent.RemovePath.Call(ctx, remote, agent.RemovePathInput{Path: dir, Recursive: true}, agent.CallOptions{Owner: owner})
	return err
}

// dropReplicas deletes a replication's copies on its standby. A standby
// that left the cluster, or a cluster that can't be reached any more,
// keeps them: nothing here reaches them, and its own people decide.
func (m *Module) dropReplicas(ctx context.Context, svc *modules.Services, rp *store.Object[ReplicationSpec, ReplicationStatus]) error {
	f, _, err := factsOf[replicationFacts](ctx, m.records(), rp.ID)
	if err != nil || f.Dir == "" {
		return err
	}
	servers, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	target, err := standby(ctx, servers, svc.Store, rp.Spec.To)
	if ErrNoStandby.Is(err) || ErrSameServer.Is(err) {
		return nil
	}
	if err != nil {
		return err
	}
	remote, err := servers.Agent(ctx, target.ID)
	if err != nil {
		return err
	}
	return pruneReplicas(ctx, remote, f.Dir, 0, rp.ID)
}

// throttled reads from r at most limit bytes a second; without a limit
// it is r.
func throttled(ctx context.Context, r io.Reader, limit int64) io.Reader {
	if limit <= 0 {
		return r
	}
	return &throttle{ctx: ctx, r: r, limit: limit, start: time.Now()}
}

type throttle struct {
	ctx   context.Context
	r     io.Reader
	limit int64
	read  int64
	start time.Time
}

func (t *throttle) Read(p []byte) (int, error) {
	if int64(len(p)) > t.limit {
		p = p[:t.limit]
	}
	n, err := t.r.Read(p)
	t.read += int64(n)
	if due := time.Duration(float64(t.read) / float64(t.limit) * float64(time.Second)); due > time.Since(t.start) {
		select {
		case <-t.ctx.Done():
			return n, t.ctx.Err()
		case <-time.After(due - time.Since(t.start)):
		}
	}
	return n, err
}
