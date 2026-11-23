package cluster

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What runs on one server of the cluster and takes connections from
// others, such as a database server the sites on another server use, has
// its port opened to those alone: each server's firewall keeps the
// networks and ports in sets of its own (system.ClusterTCPSet), which the
// cluster fills every minute from what the modules say, and empties of what
// they no longer say.

// wantedPorts are the elements each server's cluster port sets should
// hold, by server, the panel's own under the empty ID: what the databases
// module's provisioning says its servers take connections from
// (capabilities.ClusterPorts).
func (m *Module) wantedPorts(ctx context.Context) (map[store.ID][]string, error) {
	svc := m.services()
	out := map[store.ID][]string{}
	provider, err := capabilities.Databases.Get(svc.Capabilities)
	if err != nil {
		return out, nil
	}
	lister, ok := provider.(capabilities.ClusterPorts)
	if !ok {
		return out, nil
	}
	ports, err := lister.ClusterPorts(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	for _, port := range ports {
		if port.Port <= 0 || port.Port > 65535 {
			continue
		}
		for _, from := range port.From {
			v := from.Masked().String()
			if from.IsSingleIP() {
				v = from.Addr().String()
			}
			v += " . " + strconv.Itoa(port.Port)
			if system.ValidPortElement(v) && !slices.Contains(out[port.Server], v) {
				out[port.Server] = append(out[port.Server], v)
			}
		}
	}
	return out, nil
}

// openPorts opens the ports what runs on the cluster's servers takes
// connections on, on every server that answers, and closes the rest.
func (m *Module) openPorts(ctx context.Context, servers []*store.Object[ServerSpec, ServerStatus]) {
	svc := m.services()
	want, err := m.wantedPorts(ctx)
	if err != nil {
		if svc.Log != nil {
			svc.Log.Warn("reading which ports the cluster's servers open to each other", "error", err)
		}
		return
	}
	targets := []store.ID{""}
	for _, s := range servers {
		if !s.Deleted() && s.Status.JoinedAt != nil {
			if on, _ := m.online(s.ID); on {
				targets = append(targets, s.ID)
			}
		}
	}
	for _, server := range targets {
		client, err := m.agentOf(ctx, server)
		if err == nil && client != nil {
			err = syncPortSets(ctx, client, want[server])
		}
		if err != nil && svc.Log != nil {
			svc.Log.Warn("opening the ports a server's databases take other servers' connections on", "server", server, "error", err)
		}
	}
}

// syncPortSets makes a server's cluster port sets hold what is wanted. A
// server without Racksail's firewall, or with a ruleset from before the
// sets, has nothing to open.
func syncPortSets(ctx context.Context, client agent.Client, want []string) error {
	for _, v6 := range []bool{false, true} {
		set := system.FirewallSet(system.ClusterTCPSet, v6)
		list, err := agent.ListFirewallElements.Call(ctx, client, agent.SetRefInput{Set: set}, agent.CallOptions{})
		if errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) {
			return nil
		}
		if err != nil {
			return err
		}
		have := map[string]bool{}
		for _, e := range list.Elements {
			have[e.Value] = true
		}
		var add, drop []system.SetElement
		for _, v := range want {
			if portElementIs6(v) == v6 && !have[v] {
				add = append(add, system.SetElement{Value: v})
			}
		}
		for v := range have {
			if !slices.Contains(want, v) {
				drop = append(drop, system.SetElement{Value: v})
			}
		}
		if len(add) > 0 {
			if _, err := agent.AddFirewallElements.Call(ctx, client, agent.SetElementsInput{Set: set, Elements: add}, agent.CallOptions{}); err != nil {
				return err
			}
		}
		if len(drop) > 0 {
			slices.SortFunc(drop, func(a, b system.SetElement) int { return strings.Compare(a.Value, b.Value) })
			if _, err := agent.DeleteFirewallElements.Call(ctx, client, agent.SetElementsInput{Set: set, Elements: drop}, agent.CallOptions{}); err != nil {
				return err
			}
		}
	}
	return nil
}

// portElementIs6 reports whether an element of the port sets is an IPv6
// network's.
func portElementIs6(v string) bool {
	network, _, _ := strings.Cut(v, " . ")
	if p, err := netip.ParsePrefix(network); err == nil {
		return p.Addr().Is6()
	}
	a, err := netip.ParseAddr(network)
	return err == nil && a.Is6()
}
