package capabilities

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// DNS is dns.records: records kept in the zones this server serves for the
// resources that need them, such as a site's addresses, a mail domain's MX,
// SPF, DKIM and DMARC records, a reseller's nameservers or a home server's
// changing address. The DNS module provides it; web, mail, hosting, home,
// network and cluster use it.
var DNS = Define[DNSRecords](Info{
	Name: "dns.records", Title: "DNS records",
	Description: "Keeps the records resources need in the zones this server serves, and says which records to make elsewhere when it serves none for a name.",
})

// DNSRecords keeps records in the zones the server serves, each set of them
// for the resource that asked.
type DNSRecords interface {
	// Zone returns the zone a name is in: the longest zone this server
	// serves that is the name or one of its parents. ok is false when it
	// serves none, and records for the name have to be made where its DNS
	// is hosted.
	Zone(ctx context.Context, rd store.Reader, name string) (zone DNSZone, ok bool, err error)
	// Ensure returns the changes that make an owner's records the ones
	// asked for, in whichever zones they belong to: records the owner asked
	// for before and no longer does are removed, and records of others and
	// those people added are left alone. Asking for no records removes all
	// of the owner's.
	Ensure(ctx context.Context, rd store.Reader, req DNSRecordsRequest) (DNSRecordsPlan, error)
	// Release returns the changes that remove every record kept for an
	// owner.
	Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error)
	// Records lists the records at a name in the zone that serves it, of
	// every owner and those people added, optionally only of some types.
	Records(ctx context.Context, rd store.Reader, name string, types ...DNSRecordType) ([]DNSRecord, error)
	// Answer lists the records the zone that serves a name answers with
	// for it, as its name server does, optionally only of some types:
	// those at the name or, when the zone has nothing at or below it, those
	// of the wildcard that covers it (RFC 4592), named as the name. ok is
	// false when no zone here answers for the name: none serves it, or the
	// one that does delegates the part the name is in to other name
	// servers.
	Answer(ctx context.Context, rd store.Reader, name string, types ...DNSRecordType) (records []DNSRecord, ok bool, err error)
	// Check asks the name servers the world uses whether they answer with
	// the records, as for records made at another DNS host. It queries
	// outside servers, so consumers call it when a person asks.
	Check(ctx context.Context, records []DNSRecord) ([]DNSRecordCheck, error)
}

// DNSRecordType is a record type.
type DNSRecordType string

// Record types.
const (
	DNSA     DNSRecordType = "A"
	DNSAAAA  DNSRecordType = "AAAA"
	DNSCNAME DNSRecordType = "CNAME"
	// DNSALIAS is flattened into addresses at the zone's apex.
	DNSALIAS DNSRecordType = "ALIAS"
	DNSMX    DNSRecordType = "MX"
	DNSTXT   DNSRecordType = "TXT"
	DNSSRV   DNSRecordType = "SRV"
	DNSCAA   DNSRecordType = "CAA"
	DNSNS    DNSRecordType = "NS"
	DNSPTR   DNSRecordType = "PTR"
	DNSTLSA  DNSRecordType = "TLSA"
	DNSHTTPS DNSRecordType = "HTTPS"
	DNSSVCB  DNSRecordType = "SVCB"
	DNSDS    DNSRecordType = "DS"
)

// DNSRecordTypes are the record types Racksail's zones hold.
var DNSRecordTypes = []DNSRecordType{DNSA, DNSAAAA, DNSCNAME, DNSALIAS, DNSMX, DNSTXT, DNSSRV, DNSCAA, DNSNS, DNSPTR, DNSTLSA, DNSHTTPS, DNSSVCB, DNSDS}

// DNSRecord is one DNS record.
type DNSRecord struct {
	// Name is the fully qualified name without the final dot, such as
	// example.com, www.example.com or _dmarc.example.com.
	Name string        `json:"name" doc:"The record's fully qualified name, without the final dot" example:"www.example.com"`
	Type DNSRecordType `json:"type" enum:"A,AAAA,CNAME,ALIAS,MX,TXT,SRV,CAA,NS,PTR,TLSA,HTTPS,SVCB,DS" doc:"The record type"`
	// TTL is in seconds; zero takes the zone's default.
	TTL uint32 `json:"ttl,omitempty" doc:"How long resolvers may keep the record, in seconds; the zone's default when left out"`
	// Value is the record's data as a zone file writes it: an address, a
	// name without the final dot, "10 mail.example.com" for MX, or the text
	// of a TXT record without quotes, however long.
	Value string `json:"value" doc:"The record's data as a zone file writes it, names without the final dot and TXT text without quotes" example:"203.0.113.10"`
	// Owner is the resource the record is kept for; empty for records
	// people added.
	Owner store.ID `json:"owner,omitempty" doc:"The resource the record is kept for; left out for records people added"`
}

