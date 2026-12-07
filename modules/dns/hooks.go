package dns

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The configuration points the module offers system hooks.
const (
	pointConfig hooks.Point = "system.knot.config"
	pointZone   hooks.Point = "system.knot.zone"
)

// ErrConnectionInUse refuses deleting a connection zones still use.
var ErrConnectionInUse = i18n.Define("dns.connection_in_use", http.StatusConflict, "Zones still use this connection: {zones}. Delete them, or move them to another connection, first.")

// Hooks implements modules.HookProvider: new zones get their default
// records, deleted zones take their records with them, a connection stays
// while zones use it, an import is announced once its change set is
// applied, resellers' customers' zones follow the reseller's own names for
// the name servers, and the configuration points are checked as Knot DNS
// would check them.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.bind(svc)
	if svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil {
		_ = svc.Hooks.Registry.DeclareConfig(hooks.ConfigService{
			Point: pointConfig, Description: "Patches to the Knot DNS server configuration.", Check: checkKnotDoc,
		})
		_ = svc.Hooks.Registry.DeclareConfig(hooks.ConfigService{
			Point: pointZone, Description: "Patches to a zone's records before it is signed and published.", Check: checkZoneDoc,
		})
	}
	const owner = "module:dns"
	regs := []hooks.Registration{
		{
			Point: hooks.KindPoint(Zone.Name(), "create", changeset.StagePlan), Kind: hooks.Modify, Owner: owner,
			Label: "Default records", Failure: hooks.Block, Deadline: 5 * time.Second,
			OnModify: m.addDefaultRecords,
		},
		{
			Point: hooks.KindPoint(Zone.Name(), "delete", changeset.StagePlan), Kind: hooks.Modify, Owner: owner,
			Label: "Records of deleted zones", Failure: hooks.Block, Deadline: 5 * time.Second,
			OnModify: m.deleteZoneRecords,
		},
		{
			Point: hooks.KindPoint(Connection.Name(), "delete", changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			Failure: hooks.Block, Deadline: 2 * time.Second,
			OnValidate: m.connectionInUse,
		},
		{
			Point: hooks.KindPoint(Zone.Name(), "create", changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			Security: true, Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Names in use",
			OnValidate: m.namesInUse,
		},
	}
	for _, p := range importPoints() {
		regs = append(regs, hooks.Registration{Point: p, Kind: hooks.Observe, Owner: owner, Label: "Imports", OnObserve: m.announceImport})
	}
	var reg *hooks.Registry
	if svc != nil && svc.Hooks != nil {
		reg = svc.Hooks.Registry
	}
	return append(regs, m.observeNameservers(reg, owner)...)
}

// namesInUse keeps a new zone off the names someone else's sites and mail
// domains use here, as checkPlacement keeps it off their zones: the zone
// would decide where those names point, take their visitors and mail, and
// keep their owners from changing their own sites. The server's own name,
// which sites' temporary addresses are under, is the server's admins'.
// Only who may make zones for both owners may make it, as when the domain
// changes hands. Modules that are off keep their names, which come back
// with them.
func (m *Module) namesInUse(ctx context.Context, c *hooks.Context) error {
	reg := m.capabilities()
	rd, ok := store.ReaderFrom(ctx)
	if c.Change == nil || c.Change.Kind != Zone.Name() || reg == nil || !ok {
		return nil
	}
	var spec ZoneSpec
	if err := json.Unmarshal(c.Change.After, &spec); err != nil {
		return err
	}
	create := auth.KindPermission(Zone.Name(), "create")
	for _, p := range capabilities.DNSNames.Every(reg) {
		uses, err := p.Impl.NamesUnder(ctx, rd, spec.Name)
		if err != nil {
			return err
		}
		for _, u := range uses {
			if u.Scope == c.Change.Scope || actorMay(ctx, create, u.Scope) {
				continue
			}
			code := ErrNameInUse
			if u.Resource == "" {
				code = ErrServerName
			}
			return i18n.Invalid(i18n.Field("spec.name", code, "zone", spec.Name, "name", u.Name))
		}
	}
	return nil
}

// createsRecords reports whether a change set creates records in a zone.
func createsRecords(cs *changeset.ChangeSet, zone store.ID) bool {
	return slices.ContainsFunc(cs.Changes, func(c changeset.ResourceChange) bool {
		if c.Kind != Record.Name() || c.Op != changeset.OpCreate {
			return false
		}
		var spec RecordSpec
		return json.Unmarshal(c.After, &spec) == nil && spec.Zone == zone
	})
}

// addDefaultRecords gives a new zone the records of the server's default
// template, unless it is created empty, comes with records of its own, as
// an import does, or is served elsewhere.
func (m *Module) addDefaultRecords(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	settings, err := settingsOf(ctx, rd)
	if err != nil || settings.NoDefaultRecords {
		return err
	}
	template := settings.DefaultRecords
	if len(template) == 0 {
		template = DefaultTemplate
	}
	hostname := m.hostname(ctx)
	for _, i := range c.Changes {
		zc := c.ChangeSet.Changes[i]
		var spec ZoneSpec
		if err := json.Unmarshal(zc.After, &spec); err != nil {
			return err
		}
		if spec.Empty || spec.mode() != ModePrimary || isReverseZone(spec.Name) || createsRecords(c.ChangeSet, zc.ID) {
			continue
		}
		var addrs []capabilities.NetworkAddress
		if a, err := capabilities.Addresses.Get(m.capabilities()); err == nil {
			owner := capabilities.Owner{ID: zc.ID, Kind: zc.Kind, Scope: zc.Scope}
			if addrs, err = a.For(ctx, rd, owner); err != nil {
				return err
			}
		}
		// An account that runs on another server of the cluster is reached
		// there.
		if zc.Scope.Level == store.ScopeAccount {
			if list, ok, err := m.clusterAddresses(ctx, rd, zc.Scope.ID); err != nil {
				return err
			} else if ok {
				addrs = list
			}
		}
		values := environment{hostname: hostname}.templateFor(spec.Name, addrs)
		var changes []changeset.Change
		for _, t := range template {
			if lacks(t.Value, values) {
				continue
			}
			value, err := NormalizeValue(t.Type, expandTemplate(t.Value, values))
			if err != nil {
				continue
			}
			raw, err := json.Marshal(RecordSpec{Zone: zc.ID, Name: t.Name, Type: t.Type, TTL: t.TTL, Value: value})
			if err != nil {
				return err
			}
			changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: Record.Name(), Scope: zc.Scope, Spec: raw})
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// deleteZoneRecords deletes a zone's records with the zone, so undoing the
// delete brings them back too.
func (m *Module) deleteZoneRecords(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	deleting := map[store.ID]bool{}
	for _, ch := range c.ChangeSet.Changes {
		if ch.Op == changeset.OpDelete {
			deleting[ch.ID] = true
		}
	}
	for _, i := range c.Changes {
		recs, err := zoneRecords(ctx, rd, c.ChangeSet.Changes[i].ID)
		if err != nil {
			return err
		}
		var changes []changeset.Change
		for _, r := range recs {
			if !deleting[r.ID] {
				changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: Record.Name(), ID: r.ID})
			}
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// connectionInUse keeps a connection while external zones use it.
func (m *Module) connectionInUse(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		if rd = m.store(); rd == nil {
			return nil
		}
	}
	if c.Change == nil {
		return nil
	}
	zones, _, err := Zone.List(ctx, rd, store.Query{Index: map[string]string{"connection": string(c.Change.ID)}, Limit: 20})
	if err != nil {
		return err
	}
	var names []string
	for _, z := range zones {
		names = append(names, z.Spec.Name)
	}
	if len(names) > 0 {
		return ErrConnectionInUse.New("zones", strings.Join(names, ", "))
	}
	return nil
}

// hostname asks the server its name, for templates that name it.
func (m *Module) hostname(ctx context.Context) string {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return ""
	}
	facts, err := agentFacts(ctx, svc)
	if err != nil {
		return ""
	}
	if facts.FQDN != "" {
		return cleanName(facts.FQDN)
	}
	return cleanName(facts.Hostname)
}

// agentFacts asks the server about itself.
func agentFacts(ctx context.Context, svc *modules.Services) (system.MachineFacts, error) {
	return agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
}
