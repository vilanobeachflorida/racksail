package changeset

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// failedHalfway submits a page that fails to be written and a gate after
// it, and waits for the change set to fail at the page: a retry writes the
// page and then waits at the gate.
func failedHalfway(t *testing.T, e *env, gateName string) *ChangeSet {
	t.Helper()
	e.sim.FailNext("files.write", pagesDir+"/"+gateName+".html", errors.New("disk full"))
	cs, err := e.engine.Submit(context.Background(), Request{Actor: e.owner, Changes: []Change{
		e.createPage(pageSpec{Path: gateName + ".html", Content: "x"}),
		e.create("test.gate", gateSpec{Name: gateName}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if failed := e.wait(t, cs); failed.State != StateFailed || failed.Changes[1].State != "" {
		t.Fatalf("the change set = %+v", failed)
	}
	return cs
}

// An undo and a retry of the same change set don't both go ahead: while an
// undo is being planned, the change set isn't carried out again, so it ends
// undone with nothing of it left, rather than applied by the retry after
// its undo.
func TestUndoKeepsRetriesOff(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Retention{}, nil)
	open := gate(t, "undone")
	cs := failedHalfway(t, e, "undone")

	var once sync.Once
	var retryErr error
	var retry *jobs.Job
	e.hooks.during = func(ctx context.Context, point string) {
		once.Do(func() {
			retry, retryErr = e.jobs.Retry(ctx, cs.Job, jobs.RetryOptions{})
			if retryErr != nil {
				return
			}
			// Without anything to stop it, the retry gets as far as the
			// gate before the undo goes on.
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if got, _ := e.engine.Get(ctx, cs.ID); got.State == StateApplying && got.Changes[1].State == ChangeStarted {
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
	undo, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: cs.ID})
	e.hooks.during = nil
	open()
	if retry != nil {
		e.jobs.Wait(ctx, retry.ID)
	}
	if err != nil {
		t.Fatalf("the undo: %v", err)
	}
	if !errors.Is(retryErr, ErrUndoing) {
		t.Errorf("a retry while the change set is being undone: %v", retryErr)
	}
	if got := e.wait(t, undo); got.State != StateApplied {
		t.Errorf("the undo = %+v", got)
	}
	if got, _ := e.engine.Get(ctx, cs.ID); got.State != StateUndone {
		t.Errorf("the change set it undid = %+v", got)
	}
	for _, c := range cs.Changes {
		if _, err := e.store.Get(ctx, c.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s is still there: %v", c.ID, err)
		}
	}
	if e.file(pagesDir+"/undone.html") != "" {
		t.Error("the page is on the machine")
	}

	// A job queued as a retry before the undo began doesn't take the
	// change set either while the undo has it.
	open2 := gate(t, "claimed")
	other := failedHalfway(t, e, "claimed")
	defer open2()
	if !e.engine.claimSet(other.ID) {
		t.Fatal("the change set is claimed already")
	}
	_, err = e.engine.claim(ctx, other.ID, &jobs.Job{ID: store.NewID("job"), RetryOf: other.Job})
	e.engine.release(other.ID)
	if !errors.Is(err, ErrUndoing) {
		t.Errorf("a retry's job taking a change set being undone: %v", err)
	}
}

// storageMode is one of the two ways the engine keeps what it writes: in
// the panel database, in one transaction, or with each write committing on
// its own.
type storageMode struct {
	name string
	db   bool
}

var storageModes = []storageMode{{"in the panel database", true}, {"with separate writes", false}}

func (m storageMode) env(t *testing.T) *env {
	t.Helper()
	if m.db {
		return buildEnv(t, envConfig{db: openDB(t)})
	}
	return newEnv(t, Retention{}, nil)
}

// An undo that finds the change set it undoes being carried out again,
// by a retry that took it before the undo could, doesn't go through:
// nothing of it is written, in one transaction or not.
func TestUndoOfAChangeSetBeingRetriedFails(t *testing.T) {
	for _, mode := range storageModes {
		t.Run(mode.name, func(t *testing.T) {
			ctx := context.Background()
			e := mode.env(t)
			open := gate(t, "retried")
			defer open()
			cs := failedHalfway(t, e, "retried")

			var once sync.Once
			e.hooks.during = func(ctx context.Context, point string) {
				once.Do(func() {
					// As a retry's job would, past the undo's claim.
					if _, err := e.engine.storage.Update(context.WithoutCancel(ctx), cs.ID, func(s *ChangeSet) error {
						s.State, s.Job = StateApplying, store.NewID("job")
						return nil
					}); err != nil {
						t.Error(err)
					}
				})
			}
			_, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: cs.ID})
			e.hooks.during = nil
			if !errors.Is(err, ErrApplying) {
				t.Fatalf("undoing a change set a retry carries out: %v", err)
			}
			for _, c := range cs.Changes {
				if r, err := e.store.Get(ctx, c.ID); err != nil || r.Deleted() {
					t.Errorf("the undo deleted %s: %v", c.ID, err)
				}
			}
			if got, _ := e.engine.Get(ctx, cs.ID); got.State != StateApplying {
				t.Errorf("the change set = %+v", got)
			}
			// Asked again, the undo says why at once.
			if _, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: cs.ID}); !errors.Is(err, ErrApplying) {
				t.Errorf("undoing a change set being applied: %v", err)
			}
		})
	}
}

// Applying the preview of an undo while a retry carries out the change set
// it undoes answers as asking for the undo does: the change set is being
// applied. Nothing of the undo is written.
func TestApplyingAnUndoPreviewWhileRetriedFails(t *testing.T) {
	for _, mode := range storageModes {
		t.Run(mode.name, func(t *testing.T) {
			ctx := context.Background()
			e := mode.env(t)
			open := gate(t, "previewed")
			defer open()
			cs := failedHalfway(t, e, "previewed")
			preview, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: cs.ID, DryRun: true})
			if err != nil {
				t.Fatal(err)
			}
			// As a retry's job does once it takes the change set.
			if _, err := e.engine.storage.Update(ctx, cs.ID, func(s *ChangeSet) error {
				s.State, s.Job = StateApplying, store.NewID("job")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			_, undoErr := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: cs.ID})
			if !errors.Is(undoErr, ErrApplying) {
				t.Fatalf("undoing a change set a retry carries out: %v", undoErr)
			}
			for _, dryRun := range []bool{true, false} {
				_, err := e.engine.Apply(ctx, ApplyRequest{Actor: e.owner, ChangeSet: preview.ID, DryRun: dryRun})
				if !errors.Is(err, ErrApplying) || err.Error() != undoErr.Error() {
					t.Errorf("applying the undo's preview, dry run %v: %v, where undoing says %v", dryRun, err, undoErr)
				}
			}
			for _, c := range cs.Changes {
				if r, err := e.store.Get(ctx, c.ID); err != nil || r.Deleted() {
					t.Errorf("the undo deleted %s: %v", c.ID, err)
				}
			}
			if got, _ := e.engine.Get(ctx, preview.ID); !got.DryRun {
				t.Errorf("the preview = %+v", got)
			}
		})
	}
}

