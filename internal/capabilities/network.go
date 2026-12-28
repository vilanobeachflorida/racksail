package capabilities

import (
	"context"
	"net/netip"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The network module, which is always on, provides three capabilities:
// the server's addresses, bridges for VMs and containers, and openings in
// its firewall.
var (
	// Addresses is network.addresses: the server's IP addresses with their
	// roles, and addresses dedicated to an account, a reseller or a site.
	Addresses = Define[AddressAllocation](Info{
		Name: "network.addresses", Title: "IP addresses",
		Description: "Says which of the server's addresses a site or an account is reached at, and dedicates free addresses to accounts, resellers and sites.",
	})
	// Bridges is network.bridges: bridges VMs and containers attach to.
	Bridges = Define[BridgeAllocation](Info{
		Name: "network.bridges", Title: "Network bridges",
		Description: "Makes the bridges VMs and containers attach to: on the local network, behind NAT, or isolated.",
	})
	// Firewall is network.firewall: openings in the default-deny firewall
	// for what a resource serves.
	Firewall = Define[FirewallOpenings](Info{
		Name: "network.firewall", Title: "Firewall openings",
		Description: "Opens the firewall for what a resource serves, from everyone or from some networks, and closes it again when the resource goes.",
	})
)

// AddressAllocation answers which addresses resources are reached at.
type AddressAllocation interface {
	// Addresses lists the server's addresses that match a filter.
	Addresses(ctx context.Context, rd store.Reader, filter AddressFilter) ([]NetworkAddress, error)
	// For returns the addresses an owner is reached at: those dedicated to
	// it, or to the account or reseller it belongs to, and otherwise the
	// shared ones, IPv4 first.
	For(ctx context.Context, rd store.Reader, owner Owner) ([]NetworkAddress, error)
	// Assign returns the changes that dedicate a free address, or the one
	// asked for, to an owner. Assigning updates the DNS records that name
	// the address.
	Assign(ctx context.Context, rd store.Reader, req AddressRequest) (AddressPlan, error)
	// Release returns the changes that hand back the addresses dedicated
	// to an owner.
	Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error)
}

// AddressFailover is what network.addresses also does when the network
// module provides it: move a floating or failover address between the
// servers of a cluster through the provider account that routes it, as a
// standby pair failing over or back does.
type AddressFailover interface {
	// FailoverProvider returns the provider account that routes a
	// failover address now; ok is false for an address no provider
	// routes.
	FailoverProvider(ctx context.Context, rd store.Reader, address store.ID) (provider store.ID, ok bool, err error)
	// Route returns the change that routes a failover address through
	// another of the provider's accounts, one that reaches the server it
	// moves to; none when that account routes it already.
	Route(ctx context.Context, rd store.Reader, address, provider store.ID) ([]changeset.Change, error)
	// TakeOver returns the change that has the server the address is
	// placed on take it over from wherever it is routed now.
	TakeOver(ctx context.Context, rd store.Reader, address store.ID) ([]changeset.Change, error)
}

// AddressRole is what an address is for.
type AddressRole string

// Address roles.
const (
	// AddressShared addresses serve every site and account without one of
	// its own.
	AddressShared AddressRole = "shared"
	// AddressDedicated addresses belong to one account, reseller or site.
	AddressDedicated AddressRole = "dedicated"
	// AddressNameserver addresses answer for the server's nameservers.
	AddressNameserver AddressRole = "nameserver"
	// AddressMail addresses send outgoing mail.
	AddressMail AddressRole = "mail"
	// AddressReserved addresses aren't given to anything.
	AddressReserved AddressRole = "reserved"
)

