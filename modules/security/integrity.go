package security

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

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
// when there is none yet or someone accepted the changes; otherwise it
// compares them with the baseline and keeps what differs.
//
// Nothing changes the baseline without someone accepting it. Files that
// stop being watched, as when a folder is excluded, keep their place in it,
// so they are compared again once they are watched again; only files the
// baseline never covered join it on their own. A new key changes every
// digest, so until someone accepts a new baseline the checks compare
// everything but contents, and say so.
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
	if args.Baseline || !ok {
		files, paths, exclude := out.Files, obj.Spec.Paths, obj.Spec.Exclude
		if ok && base.KeyID == out.KeyID {
			// What isn't watched now stays as it was, to be compared once
			// it is again.
			files = append(slices.Clone(out.Files), unwatched(base.Files, obj.Spec.Paths, obj.Spec.Exclude)...)
			sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
			paths, exclude = covering(base.Paths, base.Exclude, obj.Spec.Paths, obj.Spec.Exclude)
		}
		b := Baseline{
			BaselineSummary: BaselineSummary{Taken: now, Files: len(files)},
			Integrity:       obj.ID, Paths: paths, Exclude: exclude, Files: files, Note: args.Note, KeyID: out.KeyID,
		}
		if ok {
			b.By = args.Actor
		}
		if err := m.putBaseline(ctx, b, now); err != nil {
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
	rekeyed := base.KeyID != out.KeyID
	prior := watched(base.Files, obj.Spec.Paths, obj.Spec.Exclude)
	current := out.Files
	if rekeyed {
		prior, current = withoutDigests(prior), withoutDigests(out.Files)
	}
	var changes []FileChange
	var fresh []FileHash
	for _, c := range compareFiles(prior, current) {
		if c.Change == "added" && !rekeyed && !watches(base.Paths, base.Exclude, c.Path) {
			// A file the baseline never covered, newly watched.
			fresh = append(fresh, *c.After)
			continue
		}
		changes = append(changes, c)
	}
	paths, exclude := covering(base.Paths, base.Exclude, obj.Spec.Paths, obj.Spec.Exclude)
	if !rekeyed && (len(fresh) > 0 || !slices.Equal(base.Paths, paths) || !slices.Equal(base.Exclude, exclude)) {
		base.Files = append(base.Files, fresh...)
		sort.Slice(base.Files, func(i, j int) bool { return base.Files[i].Path < base.Files[j].Path })
		base.Paths, base.Exclude, base.BaselineSummary.Files = paths, exclude, len(base.Files)
		if err := m.putBaseline(ctx, base, base.Taken); err != nil {
			return nil, err
		}
		m.writeIntegrityStatus(ctx, obj.ID, func(st *IntegrityStatus) {
			summary := base.BaselineSummary
			st.Baseline = &summary
		})
	}
	check := Check{
		CheckSummary: CheckSummary{At: now, Files: len(out.Files), Rekeyed: rekeyed, Digest: changesDigest(changes, rekeyed)},
		ID:           string(store.NewID("secchk")), Integrity: obj.ID,
	}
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
	if check.Changes == nil {
		check.Changes = []FileChange{}
	}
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
	news := !hadPrev || prev.Accepted || prev.Rekeyed != rekeyed || !sameChanges(prev.Changes, check.Changes)
	switch {
	case rekeyed && news:
		m.publish(ctx, events.Event{
			Type: EventIntegrityChanged, Severity: events.SeverityWarning, Subject: obj.ID, Kind: Integrity.Name(), Scope: obj.Scope, Job: job.ID,
			Message: fmt.Sprintf("The key system files are hashed with changed, so their contents can't be compared with the baseline until a new one is accepted; %d files differ otherwise", len(changes)),
		}, check.CheckSummary)
	case len(changes) > 0 && news:
		m.publish(ctx, events.Event{
			Type: EventIntegrityChanged, Severity: events.SeverityWarning, Subject: obj.ID, Kind: Integrity.Name(), Scope: obj.Scope, Job: job.ID,
			Message: fmt.Sprintf("%d system files changed, %d appeared and %d went since the baseline", check.Changed, check.Added, check.Removed),
		}, check.CheckSummary)
	}
	r.Progress(1, 1, fmt.Sprintf("%d files differ from the baseline", len(changes)))
	return check.CheckSummary, nil
}

// putBaseline keeps integrity monitoring's baseline.
func (m *Module) putBaseline(ctx context.Context, b Baseline, at time.Time) error {
	row, err := encodeRow(recBaseline, string(b.Integrity), "", "", string(b.Integrity), at, b)
	if err != nil {
		return err
	}
	return m.records().put(ctx, row)
}

// watches reports whether a check of these folders, leaving out what the
// patterns match, reads the file at p: it lies below one of them and
// neither it nor a folder on the way down is left out.
func watches(paths, exclude []string, p string) bool {
	for _, root := range paths {
		root = path.Clean(root)
		if p == root || !strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/") {
			continue
		}
		left := false
		for q := p; q != root && len(q) > len(root); q = path.Dir(q) {
			if excluded(root, q, exclude) {
				left = true
				break
			}
		}
		if !left {
			return true
		}
	}
	return false
}

