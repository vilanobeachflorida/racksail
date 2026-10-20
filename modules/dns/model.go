package dns

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Everything a plan needs is read from the store, or from the state a
// change set leaves, through a store.Reader, so plans stay pure.

// Defaults of zones that don't set their own, and of the server when its
// DNS settings don't either.
const (
	defaultTTL       = 3600
	defaultRefresh   = 3600
	defaultRetry     = 600
	defaultExpire    = 1209600
	defaultMinimum   = 3600
	defaultAlgorithm = "ecdsap256sha256"
	defaultZSKDays   = 90
)

// listAll reads every resource a query matches, page by page.
func listAll(ctx context.Context, rd store.Reader, q store.Query) ([]*store.Resource, error) {
	q.Limit = store.MaxLimit
	var out []*store.Resource
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.Next == "" {
			return out, nil
		}
		q.Cursor = page.Next
	}
}

func listTyped[S, T any](ctx context.Context, rd store.Reader, kind *store.KindOf[S, T], q store.Query) ([]*store.Object[S, T], error) {
	q.Kind = kind.Name()
	res, err := listAll(ctx, rd, q)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Object[S, T], 0, len(res))
	for _, r := range res {
		obj, err := kind.Decode(r)
		if err != nil {
			return nil, err
		}
		out = append(out, obj)
	}
	return out, nil
}

// zoneRecords lists a zone's records, leaving out those being deleted.
func zoneRecords(ctx context.Context, rd store.Reader, zone store.ID) ([]*store.Object[RecordSpec, RecordStatus], error) {
	return listTyped(ctx, rd, Record, store.Query{Index: map[string]string{"zone": string(zone)}})
}

// allZones lists every zone, leaving out those being deleted.
func allZones(ctx context.Context, rd store.Reader) ([]*store.Object[ZoneSpec, ZoneStatus], error) {
	return listTyped(ctx, rd, Zone, store.Query{})
}

// zoneByName finds a zone by its name.
func zoneByName(ctx context.Context, rd store.Reader, name string) (*store.Object[ZoneSpec, ZoneStatus], error) {
	zones, _, err := Zone.List(ctx, rd, store.Query{Index: map[string]string{"name": name}, Limit: 1})
	if err != nil || len(zones) == 0 {
		return nil, err
	}
	return zones[0], nil
}

// servingZone returns the longest zone that is name or one of its parents.
func servingZone(ctx context.Context, rd store.Reader, name string) (*store.Object[ZoneSpec, ZoneStatus], error) {
	for n := name; strings.Contains(n, "."); n = parentZone(n) {
		z, err := zoneByName(ctx, rd, n)
		if err != nil {
			return nil, err
		}
		if z != nil {
			return z, nil
		}
	}
	return nil, nil
}

// zoneFor returns the zone a fully qualified name is in, with the name it
// has there: the classless zone of a block that holds the address an
// IPv4 reverse name stands for, or else the longest zone that is the name
// or one of its parents. The zone is nil when this server serves none.
func zoneFor(ctx context.Context, rd store.Reader, name string) (*store.Object[ZoneSpec, ZoneStatus], string, error) {
	if addr, ok := reverseAddress(name); ok {
		zones, err := allZones(ctx, rd)
		if err != nil {
			return nil, "", err
		}
		for _, z := range zones {
			if block, err := ParseClassless(z.Spec.Block); err == nil && block.Contains(addr) {
				rel, _ := relativeName(classlessName(addr, z.Spec.Name), z.Spec.Name)
				return z, rel, nil
			}
		}
	}
	z, err := servingZone(ctx, rd, name)
	if err != nil || z == nil {
		return nil, "", err
	}
	rel, _ := relativeName(name, z.Spec.Name)
	return z, rel, nil
}

// settingsOf returns the server's DNS settings; the zero value when none
// were saved, which means every default.
func settingsOf(ctx context.Context, rd store.Reader) (SettingsSpec, error) {
	scope := store.ServerScope()
	list, _, err := Settings.List(ctx, rd, store.Query{Scope: &scope, Limit: 1})
	if err != nil || len(list) == 0 {
		return SettingsSpec{}, err
	}
	return list[0].Spec, nil
}

func (s SettingsSpec) ttl() uint32 {
	if s.TTL > 0 {
		return s.TTL
	}
	return defaultTTL
}

// templateValues fill a template's placeholders.
type templateValues struct {
	IPv4, IPv6, Zone, Hostname string
}

var placeholders = []string{"{ipv4}", "{ipv6}", "{zone}", "{hostname}"}

// expandTemplate fills a value's placeholders.
func expandTemplate(value string, v templateValues) string {
	return strings.NewReplacer("{ipv4}", v.IPv4, "{ipv6}", v.IPv6, "{zone}", v.Zone, "{hostname}", v.Hostname).Replace(value)
}

