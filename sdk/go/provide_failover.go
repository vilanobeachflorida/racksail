package addon

import (
	"context"
	"encoding/json"
	"net/netip"
)

// FailoverAddress is one movable address at a hosting provider.
type FailoverAddress struct {
	// Address is an address, or the network of a floating IPv6 block.
	Address string `json:"address"`
	// Target is the provider's ID of the server it is routed to; empty
	// when it isn't routed anywhere.
	Target string `json:"target,omitempty"`
	// ID is the provider's own ID of the address.
	ID string `json:"id,omitempty"`
}

// FailoverIPs is an account at a hosting provider whose floating or
// failover addresses can be routed to any of its servers. The network
// module moves an address to the server it runs on, as when the server
// the address was on failed. Servers and addresses go by the provider's
// IDs of them: a number, a name or an address.
type FailoverIPs interface {
	// List returns the account's movable addresses, each once.
	List(ctx context.Context) ([]FailoverAddress, error)
	// Route routes an address to a server.
	Route(ctx context.Context, address netip.Addr, server string) error
}

// ProvideFailoverIPs provides the failover-ip capability with the account
// open returns.
func (a *Addon) ProvideFailoverIPs(open func(ctx context.Context, settings json.RawMessage) (FailoverIPs, error)) {
	a.Provide(CapabilityFailoverIP, "list", func(ctx context.Context, settings, _ json.RawMessage) (any, error) {
		f, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		addresses, err := f.List(ctx)
		if err != nil {
			return nil, err
		}
		if addresses == nil {
			addresses = []FailoverAddress{}
		}
		return map[string]any{"addresses": addresses}, nil
	})
	a.Provide(CapabilityFailoverIP, "route", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		var in struct {
			Address netip.Addr `json:"address"`
			Server  string     `json:"server"`
		}
		if err := decodeStrict(input, &in, "the route call"); err != nil {
			return nil, err
		}
		if !in.Address.IsValid() || in.Server == "" {
			return nil, Invalid("the route call needs an address and a server")
		}
		f, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		return struct{}{}, f.Route(ctx, in.Address, in.Server)
	})
}
