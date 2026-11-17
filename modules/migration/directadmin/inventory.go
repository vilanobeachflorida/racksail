package directadmin

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// site is a site of the account, where its files are in the backup.
type site struct {
	key, domain string
	aliases     []string
	// redirects are pointers that redirected to the site, which answer
	// with it here.
	redirects []string
	// dir is what is copied, root the document root within it and docroot
	// the two together, below the backup's top.
	dir, root, docroot string
	exclude            []string
	// skip are the paths within dir whose files aren't copied, for its
	// size.
	skip []string
	php  bool
	slot int
	of   *domain
}

// Beside a domain's public_html, DirectAdmin keeps its logs, statistics,
// FTP directory and private_html, which leads to public_html unless the
// domain serves HTTPS from files of their own.
var domainExtras = []string{"logs", "stats", "public_ftp", "private_html"}

// sites lists the account's sites: each domain with its pointers, whose
// files are its directory in domains/ with public_html the document root,
// and each subdomain, whose files are its directory in the domain's
// public_html.
func (b *backup) sites() []site {
	var out []site
	taken := map[string]bool{}
	for _, d := range b.domains {
		taken[d.name] = true
		for _, sub := range d.subs {
			taken[sub+"."+d.name] = true
		}
	}
	alias := func(s *site, name string) {
		if !taken[name] && !slices.Contains(s.aliases, name) && validDomain(name) {
			s.aliases = append(s.aliases, name)
		}
	}
	for _, d := range b.domains {
		dir := "domains/" + d.name
		s := site{key: source.Key(capabilities.ItemSite, d.name), domain: d.name, dir: dir, root: "public_html", docroot: dir + "/public_html",
			php: !strings.EqualFold(d.conf["php"], "off"), slot: slot(d.conf), of: d}
		alias(&s, "www."+d.name)
		for _, p := range d.pointers {
			alias(&s, p.Domain)
			if p.Alias {
				alias(&s, "www."+p.Domain)
			} else if slices.Contains(s.aliases, p.Domain) {
				s.redirects = append(s.redirects, p.Domain)
			}
		}
		s.skip = append(s.skip, domainExtras...)
		s.exclude = []string{"/logs/", "/stats/", "/public_ftp/", "/private_html"}
		for _, sub := range d.subs {
			s.exclude = append(s.exclude, "/public_html/"+sub+"/")
			s.skip = append(s.skip, "public_html/"+sub)
		}
		out = append(out, s)
		for _, sub := range d.subs {
			name := sub + "." + d.name
			doc := s.docroot + "/" + sub
			ss := site{key: source.Key(capabilities.ItemSite, name), domain: name, dir: doc, docroot: doc, php: s.php, slot: s.slot, of: d}
			alias(&ss, "www."+name)
			out = append(out, ss)
		}
	}
	return out
}

// keeper adds an item to a list once it is valid and its key is new.
type keeper func(*[]capabilities.ArchiveItem, capabilities.ArchiveItem) bool

// inventory turns what was read into the inventory's account, plan and
// items, and what each site's .htaccess files came to.
func (b *backup) inventory() (*hooks.ImportInventory, map[string]htaccess.Result) {
	inv := &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: Name}}
	reports := map[string]htaccess.Result{}
	keys := map[string]bool{}
	keep := func(list *[]capabilities.ArchiveItem, it capabilities.ArchiveItem) bool {
		if keys[it.Key] {
			return false
		}
		if err := it.Validate(); err != nil {
			b.warn("", "%s doesn't come over: %v", it.Title, err)
			return false
		}
		keys[it.Key] = true
		*list = append(*list, it)
		return true
	}
	user := b.username()
	acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: user, Name: user}}
	if n := oneLine(b.user["name"], 200); n != "" {
		acct.Account.Name = n
	}
	if e := strings.TrimSpace(b.user["email"]); capabilities.ValidEmail(e) {
		acct.Account.Email = e
	}
	if plan, ok := b.plan(); ok && keep(&inv.Items, plan) {
		acct.Account.Plan = plan.Key
	}
	b.resellerWarnings()
	if on(b.user["suspended"]) {
		b.warn("", "%s was suspended on the old server; it comes over active", user)
	}
	items := &acct.Items
	dbs := b.databaseItems(items, keep)
	sites := b.sites()
	if len(b.php) == 0 && slices.ContainsFunc(sites, func(s site) bool { return s.php }) {
		b.warn("", "The backup doesn't say which PHP versions the old server's slots ran, so its sites run this server's default PHP; name them in the migration's settings and scan again to keep them")
	}
	certs := map[string]Certificate{}
	for _, d := range b.domains {
		if c, ok := b.certificateItem(d, items, keep); ok {
			certs[d.name] = c
		}
	}
	for _, s := range sites {
		b.siteItem(s, sites, dbs, certs, items, keep, reports)
	}
	b.mailItems(items, keep)
	b.zoneItems(items, keep)
	b.cronItems(sites, items, keep)
	b.ftpItems(items, keep)
	if b.truncated {
		b.warn("", "The backup holds more entries than are listed, so the sizes of what comes over are estimates and .htaccess files past the listing aren't read")
	}
	capabilities.SortItems(acct.Items)
	if err := acct.Account.ValidateSource(); err != nil {
		b.warn("", "The account %q doesn't come over: %v", user, err)
	} else {
		inv.Accounts = append(inv.Accounts, acct)
	}
	inv.Warnings = b.warnings
	if len(inv.Warnings) > maxWarnings {
		inv.Warnings = inv.Warnings[:maxWarnings]
	}
	return inv, reports
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n])
	}
	return strings.TrimSpace(s)
}

