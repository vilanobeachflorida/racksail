package home

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// UPSSpec is a UPS that Network UPS Tools watches: plugged into this server,
// or reached through another machine's NUT server.
type UPSSpec struct {
	Name        string `json:"name" pattern:"^[a-z0-9][a-z0-9_-]{0,31}$" doc:"The UPS's name in Network UPS Tools: lowercase letters, digits, - and _" example:"rack"`
	Description string `json:"description,omitempty" maxLength:"200" doc:"What the UPS is, such as the one under the desk"`
	Connection  string `json:"connection" enum:"usb,serial,network" doc:"How the UPS is reached: plugged into this server by USB or a serial cable, or through another machine's NUT server on the network"`
	Driver      string `json:"driver,omitempty" pattern:"^[a-z0-9][a-z0-9_-]{0,63}$" doc:"The NUT driver; usbhid-ups for a USB UPS when left out, and needed for a serial one, such as apcsmart or blazer_ser" example:"usbhid-ups"`
	Port        string `json:"port,omitempty" maxLength:"220" doc:"Where a serial UPS is plugged in, such as /dev/ttyS0 or a link under /dev/serial/by-id; USB UPSes are found by themselves"`
	VendorID    string `json:"vendorId,omitempty" pattern:"^[0-9a-fA-F]{4}$" doc:"The USB vendor ID that picks this UPS out of several plugged in, four hex digits" example:"051d"`
	ProductID   string `json:"productId,omitempty" pattern:"^[0-9a-fA-F]{4}$" doc:"The USB product ID that picks this UPS out of several plugged in, four hex digits" example:"0002"`
	Serial      string `json:"serial,omitempty" maxLength:"64" doc:"The UPS's serial number, which picks it out of several of one model"`
	Host        string `json:"host,omitempty" maxLength:"253" doc:"For a UPS on the network, the host name or address of the NUT server it is plugged into" example:"nas.home.arpa"`
	HostPort    int    `json:"hostPort,omitempty" minimum:"0" maximum:"65535" doc:"The port of that NUT server; 3493 when left out"`
	RemoteName  string `json:"remoteName,omitempty" pattern:"^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$" doc:"The UPS's name on that server, such as ups for a Synology; the same as name when left out"`
	Username    string `json:"username,omitempty" pattern:"^[A-Za-z0-9_.-]{1,32}$" doc:"Who Racksail signs in to that server as, such as monuser on a Synology or QNAP" example:"monuser"`
	Password    string `json:"password,omitempty" doc:"A reference to the password Racksail signs in to that server with"`
	// Load says whether the UPS powers this server, which decides whether
	// its battery running out shuts the server down.
	Load string `json:"load,omitempty" enum:"server,other" doc:"What the UPS powers: this server, which shuts down before the battery runs out, or only other equipment, which Racksail watches without shutting down for it"`
	// ShutdownAfter shuts the server down that long after the power goes
	// out, rather than when the UPS says its battery is low.
	ShutdownAfter int      `json:"shutdownAfter,omitempty" minimum:"0" maximum:"86400" doc:"Shut the server down this many seconds after the power goes out instead of waiting for the battery to run low; 0 waits for the low battery"`
	Share         UPSShare `json:"share,omitzero" doc:"Lets other machines on the network watch this UPS through this server, so they shut down too"`
}

// UPSShare lets other machines watch a UPS plugged into this server.
type UPSShare struct {
	Enabled bool `json:"enabled,omitempty" doc:"Whether other machines may watch the UPS"`
	// From are the networks they may watch from; the private ones when
	// empty.
	From []string `json:"from,omitempty" maxItems:"32" doc:"The networks other machines watch from, such as 192.168.1.0/24; the private networks when left out"`
	// Password is what they sign in with, as the user <name>-monitor.
	Password string `json:"password,omitempty" doc:"A reference to the password other machines sign in with, as the user named after the UPS with -monitor, such as rack-monitor"`
}

// UPSStatus is what the UPS last reported.
type UPSStatus struct {
	store.Status
	Manufacturer string   `json:"manufacturer,omitempty" doc:"Who made the UPS"`
	Model        string   `json:"model,omitempty" doc:"The UPS's model"`
	SerialNumber string   `json:"serialNumber,omitempty" doc:"The UPS's serial number"`
	Flags        []string `json:"flags,omitempty" doc:"What the UPS says of itself, as NUT's status words: OL on line power, OB on battery, LB low battery, CHRG charging, RB replace the battery"`
	OnBattery    bool     `json:"onBattery,omitempty" doc:"Whether the UPS runs on its battery"`
	LowBattery   bool     `json:"lowBattery,omitempty" doc:"Whether the battery is low"`
	// ReplaceBattery says the UPS asks for a new battery.
	ReplaceBattery bool     `json:"replaceBattery,omitempty" doc:"Whether the UPS asks for its battery to be replaced"`
	Charge         *float64 `json:"charge,omitempty" doc:"The battery's charge, in percent"`
	Runtime        *int     `json:"runtime,omitempty" doc:"How long the battery would last at the present load, in seconds"`
	LoadPercent    *float64 `json:"loadPercent,omitempty" doc:"How much of its capacity the UPS gives, in percent"`
	InputVoltage   *float64 `json:"inputVoltage,omitempty" doc:"The voltage coming in, in volts"`
	OutputVoltage  *float64 `json:"outputVoltage,omitempty" doc:"The voltage going out, in volts"`
	NominalPower   *float64 `json:"nominalPower,omitempty" doc:"The UPS's rated real power, in watts"`
	// Reachable says NUT could read the UPS the last time it was asked.
	Reachable bool      `json:"reachable,omitempty" doc:"Whether the UPS answered the last time it was read"`
	CheckedAt time.Time `json:"checkedAt,omitzero" doc:"When the UPS was last read"`
	// PowerLostAt is when it went on battery, while it is.
	PowerLostAt time.Time `json:"powerLostAt,omitzero" doc:"When the UPS went on battery, while it runs on it"`
	// ShutdownAt is when the server shuts down if the power stays out.
	ShutdownAt  time.Time `json:"shutdownAt,omitzero" doc:"When the server shuts down if the power doesn't come back, for a UPS that shuts it down after a while"`
	LastEvent   string    `json:"lastEvent,omitempty" doc:"What NUT last said about the UPS, such as onbatt or online"`
	LastEventAt time.Time `json:"lastEventAt,omitzero" doc:"When NUT last said something about the UPS"`
}

