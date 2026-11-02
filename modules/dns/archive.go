package dns

import (
	"context"
	"encoding/json"
	"path"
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
