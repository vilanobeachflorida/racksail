package network

import (
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
)

// Events of the network module beyond those of its kinds.
const (
	EventChangePending      = "network.change.pending"
	EventBanAdded           = "network.ban.added"
	EventBanLifted          = "network.ban.lifted"
	EventAddressListed      = "network.address.listed"
	EventAddressDelisted    = "network.address.delisted"
	EventMailBlocked        = "network.mail.blocked"
	EventCountriesRefreshed = "network.countries.refreshed"
	EventFailoverMoved      = "network.failover.moved"
	EventAddressAssigned    = capabilities.AddressAssigned
)

// PendingData is what network.change.pending carries.
type PendingData struct {
	Deadline time.Time `json:"deadline" doc:"When the server goes back to the configuration before, unless the change is kept"`
}

// BanData is what network.ban.added and network.ban.lifted carry.
type BanData struct {
	Address string `json:"address" doc:"The banned address or network"`
	Jail    string `json:"jail" doc:"What banned it: ssh, sftp, panel, mail, wordpress, smb, webdav or manual"`
	// Failures is how many failed sign-ins led to the ban.
	Failures int    `json:"failures,omitempty" doc:"How many failures led to the ban"`
	Reason   string `json:"reason,omitempty" doc:"Why it was banned"`
	// Until is when the ban ends.
	Until *time.Time `json:"until,omitempty" doc:"When the ban ends"`
	// Others are the bans before this one that got no event.
	Others int `json:"others,omitempty" doc:"How many more were banned in the minute before, when too many are for each to have an event"`
}

// ListedData is what network.address.listed and .delisted carry.
type ListedData struct {
	Address    string   `json:"address" doc:"The address"`
	Blocklists []string `json:"blocklists,omitempty" doc:"The blocklists that list it"`
}

// CountriesData is what network.countries.refreshed carries.
type CountriesData struct {
	Registries []string       `json:"registries" doc:"The registries whose lists were read"`
	Blocked    map[string]int `json:"blocked,omitempty" doc:"How many networks are blocked for each blocked country"`
}

// FailoverData is what network.failover.moved carries.
type FailoverData struct {
	Address  string `json:"address" doc:"The failover address"`
	Provider string `json:"provider" doc:"The provider that routes it"`
	Target   string `json:"target" doc:"This server's ID at the provider"`
}

// AssignedData is what network.address.assigned carries, which consumers
// of network.addresses read as capabilities.AddressAssignment.
type AssignedData = capabilities.AddressAssignment

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventChangePending, Severity: events.SeverityNotice, Data: PendingData{},
			Description: "A network change was applied on probation: unless someone keeps it from the panel in time, the server goes back to the configuration before it. The attention inbox shows it while it waits."},
		{Name: EventBanAdded, Severity: events.SeverityNotice, Data: BanData{},
			Description: "An address was banned, by a brute-force watcher after failed sign-ins or by hand. Past 200 bans in an hour, one event a minute says how many more there were."},
		{Name: EventBanLifted, Severity: events.SeverityInfo, Data: BanData{},
			Description: "A ban was lifted before it ran out."},
		{Name: EventAddressListed, Severity: events.SeverityWarning, Data: ListedData{},
			Description: "One of the server's addresses is on a DNS blocklist, so mail from it may be refused."},
		{Name: EventAddressDelisted, Severity: events.SeverityInfo, Data: ListedData{},
			Description: "One of the server's addresses is no longer on any DNS blocklist.", Ends: []string{EventAddressListed}},
		{Name: EventMailBlocked, Severity: events.SeverityWarning, Data: MailCheck{},
			Description: "Mail can't leave the server on port 25, which many providers block until asked."},
		{Name: EventCountriesRefreshed, Severity: events.SeverityInfo, Data: CountriesData{},
			Description: "The regional internet registries' address lists were downloaded again, and the blocked countries' new networks blocked."},
		{Name: EventFailoverMoved, Severity: events.SeverityNotice, Data: FailoverData{},
			Description: "A failover address was routed to this server."},
		{Name: EventAddressAssigned, Severity: events.SeverityInfo, Data: AssignedData{},
			Description: "An address was dedicated to an account, a reseller or a site, or freed. What the owners make of where they are reached, such as their DNS records and sites' names, follows it."},
	}
}
