package publishing

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// certsDir is where certificates for services are installed, as the
// agent's InstallCertificate puts them.
const certsDir = "/etc/racksail/certs/"

// The firewall openings the edge needs for what it keeps for modules,
// whichever modules are on, so web hosting's ports aren't the only ones
// that let people and certificate authorities reach it: a publication is
// reached over HTTP, which redirects to HTTPS and answers certificate
// challenges, HTTPS and HTTP/3, or at the one port it has in place of a
// name, and a certificate for a service has its names validated over HTTP
// or HTTPS. Each publication and certificate owns its openings
// (network.firewall), so a port closes once nothing that opened it is kept,
// unless a module's manifest keeps it open.
var (
	publicationPorts = []capabilities.FirewallOpening{
		{Name: "http", Protocol: "tcp", Port: 80, Description: "HTTP to the edge, which redirects to HTTPS and answers certificate challenges"},
		{Name: "https", Protocol: "tcp", Port: 443, Description: "HTTPS to the edge"},
		{Name: "http3", Protocol: "udp", Port: 443, Description: "HTTP/3 to the edge"},
	}
	certificatePorts = publicationPorts[:2]
)

// openingsOf are the firewall openings a publication needs.
func openingsOf(p PublicationSpec) []capabilities.FirewallOpening {
	if p.Port == 0 {
		return publicationPorts
	}
	return []capabilities.FirewallOpening{{Name: "https", Protocol: "tcp", Port: uint16(p.Port), Description: "HTTPS to the edge, for what it serves at a port in place of a name"}}
}

// openings returns the changes that make the firewall openings of a
// publication or a certificate those of ports, or close them when ports is
// empty. Without the firewall capability, as in tests without the network
// module, there is nothing to open.
func (s *Service) openings(ctx context.Context, rd store.Reader, kept capabilities.Owner, ports []capabilities.FirewallOpening) ([]changeset.Change, error) {
	fw, err := capabilities.Firewall.Get(s.opts.Capabilities)
	if err != nil {
		return nil, nil
	}
	if len(ports) == 0 {
		return fw.Close(ctx, rd, kept.ID)
	}
	return fw.Open(ctx, rd, capabilities.OpeningsRequest{Owner: kept, Openings: slices.Clone(ports)})
}