// covering is what a baseline covers once these folders and patterns are
// watched. It never shrinks: the folders are those it covered and those
// watched now, and the patterns only those that left files out all along.
// So a file that appears where the baseline covered, while it was left
// out, is reported once it is watched again rather than taken in.
func covering(paths, exclude, nowPaths, nowExclude []string) ([]string, []string) {
	outPaths := slices.Clone(paths)
	for _, p := range nowPaths {
		if !slices.Contains(outPaths, p) {
			outPaths = append(outPaths, p)
		}
	}
	var outExclude []string
	for _, e := range exclude {
		if slices.Contains(nowExclude, e) {
			outExclude = append(outExclude, e)
		}
	}
	return outPaths, outExclude
}

// watched and unwatched split a baseline's files by whether the folders
// and patterns watched now cover them.
func watched(files []FileHash, paths, exclude []string) []FileHash {
	var out []FileHash
	for _, f := range files {
		if watches(paths, exclude, f.Path) {
			out = append(out, f)
		}
	}
	return out
}

func unwatched(files []FileHash, paths, exclude []string) []FileHash {
	var out []FileHash
	for _, f := range files {
		if !watches(paths, exclude, f.Path) {
			out = append(out, f)
		}
	}
	return out
}

// withoutDigests drops the digests, which a new key makes incomparable.
func withoutDigests(files []FileHash) []FileHash {
	out := make([]FileHash, len(files))
	for i, f := range files {
		f.Digest = ""
		out[i] = f
	}
	return out
}

// writeIntegrityStatus changes integrity monitoring's status as the store
// has it now, read in the write that changes it, so what a reconcile
// stored meanwhile stays.
func (m *Module) writeIntegrityStatus(ctx context.Context, id store.ID, change func(*IntegrityStatus)) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	now := m.clock()
	err := svc.Store.Write(ctx, store.WriteMeta{Actor: "system:security"}, func(tx store.Tx) error {
		cur, err := Integrity.Get(ctx, tx, id)
		if err != nil || cur.Deleted() {
			return err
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
		if next := cur.Spec.Schedule.due(at, cur.Spec.Hour, now); !next.IsZero() {
			st.Next = &next
		}
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, raw)
	})
	if err != nil && !store.ErrNotFound.Is(err) {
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
			if b.Digest != f.Digest && b.Digest != "" && f.Digest != "" {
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

// changesDigest names a check's changes: each file, how it differs and what
// it holds now, so the attention inbox shows changes again once they
// differ, however they count.
func changesDigest(changes []FileChange, rekeyed bool) string {
	h := sha256.New()
	if rekeyed {
		h.Write([]byte("rekeyed\n"))
	}
	for _, c := range changes {
		fmt.Fprintf(h, "%s\x00%s\x00%s", c.Path, c.Change, strings.Join(c.What, ","))
		if a := c.After; a != nil {
			fmt.Fprintf(h, "\x00%s\x00%s\x00%o\x00%d\x00%d\x00%s", a.Type, a.Digest, a.Mode, a.UID, a.GID, a.Target)
		}
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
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
