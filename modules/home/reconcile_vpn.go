package home

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// vpnNetworks are a VPN's tunnel networks; the IPv6 one is invalid when
// the VPN has none.
func vpnNetworks(s VPNSpec) (netip.Prefix, netip.Prefix, error) {
	n4, err := netip.ParsePrefix(s.Network)
	if err != nil {
		return netip.Prefix{}, netip.Prefix{}, fmt.Errorf("the VPN's network %q: %w", s.Network, err)
	}
	var n6 netip.Prefix
	if s.Network6 != "" {
		if n6, err = netip.ParsePrefix(s.Network6); err != nil {
			return netip.Prefix{}, netip.Prefix{}, fmt.Errorf("the VPN's IPv6 network %q: %w", s.Network6, err)
		}
	}
	return n4.Masked(), n6.Masked(), nil
}

// peerAddresses are a peer's addresses inside the tunnel.
func peerAddresses(vpn VPNSpec, peer VPNPeerSpec) (netip.Addr, netip.Addr, error) {
	n4, n6, err := vpnNetworks(vpn)
	if err != nil {
		return netip.Addr{}, netip.Addr{}, err
	}
	a4, err := netip.ParseAddr(peer.Address)
	if err != nil {
		return netip.Addr{}, netip.Addr{}, fmt.Errorf("the peer's address %q: %w", peer.Address, err)
	}
	a6, _ := peerAddress6(n4, n6, a4)
	return a4, a6, nil
}

// nextPeerAddress is the lowest address of a VPN's network no other peer
// has, for a new peer.
func nextPeerAddress(ctx context.Context, rd store.Reader, vpn *store.Object[VPNSpec, VPNStatus], self store.ID) (netip.Addr, error) {
	n4, _, err := vpnNetworks(vpn.Spec)
	if err != nil {
		return netip.Addr{}, err
	}
	peers, err := listAll(ctx, rd, VPNPeer, map[string]string{"vpn": string(vpn.ID)})
	if err != nil {
		return netip.Addr{}, err
	}
	taken := map[netip.Addr]bool{}
	for _, p := range peers {
		if p.ID == self {
			continue
		}
		if a, err := netip.ParseAddr(p.Spec.Address); err == nil {
			taken[a] = true
		}
	}
	for a := serverAddress(n4).Next(); n4.Contains(a); a = a.Next() {
		if usablePeerAddress(n4, a) && !taken[a] {
			return a, nil
		}
	}
	return netip.Addr{}, ErrNoFreeAddress.New("vpn", vpn.Spec.Interface, "network", n4.String())
}

// serverConfig is a VPN's interface with its peers, as the agent sets it
// up.
func serverConfig(ctx context.Context, rd store.Reader, sec secrets.Reader, vpn *store.Object[VPNSpec, VPNStatus]) (WireGuardServer, error) {
	s := vpn.Spec
	n4, n6, err := vpnNetworks(s)
	if err != nil {
		return WireGuardServer{}, err
	}
	srv := WireGuardServer{
		Interface: s.Interface, Port: s.Port, MTU: s.MTU, Forward: s.Reach != "server",
		Addresses: []string{netip.PrefixFrom(serverAddress(n4), n4.Bits()).String()},
	}
	if n6.IsValid() {
		srv.Addresses = append(srv.Addresses, netip.PrefixFrom(serverAddress(n6), n6.Bits()).String())
	}
	peers, err := listAll(ctx, rd, VPNPeer, map[string]string{"vpn": string(vpn.ID)})
	if err != nil {
		return WireGuardServer{}, err
	}
	slices.SortFunc(peers, func(a, b *store.Object[VPNPeerSpec, VPNPeerStatus]) int {
		return strings.Compare(string(a.ID), string(b.ID))
	})
	for _, p := range peers {
		if p.Spec.Disabled {
			continue
		}
		a4, a6, err := peerAddresses(s, p.Spec)
		if err != nil {
			return WireGuardServer{}, fmt.Errorf("peer %s: %w", p.Spec.Name, err)
		}
		wp := WireGuardPeer{ID: string(p.ID), PublicKey: p.Spec.PublicKey, AllowedIPs: []string{netip.PrefixFrom(a4, 32).String()}}
		if a6.IsValid() {
			wp.AllowedIPs = append(wp.AllowedIPs, netip.PrefixFrom(a6, 128).String())
		}
		if wp.PresharedKey, err = secretOf(ctx, sec, p.Spec.PresharedKey); err != nil {
			return WireGuardServer{}, fmt.Errorf("the preshared key of %s: %w", p.Spec.Name, err)
		}
		srv.Peers = append(srv.Peers, wp)
	}
	return srv, nil
}

