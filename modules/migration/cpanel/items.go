package cpanel

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// domains are every domain of the account: its main domain, addon,
// parked and subdomains, and those cp/<user> names.
func (a *account) domains() []string {
	set := map[string]bool{}
	add := func(d string) {
		if d = strings.ToLower(d); capabilities.ValidDNSName(d) {
			set[d] = true
		}
	}
	add(a.main.MainDomain)
	add(a.file.Domain)
	for _, d := range a.file.Domains {
		add(d)
	}
	for addon, sub := range a.main.Addons {
		add(addon)
		add(sub)
	}
	for _, d := range slices.Concat(a.main.Parked, a.main.Subdomains) {
		add(d)
	}
	for d := range a.mailboxes {
		add(d)
	}
	out := make([]string, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

// planKey is the key of a package's plan.
func planKey(name string) string {
	return source.Key(capabilities.ItemPlan, strings.Join(strings.Fields(strings.ToLower(name)), "-"))
}

// planLimits are a plan's limits by the meters they cap, from cPanel's
// limits of an account or a package.
func planLimits(limits map[string]int64, diskBytes int64) map[string]int64 {
	out := map[string]int64{}
	set := func(meter string, v int64) {
		if v > 0 {
			out[meter] = v
		}
	}
	if limits["MAXADDON"] > 0 || limits["MAXSUB"] > 0 {
		set("web.sites", 1+limits["MAXADDON"]+limits["MAXSUB"])
	}
	set("web.disk", diskBytes)
	set("mail.mailboxes", limits["MAXPOP"])
	set("databases.databases", limits["MAXSQL"])
	return out
}

type keeper func(list *[]capabilities.ArchiveItem, it capabilities.ArchiveItem) bool

// build turns the accounts read into the inventory's accounts and items,
// with plans from the packages a live server lists or, from archives,
// from each account's limits.
func build(inv *hooks.ImportInventory, accounts []*account, plans []planInfo, w *warnings) {
	keys := map[string]bool{}
	keep := func(list *[]capabilities.ArchiveItem, it capabilities.ArchiveItem) bool {
		if keys[it.Key] {
			w.add("", "%s is in more than one account, so it comes over with the first", it.Title)
			return false
		}
		if err := it.Validate(); err != nil {
			w.add("", "%s doesn't come over: %v", it.Title, err)
			return false
		}
		keys[it.Key] = true
		*list = append(*list, it)
		return true
	}
	planKeys := map[string]string{}
	for _, p := range plans {
		it := capabilities.ArchiveItem{Type: capabilities.ItemPlan, Key: planKey(p.name), Title: p.name, Plan: &capabilities.PlanItem{Name: p.name, Limits: p.limits}}
		if keep(&inv.Items, it) {
			planKeys[p.name] = it.Key
		}
	}
	for _, a := range accounts {
		if a.file.Plan != "" && planKeys[a.file.Plan] == "" && len(plans) == 0 {
			it := capabilities.ArchiveItem{Type: capabilities.ItemPlan, Key: planKey(a.file.Plan), Title: a.file.Plan,
				Plan: &capabilities.PlanItem{Name: a.file.Plan, Limits: planLimits(a.file.Limits, a.quota)}}
			if keep(&inv.Items, it) {
				planKeys[a.file.Plan] = it.Key
			}
		}
		acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: a.user, Name: a.user, Plan: planKeys[a.file.Plan]}}
		if capabilities.ValidEmail(a.file.Email) {
			acct.Account.Email = strings.ToLower(a.file.Email)
		}
		if err := acct.Account.ValidateSource(); err != nil {
			w.add("", "The account %q doesn't come over: %v", a.user, err)
			continue
		}
		if a.file.Suspended {
			w.add("", "%s is suspended on the old server and comes over active; suspend it here if it should stay so", a.user)
		}
		items := &acct.Items
		dbs := a.databaseItems(items, keep, w)
		a.databaseUserItems(dbs, items, keep, w)
		certs := a.certificateItems(items, keep, w)
		for _, s := range a.sites {
			a.siteItem(s, certs, items, keep, w)
		}
		a.mailItems(items, keep, w)
		a.zoneItems(items, keep, w)
		a.cronItems(items, keep, w)
		a.ftpItems(items, keep, w)
		switch {
		case a.pack.truncated:
			w.add("", "%s's archive holds more than 100000 files, so its listing stops short: sizes may be short, and what only the listing finds may be missing from the plan: certificates, databases no grant names, .htaccess files below the sites' document roots and mailboxes of domains the account no longer has. Its settings and its domains' mailboxes are read by their names, and what is found comes over whole", a.user)
		case a.pack.homeTruncated:
			w.add("", "%s's homedir.tar holds more than 100000 files, so its listing stops short: the sizes of the sites and the mail may be short, and .htaccess files below the sites' document roots and mailboxes of domains the account no longer has may be missing from the plan. Its domains' mailboxes are read by their names, and what is found comes over whole", a.user)
		}
		capabilities.SortItems(acct.Items)
		inv.Accounts = append(inv.Accounts, acct)
	}
}

