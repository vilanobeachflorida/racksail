package hooks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

// DNSProvider is what provide.dns providers implement: a DNS service
// outside Racksail, such as a registrar's or a CDN's, holding zones. The
// DNS module keeps records in a zone hosted there as it would in its own,
// and the home module's dynamic DNS keeps a name's addresses current there.
// Names are fully qualified, without the final dot.
type DNSProvider interface {
	// Zones lists the zones the provider's account holds.
	Zones(ctx context.Context) ([]string, error)
	// Records lists a zone's records.
	Records(ctx context.Context, zone string) ([]capabilities.DNSRecord, error)
	// SetRecords makes the records of one name and type in a zone the
	// values given, replacing what is there; no values removes them.
	SetRecords(ctx context.Context, zone string, set DNSRecordSet) error
}

// DNSRecordSet is the records of one name and type.
type DNSRecordSet struct {
	Name string                     `json:"name" doc:"The records' fully qualified name, without the final dot" example:"home.example.com"`
	Type capabilities.DNSRecordType `json:"type" doc:"The record type" example:"A"`
	// TTL is in seconds; the provider's default when zero.
	TTL uint32 `json:"ttl,omitempty" doc:"How long resolvers may keep the records, in seconds"`
	// Values are the records' data as a zone file writes them.
	Values []string `json:"values" doc:"The records' data, as a zone file writes them"`
}

// Validate checks a record set's name, type and values.
func (s DNSRecordSet) Validate() error {
	if !capabilities.ValidDNSName(s.Name) {
		return fmt.Errorf("%q isn't a fully qualified name", s.Name)
	}
	if !slices.Contains(capabilities.DNSRecordTypes, s.Type) {
		return fmt.Errorf("record type %q", s.Type)
	}
	var errs []error
	for _, v := range s.Values {
		if err := (capabilities.DNSRecord{Name: s.Name, Type: s.Type, Value: v}).Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// The methods of provide.dns, as add-ons answer them at
// POST /provide/dns/<method>.
const (
	// MethodDNSZones takes nothing and answers with a DNSZoneList.
	MethodDNSZones = "zones"
	// MethodDNSRecords takes a DNSZoneName and answers with a
	// DNSRecordList.
	MethodDNSRecords = "records"
	// MethodDNSSetRecords takes a DNSSetRecords and answers with nothing.
	MethodDNSSetRecords = "set-records"
)

// DNSZoneList is the zones a provider holds.
type DNSZoneList struct {
	Zones []string `json:"zones" doc:"The zones' names, in lowercase without the final dot"`
}

// DNSZoneName names a zone.
type DNSZoneName struct {
	Zone string `json:"zone" doc:"The zone's name, in lowercase without the final dot" example:"example.com"`
}

// DNSRecordList is a zone's records.
type DNSRecordList struct {
	Records []capabilities.DNSRecord `json:"records" doc:"The zone's records, each in the zone and without an owner"`
}

// DNSSetRecords sets the records of one name and type in a zone.
type DNSSetRecords struct {
	Zone string       `json:"zone" doc:"The zone the records are in" example:"example.com"`
	Set  DNSRecordSet `json:"set" doc:"The records of one name and type, which replace what the zone has of them"`
}

// ValidDNSZone reports whether zone is a zone's name: a fully qualified
// name in lowercase without the final dot, and no wildcard.
func ValidDNSZone(zone string) bool {
	return capabilities.ValidDNSName(zone) && !strings.HasPrefix(zone, "*.")
}

// InDNSZone reports whether a name is a zone's own or one below it.
func InDNSZone(name, zone string) bool {
	return name == zone || strings.HasSuffix(name, "."+zone)
}

// RemoteDNSProvider returns a Caller, as an add-on's provider opens to, as
// a DNSProvider speaking the methods above. It checks what goes out and
// what comes back: zones are zones' names, once each, and records are
// valid, in the zone asked about and kept for no resource, since only
// Racksail knows which records it keeps for what.
func RemoteDNSProvider(c auth.Caller) DNSProvider { return remoteDNS{c} }

type remoteDNS struct{ c auth.Caller }

func (r remoteDNS) Zones(ctx context.Context) ([]string, error) {
	var out DNSZoneList
	if err := r.c.Call(ctx, MethodDNSZones, struct{}{}, &out); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, z := range out.Zones {
		switch {
		case !ValidDNSZone(z):
			return nil, fmt.Errorf("the provider answered with %q, which isn't a zone's name", z)
		case seen[z]:
			return nil, fmt.Errorf("the provider answered with %s twice", z)
		}
		seen[z] = true
	}
	return out.Zones, nil
}

func (r remoteDNS) Records(ctx context.Context, zone string) ([]capabilities.DNSRecord, error) {
	if !ValidDNSZone(zone) {
		return nil, fmt.Errorf("%q isn't a zone's name", zone)
	}
	var out DNSRecordList
	if err := r.c.Call(ctx, MethodDNSRecords, DNSZoneName{Zone: zone}, &out); err != nil {
		return nil, err
	}
	for _, rec := range out.Records {
		switch err := rec.Validate(); {
		case err != nil:
			return nil, fmt.Errorf("the provider answered with a record that isn't valid: %w", err)
		case !InDNSZone(rec.Name, zone):
			return nil, fmt.Errorf("the provider answered for %s with a record of %s, which isn't in it", zone, rec.Name)
		case rec.Owner != "":
			return nil, fmt.Errorf("the provider answered with a record of %s kept for %s, which only Racksail knows", rec.Name, rec.Owner)
		}
	}
	return out.Records, nil
}

func (r remoteDNS) SetRecords(ctx context.Context, zone string, set DNSRecordSet) error {
	if !ValidDNSZone(zone) {
		return fmt.Errorf("%q isn't a zone's name", zone)
	}
	if err := set.Validate(); err != nil {
		return err
	}
	if !InDNSZone(set.Name, zone) {
		return fmt.Errorf("%s isn't in %s", set.Name, zone)
	}
	return r.c.Call(ctx, MethodDNSSetRecords, DNSSetRecords{Zone: zone, Set: set}, &struct{}{})
}
