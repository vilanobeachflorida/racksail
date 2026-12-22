package web

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The events the module publishes besides those of its kinds and their
// actions. Webhooks and automations rely on their names and data.
var (
	eventDomainVerified = events.Type{Name: "web.site.domain_verified", Severity: events.SeverityInfo, Data: DomainVerified{},
		Description: "A site's domain was verified: its zone is served here, its TXT record or file is in place, or it points here."}
	eventUnreachable = events.Type{Name: "web.site.unreachable", Severity: events.SeverityError, Data: SiteDown{},
		Description: "A site stopped running: the unit that answers its visitors isn't active."}
	eventReachable = events.Type{Name: "web.site.reachable", Severity: events.SeverityNotice, Data: SiteUp{},
		Description: "A site that had stopped runs again: the unit that answers its visitors is active.", Ends: []string{eventUnreachable.Name}}
	eventPreviewExpired = events.Type{Name: "web.preview.expired", Severity: events.SeverityInfo, Data: PreviewExpired{},
		Description: "A preview nobody pushed to for a while was removed."}
	eventRuntimeUpdated = events.Type{Name: "web.runtime.updated", Severity: events.SeverityNotice, Data: RuntimeUpdated{},
		Description: "A runtime moved to a new patch release, and the sites on it restarted on it."}
)

// DomainVerified is the data of web.site.domain_verified.
type DomainVerified struct {
	Domain string `json:"domain" doc:"The domain that was verified" example:"example.com"`
	Method string `json:"method" enum:"zone,dns,http,pointing" doc:"How: its zone is served here, a TXT record, a file, or the domain pointing here"`
}

// SiteDown is the data of web.site.unreachable.
type SiteDown struct {
	Unit  string `json:"unit" doc:"The unit that isn't running" example:"racksail-site-acme-shop.service"`
	State string `json:"state" doc:"What systemd says of it, such as failed" example:"failed"`
}

// SiteUp is the data of web.site.reachable.
type SiteUp struct {
	Unit string `json:"unit" doc:"The unit that answers the site's visitors" example:"racksail-site-acme-shop.service"`
}

// PreviewExpired is the data of web.preview.expired.
type PreviewExpired struct {
	Site   store.ID `json:"site" doc:"The site the preview was of"`
	Branch string   `json:"branch" doc:"The branch it deployed" example:"feature/checkout"`
	Days   int      `json:"days" doc:"How many days it went without a push"`
}

// RuntimeUpdated is the data of web.runtime.updated.
type RuntimeUpdated struct {
	Runtime string `json:"runtime" doc:"The runtime" example:"node"`
	Version string `json:"version" doc:"Its release line" example:"24"`
	From    string `json:"from" doc:"The patch release it ran before" example:"24.22.0"`
	To      string `json:"to" doc:"The patch release it runs now" example:"24.22.1"`
	Sites   int    `json:"sites" doc:"How many sites restart on it"`
}

// eventTypes are the module's own event types.
func eventTypes() []events.Type {
	return []events.Type{eventDomainVerified, eventUnreachable, eventReachable, eventPreviewExpired, eventRuntimeUpdated}
}

// publish publishes an event of one of the module's types, when the panel
// has a timeline. An event that can't be stored is logged and dropped:
// what it reports has happened either way.
func (m *Module) publish(ctx context.Context, t events.Type, e events.Event, data any) {
	svc := m.svc()
	if svc == nil || svc.Events == nil {
		return
	}
	e.Type, e.Severity = t.Name, t.Severity
	if data != nil {
		raw, err := json.Marshal(data)
		if err != nil {
			m.log().Warn("encoding an event's data", "type", t.Name, "error", err)
			return
		}
		e.Data = raw
	}
	if err := svc.Events.Publish(ctx, e); err != nil {
		m.log().Warn("publishing an event", "type", t.Name, "subject", e.Subject, "error", err)
	}
}
