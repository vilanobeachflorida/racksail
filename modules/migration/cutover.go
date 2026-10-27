package migration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// The cutover moves a migration's domains here. A day or so before, the
// records' TTLs come down, on the old server when the migration may change
// its zones, so the switch is seen within minutes. At the switch, what
// changed on the old server is copied once more and put in place, then the
// old server's zones point the names that pointed at it here, so visitors
// and mail come here even before the domains' name servers change; the
// plan says which name servers to delegate to, and which records to change
// where neither server serves a domain. Mail that still arrives on the old
// server meanwhile is caught up afterwards.

// defaultTTL is what records come down to before the switch.
const defaultTTL = 300

// ErrZonesReadOnly says the source can't have its zones changed.
var ErrZonesReadOnly = i18n.Define("migration.zones_read_only", http.StatusConflict,
	"This source's zones can't be changed by the migration. Turn off changing the old server's zones in the cutover settings, and lower the TTLs where the domains' DNS is hosted.")

// CutoverHookData is what migration.cutover.before and .after hooks get.
type CutoverHookData struct {
	Migration store.ID `json:"migration" doc:"The migration"`
	Name      string   `json:"name" doc:"What it is called"`
	Source    string   `json:"source" doc:"The kind of server it imports from"`
	Domains   []string `json:"domains" doc:"The domains that move"`
	// UpdateSource says the old server's zones change too.
	UpdateSource bool `json:"updateSource" doc:"Whether the old server's zones change too"`
}

