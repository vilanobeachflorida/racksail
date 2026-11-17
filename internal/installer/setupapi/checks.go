package setupapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The wizard's live checks look at the server the way the internet does,
// through the agent: which addresses the server has and which one the
// internet sees, what its names resolve to, whether its addresses have
// reverse DNS and whether its provider lets mail out on port 25.

// MailProbe is the mail server the check of port 25 tries to reach.
const MailProbe = "gmail-smtp-in.l.google.com:25"

// publicAddressOp is the agent's operation that asks an address echo
// service which address the internet sees the server at. The home module
// defines it, and every agent has it whether or not the module is on.
const publicAddressOp = "home.LookupAddress"

// addressTTL is how long the addresses found are reused, so checking a
// name as someone types it doesn't ask the echo service every time.
const addressTTL = time.Minute

// carrierNAT is the range carriers share between their customers.
var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// SetupCheckInput says what to check besides the server's addresses.
type SetupCheckInput struct {
	Name        string   `json:"name,omitempty" maxLength:"253" doc:"The server's fully qualified name to look up, such as server1.example.com" example:"server1.example.com"`
	Nameservers []string `json:"nameservers,omitempty" maxItems:"13" doc:"Name server names to look up, such as ns1.example.com, which should point at the server when it answers for its domains"`
	Mail        bool     `json:"mail,omitempty" doc:"Also check that mail can leave the server on port 25, and the reverse DNS of its public addresses"`
}

// SetupChecks are what the checks found.
type SetupChecks struct {
	Addresses   SetupAddressCheck   `json:"addresses" doc:"The server's addresses and the one the internet sees"`
	Name        *SetupNameCheck     `json:"name,omitempty" doc:"What the server's name resolves to"`
	Nameservers []SetupNameCheck    `json:"nameservers,omitempty" doc:"What each name server's name resolves to"`
	Mail        *SetupMailCheck     `json:"mail,omitempty" doc:"Whether mail can leave on port 25"`
	Reverse     []SetupReverseCheck `json:"reverse,omitempty" doc:"The reverse DNS of each public address"`
	CheckedAt   time.Time           `json:"checkedAt" doc:"When the checks ran"`
}

// SetupAddressCheck is which addresses the server has and which one the
// internet sees.
type SetupAddressCheck struct {
	Local []SetupLocalAddress `json:"local,omitempty" doc:"The addresses on the server's interfaces"`
	IPv4  string              `json:"ipv4,omitempty" doc:"The IPv4 address the internet sees the server at" example:"203.0.113.10"`
	IPv6  string              `json:"ipv6,omitempty" doc:"The server's public IPv6 address" example:"2001:db8::10"`
	// NAT says the server only has a private IPv4 address, so a router
	// forwards what reaches the public one.
	NAT bool `json:"nat" doc:"Whether the server reaches the internet through NAT: it has only a private IPv4 address, and a router forwards what reaches the public one"`
	// CarrierNAT says even the router's address is the carrier's own,
	// shared with other customers, so nothing can reach the server on it.
	CarrierNAT bool   `json:"carrierNat,omitempty" doc:"Whether the internet sees an address in the range carriers share between customers, so nothing outside can reach the server on it"`
	Error      string `json:"error,omitempty" doc:"Why the public IPv4 address isn't known"`
}

// SetupLocalAddress is an address on one of the server's interfaces.
type SetupLocalAddress struct {
	Interface string `json:"interface" doc:"The interface" example:"eno1"`
	Address   string `json:"address" doc:"The address, without its prefix length" example:"192.168.1.10"`
	Public    bool   `json:"public" doc:"Whether the internet can reach it directly"`
}

// Name check states.
const (
	NameHere      = "here"
	NamePartly    = "partly"
	NameElsewhere = "elsewhere"
	NameMissing   = "missing"
	NameInvalid   = "invalid"
	NameError     = "error"
)

// SetupNameCheck is what a name resolves to.
type SetupNameCheck struct {
	Name      string   `json:"name" doc:"The name looked up"`
	State     string   `json:"state" enum:"here,partly,elsewhere,missing,invalid,error" doc:"here when every address it has is the server's, partly when only some are, elsewhere when none are, missing when it doesn't resolve"`
	Addresses []string `json:"addresses,omitempty" doc:"The addresses it resolves to"`
	Error     string   `json:"error,omitempty" doc:"Why it couldn't be looked up"`
}

