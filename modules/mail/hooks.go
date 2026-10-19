package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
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
	return []hooks.Registration{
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
// the domain's DNS records.
func (m *Module) domainCreated(ctx context.Context, c *hooks.Context) error {
	rd := m.reader(ctx)
	srv, err := serverOf(ctx, rd)
	if err != nil {
		return err
	}
	added := slices.ContainsFunc(c.ChangeSet.Changes, func(rc changeset.ResourceChange) bool { return rc.Kind == kindServer })
	if srv == nil && !added {
		obj := &store.Object[ServerSpec, ServerStatus]{}
		if err := defaultServer(ctx, obj); err != nil {
			return err
		}
		spec, err := json.Marshal(obj.Spec)
		if err != nil {
			return err
		}
		id := store.NewID(Server.Info().Prefix)
		change := changeset.Change{Op: changeset.OpCreate, Kind: kindServer, ID: id, Scope: store.ServerScope(), Spec: spec}
		if err := capabilities.Contribute(c.ChangeSet, []changeset.Change{change}); err != nil {
			return err
		}
		server := &store.Object[ServerSpec, ServerStatus]{Meta: store.Meta{ID: id, Kind: kindServer, Scope: store.ServerScope()}, Spec: obj.Spec}
		if err := m.serverContributions(ctx, rd, c.ChangeSet, server); err != nil {
			return err
		}
	}
	return m.domainRecords(ctx, c)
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
			for _, r := range render.Records(info.dns) {
				records = append(records, capabilities.DNSRecord{Name: r.Name, Type: capabilities.DNSRecordType(r.Type), Value: r.Value})
			}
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
	if svc := m.services(); svc != nil && capabilities.DNS.Available(svc.Capabilities) {
		domains, _, err := Domain.List(ctx, rd, store.Query{Limit: store.MaxLimit})
		if err != nil {
			return err
		}
		inner := &hooks.Context{Point: c.Point, Actor: c.Actor, ChangeSet: c.ChangeSet}
		for _, d := range domains {
			if d.Deleted() {
				continue
			}
			spec, _ := json.Marshal(d.Spec)
			// The records are worked out from the domain as it is; the
			// change only reads it.
			inner.ChangeSet = &changeset.ChangeSet{Changes: []changeset.ResourceChange{{ID: d.ID, Kind: d.Kind, Scope: d.Scope, After: spec}}}
			inner.Changes = []int{0}
			if err := m.domainRecords(ctx, inner); err != nil {
				return err
			}
			c.ChangeSet.Changes = append(c.ChangeSet.Changes, inner.ChangeSet.Changes[1:]...)
		}
	}
	return nil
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
		plan, err := certs.Request(ctx, rd, capabilities.CertificateRequest{
			Owner: owner, Name: certName, Hosts: []string{hostname}, Group: "mail",
			Reload: []string{"postfix.service", "cyrus-imapd.service"},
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

// hostRecords are the address records of a mail hostname of its own,
// which the domains' MX records name: the server's shared addresses, as
// the world reaches them. The machine's own name has its records already.
func (m *Module) hostRecords(ctx context.Context, rd store.Reader, spec ServerSpec) []capabilities.DNSRecord {
	facts := m.cachedFacts(ctx)
	if spec.Hostname == "" || strings.EqualFold(spec.Hostname, facts.FQDN) || strings.EqualFold(spec.Hostname, facts.Hostname) {
		return nil
	}
	var out []capabilities.DNSRecord
	for _, a := range m.sharedAddresses(ctx, rd) {
		typ := capabilities.DNSA
		if a.Is6() {
			typ = capabilities.DNSAAAA
		}
		out = append(out, capabilities.DNSRecord{Name: spec.Hostname, Type: typ, Value: a.String()})
	}
	return out
}

// sharedAddresses are the server's shared addresses, as the world reaches
// them, IPv4 first.
func (m *Module) sharedAddresses(ctx context.Context, rd store.Reader) []netip.Addr {
	svc := m.services()
	if svc == nil {
		return nil
	}
	addrs, err := capabilities.Addresses.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	list, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{Role: capabilities.AddressShared})
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, a := range list {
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
