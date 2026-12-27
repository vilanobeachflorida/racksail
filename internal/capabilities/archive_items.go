package capabilities

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// ItemType is what an archive item is.
type ItemType string

// Item types.
const (
	ItemPool          ItemType = "pool"
	ItemPlan          ItemType = "plan"
	ItemDNSZone       ItemType = "dns_zone"
	ItemCertificate   ItemType = "certificate"
	ItemDatabase      ItemType = "database"
	ItemDatabaseUser  ItemType = "database_user"
	ItemMailDomain    ItemType = "mail_domain"
	ItemMailbox       ItemType = "mailbox"
	ItemMailAlias     ItemType = "mail_alias"
	ItemAutoresponder ItemType = "autoresponder"
	ItemSite          ItemType = "site"
	ItemCronJob       ItemType = "cron_job"
	ItemSFTPUser      ItemType = "sftp_user"
	ItemShareUser     ItemType = "share_user"
	ItemShareGroup    ItemType = "share_group"
	ItemShare         ItemType = "share"
	ItemApp           ItemType = "app"
	ItemVM            ItemType = "vm"
	ItemCheck         ItemType = "check"
	ItemAlertRule     ItemType = "alert_rule"
	ItemSiteAnalytics ItemType = "site_analytics"
)

// ItemOrder is the order items are imported in, so that what an item
// refers to is there first: pools before the shares, apps and VMs on them,
// databases before the sites that use them, mail domains before their
// mailboxes, share users before the share groups that list them as members
// and both before the shares they reach, checks before the alert rules
// that watch them, and sites before their analytics. It follows how items
// refer to each other, not the resources made of them: one importer takes
// share users, groups and shares together, and makes the groups first,
// since a share user's resource names the groups it is in.
var ItemOrder = []ItemType{
	ItemPool, ItemPlan, ItemDNSZone, ItemCertificate, ItemDatabase, ItemDatabaseUser, ItemMailDomain, ItemMailbox,
	ItemMailAlias, ItemAutoresponder, ItemSite, ItemCronJob, ItemSFTPUser, ItemShareUser, ItemShareGroup, ItemShare, ItemApp, ItemVM,
	ItemCheck, ItemAlertRule, ItemSiteAnalytics,
}

// itemLevels are the scope levels items of each type are imported at; the
// types it leaves out are an account's things alone.
var itemLevels = map[ItemType][]store.ScopeLevel{
	// A pool is the disks of a source, such as a home server's, that become
	// this server's own.
	ItemPool: {store.ScopeServer},
	// A plan belongs to whoever sells it: the server's admins or a reseller.
	ItemPlan: {store.ScopeServer, store.ScopeReseller},
	// Share users and groups, shares, apps and VMs are an account's in an
	// account's archive, and the server's on a home server a migration
	// reads.
	ItemShareUser:  {store.ScopeAccount, store.ScopeServer},
	ItemShareGroup: {store.ScopeAccount, store.ScopeServer},
	ItemShare:      {store.ScopeAccount, store.ScopeServer},
	ItemApp:        {store.ScopeAccount, store.ScopeServer},
	ItemVM:         {store.ScopeAccount, store.ScopeServer},
}

// Levels returns the scope levels items of the type are imported at: the
// server for pools, the server or a reseller for plans, an account or the
// server for share users and groups, shares, apps and VMs, and an account
// for everything else.
func (t ItemType) Levels() []store.ScopeLevel {
	if levels, ok := itemLevels[t]; ok {
		return slices.Clone(levels)
	}
	return []store.ScopeLevel{store.ScopeAccount}
}

// At reports whether items of the type are imported at a scope level.
func (t ItemType) At(level store.ScopeLevel) bool {
	if levels, ok := itemLevels[t]; ok {
		return slices.Contains(levels, level)
	}
	return level == store.ScopeAccount
}

// SortItems orders items as ItemOrder imports them, keeping the order of
// items of one type.
func SortItems(items []ArchiveItem) {
	slices.SortStableFunc(items, func(a, b ArchiveItem) int {
		return slices.Index(ItemOrder, a.Type) - slices.Index(ItemOrder, b.Type)
	})
}

