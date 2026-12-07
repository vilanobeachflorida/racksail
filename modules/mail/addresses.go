package mail

import (
	"context"
	"encoding/json"
	"net/netip"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// Mail follows the addresses it is reached at and leaves from. When the
// network dedicates an address to an account, a reseller or a site, or
// frees one, whichever change did it, the mail hostname's address records
// point at the addresses the mail server is reached at now, and the SPF
// records of the domains whose mail leaves from another address now name
// it. Those domains and the mail server's settings are reconciled again,
// so an account given an address for its outgoing mail sends from it, and
// from the server's own again once the address is freed.

// subscribeAddresses starts following the network's assignments, before
// the module's start returns, so none is missed.
func subscribeAddresses(svc *modules.Services) *events.Subscription {
	if svc == nil || svc.Events == nil {
		return nil
	}
	return svc.Events.Subscribe(events.Filter{Types: []string{capabilities.AddressAssigned}}, 64)
}

// followAddresses follows the network's assignments of addresses until ctx
// ends.
func (m *Module) followAddresses(ctx context.Context, sub *events.Subscription) {
	if sub == nil {
		return
	}
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-sub.C:
			if !ok {
				return
			}
			var a capabilities.AddressAssignment
			if json.Unmarshal(e.Data, &a) != nil {
				continue
			}
			if err := m.addressAssigned(ctx, a); err != nil && ctx.Err() == nil {
				if svc := m.services(); svc != nil && svc.Log != nil {
					svc.Log.Warn("pointing mail at the addresses it is reached at and leaves from", "address", a.Address, "error", err)
				}
			}
		}
	}
}

// addressAssigned points the mail hostname's address records and the SPF
// records of the domains an assignment concerns at the addresses mail is
// reached at and leaves from now, in one change set, and has those domains
// and the mail server reconciled again. A customer's first domain comes
// before the server's settings, which the module adds once it is in: its
// records follow on their own, and the hostname's come with the settings.
func (m *Module) addressAssigned(ctx context.Context, a capabilities.AddressAssignment) error {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil
	}
	rd := svc.Store
	srv, err := serverOf(ctx, rd)
	if err != nil {
		return err
	}
	domains, err := m.concernedDomains(ctx, rd, a)
	if err != nil {
		return err
	}
	// Postfix's transports and greeting name come from the assignments, not
	// from the records, so the mail server and the domains are reconciled
	// again whether or not the records could be moved; they are planned
	// afresh when another change to the zones got in first.
	for range recordAttempts {
		if err = m.pointRecords(ctx, svc, a, srv, domains); !store.ErrConflict.Is(err) {
			break
		}
	}
	if svc.Modules != nil {
		// The server's settings name its addresses for outgoing mail, each
		// a transport the domains' mail leaves by.
		if srv != nil {
			svc.Modules.Enqueue(srv.ID, "the addresses mail leaves from changed")
		}
		for _, d := range domains {
			svc.Modules.Enqueue(d.ID, "the address its mail leaves from changed")
		}
	}
	return err
}

// recordAttempts is how many times the records an assignment moves are
// planned and submitted while other changes to the zones keep getting in
// first.
const recordAttempts = 3

// pointRecords submits the change set that points the mail hostname's
// address records and the domains' SPF records at the addresses mail is
// reached at and leaves from now.
func (m *Module) pointRecords(ctx context.Context, svc *modules.Services, a capabilities.AddressAssignment, srv *store.Object[ServerSpec, ServerStatus], domains []*store.Object[DomainSpec, DomainStatus]) error {
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	rd := svc.Store
	var changes []changeset.Change
	if srv != nil {
		owner := capabilities.Owner{ID: srv.ID, Kind: kindServer, Scope: store.ServerScope()}
		plan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{Owner: owner, Records: m.hostRecords(ctx, rd, srv.Spec)})
		if err != nil {
			return err
		}
		changes = append(changes, plan.Changes...)
	}
	for _, d := range domains {
		if d.Spec.DNS == "manual" {
			continue
		}
		// The domain's keys are in its status once applied, so this
		// derives none.
		info, err := m.domainDNSKnown(ctx, rd, nil, d, true)
		if err != nil {
			return err
		}
		plan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{
			Owner: capabilities.Owner{ID: d.ID, Kind: d.Kind, Scope: d.Scope}, Records: dnsRecords(render.Records(info.dns)),
		})
		if err != nil {
			return err
		}
		changes = append(changes, plan.Changes...)
	}
	if len(changes) == 0 || svc.Pipeline == nil {
		return nil
	}
	title := "Point mail's records at " + a.Address
	if a.Owner == "" {
		title = "Point mail's records away from " + a.Address
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("mail"), Title: title, Changes: changes})
	return err
}

// concernedDomains are the domains an assignment may move to another
// address: those of the account the address went to or left, those that
// name it as the address their mail leaves from, and any whose SPF record
// as last published names another address than their mail leaves from
// now, as when the server's own address for outgoing mail changed hands.
func (m *Module) concernedDomains(ctx context.Context, rd store.Reader, a capabilities.AddressAssignment) ([]*store.Object[DomainSpec, DomainStatus], error) {
	addrs := m.mailAddresses(ctx, rd)
	hostname := m.hostname(ctx, rd)
	var out []*store.Object[DomainSpec, DomainStatus]
	q := store.Query{Limit: store.MaxLimit}
	for {
		page, next, err := Domain.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, d := range page {
			if d.Deleted() {
				continue
			}
			spf := render.SPF(senders(d.Spec, d.Scope, hostname, addrs))
			if a.Concerns(d.ID, d.Scope.ID) || sameAddress(d.Spec.OutboundAddress, a.Address) || publishedSPF(d.Status) != spf {
				out = append(out, d)
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// sameAddress reports whether two addresses are one, however each is
// written.
func sameAddress(a, b string) bool {
	x, errX := netip.ParseAddr(a)
	y, errY := netip.ParseAddr(b)
	return errX == nil && errY == nil && x.Unmap() == y.Unmap()
}

// publishedSPF is the SPF record a domain's status says it needs, as its
// last reconcile worked it out.
func publishedSPF(st DomainStatus) string {
	for _, r := range st.Records {
		if r.Purpose == render.PurposeSPF {
			return r.Value
		}
	}
	return ""
}

// dnsRecords turns rendered records into what the DNS capability keeps.
func dnsRecords(list []render.Record) []capabilities.DNSRecord {
	out := make([]capabilities.DNSRecord, 0, len(list))
	for _, r := range list {
		out = append(out, capabilities.DNSRecord{Name: r.Name, Type: capabilities.DNSRecordType(r.Type), Value: r.Value})
	}
	return out
}
