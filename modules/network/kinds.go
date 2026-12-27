package network

import (
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Every kind of the network module belongs to the server: only its admins
// change how the server reaches the world (network.* is a server-only
// permission), whatever a resource is dedicated to.

// SettingsSpec is the server's name and how its network is checked.
type SettingsSpec struct {
	Hostname string `json:"hostname" minLength:"1" maxLength:"63" pattern:"^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$" doc:"The server's host name, without its domain" example:"server1"`
	// Domain makes the fully qualified name with the host name, which
	// /etc/hosts gives so mail and certificates name the server right.
	Domain string `json:"domain,omitempty" maxLength:"190" doc:"The domain the server's name is in; with the host name it is the server's fully qualified name" example:"example.com"`
	// Blocklists are the DNS blocklists addresses are checked against.
	Blocklists []string `json:"blocklists,omitempty" maxItems:"20" doc:"The DNS blocklists the server's addresses are checked against, by the zone they answer in" example:"[\"zen.spamhaus.org\"]"`
	// MailProbe is the mail server the outbound mail check connects to.
	MailProbe string `json:"mailProbe,omitempty" doc:"The mail server the outbound mail check connects to, as host:port on port 25" example:"gmail-smtp-in.l.google.com:25"`
}

// SettingsStatus is what the network module last saw of the server.
type SettingsStatus struct {
	store.Status
	FQDN string `json:"fqdn,omitempty" doc:"The server's fully qualified name, as it is set"`
	// Confirmed is the network configuration someone last kept, so the
	// resync puts back that one without asking again.
	Confirmed   string     `json:"confirmed,omitempty" doc:"A fingerprint of the network configuration someone last kept"`
	ConfirmedAt *time.Time `json:"confirmedAt,omitempty" doc:"When it was kept"`
	// RolledBack is a configuration that went back because nobody kept it,
	// which isn't tried again until it changes or someone applies it again.
	RolledBack   string     `json:"rolledBack,omitempty" doc:"A fingerprint of the network configuration that was rolled back because nobody kept it, or someone undid it"`
	RolledBackAt *time.Time `json:"rolledBackAt,omitempty" doc:"When it was rolled back"`
	// Undone says someone went back to the configuration before by hand,
	// rather than its time running out.
	Undone bool `json:"undone,omitempty" doc:"Whether someone undid the change from the panel, rather than its time running out"`
	// Mail is how the last outbound mail check went.
	Mail *MailCheck `json:"mail,omitempty" doc:"How the last check of outgoing mail went"`
}

// MailCheck is whether mail can leave the server on port 25.
type MailCheck struct {
	Target string    `json:"target" doc:"The mail server tried"`
	Source string    `json:"source,omitempty" doc:"The server's address the connection came from"`
	Open   bool      `json:"open" doc:"Whether the mail server answered, so port 25 isn't blocked"`
	Result string    `json:"result,omitempty" doc:"What the mail server answered, or why the connection failed"`
	At     time.Time `json:"at" doc:"When the check ran"`
	// Since is when a check first found the port blocked, of those that did
	// one after the other up to this one.
	Since time.Time `json:"since,omitzero" doc:"Since when mail can't leave, as far as the checks tell"`
}

// Interface types.
const (
	TypeEthernet = "ethernet"
	TypeBond     = "bond"
	TypeVLAN     = "vlan"
)

// DHCP modes.
const (
	DHCPNone = "none"
	DHCPv4   = "ipv4"
	DHCPv6   = "ipv6"
	DHCPBoth = "both"
)

// InterfaceSpec is how Racksail configures one network interface: a
// network card, a bond of several, or a VLAN on one. Addresses are
// resources of their own on top.
type InterfaceSpec struct {
	Name string `json:"name" minLength:"1" maxLength:"15" pattern:"^[A-Za-z0-9_.-]{1,15}$" doc:"The interface's name, such as enp1s0, bond0 or vlan100" example:"enp1s0"`
	Type string `json:"type" enum:"ethernet,bond,vlan" doc:"A network card, a bond of several, or a VLAN on another interface"`
	// MAC matches a network card by its address rather than its name.
	MAC string `json:"mac,omitempty" pattern:"^([0-9a-f]{2}:){5}[0-9a-f]{2}$" doc:"The network card's MAC address, to find it by that rather than by its name"`
	// Members are the network cards of a bond.
	Members    []string `json:"members,omitempty" doc:"The network cards a bond is made of"`
	BondMode   string   `json:"bondMode,omitempty" enum:"active-backup,802.3ad,balance-alb,balance-tlb,balance-rr,balance-xor,broadcast" doc:"How a bond uses its cards: active-backup keeps one in reserve, 802.3ad (LACP) needs a switch that does it"`
	HashPolicy string   `json:"hashPolicy,omitempty" enum:"layer2,layer3+4,layer2+3" doc:"How an 802.3ad or balance-xor bond spreads traffic over its cards"`
	// Parent and VLAN make a VLAN interface.
	Parent string `json:"parent,omitempty" doc:"The interface a VLAN runs on"`
	VLAN   int    `json:"vlan,omitempty" minimum:"0" maximum:"4094" doc:"The VLAN's tag, from 1 to 4094"`
	MTU    int    `json:"mtu,omitempty" minimum:"0" maximum:"65535" doc:"The largest packet the interface sends, in bytes; the network's default when left out"`
	DHCP   string `json:"dhcp,omitempty" enum:"none,ipv4,ipv6,both" doc:"Which addresses the interface gets from the network's DHCP server"`
	// AcceptRA takes IPv6 addresses and routes from router advertisements.
	AcceptRA *bool    `json:"acceptRa,omitempty" doc:"Whether the interface takes IPv6 addresses and routes from router advertisements; yes when left out"`
	DNS      []string `json:"dns,omitempty" doc:"The DNS servers to use, besides any DHCP gives" example:"[\"9.9.9.9\"]"`
	Domains  []string `json:"domains,omitempty" doc:"Domains to search names in"`
	// Optional interfaces don't hold up the server's boot until they have
	// a link.
	Optional bool   `json:"optional,omitempty" doc:"Whether the server boots without waiting for this interface"`
	Note     string `json:"note,omitempty" maxLength:"500" doc:"Notes for the people who run the server"`
}

// InterfaceStatus is what Racksail last saw of an interface.
type InterfaceStatus struct {
	store.Status
	Present     bool   `json:"present" doc:"Whether the interface exists on the server"`
	Up          bool   `json:"up,omitempty" doc:"Whether it is up"`
	Carrier     bool   `json:"carrier,omitempty" doc:"Whether it has a link"`
	NetworkFile string `json:"networkFile,omitempty" doc:"The systemd-networkd file that configures it; when it isn't Racksail's, Racksail's settings for it don't apply"`
}

// AddressSpec is one of the server's IP addresses: what it is for, who it
// is dedicated to, and where the world reaches it.
type AddressSpec struct {
	Address string `json:"address" minLength:"2" maxLength:"45" doc:"The address" example:"203.0.113.10"`
	Prefix  int    `json:"prefix" minimum:"1" maximum:"128" doc:"The length of its network's prefix, such as 24 or 64" example:"24"`
	// Interface is where it is: an interface or a bridge.
	Interface string `json:"interface" minLength:"1" maxLength:"15" doc:"The interface or bridge it is on" example:"enp1s0"`
	// External addresses are configured by something else, such as DHCP
	// or the installer's settings: Racksail records them for their roles
	// and leaves the interface alone. Racksail puts the others on their
	// interface itself.
	External bool                     `json:"external,omitempty" doc:"Whether something other than Racksail configures the address, such as DHCP or the installer's settings; Racksail then only records it for its role"`
	Role     capabilities.AddressRole `json:"role" enum:"shared,dedicated,nameserver,mail,reserved" doc:"What the address is for: shared by every site without its own, dedicated to one account, reseller or site, a nameserver's, outgoing mail's, or reserved for nothing"`
	// Owner is what a dedicated or mail address belongs to.
	Owner store.ID `json:"owner,omitempty" doc:"The account, reseller or site a dedicated address belongs to, or the account whose mail leaves from it"`
	// Public is the address the world reaches this one at, when the server
	// is behind NAT, as many cloud servers and home networks are.
	Public string `json:"public,omitempty" doc:"The public address NAT maps this one to, for servers behind NAT; DNS records name it" example:"198.51.100.20"`
	// Outbound sends everything the owner account sends from this address.
	Outbound bool `json:"outbound,omitempty" doc:"Whether everything the account it is dedicated to sends leaves from this address"`
	// ReverseName is the name its PTR record should give.
	ReverseName string `json:"reverseName,omitempty" maxLength:"253" doc:"The name the address's reverse DNS should give; Racksail keeps it where this server serves the reverse zone" example:"mail.example.com"`
	// Nameserver is the nameserver name this address answers for.
	Nameserver string `json:"nameserver,omitempty" maxLength:"253" doc:"For a nameserver address, the nameserver's name, which gets an address record" example:"ns1.example.com"`
	// Failover is set for an address a provider can move between servers.
	Failover *FailoverSpec `json:"failover,omitempty" doc:"For a floating or failover address, the provider that routes it"`
	Note     string        `json:"note,omitempty" maxLength:"500" doc:"Notes for the people who run the server"`
}

// FailoverSpec is the provider account that routes a failover address.
type FailoverSpec struct {
	Provider store.ID `json:"provider" doc:"The failover provider account the address belongs to"`
}

// AddressStatus is what Racksail last saw of an address.
type AddressStatus struct {
	store.Status
	Present      bool              `json:"present" doc:"Whether the address is on the server"`
	ReverseNames []string          `json:"reverseNames,omitempty" doc:"The names its reverse DNS gave at the last check"`
	Blocklists   []BlocklistResult `json:"blocklists,omitempty" doc:"What the DNS blocklists said at the last check"`
	Listed       bool              `json:"listed,omitempty" doc:"Whether a blocklist listed the address at the last check"`
	CheckedAt    *time.Time        `json:"checkedAt,omitempty" doc:"When it was last checked"`
	// RoutedHere is whether its failover provider routes it to this server.
	RoutedHere *bool `json:"routedHere,omitempty" doc:"For a failover address, whether its provider routes it to this server"`
}

// BlocklistResult is one blocklist's answer for an address.
type BlocklistResult struct {
	Zone   string `json:"zone" doc:"The blocklist" example:"zen.spamhaus.org"`
	Listed bool   `json:"listed" doc:"Whether it lists the address"`
	// Codes are the 127.0.0.x answers, which say why it is listed.
	Codes []string `json:"codes,omitempty" doc:"What the blocklist answered, which says why the address is listed"`
	Error string   `json:"error,omitempty" doc:"Why the blocklist couldn't be asked"`
}

// RouteSpec is a gateway or a route. With a source it is policy routing:
// traffic from the source's addresses leaves through this gateway, as an
// extra block of addresses with its own gateway needs.
type RouteSpec struct {
	// Destination is a network, or empty for the default route.
	Destination string `json:"destination,omitempty" doc:"The network reached through the gateway; the default route when left out" example:"198.51.100.0/24"`
	Gateway     string `json:"gateway" minLength:"2" doc:"The gateway's address; an IPv6 link-local gateway such as fe80::1 works too" example:"203.0.113.1"`
	Interface   string `json:"interface" minLength:"1" maxLength:"15" doc:"The interface or bridge the gateway is on" example:"enp1s0"`
	// Source routes only traffic from these addresses this way.
	Source string `json:"source,omitempty" doc:"Route only traffic from this network this way, for a block of addresses with a gateway of its own" example:"198.51.100.64/28"`
	Metric int    `json:"metric,omitempty" minimum:"0" maximum:"4294967295" doc:"The route's preference; lower wins"`
	// OnLink reaches a gateway outside the interface's networks, as some
	// providers set up.
	OnLink bool   `json:"onLink,omitempty" doc:"Whether the gateway is reached directly even though it isn't in the interface's network, as some providers require"`
	Note   string `json:"note,omitempty" maxLength:"500" doc:"Notes for the people who run the server"`
}

// RouteStatus is what Racksail last saw of a route.
type RouteStatus struct {
	store.Status
	Present bool `json:"present" doc:"Whether the route is in the server's routing tables"`
	Table   int  `json:"table,omitempty" doc:"The routing table a source route is in"`
}

// BridgeSpec is a bridge VMs and containers attach to.
type BridgeSpec struct {
	Name string                  `json:"name" minLength:"1" maxLength:"15" pattern:"^rsbr[0-9]{1,5}$" doc:"The bridge's interface, which VMs and containers attach to" example:"rsbr0"`
	Mode capabilities.BridgeMode `json:"mode" enum:"lan,nat,isolated" doc:"lan puts what attaches on the local network; nat gives it private addresses behind the server's; isolated reaches nothing else"`
	// Uplink is the interface a lan bridge bridges; its addresses move to
	// the bridge.
	Uplink string `json:"uplink,omitempty" doc:"For a lan bridge, the interface it bridges; that interface's addresses move to the bridge"`
	// MAC and IAID are what the local network knows the interface by, which
	// a lan bridge goes on with: with others, a DHCP server would give the
	// server another address.
	MAC  string `json:"mac,omitempty" pattern:"^([0-9a-f]{2}:){5}[0-9a-f]{2}$" doc:"For a lan bridge, its MAC address; the one of the interface it bridges when left out, so the local network still knows the server by it" example:"52:54:00:12:34:56"`
	IAID uint32 `json:"iaid,omitempty" doc:"For a lan bridge, its number in what it asks DHCP servers; the one of the interface it bridges when left out, so they give the server the same address"`
	// Subnets are a nat or isolated bridge's networks; the bridge takes the
	// first address of each and hands out the rest.
	Subnets []string `json:"subnets,omitempty" doc:"For a nat or isolated bridge, its networks; the server takes the first address of each and hands out the rest" example:"[\"10.64.0.0/24\"]"`
	STP     bool     `json:"stp,omitempty" doc:"Whether the bridge takes part in the spanning tree protocol"`
	// Users are the resources attached to it.
	Users []store.ID `json:"users,omitempty" doc:"The VMs and containers attached to it"`
	// Auto bridges were made for their users and go with the last of them.
	Auto bool   `json:"auto,omitempty" doc:"Whether the bridge was made for what attaches to it, and goes when the last of them does"`
	Note string `json:"note,omitempty" maxLength:"500" doc:"Notes for the people who run the server"`
}

// BridgeStatus is what Racksail last saw of a bridge.
type BridgeStatus struct {
	store.Status
	Present bool `json:"present" doc:"Whether the bridge exists on the server"`
	Carrier bool `json:"carrier,omitempty" doc:"Whether anything attached has a link"`
}

// FirewallSpec is the server's firewall. Incoming traffic is dropped unless
// something here, a module that is active, or a resource's opening lets it
// in.
type FirewallSpec struct {
	// SSH stays open so the server can always be reached.
	SSH SSHAccess `json:"ssh" doc:"How SSH is reached, which stays open so the server can always be reached"`
	// Allow may reach every port and is never banned; Deny reaches nothing.
	Allow []string `json:"allow,omitempty" doc:"Addresses and networks that reach every port and are never banned" example:"[\"198.51.100.7\"]"`
	Deny  []string `json:"deny,omitempty" doc:"Addresses and networks that reach nothing" example:"[\"203.0.113.0/24\"]"`
	// Countries are blocked by the address lists the regional internet
	// registries publish.
	Countries []string `json:"countries,omitempty" doc:"Countries to block, by ISO 3166 code, from the address lists the regional internet registries publish" example:"[\"KP\"]"`
	// RateLimits drop new connections from one address above a rate.
	RateLimits []RateLimit `json:"rateLimits,omitempty" doc:"Ports where one address may open only so many new connections"`
	// Rules are the admin's own, checked before the open ports.
	Rules []Rule `json:"rules,omitempty" doc:"Your own rules, checked after the rate limits and before the ports modules open"`
	// Forwards send traffic for a port of the server on to an address
	// behind it.
	Forwards []Forward `json:"forwards,omitempty" doc:"Ports whose traffic goes on to an address behind the server, such as a VM's"`
	// LogDrops logs what is dropped, a few lines a minute.
	LogDrops bool `json:"logDrops,omitempty" doc:"Whether dropped traffic is logged, a few lines a minute"`
	// Bans are what the brute-force watchers do.
	Bans BanSettings `json:"bans" doc:"How addresses that keep failing to sign in are banned"`
}

// SSHAccess is how SSH is reached.
type SSHAccess struct {
	Port int `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"The port SSH listens on; 22 when left out"`
	// Ports are the others sshd listens on, as Port and ListenAddress
	// lines can name several.
	Ports []int `json:"ports,omitempty" maxItems:"16" doc:"Other ports SSH listens on, which stay open the same way"`
	// From limits SSH to some networks; everyone when empty.
	From []string `json:"from,omitempty" doc:"Networks SSH is open to; everyone when left out"`
}

// RateLimit drops new connections from one address above a rate.
type RateLimit struct {
	Protocol string `json:"protocol" enum:"tcp,udp" doc:"tcp or udp"`
	Port     int    `json:"port" minimum:"1" maximum:"65535" doc:"The port" example:"22"`
	Rate     int    `json:"rate" minimum:"1" doc:"New connections one address may open per period" example:"10"`
	Per      string `json:"per" enum:"second,minute,hour" doc:"The period"`
	Burst    int    `json:"burst,omitempty" minimum:"0" doc:"How many more it may open at once before the rate counts"`
}

// Rule is an admin's own firewall rule.
type Rule struct {
	Name     string   `json:"name" minLength:"1" maxLength:"60" doc:"What the rule is called" example:"Office VPN"`
	Protocol string   `json:"protocol,omitempty" enum:"tcp,udp" doc:"tcp or udp; both when left out, without ports"`
	Ports    []string `json:"ports,omitempty" doc:"Ports or ranges such as 8000-8100" example:"[\"8080\"]"`
	From     []string `json:"from,omitempty" doc:"Where the traffic comes from; anywhere when left out"`
	To       []string `json:"to,omitempty" doc:"Which of the server's addresses it is for; any when left out"`
	Action   string   `json:"action" enum:"accept,drop,reject" doc:"Let it in, drop it, or refuse it"`
}

// Forward sends traffic for a port on to an address behind the server.
type Forward struct {
	Name     string   `json:"name" minLength:"1" maxLength:"60" doc:"What the forward is for" example:"Game server"`
	Protocol string   `json:"protocol" enum:"tcp,udp" doc:"tcp or udp"`
	Ports    string   `json:"ports" doc:"The server's port, or a range such as 8000-8100" example:"25565"`
	Address  string   `json:"address" doc:"Where the traffic goes" example:"10.64.0.12"`
	Port     int      `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"The port there; the same port when left out"`
	From     []string `json:"from,omitempty" doc:"Where the traffic may come from; anywhere when left out"`
	To       []string `json:"to,omitempty" doc:"Which of the server's addresses it arrives at; any when left out"`
}

// BanSettings are what the brute-force watchers do.
type BanSettings struct {
	// Disabled turns every watcher off.
	Disabled bool   `json:"disabled,omitempty" doc:"Whether the brute-force watchers are off"`
	Jails    []Jail `json:"jails,omitempty" doc:"Each watcher's settings; the defaults for those left out"`
	// Ignore are never banned, besides the allow list.
	Ignore []string `json:"ignore,omitempty" doc:"Addresses and networks never banned, besides the allow list"`
	// Escalate doubles a repeat offender's ban each time, up to a week.
	Escalate *bool `json:"escalate,omitempty" doc:"Whether an address banned again within a day is banned twice as long, up to a week; yes when left out"`
	// IPv6Network is the size of the network an IPv6 address's failures
	// count for and its ban covers, since one customer is given a whole
	// network to pick addresses from.
	IPv6Network int `json:"ipv6Network,omitempty" minimum:"0" maximum:"128" doc:"How many leading bits of an IPv6 address make the network its failures count for and its ban covers, from 48 to 128; 64 when left out"`
}

// defaultIPv6Network is the network an IPv6 address is banned with.
const defaultIPv6Network = 64

// ipv6Network is the size of the network an IPv6 address is banned with.
func (s BanSettings) ipv6Network() int {
	if s.IPv6Network >= 48 && s.IPv6Network <= 128 {
		return s.IPv6Network
	}
	return defaultIPv6Network
}

// Jail is one watcher's settings.
type Jail struct {
	Name     string `json:"name" enum:"ssh,sftp,panel,mail,wordpress,smb,webdav" doc:"What the watcher watches"`
	Disabled bool   `json:"disabled,omitempty" doc:"Whether this watcher is off"`
	// MaxRetry failures within FindTime ban an address for BanTime.
	MaxRetry int `json:"maxRetry,omitempty" minimum:"0" maximum:"1000" doc:"Failures that ban an address"`
	FindTime int `json:"findTime,omitempty" minimum:"0" doc:"Seconds within which the failures count"`
	BanTime  int `json:"banTime,omitempty" minimum:"0" doc:"Seconds an address stays banned"`
}

// FirewallStatus is what Racksail last applied.
type FirewallStatus struct {
	store.Status
	// Open lists what is open and why, for the screens.
	Open []OpenPort `json:"open,omitempty" doc:"What is open, and why"`
	// Countries is about the address lists of countries.
	Countries *CountryData `json:"countries,omitempty" doc:"The country address lists, as last downloaded"`
	// Jails are the brute-force watchers as they run, with the defaults
	// for what the spec leaves out.
	Jails []Jail `json:"jails,omitempty" doc:"The brute-force watchers as they run, defaults filled in"`
}

// OpenPort is one opening of the firewall as applied.
type OpenPort struct {
	Protocol string   `json:"protocol" doc:"tcp or udp"`
	Ports    string   `json:"ports" doc:"The port or range" example:"443"`
	From     []string `json:"from,omitempty" doc:"Who may reach it; everyone when left out"`
	To       []string `json:"to,omitempty" doc:"Which of the server's addresses; all when left out"`
	// Source says why it is open: core (SSH and the panel), module, owner
	// or rule.
	Source      string   `json:"source" enum:"core,module,owner,rule,forward" doc:"Why it is open: the panel and SSH, a module that is active, a resource, your own rule or a forward"`
	Module      string   `json:"module,omitempty" doc:"The module whose port it is"`
	Owner       store.ID `json:"owner,omitempty" doc:"The resource it is open for"`
	Description string   `json:"description,omitempty" doc:"What it is for"`
}

// CountryData describes the downloaded country lists.
type CountryData struct {
	UpdatedAt  *time.Time         `json:"updatedAt,omitempty" doc:"When the registries' lists were last downloaded"`
	Registries []string           `json:"registries,omitempty" doc:"The registries whose lists were read"`
	Blocked    map[string]int     `json:"blocked,omitempty" doc:"How many networks are blocked for each blocked country"`
	Error      string             `json:"error,omitempty" doc:"Why the last download failed"`
	Missing    []string           `json:"missing,omitempty" doc:"Blocked countries the lists have no addresses for"`
	Sizes      map[string]IPCount `json:"sizes,omitempty" doc:"How many IPv4 and IPv6 networks each country has"`
}

// IPCount counts a country's networks.
type IPCount struct {
	V4 int `json:"v4" doc:"IPv4 networks"`
	V6 int `json:"v6" doc:"IPv6 networks"`
}

// BanInput bans an address by hand.
type BanInput struct {
	Address string `json:"address" minLength:"2" doc:"The address or network to ban" example:"203.0.113.66"`
	// Seconds is how long; a day when zero.
	Seconds int    `json:"seconds,omitempty" minimum:"0" maximum:"31536000" doc:"How long the ban lasts, in seconds; a day when left out"`
	Reason  string `json:"reason,omitempty" maxLength:"200" doc:"Why, for the list of bans"`
}

// UnbanInput lifts a ban.
type UnbanInput struct {
	Address string `json:"address" minLength:"2" doc:"The banned address" example:"203.0.113.66"`
}

// OpeningSpec is what a resource asked the firewall to let in, through the
// network.firewall capability.
type OpeningSpec struct {
	Owner     store.ID                       `json:"owner" doc:"The resource the openings are for"`
	OwnerKind string                         `json:"ownerKind" doc:"Its kind, such as containers.app"`
	Openings  []capabilities.FirewallOpening `json:"openings" doc:"What it asked to let in"`
	// Routes let what arrives on its own interfaces through the server.
	Routes []capabilities.FirewallRoute `json:"routes,omitempty" doc:"What arrives on its own interfaces, such as a VPN's, that it asked to let through the server"`
}

// OpeningStatus is what Racksail last applied.
type OpeningStatus struct {
	store.Status
}

// Failover providers.
const (
	ProviderHetznerCloud = "hetzner-cloud"
	ProviderHetznerRobot = "hetzner-robot"
	ProviderDigitalOcean = "digitalocean"
	ProviderVultr        = "vultr"
	ProviderLinode       = "linode"
)

// FailoverProviderSpec is an account at a provider whose floating or
// failover addresses can be moved to this server.
type FailoverProviderSpec struct {
	Provider string `json:"provider" doc:"The provider, as its failover provider is named: hetzner-cloud, hetzner-robot, digitalocean, vultr, linode, or one an add-on adds" example:"hetzner-cloud"`
	Name     string `json:"name" minLength:"1" maxLength:"60" doc:"What the account is called here" example:"Hetzner project"`
	// Token is an API token; Username and Password sign in where a
	// provider uses them, as Hetzner's Robot does.
	Token    string `json:"token,omitempty" doc:"The API token, kept as a secret"`
	Username string `json:"username,omitempty" maxLength:"200" doc:"The API user, for providers that use one"`
	Password string `json:"password,omitempty" doc:"The API user's password, kept as a secret"`
	// Server is this server at the provider, which addresses are moved to.
	Server string `json:"server" minLength:"1" maxLength:"64" doc:"This server's ID at the provider, which addresses are moved to: a server number, droplet, instance or Linode ID, or for Hetzner's Robot its main address" example:"4711"`
}

// FailoverProviderStatus is what the provider said last.
type FailoverProviderStatus struct {
	store.Status
	Addresses []FailoverAddress `json:"addresses,omitempty" doc:"The account's movable addresses and where they're routed"`
	CheckedAt *time.Time        `json:"checkedAt,omitempty" doc:"When the provider was last asked"`
}

// FailoverAddress is one movable address at a provider.
type FailoverAddress struct {
	Address string `json:"address" doc:"The address" example:"198.51.100.40"`
	// Target is the provider's ID of the server it is routed to; empty
	// when it isn't routed anywhere.
	Target string `json:"target,omitempty" doc:"The provider's ID of the server it is routed to"`
	Here   bool   `json:"here" doc:"Whether it is routed to this server"`
	ID     string `json:"id,omitempty" doc:"The provider's own ID of the address"`
}

// The ports of what the network module itself keeps open.
const defaultSSHPort = 22
