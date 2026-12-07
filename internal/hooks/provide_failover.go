package hooks

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// FailoverIPs is what provide.failover-ip providers implement: an account
// at a provider whose floating or failover addresses can be routed to any
// of its servers. The network module moves an address to the server it
// runs on through it, as when the server the address was on failed.
type FailoverIPs interface {
	// List returns the account's movable addresses, each with the
	// provider's ID of the server it is routed to.
	List(ctx context.Context) ([]FailoverAddress, error)
	// Route routes an address to a server, by the provider's ID of it.
	Route(ctx context.Context, address netip.Addr, server string) error
}

// FailoverAddress is one movable address at a provider.
type FailoverAddress struct {
	// Address is an address, or the network of a floating IPv6 block.
	Address string `json:"address" doc:"The address, or the network of a floating IPv6 block" example:"198.51.100.40"`
	// Target is the provider's ID of the server it is routed to; empty
	// when it isn't routed anywhere.
	Target string `json:"target,omitempty" doc:"The provider's ID of the server it is routed to"`
	// ID is the provider's own ID of the address.
	ID string `json:"id,omitempty" doc:"The provider's own ID of the address"`
}

// The methods of provide.failover-ip, as add-ons answer them at
// POST /provide/failover-ip/<method>.
const (
	// MethodFailoverList takes nothing and answers with a
	// FailoverAddressList.
	MethodFailoverList = "list"
	// MethodFailoverRoute takes a FailoverRoute and answers with nothing.
	MethodFailoverRoute = "route"
)

// FailoverAddressList is the movable addresses of an account.
type FailoverAddressList struct {
	Addresses []FailoverAddress `json:"addresses" doc:"The account's movable addresses, each once"`
}

// FailoverRoute asks for an address to be routed to a server.
type FailoverRoute struct {
	Address netip.Addr `json:"address" doc:"The address to route" example:"198.51.100.40"`
	Server  string     `json:"server" doc:"The provider's ID of the server to route it to" example:"4815162342"`
}

// failoverIDPattern is what a provider's IDs of servers and addresses may
// look like: a number, a name or an address, nothing that could break out
// of a URL path or a log line.
var failoverIDPattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// ValidFailoverID reports whether s is something a provider names a
// server or an address by.
func ValidFailoverID(s string) bool { return failoverIDPattern.MatchString(s) }

// maxFailoverAddresses bounds what one account answers with.
const maxFailoverAddresses = 10000

// RemoteFailoverIPs returns a Caller, as an add-on's provider opens to, as
// FailoverIPs speaking the methods above. It checks what goes out and what
// comes back: addresses are addresses or networks, once each, and IDs are
// what a provider names things by.
func RemoteFailoverIPs(c auth.Caller) FailoverIPs { return remoteFailover{c} }

type remoteFailover struct{ c auth.Caller }

func (r remoteFailover) List(ctx context.Context) ([]FailoverAddress, error) {
	var out FailoverAddressList
	if err := r.c.Call(ctx, MethodFailoverList, struct{}{}, &out); err != nil {
		return nil, err
	}
	if len(out.Addresses) > maxFailoverAddresses {
		return nil, fmt.Errorf("the provider answered with %d addresses, more than %d", len(out.Addresses), maxFailoverAddresses)
	}
	seen := map[string]bool{}
	for _, a := range out.Addresses {
		_, aerr := netip.ParseAddr(a.Address)
		_, perr := netip.ParsePrefix(a.Address)
		switch {
		case aerr != nil && perr != nil:
			return nil, fmt.Errorf("the provider answered with %q, which isn't an address or a network", a.Address)
		case seen[a.Address]:
			return nil, fmt.Errorf("the provider answered with %s twice", a.Address)
		case a.Target != "" && !ValidFailoverID(a.Target):
			return nil, fmt.Errorf("the provider routes %s to %q, which isn't a server's ID", a.Address, a.Target)
		case a.ID != "" && !ValidFailoverID(a.ID):
			return nil, fmt.Errorf("the provider names %s %q, which isn't an ID", a.Address, a.ID)
		}
		seen[a.Address] = true
	}
	return out.Addresses, nil
}

func (r remoteFailover) Route(ctx context.Context, address netip.Addr, server string) error {
	if !address.IsValid() {
		return fmt.Errorf("give an address to route")
	}
	if !ValidFailoverID(server) {
		return fmt.Errorf("%q isn't a server's ID", server)
	}
	return r.c.Call(ctx, MethodFailoverRoute, FailoverRoute{Address: address.Unmap(), Server: server}, &struct{}{})
}
