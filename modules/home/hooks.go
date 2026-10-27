package home

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// owner is how the module's hooks are named.
const owner = "module:home"

// The module's own hook points, beyond those of its kinds' operations.
const (
	// PointUPSEvent runs observe hooks for every event NUT reports, such as
	// an automation that sends a message when the power goes out.
	PointUPSEvent hooks.Point = "home.ups.event"
	// PointAddressChanged runs observe hooks when the address the internet
	// sees this server at changes.
	PointAddressChanged hooks.Point = "home.dynamic_dns.address_changed"
	// PointSignIn runs validate hooks before someone signs in to an app
	// through OpenID Connect, which may refuse it with a reason.
	PointSignIn hooks.Point = "home.oidc.sign_in"
)

// Hooks implements modules.HookProvider: the module's openings in the
// firewall, its publications through the edge and the records of dynamic
// DNS names, each contributed to the change set that needs them; and the
// configuration it renders can be patched.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	if svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil {
		declareConfigPoints(svc.Hooks.Registry)
	}
	plan := func(kind, op string, fn func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StagePlan), Kind: hooks.Modify, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, OnModify: fn,
		}
	}
	var regs []hooks.Registration
	for _, op := range []string{"create", "update", "delete"} {
		regs = append(regs,
			plan(VPN.Name(), op, m.vpnOpenings),
			plan(UPS.Name(), op, m.upsOpenings),
			plan(Mesh.Name(), op, m.meshEdge),
			plan(SSOApp.Name(), op, m.appEdge),
			plan(DynamicDNS.Name(), op, m.nameRecords),
		)
	}
	regs = append(regs,
		plan(VPN.Name(), "delete", m.deletePeers),
		plan(Mesh.Name(), "delete", m.deleteMeshUsers),
		hooks.Registration{
			Point: hooks.KindPoint(MeshUser.Name(), "create", changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			OnValidate: m.meshExists,
		},
		hooks.Registration{
			Point: hooks.KindPoint(DynamicDNS.Name(), "create", changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			OnValidate: m.providerExists,
		},
		hooks.Registration{
			Point: hooks.KindPoint(DynamicDNS.Name(), "update", changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			OnValidate: m.providerExists,
		},
		hooks.Registration{
			Point: hooks.KindPoint(DynamicDNS.Name(), "create", changeset.StageApplied), Kind: hooks.Observe, Owner: owner,
			OnObserve: m.checkSoon,
		},
		hooks.Registration{
			Point: hooks.KindPoint(DynamicDNS.Name(), "update", changeset.StageApplied), Kind: hooks.Observe, Owner: owner,
			OnObserve: m.checkSoon,
		},
	)
	return regs
}

// specOf decodes a change's spec as it will be, or as it was for a delete.
func specOf[S any](ch changeset.ResourceChange) (S, bool, error) {
	var s S
	raw := ch.After
	deleted := ch.Op == changeset.OpDelete
	if deleted {
		raw = ch.Before
	}
	if len(raw) == 0 {
		return s, deleted, nil
	}
	return s, deleted, json.Unmarshal(raw, &s)
}

// keepOpenings makes an owner's firewall openings and routes the ones
// given; the firewall answers with no changes when they are already. The
// network module is always on, so the firewall is there; a panel without
// it, as in tests, opens nothing.
func (m *Module) keepOpenings(ctx context.Context, c *hooks.Context, ch changeset.ResourceChange, want []capabilities.FirewallOpening, routes []capabilities.FirewallRoute) error {
	svc := m.services()
	rd, ok := store.ReaderFrom(ctx)
	if svc == nil || !ok {
		return nil
	}
	fw, err := capabilities.Firewall.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	var changes []changeset.Change
	if len(want) == 0 && len(routes) == 0 {
		changes, err = fw.Close(ctx, rd, ch.ID)
	} else {
		changes, err = fw.Open(ctx, rd, capabilities.OpeningsRequest{
			Owner: capabilities.Owner{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}, Openings: want, Routes: routes,
		})
	}
	if err != nil {
		return err
	}
	return capabilities.Contribute(c.ChangeSet, changes)
}

// fromNetworks reads networks that were checked when the spec was.
func fromNetworks(list []string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range list {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
		}
	}
	return out
}

// vpnOpenings opens a VPN's port to where peers may connect from, and has
// the firewall route its peers through the server when they reach the
// network beyond it.
func (m *Module) vpnOpenings(ctx context.Context, c *hooks.Context) error {
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		spec, deleted, err := specOf[VPNSpec](ch)
		if err != nil {
			return err
		}
		var want []capabilities.FirewallOpening
		var routes []capabilities.FirewallRoute
		if !deleted {
			want = []capabilities.FirewallOpening{{
				Name: vpnFirewallName(spec.Port), Protocol: "udp", Port: uint16(spec.Port), From: fromNetworks(spec.From),
				Description: "WireGuard VPN " + spec.Interface,
			}}
			routes = vpnRoutes(spec)
		}
		if err := m.keepOpenings(ctx, c, ch, want, routes); err != nil {
			return err
		}
	}
	return nil
}

