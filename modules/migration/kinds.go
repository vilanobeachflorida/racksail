package migration

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// KindMigration is the migration kind's name.
const KindMigration = "migration.migration"

// Actions of a migration.
const (
	ActionScan           = "scan"
	ActionSync           = "sync"
	ActionPrepareCutover = "prepare_cutover"
	ActionCutover        = "cutover"
	ActionCatchUp        = "catch_up"
	ActionFinish         = "finish"
	ActionRollback       = "rollback"
)

// MigrationSpec is a migration from one server.
type MigrationSpec struct {
	Name string `json:"name" minLength:"1" maxLength:"100" doc:"What the migration is called" example:"Old CWP server"`
	// Source names a source the module comes with, such as cwp, plesk, ssh
	// or unraid, or an add-on's provider of provide.importer.
	Source   string          `json:"source" minLength:"1" maxLength:"63" doc:"The kind of server it imports from, as the sources list names it: one the module comes with, such as cwp, plesk, ssh or unraid, or an add-on's importer" example:"cwp"`
	Settings source.Settings `json:"settings" doc:"How the source is reached"`
	// Mapping is what comes over from a server that is no panel.
	Mapping *source.Mapping `json:"mapping,omitempty" doc:"What comes over from a server that is no panel, chosen on the mapping screen"`
	// Selection says what of the source comes over and where it goes.
	Selection Selection `json:"selection,omitzero" doc:"What comes over and where it goes"`
	// Cutover says how the switch to this server goes.
	Cutover CutoverSettings `json:"cutover,omitzero" doc:"How the switch to this server goes"`
	// BandwidthKiB caps each copy of files and each database dump from the
	// source; mbsync, which copies mail over IMAP, has no cap.
	BandwidthKiB int `json:"bandwidthKiB,omitempty" minimum:"0" doc:"The most each copy of files or database dump from the source takes, in KiB a second, so the old server keeps serving; mail copied over IMAP isn't capped. No cap when left out"`
}

// Selection is what of the source comes over and where it goes.
type Selection struct {
	// Accounts says what becomes of each of the source's accounts; every
	// account comes over under its own name when it isn't listed.
	Accounts []AccountChoice `json:"accounts,omitempty" maxItems:"5000" doc:"What becomes of each of the source's accounts; each comes over under its own name when left out"`
	// Skip are keys of items that stay behind.
	Skip []string `json:"skip,omitempty" maxItems:"50000" doc:"The keys of items that stay behind"`
	// Domains renames domains: what the source calls one, and its name
	// here.
	Domains map[string]string `json:"domains,omitempty" doc:"Domains that come over under other names, by their names on the source"`
	// Reseller is the reseller the accounts and plans go to; the server's
	// own when left out.
	Reseller store.ID `json:"reseller,omitempty" doc:"The reseller the accounts and plans go to; the server's own when left out"`
	// Plans maps the source's plans, by their keys, to plans here that
	// accounts go on instead of a copy.
	Plans map[string]store.ID `json:"plans,omitempty" doc:"Plans here that the source's accounts go on instead of copies of the source's plans, by the source plan's key"`
}

// AccountChoice is what becomes of one of the source's accounts.
type AccountChoice struct {
	Source string `json:"source" minLength:"1" maxLength:"64" doc:"The account's name on the source" example:"acme"`
	// Slug is the account's name here; the source's, made a slug, when
	// left out.
	Slug string `json:"slug,omitempty" maxLength:"16" doc:"The account's name here: lowercase letters and digits, 3 to 16, starting with a letter" example:"acme"`
	Skip bool   `json:"skip,omitempty" doc:"Whether the account stays behind"`
}

// CutoverSettings say how the switch to this server goes.
type CutoverSettings struct {
	// TTL is what records' TTLs come down to before the switch.
	TTL int `json:"ttl,omitempty" minimum:"0" maximum:"86400" doc:"The TTL, in seconds, records come down to before the switch, so resolvers see it soon; 300 when left out"`
	// UpdateSource lets the cutover change the zones the old server
	// serves: lower their TTLs, then point their names here, for domains
	// whose name servers are still the old server's.
	UpdateSource bool `json:"updateSource,omitempty" doc:"Whether the cutover changes the zones on the old server too: lowering their TTLs, then pointing them here, while the domains' name servers are still the old ones"`
}

// Stage is where a migration is.
type Stage string