// SetupMailCheck is whether the server reached a mail server on port 25.
type SetupMailCheck struct {
	Target   string `json:"target" doc:"The mail server tried"`
	Open     bool   `json:"open" doc:"Whether it answered, so the server's provider doesn't block port 25"`
	Greeting string `json:"greeting,omitempty" doc:"What it answered"`
	Error    string `json:"error,omitempty" doc:"Why the connection failed; a timeout is what a blocked port looks like"`
}

// Reverse check states.
const (
	ReverseMatch   = "match"
	ReverseOther   = "other"
	ReverseMissing = "missing"
	ReverseError   = "error"
)

// SetupReverseCheck is the reverse DNS of one of the server's public addresses.
type SetupReverseCheck struct {
	Address string   `json:"address" doc:"The address"`
	Names   []string `json:"names,omitempty" doc:"The names its PTR records give"`
	State   string   `json:"state" enum:"match,other,missing,error" doc:"match when it gives the server's name, other when it gives another, missing when it has none"`
	Error   string   `json:"error,omitempty" doc:"Why it couldn't be looked up"`
}

// checker runs the checks through the agent.
type checker struct {
	agent agent.Client
	now   func() time.Time

	mu      sync.Mutex
	found   *SetupAddressCheck
	foundAt time.Time
	pending chan struct{}
}

func newChecker(client agent.Client) *checker {
	return &checker{agent: client, now: time.Now}
}

// run runs the checks the input asks for.
func (c *checker) run(ctx context.Context, in SetupCheckInput) SetupChecks {
	out := SetupChecks{Addresses: c.addresses(ctx), CheckedAt: c.now().UTC()}
	own := ownAddresses(out.Addresses)
	if in.Name != "" {
		n := c.name(ctx, in.Name, own)
		out.Name = &n
	}
	for _, ns := range in.Nameservers {
		out.Nameservers = append(out.Nameservers, c.name(ctx, ns, own))
	}
	if in.Mail {
		m := c.mail(ctx)
		out.Mail = &m
		for _, a := range []string{out.Addresses.IPv4, out.Addresses.IPv6} {
			if a != "" {
				out.Reverse = append(out.Reverse, c.reverse(ctx, a, in.Name))
			}
		}
	}
	return out
}

// addresses finds the server's addresses, reusing what it found for a
// minute. SetupChecks that run together wait for one lookup.
func (c *checker) addresses(ctx context.Context) SetupAddressCheck {
	c.mu.Lock()
	if c.found != nil && c.now().Sub(c.foundAt) < addressTTL {
		found := *c.found
		c.mu.Unlock()
		return found
	}
	if wait := c.pending; wait != nil {
		c.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return SetupAddressCheck{Error: ctx.Err().Error()}
		}
		return c.addresses(ctx)
	}
	done := make(chan struct{})
	c.pending = done
	c.mu.Unlock()

	found := c.lookUpAddresses(ctx)
	c.mu.Lock()
	if found.Error == "" {
		c.found, c.foundAt = &found, c.now()
	}
	c.pending = nil
	close(done)
	c.mu.Unlock()
	return found
}

