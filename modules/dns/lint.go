package dns

import (
	"fmt"
	"slices"
	"strings"
)

// Severity says whether a finding stops a change.
type Severity string

// Severities of findings. Errors are what a name server would refuse or
// serve wrong, and the zone's validation refuses them; warnings are worth a
// look but may be meant.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Finding is something the linter found in a zone's records.
type Finding struct {
	// Code names the finding, which the screens translate as
	// dns.lint.<code> with Params.
	Code     string   `json:"code" doc:"What was found, such as cname_conflict"`
	Severity Severity `json:"severity" enum:"error,warning" doc:"error for what a name server would refuse or serve wrong, warning for what is worth a look"`
	// Record is the key of the record it is about, as the caller gave it:
	// a record's ID, or its place in the list checked.
	Record  string            `json:"record,omitempty" doc:"The record it is about, by the key it was checked with"`
	Name    string            `json:"name" doc:"The name it is at, relative to the zone"`
	Type    RecordType        `json:"type,omitempty" doc:"The type of the record it is about"`
	Params  map[string]string `json:"params,omitempty" doc:"Values for the finding's message"`
	Message string            `json:"message" doc:"What was found, in English"`
}

// LintRecord is a record to check.
type LintRecord struct {
	// Key identifies the record in what Lint returns.
	Key   string
	Name  string
	Type  RecordType
	TTL   uint32
	Value string
}

// LintZone is what Lint knows about the zone besides its records.
type LintZone struct {
	Name string
	// TTL is what records without a TTL of their own have, zero when it
	// isn't known.
	TTL uint32
	// Nameservers are the names the zone's NS records name, and Managed
	// the names inside the zone Racksail gives addresses itself, such as
	// those name servers.
	Nameservers []string
	Managed     []string
}

