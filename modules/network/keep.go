package network

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The reconcile runner writes the whole status a reconciler returns. What
// the checks and the outcomes of network changes write meanwhile, after the
// reconciler read the status, would be lost, so it is kept for a while and
// written again whenever a status write leaves it out.

// keepFor is how long what a check or an outcome wrote is kept. A
// reconciler reads the status after its steps ran, so a write it can miss
// is one made just before the runner writes what it returned.
const keepFor = 2 * time.Minute

// keptChange is a change of a resource's status to write again when a
// status write leaves it out.
type keptChange struct {
	// key names what the change writes, such as the mail check; a later
	// change of the same takes its place.
	key    string
	change func(json.RawMessage) (any, error)
	until  time.Time
}

type statusKeeper struct {
	mu   sync.Mutex
	kept map[store.ID][]keptChange
}

// keep records a change made, to write again until keepFor passes.
func (k *statusKeeper) keep(id store.ID, key string, change func(json.RawMessage) (any, error)) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.kept == nil {
		k.kept = map[store.ID][]keptChange{}
	}
	list := slices.DeleteFunc(k.kept[id], func(c keptChange) bool { return c.key == key })
	k.kept[id] = append(list, keptChange{key: key, change: change, until: time.Now().Add(keepFor)})
}

// current returns the changes of a resource still kept, in the order they
// were made, forgetting those whose time passed.
func (k *statusKeeper) current(id store.ID) []keptChange {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now()
	list := slices.DeleteFunc(k.kept[id], func(c keptChange) bool { return now.After(c.until) })
	if len(list) == 0 {
		delete(k.kept, id)
		return nil
	}
	k.kept[id] = list
	return slices.Clone(list)
}

// keepStatus changes a resource's status in one write, from what the store
// holds, and keeps the change, so a reconcile that read the status before
// it doesn't take it back. The change is kept before it is written, so an
// earlier change of the same, written again meanwhile, never lands on top
// of it.
func (m *Module) keepStatus(ctx context.Context, id store.ID, key string, change func(json.RawMessage) (any, error)) error {
	m.keeper.keep(id, key, change)
	return m.updateStatus(ctx, id, change)
}

// reassert writes the kept changes of a resource again when its status
// lacks them. Writing them changes nothing once they are there, so the
// write it makes ends the round. The changes are read within the write: a
// change is kept before it is written, so any change written before this
// write is among them, and an older change of the same is never written
// over a newer one.
func (m *Module) reassert(ctx context.Context, id store.ID) {
	svc := m.services()
	if svc == nil || len(m.keeper.current(id)) == 0 {
		return
	}
	err := svc.Store.Write(ctx, store.WriteMeta{Actor: "system:network"}, func(tx store.Tx) error {
		changes := m.keeper.current(id)
		if len(changes) == 0 {
			return nil
		}
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		next := r.Status
		for _, c := range changes {
			st, err := c.change(next)
			if err != nil {
				return err
			}
			if next, err = json.Marshal(st); err != nil {
				return err
			}
		}
		if sameJSON(next, r.Status) {
			return nil
		}
		return tx.UpdateStatus(ctx, id, next)
	})
	if err != nil && !store.ErrNotFound.Is(err) {
		svc.Log.Warn("writing what a check found again", "resource", id, "error", err)
	}
}

// watchStatus has kept changes written again after every status write of
// the module's resources.
func (m *Module) watchStatus(ctx context.Context) {
	svc := m.services()
	if svc == nil {
		return
	}
	w := svc.Store.Watch(store.WatchFilter{Kinds: []string{Settings.Name(), Address.Name(), Firewall.Name()}}, 256)
	defer w.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case n, ok := <-w.C:
			if !ok {
				return
			}
			if n.Op == store.NoticeStatus {
				m.reassert(ctx, n.ID)
			}
		}
	}
}

// sameJSON reports whether two JSON documents hold the same values.
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}
