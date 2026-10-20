package home

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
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

// Render writes the configuration in the format wg-quick and the WireGuard
// apps import.
func (c ClientConfig) Render() ([]byte, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString("[Interface]\n")
	fmt.Fprintf(&b, "PrivateKey = %s\n", c.PrivateKey)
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
	for _, p := range append(append([]netip.Prefix(nil), c.Routes...), c.tunnelNetworks()...) {
		p = p.Masked()
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// tunnelNetworks are the DNS servers as host routes, so a split tunnel
// still reaches the resolvers it was told to use.
func (c ClientConfig) tunnelNetworks() []netip.Prefix {
	var out []netip.Prefix
	for _, a := range c.DNS {
		covered := false
		for _, r := range c.Routes {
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
	if c.PrivateKey.IsZero() {
		errs = append(errs, errors.New("the peer has no private key"))
	}
	if c.ServerPublicKey.IsZero() {
		errs = append(errs, errors.New("the server has no public key"))
	}
	if len(c.Addresses) == 0 {
		errs = append(errs, errors.New("the peer has no tunnel address"))
	}
	for _, p := range c.Addresses {
		if !p.IsValid() {
			errs = append(errs, errors.New("a tunnel address is not valid"))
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
	if host == "" || strings.ContainsAny(host, " \t\r\n=#") {
		return fmt.Errorf("endpoint %q has no usable host", ep)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("endpoint %q has no usable port", ep)
	}
	return nil
}

func joinPrefixes(ps []netip.Prefix) string {
	s := make([]string, len(ps))
	for i, p := range ps {
		s[i] = p.String()
	}
	return strings.Join(s, ", ")
}
