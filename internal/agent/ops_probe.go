package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// LookupAddressInput is an address whose reverse DNS to look up.
type LookupAddressInput struct {
	Address netip.Addr `json:"address" doc:"The address whose PTR records to look up" example:"203.0.113.10"`
}

// Validate implements Input.
func (in LookupAddressInput) Validate() error {
	if !in.Address.IsValid() {
		return fmt.Errorf("give an address")
	}
	return nil
}

// NameList is what a reverse lookup found.
type NameList struct {
	// Found is false when the address has no PTR records, which isn't an
	// error: it is what the check is for.
	Found bool     `json:"found" doc:"Whether the address has PTR records"`
	Names []string `json:"names,omitempty" doc:"The names its PTR records give"`
}

// LookupAddress looks up an address's PTR records through the server's own
// resolver.
var LookupAddress = Register(Def[LookupAddressInput, NameList]{
	Name:    "LookupAddress",
	Summary: "Look up an address's reverse DNS",
	Description: "Asks the server's own resolver for the PTR records of an address, as mail servers that receive the server's mail " +
		"would, and answers with the names they give. An address without PTR records isn't an error: found is false.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in LookupAddressInput) (NameList, error) {
		names, err := env.System.Probe.LookupAddr(ctx, in.Address)
		if errors.Is(err, system.ErrNotFound) {
			return NameList{}, nil
		}
		if err != nil {
			return NameList{}, err
		}
		return NameList{Found: len(names) > 0, Names: names}, nil
	},
})

// LookupNameInput is a name to look up.
type LookupNameInput struct {
	Name string `json:"name" doc:"The name to look up, such as the name a DNS blocklist answers for an address" example:"10.113.0.203.zen.spamhaus.org"`
}

// Validate implements Input.
func (in LookupNameInput) Validate() error {
	if !system.ValidProbeName(in.Name) {
		return fmt.Errorf("%q isn't a name", in.Name)
	}
	return nil
}

// AddressList is what a forward lookup found.
type AddressList struct {
	// Found is false when the name doesn't exist, as a blocklist answers
	// for an address it doesn't list.
	Found     bool         `json:"found" doc:"Whether the name exists"`
	Addresses []netip.Addr `json:"addresses,omitempty" doc:"The addresses it resolves to"`
}

// LookupName resolves a name through the server's own resolver, which DNS
// blocklists answer where large public resolvers are refused.
var LookupName = Register(Def[LookupNameInput, AddressList]{
	Name:    "LookupName",
	Summary: "Look up a name",
	Description: "Resolves a name to its addresses through the server's own resolver, which DNS blocklists answer where they refuse large " +
		"public resolvers. A name that doesn't exist isn't an error: found is false, which is how a blocklist says it doesn't list an address.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in LookupNameInput) (AddressList, error) {
		addrs, err := env.System.Probe.LookupIP(ctx, in.Name)
		if errors.Is(err, system.ErrNotFound) {
			return AddressList{}, nil
		}
		if err != nil {
			return AddressList{}, err
		}
		return AddressList{Found: len(addrs) > 0, Addresses: addrs}, nil
	},
})

// mailPorts are the ports DialMail may try: SMTP, submission and SMTPS.
var mailPorts = []int{25, 465, 587}

// DialMailInput is a mail server to try to reach.
type DialMailInput struct {
	// Address is host:port on one of the mail ports.
	Address string `json:"address" doc:"The mail server's host and port: 25, 465 or 587" example:"gmail-smtp-in.l.google.com:25"`
	// Source is one of the server's addresses to connect from.
	Source netip.Addr `json:"source,omitzero" doc:"The server's address to connect from; the one routing picks when left out"`
	// TimeoutSeconds bounds the attempt; ten seconds when zero.
	TimeoutSeconds int `json:"timeoutSeconds,omitempty" doc:"How long to wait for the connection and the greeting, up to 30 seconds"`
}