func (c *checker) lookUpAddresses(ctx context.Context) SetupAddressCheck {
	var out SetupAddressCheck
	state, err := agent.GetNetworkState.Call(ctx, c.agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		out.Error = "the server's interfaces couldn't be read: " + err.Error()
		return out
	}
	private4 := false
	for _, ifc := range state.Interfaces {
		if ifc.Type == "loopback" {
			continue
		}
		for _, a := range ifc.Addresses {
			p, err := netip.ParsePrefix(a.CIDR)
			if err != nil {
				continue
			}
			addr := p.Addr().Unmap()
			if !addr.IsGlobalUnicast() {
				continue
			}
			public := routable(addr)
			out.Local = append(out.Local, SetupLocalAddress{Interface: ifc.Name, Address: addr.String(), Public: public})
			switch {
			case public && addr.Is4() && out.IPv4 == "":
				out.IPv4 = addr.String()
			case public && addr.Is6() && out.IPv6 == "":
				out.IPv6 = addr.String()
			case !public && addr.Is4():
				private4 = true
			}
		}
	}
	if out.IPv4 != "" || !private4 {
		return out
	}
	// Only a private IPv4 address: a router in front translates, and the
	// echo service says which address it has.
	out.NAT = true
	raw, err := c.agent.Call(ctx, publicAddressOp, json.RawMessage(`{"family":4}`), agent.CallOptions{})
	if err != nil {
		out.Error = "the address the internet sees couldn't be asked for: " + err.Error()
		return out
	}
	var answer struct {
		Address    string `json:"address"`
		CarrierNAT bool   `json:"carrierNat"`
		Error      string `json:"error"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		out.Error = err.Error()
		return out
	}
	out.IPv4, out.CarrierNAT, out.Error = answer.Address, answer.CarrierNAT, answer.Error
	return out
}

// routable reports whether the internet can reach an address directly.
// Documentation addresses count, as the simulated server has them.
func routable(a netip.Addr) bool {
	return a.IsGlobalUnicast() && !a.IsPrivate() && !a.IsLinkLocalUnicast() && !carrierNAT.Contains(a)
}

// ownAddresses are the addresses a name of the server may point at: its
// own and the one the internet sees it at.
func ownAddresses(a SetupAddressCheck) []netip.Addr {
	var own []netip.Addr
	for _, l := range a.Local {
		if addr, err := netip.ParseAddr(l.Address); err == nil {
			own = append(own, addr)
		}
	}
	for _, s := range []string{a.IPv4, a.IPv6} {
		if addr, err := netip.ParseAddr(s); err == nil && !slices.Contains(own, addr) {
			own = append(own, addr)
		}
	}
	return own
}

// cleanName lowercases a name and drops its final dot.
func cleanName(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
}

// name looks a name up and compares what it resolves to with the server's
// addresses.
func (c *checker) name(ctx context.Context, name string, own []netip.Addr) SetupNameCheck {
	res := SetupNameCheck{Name: cleanName(name)}
	if !capabilities.ValidDNSName(res.Name) || !strings.Contains(res.Name, ".") || !system.ValidProbeName(res.Name) {
		res.State = NameInvalid
		res.Error = fmt.Sprintf("%q isn't a fully qualified name such as server1.example.com", name)
		return res
	}
	found, err := agent.LookupName.Call(ctx, c.agent, agent.LookupNameInput{Name: res.Name}, agent.CallOptions{})
	switch {
	case err != nil:
		res.State, res.Error = NameError, err.Error()
		return res
	case !found.Found || len(found.Addresses) == 0:
		res.State = NameMissing
		return res
	}
	here := 0
	for _, a := range found.Addresses {
		a = a.Unmap()
		res.Addresses = append(res.Addresses, a.String())
		if slices.Contains(own, a) {
			here++
		}
	}
	switch here {
	case len(found.Addresses):
		res.State = NameHere
	case 0:
		res.State = NameElsewhere
	default:
		res.State = NamePartly
	}
	return res
}

// mail tries to reach a large mail provider's server on port 25.
func (c *checker) mail(ctx context.Context) SetupMailCheck {
	res := SetupMailCheck{Target: MailProbe}
	dial, err := agent.DialMail.Call(ctx, c.agent, agent.DialMailInput{Address: MailProbe}, agent.CallOptions{})
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Open, res.Greeting, res.Error = dial.Connected, dial.Greeting, dial.Error
	return res
}

// reverse looks up an address's PTR records and compares them with the
// server's name, when there is one to compare with.
func (c *checker) reverse(ctx context.Context, address, name string) SetupReverseCheck {
	res := SetupReverseCheck{Address: address}
	addr, err := netip.ParseAddr(address)
	if err != nil {
		res.State, res.Error = ReverseError, err.Error()
		return res
	}
	names, err := agent.LookupAddress.Call(ctx, c.agent, agent.LookupAddressInput{Address: addr}, agent.CallOptions{})
	if err != nil {
		res.State, res.Error = ReverseError, err.Error()
		return res
	}
	if !names.Found {
		res.State = ReverseMissing
		return res
	}
	want := cleanName(name)
	res.State = ReverseOther
	for _, n := range names.Names {
		res.Names = append(res.Names, cleanName(n))
		if want != "" && cleanName(n) == want {
			res.State = ReverseMatch
		}
	}
	return res
}
