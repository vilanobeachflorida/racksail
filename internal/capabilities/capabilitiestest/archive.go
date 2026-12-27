package capabilitiestest

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Archive is a fake of accounts.archive for some kinds and item types.
// Export answers with an item made from the resource, of the first type it
// takes, unless Exported says otherwise; Import gives every item an ID and
// lists what it was asked.
type Archive struct {
	// Err, when set, is what every call answers.
	Err error
	// Note, when set, is the code of a note an import makes of each item it
	// takes, as one that makes it otherwise than the archive has it.
	Note string

	kinds []string
	types []capabilities.ItemType

	mu       sync.Mutex
	exported map[store.ID]capabilities.ArchiveExport
	refused  map[store.ID]error
	imports  []capabilities.ArchiveImport
}

var _ capabilities.AccountArchive = (*Archive)(nil)

// NewArchive returns a fake exporting resources of kinds and importing
// items of types.
func NewArchive(kinds []string, types ...capabilities.ItemType) *Archive {
	return &Archive{kinds: kinds, types: types, exported: map[store.ID]capabilities.ArchiveExport{}, refused: map[store.ID]error{}}
}

// Exported sets what Export answers for a resource.
func (a *Archive) Exported(id store.ID, export capabilities.ArchiveExport) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.exported[id] = export
}

// Refused has Export fail for a resource.
func (a *Archive) Refused(id store.ID, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refused[id] = err
}

// Imports lists what Import was asked, in order.
func (a *Archive) Imports() []capabilities.ArchiveImport {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.imports)
}

// Kinds implements capabilities.AccountArchive.
func (a *Archive) Kinds() []string { return slices.Clone(a.kinds) }

// Types implements capabilities.AccountArchive.
func (a *Archive) Types() []capabilities.ItemType { return slices.Clone(a.types) }

// Export implements capabilities.AccountArchive.
func (a *Archive) Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	if a.Err != nil {
		return capabilities.ArchiveExport{}, a.Err
	}
	if !slices.Contains(a.kinds, r.Kind) {
		return capabilities.ArchiveExport{}, fmt.Errorf("%s isn't a kind this archive exports", r.Kind)
	}
	if !path.IsAbs(dir) {
		return capabilities.ArchiveExport{}, fmt.Errorf("the archive's directory %q isn't absolute", dir)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.refused[r.ID]; err != nil {
		return capabilities.ArchiveExport{}, err
	}
	if export, ok := a.exported[r.ID]; ok {
		return export, nil
	}
	if len(a.types) == 0 {
		return capabilities.ArchiveExport{}, nil
	}
	it := capabilities.ArchiveItem{
		Type: a.types[0], Key: string(a.types[0]) + ":" + string(r.ID), Title: string(r.ID), Resource: r.ID,
	}
	if err := setPayload(&it, r.ID); err != nil {
		return capabilities.ArchiveExport{}, err
	}
	return capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{it}}, nil
}

// setPayload gives an item the smallest valid payload of its type, named
// after the resource, as an export of a resource the fake knows nothing
// more about has.
func setPayload(it *capabilities.ArchiveItem, id store.ID) error {
	name := strings.ToLower(string(id))
	if _, suffix, ok := strings.Cut(name, "_"); ok {
		name = suffix
	}
	domain := name + ".example.com"
	switch it.Type {
	case capabilities.ItemPool:
		it.Pool = &capabilities.PoolItem{Name: name, Type: "btrfs", Disks: []capabilities.PoolDisk{{Slot: "disk1", Role: "data", Serial: name, SizeBytes: 1 << 40}}}
	case capabilities.ItemPlan:
		it.Plan = &capabilities.PlanItem{Name: it.Title}
	case capabilities.ItemDNSZone:
		it.DNSZone = &capabilities.DNSZoneItem{Name: domain, Records: []capabilities.DNSRecord{}}
	case capabilities.ItemCertificate:
		it.Certificate = &capabilities.CertificateItem{Hosts: []string{domain}}
	case capabilities.ItemDatabase:
		it.Database = &capabilities.DatabaseItem{Engine: "mariadb", Name: "db_" + name}
	case capabilities.ItemDatabaseUser:
		it.DatabaseUser = &capabilities.DatabaseUserItem{Engine: "mariadb", Username: "user_" + name}
	case capabilities.ItemMailDomain:
		it.MailDomain = &capabilities.MailDomainItem{Domain: domain}
	case capabilities.ItemMailbox:
		it.Mailbox = &capabilities.MailboxItem{Address: "box@" + domain}
	case capabilities.ItemMailAlias:
		it.MailAlias = &capabilities.MailAliasItem{Address: "alias@" + domain, Destinations: []string{"box@" + domain}}
	case capabilities.ItemAutoresponder:
		it.Autoresponder = &capabilities.AutoresponderItem{Address: "box@" + domain, Subject: "Away"}
	case capabilities.ItemSite:
		it.Site = &capabilities.SiteItem{Domain: domain, Runtime: "static"}
	case capabilities.ItemCronJob:
		it.CronJob = &capabilities.CronJobItem{Schedule: "@daily", Command: "true"}
	case capabilities.ItemSFTPUser:
		it.SFTPUser = &capabilities.SFTPUserItem{Username: "sftp-" + name}
	case capabilities.ItemShareUser:
		it.ShareUser = &capabilities.ShareUserItem{Username: "u" + name[:min(len(name), 31)]}
	case capabilities.ItemShareGroup:
		it.ShareGroup = &capabilities.ShareGroupItem{Name: "g" + name[:min(len(name), 31)]}
	case capabilities.ItemShare:
		it.Share = &capabilities.ShareItem{Name: "share-" + name}
	case capabilities.ItemApp:
		it.App = &capabilities.AppItem{Name: "app-" + name, Image: "docker.io/library/busybox:latest"}
	case capabilities.ItemVM:
		it.VM = &capabilities.VMItem{Name: it.Title, CPUs: 1, MemoryMB: 512, Firmware: "uefi", Disks: []capabilities.VMDisk{}}
	case capabilities.ItemCheck:
		it.Check = &capabilities.CheckItem{Name: name, Type: "http", Target: "https://" + domain + "/"}
	case capabilities.ItemAlertRule:
		it.AlertRule = &capabilities.AlertRuleItem{Name: name, Condition: "check"}
	case capabilities.ItemSiteAnalytics:
		it.SiteAnalytics = &capabilities.SiteAnalyticsItem{Site: "site:" + domain}
	default:
		return fmt.Errorf("item type %q", it.Type)
	}
	return nil
}