var nonCode = regexp.MustCompile(`[^a-z0-9]+`)

// planCode is the code of a package's plan: its name in lowercase letters,
// digits and hyphens.
func planCode(name string) string {
	code := strings.Trim(nonCode.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(code) > 48 {
		code = strings.Trim(code[:48], "-")
	}
	return code
}

// The limits of user.conf that become a plan's, with the meter each caps
// and the bytes in its unit, and those plans here have no meter for.
var (
	planLimits = []struct {
		key, meter string
		unit       int64
	}{
		{"quota", "hosting.disk", 1 << 20},
		{"bandwidth", "hosting.bandwidth", 1 << 20},
		{"vdomains", "hosting.domains", 1},
		{"mysql", "databases.databases", 1},
		{"nemails", "mail.mailboxes", 1},
		{"nemailf", "mail.aliases", 1},
	}
	unplannedLimits = []struct{ key, what string }{
		{"inode", "files (inodes)"},
		{"ftp", "FTP accounts"},
		{"nemailml", "mailing lists"},
		{"nemailr", "automatic replies"},
		{"domainptr", "domain pointers"},
	}
)

// plan is the plan of the account's package, with the limits user.conf
// gives it, which DirectAdmin copies from the package: an account whose
// limits were changed from its package's, which DirectAdmin calls custom,
// gets a plan of its own.
func (b *backup) plan() (capabilities.ArchiveItem, bool) {
	user := b.username()
	name := oneLine(b.user["package"], 100)
	code := planCode(name)
	if code == "" || code == "custom" {
		name, code = user+"'s own limits", planCode(user+"-custom")
	}
	if code == "" {
		return capabilities.ArchiveItem{}, false
	}
	limits := map[string]int64{}
	for _, l := range planLimits {
		if n, ok := Limit(b.user[l.key]); ok {
			limits[l.meter] = n * l.unit
		}
	}
	// Sites are the domains and their subdomains.
	if d, ok := Limit(b.user["vdomains"]); ok {
		if s, ok := Limit(b.user["nsubdomains"]); ok {
			limits["web.sites"] = d + s
		}
	}
	var features []string
	if on(b.user["ssh"]) {
		features = append(features, "hosting.shell")
	}
	key := source.Key(capabilities.ItemPlan, code)
	var lost []string
	for _, l := range unplannedLimits {
		if n, ok := Limit(b.user[l.key]); ok {
			lost = append(lost, fmt.Sprintf("%d %s", n, l.what))
		}
	}
	if len(lost) > 0 {
		b.warn(key, "The plan %s comes over without its limits of %s, which plans here don't have", name, strings.Join(lost, ", "))
	}
	if on(b.user["aftp"]) {
		b.warn(key, "The plan %s comes over without anonymous FTP, which Racksail doesn't serve", name)
	}
	return capabilities.ArchiveItem{Type: capabilities.ItemPlan, Key: key, Title: name,
		Plan: &capabilities.PlanItem{Name: name, Limits: limits, Features: features}}, true
}

// resellerWarnings say what of a reseller, and of the reseller an account
// was created by, doesn't come over with the account.
func (b *backup) resellerWarnings() {
	user := b.username()
	if b.reseller != nil || strings.EqualFold(b.user["usertype"], "reseller") {
		var allowance []string
		for _, l := range []struct{ key, what string }{{"nusers", "accounts"}, {"quota", "MB of disk"}, {"bandwidth", "MB of bandwidth a month"}, {"vdomains", "domains"}} {
			if n, ok := Limit(b.reseller[l.key]); ok {
				allowance = append(allowance, fmt.Sprintf("%d %s", n, l.what))
			}
		}
		msg := fmt.Sprintf("%s was a reseller on the old server: it comes over as an account on its own package, and the accounts it created come over from their own backups, each in a migration of its own, which can put them and their plans under a reseller here", user)
		if len(allowance) > 0 {
			msg += "; what it could sell, " + strings.Join(allowance, ", ") + ", is set on the reseller here"
		}
		b.warn("", "%s", msg)
		return
	}
	if c := strings.TrimSpace(b.user["creator"]); c != "" && c != "admin" && strings.EqualFold(b.user["usertype"], "user") {
		b.warn("", "%s was created by the reseller %s on the old server; choose the reseller here the migration puts it under to keep it and its plan with that reseller", user, c)
	}
}

// databaseItems adds the databases with a dump in the backup, and their
// users, and returns the names of those that came over.
func (b *backup) databaseItems(items *[]capabilities.ArchiveItem, keep keeper) []string {
	var names []string
	type agg struct {
		item *capabilities.DatabaseUserItem
		hash string
	}
	users := map[string]*agg{}
	var order []string
	for _, db := range b.databases {
		key := source.Key(capabilities.ItemDatabase, db.name)
		it := capabilities.ArchiveItem{Type: capabilities.ItemDatabase, Key: key, Title: db.name,
			Database: &capabilities.DatabaseItem{Engine: b.engine, Name: db.name, Charset: db.conf.Charset},
			Data: []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL,
				Engine: b.engine, SizeBytes: db.size}}}
		if !keep(items, it) {
			continue
		}
		names = append(names, db.name)
		hosts := db.conf.Hosts
		if len(hosts) == 0 {
			hosts = []string{"localhost"}
		}
		for _, u := range db.conf.Users {
			a := users[u.Name]
			if a == nil {
				a = &agg{item: &capabilities.DatabaseUserItem{Engine: b.engine, Username: u.Name}}
				users[u.Name] = a
				order = append(order, u.Name)
			}
			for _, h := range hosts {
				if !slices.Contains(a.item.Hosts, h) {
					a.item.Hosts = append(a.item.Hosts, h)
				}
			}
			if len(u.Privileges) > 0 {
				a.item.Grants = append(a.item.Grants, capabilities.DatabaseGrant{Database: key, Privileges: u.Privileges})
			}
			if a.hash == "" {
				a.hash = u.Hash
			}
		}
	}
	for _, name := range order {
		a := users[name]
		key := source.Key(capabilities.ItemDatabaseUser, name)
		if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemDatabaseUser, Key: key, Title: name, DatabaseUser: a.item}) {
			if _, ok := source.DatabaseHash(a.hash); !ok {
				b.warn(key, "%s's password hash isn't one Racksail knows, so it gets a new password; set it where the user's sites read it", name)
			}
		}
	}
	return names
}

