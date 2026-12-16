package containers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Publications are made by the hooks of an app's or a stack's own changes,
// so one that asked to be published while the edge couldn't publish it, or
// whose publications are gone, as after the panel's state was restored from
// a backup, which keeps none, would stay unpublished until its next change.
// The background work publishes such owners again.

// republishAgain is how long an owner that couldn't be published again
// waits before it is tried again with the same settings.
const republishAgain = time.Hour

// republishTries remembers which owners were published again, by the
// generation of their settings and when, so one that can't be, as when
// another resource took its host meanwhile, isn't tried every round.
type republishTries struct {
	mu    sync.Mutex
	tried map[store.ID]republishTry
}

type republishTry struct {
	generation int64
	at         time.Time
}

func newRepublishTries() *republishTries {
	return &republishTries{tried: map[store.ID]republishTry{}}
}

// try records an attempt and reports whether it is due.
func (r *republishTries) try(id store.ID, generation int64, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if last, ok := r.tried[id]; ok && last.generation == generation && now.Sub(last.at) < republishAgain {
		return false
	}
	r.tried[id] = republishTry{generation: generation, at: now}
	return true
}

// forget drops what was tried for an owner that is published or gone.
func (r *republishTries) forget(id store.ID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.tried, id)
}

// unpublished reports whether the edge doesn't serve some of the
// publications an owner asks for, or only a part of one: they were once
// published at the path their pages start at alone.
func unpublished(ctx context.Context, edge capabilities.EdgePublishing, rd store.Reader, owner store.ID, want []capabilities.EdgePublication) (bool, error) {
	if len(want) == 0 {
		return false, nil
	}
	have, err := edge.Publications(ctx, rd, owner)
	if err != nil {
		return false, err
	}
	for _, w := range want {
		if !slices.ContainsFunc(have, func(p capabilities.EdgePublication) bool { return p.Name == w.Name && p.Path == w.Path }) {
			return true, nil
		}
	}
	return false, nil
}

// republish submits, for every app and stack whose web interfaces the edge
// doesn't serve as they ask, a change that keeps their settings as they
// are: its hooks publish them, and its reconcile says where they are.
func (m *Module) republish(ctx context.Context, now time.Time) error {
	svc, err := m.serviceSet()
	if err != nil || svc.pipe == nil {
		return err
	}
	all := m.services()
	edge, err := capabilities.Edge.Get(all.Capabilities)
	if err != nil {
		// Nothing can publish them now; their statuses say so.
		return nil
	}
	var errs []error
	submit := func(kind string, r *store.Resource, title string) {
		if !m.republished.try(r.ID, r.Generation, now) {
			return
		}
		_, err := svc.pipe.Submit(ctx, changeset.Request{
			Actor: auth.System("containers"), Title: title,
			Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: kind, ID: r.ID, Spec: r.Spec, Revision: r.Revision}},
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", title, err))
		}
	}
	apps, err := listAll(ctx, svc.store, AppKind, store.Query{})
	if err != nil {
		return err
	}
	for _, a := range apps {
		if a.Deleted() {
			continue
		}
		missing, err := unpublished(ctx, edge, svc.store, a.ID, appPublications(a.Spec))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !missing {
			m.republished.forget(a.ID)
			continue
		}
		if b, err := busy(ctx, svc.pipe, a.Meta, a.Status.ObservedGeneration); err != nil || b {
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		r, err := svc.store.Get(ctx, a.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		submit(AppKind.Name(), r, "Publish the web interface of "+a.Spec.Name+" again")
	}
	stacks, err := listAll(ctx, svc.store, StackKind, store.Query{})
	if err != nil {
		return err
	}
	for _, s := range stacks {
		if s.Deleted() {
			continue
		}
		missing, err := unpublished(ctx, edge, svc.store, s.ID, stackPublications(s.Spec))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !missing {
			m.republished.forget(s.ID)
			continue
		}
		if b, err := busy(ctx, svc.pipe, s.Meta, s.Status.ObservedGeneration); err != nil || b {
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		r, err := svc.store.Get(ctx, s.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		submit(StackKind.Name(), r, "Publish the web interfaces of the stack "+s.Spec.Name+" again")
	}
	return errors.Join(errs...)
}
