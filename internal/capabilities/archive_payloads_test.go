package capabilities

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/spec"
)

const testSSHKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw7LvwMxHf0FpGF5oxM8D5Gd+wMx3sVQyBO9g0R4e7 laptop"

// fullItems are items of every type an account's archive holds, with
// every field of their typed fields set.
func fullItems() []ArchiveItem {
	files := []ItemData{{Name: "files", Type: ContentFiles, Format: FormatTar}}
	return []ArchiveItem{
		{Type: ItemPlan, Key: "plan:starter", Title: "Starter", Plan: &PlanItem{
			Name: "Starter", Limits: map[string]int64{"web.sites": 5, "mail.storage": 10 << 30}, Features: []string{"hosting.shell", "hosting.isolation-container"},
		}},
		{Type: ItemDNSZone, Key: "dns_zone:example.com", Title: "example.com", DNSZone: &DNSZoneItem{Name: "example.com", TTL: 3600, Records: []DNSRecord{
			{Name: "example.com", Type: DNSMX, Value: "10 mail.example.com"},
			{Name: "_dmarc.example.com", Type: DNSTXT, TTL: 300, Value: "v=DMARC1; p=none"},
		}}, Data: []ItemData{{Name: "zone", Type: ContentDNSZone, Format: FormatZone}}},
		{Type: ItemCertificate, Key: "certificate:example.com", Title: "example.com", Certificate: &CertificateItem{
			Hosts: []string{"example.com", "*.example.com", "203.0.113.10"}, NotAfter: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		}, Data: []ItemData{{Name: "pem", Type: ContentCertificate, Format: FormatPEM}}},
		{Type: ItemDatabase, Key: "database:acme_wp", Title: "acme_wp", Database: &DatabaseItem{Engine: "mariadb", Version: "11.4.3-1", Name: "acme_wp", Charset: "utf8mb4"},
			Data: []ItemData{{Name: "dump", Type: ContentDatabase, Format: FormatSQL, Engine: "mariadb 11.4"}}},
		{Type: ItemDatabaseUser, Key: "database_user:acme_wp", Title: "acme_wp", DatabaseUser: &DatabaseUserItem{
			Engine: "mariadb", Username: "acme_wp", Hosts: []string{"localhost", "192.168.%", "10.0.0.0/255.255.255.0"},
			Grants: []DatabaseGrant{{Database: "database:acme_wp", Privileges: []string{"ALL PRIVILEGES"}}},
		}},
		{Type: ItemMailDomain, Key: "mail_domain:example.com", Title: "example.com", MailDomain: &MailDomainItem{Domain: "example.com", CatchAll: "jo@example.com"}},
		{Type: ItemMailbox, Key: "mailbox:jo@example.com", Title: "jo@example.com", Mailbox: &MailboxItem{Address: "jo@example.com", Name: "Jo Doe", QuotaBytes: 5 << 30},
			Data: []ItemData{{Name: "mail", Type: ContentMailbox, Format: FormatMaildir}}},
		{Type: ItemMailAlias, Key: "mail_alias:sales+eu@example.com", Title: "sales+eu@example.com", MailAlias: &MailAliasItem{
			Address: "sales+eu@example.com", Destinations: []string{"jo@example.com", "Al.Smith@Example.org"},
		}},
		{Type: ItemAutoresponder, Key: "autoresponder:jo@example.com", Title: "Away", Autoresponder: &AutoresponderItem{
			Address: "jo@example.com", Subject: "Away until Monday", Body: "Hello,\r\n\tI'm away until Monday.\n",
			Start: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC),
		}},
		{Type: ItemSite, Key: "site:example.com", Title: "example.com", Site: &SiteItem{
			Domain: "example.com", Aliases: []string{"www.example.com", "*.shop.example.com"}, Root: "public_html/current", Runtime: "php", RuntimeVersion: "8.2",
			Htaccess: true, Databases: []string{"database:acme_wp"}, Certificate: "certificate:example.com",
		}, Data: files},
		// A site can be there before its domain is.
		{Type: ItemSite, Key: "site:new", Title: "new", Site: &SiteItem{Runtime: "static"}, Data: files},
		{Type: ItemCronJob, Key: "cron:example.com:backup", Title: "backup", CronJob: &CronJobItem{Schedule: "*/15 * * * *", Command: "php ~/public_html/cron.php >/dev/null 2>&1", Site: "site:example.com"}},
		{Type: ItemCronJob, Key: "cron:example.com:daily", Title: "daily", CronJob: &CronJobItem{Schedule: "Mon..Fri *-*-* 10:00:00", Command: "true"}},
		{Type: ItemSFTPUser, Key: "sftp_user:designer@example.com", Title: "designer@example.com", SFTPUser: &SFTPUserItem{
			Username: "designer@example.com", Home: "public_html/assets", SSHKeys: []string{testSSHKey},
		}},
		{Type: ItemShareUser, Key: "share_user:jo", Title: "jo", ShareUser: &ShareUserItem{Username: "jo"}},
		{Type: ItemShareGroup, Key: "share_group:family", Title: "family", ShareGroup: &ShareGroupItem{Name: "family", Members: []string{"share_user:jo"}}},
		{Type: ItemShare, Key: "share:media", Title: "My Media", Share: &ShareItem{
			Name: "My Media", Protocols: []string{"smb", "nfs"}, ReadOnly: true, Guest: true, Users: map[string]string{"share_user:jo": "write"},
			Groups: map[string]string{"share_group:family": "read"}, TimeMachine: true,
		}, Data: files},
		{Type: ItemApp, Key: "app:jellyfin", Title: "jellyfin", App: &AppItem{
			Name: "jellyfin", Image: "docker.io/jellyfin/jellyfin:10.10", Network: "bridge", WebPort: 8096,
			Ports:    []AppPort{{Host: 8096, Container: 8096}, {Host: 7359, Container: 7359, Protocol: "udp"}},
			Volumes:  []AppVolume{{Data: "config", Path: "/config"}, {Share: "share:media", Folder: "Films/New", Path: "/media", ReadOnly: true}},
			Env:      map[string]string{"TZ": "Europe/Lisbon", "JELLYFIN_PublishedServerUrl": "https://media.example.com", "discovery.type": "single-node", "MOTD": "Hello,\n\tyou"},
			Template: "<?xml version=\"1.0\"?>\n<Container version=\"2\">\n  <Name>jellyfin</Name>\n  <Repository>jellyfin/jellyfin:10.10</Repository>\n</Container>\n",
		}, Data: []ItemData{{Name: "config", Type: ContentAppData, Format: FormatTar}}},
		// A stack can build the image it runs.
		{Type: ItemApp, Key: "app:built", Title: "built", App: &AppItem{Name: "built"}},
		{Type: ItemVM, Key: "vm:windows11", Title: "Windows 11", VM: &VMItem{
			Name: "Windows 11", CPUs: 4, MemoryMB: 8192, Firmware: "uefi", SecureBoot: true, TPM: true,
			Disks: []VMDisk{{Data: "disk0", SizeBytes: 64 << 30, Bus: "virtio"}}, Networks: []string{"lan"},
			Definition: "<domain type='kvm'>\n  <name>Windows 11</name>\n</domain>\n",
		}, Data: []ItemData{{Name: "disk0", Type: ContentVMDisk, Format: FormatRaw}}},
		{Type: ItemVM, Key: "vm:builder", Title: "builder", VM: &VMItem{
			Name: "builder", CPUs: 2, MemoryMB: 2048, Networks: []string{"nat"}, Container: true,
		}, Data: []ItemData{{Name: VMContainerBackup, Type: ContentAppData, Format: FormatTar}}},
		{Type: ItemCheck, Key: "check:checkout", Title: "Checkout", Check: &CheckItem{
			Name: "Checkout", Type: "http", Target: "https://example.com/checkout?step=1", Expect: "200", Contains: "Pay now",
			IntervalSeconds: 60, TimeoutSeconds: 10, Failures: 3, CertificateDays: 14, Paused: true, Resource: "site:example.com",
			Note: "Call the shop's developer.\nThey know.",
		}},
		{Type: ItemAlertRule, Key: "alert_rule:slow", Title: "Checkout is slow", AlertRule: &AlertRuleItem{
			Name: "Checkout is slow", Condition: "metric", Metric: "check.latency", Aggregate: "max", Operator: "above", Threshold: 1500,
			WindowMinutes: 10, Check: "check:checkout", ForMinutes: 5, Severity: "error", Disabled: true, Note: "Look at the shop's logs.",
		}},
		{Type: ItemAlertRule, Key: "alert_rule:backups", Title: "Backups fail", AlertRule: &AlertRuleItem{
			Name: "Backups fail", Condition: "event", Events: []string{"backups.run.failed", "*.failed"}, MinSeverity: "warning", Count: 2,
			WindowMinutes: 60,
		}},
		{Type: ItemAlertRule, Key: "alert_rule:disk", Title: "Disk", AlertRule: &AlertRuleItem{
			Name: "Disk", Condition: "warning", Warning: "disk_full",
		}},
		{Type: ItemAlertRule, Key: "alert_rule:memory", Title: "The shop's memory", AlertRule: &AlertRuleItem{
			Name: "The shop's memory", Condition: "metric", Metric: "resource.memory", Threshold: 1 << 30, Resource: "site:example.com",
		}},
		{Type: ItemAlertRule, Key: "alert_rule:shop", Title: "The shop is down", AlertRule: &AlertRuleItem{
			Name: "The shop is down", Condition: "service", Resource: "site:example.com", Severity: "critical",
		}},
		{Type: ItemSiteAnalytics, Key: "site_analytics:example.com", Title: "example.com", SiteAnalytics: &SiteAnalyticsItem{
			Site: "site:example.com", Ignore: []string{"198.51.100.0/24", "203.0.113.7", "2001:db8::/32"},
		}, Data: []ItemData{
			{Name: SiteAnalyticsFigures, Type: ContentAppData, Format: FormatTar},
			{Name: SiteAnalyticsAccessLogs, Type: ContentAppData, Format: FormatTar, SizeBytes: 1 << 20},
		}},
	}
}