// Stages, in order.
const (
	StageNew        Stage = "new"
	StageScanned    Stage = "scanned"
	StageSynced     Stage = "synced"
	StageImported   Stage = "imported"
	StageCutover    Stage = "cutover"
	StageFinished   Stage = "finished"
	StageRolledBack Stage = "rolled_back"
)

var stageOrder = []Stage{StageNew, StageScanned, StageSynced, StageImported, StageCutover, StageFinished}

// atLeast reports whether a stage is at or past another; a rolled back
// migration is past none.
func (s Stage) atLeast(o Stage) bool {
	if s == "" {
		s = StageNew
	}
	return slices.Index(stageOrder, s) >= slices.Index(stageOrder, o) && s != StageRolledBack
}

// MigrationStatus is where a migration is and what it found.
type MigrationStatus struct {
	store.Status
	Stage Stage `json:"stage,omitempty" enum:"new,scanned,synced,imported,cutover,finished,rolled_back" doc:"Where the migration is"`
	// Job is the job working on the migration now.
	Job store.ID `json:"job,omitempty" doc:"The job working on the migration now"`
	// Work is what the job does: scan, sync, load, cutover, catch_up,
	// finish or rollback.
	Work string `json:"work,omitempty" doc:"What the job working on the migration does"`
	// Failed is what the last job that failed said, until another works.
	Failed     string    `json:"failed,omitempty" doc:"Why the last job failed"`
	ScannedAt  time.Time `json:"scannedAt,omitzero" doc:"When the source was last read"`
	SyncedAt   time.Time `json:"syncedAt,omitzero" doc:"When its data was last copied"`
	ImportedAt time.Time `json:"importedAt,omitzero" doc:"When accounts were last imported"`
	CutoverAt  time.Time `json:"cutoverAt,omitzero" doc:"When the switch to this server was made"`
	FinishedAt time.Time `json:"finishedAt,omitzero" doc:"When the migration finished or was rolled back"`
	// Inventory is what the source holds, as the last scan read it.
	Inventory *hooks.ImportInventory `json:"inventory,omitempty" doc:"What the source holds, as the last scan read it"`
	// Discovery is what a server that is no panel holds, for its mapping.
	Discovery *source.Discovery `json:"discovery,omitempty" doc:"What a server that is no panel holds, for its mapping screen"`
	// Htaccess is what each site's .htaccess files came to, by its key.
	Htaccess map[string]htaccess.Result `json:"htaccess,omitempty" doc:"What each site's .htaccess files came to, by the site's key"`
	Plan     *Plan                      `json:"plan,omitempty" doc:"What comes over, where it goes and what to know first"`
	// Transfers are the copies of the chosen items' data.
	Transfers []TransferState `json:"transfers,omitempty" doc:"The copies of what comes over"`
	// Imports are the change sets that imported accounts.
	Imports []ImportRecord `json:"imports,omitempty" doc:"The changes that imported accounts"`
	// Pending are imports previewed and not applied yet: each becomes one
	// of Imports once its change set is applied, however it is.
	Pending  []ImportRecord `json:"pending,omitempty" doc:"Imports previewed and not applied yet, which become imports once they are"`
	Previews []PreviewLink  `json:"previews,omitempty" doc:"Where each imported site can be seen before its domain moves"`
	Cutover  *CutoverState  `json:"cutover,omitempty" doc:"How the switch to this server went"`
	// MailPasswords are the mailboxes whose passwords people typed and the
	// migration keeps, for mail copied over IMAP.
	MailPasswords []string `json:"mailPasswords,omitempty" doc:"The mailboxes whose passwords the migration keeps, for mail copied over IMAP"`
	// Unsupported are the copies the source asks for that can't be made
	// here, as the last scan found them, which stay behind.
	Unsupported []UnsupportedTransfer `json:"unsupported,omitempty" doc:"The copies the source asks for that can't be made here, which stay behind"`
	// Software is what the source's copies need on this server, by the
	// packages the module's manifest names, as the last scan found from
	// the transfers the source answered with.
	Software []string `json:"software,omitempty" doc:"The software the source's copies need on this server, as the last scan found them"`
	// Upload is how the archive uploaded to the migration is coming along,
	// for a source read from one.
	Upload *UploadState `json:"upload,omitempty" doc:"How the archive uploaded to the migration is coming along"`
	// Fetched is the archive fetched for a source read from one.
	Fetched *FetchedState `json:"fetched,omitempty" doc:"The archive fetched over HTTPS for the source"`
	// Mounts are where the places of the source's pools are mounted here,
	// by their names, for the mounted and adopt transfers.
	Mounts map[string]string `json:"mounts,omitempty" doc:"Where the places of the source's pools are mounted here, by the names transfers' paths start with"`
	// Adopted are the pools taken in where they are for adopt transfers,
	// which stay read-only until the migration finishes.
	Adopted []AdoptedPool `json:"adopted,omitempty" doc:"The source's pools taken in where they are, read-only until the migration finishes"`
}

