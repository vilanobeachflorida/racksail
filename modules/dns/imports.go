package dns

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// importFrom ends the title of an import's change set with where its
// records came from; an import that doesn't say has the title without it.
var importFrom = map[string]string{
	"":               "",
	SourceFile:       " from a zone file",
	SourceTransfer:   " from a zone transfer",
	SourceScan:       " from a scan of its public records",
	SourceConnection: " from an outside DNS service",
}

// importTitle is the title of an import's change set: the zone it creates,
// or, into, the zone it adds records to, and where the records came from.
// The title is how the module knows the change set once it is applied, as a
// preview is applied by its ID without the import's own operation.
func importTitle(zone, source string, into bool) string {
	title := "Import " + zone
	if into {
		title = "Import records into " + zone
	}
	return title + importFrom[source]
}

// imported says what an applied change set imported, when it is an
// import's: the zone the records went into, and the event that says so.
// Only the changes the import asked for count, not what hooks added.
func (m *Module) imported(ctx context.Context, cs *changeset.ChangeSet) (store.Meta, ImportEvent, bool) {
	var zone store.Meta
	var name string
	count := 0
	for _, c := range cs.Changes {
		if c.Source.Type != changeset.RequestSource.Type {
			continue
		}
		switch {
		case c.Kind == Zone.Name() && c.Op == changeset.OpCreate:
			// An import creates its zone first, and only that one.
			if zone.ID != "" {
				return store.Meta{}, ImportEvent{}, false
			}
			var spec ZoneSpec
			if json.Unmarshal(c.After, &spec) != nil {
				return store.Meta{}, ImportEvent{}, false
			}
			zone, name = store.Meta{ID: c.ID, Kind: Zone.Name(), Scope: c.Scope}, spec.Name
		case c.Kind == Record.Name():
			var spec RecordSpec
			if json.Unmarshal(c.After, &spec) != nil {
				return store.Meta{}, ImportEvent{}, false
			}
			// Records imported into a zone the server has already belong
			// to the zone of the first, which a replacing import removes
			// before it adds.
			if zone.ID == "" {
				zone.ID = spec.Zone
			}
			if c.Op == changeset.OpCreate && spec.Zone == zone.ID {
				count++
			}
		}
	}
	into := name == ""
	if into {
		svc := m.services()
		if zone.ID == "" || svc == nil || svc.Store == nil {
			return store.Meta{}, ImportEvent{}, false
		}
		z, err := Zone.Get(ctx, svc.Store, zone.ID)
		if err != nil || z.Deleted() {
			return store.Meta{}, ImportEvent{}, false
		}
		zone, name = z.Meta, z.Spec.Name
	}
	for source := range importFrom {
		if cs.Title == importTitle(name, source, into) {
			return zone, ImportEvent{Zone: name, Source: source, Records: count, Change: cs.ID}, true
		}
	}
	return store.Meta{}, ImportEvent{}, false
}

// announceImport publishes dns.zone.imported once an import's change set
// is applied, whether through the import's operation or by applying its
// preview, and never for one that failed. It observes the points of the
// changes imports make, and speaks at the point of the change set's first
// change alone, so an import that creates a zone and its records says so
// once.
func (m *Module) announceImport(ctx context.Context, c *hooks.Context) {
	cs := c.ChangeSet
	if cs == nil || len(cs.Changes) == 0 || cs.UndoOf != "" || cs.State != changeset.StateApplied {
		return
	}
	first := cs.Changes[0]
	op := string(first.Op)
	if first.Op == changeset.OpAction {
		op = first.Action
	}
	if string(c.Point) != changeset.HookPoint(first.Kind, op, changeset.StageApplied) {
		return
	}
	zone, data, ok := m.imported(ctx, cs)
	if !ok {
		return
	}
	message := fmt.Sprintf("%d records were imported into %s.", data.Records, data.Zone)
	if data.Records == 1 {
		message = "1 record was imported into " + data.Zone + "."
	}
	m.emit(ctx, events.Event{
		Type: EventImported.Name, Severity: EventImported.Severity, Subject: zone.ID, Kind: Zone.Name(), Scope: zone.Scope,
		Actor: cs.Actor, ChangeSet: cs.ID, Job: cs.Job, Message: message,
	}, data)
}

// importPoints are where the changes an import makes are applied: the
// zone it creates, and the records it adds or, replacing, removes.
func importPoints() []hooks.Point {
	return []hooks.Point{
		hooks.KindPoint(Zone.Name(), "create", changeset.StageApplied),
		hooks.KindPoint(Record.Name(), "create", changeset.StageApplied),
		hooks.KindPoint(Record.Name(), "delete", changeset.StageApplied),
	}
}
