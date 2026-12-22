package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// The module's hooks keep what other modules provide in line with mail's
// resources, in the same change set as the change that needs it: a mail
// domain's DNS records through dns.records, the mail hostname's
// certificate through edge.certificates, and the POP3 ports through
// network.firewall. With those modules off, the domain's screen lists the
// records to make by hand and the server keeps its own certificate.

// Hooks implements modules.HookProvider.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.bind(svc)
	if svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil {
		_ = declareConfigs(svc.Hooks.Registry)
	}
	owner := "module:mail"
	modify := func(kind, op string, f func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StagePlan), Kind: hooks.Modify, Owner: owner,
			Failure: hooks.Block, Deadline: 10 * time.Second, Label: "Mail",
			OnModify: f,
		}
	}
	validate := func(kind, op string) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Mail",
			OnValidate: m.reserved,
		}
	}
	regs := []hooks.Registration{
		{
			Point: hooks.KindPoint(kindDomain, "create", changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			Security: true, Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Mail", OnValidate: m.checkZone,
		},
		validate(kindDomain, "create"),
		validate(kindDomain, "update"),
		validate(kindMailbox, "create"),
		validate(kindMailbox, "update"),
		validate(kindAlias, "create"),
		validate(kindAlias, "update"),
		{
			// What a customer's first domain can't add itself, the mail
			// module adds once it is in place.
			Point: hooks.KindPoint(kindDomain, "create", changeset.StageApplied), Kind: hooks.Observe, Owner: owner,
			Label: "Mail", OnObserve: m.ensureServer,
		},
		modify(kindDomain, "create", m.domainCreated),
		modify(kindDomain, "update", m.domainRecords),
		modify(kindDomain, "rotate_dkim", m.domainRecords),
		modify(kindDomain, "retire_dkim", m.domainRecords),
		modify(kindDomain, "delete", m.domainDeleted),
		modify(kindServer, "create", m.serverChanged),
		modify(kindServer, "update", m.serverChanged),
		modify(kindServer, "delete", m.serverDeleted),
		{
			Point: hooks.KindPoint(kindImport, "create", changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Mail",
			OnValidate: m.importPath,
		},
		{
			Point: hooks.KindPoint(kindImport, "update", changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Mail",
			OnValidate: m.importPath,
		},
	}
	// The pages at domains' names follow a change of their host's theme,
	// where the panel keeps themes.
	if svc != nil && svc.Kinds != nil {
		if _, ok := svc.Kinds.Get(themes.Kind.Name()); ok {
			regs = append(regs, themes.ChangedHooks(owner, "Mail", m.resellerThemesChanged)...)
		}
	}
	return regs
}

// reader is the state the change set leaves, which hooks plan against.
func (m *Module) reader(ctx context.Context) store.Reader {
	if rd, ok := store.ReaderFrom(ctx); ok {
		return rd
	}
	if svc := m.services(); svc != nil {
		return svc.Store
	}
	return nil
}

// changedDomain decodes a domain as a change leaves it.
func changedDomain(c changeset.ResourceChange) (*store.Object[DomainSpec, DomainStatus], error) {
	obj := &store.Object[DomainSpec, DomainStatus]{Meta: store.Meta{ID: c.ID, Kind: c.Kind, Scope: c.Scope}}
	spec := c.After
	if len(spec) == 0 {
		spec = c.Before
	}
	if err := json.Unmarshal(spec, &obj.Spec); err != nil {
		return nil, err
	}
	return obj, nil
}

// domainCreated adds the mail server's settings with the first domain, and
// the domain's DNS records. The settings, and the hostname's certificate
// and records they ask for, are the server's, so they come in the same
// change set only when whoever adds the domain may make them; otherwise
// ensureServer adds them once the domain is in place.
func (m *Module) domainCreated(ctx context.Context, c *hooks.Context) error {
	rd := m.reader(ctx)
	srv, err := serverOf(ctx, rd)
	if err != nil {
		return err
	}
	added := slices.ContainsFunc(c.ChangeSet.Changes, func(rc changeset.ResourceChange) bool { return rc.Kind == kindServer })
	if srv == nil && !added && mayServer(ctx, c.Actor, "create") {
		obj, change, err := newServerChange(ctx)
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, []changeset.Change{change}); err != nil {
			return err
		}
		if err := m.serverContributions(ctx, rd, c.ChangeSet, obj); err != nil {
			return err
		}
	}
	return m.domainRecords(ctx, c)
}

// mayServer reports whether an actor may do op to the mail server's
// settings, as only the server's admins may.
func mayServer(ctx context.Context, actor *auth.Actor, op string) bool {
	az, ok := auth.AuthorizerFrom(ctx)
	if !ok || actor == nil {
		return actor != nil && actor.Type == auth.ActorSystem
	}
	return az.Authorize(ctx, actor, auth.KindPermission(kindServer, op), auth.Target{Scope: store.ServerScope()}) == nil
}

// newServerChange is the change that adds the mail server's settings as
// they start out.
func newServerChange(ctx context.Context) (*store.Object[ServerSpec, ServerStatus], changeset.Change, error) {
	obj := &store.Object[ServerSpec, ServerStatus]{}
	if err := defaultServer(ctx, obj); err != nil {
		return nil, changeset.Change{}, err
	}
	spec, err := json.Marshal(obj.Spec)
	if err != nil {
		return nil, changeset.Change{}, err
	}
	obj.Meta = store.Meta{ID: store.NewID(Server.Info().Prefix), Kind: kindServer, Scope: store.ServerScope()}
	return obj, changeset.Change{Op: changeset.OpCreate, Kind: kindServer, ID: obj.ID, Scope: store.ServerScope(), Spec: spec}, nil
}

// ensureServer adds the mail server's settings, as the mail module, once a
// domain is in place without them: a customer's first domain can't add
// what is the server's.
func (m *Module) ensureServer(ctx context.Context, _ *hooks.Context) {
	svc := m.services()
	if svc == nil || svc.Pipeline == nil {
		return
	}
	m.serverMu.Lock()
	defer m.serverMu.Unlock()
	if srv, err := serverOf(ctx, svc.Store); err != nil || srv != nil {
		return
	}
	if domains, err := exists(ctx, svc.Store, kindDomain); err != nil || !domains {
		return
	}
	_, change, err := newServerChange(ctx)
	if err != nil {
		return
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{
		Actor: auth.System("mail"), Title: "Set up the mail server for its first domain", Changes: []changeset.Change{change},
	})
	if err != nil && svc.Log != nil {
		svc.Log.Warn("setting up the mail server", "error", err)
	}
}

// reserved keeps the server's own mail hostname from accounts, unless the
// server's admins give it to one, the panel's own addresses from everyone,
// as whoever had them could send as the panel, and another account's
// address for outgoing mail from a domain.
func (m *Module) reserved(ctx context.Context, c *hooks.Context) error {
	if c.Change == nil {
		return nil
	}
	rd := m.reader(ctx)
	if rd == nil {
		return nil
	}
	var spec ServerSpec
	if srv, err := serverOf(ctx, rd); err != nil {
		return err
	} else if srv != nil {
		spec = srv.Spec
	}
	hostname := hostnameOf(effectiveServer(spec), m.cachedFacts(ctx))
	var doc struct {
		Name            string `json:"name"`
		Address         string `json:"address"`
		OutboundAddress string `json:"outboundAddress"`
	}
	if err := json.Unmarshal(c.Change.After, &doc); err != nil {
		return nil
	}
	switch c.Change.Kind {
	case kindDomain:
		// What a change keeps as it was is checked when it came: the
		// hostname a domain was given by an admin stays its own through
		// its owners' changes, and a domain that named an address before
		// it went to another account leaves from its own instead, refused
		// only when a change names it.
		var before struct {
			Name            string `json:"name"`
			OutboundAddress string `json:"outboundAddress"`
		}
		_ = json.Unmarshal(c.Change.Before, &before)
		if !strings.EqualFold(doc.Name, before.Name) && strings.EqualFold(doc.Name, hostname) && !mayServer(ctx, c.Actor, "update") {
			return invalid([]i18n.FieldError{field("spec.name", "the mail hostname is the server's own; use a domain of the account")})
		}
		if doc.OutboundAddress != before.OutboundAddress {
			return m.outboundTaken(ctx, rd, doc.OutboundAddress, c.Change.Scope)
		}
	default:
		addr := strings.ToLower(doc.Address)
		if slices.Contains(panelAddresses(spec, hostname), addr) {
			return invalid([]i18n.FieldError{field("spec.address", "the panel sends and receives its own mail at this address")})
		}
	}
	return nil
}

// checkZone refuses a domain in a DNS zone another account has here, as
// sites' domains are refused: that account's DNS decides where the
// domain's mail goes, and its mailboxes would take that account's mail, its
// sites' and the panel's too, which go to this server's mailboxes whatever
// the MX says. Without a zone, it refuses a domain whose name, or a name
// below it, another account's sites or mail domains use, as the DNS module
// refuses a zone over them: those sites send their mail there, such as a
// shop's orders to the domain above it. Who may make domains for that
// account too may make it, as when the domain changes hands. A domain's
// name can't change, so only a new one is checked.
func (m *Module) checkZone(ctx context.Context, c *hooks.Context) error {
	if c.Change == nil || c.Change.Kind != kindDomain {
		return nil
	}
	svc := m.services()
	rd := m.reader(ctx)
	if svc == nil || rd == nil {
		return nil
	}
	var doc struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(c.Change.After, &doc); err != nil || doc.Name == "" {
		return nil
	}
	name := strings.ToLower(doc.Name)
	if dns, err := capabilities.DNS.Get(svc.Capabilities); err == nil {
		zone, found, err := dns.Zone(ctx, rd, name)
		if err != nil {
			return err
		}
		if found && zone.Scope != c.Change.Scope && zone.Scope.Level == store.ScopeAccount {
			return i18n.Invalid(i18n.Field("spec.name", ErrZoneElsewhere, "domain", doc.Name))
		}
	}
	for _, p := range capabilities.DNSNames.Every(svc.Capabilities) {
		uses, err := p.Impl.NamesUnder(ctx, rd, name)
		if err != nil {
			return err
		}
		for _, u := range uses {
			// The server's own names are the reserved check's, and a domain
			// of the same name is taken already, which says so itself.
			if u.Scope.Level != store.ScopeAccount || u.Scope == c.Change.Scope || (u.Kind == kindDomain && strings.EqualFold(u.Name, name)) ||
				mayFor(ctx, c.Actor, u.Scope) {
				continue
			}
			return i18n.Invalid(i18n.Field("spec.name", ErrNameElsewhere, "domain", doc.Name, "name", u.Name))
		}
	}
	return nil
}

// mayFor reports whether an actor may make mail domains for an owner too.
func mayFor(ctx context.Context, actor *auth.Actor, scope store.Scope) bool {
	az, ok := auth.AuthorizerFrom(ctx)
	if !ok || actor == nil {
		return actor != nil && actor.Type == auth.ActorSystem
	}
	return az.Authorize(ctx, actor, auth.KindPermission(kindDomain, "create"), auth.Target{Scope: scope}) == nil
}

// outboundTaken refuses a domain that names another account's address for
// outgoing mail, which carries that account's mail alone.
func (m *Module) outboundTaken(ctx context.Context, rd store.Reader, named string, scope store.Scope) error {
	want, err := netip.ParseAddr(named)
	if err != nil {
		// The kind's own check says what is wrong with it.
		return nil
	}
	for _, a := range m.mailAddresses(ctx, rd) {
		if a.IP.Unmap() == want.Unmap() && !mayLeaveFrom(a, scope) {
			return invalid([]i18n.FieldError{field("spec.outboundAddress", "the address is another account's, for its own outgoing mail")})
		}
	}
	return nil
}

// panelAddresses are the addresses the panel's own mail comes from and
// reports go to.
func panelAddresses(spec ServerSpec, hostname string) []string {
	out := []string{"racksail@" + hostname, "reports@" + hostname}
	if spec.PlatformSender != "" {
		out = append(out, strings.ToLower(spec.PlatformSender))
	}
	return out
}

// domainRecords keeps a domain's DNS records in the zones this server
// serves.
func (m *Module) domainRecords(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	rd := m.reader(ctx)
	for _, i := range c.Changes {
		d, err := changedDomain(c.ChangeSet.Changes[i])
		if err != nil {
			return err
		}
		var records []capabilities.DNSRecord
		if d.Spec.DNS != "manual" {
			info, err := m.domainDNS(ctx, rd, nil, d)
			if err != nil {
				return err
			}
			records = dnsRecords(render.Records(info.dns))
		}
		plan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{Owner: capabilities.Owner{ID: d.ID, Kind: d.Kind, Scope: d.Scope}, Records: records})
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, plan.Changes); err != nil {
			return err
		}
	}
	return nil
}