// vpnRoutes are what a VPN's peers send past the server, which the
// firewall forwards and hides behind the server's address: everything that
// comes from their tunnel networks, unless they reach the server alone.
func vpnRoutes(spec VPNSpec) []capabilities.FirewallRoute {
	if spec.Reach == "server" {
		return nil
	}
	n4, n6, err := vpnNetworks(spec)
	if err != nil {
		return nil
	}
	networks := []netip.Prefix{n4}
	if n6.IsValid() {
		networks = append(networks, n6)
	}
	return []capabilities.FirewallRoute{{Interface: spec.Interface, Networks: networks, Description: "WireGuard VPN " + spec.Interface}}
}

// privateNetworks are who watches a shared UPS when nobody said.
var privateNetworks = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("fc00::/7"),
}

// upsOpenings opens NUT's port to the machines a shared UPS is for.
func (m *Module) upsOpenings(ctx context.Context, c *hooks.Context) error {
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		spec, deleted, err := specOf[UPSSpec](ch)
		if err != nil {
			return err
		}
		var want []capabilities.FirewallOpening
		if !deleted && spec.Share.Enabled {
			from := fromNetworks(spec.Share.From)
			if len(from) == 0 {
				from = slices.Clone(privateNetworks)
			}
			want = []capabilities.FirewallOpening{{
				Name: "nut", Protocol: "tcp", Port: defaultNUTPort, From: from,
				Description: "Other machines watching the UPS " + spec.Name,
			}}
		}
		if err := m.keepOpenings(ctx, c, ch, want, nil); err != nil {
			return err
		}
	}
	return nil
}

// Names of the module's publications.
const (
	meshPublication = "headscale"
	appPublication  = "app"
)

// publish makes an owner's publications the ones given and contributes
// what that takes, keeping the DNS records to make elsewhere in the
// status the reconciler writes.
func (m *Module) publish(ctx context.Context, c *hooks.Context, ch changeset.ResourceChange, deleted bool, pubs []capabilities.EdgePublication, what string) error {
	svc := m.services()
	rd, ok := store.ReaderFrom(ctx)
	if svc == nil || !ok {
		return nil
	}
	edge, err := capabilities.Edge.Get(svc.Capabilities)
	if err != nil {
		if deleted {
			return nil
		}
		return ErrNoEdge.New("what", what)
	}
	var changes []changeset.Change
	if deleted {
		changes, err = edge.Unpublish(ctx, rd, ch.ID)
	} else {
		var plan capabilities.PublishPlan
		plan, err = edge.Publish(ctx, rd, capabilities.PublishRequest{Owner: capabilities.Owner{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}, Publications: pubs})
		changes = plan.Changes
	}
	if err != nil {
		return err
	}
	return capabilities.Contribute(c.ChangeSet, changes)
}

// meshEdge serves Headscale through the edge and opens the relay's port
// when it runs one.
func (m *Module) meshEdge(ctx context.Context, c *hooks.Context) error {
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		spec, deleted, err := specOf[MeshSpec](ch)
		if err != nil {
			return err
		}
		if err := m.publish(ctx, c, ch, deleted, []capabilities.EdgePublication{meshPublicationOf(spec)}, "The mesh network"); err != nil {
			return err
		}
		var want []capabilities.FirewallOpening
		if !deleted && spec.Relay == "embedded" {
			want = []capabilities.FirewallOpening{{Name: "stun", Protocol: "udp", Port: stunPort, Description: "The mesh network's relay"}}
		}
		if err := m.keepOpenings(ctx, c, ch, want, nil); err != nil {
			return err
		}
	}
	return nil
}