// lacks reports whether a value has a placeholder with nothing to fill it.
func lacks(value string, v templateValues) bool {
	have := map[string]string{"{ipv4}": v.IPv4, "{ipv6}": v.IPv6, "{zone}": v.Zone, "{hostname}": v.Hostname}
	for _, p := range placeholders {
		if strings.Contains(value, p) && have[p] == "" {
			return true
		}
	}
	return false
}

// DefaultTemplate is what new zones get when the settings don't say
// otherwise: the zone's addresses, and www pointing at them.
var DefaultTemplate = []TemplateRecord{
	{Name: Apex, Type: TypeA, Value: "{ipv4}"},
	{Name: Apex, Type: TypeAAAA, Value: "{ipv6}"},
	{Name: "www", Type: TypeCNAME, Value: "{zone}"},
}

// environment is what plans know of the server beyond the store.
type environment struct {
	settings SettingsSpec
	// hostname is the server's fully qualified name.
	hostname string
	// addresses are the server's, as the network module keeps them.
	addresses []capabilities.NetworkAddress
}

// baseDomain is the domain of the server's own name, which its default
// name servers are named in: example.com for server.example.com.
func (e environment) baseDomain() string {
	labels := strings.Split(e.hostname, ".")
	switch {
	case len(labels) >= 3:
		return strings.Join(labels[1:], ".")
	case len(labels) == 2:
		return e.hostname
	}
	return ""
}

