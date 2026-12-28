package backups

import (
	"context"
	"encoding/json"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's jobs keep what they find about a resource, such as when a
// destination was last backed up to or how a restore went, in the
// module's own table rather than in the resource's status, and then have
// the resource reconciled: its reconciler copies them into the status.
// The status has one writer that way, so a reconcile that read it before
// a job ended never takes back what the job found, and decisions, such as
// whether a backup is due or a restore still has to run, read the facts.

// destinationFacts are what backups, prunes and checks found of a
// destination. PruneTried and CheckTried are when one last started, which one
// that failed or was stopped waits from rather than starting again at once.
type destinationFacts struct {
	LastBackup time.Time    `json:"lastBackup,omitzero"`
	LastPrune  time.Time    `json:"lastPrune,omitzero"`
	PruneTried time.Time    `json:"pruneTried,omitzero"`
	SizeBytes  int64        `json:"sizeBytes,omitempty"`
	Snapshots  int          `json:"snapshots,omitempty"`
	MeasuredAt time.Time    `json:"measuredAt,omitzero"`
	Check      *TestSummary `json:"check,omitempty"`
	CheckTried time.Time    `json:"checkTried,omitzero"`
	Test       *TestSummary `json:"test,omitempty"`
}

func destinationFactsOf(st DestinationStatus) destinationFacts {
	return destinationFacts{LastBackup: st.LastBackup, LastPrune: st.LastPrune, SizeBytes: st.SizeBytes, Snapshots: st.Snapshots,
		MeasuredAt: st.MeasuredAt, Check: st.Check, Test: st.Test}
}

func (f destinationFacts) apply(st *DestinationStatus) {
	st.LastBackup, st.LastPrune, st.SizeBytes, st.Snapshots, st.MeasuredAt = f.LastBackup, f.LastPrune, f.SizeBytes, f.Snapshots, f.MeasuredAt
	st.Check, st.Test = f.Check, f.Test
}

// policyFacts are how a policy's backups went.
type policyFacts struct {
	Last        *RunSummary          `json:"last,omitempty"`
	LastSuccess time.Time            `json:"lastSuccess,omitzero"`
	Ran         map[string]time.Time `json:"ran,omitempty"`
	Job         store.ID             `json:"job,omitempty"`
}

func policyFactsOf(st PolicyStatus) policyFacts {
	return policyFacts{Last: st.Last, LastSuccess: st.LastSuccess, Ran: st.Ran, Job: st.Job}
}

func (f policyFacts) apply(st *PolicyStatus) {
	st.Last, st.LastSuccess, st.Ran, st.Job = f.Last, f.LastSuccess, f.Ran, f.Job
}

// scheduleFacts are what a schedule's snapshots did. Tried is when one
// last started, which a failing schedule waits from rather than trying
// again every minute.
type scheduleFacts struct {
	Last        time.Time `json:"last,omitzero"`
	Tried       time.Time `json:"tried,omitzero"`
	Snapshots   int       `json:"snapshots,omitempty"`
	Unprotected []string  `json:"unprotected,omitempty"`
	Error       string    `json:"error,omitempty"`
}

func scheduleFactsOf(st ScheduleStatus) scheduleFacts {
	return scheduleFacts{Last: st.Last, Snapshots: st.Snapshots, Unprotected: st.Unprotected, Error: st.Error}
}

func (f scheduleFacts) apply(st *ScheduleStatus) {
	st.Last, st.Snapshots, st.Unprotected, st.Error = f.Last, f.Snapshots, f.Unprotected, f.Error
}

// replicationFacts are how a replication's copies went: Subvolumes are
// the snapshots here the next copy is sent from, Dir is where the standby
// keeps the copies, and Tried is when a copy last started, as for
// schedules.
type replicationFacts struct {
	Last       time.Time      `json:"last,omitzero"`
	Tried      time.Time      `json:"tried,omitzero"`
	Sent       int64          `json:"sent,omitempty"`
	Error      string         `json:"error,omitempty"`
	Subvolumes []ReplicaState `json:"subvolumes,omitempty"`
	// Dir is where the standby keeps the copies from the panel's own
	// server, and Dirs those from other servers of the cluster, by server.
	Dir  string              `json:"dir,omitempty"`
	Dirs map[store.ID]string `json:"dirs,omitempty"`
}

// dirOf is where the standby keeps the copies from a server.
func (f replicationFacts) dirOf(server store.ID) string {
	if server == "" {
		return f.Dir
	}
	return f.Dirs[server]
}

// setDir records where the standby keeps the copies from a server.
func (f *replicationFacts) setDir(server store.ID, dir string) {
	if server == "" {
		f.Dir = dir
		return
	}
	if f.Dirs == nil {
		f.Dirs = map[store.ID]string{}
	}
	f.Dirs[server] = dir
}

// allDirs are every directory the standby keeps copies in.
func (f replicationFacts) allDirs() []string {
	var out []string
	if f.Dir != "" {
		out = append(out, f.Dir)
	}
	for _, server := range sortedServers(f.Dirs) {
		out = append(out, f.Dirs[server])
	}
	return out
}

func replicationFactsOf(st ReplicationStatus) replicationFacts {
	return replicationFacts{Last: st.Last, Sent: st.Sent, Error: st.Error, Subvolumes: st.Subvolumes}
}

func (f replicationFacts) apply(st *ReplicationStatus) {
	st.Last, st.Sent, st.Error, st.Subvolumes = f.Last, f.Sent, f.Error, f.Subvolumes
}

// restoreFacts are where a restore is. Job is the one job that restores,
// which claims the restore when it starts, so it never runs twice. LastJob is
// the one that tried it before, whose end says nothing about this try.
type restoreFacts struct {
	State    string    `json:"state,omitempty"`
	Job      store.ID  `json:"job,omitempty"`
	LastJob  store.ID  `json:"lastJob,omitempty"`
	Started  time.Time `json:"started,omitzero"`
	Finished time.Time `json:"finished,omitzero"`
	Files    int64     `json:"files,omitempty"`
	Bytes    int64     `json:"bytes,omitempty"`
	Snapshot string    `json:"snapshot,omitempty"`
	Lacking  []string  `json:"lacking,omitempty"`
	Kept     []string  `json:"kept,omitempty"`
	Error    string    `json:"error,omitempty"`
	// Stopped are the resources whose programs the restore stopped, or was
	// about to, to put files in the place of those they have open.
	Stopped []store.ID `json:"stopped,omitempty"`
	// Tries is how often the restore was tried, and Back are the pieces a
	// try that failed did put back, by name, which the next one leaves as
	// they are. Begun are the places on storage pools where one began to put
	// files, or that had none when a server that came back was looked at.
	Tries int      `json:"tries,omitempty"`
	Back  []string `json:"back,omitempty"`
	Begun []string `json:"begun,omitempty"`
	// Long says that it is one of the restores of a whole server that may
	// take hours, few of which go on at once and beside all others.
	Long bool `json:"long,omitempty"`
}

func restoreFactsOf(st RestoreStatus) restoreFacts {
	return restoreFacts{State: st.State, Job: st.Job, Started: st.Started, Finished: st.Finished, Files: st.Files, Bytes: st.Bytes,
		Snapshot: st.Snapshot, Lacking: st.Lacking, Kept: st.Kept, Error: st.Error}
}

func (f restoreFacts) apply(st *RestoreStatus) {
	st.State, st.Job, st.Started, st.Finished, st.Files, st.Bytes = f.State, f.Job, f.Started, f.Finished, f.Files, f.Bytes
	st.Snapshot, st.Lacking, st.Kept, st.Error = f.Snapshot, f.Lacking, f.Kept, f.Error
}

// archiveFacts are where an archive is, as restoreFacts are a restore's.
type archiveFacts struct {
	State     string    `json:"state,omitempty"`
	Job       store.ID  `json:"job,omitempty"`
	SizeBytes int64     `json:"sizeBytes,omitempty"`
	SHA256    string    `json:"sha256,omitempty"`
	Items     int       `json:"items,omitempty"`
	Made      time.Time `json:"made,omitzero"`
	Expires   time.Time `json:"expires,omitzero"`
	Skipped   []string  `json:"skipped,omitempty"`
	Error     string    `json:"error,omitempty"`
}

func archiveFactsOf(st ArchiveStatus) archiveFacts {
	return archiveFacts{State: st.State, Job: st.Job, SizeBytes: st.SizeBytes, SHA256: st.SHA256, Items: st.Items, Made: st.Made,
		Expires: st.Expires, Skipped: st.Skipped, Error: st.Error}
}

func (f archiveFacts) apply(st *ArchiveStatus) {
	st.State, st.Job, st.SizeBytes, st.SHA256, st.Items = f.State, f.Job, f.SizeBytes, f.SHA256, f.Items
	st.Made, st.Expires, st.Skipped, st.Error = f.Made, f.Expires, f.Skipped, f.Error
}

// due is when work every few minutes was last tried, for when it is next
// due: its last success, or its last try when that came after.
func due(last, tried time.Time) time.Time {
	if tried.After(last) {
		return tried
	}
	return last
}

// factsOf reads what jobs found about a resource, and whether any did.
func factsOf[F any](ctx context.Context, rec records, id store.ID) (F, bool, error) {
	var f F
	raw, err := rec.Facts(ctx, id)
	if err != nil || len(raw) == 0 {
		return f, false, err
	}
	return f, true, json.Unmarshal(raw, &f)
}

// factsOr reads what jobs found about a resource for a decision, such as
// whether work is due: what its status says when none did yet, or when
// they can't be read now.
func factsOr[F any](ctx context.Context, rec records, id store.ID, fallback F) F {
	f, ok, err := factsOf[F](ctx, rec, id)
	if err != nil || !ok {
		return fallback
	}
	return f
}

// updateFacts changes what jobs found about a resource in one write.
func updateFacts[F any](ctx context.Context, rec records, id store.ID, fn func(*F)) error {
	return rec.UpdateFacts(ctx, id, func(raw json.RawMessage) (json.RawMessage, error) {
		var f F
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &f); err != nil {
				return nil, err
			}
		}
		fn(&f)
		return json.Marshal(f)
	})
}