// UPS is the home.ups kind.
var UPS = store.Define[UPSSpec, UPSStatus](store.KindInfo{
	Name: "home.ups", Prefix: "ups", Scope: store.ScopeServer,
	Title: "UPS", Plural: "ups",
	Description: "A UPS that Network UPS Tools watches, plugged into this server by USB or a serial cable or reached through another machine's NUT server. " +
		"Racksail alerts you when the power goes out, and shuts the server down before the battery runs out, or a while after the power goes, as you choose. " +
		"NUT is installed the first time a UPS is set up.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, Conflict: ErrUPSTaken}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	Actions: []store.Action{
		{
			Name: "shutdown_server", Title: "Shut down now", Summary: "Shut the server down as if the UPS's battery ran low",
			Description: "Starts the shutdown a low battery would: machines watching the UPS through this server shut down, then this server, and the UPS turns its outlets off a little later. " +
				"Use it before a long power cut. The server stays off until the power comes back. Only a UPS plugged into this server that powers it can.",
			Risk: store.RiskCritical, Destructive: true, Past: "server_shut_down",
			ChangeTitle: "Shut the server down for a UPS",
		},
	},
	UI: store.UIHints{
		Icon: "battery-charging", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.connection", Format: "badge"}, {Field: "status.charge"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "device", Fields: []string{"name", "description", "connection", "driver", "port", "vendorId", "productId", "serial"}},
			{Name: "network", Fields: []string{"host", "hostPort", "remoteName", "username", "password"}},
			{Name: "shutdown", Fields: []string{"load", "shutdownAfter"}},
			{Name: "share", Fields: []string{"share"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"name":           {CreateOnly: true, Placeholder: "rack"},
			"connection":     {Widget: "select"},
			"password":       {Sensitive: true, Widget: "password"},
			"share.password": {Sensitive: true, Widget: "password"},
			"vendorId":       {Advanced: true},
			"productId":      {Advanced: true},
			"serial":         {Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// VPNSpec is a WireGuard server on this server, which peers such as phones
// and laptops connect to.
type VPNSpec struct {
	Interface string   `json:"interface" pattern:"^wg[0-9]{1,3}$" doc:"The WireGuard interface's name, wg0 to wg999" example:"wg0"`
	Port      int      `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"The UDP port peers connect to; 51820 when left out"`
	Network   string   `json:"network,omitempty" doc:"The IPv4 network inside the tunnel: the server takes its first address and peers the rest; 10.8.0.0/24 when left out" example:"10.8.0.0/24"`
	Network6  string   `json:"network6,omitempty" doc:"An IPv6 network inside the tunnel as well, such as fd42:8::/64; IPv4 alone when left out"`
	Endpoint  string   `json:"endpoint,omitempty" maxLength:"253" doc:"The host name or address peers connect to, such as home.example.com, which dynamic DNS keeps current; the server's host name when left out"`
	DNS       []string `json:"dns,omitempty" maxItems:"8" doc:"The resolvers peers use while connected, such as your router or the server's tunnel address; each peer keeps its own when left out"`
	Tunnel    string   `json:"tunnel,omitempty" enum:"full,split" doc:"What peers send through the tunnel unless they say otherwise: everything (full), or only the networks below (split)"`
	Routes    []string `json:"routes,omitempty" maxItems:"64" doc:"The networks a split tunnel reaches, such as your home network 192.168.1.0/24"`
	Keepalive int      `json:"keepalive,omitempty" minimum:"0" maximum:"600" doc:"How often peers send a keepalive, in seconds, which keeps them reachable behind NAT; 25 when left out"`
	MTU       int      `json:"mtu,omitempty" minimum:"0" maximum:"9000" doc:"The tunnel's MTU; WireGuard's own choice when left out"`
	From      []string `json:"from,omitempty" maxItems:"32" doc:"The networks peers may connect from; anywhere when left out"`
	// Reach says what peers reach through the server.
	Reach string `json:"reach,omitempty" enum:"network,server" doc:"What peers reach: this server and everything it reaches, the home network and the internet included (network), or this server alone (server)"`
}

// VPNStatus is what the VPN was last seen as.
type VPNStatus struct {
	store.Status
	PublicKey string    `json:"publicKey,omitempty" doc:"The server's public key, which every peer's configuration carries"`
	Address   string    `json:"address,omitempty" doc:"The server's address inside the tunnel"`
	Address6  string    `json:"address6,omitempty" doc:"The server's IPv6 address inside the tunnel"`
	Endpoint  string    `json:"endpoint,omitempty" doc:"Where peers connect to, host and port"`
	Up        bool      `json:"up,omitempty" doc:"Whether the interface was up when last checked"`
	Peers     int       `json:"peers,omitempty" doc:"How many peers it has"`
	Connected int       `json:"connected,omitempty" doc:"How many peers were connected when last checked"`
	CheckedAt time.Time `json:"checkedAt,omitzero" doc:"When the interface was last checked"`
}

// VPN is the home.vpn kind.
var VPN = store.Define[VPNSpec, VPNStatus](store.KindInfo{
	Name: "home.vpn", Prefix: "vpn", Scope: store.ScopeServer,
	Title: "VPN", Plural: "vpns",
	Description: "A WireGuard VPN that phones, laptops and other machines connect to from anywhere, set up through systemd-networkd with the server's key kept on the server. " +
		"Peers send everything through it or only what is for the home network, and get their configuration as a QR code to scan.",
	Indexes: []store.Index{
		{Name: "interface", Path: "interface", Unique: true, Conflict: ErrVPNTaken},
		{Name: "port", Path: "port", Unique: true, Conflict: ErrVPNPortTaken},
	},
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "shield", TitleField: "interface", SubtitleField: "endpoint",
		Columns: []store.Column{{Field: "spec.interface"}, {Field: "spec.port"}, {Field: "spec.network"}, {Field: "status.peers"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "server", Fields: []string{"interface", "port", "endpoint", "network", "network6"}},
			{Name: "peers", Fields: []string{"tunnel", "routes", "dns", "keepalive", "reach"}},
			{Name: "advanced", Fields: []string{"mtu", "from"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"interface": {CreateOnly: true, Placeholder: "wg0"},
			"network":   {Placeholder: "10.8.0.0/24"},
			"tunnel":    {Widget: "select"},
			"reach":     {Widget: "select"},
		},
	},
})

// VPNPeerSpec is a device that connects to a VPN.
type VPNPeerSpec struct {
	VPN  store.ID `json:"vpn" doc:"The VPN the peer connects to"`
	Name string   `json:"name" minLength:"1" maxLength:"64" doc:"What the peer is, such as Ann's phone" example:"Ann's phone"`
	// PublicKey is the peer's; its private key is shown once, when the
	// keys are made, and kept nowhere.
	PublicKey string `json:"publicKey" doc:"The peer's public key; its private key stays on the peer"`
	// PresharedKey adds a symmetric key on top of the key exchange.
	PresharedKey string   `json:"presharedKey,omitempty" doc:"A reference to the key the peer and the server share on top of their key pairs"`
	Address      string   `json:"address,omitempty" doc:"The peer's address inside the tunnel; the next free one when left out" example:"10.8.0.2"`
	Tunnel       string   `json:"tunnel,omitempty" enum:"full,split" doc:"What the peer sends through the tunnel; the VPN's choice when left out"`
	Routes       []string `json:"routes,omitempty" maxItems:"64" doc:"The networks a split tunnel reaches; the VPN's when left out"`
	DNS          []string `json:"dns,omitempty" maxItems:"8" doc:"The resolvers the peer uses while connected; the VPN's when left out"`
	Disabled     bool     `json:"disabled,omitempty" doc:"Turn the peer off without removing it"`
}

// VPNPeerStatus is what the server last saw of a peer.
type VPNPeerStatus struct {
	store.Status
	Address       string    `json:"address,omitempty" doc:"The peer's address inside the tunnel"`
	Address6      string    `json:"address6,omitempty" doc:"The peer's IPv6 address inside the tunnel"`
	Endpoint      string    `json:"endpoint,omitempty" doc:"Where the peer last connected from"`
	LastHandshake time.Time `json:"lastHandshake,omitzero" doc:"When the peer last completed a handshake with the server"`
	Connected     bool      `json:"connected,omitempty" doc:"Whether the peer completed a handshake in the last three minutes"`
	ReceivedBytes int64     `json:"receivedBytes,omitempty" doc:"How much the server received from the peer, in bytes"`
	SentBytes     int64     `json:"sentBytes,omitempty" doc:"How much the server sent the peer, in bytes"`
	CheckedAt     time.Time `json:"checkedAt,omitzero" doc:"When the peer was last checked"`
}

// VPNPeer is the home.vpn_peer kind.
var VPNPeer = store.Define[VPNPeerSpec, VPNPeerStatus](store.KindInfo{
	Name: "home.vpn_peer", Prefix: "vpnpeer", Scope: store.ScopeServer,
	Title: "VPN peer", Plural: "vpn-peers",
	Description: "A phone, laptop or other machine that connects to a WireGuard VPN, with a tunnel address of its own. " +
		"Adding one through the panel makes its keys and shows its configuration once, as text and a QR code; its private key is kept nowhere.",
	Indexes: []store.Index{
		{Name: "vpn", Path: "vpn"},
		{Name: "publicKey", Path: "publicKey", Unique: true, Conflict: ErrPeerKeyTaken},
		{Name: "address", Path: "address", Unique: true, Conflict: ErrPeerAddressTaken},
	},
	UI: store.UIHints{
		Icon: "smartphone", TitleField: "name", SubtitleField: "address",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.address"}, {Field: "status.connected", Format: "badge"}, {Field: "status.lastHandshake", Format: "date"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"vpn":          {Widget: "resource", Kind: "home.vpn", CreateOnly: true},
			"presharedKey": {Sensitive: true, Widget: "password"},
			"tunnel":       {Widget: "select"},
			"publicKey":    {Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// MeshSpec is the Headscale server that devices running Tailscale join, so
// they reach each other wherever they are.
type MeshSpec struct {
	Host string `json:"host" maxLength:"253" doc:"The host name devices reach Headscale at, through the edge with HTTPS, such as mesh.example.com" example:"mesh.example.com"`
	// BaseDomain is where MagicDNS names devices.
	BaseDomain  string   `json:"baseDomain,omitempty" maxLength:"253" doc:"The domain devices get names under, such as laptop.mesh.home.arpa; mesh.home.arpa when left out"`
	MagicDNS    string   `json:"magicDns,omitempty" enum:"on,off" doc:"Whether devices find each other by name; on when left out"`
	Nameservers []string `json:"nameservers,omitempty" maxItems:"8" doc:"The resolvers devices use while connected; their own when left out"`
	Prefix4     string   `json:"prefix4,omitempty" doc:"The IPv4 addresses devices get, inside 100.64.0.0/10; all of it when left out"`
	Prefix6     string   `json:"prefix6,omitempty" doc:"The IPv6 addresses devices get, inside fd7a:115c:a1e0::/48; all of it when left out"`
	// Relay chooses the relays devices fall back on when they can't reach
	// each other directly.
	Relay string `json:"relay,omitempty" enum:"tailscale,embedded" doc:"The relays devices use when they can't connect directly: Tailscale's public DERP servers, or one Headscale runs here, which opens UDP port 3478"`
	// ExpiryDays signs devices out after that many days.
	ExpiryDays int `json:"expiryDays,omitempty" minimum:"0" maximum:"3650" doc:"Sign devices out after this many days, so they sign in again; never when left out"`
}

// MeshStatus is what Headscale was last seen as.
type MeshStatus struct {
	store.Status
	Version   string                   `json:"version,omitempty" doc:"The Headscale version it runs"`
	URL       string                   `json:"url,omitempty" doc:"Where devices reach it, which Tailscale's --login-server takes"`
	Users     int                      `json:"users,omitempty" doc:"How many users it has"`
	Nodes     int                      `json:"nodes,omitempty" doc:"How many devices have joined"`
	Online    int                      `json:"online,omitempty" doc:"How many devices were online when last checked"`
	CheckedAt time.Time                `json:"checkedAt,omitzero" doc:"When the devices were last counted"`
	Manual    []capabilities.DNSRecord `json:"manual,omitempty" doc:"DNS records to make where the host's zone is hosted, when this server serves none for it"`
	// Prefixes are what Headscale was last configured with, which hooks
	// at system.headscale.config may have changed from the spec's.
	Prefixes []string `json:"prefixes,omitempty" doc:"The networks Headscale gives devices their addresses in, as its configuration was last written, with what hooks changed"`
}

// Mesh is the home.mesh kind.
var Mesh = store.Define[MeshSpec, MeshStatus](store.KindInfo{
	Name: "home.mesh", Prefix: "mesh", Scope: store.ScopeServer, Singleton: true,
	Title: "Mesh network", Plural: "meshes",
	Description: "Headscale, a self-hosted coordination server for Tailscale: phones, laptops and servers running Tailscale join it with a key from one of its users, " +
		"and reach each other directly wherever they are. Headscale is downloaded from its project's releases, checked against the checksum Racksail pins, " +
		"and served through the edge with HTTPS.",
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskHigh},
	Actions: []store.Action{{
		Name: "restart", Title: "Restart", Summary: "Restart Headscale",
		Description: "Stops and starts Headscale. Devices stay connected to each other while it restarts and catch up once it is back.",
		Risk:        store.RiskMedium,
	}},
	UI: store.UIHints{
		Icon: "network", TitleField: "host",
		Columns: []store.Column{{Field: "spec.host"}, {Field: "status.nodes"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "server", Fields: []string{"host", "relay"}},
			{Name: "dns", Fields: []string{"magicDns", "baseDomain", "nameservers"}},
			{Name: "advanced", Fields: []string{"prefix4", "prefix6", "expiryDays"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"host":     {Placeholder: "mesh.example.com"},
			"relay":    {Widget: "select"},
			"magicDns": {Widget: "select"},
		},
	},
})

// MeshUserSpec is a user of the mesh network, whose devices join with keys
// made for them.
//
// Headscale keeps a user's display name and email address as it made the
// user, with no way to change them, so they are set when the user is added
// and stay, like the name.
type MeshUserSpec struct {
	Name        string `json:"name" pattern:"^[a-z0-9][a-z0-9._-]{0,62}$" doc:"The user's name in Headscale: lowercase letters, digits, dots, - and _" example:"ann"`
	DisplayName string `json:"displayName,omitempty" maxLength:"100" doc:"The name devices show for the user, set when the user is added, since Headscale can't change it after"`
	Email       string `json:"email,omitempty" maxLength:"254" doc:"The user's email address, set when the user is added, since Headscale can't change it after"`
}

// MeshUserStatus is what Headscale last said of a user.
type MeshUserStatus struct {
	store.Status
	HeadscaleID uint64 `json:"headscaleId,omitempty" doc:"The user's ID in Headscale"`
	Nodes       int    `json:"nodes,omitempty" doc:"How many of the user's devices have joined"`
}

// MeshUser is the home.mesh_user kind.
var MeshUser = store.Define[MeshUserSpec, MeshUserStatus](store.KindInfo{
	Name: "home.mesh_user", Prefix: "meshuser", Scope: store.ScopeServer,
	Title: "Mesh user", Plural: "mesh-users",
	Description: "A user of the mesh network. Their devices join with pre-auth keys made for them, and deleting the user takes their devices off the network.",
	Indexes:     []store.Index{{Name: "name", Path: "name", Unique: true, Conflict: ErrMeshUserTaken}},
	Risks:       store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "user", TitleField: "name", SubtitleField: "displayName",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.displayName"}, {Field: "status.nodes"}, {Field: "status.phase", Format: "status"}},
		Fields:  map[string]store.FieldHint{"name": {CreateOnly: true}, "displayName": {CreateOnly: true}, "email": {CreateOnly: true}},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// WakeDeviceSpec is a machine on the local network that Racksail wakes
// with a Wake-on-LAN magic packet.
type WakeDeviceSpec struct {
	Name      string `json:"name" minLength:"1" maxLength:"64" doc:"What the machine is, such as the desktop upstairs" example:"Desktop"`
	MAC       string `json:"mac" doc:"The hardware address of the machine's network card, such as 52:54:00:12:34:56" example:"52:54:00:12:34:56"`
	Interface string `json:"interface,omitempty" pattern:"^[A-Za-z0-9_.-]{1,15}$" doc:"The server's network interface on the machine's network, such as enp1s0; the one the broadcast address routes through when left out"`
	Broadcast string `json:"broadcast,omitempty" doc:"Where the packet goes: the network's broadcast address, such as 192.168.1.255, or 255.255.255.255 when left out"`
	Port      int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"The UDP port the packet goes to; 9 when left out"`
	// SecureOn is the password some network cards want with the packet.
	SecureOn string `json:"secureOn,omitempty" doc:"A reference to the SecureOn password the machine's network card wants, written like a hardware address"`
}

// WakeDeviceStatus is when Racksail last woke the machine.
type WakeDeviceStatus struct {
	store.Status
	LastWokenAt time.Time `json:"lastWokenAt,omitzero" doc:"When the machine was last sent a wake-up packet"`
	Sent        int       `json:"sent,omitempty" doc:"How many wake-up packets it was sent"`
}

// WakeOutput says what waking a machine sent.
type WakeOutput struct {
	Sent    int    `json:"sent" doc:"How many packets were sent"`
	Address string `json:"address" doc:"Where they went"`
}

// WakeDevice is the home.wake_device kind.
var WakeDevice = store.Define[WakeDeviceSpec, WakeDeviceStatus](store.KindInfo{
	Name: "home.wake_device", Prefix: "wake", Scope: store.ScopeServer,
	Title: "Wake-on-LAN device", Plural: "wake-devices",
	Description: "A machine on your network that Racksail can switch on by sending it a Wake-on-LAN magic packet, from the panel, an automation or the command line. " +
		"Its network card and firmware must have Wake-on-LAN turned on.",
	Indexes: []store.Index{{Name: "mac", Path: "mac", Unique: true, Conflict: ErrWakeTaken}},
	Actions: []store.Action{{
		Name: "wake", Title: "Wake up", Summary: "Wake the machine up",
		Description: "Sends the machine's Wake-on-LAN magic packet as a broadcast on its network, three times a moment apart, as network cards can miss one. It changes no settings.",
		Risk:        store.RiskLow, Past: "woken", Output: WakeOutput{},
		ChangeTitle: "Wake a machine up",
	}},
	UI: store.UIHints{
		Icon: "power", TitleField: "name", SubtitleField: "mac",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.mac"}, {Field: "status.lastWokenAt", Format: "date"}},
		Fields: map[string]store.FieldHint{
			"mac":      {Placeholder: "52:54:00:12:34:56"},
			"secureOn": {Sensitive: true, Widget: "password", Advanced: true},
			"port":     {Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// DynamicDNSSpec is a name kept pointing at the address the internet sees
// this server at, for a connection whose address changes.
type DynamicDNSSpec struct {
	Name string `json:"name" maxLength:"253" doc:"The name kept current, such as home.example.com" example:"home.example.com"`
	// Provider is racksail for a zone this server serves, or the name of a
	// provide.dns provider for one hosted at an outside DNS service.
	Provider string `json:"provider,omitempty" pattern:"^[a-z0-9][a-z0-9-]{0,62}$" doc:"Where the name's zone is hosted: racksail for a zone this server serves, or an outside DNS provider an add-on brings, such as cloudflare; racksail when left out"`
	// Settings and Secret connect an outside provider.
	Settings map[string]any `json:"settings,omitempty" doc:"The outside provider's settings, as its form asks for them"`
	Secret   string         `json:"secret,omitempty" doc:"A reference to the outside provider's API token or key, which it gets as settings.secret"`
	Zone     string         `json:"zone,omitempty" maxLength:"253" doc:"The zone at the outside provider the name is in; the longest of its zones the name is in when left out"`
	// Addresses chooses the record types kept.
	Addresses string `json:"addresses,omitempty" enum:"ipv4,ipv6,both" doc:"Which addresses the name gets: IPv4 (A records), IPv6 (AAAA records) or both; IPv4 when left out"`
	TTL       int    `json:"ttl,omitempty" minimum:"0" maximum:"86400" doc:"How long resolvers may keep the records, in seconds; 300 when left out"`
	Interval  int    `json:"interval,omitempty" minimum:"0" maximum:"1440" doc:"How often the address is checked, in minutes; every 5 when left out"`
}

// DynamicDNSStatus is the address the name was last given.
type DynamicDNSStatus struct {
	store.Status
	IPv4       string                   `json:"ipv4,omitempty" doc:"The IPv4 address the name points at"`
	IPv6       string                   `json:"ipv6,omitempty" doc:"The IPv6 address the name points at"`
	Zone       string                   `json:"zone,omitempty" doc:"The zone the name's records are in"`
	CheckedAt  time.Time                `json:"checkedAt,omitzero" doc:"When the address was last checked"`
	ChangedAt  time.Time                `json:"changedAt,omitzero" doc:"When the name last got a new address"`
	CarrierNAT bool                     `json:"carrierNat,omitempty" doc:"Whether the connection is behind the carrier's own NAT, so the internet can't reach this server at its address whatever the name says"`
	Manual     []capabilities.DNSRecord `json:"manual,omitempty" doc:"Records to make where the name's zone is hosted, when this server serves none for it"`
}

// CheckOutput is what checking a name's address found.
type CheckOutput struct {
	IPv4    string `json:"ipv4,omitempty" doc:"The IPv4 address the internet sees"`
	IPv6    string `json:"ipv6,omitempty" doc:"The IPv6 address the internet sees"`
	Changed bool   `json:"changed" doc:"Whether the name got a new address"`
}

// DynamicDNS is the home.dynamic_dns kind.
var DynamicDNS = store.Define[DynamicDNSSpec, DynamicDNSStatus](store.KindInfo{
	Name: "home.dynamic_dns", Prefix: "ddns", Scope: store.ScopeServer,
	Title: "Dynamic DNS name", Plural: "dynamic-dns",
	Description: "A name, such as home.example.com, kept pointing at the address the internet sees this server at, for an internet connection whose address changes. " +
		"Its records are kept in a zone this server serves, or at an outside DNS service an add-on connects.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, Fold: true, Conflict: ErrDDNSTaken}},
	Actions: []store.Action{{
		Name: "check", Title: "Check now", Summary: "Check the public address now",
		Description: "Asks what address the internet sees this server at and updates the name's records when it changed, without waiting for the next check.",
		Risk:        store.RiskLow, Past: "checked", Output: CheckOutput{},
		ChangeTitle: "Check a dynamic DNS name's address",
	}},
	UI: store.UIHints{
		Icon: "refresh-cw", TitleField: "name", SubtitleField: "ipv4",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "status.ipv4"}, {Field: "status.ipv6"}, {Field: "status.changedAt", Format: "date"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"addresses": {Widget: "select"},
			"secret":    {Sensitive: true, Widget: "password"},
			"settings":  {Widget: "code", Advanced: true},
			"zone":      {Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// SensorsSpec are the settings of the hardware sensors: how often they are
// read and when a reading raises an alert.
type SensorsSpec struct {
	Interval int           `json:"interval,omitempty" minimum:"0" maximum:"3600" doc:"How often the sensors are read, in seconds; every 60 when left out"`
	Alerts   []SensorAlert `json:"alerts,omitempty" maxItems:"100" doc:"Readings that raise an alert when they go past a limit of yours, besides the limits the chips report themselves"`
}

// SensorAlert raises an alert when a sensor goes past a limit.
type SensorAlert struct {
	Chip  string   `json:"chip" minLength:"1" maxLength:"128" doc:"The sensor's chip, as the sensors list shows it, such as coretemp-isa-0000" example:"coretemp-isa-0000"`
	Label string   `json:"label" minLength:"1" maxLength:"128" doc:"The sensor's name on its chip, such as Package id 0" example:"Package id 0"`
	Above *float64 `json:"above,omitempty" doc:"Raise an alert above this value"`
	Below *float64 `json:"below,omitempty" doc:"Raise an alert below this value, as for a fan that stops"`
}

// SensorsStatus is what the sensors last said.
type SensorsStatus struct {
	store.Status
	Installed bool          `json:"installed,omitempty" doc:"Whether lm-sensors is installed"`
	Sensors   int           `json:"sensors,omitempty" doc:"How many sensors the server has"`
	Alerting  []SensorState `json:"alerting,omitempty" doc:"The sensors past a limit now"`
	CheckedAt time.Time     `json:"checkedAt,omitzero" doc:"When the sensors were last read"`
}

// SensorState is a sensor past a limit.
type SensorState struct {
	Chip  string            `json:"chip" doc:"The sensor's chip"`
	Label string            `json:"label" doc:"The sensor's name on its chip"`
	Type  system.SensorType `json:"type" doc:"What the sensor measures"`
	Value float64           `json:"value" doc:"Its reading"`
	Limit float64           `json:"limit" doc:"The limit it went past"`
	Since time.Time         `json:"since" doc:"When it went past it"`
}

// Sensors is the home.sensors kind.
var Sensors = store.Define[SensorsSpec, SensorsStatus](store.KindInfo{
	Name: "home.sensors", Prefix: "sensors", Scope: store.ScopeServer, Singleton: true,
	Title: "Sensor settings", Plural: "sensors",
	Description: "Reading the server's temperature, fan, voltage and power sensors with lm-sensors, which setting them up installs, and alerts when a reading goes past a limit the chip reports or one of yours.",
	UI: store.UIHints{
		Icon: "thermometer",
		Fields: map[string]store.FieldHint{
			"interval": {Placeholder: "60"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// SSOAppSpec is an app served through the edge with the panel's sign-in in
// front, so people sign in to it once, as they do to the panel.
type SSOAppSpec struct {
	Name string `json:"name" minLength:"1" maxLength:"64" doc:"What the app is called" example:"Home Assistant"`
	Host string `json:"host,omitempty" maxLength:"253" doc:"The host name the app is served at, such as ha.example.com; when left out, a name under the server's own, or a port of the server while the panel has no full host name" example:"ha.example.com"`
	// Upstream is where the app listens, which the edge proxies to.
	Upstream string `json:"upstream" maxLength:"300" doc:"Where the app listens, on this server or your network: an address and port such as 192.168.1.20:8123, with https:// in front for an app that only speaks HTTPS" example:"192.168.1.20:8123"`
	// PublicPaths skip the sign-in, for apps whose phone apps or webhooks
	// sign in with tokens of their own.
	PublicPaths []string `json:"publicPaths,omitempty" maxItems:"20" doc:"Paths that skip the sign-in, such as /api for an app whose phone app signs in with tokens of its own"`
}

// SSOAppStatus is where the app is served.
type SSOAppStatus struct {
	store.Status
	URL    string                   `json:"url,omitempty" doc:"Where people reach the app, at its host name"`
	Host   string                   `json:"host,omitempty" doc:"The host name the app got"`
	Port   int                      `json:"port,omitempty" doc:"The port of the server the app is served at, when there is no host name for it: it opens over HTTPS at any name or address the server is reached at" example:"62000"`
	Manual []capabilities.DNSRecord `json:"manual,omitempty" doc:"DNS records to make where the host's zone is hosted, when this server serves none for it"`
}

// SSOApp is the home.sso_app kind.
var SSOApp = store.Define[SSOAppSpec, SSOAppStatus](store.KindInfo{
	Name: "home.sso_app", Prefix: "ssoapp", Scope: store.ScopeServer,
	Title: "App behind sign-in", Plural: "sso-apps",
	Description: "An app on this server or your network served through the edge with HTTPS and the panel's sign-in in front (forward authentication): " +
		"only people allowed to use it get through, and the app learns who they are from the Remote-User, Remote-Email, Remote-Name and Remote-Groups headers, so apps that trust them sign the person in.",
	Indexes: []store.Index{{Name: "host", Path: "host"}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "lock-keyhole", TitleField: "name", SubtitleField: "host",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "status.url", Format: "link"}, {Field: "spec.upstream"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"upstream":    {Placeholder: "192.168.1.20:8123"},
			"publicPaths": {Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// OIDCClientSpec is an app that signs people in with Racksail through
// OpenID Connect.
type OIDCClientSpec struct {
	Name         string   `json:"name" minLength:"1" maxLength:"64" doc:"What the app is called" example:"Nextcloud"`
	ClientID     string   `json:"clientId,omitempty" pattern:"^[a-z0-9][a-z0-9._-]{2,63}$" doc:"The client ID the app is set up with; made from its name when left out" example:"nextcloud"`
	RedirectURIs []string `json:"redirectUris" minItems:"1" maxItems:"20" doc:"Where the app takes people back to once they signed in, as the app's documentation gives it" example:"[\"https://cloud.example.com/apps/user_oidc/code\"]"`
	LogoutURIs   []string `json:"logoutUris,omitempty" maxItems:"20" doc:"Where the app may send people once they signed out"`
	// Public apps can't keep a secret and prove themselves with PKCE.
	Public bool   `json:"public,omitempty" doc:"Whether the app runs where it can't keep a secret, such as a phone app or one in the browser, and proves itself with PKCE instead"`
	Secret string `json:"secret,omitempty" doc:"A reference to the client secret the app signs in with, which apps that aren't public need: at least 32 characters, such as a random one openssl rand -hex 32 makes"`
}

// OIDCClientStatus says how the app is set up.
type OIDCClientStatus struct {
	store.Status
	Issuer    string `json:"issuer,omitempty" doc:"The issuer the app is set up with"`
	Discovery string `json:"discovery,omitempty" doc:"Where the app finds the rest: the issuer's OpenID Connect discovery document"`
}

// OIDCClient is the home.oidc_client kind.
var OIDCClient = store.Define[OIDCClientSpec, OIDCClientStatus](store.KindInfo{
	Name: "home.oidc_client", Prefix: "oidc", Scope: store.ScopeServer,
	Title: "OpenID Connect app", Plural: "oidc-clients",
	Description: "An app that signs people in with their Racksail account through OpenID Connect, such as Nextcloud, Immich or Grafana. " +
		"Only people allowed to use it sign in, and the app gets their username, name, email address and roles.",
	Indexes: []store.Index{{Name: "clientId", Path: "clientId", Unique: true, Conflict: ErrClientTaken}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "key-round", TitleField: "name", SubtitleField: "clientId",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.clientId"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"clientId": {CreateOnly: true},
			"secret":   {Sensitive: true, Widget: "password"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

var kinds = []store.Kind{UPS, VPN, VPNPeer, Mesh, MeshUser, WakeDevice, DynamicDNS, Sensors, SSOApp, OIDCClient}

// The kinds' defaults and checks read other resources of their kinds, so
// they are attached once the kinds exist.
func init() {
	UPS.WithDefaults(defaultUPS).WithValidator(validateUPS)
	VPN.WithDefaults(defaultVPN).WithValidator(validateVPN)
	VPNPeer.WithDefaults(defaultPeer).WithValidator(validatePeer)
	Mesh.WithDefaults(defaultMesh).WithValidator(validateMesh)
	MeshUser.WithValidator(validateMeshUser)
	WakeDevice.WithDefaults(defaultWake).WithValidator(validateWake)
	DynamicDNS.WithDefaults(defaultDDNS).WithValidator(validateDDNS)
	Sensors.WithValidator(validateSensors)
	SSOApp.WithValidator(validateSSOApp)
	OIDCClient.WithDefaults(defaultOIDCClient).WithValidator(validateOIDCClient)
}

// Defaults the kinds fill in.
const (
	defaultVPNPort      = 51820
	defaultVPNNetwork   = "10.8.0.0/24"
	defaultKeepalive    = 25
	defaultWakePort     = 9
	defaultTTL          = 300
	defaultInterval     = 5
	defaultSensorPeriod = 60
	defaultBaseDomain   = "mesh.home.arpa"
	defaultNUTPort      = 3493
)

var (
	serialPortPattern = lazyregexp.New(`^/dev/(tty(S|USB|ACM|AMA)[0-9]{1,3}|serial/by-(id|path)/[A-Za-z0-9._:+-]{1,200})$`)
	hostLabelPattern  = lazyregexp.New(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	pathPattern       = lazyregexp.New(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/-]{0,200}$`)
)

// privateNetwork reports whether a network lies wholly inside the ranges
// RFC 1918 and RFC 4193 set aside for private use, which a VPN's tunnel
// takes its addresses from and the firewall routes behind the server's own.
func privateNetwork(p netip.Prefix) bool {
	return slices.ContainsFunc(privateNetworks, func(r netip.Prefix) bool { return p.Bits() >= r.Bits() && r.Contains(p.Addr()) })
}

// validHost reports whether s is a host name or an IP address, as hosts
// people give for other machines are.
func validHost(s string) bool {
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Zone() == ""
	}
	if len(s) == 0 || len(s) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(s, "."), ".") {
		if !hostLabelPattern.MatchString(label) {
			return false
		}
	}
	return true
}

// oneLine reports whether s is one line of printable text.
func oneLine(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) })
}

// fields collects what is wrong with a spec.
type fields []i18n.FieldError

func (f *fields) bad(path, reason string) {
	*f = append(*f, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
}

func (f *fields) required(path string) {
	*f = append(*f, i18n.Field(path, i18n.ErrRequired))
}

func (f fields) err() error {
	if len(f) == 0 {
		return nil
	}
	return i18n.Invalid(f...)
}

// prefixes checks a list of networks.
func (f *fields) prefixes(path string, list []string) []netip.Prefix {
	var out []netip.Prefix
	for i, s := range list {
		p, err := netip.ParsePrefix(s)
		if err != nil || p.Addr().Zone() != "" {
			f.bad(fmt.Sprintf("%s[%d]", path, i), "use a network such as 192.168.1.0/24")
			continue
		}
		out = append(out, p.Masked())
	}
	return out
}

// addresses checks a list of addresses.
func (f *fields) addresses(path string, list []string) []netip.Addr {
	var out []netip.Addr
	for i, s := range list {
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" || a.IsUnspecified() || a.IsMulticast() {
			f.bad(fmt.Sprintf("%s[%d]", path, i), "use an address such as 192.168.1.1")
			continue
		}
		out = append(out, a.Unmap())
	}
	return out
}

func defaultUPS(_ context.Context, obj *store.Object[UPSSpec, UPSStatus]) error {
	s := &obj.Spec
	if s.Connection == "usb" && s.Driver == "" {
		s.Driver = "usbhid-ups"
	}
	if s.Load == "" {
		s.Load = "server"
	}
	s.VendorID, s.ProductID = strings.ToLower(s.VendorID), strings.ToLower(s.ProductID)
	return nil
}

func validateUPS(_ context.Context, obj, _ *store.Object[UPSSpec, UPSStatus]) error {
	var f fields
	s := obj.Spec
	if !oneLine(s.Description) {
		f.bad("spec.description", "use one line")
	}
	local := s.Connection == "usb" || s.Connection == "serial"
	switch s.Connection {
	case "usb":
		if s.Port != "" && s.Port != "auto" {
			f.bad("spec.port", "USB UPSes are found by themselves; leave the port out")
		}
	case "serial":
		if s.Driver == "" {
			f.required("spec.driver")
		}
		if !serialPortPattern.MatchString(s.Port) {
			f.bad("spec.port", "use a serial port such as /dev/ttyS0 or a link under /dev/serial/by-id")
		}
		if s.VendorID != "" || s.ProductID != "" {
			f.bad("spec.vendorId", "USB IDs are for USB UPSes")
		}
	case "network":
		if !validHost(s.Host) {
			f.bad("spec.host", "use the host name or address of the machine the UPS is plugged into")
		}
		if s.Username == "" {
			f.required("spec.username")
		}
		if s.Password == "" {
			f.required("spec.password")
		}
		if s.Driver != "" || s.Port != "" || s.VendorID != "" || s.ProductID != "" || s.Serial != "" {
			f.bad("spec.driver", "a UPS on the network is driven by the machine it is plugged into")
		}
		if s.Share.Enabled {
			f.bad("spec.share.enabled", "only a UPS plugged into this server can be shared from it")
		}
	default:
		f.bad("spec.connection", "use usb, serial or network")
	}
	if local && (s.Host != "" || s.HostPort != 0 || s.RemoteName != "" || s.Username != "" || s.Password != "") {
		f.bad("spec.host", "only a UPS on the network has a host to reach it through")
	}
	if !oneLine(s.Serial) {
		f.bad("spec.serial", "use one line")
	}
	if s.Share.Enabled && s.Share.Password == "" {
		f.required("spec.share.password")
	}
	f.prefixes("spec.share.from", s.Share.From)
	return f.err()
}

func defaultVPN(_ context.Context, obj *store.Object[VPNSpec, VPNStatus]) error {
	s := &obj.Spec
	if s.Port == 0 {
		s.Port = defaultVPNPort
	}
	if s.Network == "" {
		s.Network = defaultVPNNetwork
	}
	if p, err := netip.ParsePrefix(s.Network); err == nil {
		s.Network = p.Masked().String()
	}
	if p, err := netip.ParsePrefix(s.Network6); err == nil {
		s.Network6 = p.Masked().String()
	}
	if s.Tunnel == "" {
		s.Tunnel = "full"
	}
	if s.Keepalive == 0 {
		s.Keepalive = defaultKeepalive
	}
	if s.Reach == "" {
		s.Reach = "network"
	}
	return nil
}

func validateVPN(ctx context.Context, obj, old *store.Object[VPNSpec, VPNStatus]) error {
	var f fields
	s := obj.Spec
	n4, err := netip.ParsePrefix(s.Network)
	if err != nil || !n4.Addr().Is4() || n4.Bits() < 16 || n4.Bits() > 29 || !privateNetwork(n4) {
		f.bad("spec.network", "use a private IPv4 network from /16 to /29, such as 10.8.0.0/24")
	}
	var n6 netip.Prefix
	if s.Network6 != "" {
		n6, err = netip.ParsePrefix(s.Network6)
		if err != nil || !n6.Addr().Is6() || n6.Addr().Is4In6() || n6.Addr().Zone() != "" || n6.Bits() < 48 || n6.Bits() > 120 || !privateNetwork(n6) {
			f.bad("spec.network6", "use a unique local IPv6 network from /48 to /120, such as fd42:8::/64")
		}
	}
	if s.Endpoint != "" && !validHost(s.Endpoint) {
		f.bad("spec.endpoint", "use a host name or an address, without a port")
	}
	f.addresses("spec.dns", s.DNS)
	routes := f.prefixes("spec.routes", s.Routes)
	if s.Tunnel == "split" && len(routes) == 0 {
		f.bad("spec.routes", "a split tunnel needs at least one network to reach")
	}
	f.prefixes("spec.from", s.From)
	if s.MTU != 0 && s.MTU < 1280 {
		f.bad("spec.mtu", "use at least 1280, or leave it out")
	}
	if len(f) > 0 {
		return f.err()
	}
	// Two VPNs can't share addresses inside their tunnels.
	if rd, ok := store.ReaderFrom(ctx); ok {
		others, err := listAll(ctx, rd, VPN, nil)
		if err != nil {
			return err
		}
		for _, o := range others {
			if o.ID == obj.ID {
				continue
			}
			if p, err := netip.ParsePrefix(o.Spec.Network); err == nil && p.Overlaps(n4) {
				f.bad("spec.network", "it overlaps the network of "+o.Spec.Interface)
			}
			if p, err := netip.ParsePrefix(o.Spec.Network6); err == nil && n6.IsValid() && p.Overlaps(n6) {
				f.bad("spec.network6", "it overlaps the network of "+o.Spec.Interface)
			}
		}
		// Peers keep their addresses, which their devices are set up with,
		// so the network moves only while no peer would be left outside.
		if old != nil && old.Spec.Network != s.Network {
			peers, err := listAll(ctx, rd, VPNPeer, map[string]string{"vpn": string(obj.ID)})
			if err != nil {
				return err
			}
			for _, p := range peers {
				if a, err := netip.ParseAddr(p.Spec.Address); err != nil || !usablePeerAddress(n4, a) {
					f.bad("spec.network", "peers such as "+p.Spec.Name+" have addresses outside it; remove them first, or set up another VPN")
					break
				}
			}
		}
	}
	return f.err()
}

// defaultPeer gives a new peer the next free address of its VPN.
func defaultPeer(ctx context.Context, obj *store.Object[VPNPeerSpec, VPNPeerStatus]) error {
	// The address a peer was given stays when new settings leave it out.
	if was, ok := store.Previous(ctx, obj); ok && obj.Spec.Address == "" && was.VPN == obj.Spec.VPN {
		obj.Spec.Address = was.Address
	}
	if obj.Spec.Address != "" || obj.Spec.VPN == "" {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	vpn, err := VPN.Get(ctx, rd, obj.Spec.VPN)
	if err != nil {
		return nil
	}
	addr, err := nextPeerAddress(ctx, rd, vpn, obj.ID)
	if err != nil {
		return err
	}
	obj.Spec.Address = addr.String()
	return nil
}

func validatePeer(ctx context.Context, obj, old *store.Object[VPNPeerSpec, VPNPeerStatus]) error {
	var f fields
	s := obj.Spec
	if !oneLine(s.Name) || strings.TrimSpace(s.Name) == "" {
		f.bad("spec.name", "use one line")
	}
	if old != nil && old.Spec.VPN != s.VPN {
		f.bad("spec.vpn", "a peer stays with its VPN; add a new peer to the other one")
	}
	if _, err := ParseWireGuardKey(s.PublicKey); err != nil {
		f.bad("spec.publicKey", "use a WireGuard public key, 44 characters of base64")
	}
	f.addresses("spec.dns", s.DNS)
	routes := f.prefixes("spec.routes", s.Routes)
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return f.err()
	}
	vpn, err := VPN.Get(ctx, rd, s.VPN)
	if store.ErrNotFound.Is(err) || err == nil && vpn.Deleted() {
		f.bad("spec.vpn", "no such VPN")
		return f.err()
	}
	if err != nil {
		return err
	}
	tunnel := s.Tunnel
	if tunnel == "" {
		tunnel = vpn.Spec.Tunnel
	}
	if tunnel == "split" && len(routes) == 0 && len(vpn.Spec.Routes) == 0 {
		f.bad("spec.routes", "a split tunnel needs at least one network to reach")
	}
	network, err := netip.ParsePrefix(vpn.Spec.Network)
	if err != nil {
		return f.err()
	}
	addr, err := netip.ParseAddr(s.Address)
	switch {
	case err != nil || !addr.Is4():
		f.bad("spec.address", "use an IPv4 address in "+network.String())
	case !network.Contains(addr):
		f.bad("spec.address", "use an address in "+network.String())
	case !usablePeerAddress(network, addr):
		f.bad("spec.address", "that address is the network's own, its broadcast or the server's")
	}
	return f.err()
}

func defaultMesh(_ context.Context, obj *store.Object[MeshSpec, MeshStatus]) error {
	s := &obj.Spec
	s.Host = strings.ToLower(strings.TrimSuffix(s.Host, "."))
	if s.BaseDomain == "" {
		s.BaseDomain = defaultBaseDomain
	}
	s.BaseDomain = strings.ToLower(strings.TrimSuffix(s.BaseDomain, "."))
	if s.MagicDNS == "" {
		s.MagicDNS = "on"
	}
	if s.Prefix4 == "" {
		s.Prefix4 = headscaleV4.String()
	}
	if s.Prefix6 == "" {
		s.Prefix6 = headscaleV6.String()
	}
	if s.Relay == "" {
		s.Relay = "tailscale"
	}
	return nil
}

// The ranges Tailscale clients take addresses in.
var (
	headscaleV4 = netip.MustParsePrefix("100.64.0.0/10")
	headscaleV6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

func validateMesh(_ context.Context, obj, _ *store.Object[MeshSpec, MeshStatus]) error {
	var f fields
	s := obj.Spec
	if !capabilities.ValidDNSName(s.Host) || strings.HasPrefix(s.Host, "*.") {
		f.bad("spec.host", "use a host name such as mesh.example.com")
	}
	if !capabilities.ValidDNSName(s.BaseDomain) || strings.HasPrefix(s.BaseDomain, "*.") {
		f.bad("spec.baseDomain", "use a domain such as mesh.home.arpa")
	} else if s.BaseDomain == s.Host || strings.HasSuffix(s.Host, "."+s.BaseDomain) {
		f.bad("spec.baseDomain", "Headscale's own host name can't be under the devices' domain; choose another domain")
	}
	f.addresses("spec.nameservers", s.Nameservers)
	if p, err := netip.ParsePrefix(s.Prefix4); err != nil || !p.Addr().Is4() || !headscaleV4.Contains(p.Addr()) || p.Bits() < headscaleV4.Bits() || p.Bits() > 24 {
		f.bad("spec.prefix4", "use a network inside 100.64.0.0/10, /24 at the smallest")
	}
	if p, err := netip.ParsePrefix(s.Prefix6); err != nil || !p.Addr().Is6() || !headscaleV6.Contains(p.Addr()) || p.Bits() < headscaleV6.Bits() || p.Bits() > 112 {
		f.bad("spec.prefix6", "use a network inside fd7a:115c:a1e0::/48")
	}
	return f.err()
}

var emailPattern = lazyregexp.New(`^[^\s@<>"]{1,64}@[A-Za-z0-9.-]{1,253}$`)

func validateMeshUser(_ context.Context, obj, old *store.Object[MeshUserSpec, MeshUserStatus]) error {
	var f fields
	if !oneLine(obj.Spec.DisplayName) {
		f.bad("spec.displayName", "use one line")
	}
	if obj.Spec.Email != "" && !emailPattern.MatchString(obj.Spec.Email) {
		f.bad("spec.email", "use an email address such as ann@example.com")
	}
	if old != nil {
		const again = "; remove the user and add them again to change it, which takes their devices off the network until they join again"
		if old.Spec.Name != obj.Spec.Name {
			f = append(f, i18n.Field("spec.name", i18n.ErrImmutable))
		}
		if old.Spec.DisplayName != obj.Spec.DisplayName {
			f.bad("spec.displayName", "Headscale keeps the display name a user was added with"+again)
		}
		if old.Spec.Email != obj.Spec.Email {
			f.bad("spec.email", "Headscale keeps the email address a user was added with"+again)
		}
	}
	return f.err()
}

func defaultWake(_ context.Context, obj *store.Object[WakeDeviceSpec, WakeDeviceStatus]) error {
	if mac, err := system.ParseMAC(obj.Spec.MAC); err == nil {
		obj.Spec.MAC = mac
	}
	if obj.Spec.Port == 0 {
		obj.Spec.Port = defaultWakePort
	}
	return nil
}

func validateWake(_ context.Context, obj, _ *store.Object[WakeDeviceSpec, WakeDeviceStatus]) error {
	var f fields
	s := obj.Spec
	if !oneLine(s.Name) || strings.TrimSpace(s.Name) == "" {
		f.bad("spec.name", "use one line")
	}
	if _, err := system.ParseMAC(s.MAC); err != nil {
		f.bad("spec.mac", "use a hardware address such as 52:54:00:12:34:56")
	}
	if s.Broadcast != "" {
		if a, err := netip.ParseAddr(s.Broadcast); err != nil || !a.Is4() || a.IsUnspecified() || a.IsMulticast() || a.IsLoopback() {
			f.bad("spec.broadcast", "use an IPv4 broadcast address such as 192.168.1.255")
		}
	}
	return f.err()
}

func defaultDDNS(_ context.Context, obj *store.Object[DynamicDNSSpec, DynamicDNSStatus]) error {
	s := &obj.Spec
	s.Name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s.Name), "."))
	s.Zone = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s.Zone), "."))
	if s.Provider == "" {
		s.Provider = providerRacksail
	}
	if s.Addresses == "" {
		s.Addresses = "ipv4"
	}
	if s.TTL == 0 {
		s.TTL = defaultTTL
	}
	if s.Interval == 0 {
		s.Interval = defaultInterval
	}
	return nil
}

// providerRacksail is the dynamic DNS provider of zones this server serves.
const providerRacksail = "racksail"

func validateDDNS(_ context.Context, obj, _ *store.Object[DynamicDNSSpec, DynamicDNSStatus]) error {
	var f fields
	s := obj.Spec
	if !capabilities.ValidDNSName(s.Name) || strings.HasPrefix(s.Name, "*.") || strings.Contains(s.Name, "_") {
		f.bad("spec.name", "use a host name such as home.example.com")
	}
	if s.TTL < 30 {
		f.bad("spec.ttl", "use at least 30 seconds")
	}
	if s.Provider == providerRacksail {
		if len(s.Settings) > 0 || s.Secret != "" || s.Zone != "" {
			f.bad("spec.provider", "settings and a zone are for outside providers")
		}
	} else if s.Zone != "" && (!capabilities.ValidDNSName(s.Zone) || (s.Name != s.Zone && !strings.HasSuffix(s.Name, "."+s.Zone))) {
		f.bad("spec.zone", "use the zone the name is in, such as example.com")
	}
	return f.err()
}

func validateSensors(_ context.Context, obj, _ *store.Object[SensorsSpec, SensorsStatus]) error {
	var f fields
	if obj.Spec.Interval != 0 && obj.Spec.Interval < 10 {
		f.bad("spec.interval", "read them every 10 seconds at the most")
	}
	seen := map[string]bool{}
	for i, a := range obj.Spec.Alerts {
		path := fmt.Sprintf("spec.alerts[%d]", i)
		switch {
		case !oneLine(a.Chip) || !oneLine(a.Label):
			f.bad(path, "use one line for the chip and the label")
		case a.Above == nil && a.Below == nil:
			f.bad(path, "give a limit above, below or both")
		case a.Above != nil && a.Below != nil && *a.Below >= *a.Above:
			f.bad(path, "the lower limit has to be below the upper one")
		case seen[a.Chip+"\x00"+a.Label]:
			f.bad(path, "that sensor has an alert already")
		}
		seen[a.Chip+"\x00"+a.Label] = true
	}
	return f.err()
}

func validateSSOApp(_ context.Context, obj, _ *store.Object[SSOAppSpec, SSOAppStatus]) error {
	var f fields
	s := obj.Spec
	if !oneLine(s.Name) || strings.TrimSpace(s.Name) == "" {
		f.bad("spec.name", "use one line")
	}
	if s.Host != "" && (!capabilities.ValidDNSName(s.Host) || strings.HasPrefix(s.Host, "*.")) {
		f.bad("spec.host", "use a host name such as ha.example.com")
	}
	if _, err := parseUpstream(s.Upstream); err != nil {
		f.bad("spec.upstream", err.Error())
	}
	seen := map[string]bool{}
	for i, p := range s.PublicPaths {
		switch {
		case !pathPattern.MatchString(p) || p == "/" || strings.Contains(p, "/.."):
			f.bad(fmt.Sprintf("spec.publicPaths[%d]", i), "use a path such as /api, not the whole app")
		case seen[p]:
			f.bad(fmt.Sprintf("spec.publicPaths[%d]", i), "that path is listed already")
		}
		seen[p] = true
	}
	return f.err()
}

func defaultOIDCClient(ctx context.Context, obj *store.Object[OIDCClientSpec, OIDCClientStatus]) error {
	// The app's client ID stays when new settings leave it out, even when
	// its name changes, since the app is set up with it.
	if was, ok := store.Previous(ctx, obj); ok && obj.Spec.ClientID == "" {
		obj.Spec.ClientID = was.ClientID
	}
	if obj.Spec.ClientID == "" {
		obj.Spec.ClientID = clientIDFrom(obj.Spec.Name)
	}
	return nil
}

// clientIDFrom makes a client ID from an app's name: its letters and digits
// in lowercase, with hyphens between words.
func clientIDFrom(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
		default:
			dash = true
		}
		if b.Len() >= 60 {
			break
		}
	}
	id := strings.Trim(b.String(), "-")
	for len(id) < 3 {
		id += "-app"
		id = strings.TrimPrefix(id, "-")
	}
	return id
}

func validateOIDCClient(_ context.Context, obj, _ *store.Object[OIDCClientSpec, OIDCClientStatus]) error {
	var f fields
	s := obj.Spec
	if !oneLine(s.Name) || strings.TrimSpace(s.Name) == "" {
		f.bad("spec.name", "use one line")
	}
	for i, u := range s.RedirectURIs {
		if err := checkRedirect(u, s.Public); err != nil {
			f.bad(fmt.Sprintf("spec.redirectUris[%d]", i), err.Error())
		}
	}
	for i, u := range s.LogoutURIs {
		if err := checkRedirect(u, s.Public); err != nil {
			f.bad(fmt.Sprintf("spec.logoutUris[%d]", i), err.Error())
		}
	}
	if !s.Public && s.Secret == "" {
		f.required("spec.secret")
	}
	if s.Public && s.Secret != "" {
		f.bad("spec.secret", "a public app has no secret; it proves itself with PKCE")
	}
	if slices.ContainsFunc(s.RedirectURIs, func(u string) bool { return u == "" }) {
		f.required("spec.redirectUris")
	}
	return f.err()
}
