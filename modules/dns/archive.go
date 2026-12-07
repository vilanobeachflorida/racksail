package dns

import (
	"context"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// archive is the DNS module's part of the portable account archive: each
// zone as a dns_zone item with the records people added, which other
// modules make again for their own resources, and its zone file.
type archive struct{ m *Module }

var _ capabilities.AccountArchive = (*archive)(nil)

// Kinds implements capabilities.AccountArchive.
func (a *archive) Kinds() []string { return []string{Zone.Name()} }

// Types implements capabilities.AccountArchive.
func (a *archive) Types() []capabilities.ItemType {
	return []capabilities.ItemType{capabilities.ItemDNSZone}
}

func zoneItemKey(name string) string { return string(capabilities.ItemDNSZone) + ":" + name }

// Export implements capabilities.AccountArchive.
func (a *archive) Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	var out capabilities.ArchiveExport
	z, err := Zone.Decode(r)
	if err != nil {
		return out, err
	}
	recs, err := zoneRecords(ctx, rd, z.ID)
	if err != nil {
		return out, err
	}
	item := capabilities.ArchiveItem{
		Type: capabilities.ItemDNSZone, Key: zoneItemKey(z.Spec.Name), Title: z.Spec.Name, Resource: z.ID,
		DNSZone: &capabilities.DNSZoneItem{Name: z.Spec.Name, TTL: z.Spec.TTL, Records: []capabilities.DNSRecord{}},
	}
	for _, rec := range recs {
		if _, kept := rec.Labels[capabilities.OwnerLabel]; kept {
			continue
		}
		pr := publicRecord(z, rec)
		pr.Owner = ""
		item.DNSZone.Records = append(item.DNSZone.Records, pr)
	}
	if z.Spec.mode() == ModePrimary {
		env, err := a.m.environment(ctx, rd, system.MachineFacts{})
		if err != nil {
			return out, err
		}
		b, err := a.m.buildZone(ctx, rd, z, env)
		if err != nil {
			return out, err
		}
		rel := "data/dns/" + z.Spec.Name + ".zone"
		item.Data = []capabilities.ItemData{{Name: "zone", Type: capabilities.ContentDNSZone, Format: capabilities.FormatZone}}
		out.Contents = append(out.Contents, capabilities.ArchiveContent{
			Type: capabilities.ContentDNSZone, Resource: z.ID, Item: item.Key, Name: "zone", Path: rel, Format: capabilities.FormatZone,
		})
		file := path.Join(dir, rel)
		out.Steps = append(out.Steps,
			agent.EnsureDir.Step(agent.EnsureDirInput{Path: path.Dir(file), Mode: 0o750, Parents: true}),
			agent.WriteFile.Titled("Write the zone file of "+z.Spec.Name, agent.WriteFileInput{Path: file, Content: b.file.Render(), Mode: 0o640}),
		)
	}
	out.Items = []capabilities.ArchiveItem{item}
	if z.Spec.TSIGKey != "" {
		if svc := a.m.services(); svc != nil && svc.Secrets != nil {
			v, err := svc.Secrets.Get(ctx, secrets.Ref(z.Spec.TSIGKey))
			if err != nil {
				return out, err
			}
			out.Secrets = append(out.Secrets, capabilities.ArchiveSecret{Item: item.Key, Name: "spec.tsigKey", Value: string(v)})
		}
	}
	return out, nil
}