// Validate implements Input. Only mail ports of public hosts are tried, so
// the operation can't be used to look around the server's own networks.
func (in DialMailInput) Validate() error {
	host, port, err := net.SplitHostPort(in.Address)
	if err != nil {
		return fmt.Errorf("%q isn't host:port", in.Address)
	}
	n, err := strconv.Atoi(port)
	if err != nil || !slices.Contains(mailPorts, n) {
		return fmt.Errorf("port %s isn't a mail port (25, 465 or 587)", port)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !publicAddress(addr) {
			return fmt.Errorf("%s isn't a public address", addr)
		}
	} else if !system.ValidProbeName(host) {
		return fmt.Errorf("%q isn't a host name", host)
	}
	if in.TimeoutSeconds < 0 || in.TimeoutSeconds > int(system.MaxDialTimeout/time.Second) {
		return fmt.Errorf("the timeout must be between 0 and %d seconds", int(system.MaxDialTimeout/time.Second))
	}
	return nil
}

// publicAddress reports whether an address is reachable on the internet,
// rather than the server itself or a private network.
func publicAddress(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !a.IsLoopback() && !a.IsLinkLocalUnicast()
}

// DialMail connects to a mail server from the server and reads its
// greeting, which shows whether the server's provider lets mail out: many
// block port 25 until asked.
var DialMail = Register(Def[DialMailInput, system.DialResult]{
	Name:     "DialMail",
	Summary:  "Try to reach a mail server",
	ReadOnly: true,
	Description: "Connects to a mail server's port 25, 465 or 587 from the server, optionally from one of its addresses, and reads the greeting. " +
		"A connection that times out is reported, not refused: it is what a blocked port looks like. Only public hosts are tried.",
	Run: func(ctx context.Context, env *Env, in DialMailInput) (system.DialResult, error) {
		host, port, _ := net.SplitHostPort(in.Address)
		target := in.Address
		if _, err := netip.ParseAddr(host); err != nil {
			// The name is resolved here, so a name that points at the
			// server's own networks is refused like an address would be.
			addrs, err := env.System.Probe.LookupIP(ctx, host)
			if err != nil {
				return system.DialResult{Error: err.Error()}, nil
			}
			var public []netip.Addr
			for _, a := range addrs {
				if publicAddress(a) && (!in.Source.IsValid() || a.Is4() == in.Source.Unmap().Is4()) {
					public = append(public, a)
				}
			}
			if len(public) == 0 {
				return system.DialResult{Error: host + " has no public address to try"}, nil
			}
			target = net.JoinHostPort(public[0].String(), port)
		}
		return env.System.Probe.Dial(ctx, system.DialRequest{
			Address: target, Source: in.Source, Timeout: time.Duration(in.TimeoutSeconds) * time.Second,
		})
	},
})

// echoServices are where LookupPublicAddress asks which address the
// internet sees the server at, for each family; each answers with the
// address and nothing else. The second is asked when the first doesn't
// answer.
var echoServices = map[int][]string{
	4: {"https://ipv4.icanhazip.com/", "https://api.ipify.org/"},
	6: {"https://ipv6.icanhazip.com/", "https://api6.ipify.org/"},
}

// carrierNATRange is the range carriers share between their customers.
var carrierNATRange = netip.MustParsePrefix("100.64.0.0/10")

// unreachableRanges are the special-purpose ranges whose addresses the
// internet can't reach, from IANA's registries, beyond those netip already
// knows as private, loopback, link-local or multicast.
var unreachableRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2002::/16"),
}

// documentationRanges are set aside for examples. The simulated server is
// reached at them, so only its answers may carry them.
var documentationRanges = []netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("2001:db8::/32"),
}

func inRanges(prefixes []netip.Prefix, a netip.Addr) bool {
	return slices.ContainsFunc(prefixes, func(p netip.Prefix) bool { return p.Contains(a) })
}

// PublicAddressInput asks for one family's public address.
type PublicAddressInput struct {
	Family int `json:"family" enum:"4,6" doc:"4 for the IPv4 address, 6 for the IPv6 one"`
}

