package dns

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Where Knot DNS keeps what Racksail gives it.
const (
	KnotConfigFile = "/etc/knot/knot.conf"
	KnotZonesDir   = "/etc/knot/zones"
	KnotStorage    = "/var/lib/knot"
	// KnotLocal is where Knot DNS answers the local resolver, apart from
	// port 53, which the resolver takes on the loopback addresses.
	KnotLocal = "127.0.0.1@5300"
	// everyIPv4 is port 53 of every IPv4 address of the server.
	everyIPv4 = "0.0.0.0@53"
	// CatalogZone is the catalog zone cluster secondaries learn the
	// zones from; .invalid keeps it from ever being a real name.
	CatalogZone = "catalog.racksail.invalid"
)

// KnotConfig is Knot DNS's configuration as Racksail sets it. The agent
// renders knot.conf from it, so nothing but these settings can reach the
// file.
type KnotConfig struct {
	Listen     []string        `json:"listen" doc:"The addresses Knot DNS answers on, as address@port"`
	Keys       []KnotKey       `json:"keys,omitempty" doc:"TSIG keys transfers are signed with"`
	Remotes    []KnotRemote    `json:"remotes,omitempty" doc:"Other name servers: secondaries to notify, primaries to copy from and parents to check"`
	ACLs       []KnotACL       `json:"acls,omitempty" doc:"Who may copy zones or notify this server"`
	Policies   []KnotPolicy    `json:"policies,omitempty" doc:"DNSSEC signing policies"`
	Submission *KnotSubmission `json:"submission,omitempty" doc:"How Knot DNS checks that a parent zone has a new key's DS record"`
	Templates  []KnotTemplate  `json:"templates,omitempty" doc:"Templates for the zones a catalog zone lists"`
	Zones      []KnotZone      `json:"zones,omitempty" doc:"The zones Knot DNS serves"`
}

// KnotKey is a TSIG key.
type KnotKey struct {
	ID        string `json:"id" doc:"The key's name, which transfers are signed with"`
	Algorithm string `json:"algorithm" doc:"The key's algorithm, such as hmac-sha256"`
	Secret    string `json:"secret" doc:"The key, in base64"`
}

// KnotRemote is another name server.
type KnotRemote struct {
	ID        string   `json:"id" doc:"What the configuration calls it"`
	Addresses []string `json:"addresses" doc:"Its addresses, as address or address@port"`
	Key       string   `json:"key,omitempty" doc:"The key messages to it are signed with"`
}

// KnotACL allows what other servers may do.
type KnotACL struct {
	ID        string   `json:"id" doc:"What the configuration calls it"`
	Addresses []string `json:"addresses" doc:"The addresses or networks it allows"`
	Key       string   `json:"key,omitempty" doc:"The key their messages must be signed with"`
	Actions   []string `json:"actions" doc:"What they may do: transfer or notify"`
}

// KnotPolicy is a DNSSEC signing policy.
type KnotPolicy struct {
	ID          string `json:"id" doc:"What the configuration calls it"`
	Algorithm   string `json:"algorithm" doc:"The signing algorithm"`
	NSEC3       bool   `json:"nsec3,omitempty" doc:"Whether names are denied with NSEC3"`
	KSKLifetime string `json:"kskLifetime" doc:"How long a key-signing key lives, such as 365d; 0 for until rolled over by hand"`
	ZSKLifetime string `json:"zskLifetime" doc:"How long a zone-signing key lives, such as 90d"`
	Submission  string `json:"submission,omitempty" doc:"The submission whose parents are checked for a new key's DS record"`
}

// KnotSubmission checks parents for DS records.
type KnotSubmission struct {
	ID            string   `json:"id" doc:"What the configuration calls it"`
	Parents       []string `json:"parents" doc:"The remotes asked for the parent zone's DS records"`
	CheckInterval string   `json:"checkInterval" doc:"How often they are asked, such as 1h"`
}

// KnotTemplate is the settings of zones a catalog zone lists.
type KnotTemplate struct {
	ID      string   `json:"id" doc:"What the configuration calls it"`
	Masters []string `json:"masters" doc:"The remotes the zones are copied from"`
	ACLs    []string `json:"acls,omitempty" doc:"The ACLs that apply to the zones"`
}

