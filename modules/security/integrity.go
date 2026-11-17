package security

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// integrityArgs is what integrity monitoring's job is given.
type integrityArgs struct {
	Integrity store.ID `json:"integrity"`
	// Baseline records a new baseline instead of checking against it.
	Baseline bool   `json:"baseline,omitempty"`
	Note     string `json:"note,omitempty"`
	Actor    string `json:"actor,omitempty"`
}

// maxKeptChanges bounds the changes one check keeps, so a check after a
// large upgrade stays readable; its counts stay whole.
const maxKeptChanges = 5000

// enqueueIntegrity starts a check, or the recording of a new baseline.
func (m *Module) enqueueIntegrity(ctx context.Context, scope store.Scope, args integrityArgs) (store.ID, error) {
	svc := m.services()
	if svc == nil || svc.Jobs == nil {
		return "", i18n.ErrUnavailable.New("what", "File integrity monitoring")
	}
	if err := m.handleJobs(svc); err != nil {
		return "", err
	}
	// The same work already waiting or running isn't started twice.
	for _, state := range []jobs.State{jobs.StateQueued, jobs.StateRunning} {
		list, _, err := svc.Jobs.List(ctx, jobs.Filter{Type: jobIntegrity, State: state, Resource: args.Integrity, Limit: 20})
		if err != nil {
			return "", err
		}
		for _, j := range list {
			var other integrityArgs
			if json.Unmarshal(j.Args, &other) == nil && other.Baseline == args.Baseline {
				return j.ID, nil
			}
		}
	}
	title := "Check system files against the baseline"
	if args.Baseline {
		title = "Record a new baseline of system files"
	}
	job, err := svc.Jobs.Enqueue(ctx, jobIntegrity, args, jobs.Options{Title: title, Actor: actorFor(ctx), Scope: scope, Resource: args.Integrity})
	if err != nil {
		return "", err
	}
	return job.ID, nil
}

// baselineOf returns integrity monitoring's baseline.
func (m *Module) baselineOf(ctx context.Context, id store.ID) (Baseline, bool) {
	row, err := m.records().get(ctx, recBaseline, string(id))
	if err != nil {
		return Baseline{}, false
	}
	var b Baseline
	if json.Unmarshal(row.Doc, &b) != nil {
		return Baseline{}, false
	}
	return b, true
}

// checkOf returns integrity monitoring's last check.
func (m *Module) checkOf(ctx context.Context, id store.ID) (Check, bool) {
	row, err := m.records().get(ctx, recCheck, string(id))
	if err != nil {
		return Check{}, false
	}
	var c Check
	if json.Unmarshal(row.Doc, &c) != nil {
		return Check{}, false
	}
	return c, true
}

// forgetIntegrity drops the baseline and the last check once integrity
// monitoring is deleted.
func (m *Module) forgetIntegrity(ctx context.Context, id store.ID) {
	_ = m.records().remove(ctx, recBaseline, string(id))
	_ = m.records().remove(ctx, recCheck, string(id))
}

