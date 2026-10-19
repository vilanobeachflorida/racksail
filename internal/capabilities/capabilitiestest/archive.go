package capabilitiestest

import (
	"context"
	"errors"
	"fmt"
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

	kinds []string
	types []capabilities.ItemType

	mu       sync.Mutex
	exported map[store.ID][]capabilities.ArchiveItem
	imports  []capabilities.ArchiveImport
}

var _ capabilities.AccountArchive = (*Archive)(nil)

// NewArchive returns a fake exporting resources of kinds and importing
// items of types.
func NewArchive(kinds []string, types ...capabilities.ItemType) *Archive {
	return &Archive{kinds: kinds, types: types, exported: map[store.ID][]capabilities.ArchiveItem{}}
}

// Exported sets the items Export answers with for a resource.
func (a *Archive) Exported(id store.ID, items ...capabilities.ArchiveItem) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.exported[id] = items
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
func (a *Archive) Export(ctx context.Context, rd store.Reader, r *store.Resource) ([]capabilities.ArchiveItem, error) {
	if a.Err != nil {
		return nil, a.Err
	}
	if !slices.Contains(a.kinds, r.Kind) {
		return nil, fmt.Errorf("%s isn't a kind this archive exports", r.Kind)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if items, ok := a.exported[r.ID]; ok {
		return slices.Clone(items), nil
	}
	if len(a.types) == 0 {
		return nil, nil
	}
	it := capabilities.ArchiveItem{
		Type: a.types[0], Key: string(a.types[0]) + ":" + string(r.ID), Title: string(r.ID),
		Resource: &capabilities.ArchivedResource{Kind: r.Kind, ID: r.ID, Spec: r.Spec, Labels: r.Labels},
	}
	if err := setPayload(&it); err != nil {
		return nil, err
	}
	return []capabilities.ArchiveItem{it}, nil
}

// setPayload gives an item an empty payload of its type, as an export of
// a resource the fake knows nothing more about has.
func setPayload(it *capabilities.ArchiveItem) error {
	switch it.Type {
	case capabilities.ItemPlan:
		it.Plan = &capabilities.PlanItem{Name: it.Title}
	case capabilities.ItemDNSZone:
		it.DNSZone = &capabilities.DNSZoneItem{Name: it.Title}
	case capabilities.ItemCertificate:
		it.Certificate = &capabilities.CertificateItem{}
	case capabilities.ItemDatabase:
		it.Database = &capabilities.DatabaseItem{Name: it.Title}
	case capabilities.ItemDatabaseUser:
		it.DatabaseUser = &capabilities.DatabaseUserItem{Username: it.Title}
	case capabilities.ItemMailDomain:
		it.MailDomain = &capabilities.MailDomainItem{Domain: it.Title}
	case capabilities.ItemMailbox:
		it.Mailbox = &capabilities.MailboxItem{Address: it.Title}
	case capabilities.ItemMailAlias:
		it.MailAlias = &capabilities.MailAliasItem{Address: it.Title}
	case capabilities.ItemAutoresponder:
		it.Autoresponder = &capabilities.AutoresponderItem{Address: it.Title}
	case capabilities.ItemSite:
		it.Site = &capabilities.SiteItem{Domain: it.Title, Runtime: "static"}
	case capabilities.ItemCronJob:
		it.CronJob = &capabilities.CronJobItem{}
	case capabilities.ItemSFTPUser:
		it.SFTPUser = &capabilities.SFTPUserItem{Username: it.Title}
	case capabilities.ItemShareUser:
		it.ShareUser = &capabilities.ShareUserItem{Username: it.Title}
	case capabilities.ItemShare:
		it.Share = &capabilities.ShareItem{Name: it.Title}
	case capabilities.ItemApp:
		it.App = &capabilities.AppItem{Name: it.Title}
	case capabilities.ItemVM:
		it.VM = &capabilities.VMItem{Name: it.Title}
	default:
		return fmt.Errorf("item type %q", it.Type)
	}
	return nil
}

// Import implements capabilities.AccountArchive.
func (a *Archive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if a.Err != nil {
		return capabilities.ArchivePlan{}, a.Err
	}
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	var errs []error
	for _, it := range req.Items {
		if err := it.Validate(); err != nil {
			errs = append(errs, err)
			continue
		}
		if !slices.Contains(a.types, it.Type) {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "the module doesn't import " + string(it.Type) + " items"})
			continue
		}
		plan.IDs[it.Key] = store.NewID(strings.ReplaceAll(string(it.Type), "_", ""))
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
	if err := inv.Validate(); err != nil {
		return nil, err
	}
	return &inv, nil
}

// Transfers implements hooks.Importer.
func (i *Importer) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	if i.Err != nil {
		return nil, i.Err
	}
	var out []hooks.ImportTransfer
	for _, it := range items {
		if i.Transfer == nil {
			continue
		}
		for _, t := range i.Transfer(it) {
			if err := t.Validate(); err != nil {
				return nil, err
			}
			out = append(out, t)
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
	if set.Name != zone && !strings.HasSuffix(set.Name, "."+zone) {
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