// KeptPorts implements modules.PortKeeper: the edge's ports stay open
// while it keeps a publication, or a certificate for a service, whose own
// openings keep them so, and turning web hosting off doesn't close them.
func (s *Service) KeptPorts(ctx context.Context, rd store.Reader) (map[string]string, error) {
	out := map[string]string{}
	keep := func(kind string, by string, portsOf func(*store.Resource) ([]capabilities.FirewallOpening, error)) error {
		q := store.Query{Kind: kind, Limit: store.MaxLimit}
		for {
			page, err := rd.List(ctx, q)
			if err != nil {
				return err
			}
			for _, r := range page.Items {
				if r.Deleted() {
					continue
				}
				ports, err := portsOf(r)
				if err != nil {
					return err
				}
				for _, p := range ports {
					if name := fmt.Sprintf("%s/%d", p.Protocol, p.Port); out[name] == "" {
						out[name] = by
					}
				}
			}
			if page.Next == "" {
				return nil
			}
			q.Cursor = page.Next
		}
	}
	if err := keep(PublicationKind.Name(), capabilities.Edge.Info().Title, func(r *store.Resource) ([]capabilities.FirewallOpening, error) {
		pub, err := PublicationKind.Decode(r)
		if err != nil {
			return nil, err
		}
		return openingsOf(pub.Spec), nil
	}); err != nil {
		return nil, err
	}
	if err := keep(CertificateKind.Name(), capabilities.Certificates.Info().Title, func(*store.Resource) ([]capabilities.FirewallOpening, error) {
		return certificatePorts, nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// ErrNoHostname says a publication needs a host of its own: there is no
// hostname to put temporary names under, and what it belongs to runs on
// another server of the cluster, where it can't have a port instead.
var ErrNoHostname = i18n.Define("edge.no_hostname", http.StatusConflict,
	"The server has no hostname to put a temporary name under, so {what} needs a host name of its own.")

// owned returns what the service keeps for an owner, by name.
func owned[S, T any](ctx context.Context, rd store.Reader, kind *store.KindOf[S, T], owner store.ID, name func(S) string) (map[string]*store.Object[S, T], error) {
	list, err := capabilities.OwnedBy(ctx, rd, kind.Name(), owner)
	if err != nil {
		return nil, err
	}
	out := map[string]*store.Object[S, T]{}
	for _, r := range list {
		obj, err := kind.Decode(r)
		if err != nil {
			return nil, err
		}
		out[name(obj.Spec)] = obj
	}
	return out, nil
}

// reserved reports whether host is one of the server's own names: its
// hostname, or a name under it, which are temporary names' to have.
func (s *Service) reserved(host string) bool {
	h := s.opts.Hostname
	return h != "" && (host == h || strings.HasSuffix(host, "."+h))
}

// temporaryHost is the name a publication without a host of its own gets:
// its name and the end of its owner's ID, under the server's hostname.
func (s *Service) temporaryHost(name string, owner store.ID) string {
	id := string(owner)
	return name + "-" + strings.ToLower(id[len(id)-8:]) + "." + s.under
}

// temporary reports whether host is the temporary name of an owner's
// publication: the one it has, or the one it gets under the server's
// hostname.
func (s *Service) temporary(name string, owner store.ID, old *publication, host string) bool {
	if old != nil && old.Spec.Temporary && old.Spec.Host == host {
		return true
	}
	return s.under != "" && host == s.temporaryHost(name, owner)
}

// claimant is what asks for host names: a publication at its path, or a
// certificate for a service, which shares its names with everything else
// of its scope. mine tells the owner's own resources apart, which never
// stand in its way.
type claimant struct {
	owner       capabilities.Owner
	what        string
	path        string
	certificate bool
	mine        func(*store.Resource) bool
	// has are the hosts the owner has already, which it keeps should the
	// server come to go by one of them.
	has []string
	// routes are the edge's, read once for every host claimed.
	routes []edge.Route
	read   bool
}

// edgeRoutes returns the routes the edge serves, read the first time.
func (s *Service) edgeRoutes(ctx context.Context, c *claimant) ([]edge.Route, error) {
	if !c.read && s.opts.Router != nil {
		routes, err := s.opts.Router.Routes(ctx)
		if err != nil {
			return nil, err
		}
		c.routes, c.read = routes, true
	}
	return c.routes, nil
}

// claim checks that a host is one an owner may use: not the server's own,
// nor one people reach the panel at on its own port, unless what claims it
// is the server's, and never the panel's own hostname for a publication,
// whose routes would come before the panel's for their paths; not
// published or certified for another scope, nor at the same path by
// another owner of the scope, not served by the edge for another scope,
// such as a website's, nor at the same path for another owner of the
// scope, and not in a DNS zone this server serves for someone else.
func (s *Service) claim(ctx context.Context, rd store.Reader, c *claimant, host string) error {
	server := c.owner.Scope.Level == store.ScopeServer
	if s.reserved(host) && (!server || host == s.opts.Hostname && !c.certificate) ||
		!server && s.opts.Names != nil && slices.Contains(s.opts.Names(), host) && !slices.Contains(c.has, host) {
		return capabilities.ErrHostReserved.New("host", host, "what", c.what)
	}
	taken := capabilities.ErrHostTaken.New("host", host, "what", c.what)
	for _, kind := range []string{PublicationKind.Name(), CertificateKind.Name()} {
		q := store.Query{Kind: kind, Index: map[string]string{"host": host}, Limit: store.MaxLimit}
		for {
			page, err := rd.List(ctx, q)
			if err != nil {
				return err
			}
			for _, r := range page.Items {
				if c.mine(r) {
					continue
				}
				if r.Scope != c.owner.Scope {
					return taken
				}
				if kind == PublicationKind.Name() && !c.certificate {
					obj, err := PublicationKind.Decode(r)
					if err != nil {
						return err
					}
					if obj.Spec.Path == c.path {
						return taken
					}
				}
			}
			if page.Next == "" {
				break
			}
			q.Cursor = page.Next
		}
	}
	if err := s.claimRoutes(ctx, rd, c, host); err != nil {
		return err
	}
	if dns, err := capabilities.DNS.Get(s.opts.Capabilities); err == nil && !server {
		zone, ok, err := dns.Zone(ctx, rd, host)
		if err != nil {
			return err
		}
		if ok && zone.Scope != c.owner.Scope {
			return taken
		}
	}
	return nil
}

// claimRoutes refuses a host the edge serves for what another module
// keeps, such as a website, when that is another scope's, or another
// owner's of the scope at the same path, so nobody takes over the traffic
// of a name someone else's resources answer on. Publications and
// certificates were looked at in the store already, and routes whose
// owners aren't resources, such as the panel's, are the server's own.
func (s *Service) claimRoutes(ctx context.Context, rd store.Reader, c *claimant, host string) error {
	routes, err := s.edgeRoutes(ctx, c)
	if err != nil {
		return err
	}
	for _, r := range routes {
		if r.Owner == c.owner.ID || !slices.ContainsFunc(r.Hosts, func(h string) bool { return covers(h, host) }) {
			continue
		}
		res, err := rd.Get(ctx, r.Owner)
		if store.ErrNotFound.Is(err) {
			continue
		}
		if err != nil {
			return err
		}
		if res.Deleted() || c.mine(res) || res.Kind == PublicationKind.Name() || res.Kind == CertificateKind.Name() {
			continue
		}
		if res.Scope != c.owner.Scope || !c.certificate && strings.TrimSuffix(r.Path, "/") == c.path {
			return capabilities.ErrHostTaken.New("host", host, "what", c.what)
		}
	}
	return nil
}

// covers reports whether a route's host serves name: the name itself, or
// a wildcard one label above it. A catch-all route serves only names no
// other route has, so it covers none.
func covers(routeHost, name string) bool {
	if routeHost == name {
		return true
	}
	suffix, ok := strings.CutPrefix(routeHost, "*")
	label, under := strings.CutSuffix(name, suffix)
	return ok && strings.HasPrefix(suffix, ".") && under && label != "" && !strings.Contains(label, ".")
}

// specChange returns the change that makes an owner's resource of a kind
// what spec says: a create when there is none, an update when it differs,
// and nothing otherwise.
func specChange(kind string, owner capabilities.Owner, id store.ID, have *store.Resource, spec any) ([]changeset.Change, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	if have == nil {
		return []changeset.Change{{Op: changeset.OpCreate, Kind: kind, ID: id, Scope: owner.Scope, Labels: owner.Labels(nil), Spec: raw}}, nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, have.Spec); err == nil && bytes.Equal(compact.Bytes(), raw) {
		return nil, nil
	}
	return []changeset.Change{{Op: changeset.OpUpdate, Kind: kind, ID: id, Spec: raw}}, nil
}

// resource returns an object's stored form, for specChange.
func resource[S, T any](obj *store.Object[S, T]) (*store.Resource, error) {
	if obj == nil {
		return nil, nil
	}
	raw, err := json.Marshal(obj.Spec)
	if err != nil {
		return nil, err
	}
	return &store.Resource{Meta: obj.Meta, Spec: raw}, nil
}

// Publish implements capabilities.EdgePublishing. Each publication is a
// core.publication of the owner's scope, which the reconciler turns into a
// route of the edge; its host gets records where this server serves the
// zone, through dns.records, and the rest come back as Manual. One without
// a host gets a temporary name under the server's hostname, or a port of
// the server while that has no full one, and keeps what it got.
func (s *Service) Publish(ctx context.Context, rd store.Reader, req capabilities.PublishRequest) (capabilities.PublishPlan, error) {
	if err := req.Owner.Validate(); err != nil {
		return capabilities.PublishPlan{}, err
	}
	have, err := owned(ctx, rd, PublicationKind, req.Owner.ID, func(p PublicationSpec) string { return p.Name })
	if err != nil {
		return capabilities.PublishPlan{}, err
	}
	away, err := elsewhere(ctx, rd, req.Owner.ID)
	if err != nil {
		return capabilities.PublishPlan{}, err
	}
	ports := s.newPortPicker(rd, req.Owner)
	keeps := map[string]int{}
	for _, p := range req.Publications {
		old := have[p.Name]
		if away || p.Host != "" || old == nil || old.Spec.Port == 0 {
			continue
		}
		ok, err := ports.keep(ctx, old.Spec.Port, strings.TrimSuffix(p.Path, "/"))
		if err != nil {
			return capabilities.PublishPlan{}, err
		}
		if ok {
			keeps[p.Name] = old.Spec.Port
		}
	}
	plan := capabilities.PublishPlan{URLs: map[string]string{}}
	asked := map[string]bool{}
	var kept []*publication
	ours := func(r *store.Resource) bool { return r.Labels[capabilities.OwnerLabel] == string(req.Owner.ID) }
	claims := &claimant{owner: req.Owner, mine: ours}
	for _, p := range have {
		claims.has = append(claims.has, p.Spec.Host)
	}
	var fields []i18n.FieldError
	for i, p := range req.Publications {
		prefix := fmt.Sprintf("publications[%d].", i)
		if asked[p.Name] {
			fields = append(fields, i18n.Field(prefix+"name", i18n.ErrBadValue, "reason", "give each publication a name of its own"))
			continue
		}
		spec := PublicationSpec{
			Owner: req.Owner.ID, Name: p.Name, Host: strings.ToLower(strings.TrimSuffix(p.Host, ".")), Path: strings.TrimSuffix(p.Path, "/"),
			Upstream: p.Upstream, StripPath: p.StripPath, Access: p.Access, Permission: p.Permission, HealthPath: p.HealthPath,
			SignIns: p.SignIns,
		}
		if spec.Permission == "" {
			spec.Permission = string(auth.KindPermission(req.Owner.Kind, "read"))
		}
		old := have[p.Name]
		switch {
		case spec.Host != "" && s.temporary(p.Name, req.Owner.ID, old, spec.Host):
			// The temporary name Publish or Publications answered with, sent
			// back as it was, is kept.
			spec.Temporary = true
		case spec.Host != "":
			claims.what, claims.path = p.Name, spec.Path
			if err := s.claim(ctx, rd, claims, spec.Host); err != nil {
				return capabilities.PublishPlan{}, err
			}
		case old != nil && old.Spec.Temporary:
			spec.Host, spec.Temporary = old.Spec.Host, true
		case keeps[p.Name] != 0:
			spec.Port = keeps[p.Name]
		default:
			if port, ok := ports.share(spec.Path); ok {
				spec.Port = port
				break
			}
			if s.under != "" {
				spec.Host, spec.Temporary = s.temporaryHost(p.Name, req.Owner.ID), true
				break
			}
			if away {
				return capabilities.PublishPlan{}, ErrNoHostname.New("what", p.Name)
			}
			if spec.Port, err = ports.find(ctx, p.Name, spec.Path); err != nil {
				return capabilities.PublishPlan{}, err
			}
		}
		if bad := checkPublication(prefix, spec, s.opts.RunDir); len(bad) > 0 {
			fields = append(fields, bad...)
			continue
		}
		if slices.ContainsFunc(kept, func(k *publication) bool {
			return k.Spec.Host == spec.Host && k.Spec.Port == spec.Port && k.Spec.Path == spec.Path
		}) {
			fields = append(fields, i18n.Field(prefix+"host", i18n.ErrBadValue, "reason", "publish each host and path once"))
			continue
		}
		id := store.NewID(PublicationKind.Info().Prefix)
		if old != nil {
			id = old.ID
		}
		r, err := resource(old)
		if err != nil {
			return capabilities.PublishPlan{}, err
		}
		changes, err := specChange(PublicationKind.Name(), req.Owner, id, r, spec)
		if err != nil {
			return capabilities.PublishPlan{}, err
		}
		plan.Changes = append(plan.Changes, changes...)
		p.Host, p.Port = spec.Host, spec.Port
		plan.Publications = append(plan.Publications, p)
		if url := publicationURL(spec); url != "" {
			plan.URLs[p.Name] = url
		}
		asked[p.Name] = true
		kept = append(kept, &publication{Meta: store.Meta{ID: id, Kind: PublicationKind.Name(), Scope: req.Owner.Scope}, Spec: spec})
	}
	if len(fields) > 0 {
		return capabilities.PublishPlan{}, i18n.Invalid(fields...)
	}
	var gone []store.ID
	for _, name := range sortedKeys(have) {
		if !asked[name] {
			plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpDelete, Kind: PublicationKind.Name(), ID: have[name].ID})
			gone = append(gone, have[name].ID)
		}
	}
	if err := s.publicationOpenings(ctx, rd, req.Owner, kept, gone, &plan); err != nil {
		return capabilities.PublishPlan{}, err
	}
	if err := s.publicationRecords(ctx, rd, req.Owner, kept, gone, &plan); err != nil {
		return capabilities.PublishPlan{}, err
	}
	return plan, nil
}

// publicationOpenings adds the changes that keep open the ports each
// publication kept is reached at, and close those of the ones that go.
func (s *Service) publicationOpenings(ctx context.Context, rd store.Reader, owner capabilities.Owner, kept []*publication, gone []store.ID, plan *capabilities.PublishPlan) error {
	for _, p := range kept {
		changes, err := s.openings(ctx, rd, capabilities.Owner{ID: p.ID, Kind: PublicationKind.Name(), Scope: owner.Scope}, openingsOf(p.Spec))
		if err != nil {
			return err
		}
		plan.Changes = append(plan.Changes, changes...)
	}
	for _, id := range gone {
		changes, err := s.openings(ctx, rd, capabilities.Owner{ID: id, Kind: PublicationKind.Name(), Scope: owner.Scope}, nil)
		if err != nil {
			return err
		}
		plan.Changes = append(plan.Changes, changes...)
	}
	return nil
}

// publicationRecords adds the changes that keep each publication's host
// pointing at where its owner is reached, in zones this server serves, and
// the records to make elsewhere for the rest. Without DNS records, or
// without addresses on the server or the cluster, there is nothing to keep.
func (s *Service) publicationRecords(ctx context.Context, rd store.Reader, owner capabilities.Owner, kept []*publication, gone []store.ID, plan *capabilities.PublishPlan) error {
	dns, err := capabilities.DNS.Get(s.opts.Capabilities)
	if err != nil {
		return nil
	}
	nameless := slices.Clone(gone)
	for _, p := range kept {
		if p.Spec.Port != 0 {
			// It may have had a name before.
			nameless = append(nameless, p.ID)
		}
	}
	for _, id := range nameless {
		changes, err := dns.Release(ctx, rd, id)
		if err != nil {
			return err
		}
		plan.Changes = append(plan.Changes, changes...)
	}
	reached, ok, err := s.reachedAt(ctx, rd, owner)
	if err != nil || !ok {
		return err
	}
	for _, p := range kept {
		if p.Spec.Temporary || p.Spec.Port != 0 {
			// Temporary names are the server's, under its hostname, which
			// its own records cover, and a port has no name.
			continue
		}
		var records []capabilities.DNSRecord
		seen := map[string]bool{}
		for _, a := range reached {
			ip := a.Unmap()
			if !ip.IsValid() || seen[ip.String()] {
				continue
			}
			seen[ip.String()] = true
			typ := capabilities.DNSA
			if ip.Is6() {
				typ = capabilities.DNSAAAA
			}
			records = append(records, capabilities.DNSRecord{Name: p.Spec.Host, Type: typ, Value: ip.String()})
		}
		recordsPlan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{
			Owner: capabilities.Owner{ID: p.ID, Kind: PublicationKind.Name(), Scope: owner.Scope}, Records: records,
		})
		if err != nil {
			return err
		}
		plan.Changes = append(plan.Changes, recordsPlan.Changes...)
		plan.Manual = append(plan.Manual, recordsPlan.Manual...)
	}
	return nil
}