// KnotZone is a zone Knot DNS serves.
type KnotZone struct {
	Domain string `json:"domain" doc:"The zone's name"`
	// File is empty for zones copied from a primary, which Knot DNS keeps
	// in its own storage.
	File    string   `json:"file,omitempty" doc:"The zone's file"`
	Policy  string   `json:"policy,omitempty" doc:"The DNSSEC policy it is signed with; unsigned when empty"`
	Notify  []string `json:"notify,omitempty" doc:"The remotes told when it changes"`
	ACLs    []string `json:"acls,omitempty" doc:"The ACLs that apply to it"`
	Masters []string `json:"masters,omitempty" doc:"For a zone copied from a primary, the remotes it is copied from"`
	// CatalogRole is generate for the catalog this server makes, member
	// for the zones it lists, and interpret for a catalog a secondary
	// reads.
	CatalogRole     string `json:"catalogRole,omitempty" doc:"generate, member or interpret, for catalog zones"`
	CatalogZone     string `json:"catalogZone,omitempty" doc:"For a member zone, the catalog that lists it"`
	CatalogTemplate string `json:"catalogTemplate,omitempty" doc:"For a catalog this server reads, the template of the zones it lists"`
}

var (
	knotIDPattern       = lazyregexp.New(`^[a-z0-9][a-z0-9.-]{0,62}$`)
	knotLifetimePattern = lazyregexp.New(`^(0|[1-9][0-9]{0,4}[dhms])$`)
	dnssecAlgorithms    = []string{"ecdsap256sha256", "ecdsap384sha384", "ed25519", "ed448", "rsasha256", "rsasha512"}
)

// knotAddress checks an address, with a port when port is true, and a
// network when networks is.
func knotAddress(s string, networks bool) error {
	host, port, hasPort := strings.Cut(s, "@")
	if hasPort {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%q has no valid port", s)
		}
	}
	if _, ok := parseAddress(host, networks && !hasPort); !ok {
		return fmt.Errorf("%q isn't an address", s)
	}
	return nil
}

// Validate checks every value before the agent writes it, so the file
// only holds what Racksail means it to.
func (c KnotConfig) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	ids := map[string]map[string]bool{"key": {}, "remote": {}, "acl": {}, "policy": {}, "template": {}}
	declare := func(kind, id string) {
		switch {
		case !knotIDPattern.MatchString(id):
			bad("%s %q isn't a valid name", kind, id)
		case ids[kind][id]:
			bad("%s %s is declared twice", kind, id)
		}
		ids[kind][id] = true
	}
	refer := func(kind, id, from string) {
		if !ids[kind][id] {
			bad("%s refers to the %s %s, which isn't declared", from, kind, id)
		}
	}
	if len(c.Listen) == 0 {
		bad("Knot DNS needs an address to answer on")
	}
	for _, l := range c.Listen {
		if err := knotAddress(l, false); err != nil {
			errs = append(errs, err)
		}
	}
	for _, k := range c.Keys {
		// A key's ID is its name in transfers, so it follows the rules of
		// TSIG key names rather than the other IDs'.
		switch {
		case !validKeyName(k.ID):
			bad("key %q isn't a valid name", k.ID)
		case ids["key"][k.ID]:
			bad("key %s is declared twice", k.ID)
		}
		ids["key"][k.ID] = true
		if !slices.Contains(algorithms, k.Algorithm) {
			bad("key %s has the algorithm %q", k.ID, k.Algorithm)
		}
		if !validKeySecret(k.Secret) {
			bad("key %s needs at least 16 bytes in base64", k.ID)
		}
	}
	for _, r := range c.Remotes {
		declare("remote", r.ID)
		if len(r.Addresses) == 0 {
			bad("remote %s has no address", r.ID)
		}
		for _, a := range r.Addresses {
			if err := knotAddress(a, false); err != nil {
				errs = append(errs, err)
			}
		}
		if r.Key != "" {
			refer("key", r.Key, "remote "+r.ID)
		}
	}
	for _, a := range c.ACLs {
		declare("acl", a.ID)
		if len(a.Addresses) == 0 {
			bad("acl %s has no address", a.ID)
		}
		for _, addr := range a.Addresses {
			if err := knotAddress(addr, true); err != nil {
				errs = append(errs, err)
			}
		}
		if a.Key != "" {
			refer("key", a.Key, "acl "+a.ID)
		}
		for _, act := range a.Actions {
			if act != "transfer" && act != "notify" {
				bad("acl %s allows %q", a.ID, act)
			}
		}
	}
	if s := c.Submission; s != nil {
		if !knotIDPattern.MatchString(s.ID) || !knotLifetimePattern.MatchString(s.CheckInterval) || s.CheckInterval == "0" {
			bad("the submission %q isn't valid", s.ID)
		}
		for _, p := range s.Parents {
			refer("remote", p, "the submission")
		}
	}
	for _, p := range c.Policies {
		declare("policy", p.ID)
		if !slices.Contains(dnssecAlgorithms, p.Algorithm) {
			bad("policy %s has the algorithm %q", p.ID, p.Algorithm)
		}
		if !knotLifetimePattern.MatchString(p.KSKLifetime) || !knotLifetimePattern.MatchString(p.ZSKLifetime) {
			bad("policy %s has a lifetime that isn't a number of days, hours, minutes or seconds", p.ID)
		}
		if p.Submission != "" && (c.Submission == nil || c.Submission.ID != p.Submission) {
			bad("policy %s refers to the submission %s, which isn't declared", p.ID, p.Submission)
		}
	}
	for _, t := range c.Templates {
		declare("template", t.ID)
		if t.ID == "default" {
			bad("the default template is Racksail's own")
		}
		for _, m := range t.Masters {
			refer("remote", m, "template "+t.ID)
		}
		for _, a := range t.ACLs {
			refer("acl", a, "template "+t.ID)
		}
	}
	seen := map[string]bool{}
	for _, z := range c.Zones {
		switch {
		case !validZoneName(z.Domain) && z.Domain != CatalogZone:
			bad("%q isn't a zone's name", z.Domain)
		case seen[z.Domain]:
			bad("the zone %s is listed twice", z.Domain)
		}
		seen[z.Domain] = true
		if z.File != "" && z.File != zoneFilePath(z.Domain) {
			bad("the zone %s has its file somewhere else than %s", z.Domain, KnotZonesDir)
		}
		if z.Policy != "" {
			refer("policy", z.Policy, "zone "+z.Domain)
		}
		for _, n := range z.Notify {
			refer("remote", n, "zone "+z.Domain)
		}
		for _, m := range z.Masters {
			refer("remote", m, "zone "+z.Domain)
		}
		for _, a := range z.ACLs {
			refer("acl", a, "zone "+z.Domain)
		}
		switch z.CatalogRole {
		case "", "generate":
		case "member":
			if z.CatalogZone == "" {
				bad("the zone %s is a catalog member without its catalog", z.Domain)
			}
		case "interpret":
			if z.CatalogTemplate == "" {
				bad("the catalog %s has no template for its zones", z.Domain)
			} else {
				refer("template", z.CatalogTemplate, "catalog "+z.Domain)
			}
		default:
			bad("the zone %s has the catalog role %q", z.Domain, z.CatalogRole)
		}
		if z.File == "" && len(z.Masters) == 0 && z.CatalogRole != "generate" {
			bad("the zone %s has neither a file nor a primary", z.Domain)
		}
	}
	return errors.Join(errs...)
}

