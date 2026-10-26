package network

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What network.addresses, network.bridges and network.firewall make for a
// resource goes with it. Its module releases it in the change that removes
// the resource; whatever is still kept for a resource that is gone, as when
// that module was off or the resource went another way, is released here
// once the removal is applied, and every day for what was missed.

// releaseWait gathers removals that come together, as a whole account's
// resources do, into one change.
const releaseWait = time.Second

// ownersRemoved is the observe hook at every delete: it hands the module
// the resources removed, to release what is still kept for them.
func (m *Module) ownersRemoved(ctx context.Context, c *hooks.Context) {
	if c.ChangeSet == nil {
		return
	}
	var ids []store.ID
	for _, i := range c.Changes {
		if i >= 0 && i < len(c.ChangeSet.Changes) {
			ids = append(ids, c.ChangeSet.Changes[i].ID)
		}
	}
	m.removedMu.Lock()
	defer m.removedMu.Unlock()
	if m.removed == nil {
		m.removed = map[store.ID]bool{}
	}
	for _, id := range ids {
		m.removed[id] = true
	}
	select {
	case m.removedSignal <- struct{}{}:
	default:
	}
}

// releaseGone releases what is kept for resources that are gone: those
// removed, as the hook hands them over, and every day all of them.
func (m *Module) releaseGone(ctx context.Context) {
	daily := time.NewTimer(dailyFirst)
	defer daily.Stop()
	for {
		var only map[store.ID]bool
		select {
		case <-ctx.Done():
			return
		case <-m.removedSignal:
			select {
			case <-ctx.Done():
				return
			case <-time.After(releaseWait):
			}
			m.removedMu.Lock()
			only, m.removed = m.removed, nil
			m.removedMu.Unlock()
			if len(only) == 0 {
				continue
			}
		case <-daily.C:
			daily.Reset(24 * time.Hour)
		}
		if err := m.release(ctx, only); err != nil && ctx.Err() == nil {
			if svc := m.services(); svc != nil {
				svc.Log.Warn("releasing what was kept for resources that are gone", "error", err)
			}
		}
	}
}

// release submits the changes that release what is kept for owners that
// are gone, of only those owners when only isn't nil.
func (m *Module) release(ctx context.Context, only map[store.ID]bool) error {
	svc := m.services()
	if svc == nil || svc.Pipeline == nil {
		return nil
	}
	changes, err := releaseChanges(ctx, svc.Store, only)
	if err != nil || len(changes) == 0 {
		return err
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{
		Actor: systemActor, Title: "Release what was kept for resources that are gone", Changes: changes,
	})
	return err
}

// releaseChanges returns the changes that release what is kept for owners
// that are gone: their openings are closed, the addresses dedicated to them
// are free again, and they leave the bridges they were on, a bridge made
// for its users going with the last of them.
func releaseChanges(ctx context.Context, rd store.Reader, only map[store.ID]bool) ([]changeset.Change, error) {
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return nil, err
	}
	known := map[store.ID]bool{}
	gone := func(id store.ID) (bool, error) {
		if id == "" || (only != nil && !only[id]) {
			return false, nil
		}
		if g, ok := known[id]; ok {
			return g, nil
		}
		r, err := rd.Get(ctx, id)
		switch {
		case store.ErrNotFound.Is(err):
			known[id] = true
		case err != nil:
			return false, err
		default:
			known[id] = r.Deleted()
		}
		return known[id], nil
	}
	var out []changeset.Change
	for _, o := range cfg.openings {
		g, err := gone(o.Spec.Owner)
		if err != nil {
			return nil, err
		}
		if g {
			out = append(out, changeset.Change{Op: changeset.OpDelete, Kind: Opening.Name(), ID: o.ID})
		}
	}
	for _, a := range cfg.addresses {
		g, err := gone(a.Spec.Owner)
		if err != nil {
			return nil, err
		}
		if !g {
			continue
		}
		spec := a.Spec
		spec.Owner, spec.Role, spec.Outbound = "", capabilities.AddressDedicated, false
		raw, err := json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		out = append(out, changeset.Change{Op: changeset.OpUpdate, Kind: Address.Name(), ID: a.ID, Spec: raw, Revision: a.Revision})
	}
	for _, b := range cfg.bridges {
		users := slices.Clone(b.Spec.Users)
		for _, u := range b.Spec.Users {
			g, err := gone(u)
			if err != nil {
				return nil, err
			}
			if g {
				users = slices.DeleteFunc(users, func(id store.ID) bool { return id == u })
			}
		}
		if len(users) == len(b.Spec.Users) {
			continue
		}
		if len(users) == 0 && b.Spec.Auto {
			out = append(out, changeset.Change{Op: changeset.OpDelete, Kind: Bridge.Name(), ID: b.ID})
			continue
		}
		spec := b.Spec
		spec.Users = users
		raw, err := json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		out = append(out, changeset.Change{Op: changeset.OpUpdate, Kind: Bridge.Name(), ID: b.ID, Spec: raw, Revision: b.Revision})
	}
	return out, nil
}