// reachedAt are the addresses an owner's publications are reached at:
// while the owner's account runs on another server of the cluster, whose
// edge serves them, that server's, and otherwise those the network gives
// the owner here. ok is false when neither knows any.
func (s *Service) reachedAt(ctx context.Context, rd store.Reader, owner capabilities.Owner) ([]netip.Addr, bool, error) {
	if owner.Scope.Level == store.ScopeAccount {
		list, ok, err := capabilities.AccountAddressesOf(ctx, s.opts.Capabilities, rd, owner.Scope.ID)
		if err != nil || ok {
			return list, ok, err
		}
	}
	addresses, err := capabilities.Addresses.Get(s.opts.Capabilities)
	if err != nil {
		return nil, false, nil
	}
	list, err := addresses.For(ctx, rd, owner)
	if err != nil {
		return nil, false, err
	}
	out := make([]netip.Addr, 0, len(list))
	for _, a := range list {
		out = append(out, a.Reached())
	}
	return out, true, nil
}

// publicationURL is where people reach a publication. For one at a port
// that depends on where they reach the server, so it is empty: the panel
// knows the name or address each person uses for it.
func publicationURL(p PublicationSpec) string {
	if p.Port != 0 {
		return ""
	}
	path := p.Path
	if path == "" {
		path = "/"
	}
	return "https://" + p.Host + path
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Unpublish implements capabilities.EdgePublishing.
func (s *Service) Unpublish(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	list, err := capabilities.OwnedBy(ctx, rd, PublicationKind.Name(), owner)
	if err != nil {
		return nil, err
	}
	out, err := capabilities.ReleaseOwned(ctx, rd, owner, PublicationKind.Name())
	if err != nil {
		return nil, err
	}
	for _, r := range list {
		changes, err := s.openings(ctx, rd, capabilities.Owner{ID: r.ID, Kind: r.Kind, Scope: r.Scope}, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, changes...)
	}
	if dns, err := capabilities.DNS.Get(s.opts.Capabilities); err == nil {
		for _, r := range list {
			changes, err := dns.Release(ctx, rd, r.ID)
			if err != nil {
				return nil, err
			}
			out = append(out, changes...)
		}
	}
	return out, nil
}

// Publications implements capabilities.EdgePublishing.
func (s *Service) Publications(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.EdgePublication, error) {
	have, err := owned(ctx, rd, PublicationKind, owner, func(p PublicationSpec) string { return p.Name })
	if err != nil {
		return nil, err
	}
	out := make([]capabilities.EdgePublication, 0, len(have))
	for _, name := range sortedKeys(have) {
		p := have[name].Spec
		out = append(out, capabilities.EdgePublication{
			Name: p.Name, Host: p.Host, Port: p.Port, Path: p.Path, Upstream: p.Upstream, StripPath: p.StripPath,
			Access: p.Access, Permission: p.Permission, HealthPath: p.HealthPath, SignIns: p.SignIns,
		})
	}
	return out, nil
}

// Request implements capabilities.ServiceCertificates. Each certificate is
// a core.service_certificate of the owner's scope, which the reconciler
// has the edge keep for all its hosts at once and installs where the
// service reads it.
func (s *Service) Request(ctx context.Context, rd store.Reader, req capabilities.CertificateRequest) (capabilities.CertificatePlan, error) {
	if err := req.Owner.Validate(); err != nil {
		return capabilities.CertificatePlan{}, err
	}
	spec := ServiceCertificateSpec{Owner: req.Owner.ID, Name: req.Name, Group: req.Group, Reload: slices.Clone(req.Reload)}
	for _, h := range req.Hosts {
		h = strings.ToLower(strings.TrimSuffix(h, "."))
		if !slices.Contains(spec.Hosts, h) {
			spec.Hosts = append(spec.Hosts, h)
		}
	}
	if fields := checkCertificate("", spec); len(fields) > 0 {
		return capabilities.CertificatePlan{}, i18n.Invalid(fields...)
	}
	// The name names the files, so it is one owner's on the whole server.
	page, err := rd.List(ctx, store.Query{Kind: CertificateKind.Name(), Index: map[string]string{"certificate": spec.Name}, Limit: 2})
	if err != nil {
		return capabilities.CertificatePlan{}, err
	}
	for _, r := range page.Items {
		if r.Labels[capabilities.OwnerLabel] != string(req.Owner.ID) {
			return capabilities.CertificatePlan{}, capabilities.ErrCertificateNameTaken.New("name", spec.Name)
		}
	}
	ours := func(r *store.Resource) bool { return r.Labels[capabilities.OwnerLabel] == string(req.Owner.ID) }
	have, err := owned(ctx, rd, CertificateKind, req.Owner.ID, func(c ServiceCertificateSpec) string { return c.Name })
	if err != nil {
		return capabilities.CertificatePlan{}, err
	}
	claims := &claimant{owner: req.Owner, what: "certificate " + spec.Name, certificate: true, mine: ours}
	for _, c := range have {
		claims.has = append(claims.has, c.Spec.Hosts...)
	}
	for _, h := range spec.Hosts {
		// The server's own services answer on its hostname, as mail does.
		if err := s.claim(ctx, rd, claims, h); err != nil {
			return capabilities.CertificatePlan{}, err
		}
	}
	old := have[spec.Name]
	id := store.NewID(CertificateKind.Info().Prefix)
	if old != nil {
		id = old.ID
	}
	r, err := resource(old)
	if err != nil {
		return capabilities.CertificatePlan{}, err
	}
	changes, err := specChange(CertificateKind.Name(), req.Owner, id, r, spec)
	if err != nil {
		return capabilities.CertificatePlan{}, err
	}
	opened, err := s.openings(ctx, rd, capabilities.Owner{ID: id, Kind: CertificateKind.Name(), Scope: req.Owner.Scope}, certificatePorts)
	if err != nil {
		return capabilities.CertificatePlan{}, err
	}
	changes = append(changes, opened...)
	cert := serviceCertificate(spec, ServiceCertificateStatus{})
	if old != nil && slices.Equal(old.Spec.Hosts, spec.Hosts) {
		cert = serviceCertificate(spec, old.Status)
	}
	return capabilities.CertificatePlan{Changes: changes, Certificate: cert}, nil
}

// serviceCertificate describes a certificate as the contract does.
func serviceCertificate(spec ServiceCertificateSpec, st ServiceCertificateStatus) capabilities.ServiceCertificate {
	dir := certsDir + spec.Name + "/"
	return capabilities.ServiceCertificate{
		Name: spec.Name, Hosts: slices.Clone(spec.Hosts), Chain: dir + "fullchain.pem", Key: dir + "privkey.pem",
		NotAfter: st.NotAfter, Issuer: st.Issuer, Error: st.Error,
	}
}

// Release implements capabilities.ServiceCertificates.
func (s *Service) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	list, err := capabilities.OwnedBy(ctx, rd, CertificateKind.Name(), owner)
	if err != nil {
		return nil, err
	}
	out, err := capabilities.ReleaseOwned(ctx, rd, owner, CertificateKind.Name())
	if err != nil {
		return nil, err
	}
	for _, r := range list {
		changes, err := s.openings(ctx, rd, capabilities.Owner{ID: r.ID, Kind: r.Kind, Scope: r.Scope}, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, changes...)
	}
	return out, nil
}

// Certificates implements capabilities.ServiceCertificates.
func (s *Service) Certificates(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.ServiceCertificate, error) {
	have, err := owned(ctx, rd, CertificateKind, owner, func(c ServiceCertificateSpec) string { return c.Name })
	if err != nil {
		return nil, err
	}
	out := make([]capabilities.ServiceCertificate, 0, len(have))
	for _, name := range sortedKeys(have) {
		out = append(out, serviceCertificate(have[name].Spec, have[name].Status))
	}
	return out, nil
}