// UploadState is how an upload to a migration is coming along.
type UploadState struct {
	// Archive marks the archive the pieces are of, as the settings
	// described it when they came: a digest of its name, size and SHA-256.
	Archive string `json:"archive,omitempty" doc:"Which archive the pieces are of: a digest of the name, size and SHA-256 the settings gave it"`
	// Bytes is what is there of SizeBytes.
	Bytes     int64 `json:"bytes" doc:"How many of the archive's bytes are there"`
	SizeBytes int64 `json:"sizeBytes" doc:"The archive's size, in bytes"`
	// Parts are the pieces there, by number, each UploadChunkBytes but
	// the last.
	Parts []int `json:"parts,omitempty" doc:"The pieces there are, by number from 0"`
	// ChunkBytes is the size of every piece but the last.
	ChunkBytes int  `json:"chunkBytes" doc:"The size of every piece but the last, in bytes"`
	Complete   bool `json:"complete,omitempty" doc:"Whether every piece is there"`
	// SHA256 is what the pieces make, once the archive was checked whole
	// since the last piece arrived.
	SHA256    string    `json:"sha256,omitempty" doc:"The archive's SHA-256, once it was checked whole since the last piece arrived"`
	UpdatedAt time.Time `json:"updatedAt,omitzero" doc:"When a piece last arrived"`
}

// FetchedState is the archive a download reach fetched.
type FetchedState struct {
	SizeBytes int64     `json:"sizeBytes" doc:"Its size, in bytes"`
	SHA256    string    `json:"sha256" doc:"Its SHA-256 in hex"`
	At        time.Time `json:"at" doc:"When it was fetched whole"`
}

// AdoptedPool is a pool of the source taken in where it is.
type AdoptedPool struct {
	// Name is the pool's name on the source, and Pool the pool here.
	Name string   `json:"name" doc:"The pool's name on the source"`
	Pool store.ID `json:"pool" doc:"The pool it became here"`
}

// Plan is what comes over, where it goes and what to know first.
type Plan struct {
	Accounts []AccountPlan `json:"accounts,omitempty" doc:"What becomes of each account"`
	// Plans are the source's plans that come over.
	Plans []string `json:"plans,omitempty" doc:"The keys of the source's plans that come over"`
	// Server are the source's own items an import brings beside its
	// accounts, such as virtual machines. Its pools aren't among them: the
	// copies take in their disks.
	Server   []string  `json:"server,omitempty" doc:"The keys of the source's own items that an import brings beside its accounts"`
	Warnings []Warning `json:"warnings,omitempty" doc:"What won't come over as it is, and what is in the way"`
	// Modules are those that keep what comes over, with whether each is
	// on.
	Modules []ModuleNeed `json:"modules,omitempty" doc:"The modules that keep what comes over"`
	// Items counts what comes over, by type.
	Items     map[string]int `json:"items,omitempty" doc:"How many of each type of item come over"`
	SizeBytes int64          `json:"sizeBytes,omitempty" doc:"About how much data comes over, in bytes"`
	// Blocked says something has to change before the data is copied.
	Blocked bool `json:"blocked,omitempty" doc:"Whether something has to change before anything is copied"`
}

// AccountPlan is what becomes of one account.
type AccountPlan struct {
	Source string `json:"source" doc:"The account's name on the source"`
	Slug   string `json:"slug,omitempty" doc:"Its name here"`
	Skip   bool   `json:"skip,omitempty" doc:"Whether it stays behind"`
	// Account is the account here once it is imported.
	Account store.ID `json:"account,omitempty" doc:"The account here, once imported"`
	Plan    string   `json:"plan,omitempty" doc:"The key of the source's plan it is on"`
	// Owner is the email of the user made with the account, who signs in
	// as its owner by the account's name.
	Owner     string `json:"owner,omitempty" doc:"The email of the user who comes with the account as its owner, signing in with the account's name"`
	Items     int    `json:"items" doc:"How many of its items come over"`
	SizeBytes int64  `json:"sizeBytes,omitempty" doc:"About how much of its data comes over, in bytes"`
}