// siteItem adds a site, with what it runs on, its database and its
// domain's certificate.
func (b *backup) siteItem(s site, sites []site, dbs []string, certs map[string]Certificate, items *[]capabilities.ArchiveItem, keep keeper, reports map[string]htaccess.Result) {
	runtime, version := "static", ""
	if s.php && (b.truncated || b.hasPHP(s, sites)) {
		runtime, version = "php", b.phpVersion(s.slot)
		if version == "" && len(b.php) > 0 {
			b.warn(s.key, "%s runs PHP slot %d on the old server, which the migration's settings give no version, so it runs this server's default PHP", s.domain, s.slot)
		}
	}
	it := capabilities.ArchiveItem{Type: capabilities.ItemSite, Key: s.key, Title: s.domain,
		Site: &capabilities.SiteItem{Domain: s.domain, Aliases: s.aliases, Root: s.root, Runtime: runtime, RuntimeVersion: version},
		Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar, SizeBytes: b.sizeBelow(s.dir, s.skip)}}}
	if !b.hasUnder(s.dir) && !b.truncated {
		it.Data = nil
		b.warn(s.key, "The backup has no files of %s, so the site comes over empty", s.domain)
	}
	for _, r := range s.redirects {
		b.warn(s.key, "%s redirected to %s on the old server, and answers with the site here; add the redirect to the site if it should still redirect", r, s.domain)
	}
	if strings.EqualFold(s.of.conf["suspended"], "yes") || strings.EqualFold(s.of.conf["active"], "no") {
		b.warn(s.key, "%s was suspended on the old server; it comes over serving its files", s.domain)
	}
	if s.root != "" {
		if e, ok := b.entries[s.dir+"/private_html"]; ok && e.Type == remote.EntryDir && b.hasUnder(s.dir+"/private_html") {
			b.warn(s.key, "%s served HTTPS from private_html, files of its own, which stay behind: the site serves public_html on HTTPS too", s.domain)
		}
	}
	if db := WordPressDatabase(b.files[s.docroot+"/wp-config.php"]); db != "" && slices.Contains(dbs, db) {
		it.Site.Databases = []string{source.Key(capabilities.ItemDatabase, db)}
	}
	if files := b.htaccessOf(s, sites); len(files) > 0 {
		res := htaccess.Translate(files)
		reports[s.key] = res
		if res.Apache {
			source.ReadsHtaccess(it.Site, b.phpVersion(s.slot))
		}
		apache := 0
		for _, l := range res.Lines {
			switch {
			case l.Outcome == htaccess.Apache && apache < 3:
				apache++
				b.warn(s.key, "%s: line %d of %s, %q, is something only Apache does, so the site runs on the Apache-compatible stack", s.domain, l.Line, l.File, l.Text)
			case l.Outcome == htaccess.Setting:
				b.warn(s.key, "%s: %s sets %s for PHP, which PHP-FPM doesn't read there; set it in the site's PHP settings", s.domain, l.File, l.Value)
			}
		}
	}
	// The domain's certificate, when it is for the site's name, as a
	// wildcard one is for the domain's subdomains.
	if c, ok := certs[s.of.name]; ok && c.covers(s.domain) {
		it.Site.Certificate = source.Key(capabilities.ItemCertificate, s.of.name)
	}
	keep(items, it)
}