// vpnSteps set a VPN up with its peers: WireGuard's tools for reading its
// peers, the server's key and the interface.
func (m *Module) vpnSteps(ctx context.Context, rd store.Reader, sec secrets.Reader, vpn *store.Object[VPNSpec, VPNStatus]) ([]agent.Step, error) {
	srv, err := serverConfig(ctx, rd, sec, vpn)
	if err != nil {
		return nil, err
	}
	steps, err := modules.InstallSteps(ctx, rd, m.Manifest(), "wireguard-tools", modules.Install{})
	if err != nil {
		return nil, err
	}
	return append(steps,
		EnsureWireGuardKey.Titled("Make the key of "+srv.Interface, InterfaceInput{Interface: srv.Interface}),
		ConfigureWireGuard.Titled(fmt.Sprintf("Set up %s with %d peers", srv.Interface, len(srv.Peers)), WireGuardInput{Server: srv}),
	), nil
}

type vpnReconciler struct{ m *Module }

// Concurrency keeps a VPN's interface from being set up twice at once.
func (r *vpnReconciler) Concurrency() int { return 1 }

func (r *vpnReconciler) Plan(ctx context.Context, obj *store.Object[VPNSpec, VPNStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{
			Steps: []agent.Step{RemoveWireGuard.Titled("Remove "+obj.Spec.Interface, InterfaceInput{Interface: obj.Spec.Interface})},
			Effects: []system.Effect{{
				Type: system.EffectFile, Action: "delete", Target: ServerKeyPath(obj.Spec.Interface), Destructive: true,
				Detail: "the server's key, so every peer of " + obj.Spec.Interface + " needs a new configuration if it comes back",
			}},
		}, nil
	}
	steps, err := r.m.vpnSteps(ctx, req.Read, req.Secrets, obj)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Steps: steps}, nil
}

func (r *vpnReconciler) Apply(ctx context.Context, obj *store.Object[VPNSpec, VPNStatus], plan reconcile.Plan, ex reconcile.Executor) (VPNStatus, error) {
	st := obj.Status
	results, err := ex.Run(ctx, plan.Steps)
	st.ObservedGeneration = obj.Generation
	now := time.Now()
	if err != nil {
		failed(&st.Status, obj.Generation, err, now)
		return st, err
	}
	ready(&st.Status, obj.Generation, now)
	if obj.Deleted() {
		return st, nil
	}
	for _, res := range results {
		if res.Step.Op != EnsureWireGuardKey.Name() {
			continue
		}
		var out KeyOutput
		if json.Unmarshal(res.Output, &out) == nil && out.PublicKey != "" {
			st.PublicKey = out.PublicKey
		}
	}
	n4, n6, _ := vpnNetworks(obj.Spec)
	st.Address = serverAddress(n4).String()
	st.Address6 = ""
	if n6.IsValid() {
		st.Address6 = serverAddress(n6).String()
	}
	host := obj.Spec.Endpoint
	if host == "" {
		host = r.m.serverName(ctx)
	}
	if host != "" {
		st.Endpoint = joinEndpoint(host, obj.Spec.Port)
	}
	peers, err := listAll(ctx, r.m.services().Store, VPNPeer, map[string]string{"vpn": string(obj.ID)})
	if err == nil {
		st.Peers = len(peers)
	}
	return st, nil
}

// serverName is the name the server is reached at, for VPN endpoints that
// name none: its fully qualified host name.
func (m *Module) serverName(ctx context.Context) string {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return ""
	}
	if svc.Config.Panel.Hostname != "" {
		return svc.Config.Panel.Hostname
	}
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return ""
	}
	if facts.FQDN != "" {
		return facts.FQDN
	}
	return facts.Hostname
}

// failed and ready set a status's phase and Ready condition as
// reconcile.ApplySteps does, for Apply functions that read the steps'
// results.
func failed(st *store.Status, generation int64, err error, now time.Time) {
	var none reconcile.Plan
	_ = reconcile.ApplySteps(context.Background(), generation, none, errExecutor{err}, st, now)
}

func ready(st *store.Status, generation int64, now time.Time) {
	var none reconcile.Plan
	_ = reconcile.ApplySteps(context.Background(), generation, none, errExecutor{}, st, now)
}

// errExecutor runs nothing and answers with err, so ApplySteps sets the
// status from an outcome already known.
type errExecutor struct{ err error }