// Severity of a warning.
const (
	SeverityInfo    = "info"
	SeverityWarning = "warning"
	// SeverityBlocking is something that has to change before data is
	// copied, such as an account name that is taken.
	SeverityBlocking = "blocking"
)

// Warning is something the plan says before anything comes over.
type Warning struct {
	// Code says what it is, which the screens translate with Params.
	Code     string            `json:"code" doc:"What it is, as a code the screens translate"`
	Severity string            `json:"severity" enum:"info,warning,blocking" doc:"How much it matters"`
	Item     string            `json:"item,omitempty" doc:"The key of the item it is about"`
	Account  string            `json:"account,omitempty" doc:"The source's account it is about"`
	Params   map[string]string `json:"params,omitempty" doc:"What the message names"`
	Message  string            `json:"message" doc:"What it is, in English"`
}

// ModuleNeed is a module that keeps what comes over.
type ModuleNeed struct {
	ID    string   `json:"id" doc:"The module's id"`
	On    bool     `json:"on" doc:"Whether it is on"`
	Types []string `json:"types" doc:"The types of items it takes"`
}

// TransferState is how a copy of some of an item's data went.
type TransferState struct {
	Item      string    `json:"item" doc:"The key of the item whose data it is"`
	Data      string    `json:"data" doc:"The name of the item's data"`
	Method    string    `json:"method" doc:"How it is copied"`
	Account   string    `json:"account,omitempty" doc:"The source's account the item belongs to"`
	SizeBytes int64     `json:"sizeBytes,omitempty" doc:"What it takes here, in bytes"`
	Files     int64     `json:"files,omitempty" doc:"How many files it has"`
	Copied    int64     `json:"copied,omitempty" doc:"How many were copied the last time"`
	SyncedAt  time.Time `json:"syncedAt,omitzero" doc:"When it was last copied"`
	Error     string    `json:"error,omitempty" doc:"Why the last copy failed"`
	// ReadAs is the user on the source the copy read as, such as the
	// account whose files they are, and Unreadable counts the files that
	// user couldn't read, which stayed behind.
	ReadAs     string `json:"readAs,omitempty" doc:"The user on the source the copy read as, so it brought nothing that user couldn't read"`
	Unreadable int64  `json:"unreadable,omitempty" doc:"How many files that user couldn't read, which stayed behind"`
	// InPlace is where data that stays where it is, on a pool taken in,
	// is read from by the import.
	InPlace string `json:"inPlace,omitempty" doc:"Where the data is read from where it is, on one of the source's pools taken in, rather than copied"`
	// OwnersKept counts what a copy that keeps the owners files have on
	// the source gave them, and OwnersRefused what has an owner or group
	// this server keeps for itself, which stays the migration user's,
	// RefusedOwners naming the first of those as uid:gid.
	OwnersKept    int64    `json:"ownersKept,omitempty" doc:"How many files, directories and links have the owners they have on the source"`
	OwnersRefused int64    `json:"ownersRefused,omitempty" doc:"How many have an owner or group this server keeps for itself, and stay the migration user's"`
	RefusedOwners []string `json:"refusedOwners,omitempty" doc:"The first of the owners refused, as uid:gid"`
}

// ImportRecord is a change set that imported accounts.
type ImportRecord struct {
	ChangeSet store.ID  `json:"changeSet" doc:"The change set that made the accounts and what they have"`
	Job       store.ID  `json:"job,omitempty" doc:"The job that put their data in place"`
	At        time.Time `json:"at" doc:"When it was made"`
	// Accounts are the accounts it made, by their names on the source.
	Accounts map[string]store.ID `json:"accounts" doc:"The accounts it made, by their names on the source"`
	// Resources are what it made of each item, by the item's key.
	Resources map[string]store.ID `json:"resources,omitempty" doc:"What it made of each item, by the item's key"`
	// Skipped are the items the modules' importers left out, with why.
	Skipped []capabilities.SkippedItem `json:"skipped,omitempty" doc:"What the importers left out, with why"`
	// Notes say what the importers made otherwise than the source has it.
	Notes []capabilities.ItemNote `json:"notes,omitempty" doc:"What the importers made otherwise than the source has it, with why"`
	// ServerItems are the source's own items it imported.
	ServerItems []string `json:"serverItems,omitempty" doc:"The keys of the source's own items it imported, beside the accounts"`
	// Loads are the steps that put the imported data in place, by the
	// module whose import planned them, which a final copy and a mail
	// catch-up run again.
	Loads []ModuleLoad `json:"loads,omitempty" doc:"The steps that put the imported data in place, by module"`
	// State is pending, while its change set is a preview, then applying,
	// loading, loaded, failed or rolled_back.
	State string `json:"state" enum:"pending,applying,loading,loaded,failed,rolled_back" doc:"Where the import is"`
	Error string `json:"error,omitempty" doc:"Why it failed"`
	// Waiting is whether the apps and sites it made wait for their data. One
	// that starts before that is in place sets itself up anew, and its own
	// data finds its place taken. After an import that failed they go on
	// waiting, as it can be tried again.
	Waiting bool `json:"waiting,omitempty" doc:"Whether the apps and sites it made start only once their data is in place, or the migration finishes without it"`
}

