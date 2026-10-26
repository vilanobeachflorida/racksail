package home

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// WireGuardKey is a Curve25519 key in the form WireGuard writes it: 32
// bytes, base64-encoded.
type WireGuardKey [32]byte

// String returns the key base64-encoded, as wg and its apps read it.
func (k WireGuardKey) String() string { return base64.StdEncoding.EncodeToString(k[:]) }

// IsZero reports whether the key is unset.
func (k WireGuardKey) IsZero() bool { return k == WireGuardKey{} }

// ParseWireGuardKey reads a base64-encoded 32-byte key.
func ParseWireGuardKey(s string) (WireGuardKey, error) {
	var k WireGuardKey
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return k, fmt.Errorf("WireGuard key is not base64: %w", err)
	}
	if len(b) != len(k) {
		return k, fmt.Errorf("WireGuard key is %d bytes, want %d", len(b), len(k))
	}
	copy(k[:], b)
	return k, nil
}

// NewWireGuardPrivateKey makes a private key clamped the way wg genkey
// clamps it, so keys made here and by wg look alike.
func NewWireGuardPrivateKey() (WireGuardKey, error) {
	var k WireGuardKey
	if _, err := rand.Read(k[:]); err != nil {
		return k, fmt.Errorf("generate WireGuard key: %w", err)
	}
	k[0] &= 248
	k[31] = (k[31] & 127) | 64
	return k, nil
}

// NewWireGuardPresharedKey makes a random preshared key, which adds a
// symmetric layer on top of the key exchange.
func NewWireGuardPresharedKey() (WireGuardKey, error) {
	var k WireGuardKey
	if _, err := rand.Read(k[:]); err != nil {
		return k, fmt.Errorf("generate WireGuard preshared key: %w", err)
	}
	return k, nil
}

// PublicKey derives the public key that goes with a private key.
func (k WireGuardKey) PublicKey() (WireGuardKey, error) {
	var pub WireGuardKey
	priv, err := ecdh.X25519().NewPrivateKey(k[:])
	if err != nil {
		return pub, fmt.Errorf("derive WireGuard public key: %w", err)
	}
	copy(pub[:], priv.PublicKey().Bytes())
	return pub, nil
}

// TunnelMode says what a peer sends through the tunnel.
type TunnelMode string

const (
	// TunnelFull sends all of the peer's traffic through the server.
	TunnelFull TunnelMode = "full"
	// TunnelSplit sends only traffic for the home networks through it.
	TunnelSplit TunnelMode = "split"
)

// ClientConfig is the configuration a peer, such as a phone, imports. It is
// what the QR code carries.
type ClientConfig struct {
	// PrivateKey is the peer's; a zero key writes a line the person fills
	// in with the key their device made itself.
	PrivateKey WireGuardKey
	// Addresses are the peer's addresses inside the tunnel.
	Addresses []netip.Prefix
	// DNS are the resolvers the peer uses while connected.
	DNS []netip.Addr
	// ServerPublicKey is the server's public key.
	ServerPublicKey WireGuardKey
	// PresharedKey is optional.
	PresharedKey WireGuardKey
	// Endpoint is the host and port the peer connects to.
	Endpoint string
	Tunnel   TunnelMode
	// Routes are the networks a split tunnel reaches; a full tunnel ignores
	// them.
	Routes []netip.Prefix
	// Keepalive is how often, in seconds, the peer sends a keepalive, which
	// keeps NAT mappings open on mobile networks. Zero turns it off.
	Keepalive int
	// MTU is optional.
	MTU int
}

// privateKeyPlaceholder stands in for the private key of a peer that made
// its own keys, which Racksail never sees.
const privateKeyPlaceholder = "<the private key of this device>"

// Render writes the configuration in the format wg-quick and the WireGuard
// apps import.
func (c ClientConfig) Render() ([]byte, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString("[Interface]\n")
	if c.PrivateKey.IsZero() {
		fmt.Fprintf(&b, "PrivateKey = %s\n", privateKeyPlaceholder)
	} else {
		fmt.Fprintf(&b, "PrivateKey = %s\n", c.PrivateKey)
	}
	fmt.Fprintf(&b, "Address = %s\n", joinPrefixes(c.Addresses))
	if len(c.DNS) > 0 {
		dns := make([]string, len(c.DNS))
		for i, a := range c.DNS {
			dns[i] = a.String()
		}
		fmt.Fprintf(&b, "DNS = %s\n", strings.Join(dns, ", "))
	}
	if c.MTU > 0 {
		fmt.Fprintf(&b, "MTU = %d\n", c.MTU)
	}
	b.WriteString("\n[Peer]\n")
	fmt.Fprintf(&b, "PublicKey = %s\n", c.ServerPublicKey)
	if !c.PresharedKey.IsZero() {
		fmt.Fprintf(&b, "PresharedKey = %s\n", c.PresharedKey)
	}
	fmt.Fprintf(&b, "AllowedIPs = %s\n", joinPrefixes(c.AllowedIPs()))
	fmt.Fprintf(&b, "Endpoint = %s\n", c.Endpoint)
	if c.Keepalive > 0 {
		fmt.Fprintf(&b, "PersistentKeepalive = %d\n", c.Keepalive)
	}
	return b.Bytes(), nil
}