// ArchiveItem is one thing an account has, in terms every module and every
// migration source understands. Exactly one of the typed fields is set,
// the one Type names. Items say what their data is, never where it is, and
// carry no secret values: an archive keeps those in its secrets file.
type ArchiveItem struct {
	Type ItemType `json:"type" enum:"pool,plan,dns_zone,certificate,database,database_user,mail_domain,mailbox,mail_alias,autoresponder,site,cron_job,sftp_user,share_user,share_group,share,app,vm,check,alert_rule,site_analytics" doc:"What the item is"`
	// Key identifies the item within the archive or the migration, and is
	// how items, contents, secrets and transfers refer to it, such as
	// "site:example.com" or "database:acme_wp".
	Key string `json:"key" doc:"What identifies the item, and how other items refer to it" example:"site:example.com"`
	// Title names the item for people, such as in a migration's plan.
	Title string `json:"title" doc:"What the item is called, for people" example:"example.com"`
	// Resource is the ID of the resource the item was exported from, among
	// the manifest's resources, in archives Racksail made: an importer that
	// knows its kind recreates it as it was, with the settings the typed
	// fields don't carry.
	Resource store.ID `json:"resource,omitempty" doc:"The resource the item was exported from, when Racksail made the archive"`
	// Data says what the item's data is: its files, dumps, mail or disks.
	Data []ItemData `json:"data,omitempty" doc:"What the item's data is"`

	Pool          *PoolItem          `json:"pool,omitempty" doc:"A pool of disks a source keeps its data on"`
	Plan          *PlanItem          `json:"plan,omitempty" doc:"A hosting plan"`
	DNSZone       *DNSZoneItem       `json:"dnsZone,omitempty" doc:"A DNS zone with its records"`
	Certificate   *CertificateItem   `json:"certificate,omitempty" doc:"A certificate"`
	Database      *DatabaseItem      `json:"database,omitempty" doc:"A database"`
	DatabaseUser  *DatabaseUserItem  `json:"databaseUser,omitempty" doc:"A database user with its grants"`
	MailDomain    *MailDomainItem    `json:"mailDomain,omitempty" doc:"A domain that receives mail"`
	Mailbox       *MailboxItem       `json:"mailbox,omitempty" doc:"A mailbox"`
	MailAlias     *MailAliasItem     `json:"mailAlias,omitempty" doc:"An alias or forwarder"`
	Autoresponder *AutoresponderItem `json:"autoresponder,omitempty" doc:"An automatic reply"`
	Site          *SiteItem          `json:"site,omitempty" doc:"A site"`
	CronJob       *CronJobItem       `json:"cronJob,omitempty" doc:"A scheduled job"`
	SFTPUser      *SFTPUserItem      `json:"sftpUser,omitempty" doc:"A user who reaches files over SFTP"`
	ShareUser     *ShareUserItem     `json:"shareUser,omitempty" doc:"A user of file shares"`
	ShareGroup    *ShareGroupItem    `json:"shareGroup,omitempty" doc:"A group of share users given access together"`
	Share         *ShareItem         `json:"share,omitempty" doc:"A file share"`
	App           *AppItem           `json:"app,omitempty" doc:"A container app"`
	VM            *VMItem            `json:"vm,omitempty" doc:"A virtual machine"`
	Check         *CheckItem         `json:"check,omitempty" doc:"A check run on a schedule"`
	AlertRule     *AlertRuleItem     `json:"alertRule,omitempty" doc:"A rule that fires an alert"`
	SiteAnalytics *SiteAnalyticsItem `json:"siteAnalytics,omitempty" doc:"A site's visitor analytics"`
}

// payloads maps item types to the field of ArchiveItem that holds them.
var payloads = map[ItemType]string{
	ItemPool: "Pool", ItemPlan: "Plan", ItemDNSZone: "DNSZone", ItemCertificate: "Certificate", ItemDatabase: "Database",
	ItemDatabaseUser: "DatabaseUser", ItemMailDomain: "MailDomain", ItemMailbox: "Mailbox", ItemMailAlias: "MailAlias",
	ItemAutoresponder: "Autoresponder", ItemSite: "Site", ItemCronJob: "CronJob", ItemSFTPUser: "SFTPUser",
	ItemShareUser: "ShareUser", ItemShareGroup: "ShareGroup", ItemShare: "Share", ItemApp: "App", ItemVM: "VM",
	ItemCheck: "Check", ItemAlertRule: "AlertRule", ItemSiteAnalytics: "SiteAnalytics",
}

// maxItemData bounds the data of one item.
const maxItemData = 64

