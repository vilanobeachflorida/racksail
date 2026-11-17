package migration

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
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
// records' TTLs come down in the old server's zones when the migration may
// change them, so the switch is seen within minutes; the domains whose
// zones it doesn't change are listed, for their TTLs to come down where
// their DNS is hosted. At the switch, what changed on the old server is
// copied once more and put in place, then the old server's zones point the
// names that pointed at it here, so visitors and mail come here even
// before the domains' name servers change. For the rest, the switch lists
// the name servers to delegate to and the records to make, in the zones
// this server serves and wherever else a domain's DNS is hosted: every
// name of the old server's zones that pointed at it, pointing here. Mail
// that still arrives on the old server meanwhile is caught up afterwards.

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

// inventoryZones are the zones of every account the source has, chosen or
// not, and of the source itself: the only zones a migration changes or
// puts back on the source.
func inventoryZones(inv *hooks.ImportInventory) map[string]bool {
	out := map[string]bool{}
	if inv == nil {
		return out
	}
	add := func(items []capabilities.ArchiveItem) {
		for _, it := range items {
			if it.Type == capabilities.ItemDNSZone && it.DNSZone != nil {
				out[it.DNSZone.Name] = true
			}
		}
	}
	add(inv.Items)
	for _, a := range inv.Accounts {
		add(a.Items)
	}
	return out
}