// An undo whose writes fail, as when what it puts back changed after it
// was planned, leaves the change set it undoes as it was: applied, with no
// one told it was undone, so it can still be undone. With separate writes,
// that takes back the mark the undo made before writing.
func TestUndoThatIsntWrittenLeavesItsChangeSet(t *testing.T) {
	for _, mode := range storageModes {
		t.Run(mode.name, func(t *testing.T) {
			ctx := context.Background()
			e := mode.env(t)
			page := e.submit(t, false, e.createPage(pageSpec{Path: "kept.html", Content: "v1"})).Changes[0].ID
			raw, _ := json.Marshal(pageSpec{Path: "kept.html", Content: "v2"})
			update := e.submit(t, false, Change{Op: OpUpdate, Kind: "test.page", ID: page, Spec: raw})
			sub := e.bus.Subscribe(events.Filter{Types: []string{events.ChangeSetUndone.Name}}, 4)
			defer sub.Close()

			var once sync.Once
			e.hooks.during = func(ctx context.Context, point string) {
				once.Do(func() {
					// Someone else changes the page while the undo is planned.
					if err := e.store.Write(context.WithoutCancel(ctx), store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
						r, err := tx.Get(ctx, page)
						if err != nil {
							return err
						}
						r.Labels = map[string]string{"edited": "meanwhile"}
						return tx.Update(ctx, r)
					}); err != nil {
						t.Error(err)
					}
				})
			}
			_, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: update.ID})
			e.hooks.during = nil
			if !errors.Is(err, store.ErrConflict) {
				t.Fatalf("an undo whose resource changed meanwhile: %v", err)
			}
			if got, _ := e.engine.Get(ctx, update.ID); got.State != StateApplied {
				t.Errorf("the change set = %s", got.State)
			}
			if got := e.file(pagesDir + "/kept.html"); got != "v2" {
				t.Errorf("page = %q", got)
			}
			select {
			case ev := <-sub.C:
				t.Errorf("an undo that wasn't written said it undid %s", ev.Subject)
			case <-time.After(50 * time.Millisecond):
			}
			undo, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: update.ID})
			if err != nil {
				t.Fatal(err)
			}
			if undo = e.wait(t, undo); undo.State != StateApplied {
				t.Fatalf("undoing it again = %+v", undo)
			}
			if got, _ := e.engine.Get(ctx, update.ID); got.State != StateUndone {
				t.Errorf("the change set once undone = %s", got.State)
			}
		})
	}
}