// runIntegrity hashes the watched files and records them as the baseline
// when there is none yet, when the watched folders changed, or when
// someone accepted the changes; otherwise it compares them with the
// baseline and keeps what differs.
func (m *Module) runIntegrity(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args integrityArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Agent == nil {
		return nil, i18n.ErrUnavailable.New("what", "File integrity monitoring")
	}
	obj, err := Integrity.Get(ctx, svc.Store, args.Integrity)
	if err != nil {
		return nil, err
	}
	if obj.Deleted() {
		return nil, ErrNotFound.New("what", "File integrity monitoring")
	}
	m.mu.Lock()
	m.running["integrity"] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.running, "integrity")
		m.mu.Unlock()
	}()
	r.Progress(0, 1, "Reading the watched files")
	out, err := HashFiles.Call(ctx, svc.Agent, HashInput{Paths: obj.Spec.Paths, Exclude: obj.Spec.Exclude}, agent.CallOptions{Owner: obj.ID})
	now := m.clock()
	if err != nil {
		m.writeIntegrityStatus(ctx, obj.ID, func(st *IntegrityStatus) {
			st.Last = &CheckSummary{At: now, Failed: true, Message: err.Error()}
		})
		return nil, err
	}
	if out.Truncated {
		r.Log(0, fmt.Sprintf("the watched folders hold more than %d files; the rest are left out", maxHashedFiles))
	}
	base, ok := m.baselineOf(ctx, obj.ID)
	// A new key changes every digest, so it means a new baseline rather
	// than every file reported changed.
	rekeyed := ok && base.KeyID != out.KeyID
	if args.Baseline || !ok || rekeyed || !slices.Equal(base.Paths, obj.Spec.Paths) || !slices.Equal(base.Exclude, obj.Spec.Exclude) {
		note := args.Note
		if rekeyed && !args.Baseline {
			note = "The key the files are hashed with changed"
		}
		b := Baseline{
			BaselineSummary: BaselineSummary{Taken: now, Files: len(out.Files)},
			Integrity:       obj.ID, Paths: obj.Spec.Paths, Exclude: obj.Spec.Exclude, Files: out.Files, Note: note, KeyID: out.KeyID,
		}
		if ok {
			b.By = args.Actor
		}
		row, err := encodeRow(recBaseline, string(obj.ID), "", "", string(obj.ID), now, b)
		if err != nil {
			return nil, err
		}
		if err := m.records().put(ctx, row); err != nil {
			return nil, err
		}
		if c, ok := m.checkOf(ctx, obj.ID); ok && args.Baseline {
			c.Accepted = true
			if row, err := encodeRow(recCheck, string(obj.ID), "", "accepted", string(obj.ID), c.At, c); err == nil {
				_ = m.records().put(ctx, row)
			}
		}
		m.writeIntegrityStatus(ctx, obj.ID, func(st *IntegrityStatus) {
			summary := b.BaselineSummary
			st.Baseline = &summary
			if st.Last != nil && args.Baseline {
				st.Last.Accepted = true
			}
		})
		r.Progress(1, 1, fmt.Sprintf("Recorded a baseline of %d files", len(out.Files)))
		return b.BaselineSummary, nil
	}
	changes := compareFiles(base.Files, out.Files)
	check := Check{CheckSummary: CheckSummary{At: now, Files: len(out.Files)}, ID: string(store.NewID("secchk")), Integrity: obj.ID}
	for _, c := range changes {
		switch c.Change {
		case "changed":
			check.Changed++
		case "added":
			check.Added++
		case "removed":
			check.Removed++
		}
	}
	check.Changes = changes[:min(len(changes), maxKeptChanges)]
	prev, hadPrev := m.checkOf(ctx, obj.ID)
	row, err := encodeRow(recCheck, string(obj.ID), "", "", string(obj.ID), now, check)
	if err != nil {
		return nil, err
	}
	if err := m.records().put(ctx, row); err != nil {
		return nil, err
	}
	m.writeIntegrityStatus(ctx, obj.ID, func(st *IntegrityStatus) {
		summary := check.CheckSummary
		st.Last = &summary
	})
	m.counts.set("integrity_changes", float64(len(changes)))
	if len(changes) > 0 && (!hadPrev || prev.Accepted || !sameChanges(prev.Changes, check.Changes)) {
		m.publish(ctx, events.Event{
			Type: EventIntegrityChanged, Severity: events.SeverityWarning, Subject: obj.ID, Kind: Integrity.Name(), Scope: obj.Scope, Job: job.ID,
			Message: fmt.Sprintf("%d system files changed, %d appeared and %d went since the baseline", check.Changed, check.Added, check.Removed),
		}, check.CheckSummary)
	}
	r.Progress(1, 1, fmt.Sprintf("%d files differ from the baseline", len(changes)))
	return check.CheckSummary, nil
}

// writeIntegrityStatus changes integrity monitoring's status as the store
// has it now.
func (m *Module) writeIntegrityStatus(ctx context.Context, id store.ID, change func(*IntegrityStatus)) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	cur, err := Integrity.Get(ctx, svc.Store, id)
	if err != nil || cur.Deleted() {
		return
	}
	st := cur.Status
	change(&st)
	var last = st.Baseline
	st.Next = nil
	at := cur.CreatedAt
	if st.Last != nil {
		at = st.Last.At
	} else if last != nil {
		at = last.Taken
	}
	if next := cur.Spec.Schedule.due(at, cur.Spec.Hour, m.clock()); !next.IsZero() {
		st.Next = &next
	}
	if err := store.SetStatus(ctx, svc.Store, id, st); err != nil {
		m.log().Warn("writing integrity monitoring's status", "error", err)
	}
}

// compareFiles lists how the files now differ from the baseline, by path.
func compareFiles(before, after []FileHash) []FileChange {
	old := make(map[string]FileHash, len(before))
	for _, f := range before {
		old[f.Path] = f
	}
	var out []FileChange
	for _, f := range after {
		b, ok := old[f.Path]
		if !ok {
			a := f
			out = append(out, FileChange{Path: f.Path, Change: "added", After: &a})
			continue
		}
		delete(old, f.Path)
		var what []string
		if b.Type != f.Type {
			what = append(what, "type")
		} else {
			if b.Digest != f.Digest {
				what = append(what, "contents")
			}
			if b.Mode != f.Mode {
				what = append(what, "mode")
			}
			if b.UID != f.UID || b.GID != f.GID {
				what = append(what, "owner")
			}
			if b.Target != f.Target {
				what = append(what, "target")
			}
		}
		if len(what) > 0 {
			bb, a := b, f
			out = append(out, FileChange{Path: f.Path, Change: "changed", What: what, Before: &bb, After: &a})
		}
	}
	for _, b := range old {
		bb := b
		out = append(out, FileChange{Path: b.Path, Change: "removed", Before: &bb})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// sameChanges reports whether two checks found the same, so a check that
// finds nothing new doesn't announce it again.
func sameChanges(a, b []FileChange) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Path != b[i].Path || a[i].Change != b[i].Change || !slices.Equal(a[i].What, b[i].What) {
			return false
		}
	}
	return true
}