// Import implements capabilities.AccountArchive. The import must go to a
// scope every item is imported at, as ArchiveImport.Validate checks, and
// every item's data it names must be at an absolute path, as whoever
// builds an import resolves it.
func (a *Archive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if a.Err != nil {
		return capabilities.ArchivePlan{}, a.Err
	}
	if err := req.Validate(); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	var errs []error
	for _, d := range req.Data {
		if !path.IsAbs(d.Path) || path.Clean(d.Path) != d.Path {
			errs = append(errs, fmt.Errorf("the %s data of %s is at %q, which isn't a clean absolute path", d.Name, d.Item, d.Path))
		}
	}
	for _, it := range req.Items {
		if !slices.Contains(a.types, it.Type) {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "the module doesn't import " + string(it.Type) + " items"})
			continue
		}
		plan.IDs[it.Key] = store.NewID(strings.ReplaceAll(string(it.Type), "_", ""))
		if a.Note != "" {
			plan.Notes = append(plan.Notes, capabilities.ItemNote{Key: it.Key, Code: a.Note, Message: it.Key + " comes over otherwise"})
		}
	}
	if err := errors.Join(errs...); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.imports = append(a.imports, req)
	return plan, nil
}

// Importer is a fake of a provide.importer source holding an inventory.
// Use it through hooks.ScopedImporter, as the migration does, to see what
// the checks there refuse.
type Importer struct {
	// Err, when set, is what every call answers.
	Err       error
	Inventory hooks.ImportInventory
	// Transfer says how one item's data comes over; none without it.
	Transfer func(item capabilities.ArchiveItem) []hooks.ImportTransfer
}

var _ hooks.Importer = (*Importer)(nil)

// Scan implements hooks.Importer.
func (i *Importer) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	if i.Err != nil {
		return nil, i.Err
	}
	inv := i.Inventory
	return &inv, nil
}

// Transfers implements hooks.Importer.
func (i *Importer) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	if i.Err != nil {
		return nil, i.Err
	}
	var out []hooks.ImportTransfer
	for _, it := range items {
		if i.Transfer != nil {
			out = append(out, i.Transfer(it)...)
		}
	}
	return out, nil
}

// DNSProvider is a fake of a provide.dns service holding zones.
type DNSProvider struct {
	// Err, when set, is what every call answers.
	Err error

	mu    sync.Mutex
	zones map[string][]capabilities.DNSRecord
}

var _ hooks.DNSProvider = (*DNSProvider)(nil)

// NewDNSProvider returns a fake holding the zones named, with no records.
func NewDNSProvider(zones ...string) *DNSProvider {
	p := &DNSProvider{zones: map[string][]capabilities.DNSRecord{}}
	for _, z := range zones {
		p.zones[z] = nil
	}
	return p
}

// Zones implements hooks.DNSProvider.
func (p *DNSProvider) Zones(ctx context.Context) ([]string, error) {
	if p.Err != nil {
		return nil, p.Err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.zones))
	for z := range p.zones {
		out = append(out, z)
	}
	slices.Sort(out)
	return out, nil
}

// Records implements hooks.DNSProvider.
func (p *DNSProvider) Records(ctx context.Context, zone string) ([]capabilities.DNSRecord, error) {
	if p.Err != nil {
		return nil, p.Err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	records, ok := p.zones[zone]
	if !ok {
		return nil, store.ErrNotFound.New("what", zone)
	}
	return slices.Clone(records), nil
}

// SetRecords implements hooks.DNSProvider.
func (p *DNSProvider) SetRecords(ctx context.Context, zone string, set hooks.DNSRecordSet) error {
	if p.Err != nil {
		return p.Err
	}
	if err := set.Validate(); err != nil {
		return err
	}
	if !hooks.InDNSZone(set.Name, zone) {
		return fmt.Errorf("%s isn't in %s", set.Name, zone)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	records, ok := p.zones[zone]
	if !ok {
		return store.ErrNotFound.New("what", zone)
	}
	records = slices.DeleteFunc(records, func(r capabilities.DNSRecord) bool { return r.Name == set.Name && r.Type == set.Type })
	for _, v := range set.Values {
		records = append(records, capabilities.DNSRecord{Name: set.Name, Type: set.Type, TTL: set.TTL, Value: v})
	}
	p.zones[zone] = records
	return nil
}
