package dns

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The module's events, beyond those every kind has.
var (
	EventKeysChanged = events.Type{
		Name: "dns.zone.keys_changed", Severity: events.SeverityNotice, Data: KeysEvent{},
		Description: "A zone's DNSSEC keys changed: a key was added, started signing or retired, so the DS records its parent needs may have too.",
	}
	// The inbox's ds_waiting item asks people for the DS record for as long
	// as the key waits; a warning would add an alert of its own that stays
	// for days after the rollover is done.
	EventDSRequested = events.Type{
		Name: "dns.zone.ds_requested", Severity: events.SeverityNotice, Data: KeysEvent{},
		Description: "A new key-signing key of a zone waits until the parent zone has its DS record, which the domain's registrar publishes. " +
			"The inbox asks for it while the key waits.",
	}
	EventImported = events.Type{
		Name: "dns.zone.imported", Severity: events.SeverityInfo, Data: ImportEvent{},
		Description: "An import's change was applied: records were imported into a zone from a zone file, a zone transfer, a scan of its public records or an outside DNS service.",
	}
	EventFlattened = events.Type{
		Name: "dns.record.flattened", Severity: events.SeverityInfo, Data: FlattenEvent{},
		Description: "The target of an ALIAS record has other addresses now, which the zone serves in its place.",
	}
	EventChallengePublished = events.Type{
		Name: "dns.zone.challenge_published", Severity: events.SeverityInfo, Data: ChallengeEvent{},
		Description: "A DNS-01 challenge record was published in a zone, so a certificate authority can check a certificate's name.",
	}
	EventChallengeRemoved = events.Type{
		Name: "dns.zone.challenge_removed", Severity: events.SeverityInfo, Data: ChallengeEvent{},
		Description: "A DNS-01 challenge record was taken away again once the certificate authority checked it.",
	}
)

// KeysEvent is the data of the key events.
type KeysEvent struct {
	Zone      string   `json:"zone" doc:"The zone's name"`
	DS        []string `json:"ds,omitempty" doc:"The DS records of its active key-signing keys"`
	WaitingDS []string `json:"waitingDs,omitempty" doc:"The DS records of the keys that wait for them at the parent"`
}

// ImportEvent is the data of dns.zone.imported.
type ImportEvent struct {
	Zone    string   `json:"zone" doc:"The zone's name"`
	Source  string   `json:"source" doc:"Where the records came from: file, transfer, scan or connection"`
	Records int      `json:"records" doc:"How many records were imported"`
	Change  store.ID `json:"changeSet,omitempty" doc:"The change set that imported them"`
}

// FlattenEvent is the data of dns.record.flattened.
type FlattenEvent struct {
	Name      string   `json:"name" doc:"The ALIAS record's fully qualified name"`
	Target    string   `json:"target" doc:"The name it points at"`
	Addresses []string `json:"addresses" doc:"The addresses the zone serves for it now"`
}