// NetworkAddress is one of the server's addresses.
type NetworkAddress struct {
	ID store.ID `json:"id" doc:"The address's resource"`
	// IP is the address on the server's interface.
	IP        netip.Addr `json:"ip" doc:"The address on the server's interface" example:"203.0.113.10"`
	Prefix    int        `json:"prefix" doc:"The length of its network's prefix"`
	Interface string     `json:"interface" doc:"The interface it is on"`
	// Public is the address the world reaches it at when NAT maps a
	// private one, as on many cloud servers and home networks; DNS
	// records name it rather than IP.
	Public netip.Addr  `json:"public,omitzero" doc:"The public address NAT maps it to, when it is private"`
	Role   AddressRole `json:"role" enum:"shared,dedicated,nameserver,mail,reserved" doc:"What the address is for"`
	// Owner is the account, reseller or site it is dedicated to.
	Owner store.ID `json:"owner,omitempty" doc:"What the address is dedicated to"`
	// ReverseName is the name its PTR record gives.
	ReverseName string `json:"reverseName,omitempty" doc:"The name its reverse DNS gives"`
}

// Reached is the address DNS records name: the public one when NAT maps
// the address, otherwise the address itself.
func (a NetworkAddress) Reached() netip.Addr {
	if a.Public.IsValid() {
		return a.Public
	}
	return a.IP
}

// AddressFilter narrows a list of addresses.
type AddressFilter struct {
	// Role keeps addresses with this role; every role when empty.
	Role AddressRole
	// Family is 4 or 6; both when zero.
	Family int
	// Free keeps addresses nothing is dedicated to.
	Free bool
}

// AddressRequest asks for an address.
type AddressRequest struct {
	Owner Owner
	// Family is 4 or 6; Address, when set, is the address to dedicate.
	Family  int
	Address netip.Addr
	// Role is dedicated, or mail for an account's own outgoing address.
	Role AddressRole
}

// AddressPlan is what Assign answers.
type AddressPlan struct {
	Changes   []changeset.Change
	Addresses []NetworkAddress
}

// AddressAssigned is the event the network module publishes once an
// address is dedicated to an account, a reseller or a site, or freed,
// whichever change did it. What consumers make of where their resources
// are reached, such as a site's or a mail domain's address records, follows
// it: the resource it went to and the one it left, and what belongs to an
// account or a reseller it went to or left.
const AddressAssigned = "network.address.assigned"

// AddressAssignment is what network.address.assigned carries.
type AddressAssignment struct {
	Address string `json:"address" doc:"The address"`
	Role    string `json:"role" doc:"Its role now"`
	// Owner and Previous are whom it is dedicated to now and was before;
	// empty when it is or was free.
	Owner    store.ID `json:"owner,omitempty" doc:"The account, reseller or site it is dedicated to now; empty once it is freed"`
	Previous store.ID `json:"previous,omitempty" doc:"Whom it was dedicated to before; empty when it was free"`
}

// Concerns reports whether the assignment changes where something is
// reached that is reached at the addresses of the owners given, as a site
// is at its own, its account's or its account's reseller's.
func (a AddressAssignment) Concerns(owners ...store.ID) bool {
	for _, id := range owners {
		if id != "" && (id == a.Owner || id == a.Previous) {
			return true
		}
	}
	return false
}

// BridgeAllocation makes the bridges VMs and containers attach to.
type BridgeAllocation interface {
	// Bridges lists the server's bridges.
	Bridges(ctx context.Context, rd store.Reader) ([]NetworkBridge, error)
	// Ensure returns the bridge an owner attaches to, with the changes
	// that make it, or that add the owner to an existing bridge of the mode
	// asked for: bridges are shared, and one stays while anything uses it.
	Ensure(ctx context.Context, rd store.Reader, req BridgeRequest) (BridgePlan, error)
	// Release returns the changes that take an owner off its bridges, and
	// remove the bridges nothing else uses.
	Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error)
}

// BridgeLeaver is what a provider of network.bridges may also offer:
// taking an owner off one of its bridges while it stays on the others, as
// a machine that drops one of its network cards. Consumers check for it,
// and release every bridge only when the owner keeps none.
type BridgeLeaver interface {
	// Leave returns the changes that take an owner off one bridge, and
	// remove the bridge when nothing else uses it.
	Leave(ctx context.Context, rd store.Reader, owner, bridge store.ID) ([]changeset.Change, error)
}

// LANUplinks is what a provider of network.bridges may also offer: telling,
// before anything asks for one, whether a bridge on the local network can be
// had, as an import checks to put a card it can't bridge elsewhere rather
// than fail.
type LANUplinks interface {
	// LANUplink returns the interface a lan bridge asked for with uplink,
	// the default route's when it is empty, would bridge, and false when
	// there is none such a bridge could be made on.
	LANUplink(ctx context.Context, rd store.Reader, uplink string) (string, bool, error)
}