// Lint checks a zone's records together, as the inline editor shows them
// and as validation refuses the errors.
func Lint(z LintZone, records []LintRecord) []Finding {
	var out []Finding
	add := func(r LintRecord, code string, sev Severity, msg string, params ...string) {
		p := map[string]string{}
		for i := 0; i+1 < len(params); i += 2 {
			p[params[i]] = params[i+1]
		}
		if len(p) == 0 {
			p = nil
		}
		out = append(out, Finding{Code: code, Severity: sev, Record: r.Key, Name: r.Name, Type: r.Type, Params: p, Message: msg})
	}

	byName := map[string][]LintRecord{}
	var valid []LintRecord
	for _, r := range records {
		if !validRelativeName(r.Name) {
			add(r, "bad_name", SeverityError, fmt.Sprintf("%q isn't a name in the zone.", r.Name), "name", r.Name)
			continue
		}
		if len(absoluteName(r.Name, z.Name)) > maxName {
			add(r, "name_too_long", SeverityError, fmt.Sprintf("%s is longer than a name can be.", absoluteName(r.Name, z.Name)))
			continue
		}
		v, err := NormalizeValue(r.Type, r.Value)
		if err != nil {
			add(r, "bad_value", SeverityError, "The value isn't valid: "+err.Error()+".", "reason", err.Error())
			continue
		}
		r.Value = v
		valid = append(valid, r)
		byName[r.Name] = append(byName[r.Name], r)
	}

	// Names delegated to other servers, below which only their glue
	// belongs.
	delegated := map[string]bool{}
	for name, rs := range byName {
		if name != Apex && slices.ContainsFunc(rs, func(r LintRecord) bool { return r.Type == TypeNS }) {
			delegated[name] = true
		}
	}
	glue := map[string]bool{}
	for _, r := range valid {
		if r.Type == TypeNS && r.Name != Apex {
			if rel, ok := relativeName(r.Value, z.Name); ok {
				glue[rel] = true
			}
		}
	}
	under := func(name string) (string, bool) {
		for d := range delegated {
			if name != d && strings.HasSuffix(name, "."+d) {
				return d, true
			}
		}
		return "", false
	}

	seen := map[string]bool{}
	for _, r := range valid {
		key := r.Name + "\x00" + string(r.Type) + "\x00" + strings.ToLower(r.Value)
		if seen[key] {
			add(r, "duplicate", SeverityError, fmt.Sprintf("The zone has this %s record twice.", r.Type))
			continue
		}
		seen[key] = true
		others := byName[r.Name]
		switch r.Type {
		case TypeCNAME:
			if r.Name == Apex {
				add(r, "cname_apex", SeverityError, "A CNAME can't be at the zone's own name, which has its SOA and NS records. Use an ALIAS record there.")
				continue
			}
			if len(others) > 1 {
				add(r, "cname_conflict", SeverityError, fmt.Sprintf("A CNAME can't share %s with other records.", r.Name))
			}
			if t := targetOf(r.Type, r.Value); t == absoluteName(r.Name, z.Name) {
				add(r, "cname_loop", SeverityError, "The CNAME points at itself.")
			}
		case TypeALIAS:
			for _, o := range others {
				if o.Type == TypeA || o.Type == TypeAAAA || o.Type == TypeCNAME || (o.Type == TypeALIAS && o.Key != r.Key) {
					add(r, "alias_conflict", SeverityError, fmt.Sprintf("An ALIAS can't share %s with %s records, which it makes itself.", r.Name, o.Type), "other", string(o.Type))
					break
				}
			}
		case TypeNS:
			if r.Name == Apex {
				add(r, "ns_apex", SeverityError, "The zone's own name servers are set in its settings, not as records.")
			}
		case TypeDS:
			if r.Name == Apex {
				add(r, "ds_apex", SeverityError, "A zone's own DS record belongs in its parent zone.")
			} else if !delegated[r.Name] {
				add(r, "ds_without_delegation", SeverityWarning, fmt.Sprintf("A DS record belongs with the NS records that delegate %s.", r.Name))
			}
		case TypeTXT:
			lower := strings.ToLower(strings.TrimSpace(r.Value))
			if strings.HasPrefix(lower, "v=spf1") && countSPF(others) > 1 {
				add(r, "spf_multiple", SeverityWarning, fmt.Sprintf("%s has more than one SPF record, which makes mail servers ignore all of them.", r.Name))
			}
			if strings.HasPrefix(lower, "v=dmarc1") && !strings.HasPrefix(r.Name, "_dmarc") {
				add(r, "dmarc_name", SeverityWarning, "A DMARC record only works at _dmarc, such as _dmarc for the zone's own name.")
			}
		case TypeCAA:
			if f := strings.Fields(r.Value); len(f) >= 2 && !slices.Contains(CAATags, f[1]) {
				add(r, "caa_tag", SeverityWarning, fmt.Sprintf("Certificate authorities don't know the CAA tag %s.", f[1]), "tag", f[1])
			}
		case TypeMX:
			if r.Value == "0 ." && countType(others, TypeMX) > 1 {
				add(r, "mx_null", SeverityWarning, "A null MX says the domain takes no mail, so it shouldn't have other MX records.")
			}
		}
		if d, ok := under(r.Name); ok && !((r.Type == TypeA || r.Type == TypeAAAA) && glue[r.Name]) {
			add(r, "occluded", SeverityWarning, fmt.Sprintf("%s is delegated to other name servers, so this record isn't served.", d), "delegation", d)
		} else if delegated[r.Name] && r.Type != TypeNS && r.Type != TypeDS {
			add(r, "occluded", SeverityWarning, fmt.Sprintf("%s is delegated to other name servers, so this record isn't served.", r.Name), "delegation", r.Name)
		}
		if ttlMismatch(z, others, r) {
			add(r, "ttl_mismatch", SeverityWarning, fmt.Sprintf("The %s records of %s have different TTLs; resolvers keep the set with one.", r.Type, r.Name))
		}
		if target := targetOf(r.Type, r.Value); target != "" && inZone(target, z.Name) {
			rel, _ := relativeName(target, z.Name)
			there, wildcard := recordsAt(byName, rel)
			cnames := countType(there, TypeCNAME)
			addressed := countType(there, TypeA)+countType(there, TypeAAAA)+countType(there, TypeALIAS) > 0
			switch {
			case wildcard || slices.Contains(z.Managed, target):
			// The zone's own name always has its SOA and NS records, so it
			// is there even with no record people added.
			case len(there) == 0 && rel != Apex:
				add(r, "dangling", SeverityWarning, fmt.Sprintf("%s points at %s, which has no records in this zone.", r.Name, target), "target", target)
			case r.Type != TypeCNAME && r.Type != TypeALIAS && cnames > 0:
				add(r, "target_cname", SeverityWarning, fmt.Sprintf("%s points at %s, which is a CNAME; %s records must point at a name with addresses.", r.Name, target, r.Type), "target", target)
			case !addressed && cnames == 0 && (needsAddress(r.Type) || (r.Type == TypeCNAME && len(there) == 0)):
				add(r, "target_no_address", SeverityWarning, fmt.Sprintf("%s points at %s, which has no address in this zone.", r.Name, target), "target", target)
			}
		}
	}
	for _, ns := range z.Nameservers {
		if !inZone(ns, z.Name) || slices.Contains(z.Managed, ns) {
			continue
		}
		rel, _ := relativeName(ns, z.Name)
		there, _ := recordsAt(byName, rel)
		if countType(there, TypeA)+countType(there, TypeAAAA) == 0 {
			out = append(out, Finding{
				Code: "ns_no_address", Severity: SeverityWarning, Name: rel,
				Params:  map[string]string{"nameserver": ns},
				Message: fmt.Sprintf("The zone names %s as a name server, but it has no address in the zone.", ns),
			})
		}
	}
	return out
}

