package backups

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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

// replicaDir is where a standby keeps the copies from a server.
func replicaDir(from string) string { return ReplicasDir + "/" + from }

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
	sent, states, err := m.replicate(ctx, svc, rp, r)
	now := m.clock()
	ev := ReplicaEvent{Replication: rp.Spec.Name, Sent: sent}
	if err != nil {
		msg := i18n.From(err).Message
		ev.Message = msg
		_ = updateStatus(context.WithoutCancel(ctx), svc.Store, rp.ID, Replication, func(st *ReplicationStatus) { st.Error = msg })
		publish(context.WithoutCancel(ctx), svc, events.Event{Type: EventReplicaFailed, Severity: events.SeverityError, Subject: rp.ID, Kind: Replication.Name(),
			Scope: rp.Scope, Actor: job.Actor, Message: "The copy of " + rp.Spec.Name + " to its standby failed: " + msg}, ev)
		return nil, err
	}
	_ = updateStatus(ctx, svc.Store, rp.ID, Replication, func(st *ReplicationStatus) {
		st.Last, st.Sent, st.Error, st.Subvolumes = now, sent, "", states
		st.Next = nextEvery(string(rp.ID), rp.Spec.Every, now, now)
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
	if svc := m.services(); svc != nil {
		_ = updateStatus(ctx, svc.Store, args.Replication, Replication, func(st *ReplicationStatus) { st.Error = "The copy was canceled before it started." })
	}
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
	snaps.Snapshots = slices.DeleteFunc(snaps.Snapshots, func(s agent.Snapshot) bool { return agent.CheckRead(s.Path) != nil })
	if len(snaps.Snapshots) == 0 {
		return 0, nil, ErrNothing.New("what", "replication")
	}
	host := hostnameOf(ctx, svc)
	dest := replicaDir(host) + "/" + stamp
	if _, err := agent.EnsureDir.Call(ctx, remote, agent.EnsureDirInput{Path: dest, Mode: 0o700, Parents: true}, agent.CallOptions{Owner: rp.ID}); err != nil {
		return 0, nil, err
	}
	var sent int64
	var states []ReplicaState
	limit := int64(rp.Spec.UploadKiB) << 10
	for i, s := range snaps.Snapshots {
		r.Progress(int64(i), int64(len(snaps.Snapshots)), "Sending "+s.Source)
		parent := ""
		for _, prev := range rp.Status.Subvolumes {
			if prev.Source == s.Source && prev.Copy != "" {
				parent = prev.Copy
			}
		}
		if parent != "" {
			if _, err := agent.StatPath.Call(ctx, svc.Agent, agent.PathInput{Path: parent}, agent.CallOptions{}); err != nil {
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
			_, _ = agent.DeleteSubvolume.Call(context.WithoutCancel(ctx), svc.Agent, agent.SubvolumeInput{Path: s.Path}, agent.CallOptions{})
			return sent, nil, err
		}
		sent += counted.n
		states = append(states, ReplicaState{Source: s.Source, Copy: s.Path, Taken: now})
	}
	r.Progress(1, 3, "Deleting what the next copy no longer needs")
	// Here only the newest snapshot of each subvolume stays, to send the
	// next copy from.
	for _, prev := range rp.Status.Subvolumes {
		if prev.Copy != "" && !slices.ContainsFunc(states, func(st ReplicaState) bool { return st.Copy == prev.Copy }) {
			_, _ = agent.DeleteSubvolume.Call(ctx, svc.Agent, agent.SubvolumeInput{Path: prev.Copy}, agent.CallOptions{Owner: rp.ID})
		}
	}
	r.Progress(2, 3, "Keeping as many copies on the standby as the replication says")
	if err := pruneReplicas(ctx, remote, replicaDir(host), rp.Spec.Keep, rp.ID); err != nil {
		return sent, states, err
	}
	r.Progress(3, 3, "Done")
	return sent, states, nil
}

// pruneReplicas deletes the oldest copies on a standby past keep.
func pruneReplicas(ctx context.Context, remote agent.Client, dir string, keep int, owner store.ID) error {
	if keep <= 0 {
		keep = 3
	}
	list, err := agent.ListDir.Call(ctx, remote, agent.PathInput{Path: dir}, agent.CallOptions{Owner: owner})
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
		old := runs[0]
		runs = runs[1:]
		subs, err := agent.ListDir.Call(ctx, remote, agent.PathInput{Path: old}, agent.CallOptions{Owner: owner})
		if err != nil {
			return err
		}
		for _, s := range subs.Entries {
			if _, err := agent.DeleteSubvolume.Call(ctx, remote, agent.SubvolumeInput{Path: s.Path}, agent.CallOptions{Owner: owner}); err != nil {
				return err
			}
		}
		if _, err := agent.RemovePath.Call(ctx, remote, agent.RemovePathInput{Path: old, Recursive: true}, agent.CallOptions{Owner: owner}); err != nil {
			return err
		}
	}
	return nil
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
