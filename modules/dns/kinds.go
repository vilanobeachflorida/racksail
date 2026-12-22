package dns

import (
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// ZoneMode says who serves a zone.
type ZoneMode string

// Zone modes.
const (
	// ModePrimary zones are served and signed by this server's Knot DNS.
	ModePrimary ZoneMode = "primary"
	// ModeExternal zones are served by an outside DNS service, through a
	// connection; Racksail keeps their records and sends them there.
	ModeExternal ZoneMode = "external"
)

// ZoneSpec is a zone: its name, who serves it and how.
type ZoneSpec struct {
	Name string `json:"name" minLength:"3" maxLength:"253" doc:"The zone's domain name, such as example.com, or a reverse zone's, such as 113.0.203.in-addr.arpa. It can't be changed." example:"example.com"`
	// Mode is primary unless set.
	Mode ZoneMode `json:"mode,omitempty" enum:"primary,external" doc:"Who serves the zone: primary, this server's name server, which signs it, or external, an outside DNS service whose records Racksail keeps through a connection. It can't be changed."`
	// Connection is the dns.connection of an external zone.
	Connection store.ID `json:"connection,omitempty" doc:"For an external zone, the connection to the DNS service that serves it"`
	TTL        uint32   `json:"ttl,omitempty" maximum:"604800" doc:"How long resolvers may keep the zone's records, in seconds, unless a record says otherwise; the server's default when left out"`
	Contact    string   `json:"contact,omitempty" maxLength:"254" doc:"The email address of whoever looks after the zone, published in its SOA record; the server's default when left out" example:"hostmaster@example.com"`
	SOA        ZoneSOA  `json:"soa,omitzero" doc:"How often secondaries check the zone, and how long resolvers keep negative answers"`
	// Nameservers override those of the server or the zone's reseller.
	Nameservers []string      `json:"nameservers,omitempty" maxItems:"13" doc:"The name servers the zone's NS records name; those of the server, or of the reseller the zone's account belongs to, when left out" example:"[\"ns1.example.net\",\"ns2.example.net\"]"`
	DNSSEC      ZoneDNSSEC    `json:"dnssec,omitzero" doc:"How the zone is signed"`
	Transfers   ZoneTransfers `json:"transfers,omitzero" doc:"Outside secondary name servers that copy the zone, such as a free secondary service"`
	// TSIGKey refers to the zone's transfer key, never the key itself.
	TSIGKey string `json:"tsigKey,omitempty" doc:"The key the outside secondaries sign their transfers with: a reference to one of the zone's secrets, set by sending the key, in base64, as the change's secret tsigKey"`
	// Block makes a reverse zone classless, as RFC 2317 describes.
	Block string `json:"block,omitempty" maxLength:"18" doc:"For the reverse zone of an IPv4 block smaller than a /24, the block, such as 203.0.113.8/29, whose reverse names its provider points at this zone; the zone's name is the provider's choice, one label below the /24's reverse zone. It can't be changed." example:"203.0.113.8/29"`
	// Empty leaves out the default records when the zone is created.
	Empty bool   `json:"empty,omitempty" doc:"Create the zone without the default records new zones get"`
	Note  string `json:"note,omitempty" maxLength:"1000" doc:"Notes for the people who look after the zone"`
}

// ZoneSOA are the timers of a zone's SOA record.
type ZoneSOA struct {
	Refresh uint32 `json:"refresh,omitempty" maximum:"2419200" doc:"How often secondaries check whether the zone changed, in seconds; 3600 when left out"`
	Retry   uint32 `json:"retry,omitempty" maximum:"2419200" doc:"How soon secondaries try again after a check failed, in seconds; 600 when left out"`
	Expire  uint32 `json:"expire,omitempty" maximum:"4838400" doc:"How long secondaries keep serving the zone without reaching this server, in seconds; 1209600 (two weeks) when left out"`
	// Minimum is the negative-answer TTL of RFC 2308.
	Minimum uint32 `json:"minimum,omitempty" maximum:"86400" doc:"How long resolvers keep the answer that a name doesn't exist, in seconds; 3600 when left out"`
}

// ZoneDNSSEC is how a zone is signed.
type ZoneDNSSEC struct {
	Disabled  bool   `json:"disabled,omitempty" doc:"Serve the zone without DNSSEC signatures"`
	Algorithm string `json:"algorithm,omitempty" enum:"ecdsap256sha256,ecdsap384sha384,ed25519,ed448,rsasha256,rsasha512" doc:"The signing algorithm; the server's default, ecdsap256sha256, when left out. Changing it rolls the keys over to the new algorithm"`
	NSEC3     bool   `json:"nsec3,omitempty" doc:"Deny names with NSEC3, so the zone's names can't be listed by walking it"`
	// Lifetimes are in days; zero takes the defaults.
	KSKLifetimeDays int `json:"kskLifetimeDays,omitempty" minimum:"0" maximum:"3650" doc:"Roll the key-signing key over this often, in days, waiting each time until the parent zone has the new DS record; never on its own when left out"`
	ZSKLifetimeDays int `json:"zskLifetimeDays,omitempty" minimum:"0" maximum:"3650" doc:"Roll the zone-signing key over this often, in days; 90 when left out"`
}

// ZoneTransfers are outside secondaries of one zone.
type ZoneTransfers struct {
	Addresses []string `json:"addresses,omitempty" maxItems:"16" doc:"The addresses or networks of outside secondaries that may copy the zone; the addresses are told when it changes" example:"[\"216.218.133.2\",\"2001:470:600::2\"]"`
	// Nameservers join the zone's NS records.
	Nameservers []string `json:"nameservers,omitempty" maxItems:"8" doc:"The names the outside secondaries answer as, which the zone's NS records add" example:"[\"ns2.he.net\",\"ns3.he.net\"]"`
	TSIGName    string   `json:"tsigName,omitempty" maxLength:"64" doc:"The name of the key transfers are signed with, as the secondary service knows it; transfers aren't signed when left out" example:"example-com-transfer"`
	Algorithm   string   `json:"algorithm,omitempty" enum:"hmac-sha256,hmac-sha384,hmac-sha512,hmac-sha224,hmac-sha1,hmac-md5" doc:"The key's algorithm; hmac-sha256 when left out"`
}

// ZoneStatus is what Racksail last saw of a zone.
type ZoneStatus struct {
	store.Status
	Serial uint32 `json:"serial,omitempty" doc:"The serial of the zone Knot DNS serves"`
	// Records counts the zone's records, not those Racksail keeps itself.
	Records int `json:"records" doc:"How many records the zone has, besides the SOA and NS records Racksail keeps"`
	// TTL is what records without a TTL of their own have.
	TTL         uint32      `json:"ttl,omitempty" doc:"The TTL records without one of their own have: the zone's, or the server's default"`
	Nameservers []string    `json:"nameservers,omitempty" doc:"The name servers the zone's NS records name, which its registrar should list"`
	Glue        []GlueHost  `json:"glue,omitempty" doc:"Host records, also called glue, to register at the domain's registrar for name servers inside the zone"`
	DNSSEC      *ZoneSigned `json:"dnssec,omitempty" doc:"The zone's signing keys and the DS records its parent zone needs"`
	Provider    string      `json:"provider,omitempty" doc:"For an external zone, the outside DNS service that serves it"`
	File        string      `json:"file,omitempty" doc:"Where the zone's file is on the server"`
}

// GlueHost is a name server whose addresses the parent zone needs.
type GlueHost struct {
	Name      string   `json:"name" doc:"The name server's name" example:"ns1.example.com"`
	Addresses []string `json:"addresses" doc:"Its addresses" example:"[\"203.0.113.10\"]"`
}

// ZoneSigned is a zone's DNSSEC state as Knot DNS reports it.
type ZoneSigned struct {
	Signed    bool      `json:"signed" doc:"Whether the zone is served with signatures"`
	Algorithm string    `json:"algorithm,omitempty" doc:"The signing algorithm"`
	Keys      []ZoneKey `json:"keys,omitempty" doc:"The zone's keys, with where each is in its life"`
	// DS are the records the registrar should have now.
	DS []string `json:"ds,omitempty" doc:"The DS records to give the domain's registrar, as a zone file writes them" example:"[\"40001 13 2 2A3F4C5D6E7F8091A2B3C4D5E6F708192A3B4C5D6E7F8091A2B3C4D5E6F70819\"]"`
	// Waiting says a new key-signing key is ready and waits until the
	// parent zone has its DS record.
	Waiting bool `json:"waiting,omitempty" doc:"Whether a new key-signing key waits until the parent zone has its DS record"`
	// WaitingDS are the DS records of the keys that wait.
	WaitingDS []string   `json:"waitingDs,omitempty" doc:"The DS records of the key-signing keys that wait, which the registrar should get"`
	CheckedAt *time.Time `json:"checkedAt,omitempty" doc:"When the keys were last read"`
}

// ZoneKey is one of a zone's signing keys.
type ZoneKey struct {
	Tag       uint16 `json:"tag" maximum:"65535" doc:"The key's tag, which DS records name"`
	Algorithm uint8  `json:"algorithm" maximum:"255" doc:"The key's algorithm number"`
	KSK       bool   `json:"ksk" doc:"Whether it is a key-signing key, rather than a zone-signing key"`
	// State is where the key is in its life.
	State     string     `json:"state" enum:"published,ready,active,retiring,removed" doc:"Where the key is: published before it is used, ready and waiting for its DS record, active, retiring, or removed"`
	CreatedAt *time.Time `json:"createdAt,omitempty" doc:"When the key was made"`
	ActiveAt  *time.Time `json:"activeAt,omitempty" doc:"When the key started signing"`
	RetireAt  *time.Time `json:"retireAt,omitempty" doc:"When the key stops signing"`
}

// RecordSpec is one record in a zone.
type RecordSpec struct {
	Zone store.ID `json:"zone" doc:"The zone the record is in. It can't be changed."`
	// Name is relative to the zone.
	Name  string     `json:"name" minLength:"1" maxLength:"253" doc:"The record's name relative to its zone: @ for the zone's own name, or www, *.dev or _dmarc" example:"www"`
	Type  RecordType `json:"type" enum:"A,AAAA,CNAME,ALIAS,MX,TXT,SRV,CAA,NS,PTR,TLSA,HTTPS,SVCB,DS" doc:"The record type. ALIAS points the zone's own name at another name, whose addresses it serves"`
	TTL   uint32     `json:"ttl,omitempty" maximum:"2147483647" doc:"How long resolvers may keep the record, in seconds; the zone's TTL when left out"`
	Value string     `json:"value" minLength:"1" maxLength:"8192" doc:"The record's data as a zone file writes it, with names without the final dot and TXT text without quotes: 203.0.113.10, 10 mail.example.com for MX, 0 issue \"letsencrypt.org\" for CAA" example:"203.0.113.10"`
	// Comment is for people.
	Comment string `json:"comment,omitempty" maxLength:"255" doc:"A note about what the record is for"`
}

// RecordStatus is what Racksail last saw of a record.
type RecordStatus struct {
	store.Status
	FQDN string `json:"fqdn,omitempty" doc:"The record's fully qualified name"`
	// Addresses are what an ALIAS record was flattened to.
	Addresses  []string   `json:"addresses,omitempty" doc:"For an ALIAS record, the addresses its target has, which the zone serves in its place"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty" doc:"When an ALIAS record's target was last looked up"`
	// Published is the record set of an external zone the record was
	// last sent in, so moving the record clears its old set too.
	Published *RecordSet `json:"published,omitempty" doc:"For a record of an external zone, the name and type it was last sent to the DNS service with"`
}

// RecordSet names the records of one name and type.
type RecordSet struct {
	Name string     `json:"name" doc:"The records' name, relative to the zone"`
	Type RecordType `json:"type" doc:"Their type"`
}

// NameserversSpec are the server's name servers, which zones name unless
// they belong to a reseller's customer and the reseller has names of its
// own for them, or name others themselves.
type NameserversSpec struct {
	Hosts []NameserverHost `json:"hosts" minItems:"1" maxItems:"13" doc:"The name servers, in order; the first is the primary in the zones' SOA records"`
	// Contact is the zones' SOA contact unless a zone sets its own.
	Contact string `json:"contact,omitempty" maxLength:"254" doc:"The email address the zones that use these name servers publish in their SOA records, unless a zone sets its own; resellers' customers' zones publish hostmaster at the domain of the reseller's name servers" example:"hostmaster@example.net"`
}

// NameserverHost is one name server.
type NameserverHost struct {
	Name string `json:"name" maxLength:"253" doc:"The name server's name" example:"ns1.example.net"`
	// Addresses default to this server's nameserver addresses.
	Addresses []string `json:"addresses,omitempty" maxItems:"8" doc:"The name server's addresses, which the registrar's host records name; this server's name server addresses when left out" example:"[\"203.0.113.10\",\"2001:db8::10\"]"`
}

// NameserversStatus is what Racksail last saw of a set of name servers.
type NameserversStatus struct {
	store.Status
	Hosts []GlueHost `json:"hosts,omitempty" doc:"The name servers with the addresses they have, which the registrar's host records for them should name"`
	Zones int        `json:"zones" doc:"How many zones name these name servers"`
}

// SecondaryType says what a secondary is.
type SecondaryType string

// Secondary types.
const (
	// SecondaryCluster is another server of the cluster, which copies
	// every zone through a catalog zone.
	SecondaryCluster SecondaryType = "cluster"
	// SecondaryExternal is an outside service, such as Hurricane
	// Electric's free secondary DNS, which copies zones with transfers.
	SecondaryExternal SecondaryType = "external"
)

// SecondarySpec is a secondary name server for the server's zones.
type SecondarySpec struct {
	Title string        `json:"title" minLength:"1" maxLength:"64" doc:"What the secondary is called" example:"Hurricane Electric"`
	Type  SecondaryType `json:"type" enum:"cluster,external" doc:"cluster, another server of the cluster, which copies every zone through a catalog zone and is placed on that server; or external, an outside service that copies zones with signed transfers"`
	// Addresses may transfer and get NOTIFY messages.
	Addresses []string `json:"addresses" minItems:"1" maxItems:"16" doc:"The secondary's addresses, which may copy the zones and are told when they change" example:"[\"216.218.133.2\"]"`
	// Primaries are this server's addresses a cluster secondary copies
	// from.
	Primaries []string `json:"primaries,omitempty" maxItems:"8" doc:"For a cluster secondary, this server's addresses it copies the zones from; the server's shared addresses when left out"`
	// Nameservers join the NS records of the zones it serves.
	Nameservers []string `json:"nameservers,omitempty" maxItems:"8" doc:"The names the secondary answers as, which the NS records of the zones it copies add" example:"[\"ns2.he.net\"]"`
	// Zones narrows which zones it copies.
	Zones     []store.ID `json:"zones,omitempty" maxItems:"10000" doc:"For an outside secondary, the zones it copies, by their IDs; every zone this server serves when left out. A cluster secondary always copies every zone"`
	TSIGName  string     `json:"tsigName,omitempty" maxLength:"64" doc:"The name of the key transfers are signed with; transfers aren't signed when left out" example:"racksail-he"`
	Algorithm string     `json:"algorithm,omitempty" enum:"hmac-sha256,hmac-sha384,hmac-sha512,hmac-sha224,hmac-sha1,hmac-md5" doc:"The key's algorithm; hmac-sha256 when left out"`
	// TSIGKey refers to the transfer key, never the key itself.
	TSIGKey string `json:"tsigKey,omitempty" doc:"The transfer key: a reference to one of the secondary's secrets, set by sending the key, in base64, as the change's secret tsigKey"`
}

// SecondaryStatus is what Racksail last saw of a secondary.
type SecondaryStatus struct {
	store.Status
	Zones int `json:"zones" doc:"How many zones it copies"`
}

// ConnectionSpec connects an outside DNS service, through a provider an
// add-on or a module registers at provide.dns.
type ConnectionSpec struct {
	Title    string `json:"title" minLength:"1" maxLength:"64" doc:"What the connection is called" example:"Cloudflare"`
	Provider string `json:"provider" minLength:"1" maxLength:"63" pattern:"^[a-z0-9][a-z0-9-]*$" doc:"The provider's name, as the add-on that provides it registers it" example:"cloudflare"`
	// Settings are the provider's own, as its settings form asks for them.
	Settings map[string]any `json:"settings,omitempty" doc:"The provider's settings, as its form asks for them"`
	// Secret refers to the provider's one secret, such as an API token.
	Secret string `json:"secret,omitempty" doc:"The secret the provider needs, such as an API token: a reference to one of the connection's secrets, which the provider gets as settings.secret"`
}

// ConnectionStatus is what Racksail last saw of a connection.
type ConnectionStatus struct {
	store.Status
	// Zones are the zones the service holds for the account.
	Zones []string `json:"zones,omitempty" doc:"The zones the DNS service holds for the account it connects to"`
}

// SettingsSpec is how the server's DNS works: defaults for zones, the
// records new zones get and the local resolver.
type SettingsSpec struct {
	TTL uint32 `json:"ttl,omitempty" minimum:"0" maximum:"604800" doc:"The TTL zones have unless they set their own, in seconds; 3600 when left out"`
	// Contact defaults to hostmaster at the server's domain.
	Contact   string `json:"contact,omitempty" maxLength:"254" doc:"The email address zones publish in their SOA records unless they or their name servers set their own; hostmaster at the server's domain when left out" example:"hostmaster@example.net"`
	Algorithm string `json:"algorithm,omitempty" enum:"ecdsap256sha256,ecdsap384sha384,ed25519,ed448,rsasha256,rsasha512" doc:"The DNSSEC algorithm zones are signed with unless they choose their own; ecdsap256sha256 when left out"`
	// DefaultRecords are the template new zones start from.
	DefaultRecords []TemplateRecord `json:"defaultRecords,omitempty" maxItems:"50" doc:"The records new zones get, unless they're created empty; an A and AAAA record for the zone's name and a www that points at it when left out"`
	// NoDefaultRecords gives new zones no records at all.
	NoDefaultRecords bool             `json:"noDefaultRecords,omitempty" doc:"Give new zones no default records at all"`
	Resolver         ResolverSettings `json:"resolver,omitzero" doc:"The server's own resolver, Unbound"`
	// Listen overrides where Knot DNS answers.
	Listen []string `json:"listen,omitempty" maxItems:"32" doc:"The addresses Knot DNS answers on; every address of the server when left out" example:"[\"203.0.113.10\"]"`
}

// TemplateRecord is a record of a template, whose value may hold
// placeholders.
type TemplateRecord struct {
	Name  string     `json:"name" minLength:"1" maxLength:"253" doc:"The record's name relative to the zone: @, www or _dmarc" example:"@"`
	Type  RecordType `json:"type" enum:"A,AAAA,CNAME,ALIAS,MX,TXT,SRV,CAA,NS,PTR,TLSA,HTTPS,SVCB,DS" doc:"The record type"`
	TTL   uint32     `json:"ttl,omitempty" maximum:"2147483647" doc:"Its TTL in seconds; the zone's when left out"`
	Value string     `json:"value" minLength:"1" maxLength:"8192" doc:"The record's value; {ipv4} and {ipv6} stand for the zone's addresses on this server, {zone} for the zone's name and {hostname} for the server's name, and a record whose placeholder has no value is left out" example:"{ipv4}"`
}

// ResolverSettings are the local resolver's.
type ResolverSettings struct {
	Disabled bool `json:"disabled,omitempty" doc:"Don't run the local resolver"`
	// KeepSystem leaves /etc/resolv.conf alone.
	KeepSystem bool `json:"keepSystem,omitempty" doc:"Keep the server's own resolver settings rather than pointing the server at the local resolver"`
	// Forwarders are also what Knot DNS asks for new keys' DS records
	// while the local resolver doesn't run.
	Forwarders []string `json:"forwarders,omitempty" maxItems:"8" doc:"Resolvers to send questions to instead of asking the internet's name servers directly. While the local resolver doesn't run, Knot DNS asks them whether a parent zone has the DS record of a new key-signing key, and Quad9's public resolvers, 9.9.9.9 and 149.112.112.112, when there are none" example:"[\"9.9.9.9\"]"`
}

// SettingsStatus is what Racksail last saw of the settings.
type SettingsStatus struct {
	store.Status
	Resolver string `json:"resolver,omitempty" enum:"off,running,server" doc:"How the local resolver runs: off; running, for the services that ask it; or server, which the whole server uses"`
}