// currentFacts reads a resource's facts for its reconciler. A resource no
// job found anything about yet starts from what its status says, which
// before facts were kept was where jobs wrote.
func currentFacts[F any](ctx context.Context, rec records, id store.ID, seed F) (F, error) {
	f, ok, err := factsOf[F](ctx, rec, id)
	if err != nil || ok {
		return f, err
	}
	if err := rec.UpdateFacts(ctx, id, func(raw json.RawMessage) (json.RawMessage, error) {
		if len(raw) > 0 {
			return raw, nil
		}
		return json.Marshal(seed)
	}); err != nil {
		return f, err
	}
	f, _, err = factsOf[F](ctx, rec, id)
	return f, err
}

// found records what a job found about a resource and has the resource
// reconciled, which shows it in the status. A resource that is gone gets
// none; a job that outlived it has nothing left to say.
func found[F any](ctx context.Context, m *Module, id store.ID, fn func(*F)) {
	ctx = context.WithoutCancel(ctx)
	svc := m.services()
	if svc == nil {
		return
	}
	if _, err := svc.Store.Get(ctx, id); store.ErrNotFound.Is(err) {
		return
	}
	if err := updateFacts(ctx, m.records(), id, fn); err != nil {
		if svc.Log != nil {
			svc.Log.Warn("backups: recording what a job found", "resource", id, "error", err)
		}
		return
	}
	m.refresh(id, "a backup job found something about it")
}

// refresh has a resource reconciled again.
func (m *Module) refresh(id store.ID, reason string) {
	if svc := m.services(); svc != nil && svc.Modules != nil {
		svc.Modules.Enqueue(id, reason)
	}
}