// ModuleLoad is what a module's import does to put the data in place.
type ModuleLoad struct {
	Module string       `json:"module" doc:"The module whose import planned the steps"`
	Steps  []agent.Step `json:"steps" doc:"The agent's steps, in order"`
}

// PreviewLink is where an imported site can be seen before its domain
// points here.
type PreviewLink struct {
	Item   string `json:"item" doc:"The key of the site's item"`
	Domain string `json:"domain" doc:"The site's domain"`
	URL    string `json:"url" doc:"Where the site can be seen now"`
	// Hosts are the preview's names, one for each of the site's names.
	Hosts []string `json:"hosts,omitempty" doc:"Every name the preview answers on, one for each of the site's names"`
}

// CutoverState is how the switch to this server went.
type CutoverState struct {
	// PreparedAt is when the switch was prepared, with the TTL records
	// were to come down to.
	PreparedAt time.Time `json:"preparedAt,omitzero" doc:"When the switch was prepared"`
	TTL        int       `json:"ttl,omitempty" doc:"The TTL, in seconds, records were to come down to"`
	// TTLLoweredAt is when the TTLs came down on the old server; resolvers
	// forget the old records within the TTL they had before.
	TTLLoweredAt time.Time `json:"ttlLoweredAt,omitzero" doc:"When the records' TTLs came down on the old server"`
	// WaitUntil is when resolvers have forgotten the records as they were
	// before their TTLs came down.
	WaitUntil time.Time `json:"waitUntil,omitzero" doc:"When resolvers have forgotten the records' old TTLs"`
	// LowerByHand are the domains whose TTLs the migration didn't lower,
	// which to lower where their DNS is hosted before the switch.
	LowerByHand []string `json:"lowerByHand,omitempty" doc:"The domains whose records' TTLs to lower where their DNS is hosted before the switch"`
	// SourceZones are the zones changed on the old server, which a
	// rollback puts back.
	SourceZones []string `json:"sourceZones,omitempty" doc:"The zones changed on the old server"`
	// Nameservers are the name servers each domain's registrar should
	// delegate to, when this server serves the domain's zone.
	Nameservers []string `json:"nameservers,omitempty" doc:"The name servers domains should be delegated to"`
	// Manual are the records to make where a domain's DNS is hosted,
	// when neither this server nor the migration changed it: those that
	// pointed at the old server, pointing here.
	Manual []capabilities.DNSRecord `json:"manual,omitempty" doc:"Records to make where a domain's DNS is hosted, pointing here what pointed at the old server"`
	// Missing are records the zones this server serves don't have yet,
	// which pointed at the old server in its zones.
	Missing []capabilities.DNSRecord `json:"missing,omitempty" doc:"Records to add to the zones this server serves, which pointed at the old server there"`
	// Remove are records that pointed at the old server and have no
	// counterpart here, as an IPv6 address when this server has none.
	Remove      []capabilities.DNSRecord `json:"remove,omitempty" doc:"Records to remove where a domain's DNS is hosted: they point at the old server, and this server has no address of their kind"`
	CatchUps    int                      `json:"catchUps,omitempty" doc:"How many times mail was caught up"`
	LastCatchUp time.Time                `json:"lastCatchUp,omitzero" doc:"When mail was last caught up"`
	// MailCopied counts the messages the last catch-up brought.
	MailCopied int64 `json:"mailCopied,omitempty" doc:"How many messages the last catch-up brought"`
}

