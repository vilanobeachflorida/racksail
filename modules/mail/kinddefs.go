package mail

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Errors of the mail module's kinds.
var (
	ErrAddressTaken  = i18n.Define("mail.address_taken", http.StatusConflict, "{value} is already a mailbox or an alias.")
	ErrDomainTaken   = i18n.Define("mail.domain_taken", http.StatusConflict, "{value} already receives mail on this server.")
	ErrNoDomain      = i18n.Define("mail.no_domain", http.StatusUnprocessableEntity, "{domain} isn't one of the account's mail domains. Add it as a mail domain first.")
	ErrNoMailbox     = i18n.Define("mail.no_mailbox", http.StatusUnprocessableEntity, "There's no such mailbox in this account.")
	ErrDomainInUse   = i18n.Define("mail.domain_in_use", http.StatusConflict, "{domain} still has {count} mailboxes or aliases. Delete them first.")
	ErrNoSeed        = i18n.Define("mail.not_ready", http.StatusConflict, "The mail module is still starting; try again in a moment.")
	ErrAddressInUse  = i18n.Define("mail.outbound_address", http.StatusUnprocessableEntity, "{address} isn't one of the server's addresses for outgoing mail. Give it that role in the network settings first.")
	ErrNotQuarantine = i18n.Define("mail.not_quarantined", http.StatusNotFound, "{id} isn't held in quarantine for this mailbox.")
	ErrNotHeld       = i18n.Define("mail.not_held", http.StatusNotFound, "{id} isn't held in quarantine.")
	ErrToolFailed    = i18n.Define("mail.tool_failed", http.StatusBadGateway, "Cyrus IMAP didn't do what was asked: {reason}.")
	ErrNoWebmail     = i18n.Define("mail.no_webmail", http.StatusConflict, "Webmail isn't set up on this server. Set it up in the mail settings first.")
	ErrImportRunning = i18n.Define("mail.import_running", http.StatusConflict, "Mail is being copied into this mailbox already.")
	ErrUnreachable   = i18n.Define("mail.source_unreachable", http.StatusUnprocessableEntity, "{host} isn't a server mail can be copied from: {reason}.")
	ErrZoneElsewhere = i18n.Define("mail.zone_elsewhere", http.StatusForbidden, "{domain} is in a DNS zone another account has on this server, so only that account can receive its mail.")
	ErrNameElsewhere = i18n.Define("mail.name_elsewhere", http.StatusForbidden, "{domain} can't receive mail here: another account's site or mail domain on this server uses {name}.")
)

// The names of the module's kinds.
const (
	kindServer        = "mail.server"
	kindDomain        = "mail.domain"
	kindMailbox       = "mail.mailbox"
	kindAlias         = "mail.alias"
	kindAutoresponder = "mail.autoresponder"
	kindFilter        = "mail.filter"
	kindAppPassword   = "mail.app_password"
	kindImport        = "mail.import"
	kindWebmail       = "mail.webmail"

	// accountKind is the panel's accounts, whose Linux users sites send
	// mail as.
	accountKind = "core.account"
)

