package network

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Actions.
const (
	ActionApplyAgain       = "apply_again"
	ActionBan              = "ban"
	ActionUnban            = "unban"
	ActionRefreshCountries = "refresh_countries"
	ActionTakeOver         = "take_over"
	ActionRefresh          = "refresh"
)

// Settings is network.settings, the server's name and how network changes
// are applied.
var Settings = store.Define[SettingsSpec, SettingsStatus](store.KindInfo{
	Name: "network.settings", Prefix: "netset", Scope: store.ScopeServer, Singleton: true,
	Title: "Network settings", Plural: "settings",
	Description: "The server's host name and fully qualified name, the DNS blocklists its addresses are checked against, and the mail server " +
		"the outbound mail check connects to. Changes to interfaces, addresses, routes and bridges are applied on probation: unless someone keeps " +
		"them from the panel within 60 seconds, the server goes back to the configuration before.",
	Actions: []store.Action{{
		Name: ActionApplyAgain, Title: "Apply again", ChangeTitle: "Apply the network settings again", Summary: "Apply the network configuration again after it was rolled back",
		Description: "Applies the network configuration the interfaces, addresses, routes and bridges describe again, after a change was rolled back " +
			"because nobody kept it in time. It is on probation again: keep it from the panel within 60 seconds, or it is rolled back once more.",
		Risk: store.RiskHigh, Past: "applied_again",
	}},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "server", TitleField: "hostname", SubtitleField: "domain",
		Fields: map[string]store.FieldHint{
			"hostname": {Order: 0}, "domain": {Order: 1},
			"blocklists": {Order: 2, Advanced: true}, "mailProbe": {Order: 3, Advanced: true, Placeholder: "gmail-smtp-in.l.google.com:25"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(func(ctx context.Context, obj *store.Object[SettingsSpec, SettingsStatus]) error {
	if obj.Spec.Blocklists == nil {
		obj.Spec.Blocklists = slices.Clone(defaultBlocklists)
	}
	if obj.Spec.MailProbe == "" {
		obj.Spec.MailProbe = defaultMailProbe
	}
	return nil
}).WithValidator(func(ctx context.Context, obj, old *store.Object[SettingsSpec, SettingsStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if s.Domain != "" && !validDomain(s.Domain) {
		fields = append(fields, i18n.Field("spec.domain", i18n.ErrBadValue, "reason", "use a domain such as example.com, without the host name"))
	}
	if len(s.Hostname)+1+len(s.Domain) > 253 {
		fields = append(fields, i18n.Field("spec.domain", i18n.ErrBadValue, "reason", "the full name is longer than 253 characters"))
	}
	for i, zone := range s.Blocklists {
		if !capabilities.ValidDNSName(zone) {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.blocklists[%d]", i), i18n.ErrBadValue, "reason", "use the blocklist's zone, such as zen.spamhaus.org"))
		}
	}
	if s.MailProbe != "" {
		if err := checkMailProbe(s.MailProbe); err != "" {
			fields = append(fields, i18n.Field("spec.mailProbe", i18n.ErrBadValue, "reason", err))
		}
	}
	return invalid(fields)
})

// Interface is network.interface.
var Interface = store.Define[InterfaceSpec, InterfaceStatus](store.KindInfo{
	Name: "network.interface", Prefix: "netif", Scope: store.ScopeServer,
	Title: "Network interface", Plural: "interfaces",
	Description: "A network interface Racksail configures through systemd-networkd: a network card, a bond of several cards, or a VLAN on " +
		"another interface, with DHCP, IPv6 router advertisements, DNS servers and MTU. Addresses on it are network.address resources. " +
		"Changes are applied on probation and rolled back unless kept from the panel within 60 seconds.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, Conflict: ErrInterfaceTaken}},
	Risks:   store.Risks{Create: store.RiskHigh, Update: store.RiskHigh, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "ethernet-port", TitleField: "name", SubtitleField: "type",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.type", Format: "badge"}, {Field: "spec.dhcp"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "Interface", Fields: []string{"name", "type", "mac", "members", "bondMode", "hashPolicy", "parent", "vlan"}},
			{Name: "Addresses", Fields: []string{"dhcp", "acceptRa", "dns", "domains"}},
			{Name: "Advanced", Fields: []string{"mtu", "optional", "note"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"name": {CreateOnly: true}, "type": {CreateOnly: true, Widget: "select"}, "note": {Widget: "textarea"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(func(ctx context.Context, obj *store.Object[InterfaceSpec, InterfaceStatus]) error {
	if obj.Spec.DHCP == "" {
		obj.Spec.DHCP = DHCPNone
	}
	if obj.Spec.Type == TypeBond && obj.Spec.BondMode == "" {
		obj.Spec.BondMode = "active-backup"
	}
	return nil
})

// Address is network.address.
var Address = store.Define[AddressSpec, AddressStatus](store.KindInfo{
	Name: "network.address", Prefix: "netip", Scope: store.ScopeServer,
	Title: "IP address", Plural: "addresses",
	Description: "One of the server's IPv4 or IPv6 addresses, with its role: shared by every site and account without one of their own, " +
		"dedicated to an account, a reseller or a site, a nameserver's, an account's outgoing mail address, or reserved. It can name the public " +
		"address NAT maps it to, send an account's outgoing traffic, keep its reverse DNS, and float between servers through a failover provider.",
	Indexes: []store.Index{
		{Name: "address", Path: "address", Unique: true, Fold: true, Conflict: ErrAddressTaken},
		{Name: "role", Path: "role"},
		{Name: "owner", Path: "owner"},
		{Name: "interface", Path: "interface"},
	},
	Actions: []store.Action{{
		Name: ActionTakeOver, Title: "Move here", ChangeTitle: "Move an IP address to this server", Summary: "Route a failover address to this server",
		Description: "Asks the address's failover provider to route it to this server, as when the server it was on failed. " +
			"The provider moves it within a few seconds to a minute.",
		Risk: store.RiskMedium, Past: "taken_over",
	}},
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "map-pin", TitleField: "address", SubtitleField: "role",
		Columns: []store.Column{{Field: "spec.address"}, {Field: "spec.role", Format: "badge"}, {Field: "spec.interface"}, {Field: "spec.owner", Format: "link"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "Address", Fields: []string{"address", "prefix", "interface", "external"}},
			{Name: "Role", Fields: []string{"role", "owner", "outbound", "nameserver"}},
			{Name: "Reachability", Fields: []string{"public", "reverseName", "failover"}},
			{Name: "Notes", Fields: []string{"note"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"address": {CreateOnly: true, Placeholder: "203.0.113.20"}, "role": {Widget: "select"},
			"owner": {Widget: "resource"}, "note": {Widget: "textarea"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(func(ctx context.Context, obj *store.Object[AddressSpec, AddressStatus]) error {
	if a, err := netip.ParseAddr(obj.Spec.Address); err == nil {
		obj.Spec.Address = a.Unmap().String()
	}
	return nil
}).WithOwners(addressOwners)

// Route is network.route.
var Route = store.Define[RouteSpec, RouteStatus](store.KindInfo{
	Name: "network.route", Prefix: "netroute", Scope: store.ScopeServer,
	Title: "Route", Plural: "routes",
	Description: "A gateway or a static route. With a source network it is policy routing: traffic from those addresses leaves through this gateway, " +
		"as a block of addresses with a gateway of its own needs. IPv6 link-local gateways such as fe80::1 work. Changes are applied on probation " +
		"and rolled back unless kept from the panel within 60 seconds.",
	Risks: store.Risks{Create: store.RiskHigh, Update: store.RiskHigh, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "route", TitleField: "gateway", SubtitleField: "destination",
		Columns: []store.Column{{Field: "spec.destination"}, {Field: "spec.gateway"}, {Field: "spec.interface"}, {Field: "spec.source"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"destination": {Placeholder: "0.0.0.0/0"}, "gateway": {Placeholder: "203.0.113.1"}, "note": {Widget: "textarea", Advanced: true},
			"metric": {Advanced: true}, "onLink": {Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// Bridge is network.bridge.
var Bridge = store.Define[BridgeSpec, BridgeStatus](store.KindInfo{
	Name: "network.bridge", Prefix: "netbridge", Scope: store.ScopeServer,
	Title: "Bridge", Plural: "bridges",
	Description: "A bridge VMs and containers attach to: on the local network, bridging one of the server's interfaces; behind NAT, with private " +
		"addresses the server hands out by DHCP and router advertisements; or isolated, reaching nothing but what is attached. Bridges made for " +
		"VMs and containers are shared, and go with the last of them.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, Conflict: ErrInterfaceTaken}, {Name: "mode", Path: "mode"}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskHigh, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "network", TitleField: "name", SubtitleField: "mode",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.mode", Format: "badge"}, {Field: "spec.uplink"}, {Field: "spec.subnets"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name": {CreateOnly: true, Placeholder: "rsbr0"}, "mode": {Widget: "select"}, "users": {Advanced: true},
			"auto": {Advanced: true}, "stp": {Advanced: true}, "mac": {Advanced: true}, "iaid": {Advanced: true},
			"note": {Widget: "textarea", Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(func(ctx context.Context, obj *store.Object[BridgeSpec, BridgeStatus]) error {
	// Only a bridge on the local network is known there by anything.
	if obj.Spec.Mode != capabilities.BridgeLAN {
		obj.Spec.MAC, obj.Spec.IAID = "", 0
	}
	return nil
}).WithOwners(bridgeOwners)

// Firewall is network.firewall.
var Firewall = store.Define[FirewallSpec, FirewallStatus](store.KindInfo{
	Name: "network.firewall", Prefix: "netfw", Scope: store.ScopeServer, Singleton: true,
	Title: "Firewall", Plural: "firewall",
	Description: "The server's firewall, nftables, which drops incoming traffic unless something lets it in: SSH and the panel, the ports of " +
		"modules while they are active, what resources ask for, and your own rules. It has allow and deny lists, blocks countries by the " +
		"regional internet registries' address lists, limits how fast one address may connect, forwards ports to VMs and containers, and bans " +
		"addresses that keep failing to sign in to SSH, SFTP, the panel, mail, WordPress or file shares over SMB and WebDAV.",
	Actions: []store.Action{
		{
			Name: ActionBan, Title: "Ban an address", ChangeTitle: "Ban an address", Summary: "Ban an address for a while",
			Description: "Drops everything from an address or network for a while, a day unless said otherwise. Addresses on the allow list can't be banned.",
			Risk:        store.RiskMedium, Input: BanInput{}, Past: "banned",
		},
		{
			Name: ActionUnban, Title: "Lift a ban", ChangeTitle: "Lift a ban", Summary: "Lift an address's ban",
			Description: "Lets a banned address in again, whichever watcher banned it.",
			Risk:        store.RiskLow, Input: UnbanInput{}, Past: "unbanned",
		},
		{
			Name: ActionRefreshCountries, Title: "Refresh country lists", ChangeTitle: "Refresh the firewall's country lists", Summary: "Download the countries' address lists again",
			Description: "Downloads the regional internet registries' lists of which addresses are whose again, and blocks the blocked countries' new ones. " +
				"Racksail does this every day while countries are blocked.",
			Risk: store.RiskLow, Long: true, Past: "countries_refreshed",
		},
	},
	Risks: store.Risks{Create: store.RiskHigh, Update: store.RiskHigh, Delete: store.RiskCritical},
	UI: store.UIHints{
		Icon: "shield",
		Groups: []store.FieldGroup{
			{Name: "Access", Fields: []string{"ssh", "allow", "deny"}},
			{Name: "Countries", Fields: []string{"countries"}},
			{Name: "Rules", Fields: []string{"rateLimits", "rules", "forwards"}},
			{Name: "Bans", Fields: []string{"bans"}},
			{Name: "Logging", Fields: []string{"logDrops"}, Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(func(ctx context.Context, obj *store.Object[FirewallSpec, FirewallStatus]) error {
	for i, c := range obj.Spec.Countries {
		obj.Spec.Countries[i] = strings.ToUpper(strings.TrimSpace(c))
	}
	return nil
}).WithValidator(validateFirewall)

// Opening is network.opening.
var Opening = store.Define[OpeningSpec, OpeningStatus](store.KindInfo{
	Name: "network.opening", Prefix: "netopen", Scope: store.ScopeServer,
	Title: "Firewall opening", Plural: "openings",
	Description: "What a resource, such as an app or a VM, asked the firewall to let in through the network.firewall capability: ports from " +
		"everyone or some networks, to some of the server's addresses, or forwarded to an address behind the server. It goes when its resource does.",
	Indexes: []store.Index{{Name: "owner", Path: "owner", Unique: true}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "door-open", TitleField: "ownerKind", SubtitleField: "owner",
		Columns: []store.Column{{Field: "spec.owner", Format: "link"}, {Field: "spec.ownerKind"}, {Field: "status.phase", Format: "status"}},
		Fields:  map[string]store.FieldHint{"owner": {Widget: "resource", CreateOnly: true}, "ownerKind": {CreateOnly: true}},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateOpening).WithOwners(func(obj, old *store.Object[OpeningSpec, OpeningStatus]) ([]store.ID, bool) {
	// Openings are their resource's, which network.firewall opens and
	// closes them for, whoever may change it.
	if obj.Spec.Owner == "" || (old != nil && old.Spec.Owner != obj.Spec.Owner) {
		return nil, false
	}
	return []store.ID{obj.Spec.Owner}, true
})

// FailoverProvider is network.failover_provider.
var FailoverProvider = store.Define[FailoverProviderSpec, FailoverProviderStatus](store.KindInfo{
	Name: "network.failover_provider", Prefix: "netfailover", Scope: store.ScopeServer,
	Title: "Failover provider", Plural: "failover-providers",
	Description: "An account at a provider whose floating or failover addresses can be moved to this server: Hetzner Cloud floating IPs, " +
		"Hetzner Robot failover IPs, DigitalOcean reserved IPs, Vultr reserved IPs or Linode IP addresses, or a provider an add-on adds. " +
		"Its API token or password is kept as a secret.",
	Actions: []store.Action{{
		Name: ActionRefresh, Title: "Refresh", Summary: "Ask the provider where its addresses are routed",
		Description: "Lists the account's floating or failover addresses at the provider, and which server each is routed to.",
		Risk:        store.RiskRead, Past: "refreshed",
	}},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "cloud", TitleField: "name", SubtitleField: "provider",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.provider", Format: "badge"}, {Field: "spec.server"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"provider": {CreateOnly: true}, "token": {Sensitive: true, Widget: "password"},
			"password": {Sensitive: true, Widget: "password"}, "username": {Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(func(ctx context.Context, obj, old *store.Object[FailoverProviderSpec, FailoverProviderStatus]) error {
	var fields []i18n.FieldError
	if !providerNamePattern.MatchString(obj.Spec.Provider) {
		fields = append(fields, i18n.Field("spec.provider", i18n.ErrBadValue, "reason", "use a provider's name, such as hetzner-cloud"))
	}
	if strings.TrimSpace(obj.Spec.Server) == "" || strings.ContainsAny(obj.Spec.Server, "/?#\\ \t\n") {
		fields = append(fields, i18n.Field("spec.server", i18n.ErrBadValue, "reason", "use the server's ID at the provider"))
	}
	return invalid(fields)
})

// Kinds of the module, in the order their screens list them.
var allKinds = []store.Kind{Settings, Interface, Address, Route, Bridge, Firewall, Opening, FailoverProvider}

// The validators that check one resource against the others read them all
// back, so they are attached once the kinds exist.
func init() {
	Interface.WithValidator(validateInterface)
	Address.WithValidator(validateAddress)
	Route.WithValidator(validateRoute)
	Bridge.WithValidator(validateBridge)
}

// networkKinds are those whose resources make up the networkd
// configuration.
var networkKinds = []string{Interface.Name(), Address.Name(), Route.Name(), Bridge.Name()}

// Defaults.
var (
	defaultBlocklists = []string{"zen.spamhaus.org", "bl.spamcop.net", "b.barracudacentral.org", "psbl.surriel.com"}
	defaultMailProbe  = "gmail-smtp-in.l.google.com:25"
)

var (
	ifaceNamePattern    = lazyregexp.New(`^[A-Za-z0-9_.-]{1,15}$`)
	bridgeNamePattern   = lazyregexp.New(`^rsbr[0-9]{1,5}$`)
	countryPattern      = lazyregexp.New(`^[A-Z]{2}$`)
	providerNamePattern = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,62}$`)
	domainLabelPattern  = lazyregexp.New(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// invalid turns field errors into the error a validator returns.
func invalid(fields []i18n.FieldError) error {
	if len(fields) == 0 {
		return nil
	}
	return i18n.Invalid(fields...)
}

func validDomain(d string) bool {
	labels := strings.Split(d, ".")
	if len(labels) < 2 || len(d) > 253 {
		return false
	}
	for _, l := range labels {
		if !domainLabelPattern.MatchString(l) {
			return false
		}
	}
	return true
}

// checkMailProbe says what is wrong with a mail server to check against.
func checkMailProbe(target string) string {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return "use host:port, such as gmail-smtp-in.l.google.com:25"
	}
	if n, err := strconv.Atoi(port); err != nil || (n != 25 && n != 465 && n != 587) {
		return "use port 25, 465 or 587"
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if !publicAddress(a) {
			return "use a public mail server"
		}
	} else if !system.ValidProbeName(host) {
		return "use a host name or a public address"
	}
	return ""
}

// publicAddress reports whether an address is reachable on the internet.
func publicAddress(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !a.IsLoopback() && !a.IsLinkLocalUnicast()
}

// parseAddrOrPrefix reads an address or a network.
func parseAddrOrPrefix(s string) (netip.Prefix, bool) {
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, false
	}
	return p.Masked(), true
}

// checkNetworks adds a field error for each entry that isn't an address or
// network.
func checkNetworks(fields []i18n.FieldError, path string, list []string) []i18n.FieldError {
	for i, s := range list {
		if _, ok := parseAddrOrPrefix(s); !ok {
			fields = append(fields, i18n.Field(fmt.Sprintf("%s[%d]", path, i), i18n.ErrBadValue, "reason", "use an address or a network such as 203.0.113.0/24"))
		}
	}
	return fields
}

// readerOf returns the store as the change being validated leaves it, when
// there is one, for checks across resources.
func readerOf(ctx context.Context) (store.Reader, bool) {
	return store.ReaderFrom(ctx)
}

func validateInterface(ctx context.Context, obj, old *store.Object[InterfaceSpec, InterfaceStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if strings.HasPrefix(s.Name, "rsbr") {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrBadValue, "reason", "names starting with rsbr are for bridges"))
	}
	if s.Name == "lo" {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrBadValue, "reason", "the loopback interface is configured by the system"))
	}
	switch s.Type {
	case TypeEthernet:
		if len(s.Members) > 0 || s.Parent != "" || s.VLAN != 0 || s.BondMode != "" {
			fields = append(fields, i18n.Field("spec.type", i18n.ErrBadValue, "reason", "a network card has no members, parent or VLAN tag"))
		}
	case TypeBond:
		if len(s.Members) == 0 {
			fields = append(fields, i18n.Field("spec.members", i18n.ErrRequired))
		}
		seen := map[string]bool{}
		for i, m := range s.Members {
			if !ifaceNamePattern.MatchString(m) || m == s.Name || seen[m] || strings.HasPrefix(m, "rsbr") {
				fields = append(fields, i18n.Field(fmt.Sprintf("spec.members[%d]", i), i18n.ErrBadValue, "reason", "name each network card once"))
			}
			seen[m] = true
		}
		if s.HashPolicy != "" && s.BondMode != "802.3ad" && s.BondMode != "balance-xor" {
			fields = append(fields, i18n.Field("spec.hashPolicy", i18n.ErrBadValue, "reason", "only 802.3ad and balance-xor bonds spread traffic by a policy"))
		}
		if s.Parent != "" || s.VLAN != 0 {
			fields = append(fields, i18n.Field("spec.parent", i18n.ErrBadValue, "reason", "a bond has no parent or VLAN tag"))
		}
	case TypeVLAN:
		if !ifaceNamePattern.MatchString(s.Parent) || s.Parent == s.Name {
			fields = append(fields, i18n.Field("spec.parent", i18n.ErrRequired))
		}
		if s.VLAN < 1 || s.VLAN > 4094 {
			fields = append(fields, i18n.Field("spec.vlan", i18n.ErrBadValue, "reason", "use a tag from 1 to 4094"))
		}
		if len(s.Members) > 0 || s.BondMode != "" {
			fields = append(fields, i18n.Field("spec.members", i18n.ErrBadValue, "reason", "a VLAN has no members"))
		}
	}
	if s.MTU != 0 && (s.MTU < 576 || s.MTU > 65535) {
		fields = append(fields, i18n.Field("spec.mtu", i18n.ErrBadValue, "reason", "use a size from 576 to 65535"))
	}
	for i, d := range s.DNS {
		if _, err := netip.ParseAddr(d); err != nil {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.dns[%d]", i), i18n.ErrBadValue, "reason", "use a DNS server's address"))
		}
	}
	for i, d := range s.Domains {
		if !validDomain(strings.TrimPrefix(d, "~")) {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.domains[%d]", i), i18n.ErrBadValue, "reason", "use a domain such as example.com"))
		}
	}
	if old != nil && old.Spec.Name != s.Name {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrBadValue, "reason", "an interface's name can't change; add another"))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	rd, ok := readerOf(ctx)
	if !ok {
		return nil
	}
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return err
	}
	for i, m := range s.Members {
		if owner := cfg.portOwner(m, obj.ID); owner != "" {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.members[%d]", i), ErrInterfaceInUse, "interface", m, "by", owner))
		}
	}
	if owner := cfg.portOwner(s.Name, obj.ID); owner != "" && !obj.Deleted() {
		fields = append(fields, i18n.Field("spec.name", ErrInterfaceInUse, "interface", s.Name, "by", owner))
	}
	return invalid(fields)
}

func validateAddress(ctx context.Context, obj, old *store.Object[AddressSpec, AddressStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	addr, err := netip.ParseAddr(s.Address)
	if err != nil || addr.Zone() != "" || !addr.IsGlobalUnicast() && !addr.IsPrivate() {
		fields = append(fields, i18n.Field("spec.address", i18n.ErrBadValue, "reason", "use an IPv4 or IPv6 address the server can have, such as 203.0.113.20"))
	} else if s.Prefix > addr.BitLen() {
		fields = append(fields, i18n.Field("spec.prefix", i18n.ErrBadValue, "reason", fmt.Sprintf("use a length up to %d", addr.BitLen())))
	}
	if !ifaceNamePattern.MatchString(s.Interface) || s.Interface == "lo" {
		fields = append(fields, i18n.Field("spec.interface", i18n.ErrBadValue, "reason", "name one of the server's interfaces or bridges"))
	}
	switch s.Role {
	case capabilities.AddressShared, capabilities.AddressNameserver, capabilities.AddressReserved:
		if s.Owner != "" {
			fields = append(fields, i18n.Field("spec.owner", i18n.ErrBadValue, "reason", "only dedicated and mail addresses belong to something"))
		}
	case capabilities.AddressDedicated, capabilities.AddressMail:
	default:
		fields = append(fields, i18n.Field("spec.role", i18n.ErrBadValue, "reason", "use shared, dedicated, nameserver, mail or reserved"))
	}
	if s.Owner != "" && !s.Owner.Valid() {
		fields = append(fields, i18n.Field("spec.owner", i18n.ErrBadValue, "reason", "name a resource by its ID"))
	}
	if s.Outbound && s.Owner == "" {
		fields = append(fields, i18n.Field("spec.outbound", i18n.ErrBadValue, "reason", "only an address dedicated to an account sends that account's traffic"))
	}
	if s.Public != "" {
		pub, err := netip.ParseAddr(s.Public)
		switch {
		case err != nil || !publicAddress(pub):
			fields = append(fields, i18n.Field("spec.public", i18n.ErrBadValue, "reason", "use a public address"))
		case addr.IsValid() && pub.Unmap().Is4() != addr.Unmap().Is4():
			fields = append(fields, i18n.Field("spec.public", i18n.ErrBadValue, "reason", "use an address of the same family"))
		}
	}
	if s.ReverseName != "" && !capabilities.ValidDNSName(strings.TrimSuffix(s.ReverseName, ".")) {
		fields = append(fields, i18n.Field("spec.reverseName", i18n.ErrBadValue, "reason", "use a fully qualified name such as mail.example.com"))
	}
	if s.Nameserver != "" {
		if s.Role != capabilities.AddressNameserver {
			fields = append(fields, i18n.Field("spec.nameserver", i18n.ErrBadValue, "reason", "only a nameserver address has a nameserver name"))
		} else if !capabilities.ValidDNSName(strings.TrimSuffix(s.Nameserver, ".")) {
			fields = append(fields, i18n.Field("spec.nameserver", i18n.ErrBadValue, "reason", "use a fully qualified name such as ns1.example.com"))
		}
	}
	if s.Failover != nil && !s.Failover.Provider.Valid() {
		fields = append(fields, i18n.Field("spec.failover.provider", i18n.ErrRequired))
	}
	if old != nil && old.Spec.Address != s.Address {
		fields = append(fields, i18n.Field("spec.address", i18n.ErrBadValue, "reason", "an address can't change; add another"))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	rd, ok := readerOf(ctx)
	if !ok || obj.Deleted() {
		return nil
	}
	if !s.External {
		cfg, err := loadConfig(ctx, rd)
		if err != nil {
			return err
		}
		if !cfg.configures(s.Interface) {
			fields = append(fields, i18n.Field("spec.interface", ErrInterfaceUnknown, "interface", s.Interface))
		}
	}
	if s.Owner != "" {
		if _, err := rd.Get(ctx, s.Owner); err != nil {
			fields = append(fields, i18n.Field("spec.owner", i18n.ErrBadValue, "reason", "there is no such resource"))
		}
	}
	if s.Failover != nil {
		if _, err := FailoverProvider.Get(ctx, rd, s.Failover.Provider); err != nil {
			fields = append(fields, i18n.Field("spec.failover.provider", i18n.ErrBadValue, "reason", "there is no such failover provider"))
		}
	}
	return invalid(fields)
}

func validateRoute(ctx context.Context, obj, old *store.Object[RouteSpec, RouteStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	gw, err := netip.ParseAddr(s.Gateway)
	if err != nil || gw.Zone() != "" {
		fields = append(fields, i18n.Field("spec.gateway", i18n.ErrBadValue, "reason", "use the gateway's address"))
	}
	if s.Destination != "" {
		dst, err := netip.ParsePrefix(s.Destination)
		if err != nil {
			fields = append(fields, i18n.Field("spec.destination", i18n.ErrBadValue, "reason", "use a network such as 198.51.100.0/24"))
		} else if gw.IsValid() && dst.Addr().Is4() != gw.Unmap().Is4() {
			fields = append(fields, i18n.Field("spec.destination", i18n.ErrBadValue, "reason", "the network and the gateway must be of one family"))
		}
	}
	if s.Source != "" {
		src, err := netip.ParsePrefix(s.Source)
		if err != nil {
			fields = append(fields, i18n.Field("spec.source", i18n.ErrBadValue, "reason", "use a network such as 198.51.100.64/28"))
		} else if gw.IsValid() && src.Addr().Is4() != gw.Unmap().Is4() {
			fields = append(fields, i18n.Field("spec.source", i18n.ErrBadValue, "reason", "the network and the gateway must be of one family"))
		}
	}
	if !ifaceNamePattern.MatchString(s.Interface) || s.Interface == "lo" {
		fields = append(fields, i18n.Field("spec.interface", i18n.ErrBadValue, "reason", "name one of the server's interfaces or bridges"))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	rd, ok := readerOf(ctx)
	if !ok || obj.Deleted() {
		return nil
	}
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return err
	}
	if !cfg.configures(s.Interface) {
		fields = append(fields, i18n.Field("spec.interface", ErrInterfaceUnknown, "interface", s.Interface))
	}
	return invalid(fields)
}

func validateBridge(ctx context.Context, obj, old *store.Object[BridgeSpec, BridgeStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if !bridgeNamePattern.MatchString(s.Name) {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrBadValue, "reason", "bridges are named rsbr followed by a number, such as rsbr0"))
	}
	switch s.Mode {
	case capabilities.BridgeLAN:
		if !ifaceNamePattern.MatchString(s.Uplink) || strings.HasPrefix(s.Uplink, "rsbr") || s.Uplink == "lo" {
			fields = append(fields, i18n.Field("spec.uplink", i18n.ErrRequired))
		}
		if len(s.Subnets) > 0 {
			fields = append(fields, i18n.Field("spec.subnets", i18n.ErrBadValue, "reason", "a lan bridge takes the local network's addresses"))
		}
	case capabilities.BridgeNAT, capabilities.BridgeIsolated:
		if s.Uplink != "" {
			fields = append(fields, i18n.Field("spec.uplink", i18n.ErrBadValue, "reason", "only a lan bridge bridges an interface"))
		}
		if len(s.Subnets) == 0 {
			fields = append(fields, i18n.Field("spec.subnets", i18n.ErrRequired))
		}
		families := map[bool]bool{}
		for i, sub := range s.Subnets {
			p, err := netip.ParsePrefix(sub)
			switch {
			case err != nil || p != p.Masked():
				fields = append(fields, i18n.Field(fmt.Sprintf("spec.subnets[%d]", i), i18n.ErrBadValue, "reason", "use a network such as 10.64.0.0/24"))
			case !p.Addr().IsPrivate():
				fields = append(fields, i18n.Field(fmt.Sprintf("spec.subnets[%d]", i), i18n.ErrBadValue, "reason", "use a private network: 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 or fd00::/8"))
			case p.Addr().Is4() && (p.Bits() < 8 || p.Bits() > 30), p.Addr().Is6() && p.Bits() != 64:
				fields = append(fields, i18n.Field(fmt.Sprintf("spec.subnets[%d]", i), i18n.ErrBadValue, "reason", "use an IPv4 network from /8 to /30, or an IPv6 /64"))
			case families[p.Addr().Is4()]:
				fields = append(fields, i18n.Field(fmt.Sprintf("spec.subnets[%d]", i), i18n.ErrBadValue, "reason", "give one network of each family"))
			}
			if err == nil {
				families[p.Addr().Is4()] = true
			}
		}
	default:
		fields = append(fields, i18n.Field("spec.mode", i18n.ErrBadValue, "reason", "use lan, nat or isolated"))
	}
	for i, u := range s.Users {
		if !u.Valid() {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.users[%d]", i), i18n.ErrBadValue, "reason", "name a resource by its ID"))
		}
	}
	if old != nil && old.Spec.Name != s.Name {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrBadValue, "reason", "a bridge's name can't change; add another"))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	rd, ok := readerOf(ctx)
	if !ok || obj.Deleted() {
		return nil
	}
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return err
	}
	if s.Uplink != "" {
		if owner := cfg.portOwner(s.Uplink, obj.ID); owner != "" {
			fields = append(fields, i18n.Field("spec.uplink", ErrInterfaceInUse, "interface", s.Uplink, "by", owner))
		}
	}
	own := cfg.serverNetworks()
	for i, sub := range s.Subnets {
		p, _ := netip.ParsePrefix(sub)
		for _, b := range cfg.bridges {
			if b.ID == obj.ID {
				continue
			}
			for _, other := range b.Spec.Subnets {
				if q, err := netip.ParsePrefix(other); err == nil && q.Overlaps(p) {
					fields = append(fields, i18n.Field(fmt.Sprintf("spec.subnets[%d]", i), ErrSubnetTaken, "subnet", sub, "bridge", b.Spec.Name))
				}
			}
		}
		// The server's own addresses on this bridge are in its network,
		// as they should be; any other network of the server's is a clash.
		for _, q := range own {
			if q.Overlaps(p) && !cfg.onInterface(q, s.Name) {
				fields = append(fields, i18n.Field(fmt.Sprintf("spec.subnets[%d]", i), ErrSubnetInUse, "subnet", sub, "network", q.String()))
				break
			}
		}
	}
	return invalid(fields)
}

func validateFirewall(ctx context.Context, obj, old *store.Object[FirewallSpec, FirewallStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if s.SSH.Port < 0 || s.SSH.Port > 65535 {
		fields = append(fields, i18n.Field("spec.ssh.port", i18n.ErrBadValue, "reason", "use a port from 1 to 65535"))
	}
	for i, p := range s.SSH.Ports {
		if p < 1 || p > 65535 {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.ssh.ports[%d]", i), i18n.ErrBadValue, "reason", "use a port from 1 to 65535"))
		}
	}
	fields = checkNetworks(fields, "spec.ssh.from", s.SSH.From)
	fields = checkNetworks(fields, "spec.allow", s.Allow)
	fields = checkNetworks(fields, "spec.deny", s.Deny)
	fields = checkNetworks(fields, "spec.bans.ignore", s.Bans.Ignore)
	seen := map[string]bool{}
	for i, c := range s.Countries {
		if !countryPattern.MatchString(c) || seen[c] {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.countries[%d]", i), i18n.ErrBadValue, "reason", "use each country's two-letter ISO code once, such as KP"))
		}
		seen[c] = true
	}
	limits := map[string]bool{}
	for i, rl := range s.RateLimits {
		key := rl.Protocol + "/" + strconv.Itoa(rl.Port)
		if limits[key] {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.rateLimits[%d]", i), i18n.ErrBadValue, "reason", "give each port one rate limit"))
		}
		limits[key] = true
	}
	names := map[string]bool{}
	for i, r := range s.Rules {
		path := fmt.Sprintf("spec.rules[%d]", i)
		if names[r.Name] {
			fields = append(fields, i18n.Field(path+".name", i18n.ErrBadValue, "reason", "give each rule a name of its own"))
		}
		names[r.Name] = true
		if len(r.Ports) > 0 && r.Protocol == "" {
			fields = append(fields, i18n.Field(path+".protocol", i18n.ErrBadValue, "reason", "a rule with ports needs tcp or udp"))
		}
		if _, err := system.ParsePorts(r.Ports); err != nil {
			fields = append(fields, i18n.Field(path+".ports", i18n.ErrBadValue, "reason", "use ports or ranges such as 8000-8100"))
		}
		fields = checkNetworks(fields, path+".from", r.From)
		fields = checkNetworks(fields, path+".to", r.To)
		if len(r.From) > 0 && len(r.To) > 0 && !sameFamilies(r.From, r.To) {
			fields = append(fields, i18n.Field(path+".to", i18n.ErrBadValue, "reason", "name addresses of the families the sources are of"))
		}
	}
	for i, f := range s.Forwards {
		path := fmt.Sprintf("spec.forwards[%d]", i)
		if names[f.Name] {
			fields = append(fields, i18n.Field(path+".name", i18n.ErrBadValue, "reason", "give each rule and forward a name of its own"))
		}
		names[f.Name] = true
		if _, err := system.ParsePorts([]string{f.Ports}); err != nil {
			fields = append(fields, i18n.Field(path+".ports", i18n.ErrBadValue, "reason", "use a port or a range such as 8000-8100"))
		} else if f.Port != 0 && strings.Contains(f.Ports, "-") {
			fields = append(fields, i18n.Field(path+".port", i18n.ErrBadValue, "reason", "a range is forwarded to the same ports"))
		}
		if a, err := netip.ParseAddr(f.Address); err != nil || a.Zone() != "" || !a.IsPrivate() {
			fields = append(fields, i18n.Field(path+".address", i18n.ErrBadValue, "reason", "use a private address behind the server, such as a VM's"))
		} else {
			// What it takes in is of the family it sends on.
			for _, side := range []struct {
				name string
				list []string
			}{{"from", f.From}, {"to", f.To}} {
				if len(side.list) > 0 && !sameFamilies(side.list, []string{f.Address}) {
					fields = append(fields, i18n.Field(path+"."+side.name, i18n.ErrBadValue, "reason", "name addresses of the family of the address the traffic goes to"))
				}
			}
		}
		fields = checkNetworks(fields, path+".from", f.From)
		fields = checkNetworks(fields, path+".to", f.To)
	}
	if n := s.Bans.IPv6Network; n != 0 && (n < 48 || n > 128) {
		fields = append(fields, i18n.Field("spec.bans.ipv6Network", i18n.ErrBadValue, "reason", "use a network from /48 to /128"))
	}
	jails := map[string]bool{}
	for i, j := range s.Bans.Jails {
		if jails[j.Name] {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.bans.jails[%d].name", i), i18n.ErrBadValue, "reason", "give each watcher's settings once"))
		}
		jails[j.Name] = true
	}
	return invalid(fields)
}

// sameFamilies reports whether two lists of addresses share a family, so
// a rule naming both can match something.
func sameFamilies(a, b []string) bool {
	fam := func(list []string) map[bool]bool {
		out := map[bool]bool{}
		for _, s := range list {
			if p, ok := parseAddrOrPrefix(s); ok {
				out[p.Addr().Is4()] = true
			}
		}
		return out
	}
	fa, fb := fam(a), fam(b)
	return (fa[true] && fb[true]) || (fa[false] && fb[false])
}

func validateOpening(ctx context.Context, obj, old *store.Object[OpeningSpec, OpeningStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	switch {
	case s.Owner == "":
		fields = append(fields, i18n.Field("spec.owner", i18n.ErrRequired))
	case !s.Owner.Valid():
		fields = append(fields, i18n.Field("spec.owner", i18n.ErrBadValue, "reason", "name a resource by its ID"))
	}
	if strings.TrimSpace(s.OwnerKind) == "" {
		fields = append(fields, i18n.Field("spec.ownerKind", i18n.ErrRequired))
	}
	if old != nil && old.Spec.Owner != s.Owner {
		fields = append(fields, i18n.Field("spec.owner", i18n.ErrBadValue, "reason", "the resource openings are for can't change"))
	}
	for i, err := range checkOpenings(s.Openings) {
		fields = append(fields, i18n.Field(fmt.Sprintf("spec.openings[%d]", i), i18n.ErrBadValue, "reason", err))
	}
	for i, err := range checkRoutes(s.Routes) {
		fields = append(fields, i18n.Field(fmt.Sprintf("spec.routes[%d]", i), i18n.ErrBadValue, "reason", err))
	}
	if rd, ok := store.ReaderFrom(ctx); ok {
		elsewhere, err := routesElsewhere(ctx, rd, s)
		if err != nil {
			return err
		}
		if elsewhere {
			fields = append(fields, ErrRouteElsewhere.New().At("spec.routes"))
		}
	}
	return invalid(fields)
}

// checkRoutes says what is wrong with each route, by index. A route takes
// what arrives on one interface from private networks alone, since what
// leaves behind the server's address must be the server's own business.
func checkRoutes(routes []capabilities.FirewallRoute) map[int]string {
	out := map[int]string{}
	ifaces := map[string]bool{}
	for i, r := range routes {
		switch {
		case !ifaceNamePattern.MatchString(r.Interface) || r.Interface == "lo" || ifaces[r.Interface]:
			out[i] = "name an interface of the owner's own, once"
		case len(r.Networks) == 0:
			out[i] = "name the networks the traffic comes from"
		case r.Description == "" || !nftComment(r.Description):
			out[i] = "say what the route is for in a few plain words"
		}
		for _, p := range r.Networks {
			if !privateNetwork(p) {
				out[i] = "route private networks only, such as 10.8.0.0/24"
			}
		}
		ifaces[r.Interface] = true
	}
	return out
}

// privateRanges are the networks RFC 1918 and RFC 4193 set aside for
// private use.
var privateRanges = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("fc00::/7"),
}

// privateNetwork reports whether a network lies wholly inside one of the
// private ranges.
func privateNetwork(p netip.Prefix) bool {
	if !p.IsValid() || p.Addr().Zone() != "" || p.Addr().Is4In6() {
		return false
	}
	for _, r := range privateRanges {
		if p.Bits() >= r.Bits() && r.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

// checkOpenings says what is wrong with each opening, by index.
func checkOpenings(openings []capabilities.FirewallOpening) map[int]string {
	out := map[int]string{}
	names := map[string]bool{}
	for i, o := range openings {
		switch {
		case o.Name == "" || names[o.Name] || !nftComment(o.Name):
			out[i] = "give each opening a short name of its own"
		case o.Protocol != "tcp" && o.Protocol != "udp":
			out[i] = "use tcp or udp"
		case o.Port == 0 || (o.ToPort != 0 && o.ToPort <= o.Port):
			out[i] = "use a port, or a range whose last port comes after its first"
		case o.Forward != nil && (!o.Forward.Address.IsValid() || !o.Forward.Address.IsPrivate()):
			out[i] = "forward to a private address behind the server"
		case o.Forward != nil && o.Forward.Port != 0 && o.ToPort != 0:
			out[i] = "a range is forwarded to the same ports"
		case !openingFamiliesMeet(o):
			out[i] = "let in networks of the family of the addresses it opens on, or forwards to"
		}
		for _, p := range o.From {
			if !p.IsValid() {
				out[i] = "name the networks let in"
			}
		}
		for _, a := range o.To {
			if !a.IsValid() {
				out[i] = "name the server's addresses"
			}
		}
		names[o.Name] = true
	}
	return out
}

// openingFamiliesMeet reports whether the networks an opening names can
// reach the addresses it names, or the one it forwards to. What it opens
// on every address of its owner is held to the families of those
// addresses as the firewall renders it.
func openingFamiliesMeet(o capabilities.FirewallOpening) bool {
	var to []string
	for _, a := range o.To {
		if a.IsValid() {
			to = append(to, a.Unmap().String())
		}
	}
	var target netip.Addr
	if o.Forward != nil {
		target = o.Forward.Address
	}
	return familiesMeet(prefixes(o.From), to, target)
}

var nftCommentPattern = lazyregexp.New(`^[A-Za-z0-9 ._:/()-]{1,64}$`)

func nftComment(s string) bool { return nftCommentPattern.MatchString(s) }

// addressOwners says whom a change of an address is for when it is what
// network.addresses makes for someone: dedicating a free address to an
// owner, as a dedicated or a mail address, or freeing it when the owner
// goes. Nothing else of the address may change with it.
func addressOwners(obj, old *store.Object[AddressSpec, AddressStatus]) ([]store.ID, bool) {
	if old == nil || obj.Deleted() {
		return nil, false
	}
	allocated := func(r capabilities.AddressRole) bool {
		return r == capabilities.AddressDedicated || r == capabilities.AddressMail
	}
	before, after := old.Spec, obj.Spec
	if !allocated(before.Role) || !allocated(after.Role) {
		return nil, false
	}
	before.Owner, before.Role, before.Outbound = "", "", false
	after.Owner, after.Role, after.Outbound = "", "", false
	if !reflect.DeepEqual(before, after) {
		return nil, false
	}
	switch from, to := old.Spec.Owner, obj.Spec.Owner; {
	case from == "" && to != "", from == to && to != "":
		return []store.ID{to}, true
	case from != "" && to == "" && !obj.Spec.Outbound:
		return []store.ID{from}, true
	}
	return nil, false
}

// bridgeOwners says whom a change of a bridge is for when it is what
// network.bridges makes for what attaches: a bridge made for one, one
// joining or leaving a bridge, or the last of them leaving a bridge made
// for them, which goes with it. Nothing else of the bridge may change.
func bridgeOwners(obj, old *store.Object[BridgeSpec, BridgeStatus]) ([]store.ID, bool) {
	switch {
	case old == nil:
		if !obj.Spec.Auto || len(obj.Spec.Users) != 1 {
			return nil, false
		}
		return slices.Clone(obj.Spec.Users), true
	case obj.Deleted():
		if !old.Spec.Auto || len(old.Spec.Users) != 1 {
			return nil, false
		}
		return slices.Clone(old.Spec.Users), true
	}
	before, after := old.Spec, obj.Spec
	before.Users, after.Users = nil, nil
	if !reflect.DeepEqual(before, after) {
		return nil, false
	}
	var changed []store.ID
	for _, id := range obj.Spec.Users {
		if !slices.Contains(old.Spec.Users, id) {
			changed = append(changed, id)
		}
	}
	for _, id := range old.Spec.Users {
		if !slices.Contains(obj.Spec.Users, id) {
			changed = append(changed, id)
		}
	}
	return changed, len(changed) > 0
}