// Import implements capabilities.AccountArchive: a zone for each dns_zone
// item, under the name the import gives it, with its records. A zone whose
// name this server has already is left out.
func (a *archive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	if err := req.Validate(); err != nil {
		return plan, err
	}
	for _, it := range req.Items {
		if it.Type != capabilities.ItemDNSZone || it.DNSZone == nil {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "the DNS module imports DNS zones only"})
			continue
		}
		from := cleanName(it.DNSZone.Name)
		name := cleanName(req.Domain(from))
		if !validZoneName(name) {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: name + " isn't a zone's name"})
			continue
		}
		if fe, ok := suffixField(ctx, "", name); !ok {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: fe.Message})
			continue
		}
		if existing, err := zoneByName(ctx, rd, name); err != nil {
			return plan, err
		} else if existing != nil {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: name + " is a zone on this server already"})
			continue
		}
		spec := ZoneSpec{Name: name, Mode: ModePrimary, TTL: it.DNSZone.TTL}
		if res, ok := req.Resources[it.Resource]; ok && it.Resource != "" {
			var kept ZoneSpec
			if err := json.Unmarshal(res.Spec, &kept); err == nil && kept.mode() == ModePrimary {
				spec = kept
			}
		}
		// Connections don't travel, and transfer keys travel as secrets.
		spec.Name, spec.Mode, spec.Connection, spec.Empty, spec.TSIGKey = name, ModePrimary, "", true, ""
		change := changeset.Change{Op: changeset.OpCreate, Kind: Zone.Name(), ID: store.NewID(Zone.Info().Prefix), Scope: req.Scope}
		// A key Knot DNS can't take would fail the zone's change, so it's
		// left behind like a missing one.
		if v, ok := req.Secret(it.Key, "spec.tsigKey"); ok && validKeyName(spec.Transfers.TSIGName) && validKeySecret(strings.TrimSpace(v)) {
			change.Secrets = map[string]string{"tsigKey": strings.TrimSpace(v)}
		} else {
			spec.Transfers.TSIGName, spec.Transfers.Algorithm = "", ""
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			return plan, err
		}
		change.Spec = raw
		plan.Changes = append(plan.Changes, change)
		plan.IDs[it.Key] = change.ID
		seen := map[string]bool{}
		for _, r := range it.DNSZone.Records {
			rel, ok := relativeName(r.Name, from)
			if !ok || !validRelativeName(rel) {
				continue
			}
			value, err := NormalizeValue(r.Type, r.Value)
			if err != nil {
				continue
			}
			key := rel + " " + string(r.Type) + " " + value
			if seen[key] {
				continue
			}
			seen[key] = true
			raw, err := json.Marshal(RecordSpec{Zone: change.ID, Name: rel, Type: r.Type, TTL: r.TTL, Value: value})
			if err != nil {
				return plan, err
			}
			plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: Record.Name(), Scope: req.Scope, Spec: raw})
		}
	}
	return plan, nil
}

var _ capabilities.ArchiveRestorer = (*archive)(nil)

// heldRecord is a record a backup kept of a zone: its ID there, when the
// backup's resources list it, and its settings.
type heldRecord struct {
	id     store.ID
	spec   RecordSpec
	labels map[string]string
}

// recordKey is what tells records apart within a zone: name, type and
// value, as a zone file has them.
func recordKey(name string, t RecordType, value string) string {
	return name + "\x00" + string(t) + "\x00" + value
}

func (h heldRecord) key() string { return recordKey(h.spec.Name, h.spec.Type, h.spec.Value) }

// Restore implements capabilities.ArchiveRestorer: the records people
// added to a zone that is still there come back as the backup has them.
// Those deleted since are made again and, with Replace, those changed are
// set back and those added since go. Records kept for sites, mail and the
// rest are their modules' to make, so they stay as they are, and a record
// that would clash with them now stays out.
func (a *archive) Restore(ctx context.Context, rd store.Reader, req capabilities.ArchiveRestore) ([]changeset.Change, error) {
	if req.Resource == nil || req.Resource.Kind != Zone.Name() || req.Item.DNSZone == nil {
		return nil, nil
	}
	z, err := Zone.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	held := heldRecords(z, req)
	list, err := zoneRecords(ctx, rd, z.ID)
	if err != nil {
		return nil, err
	}
	var kept, own []*store.Object[RecordSpec, RecordStatus]
	keptIDs := map[store.ID]bool{}
	for _, o := range list {
		if _, ok := o.Labels[capabilities.OwnerLabel]; ok {
			kept = append(kept, o)
			keptIDs[o.ID] = true
			continue
		}
		own = append(own, o)
	}
	byID := map[store.ID]*store.Object[RecordSpec, RecordStatus]{}
	byKey := map[string]*store.Object[RecordSpec, RecordStatus]{}
	for _, o := range own {
		byID[o.ID] = o
		if k := currentKey(o.Spec); byKey[k] == nil {
			byKey[k] = o
		}
	}
	// Each record the backup has is matched with the one it is now: the
	// same record, or one someone made again with the same value.
	type update struct {
		cur  *store.Object[RecordSpec, RecordStatus]
		spec RecordSpec
	}
	matched := map[store.ID]bool{}
	updated := map[store.ID]bool{}
	var updates []update
	var missing []heldRecord
	for _, h := range held {
		if h.id != "" && keptIDs[h.id] {
			continue
		}
		cur := byID[h.id]
		if cur == nil || matched[cur.ID] {
			if cur = byKey[h.key()]; cur != nil && matched[cur.ID] {
				cur = nil
			}
		}
		if cur == nil {
			missing = append(missing, h)
			continue
		}
		matched[cur.ID] = true
		if req.Replace && !sameRecord(cur.Spec, h.spec) {
			updates = append(updates, update{cur: cur, spec: h.spec})
			updated[cur.ID] = true
		}
	}
	// What the zone holds by name once the restore is done, which what
	// comes back has to fit beside: the records kept for others, and the
	// records people added that stay as they are.
	at := map[string][]RecordType{}
	for _, o := range kept {
		at[o.Spec.Name] = append(at[o.Spec.Name], o.Spec.Type)
	}
	// Deletes come first, so what comes back in their place passes
	// validation.
	var changes []changeset.Change
	for _, o := range own {
		switch {
		case req.Replace && !matched[o.ID]:
			changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: Record.Name(), ID: o.ID})
		case !updated[o.ID]:
			at[o.Spec.Name] = append(at[o.Spec.Name], o.Spec.Type)
		}
	}
	fits := func(s RecordSpec) (bool, error) {
		for _, t := range at[s.Name] {
			if clash(s.Type, t) != "" {
				return false, nil
			}
		}
		// A zone of its own at the name is delegated to with NS records,
		// which a CNAME can't share the name with.
		if s.Type == TypeCNAME && s.Name != Apex {
			child, err := zoneByName(ctx, rd, absoluteName(s.Name, z.Spec.Name))
			if err != nil {
				return false, err
			}
			if child != nil && !child.Deleted() && child.Spec.mode() == ModePrimary {
				return false, nil
			}
		}
		at[s.Name] = append(at[s.Name], s.Type)
		return true, nil
	}
	for _, u := range updates {
		ok, err := fits(u.spec)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		raw, err := json.Marshal(u.spec)
		if err != nil {
			return nil, err
		}
		changes = append(changes, changeset.Change{Op: changeset.OpUpdate, Kind: Record.Name(), ID: u.cur.ID, Scope: z.Scope, Spec: raw, Labels: u.cur.Labels})
	}
	for _, h := range missing {
		ok, err := fits(h.spec)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		raw, err := json.Marshal(h.spec)
		if err != nil {
			return nil, err
		}
		changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: Record.Name(), Scope: z.Scope, Spec: raw, Labels: h.labels})
	}
	return changes, nil
}