// certificateItem adds the certificate of a domain, when it hasn't expired
// and its key is in the backup.
func (b *backup) certificateItem(d *domain, items *[]capabilities.ArchiveItem, keep keeper) (Certificate, bool) {
	if d.cert == "" {
		return Certificate{}, false
	}
	key := source.Key(capabilities.ItemCertificate, d.name)
	cert, ok := ParseCertificate(b.files[d.cert])
	switch {
	case !ok:
		b.warn(key, "%s's certificate in the backup can't be read, so it doesn't come over; the edge obtains a new one once the domain points here", d.name)
		return Certificate{}, false
	case d.key == "":
		b.warn(key, "%s's certificate has no private key in the backup, so it doesn't come over; the edge obtains a new one once the domain points here", d.name)
		return Certificate{}, false
	case cert.NotAfter.Before(time.Now()):
		b.warn(key, "%s's certificate expired on %s, so it doesn't come over; the edge obtains a new one once the domain points here", d.name, cert.NotAfter.Format(time.DateOnly))
		return Certificate{}, false
	}
	ok = keep(items, capabilities.ArchiveItem{Type: capabilities.ItemCertificate, Key: key, Title: d.name,
		Certificate: &capabilities.CertificateItem{Hosts: cert.Hosts, NotAfter: cert.NotAfter},
		Data:        []capabilities.ItemData{{Name: "pem", Type: capabilities.ContentCertificate, Format: capabilities.FormatPEM}}})
	return cert, ok
}

// address is a destination of an alias of a domain as an address: one
// with its domain, or a local name, which is at the alias's domain. Pipes,
// files and Exim's words, which start with |, / and :, are none.
func address(to, domain string) (string, bool) {
	to = strings.ToLower(strings.TrimSpace(to))
	if to == "" || strings.ContainsAny(to[:1], "|/:") || strings.ContainsAny(to, " \t") {
		return "", false
	}
	if localPart(to) {
		to += "@" + domain
	}
	return to, capabilities.ValidEmail(to)
}

