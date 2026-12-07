package dns

import (
	"context"
	"fmt"
	"net/mail"
	"net/netip"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The DNS module's kinds.
var (
	Zone = store.Define[ZoneSpec, ZoneStatus](store.KindInfo{
		Name: "dns.zone", Prefix: "zone", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
		Title: "Zone", Plural: "zones",
		Description: "A DNS zone: a domain and the names below it. A primary zone is served and signed with DNSSEC by this server's name server, " +
			"Knot DNS; an external zone is served by an outside DNS service, through a connection, with the records Racksail keeps for it.",
		Indexes: []store.Index{
			{Name: "name", Path: "name", Unique: true, Fold: true, Conflict: ErrZoneTaken},
			{Name: "connection", Path: "connection"},
		},
		// Changing a zone's name servers or keys can make it unreachable.
		Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskHigh},
		Actions: []store.Action{
			{
				Name: "sign", Title: "Sign again", ChangeTitle: "Sign a zone again", Risk: store.RiskLow,
				Summary:     "Sign the zone again",
				Description: "Has Knot DNS make every signature of the zone again now, rather than when they near their expiry. Signing is automatic; this is for after a problem was fixed.",
			},
			{
				Name: "roll_ksk", Title: "Roll the key-signing key", ChangeTitle: "Roll a zone's key-signing key", Risk: store.RiskMedium,
				Summary: "Start a key-signing key rollover",
				Description: "Makes a new key-signing key. Once it is published, it waits until the parent zone has its DS record, which you give the domain's registrar; " +
					"the old key retires after that. The zone stays signed the whole time.",
			},
			{
				Name: "roll_zsk", Title: "Roll the zone-signing key", ChangeTitle: "Roll a zone's zone-signing key", Risk: store.RiskLow,
				Summary:     "Start a zone-signing key rollover",
				Description: "Replaces the key that signs the zone's records with a new one, in the steps DNSSEC needs. Nothing changes at the registrar.",
			},
			{
				Name: "confirm_ds", Title: "Confirm the DS record", ChangeTitle: "Confirm a zone's DS record", Risk: store.RiskMedium,
				Summary: "Say the parent zone has the new DS record",
				Description: "Tells Knot DNS that the registrar published the DS record of the key-signing key that waits for it, so the rollover carries on. " +
					"Knot DNS checks the parent zone itself too; confirm only once the registrar shows the new record.",
			},
			{
				Name: "notify", Title: "Notify secondaries", ChangeTitle: "Notify a zone's secondaries", Risk: store.RiskLow,
				Summary:     "Tell the zone's secondaries it changed",
				Description: "Sends NOTIFY messages to the zone's secondary name servers, so they copy the zone now rather than at their next check.",
			},
			{
				Name: "sync", Title: "Send records again", ChangeTitle: "Send a zone's records again", Risk: store.RiskLow,
				Summary:     "Send an external zone's records to its DNS service again",
				Description: "Sends every record Racksail keeps for an external zone to the outside DNS service that serves it, replacing what differs there.",
			},
		},
		UI: store.UIHints{
			Icon: "globe", TitleField: "name", SubtitleField: "mode",
			Columns: []store.Column{
				{Field: "spec.name"}, {Field: "spec.mode", Format: "badge"}, {Field: "status.records"}, {Field: "status.phase", Format: "status"},
			},
			Groups: []store.FieldGroup{
				{Name: "Zone", Fields: []string{"name", "mode", "connection", "ttl", "contact", "empty", "note"}},
				{Name: "Name servers", Fields: []string{"nameservers"}, Advanced: true},
				{Name: "DNSSEC", Fields: []string{"dnssec"}, Advanced: true},
				{Name: "Secondaries", Fields: []string{"transfers", "tsigKey"}, Advanced: true},
				{Name: "SOA timers", Fields: []string{"soa"}, Advanced: true},
			},
			Fields: map[string]store.FieldHint{
				"name":       {Order: 0, CreateOnly: true, Placeholder: "example.com"},
				"mode":       {Order: 1, CreateOnly: true, Widget: "select"},
				"connection": {Order: 2, Widget: "resource", Kind: "dns.connection"},
				"ttl":        {Order: 3, Widget: "duration"},
				"contact":    {Order: 4},
				"empty":      {Order: 5, CreateOnly: true, Advanced: true},
				"note":       {Order: 6, Widget: "textarea", Advanced: true},
				"tsigKey":    {Sensitive: true, Widget: "password"},
			},
		},
	})

	Record = store.Define[RecordSpec, RecordStatus](store.KindInfo{
		Name: "dns.record", Prefix: "rec", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
		Title: "Record", Plural: "records",
		Description: "A record in a zone, such as an address, a mail server or a text record. Records belong to whoever their zone belongs to; " +
			"those other modules keep for their resources, such as a site's addresses, carry the label racksail.com/owner.",
		Indexes: []store.Index{{Name: "zone", Path: "zone"}, {Name: "type", Path: "type"}, {Name: "name", Path: "name"}},
		// A record is settings only, so deleting one is undone in full.
		Risks: store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
		UI: store.UIHints{
			Icon: "list", TitleField: "name", SubtitleField: "value", Hidden: true,
			Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.type", Format: "badge"}, {Field: "spec.value"}, {Field: "spec.ttl", Format: "duration"}},
			Fields: map[string]store.FieldHint{
				"zone":    {Order: 0, CreateOnly: true, Widget: "resource", Kind: "dns.zone"},
				"name":    {Order: 1, Placeholder: "www"},
				"type":    {Order: 2, Widget: "select"},
				"value":   {Order: 3},
				"ttl":     {Order: 4, Widget: "duration", Advanced: true},
				"comment": {Order: 5, Advanced: true},
			},
		},
		Backup: store.Backup{SettingsOnly: true},
	})

	Nameservers = store.Define[NameserversSpec, NameserversStatus](store.KindInfo{
		Name: "dns.nameservers", Prefix: "nsset", Scope: store.ScopeServer,
		Singleton: true, Title: "Name servers", Plural: "nameservers",
		Description: "The server's name servers, which zones name in their NS records. The zones of a reseller's customers name the reseller's own " +
			"names for them instead, which the reseller sets in its settings. Name servers inside a zone this server serves get their addresses there, " +
			"and need host records, also called glue, at the domain's registrar.",
		Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskHigh, Delete: store.RiskHigh},
		UI: store.UIHints{
			Icon: "server", Columns: []store.Column{{Field: "spec.hosts"}, {Field: "status.zones"}, {Field: "status.phase", Format: "status"}},
			Fields: map[string]store.FieldHint{"hosts": {Order: 0}, "contact": {Order: 1}},
		},
		Backup: store.Backup{SettingsOnly: true},
	})

	Secondary = store.Define[SecondarySpec, SecondaryStatus](store.KindInfo{
		Name: "dns.secondary", Prefix: "secondary", Scope: store.ScopeServer,
		Title: "Secondary", Plural: "secondaries",
		Description: "A secondary name server that copies this server's zones and answers for them too: another server of the cluster, which " +
			"learns the zones from a catalog zone, or an outside service, such as a free secondary DNS, which copies them with transfers signed with a TSIG key.",
		Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
		UI: store.UIHints{
			Icon: "copy", TitleField: "title", SubtitleField: "type",
			Columns: []store.Column{{Field: "spec.title"}, {Field: "spec.type", Format: "badge"}, {Field: "status.zones"}, {Field: "status.phase", Format: "status"}},
			Fields: map[string]store.FieldHint{
				"title": {Order: 0}, "type": {Order: 1, Widget: "select"}, "addresses": {Order: 2}, "nameservers": {Order: 3},
				"zones":     {Order: 4, Advanced: true},
				"primaries": {Order: 5, Advanced: true},
				"tsigName":  {Order: 6}, "algorithm": {Order: 7, Advanced: true},
				"tsigKey": {Order: 8, Sensitive: true, Widget: "password"},
			},
		},
		Backup: store.Backup{SettingsOnly: true},
	})

	Connection = store.Define[ConnectionSpec, ConnectionStatus](store.KindInfo{
		Name: "dns.connection", Prefix: "dnsconn", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
		Title: "DNS connection", Plural: "connections",
		Description: "A connection to an outside DNS service, through a provider an add-on adds. External zones keep their records there, " +
			"and certificates for their names are proved through it.",
		Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
		Actions: []store.Action{{
			Name: "check", Title: "Check", ChangeTitle: "Check a DNS connection", Risk: store.RiskLow, Output: CheckOutput{},
			Summary:     "Check the connection",
			Description: "Asks the DNS service which zones it holds for the connection's account, which shows that the connection works.",
		}},
		UI: store.UIHints{
			Icon: "plug", TitleField: "title", SubtitleField: "provider",
			Columns: []store.Column{{Field: "spec.title"}, {Field: "spec.provider", Format: "badge"}, {Field: "status.phase", Format: "status"}},
			Fields: map[string]store.FieldHint{
				"title": {Order: 0}, "provider": {Order: 1}, "settings": {Order: 2, Widget: "code"},
				"secret": {Order: 3, Sensitive: true, Widget: "password"},
			},
		},
		Backup: store.Backup{SettingsOnly: true},
	})

	Settings = store.Define[SettingsSpec, SettingsStatus](store.KindInfo{
		Name: "dns.settings", Prefix: "dnsset", Scope: store.ScopeServer, Singleton: true,
		Title: "DNS settings", Plural: "settings",
		Description: "How the server's DNS works: the TTL, contact and signing algorithm zones have unless they choose their own, " +
			"the records new zones get, where Knot DNS answers, and the local resolver, Unbound.",
		Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
		UI: store.UIHints{
			Icon: "settings",
			Groups: []store.FieldGroup{
				{Name: "Zones", Fields: []string{"ttl", "contact", "algorithm"}},
				{Name: "New zones", Fields: []string{"defaultRecords", "noDefaultRecords"}},
				{Name: "Resolver", Fields: []string{"resolver"}},
				{Name: "Listening", Fields: []string{"listen"}, Advanced: true},
			},
			Fields: map[string]store.FieldHint{"ttl": {Widget: "duration"}},
		},
		Backup: store.Backup{SettingsOnly: true},
	})
)