// domainDeleted takes a domain's records away with it.
func (m *Module) domainDeleted(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	rd := m.reader(ctx)
	if svc == nil || rd == nil {
		return nil
	}
	for _, i := range c.Changes {
		if err := domainInUse(ctx, rd, c.ChangeSet.Changes[i]); err != nil {
			return err
		}
	}
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	for _, i := range c.Changes {
		changes, err := dns.Release(ctx, rd, c.ChangeSet.Changes[i].ID)
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// serverChanged keeps the hostname's certificate, the POP3 ports and every
// domain's records, whose MX names the hostname, in line with the
// server's settings.
func (m *Module) serverChanged(ctx context.Context, c *hooks.Context) error {
	rd := m.reader(ctx)
	for _, i := range c.Changes {
		rc := c.ChangeSet.Changes[i]
		obj := &store.Object[ServerSpec, ServerStatus]{Meta: store.Meta{ID: rc.ID, Kind: rc.Kind, Scope: rc.Scope}}
		if err := json.Unmarshal(rc.After, &obj.Spec); err != nil {
			return err
		}
		if err := m.serverContributions(ctx, rd, c.ChangeSet, obj); err != nil {
			return err
		}
	}
	svc := m.services()
	if svc == nil || !slices.ContainsFunc(c.Changes, func(i int) bool { return m.recordsChanged(ctx, c.ChangeSet.Changes[i]) }) {
		return nil
	}
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	domains, _, err := Domain.List(ctx, rd, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	for _, d := range domains {
		if d.Deleted() || d.Spec.DNS == "manual" {
			continue
		}
		// The domain's own keys are in its status once applied, so a
		// change of the server's settings derives none.
		info, err := m.domainDNSKnown(ctx, rd, nil, d, true)
		if err != nil {
			return err
		}
		plan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{Owner: capabilities.Owner{ID: d.ID, Kind: d.Kind, Scope: d.Scope}, Records: dnsRecords(render.Records(info.dns))})
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, plan.Changes); err != nil {
			return err
		}
	}
	return nil
}

// recordsChanged reports whether a change of the server's settings
// changes what the domains' records say: the hostname their MX, SPF and
// client setup records name, or whether POP3 is offered.
func (m *Module) recordsChanged(ctx context.Context, rc changeset.ResourceChange) bool {
	var before, after ServerSpec
	_ = json.Unmarshal(rc.Before, &before)
	_ = json.Unmarshal(rc.After, &after)
	facts := m.cachedFacts(ctx)
	return hostnameOf(effectiveServer(before), facts) != hostnameOf(effectiveServer(after), facts) ||
		before.Protocols.POP3 != after.Protocols.POP3
}

// serverContributions are what the server's settings need of other
// modules: a certificate for the hostname and openings for POP3.
func (m *Module) serverContributions(ctx context.Context, rd store.Reader, cs *changeset.ChangeSet, srv *store.Object[ServerSpec, ServerStatus]) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	owner := capabilities.Owner{ID: srv.ID, Kind: kindServer, Scope: store.ServerScope()}
	hostname := hostnameOf(effectiveServer(srv.Spec), m.cachedFacts(ctx))
	if certs, err := capabilities.Certificates.Get(svc.Capabilities); err == nil {
		// Debian's unit of Cyrus can't be reloaded. The server's own plan,
		// which every new certificate brings about, has Cyrus read it.
		plan, err := certs.Request(ctx, rd, capabilities.CertificateRequest{
			Owner: owner, Name: certName, Hosts: []string{hostname}, Group: mailGroup,
			Reload: []string{postfixUnit},
		})
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(cs, plan.Changes); err != nil {
			return err
		}
	}
	if dns, err := capabilities.DNS.Get(svc.Capabilities); err == nil {
		plan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{Owner: owner, Records: m.hostRecords(ctx, rd, srv.Spec)})
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(cs, plan.Changes); err != nil {
			return err
		}
	}
	if fw, err := capabilities.Firewall.Get(svc.Capabilities); err == nil {
		var openings []capabilities.FirewallOpening
		if srv.Spec.Protocols.POP3 {
			openings = append(openings,
				capabilities.FirewallOpening{Name: "pop3", Protocol: "tcp", Port: render.PortPOP3, Description: "POP3, for mail clients"},
				capabilities.FirewallOpening{Name: "pop3s", Protocol: "tcp", Port: render.PortPOP3S, Description: "POP3 over TLS, for mail clients"})
		}
		changes, err := fw.Open(ctx, rd, capabilities.OpeningsRequest{Owner: owner, Openings: openings})
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(cs, changes); err != nil {
			return err
		}
	}
	return nil
}