// Validate checks that an item has a key and a title, that the typed field
// set is the one its type names, that its data are named once each, and
// every field of its typed field, as strictly as the modules that import
// it hand them to programs: names, addresses, paths and ports have the
// shapes their fields name, and text is one line without control
// characters. Archives come from downloads people bring back and
// migrations from other servers and importers, add-ons' among them, so
// nothing in an item is trusted further than this.
func (it ArchiveItem) Validate() error {
	field, ok := payloads[it.Type]
	switch {
	case !ok:
		return fmt.Errorf("item %q: type %q", it.Key, it.Type)
	case it.Key == "":
		return fmt.Errorf("a %s item has no key", it.Type)
	case !ValidItemKey(it.Key):
		return fmt.Errorf("a %s item has the key %q: keys have up to 255 characters without spaces or control characters, not starting with . or -", it.Type, it.Key)
	case it.Title == "":
		return fmt.Errorf("item %s has no title", it.Key)
	case !lineOf(it.Title, maxTitle):
		return fmt.Errorf("item %s has a title that isn't one line of up to %d characters", it.Key, maxTitle)
	case it.Resource != "" && !it.Resource.Valid():
		return fmt.Errorf("item %s comes from %q, which isn't a resource's ID", it.Key, it.Resource)
	case len(it.Data) > maxItemData:
		return fmt.Errorf("item %s has more than %d data", it.Key, maxItemData)
	}
	v := reflect.ValueOf(it)
	var errs []error
	for _, t := range ItemOrder {
		name := payloads[t]
		set := !v.FieldByName(name).IsNil()
		switch {
		case name == field && !set:
			errs = append(errs, fmt.Errorf("item %s is a %s without its %s", it.Key, it.Type, t))
		case name != field && set:
			errs = append(errs, fmt.Errorf("item %s is a %s, but has a %s too", it.Key, it.Type, t))
		}
	}
	names := map[string]bool{}
	for _, d := range it.Data {
		if err := d.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("item %s: %w", it.Key, err))
		}
		if names[d.Name] {
			errs = append(errs, fmt.Errorf("item %s has two data called %s", it.Key, d.Name))
		}
		names[d.Name] = true
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if err := it.validatePayload(); err != nil {
		return fmt.Errorf("item %s: %w", it.Key, err)
	}
	return nil
}

// validatePayload checks the typed field of an item whose type and payload
// agree.
func (it ArchiveItem) validatePayload() error {
	switch it.Type {
	case ItemPool:
		return it.Pool.Validate()
	case ItemPlan:
		return it.Plan.Validate()
	case ItemDNSZone:
		return it.DNSZone.Validate()
	case ItemCertificate:
		return it.Certificate.Validate()
	case ItemDatabase:
		return it.Database.Validate()
	case ItemDatabaseUser:
		return it.DatabaseUser.Validate()
	case ItemMailDomain:
		return it.MailDomain.Validate()
	case ItemMailbox:
		return it.Mailbox.Validate()
	case ItemMailAlias:
		return it.MailAlias.Validate()
	case ItemAutoresponder:
		return it.Autoresponder.Validate()
	case ItemSite:
		return it.Site.Validate()
	case ItemCronJob:
		return it.CronJob.Validate()
	case ItemSFTPUser:
		return it.SFTPUser.Validate()
	case ItemShareUser:
		return it.ShareUser.Validate()
	case ItemShareGroup:
		return it.ShareGroup.Validate()
	case ItemShare:
		return it.Share.Validate()
	case ItemApp:
		return it.App.validate(it)
	case ItemVM:
		return it.VM.validate(it)
	case ItemCheck:
		return it.Check.Validate()
	case ItemAlertRule:
		return it.AlertRule.Validate()
	case ItemSiteAnalytics:
		return it.SiteAnalytics.validate(it)
	}
	return nil
}

// DataNamed returns the item's data of a name.
func (it ArchiveItem) DataNamed(name string) (ItemData, bool) {
	i := slices.IndexFunc(it.Data, func(d ItemData) bool { return d.Name == name })
	if i < 0 {
		return ItemData{}, false
	}
	return it.Data[i], true
}

// PoolItem is a pool of disks a source keeps its data on, such as an Unraid
// server's array or one of its pools. Only a source's inventory has pools,
// never an account's archive: the migration has the storage module adopt
// them (StorageAllocation.Adopt) when the disks are moved into this server.
type PoolItem struct {
	// Name is the pool's on the source, which mounted and adopt transfers'
	// paths start with for data anywhere in it, as Unraid's /mnt/user has
	// an array's disks together.
	Name string `json:"name" doc:"The pool's name on the source" example:"array"`
	// Type is parity for disks that each keep a file system of their own
	// beside disks of parity, as Unraid's array does, and btrfs, zfs or xfs
	// for a pool that is one file system on its disks.
	Type  string     `json:"type" enum:"parity,btrfs,zfs,xfs" doc:"How the source keeps the pool: disks with file systems of their own and parity, or one file system"`
	Disks []PoolDisk `json:"disks" doc:"Its disks"`
	// Encrypted says its file systems are in LUKS containers, opened with
	// the item's key secret, the key file the source opens them with.
	Encrypted bool `json:"encrypted,omitempty" doc:"Whether its file systems are encrypted, opened with the key the source keeps"`
}