// nameserverAddresses are the addresses name servers get unless they're
// given their own: those for name servers, or the shared ones.
func (e environment) nameserverAddresses() []string {
	for _, role := range []capabilities.AddressRole{capabilities.AddressNameserver, capabilities.AddressShared} {
		var out []string
		for _, a := range e.addresses {
			if a.Role == role {
				out = append(out, a.Reached().String())
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

// listen are where Knot DNS answers: the settings', or every address of
// the server; nil when neither says.
func (e environment) listen() []string {
	if len(e.settings.Listen) > 0 {
		return slices.Clone(e.settings.Listen)
	}
	var out []string
	for _, a := range e.addresses {
		if ip := a.IP.String(); a.IP.IsValid() && !slices.Contains(out, ip) {
			out = append(out, ip)
		}
	}
	sort.Strings(out)
	return out
}

// resolverRuns says whether the local resolver runs: it takes port 53 on
// the loopback addresses, so Knot DNS has to answer on the server's
// addresses alone, which have to be known.
func (e environment) resolverRuns() bool {
	return !e.settings.Resolver.Disabled && len(e.listen()) > 0
}

// resolverOn says whether the local resolver runs on a server. The
// settings and the network module's addresses are those of the panel's own
// server, so another server of the cluster, such as one a cluster
// secondary is placed on, only answers for zones.
func (e environment) resolverOn(server store.ID) bool {
	return server == "" && e.resolverRuns()
}

// listenOn are where Knot DNS answers on a server: the panel's own as the
// settings and addresses say; another server of the cluster on the
// addresses of the cluster secondary placed there, which are its own, or
// on every address when there is none. Nil means every address.
func (e environment) listenOn(server store.ID, secondaries []*store.Object[SecondarySpec, SecondaryStatus]) []string {
	if server == "" {
		return e.listen()
	}
	var out []string
	for _, s := range secondaries {
		if s.Server == server && s.Spec.Type == SecondaryCluster {
			out = appendNew(out, plainAddresses(s.Spec.Addresses)...)
		}
	}
	sort.Strings(out)
	return out
}

// parents are the servers Knot DNS asks whether a parent zone has a new
// key's DS record: the local resolver while it runs on the server, the
// resolvers the settings forward to, or else a public validating resolver.
func (e environment) parents(server store.ID) []string {
	if e.resolverOn(server) {
		return []string{"127.0.0.1@53"}
	}
	if f := e.settings.Resolver.Forwarders; len(f) > 0 {
		out := make([]string, len(f))
		for i, a := range f {
			out[i] = withPort(a)
		}
		return out
	}
	return []string{"9.9.9.9@53", "149.112.112.112@53"}
}

// templateFor returns the placeholder values for a zone.
func (e environment) templateFor(zone string, addrs []capabilities.NetworkAddress) templateValues {
	v := templateValues{Zone: zone, Hostname: e.hostname}
	for _, a := range addrs {
		ip := a.Reached()
		switch {
		case ip.Is4() && v.IPv4 == "":
			v.IPv4 = ip.String()
		case ip.Is6() && v.IPv6 == "":
			v.IPv6 = ip.String()
		}
	}
	return v
}

// environment reads what plans know of the server.
func (m *Module) environment(ctx context.Context, rd store.Reader, facts system.MachineFacts) (environment, error) {
	settings, err := settingsOf(ctx, rd)
	if err != nil {
		return environment{}, err
	}
	env := environment{settings: settings, hostname: cleanName(facts.FQDN)}
	if env.hostname == "" {
		env.hostname = cleanName(facts.Hostname)
	}
	if addrs, err := capabilities.Addresses.Get(m.capabilities()); err == nil {
		list, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{})
		if err != nil {
			return environment{}, err
		}
		env.addresses = list
	}
	return env, nil
}

// nsSet is the name servers a zone names, with the addresses they have.
type nsSet struct {
	hosts   []NameserverHost
	contact string
}

func (s nsSet) names() []string {
	out := make([]string, len(s.hosts))
	for i, h := range s.hosts {
		out[i] = h.Name
	}
	return out
}

// nameserverSet reads the set of name servers at a scope, if one was saved.
func nameserverSet(ctx context.Context, rd store.Reader, scope store.Scope) (*NameserversSpec, error) {
	list, _, err := Nameservers.List(ctx, rd, store.Query{Scope: &scope, Limit: 1})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0].Spec, nil
}

// resellerOf returns the reseller an account belongs to, if any.
func resellerOf(ctx context.Context, rd store.Reader, scope store.Scope) store.ID {
	if scope.Level != store.ScopeAccount {
		if scope.Level == store.ScopeReseller {
			return scope.ID
		}
		return ""
	}
	a, err := account.Kind.Get(ctx, rd, scope.ID)
	if err != nil {
		return ""
	}
	return a.Spec.Reseller
}

// nameserversFor works out the name servers a zone names: its own, its
// reseller's vanity ones, the server's, or names in the server's domain,
// each with its addresses.
func nameserversFor(ctx context.Context, rd store.Reader, scope store.Scope, own []string, zone string, env environment) (nsSet, error) {
	var base *NameserversSpec
	if r := resellerOf(ctx, rd, scope); r != "" {
		set, err := nameserverSet(ctx, rd, store.ResellerScope(r))
		if err != nil {
			return nsSet{}, err
		}
		base = set
	}
	server, err := nameserverSet(ctx, rd, store.ServerScope())
	if err != nil {
		return nsSet{}, err
	}
	if base == nil {
		base = server
	}
	var set nsSet
	if base != nil {
		set.hosts, set.contact = slices.Clone(base.Hosts), base.Contact
	} else {
		domain := env.baseDomain()
		if domain == "" {
			domain = zone
		}
		set.hosts = []NameserverHost{{Name: "ns1." + domain}, {Name: "ns2." + domain}}
	}
	defaults := env.nameserverAddresses()
	known := map[string][]string{}
	for _, list := range []*NameserversSpec{base, server} {
		if list == nil {
			continue
		}
		for _, h := range list.Hosts {
			if _, ok := known[h.Name]; !ok {
				known[h.Name] = h.Addresses
			}
		}
	}
	for i, h := range set.hosts {
		if len(h.Addresses) == 0 {
			set.hosts[i].Addresses = defaults
		}
	}
	if len(own) > 0 {
		set.hosts = nil
		for _, name := range own {
			addrs, ok := known[name]
			if ok && len(addrs) == 0 {
				addrs = defaults
			}
			set.hosts = append(set.hosts, NameserverHost{Name: name, Addresses: addrs})
		}
	}
	return set, nil
}

// contactFor is the SOA contact of a zone.
func contactFor(spec ZoneSpec, ns nsSet, env environment) string {
	switch {
	case spec.Contact != "":
		return spec.Contact
	case ns.contact != "":
		return ns.contact
	case env.settings.Contact != "":
		return env.settings.Contact
	case env.baseDomain() != "":
		return "hostmaster@" + env.baseDomain()
	}
	return "hostmaster@" + spec.Name
}

// secondariesOf lists the secondaries that copy a zone.
func secondariesOf(ctx context.Context, rd store.Reader, zone store.ID) ([]*store.Object[SecondarySpec, SecondaryStatus], error) {
	all, err := listTyped(ctx, rd, Secondary, store.Query{})
	if err != nil {
		return nil, err
	}
	var out []*store.Object[SecondarySpec, SecondaryStatus]
	for _, s := range all {
		if len(s.Spec.Zones) == 0 || slices.Contains(s.Spec.Zones, zone) {
			out = append(out, s)
		}
	}
	return out, nil
}

// built is a zone's file with what the status reports of it.
type built struct {
	zone store.ID
	file ZoneFile
	// stamps are the records the file was built from, for the ledger.
	stamps      map[store.ID]string
	nameservers []string
	glue        []GlueHost
	records     int
	patch       *hooks.PatchResult
}

// buildZone works out a primary zone's file from the store.
func (m *Module) buildZone(ctx context.Context, rd store.Reader, z *store.Object[ZoneSpec, ZoneStatus], env environment) (*built, error) {
	spec := z.Spec
	ns, err := nameserversFor(ctx, rd, z.Scope, spec.Nameservers, spec.Name, env)
	if err != nil {
		return nil, err
	}
	names := ns.names()
	secs, err := secondariesOf(ctx, rd, z.ID)
	if err != nil {
		return nil, err
	}
	for _, list := range [][]string{spec.Transfers.Nameservers} {
		names = appendNew(names, list...)
	}
	for _, s := range secs {
		names = appendNew(names, s.Spec.Nameservers...)
	}
	ttl := spec.TTL
	if ttl == 0 {
		ttl = env.settings.ttl()
	}
	soa := SOA{
		Primary: names[0], Contact: contactFor(spec, ns, env),
		Refresh: or(spec.SOA.Refresh, defaultRefresh), Retry: or(spec.SOA.Retry, defaultRetry),
		Expire: or(spec.SOA.Expire, defaultExpire), Minimum: or(spec.SOA.Minimum, defaultMinimum),
	}
	records, err := zoneRecords(ctx, rd, z.ID)
	if err != nil {
		return nil, err
	}
	b := &built{zone: z.ID, file: ZoneFile{Name: spec.Name, TTL: ttl, SOA: soa, Nameservers: names}, nameservers: names, records: len(records)}
	b.stamps = make(map[store.ID]string, len(records))
	addressed := map[string]bool{}
	for _, r := range records {
		b.stamps[r.ID] = recordStamp(r)
		value, err := NormalizeValue(r.Spec.Type, r.Spec.Value)
		if err != nil || r.Scope != z.Scope {
			continue
		}
		b.file.Records = append(b.file.Records, FileRecord{Name: r.Spec.Name, Type: r.Spec.Type, TTL: r.Spec.TTL, Value: value, Addresses: r.Status.Addresses})
		if r.Spec.Type == TypeA || r.Spec.Type == TypeAAAA {
			addressed[r.Spec.Name] = true
		}
	}
	// Name servers inside the zone get their addresses here, and need host
	// records at the registrar.
	for _, h := range ns.hosts {
		rel, ok := relativeName(h.Name, spec.Name)
		if !ok || len(h.Addresses) == 0 {
			continue
		}
		b.glue = append(b.glue, GlueHost(h))
		if addressed[rel] {
			continue
		}
		for _, a := range h.Addresses {
			b.file.Records = append(b.file.Records, addressRecord(rel, a, "name server "+h.Name))
		}
		addressed[rel] = true
	}
	if err := m.delegate(ctx, rd, z, b, env); err != nil {
		return nil, err
	}
	if err := m.patchZone(ctx, b); err != nil {
		return nil, err
	}
	return b, nil
}

func addressRecord(name, addr, comment string) FileRecord {
	t := TypeA
	if strings.Contains(addr, ":") {
		t = TypeAAAA
	}
	return FileRecord{Name: name, Type: t, Value: addr, Comment: comment}
}

// delegate adds the NS, DS and glue records of zones this server serves
// below a zone, unless the zone has NS records of its own there.
func (m *Module) delegate(ctx context.Context, rd store.Reader, parent *store.Object[ZoneSpec, ZoneStatus], b *built, env environment) error {
	zones, err := allZones(ctx, rd)
	if err != nil {
		return err
	}
	hosted := map[string]bool{}
	for _, z := range zones {
		hosted[z.Spec.Name] = true
	}
	for _, child := range zones {
		name := child.Spec.Name
		if name == parent.Spec.Name || !inZone(name, parent.Spec.Name) || child.Spec.mode() != ModePrimary {
			continue
		}
		// Only the nearest zone above delegates.
		between := false
		for p := parentZone(name); p != parent.Spec.Name && p != ""; p = parentZone(p) {
			between = between || hosted[p]
		}
		rel, _ := relativeName(name, parent.Spec.Name)
		// A CNAME there keeps the name: NS records can't share it, and
		// Knot DNS would refuse the whole file.
		if between || slices.ContainsFunc(b.file.Records, func(r FileRecord) bool {
			return r.Name == rel && (r.Type == TypeNS || r.Type == TypeCNAME)
		}) {
			continue
		}
		ns, err := nameserversFor(ctx, rd, child.Scope, child.Spec.Nameservers, name, env)
		if err != nil {
			return err
		}
		for _, h := range ns.hosts {
			b.file.Records = append(b.file.Records, FileRecord{Name: rel, Type: TypeNS, Value: h.Name, Comment: "delegation to " + name + ", served here"})
			if glueRel, ok := relativeName(h.Name, parent.Spec.Name); ok && inZone(h.Name, name) {
				for _, a := range h.Addresses {
					b.file.Records = append(b.file.Records, addressRecord(glueRel, a, "glue of "+h.Name))
				}
			}
		}
		if s := child.Status.DNSSEC; s != nil && s.Signed {
			for _, ds := range s.DS {
				b.file.Records = append(b.file.Records, FileRecord{Name: rel, Type: TypeDS, Value: ds})
			}
		}
		// The /24's zone points the reverse name of each address of a
		// classless block at its name in the block's own zone, unless a
		// record there says otherwise.
		if block, err := ParseClassless(child.Spec.Block); err == nil && octetZone(block.Addr()) == parent.Spec.Name {
			comment := "classless delegation of " + block.String() + " to " + name
			for a := block.Addr(); a.IsValid() && block.Contains(a); a = a.Next() {
				octet := strconv.Itoa(int(a.As4()[3]))
				if slices.ContainsFunc(b.file.Records, func(r FileRecord) bool { return r.Name == octet }) {
					continue
				}
				b.file.Records = append(b.file.Records, FileRecord{Name: octet, Type: TypeCNAME, Value: classlessName(a, name), Comment: comment})
				comment = ""
			}
		}
	}
	return nil
}

// zoneDoc is the document system.knot.zone hooks patch.
type zoneDoc struct {
	TTL     uint32       `json:"ttl"`
	Records []FileRecord `json:"records"`
}

// patchZone offers a zone's records to the system.knot.zone hooks, which
// may add, change or remove records before the zone is signed.
func (m *Module) patchZone(ctx context.Context, b *built) error {
	runner := m.hooks()
	if runner == nil || len(runner.Registry.For(pointZone, hooks.System)) == 0 {
		return nil
	}
	doc, err := toMap(zoneDoc{TTL: b.file.TTL, Records: b.file.Records})
	if err != nil {
		return err
	}
	doc["zone"] = b.file.Name
	pr, err := runner.PatchConfig(ctx, "knot", "zone", doc)
	if err != nil {
		return err
	}
	var patched zoneDoc
	if err := fromMap(pr.Config, &patched); err != nil {
		return err
	}
	b.file.TTL, b.file.Records, b.patch = patched.TTL, patched.Records, pr
	return nil
}

// checkZoneDoc is system.knot.zone's own check: every field of every
// record a hook leaves is valid, since each ends up in the zone's file,
// and the zone's records pass the linter's errors.
func checkZoneDoc(ctx context.Context, doc map[string]any) error {
	var z zoneDoc
	if err := fromMap(doc, &z); err != nil {
		return err
	}
	if z.TTL == 0 || z.TTL > maxTTL {
		return fmt.Errorf("the zone's TTL %d isn't between 1 and %d seconds", z.TTL, maxTTL)
	}
	name, _ := doc["zone"].(string)
	var list []LintRecord
	for i, r := range z.Records {
		if err := checkFileRecord(r); err != nil {
			return fmt.Errorf("record %d: %w", i, err)
		}
		if r.Type == TypeALIAS {
			continue
		}
		list = append(list, LintRecord{Key: fmt.Sprint(i), Name: r.Name, Type: r.Type, TTL: r.TTL, Value: r.Value})
	}
	for _, f := range Lint(LintZone{Name: name}, list) {
		if f.Severity == SeverityError && f.Code != "duplicate" {
			return errors.New(f.Message)
		}
	}
	return nil
}

func toMap(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(raw, &out)
}

func fromMap(m map[string]any, v any) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

func appendNew(list []string, items ...string) []string {
	for _, it := range items {
		if !slices.Contains(list, it) {
			list = append(list, it)
		}
	}
	return list
}

func or(v, def uint32) uint32 {
	if v == 0 {
		return def
	}
	return v
}

// keyFor resolves a transfer key's secret.
func keyFor(ctx context.Context, sr secrets.Reader, ref string) (string, error) {
	if sr == nil {
		return "", errors.New("the transfer key can't be read here")
	}
	v, err := sr.Get(ctx, secrets.Ref(ref))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(v)), nil
}

// transferKey is the TSIG key a zone or secondary signs its transfers
// with.
type transferKey struct {
	owner     store.ID
	created   time.Time
	field     string
	name      string
	algorithm string
	ref       string
}

// declareKeys adds the keys transfers are signed with and returns the
// name each zone or secondary signs with. Knot DNS signs with a key's ID
// as the key's name, so the ID is the name the other server knows, and a
// name holds one key on a server: whoever has used it the longest keeps
// it, and the resource being changed, current, never takes it from
// another, so its change is the one refused. A key that can't be used is
// a problem of its own zone or secondary alone, whose transfers are left
// out of the configuration.
func (c *KnotConfig) declareKeys(ctx context.Context, sr secrets.Reader, users []transferKey, current store.ID, problems map[store.ID]error) map[store.ID]string {
	// The resource being changed comes last, and before it what a change
	// is about to create, which has no time yet.
	slices.SortStableFunc(users, func(a, b transferKey) int {
		if (a.owner == current) != (b.owner == current) {
			return cmp.Compare(btoi(a.owner == current), btoi(b.owner == current))
		}
		if a.created.IsZero() != b.created.IsZero() {
			return cmp.Compare(btoi(a.created.IsZero()), btoi(b.created.IsZero()))
		}
		return cmp.Or(a.created.Compare(b.created), cmp.Compare(a.owner, b.owner))
	})
	held := map[string]KnotKey{}
	names := map[store.ID]string{}
	for _, u := range users {
		if !validKeyName(u.name) {
			problems[u.owner] = keyProblem(u.field+"tsigName", "use a domain name of lowercase letters, digits, hyphens and underscores, without the final dot")
			continue
		}
		secret, err := keyFor(ctx, sr, u.ref)
		if err != nil {
			problems[u.owner] = keyProblem("spec.tsigKey", "the key can't be read; send it again")
			continue
		}
		if !validKeySecret(secret) {
			problems[u.owner] = keyProblem("spec.tsigKey", "use a key of at least 16 bytes, in base64, as the secondary service gives it")
			continue
		}
		k := KnotKey{ID: u.name, Algorithm: cmp.Or(u.algorithm, "hmac-sha256"), Secret: secret}
		if prev, ok := held[u.name]; !ok {
			held[u.name] = k
			c.Keys = append(c.Keys, k)
		} else if prev != k {
			problems[u.owner] = keyProblem(u.field+"tsigName", "another zone or secondary on this server has a key of this name; ask the secondary service for a key of another name")
			continue
		}
		names[u.owner] = u.name
	}
	return names
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// unservedReason says why a zone in the unservedDomains is refused.
const unservedReason = "resolvers never ask name servers about names under .invalid, .localhost or .onion, so a zone there could never answer"

func keyProblem(path, reason string) error {
	return i18n.Invalid(i18n.Field(path, i18n.ErrBadValue, "reason", reason))
}

// knotConfig works out Knot DNS's configuration on a server: the primary
// zones placed there, the secondaries that copy them, and the catalog a
// cluster secondary placed there reads. A zone or secondary whose own
// settings can't be configured doesn't hold up the others: its problem
// is returned by its ID, and the configuration leaves out what it can't
// hold. current is the resource a change is planned for, if any.
func (m *Module) knotConfig(ctx context.Context, rd store.Reader, sr secrets.Reader, server, current store.ID, env environment) (KnotConfig, map[store.ID]error, error) {
	var c KnotConfig
	problems := map[store.ID]error{}
	zones, err := allZones(ctx, rd)
	if err != nil {
		return c, nil, err
	}
	secondaries, err := listTyped(ctx, rd, Secondary, store.Query{})
	if err != nil {
		return c, nil, err
	}
	listen := env.listenOn(server, secondaries)
	if len(listen) == 0 {
		c.Listen = []string{"0.0.0.0@53", "::@53"}
	} else {
		for _, l := range listen {
			c.Listen = append(c.Listen, withPort(l))
		}
	}
	if env.resolverOn(server) {
		c.Listen = append(c.Listen, KnotLocal)
	}
	// A cluster secondary placed here copies from elsewhere; every other
	// secondary copies from here.
	placedHere := func(s *store.Object[SecondarySpec, SecondaryStatus]) bool {
		return s.Spec.Type == SecondaryCluster && s.Server == server
	}
	var users []transferKey
	for _, s := range secondaries {
		if s.Spec.TSIGKey != "" && (!placedHere(s) || server != "") {
			users = append(users, transferKey{owner: s.ID, created: s.CreatedAt, field: "spec.", name: s.Spec.TSIGName, algorithm: s.Spec.Algorithm, ref: s.Spec.TSIGKey})
		}
	}
	for _, z := range zones {
		if z.Server == server && z.Spec.mode() == ModePrimary && len(z.Spec.Transfers.Addresses) > 0 && z.Spec.TSIGKey != "" {
			users = append(users, transferKey{owner: z.ID, created: z.CreatedAt, field: "spec.transfers.", name: z.Spec.Transfers.TSIGName, algorithm: z.Spec.Transfers.Algorithm, ref: z.Spec.TSIGKey})
		}
	}
	keys := c.declareKeys(ctx, sr, users, current, problems)
	// signed reports the key an owner's transfers are signed with, and
	// whether they can be configured at all.
	signed := func(owner store.ID, ref string) (string, bool) {
		if problems[owner] != nil {
			return "", false
		}
		return keys[owner], ref == "" || keys[owner] != ""
	}
	// What each outgoing secondary needs: a remote per address to notify
	// and an ACL that lets it transfer.
	type outgoing struct {
		notify []string
		acl    string
	}
	out := map[store.ID]outgoing{}
	var cluster []store.ID
	for _, s := range secondaries {
		if placedHere(s) {
			continue
		}
		key, ok := signed(s.ID, s.Spec.TSIGKey)
		if !ok {
			continue
		}
		base := knotID("secondary", string(s.ID))
		var o outgoing
		for i, a := range plainAddresses(s.Spec.Addresses) {
			id := fmt.Sprintf("%s-%d", base, i+1)
			c.Remotes = append(c.Remotes, KnotRemote{ID: id, Addresses: []string{withPort(a)}, Key: key})
			o.notify = append(o.notify, id)
		}
		o.acl = base
		c.ACLs = append(c.ACLs, KnotACL{ID: o.acl, Addresses: s.Spec.Addresses, Key: key, Actions: []string{"transfer"}})
		out[s.ID] = o
		if s.Spec.Type == SecondaryCluster {
			cluster = append(cluster, s.ID)
		}
	}
	policies := map[string]bool{}
	for _, z := range zones {
		if z.Server != server || z.Spec.mode() != ModePrimary {
			continue
		}
		if unservedName(z.Spec.Name) {
			// Such a zone is refused when it's made; one kept from before
			// stays out, as it could take the catalog zone's name.
			problems[z.ID] = keyProblem("spec.name", unservedReason)
			continue
		}
		kz := KnotZone{Domain: z.Spec.Name, File: zoneFilePath(z.Spec.Name)}
		if d := z.Spec.DNSSEC; !d.Disabled {
			alg := d.Algorithm
			if alg == "" {
				alg = env.settings.Algorithm
			}
			if alg == "" {
				alg = defaultAlgorithm
			}
			zsk := d.ZSKLifetimeDays
			if zsk == 0 {
				zsk = defaultZSKDays
			}
			id := policyID(alg, d.NSEC3, d.KSKLifetimeDays, zsk)
			if !policies[id] {
				policies[id] = true
				c.Policies = append(c.Policies, KnotPolicy{
					ID: id, Algorithm: alg, NSEC3: d.NSEC3, KSKLifetime: lifetime(d.KSKLifetimeDays), ZSKLifetime: lifetime(zsk), Submission: "racksail",
				})
			}
			kz.Policy = id
		}
		if t := z.Spec.Transfers; len(t.Addresses) > 0 {
			if key, ok := signed(z.ID, z.Spec.TSIGKey); ok {
				acl := knotID("zone", z.Spec.Name)
				part := KnotConfig{Listen: c.Listen, ACLs: []KnotACL{{ID: acl, Addresses: t.Addresses, Key: key, Actions: []string{"transfer"}}}}
				if key != "" {
					part.Keys = []KnotKey{c.Keys[slices.IndexFunc(c.Keys, func(k KnotKey) bool { return k.ID == key })]}
				}
				var notify []string
				for i, a := range plainAddresses(t.Addresses) {
					id := fmt.Sprintf("%s-%d", acl, i+1)
					part.Remotes = append(part.Remotes, KnotRemote{ID: id, Addresses: []string{withPort(a)}, Key: key})
					notify = append(notify, id)
				}
				// The zone's own transfers are checked apart, so a setting
				// the configuration can't hold fails this zone only.
				if err := part.Validate(); err != nil {
					problems[z.ID] = keyProblem("spec.transfers", err.Error())
				} else {
					c.ACLs = append(c.ACLs, part.ACLs...)
					c.Remotes = append(c.Remotes, part.Remotes...)
					kz.ACLs = append(kz.ACLs, acl)
					kz.Notify = append(kz.Notify, notify...)
				}
			}
		}
		for _, s := range secondaries {
			o, ok := out[s.ID]
			if !ok || (len(s.Spec.Zones) > 0 && !slices.Contains(s.Spec.Zones, z.ID)) {
				continue
			}
			kz.Notify = append(kz.Notify, o.notify...)
			kz.ACLs = append(kz.ACLs, o.acl)
		}
		if len(cluster) > 0 {
			kz.CatalogRole, kz.CatalogZone = "member", CatalogZone
		}
		c.Zones = append(c.Zones, kz)
	}
	if len(cluster) > 0 && len(c.Zones) > 0 {
		catalog := KnotZone{Domain: CatalogZone, CatalogRole: "generate"}
		for _, id := range cluster {
			catalog.Notify = append(catalog.Notify, out[id].notify...)
			catalog.ACLs = append(catalog.ACLs, out[id].acl)
		}
		c.Zones = append(c.Zones, catalog)
	}
	// A cluster secondary placed on this server reads the catalog of the
	// server it copies from, signed with the same key name both sides use.
	for _, s := range secondaries {
		if server == "" || !placedHere(s) {
			continue
		}
		key, ok := signed(s.ID, s.Spec.TSIGKey)
		if !ok {
			continue
		}
		primaries := s.Spec.Primaries
		if len(primaries) == 0 {
			primaries = env.nameserverAddresses()
		}
		remote, acl := knotID("primary", string(s.ID)), knotID("from-primary", string(s.ID))
		var addrs []string
		for _, a := range primaries {
			addrs = append(addrs, withPort(a))
		}
		c.Remotes = append(c.Remotes, KnotRemote{ID: remote, Addresses: addrs, Key: key})
		c.ACLs = append(c.ACLs, KnotACL{ID: acl, Addresses: primaries, Key: key, Actions: []string{"notify"}})
		c.Templates = append(c.Templates, KnotTemplate{ID: knotID("member", string(s.ID)), Masters: []string{remote}, ACLs: []string{acl}})
		c.Zones = append(c.Zones, KnotZone{
			Domain: CatalogZone, Masters: []string{remote}, ACLs: []string{acl},
			CatalogRole: "interpret", CatalogTemplate: knotID("member", string(s.ID)),
		})
		break
	}
	if len(c.Policies) > 0 {
		parent := KnotRemote{ID: "racksail-parent", Addresses: env.parents(server)}
		c.Remotes = append(c.Remotes, parent)
		c.Submission = &KnotSubmission{ID: "racksail", Parents: []string{parent.ID}, CheckInterval: "1h"}
	}
	patched, err := m.patchKnotConfig(ctx, c)
	return patched, problems, err
}

// patchKnotConfig offers the configuration to the system.knot.config
// hooks; what they return is read back into its typed form, so they can
// only change settings it has.
func (m *Module) patchKnotConfig(ctx context.Context, c KnotConfig) (KnotConfig, error) {
	runner := m.hooks()
	if runner == nil || len(runner.Registry.For(pointConfig, hooks.System)) == 0 {
		return c, nil
	}
	doc, err := toMap(c)
	if err != nil {
		return c, err
	}
	pr, err := runner.PatchConfig(ctx, "knot", "config", doc)
	if err != nil {
		return c, err
	}
	var patched KnotConfig
	if err := strictFromMap(pr.Config, &patched); err != nil {
		return c, err
	}
	return patched, nil
}

// checkKnotDoc is system.knot.config's own check: the patched document
// reads back into the configuration's typed form and validates.
func checkKnotDoc(ctx context.Context, doc map[string]any) error {
	var c KnotConfig
	if err := strictFromMap(doc, &c); err != nil {
		return err
	}
	return c.Validate()
}

// maxTTL is the longest TTL a record can have, as RFC 2181 says.
const maxTTL = 1<<31 - 1

// checkFileRecord checks what the linter doesn't: the fields that aren't
// the record's data, and the addresses an ALIAS record was flattened to.
func checkFileRecord(r FileRecord) error {
	switch {
	case !validRelativeName(r.Name):
		return fmt.Errorf("%q isn't a name in the zone", r.Name)
	case !slices.Contains(capabilities.DNSRecordTypes, r.Type):
		return fmt.Errorf("%q isn't a record type zones here hold", r.Type)
	case r.TTL > maxTTL:
		return fmt.Errorf("the TTL %d is longer than %d seconds", r.TTL, maxTTL)
	case len(r.Comment) > 255 || strings.ContainsFunc(r.Comment, unicode.IsControl):
		return errors.New("a comment is one line of at most 255 characters")
	case r.Type != TypeALIAS && len(r.Addresses) > 0:
		return errors.New("only an ALIAS record has addresses")
	}
	if r.Type == TypeALIAS {
		if _, err := NormalizeValue(r.Type, r.Value); err != nil {
			return err
		}
		for _, a := range r.Addresses {
			if ip, err := netip.ParseAddr(a); err != nil || ip.Zone() != "" || ip.String() != a {
				return fmt.Errorf("%q isn't an address", a)
			}
		}
	}
	return nil
}

func strictFromMap(m map[string]any, v any) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// resolverConfig works out the local resolver's configuration. Only the
// server's own zones are asked for directly: an account's zone answers
// the server as the world's DNS answers it, through its delegation and
// with DNSSEC validated, since anyone with an account can add a zone for
// any name, and the whole server, mail and sites included, resolves
// through this resolver.
func resolverConfig(ctx context.Context, rd store.Reader, server store.ID, env environment) (ResolverConfig, error) {
	zones, err := allZones(ctx, rd)
	if err != nil {
		return ResolverConfig{}, err
	}
	var c ResolverConfig
	for _, z := range zones {
		if z.Server == server && z.Spec.mode() == ModePrimary && z.Scope.Level == store.ScopeServer && !z.Deleted() {
			c.Stubs = append(c.Stubs, z.Spec.Name)
		}
	}
	sort.Strings(c.Stubs)
	c.Forwarders = slices.Clone(env.settings.Resolver.Forwarders)
	return c, nil
}