func (a *account) databaseItems(items *[]capabilities.ArchiveItem, keep keeper, w *warnings) []string {
	var out []string
	for _, db := range a.databases {
		engine := db.engine + map[bool]string{true: " " + db.version, false: ""}[db.version != ""]
		it := capabilities.ArchiveItem{
			Type: capabilities.ItemDatabase, Key: source.Key(capabilities.ItemDatabase, db.name), Title: db.name,
			Database: &capabilities.DatabaseItem{Engine: db.engine, Version: db.version, Name: db.name, Charset: db.charset},
			Data: []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL,
				Engine: engine, SizeBytes: db.size}},
		}
		if keep(items, it) {
			out = append(out, db.name)
		}
	}
	for _, pg := range a.postgres {
		w.add("", "%s's PostgreSQL database %s doesn't come over; dump it with pg_dump on the old server and import it by hand", a.user, pg)
	}
	return out
}

func (a *account) databaseUserItems(dbs []string, items *[]capabilities.ArchiveItem, keep keeper, w *warnings) {
	byUser := map[string]*capabilities.DatabaseUserItem{}
	var order []string
	engine := "mysql"
	if len(a.databases) > 0 {
		engine = a.databases[0].engine
	}
	// Live, WHM says whose users are, and an archive's mysql.sql holds
	// the account's alone, however they are named: cPanel names them
	// after the account only while database prefixing is on, and after
	// its first eight characters on servers that have had it long.
	for _, u := range a.dbUsers {
		it := byUser[u.User]
		if it == nil {
			it = &capabilities.DatabaseUserItem{Engine: engine, Username: u.User}
			byUser[u.User] = it
			order = append(order, u.User)
		}
		if u.Host != "" && !slices.Contains(it.Hosts, u.Host) {
			it.Hosts = append(it.Hosts, u.Host)
		}
	}
	for _, g := range a.grants {
		it := byUser[g.User]
		if it == nil || !slices.Contains(dbs, g.Database) {
			continue
		}
		key := source.Key(capabilities.ItemDatabase, g.Database)
		if slices.ContainsFunc(it.Grants, func(x capabilities.DatabaseGrant) bool { return x.Database == key }) {
			continue
		}
		it.Grants = append(it.Grants, capabilities.DatabaseGrant{Database: key, Privileges: g.Privileges})
	}
	for _, msg := range a.grantWarnings {
		w.add("", "%s: %s", a.user, msg)
	}
	for _, name := range order {
		key := source.Key(capabilities.ItemDatabaseUser, name)
		if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemDatabaseUser, Key: key, Title: name, DatabaseUser: byUser[name]}) {
			hash := ""
			for _, u := range a.dbUsers {
				if u.User == name && u.Hash != "" {
					hash = u.Hash
					break
				}
			}
			if _, ok := source.DatabaseHash(hash); !ok {
				w.add(key, "%s's password hash isn't one the databases here take, so set a new password for it once it is imported", name)
			}
		}
	}
}

