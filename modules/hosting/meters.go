package hosting

import (
	"slices"
	"sort"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

// The meters plans limit. Each module measures its own through
// hosting.usage; the hosting module measures the account's disk itself,
// from its quota, as the kernel accounts it, and its bandwidth and domains
// from what the edge serves for it.
const (
	MeterDisk        = "hosting.disk"
	MeterBandwidth   = "hosting.bandwidth"
	MeterDomains     = "hosting.domains"
	MeterSites       = "web.sites"
	MeterDatabases   = "databases.databases"
	MeterMailboxes   = "mail.mailboxes"
	MeterMailStorage = "mail.storage"
	MeterMailSent    = "mail.sent"
	MeterAssistant   = "ai.tokens"
)

// The hosting module's own meters.
var (
	diskMeter = capabilities.UsageMeter{
		Name: MeterDisk, Title: "Disk space", Unit: capabilities.UsageBytes,
		Description: "Everything in the account's files: sites, uploads, mail and backups kept there.",
	}
	bandwidthMeter = capabilities.UsageMeter{
		Name: MeterBandwidth, Title: "Bandwidth", Unit: capabilities.UsageBytesPerMonth,
		Description: "What the account's sites and apps served this month, as the edge counted it.",
	}
	domainsMeter = capabilities.UsageMeter{
		Name: MeterDomains, Title: "Domains", Unit: capabilities.UsageCount,
		Description: "The registered domains the account's sites and apps answer on, such as example.com for www.example.com and shop.example.com; the server's own temporary names don't count.",
	}
)

// knownMeters are the meters plans offer limits on even while the module
// that measures them is off, so a plan can be written before every module
// is on. What a module that is on declares replaces these.
var knownMeters = []capabilities.UsageMeter{
	diskMeter,
	bandwidthMeter,
	{Name: MeterSites, Title: "Sites", Unit: capabilities.UsageCount, Kind: "web.site"},
	domainsMeter,
	{Name: MeterDatabases, Title: "Databases", Unit: capabilities.UsageCount, Kind: "databases.database"},
	{Name: MeterMailboxes, Title: "Mailboxes", Unit: capabilities.UsageCount, Kind: "mail.mailbox"},
	{Name: MeterMailStorage, Title: "Mail storage", Unit: capabilities.UsageBytes},
	{Name: MeterMailSent, Title: "Sending rate", Unit: capabilities.UsagePerHour, Description: "Messages the account sent in the last hour."},
	{Name: MeterAssistant, Title: "Assistant budget", Unit: capabilities.UsageCount, Description: "Tokens the account's assistant used this month."},
}

// meterSet is what the panel measures: the known meters, and what the
// modules that are on declare.
type meterSet map[string]capabilities.UsageMeter

func newMeterSet(declared ...[]capabilities.UsageMeter) meterSet {
	s := meterSet{}
	for _, m := range knownMeters {
		s[m.Name] = m
	}
	for _, list := range declared {
		for _, m := range list {
			if m.Validate() == nil {
				s[m.Name] = m
			}
		}
	}
	return s
}

// list returns the meters, the known ones first in their order, then the
// rest by name.
func (s meterSet) list() []capabilities.UsageMeter {
	out := make([]capabilities.UsageMeter, 0, len(s))
	seen := map[string]bool{}
	for _, m := range knownMeters {
		out = append(out, s[m.Name])
		seen[m.Name] = true
	}
	var rest []string
	for name := range s {
		if !seen[name] {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	for _, name := range rest {
		out = append(out, s[name])
	}
	return out
}

// unit returns a meter's unit, count for one nobody declared.
func (s meterSet) unit(name string) capabilities.UsageUnit {
	if m, ok := s[name]; ok {
		return m.Unit
	}
	return capabilities.UsageCount
}

// title returns what a meter is called, its name for one nobody declared.
func (s meterSet) title(name string) string {
	if m, ok := s[name]; ok {
		return m.Title
	}
	return name
}

// kindMeters returns the count meters that count resources of a kind.
func (s meterSet) kindMeters(kind string) []string {
	var out []string
	for name, m := range s {
		if m.Kind == kind && m.Unit == capabilities.UsageCount {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// meterKey is a meter's name as messages choose their words for it by,
// with underscores for its dots, which a choice can't have: web_sites.
func meterKey(meter string) string { return strings.ReplaceAll(meter, ".", "_") }

// meterSelect names a meter inside a message by its meter parameter,
// which meterKey writes: in the catalog's words for the meters the panel
// knows, as hosting.meter.<meter> has them, and otherwise as the
// parameter fallback, which holds what the meter's module calls it.
func meterSelect(fallback string) string {
	return "{meter, select, hosting_disk {disk space} hosting_bandwidth {bandwidth} hosting_domains {domains} web_sites {sites} " +
		"databases_databases {databases} mail_mailboxes {mailboxes} mail_storage {mail storage} mail_sent {sending rate} " +
		"ai_tokens {assistant budget} other {{" + fallback + "}}}"
}

// known reports whether a meter is one the panel knows of.
func knownMeter(name string) bool {
	return slices.ContainsFunc(knownMeters, func(m capabilities.UsageMeter) bool { return m.Name == name })
}