// meshPublicationOf is how the edge serves Headscale: at the mesh
// network's host, open to every device, since Tailscale signs in with keys
// of its own.
func meshPublicationOf(spec MeshSpec) capabilities.EdgePublication {
	return capabilities.EdgePublication{
		Name: meshPublication, Host: spec.Host, Access: capabilities.EdgePublic,
		Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: headscaleListen}, HealthPath: "/health",
	}
}

// manualRecords are the DNS records to make by hand for an owner's
// publications, those of hosts whose zone this server doesn't serve, for
// its status to show. Publishing again what was published changes
// nothing, so only its answer is kept.
func (m *Module) manualRecords(ctx context.Context, owner capabilities.Owner, pubs []capabilities.EdgePublication) ([]capabilities.DNSRecord, error) {
	svc := m.services()
	if svc == nil {
		return nil, nil
	}
	edge, err := capabilities.Edge.Get(svc.Capabilities)
	if err != nil {
		return nil, nil
	}
	plan, err := edge.Publish(ctx, svc.Store, capabilities.PublishRequest{Owner: owner, Publications: pubs})
	if err != nil {
		return nil, err
	}
	return plan.Manual, nil
}

// upstreamOf is where an app behind sign-in listens.
type upstreamOf struct {
	host string
	port int
	tls  bool
}

// parseUpstream reads where an app listens: host:port, or a URL of http or
// https with a port or the scheme's own.
func parseUpstream(s string) (upstreamOf, error) {
	s = strings.TrimSpace(s)
	var u upstreamOf
	hostport := s
	if strings.Contains(s, "://") {
		parsed, err := url.Parse(s)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
			return u, fmt.Errorf("use an address and port such as 192.168.1.20:8123, or http:// or https:// with one, and no path")
		}
		u.tls = parsed.Scheme == "https"
		hostport = parsed.Host
		if parsed.Port() == "" {
			if u.tls {
				hostport += ":443"
			} else {
				hostport += ":80"
			}
		}
	}
	host, port, err := splitHostPort(hostport)
	if err != nil || port == 0 {
		return u, fmt.Errorf("give the port the app listens on, such as 192.168.1.20:8123")
	}
	if !validHost(host) {
		return u, fmt.Errorf("%q isn't a host name or address", host)
	}
	if a, err := netip.ParseAddr(host); err == nil && (a.IsUnspecified() || a.IsMulticast()) {
		return u, fmt.Errorf("%s isn't an address an app listens on", host)
	}
	u.host, u.port = host, port
	return u, nil
}

func (u upstreamOf) edge() capabilities.EdgeUpstream {
	return capabilities.EdgeUpstream{Network: "tcp", Address: joinEndpoint(u.host, u.port), TLS: u.tls}
}

// appPublications are an app's publications: the whole app behind the
// panel's sign-in, and each path that skips it open to everyone.
func appPublications(spec SSOAppSpec, host string) ([]capabilities.EdgePublication, error) {
	up, err := parseUpstream(spec.Upstream)
	if err != nil {
		return nil, err
	}
	pubs := []capabilities.EdgePublication{{
		Name: appPublication, Host: host, Upstream: up.edge(), Access: capabilities.EdgePanel, Permission: string(PermUseApp),
	}}
	for i, p := range spec.PublicPaths {
		pubs = append(pubs, capabilities.EdgePublication{
			Name: "public-" + strconv.Itoa(i+1), Host: host, Path: p, Upstream: up.edge(), Access: capabilities.EdgePublic,
		})
	}
	return pubs, nil
}

// appEdge serves an app through the edge with the panel's sign-in in
// front, the forward authentication single sign-on for apps rests on.
func (m *Module) appEdge(ctx context.Context, c *hooks.Context) error {
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		spec, deleted, err := specOf[SSOAppSpec](ch)
		if err != nil {
			return err
		}
		var pubs []capabilities.EdgePublication
		if !deleted {
			// A temporary name the edge gave the app before stays its own.
			host := spec.Host
			if host == "" {
				if rd, ok := store.ReaderFrom(ctx); ok {
					if r, err := rd.Get(ctx, ch.ID); err == nil {
						var st SSOAppStatus
						_ = json.Unmarshal(r.Status, &st)
						host = st.Host
					}
				}
			}
			if pubs, err = appPublications(spec, host); err != nil {
				return i18n.Invalid(i18n.Field("spec.upstream", i18n.ErrBadValue, "reason", err.Error()))
			}
		}
		if err := m.publish(ctx, c, ch, deleted, pubs, "An app behind sign-in"); err != nil {
			return err
		}
	}
	return nil
}