func (e errExecutor) Run(context.Context, []agent.Step) ([]agent.StepResult, error) {
	return nil, e.err
}

type peerReconciler struct{ m *Module }

// Concurrency keeps one VPN's interface from being set up twice at once.
func (r *peerReconciler) Concurrency() int { return 1 }

func (r *peerReconciler) Plan(ctx context.Context, obj *store.Object[VPNPeerSpec, VPNPeerStatus], req reconcile.Request) (reconcile.Plan, error) {
	vpn, err := VPN.Get(ctx, req.Read, obj.Spec.VPN)
	if store.ErrNotFound.Is(err) || err == nil && vpn.Deleted() {
		// The VPN takes its peers with it.
		return reconcile.Plan{}, nil
	}
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps, err := r.m.vpnSteps(ctx, req.Read, req.Secrets, vpn)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Steps: steps}, nil
}

func (r *peerReconciler) Apply(ctx context.Context, obj *store.Object[VPNPeerSpec, VPNPeerStatus], plan reconcile.Plan, ex reconcile.Executor) (VPNPeerStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err != nil || obj.Deleted() {
		return st, err
	}
	svc := r.m.services()
	if svc == nil {
		return st, nil
	}
	if vpn, err := VPN.Get(ctx, svc.Store, obj.Spec.VPN); err == nil {
		if a4, a6, err := peerAddresses(vpn.Spec, obj.Spec); err == nil {
			st.Address = a4.String()
			st.Address6 = ""
			if a6.IsValid() {
				st.Address6 = a6.String()
			}
		}
	}
	return st, nil
}

// peerClientConfig is a peer's configuration, with its private key when
// one is given; a zero key leaves a line for the key the device made.
func (m *Module) peerClientConfig(ctx context.Context, rd store.Reader, peer *store.Object[VPNPeerSpec, VPNPeerStatus], private, preshared WireGuardKey) (ClientConfig, error) {
	vpn, err := VPN.Get(ctx, rd, peer.Spec.VPN)
	if err != nil {
		return ClientConfig{}, err
	}
	server, err := ParseWireGuardKey(vpn.Status.PublicKey)
	if err != nil {
		return ClientConfig{}, ErrVPNNotReady.New("vpn", vpn.Spec.Interface)
	}
	n4, n6, err := vpnNetworks(vpn.Spec)
	if err != nil {
		return ClientConfig{}, err
	}
	a4, a6, err := peerAddresses(vpn.Spec, peer.Spec)
	if err != nil {
		return ClientConfig{}, err
	}
	c := ClientConfig{
		PrivateKey: private, PresharedKey: preshared, ServerPublicKey: server,
		Addresses: []netip.Prefix{netip.PrefixFrom(a4, n4.Bits())},
		Keepalive: vpn.Spec.Keepalive, MTU: vpn.Spec.MTU,
		Tunnel: TunnelMode(vpn.Spec.Tunnel),
	}
	if a6.IsValid() {
		c.Addresses = append(c.Addresses, netip.PrefixFrom(a6, n6.Bits()))
	}
	if peer.Spec.Tunnel != "" {
		c.Tunnel = TunnelMode(peer.Spec.Tunnel)
	}
	dns, routes := vpn.Spec.DNS, vpn.Spec.Routes
	if len(peer.Spec.DNS) > 0 {
		dns = peer.Spec.DNS
	}
	if len(peer.Spec.Routes) > 0 {
		routes = peer.Spec.Routes
	}
	for _, d := range dns {
		if a, err := netip.ParseAddr(d); err == nil {
			c.DNS = append(c.DNS, a)
		}
	}
	for _, r := range routes {
		if p, err := netip.ParsePrefix(r); err == nil {
			c.Routes = append(c.Routes, p)
		}
	}
	host := vpn.Spec.Endpoint
	if host == "" {
		if ep := vpn.Status.Endpoint; ep != "" {
			c.Endpoint = ep
		} else if host = m.serverName(ctx); host == "" {
			return ClientConfig{}, ErrVPNNotReady.New("vpn", vpn.Spec.Interface)
		}
	}
	if c.Endpoint == "" {
		c.Endpoint = joinEndpoint(host, vpn.Spec.Port)
	}
	return c, nil
}

// peerName makes a peer's name safe for a file name, for downloads of its
// configuration.
func peerFileName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "peer"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return out + ".conf"
}

// vpnFirewallName names a VPN's opening.
func vpnFirewallName(port int) string { return "wireguard-" + strconv.Itoa(port) }