// zoneFilePath is where a zone's file is.
func zoneFilePath(zone string) string { return KnotZonesDir + "/" + zone + ".zone" }

// list writes a YAML flow sequence, as knot.conf has them.
func list(items []string) string {
	return "[ " + strings.Join(items, ", ") + " ]"
}

// Render writes knot.conf. The same configuration always gives the same
// bytes.
func (c KnotConfig) Render() []byte {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	w("# Knot DNS, configured by Racksail from the server's DNS settings.\n")
	w("# Changes made here are replaced.\n\n")
	w("server:\n    rundir: \"/run/knot\"\n    user: knot:knot\n    listen: %s\n", list(c.Listen))
	w("    identity: \"\"\n    version: \"\"\n\n")
	w("log:\n  - target: syslog\n    any: info\n\n")
	w("database:\n    storage: %q\n\n", KnotStorage)
	if len(c.Keys) > 0 {
		w("key:\n")
		for _, k := range c.Keys {
			w("  - id: %s\n    algorithm: %s\n    secret: %s\n", k.ID, k.Algorithm, k.Secret)
		}
		w("\n")
	}
	if len(c.Remotes) > 0 {
		w("remote:\n")
		for _, r := range c.Remotes {
			w("  - id: %s\n    address: %s\n", r.ID, list(r.Addresses))
			if r.Key != "" {
				w("    key: %s\n", r.Key)
			}
		}
		w("\n")
	}
	if len(c.ACLs) > 0 {
		w("acl:\n")
		for _, a := range c.ACLs {
			w("  - id: %s\n    address: %s\n", a.ID, list(a.Addresses))
			if a.Key != "" {
				w("    key: %s\n", a.Key)
			}
			w("    action: %s\n", list(a.Actions))
		}
		w("\n")
	}
	if s := c.Submission; s != nil {
		w("submission:\n  - id: %s\n    parent: %s\n    check-interval: %s\n\n", s.ID, list(s.Parents), s.CheckInterval)
	}
	if len(c.Policies) > 0 {
		w("policy:\n")
		for _, p := range c.Policies {
			nsec3 := "off"
			if p.NSEC3 {
				nsec3 = "on"
			}
			w("  - id: %s\n    algorithm: %s\n    ksk-lifetime: %s\n    zsk-lifetime: %s\n    nsec3: %s\n", p.ID, p.Algorithm, p.KSKLifetime, p.ZSKLifetime, nsec3)
			if p.NSEC3 {
				w("    nsec3-iterations: 0\n    nsec3-salt-length: 0\n")
			}
			w("    cds-cdnskey-publish: always\n")
			if p.Submission != "" {
				w("    ksk-submission: %s\n", p.Submission)
			}
		}
		w("\n")
	}
	w("template:\n")
	w("  - id: default\n    storage: %q\n    zonefile-sync: -1\n    zonefile-load: difference-no-serial\n", KnotStorage)
	w("    journal-content: all\n    serial-policy: dateserial\n    semantic-checks: on\n    global-module: mod-stats\n")
	for _, t := range c.Templates {
		w("  - id: %s\n    storage: %q\n    master: %s\n", t.ID, KnotStorage, list(t.Masters))
		if len(t.ACLs) > 0 {
			w("    acl: %s\n", list(t.ACLs))
		}
		w("    zonefile-sync: -1\n    zonefile-load: none\n    journal-content: all\n")
	}
	if len(c.Zones) > 0 {
		w("\nzone:\n")
		for _, z := range c.Zones {
			w("  - domain: %s\n", z.Domain)
			if z.File != "" {
				w("    file: %q\n", z.File)
			}
			if len(z.Masters) > 0 {
				w("    master: %s\n    zonefile-load: none\n", list(z.Masters))
			}
			if z.Policy != "" {
				w("    dnssec-signing: on\n    dnssec-policy: %s\n", z.Policy)
			}
			if len(z.Notify) > 0 {
				w("    notify: %s\n", list(z.Notify))
			}
			if len(z.ACLs) > 0 {
				w("    acl: %s\n", list(z.ACLs))
			}
			switch z.CatalogRole {
			case "generate":
				w("    catalog-role: generate\n")
			case "member":
				w("    catalog-role: member\n    catalog-zone: %s\n", z.CatalogZone)
			case "interpret":
				w("    catalog-role: interpret\n    catalog-template: %s\n", z.CatalogTemplate)
			}
		}
	}
	return []byte(b.String())
}