// hostRecords are the records of the mail hostname: the one that lets
// every domain's DMARC reports come to it (RFC 7489, 7.1), and, for a
// hostname of its own, which the domains' MX records name, the addresses
// it is reached at. The machine's own name has its address records
// already.
func (m *Module) hostRecords(ctx context.Context, rd store.Reader, spec ServerSpec) []capabilities.DNSRecord {
	facts := m.cachedFacts(ctx)
	hostname := hostnameOf(effectiveServer(spec), facts)
	out := []capabilities.DNSRecord{{Name: render.ReportAuthorization(hostname), Type: capabilities.DNSTXT, Value: "v=DMARC1"}}
	if spec.Hostname == "" || strings.EqualFold(spec.Hostname, facts.FQDN) || strings.EqualFold(spec.Hostname, facts.Hostname) {
		return out
	}
	for _, a := range m.hostAddresses(ctx, rd, hostname) {
		typ := capabilities.DNSA
		if a.Is6() {
			typ = capabilities.DNSAAAA
		}
		out = append(out, capabilities.DNSRecord{Name: spec.Hostname, Type: typ, Value: a.String()})
	}
	return out
}

// hostAddresses are the addresses the mail hostname leads to, as the world
// reaches them, IPv4 first: the server's shared addresses, and those mail
// leaves from greeting other servers with the hostname, whose reverse DNS
// receivers follow back to it, the server's own for outgoing mail and the
// accounts'. An address dedicated to an account's mail or freed again
// joins or leaves them, as the network module says it did.
func (m *Module) hostAddresses(ctx context.Context, rd store.Reader, hostname string) []netip.Addr {
	svc := m.services()
	if svc == nil {
		return nil
	}
	addrs, err := capabilities.Addresses.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	shared, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{Role: capabilities.AddressShared})
	if err != nil {
		return nil
	}
	for _, a := range m.mailAddresses(ctx, rd) {
		if strings.EqualFold(greetsAs(a, hostname), hostname) {
			shared = append(shared, a)
		}
	}
	var out []netip.Addr
	for _, a := range shared {
		if r := a.Reached(); r.IsValid() && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b netip.Addr) int {
		switch {
		case a.Is4() && !b.Is4():
			return -1
		case !a.Is4() && b.Is4():
			return 1
		}
		return 0
	})
	return out
}