// mailItems adds each domain that has mail: its mailboxes, the account's
// own at its main domain, forwarders, catch-all and automatic replies.
func (b *backup) mailItems(items *[]capabilities.ArchiveItem, keep keeper) {
	system, hasSystem := b.systemMailbox()
	for _, d := range b.domains {
		catchAll := ""
		var forwarders []Alias
		for _, a := range d.aliases {
			if a.Name != "*" {
				forwarders = append(forwarders, a)
				continue
			}
			for _, to := range a.To {
				if addr, ok := address(to, d.name); ok {
					catchAll = addr
					break
				}
				if to == ":blackhole:" {
					b.warn(source.Key(capabilities.ItemMailDomain, d.name), "%s dropped mail to addresses it has no mailbox for; here that mail is refused", d.name)
				}
			}
		}
		own := hasSystem && strings.HasSuffix(system, "@"+d.name)
		if len(d.mailboxes) == 0 && len(forwarders) == 0 && catchAll == "" && !own {
			continue
		}
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailDomain, Key: source.Key(capabilities.ItemMailDomain, d.name), Title: d.name,
			MailDomain: &capabilities.MailDomainItem{Domain: d.name, CatchAll: catchAll}})
		boxes := map[string]bool{}
		for _, u := range d.mailboxes {
			addr := u.User + "@" + d.name
			key := source.Key(capabilities.ItemMailbox, addr)
			it := capabilities.ArchiveItem{Type: capabilities.ItemMailbox, Key: key, Title: addr,
				Mailbox: &capabilities.MailboxItem{Address: addr, QuotaBytes: d.quota[u.User]}}
			if dir := b.maildir(d.name, u.User); dir != "" {
				it.Data = []capabilities.ItemData{{Name: "mail", Type: capabilities.ContentMailbox, Format: capabilities.FormatMaildir, SizeBytes: b.sizeBelow(dir, nil)}}
			}
			if keep(items, it) {
				boxes[u.User] = true
				if _, err := source.PasswordHash(u.Hash); err != nil {
					b.warn(key, "%s's password hash isn't one Racksail knows, so its owner sets a new password", addr)
				}
			}
		}
		if own {
			key := source.Key(capabilities.ItemMailbox, system)
			if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailbox, Key: key, Title: system,
				Mailbox: &capabilities.MailboxItem{Address: system},
				Data:    []capabilities.ItemData{{Name: "mail", Type: capabilities.ContentMailbox, Format: capabilities.FormatMaildir}}}) {
				boxes[b.username()] = true
				b.warn(key, "%s is the account's own mailbox, which signs in with the account's password on the old server; the backup doesn't keep that password, so its owner sets a new one", system)
			}
		}
		for _, a := range forwarders {
			addr := a.Name + "@" + d.name
			key := source.Key(capabilities.ItemMailAlias, addr)
			var dests []string
			for _, to := range a.To {
				dest, ok := address(to, d.name)
				switch {
				case ok && dest != addr && !slices.Contains(dests, dest):
					dests = append(dests, dest)
				case ok:
				case to == ":blackhole:" || to == ":fail:":
					b.warn(key, "%s refused or dropped its mail on the old server, which nothing here does for an address; it doesn't come over", addr)
				default:
					b.warn(key, "%s goes on to %q, which isn't an address, so that part doesn't come over", addr, oneLine(to, 200))
				}
			}
			if len(dests) == 0 {
				continue
			}
			keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailAlias, Key: key, Title: addr,
				MailAlias: &capabilities.MailAliasItem{Address: addr, Destinations: dests}})
		}
		b.replyItems(d, boxes, items, keep)
	}
}

// replyItems adds the automatic replies of a domain's mailboxes: its
// autoresponders, and its vacation messages with when they reply.
func (b *backup) replyItems(d *domain, boxes map[string]bool, items *[]capabilities.ArchiveItem, keep keeper) {
	add := func(u UserValues, vacation bool) {
		addr := u.User + "@" + d.name
		key := source.Key(capabilities.ItemAutoresponder, addr)
		if !boxes[u.User] {
			b.warn(key, "%s replies automatically, and has no mailbox that comes over, so its reply doesn't come over", addr)
			return
		}
		if slices.ContainsFunc(*items, func(it capabilities.ArchiveItem) bool { return it.Key == key }) {
			b.warn(key, "%s has an autoresponder and a vacation message; the autoresponder comes over", addr)
			return
		}
		subject, body := ParseReply(b.files["backup/"+d.name+"/email/reply/"+u.User+".msg"])
		if body == "" {
			b.warn(key, "%s's automatic reply has no message in the backup, so it doesn't come over", addr)
			return
		}
		ar := &capabilities.AutoresponderItem{Address: addr, Subject: oneLine(subject, 200), Body: body}
		if ar.Subject == "" {
			ar.Subject = "Automatic reply"
		}
		if vacation {
			ar.Start, ar.End = VacationTimes(u.Values)
		}
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemAutoresponder, Key: key, Title: addr, Autoresponder: ar})
	}
	for _, u := range d.responders {
		add(u, false)
	}
	for _, u := range d.vacations {
		add(u, true)
	}
}