// heldRecords are the records people had added to a zone when the backup
// was taken, as the item lists them, with their IDs and settings from the
// backup's resources where those have them, in a stable order.
func heldRecords(z *store.Object[ZoneSpec, ZoneStatus], req capabilities.ArchiveRestore) []heldRecord {
	listed := map[string]capabilities.DNSRecord{}
	for _, r := range req.Item.DNSZone.Records {
		rel, ok := relativeName(r.Name, z.Spec.Name)
		if !ok || !validRelativeName(rel) {
			continue
		}
		value, err := NormalizeValue(r.Type, r.Value)
		if err != nil {
			continue
		}
		r.Value = value
		listed[recordKey(rel, r.Type, value)] = r
	}
	var out []heldRecord
	seen := map[string]bool{}
	for _, id := range slices.Sorted(maps.Keys(req.Resources)) {
		res := req.Resources[id]
		if res.Kind != Record.Name() {
			continue
		}
		var spec RecordSpec
		if json.Unmarshal(res.Spec, &spec) != nil || spec.Zone != z.ID {
			continue
		}
		value, err := NormalizeValue(spec.Type, spec.Value)
		if err != nil {
			continue
		}
		spec.Value = value
		h := heldRecord{id: id, spec: spec, labels: res.Labels}
		// The item leaves out the records kept for others.
		if _, ok := listed[h.key()]; !ok || seen[h.key()] {
			continue
		}
		seen[h.key()] = true
		out = append(out, h)
	}
	// Records the backup's resources don't list come back by their values
	// alone.
	for key, r := range listed {
		if seen[key] {
			continue
		}
		rel, _ := relativeName(r.Name, z.Spec.Name)
		out = append(out, heldRecord{spec: RecordSpec{Zone: z.ID, Name: rel, Type: r.Type, TTL: r.TTL, Value: r.Value}})
	}
	slices.SortFunc(out, func(a, b heldRecord) int { return strings.Compare(a.key(), b.key()) })
	return out
}

// currentKey is the key of a record as it is now, its value as a zone
// file has it.
func currentKey(s RecordSpec) string {
	value, err := NormalizeValue(s.Type, s.Value)
	if err != nil {
		value = s.Value
	}
	return recordKey(s.Name, s.Type, value)
}

// sameRecord reports whether a record has the settings a backup kept of
// it.
func sameRecord(cur, held RecordSpec) bool {
	return currentKey(cur) == recordKey(held.Name, held.Type, held.Value) && cur.TTL == held.TTL && cur.Comment == held.Comment
}
