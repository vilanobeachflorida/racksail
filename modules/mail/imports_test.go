package mail

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The reconcile that queues an import's first run stores its status after
// the run may have ended: what the run recorded then stays, and the import
// is reconciled again. Otherwise the job the reconcile started is stored.
func TestImportStatusKeepsWhatRunsRecorded(t *testing.T) {
	ctx := context.Background()
	var merger reconcile.StatusMerger
	for _, rec := range New().Reconcilers() {
		if rec.Kind() != Import.Name() {
			continue
		}
		mg, merges := rec.(reconcile.StatusMerger)
		_, plans := rec.(reconcile.ActionPlanner)
		_, applies := rec.(reconcile.ActionApplier)
		if !merges || !plans || !applies {
			t.Fatalf("the imports' reconciler merges %v, plans actions %v, applies them %v", merges, plans, applies)
		}
		merger = mg
	}
	if merger == nil {
		t.Fatal("no reconciler for imports")
	}
	obj := Import.New(store.ServerScope(), ImportSpec{Source: "imap"})
	// What the reconcile returned: it queued the first run.
	applied := obj.Status
	applied.Job = "job_01h455vb4pex5vsknk084sn02q"
	applied.Phase, applied.Message, applied.ObservedGeneration = store.PhasePending, "Copying mail.", 1
	merge := func() (ImportStatus, bool) {
		t.Helper()
		stored, err := Import.Encode(obj)
		if err != nil {
			t.Fatal(err)
		}
		raw, again, err := merger.MergeStatus(ctx, stored, modulestest.JSON(t, applied))
		if err != nil {
			t.Fatal(err)
		}
		var got ImportStatus
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got, again
	}

	// The run hasn't recorded anything yet.
	if got, again := merge(); again || got.Job != applied.Job || got.Phase != store.PhasePending {
		t.Errorf("with nothing recorded since: %+v, again %v", got, again)
	}

	// The run ended first.
	obj.Status.Runs, obj.Status.LastRun, obj.Status.Copied = 1, time.Now().UTC(), 4
	obj.Status.Phase = store.PhaseReady
	if got, again := merge(); !again || got.Runs != 1 || got.Copied != 4 || got.Job != "" || got.Phase != store.PhaseReady {
		t.Errorf("what the run recorded was lost: %+v, again %v", got, again)
	}
}
