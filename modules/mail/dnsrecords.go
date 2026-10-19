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
	for _, r := range render.Records(in) {
		rec := ExpectedRecord{Name: r.Name, Type: r.Type, Value: r.Value, Purpose: r.Purpose}
		if dns != nil {
			if _, ok, err := dns.Zone(ctx, rd, r.Name); err == nil && ok {
				rec.Managed = true
			}
		}
		out = append(out, rec)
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
