package marketplace

import (
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Events the module publishes.
const (
	EventUpgradeFound   = "marketplace.upgrade.found"
	EventItemFlagged    = "marketplace.installation.flagged"
	EventCatalogFailing = "marketplace.catalog.fetch_failed"
)

// UpgradeFound says an installed item's catalog offers a newer version, or
// a newer revision of its recipe at the version installed.
type UpgradeFound struct {
	Item     string   `json:"item" doc:"The item's id in its catalog"`
	Name     string   `json:"name" doc:"The item's name"`
	Version  string   `json:"version" doc:"The version installed"`
	Upgrade  string   `json:"upgrade" doc:"The version its catalog offers now, the one installed when it offers a newer revision of the recipe"`
	Revision int      `json:"revision,omitempty" doc:"The revision of the recipe its catalog offers at that version"`
	Catalog  store.ID `json:"catalog,omitempty" doc:"The catalog that offers it"`
}

// ItemFlagged says an installed item's catalog marks it broken or
// unmaintained.
type ItemFlagged struct {
	Item    string   `json:"item" doc:"The item's id in its catalog"`
	Name    string   `json:"name" doc:"The item's name"`
	Version string   `json:"version" doc:"The version installed"`
	Flag    string   `json:"flag" enum:"broken,unmaintained" doc:"What its catalog says of it: broken, when its install test fails, or unmaintained, when nobody looks after it any more"`
	Catalog store.ID `json:"catalog" doc:"The catalog that flags it"`
}

// CatalogFailing says a catalog's index couldn't be fetched.
type CatalogFailing struct {
	Catalog string `json:"catalog" doc:"The catalog's name"`
	Reason  string `json:"reason" doc:"Why its index couldn't be fetched"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventUpgradeFound, Description: "An installed item's catalog offers a newer version of it, or a newer revision of its recipe.", Severity: events.SeverityInfo, Data: UpgradeFound{}},
		{Name: EventItemFlagged, Description: "An installed item's catalog marks it broken or unmaintained.", Severity: events.SeverityWarning, Data: ItemFlagged{}},
		{Name: EventCatalogFailing, Description: "A catalog's index couldn't be fetched, so what it offers may be out of date.", Severity: events.SeverityWarning, Data: CatalogFailing{}},
	}
}
