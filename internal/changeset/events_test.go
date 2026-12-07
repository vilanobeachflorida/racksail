package changeset

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// messages returns what the events of a change set say, by type, once
// there are at least want of them.
func (e *env) messages(t *testing.T, cs store.ID, want int) map[string]string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		list, _, err := e.bus.QueryEvents(context.Background(), events.Query{ChangeSet: cs})
		if err != nil {
			t.Fatal(err)
		}
		if len(list) >= want || time.Now().After(deadline) {
			out := map[string]string{}
			for _, ev := range list {
				out[ev.Type] = ev.Message
			}
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The event of each change says what became of its resource, in the past
// tense, and the change set's own event what became of what was asked
// for, so that neither repeats the other.
func TestEventsSayWhatHappened(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Retention{}, nil)
	expect := func(cs *ChangeSet, want map[string]string) {
		t.Helper()
		if got := e.messages(t, cs.ID, len(want)); !maps.Equal(got, want) {
			t.Errorf("%s: the events say %q, want %q", cs.Title, got, want)
		}
	}

	created := e.submit(t, false, e.createPage(pageSpec{Path: "e.html", Content: "e"}))
	id := created.Changes[0].ID
	page := "Page " + string(id)
	expect(created, map[string]string{"test.page.created": page + " created.", "core.changeset.applied": "Applied: Create page"})

	spec, _ := json.Marshal(pageSpec{Path: "e.html", Content: "again"})
	updated := e.submit(t, false, Change{Op: OpUpdate, Kind: "test.page", ID: id, Spec: spec})
	undo, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: updated.ID})
	if err != nil {
		t.Fatal(err)
	}
	expect(e.wait(t, undo), map[string]string{"test.page.updated": page + " changed.", "core.changeset.applied": "Applied: Undo: Update page"})
	expect(updated, map[string]string{
		"test.page.updated": page + " changed.", "core.changeset.applied": "Applied: Update page", "core.changeset.undone": "Undone: Update page",
	})

	published := e.submit(t, false, Change{Op: OpAction, Kind: "test.page", ID: id, Action: "publish", Input: json.RawMessage(`{"message":"hello"}`)})
	expect(published, map[string]string{"test.page.published": page + " published.", "core.changeset.applied": "Applied: Publish page"})
	deleted := e.submit(t, false, Change{Op: OpDelete, Kind: "test.page", ID: id})
	expect(deleted, map[string]string{"test.page.deleted": page + " deleted.", "core.changeset.applied": "Applied: Delete page"})

	// A change that fails says why, and its change set what couldn't be
	// done, and why.
	e.sim.FailNext("files.write", pagesDir+"/broken.html", errors.New("disk full"))
	broken := e.submit(t, false, e.createPage(pageSpec{Path: "broken.html", Content: "x"}))
	if broken.State != StateFailed || broken.Error == "" {
		t.Fatalf("change set = %+v", broken)
	}
	expect(broken, map[string]string{"test.page.failed": broken.Error, "core.changeset.failed": "Couldn't apply: Create page. " + broken.Error})
}

// A resource is called by its kind's title field, when it has one, and
// an action's event says what the action did, as its name does.
func TestEventMessagesNameTheResource(t *testing.T) {
	type poolSpec struct {
		Name string `json:"name"`
	}
	pool := store.Define[poolSpec, store.Status](store.KindInfo{
		Name: "test.pool", Prefix: "pool", Scope: store.ScopeServer, Title: "Pool", Plural: "pools",
		Description: "A pool of disks, for what events say.",
		Actions: []store.Action{
			{Name: "scrub", Title: "Scrub", Summary: "Check every block of the pool.", Risk: store.RiskLow},
			{Name: "add_disk", Title: "Add a disk", Summary: "Add a disk to the pool.", Risk: store.RiskLow},
			{Name: "roll_back", Title: "Roll back", Summary: "Roll the pool back.", Risk: store.RiskHigh, Past: "rolled_back"},
		},
		UI: store.UIHints{TitleField: "name"},
	})
	kinds := store.NewKindRegistry()
	if err := kinds.Register(pool); err != nil {
		t.Fatal(err)
	}
	e := &Engine{opts: Options{Kinds: kinds}}
	id := store.NewID("pool")
	tank, deep := json.RawMessage(`{"name":"tank"}`), json.RawMessage(`{"name":"deep"}`)
	for _, tc := range []struct {
		change ResourceChange
		want   string
	}{
		{ResourceChange{Op: OpCreate, Kind: "test.pool", ID: id, After: tank}, "Pool tank created."},
		{ResourceChange{Op: OpUpdate, Kind: "test.pool", ID: id, Before: tank, After: deep}, "Pool deep changed."},
		{ResourceChange{Op: OpDelete, Kind: "test.pool", ID: id, Before: tank}, "Pool tank deleted."},
		{ResourceChange{Op: OpAction, Kind: "test.pool", ID: id, Action: "scrub", Before: tank, After: tank}, "Pool tank scrubbed."},
		{ResourceChange{Op: OpAction, Kind: "test.pool", ID: id, Action: "add_disk", Before: tank, After: tank}, "Pool tank: disk added."},
		{ResourceChange{Op: OpAction, Kind: "test.pool", ID: id, Action: "roll_back", Before: tank, After: tank}, "Pool tank: rolled back."},
		{ResourceChange{Op: OpCreate, Kind: "test.pool", ID: id, After: json.RawMessage(`{}`)}, "Pool " + string(id) + " created."},
	} {
		if got := e.eventMessage(tc.change); got != tc.want {
			t.Errorf("%s %s: %q, want %q", tc.change.Op, tc.change.Action, got, tc.want)
		}
	}
}
