package backups

import (
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Destination is the backups.destination kind.
var Destination = store.Define[DestinationSpec, DestinationStatus](store.KindInfo{
	Name: "backups.destination", Prefix: "bkdest", Scope: store.ScopeServer,
	Title: "Backup destination", Plural: "destinations",
	Description: "A restic repository backups go to: a directory on a disk of this server, S3-compatible storage, a server reached over SFTP, " +
		"a rest-server, Backblaze B2, or a destination an add-on provides. Everything in it is encrypted with the backup key, and restic is installed " +
		"the first time a destination is set up. Its upload and download can be limited, and it is checked and test-restored once a month.",
	Indexes: []store.Index{
		{Name: "name", Path: "name", Unique: true, Conflict: ErrDestTaken},
		{Name: "type", Path: "type"},
	},
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskHigh},
	Actions: []store.Action{
		{
			Name: "check", Title: "Check now", ChangeTitle: "Check a backup destination", Summary: "Check the repository's integrity and test a restore",
			Description: "Checks the repository's structure and reads part of its data back, then restores a sample of the newest backup into a scratch directory " +
				"and compares it, as the monthly check does. The result is kept with the destination's restore tests.",
			Risk: store.RiskLow, Output: RunOutput{}, Long: true, Past: "checked",
		},
		{
			Name: "prune", Title: "Give back space", ChangeTitle: "Give back space on a backup destination", Summary: "Forget the backups no policy keeps and give back their space",
			Description: "Forgets every backup older than its policy keeps, then removes the data no backup left uses. This runs on its own every few days.",
			Risk:        store.RiskMedium, Output: RunOutput{}, Long: true, Destructive: true, Past: "pruned",
		},
		{
			Name: "unlock", Title: "Unlock", Summary: "Remove locks a stopped backup left in the repository",
			Description: "Removes the locks a backup, restore or check that was stopped left behind, which keep others out until they expire.",
			Risk:        store.RiskLow, Past: "unlocked",
		},
	},
	UI: store.UIHints{
		Icon: "hard-drive-upload", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.type", Format: "badge"}, {Field: "status.location"}, {Field: "status.sizeBytes", Format: "bytes"}, {Field: "status.lastBackup", Format: "date"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "location", Fields: []string{"name", "type", "local", "s3", "sftp", "rest", "b2", "provider", "description"}},
			{Name: "limits", Fields: []string{"uploadKiB", "downloadKiB", "compression"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"name":               {CreateOnly: true, Placeholder: "offsite"},
			"type":               {CreateOnly: true, Widget: "select"},
			"local.pool":         {Widget: "resource", Kind: "storage.pool", CreateOnly: true},
			"local.path":         {CreateOnly: true},
			"local.quotaBytes":   {Widget: "size"},
			"s3.secretAccessKey": {Sensitive: true},
			"sftp.privateKey":    {Sensitive: true, Widget: "textarea"},
			"sftp.hostKey":       {Widget: "textarea"},
			"rest.password":      {Sensitive: true},
			"b2.accountKey":      {Sensitive: true},
			"provider.settings":  {Widget: "code"},
			"provider.secret":    {Sensitive: true},
			"uploadKiB":          {Placeholder: "0"},
			"downloadKiB":        {Placeholder: "0"},
			"compression":        {Widget: "select"},
			"s3.endpoint":        {Placeholder: "s3.amazonaws.com"},
			"sftp.port":          {Placeholder: "22"},
			"rest.url":           {Placeholder: "https://backup.example.com:8000/web1"},
			"provider.name":      {CreateOnly: true},
		},
	},
	// The repository holds backups, which backups never take.
	Backup: store.Backup{SettingsOnly: true},
})

// Policy is the backups.policy kind.
var Policy = store.Define[PolicySpec, PolicyStatus](store.KindInfo{
	Name: "backups.policy", Prefix: "bkpol", Scope: store.ScopeServer,
	Title: "Backup policy", Plural: "policies",
	Description: "What is backed up, how often, to which destinations and for how long: the server itself, accounts, single resources or directories. " +
		"Each backup takes database dumps and the settings of what it backs up as well as files, from read-only snapshots where the data is on Btrfs, " +
		"at the lowest CPU and disk priority and at a time of its own within the backup window. A policy can take the accounts on hosting plans, those " +
		"opened on them later too, so each plan's backups go to destinations of their own, and accounts on a plan can follow its backup policy.",
	Indexes: []store.Index{
		{Name: "name", Path: "name", Unique: true, Conflict: ErrPolicyTaken},
		{Name: "destination", Path: "destinations"},
		{Name: "plan", Path: "target.plans"},
		{Name: "account", Path: "target.accounts"},
		{Name: "resource", Path: "target.resources"},
	},
	Actions: []store.Action{{
		Name: "run", Title: "Back up now", ChangeTitle: "Run a backup policy", Summary: "Back up what the policy takes now",
		Description: "Starts a backup of everything the policy takes, to each of its destinations, and answers with the job that does it. " +
			"Scheduled backups go on as before.",
		Risk: store.RiskLow, Output: RunOutput{}, Long: true, Past: "ran",
	}},
	UI: store.UIHints{
		Icon: "calendar-clock", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.frequency", Format: "badge"}, {Field: "status.lastSuccess", Format: "date"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "what", Fields: []string{"name", "target", "description"}},
			{Name: "when", Fields: []string{"frequency", "keep", "followPlans", "paused"}},
			{Name: "where", Fields: []string{"destinations"}},
		},
		Fields: map[string]store.FieldHint{
			"name":             {CreateOnly: true, Placeholder: "nightly"},
			"frequency":        {Widget: "select"},
			"destinations":     {Widget: "resource", Kind: "backups.destination"},
			"target.plans":     {Widget: "resource", Kind: capabilities.PlanKind},
			"target.accounts":  {Widget: "resource", Kind: "core.account"},
			"target.resources": {Widget: "resource"},
			"target.exclude":   {Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// Schedule is the backups.schedule kind.
var Schedule = store.Define[ScheduleSpec, ScheduleStatus](store.KindInfo{
	Name: "backups.schedule", Prefix: "bksched", Scope: store.ScopeServer,
	Title: "Snapshot schedule", Plural: "schedules",
	Description: "Takes read-only Btrfs snapshots of the subvolumes that hold what it targets on a schedule, which take no time and only the space of what " +
		"changed since, and keeps as many as it says. Files, folders and resources can be restored from any of them in the time browser.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, Conflict: ErrSchedTaken}},
	Actions: []store.Action{{
		Name: "snapshot", Title: "Snapshot now", ChangeTitle: "Take a snapshot of what a schedule targets", Summary: "Take a snapshot now",
		Description: "Takes a snapshot of what the schedule targets now, beside the scheduled ones, and keeps it as they are kept.",
		Risk:        store.RiskLow, Output: RunOutput{}, Past: "snapshotted",
	}},
	UI: store.UIHints{
		Icon: "camera", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.everyMinutes"}, {Field: "status.last", Format: "date"}, {Field: "status.snapshots"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name":             {CreateOnly: true, Placeholder: "hourly-sites"},
			"target.plans":     {Widget: "resource", Kind: capabilities.PlanKind},
			"target.accounts":  {Widget: "resource", Kind: "core.account"},
			"target.resources": {Widget: "resource"},
			"target.exclude":   {Advanced: true},
		},
	},
	// Snapshots are of data the kinds of what they target contribute.
	Backup: store.Backup{SettingsOnly: true},
})

// Key is the backups.key kind.
var Key = store.Define[KeySpec, KeyStatus](store.KindInfo{
	Name: "backups.key", Prefix: "bkkey", Scope: store.ScopeServer, Singleton: true, Confirm: true,
	Title: "Backup key", Plural: "keys",
	Description: "The backup key every destination's repository opens with, and which the secrets in backups and accounts' archives are encrypted to. " +
		"It is made by the key ceremony, which shows it once and keeps it only once the person shown it types the whole key back, " +
		"and replaced the same way: the repositories move to the new key, and the old one stops opening them. " +
		"The panel keeps the keys it replaced, so a destination that was away moves from the one it still opens with, " +
		"and the secrets in older backups and archives still open.",
	Risks: store.Risks{Create: store.RiskHigh, Update: store.RiskHigh, Delete: store.RiskCritical},
	UI: store.UIHints{
		Icon: "key-round", TitleField: "fingerprint", Hidden: true,
		Fields: map[string]store.FieldHint{"key": {Sensitive: true}, "previous": {Sensitive: true}, "older": {Sensitive: true}},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// Restore is the backups.restore kind.
var Restore = store.Define[RestoreSpec, RestoreStatus](store.KindInfo{
	Name: "backups.restore", Prefix: "bkrst", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
	Title: "Restore", Plural: "restores",
	Description: "Puts data back from a restore point: files and folders, or the data of resources such as a site's files or a database, " +
		"in their own place or somewhere else, after taking a snapshot of what is there so the restore can be put back. " +
		"A resource restored into itself from an account's backup also gets back the settings its module puts back, such as a zone's records. " +
		"An account's people restore from their own account's restore points.",
	Risks:  store.Risks{Create: store.RiskHigh, Update: store.RiskLow, Delete: store.RiskLow},
	Backup: store.Backup{Exclude: true, Reason: "A restore records what was put back; what it restored is backed up with the resources that hold it."},
	Actions: []store.Action{{
		Name: "retry", Title: "Try again", ChangeTitle: "Try a restore again", Summary: "Put back what a restore that failed couldn't",
		Description: "Tries a restore that failed again, and answers with the job that does it. What it put back already stays as it is now; " +
			"the rest is put back as it would have been the first time.",
		Risk: store.RiskHigh, Output: RunOutput{}, Long: true, Past: "retried",
	}},
	UI: store.UIHints{
		Icon: "history", TitleField: "point", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.point"}, {Field: "status.state", Format: "badge"}, {Field: "status.files"}, {Field: "status.bytes", Format: "bytes"}, {Field: "status.finished", Format: "date"}},
		Fields: map[string]store.FieldHint{
			"point":          {CreateOnly: true},
			"paths":          {CreateOnly: true},
			"resources.id":   {Widget: "resource", CreateOnly: true},
			"resources.into": {Widget: "resource", CreateOnly: true},
			"to":             {CreateOnly: true},
			"replace":        {CreateOnly: true},
			"noSnapshot":     {CreateOnly: true, Advanced: true},
			"keepPools":      {CreateOnly: true, Advanced: true},
			"resources":      {CreateOnly: true},
		},
	},
})

// Archive is the backups.archive kind.
var Archive = store.Define[ArchiveSpec, ArchiveStatus](store.KindInfo{
	Name: "backups.archive", Prefix: "bkarch", Scope: store.ScopeAccount,
	Title: "Account archive", Plural: "archives",
	Description: "A portable archive of an account: every resource with its settings and data, in the format every Racksail server and migration reads, " +
		"to download or to move the account. Its secrets are encrypted to the keys given, kept in plain text, or left out. It is deleted after a few days.",
	Risks:  store.Risks{Create: store.RiskLow, Delete: store.RiskLow},
	Backup: store.Backup{Exclude: true, Reason: "An archive is made from the account's resources, which are backed up themselves."},
	UI: store.UIHints{
		Icon: "package", SubtitleField: "description",
		Columns: []store.Column{{Field: "status.state", Format: "badge"}, {Field: "status.sizeBytes", Format: "bytes"}, {Field: "status.made", Format: "date"}, {Field: "status.expires", Format: "date"}},
		Fields: map[string]store.FieldHint{
			"secrets":    {Widget: "select", CreateOnly: true},
			"recipients": {CreateOnly: true},
		},
	},
})

// Replication is the backups.replication kind.
var Replication = store.Define[ReplicationSpec, ReplicationStatus](store.KindInfo{
	Name: "backups.replication", Prefix: "bkrepl", Scope: store.ScopeServer,
	Title: "Replication", Plural: "replications",
	Description: "Copies the subvolumes that hold what it targets to a standby server with Btrfs send and receive, over the agents' mutual TLS, " +
		"sending only what changed since the last copy, so the standby can take over with data as fresh as the last copy.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, Conflict: ErrReplTaken}, {Name: "to", Path: "to"}},
	Risks:   store.Risks{Create: store.RiskMedium},
	Actions: []store.Action{{
		Name: "replicate", Title: "Copy now", ChangeTitle: "Run a replication", Summary: "Copy to the standby now",
		Description: "Sends what changed since the last copy to the standby server now, beside the scheduled copies.",
		Risk:        store.RiskLow, Output: RunOutput{}, Long: true, Past: "replicated",
	}},
	UI: store.UIHints{
		Icon: "copy", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.to", Format: "link"}, {Field: "status.last", Format: "date"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name":             {CreateOnly: true},
			"to":               {Widget: "resource", Kind: "cluster.server", CreateOnly: true},
			"target.plans":     {Widget: "resource", Kind: capabilities.PlanKind},
			"target.accounts":  {Widget: "resource", Kind: "core.account"},
			"target.resources": {Widget: "resource"},
		},
	},
	// The standby's copies are of data the kinds of what it targets contribute.
	Backup: store.Backup{SettingsOnly: true},
})

// kinds lists the module's kinds.
var kinds = []store.Kind{Destination, Policy, Schedule, Key, Restore, Archive, Replication}

// Permissions the module adds beyond its kinds' operations.
var (
	// PermPoints lets someone browse the restore points of what they may
	// read, and the files in them.
	PermPoints = auth.RegisterPermission("backups.point.read",
		"Browse the restore points of what one may read, and the files in them.", store.ScopeServer, store.ScopeReseller, store.ScopeAccount)
	// PermKey lets someone make the backup key, see it once and replace it.
	PermKey = auth.RegisterPermission("backups.destination.key",
		"Make the backup key and see it once, and replace it with a new one.", store.ScopeServer)
	// PermAccountBackup lets someone back an account up now, as often as
	// its plan allows.
	PermAccountBackup = auth.RegisterPermission("backups.account.backup",
		"Back an account up now, beside its scheduled backups, as its hosting plan allows.", store.ScopeServer, store.ScopeReseller, store.ScopeAccount)
	// PermServerRestore lets someone restore the whole server.
	PermServerRestore = auth.RegisterPermission("backups.server.restore",
		"Restore the whole server from a backup, its panel and every account.", store.ScopeServer)
)
