package capabilitiestest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// DNS is a fake of dns.records serving the zones it was given.
type DNS struct {
	// Err, when set, is what every call answers.
	Err error

	mu    sync.Mutex
	zones []capabilities.DNSZone
	// created is when each zone was added, which requests for new zones go
	// by.
	created  map[store.ID]time.Time
	owned    map[store.ID][]capabilities.DNSRecord
	added    []capabilities.DNSRecord
	public   []capabilities.DNSRecord
	requests []capabilities.DNSRecordsRequest
}

var _ capabilities.DNSRecords = (*DNS)(nil)

// NewDNS returns a fake serving the zones named, with no records.
func NewDNS(zones ...string) *DNS {
	d := &DNS{owned: map[store.ID][]capabilities.DNSRecord{}, created: map[store.ID]time.Time{}}
	for _, z := range zones {
		d.add(z, store.ServerScope())
	}
	return d
}

// AddZone adds a zone that belongs to scope.
func (d *DNS) AddZone(name string, scope store.Scope) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.add(name, scope)
}

func (d *DNS) add(name string, scope store.Scope) {
	z := capabilities.DNSZone{
		ID: store.NewID("zone"), Name: name, Scope: scope,
		Nameservers: []string{"ns1." + name, "ns2." + name},
	}
	d.zones = append(d.zones, z)
	d.created[z.ID] = time.Now()
}

// AddRecord adds a record as a person would, owned by nobody.
func (d *DNS) AddRecord(r capabilities.DNSRecord) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r.Owner = ""
	d.added = append(d.added, r)
}

// Publish makes Check find records, as if they were made at another DNS
// host.
func (d *DNS) Publish(records ...capabilities.DNSRecord) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.public = append(d.public, records...)
}

// Requests lists what Ensure was asked, in order.
func (d *DNS) Requests() []capabilities.DNSRecordsRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.requests)
}

// Owned returns the records kept for an owner.
func (d *DNS) Owned(owner store.ID) []capabilities.DNSRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.owned[owner])
}

func (d *DNS) zoneOf(name string) (capabilities.DNSZone, bool) {
	var best capabilities.DNSZone
	found := false
	for _, z := range d.zones {
		if (name == z.Name || strings.HasSuffix(name, "."+z.Name)) && len(z.Name) > len(best.Name) {
			best, found = z, true
		}
	}
	return best, found
}