// meshExists refuses a mesh user while there is no mesh network for it.
func (m *Module) meshExists(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	mesh, err := theMesh(ctx, rd)
	if err != nil {
		return err
	}
	if mesh == nil {
		return ErrNoMesh.New()
	}
	return nil
}

// providerExists refuses a dynamic DNS name at an outside provider nothing
// provides.
func (m *Module) providerExists(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil || c.Change == nil {
		return nil
	}
	var spec DynamicDNSSpec
	if err := json.Unmarshal(c.Change.After, &spec); err != nil {
		return err
	}
	if spec.Provider == providerRacksail || spec.Provider == "" {
		return nil
	}
	if _, ok := svc.Hooks.Registry.Provider(hooks.ProvideDNS, spec.Provider); !ok {
		return ErrUnknownProvider.New("provider", spec.Provider)
	}
	return nil
}

// nameRecords keeps a dynamic DNS name's records in a zone this server
// serves at the addresses last seen; a new name gets them at its first
// check. Without the DNS module the name waits, as its status says.
func (m *Module) nameRecords(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	rd, ok := store.ReaderFrom(ctx)
	if svc == nil || !ok {
		return nil
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		spec, deleted, err := specOf[DynamicDNSSpec](ch)
		if err != nil {
			return err
		}
		var before DynamicDNSSpec
		_ = json.Unmarshal(ch.Before, &before)
		if spec.Provider != providerRacksail && (ch.Op != changeset.OpUpdate || before.Provider != providerRacksail) {
			continue
		}
		dns, err := capabilities.DNS.Get(svc.Capabilities)
		if err != nil {
			continue
		}
		var changes []changeset.Change
		if deleted || spec.Provider != providerRacksail {
			changes, err = dns.Release(ctx, rd, ch.ID)
		} else {
			var st DynamicDNSStatus
			if r, err := rd.Get(ctx, ch.ID); err == nil {
				_ = json.Unmarshal(r.Status, &st)
			}
			var plan capabilities.DNSRecordsPlan
			plan, err = dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{
				Owner:   capabilities.Owner{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope},
				Records: nameRecordsOf(spec, st.IPv4, st.IPv6),
			})
			changes = plan.Changes
		}
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// nameRecordsOf are a name's records at its addresses, of the families it
// keeps.
func nameRecordsOf(spec DynamicDNSSpec, v4, v6 string) []capabilities.DNSRecord {
	var out []capabilities.DNSRecord
	if v4 != "" && spec.Addresses != "ipv6" {
		out = append(out, capabilities.DNSRecord{Name: spec.Name, Type: capabilities.DNSA, TTL: uint32(spec.TTL), Value: v4})
	}
	if v6 != "" && spec.Addresses != "ipv4" {
		out = append(out, capabilities.DNSRecord{Name: spec.Name, Type: capabilities.DNSAAAA, TTL: uint32(spec.TTL), Value: v6})
	}
	return out
}

// checkSoon has a name's address checked as soon as it is set up or
// changed, rather than at the next check.
func (m *Module) checkSoon(ctx context.Context, c *hooks.Context) {
	for _, i := range c.Changes {
		m.wakeNames(c.ChangeSet.Changes[i].ID)
	}
}

// deletePeers deletes a VPN's peers with it, in the same change set, so no
// peer is left without its VPN and undoing the delete brings them back.
func (m *Module) deletePeers(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	for _, i := range c.Changes {
		peers, err := listAll(ctx, rd, VPNPeer, map[string]string{"vpn": string(c.ChangeSet.Changes[i].ID)})
		if err != nil {
			return err
		}
		var changes []changeset.Change
		for _, p := range peers {
			changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: VPNPeer.Name(), ID: p.ID})
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// deleteMeshUsers deletes the mesh network's users with it, whose devices
// Headscale's data takes with it.
func (m *Module) deleteMeshUsers(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	users, err := listAll(ctx, rd, MeshUser, nil)
	if err != nil {
		return err
	}
	var changes []changeset.Change
	for _, u := range users {
		changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: MeshUser.Name(), ID: u.ID})
	}
	return capabilities.Contribute(c.ChangeSet, changes)
}
