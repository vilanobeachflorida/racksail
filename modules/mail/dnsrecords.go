package mail

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// expectedRecords lists the records a domain needs, saying which this
// server's DNS keeps and which have to be made where the domain's DNS is
// hosted.
func (m *Module) expectedRecords(ctx context.Context, rd store.Reader, d *store.Object[DomainSpec, DomainStatus], in render.DomainDNS) []ExpectedRecord {
	var dns capabilities.DNSRecords
	if svc := m.services(); svc != nil && d.Spec.DNS != "manual" {
		dns, _ = capabilities.DNS.Get(svc.Capabilities)
	}
	var out []ExpectedRecord
	records := render.Records(in)
	for _, r := range records {
		rec := ExpectedRecord{Name: r.Name, Type: r.Type, Value: r.Value, Purpose: r.Purpose}
		if dns != nil {
			if _, ok, err := dns.Zone(ctx, rd, r.Name); err == nil && ok {
				rec.Managed = true
			}
		}
		out = append(out, rec)
	}
	if dns == nil {
		return out
	}
	// What the zones can't hold beside what they have: planning the records
	// again changes nothing, and says which clash.
	plan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{
		Owner: capabilities.Owner{ID: d.ID, Kind: kindDomain, Scope: d.Scope}, Records: recordsToCheck(out),
	})
	if err != nil {
		return out
	}
	for _, c := range plan.Conflicts {
		for i, r := range out {
			if r.Name == c.Record.Name && r.Type == string(c.Record.Type) && r.Value == c.Record.Value {
				out[i].Conflict, out[i].Managed = c.Reason, false
			}
		}
	}
	return out
}

// recordsToCheck turns expected records into what the DNS capability's
// check asks the world about.
func recordsToCheck(list []ExpectedRecord) []capabilities.DNSRecord {
	out := make([]capabilities.DNSRecord, 0, len(list))
	for _, r := range list {
		out = append(out, capabilities.DNSRecord{Name: r.Name, Type: capabilities.DNSRecordType(r.Type), Value: r.Value})
	}
	return out
}