// CheckOutput is what checking a connection found.
type CheckOutput struct {
	Zones []string `json:"zones" doc:"The zones the DNS service holds for the connection's account"`
}

// kinds are the module's kinds, in the order they are registered.
var kinds = []store.Kind{Zone, Record, Nameservers, Secondary, Connection, Settings}

// The validators read other resources of the module's kinds, so they are
// attached once the kinds exist.
func init() {
	Zone.WithDefaults(defaultZone).WithValidator(validateZone)
	Record.WithDefaults(defaultRecord).WithValidator(validateRecord)
	Nameservers.WithValidator(validateNameservers)
	Secondary.WithValidator(validateSecondary)
	Connection.WithValidator(validateConnection)
	Settings.WithValidator(validateSettings)
}

// mode returns a zone's mode, primary unless set.
func (s ZoneSpec) mode() ZoneMode {
	if s.Mode == "" {
		return ModePrimary
	}
	return s.Mode
}

func defaultZone(ctx context.Context, z *store.Object[ZoneSpec, ZoneStatus]) error {
	z.Spec.Name = cleanName(z.Spec.Name)
	if z.Spec.Mode == "" {
		z.Spec.Mode = ModePrimary
	}
	for i, ns := range z.Spec.Nameservers {
		z.Spec.Nameservers[i] = cleanName(ns)
	}
	return nil
}