// serverDeleted gives back what the server's settings took.
func (m *Module) serverDeleted(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	rd := m.reader(ctx)
	for _, i := range c.Changes {
		id := c.ChangeSet.Changes[i].ID
		if certs, err := capabilities.Certificates.Get(svc.Capabilities); err == nil {
			changes, err := certs.Release(ctx, rd, id)
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
		}
		if dns, err := capabilities.DNS.Get(svc.Capabilities); err == nil {
			changes, err := dns.Release(ctx, rd, id)
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
		}
		if fw, err := capabilities.Firewall.Get(svc.Capabilities); err == nil {
			changes, err := fw.Close(ctx, rd, id)
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
		}
	}
	return nil
}

// domainInUse refuses deleting a domain that still has mailboxes or
// aliases once the whole change set is planned, so deleting them in the
// same change set, in any order, goes: their mail would have nowhere to go
// otherwise.
func domainInUse(ctx context.Context, rd store.Reader, rc changeset.ResourceChange) error {
	var spec DomainSpec
	if err := json.Unmarshal(rc.Before, &spec); err != nil || spec.Name == "" {
		return nil
	}
	count := 0
	for _, kind := range []string{kindMailbox, kindAlias} {
		scope := rc.Scope
		q := store.Query{Kind: kind, Scope: &scope, Limit: store.MaxLimit}
		for {
			page, err := rd.List(ctx, q)
			if err != nil {
				return err
			}
			for _, r := range page.Items {
				var a struct {
					Address string `json:"address"`
				}
				_ = json.Unmarshal(r.Spec, &a)
				if !r.Deleted() && strings.HasSuffix(strings.ToLower(a.Address), "@"+spec.Name) {
					count++
				}
			}
			if page.Next == "" {
				break
			}
			q.Cursor = page.Next
		}
	}
	if count > 0 {
		return ErrDomainInUse.New("domain", spec.Name, "count", fmt.Sprint(count))
	}
	return nil
}