// ChallengeEvent is the data of the challenge events.
type ChallengeEvent struct {
	Name string `json:"name" doc:"The challenge record's fully qualified name"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{EventKeysChanged, EventDSRequested, EventImported, EventFlattened, EventChallengePublished, EventChallengeRemoved}
}

func marshal(v any) (json.RawMessage, error) { return json.Marshal(v) }

// Backups implements modules.BackupProvider. A zone's records are
// settings, which the store keeps; its data is its DNSSEC keys, which a
// dump writes and a restore loads back, so a restored zone keeps the DS
// record its parent has.
func (m *Module) Backups() []modules.Backup {
	signed := func(r *store.Resource) (*store.Object[ZoneSpec, ZoneStatus], bool, error) {
		z, err := Zone.Decode(r)
		if err != nil {
			return nil, false, err
		}
		return z, z.Spec.mode() == ModePrimary && !z.Spec.DNSSEC.Disabled, nil
	}
	return []modules.Backup{{
		Kind:  Zone.Name(),
		Paths: func(ctx context.Context, r *store.Resource) ([]string, error) { return nil, nil },
		Dump: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
			z, ok, err := signed(r)
			if err != nil || !ok {
				return nil, err
			}
			return []agent.Step{BackupZone.Step(BackupInput{Zone: z.Spec.Name, Dir: dir})}, nil
		},
		Restore: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
			z, ok, err := signed(r)
			if err != nil || !ok {
				return nil, err
			}
			return []agent.Step{RestoreZone.Step(BackupInput{Zone: z.Spec.Name, Dir: dir})}, nil
		},
	}}
}

// HealthChecks implements modules.HealthProvider: Knot DNS runs while the
// server serves zones, and the local resolver while it should, as the plans
// decide it.
func (m *Module) HealthChecks() []modules.HealthCheck {
	unit := func(name, label string, needed func(ctx context.Context, svc *modules.Services) (bool, error)) modules.HealthCheck {
		return modules.HealthCheck{Name: label, Check: func(ctx context.Context, svc *modules.Services) error {
			if ok, err := needed(ctx, svc); err != nil || !ok {
				return err
			}
			st, err := agent.UnitStatus.Call(ctx, svc.Agent, agent.UnitStatusInput{Name: name}, agent.CallOptions{})
			if err != nil {
				return err
			}
			if !st.Active() {
				return ErrServiceDown.New("service", name, "state", st.ActiveState)
			}
			return nil
		}}
	}
	serving := func(ctx context.Context, svc *modules.Services) (bool, error) {
		return m.serving(ctx, svc.Store, "")
	}
	resolver := func(ctx context.Context, svc *modules.Services) (bool, error) {
		ok, err := serving(ctx, svc)
		if err != nil || !ok {
			return false, err
		}
		return m.resolverRuns(ctx, svc.Store)
	}
	return []modules.HealthCheck{unit(knotUnit, "knot", serving), unit(unboundUnit, "resolver", resolver)}
}

// resolverRuns says whether this server runs the local resolver, as its
// plans decide it from the settings and the server's addresses.
func (m *Module) resolverRuns(ctx context.Context, rd store.Reader) (bool, error) {
	env, err := m.environment(ctx, rd, system.MachineFacts{})
	if err != nil {
		return false, err
	}
	return env.resolverOn(""), nil
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Zone.Name(), Description: "A domain's DNS. Create one for a domain this server should answer for; it gets default records and is signed with DNSSEC. Its status lists the name servers and DS records to give the registrar.",
			Examples: []string{"Host DNS for example.com here", "Which name servers do I give my registrar for example.com?", "Show the DS record of example.com"}},
		{Kind: Zone.Name(), Action: "roll_ksk", Description: "Starts a key-signing key rollover; the new key waits until the registrar publishes its DS record, then confirm_ds carries on.",
			Examples: []string{"Roll over the signing key of example.com"}},
		{Kind: Zone.Name(), Action: "confirm_ds", Description: "Use once the registrar shows the new DS record of a zone whose key-signing key waits for it.",
			Examples: []string{"The registrar has the new DS record of example.com now"}},
		{Kind: Record.Name(), Description: "A record in a zone. Names are relative to the zone (@ for the zone itself), values are written as in a zone file without the final dot. Use ALIAS, not CNAME, at the zone's own name.",
			Examples: []string{"Point www.example.com at 203.0.113.10", "Add Google Workspace's MX records to example.com", "Add a TXT record to verify example.com"}},
		{Kind: Secondary.Name(), Description: "A secondary name server that copies the zones, such as a free secondary DNS service, reached with signed zone transfers.",
			Examples: []string{"Let Hurricane Electric's secondary DNS copy my zones"}},
		{Kind: Connection.Name(), Description: "A connection to an outside DNS service an add-on provides, which external zones keep their records at.",
			Examples: []string{"Keep example.com's records at my DNS provider"}},
		// The module's own operations, by the operation names they are
		// described with.
		{Kind: Zone.Name(), Action: "import", Description: "Creates a zone with the records given, such as those of a zone file the person pastes, written as the records the import takes. Reading a zone by a transfer from its current host, a scan of its public records or an outside DNS service queries other servers, so the person does that on the panel's import screen.",
			Examples: []string{"Import this zone file for example.com", "Move example.com's DNS here from my old host"}},
		{Kind: Zone.Name(), Action: "propagation", Description: "Asks the zone's name servers and public resolvers what they answer for a name and type, to see whether a change reached them. It sends queries to outside servers, so use it when the person asks.",
			Examples: []string{"Has the new MX record of example.com propagated yet?"}},
		{Kind: Zone.Name(), Action: "delegation", Description: "Asks the parent zone which name servers, host records and DS records it has for the zone, and compares them with the zone's. It sends queries to outside servers, so use it when the person asks.",
			Examples: []string{"Is example.com delegated to this server yet?", "Does the registrar have the DS record of example.com?"}},
		{Kind: Zone.Name(), Action: "lint", Description: "Checks a zone's records together, or records before they are saved: CNAMEs at the zone's name or beside other records, duplicates, records pointing at names without records or addresses, more than one SPF record.",
			Examples: []string{"Is anything wrong with the records of example.com?"}},
		{Kind: Zone.Name(), Action: "reverse", Description: "Creates the reverse zone of an address block the server owns, optionally with PTR records for the server's own addresses in it. A block smaller than a /24 gets a classless zone under the name its provider delegates, as RFC 2317 describes.",
			Examples: []string{"Set up reverse DNS for 203.0.113.0/24", "My provider delegated 8-29.113.0.203.in-addr.arpa for my /29"}},
		{Kind: Zone.Name(), Action: "export", Description: "Writes a zone as a zone file, as Knot DNS loads it before signing, which another server can import.",
			Examples: []string{"Give me the zone file of example.com"}},
		{Kind: Zone.Name(), Action: "notify", Description: "Tells a zone's secondary name servers it changed, so they copy it now rather than at their next check.",
			Examples: []string{"Make the secondaries of example.com pick up the change now"}},
		{Kind: Zone.Name(), Action: "sync", Description: "Sends every record Racksail keeps for an external zone to the outside DNS service that serves it, replacing what differs there.",
			Examples: []string{"Send example.com's records to my DNS provider again"}},
		{Kind: Nameservers.Name(), Description: "The server's name servers, which zones name: such as ns1 and ns2 of its domain, with their addresses. A reseller's customers' zones name the reseller's own names for them instead, which the reseller sets in its settings. Name servers inside a zone served here need host records, glue, at the registrar.",
			Examples: []string{"Use ns1.example.net and ns2.example.net as the server's name servers", "Which glue records does my registrar need?"}},
		{Kind: Settings.Name(), Description: "How the server's DNS works: the TTL, contact and signing algorithm zones have unless they choose their own, the records new zones get, where Knot DNS answers, and the local resolver.",
			Examples: []string{"Give new zones an MX record for mail.example.net", "Forward the server's DNS questions to 9.9.9.9"}},
	}
}

// InboxSources implements modules.InboxProvider: zones whose new
// key-signing key waits for its DS record at the registrar.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.bind(svc)
	return []inbox.Registration{{
		Name: "dns", Owner: "dns",
		Source: inbox.SourceFunc(func(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
			return m.inboxItems(ctx, q)
		}),
	}}
}

func (m *Module) inboxItems(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
	rd := m.store()
	if rd == nil {
		return nil, nil
	}
	query := store.Query{}
	if !q.All {
		if len(q.Scopes) == 0 {
			return nil, nil
		}
		query.Scopes = q.Scopes
	}
	zones, err := listTyped(ctx, rd, Zone, query)
	if err != nil {
		return nil, err
	}
	var out []inbox.Item
	for _, z := range zones {
		s := z.Status.DNSSEC
		if s == nil || !s.Waiting {
			continue
		}
		sum := sha256.Sum256([]byte(strings.Join(s.WaitingDS, "\n")))
		meta := z.Meta
		at := q.Now
		if s.CheckedAt != nil {
			at = *s.CheckedAt
		}
		out = append(out, inbox.Item{
			ID: "dns:ds:" + string(z.ID), Category: inbox.CategoryAlert, Severity: events.SeverityWarning,
			Code: "ds_waiting", Params: map[string]string{"zone": z.Spec.Name, "ds": strings.Join(s.WaitingDS, ", ")},
			Title:   "Give the new DS record of " + z.Spec.Name + " to its registrar",
			Message: "A new key-signing key waits until the parent zone has its DS record: " + strings.Join(s.WaitingDS, ", ") + ".",
			Time:    at, Subject: z.ID, Kind: z.Kind, Scope: z.Scope,
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the zone", Target: string(z.ID)}},
			Version: hex.EncodeToString(sum[:8]), Access: inbox.Access{Resource: &meta},
		})
	}
	return out, nil
}

// PlanTransition implements modules.TransitionPlanner. Turning the module
// off while zones exist has Knot DNS hand over the signed zones' keys, for
// the backups made while it is off, stops Knot DNS and the local resolver
// and points the server back at the resolvers it had, keeping the zones;
// turning it on again starts them, and Knot DNS loads the keys restores
// brought meanwhile. Removing it stops them the same way before its
// software goes.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	if req.To == modules.StateOn {
		serving, err := m.serving(ctx, req.Read, "")
		if err != nil || !serving {
			return reconcile.Plan{}, err
		}
		env, err := m.environment(ctx, req.Read, system.MachineFacts{})
		if err != nil {
			return reconcile.Plan{}, err
		}
		release := ReleaseZoneKeys.Titled("Load the DNSSEC keys restored while DNS was off", agent.Empty{})
		if !env.resolverOn("") {
			return reconcile.Plan{Steps: []agent.Step{
				StartServices.Titled("Start Knot DNS again", StopServicesInput{Units: []string{knotUnit}}),
				release,
			}}, nil
		}
		steps := []agent.Step{
			StartServices.Titled("Start Knot DNS and the local resolver again", StopServicesInput{Units: []string{knotUnit, unboundUnit}}),
			release,
		}
		if !env.settings.Resolver.KeepSystem {
			steps = append(steps, UseLocalResolver.Step(LocalResolverInput{Enable: true}))
		}
		return reconcile.Plan{Steps: steps}, nil
	}
	if req.To != modules.StateOff {
		return reconcile.Plan{}, nil
	}
	var steps []agent.Step
	if !req.Remove {
		zones, err := signedZones(ctx, req.Read, "")
		if err != nil {
			return reconcile.Plan{}, err
		}
		if len(zones) > 0 {
			steps = append(steps, HoldZoneKeys.Titled("Keep the zones' DNSSEC keys for the backups made while DNS is off", HoldKeysInput{Zones: zones}))
		}
	}
	steps = append(steps,
		UseLocalResolver.Titled("Put back the server's resolver settings", LocalResolverInput{Enable: false}),
		StopServices.Titled("Stop Knot DNS and the local resolver", StopServicesInput{Units: []string{unboundUnit, knotUnit}}),
	)
	if req.Remove {
		steps = append(steps, RemoveResolverConfig.Step(agent.Empty{}))
	}
	return reconcile.Plan{Steps: steps}, nil
}

// signedZones are the names of the zones a server serves and signs.
func signedZones(ctx context.Context, rd store.Reader, server store.ID) ([]string, error) {
	zones, err := allZones(ctx, rd)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, z := range zones {
		if z.Server == server && !z.Deleted() && z.Spec.mode() == ModePrimary && !z.Spec.DNSSEC.Disabled {
			out = append(out, z.Spec.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// systemActor is the module acting on its own, as for the edge's
// challenges.
var systemActor = auth.Actor{Type: auth.ActorSystem, Name: "dns"}