// needsAddress reports whether a record only works when the name it points
// at has addresses, as a mail server or a service's host must.
func needsAddress(t RecordType) bool {
	switch t {
	case TypeALIAS, TypeMX, TypeSRV, TypeHTTPS, TypeSVCB:
		return true
	}
	return false
}

func countSPF(rs []LintRecord) int {
	n := 0
	for _, r := range rs {
		if r.Type == TypeTXT && strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Value)), "v=spf1") {
			n++
		}
	}
	return n
}

func countType(rs []LintRecord, t RecordType) int {
	n := 0
	for _, r := range rs {
		if r.Type == t {
			n++
		}
	}
	return n
}

// ttlMismatch reports whether another record of r's type at its name has
// another TTL. A record without a TTL of its own has the zone's, which is
// what it is served with.
func ttlMismatch(z LintZone, rs []LintRecord, r LintRecord) bool {
	ttl := func(x LintRecord) uint32 {
		if x.TTL == 0 {
			return z.TTL
		}
		return x.TTL
	}
	for _, o := range rs {
		if o.Type == r.Type && ttl(o) != ttl(r) {
			return true
		}
	}
	return false
}

// recordsAt returns the records at a relative name, and whether a wildcard
// covers the name when it has none.
func recordsAt(byName map[string][]LintRecord, rel string) ([]LintRecord, bool) {
	if rs := byName[rel]; len(rs) > 0 {
		return rs, false
	}
	for name := rel; name != Apex && name != ""; {
		_, parent, ok := strings.Cut(name, ".")
		if !ok {
			parent = Apex
		}
		wild := "*"
		if parent != Apex {
			wild = "*." + parent
		}
		if len(byName[wild]) > 0 {
			return nil, true
		}
		name = parent
	}
	return nil, false
}

// HasErrors reports whether findings hold an error.
func HasErrors(findings []Finding) bool {
	return slices.ContainsFunc(findings, func(f Finding) bool { return f.Severity == SeverityError })
}