// serverSection returns the part of a rendered configuration Knot DNS
// only reads when it starts, so a change there needs a restart rather
// than a reload.
func serverSection(conf []byte) string {
	s := string(conf)
	start := strings.Index(s, "\nserver:\n")
	if start < 0 {
		return ""
	}
	rest := s[start+1:]
	if end := strings.Index(rest, "\n\n"); end >= 0 {
		return rest[:end]
	}
	return rest
}

// lifetime writes days as a Knot lifetime.
func lifetime(days int) string {
	if days <= 0 {
		return "0"
	}
	return strconv.Itoa(days) + "d"
}

// policyID names a signing policy by what it does, so zones that sign the
// same way share one.
func policyID(algorithm string, nsec3 bool, ksk, zsk int) string {
	id := algorithm
	if nsec3 {
		id += "-nsec3"
	}
	return fmt.Sprintf("%s-ksk%s-zsk%s", id, lifetime(ksk), lifetime(zsk))
}

// knotID names a remote, ACL or template after what it belongs to. The
// readable part is cut short, and a hash of the whole name keeps two long
// names that start alike apart; the result leaves room for the numbered
// suffixes of remotes and is always a valid name, whatever the name.
func knotID(prefix, name string) string {
	readable := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, strings.ToLower(name))
	if len(readable) > 32 {
		readable = readable[:32]
	}
	readable = strings.Trim(readable, ".-")
	sum := sha256.Sum256([]byte(name))
	id := prefix + "-"
	if readable != "" {
		id += readable + "-"
	}
	return id + hex.EncodeToString(sum[:5])
}

// validKeyName reports whether name can be a TSIG key's name: a domain
// name, which is also how Knot DNS refers to the key.
func validKeyName(name string) bool {
	return keyNamePattern.MatchString(name) && !strings.HasSuffix(name, ".") && !strings.Contains(name, "..")
}

// validKeySecret reports whether a TSIG key is one Knot DNS takes: at
// least 16 bytes, in base64.
func validKeySecret(secret string) bool {
	raw, err := base64.StdEncoding.DecodeString(secret)
	return err == nil && len(raw) >= 16
}

// withPort adds the DNS port to an address for remotes.
func withPort(addr string) string {
	if strings.Contains(addr, "@") {
		return addr
	}
	return addr + "@53"
}

// plainAddresses keeps the single addresses of a list of addresses and
// networks, which notify messages can be sent to.
func plainAddresses(list []string) []string {
	var out []string
	for _, s := range list {
		if a, err := netip.ParseAddr(s); err == nil {
			out = append(out, a.String())
		}
	}
	return out
}