// zoneItems adds the zones of the account's domains and their pointers.
func (b *backup) zoneItems(items *[]capabilities.ArchiveItem, keep keeper) {
	for _, d := range b.domains {
		names := []string{d.name}
		for _, p := range d.pointers {
			names = append(names, p.Domain)
		}
		for _, name := range names {
			data, ok := b.zone(d, name)
			if !ok {
				continue
			}
			key := source.Key(capabilities.ItemDNSZone, name)
			z, err := source.ParseZone(name, data)
			if err != nil {
				b.warn("", "The zone of %s doesn't come over: %v", name, err)
				continue
			}
			for _, w := range z.Warnings {
				b.warn(key, "%s: %s, so it doesn't come over", name, w)
			}
			keep(items, capabilities.ArchiveItem{Type: capabilities.ItemDNSZone, Key: key, Title: name, DNSZone: z.Item})
		}
	}
}

// cronItems adds the account's cron jobs, each with the site whose files
// its command names.
func (b *backup) cronItems(sites []site, items *[]capabilities.ArchiveItem, keep keeper) {
	user := b.username()
	jobs, warnings := source.ParseCrontab(Crontab(b.files[crontabConf]))
	for _, w := range warnings {
		b.warn("", "%s's crontab: %s", user, w)
	}
	home := "/home/" + user + "/"
	for i, j := range jobs {
		key := source.Key(capabilities.ItemCronJob, user+"-"+strconv.Itoa(i+1))
		it := capabilities.ArchiveItem{Type: capabilities.ItemCronJob, Key: key, Title: j.Schedule + " " + oneLine(j.Command, 80),
			CronJob: &capabilities.CronJobItem{Schedule: j.Schedule, Command: j.Command}}
		// The site whose document root it names, the deepest first, as a
		// subdomain's is within its domain's.
		longest := 0
		for _, s := range sites {
			if root := home + s.docroot; len(root) > longest && (strings.Contains(j.Command, root+"/") || strings.HasSuffix(j.Command, root)) {
				it.CronJob.Site, longest = s.key, len(root)
			}
		}
		if keep(items, it) && strings.Contains(j.Command, home) {
			b.warn(key, "The job at %s names paths under %s, which are laid out differently here; check its command once it is imported", j.Schedule, home)
		}
	}
}

// ftpItems adds the FTP users of the account's domains as SFTP users, but
// for the account's own login, which is the account here.
func (b *backup) ftpItems(items *[]capabilities.ArchiveItem, keep keeper) {
	user := b.username()
	home := "/home/" + user
	for _, d := range b.domains {
		for _, u := range d.ftp {
			if u.Type == "system" || u.Login == user+"@"+d.name {
				continue
			}
			rel := ""
			switch {
			case u.Path == "" || u.Path == home:
			case strings.HasPrefix(u.Path, home+"/"):
				rel = strings.TrimPrefix(u.Path, home+"/")
			default:
				b.warn("", "The FTP user %s is kept to %s, outside %s's files, so it doesn't come over", u.Login, u.Path, user)
				continue
			}
			key := source.Key(capabilities.ItemSFTPUser, u.Login)
			if !keep(items, capabilities.ArchiveItem{Type: capabilities.ItemSFTPUser, Key: key, Title: u.Login,
				SFTPUser: &capabilities.SFTPUserItem{Username: u.Login, Home: rel}}) {
				continue
			}
			b.warn(key, "%s used FTP, which Racksail doesn't serve; it can come over as an SFTP user with the same password once a module here imports SFTP users", u.Login)
			if _, err := source.PasswordHash(u.Hash); err != nil {
				b.warn(key, "%s's password hash isn't one Racksail knows, so it gets a new password", u.Login)
			}
		}
	}
}