func (a *account) certificateItems(items *[]capabilities.ArchiveItem, keep keeper, w *warnings) map[string]string {
	out := map[string]string{}
	for _, c := range a.certs {
		if len(c.Hosts) == 0 {
			continue
		}
		key := source.Key(capabilities.ItemCertificate, c.Hosts[0])
		if c.NotAfter.Before(now()) {
			w.add("", "%s's certificate for %s expired on %s, so it doesn't come over; the edge obtains a new one once the domain points here",
				a.user, c.Hosts[0], c.NotAfter.Format(time.DateOnly))
			continue
		}
		if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemCertificate, Key: key, Title: c.Hosts[0],
			Certificate: &capabilities.CertificateItem{Hosts: c.Hosts, NotAfter: c.NotAfter},
			Data:        []capabilities.ItemData{{Name: "pem", Type: capabilities.ContentCertificate, Format: capabilities.FormatPEM}}}) {
			for _, h := range c.Hosts {
				if _, taken := out[h]; !taken {
					out[h] = key
				}
			}
		}
	}
	switch {
	case a.unmatchedCerts == 1:
		w.add("", "%s has a certificate in sslcerts/ without its key in sslkeys/, which doesn't come over; the edge obtains a new one", a.user)
	case a.unmatchedCerts > 1:
		w.add("", "%s has %d certificates in sslcerts/ without their keys in sslkeys/, which don't come over; the edge obtains new ones", a.user, a.unmatchedCerts)
	}
	return out
}

func (a *account) siteItem(s site, certs map[string]string, items *[]capabilities.ArchiveItem, keep keeper, w *warnings) {
	it := capabilities.ArchiveItem{
		Type: capabilities.ItemSite, Key: s.key, Title: s.domain,
		Site: &capabilities.SiteItem{Domain: s.domain, Aliases: s.aliases, Root: s.root, Runtime: "php", RuntimeVersion: s.php},
		Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar, SizeBytes: s.size}},
	}
	if len(it.Site.Aliases) > 100 {
		it.Site.Aliases = it.Site.Aliases[:100]
	}
	if s.outside {
		it.Data = nil
		w.add(s.key, "%s's document root, %s, isn't in %s's home, %s, so the site comes over without its files; copy them by hand", s.domain, s.docroot, a.user, a.home)
	}
	if s.php == "" {
		w.add(s.key, "%s runs the old server's default PHP version, which the archive doesn't say, so it runs this server's default; choose its version in the site's settings", s.domain)
	}
	if key, ok := certs[s.domain]; ok {
		it.Site.Certificate = key
	}
	if res, ok := a.htaccess[s.key]; ok {
		if res.Apache {
			source.ReadsHtaccess(it.Site, s.php)
		}
		apache := 0
		for _, l := range res.Lines {
			switch {
			case l.Outcome == htaccess.Apache && apache < 3:
				apache++
				w.add(s.key, "%s: line %d of %s, %q, is something only Apache does, so the site runs on the Apache-compatible stack", s.domain, l.Line, l.File, l.Text)
			case l.Outcome == htaccess.Setting:
				w.add(s.key, "%s: %s sets %s for PHP, which PHP-FPM doesn't read there; set it in the site's PHP settings", s.domain, l.File, l.Value)
			}
		}
	}
	keep(items, it)
}