// Validate implements Input.
func (in PublicAddressInput) Validate() error {
	if _, ok := echoServices[in.Family]; !ok {
		return fmt.Errorf("family %d isn't 4 or 6", in.Family)
	}
	return nil
}

// PublicAddress is the address the internet sees the server at.
type PublicAddress struct {
	Address string `json:"address,omitempty" doc:"The address, when one was found"`
	// CarrierNAT says the address is the carrier's own, shared with its
	// other customers, so nothing outside reaches the server on it.
	CarrierNAT bool   `json:"carrierNat,omitempty" doc:"Whether the address is in the range carriers use for their own NAT"`
	Error      string `json:"error,omitempty" doc:"Why no address was found, such as a connection without IPv6"`
	Source     string `json:"source,omitempty" doc:"The service that answered"`
}

// parseEchoAnswer reads an echo service's answer: one address of the family
// asked for that the internet reaches. Documentation addresses pass only
// with examples, as the simulated server answers with them.
func parseEchoAnswer(body []byte, family int, examples bool) (netip.Addr, error) {
	body = bytes.TrimSpace(body)
	if len(body) == 0 || len(body) > 64 {
		return netip.Addr{}, errors.New("the address service gave no usable answer")
	}
	addr, err := netip.ParseAddr(string(body))
	if err != nil {
		return netip.Addr{}, fmt.Errorf("the address service answered %q: %w", body, err)
	}
	addr = addr.Unmap()
	switch {
	case addr.Zone() != "":
		return netip.Addr{}, fmt.Errorf("the address service answered a scoped address %s", addr)
	case family == 4 && !addr.Is4(), family == 6 && !addr.Is6():
		return netip.Addr{}, fmt.Errorf("asked for an IPv%d address, got %s", family, addr)
	case carrierNATRange.Contains(addr):
		return addr, nil
	case !addr.IsGlobalUnicast() || addr.IsPrivate() || inRanges(unreachableRanges, addr):
		return netip.Addr{}, fmt.Errorf("%s is not an address the internet reaches", addr)
	case !examples && inRanges(documentationRanges, addr):
		return netip.Addr{}, fmt.Errorf("%s is an address for examples, which the internet doesn't reach", addr)
	}
	return addr, nil
}

// LookupPublicAddress asks an address echo service which address the
// internet sees the server at, which tells a server behind NAT the address
// of the router in front of it.
var LookupPublicAddress = Register(Def[PublicAddressInput, PublicAddress]{
	Name:    "LookupPublicAddress",
	Summary: "Find the address the internet sees the server at",
	Description: "Asks an address echo service over HTTPS, icanhazip.com or else ipify.org, which IPv4 or IPv6 address the internet sees " +
		"this server at, as the setup wizard does to find the router's address in front of a server behind NAT. Answers the internet " +
		"couldn't reach are refused, and an address in the range carriers share between customers is flagged. No address isn't an error: " +
		"the answer says why there is none.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in PublicAddressInput) (PublicAddress, error) {
		var last error
		for _, url := range echoServices[in.Family] {
			body, err := fetchEcho(ctx, env.System, url)
			if err != nil {
				last = err
				continue
			}
			addr, err := parseEchoAnswer(body, in.Family, env.System.Name == "sim")
			if err != nil {
				last = err
				continue
			}
			return PublicAddress{Address: addr.String(), CarrierNAT: carrierNATRange.Contains(addr), Source: url}, nil
		}
		return PublicAddress{Error: last.Error()}, nil
	},
})

// fetchEcho downloads an echo service's answer of at most 256 bytes.
func fetchEcho(ctx context.Context, sys *system.Backend, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r, err := sys.Packages.Fetch(ctx, url)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	body, err := io.ReadAll(io.LimitReader(r, 257))
	if err != nil {
		return nil, err
	}
	if len(body) > 256 {
		return nil, fmt.Errorf("%s answered with more than an address: %w", url, system.ErrTooLarge)
	}
	return body, nil
}