// AllowedIPs is what the peer routes into the tunnel. A full tunnel always
// includes ::/0 too, so IPv6 traffic can't leak around it.
func (c ClientConfig) AllowedIPs() []netip.Prefix {
	if c.Tunnel == TunnelFull {
		return []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}
	}
	seen := make(map[netip.Prefix]bool)
	var out []netip.Prefix
	// The tunnel's own networks come first, so the peer reaches the server
	// and other peers whatever else it routes.
	for _, p := range slices.Concat(c.tunnelNetworks(), c.Routes, c.resolverRoutes()) {
		p = p.Masked()
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// tunnelNetworks are the networks of the peer's own addresses.
func (c ClientConfig) tunnelNetworks() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(c.Addresses))
	for _, a := range c.Addresses {
		out = append(out, a.Masked())
	}
	return out
}

// resolverRoutes are the DNS servers as host routes, so a split tunnel
// still reaches the resolvers it was told to use.
func (c ClientConfig) resolverRoutes() []netip.Prefix {
	var out []netip.Prefix
	for _, a := range c.DNS {
		covered := false
		for _, r := range slices.Concat(c.Routes, c.tunnelNetworks()) {
			if r.Contains(a) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return out
}

func (c ClientConfig) check() error {
	var errs []error
	if c.ServerPublicKey.IsZero() {
		errs = append(errs, errors.New("the server has no public key"))
	}
	if len(c.Addresses) == 0 {
		errs = append(errs, errors.New("the peer has no tunnel address"))
	}
	for _, p := range c.Addresses {
		if !p.IsValid() || p.Addr().Zone() != "" {
			errs = append(errs, errors.New("a tunnel address is not valid"))
		}
	}
	for _, a := range c.DNS {
		if !a.IsValid() || a.Zone() != "" || a.IsUnspecified() || a.IsMulticast() {
			errs = append(errs, fmt.Errorf("DNS server %v is not an address the peer can use", a))
		}
	}
	for _, p := range c.Routes {
		if !p.IsValid() || p.Addr().Zone() != "" {
			errs = append(errs, errors.New("a network of the split tunnel is not valid"))
		}
	}
	switch c.Tunnel {
	case TunnelFull:
	case TunnelSplit:
		if len(c.Routes) == 0 {
			errs = append(errs, errors.New("a split tunnel needs at least one network to route"))
		}
	default:
		errs = append(errs, fmt.Errorf("tunnel mode %q is neither full nor split", c.Tunnel))
	}
	if err := checkEndpoint(c.Endpoint); err != nil {
		errs = append(errs, err)
	}
	if c.Keepalive < 0 || c.Keepalive > 65535 {
		errs = append(errs, fmt.Errorf("keepalive %d is out of range", c.Keepalive))
	}
	if c.MTU != 0 && (c.MTU < 1280 || c.MTU > 9000) {
		errs = append(errs, fmt.Errorf("MTU %d is out of range", c.MTU))
	}
	return errors.Join(errs...)
}

func checkEndpoint(ep string) error {
	host, port, err := net.SplitHostPort(ep)
	if err != nil {
		return fmt.Errorf("endpoint %q is not host:port: %w", ep, err)
	}
	if !validHost(host) {
		return fmt.Errorf("endpoint %q has no usable host", ep)
	}
	// ParseUint takes no sign, so +51820 is refused as WireGuard would.
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
		return fmt.Errorf("endpoint %q has no usable port", ep)
	}
	return nil
}

// joinEndpoint writes a host and port as WireGuard's Endpoint takes them,
// with IPv6 addresses in brackets.
func joinEndpoint(host string, port int) string {
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func joinPrefixes(ps []netip.Prefix) string {
	s := make([]string, len(ps))
	for i, p := range ps {
		s[i] = p.String()
	}
	return strings.Join(s, ", ")
}

// WireGuard's files on the server. The keys are root's and readable by
// systemd-networkd, which sets the interface up.
const (
	wireGuardDir   = "/etc/racksail/wireguard"
	networkdGroup  = "systemd-network"
	wireGuardStem  = "60-racksail-"
	wireGuardTitle = "Racksail VPN"
)

// ServerKeyPath is where the server's private key of an interface is kept.
func ServerKeyPath(iface string) string { return wireGuardDir + "/" + iface + ".key" }

// peerKeyDir is where the preshared keys of an interface's peers are kept.
func peerKeyDir(iface string) string { return wireGuardDir + "/" + iface }

// PresharedKeyPath is where a peer's preshared key is kept.
func PresharedKeyPath(iface string, peer string) string {
	return peerKeyDir(iface) + "/" + peer + ".psk"
}

// WireGuardServer is a WireGuard interface as systemd-networkd sets it up:
// rendered by the agent from typed settings, never from files a request
// carries.
type WireGuardServer struct {
	Interface string          `json:"interface" doc:"The interface's name, such as wg0"`
	Port      int             `json:"port" doc:"The UDP port it listens on"`
	Addresses []string        `json:"addresses" doc:"The server's addresses inside the tunnel, with their prefix lengths"`
	MTU       int             `json:"mtu,omitempty" doc:"The interface's MTU; WireGuard's own choice when left out"`
	Forward   bool            `json:"forward,omitempty" doc:"Whether peers reach what the server reaches, through forwarding and masquerading"`
	Peers     []WireGuardPeer `json:"peers,omitempty" doc:"The peers, in order"`
}

// WireGuardPeer is one peer of an interface.
type WireGuardPeer struct {
	// ID names the peer's preshared key file; it is the peer's resource ID.
	ID        string `json:"id" doc:"The peer's resource ID, which names its preshared key's file"`
	PublicKey string `json:"publicKey" doc:"The peer's public key"`
	// PresharedKey is the resolved key, never a reference; empty when the
	// peer has none.
	PresharedKey string   `json:"presharedKey,omitempty" doc:"The key the peer and the server share, base64-encoded"`
	AllowedIPs   []string `json:"allowedIps" doc:"The peer's addresses inside the tunnel, as host routes"`
}

var (
	wireGuardIfacePattern = regexp.MustCompile(`^wg[0-9]{1,3}$`)
	peerIDPattern         = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)
)

// Check validates every field before anything is rendered or written.
func (s WireGuardServer) Check() error {
	var errs []error
	if !wireGuardIfacePattern.MatchString(s.Interface) {
		errs = append(errs, fmt.Errorf("interface %q isn't wg0 to wg999", s.Interface))
	}
	if s.Port < 1 || s.Port > 65535 {
		errs = append(errs, fmt.Errorf("port %d is out of range", s.Port))
	}
	if len(s.Addresses) == 0 {
		errs = append(errs, errors.New("the interface has no address"))
	}
	for _, a := range s.Addresses {
		if p, err := netip.ParsePrefix(a); err != nil || p.Addr().Zone() != "" {
			errs = append(errs, fmt.Errorf("address %q is not an address with its prefix length", a))
		}
	}
	if s.MTU != 0 && (s.MTU < 1280 || s.MTU > 9000) {
		errs = append(errs, fmt.Errorf("MTU %d is out of range", s.MTU))
	}
	ids, keys := map[string]bool{}, map[string]bool{}
	for _, p := range s.Peers {
		if !peerIDPattern.MatchString(p.ID) || ids[p.ID] {
			errs = append(errs, fmt.Errorf("peer ID %q is not valid or is listed twice", p.ID))
		}
		ids[p.ID] = true
		if _, err := ParseWireGuardKey(p.PublicKey); err != nil || keys[p.PublicKey] {
			errs = append(errs, fmt.Errorf("peer %s has no usable public key of its own", p.ID))
		}
		keys[p.PublicKey] = true
		if p.PresharedKey != "" {
			if _, err := ParseWireGuardKey(p.PresharedKey); err != nil {
				errs = append(errs, fmt.Errorf("peer %s has a preshared key that isn't one", p.ID))
			}
		}
		if len(p.AllowedIPs) == 0 {
			errs = append(errs, fmt.Errorf("peer %s has no address", p.ID))
		}
		for _, a := range p.AllowedIPs {
			pre, err := netip.ParsePrefix(a)
			if err != nil || pre.Addr().Zone() != "" || pre.Bits() != pre.Addr().BitLen() {
				errs = append(errs, fmt.Errorf("peer %s: %q is not a host route", p.ID, a))
			}
		}
	}
	return errors.Join(errs...)
}

// NetdevName and NetworkName are the names of the interface's networkd
// files. They don't start with 50-racksail, which the network module's
// own files do, so applying its configuration leaves them alone.
func (s WireGuardServer) NetdevName() string  { return wireGuardStem + s.Interface + ".netdev" }
func (s WireGuardServer) NetworkName() string { return wireGuardStem + s.Interface + ".network" }

// Render returns the interface's .netdev and .network files, by name.
func (s WireGuardServer) Render() (map[string][]byte, error) {
	if err := s.Check(); err != nil {
		return nil, err
	}
	var nd system.UnitFile
	dev := nd.Section("NetDev").Add("Name", s.Interface).Add("Kind", "wireguard").Add("Description", wireGuardTitle+" "+s.Interface)
	if s.MTU != 0 {
		dev.Add("MTUBytes", strconv.Itoa(s.MTU))
	}
	nd.Section("WireGuard").Add("PrivateKeyFile", ServerKeyPath(s.Interface)).Add("ListenPort", strconv.Itoa(s.Port))
	for _, p := range s.Peers {
		// Each peer is a section of its own, so they are appended rather
		// than looked up by name.
		nd.Sections = append(nd.Sections, system.UnitSection{Name: "WireGuardPeer"})
		sec := &nd.Sections[len(nd.Sections)-1]
		sec.Add("PublicKey", p.PublicKey)
		if p.PresharedKey != "" {
			sec.Add("PresharedKeyFile", PresharedKeyPath(s.Interface, p.ID))
		}
		sec.Add("AllowedIPs", strings.Join(p.AllowedIPs, ","))
	}
	netdev, err := nd.Render()
	if err != nil {
		return nil, err
	}
	var nw system.UnitFile
	nw.Section("Match").Add("Name", s.Interface)
	nw.Section("Link").Add("RequiredForOnline", "no")
	section := nw.Section("Network")
	six := false
	for _, a := range s.Addresses {
		p := netip.MustParsePrefix(a)
		six = six || p.Addr().Is6()
		section.Add("Address", p.String())
	}
	if s.Forward {
		section.Add("IPv4Forwarding", "yes")
		masquerade := "ipv4"
		if six {
			section.Add("IPv6Forwarding", "yes")
			masquerade = "both"
		}
		section.Add("IPMasquerade", masquerade)
	}
	network, err := nw.Render()
	if err != nil {
		return nil, err
	}
	return map[string][]byte{s.NetdevName(): netdev, s.NetworkName(): network}, nil
}

// serverAddress is the server's own address in a tunnel network: its first.
func serverAddress(network netip.Prefix) netip.Addr { return network.Masked().Addr().Next() }

// usablePeerAddress reports whether a peer may have an address of the
// network: neither the network's own, its broadcast nor the server's.
func usablePeerAddress(network netip.Prefix, a netip.Addr) bool {
	network = network.Masked()
	if !network.Contains(a) || a == network.Addr() || a == serverAddress(network) {
		return false
	}
	return !network.Addr().Is4() || a != lastAddress(network)
}

// lastAddress is a network's last address, its broadcast for IPv4.
func lastAddress(network netip.Prefix) netip.Addr {
	b := network.Masked().Addr().AsSlice()
	bits := network.Bits()
	for i := range b {
		for bit := 0; bit < 8; bit++ {
			if i*8+bit >= bits {
				b[i] |= 0x80 >> bit
			}
		}
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

// hostIndex is an address's position in its network, which gives a peer's
// IPv6 address the same position as its IPv4 one.
func hostIndex(network netip.Prefix, a netip.Addr) *big.Int {
	base := new(big.Int).SetBytes(network.Masked().Addr().AsSlice())
	return new(big.Int).Sub(new(big.Int).SetBytes(a.AsSlice()), base)
}

// atIndex is the address at a position of a network, if it is in it.
func atIndex(network netip.Prefix, i *big.Int) (netip.Addr, bool) {
	base := new(big.Int).SetBytes(network.Masked().Addr().AsSlice())
	n := new(big.Int).Add(base, i)
	size := network.Addr().BitLen() / 8
	raw := n.Bytes()
	if len(raw) > size {
		return netip.Addr{}, false
	}
	b := make([]byte, size)
	copy(b[size-len(raw):], raw)
	a, ok := netip.AddrFromSlice(b)
	if !ok || !network.Contains(a) {
		return netip.Addr{}, false
	}
	return a, true
}

// peerAddress6 is a peer's IPv6 address in a VPN with an IPv6 network: the
// one at the position of its IPv4 address.
func peerAddress6(network4, network6 netip.Prefix, addr4 netip.Addr) (netip.Addr, bool) {
	if !network6.IsValid() || !addr4.IsValid() {
		return netip.Addr{}, false
	}
	return atIndex(network6, hostIndex(network4, addr4))
}