// Zone implements capabilities.DNSRecords.
func (d *DNS) Zone(ctx context.Context, rd store.Reader, name string) (capabilities.DNSZone, bool, error) {
	if d.Err != nil {
		return capabilities.DNSZone{}, false, d.Err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	z, ok := d.zoneOf(name)
	return z, ok, nil
}

// others returns the records at a name that aren't owner's.
func (d *DNS) others(owner store.ID, name string) []capabilities.DNSRecord {
	var out []capabilities.DNSRecord
	for o, records := range d.owned {
		if o == owner {
			continue
		}
		for _, r := range records {
			if r.Name == name {
				out = append(out, r)
			}
		}
	}
	for _, r := range d.added {
		if r.Name == name {
			out = append(out, r)
		}
	}
	return out
}

// Ensure implements capabilities.DNSRecords. The records it keeps for the
// owner are those of served zones that don't clash with anyone else's.
func (d *DNS) Ensure(ctx context.Context, rd store.Reader, req capabilities.DNSRecordsRequest) (capabilities.DNSRecordsPlan, error) {
	if d.Err != nil {
		return capabilities.DNSRecordsPlan{}, d.Err
	}
	if err := req.Owner.Validate(); err != nil {
		return capabilities.DNSRecordsPlan{}, err
	}
	var errs []error
	for _, r := range req.Records {
		if err := r.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return capabilities.DNSRecordsPlan{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.requests = append(d.requests, req)
	var plan capabilities.DNSRecordsPlan
	var kept []capabilities.DNSRecord
	for _, r := range req.Records {
		r.Owner = req.Owner.ID
		z, ok := d.zoneOf(r.Name)
		if !ok {
			plan.Manual = append(plan.Manual, r)
			continue
		}
		if !slices.ContainsFunc(plan.Zones, func(have capabilities.DNSZone) bool { return have.ID == z.ID }) {
			plan.Zones = append(plan.Zones, z)
		}
		if with := clashes(r, d.others(req.Owner.ID, r.Name)); len(with) > 0 {
			plan.Conflicts = append(plan.Conflicts, capabilities.DNSConflict{
				Record: r, With: with, Reason: fmt.Sprintf("a CNAME can't share %s with other records", r.Name),
			})
			continue
		}
		kept = append(kept, r)
	}
	if req.NewZones {
		// Only the zones created since the owner last asked that hold none
		// of its records get them; its records elsewhere stay as they are.
		held := map[store.ID]bool{}
		for _, r := range d.owned[req.Owner.ID] {
			if z, ok := d.zoneOf(r.Name); ok {
				held[z.ID] = true
			}
		}
		for _, r := range kept {
			if z, _ := d.zoneOf(r.Name); !held[z.ID] && (req.Since.IsZero() || d.created[z.ID].After(req.Since)) {
				d.owned[req.Owner.ID] = append(d.owned[req.Owner.ID], r)
			}
		}
		return plan, nil
	}
	if len(kept) == 0 {
		delete(d.owned, req.Owner.ID)
	} else {
		d.owned[req.Owner.ID] = kept
	}
	return plan, nil
}

// clashes returns the records a record can't be beside: a CNAME beside
// anything, and anything beside a CNAME.
func clashes(r capabilities.DNSRecord, there []capabilities.DNSRecord) []capabilities.DNSRecord {
	var out []capabilities.DNSRecord
	for _, o := range there {
		if r.Type == capabilities.DNSCNAME || o.Type == capabilities.DNSCNAME {
			out = append(out, o)
		}
	}
	return out
}

// Release implements capabilities.DNSRecords.
func (d *DNS) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	if d.Err != nil {
		return nil, d.Err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.owned, owner)
	return nil, nil
}

// Records implements capabilities.DNSRecords.
func (d *DNS) Records(ctx context.Context, rd store.Reader, name string, types ...capabilities.DNSRecordType) ([]capabilities.DNSRecord, error) {
	if d.Err != nil {
		return nil, d.Err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.zoneOf(name); !ok {
		return nil, nil
	}
	var out []capabilities.DNSRecord
	// Nobody owns the records people added, so these are everyone's.
	for _, r := range d.others("", name) {
		if len(types) == 0 || slices.Contains(types, r.Type) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b capabilities.DNSRecord) int {
		return strings.Compare(string(a.Type)+a.Value, string(b.Type)+b.Value)
	})
	return out, nil
}

// Answer implements capabilities.DNSRecords as a zone's name server
// answers: a name the zone has nothing at or below takes the wildcard of
// the closest name above it that it has, and NS records below a zone's
// name hand the names at and below them to other name servers.
func (d *DNS) Answer(ctx context.Context, rd store.Reader, name string, types ...capabilities.DNSRecordType) ([]capabilities.DNSRecord, bool, error) {
	if d.Err != nil {
		return nil, false, d.Err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	z, ok := d.zoneOf(name)
	if !ok {
		return nil, false, nil
	}
	// The zone's records: those whose names it serves, rather than a zone
	// below it.
	var all []capabilities.DNSRecord
	for _, records := range d.owned {
		all = append(all, records...)
	}
	all = slices.DeleteFunc(append(all, d.added...), func(r capabilities.DNSRecord) bool {
		in, ok := d.zoneOf(r.Name)
		return !ok || in.ID != z.ID
	})
	at := func(n string) []capabilities.DNSRecord {
		var out []capabilities.DNSRecord
		for _, r := range all {
			if r.Name == n {
				out = append(out, r)
			}
		}
		return out
	}
	has := func(n string) bool {
		return n == z.Name || slices.ContainsFunc(all, func(r capabilities.DNSRecord) bool {
			return r.Name == n || strings.HasSuffix(r.Name, "."+n)
		})
	}
	up := func(n string) string {
		_, parent, _ := strings.Cut(n, ".")
		return parent
	}
	for n := name; n != z.Name; n = up(n) {
		if slices.ContainsFunc(at(n), func(r capabilities.DNSRecord) bool { return r.Type == capabilities.DNSNS }) {
			return nil, false, nil
		}
	}
	source := name
	for !has(source) {
		source = up(source)
		if has(source) {
			source = "*." + source
			break
		}
	}
	var out []capabilities.DNSRecord
	for _, r := range at(source) {
		if len(types) == 0 || slices.Contains(types, r.Type) {
			r.Name = name
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b capabilities.DNSRecord) int {
		return strings.Compare(string(a.Type)+a.Value, string(b.Type)+b.Value)
	})
	return out, true, nil
}

// Check implements capabilities.DNSRecords: records of served zones and
// those Publish made are found.
func (d *DNS) Check(ctx context.Context, records []capabilities.DNSRecord) ([]capabilities.DNSRecordCheck, error) {
	if d.Err != nil {
		return nil, d.Err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []capabilities.DNSRecordCheck
	for _, r := range records {
		c := capabilities.DNSRecordCheck{Record: r}
		var there []capabilities.DNSRecord
		if _, ok := d.zoneOf(r.Name); ok {
			there = d.others("", r.Name)
		}
		for _, p := range d.public {
			if p.Name == r.Name {
				there = append(there, p)
			}
		}
		for _, t := range there {
			if t.Type == r.Type {
				c.Answers = append(c.Answers, t.Value)
				c.Found = c.Found || t.Value == r.Value
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// DNSNames is a fake of dns.names, using the names a test gives it.
type DNSNames struct {
	// Err, when set, is what every call answers.
	Err error

	mu   sync.Mutex
	uses []capabilities.DNSNameUse
}

var _ capabilities.DNSNameUsers = (*DNSNames)(nil)

// NewDNSNames returns a fake using the names given.
func NewDNSNames(uses ...capabilities.DNSNameUse) *DNSNames {
	return &DNSNames{uses: uses}
}

// Use adds names in use.
func (n *DNSNames) Use(uses ...capabilities.DNSNameUse) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.uses = append(n.uses, uses...)
}

// NamesUnder implements capabilities.DNSNameUsers.
func (n *DNSNames) NamesUnder(_ context.Context, _ store.Reader, domain string) ([]capabilities.DNSNameUse, error) {
	if n.Err != nil {
		return nil, n.Err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []capabilities.DNSNameUse
	for _, u := range n.uses {
		if capabilities.NameUnder(u.Name, domain) {
			out = append(out, u)
		}
	}
	return out, nil
}