// siteDomains are the names a migration's imported sites answer on here.
func siteDomains(mig *store.Object[MigrationSpec, MigrationStatus]) []string {
	var out []string
	for _, it := range importedSites(mig) {
		for _, n := range siteNames(mig.Spec, it) {
			if !strings.HasPrefix(n, "*.") {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// mailDomains are the mail domains of a migration's chosen accounts, by
// their names here.
func mailDomains(mig *store.Object[MigrationSpec, MigrationStatus]) []string {
	var out []string
	c := choose(mig.Spec, mig.Status.Inventory)
	for _, a := range c.accounts {
		for _, it := range a.items {
			if it.Type == capabilities.ItemMailDomain {
				out = append(out, renamed(mig.Spec, it.MailDomain.Domain))
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// domainsOf are the names a migration's imported sites and mail domains
// answer on here.
func domainsOf(mig *store.Object[MigrationSpec, MigrationStatus]) []string {
	return union(siteDomains(mig), mailDomains(mig))
}

// renamed is a name of the source as it is called here: the selection
// renames domains, and the names under them with them.
func renamed(spec MigrationSpec, name string) string {
	name = strings.ToLower(name)
	best := ""
	for from := range spec.Selection.Domains {
		f := strings.ToLower(from)
		if (name == f || strings.HasSuffix(name, "."+f)) && len(f) > len(best) {
			best = f
		}
	}
	if best == "" {
		return name
	}
	for from, to := range spec.Selection.Domains {
		if strings.ToLower(from) == best {
			return strings.TrimSuffix(name, best) + strings.ToLower(to)
		}
	}
	return name
}

// covers reports whether a zone holds a name.
func covers(zone, name string) bool {
	return name == zone || strings.HasSuffix(name, "."+zone)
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
	var changed []string
	if mig.Spec.Cutover.UpdateSource {
		changed, err = m.rewriteSourceZones(ctx, mig, rep, func(z string, data []byte, _ []netip.Addr) ([]byte, error) {
			return source.RewriteZone(z, data, ttl, nil, nil, 0, today())
		})
		if err != nil {
			return nil, err
		}
	}
	// Resolvers may keep a record of a lowered zone as long as its TTL
	// was before.
	var longest uint32
	c := choose(mig.Spec, mig.Status.Inventory)
	for _, a := range c.accounts {
		for _, it := range a.items {
			if it.Type != capabilities.ItemDNSZone || !slices.Contains(changed, it.DNSZone.Name) {
				continue
			}
			longest = max(longest, it.DNSZone.TTL)
			for _, r := range it.DNSZone.Records {
				longest = max(longest, r.TTL)
			}
		}
	}
	// The names of zones it didn't change have their TTLs lowered where
	// their DNS is hosted.
	var byHand []string
	for _, d := range domainsOf(mig) {
		if !slices.ContainsFunc(changed, func(z string) bool { return covers(renamed(mig.Spec, z), d) }) {
			byHand = append(byHand, d)
		}
	}
	now := time.Now().UTC()
	out := PrepareData{Zones: changed, LowerByHand: byHand, TTL: int(ttl)}
	if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
		if st.Cutover == nil {
			st.Cutover = &CutoverState{}
		}
		st.Cutover.PreparedAt, st.Cutover.TTL, st.Cutover.LowerByHand = now, int(ttl), byHand
		if len(changed) > 0 {
			st.Cutover.TTLLoweredAt = now
			st.Cutover.WaitUntil = now.Add(time.Duration(longest) * time.Second)
			out.WaitUntil = st.Cutover.WaitUntil
		}
		st.Cutover.SourceZones = union(st.Cutover.SourceZones, changed)
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// PrepareData is what preparing the switch did.
type PrepareData struct {
	Zones       []string  `json:"zones,omitempty" doc:"The zones whose TTLs came down on the old server"`
	WaitUntil   time.Time `json:"waitUntil,omitzero" doc:"When resolvers have forgotten the lowered records' old TTLs"`
	LowerByHand []string  `json:"lowerByHand,omitempty" doc:"The domains whose TTLs to lower where their DNS is hosted"`
	TTL         int       `json:"ttl" doc:"The TTL records come down to, in seconds"`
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
	sw, err := m.planSwitch(ctx, mig, addrs, changed)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
		if st.Cutover == nil {
			st.Cutover = &CutoverState{}
		}
		st.Cutover.SourceZones = union(st.Cutover.SourceZones, changed)
		st.Cutover.Nameservers, st.Cutover.Manual, st.Cutover.Missing, st.Cutover.Remove = sw.nameservers, sw.manual, sw.missing, sw.remove
		st.Stage, st.CutoverAt = StageCutover, now
	}); err != nil {
		return nil, err
	}
	if svc.Hooks != nil {
		svc.Hooks.Notify(ctx, hooks.MigrationCutoverAfter, actor, hookData)
	}
	data := CutoverData{Domains: domains, SourceZones: changed, Manual: len(sw.manual) + len(sw.missing) + len(sw.remove)}
	m.publish(ctx, mig.ID, EventCutoverCompleted, events.SeverityNotice,
		fmt.Sprintf("%s switched %d domains to this server.", mig.Spec.Name, len(domains)), data)
	return data, nil
}

// switchPlan is what the switch leaves to people: the name servers to
// delegate to and the records to make or remove.
type switchPlan struct {
	nameservers             []string
	manual, missing, remove []capabilities.DNSRecord
}

// planSwitch works out the records of a migration's domains as they are
// once they point here: in the source's zones, every A and AAAA record
// that pointed at the old server, at its SSH address or its zones' apexes',
// points at this server's addresses instead, under the names the selection
// gives, and so does every SPF policy that named the old server's;
// domains the source has no zone for get their sites' addresses and their
// mail domains' MX. Zones the switch changed on the old server need
// nothing more; the records of names a zone here serves go to missing,
// unless the zone has them, and the rest to manual.
func (m *Module) planSwitch(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus], addrs []netip.Addr, changed []string) (switchPlan, error) {
	svc := m.services()
	ttl := uint32(mig.Spec.Cutover.TTL)
	if ttl == 0 {
		ttl = defaultTTL
	}
	var old []netip.Addr
	if a, err := m.sourceAddress(ctx, mig); err == nil {
		old = append(old, a)
	}
	pointHere := func(name string, t capabilities.DNSRecordType) ([]capabilities.DNSRecord, bool) {
		var out []capabilities.DNSRecord
		for _, a := range addrs {
			if (t == capabilities.DNSA) == a.Unmap().Is4() {
				out = append(out, capabilities.DNSRecord{Name: name, Type: t, Value: a.Unmap().String(), TTL: ttl})
			}
		}
		return out, len(out) > 0
	}
	var want, remove []capabilities.DNSRecord
	var zones []string
	c := choose(mig.Spec, mig.Status.Inventory)
	for _, a := range c.accounts {
		for _, it := range a.items {
			if it.Type != capabilities.ItemDNSZone {
				continue
			}
			z := it.DNSZone
			zones = append(zones, renamed(mig.Spec, z.Name))
			if slices.Contains(changed, z.Name) {
				continue
			}
			from := oldAddresses(z, old)
			for _, r := range z.Records {
				if r.Type == capabilities.DNSTXT {
					if spf, ok := source.SPFPointedAt(r.Value, from, addrs); ok {
						r.Value = spf
						want = append(want, capabilities.DNSRecord{Name: renamed(mig.Spec, r.Name), Type: r.Type, Value: renamedValue(mig.Spec, r), TTL: ttl})
					}
					continue
				}
				if !pointsAt(r, from) {
					continue
				}
				name := renamed(mig.Spec, r.Name)
				if here, ok := pointHere(name, r.Type); ok {
					want = append(want, here...)
				} else {
					remove = append(remove, capabilities.DNSRecord{Name: name, Type: r.Type, Value: r.Value, TTL: r.TTL})
				}
			}
		}
	}
	inZone := func(name string) bool {
		return slices.ContainsFunc(zones, func(z string) bool { return covers(z, name) })
	}
	for _, d := range siteDomains(mig) {
		if !inZone(d) {
			for _, t := range []capabilities.DNSRecordType{capabilities.DNSA, capabilities.DNSAAAA} {
				here, _ := pointHere(d, t)
				want = append(want, here...)
			}
		}
	}
	mx := strings.ToLower(strings.TrimSuffix(m.serverName(), "."))
	for _, d := range mailDomains(mig) {
		if !inZone(d) && capabilities.ValidDNSName(mx) && strings.Contains(mx, ".") {
			want = append(want, capabilities.DNSRecord{Name: d, Type: capabilities.DNSMX, Value: "10 " + mx, TTL: ttl})
		}
	}

	var out switchPlan
	dns, derr := capabilities.DNS.Get(svc.Capabilities)
	for _, r := range want {
		if derr != nil {
			out.manual = append(out.manual, r)
			continue
		}
		zone, ok, err := dns.Zone(ctx, svc.Store, r.Name)
		if err != nil {
			return out, err
		}
		if !ok {
			out.manual = append(out.manual, r)
			continue
		}
		out.nameservers = append(out.nameservers, zone.Nameservers...)
		if r.Type == capabilities.DNSMX {
			// The mail module keeps the MX of the mail domains a zone
			// here serves.
			continue
		}
		have, err := dns.Records(ctx, svc.Store, r.Name, r.Type)
		if err != nil {
			return out, err
		}
		if !slices.ContainsFunc(have, func(h capabilities.DNSRecord) bool { return h.Value == r.Value }) {
			out.missing = append(out.missing, r)
		}
	}
	for _, r := range remove {
		if derr == nil {
			if _, ok, err := dns.Zone(ctx, svc.Store, r.Name); err == nil && ok {
				continue
			}
		}
		out.remove = append(out.remove, r)
	}
	for _, d := range domainsOf(mig) {
		if derr == nil {
			if zone, ok, err := dns.Zone(ctx, svc.Store, d); err == nil && ok {
				out.nameservers = append(out.nameservers, zone.Nameservers...)
			}
		}
	}
	slices.Sort(out.nameservers)
	out.nameservers = slices.Compact(out.nameservers)
	byName := func(a, b capabilities.DNSRecord) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(string(a.Type), string(b.Type)), strings.Compare(a.Value, b.Value))
	}
	for _, list := range []*[]capabilities.DNSRecord{&out.manual, &out.missing, &out.remove} {
		slices.SortFunc(*list, byName)
		*list = slices.CompactFunc(*list, func(a, b capabilities.DNSRecord) bool { return byName(a, b) == 0 })
	}
	return out, nil
}

// sourceAddress is the address the migration reaches its source at over
// SSH.
func (m *Module) sourceAddress(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus]) (netip.Addr, error) {
	ssh := mig.Spec.Settings.SSH
	if ssh == nil || ssh.Host == "" {
		return netip.Addr{}, errors.New("the source isn't reached over SSH")
	}
	if a, err := netip.ParseAddr(strings.Trim(ssh.Host, "[]")); err == nil {
		return a.Unmap(), nil
	}
	own, err := remote.OwnAddresses(ctx, m.services().Agent)
	if err != nil {
		return netip.Addr{}, err
	}
	return remote.Address(ctx, ssh.Host, own, m.resolve)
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
	known := inventoryZones(mig.Status.Inventory)
	for _, z := range mig.Status.Cutover.SourceZones {
		if !known[z] {
			m.log().Warn("not putting back a zone the source's inventory doesn't have", "migration", mig.ID, "zone", z)
			continue
		}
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