func defaultRecord(ctx context.Context, r *store.Object[RecordSpec, RecordStatus]) error {
	r.Spec.Name = cleanName(r.Spec.Name)
	if r.Spec.Name == "" {
		r.Spec.Name = Apex
	}
	r.Spec.Type = RecordType(strings.ToUpper(string(r.Spec.Type)))
	if v, err := NormalizeValue(r.Spec.Type, r.Spec.Value); err == nil {
		r.Spec.Value = v
	}
	return nil
}

var (
	keyNamePattern = lazyregexp.New(`^[a-z0-9]([a-z0-9._-]{0,62})$`)
	algorithms     = []string{"hmac-sha256", "hmac-sha384", "hmac-sha512", "hmac-sha224", "hmac-sha1", "hmac-md5"}
)

// fieldErrors collects what a validator finds.
type fieldErrors []i18n.FieldError

func (f *fieldErrors) bad(path, reason string) {
	*f = append(*f, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
}

func (f *fieldErrors) add(e i18n.FieldError) { *f = append(*f, e) }

func (f fieldErrors) err() error {
	if len(f) == 0 {
		return nil
	}
	return i18n.Invalid(f...)
}

func validEmail(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && strings.Contains(s, "@")
}

// parseAddress reads an address, or a network with addressAllowed.
func parseAddress(s string, networks bool) (netip.Prefix, bool) {
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	if networks {
		if p, err := netip.ParsePrefix(s); err == nil {
			return p, p.Masked() == p
		}
	}
	return netip.Prefix{}, false
}

func checkNames(f *fieldErrors, path string, names []string) {
	seen := map[string]bool{}
	for i, n := range names {
		p := fmt.Sprintf("%s[%d]", path, i)
		switch {
		case cleanName(n) != n || !validHostname(n):
			f.bad(p, "use a fully qualified name in lowercase, such as ns1.example.net, without the final dot")
		case seen[n]:
			f.bad(p, n+" is named twice")
		}
		seen[n] = true
	}
}

func checkAddresses(f *fieldErrors, path string, addrs []string, networks bool) {
	for i, a := range addrs {
		if _, ok := parseAddress(a, networks); !ok {
			reason := "use an IPv4 or IPv6 address"
			if networks {
				reason = "use an IPv4 or IPv6 address, or a network such as 192.0.2.0/24"
			}
			f.bad(fmt.Sprintf("%s[%d]", path, i), reason)
		}
	}
}

// checkNotifyAddresses keeps the secondaries an account owner adds on the
// internet: Knot DNS tells each single address whenever the zone changes,
// which would otherwise let them send messages into the networks behind
// the server. The server's administrators may name those networks.
func checkNotifyAddresses(ctx context.Context, f *fieldErrors, addrs []string, old *store.Object[ZoneSpec, ZoneStatus]) {
	if len(addrs) == 0 || actorMay(ctx, auth.KindPermission(Zone.Name(), "create"), store.ServerScope()) {
		return
	}
	for i, s := range addrs {
		a, err := netip.ParseAddr(s)
		if err != nil || publicAddress(a) || (old != nil && slices.Contains(old.Spec.Transfers.Addresses, s)) {
			continue
		}
		f.bad(fmt.Sprintf("spec.transfers.addresses[%d]", i), "use an address on the internet; only the server's administrators can name addresses on the networks behind it")
	}
}

func checkKey(f *fieldErrors, prefix, name, algorithm, key string) {
	if name != "" && !validKeyName(name) {
		f.bad(prefix+"tsigName", "use a domain name of lowercase letters, digits, hyphens and underscores, without the final dot")
	}
	if algorithm != "" && !slices.Contains(algorithms, algorithm) {
		f.bad(prefix+"algorithm", "use one of "+strings.Join(algorithms, ", "))
	}
	if (name == "") != (key == "") {
		f.bad(prefix+"tsigKey", "a signed transfer needs both the key's name and the key")
	}
}

func validateZone(ctx context.Context, obj, old *store.Object[ZoneSpec, ZoneStatus]) error {
	s := obj.Spec
	var f fieldErrors
	switch {
	case cleanName(s.Name) != s.Name || !validZoneName(s.Name):
		f.bad("spec.name", "use a domain name in lowercase, such as example.com, without the final dot")
	case unservedName(s.Name):
		f.bad("spec.name", unservedReason)
	case s.Block != "":
		if block, err := ParseClassless(s.Block); err != nil {
			f.bad("spec.block", err.Error())
		} else if err := checkClassless(s.Name, block); err != nil {
			f.bad("spec.name", err.Error())
		}
	case strings.HasSuffix(s.Name, ".arpa"):
		if _, ok := reversePrefix(s.Name); !ok {
			f.bad("spec.name", "a reverse zone covers whole octets or nibbles, such as 113.0.203.in-addr.arpa; give a smaller IPv4 block's zone its block")
		}
	case old == nil:
		if fe, ok := suffixField(ctx, "spec.name", s.Name); !ok {
			f.add(fe)
		}
	}
	if old != nil {
		if old.Spec.Name != s.Name {
			f.add(i18n.Field("spec.name", i18n.ErrImmutable))
		}
		if old.Spec.Block != s.Block {
			f.add(i18n.Field("spec.block", i18n.ErrImmutable))
		}
		if old.Spec.mode() != s.mode() {
			f.add(i18n.Field("spec.mode", i18n.ErrImmutable))
		}
		if old.Spec.Empty != s.Empty {
			f.add(i18n.Field("spec.empty", i18n.ErrImmutable))
		}
	}
	switch s.mode() {
	case ModePrimary:
		if s.Connection != "" {
			f.bad("spec.connection", "only external zones have a connection")
		}
	case ModeExternal:
		if s.Connection == "" {
			f.add(i18n.Field("spec.connection", i18n.ErrRequired))
		} else if rd, ok := store.ReaderFrom(ctx); ok {
			c, err := Connection.Get(ctx, rd, s.Connection)
			switch {
			case err != nil || c.Deleted() || (c.Scope != obj.Scope && c.Scope.Level != store.ScopeServer):
				f.add(i18n.Field("spec.connection", ErrConnectionMissing, "connection", string(s.Connection)))
			case c.Scope != obj.Scope && (old == nil || old.Spec.Connection != s.Connection) &&
				!actorMay(ctx, auth.KindPermission(Connection.Name(), "read"), c.Scope):
				// The server's connections reach the administrators' accounts
				// at DNS services, so only who may see them may use them.
				f.add(i18n.Field("spec.connection", ErrConnectionMissing, "connection", string(s.Connection)))
			}
		}
		if len(s.Transfers.Addresses) > 0 || s.TSIGKey != "" {
			f.bad("spec.transfers", "an outside DNS service sends its zones to secondaries itself")
		}
		if len(s.Nameservers) > 0 {
			f.bad("spec.nameservers", "an outside DNS service names its own name servers")
		}
	default:
		f.bad("spec.mode", "use primary or external")
	}
	if s.Contact != "" && !validEmail(s.Contact) {
		f.bad("spec.contact", "use an email address, such as hostmaster@example.com")
	}
	checkNames(&f, "spec.nameservers", s.Nameservers)
	checkNames(&f, "spec.transfers.nameservers", s.Transfers.Nameservers)
	checkAddresses(&f, "spec.transfers.addresses", s.Transfers.Addresses, true)
	checkNotifyAddresses(ctx, &f, s.Transfers.Addresses, old)
	checkKey(&f, "spec.transfers.", s.Transfers.TSIGName, s.Transfers.Algorithm, s.TSIGKey)
	if len(f) > 0 || old != nil {
		return f.err()
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	if err := checkPlacement(ctx, rd, obj); err != nil {
		return err
	}
	// A new zone may find records waiting for it, as when undoing its
	// deletion brings them back first: they're held to the zone now.
	if obj.ID != "" {
		recs, err := zoneRecords(ctx, rd, obj.ID)
		if err != nil {
			return err
		}
		var list []LintRecord
		for _, r := range recs {
			if r.Scope != obj.Scope {
				return fieldErrors{i18n.Field("scope", ErrZoneScope, "zone", s.Name)}.err()
			}
			list = append(list, lintRecord(string(r.ID), r.Spec))
		}
		for _, finding := range Lint(LintZone{Name: s.Name}, list) {
			if finding.Severity == SeverityError {
				f.add(i18n.Field("spec.name", ErrRecordInvalid, "message", finding.Message))
			}
		}
	}
	return f.err()
}

// suffixField says why a new zone can't have its name, as the field at
// path, when the name is a public suffix: the accounts that hold the names
// below it would lose them, and one account could keep everyone's zones
// out of the namespace. One a registry keeps can't be a zone of someone's
// request at all; one a company hands out names under, such as github.io,
// only the server's administrators may make, who may run it. ok is true
// for a name that may be a zone.
func suffixField(ctx context.Context, path, name string) (fe i18n.FieldError, ok bool) {
	suffix, registry := publicSuffix(name)
	if !suffix {
		return fe, true
	}
	if _, someone := auth.ActorFrom(ctx); !someone {
		return fe, true
	}
	if registry {
		return i18n.Field(path, ErrPublicSuffix, "name", name), false
	}
	if !actorMay(ctx, auth.KindPermission(Zone.Name(), "create"), store.ServerScope()) {
		return i18n.Field(path, ErrSharedSuffix, "name", name), false
	}
	return fe, true
}

// actorMay reports whether whoever makes the change may use perm in
// scope. Without an actor or an authorizer the change isn't someone's
// request, as when Racksail restores its own state, and nobody is checked.
func actorMay(ctx context.Context, perm auth.Permission, scope store.Scope) bool {
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		return true
	}
	az, ok := auth.AuthorizerFrom(ctx)
	if !ok {
		return true
	}
	return az.Authorize(ctx, actor, perm, auth.Target{Scope: scope}) == nil
}

// checkPlacement keeps a new zone out of other people's names. The zones
// above and below a zone are served by the same Knot DNS, which answers
// for the most specific one and delegates to it from the one above, so a
// zone inside or around someone else's would take names from them. Only
// who may make zones for both owners may nest them. Reverse zones are for
// address blocks the server owns, so only its administrators make them,
// for whichever account they choose.
func checkPlacement(ctx context.Context, rd store.Reader, obj *store.Object[ZoneSpec, ZoneStatus]) error {
	create := auth.KindPermission(Zone.Name(), "create")
	name := obj.Spec.Name
	if strings.HasSuffix(name, ".arpa") && obj.Scope.Level != store.ScopeServer && !actorMay(ctx, create, store.ServerScope()) {
		return fieldErrors{i18n.Field("spec.name", ErrReverseOwned, "zone", name)}.err()
	}
	zones, err := allZones(ctx, rd)
	if err != nil {
		return err
	}
	var parent *store.Object[ZoneSpec, ZoneStatus]
	for _, z := range zones {
		if z.ID == obj.ID || z.Deleted() || z.Spec.Name == name || !(inZone(name, z.Spec.Name) || inZone(z.Spec.Name, name)) {
			continue
		}
		if z.Scope != obj.Scope && !actorMay(ctx, create, z.Scope) {
			return fieldErrors{i18n.Field("spec.name", ErrZoneNested, "name", name, "zone", z.Spec.Name)}.err()
		}
		if inZone(name, z.Spec.Name) && (parent == nil || len(z.Spec.Name) > len(parent.Spec.Name)) {
			parent = z
		}
	}
	// The zone above delegates to the new one with NS records, which
	// can't share their name with a CNAME.
	if parent != nil && parent.Spec.mode() == ModePrimary {
		rel, _ := relativeName(name, parent.Spec.Name)
		recs, err := zoneRecords(ctx, rd, parent.ID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(recs, func(r *store.Object[RecordSpec, RecordStatus]) bool {
			return r.Spec.Name == rel && r.Spec.Type == TypeCNAME && !r.Deleted()
		}) {
			return fieldErrors{i18n.Field("spec.name", ErrDelegationCNAME, "name", name, "zone", parent.Spec.Name)}.err()
		}
	}
	return nil
}

// thisRecord is the key the record being validated is linted with.
const thisRecord = "this"

func validateRecord(ctx context.Context, obj, old *store.Object[RecordSpec, RecordStatus]) error {
	s := obj.Spec
	var f fieldErrors
	if !validRelativeName(s.Name) {
		f.bad("spec.name", "use a name relative to the zone in lowercase, such as @, www or _dmarc")
	}
	if !slices.Contains(capabilities.DNSRecordTypes, s.Type) {
		f.bad("spec.type", "use one of the record types zones here hold")
	} else if _, err := NormalizeValue(s.Type, s.Value); err != nil {
		f.bad("spec.value", err.Error())
	}
	if !s.Zone.Valid() {
		f.add(i18n.Field("spec.zone", i18n.ErrRequired))
	}
	if old != nil && old.Spec.Zone != s.Zone {
		f.add(i18n.Field("spec.zone", i18n.ErrImmutable))
	}
	if len(f) > 0 {
		return f.err()
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	zone, err := Zone.Get(ctx, rd, s.Zone)
	switch {
	case store.ErrNotFound.Is(err) && strings.HasPrefix(string(s.Zone), Zone.Info().Prefix+"_"):
		// Undoing a zone's deletion brings its records back before the
		// zone itself, whose own validation checks them then. The
		// record's plan makes sure the zone was its owner's.
		return nil
	case err != nil || zone.Deleted():
		return fieldErrors{i18n.Field("spec.zone", ErrZoneMissing, "zone", string(s.Zone))}.err()
	}
	if zone.Scope != obj.Scope {
		return fieldErrors{i18n.Field("scope", ErrZoneScope, "zone", zone.Spec.Name)}.err()
	}
	// A zone of its own at the name is delegated to with NS records,
	// which a CNAME can't share the name with.
	if s.Type == TypeCNAME && s.Name != Apex {
		child, err := zoneByName(ctx, rd, absoluteName(s.Name, zone.Spec.Name))
		if err != nil {
			return err
		}
		if child != nil && !child.Deleted() && child.Spec.mode() == ModePrimary {
			return fieldErrors{i18n.Field("spec.type", ErrDelegationCNAME, "name", child.Spec.Name, "zone", zone.Spec.Name)}.err()
		}
	}
	// Every error the linter finds is about records that share a name, so
	// only those at the record's name are read: validating each record of
	// a large import against the whole zone would take time growing with
	// the square of its size.
	others, err := listTyped(ctx, rd, Record, store.Query{Index: map[string]string{"zone": string(zone.ID), "name": s.Name}})
	if err != nil {
		return err
	}
	// The name is linted as it is and as the record would leave it. The
	// record is refused for every error it brings, whichever record the
	// linter finds it at: an address beside a CNAME makes the CNAME wrong.
	before := make([]LintRecord, 0, len(others))
	after := make([]LintRecord, 0, len(others)+1)
	for _, o := range others {
		if o.ID == obj.ID {
			before = append(before, lintRecord(thisRecord, o.Spec))
			continue
		}
		before = append(before, lintRecord(string(o.ID), o.Spec))
		after = append(after, lintRecord(string(o.ID), o.Spec))
	}
	after = append(after, lintRecord(thisRecord, s))
	lz := LintZone{Name: zone.Spec.Name}
	had := map[string]bool{}
	for _, finding := range Lint(lz, before) {
		if finding.Severity == SeverityError {
			had[finding.Record+"\x00"+finding.Code] = true
		}
	}
	for _, finding := range Lint(lz, after) {
		if finding.Severity == SeverityError && !had[finding.Record+"\x00"+finding.Code] {
			f.add(i18n.Field("spec.value", ErrRecordInvalid, "message", finding.Message))
		}
	}
	return f.err()
}

func lintRecord(key string, s RecordSpec) LintRecord {
	return LintRecord{Key: key, Name: s.Name, Type: s.Type, TTL: s.TTL, Value: s.Value}
}

func validateNameservers(ctx context.Context, obj, old *store.Object[NameserversSpec, NameserversStatus]) error {
	var f fieldErrors
	names := make([]string, len(obj.Spec.Hosts))
	for i, h := range obj.Spec.Hosts {
		names[i] = h.Name
		checkAddresses(&f, fmt.Sprintf("spec.hosts[%d].addresses", i), h.Addresses, false)
	}
	checkNames(&f, "spec.hosts", names)
	if c := obj.Spec.Contact; c != "" && !validEmail(c) {
		f.bad("spec.contact", "use an email address, such as hostmaster@example.net")
	}
	return f.err()
}

func validateSecondary(ctx context.Context, obj, old *store.Object[SecondarySpec, SecondaryStatus]) error {
	s := obj.Spec
	var f fieldErrors
	switch s.Type {
	case SecondaryCluster:
		if obj.Server == "" {
			f.add(i18n.Field("server", ErrClusterPlacement))
		}
		// The catalog zone lists every zone, and a secondary that reads
		// it copies them all.
		if len(s.Zones) > 0 {
			f.bad("spec.zones", "a cluster secondary copies every zone, as the catalog zone lists them")
		}
	case SecondaryExternal:
		if len(s.Primaries) > 0 {
			f.bad("spec.primaries", "only a cluster secondary copies from addresses chosen here")
		}
	default:
		f.bad("spec.type", "use cluster or external")
	}
	checkAddresses(&f, "spec.addresses", s.Addresses, true)
	checkAddresses(&f, "spec.primaries", s.Primaries, false)
	checkNames(&f, "spec.nameservers", s.Nameservers)
	for i, z := range s.Zones {
		if !z.Valid() {
			f.bad(fmt.Sprintf("spec.zones[%d]", i), "use a zone's ID")
		}
	}
	checkKey(&f, "spec.", s.TSIGName, s.Algorithm, s.TSIGKey)
	return f.err()
}

func validateConnection(ctx context.Context, obj, old *store.Object[ConnectionSpec, ConnectionStatus]) error {
	var f fieldErrors
	if _, taken := obj.Spec.Settings["secret"]; taken {
		f.bad("spec.settings.secret", "the secret goes in the connection's secret field, which keeps it encrypted")
	}
	return f.err()
}

func validateSettings(ctx context.Context, obj, old *store.Object[SettingsSpec, SettingsStatus]) error {
	s := obj.Spec
	var f fieldErrors
	if s.Contact != "" && !validEmail(s.Contact) {
		f.bad("spec.contact", "use an email address, such as hostmaster@example.net")
	}
	for i, r := range s.DefaultRecords {
		p := fmt.Sprintf("spec.defaultRecords[%d]", i)
		if !validRelativeName(r.Name) {
			f.bad(p+".name", "use a name relative to the zone, such as @ or www")
		}
		sample := expandTemplate(r.Value, templateValues{IPv4: "192.0.2.1", IPv6: "2001:db8::1", Zone: "example.com", Hostname: "server.example.com"})
		if !slices.Contains(capabilities.DNSRecordTypes, r.Type) {
			f.bad(p+".type", "use one of the record types zones here hold")
		} else if _, err := NormalizeValue(r.Type, sample); err != nil {
			f.bad(p+".value", err.Error())
		}
	}
	checkAddresses(&f, "spec.resolver.forwarders", s.Resolver.Forwarders, false)
	checkAddresses(&f, "spec.listen", s.Listen, false)
	return f.err()
}
