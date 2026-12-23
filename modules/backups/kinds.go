package backups

import (
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Destination types.
const (
	TypeLocal    = "local"
	TypeS3       = "s3"
	TypeSFTP     = "sftp"
	TypeREST     = "rest"
	TypeB2       = "b2"
	TypeProvider = "provider"
)

// DestinationSpec is a restic repository backups go to: a directory on a
// disk of this server, S3-compatible storage, a server reached over SFTP,
// a rest-server, Backblaze B2, or a destination an add-on provides.
type DestinationSpec struct {
	Name     string        `json:"name" doc:"The destination's name: lowercase letters, digits and hyphens" example:"offsite"`
	Type     string        `json:"type" enum:"local,s3,sftp,rest,b2,provider" doc:"Where the repository is: a disk of this server, S3-compatible storage, an SFTP server, a rest-server, Backblaze B2, or a destination an add-on provides"`
	Local    *LocalTarget  `json:"local,omitempty" doc:"The directory of a local repository"`
	S3       *S3Target     `json:"s3,omitempty" doc:"The bucket of a repository on S3-compatible storage"`
	SFTP     *SFTPTarget   `json:"sftp,omitempty" doc:"The server and directory of a repository reached over SFTP"`
	REST     *RESTTarget   `json:"rest,omitempty" doc:"The rest-server a repository is on"`
	B2       *B2Target     `json:"b2,omitempty" doc:"The Backblaze B2 bucket of a repository"`
	Provider *ProviderSpec `json:"provider,omitempty" doc:"The add-on that provides the destination, and its settings"`
	// UploadKiB and DownloadKiB limit the bandwidth restic uses with the
	// destination, in KiB per second; no limit when zero.
	UploadKiB   int    `json:"uploadKiB,omitempty" minimum:"0" maximum:"10485760" doc:"The most a backup sends to the destination, in KiB per second; no limit when left out"`
	DownloadKiB int    `json:"downloadKiB,omitempty" minimum:"0" maximum:"10485760" doc:"The most a restore or a check reads from the destination, in KiB per second; no limit when left out"`
	Compression string `json:"compression,omitempty" enum:"auto,max,off" doc:"How hard restic compresses what it stores: auto, max for the least space at more CPU, or off; auto when left out"`
	Description string `json:"description,omitempty" maxLength:"200" doc:"What the destination is for"`
}

// LocalTarget is a repository on a disk of this server.
type LocalTarget struct {
	// Pool puts the repository in a volume of its own on a storage pool,
	// with Quota; Path names a directory instead.
	Pool  store.ID `json:"pool,omitempty" doc:"The storage pool the repository gets a volume of its own on"`
	Quota int64    `json:"quotaBytes,omitempty" minimum:"0" doc:"The most the repository's volume may take on its pool, in bytes; no limit when left out"`
	Path  string   `json:"path,omitempty" doc:"The repository's directory, on a data disk under /mnt/racksail or under /srv/racksail/backups; /srv/racksail/backups/<name> when neither it nor a pool is given" example:"/mnt/racksail/usb1/backups"`
}

// S3Target is a repository in a bucket of S3-compatible storage.
type S3Target struct {
	Endpoint        string `json:"endpoint" doc:"The storage's address, such as s3.amazonaws.com or s3.eu-central-003.backblazeb2.com" example:"s3.amazonaws.com"`
	Bucket          string `json:"bucket" doc:"The bucket" example:"acme-backups"`
	Prefix          string `json:"prefix,omitempty" doc:"The folder in the bucket the repository is in" example:"racksail/web1"`
	Region          string `json:"region,omitempty" doc:"The bucket's region, for storage that asks for one" example:"eu-central-1"`
	AccessKeyID     string `json:"accessKeyId" doc:"The access key's ID"`
	SecretAccessKey string `json:"secretAccessKey,omitempty" doc:"A reference to the access key's secret, set through the change's secrets"`
}

// SFTPTarget is a repository on a server reached over SFTP, whose key is
// pinned.
type SFTPTarget struct {
	Host string `json:"host" doc:"The server's name or address" example:"backup.example.com"`
	Port int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"The SSH port; 22 when left out"`
	User string `json:"user" doc:"The user to sign in as" example:"racksail"`
	Path string `json:"path" doc:"The repository's directory on that server" example:"/backups/web1"`
	// HostKey is the server's public key as ssh-keyscan prints it; the
	// connection is refused when the server answers with another.
	HostKey    string `json:"hostKey" doc:"The server's SSH public key, such as ssh-ed25519 AAAA..., which every connection must find; check it with the server's owner"`
	PrivateKey string `json:"privateKey,omitempty" doc:"A reference to the private key to sign in with, in OpenSSH's format, set through the change's secrets"`
}

// RESTTarget is a repository on a rest-server.
type RESTTarget struct {
	URL      string `json:"url" doc:"The rest-server's address with the repository's path, over https" example:"https://backup.example.com:8000/web1"`
	Username string `json:"username,omitempty" doc:"The user the rest-server knows the server as"`
	Password string `json:"password,omitempty" doc:"A reference to the user's password, set through the change's secrets"`
}

// B2Target is a repository in a Backblaze B2 bucket.
type B2Target struct {
	Bucket     string `json:"bucket" doc:"The bucket" example:"acme-backups"`
	Prefix     string `json:"prefix,omitempty" doc:"The folder in the bucket the repository is in" example:"web1"`
	AccountID  string `json:"accountId" doc:"The application key's ID"`
	AccountKey string `json:"accountKey,omitempty" doc:"A reference to the application key, set through the change's secrets"`
}

// ProviderSpec names an add-on's backup destination and its settings.
type ProviderSpec struct {
	Name     string         `json:"name" doc:"The provider, as the add-on calls it at provide.backup-target" example:"dropbox"`
	Settings map[string]any `json:"settings,omitempty" doc:"The provider's settings, as its add-on asks for them, without secrets"`
	// Secret is a secret the provider needs, such as an API token, which
	// it gets as its secret setting.
	Secret string `json:"secret,omitempty" doc:"A secret the provider needs, such as an API token; it reaches the provider as its secret setting"`
}

// DestinationStatus is what the repository was last seen as.
type DestinationStatus struct {
	store.Status
	// Location says where the repository is, without its credentials.
	Location   string `json:"location,omitempty" doc:"Where the repository is, without its credentials"`
	Repository string `json:"repository,omitempty" doc:"The repository's ID, which stays the same wherever it is copied"`
	Restic     string `json:"restic,omitempty" doc:"The version of restic that last opened it"`
	// Key is the fingerprint of the backup key the repository opens with.
	Key        string    `json:"key,omitempty" doc:"The fingerprint of the backup key the repository opens with"`
	Snapshots  int       `json:"snapshots,omitempty" doc:"How many backups it holds"`
	SizeBytes  int64     `json:"sizeBytes,omitempty" doc:"What it takes at the destination, in bytes"`
	MeasuredAt time.Time `json:"measuredAt,omitzero" doc:"When its size was last measured"`
	LastBackup time.Time `json:"lastBackup,omitzero" doc:"When a backup last went to it"`
	LastPrune  time.Time `json:"lastPrune,omitzero" doc:"When the space of backups no longer kept was last given back"`
	// Check is how its last integrity check and restore test went.
	Check *TestSummary `json:"check,omitempty" doc:"How its last integrity check went"`
	Test  *TestSummary `json:"test,omitempty" doc:"How its last restore test went"`
}

// TestSummary is how a check or a restore test went.
type TestSummary struct {
	At      time.Time `json:"at" doc:"When it ran"`
	Passed  bool      `json:"passed" doc:"Whether it found everything as it should be"`
	Message string    `json:"message,omitempty" doc:"What it found wrong"`
}

// Target says what a policy backs up, or a schedule snapshots.
type Target struct {
	// Server takes the server itself: the panel's settings and secrets,
	// and the data of what belongs to the server rather than an account.
	Server bool `json:"server,omitempty" doc:"Whether it takes the server itself: the panel's settings and secrets, and the data of what belongs to the server rather than an account"`
	// AllAccounts takes every account, those opened later too.
	AllAccounts bool `json:"allAccounts,omitempty" doc:"Whether it takes every account, those opened later too"`
	// Plans take the accounts on hosting plans, as the plans hold them
	// when it runs.
	Plans     []store.ID `json:"plans,omitempty" maxItems:"64" doc:"Hosting plans whose accounts it takes, with everything they have, those opened on or moved to them later too"`
	Accounts  []store.ID `json:"accounts,omitempty" doc:"Accounts it takes, with everything they have"`
	Resources []store.ID `json:"resources,omitempty" doc:"Single resources it takes, such as one site or one database"`
	// Paths are further directories of the server's to take.
	Paths []string `json:"paths,omitempty" maxItems:"64" doc:"Further directories to take, under /srv/racksail or on the data disks under /mnt/racksail" example:"[\"/mnt/racksail/tank/media\"]"`
	// Exclude are patterns of what to leave out, as restic matches them.
	Exclude []string `json:"exclude,omitempty" maxItems:"128" doc:"Patterns of what to leave out, such as *.tmp or /srv/racksail/accounts/*/tmp, beside what each module already leaves out" example:"[\"*.tmp\"]"`
}

// Retention says how many backups or snapshots are kept. The newest of
// each hour, day, week, month and year are kept for as many as each says,
// and the newest Last of any.
type Retention struct {
	Last    int `json:"last,omitempty" minimum:"0" maximum:"1000" doc:"How many of the newest are kept, whenever they were made"`
	Hourly  int `json:"hourly,omitempty" minimum:"0" maximum:"1000" doc:"For how many of the last hours one is kept"`
	Daily   int `json:"daily,omitempty" minimum:"0" maximum:"1000" doc:"For how many of the last days one is kept"`
	Weekly  int `json:"weekly,omitempty" minimum:"0" maximum:"1000" doc:"For how many of the last weeks one is kept"`
	Monthly int `json:"monthly,omitempty" minimum:"0" maximum:"1000" doc:"For how many of the last months one is kept"`
	Yearly  int `json:"yearly,omitempty" minimum:"0" maximum:"100" doc:"For how many of the last years one is kept"`
}

// Empty reports whether the retention keeps nothing in particular.
func (r Retention) Empty() bool { return r == Retention{} }

// Backup frequencies.
const (
	FrequencyHourly = "hourly"
	FrequencyDaily  = "daily"
	FrequencyWeekly = "weekly"
)

// PolicySpec says what is backed up, how often, to which destinations,
// and how long backups are kept.
type PolicySpec struct {
	Name      string `json:"name" doc:"The policy's name: lowercase letters, digits and hyphens" example:"nightly"`
	Target    Target `json:"target" doc:"What the policy backs up"`
	Frequency string `json:"frequency" enum:"hourly,daily,weekly" doc:"How often it backs up: every hour, every day, or every week, at a time of its own within the backup window"`
	// Keep is the retention of the policy's backups at every destination.
	Keep Retention `json:"keep" doc:"How many backups are kept"`
	// FollowPlans backs the accounts on a hosting plan up as often, and
	// keeps as many of their backups, as their plan says; accounts whose
	// plan takes no backups are left out.
	FollowPlans  bool       `json:"followPlans,omitempty" doc:"Whether accounts on a hosting plan are backed up as often, and their backups kept as long, as their plan says; those whose plan takes none are left out"`
	Destinations []store.ID `json:"destinations" minItems:"1" maxItems:"8" doc:"The destinations every backup goes to, each in turn"`
	Paused       bool       `json:"paused,omitempty" doc:"Whether backups stop until it is resumed; what was backed up stays"`
	Description  string     `json:"description,omitempty" maxLength:"200" doc:"What the policy is for"`
}

// PolicyStatus is how the policy's backups went.
type PolicyStatus struct {
	store.Status
	// Last is the last backup, and LastSuccess when one last worked at
	// every destination.
	Last        *RunSummary `json:"last,omitempty" doc:"How the last backup went"`
	LastSuccess time.Time   `json:"lastSuccess,omitzero" doc:"When a backup last worked at every destination"`
	// Next is when each frequency it runs at is next due.
	Next map[string]time.Time `json:"next,omitempty" doc:"When it next backs up, by how often: its own frequency, and those of the plans its accounts are on"`
	// Ran is when each frequency last ran.
	Ran      map[string]time.Time `json:"ran,omitempty" doc:"When it last backed up, by how often"`
	Accounts int                  `json:"accounts,omitempty" doc:"How many accounts it backs up"`
	// Job is the backup running now.
	Job store.ID `json:"job,omitempty" doc:"The backup running now"`
}

// RunSummary is how one backup went.
type RunSummary struct {
	Run       store.ID  `json:"run" doc:"The backup's ID"`
	Started   time.Time `json:"started" doc:"When it started"`
	Finished  time.Time `json:"finished,omitzero" doc:"When it ended"`
	Outcome   string    `json:"outcome" enum:"running,succeeded,partial,failed,held" doc:"How it went: succeeded at every destination, partial when some of what it took or some destinations failed, failed, or held back by a hook until its next time"`
	Added     int64     `json:"addedBytes,omitempty" doc:"What it added at the destinations, in bytes, after deduplication and compression"`
	Processed int64     `json:"processedBytes,omitempty" doc:"How much data it read, in bytes"`
	Message   string    `json:"message,omitempty" doc:"What went wrong"`
}

// RunOutput is what starting a backup, check or snapshot answers with.
type RunOutput struct {
	Job store.ID `json:"job" doc:"The job that does it, whose progress and log can be followed"`
}

// ScheduleSpec takes read-only Btrfs snapshots of what it targets on a
// schedule, and keeps as many as it says.
type ScheduleSpec struct {
	Name   string `json:"name" doc:"The schedule's name: lowercase letters, digits and hyphens" example:"hourly-sites"`
	Target Target `json:"target" doc:"What is snapshotted: the subvolumes that hold it, each whole"`
	// Every is how often a snapshot is taken.
	Every       int       `json:"everyMinutes" minimum:"5" maximum:"10080" doc:"How often a snapshot is taken, in minutes" example:"60"`
	Keep        Retention `json:"keep" doc:"How many snapshots are kept"`
	Paused      bool      `json:"paused,omitempty" doc:"Whether snapshots stop until it is resumed; those taken stay until they expire"`
	Description string    `json:"description,omitempty" maxLength:"200" doc:"What the schedule is for"`
}

// ScheduleStatus is what the schedule last did.
type ScheduleStatus struct {
	store.Status
	Last      time.Time `json:"last,omitzero" doc:"When the last snapshot was taken"`
	Next      time.Time `json:"next,omitzero" doc:"When the next is due"`
	Snapshots int       `json:"snapshots,omitempty" doc:"How many of its snapshots are kept"`
	// Unprotected are paths no snapshot covers, such as those that aren't
	// on Btrfs, what is below the schedule's own included.
	Unprotected []string `json:"unprotected,omitempty" doc:"What the schedule takes that no snapshot holds, such as what isn't on Btrfs"`
	Error       string   `json:"error,omitempty" doc:"Why the last snapshot failed"`
}

// KeySpec is the backup key: what every destination's repository opens
// with, and what the secrets in accounts' archives are encrypted to. It is
// made and replaced only through the key ceremony, which shows it once.
type KeySpec struct {
	// Key refers to the key; Previous to the one it replaced, which opens
	// the repositories not moved to the new one yet, and Older to those
	// replaced before it. Every replaced key is kept: a destination that
	// was away through two ceremonies opens only with an older one, and
	// the secrets in backups and archives made before a ceremony are
	// sealed to the key of their time.
	Key      string   `json:"key" doc:"A reference to the backup key"`
	Previous string   `json:"previous,omitempty" doc:"A reference to the key this one replaced, which opens the repositories until they move to the new one"`
	Older    []string `json:"older,omitempty" doc:"References to the other keys it replaced, which a destination that was away moves from and which open the secrets in older backups and archives"`
	// Fingerprint tells keys apart without showing them.
	Fingerprint string `json:"fingerprint" doc:"What tells the key apart from others without showing it" example:"7f3a-91c2"`
	// Recipient is the age recipient made from the key, which archives'
	// secrets are encrypted to.
	Recipient string `json:"recipient" doc:"The age recipient made from the key, which the secrets in backups and archives are encrypted to"`
	// Confirmed is when the person who saw it said they saved it.
	Confirmed time.Time `json:"confirmed" doc:"When the person shown the key confirmed they saved it"`
}

// KeyStatus is how far the destinations are with the key.
type KeyStatus struct {
	store.Status
	// Destinations are those whose repositories open with the key.
	Destinations []store.ID `json:"destinations,omitempty" doc:"The destinations whose repositories open with this key"`
	// Pending are those still opening with a key this one replaced.
	Pending []store.ID `json:"pending,omitempty" doc:"The destinations still opening with a key this one replaced"`
}

// Restore point sources.
const (
	SourceBackup   = "backup"
	SourceSnapshot = "snapshot"
	SourceRequest  = "request"
	SourceChange   = "change"
)

// RestoreSpec puts data back from a restore point: files and folders, or
// the data of resources, in their place or elsewhere.
type RestoreSpec struct {
	// Point is the restore point, as the time browser lists it.
	Point string `json:"point" doc:"The restore point to restore from, as listBackupsPoints names it" example:"backup:bkdest_01jaz3k4m5n6p7q8r9s0t1u2v3:9f2c..."`
	// Resources restore the data of resources; Paths files and folders.
	Resources []RestoreResource `json:"resources,omitempty" maxItems:"500" doc:"Resources whose data is restored, each into itself or into another resource of its kind"`
	Paths     []string          `json:"paths,omitempty" maxItems:"500" doc:"Files and folders to restore, by the paths they had" example:"[\"/srv/racksail/accounts/acme/sites/example.com/public/wp-config.php\"]"`
	// To puts the files and folders under another directory, as they were
	// below their own; their own places when empty.
	To string `json:"to,omitempty" doc:"A directory the files and folders go into, keeping the paths they had below it; their own places when left out" example:"/srv/racksail/accounts/acme/restored"`
	// Replace overwrites what is there; otherwise only what is missing
	// comes back.
	Replace bool `json:"replace,omitempty" doc:"Whether what is there is replaced; otherwise only what is missing comes back, and everything else stays as it is"`
	// NoSnapshot skips the snapshot of what is there that a restore takes
	// first, so it can be undone.
	NoSnapshot bool `json:"noSnapshot,omitempty" doc:"Whether to skip the snapshot of what is there that a restore takes first, so it can be put back"`
	// KeepPools leaves what is still on the server's storage pools alone, as
	// after a server lost its system disk but not its others: that is newer
	// than any backup.
	KeepPools   bool   `json:"keepPools,omitempty" doc:"Whether a folder on a storage pool that still has files in it stays as it is, even when the restore replaces what is there; what the pools hold after a server lost its system disk is newer than its backups"`
	Description string `json:"description,omitempty" maxLength:"200" doc:"Why the restore was made"`
}

// RestoreResource is a resource whose data is restored.
type RestoreResource struct {
	ID store.ID `json:"id" doc:"The resource whose data the restore point holds"`
	// Into is another resource of the same kind the data goes into, such
	// as a new database for a copy; the resource itself when empty.
	Into store.ID `json:"into,omitempty" doc:"Another resource of the same kind the data goes into, such as a new database for a copy; the resource itself when left out"`
}

// RestoreStatus is how the restore went.
type RestoreStatus struct {
	store.Status
	// State is pending until the restore starts, then running, done or
	// failed.
	State    string    `json:"state,omitempty" enum:"pending,running,done,failed" doc:"Where the restore is: pending, running, done or failed"`
	Job      store.ID  `json:"job,omitempty" doc:"The job that restores"`
	Started  time.Time `json:"started,omitzero" doc:"When it started"`
	Finished time.Time `json:"finished,omitzero" doc:"When it ended"`
	Files    int64     `json:"files,omitempty" doc:"How many files came back"`
	Bytes    int64     `json:"bytes,omitempty" doc:"How much came back, in bytes"`
	// Snapshot is the snapshot taken of what was there first.
	Snapshot string `json:"snapshot,omitempty" doc:"The restore point of what was there before, which restoring again from puts it back"`
	// Lacking are up to a hundred paths the restore was to put back that
	// its restore point holds nothing of.
	Lacking []string `json:"lacking,omitempty" doc:"What the restore was to put back that its restore point holds nothing of, such as a file made later or what was on a disk no snapshot covers; up to a hundred paths"`
	// Kept are up to a hundred paths on storage pools that KeepPools left as
	// they were.
	Kept  []string `json:"kept,omitempty" doc:"What was still on the server's storage pools, which the restore left as it was; up to a hundred paths"`
	Error string   `json:"error,omitempty" doc:"Why the restore failed"`
}

// Restore states.
const (
	StatePending = "pending"
	StateRunning = "running"
	StateDone    = "done"
	StateFailed  = "failed"
)

// How an archive's secrets are kept.
const (
	SecretsEncrypted = "encrypted"
	SecretsPlain     = "plain"
	SecretsOmit      = "omit"
)

// ArchiveSpec is a portable archive of an account: its resources and
// their data, in the format every Racksail server and migration reads.
type ArchiveSpec struct {
	// Secrets says how the secret values the account's things need are
	// kept: encrypted to Recipients, in plain text, or left out.
	Secrets     string   `json:"secrets,omitempty" enum:"encrypted,plain,omit" doc:"How the passwords and keys the account's things need are kept: encrypted to the recipients, in plain text for an archive that never leaves the server, or left out so new ones are made; encrypted when left out"`
	Recipients  []string `json:"recipients,omitempty" maxItems:"8" doc:"age recipients or SSH public keys the secrets are encrypted to; the backup key's when left out" example:"[\"age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p\"]"`
	Description string   `json:"description,omitempty" maxLength:"200" doc:"What the archive is for"`
}

// ArchiveStatus is the archive, once made.
type ArchiveStatus struct {
	store.Status
	State     string    `json:"state,omitempty" enum:"pending,running,done,failed" doc:"Where the archive is: pending, being made, done or failed"`
	Job       store.ID  `json:"job,omitempty" doc:"The job that makes it"`
	SizeBytes int64     `json:"sizeBytes,omitempty" doc:"The archive's size, in bytes"`
	SHA256    string    `json:"sha256,omitempty" doc:"The archive's SHA-256, in hex"`
	Items     int       `json:"items,omitempty" doc:"How many of the account's things it holds"`
	Made      time.Time `json:"made,omitzero" doc:"When it was made"`
	Expires   time.Time `json:"expires,omitzero" doc:"When it is deleted"`
	Skipped   []string  `json:"skipped,omitempty" doc:"Resources it couldn't take, with why"`
	Error     string    `json:"error,omitempty" doc:"Why making it failed"`
}

// ReplicationSpec copies subvolumes to a standby server with Btrfs send
// and receive, over the agents' mutual TLS, so the standby has them as
// they were at the last copy.
type ReplicationSpec struct {
	Name string `json:"name" doc:"The replication's name: lowercase letters, digits and hyphens" example:"standby"`
	// To is the standby server.
	To     store.ID `json:"to" doc:"The server the copies go to"`
	Target Target   `json:"target" doc:"What is copied: the subvolumes that hold it"`
	Every  int      `json:"everyMinutes" minimum:"5" maximum:"1440" doc:"How often a copy is made, in minutes; each sends only what changed since the last" example:"15"`
	// Keep is how many copies the standby keeps of each subvolume.
	Keep        int    `json:"keep,omitempty" minimum:"1" maximum:"100" doc:"How many copies of each subvolume the standby keeps; 3 when left out"`
	UploadKiB   int    `json:"uploadKiB,omitempty" minimum:"0" maximum:"10485760" doc:"The most a copy sends, in KiB per second; no limit when left out"`
	Paused      bool   `json:"paused,omitempty" doc:"Whether copying stops until it is resumed"`
	Description string `json:"description,omitempty" maxLength:"200" doc:"What the replication is for"`
}

// ReplicationStatus is how the copies went.
type ReplicationStatus struct {
	store.Status
	Last  time.Time `json:"last,omitzero" doc:"When the last copy was made"`
	Next  time.Time `json:"next,omitzero" doc:"When the next is due"`
	Sent  int64     `json:"sentBytes,omitempty" doc:"What the last copy sent, in bytes"`
	Error string    `json:"error,omitempty" doc:"Why the last copy failed"`
	// Subvolumes are the copies the standby has, by subvolume.
	Subvolumes []ReplicaState `json:"subvolumes,omitempty" doc:"The subvolumes copied, with the last copy the standby has of each"`
}

// ReplicaState is the last copy of one subvolume.
type ReplicaState struct {
	Source string    `json:"source" doc:"The subvolume on this server" example:"/srv/racksail"`
	Copy   string    `json:"copy" doc:"Its last copy on the standby"`
	Taken  time.Time `json:"taken" doc:"When the copy was taken"`
	// Server is the other server of a cluster the subvolume is on.
	Server store.ID `json:"server,omitempty" doc:"The other server of the cluster the subvolume is on; empty for the panel's own"`
}