// zonesOf are the zones a migration imported, by name.
func zonesOf(mig *store.Object[MigrationSpec, MigrationStatus]) []string {
	c := choose(mig.Spec, mig.Status.Inventory)
	var out []string
	for _, a := range c.accounts {
		for _, it := range a.items {
			if it.Type == capabilities.ItemDNSZone {
				out = append(out, it.DNSZone.Name)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// domainsOf are the names a migration's imported sites and mail domains
// answer on here.
func domainsOf(mig *store.Object[MigrationSpec, MigrationStatus]) []string {
	var out []string
	for _, it := range importedSites(mig) {
		out = append(out, siteNames(mig.Spec, it)...)
	}
	c := choose(mig.Spec, mig.Status.Inventory)
	for _, a := range c.accounts {
		for _, it := range a.items {
			if it.Type == capabilities.ItemMailDomain {
				d := it.MailDomain.Domain
				if to, ok := mig.Spec.Selection.Domains[d]; ok {
					d = to
				}
				out = append(out, d)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// zonePath is where the zone of a name was kept, as it was on the source
// before the migration changed it.
func zonePath(id store.ID, zone string) string {
	return remote.StagingDir(id) + "/zones/" + safeName(zone) + ".zone"
}

// keepOriginal keeps a zone as the source had it, the first time the
// migration changes it, for a rollback to put back.
func (m *Module) keepOriginal(ctx context.Context, id store.ID, zone string, data []byte) error {
	svc := m.services()
	p := zonePath(id, zone)
	if _, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: p, MaxBytes: 8 << 20}, agent.CallOptions{Owner: id}); err == nil {
		return nil
	}
	if _, err := agent.EnsureDir.Call(ctx, svc.Agent, agent.EnsureDirInput{Path: remote.StagingDir(id) + "/zones", Mode: 0o700}, agent.CallOptions{Owner: id}); err != nil {
		return err
	}
	_, err := agent.WriteFile.Call(ctx, svc.Agent, agent.WriteFileInput{Path: p, Content: data, Mode: 0o600}, agent.CallOptions{Owner: id})
	return err
}

// today is the date zone serials are written with.
func today() string { return time.Now().UTC().Format("20060102") }

// rewriteSourceZones changes the zones the migration imported on the
// source as rewrite says, keeping each as it was first, and returns those
// it changed.
func (m *Module) rewriteSourceZones(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], rep jobs.Reporter,
	rewrite func(zone string, data []byte, from []netip.Addr) ([]byte, error)) ([]string, error) {
	o, err := m.open(ctx, mig)
	if err != nil {
		return nil, err
	}
	zw, ok := o.inner.(source.ZoneWriter)
	if !ok || o.session == nil {
		return nil, ErrZonesReadOnly.New()
	}
	var changed []string
	zones := zonesOf(mig)
	for i, z := range zones {
		file, ok := zw.ZoneFile(z)
		if !ok {
			continue
		}
		rep.Progress(int64(i), int64(len(zones)), "Changing "+z+" on the old server")
		data, ok, err := o.session.ReadFile(ctx, file)
		if err != nil {
			return changed, err
		}
		if !ok {
			continue
		}
		if err := m.keepOriginal(ctx, mig.ID, z, data); err != nil {
			return changed, err
		}
		from := append([]netip.Addr{o.session.Addr()}, source.Addresses(z, z, data)...)
		out, err := rewrite(z, data, from)
		if err != nil {
			return changed, err
		}
		if err := o.session.UpdateZone(ctx, z, file, out); err != nil {
			return changed, err
		}
		changed = append(changed, z)
	}
	return changed, nil
}

func (m *Module) runPrepare(ctx context.Context, job *jobs.Job, raw json.RawMessage, rep jobs.Reporter) (any, error) {
	mig, _, err := m.migrationOf(ctx, raw)
	if err != nil {
		return nil, err
	}
	ttl := uint32(mig.Spec.Cutover.TTL)
	if ttl == 0 {
		ttl = defaultTTL
	}
	// Resolvers may keep a record as long as its TTL was before.
	var longest uint32
	c := choose(mig.Spec, mig.Status.Inventory)
	for _, a := range c.accounts {
		for _, it := range a.items {
			if it.Type != capabilities.ItemDNSZone {
				continue
			}
			longest = max(longest, it.DNSZone.TTL)
			for _, r := range it.DNSZone.Records {
				longest = max(longest, r.TTL)
			}
		}
	}
	var changed []string
	if mig.Spec.Cutover.UpdateSource {
		changed, err = m.rewriteSourceZones(ctx, mig, rep, func(z string, data []byte, _ []netip.Addr) ([]byte, error) {
			return source.RewriteZone(z, data, ttl, nil, nil, 0, today())
		})
		if err != nil {
			return nil, err
		}
	}
	now := time.Now().UTC()
	if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
		if st.Cutover == nil {
			st.Cutover = &CutoverState{}
		}
		st.Cutover.TTLLoweredAt = now
		st.Cutover.WaitUntil = now.Add(time.Duration(longest) * time.Second)
		st.Cutover.SourceZones = union(st.Cutover.SourceZones, changed)
	}); err != nil {
		return nil, err
	}
	return map[string]any{"zones": changed, "waitUntil": now.Add(time.Duration(longest) * time.Second)}, nil
}

func union(a, b []string) []string {
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

// serverAddresses are the addresses this server's sites are reached at:
// the network module's shared addresses as the world reaches them, or the
// server's own global addresses without it.
func (m *Module) serverAddresses(ctx context.Context) ([]netip.Addr, error) {
	svc := m.services()
	if addrs, err := capabilities.Addresses.Get(svc.Capabilities); err == nil {
		list, err := addrs.Addresses(ctx, svc.Store, capabilities.AddressFilter{Role: capabilities.AddressShared})
		if err == nil && len(list) > 0 {
			var out []netip.Addr
			for _, a := range list {
				if a.Public.IsValid() {
					out = append(out, a.Public)
				} else {
					out = append(out, a.IP)
				}
			}
			return out, nil
		}
	}
	own, err := remote.OwnAddresses(ctx, svc.Agent)
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, a := range own {
		if a.IsGlobalUnicast() && !a.IsLoopback() {
			out = append(out, a.Unmap())
		}
	}
	if len(out) == 0 {
		return nil, errors.New("this server has no address the domains could point at")
	}
	return out, nil
}

func (m *Module) runCutover(ctx context.Context, job *jobs.Job, raw json.RawMessage, rep jobs.Reporter) (any, error) {
	mig, args, err := m.migrationOf(ctx, raw)
	if err != nil {
		return nil, err
	}
	var in CutoverInput
	if len(args.Input) > 0 {
		if err := json.Unmarshal(args.Input, &in); err != nil {
			return nil, err
		}
	}
	svc := m.services()
	actor := job.Actor
	if actor == nil {
		actor = auth.System(ID)
	}
	domains := domainsOf(mig)
	hookData := CutoverHookData{Migration: mig.ID, Name: mig.Spec.Name, Source: mig.Spec.Source, Domains: domains, UpdateSource: mig.Spec.Cutover.UpdateSource}
	if svc.Hooks != nil {
		if err := svc.Hooks.Check(ctx, hooks.MigrationCutoverBefore, actor, hookData); err != nil {
			return nil, err
		}
	}
	if in.FinalSync {
		rep.Log(slog.LevelInfo, "copying what changed on the old server once more")
		states, failed, err := m.sync(ctx, mig, nil, rep)
		if err != nil {
			return nil, err
		}
		if failed > 0 {
			return nil, fmt.Errorf("%d copies failed, so nothing was switched", failed)
		}
		if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) { st.Transfers = mergeTransfers(st.Transfers, states) }); err != nil {
			return nil, err
		}
		if _, err := m.reload(ctx, mig, nil, rep); err != nil {
			return nil, err
		}
	}
	addrs, err := m.serverAddresses(ctx)
	if err != nil {
		return nil, err
	}
	var changed []string
	if mig.Spec.Cutover.UpdateSource {
		ttl := uint32(mig.Spec.Cutover.TTL)
		if ttl == 0 {
			ttl = defaultTTL
		}
		changed, err = m.rewriteSourceZones(ctx, mig, rep, func(z string, data []byte, from []netip.Addr) ([]byte, error) {
			return source.RewriteZone(z, data, ttl, from, addrs, 0, today())
		})
		if err != nil {
			return nil, err
		}
	}
	nameservers, manual := m.delegation(ctx, mig, domains, addrs)
	now := time.Now().UTC()
	if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
		if st.Cutover == nil {
			st.Cutover = &CutoverState{}
		}
		st.Cutover.SourceZones = union(st.Cutover.SourceZones, changed)
		st.Cutover.Nameservers, st.Cutover.Manual = nameservers, manual
		st.Stage, st.CutoverAt = StageCutover, now
	}); err != nil {
		return nil, err
	}
	if svc.Hooks != nil {
		svc.Hooks.Notify(ctx, hooks.MigrationCutoverAfter, actor, hookData)
	}
	data := CutoverData{Domains: domains, SourceZones: changed, Manual: len(manual)}
	m.publish(ctx, mig.ID, EventCutoverCompleted, events.SeverityNotice,
		fmt.Sprintf("%s switched %d domains to this server.", mig.Spec.Name, len(domains)), data)
	return data, nil
}