// errRemovalHeld is what holds back the removals of pages in
// TestUndoingARemovalHeldBackPutsItBack.
var errRemovalHeld = i18n.Define("test.removal_held", http.StatusConflict, "The removal of {what} waits for something else.")

// A delete whose removal a gate holds back, as what an upgrade that didn't
// go through drops waits for its installation, fails and leaves its
// resource being removed. Undoing it puts the resource back in its place,
// its removal left off, with what it made never taken away, and the path
// it holds is its own again.
func TestUndoingARemovalHeldBackPutsItBack(t *testing.T) {
	for _, mode := range storageModes {
		t.Run(mode.name, func(t *testing.T) {
			ctx := context.Background()
			e := mode.env(t)
			e.engine.opts.Runner.Registry.AddGate(func(ctx context.Context, read store.Reader, res *store.Resource) error {
				if res.Kind == pageKind.Name() && res.Deleted() {
					return errRemovalHeld.New("what", string(res.ID))
				}
				return nil
			})
			page := e.submit(t, false, e.createPage(pageSpec{Path: "held.html", Content: "kept"})).Changes[0].ID
			del, err := e.engine.Submit(ctx, Request{Actor: e.owner, Changes: []Change{{Op: OpDelete, Kind: pageKind.Name(), ID: page}}})
			if err != nil {
				t.Fatal(err)
			}
			if del = e.wait(t, del); del.State != StateFailed {
				t.Fatalf("the delete held back = %+v", del)
			}
			if r, err := e.store.Get(ctx, page); err != nil || !r.Deleted() {
				t.Fatalf("the page being removed = %+v, %v", r, err)
			}

			undo, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: del.ID})
			if err != nil {
				t.Fatalf("undoing the delete: %v", err)
			}
			if undo = e.wait(t, undo); undo.State != StateApplied {
				t.Fatalf("the undo = %+v", undo)
			}
			got, err := pageKind.Get(ctx, e.store, page)
			if err != nil || got.Deleted() || got.Status.Phase != store.PhaseReady || got.Status.ObservedGeneration != got.Generation {
				t.Errorf("the page put back = %+v, %v", got, err)
			}
			if e.file(pagesDir+"/held.html") != "kept" {
				t.Error("the page's file isn't there")
			}
			if orig, _ := e.engine.Get(ctx, del.ID); orig.State != StateUndone {
				t.Errorf("the delete once undone = %s", orig.State)
			}
			if _, err := e.engine.Submit(ctx, Request{Actor: e.owner, Changes: []Change{e.createPage(pageSpec{Path: "held.html", Content: "other"})}}); !errors.Is(err, store.ErrExists) {
				t.Errorf("another page taking its path: %v", err)
			}
		})
	}
}
