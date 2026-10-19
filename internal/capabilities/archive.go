package capabilities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Archive is accounts.archive: what each module puts in an account's
// portable archive and takes back from one. Every module whose kinds hold
// an account's things provides it for them. Backups export and import the
// archives; migration imports what it reads from other panels in the same
// items, so one importer per module serves both.
var Archive = Define[AccountArchive](Info{
	Name: "accounts.archive", Title: "Portable account archive", Many: true,
	Description: "Turns an account's resources into the items of a portable archive, and items from an archive or a migration back into resources.",
})

// AccountArchive is one module's part of the portable account archive.
type AccountArchive interface {
	// Kinds are the module's kinds Export takes.
	Kinds() []string
	// Types are the item types Import takes.
	Types() []ItemType
	// Export turns a resource of one of its kinds into the items an
	// archive keeps of it, naming where their data comes from on the
	// server in each item's Data, which the archive then copies.
	Export(ctx context.Context, rd store.Reader, r *store.Resource) ([]ArchiveItem, error)
	// Import returns the changes that recreate items of the types it takes
	// in an account, and the steps that put their data in place once the
	// changes have applied.
	Import(ctx context.Context, rd store.Reader, req ArchiveImport) (ArchivePlan, error)
}

// ArchiveFormat is the version of the archive's layout and items this
// binary writes and reads.
const ArchiveFormat = 1

// ArchiveManifest is what a portable account archive holds, as
// manifest.json at its top, beside the data directory its items' Data
// paths are relative to. A migration describes what it read of an account
// on another panel the same way.
type ArchiveManifest struct {
	Format  int       `json:"format" doc:"The version of the archive's layout and items"`
	Created time.Time `json:"created" doc:"When the archive was made"`
	// Source says where the items come from, such as "Racksail 1.0.0" or
	// "CWP 0.9.8 on old.example.com".
	Source  string          `json:"source" doc:"Where the items come from" example:"Racksail 1.0.0"`
	Account ArchivedAccount `json:"account" doc:"The account the items belong to"`
	Items   []ArchiveItem   `json:"items" doc:"What the account has, in the order it is imported"`
}

// ArchivedAccount is the account an archive's items belong to.
type ArchivedAccount struct {
	// Slug is the account's name on its server, which importing keeps when
	// it is free.
	Slug  string `json:"slug" doc:"The account's name on the server it comes from" example:"acme"`
	Name  string `json:"name,omitempty" doc:"The account's display name"`
	Email string `json:"email,omitempty" doc:"Its owner's email address"`
	// Plan is the key of the plan item the account is on.
	Plan string `json:"plan,omitempty" doc:"The key of the plan item the account is on"`
	// DiskBytes is what its data takes on the source.
	DiskBytes int64 `json:"diskBytes,omitempty" doc:"What its data takes, in bytes"`
}

// ItemType is what an archive item is.
type ItemType string

// Item types.
const (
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
	ItemShare         ItemType = "share"
	ItemApp           ItemType = "app"
	ItemVM            ItemType = "vm"
)