var dnsNamePattern = lazyregexp.New(`^(\*\.)?([a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

// Validate checks a record's name, type and value as far as they can be
// checked without its zone.
func (r DNSRecord) Validate() error {
	if !ValidDNSName(r.Name) {
		return fmt.Errorf("%q isn't a fully qualified name", r.Name)
	}
	if !slices.Contains(DNSRecordTypes, r.Type) {
		return fmt.Errorf("record type %q", r.Type)
	}
	if strings.TrimSpace(r.Value) == "" || strings.ContainsAny(r.Value, "\x00\r\n") {
		return fmt.Errorf("the %s record of %s needs a value on one line", r.Type, r.Name)
	}
	return nil
}

// ValidDNSName reports whether name is a fully qualified domain name in
// lowercase without the final dot, which may start with a wildcard label
// and have labels starting with an underscore, as service records do.
func ValidDNSName(name string) bool {
	return len(name) <= 253 && dnsNamePattern.MatchString(name)
}

// DNSZoneCreated is the event published once a zone is created, its
// subject the zone. Resources with names in it that asked for records
// before it was there, which went to nobody, ask again.
const DNSZoneCreated = "dns.zone.created"

// DNSZone is a zone the server serves.
type DNSZone struct {
	ID    store.ID    `json:"id" doc:"The zone's resource"`
	Name  string      `json:"name" doc:"The zone's name" example:"example.com"`
	Scope store.Scope `json:"scope" doc:"Who the zone belongs to"`
	// Provider names the provide.dns provider that serves the zone, when
	// it is hosted at an outside DNS service rather than by this server's
	// name server; records are made there all the same.
	Provider string `json:"provider,omitempty" doc:"The outside DNS service that serves the zone, when this server's name server doesn't"`
	// Nameservers are the names the zone's parent should delegate to.
	Nameservers []string `json:"nameservers,omitempty" doc:"The name servers the zone's parent should delegate to"`
}

// DNSRecordsRequest asks for an owner's records.
type DNSRecordsRequest struct {
	Owner Owner
	// Records are every record the owner needs, in any number of zones.
	Records []DNSRecord
	// NewZones asks only for the records of the zones that hold none of
	// the owner's yet, as a zone created after the owner asked has: the
	// owner's records in the other zones are left as they are, however
	// they differ from Records, so changes made to them since, such as a
	// move's shorter TTLs, stay. Consumers ask this way as they reconcile,
	// which puts records in a zone whose creation they missed.
	NewZones bool
	// Since, with NewZones, leaves out the zones created before it, when
	// the owner last asked: those had the owner's records then, or what
	// stood in for them, such as a record of the same value someone added,
	// and what people did with them since is theirs to keep, the record
	// they point the name elsewhere with included. Zero leaves none out.
	Since time.Time
}

// DNSRecordsPlan is what Ensure answers.
type DNSRecordsPlan struct {
	// Changes put the records in place in the zones that serve them; none
	// when they're there already.
	Changes []changeset.Change
	// Zones are the zones the records go in.
	Zones []DNSZone
	// Manual are the records for names no zone here serves, which have to
	// be made where those names' DNS is hosted; consumers show them with
	// Check's answers.
	Manual []DNSRecord
	// Conflicts are records the owner asked for that clash with records
	// of others or that people added, such as a CNAME at a name with other
	// records. They're left out of Changes, and what is there stays.
	Conflicts []DNSConflict
}

// DNSConflict is a record that can't be added beside what a zone has.
type DNSConflict struct {
	Record DNSRecord `json:"record" doc:"The record asked for"`
	// With are the records already there that it clashes with.
	With   []DNSRecord `json:"with" doc:"The records already there that it clashes with"`
	Reason string      `json:"reason" doc:"Why the two can't be together"`
}

// DNSRecordCheck is what the world's name servers answer for a record.
type DNSRecordCheck struct {
	Record DNSRecord `json:"record" doc:"The record checked"`
	// Found says the name servers answer with the record.
	Found bool `json:"found" doc:"Whether the name's name servers answer with the record"`
	// Answers are the values they answer with for the name and type.
	Answers []string `json:"answers,omitempty" doc:"The values the name servers answer with for the name and type"`
	Error   string   `json:"error,omitempty" doc:"Why the name couldn't be checked"`
}