// PoolDisk is a disk of a source's pool.
type PoolDisk struct {
	// Slot is the disk's place in the pool on the source, such as disk1 or
	// parity2. The data disks of a parity pool are mounted one by one too,
	// so mounted and adopt transfers' paths may start with their slots.
	Slot string `json:"slot" doc:"The disk's place in the pool on the source" example:"disk1"`
	// Role is data for a disk that holds files, or a part of the pool's
	// file system, and parity for a parity pool's disks of parity.
	Role string `json:"role" enum:"data,parity" doc:"Whether the disk holds files or parity"`
	// Serial finds the disk among this server's once it is moved in.
	Serial    string `json:"serial" doc:"The disk's serial number, which finds it once it is moved in" example:"WD-WX12D3456789"`
	SizeBytes int64  `json:"sizeBytes" doc:"The disk's size, in bytes"`
	// FileSystem is a parity pool's data disk's own: xfs, btrfs or zfs.
	FileSystem string `json:"fileSystem,omitempty" enum:"xfs,btrfs,zfs" doc:"The file system of a parity pool's data disk"`
	// Encrypted says this disk keeps its file system in a LUKS container,
	// for a pool whose disks aren't all encrypted; Encrypted on the pool
	// says all of them are.
	Encrypted bool `json:"encrypted,omitempty" doc:"Whether this disk's file system is encrypted, when only some of the pool's disks are"`
}