// delegation says where each domain's DNS should point once it moves: the
// name servers of the zones this server serves, and the records to make by
// hand for names no zone here serves.
func (m *Module) delegation(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], domains []string, addrs []netip.Addr) ([]string, []capabilities.DNSRecord) {
	svc := m.services()
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	var nameservers []string
	var manual []capabilities.DNSRecord
	for _, d := range domains {
		if err == nil {
			if zone, ok, zerr := dns.Zone(ctx, svc.Store, d); zerr == nil && ok {
				nameservers = append(nameservers, zone.Nameservers...)
				continue
			}
		}
		for _, a := range addrs {
			t := capabilities.DNSRecordType("A")
			if !a.Unmap().Is4() {
				t = "AAAA"
			}
			manual = append(manual, capabilities.DNSRecord{Name: d, Type: t, Value: a.Unmap().String(), TTL: defaultTTL})
		}
	}
	slices.Sort(nameservers)
	return slices.Compact(nameservers), manual
}

// restoreSourceZones puts back the zones a migration changed on the
// source, each as it was, with a serial newer than the one it has now.
func (m *Module) restoreSourceZones(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus]) error {
	if mig.Status.Cutover == nil || len(mig.Status.Cutover.SourceZones) == 0 {
		return nil
	}
	svc := m.services()
	o, err := m.open(ctx, mig)
	if err != nil {
		return err
	}
	zw, ok := o.inner.(source.ZoneWriter)
	if !ok || o.session == nil {
		return ErrZonesReadOnly.New()
	}
	for _, z := range mig.Status.Cutover.SourceZones {
		file, ok := zw.ZoneFile(z)
		if !ok {
			continue
		}
		orig, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: zonePath(mig.ID, z), MaxBytes: 8 << 20}, agent.CallOptions{Owner: mig.ID})
		if err != nil {
			return fmt.Errorf("the old server's %s as it was isn't kept: %w", z, err)
		}
		var serial uint32
		if now, ok, err := o.session.ReadFile(ctx, file); err == nil && ok {
			serial, _ = source.SerialOf(z, now)
		}
		out, err := source.RewriteZone(z, orig.Content, 0, nil, nil, serial, today())
		if err != nil {
			return err
		}
		if err := o.session.UpdateZone(ctx, z, file, out); err != nil {
			return err
		}
	}
	return nil
}