// CutoverInput is what a cutover takes.
type CutoverInput struct {
	// FinalSync copies everything again first and puts it in place, so
	// what changed on the old server since comes over.
	FinalSync bool `json:"finalSync,omitempty" doc:"Whether everything is copied and put in place again first, so what changed on the old server since comes over"`
}

// JobOutput names the job an action started.
type JobOutput struct {
	Job store.ID `json:"job" doc:"The job doing the work, which reports its progress"`
}

// Errors of the kind.
var (
	ErrBusy          = i18n.Define("migration.busy", http.StatusConflict, "The migration is busy with a job already: {job}. Wait for it to finish or cancel it.")
	ErrStage         = i18n.Define("migration.stage", http.StatusConflict, "The migration can't {action} yet: {reason}.")
	ErrUnknownSource = i18n.Define("migration.unknown_source", http.StatusUnprocessableEntity, "There is no migration source called {source}. Choose one the sources list has: one Racksail comes with, such as cwp, plesk, ssh or unraid, or an importer an add-on provides.")
	ErrBlocked       = i18n.Define("migration.blocked", http.StatusConflict, "The plan has to change before data is copied: {reason}.")
	ErrModulesOff    = i18n.Define("migration.modules_off", http.StatusConflict, "Turn on {modules} first: they keep what this migration imports.")
	ErrNothingToCopy = i18n.Define("migration.nothing_to_copy", http.StatusConflict, "Nothing is chosen to come over. Choose accounts or map what comes over first.")
	ErrNotSynced     = i18n.Define("migration.not_synced", http.StatusConflict, "{account}'s data hasn't been copied yet. Copy it before importing.")
	// ErrServerNotSynced is the source's own items' data, not copied yet.
	ErrServerNotSynced = i18n.Define("migration.server_not_synced", http.StatusConflict, "The data of the source's own items hasn't been copied yet. Copy it before importing.")
	ErrNoHostKey       = i18n.Define("migration.no_host_key", http.StatusUnprocessableEntity, "Confirm the source's host key first: look its keys up and choose the one its owner sees.")
	ErrSourceSecrets   = i18n.Define("migration.source_secrets", http.StatusUnprocessableEntity, "The source's settings name a secret that isn't the migration's own.")
	ErrNothingToCatch  = i18n.Define("migration.nothing_to_catch_up", http.StatusConflict, "No imported mailbox has mail to catch up.")
)