var poolNamePattern = lazyregexp.New(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// PoolTypes are the types of pools a source keeps.
var PoolTypes = []string{"parity", "btrfs", "zfs", "xfs"}

// maxSerial bounds a disk's serial number, in characters, and maxPoolDisks
// a pool's disks.
const (
	maxSerial    = 128
	maxPoolDisks = 256
)

// Validate checks that a pool has a name, a type and disks, each in a slot
// of its own and found by its serial, and that a parity pool's data disks
// say their file systems.
func (p PoolItem) Validate() error {
	switch {
	case !poolNamePattern.MatchString(p.Name):
		return fmt.Errorf("the pool %q needs a name of lowercase letters, digits, - and _", p.Name)
	case !slices.Contains(PoolTypes, p.Type):
		return fmt.Errorf("the pool %s has the type %q", p.Name, p.Type)
	case len(p.Disks) == 0:
		return fmt.Errorf("the pool %s has no disks", p.Name)
	case len(p.Disks) > maxPoolDisks:
		return fmt.Errorf("the pool %s has more than %d disks", p.Name, maxPoolDisks)
	}
	var errs []error
	slots, serials := map[string]bool{}, map[string]bool{}
	data := 0
	for _, d := range p.Disks {
		switch {
		// A parity pool's data disks are found by their slots beside the
		// pool's name, so none may be called as the pool is.
		case !poolNamePattern.MatchString(d.Slot) || slots[d.Slot] || p.Type == "parity" && d.Slot == p.Name:
			errs = append(errs, fmt.Errorf("the pool %s has a disk in the slot %q, which isn't a name of its own", p.Name, d.Slot))
		case !lineOf(d.Serial, maxSerial) || serials[d.Serial]:
			errs = append(errs, fmt.Errorf("the disk in %s of the pool %s needs a serial number of its own, one line of up to %d characters", d.Slot, p.Name, maxSerial))
		case d.SizeBytes <= 0:
			errs = append(errs, fmt.Errorf("the disk in %s of the pool %s has no size", d.Slot, p.Name))
		case d.Role != "data" && d.Role != "parity" || d.Role == "parity" && p.Type != "parity":
			errs = append(errs, fmt.Errorf("the disk in %s of the pool %s has the role %q", d.Slot, p.Name, d.Role))
		case p.Type == "parity" && d.Role == "data" && !slices.Contains([]string{"xfs", "btrfs", "zfs"}, d.FileSystem):
			errs = append(errs, fmt.Errorf("the data disk in %s of the pool %s needs its file system", d.Slot, p.Name))
		}
		slots[d.Slot], serials[d.Serial] = true, true
		if d.Role == "data" {
			data++
		}
	}
	if data == 0 {
		errs = append(errs, fmt.Errorf("the pool %s has no disk that holds its data", p.Name))
	}
	return errors.Join(errs...)
}

// Places returns the names a pool's data is found by, which mounted and
// adopt transfers' paths start with: the pool's own name, and the slots of
// a parity pool's data disks.
func (p PoolItem) Places() []string {
	out := []string{p.Name}
	if p.Type == "parity" {
		for _, d := range p.Disks {
			if d.Role == "data" {
				out = append(out, d.Slot)
			}
		}
	}
	return out
}

// PlanItem is a hosting plan.
type PlanItem struct {
	Name string `json:"name" doc:"The plan's name" example:"Starter"`
	// Limits are by the name of the hosting.usage meter they cap, such as
	// web.sites or mail.storage.
	Limits map[string]int64 `json:"limits,omitempty" doc:"Its limits, by the name of the meter each caps"`
	// Features are what the plan turns on, such as shell access.
	Features []string `json:"features,omitempty" doc:"What the plan turns on, such as shell access"`
}

// DNSZoneItem is a DNS zone.
type DNSZoneItem struct {
	Name string `json:"name" doc:"The zone's name" example:"example.com"`
	// TTL is the zone's default, in seconds.
	TTL     uint32      `json:"ttl,omitempty" doc:"The zone's default TTL, in seconds"`
	Records []DNSRecord `json:"records,omitempty" doc:"The zone's records, those Racksail makes for what it serves left out"`
}

// CertificateItem is a certificate, whose chain is its pem data and whose
// private key travels in the archive's secrets as key. A migration's
// source that keeps the chain in one file with the key sends the chain as
// the chain secret instead, so the file is never copied.
type CertificateItem struct {
	Hosts    []string  `json:"hosts" doc:"The names it is for"`
	NotAfter time.Time `json:"notAfter,omitzero" doc:"When it expires"`
}

// DatabaseItem is a database, whose dump is its sql data.
type DatabaseItem struct {
	// Engine is mariadb, mysql, percona or postgresql.
	Engine  string `json:"engine" doc:"The engine it ran on" example:"mariadb"`
	Version string `json:"version,omitempty" doc:"The engine's version it ran on"`
	Name    string `json:"name" doc:"The database's name" example:"acme_wp"`
	Charset string `json:"charset,omitempty" doc:"Its default character set"`
}

// DatabaseUserItem is a database user, whose password hash travels in the
// archive's secrets as passwordHash.
type DatabaseUserItem struct {
	Engine   string `json:"engine" doc:"The engine it is a user of" example:"mariadb"`
	Username string `json:"username" doc:"The user's name" example:"acme_wp"`
	// Hosts are where it may connect from, as the engine writes them.
	Hosts  []string        `json:"hosts,omitempty" doc:"Where it may connect from"`
	Grants []DatabaseGrant `json:"grants,omitempty" doc:"What it may do in which databases"`
}

// DatabaseGrant is what a database user may do in one database.
type DatabaseGrant struct {
	// Database is the key of the database item.
	Database   string   `json:"database" doc:"The key of the database item" example:"database:acme_wp"`
	Privileges []string `json:"privileges" doc:"The privileges, as the engine names them, or ALL" example:"ALL"`
}

// MailDomainItem is a domain that receives mail.
type MailDomainItem struct {
	Domain string `json:"domain" doc:"The domain" example:"example.com"`
	// CatchAll is where mail to addresses nobody has goes; refused when
	// empty.
	CatchAll string `json:"catchAll,omitempty" doc:"Where mail to addresses nobody has goes"`
}

// MailboxItem is a mailbox, whose mail is its maildir data and whose
// password hash travels in the archive's secrets as passwordHash.
type MailboxItem struct {
	Address    string `json:"address" doc:"The mailbox's address" example:"jo@example.com"`
	Name       string `json:"name,omitempty" doc:"Its owner's name"`
	QuotaBytes int64  `json:"quotaBytes,omitempty" doc:"Its quota in bytes; none when left out"`
}

// MailAliasItem is an alias, or a forwarder when its destinations are
// elsewhere.
type MailAliasItem struct {
	Address      string   `json:"address" doc:"The address mail comes to" example:"sales@example.com"`
	Destinations []string `json:"destinations" doc:"Where it goes on to"`
}

// AutoresponderItem is an automatic reply.
type AutoresponderItem struct {
	Address string    `json:"address" doc:"The address that replies" example:"jo@example.com"`
	Subject string    `json:"subject" doc:"The reply's subject"`
	Body    string    `json:"body" doc:"The reply's text"`
	Start   time.Time `json:"start,omitzero" doc:"When it starts replying"`
	End     time.Time `json:"end,omitzero" doc:"When it stops"`
}

// SiteItem is a website, whose files are its files data.
type SiteItem struct {
	// Domain is empty for a site that has none of its own yet, only the name
	// its server lends it. It has no aliases then.
	Domain  string   `json:"domain,omitempty" doc:"The site's main domain, if it has one of its own" example:"example.com"`
	Aliases []string `json:"aliases,omitempty" doc:"Other names it answers on"`
	// Root is the document root, relative to the site's files.
	Root string `json:"root,omitempty" doc:"The document root, within the site's files" example:"public_html"`
	// Runtime is static, php, node, python or ruby, with RuntimeVersion
	// such as 8.2.
	Runtime        string `json:"runtime" enum:"static,php,node,python,ruby" doc:"What runs the site"`
	RuntimeVersion string `json:"runtimeVersion,omitempty" doc:"The runtime's version" example:"8.2"`
	// Htaccess says the site relies on .htaccess files, which the
	// Apache-compatible stack serves.
	Htaccess bool `json:"htaccess,omitempty" doc:"Whether the site relies on .htaccess files"`
	// Databases and Certificate are keys of the items it uses.
	Databases   []string `json:"databases,omitempty" doc:"The keys of the database items it uses"`
	Certificate string   `json:"certificate,omitempty" doc:"The key of its certificate item"`
}

// CronJobItem is a command run on a schedule, which becomes a timer.
type CronJobItem struct {
	// Schedule is the five fields of a crontab line.
	Schedule string `json:"schedule" doc:"When it runs, as the five fields of a crontab line" example:"*/15 * * * *"`
	Command  string `json:"command" doc:"The command it runs"`
	// Site is the key of the site it belongs to, when there is one.
	Site string `json:"site,omitempty" doc:"The key of the site it belongs to"`
}

// SFTPUserItem is a user who reaches files over SFTP, or FTP on the panel
// it comes from; its password hash travels as passwordHash.
type SFTPUserItem struct {
	Username string `json:"username" doc:"The user's name" example:"acme-designer"`
	// Home is the directory it is kept to, relative to the account's.
	Home    string   `json:"home,omitempty" doc:"The directory it is kept to, within the account's"`
	SSHKeys []string `json:"sshKeys,omitempty" doc:"Its SSH public keys"`
}

// ShareUserItem is a user of file shares, whose password hash travels as
// passwordHash.
type ShareUserItem struct {
	Username string `json:"username" doc:"The user's name" example:"jo"`
}

// ShareGroupItem is a group of share users given access to shares
// together.
type ShareGroupItem struct {
	Name string `json:"name" doc:"The group's name" example:"family"`
	// Members are by the key of the share user item.
	Members []string `json:"members,omitempty" doc:"Its members, by the key of their share user item"`
}

// ShareItem is a file share, whose files are its files data.
type ShareItem struct {
	Name string `json:"name" doc:"The share's name" example:"media"`
	// Protocols are smb, nfs and webdav.
	Protocols []string `json:"protocols,omitempty" doc:"How it is shared: smb, nfs or webdav"`
	ReadOnly  bool     `json:"readOnly,omitempty" doc:"Whether nobody may write to it"`
	Guest     bool     `json:"guest,omitempty" doc:"Whether people reach it without signing in"`
	// Users are by the key of the share user item, and Groups by the key
	// of the share group item, read or write.
	Users       map[string]string `json:"users,omitempty" doc:"Who may reach it, read or write, by the key of their share user item"`
	Groups      map[string]string `json:"groups,omitempty" doc:"The groups whose members may reach it, read or write, by the key of their share group item"`
	TimeMachine bool              `json:"timeMachine,omitempty" doc:"Whether Macs back up to it"`
	// OpenFiles says the files are open to the server's apps, whichever
	// user they run as, as an Unraid server's are.
	OpenFiles bool `json:"openFiles,omitempty" doc:"Whether everything that runs on the server may read and change its files, whichever user it runs as, as on an Unraid server"`
}

// AppItem is a container app, whose volumes are its app-data data.
type AppItem struct {
	Name string `json:"name" doc:"The app's name" example:"jellyfin"`
	// Image is empty for a stack that builds its own.
	Image string `json:"image,omitempty" doc:"The container image, if it runs one that isn't built for it" example:"docker.io/jellyfin/jellyfin:10.10"`
	// Ports, Volumes and Env are as the container was run.
	Ports   []AppPort         `json:"ports,omitempty" doc:"The ports it publishes"`
	Volumes []AppVolume       `json:"volumes,omitempty" doc:"What it mounts"`
	Env     map[string]string `json:"env,omitempty" doc:"Its environment, secrets left out"`
	// Network is bridge, host or the name of a custom network.
	Network string `json:"network,omitempty" doc:"The network it attaches to"`
	// WebPort is the container port of its web interface.
	WebPort uint16 `json:"webPort,omitempty" maximum:"65535" doc:"The container port its web interface listens on"`
	// Template is the source's own description of the app, such as an
	// Unraid Docker template's XML, kept for what the other fields don't
	// carry, as VMItem.Definition is; masked variables' values are left
	// out of it and travel as the item's secrets.
	Template string `json:"template,omitempty" doc:"The source's own description of the app, such as an Unraid Docker template's XML, its secret values left out"`
}

// AppPort is a port a container app publishes.
type AppPort struct {
	Host      uint16 `json:"host" maximum:"65535" doc:"The port on the server" example:"8096"`
	Container uint16 `json:"container" maximum:"65535" doc:"The port in the container" example:"8096"`
	Protocol  string `json:"protocol,omitempty" enum:"tcp,udp" doc:"tcp or udp; tcp when left out"`
}

// AppVolume is something a container app mounts.
type AppVolume struct {
	// Data names the item's data mounted, or Share the key of a share
	// item, of which Folder names the folder mounted when it isn't all of
	// it.
	Data     string `json:"data,omitempty" doc:"The name of the item's data mounted"`
	Share    string `json:"share,omitempty" doc:"The key of the share item mounted"`
	Folder   string `json:"folder,omitempty" doc:"The folder of the share mounted, as a path in it; the whole share when left out" example:"Movies"`
	Path     string `json:"path" doc:"Where it is mounted in the container" example:"/config"`
	ReadOnly bool   `json:"readOnly,omitempty" doc:"Whether it is mounted read-only"`
}

// VMItem is a virtual machine, whose disks are its vm-disk data.
type VMItem struct {
	Name     string `json:"name" doc:"The VM's name" example:"windows11"`
	CPUs     int    `json:"cpus" doc:"Its virtual CPUs"`
	MemoryMB int    `json:"memoryMB" doc:"Its memory, in MB"`
	// Firmware is bios or uefi.
	Firmware   string   `json:"firmware,omitempty" enum:"bios,uefi" doc:"How it boots; a system container has none"`
	SecureBoot bool     `json:"secureBoot,omitempty" doc:"Whether Secure Boot is on"`
	TPM        bool     `json:"tpm,omitempty" doc:"Whether it has a virtual TPM"`
	Disks      []VMDisk `json:"disks,omitempty" doc:"Its disks, in boot order"`
	// Networks are the bridge modes of its network cards: lan, nat or
	// isolated.
	Networks []string `json:"networks,omitempty" doc:"How each of its network cards reaches the network: lan, nat or isolated"`
	// Definition is the source's own description of the VM, such as
	// libvirt's XML, kept for what the other fields don't carry.
	Definition string `json:"definition,omitempty" doc:"The source's own description of the VM, such as libvirt's XML"`
	// Container says it is a system container, which shares the server's
	// kernel: it has no firmware and no disk images, and its data is its
	// backup as Incus writes it, a tar archive called VMContainerBackup.
	Container bool `json:"container,omitempty" doc:"Whether it is a system container, whose data is its backup as Incus writes it rather than disk images"`
}

// VMContainerBackup is the name of a system container's backup among its
// item's data.
const VMContainerBackup = "backup"

// VMDisk is a virtual machine's disk.
type VMDisk struct {
	// Data names the item's disk image.
	Data      string `json:"data" doc:"The name of the item's disk image" example:"disk0"`
	SizeBytes int64  `json:"sizeBytes" doc:"The disk's size, in bytes"`
	// Bus is virtio, sata or scsi.
	Bus string `json:"bus,omitempty" enum:"virtio,sata,scsi" doc:"How it is attached"`
}

// CheckItem is a check run on a schedule from the panel: that a page
// answers, a port takes connections, a certificate is valid or a name
// resolves.
type CheckItem struct {
	Name string `json:"name" doc:"What the check is called" example:"Shop checkout"`
	// Type is http, tcp, tls or dns; only a server's own checks watch its
	// systemd units.
	Type   string `json:"type" enum:"http,tcp,tls,dns" doc:"What it checks: a page over HTTP or HTTPS, that a port answers, a TLS certificate or a DNS name"`
	Target string `json:"target" doc:"A URL for http, host:port for tcp and tls, or a name for dns" example:"https://example.com/checkout"`
	// Expect is what passes: a status code, an address or a certificate's
	// name, as the type says.
	Expect          string `json:"expect,omitempty" doc:"What passes: the status code of an http check, the address a dns name resolves to, or the name a tls certificate is valid for"`
	Contains        string `json:"contains,omitempty" doc:"Text the page of an http check must contain"`
	IntervalSeconds int    `json:"intervalSeconds,omitempty" doc:"How often it runs, in seconds"`
	TimeoutSeconds  int    `json:"timeoutSeconds,omitempty" doc:"How long it waits for an answer, in seconds"`
	Failures        int    `json:"failures,omitempty" doc:"How many failures in a row count as down"`
	CertificateDays int    `json:"certificateDays,omitempty" doc:"For https and tls checks, fail when the certificate expires within this many days"`
	Paused          bool   `json:"paused,omitempty" doc:"Whether it is paused"`
	// Resource is the key of the item exported from the resource it
	// watches, such as a site, whose screens show it.
	Resource string `json:"resource,omitempty" doc:"The key of the item whose resource it watches, such as a site's"`
	Note     string `json:"note,omitempty" doc:"Notes for whoever looks at it"`
}

// AlertRuleItem is a rule that fires an alert, which reaches the account's
// people by their notification settings. What it watches of the account's
// is a check or another resource, such as a site, by the key of its item,
// or the account's checks and services as a whole.
type AlertRuleItem struct {
	Name string `json:"name" doc:"What the alert is called" example:"Checkout is slow"`
	// Condition is metric, check, service, warning or event.
	Condition string `json:"condition" enum:"metric,check,service,warning,event" doc:"What it fires on: a metric of a check or a resource against a threshold, a check or a service going down, an early warning, or events"`
	// Metric, Aggregate, Operator and Threshold are a metric condition's,
	// about the check Check names or the resource Resource does.
	Metric    string  `json:"metric,omitempty" doc:"The metric a metric condition compares, one of a check's or a resource's" example:"check.latency"`
	Aggregate string  `json:"aggregate,omitempty" enum:"avg,max,min,last" doc:"How a metric condition sums up its window"`
	Operator  string  `json:"operator,omitempty" enum:"above,below" doc:"Whether the metric has to be above or below the threshold"`
	Threshold float64 `json:"threshold,omitempty" doc:"The value the metric is compared with, in its own unit"`
	// WindowMinutes is how long a metric or event condition looks back.
	WindowMinutes int `json:"windowMinutes,omitempty" doc:"How many minutes a metric or event condition looks at"`
	// Check is the key of the check item a metric or check condition
	// watches; a check condition without one watches every check of the
	// account's.
	Check string `json:"check,omitempty" doc:"The key of the check item a metric or check condition watches"`
	// Resource is the key of the item exported from the resource a metric
	// condition reads, or whose service a service condition watches; a
	// service condition without one watches every service of the
	// account's.
	Resource    string   `json:"resource,omitempty" doc:"The key of the item whose resource a metric condition reads or a service condition watches, such as a site's"`
	Warning     string   `json:"warning,omitempty" enum:"disk_full,memory_creep,restart_loop,error_spike,login_attack,mail_volume,kernel_error" doc:"The early warning a warning condition fires on; any when left out"`
	Events      []string `json:"events,omitempty" doc:"The event types an event condition counts, as patterns such as backups.run.failed or *.failed"`
	MinSeverity string   `json:"minSeverity,omitempty" enum:"info,notice,warning,error,critical" doc:"The least urgent events an event condition counts"`
	Count       int      `json:"count,omitempty" doc:"How many events in the window fire the alert"`
	ForMinutes  int      `json:"forMinutes,omitempty" doc:"How many minutes a metric's condition holds before the alert fires"`
	Severity    string   `json:"severity,omitempty" enum:"notice,warning,error,critical" doc:"How urgent the alert is"`
	Disabled    bool     `json:"disabled,omitempty" doc:"Whether the rule is turned off"`
	Note        string   `json:"note,omitempty" doc:"What to do when the alert fires"`
}

// SiteAnalyticsItem is a site's visitor analytics: that its visitors are
// counted, and whose visits aren't. Its data are what was counted, as the
// monitoring module dumps it, and the site's access logs, as compressed
// daily files.
type SiteAnalyticsItem struct {
	// Site is the key of the site's item.
	Site string `json:"site" doc:"The key of the item of the site whose visitors are counted" example:"site:example.com"`
	// Ignore leaves out visits from some addresses, such as an office's.
	Ignore []string `json:"ignore,omitempty" maxItems:"50" doc:"Addresses or networks whose visits to the site aren't counted" example:"[\"198.51.100.0/24\"]"`
}

// The data of a site's analytics: what was counted of its traffic and its
// visitors, and its access logs.
const (
	SiteAnalyticsFigures    = "figures"
	SiteAnalyticsAccessLogs = "access-logs"
)