// BridgeMode is how a bridge reaches the network.
type BridgeMode string

// Bridge modes.
const (
	// BridgeLAN bridges an uplink, so what attaches gets an address on the
	// local network.
	BridgeLAN BridgeMode = "lan"
	// BridgeNAT gives what attaches private addresses behind the server's.
	BridgeNAT BridgeMode = "nat"
	// BridgeIsolated reaches nothing beyond what attaches to it.
	BridgeIsolated BridgeMode = "isolated"
)

// NetworkBridge is a bridge on the server.
type NetworkBridge struct {
	ID store.ID `json:"id" doc:"The bridge's resource"`
	// Name is the interface's name on the server, which VMs and containers
	// attach to.
	Name string     `json:"name" doc:"The bridge's interface" example:"rsbr0"`
	Mode BridgeMode `json:"mode" enum:"lan,nat,isolated" doc:"How the bridge reaches the network"`
	// Uplink is the interface a lan bridge bridges.
	Uplink string `json:"uplink,omitempty" doc:"The interface a LAN bridge bridges"`
	// Subnets are a nat or isolated bridge's networks. The bridge has the
	// first address of each, hands out the IPv4 addresses Leases lists by
	// DHCP, and announces the IPv6 network in router advertisements.
	Subnets []netip.Prefix `json:"subnets,omitempty" doc:"The networks a NAT or isolated bridge hands out addresses in"`
	// Leases are the addresses of a nat or isolated bridge's IPv4 network
	// its DHCP server hands out. The rest of the network, past the
	// bridge's own address and short of the broadcast address, is for
	// fixed addresses, which no lease ever takes.
	Leases []AddressRange `json:"leases,omitempty" doc:"The addresses a NAT or isolated bridge's DHCP server hands out; the rest of its IPv4 network is for fixed addresses"`
	// Users are the resources attached to it.
	Users []store.ID `json:"users,omitempty" doc:"The resources attached to it"`
}

// Leased reports whether the bridge's DHCP server may hand out addr, which
// a fixed address on the bridge therefore never is.
func (b NetworkBridge) Leased(addr netip.Addr) bool {
	for _, r := range b.Leases {
		if r.Contains(addr) {
			return true
		}
	}
	return false
}

// AddressRange is a run of addresses, from First to Last, both included.
type AddressRange struct {
	First netip.Addr `json:"first" doc:"Its first address" example:"10.64.0.128"`
	Last  netip.Addr `json:"last" doc:"Its last address" example:"10.64.0.254"`
}

// Contains reports whether addr is in the range.
func (r AddressRange) Contains(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.BitLen() == r.First.BitLen() && r.First.Compare(addr) <= 0 && addr.Compare(r.Last) <= 0
}

// BridgeRequest asks for a bridge.
type BridgeRequest struct {
	Owner Owner
	Mode  BridgeMode
	// Uplink picks the interface of a lan bridge; the default route's when
	// empty.
	Uplink string
	// IPv6 asks for a nat or isolated bridge that also hands out IPv6
	// addresses.
	IPv6 bool
	// Separate asks for a nat or isolated bridge that only resources of the
	// owner's scope attach to, apart from those of the server's own and of
	// other accounts, so none of them shares a network with another
	// tenant's. The network module keeps every scope's nat and isolated
	// bridges apart whether asked or not; consumers that rely on it check
	// that the answer's other users are of the owner's scope.
	Separate bool
}

// BridgePlan is what Ensure answers.
type BridgePlan struct {
	Changes []changeset.Change
	Bridge  NetworkBridge
}