var (
	sourceName   = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,62}$`)
	slugPattern  = lazyregexp.New(`^[a-z][a-z0-9]{2,15}$`)
	dnsName      = capabilities.ValidDNSName
	reservedSlug = []string{"root", "admin", "racksail", "www", "mail", "ftp"}
)

// Migration is migration.migration.
var Migration = store.Define[MigrationSpec, MigrationStatus](store.KindInfo{
	Name: KindMigration, Prefix: "mig", Scope: store.ScopeServer,
	Title: "Migration", Plural: "migrations",
	Description: "A move of accounts, sites, databases, mail and DNS from another server: what the source holds, what comes over and where, " +
		"the copies of its data, the previews of its sites and the switch of its domains to this server.",
	Indexes: []store.Index{{Name: "source", Path: "source"}},
	Actions: []store.Action{
		{Name: ActionScan, Title: "Scan", ChangeTitle: "Scan the source", Summary: "Read what the source holds",
			Description: "Reads the source again, changing nothing there, and makes the plan of what comes over from what it found.",
			Risk:        store.RiskLow, Long: true, Output: JobOutput{}},
		{Name: ActionSync, Title: "Copy data", ChangeTitle: "Copy the source's data", Summary: "Copy the chosen data from the source",
			Description: "Copies the files, databases and mail of what comes over into the migration's staging directory. Copying again only brings what changed.",
			Risk:        store.RiskLow, Long: true, Output: JobOutput{}, Past: "synced"},
		{Name: ActionPrepareCutover, Title: "Prepare the switch", ChangeTitle: "Prepare the switch", Summary: "Get the domains' records ready to move",
			Description: "Lowers the TTLs of the domains' records in the old server's zones when the migration may change them, so resolvers see the switch within minutes, " +
				"and lists the domains whose TTLs to lower where their DNS is hosted otherwise.",
			Risk: store.RiskMedium, Long: true, Output: JobOutput{}, Past: "cutover_prepared"},
		{Name: ActionCutover, Title: "Switch", ChangeTitle: "Switch to this server", Summary: "Point the domains at this server",
			Description: "Copies what changed once more and puts it in place, points the old server's zones at this server when the migration may change them, " +
				"and lists the name servers to delegate to and the records to make, in the zones this server serves and where each domain's DNS is hosted.",
			Risk: store.RiskHigh, Long: true, Input: CutoverInput{}, Output: JobOutput{}, Past: "cut_over"},
		{Name: ActionCatchUp, Title: "Catch up mail", ChangeTitle: "Catch up mail", Summary: "Bring the mail that arrived on the old server since",
			Description: "Copies the mailboxes again and adds the messages that arrived on the old server since, for mail that went there while the domains' records moved.",
			Risk:        store.RiskLow, Long: true, Output: JobOutput{}, Past: "caught_up"},
		{Name: ActionFinish, Title: "Finish", ChangeTitle: "Finish the migration", Summary: "End the migration and keep what came over",
			Description: "Takes the previews down and deletes the copies in the staging directory. What was imported stays.",
			Risk:        store.RiskMedium, Long: true, Output: JobOutput{}, Past: "finished"},
		{Name: ActionRollback, Title: "Roll back", ChangeTitle: "Roll the migration back", Summary: "Undo what the migration imported",
			Description: "Undoes the imports, removing the accounts and everything they made here, and puts back the old server's zones it changed.",
			Risk:        store.RiskHigh, Long: true, Destructive: true, Output: JobOutput{}, Past: "rolled_back"},
	},
	UI: store.UIHints{
		Icon: "truck", TitleField: "name", SubtitleField: "source", Hidden: true,
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.source", Format: "badge"}, {Field: "status.stage", Format: "badge"}, {Field: "status.phase", Format: "status"}},
		Fields:  sensitiveHints(),
	},
	Backup: store.Backup{Exclude: true, Reason: "A migration's copies are the source's data on the way in; what it imports is backed up with the accounts it makes."},
}).WithDefaults(defaultMigration).WithValidator(validateMigration)

// sensitiveHints mark the settings that hold secrets, whatever the
// source: the value goes to the migration's secrets and the settings keep
// a reference, which the API never turns back into the value. The kind is
// defined once the sources the module imports registered, so their secret
// fields are marked whatever they are called.
func sensitiveHints() map[string]store.FieldHint {
	out := map[string]store.FieldHint{}
	for _, p := range source.SensitiveSettings() {
		hint := store.FieldHint{Sensitive: true, Widget: "password"}
		name, option := strings.CutPrefix(p, "options.")
		switch {
		case p == string(source.SettingSSHKey), option && source.MultilineSecret(name):
			hint.Widget = "textarea"
		case p == string(source.SettingMailPasswords):
			hint.Widget = ""
		}
		out["settings."+p] = hint
	}
	return out
}

func defaultMigration(_ context.Context, m *store.Object[MigrationSpec, MigrationStatus]) error {
	m.Spec.Settings.Defaults()
	return nil
}

func field(path, reason string) i18n.FieldError {
	return i18n.Field(path, i18n.ErrBadValue, "reason", reason)
}

func validateMigration(ctx context.Context, m, _ *store.Object[MigrationSpec, MigrationStatus]) error {
	s := m.Spec
	var fields []i18n.FieldError
	if strings.TrimSpace(s.Name) == "" {
		fields = append(fields, field("spec.name", "give the migration a name"))
	}
	if !sourceName.MatchString(s.Source) {
		fields = append(fields, field("spec.source", "use a source the sources list names, such as cwp, plesk, ssh or unraid, or an add-on's importer"))
	}
	// A source the module comes with checks the settings as it declares
	// them; an add-on's importer checks its own when it is opened, and
	// is reached as its add-on says.
	if b, ok := source.Lookup(s.Source); ok {
		fields = append(fields, b.Check(s.Settings)...)
		if !b.Mapping && s.Mapping != nil && (len(s.Mapping.Sites)+len(s.Mapping.Databases)+len(s.Mapping.Mailboxes)) > 0 {
			fields = append(fields, field("spec.mapping", "this source reads what comes over itself; only a server that is no panel is mapped by hand"))
		}
	} else {
		if s.Settings.Reach != "" || s.Settings.Upload != nil || s.Settings.Download != nil || s.Settings.API != nil || s.Settings.Mounted != nil {
			fields = append(fields, field("spec.settings.reach", "an add-on's importer is reached as its add-on says, with its options"))
		}
		if s.Settings.SSH != nil {
			fields = append(fields, source.CheckReach(source.ReachSSH, source.Settings{SSH: s.Settings.SSH})...)
		}
		fields = append(fields, source.CheckAddonOptions(s.Settings.Options)...)
	}
	if mail := s.Settings.Mail; mail != nil && mail.Host != "" && (len(mail.Host) > 253 || strings.ContainsAny(mail.Host, " /@\t\n")) {
		fields = append(fields, field("spec.settings.mail.host", "use a host name or an address"))
	}
	fields = append(fields, validateMapping(s.Mapping)...)
	seen := map[string]bool{}
	slugs := map[string]bool{}
	for i, a := range s.Selection.Accounts {
		p := fmt.Sprintf("spec.selection.accounts[%d]", i)
		if seen[a.Source] {
			fields = append(fields, field(p+".source", "this account is listed twice"))
		}
		seen[a.Source] = true
		if a.Slug != "" && !a.Skip {
			switch {
			case !slugPattern.MatchString(a.Slug) || slices.Contains(reservedSlug, a.Slug):
				fields = append(fields, field(p+".slug", "use 3 to 16 lowercase letters and digits, starting with a letter"))
			case slugs[a.Slug]:
				fields = append(fields, field(p+".slug", "two accounts can't have one name"))
			}
			slugs[a.Slug] = true
		}
	}
	for from, to := range s.Selection.Domains {
		if !dnsName(strings.ToLower(from)) || !dnsName(strings.ToLower(to)) || strings.HasPrefix(to, "*.") {
			fields = append(fields, field("spec.selection.domains", from+" and "+to+" need to be domain names"))
		}
	}
	for _, k := range s.Selection.Skip {
		if !capabilities.ValidItemKey(k) {
			fields = append(fields, field("spec.selection.skip", fmt.Sprintf("%q isn't an item's key", k)))
			break
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

func validateMapping(m *source.Mapping) []i18n.FieldError {
	if m == nil {
		return nil
	}
	var fields []i18n.FieldError
	if m.Account != "" {
		if err := (capabilities.ArchivedAccount{Slug: m.Account}).ValidateSource(); err != nil {
			fields = append(fields, field("spec.mapping.account", "use a name of up to 64 characters without spaces or slashes"))
		}
	}
	if m.Email != "" && !capabilities.ValidEmail(m.Email) {
		fields = append(fields, field("spec.mapping.email", "use an email address"))
	}
	domains := map[string]bool{}
	for i, s := range m.Sites {
		p := fmt.Sprintf("spec.mapping.sites[%d]", i)
		if !isAbsClean(s.Path) || s.Path == "/" {
			fields = append(fields, field(p+".path", "use an absolute path to the site's directory"))
		}
		d := strings.ToLower(s.Domain)
		switch {
		case !dnsName(d) || strings.HasPrefix(d, "*."):
			fields = append(fields, field(p+".domain", "use the site's domain name"))
		case domains[d]:
			fields = append(fields, field(p+".domain", "two sites can't have one domain"))
		}
		domains[d] = true
		if s.Root != "" && !isRelClean(s.Root) {
			fields = append(fields, field(p+".root", "use a path within the site's directory"))
		}
		for _, a := range s.Aliases {
			if !dnsName(strings.ToLower(a)) {
				fields = append(fields, field(p+".aliases", a+" isn't a domain name"))
			}
		}
		if s.User != "" && !source.ValidUser(s.User) {
			fields = append(fields, field(p+".user", "use the name of a user on the old server"))
		}
	}
	names := map[string]bool{}
	for i, d := range m.Databases {
		p := fmt.Sprintf("spec.mapping.databases[%d]", i)
		if !dbName.MatchString(d.Name) {
			fields = append(fields, field(p+".name", "use the database's name on the source"))
		}
		if names[d.Engine+" "+d.Name] {
			fields = append(fields, field(p+".name", "this database is mapped twice"))
		}
		names[d.Engine+" "+d.Name] = true
	}
	for i, mb := range m.Mailboxes {
		p := fmt.Sprintf("spec.mapping.mailboxes[%d]", i)
		if !capabilities.ValidEmail(strings.ToLower(mb.Address)) {
			fields = append(fields, field(p+".address", "use the mailbox's email address"))
		}
		if mb.Username != "" && (strings.HasPrefix(mb.Username, "-") || strings.ContainsAny(mb.Username, "\r\n\t")) {
			fields = append(fields, field(p+".username", "use the user it signs in to IMAP as"))
		}
	}
	return fields
}

var dbName = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_$-]{0,63}$`)