// Server is mail.server, the mail server's settings.
var Server = store.Define[ServerSpec, ServerStatus](store.KindInfo{
	Name: kindServer, Prefix: "mailsrv", Scope: store.ScopeServer, Singleton: true,
	Title: "Mail server", Plural: "servers",
	Description: "The mail server's settings, which apply to every mail domain: its name, a relay outgoing mail goes through, " +
		"how much mail may go out, spam filtering and the protocols mail clients reach it with. The mail module adds it with the " +
		"first mail domain; its actions manage the mail queue.",
	Actions: []store.Action{
		{
			Name: "flush_queue", Title: "Retry the queue", ChangeTitle: "Retry the mail queue", Summary: "Try delivering every waiting message again now",
			Description: "Asks Postfix to try every message waiting in the queue again now, rather than at its next retry.",
			Risk:        store.RiskLow, Output: QueueOutput{}, Reversible: true, Past: "queue_flushed",
		},
		{
			Name: "hold_messages", Title: "Hold messages", ChangeTitle: "Hold queued messages", Summary: "Hold messages in the queue",
			Description: "Puts messages of the queue on hold, so Postfix leaves them alone until they are released or deleted.",
			Risk:        store.RiskMedium, Input: QueueInput{}, Output: QueueOutput{}, Reversible: true, Past: "messages_held",
		},
		{
			Name: "release_messages", Title: "Release messages", ChangeTitle: "Release held messages", Summary: "Release held messages",
			Description: "Releases messages held in the queue, quarantined ones included, so Postfix delivers them.",
			Risk:        store.RiskMedium, Input: QueueInput{}, Output: QueueOutput{}, Past: "messages_released",
		},
		{
			Name: "delete_messages", Title: "Delete messages", ChangeTitle: "Delete queued messages", Summary: "Delete messages from the queue",
			Description: "Deletes messages from the queue for good: they are neither delivered nor bounced. Without IDs, it empties the queue.",
			Risk:        store.RiskHigh, Destructive: true, Input: QueueInput{}, Output: QueueOutput{}, Past: "messages_deleted",
		},
		{
			Name: "learn_messages", Title: "Train the spam filter", ChangeTitle: "Train the spam filter from queued messages", Summary: "Teach the spam filter from messages it holds",
			Description: "Teaches the spam filter that messages it holds in quarantine are spam, deleting them, or that they aren't, " +
				"releasing them, whoever they are for, so it judges the next ones better.",
			Risk: store.RiskMedium, Input: LearnInput{}, Output: QueueOutput{}, Past: "messages_learned",
		},
		{
			Name: "send_test", Title: "Send a test message", ChangeTitle: "Send a test message through the mail server", Summary: "Send a test message through the mail server",
			Description: "Hands a short message to Postfix for the address given, signed and sent as any other, so the message trace and the recipient show how delivery went.",
			Risk:        store.RiskLow, Input: SendTestInput{}, Output: SendTestOutput{}, Past: "test_sent",
		},
	},
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "server", TitleField: "hostname",
		Fields: map[string]store.FieldHint{
			"hostname": {Order: 0}, "postmaster": {Order: 1}, "platformSender": {Order: 2}, "messageSizeMB": {Order: 3},
			"relay.password": {Sensitive: true, Widget: "password"},
		},
		Groups: []store.FieldGroup{
			{Name: "Relay", Fields: []string{"relay"}},
			{Name: "Limits", Fields: []string{"limits"}},
			{Name: "Spam", Fields: []string{"spam"}},
			{Name: "Advanced", Fields: []string{"protocols", "reportDays"}, Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(defaultServer).WithValidator(validateServer)

// Domain is mail.domain.
var Domain = store.Define[DomainSpec, DomainStatus](store.KindInfo{
	Name: kindDomain, Prefix: "mdom", Scope: store.ScopeAccount,
	Title: "Mail domain", Plural: "domains",
	Description: "A domain that receives mail on this server, with its catch-all, DKIM signing, SPF, DMARC, MTA-STS and TLS reporting, " +
		"and the records they need in DNS, which the server keeps when its DNS serves the zone. Mail clients set themselves up from " +
		"the domain's autoconfig and autodiscover names, and webmail answers at webmail.<domain>.",
	Actions: []store.Action{
		{
			Name: "rotate_dkim", Title: "Rotate the DKIM key", ChangeTitle: "Rotate a mail domain's DKIM key", Summary: "Publish a new DKIM key, or start signing with the one published",
			Description: "Rotating is two steps, so receivers find a new key before mail is signed with it. The first publishes a new key beside " +
				"the one signing; the second, once DNS has it, signs with the new key and keeps the old one published for mail on its way. " +
				"When this server's DNS serves the zone, the second step can follow the first at once.",
			Risk: store.RiskMedium, Output: RotateOutput{}, Reversible: true, Past: "dkim_rotated",
		},
		{
			Name: "retire_dkim", Title: "Retire the old DKIM key", ChangeTitle: "Retire a mail domain's old DKIM key", Summary: "Stop publishing the key mail was signed with before the last rotation",
			Description: "Removes the previous DKIM key from DNS once mail signed with it has arrived, a few days after a rotation.",
			Risk:        store.RiskLow, Reversible: true, Past: "dkim_retired",
		},
		{
			Name: "suspend", Title: "Suspend", Summary: "Suspend the domain's mail",
			Description: "Keeps receiving the domain's mail, but nobody signs in to its mailboxes or sends from them until it is unsuspended.",
			Risk:        store.RiskMedium, Reversible: true,
		},
		{
			Name: "unsuspend", Title: "Unsuspend", Summary: "Let the domain's mailboxes sign in and send again",
			Description: "Ends a suspension of the domain.",
			Risk:        store.RiskLow, Reversible: true,
		},
	},
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, Fold: true, Conflict: ErrDomainTaken}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "at-sign", TitleField: "name",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.dmarc.policy", Format: "badge"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name": {Order: 0, CreateOnly: true, Placeholder: "example.com"}, "catchAll": {Order: 1},
			"relay.password": {Sensitive: true, Widget: "password"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(defaultDomain).WithValidator(validateDomain)

// Mailbox is mail.mailbox.
var Mailbox = store.Define[MailboxSpec, MailboxStatus](store.KindInfo{
	Name: kindMailbox, Prefix: "mbox", Scope: store.ScopeAccount,
	Title: "Mailbox", Plural: "mailboxes",
	Description: "A mailbox someone reads, over IMAP, POP3, JMAP or webmail, with its password, quota, forwarding, spam settings and " +
		"sending limit. Its mail stays in Cyrus IMAP on the server; deleting the mailbox deletes its mail.",
	Actions: []store.Action{
		{
			Name: "suspend", Title: "Suspend", Summary: "Suspend the mailbox",
			Description: "Keeps receiving mail, but nobody signs in or sends from the mailbox until it is unsuspended.",
			Risk:        store.RiskMedium, Reversible: true,
		},
		{
			Name: "unsuspend", Title: "Unsuspend", Summary: "Let the mailbox sign in and send again",
			Description: "Ends a suspension of the mailbox.", Risk: store.RiskLow, Reversible: true,
		},
		{
			Name: "release_quarantined", Title: "Release from quarantine", ChangeTitle: "Release a mailbox's quarantined messages", Summary: "Deliver messages the spam filter held for the mailbox",
			Description: "Releases messages held in quarantine for this mailbox, so they are delivered.",
			Risk:        store.RiskMedium, Input: QuarantineInput{}, Output: QueueOutput{}, Past: "quarantine_released",
		},
		{
			Name: "delete_quarantined", Title: "Delete from quarantine", ChangeTitle: "Delete a mailbox's quarantined messages", Summary: "Delete messages the spam filter held for the mailbox",
			Description: "Deletes messages held in quarantine for this mailbox, for good.",
			Risk:        store.RiskHigh, Destructive: true, Input: QuarantineInput{}, Output: QueueOutput{}, Past: "quarantine_deleted",
		},
		{
			Name: "learn", Title: "Train the spam filter", ChangeTitle: "Train the spam filter for a mailbox", Summary: "Teach the spam filter from held messages",
			Description: "Teaches the spam filter that held messages are spam, deleting them, or that they aren't, releasing them, so it judges the next ones better.",
			Risk:        store.RiskMedium, Input: LearnInput{}, Output: QueueOutput{}, Past: "learned",
		},
	},
	Indexes: []store.Index{{Name: "address", Path: "address", Unique: true, Fold: true, Conflict: ErrAddressTaken}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "inbox", TitleField: "address", SubtitleField: "name",
		Columns: []store.Column{{Field: "spec.address"}, {Field: "spec.name"}, {Field: "status.usedBytes", Format: "bytes"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"address": {Order: 0, Placeholder: "jo@example.com"}, "name": {Order: 1},
			"password":     {Order: 2, Sensitive: true, Widget: "password"},
			"passwordHash": {Sensitive: true, Widget: "password", Advanced: true},
			"quotaMB":      {Order: 3, Widget: "size"},
		},
	},
}).WithDefaults(defaultMailbox).WithValidator(validateMailbox)

// Alias is mail.alias, an alias or a forwarder.
var Alias = store.Define[AliasSpec, AliasStatus](store.KindInfo{
	Name: kindAlias, Prefix: "malias", Scope: store.ScopeAccount,
	Title: "Alias", Plural: "aliases",
	Description: "An address that forwards its mail: to mailboxes on this server, as an alias, or to addresses elsewhere, as a forwarder, " +
		"whose mail leaves with its sender rewritten (SRS) so it passes the receiving server's SPF checks.",
	Indexes: []store.Index{{Name: "address", Path: "address", Unique: true, Fold: true, Conflict: ErrAddressTaken}},
	UI: store.UIHints{
		Icon: "forward", TitleField: "address", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.address"}, {Field: "spec.destinations", Format: "badge"}, {Field: "status.forwarder", Format: "badge"}},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(defaultAlias).WithValidator(validateAlias)

// Autoresponder is mail.autoresponder.
var Autoresponder = store.Define[AutoresponderSpec, ScriptStatus](store.KindInfo{
	Name: kindAutoresponder, Prefix: "mauto", Scope: store.ScopeAccount,
	Title: "Automatic reply", Plural: "autoresponders",
	Description: "A mailbox's automatic reply, such as an out-of-office message, sent once per sender in the interval chosen, between " +
		"the times set. It is kept as a Sieve vacation rule of the mailbox, through ManageSieve.",
	Indexes: []store.Index{{Name: "mailbox", Path: "mailbox", Unique: true}},
	Risks:   store.Risks{Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "reply", TitleField: "subject",
		Fields: map[string]store.FieldHint{
			"mailbox": {Order: 0, Widget: "resource", Kind: "mail.mailbox", CreateOnly: true}, "subject": {Order: 1},
			"body": {Order: 2, Widget: "textarea"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(defaultAutoresponder).WithValidator(validateAutoresponder)

// Filter is mail.filter.
var Filter = store.Define[FilterSpec, ScriptStatus](store.KindInfo{
	Name: kindFilter, Prefix: "mfilter", Scope: store.ScopeAccount,
	Title: "Mail filter", Plural: "filters",
	Description: "Rules that sort a mailbox's incoming mail: into folders, to other addresses, flagged, marked read or refused, or a Sieve " +
		"script of your own. A mailbox's filters run in order, before its automatic reply, as Sieve kept through ManageSieve.",
	Indexes: []store.Index{{Name: "mailbox", Path: "mailbox"}},
	Risks:   store.Risks{Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "funnel", TitleField: "name",
		Fields: map[string]store.FieldHint{
			"mailbox": {Order: 0, Widget: "resource", Kind: "mail.mailbox", CreateOnly: true}, "name": {Order: 1},
			"script": {Widget: "code", Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateFilter)

// AppPassword is mail.app_password.
var AppPassword = store.Define[AppPasswordSpec, AppPasswordStatus](store.KindInfo{
	Name: kindAppPassword, Prefix: "mapp", Scope: store.ScopeAccount,
	Title: "App password", Plural: "app-passwords",
	Description: "A password for one device or app to sign in to a mailbox with, kept to some services and to a time when needed, " +
		"so the mailbox's own password never has to be typed into it and the device can be cut off on its own.",
	Indexes: []store.Index{{Name: "mailbox", Path: "mailbox"}},
	Risks:   store.Risks{Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "key-round", TitleField: "name",
		Fields: map[string]store.FieldHint{
			"mailbox":  {Order: 0, Widget: "resource", Kind: "mail.mailbox", CreateOnly: true},
			"name":     {Order: 1},
			"password": {Order: 2, Sensitive: true, Widget: "password"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateAppPassword)

// Import is mail.import.
var Import = store.Define[ImportSpec, ImportStatus](store.KindInfo{
	Name: kindImport, Prefix: "mimport", Scope: store.ScopeAccount,
	Title: "Mail import", Plural: "imports",
	Description: "Copies mail into a mailbox from another server over IMAP, or from Maildir folders on this server, keeping folders, " +
		"flags and dates. Running it again copies only what arrived since, as before moving a domain's MX here.",
	Actions: []store.Action{{
		Name: "run", Title: "Copy mail", ChangeTitle: "Run a mail import", Summary: "Copy the mail again, adding what arrived since",
		Description: "Copies what the source has that the mailbox doesn't yet, as a job that reports each folder's progress.",
		Risk:        store.RiskLow, Long: true, Output: ImportRunOutput{}, Past: "ran",
	}},
	Indexes: []store.Index{{Name: "mailbox", Path: "mailbox"}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "download",
		Fields: map[string]store.FieldHint{
			"mailbox":       {Order: 0, Widget: "resource", Kind: "mail.mailbox"},
			"imap.password": {Sensitive: true, Widget: "password"},
		},
	},
	// What it copies goes into the mailbox, whose kind contributes it.
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(defaultImport).WithValidator(validateImport)

// Webmail is mail.webmail, Roundcube for every mailbox.
var Webmail = store.Define[WebmailSpec, WebmailStatus](store.KindInfo{
	Name: kindWebmail, Prefix: "mwebmail", Scope: store.ScopeServer, Singleton: true,
	Title: "Webmail", Plural: "webmail",
	Description: "Roundcube as a site the mail module manages: served through the edge at its host and at webmail.<domain> for every " +
		"domain that wants it, colored like the panel, with the panel's sign-in opening a mailbox without its password. Roundcube is " +
		"installed when webmail is set up and sleeps while nobody uses it.",
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "globe", TitleField: "host",
	},
}).WithDefaults(defaultWebmail).WithValidator(validateWebmail)

// kinds are every kind of the module, in the order they're registered.
var kinds = []store.Kind{Server, Domain, Mailbox, Alias, Autoresponder, Filter, AppPassword, Import, Webmail}