// ItemOrder is the order items are imported in, so that what an item
// refers to is there first: databases before the sites that use them,
// mail domains before their mailboxes.
var ItemOrder = []ItemType{
	ItemPlan, ItemDNSZone, ItemCertificate, ItemDatabase, ItemDatabaseUser, ItemMailDomain, ItemMailbox,
	ItemMailAlias, ItemAutoresponder, ItemSite, ItemCronJob, ItemSFTPUser, ItemShareUser, ItemShare, ItemApp, ItemVM,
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
// the one Type names.
type ArchiveItem struct {
	Type ItemType `json:"type" enum:"plan,dns_zone,certificate,database,database_user,mail_domain,mailbox,mail_alias,autoresponder,site,cron_job,sftp_user,share_user,share,app,vm" doc:"What the item is"`
	// Key identifies the item within the archive, and is how items refer
	// to each other, such as "site:example.com" or "database:wp_main".
	Key string `json:"key" doc:"What identifies the item in the archive, and how other items refer to it" example:"site:example.com"`
	// Title names the item for people, such as in a migration's plan.
	Title string `json:"title" doc:"What the item is called, for people" example:"example.com"`
	// Resource is the resource the item was exported from, in archives
	// Racksail made: an importer that knows its kind recreates it as it
	// was, with the settings the typed fields don't carry.
	Resource *ArchivedResource `json:"resource,omitempty" doc:"The resource the item was exported from, when Racksail made the archive"`
	// Secrets are values the item needs to work again elsewhere, by name,
	// such as passwordHash, never shown. Password hashes keep the scheme
	// they were made with, written as {SCHEME}hash the way Dovecot writes
	// them, or in a database engine's own form for database users.
	Secrets map[string]string `json:"secrets,omitempty" doc:"Values the item needs to work again, such as a password hash, by name"`
	// Data are the item's files and dumps.
	Data []ItemData `json:"data,omitempty" doc:"Where the item's files and dumps are"`

	Plan          *PlanItem          `json:"plan,omitempty" doc:"A hosting plan"`
	DNSZone       *DNSZoneItem       `json:"dnsZone,omitempty" doc:"A DNS zone with its records"`
	Certificate   *CertificateItem   `json:"certificate,omitempty" doc:"A certificate with its key"`
	Database      *DatabaseItem      `json:"database,omitempty" doc:"A database"`
	DatabaseUser  *DatabaseUserItem  `json:"databaseUser,omitempty" doc:"A database user with its grants"`
	MailDomain    *MailDomainItem    `json:"mailDomain,omitempty" doc:"A domain that receives mail"`
	Mailbox       *MailboxItem       `json:"mailbox,omitempty" doc:"A mailbox"`
	MailAlias     *MailAliasItem     `json:"mailAlias,omitempty" doc:"An alias or forwarder"`
	Autoresponder *AutoresponderItem `json:"autoresponder,omitempty" doc:"An automatic reply"`
	Site          *SiteItem          `json:"site,omitempty" doc:"A website"`
	CronJob       *CronJobItem       `json:"cronJob,omitempty" doc:"A scheduled job"`
	SFTPUser      *SFTPUserItem      `json:"sftpUser,omitempty" doc:"A user who reaches files over SFTP"`
	ShareUser     *ShareUserItem     `json:"shareUser,omitempty" doc:"A user of file shares"`
	Share         *ShareItem         `json:"share,omitempty" doc:"A file share"`
	App           *AppItem           `json:"app,omitempty" doc:"A container app"`
	VM            *VMItem            `json:"vm,omitempty" doc:"A virtual machine"`
}

// payloads maps item types to the field of ArchiveItem that holds them.
var payloads = map[ItemType]string{
	ItemPlan: "Plan", ItemDNSZone: "DNSZone", ItemCertificate: "Certificate", ItemDatabase: "Database",
	ItemDatabaseUser: "DatabaseUser", ItemMailDomain: "MailDomain", ItemMailbox: "Mailbox", ItemMailAlias: "MailAlias",
	ItemAutoresponder: "Autoresponder", ItemSite: "Site", ItemCronJob: "CronJob", ItemSFTPUser: "SFTPUser",
	ItemShareUser: "ShareUser", ItemShare: "Share", ItemApp: "App", ItemVM: "VM",
}

// Validate checks that an item has a key and a title, and that the typed
// field set is the one its type names.
func (it ArchiveItem) Validate() error {
	field, ok := payloads[it.Type]
	switch {
	case !ok:
		return fmt.Errorf("item %q: type %q", it.Key, it.Type)
	case it.Key == "":
		return fmt.Errorf("a %s item has no key", it.Type)
	case it.Title == "":
		return fmt.Errorf("item %s has no title", it.Key)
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
	for _, d := range it.Data {
		if d.Name == "" || d.Path == "" {
			errs = append(errs, fmt.Errorf("item %s has data without a name or a path", it.Key))
		}
	}
	return errors.Join(errs...)
}

// ArchivedResource is a resource as an archive keeps it.
type ArchivedResource struct {
	Kind string   `json:"kind" doc:"The resource's kind"`
	ID   store.ID `json:"id" doc:"Its ID on the server it comes from"`
	// Spec is its settings with secret fields left out; their values
	// travel in the item's Secrets.
	Spec   json.RawMessage   `json:"spec" doc:"Its settings, without the fields that refer to secrets"`
	Labels map[string]string `json:"labels,omitempty" doc:"Its labels"`
}

// DataFormat is how an item's data is kept.
type DataFormat string

// Data formats.
const (
	// DataFiles is a directory tree, kept as it is.
	DataFiles DataFormat = "files"
	// DataMaildir is a mailbox in Maildir layout.
	DataMaildir DataFormat = "maildir"
	// DataMySQLDump and DataPostgreSQLDump are SQL dumps of a database.
	DataMySQLDump      DataFormat = "mysql-dump"
	DataPostgreSQLDump DataFormat = "postgresql-dump"
	// DataDiskImage is a VM's disk, raw or qcow2.
	DataDiskImage DataFormat = "disk-image"
)

// ItemData is some of an item's data.
type ItemData struct {
	// Name tells the item's data apart, such as files, dump or disk0.
	Name string `json:"name" doc:"What the data is, among the item's" example:"files"`
	// Path is where the data is, relative to the archive's data directory,
	// or on the server when Export names it.
	Path      string     `json:"path" doc:"Where the data is, relative to the archive's data directory" example:"sites/example.com"`
	Format    DataFormat `json:"format" enum:"files,maildir,mysql-dump,postgresql-dump,disk-image" doc:"How the data is kept"`
	SizeBytes int64      `json:"sizeBytes,omitempty" doc:"What the data takes, in bytes"`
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
	Records []DNSRecord `json:"records" doc:"The zone's records, those Racksail makes for what it serves left out"`
}

// CertificateItem is a certificate, whose chain and key travel in the
// item's Secrets as chain and key, in PEM.
type CertificateItem struct {
	Hosts    []string  `json:"hosts" doc:"The names it is for"`
	NotAfter time.Time `json:"notAfter,omitzero" doc:"When it expires"`
}

// DatabaseItem is a database, whose dump is the item's Data.
type DatabaseItem struct {
	// Engine is mariadb, mysql, percona or postgresql.
	Engine  string `json:"engine" doc:"The engine it ran on" example:"mariadb"`
	Version string `json:"version,omitempty" doc:"The engine's version it ran on"`
	Name    string `json:"name" doc:"The database's name" example:"acme_wp"`
	Charset string `json:"charset,omitempty" doc:"Its default character set"`
}

// DatabaseUserItem is a database user, whose password hash travels in the
// item's Secrets as passwordHash.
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

// MailboxItem is a mailbox, whose password hash travels in the item's
// Secrets as passwordHash and whose mail is its maildir Data.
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

// SiteItem is a website, whose files are its files Data.
type SiteItem struct {
	Domain  string   `json:"domain" doc:"The site's main domain" example:"example.com"`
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

// SFTPUserItem is a user who reaches files over SFTP, or FTP on the
// panel it comes from; its password hash travels as passwordHash.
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

// ShareItem is a file share, whose files are its files Data.
type ShareItem struct {
	Name string `json:"name" doc:"The share's name" example:"media"`
	// Protocols are smb, nfs and webdav.
	Protocols []string `json:"protocols" doc:"How it is shared: smb, nfs or webdav"`
	ReadOnly  bool     `json:"readOnly,omitempty" doc:"Whether nobody may write to it"`
	Guest     bool     `json:"guest,omitempty" doc:"Whether people reach it without signing in"`
	// Users are by the key of the share user item, read or write.
	Users       map[string]string `json:"users,omitempty" doc:"Who may reach it, read or write, by the key of their share user item"`
	TimeMachine bool              `json:"timeMachine,omitempty" doc:"Whether Macs back up to it"`
}

// AppItem is a container app, whose volumes are its Data.
type AppItem struct {
	Name  string `json:"name" doc:"The app's name" example:"jellyfin"`
	Image string `json:"image" doc:"The container image" example:"docker.io/jellyfin/jellyfin:10.10"`
	// Ports, Volumes and Env are as the container was run.
	Ports   []AppPort         `json:"ports,omitempty" doc:"The ports it publishes"`
	Volumes []AppVolume       `json:"volumes,omitempty" doc:"What it mounts"`
	Env     map[string]string `json:"env,omitempty" doc:"Its environment, secrets left out"`
	// Network is bridge, host or the name of a custom network.
	Network string `json:"network,omitempty" doc:"The network it attaches to"`
	// WebPort is the container port of its web interface.
	WebPort uint16 `json:"webPort,omitempty" doc:"The container port its web interface listens on"`
}

// AppPort is a port a container app publishes.
type AppPort struct {
	Host      uint16 `json:"host" doc:"The port on the server" example:"8096"`
	Container uint16 `json:"container" doc:"The port in the container" example:"8096"`
	Protocol  string `json:"protocol,omitempty" enum:"tcp,udp" doc:"tcp or udp; tcp when left out"`
}

// AppVolume is something a container app mounts.
type AppVolume struct {
	// Data names the item's data mounted, or Share the key of a share
	// item.
	Data     string `json:"data,omitempty" doc:"The name of the item's data mounted"`
	Share    string `json:"share,omitempty" doc:"The key of the share item mounted"`
	Path     string `json:"path" doc:"Where it is mounted in the container" example:"/config"`
	ReadOnly bool   `json:"readOnly,omitempty" doc:"Whether it is mounted read-only"`
}

// VMItem is a virtual machine, whose disks are its disk-image Data.
type VMItem struct {
	Name     string `json:"name" doc:"The VM's name" example:"windows11"`
	CPUs     int    `json:"cpus" doc:"Its virtual CPUs"`
	MemoryMB int    `json:"memoryMB" doc:"Its memory, in MB"`
	// Firmware is bios or uefi.
	Firmware   string   `json:"firmware" enum:"bios,uefi" doc:"How it boots"`
	SecureBoot bool     `json:"secureBoot,omitempty" doc:"Whether Secure Boot is on"`
	TPM        bool     `json:"tpm,omitempty" doc:"Whether it has a virtual TPM"`
	Disks      []VMDisk `json:"disks" doc:"Its disks, in boot order"`
	// Networks are the bridge modes of its network cards: lan, nat or
	// isolated.
	Networks []string `json:"networks,omitempty" doc:"How each of its network cards reaches the network: lan, nat or isolated"`
	// Definition is the source's own description of the VM, such as
	// libvirt's XML, kept for what the other fields don't carry.
	Definition string `json:"definition,omitempty" doc:"The source's own description of the VM, such as libvirt's XML"`
}

// VMDisk is a virtual machine's disk.
type VMDisk struct {
	// Data names the item's disk image.
	Data      string `json:"data" doc:"The name of the item's disk image" example:"disk0"`
	SizeBytes int64  `json:"sizeBytes" doc:"The disk's size, in bytes"`
	// Bus is virtio, sata or scsi.
	Bus string `json:"bus,omitempty" enum:"virtio,sata,scsi" doc:"How it is attached"`
}

// ArchiveImport asks a module to import items.
type ArchiveImport struct {
	// Account is the account the items go to.
	Account store.ID
	// Items are those of the types the module takes, in ItemOrder.
	Items []ArchiveItem
	// IDs are the resources earlier importers make for the items they
	// took, by key, so an item refers to them: a site to its database.
	IDs map[string]store.ID
	// DataDir is where the items' data is on the server, which their Data
	// paths are relative to.
	DataDir string
	// Domains renames domains of the items, for an import under other
	// names; a domain it doesn't name keeps its name.
	Domains map[string]string
}

// Domain returns the name a domain of the items is imported as.
func (req ArchiveImport) Domain(name string) string {
	if to, ok := req.Domains[name]; ok {
		return to
	}
	return name
}

// ArchivePlan is what Import answers.
type ArchivePlan struct {
	Changes []changeset.Change
	// IDs are the resources the changes make, by the key of the item each
	// is for, for later importers to refer to.
	IDs map[string]store.ID
	// Steps put the items' data in place once the changes have applied:
	// files copied in, dumps loaded, maildirs moved.
	Steps []agent.Step
	// Skipped are the items it didn't import, with why.
	Skipped []SkippedItem
}

// SkippedItem is an item an import left out.
type SkippedItem struct {
	Key    string `json:"key" doc:"The item's key"`
	Reason string `json:"reason" doc:"Why it was left out"`
}
