package marketplace

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Timing of the background work.
const (
	// settle gathers the writes of a busy moment, such as a catalog's
	// fetch and the health checks after it, into one look.
	settle = 2 * time.Second
	// lookEvery looks again whatever was written, since what a catalog says
	// of an item can change without a write the module hears of.
	lookEvery = 15 * time.Minute
)

// announced is what the module told people about already, so each finding
// is announced once: by installation, the version an upgrade goes to and
// what its catalog flags it as, and by catalog, why it can't be fetched.
type announced struct {
	mu       sync.Mutex
	upgrades map[store.ID]string
	flags    map[store.ID]string
	failing  map[store.ID]string
}

func newAnnounced() *announced {
	return &announced{upgrades: map[store.ID]string{}, flags: map[store.ID]string{}, failing: map[store.ID]string{}}
}

// news records a finding and reports whether it is new. An empty finding
// forgets the one before, so it is announced again if it comes back.
func (a *announced) news(of map[store.ID]string, id store.ID, finding string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if finding == "" {
		delete(of, id)
		return false
	}
	if of[id] == finding {
		return false
	}
	of[id] = finding
	return true
}

// follow announces, until ctx ends, upgrades catalogs offer for what is
// installed, items their catalogs flag as broken or unmaintained, and
// catalogs whose index can't be fetched. What is found when it starts was
// announced before the panel stopped, or shows in the attention inbox all
// the same, so it is taken in without announcing it again.
func (m *Module) follow(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Catalogs == nil {
		<-ctx.Done()
		return
	}
	seen := newAnnounced()
	m.look(ctx, svc, seen, false)
	w := svc.Store.Watch(store.WatchFilter{Kinds: []string{recipes.InstallationKind.Name(), recipes.ServerInstallationKind.Name(), recipes.CatalogKind.Name()}}, 256)
	defer w.Close()
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-w.C:
			if !ok {
				return
			}
			timer.Reset(settle)
		case <-timer.C:
			m.look(ctx, svc, seen, true)
		case <-tick.C:
			m.look(ctx, svc, seen, true)
		}
	}
}

// look goes through the installations and catalogs once, announcing what
// is new when announce is set.
func (m *Module) look(ctx context.Context, svc *modules.Services, seen *announced, announce bool) {
	v := newViewer(svc)
	err := eachInstallation(ctx, svc.Store, func(inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus]) {
		view := v.view(ctx, svc.Store, inst)
		upgrade, message := view.Upgrade, inst.Spec.Name+" "+view.Upgrade+" is available; "+inst.Spec.Version+" is installed."
		if view.revisionOnly() {
			upgrade = fmt.Sprintf("%s revision %d", view.Upgrade, view.UpgradeRevision)
			message = "A new revision of " + inst.Spec.Name + "'s recipe is available; it keeps " + inst.Spec.Version + "."
		}
		if seen.news(seen.upgrades, inst.ID, upgrade) && announce {
			m.publish(ctx, svc, events.Event{
				Type: EventUpgradeFound, Severity: events.SeverityInfo, Subject: inst.ID, Kind: inst.Kind, Scope: inst.Scope, Message: message,
			}, UpgradeFound{Item: inst.Spec.Item, Name: inst.Spec.Name, Version: inst.Spec.Version, Upgrade: view.Upgrade, Revision: view.UpgradeRevision, Catalog: inst.Spec.Catalog})
		}
		flag := view.flag()
		finding := ""
		if flag != "" {
			finding = flag + " " + inst.Spec.Version
		}
		if seen.news(seen.flags, inst.ID, finding) && announce {
			m.publish(ctx, svc, events.Event{
				Type: EventItemFlagged, Severity: events.SeverityWarning, Subject: inst.ID, Kind: inst.Kind, Scope: inst.Scope,
				Message: "Its catalog marks " + title(inst) + " " + flag + ".",
			}, ItemFlagged{Item: inst.Spec.Item, Name: inst.Spec.Name, Version: inst.Spec.Version, Flag: flag, Catalog: inst.Spec.Catalog})
		}
	})
	if err != nil && ctx.Err() == nil {
		svc.Log.Warn("looking at what is installed", "error", err)
	}
	cats, _, err := recipes.CatalogKind.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		if ctx.Err() == nil {
			svc.Log.Warn("looking at the catalogs", "error", err)
		}
		return
	}
	for _, cat := range cats {
		reason := ""
		if !cat.Deleted() && !cat.Spec.Disabled {
			reason = cat.Status.SyncError
		}
		if seen.news(seen.failing, cat.ID, reason) && announce {
			m.publish(ctx, svc, events.Event{
				Type: EventCatalogFailing, Severity: events.SeverityWarning, Subject: cat.ID, Kind: cat.Kind, Scope: cat.Scope,
				Message: "The " + cat.Spec.Title + " catalog couldn't be fetched: " + reason,
			}, CatalogFailing{Catalog: cat.Spec.Name, Reason: reason})
		}
	}
}

func (m *Module) publish(ctx context.Context, svc *modules.Services, e events.Event, data any) {
	if svc.Events == nil {
		return
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	e.Data, e.Actor = raw, auth.System(ID)
	if err := svc.Events.Publish(ctx, e); err != nil && ctx.Err() == nil {
		svc.Log.Warn("publishing an event", "type", e.Type, "error", err)
	}
}