func (a *account) mailItems(items *[]capabilities.ArchiveItem, keep keeper, w *warnings) {
	for _, d := range a.mailDomains() {
		va := a.valiases[d]
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailDomain, Key: source.Key(capabilities.ItemMailDomain, d), Title: d,
			MailDomain: &capabilities.MailDomainItem{Domain: d, CatchAll: va.CatchAll}})
		for _, box := range a.mailboxes[d] {
			addr := box + "@" + d
			key := source.Key(capabilities.ItemMailbox, addr)
			it := capabilities.ArchiveItem{Type: capabilities.ItemMailbox, Key: key, Title: addr,
				Mailbox: &capabilities.MailboxItem{Address: addr, QuotaBytes: a.quotas[d][box]},
				Data:    []capabilities.ItemData{{Name: "mail", Type: capabilities.ContentMailbox, Format: capabilities.FormatMaildir, SizeBytes: a.mailSizes[addr]}}}
			if !keep(items, it) {
				continue
			}
			if _, err := source.PasswordHash(a.shadows[d][box]); err != nil {
				w.add(key, "%s's password hash isn't one Racksail knows, so its owner sets a new password", addr)
			}
			if r, ok := a.autoresponders[addr]; ok {
				ar := &capabilities.AutoresponderItem{Address: addr, Subject: oneLine(r.Subject, 200), Body: r.Body, Start: r.Start, End: r.Stop}
				if ar.Subject == "" {
					ar.Subject = "Automatic reply"
				}
				keep(items, capabilities.ArchiveItem{Type: capabilities.ItemAutoresponder, Key: source.Key(capabilities.ItemAutoresponder, addr), Title: addr, Autoresponder: ar})
			}
		}
		for _, f := range va.Forwarders {
			// Mail to a mailbox that also forwards stays in the mailbox and
			// goes on as a copy, which a mailbox here doesn't do.
			if box, _, _ := strings.Cut(f.Address, "@"); slices.Contains(a.mailboxes[d], box) {
				w.add(source.Key(capabilities.ItemMailbox, f.Address), "%s keeps its mail and forwards a copy to %s on the old server; the copies don't come over, as it is a mailbox here, so set the forward up again once it is imported",
					f.Address, strings.Join(f.Destinations, ", "))
				continue
			}
			keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailAlias, Key: source.Key(capabilities.ItemMailAlias, f.Address), Title: f.Address,
				MailAlias: &capabilities.MailAliasItem{Address: f.Address, Destinations: f.Destinations}})
		}
	}
	domains := slices.Sorted(maps.Keys(a.valiases))
	for _, d := range domains {
		for _, s := range a.valiases[d].Skipped {
			a.skippedDestination(d, s, w)
		}
	}
	for addr := range a.autoresponders {
		box, d, _ := strings.Cut(addr, "@")
		if !slices.Contains(a.mailboxes[d], box) {
			w.add("", "%s has an automatic reply for %s, which isn't one of its mailboxes, so it doesn't come over", a.user, addr)
		}
	}
	for _, d := range slices.Sorted(maps.Keys(a.domainForwards)) {
		w.add(source.Key(capabilities.ItemMailDomain, d), "%s forwards all its mail to the same addresses at %s on the old server, which doesn't come over; add forwarders or a catch-all for it here",
			d, strings.Join(a.domainForwards[d], ", "))
	}
	for _, d := range a.filtered {
		w.add(source.Key(capabilities.ItemMailDomain, d), "%s has mail filters on the old server, which don't come over; set them up again here", d)
	}
	for _, addr := range a.boxFilters {
		w.add(source.Key(capabilities.ItemMailbox, addr), "%s has mail filters of its own on the old server, which don't come over; set them up again here", addr)
	}
	if a.ownMail > 0 {
		w.add("", "%s's own mailbox, mail/ in its home, holds %s of mail, which doesn't come over; move what should stay into a mailbox that does before the switch",
			a.user, sizeText(a.ownMail))
	}
}

