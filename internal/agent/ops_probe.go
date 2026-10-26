package agent

import (
	"context"
	"errors"
	"fmt"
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