// FirewallOpenings opens the firewall for what resources serve. The ports
// a module's manifest lists are opened while it is active without asking.
// The edge is the core's, so what it keeps for modules whichever are on,
// publications (edge.routes) and certificates for services
// (edge.certificates), opens its ports itself: each owns openings of
// tcp/80 and tcp/443, and publications udp/443 too, so those stay open on
// a server without web hosting while any of them is kept. A publication at
// a port in place of a name owns an opening of that port alone.
type FirewallOpenings interface {
	// Open returns the changes that make an owner's openings and routes the
	// ones asked for, replacing those it asked for before. Asking for none
	// of either closes them all.
	Open(ctx context.Context, rd store.Reader, req OpeningsRequest) ([]changeset.Change, error)
	// Close returns the changes that close every opening and route of an
	// owner.
	Close(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error)
	// Openings lists an owner's openings.
	Openings(ctx context.Context, rd store.Reader, owner store.ID) ([]FirewallOpening, error)
}

// AllFirewallOpenings is what network.firewall also does for the cluster
// module. The provider's firewall is the panel's own server's, so it leaves
// out what an owner placed on another server of the cluster opens, which
// the cluster opens in that server's firewall instead, and the cluster
// reads all of them at once. What gives resources ports of the server reads
// them too, to give none that is taken.
type AllFirewallOpenings interface {
	// AllOpenings returns every owner's openings, by owner, and with the
	// firewall's own ID the forwards people made in it.
	AllOpenings(ctx context.Context, rd store.Reader) (map[store.ID][]FirewallOpening, error)
}

// FirewallOpening lets traffic to a port in.
type FirewallOpening struct {
	// Name tells the owner's openings apart, such as "smtp".
	Name string `json:"name" doc:"What the owner calls the opening" example:"smtp"`
	// Protocol is tcp or udp; Port, with ToPort for a range, is where
	// traffic goes.
	Protocol string `json:"protocol" enum:"tcp,udp" doc:"tcp or udp"`
	Port     uint16 `json:"port" maximum:"65535" doc:"The port traffic is let in to" example:"25"`
	ToPort   uint16 `json:"toPort,omitempty" maximum:"65535" doc:"The last port of a range that starts at port"`
	// From lets in only these networks; everyone when empty.
	From []netip.Prefix `json:"from,omitempty" doc:"The networks let in; everyone when left out"`
	// To narrows it to some of the server's addresses, such as a site's
	// dedicated one. When empty it is all of them, but for an account's
	// or a reseller's resource, whose openings are on the addresses it is
	// reached at.
	To []netip.Addr `json:"to,omitempty" doc:"The server's addresses it applies to; when left out, all of them, or for an account's or a reseller's resource the addresses it is reached at"`
	// Forward sends what arrives on to an address behind the server, such
	// as a VM on a nat bridge, instead of to the server itself.
	Forward *PortForward `json:"forward,omitempty" doc:"Where what arrives is sent on to, when it isn't for the server itself"`
	// Description says what the opening is for, in the firewall's screens.
	Description string `json:"description" doc:"What the opening is for" example:"Mail from other servers"`
}

// PortForward sends traffic on to an address behind the server.
type PortForward struct {
	Address netip.Addr `json:"address" doc:"The address traffic is sent on to" example:"10.64.0.12"`
	Port    uint16     `json:"port,omitempty" maximum:"65535" doc:"The port it is sent to; the same port when left out"`
}

// OpeningsRequest asks for an owner's openings.
type OpeningsRequest struct {
	Owner    Owner
	Openings []FirewallOpening
	// Routes let what arrives on the owner's own interfaces through the
	// server, as a VPN's peers reach the home network and the internet.
	Routes []FirewallRoute
}

// FirewallRoute lets what arrives on an interface of the owner's, such as a
// VPN's own, pass through the server to its other networks and the
// internet, leaving behind the server's own address as what is on a NAT
// bridge does. The server forwards the route's address families from then
// on. Only an owner the server keeps for itself may route, since anything
// routed reaches every network the server does.
type FirewallRoute struct {
	// Interface is where the traffic arrives, such as wg0.
	Interface string `json:"interface" doc:"The interface traffic arrives on, such as a VPN's own" example:"wg0"`
	// Networks are the private networks it comes from.
	Networks []netip.Prefix `json:"networks" doc:"The private networks it comes from, which leave behind the server's own address" example:"[\"10.8.0.0/24\"]"`
	// Description says what the route is for, in the firewall's screens.
	Description string `json:"description" doc:"What the route is for" example:"WireGuard VPN wg0"`
}