// skippedDestination says what becomes of mail a forwarder or a
// catch-all sends somewhere other than an address.
func (a *account) skippedDestination(domain string, s Skipped, w *warnings) {
	what := "Mail to " + s.Address
	if s.Address == "*" {
		what = "Mail to addresses " + domain + " doesn't have"
	}
	switch s.Kind {
	case DestAutoreply:
		// The reply comes over as an item of its own, with its mailbox.
		if _, ok := a.autoresponders[s.Address]; !ok {
			w.add("", "%s gets an automatic reply whose settings aren't in the archive, so it doesn't come over", what)
		}
	case DestProgram:
		w.add("", "%s is piped to the program %s on the old server, which doesn't come over", what, s.Destination)
	case DestFile:
		w.add("", "%s is written to the file %s on the old server, which doesn't come over", what, s.Destination)
	case DestUser:
		if s.Destination == a.user {
			w.add("", "%s goes to %s's own mailbox on the old server, which doesn't come over; forward it to a mailbox that does", what, a.user)
			return
		}
		w.add("", "%s goes to the old server's user %s, which doesn't come over", what, s.Destination)
	default:
		w.add("", "%s goes to %s on the old server, which doesn't come over", what, s.Destination)
	}
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.FieldsFunc(s, unicode.IsControl), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n])
	}
	return strings.TrimSpace(s)
}

func (a *account) zoneItems(items *[]capabilities.ArchiveItem, keep keeper, w *warnings) {
	names := make([]string, 0, len(a.zones))
	for d := range a.zones {
		names = append(names, d)
	}
	slices.Sort(names)
	for _, d := range names {
		key := source.Key(capabilities.ItemDNSZone, d)
		z, err := source.ParseZone(d, a.zones[d])
		if err != nil {
			w.add("", "The zone of %s doesn't come over: %v", d, err)
			continue
		}
		for _, msg := range z.Warnings {
			w.add(key, "%s: %s, so it doesn't come over", d, msg)
		}
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemDNSZone, Key: key, Title: d, DNSZone: z.Item})
	}
}

func (a *account) cronItems(items *[]capabilities.ArchiveItem, keep keeper, w *warnings) {
	jobs, msgs := source.ParseCrontab(a.cron)
	for _, m := range msgs {
		w.add("", "%s's crontab: %s", a.user, m)
	}
	for i, j := range jobs {
		key := source.Key(capabilities.ItemCronJob, a.user+"-"+strconv.Itoa(i+1))
		it := capabilities.ArchiveItem{Type: capabilities.ItemCronJob, Key: key, Title: j.Schedule + " " + oneLine(j.Command, 80),
			CronJob: &capabilities.CronJobItem{Schedule: j.Schedule, Command: j.Command}}
		for _, s := range a.sites {
			if !s.outside && strings.Contains(j.Command, s.docroot+"/") {
				it.CronJob.Site = s.key
				break
			}
		}
		if keep(items, it) && strings.Contains(j.Command, a.home+"/") {
			w.add(key, "The job at %s names paths under %s, which are in the account's own directory here; check its command once it is imported", j.Schedule, a.home)
		}
	}
}

func (a *account) ftpItems(items *[]capabilities.ArchiveItem, keep keeper, w *warnings) {
	for _, f := range a.ftp {
		rel := ""
		if f.Home != a.home {
			if !strings.HasPrefix(f.Home, a.home+"/") {
				w.add("", "The FTP account %s is kept to %s, outside %s's home, so it doesn't come over", f.Login, f.Home, a.user)
				continue
			}
			rel = strings.TrimPrefix(f.Home, a.home+"/")
		}
		key := source.Key(capabilities.ItemSFTPUser, f.Login)
		if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemSFTPUser, Key: key, Title: f.Login,
			SFTPUser: &capabilities.SFTPUserItem{Username: f.Login, Home: rel}}) {
			w.add(key, "%s used FTP, which Racksail doesn't serve; it comes over as an SFTP user with the same password where a module here imports SFTP users", f.Login)
		}
	}
}