// itemManifest is the smallest manifest holding items, for the schema.
func itemManifest(items ...ArchiveItem) []byte {
	m := &ArchiveManifest{Format: ArchiveFormat, CreatedAt: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC),
		Source: ArchiveSource{Product: ProductRacksail}, Account: ArchivedAccount{Slug: "acme"}, Items: items}
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return raw
}

// Every field of every item is described in the schema, and what Racksail
// writes passes both the schema and its own checks.
func TestArchiveItemPayloadsMatchTheSchema(t *testing.T) {
	items := fullItems()
	types := map[ItemType]bool{}
	for _, it := range items {
		types[it.Type] = true
		if err := it.Validate(); err != nil {
			t.Errorf("%s: %v", it.Key, err)
		}
		if err := spec.ValidateJSON(spec.Archive, itemManifest(it)); err != nil {
			t.Errorf("%s doesn't match the schema: %v", it.Key, err)
		}
	}
	for _, typ := range ItemOrder {
		if !types[typ] && typ != ItemPool {
			t.Errorf("no %s item is checked against the schema", typ)
		}
	}
	m := &ArchiveManifest{}
	if err := json.Unmarshal(itemManifest(items...), m); err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Errorf("a manifest of every item: %v", err)
	}

	// The schema describes every field the Go types write, and nothing
	// else, so a field added to one is added to the other.
	raw, _ := spec.SchemaJSON(spec.Archive)
	var schema struct {
		Defs map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	common := []string{"type", "key", "title", "resource", "data"}
	// Fields some items of a payload set and others can't, such as a
	// virtual machine's firmware and a system container's flag, are set by
	// one of the full items at least.
	set := map[string]map[string]bool{}
	for _, it := range items {
		raw, _ := json.Marshal(it)
		var top map[string]json.RawMessage
		if err := json.Unmarshal(raw, &top); err != nil {
			t.Fatal(err)
		}
		for name, payload := range top {
			if slices.Contains(common, name) {
				continue
			}
			def, ok := schema.Defs[name]
			if !ok {
				t.Errorf("the schema has no definition of the %s payload", name)
				continue
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(payload, &fields); err != nil {
				t.Fatal(err)
			}
			if set[name] == nil {
				set[name] = map[string]bool{}
			}
			for field := range fields {
				set[name][field] = true
				if _, ok := def.Properties[field]; !ok {
					t.Errorf("the schema doesn't describe %s.%s", name, field)
				}
			}
		}
	}
	for name, fields := range set {
		for field := range schema.Defs[name].Properties {
			if !fields[field] {
				t.Errorf("%s.%s is described in the schema, but no full item sets it", name, field)
			}
		}
	}
}

// What items hold reaches the modules that import them, and through them
// programs and configuration files, so every field is held to its shape.
// Each refusal is the schema's as well as Racksail's, unless Go alone can
// tell, as for an app mounting data its item doesn't have.
func TestArchiveItemPayloadsRefuse(t *testing.T) {
	type refusal struct {
		item   int
		change func(it *ArchiveItem)
		goOnly bool
	}
	byType := map[ItemType]int{}
	for i, it := range fullItems() {
		if _, ok := byType[it.Type]; !ok {
			byType[it.Type] = i
		}
	}
	at := func(t ItemType, change func(it *ArchiveItem)) refusal {
		return refusal{item: byType[t], change: change}
	}
	goOnly := func(r refusal) refusal { r.goOnly = true; return r }
	container := func(change func(it *ArchiveItem)) refusal {
		i := slices.IndexFunc(fullItems(), func(it ArchiveItem) bool { return it.VM != nil && it.VM.Container })
		return refusal{item: i, change: change}
	}
	for name, r := range map[string]refusal{
		"a key with a space":                    at(ItemSite, func(it *ArchiveItem) { it.Key = "site:a b" }),
		"a key starting with a dot":             at(ItemSite, func(it *ArchiveItem) { it.Key = "../x" }),
		"a key with a line break":               at(ItemSite, func(it *ArchiveItem) { it.Key = "site:a\nb" }),
		"a title of two lines":                  at(ItemSite, func(it *ArchiveItem) { it.Title = "a\nb" }),
		"a title of spaces":                     at(ItemSite, func(it *ArchiveItem) { it.Title = "   " }),
		"a resource that isn't an ID":           at(ItemSite, func(it *ArchiveItem) { it.Resource = "site_1" }),
		"a plan without a name":                 at(ItemPlan, func(it *ArchiveItem) { it.Plan.Name = "" }),
		"a limit of no meter":                   at(ItemPlan, func(it *ArchiveItem) { it.Plan.Limits = map[string]int64{"sites": 1} }),
		"a negative limit":                      at(ItemPlan, func(it *ArchiveItem) { it.Plan.Limits = map[string]int64{"web.sites": -1} }),
		"a feature with a space":                at(ItemPlan, func(it *ArchiveItem) { it.Plan.Features = []string{"shell access"} }),
		"a zone of a wildcard":                  at(ItemDNSZone, func(it *ArchiveItem) { it.DNSZone.Name = "*.example.com" }),
		"a zone's record kept for something":    at(ItemDNSZone, func(it *ArchiveItem) { it.DNSZone.Records[0].Owner = "site_01h455vb4pex5vsknk084sn02q" }),
		"a zone's record of two lines":          at(ItemDNSZone, func(it *ArchiveItem) { it.DNSZone.Records[0].Value = "10 mail\n.example.com" }),
		"a record of another zone":              goOnly(at(ItemDNSZone, func(it *ArchiveItem) { it.DNSZone.Records[0].Name = "example.net" })),
		"a certificate for nothing":             at(ItemCertificate, func(it *ArchiveItem) { it.Certificate.Hosts = nil }),
		"a certificate for a name with a slash": at(ItemCertificate, func(it *ArchiveItem) { it.Certificate.Hosts = []string{"a/b.example.com"} }),
		"a database name that is an option":     at(ItemDatabase, func(it *ArchiveItem) { it.Database.Name = "--execute=DROP" }),
		"a database name with a quote":          at(ItemDatabase, func(it *ArchiveItem) { it.Database.Name = "a`b" }),
		"a database engine with a space":        at(ItemDatabase, func(it *ArchiveItem) { it.Database.Engine = "maria db" }),
		"a database version with a line break":  at(ItemDatabase, func(it *ArchiveItem) { it.Database.Version = "11\n4" }),
		"a database user that is an option":     at(ItemDatabaseUser, func(it *ArchiveItem) { it.DatabaseUser.Username = "-uroot" }),
		"a database user's host with a quote":   at(ItemDatabaseUser, func(it *ArchiveItem) { it.DatabaseUser.Hosts = []string{"'%'"} }),
		"a grant with SQL in a privilege":       at(ItemDatabaseUser, func(it *ArchiveItem) { it.DatabaseUser.Grants[0].Privileges = []string{"SELECT; DROP DATABASE x"} }),
		"a grant without privileges":            at(ItemDatabaseUser, func(it *ArchiveItem) { it.DatabaseUser.Grants[0].Privileges = nil }),
		"a mail domain in capitals":             at(ItemMailDomain, func(it *ArchiveItem) { it.MailDomain.Domain = "Example.com" }),
		"a catch-all that isn't an address":     at(ItemMailDomain, func(it *ArchiveItem) { it.MailDomain.CatchAll = "jo" }),
		"a mailbox of two addresses":            at(ItemMailbox, func(it *ArchiveItem) { it.Mailbox.Address = "jo@example.com, al@example.com" }),
		"a mailbox's address with a line break": at(ItemMailbox, func(it *ArchiveItem) { it.Mailbox.Address = "jo@example.com\r\nBcc: x@example.net" }),
		"a mailbox's owner of two lines":        at(ItemMailbox, func(it *ArchiveItem) { it.Mailbox.Name = "Jo\nDoe" }),
		"a negative quota":                      at(ItemMailbox, func(it *ArchiveItem) { it.Mailbox.QuotaBytes = -1 }),
		"an address with two dots in a row":     goOnly(at(ItemMailbox, func(it *ArchiveItem) { it.Mailbox.Address = "jo..doe@example.com" })),
		"an alias to a program":                 at(ItemMailAlias, func(it *ArchiveItem) { it.MailAlias.Destinations = []string{"|/usr/bin/procmail"} }),
		"an alias to a file":                    at(ItemMailAlias, func(it *ArchiveItem) { it.MailAlias.Destinations = []string{"/var/mail/jo"} }),
		"an alias to nowhere":                   at(ItemMailAlias, func(it *ArchiveItem) { it.MailAlias.Destinations = nil }),
		"a reply's subject of two lines":        at(ItemAutoresponder, func(it *ArchiveItem) { it.Autoresponder.Subject = "Away\r\nBcc: x@example.net" }),
		"a reply's text with an escape":         at(ItemAutoresponder, func(it *ArchiveItem) { it.Autoresponder.Body = "\x1b[2J" }),
		"a reply that stops before it starts": goOnly(at(ItemAutoresponder, func(it *ArchiveItem) {
			it.Autoresponder.Start, it.Autoresponder.End = it.Autoresponder.End, it.Autoresponder.Start
		})),
		"a site with aliases of no domain":       at(ItemSite, func(it *ArchiveItem) { it.Site.Domain = "" }),
		"a site whose root climbs out":           at(ItemSite, func(it *ArchiveItem) { it.Site.Root = "../../etc" }),
		"a site whose root is absolute":          at(ItemSite, func(it *ArchiveItem) { it.Site.Root = "/etc" }),
		"a site whose root isn't clean":          at(ItemSite, func(it *ArchiveItem) { it.Site.Root = "public_html/./x" }),
		"a site on a runtime nobody has":         at(ItemSite, func(it *ArchiveItem) { it.Site.Runtime = "cgi-bin" }),
		"a site's version with a space":          at(ItemSite, func(it *ArchiveItem) { it.Site.RuntimeVersion = "8.2 && id" }),
		"a site on a domain with a port":         at(ItemSite, func(it *ArchiveItem) { it.Site.Domain = "example.com:8080" }),
		"a site's alias twice":                   at(ItemSite, func(it *ArchiveItem) { it.Site.Aliases = []string{"www.example.com", "www.example.com"} }),
		"a job of two lines":                     at(ItemCronJob, func(it *ArchiveItem) { it.CronJob.Command = "true\n* * * * * root id" }),
		"a schedule with a line break":           at(ItemCronJob, func(it *ArchiveItem) { it.CronJob.Schedule = "* * * * *\n" }),
		"a schedule with a shell":                at(ItemCronJob, func(it *ArchiveItem) { it.CronJob.Schedule = "$(id)" }),
		"a job without a command":                at(ItemCronJob, func(it *ArchiveItem) { it.CronJob.Command = " " }),
		"an SFTP user that is an option":         at(ItemSFTPUser, func(it *ArchiveItem) { it.SFTPUser.Username = "-oProxyCommand" }),
		"an SFTP user's home that climbs out":    at(ItemSFTPUser, func(it *ArchiveItem) { it.SFTPUser.Home = "../other" }),
		"an SSH key with options":                goOnly(at(ItemSFTPUser, func(it *ArchiveItem) { it.SFTPUser.SSHKeys = []string{`command="id" ` + testSSHKey} })),
		"two SSH keys in one":                    at(ItemSFTPUser, func(it *ArchiveItem) { it.SFTPUser.SSHKeys = []string{testSSHKey + "\n" + testSSHKey} }),
		"an SSH key that isn't one":              goOnly(at(ItemSFTPUser, func(it *ArchiveItem) { it.SFTPUser.SSHKeys = []string{"ssh-ed25519 AAAA"} })),
		"a share user with a slash":              at(ItemShareUser, func(it *ArchiveItem) { it.ShareUser.Username = "domain/jo" }),
		"a share named as a section":             at(ItemShare, func(it *ArchiveItem) { it.Share.Name = "media]\n[global" }),
		"a share over FTP":                       at(ItemShare, func(it *ArchiveItem) { it.Share.Protocols = []string{"ftp"} }),
		"a share over SMB twice":                 at(ItemShare, func(it *ArchiveItem) { it.Share.Protocols = []string{"smb", "smb"} }),
		"a share user who may execute":           at(ItemShare, func(it *ArchiveItem) { it.Share.Users = map[string]string{"share_user:jo": "execute"} }),
		"a share group who may execute":          at(ItemShare, func(it *ArchiveItem) { it.Share.Groups = map[string]string{"share_group:family": "execute"} }),
		"a share group with a slash":             at(ItemShareGroup, func(it *ArchiveItem) { it.ShareGroup.Name = "family/kids" }),
		"an app named as an option":              at(ItemApp, func(it *ArchiveItem) { it.App.Name = "--privileged" }),
		"an app of no image":                     at(ItemApp, func(it *ArchiveItem) { it.App.Image = "Jellyfin Server" }),
		"an app's image with a shell":            at(ItemApp, func(it *ArchiveItem) { it.App.Image = "alpine;id" }),
		"an app's port past the last":            at(ItemApp, func(it *ArchiveItem) { it.App.Ports[0].Container = 0 }),
		"an app's port over SCTP":                at(ItemApp, func(it *ArchiveItem) { it.App.Ports[0].Protocol = "sctp" }),
		"an app mounting over the root":          at(ItemApp, func(it *ArchiveItem) { it.App.Volumes[0].Path = "/" }),
		"an app mounting at a relative path":     at(ItemApp, func(it *ArchiveItem) { it.App.Volumes[0].Path = "config" }),
		"an app mounting data and a share":       at(ItemApp, func(it *ArchiveItem) { it.App.Volumes[0].Share = "share:media" }),
		"an app mounting data it doesn't have":   goOnly(at(ItemApp, func(it *ArchiveItem) { it.App.Volumes[0].Data = "cache" })),
		"an app's variable named with a space":   at(ItemApp, func(it *ArchiveItem) { it.App.Env = map[string]string{"A B": "x"} }),
		"an app's variable with an escape":       at(ItemApp, func(it *ArchiveItem) { it.App.Env = map[string]string{"A": "x\x1b[2J"} }),
		"an app mounting beside a share":         at(ItemApp, func(it *ArchiveItem) { it.App.Volumes[1].Folder = "../private" }),
		"an app on a network named with a slash": at(ItemApp, func(it *ArchiveItem) { it.App.Network = "a/b" }),
		"an app publishing a port twice":         goOnly(at(ItemApp, func(it *ArchiveItem) { it.App.Ports[1] = it.App.Ports[0] })),
		"an app's template with an escape":       at(ItemApp, func(it *ArchiveItem) { it.App.Template = "<Container>\x1b[2J</Container>" }),
		"a VM without CPUs":                      at(ItemVM, func(it *ArchiveItem) { it.VM.CPUs = 0 }),
		"a VM without memory":                    at(ItemVM, func(it *ArchiveItem) { it.VM.MemoryMB = 0 }),
		"a VM booting from a floppy":             at(ItemVM, func(it *ArchiveItem) { it.VM.Firmware = "floppy" }),
		"a VM's disk of no size":                 at(ItemVM, func(it *ArchiveItem) { it.VM.Disks[0].SizeBytes = 0 }),
		"a VM's disk over IDE":                   at(ItemVM, func(it *ArchiveItem) { it.VM.Disks[0].Bus = "ide" }),
		"a VM's disk the item doesn't have":      goOnly(at(ItemVM, func(it *ArchiveItem) { it.VM.Disks[0].Data = "disk1" })),
		"a VM's network card on the moon":        at(ItemVM, func(it *ArchiveItem) { it.VM.Networks = []string{"moon"} }),
		"a VM's definition with a NUL":           at(ItemVM, func(it *ArchiveItem) { it.VM.Definition = "<domain>\x00" }),
		"a system container with firmware":       container(func(it *ArchiveItem) { it.VM.Firmware = "uefi" }),
		"a system container with a disk image": container(func(it *ArchiveItem) {
			it.VM.Disks = []VMDisk{{Data: "disk0", SizeBytes: 1 << 30}}
			it.Data = append(it.Data, ItemData{Name: "disk0", Type: ContentVMDisk, Format: FormatRaw})
		}),
		"a system container without its backup": goOnly(container(func(it *ArchiveItem) { it.Data = nil })),
		"data from an engine of two lines":      at(ItemDatabase, func(it *ArchiveItem) { it.Data[0].Engine = "mariadb\n11.4" }),
		"a check of a unit":                     at(ItemCheck, func(it *ArchiveItem) { it.Check.Type = "unit" }),
		"a check of two words":                  at(ItemCheck, func(it *ArchiveItem) { it.Check.Target = "https://example.com/ x" }),
		"a check with a name of two lines":      at(ItemCheck, func(it *ArchiveItem) { it.Check.Name = "a\nb" }),
		"a check running every second year":     at(ItemCheck, func(it *ArchiveItem) { it.Check.IntervalSeconds = 2 * 86400 }),
		"a check's note with an escape":         at(ItemCheck, func(it *ArchiveItem) { it.Check.Note = "\x1b[2J" }),
		"a check of a page over FTP":            goOnly(at(ItemCheck, func(it *ArchiveItem) { it.Check.Target = "ftp://example.com/" })),
		"a check with a password":               goOnly(at(ItemCheck, func(it *ArchiveItem) { it.Check.Target = "https://jo:secret@example.com/" })),
		"a port check without a port":           goOnly(at(ItemCheck, func(it *ArchiveItem) { it.Check.Type, it.Check.Contains = "tcp", "" })),
		"a check reading text on a port":        goOnly(at(ItemCheck, func(it *ArchiveItem) { it.Check.Type, it.Check.Target = "tcp", "example.com:443" })),
		"an alert on the server's updates":      at(ItemAlertRule, func(it *ArchiveItem) { it.AlertRule.Condition = "security" }),
		"an alert on a metric with a space":     at(ItemAlertRule, func(it *ArchiveItem) { it.AlertRule.Metric = "check latency" }),
		"an alert summing up as the median":     at(ItemAlertRule, func(it *ArchiveItem) { it.AlertRule.Aggregate = "median" }),
		"an alert watching a check of no key":   at(ItemAlertRule, func(it *ArchiveItem) { it.AlertRule.Check = "check: x" }),
		"an alert looking back a week":          at(ItemAlertRule, func(it *ArchiveItem) { it.AlertRule.WindowMinutes = 7 * 1440 }),
		"an alert of information":               at(ItemAlertRule, func(it *ArchiveItem) { it.AlertRule.Severity = "info" }),
		"an alert on a metric about nothing":    goOnly(at(ItemAlertRule, func(it *ArchiveItem) { it.AlertRule.Check = "" })),
		"an alert on a metric about two things": goOnly(at(ItemAlertRule, func(it *ArchiveItem) { it.AlertRule.Resource = "site:example.com" })),
		"an alert on events of a check":         goOnly(at(ItemAlertRule, func(it *ArchiveItem) { it.AlertRule.Condition, it.AlertRule.Events = "event", []string{"*.failed"} })),
		"an alert watching a resource of no key": at(ItemAlertRule, func(it *ArchiveItem) {
			it.AlertRule.Check, it.AlertRule.Resource = "", "site: x"
		}),
		"a check watching a resource of no key": at(ItemCheck, func(it *ArchiveItem) { it.Check.Resource = "-site" }),
		"an alert counting events with a space": at(ItemAlertRule, func(it *ArchiveItem) {
			it.AlertRule.Condition, it.AlertRule.Events = "event", []string{"backups run failed"}
		}),
		"analytics of a site of no key":       at(ItemSiteAnalytics, func(it *ArchiveItem) { it.SiteAnalytics.Site = "site: x" }),
		"analytics ignoring a name":           at(ItemSiteAnalytics, func(it *ArchiveItem) { it.SiteAnalytics.Ignore = []string{"office.example.com"} }),
		"analytics ignoring two lines":        at(ItemSiteAnalytics, func(it *ArchiveItem) { it.SiteAnalytics.Ignore = []string{"203.0.113.7\n10.0.0.1"} }),
		"analytics ignoring a network of 999": goOnly(at(ItemSiteAnalytics, func(it *ArchiveItem) { it.SiteAnalytics.Ignore = []string{"203.0.113.0/999"} })),
		"analytics ignoring 51 networks": at(ItemSiteAnalytics, func(it *ArchiveItem) {
			it.SiteAnalytics.Ignore = slices.Repeat([]string{"203.0.113.7"}, 51)
		}),
		"analytics with a site's files": goOnly(at(ItemSiteAnalytics, func(it *ArchiveItem) {
			it.Data = append(it.Data, ItemData{Name: "files", Type: ContentFiles, Format: FormatTar})
		})),
		"analytics with figures of SQL": goOnly(at(ItemSiteAnalytics, func(it *ArchiveItem) { it.Data[0].Format = FormatSQL })),
	} {
		it := fullItems()[r.item]
		r.change(&it)
		if err := it.Validate(); err == nil {
			t.Errorf("%s passed", name)
		}
		if !r.goOnly {
			if err := spec.ValidateJSON(spec.Archive, itemManifest(it)); err == nil {
				t.Errorf("%s passed the schema", name)
			}
		}
	}
}

func TestValidEmail(t *testing.T) {
	for _, ok := range []string{"jo@example.com", "Jo.Doe+tag@Example.COM", "o'brien@example.ie", "a/b=c@example.com", "jö@example.com"} {
		if !ValidEmail(ok) {
			t.Errorf("%q was refused", ok)
		}
	}
	for _, bad := range []string{"", "jo", "@example.com", "jo@", "jo@localhost", "jo@example..com", ".jo@example.com", "jo.@example.com",
		"jo..doe@example.com", "jo doe@example.com", "jo@example.com\n", `"jo"@example.com`, "jo@[203.0.113.10]", strings.Repeat("a", 65) + "@example.com",
		"|cmd@example.com>", fmt.Sprintf("jo@%s.com", strings.Repeat("a", 250))} {
		if ValidEmail(bad) {
			t.Errorf("%q passed", bad)
		}
	}
}

func TestValidItemKey(t *testing.T) {
	for _, ok := range []string{"site:example.com", "mailbox:a/b@example.com", "cron:blog:backup", "x"} {
		if !ValidItemKey(ok) {
			t.Errorf("%q was refused", ok)
		}
	}
	for _, bad := range []string{"", ".", "..", "-x", "a b", "a\tb", "a b", "a\x00", strings.Repeat("a", 256)} {
		if ValidItemKey(bad) {
			t.Errorf("%q passed", bad)
		}
	}
}
