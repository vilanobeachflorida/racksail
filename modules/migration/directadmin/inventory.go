package directadmin

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// site is a site of the account, where its files are in the backup.
type site struct {
	key, domain string
	aliases     []string
	// redirects are pointers that redirected to the site, which answer
	// with it here, and dropped are the names it answered on past those a
	// site here answers on.
	redirects, dropped []string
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
	// main says the site is its domain's rather than a subdomain's.
	main bool
}

// Beside a domain's public_html, DirectAdmin keeps its logs, statistics,
// FTP directory and private_html, which leads to public_html unless the
// domain serves HTTPS from files of their own.
var domainExtras = []string{"logs", "stats", "public_ftp", "private_html"}

// subdomainSites are the subdomains of a domain that are sites of their
// own; the others' files come with the domain's.
func subdomainSites(d *domain) []string { return d.subs[:min(len(d.subs), maxSubdomainSites)] }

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
	// names keeps the other names a site answers on, as many as a site here
	// answers on, and those past that in dropped.
	names := func(s *site, candidates []string) {
		seen := map[string]bool{}
		for _, name := range candidates {
			switch {
			case taken[name] || seen[name] || !validDomain(name):
			case len(s.aliases) < maxSiteNames-1:
				s.aliases = append(s.aliases, name)
			default:
				s.dropped = append(s.dropped, name)
			}
			seen[name] = true
		}
	}
	for _, d := range b.domains {
		dir := "domains/" + d.name
		s := site{key: source.Key(capabilities.ItemSite, d.name), domain: d.name, dir: dir, root: "public_html", docroot: dir + "/public_html",
			php: !strings.EqualFold(d.conf["php"], "off"), slot: slot(d.conf), of: d, main: true}
		candidates := []string{"www." + d.name}
		for _, p := range d.pointers {
			candidates = append(candidates, p.Domain, "www."+p.Domain)
		}
		names(&s, candidates)
		for _, p := range d.pointers {
			if !p.Alias && slices.Contains(s.aliases, p.Domain) {
				s.redirects = append(s.redirects, p.Domain)
			}
		}
		s.skip = append(s.skip, domainExtras...)
		s.exclude = []string{"/logs/", "/stats/", "/public_ftp/", "/private_html"}
		subs := subdomainSites(d)
		for _, sub := range subs {
			s.exclude = append(s.exclude, "/public_html/"+sub+"/")
			s.skip = append(s.skip, "public_html/"+sub)
		}
		out = append(out, s)
		for _, sub := range subs {
			name := sub + "." + d.name
			doc := s.docroot + "/" + sub
			ss := site{key: source.Key(capabilities.ItemSite, name), domain: name, dir: doc, docroot: doc, php: s.php, slot: s.slot, of: d}
			names(&ss, []string{"www." + name})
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
			b.warn("", "%q doesn't come over: %v", it.Title, err)
			return false
		}
		keys[it.Key] = true
		*list = append(*list, it)
		return true
	}
	user := b.username()
	// Each inventory says all it warns of, however many were made.
	b.warnings = nil
	b.readWarnings()
	// The name user.conf gives is the account's display name in the
	// inventory; what the account and its owner are called here is the
	// migration's to say.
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
	b.packageWarnings()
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
	kept := map[string]bool{}
	for _, s := range sites {
		kept[s.key] = b.siteItem(s, sites, dbs, certs, items, keep, reports)
	}
	b.mailItems(items, keep)
	b.zoneItems(items, keep)
	b.cronItems(sites, kept, items, keep)
	b.ftpItems(sites, siteFolders(*items), items, keep)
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

// readWarnings say what of the archive the scan didn't read: the other
// backups it holds, and the files past what a scan reads.
func (b *backup) readWarnings() {
	if len(b.others) > 0 {
		where := "at the archive's top"
		if b.root != "" {
			where = "in " + b.root
		}
		b.warn("", "The archive holds more than one DirectAdmin backup: this migration reads %s's, %s, and not those in %s; migrate each of those in a migration of its own",
			b.username(), where, someOf(b.others))
	}
	if len(b.unread) > 0 {
		b.warn("", "The backup's settings and the files of its sites a scan reads come to more than the %d MiB it reads, so these weren't read and what they say doesn't come over: %s",
			maxRead>>20, someOf(b.unread))
	}
}

// andList is names as a sentence lists them: a, b and c.
func andList(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

var nonCode = lazyregexp.New(`[^a-z0-9]+`)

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
	// packageLimits are the limits of a package a warning names.
	packageLimits = []struct{ key, what string }{
		{"quota", "MB of disk"}, {"bandwidth", "MB of bandwidth a month"}, {"vdomains", "domains"}, {"nsubdomains", "subdomains"},
		{"mysql", "databases"}, {"nemails", "mailboxes"}, {"nemailf", "forwarders"},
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
	return b.planOf(name, code, b.user), true
}

// planOf is the plan of a package whose limits conf gives, as user.conf
// gives them, warning of those it can't keep.
func (b *backup) planOf(name, code string, conf map[string]string) capabilities.ArchiveItem {
	limits := map[string]int64{}
	for _, l := range planLimits {
		if n, ok := Limit(conf[l.key]); ok {
			limits[l.meter] = n * l.unit
		}
	}
	// Sites are the domains and their subdomains.
	if d, ok := Limit(conf["vdomains"]); ok {
		if s, ok := Limit(conf["nsubdomains"]); ok {
			limits["web.sites"] = d + s
		}
	}
	var features []string
	if on(conf["ssh"]) {
		features = append(features, "hosting.shell")
	}
	key := source.Key(capabilities.ItemPlan, code)
	var lost []string
	for _, l := range unplannedLimits {
		if n, ok := Limit(conf[l.key]); ok {
			lost = append(lost, fmt.Sprintf("%d %s", n, l.what))
		}
	}
	if len(lost) > 0 {
		b.warn(key, "The plan %s comes over without its limits of %s, which plans here don't have", name, strings.Join(lost, ", "))
	}
	if on(conf["aftp"]) {
		b.warn(key, "The plan %s comes over without anonymous FTP, which Racksail doesn't serve", name)
	}
	return capabilities.ArchiveItem{Type: capabilities.ItemPlan, Key: key, Title: name,
		Plan: &capabilities.PlanItem{Name: name, Limits: limits, Features: features}}
}

// packageWarnings list the packages a reseller sold, with their limits.
// A migration brings a plan with the accounts on it, so the reseller's
// backup brings none of them: each comes over with the backups of the
// accounts on it, migrated under the reseller here, where the first
// account on a package makes its plan, by the same code its name gives,
// and the others go on it.
func (b *backup) packageWarnings() {
	if len(b.packages) == 0 {
		return
	}
	user := b.username()
	if b.morePackages {
		b.warn("", "%s sold more than %d packages; the first %d are listed", user, maxPackages, maxPackages)
	}
	listed := false
	for _, p := range b.packages {
		name := oneLine(p.name, 100)
		switch {
		case planCode(name) == "":
			b.warn("", "The package %q has no name a plan can have, so it isn't listed", p.name)
			continue
		case p.conf == nil:
			b.warn("", "The backup has no settings of the package %s, so it isn't listed", name)
			continue
		}
		var limits []string
		for _, l := range packageLimits {
			if n, ok := Limit(p.conf[l.key]); ok {
				limits = append(limits, fmt.Sprintf("%d %s", n, l.what))
			}
		}
		if on(p.conf["ssh"]) {
			limits = append(limits, "shell access")
		}
		if len(limits) == 0 {
			b.warn("", "%s sold the package %s, without limits", user, name)
		} else {
			b.warn("", "%s sold the package %s, with %s", user, name, andList(limits))
		}
		listed = true
	}
	if listed {
		b.warn("", "The packages %s sold come over as plans with the accounts on them, each migrated from its own backup under the reseller here: "+
			"the first account on a package brings its plan, which the others go on", user)
	}
}

// resellerWarnings say what of a reseller, and of the reseller an account
// was created by, doesn't come over with the account.
func (b *backup) resellerWarnings() {
	user := b.username()
	if b.isReseller() {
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
	if c := strings.TrimSpace(b.user["creator"]); source.ValidUser(c) && c != "admin" && strings.EqualFold(b.user["usertype"], "user") {
		b.warn("", "%s was created by the reseller %s on the old server; choose the reseller here the migration puts it under to keep it and its plan with that reseller", user, c)
	}
}

// databaseItems adds the databases with a dump in the backup, and their
// users, and returns the names of those that came over.
func (b *backup) databaseItems(items *[]capabilities.ArchiveItem, keep keeper) []string {
	var names []string
	type agg struct {
		item  *capabilities.DatabaseUserItem
		hash  string
		hosts map[string]bool
	}
	users := map[string]*agg{}
	var order []string
	for _, db := range b.databases {
		key := source.Key(capabilities.ItemDatabase, db.name)
		item := &capabilities.DatabaseItem{Engine: b.engine, Name: db.name, Charset: db.conf.Charset}
		// A character set no engine names is left to the engine's default
		// rather than losing the database with it.
		if item.Charset != "" && item.Validate() != nil {
			if bare := (capabilities.DatabaseItem{Engine: b.engine, Name: db.name}); bare.Validate() == nil {
				b.warn(key, "%s has the character set %q, which isn't one an engine names, so it gets the engine's default", db.name, item.Charset)
				item.Charset = ""
			}
		}
		it := capabilities.ArchiveItem{Type: capabilities.ItemDatabase, Key: key, Title: db.name, Database: item,
			Data: []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL,
				Engine: b.engine, SizeBytes: db.size}}}
		if !keep(items, it) {
			continue
		}
		names = append(names, db.name)
		var hosts []string
		for _, h := range db.conf.Hosts {
			if validHost(b.engine, h) {
				hosts = append(hosts, h)
			} else {
				b.warn(key, "%s's users connected from %q, which isn't an address, a name or a pattern, so it isn't among the places they connect from here", db.name, h)
			}
		}
		if len(hosts) == 0 {
			hosts = []string{"localhost"}
		}
		for _, u := range db.conf.Users {
			a := users[u.Name]
			if a == nil {
				a = &agg{item: &capabilities.DatabaseUserItem{Engine: b.engine, Username: u.Name}, hosts: map[string]bool{}}
				users[u.Name] = a
				order = append(order, u.Name)
			}
			for _, h := range hosts {
				if !a.hosts[h] {
					a.hosts[h] = true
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

// validHost reports whether a database user may connect from h, as items
// name where users connect from.
func validHost(engine, h string) bool {
	return (&capabilities.DatabaseUserItem{Engine: engine, Username: "user", Hosts: []string{h}}).Validate() == nil
}

// siteItem adds a site, with what it runs on, its database and its
// domain's certificate, and reports whether it came over.
func (b *backup) siteItem(s site, sites []site, dbs []string, certs map[string]Certificate, items *[]capabilities.ArchiveItem, keep keeper, reports map[string]htaccess.Result) bool {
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
		what, answer, it := r, "answers", "it"
		if slices.Contains(s.aliases, "www."+r) {
			what, answer, it = r+" and www."+r, "answer", "they"
		}
		b.warn(s.key, "%s redirected to %s on the old server, and %s with the site here; add the redirect to the site if %s should still redirect",
			what, s.domain, answer, it)
	}
	if len(s.dropped) > 0 {
		b.warn(s.key, "%s answered on %d other names on the old server, and a site here answers on %d at most, its own among them, so these don't come over with it: %s; "+
			"add them to another site here to keep them answering", s.domain, len(s.aliases)+len(s.dropped), maxSiteNames, someOf(s.dropped))
	}
	if extra := s.of.subs[len(subdomainSites(s.of)):]; s.main && len(extra) > 0 {
		names := make([]string, len(extra))
		for i, sub := range extra {
			names[i] = sub + "." + s.domain
		}
		b.warn(s.key, "%s has %d subdomains, and a domain's copy leaves out the directories of %d at most, so these come over among its files in public_html "+
			"rather than as sites of their own: %s", s.domain, len(s.of.subs), maxSubdomainSites, someOf(names))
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
				b.warn(s.key, "%s: %s sets %q for PHP, which PHP-FPM doesn't read there; set it in the site's PHP settings", s.domain, l.File, l.Value)
			}
		}
	}
	// The domain's certificate, when it is for the site's name, as a
	// wildcard one is for the domain's subdomains.
	if c, ok := certs[s.of.name]; ok && c.covers(s.domain) {
		it.Site.Certificate = source.Key(capabilities.ItemCertificate, s.of.name)
	}
	return keep(items, it)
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

// catchAllOf is where a domain's catch-all sends mail to addresses it has
// no mailbox for: the first address among where it went, warning of what
// else it did, which doesn't come over.
func (b *backup) catchAllOf(d *domain) string {
	key := source.Key(capabilities.ItemMailDomain, d.name)
	catchAll := ""
	for _, a := range d.aliases {
		if a.Name != "*" {
			continue
		}
		for _, to := range a.To {
			addr, ok := address(to, d.name)
			switch {
			case ok && catchAll == "":
				catchAll = addr
			case ok && addr != catchAll:
				b.warn(key, "%s's catch-all went on to %s too; here it goes to %s alone", d.name, addr, catchAll)
			case ok:
			case to == ":blackhole:":
				b.warn(key, "%s dropped mail to addresses it has no mailbox for; here that mail is refused", d.name)
			case to == ":fail:":
				// Refused there, as it is here.
			default:
				b.warn(key, "%s's catch-all went on to %q, which isn't an address, so that doesn't come over, and here mail to addresses it has no mailbox for "+
					"goes only where the catch-all's addresses say, or is refused", d.name, oneLine(to, 200))
			}
		}
	}
	return catchAll
}

// mailItems adds each domain that has mail: its mailboxes, the account's
// own at its main domain, forwarders, catch-all and automatic replies.
func (b *backup) mailItems(items *[]capabilities.ArchiveItem, keep keeper) {
	system, hasSystem := b.systemMailbox()
	for _, d := range b.domains {
		var forwarders []Alias
		for _, a := range d.aliases {
			if a.Name != "*" {
				forwarders = append(forwarders, a)
			}
		}
		catchAll := b.catchAllOf(d)
		own := hasSystem && strings.HasSuffix(system, "@"+d.name)
		if len(d.mailboxes) == 0 && len(forwarders) == 0 && catchAll == "" && !own {
			continue
		}
		mdKey := source.Key(capabilities.ItemMailDomain, d.name)
		if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailDomain, Key: mdKey, Title: d.name,
			MailDomain: &capabilities.MailDomainItem{Domain: d.name, CatchAll: catchAll}}) {
			b.pointerMailWarning(d, mdKey)
		}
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
				b.warn(key, "%s is the account's own mailbox, whose mail comes out of the archive of the account's home, empty if that has no Maildir; "+
					"it signed in with the account's password on the old server, which the backup doesn't keep, so its owner sets a new one", system)
			}
		}
		for _, a := range forwarders {
			addr := a.Name + "@" + d.name
			key := source.Key(capabilities.ItemMailAlias, addr)
			var dests []string
			seen := map[string]bool{}
			for _, to := range a.To {
				dest, ok := address(to, d.name)
				switch {
				case ok && dest != addr && !seen[dest]:
					seen[dest] = true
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

// pointerMailWarning says that a domain's pointers, whose mail went to the
// domain's addresses on the old server, as DirectAdmin links a pointer's
// mail settings to its domain's, get no mail here.
func (b *backup) pointerMailWarning(d *domain, key string) {
	var names []string
	for _, p := range d.pointers {
		if !slices.ContainsFunc(b.domains, func(o *domain) bool { return o.name == p.Domain }) {
			names = append(names, p.Domain)
		}
	}
	if len(names) == 0 {
		return
	}
	b.warn(key, "Mail to %s, pointers of %s, went to %s's addresses on the old server; here they get no mail of their own, so once their zones point here "+
		"their mail is refused: make each a mail domain whose addresses forward to %s's to keep it", someOf(names), d.name, d.name, d.name)
}

// replyItems adds the automatic replies of a domain's mailboxes: its
// autoresponders, and its vacation messages with when they reply.
func (b *backup) replyItems(d *domain, boxes map[string]bool, items *[]capabilities.ArchiveItem, keep keeper) {
	replies := map[string]bool{}
	add := func(u UserValues, vacation bool) {
		addr := u.User + "@" + d.name
		key := source.Key(capabilities.ItemAutoresponder, addr)
		if !boxes[u.User] {
			b.warn(key, "%s replies automatically, and has no mailbox that comes over, so its reply doesn't come over", addr)
			return
		}
		if replies[key] {
			b.warn(key, "%s has an autoresponder and a vacation message; the autoresponder comes over", addr)
			return
		}
		msg := replyFile(d, u.User)
		data, read := b.files[msg]
		switch e := b.entries[msg]; {
		case !read && b.file(msg) && e.Size > maxReply:
			b.warn(key, "%s's automatic reply is larger than the %d KiB a scan reads of one, so it doesn't come over", addr, maxReply>>10)
			return
		case !read && b.file(msg):
			b.warn(key, "%s's automatic reply wasn't read, as the scan had read all it reads of the backup, so it doesn't come over", addr)
			return
		}
		subject, body := ParseReply(data)
		body = prose(body)
		if strings.TrimSpace(body) == "" {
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
		replies[key] = keep(items, capabilities.ArchiveItem{Type: capabilities.ItemAutoresponder, Key: key, Title: addr, Autoresponder: ar})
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
			data, ok := b.files[zoneFile(d, name)]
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

// cronItems adds the account's cron jobs, each with the site, of those
// that came over, that it runs (jobSite). A job comes over with its site,
// so the plan says of one with none that it doesn't come over.
func (b *backup) cronItems(sites []site, kept map[string]bool, items *[]capabilities.ArchiveItem, keep keeper) {
	user := b.username()
	jobs, warnings := source.ParseCrontab(Crontab(b.files[crontabConf]))
	for _, w := range warnings {
		b.warn("", "%s's crontab: %s", user, w)
	}
	home := "/home/" + user
	places := b.sitePlaces(sites, kept)
	for i, j := range jobs {
		key := source.Key(capabilities.ItemCronJob, user+"-"+strconv.Itoa(i+1))
		site, inHome := jobSite(j.Command, home, places, sites, kept)
		it := capabilities.ArchiveItem{Type: capabilities.ItemCronJob, Key: key, Title: j.Schedule + " " + oneLine(j.Command, 80),
			CronJob: &capabilities.CronJobItem{Schedule: j.Schedule, Command: j.Command, Site: site}}
		switch {
		case !keep(items, it):
		case site == "":
			b.warn(key, "The job at %s names neither the files nor an address of a site that comes over, so it doesn't come over: "+
				"a scheduled job comes over with the site it runs. Set it up again by hand", j.Schedule)
		case inHome:
			b.warn(key, "The job at %s names paths under %s/, which are laid out differently here; check its command once it is imported", j.Schedule, home)
		}
	}
}

// jobSite is the key of the site of places whose files a command names,
// the deepest when one's are within another's, as a subdomain's are
// within its domain's: by their path from the root, from the home as ~ or
// $HOME has it, or from the home itself, where cron runs a job. A command
// that names none may fetch a page of its site, as one that runs
// WordPress's cron over HTTP does, by an address of a site of sites that
// came over. inHome says the command names the home or what is in it,
// which is laid out differently here.
func jobSite(cmd, home string, places []sitePlace, sites []site, kept map[string]bool) (key string, inHome bool) {
	inHome = slices.ContainsFunc([]string{home, "~", "$HOME", "${HOME}"}, func(h string) bool { return namesPath(cmd, h) })
	longest := 0
	for _, p := range places {
		for _, from := range []string{home + "/", "~/", "$HOME/", "${HOME}/", ""} {
			if len(p.dir) > longest && namesPath(cmd, from+p.dir) {
				key, longest, inHome = p.key, len(p.dir), true
			}
		}
	}
	if key != "" {
		return key, inHome
	}
	lower := strings.ToLower(cmd)
	for _, s := range sites {
		if kept[s.key] && slices.ContainsFunc(append([]string{s.domain}, s.aliases...), func(n string) bool { return fetches(lower, strings.ToLower(n)) }) {
			return s.key, inHome
		}
	}
	return "", inHome
}

// fetches reports whether a command, in lower case, names a page of a
// domain over HTTP: its address followed by its end, a port, a path, a
// query or what ends a word in a command.
func fetches(cmd, domain string) bool {
	for _, scheme := range []string{"http://", "https://"} {
		for rest := cmd; ; {
			i := strings.Index(rest, scheme+domain)
			if i < 0 {
				break
			}
			rest = rest[i+len(scheme)+len(domain):]
			if rest == "" || strings.IndexByte("/:?#'\" \t;&|)", rest[0]) >= 0 {
				return true
			}
		}
	}
	return false
}

// sitePlace is a directory of the home that holds a site's files.
type sitePlace struct{ dir, key string }

// sitePlaces are the directories of the home that hold the files of the
// sites that came over: each site's own, and those DirectAdmin links to
// them, a domain's private_html leading to its public_html and the home's
// public_html to the main domain's.
func (b *backup) sitePlaces(sites []site, kept map[string]bool) []sitePlace {
	main := b.mainDomain()
	var out []sitePlace
	for _, s := range sites {
		if !kept[s.key] {
			continue
		}
		out = append(out, sitePlace{s.dir, s.key})
		rest, ok := strings.CutPrefix(s.docroot, "domains/"+s.of.name+"/public_html")
		if !ok || rest != "" && rest[0] != '/' {
			continue
		}
		out = append(out, sitePlace{"domains/" + s.of.name + "/private_html" + rest, s.key})
		if s.of == main {
			out = append(out, sitePlace{"public_html" + rest, s.key})
		}
	}
	return out
}

// namesPath reports whether a command names a path, or something within
// it: the path, not one that only starts with the same letters.
func namesPath(cmd, p string) bool {
	for i := 0; i < len(cmd); {
		j := strings.Index(cmd[i:], p)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(p)
		if (start == 0 || !pathByte(cmd[start-1])) && (end == len(cmd) || cmd[end] == '/' || !pathByte(cmd[end])) {
			return true
		}
		i = start + 1
	}
	return false
}

// pathByte reports whether c can be part of a path's name, as what ends
// one in a command, such as a space, a quote or a semicolon, can't.
func pathByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._-~+@%/", c) >= 0
}

// ftpItems adds the FTP users of the account's domains as SFTP users, but
// for the account's own login, which is the account here. Each is kept to
// the folder here that holds the files it was kept to: the account's whole
// folder for the whole home, the folder of a site's files for what is in a
// site's, as folders names them, and for a directory that held sites'
// directories, such as domains, the folder that holds their folders.
func (b *backup) ftpItems(sites []site, folders map[string]string, items *[]capabilities.ArchiveItem, keep keeper) {
	user := b.username()
	home := "/home/" + user
	logins := map[string]bool{}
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
				b.warn("", "The FTP user %q is kept to %q, outside %s's files, so it doesn't come over", u.Login, u.Path, user)
				continue
			}
			folder, in, below, holds := rel, (*site)(nil), []*site(nil), false
			if rel != "" {
				var f string
				f, in, below = b.folderOf(rel, sites, folders)
				switch {
				case in != nil:
					folder = f
				case len(below) > 0:
					folder, holds = holding(below, folders)
					if !holds {
						folder = rel
					}
				}
			}
			key := source.Key(capabilities.ItemSFTPUser, u.Login)
			if !keep(items, capabilities.ArchiveItem{Type: capabilities.ItemSFTPUser, Key: key, Title: u.Login,
				SFTPUser: &capabilities.SFTPUserItem{Username: u.Login, Home: folder}}) {
				continue
			}
			// SFTP users sign in after their account's name, which is the
			// user's here unless the migration names the account otherwise.
			slug := strings.ToLower(user)
			login := slug + "-" + sftpName(slug, u.Login, logins)
			password := "with the same password"
			if _, err := source.PasswordHash(u.Hash); err != nil {
				password = "without a password until one is set, as its password hash isn't one Racksail knows"
			}
			const lead = "%s used FTP, which Racksail doesn't serve: it comes over as an SFTP user, %s, that signs in as %s rather than %s, " +
				"as SFTP users here sign in after their account's name, and is "
			// where names the folders the files of sites go to, by the names
			// the sites get.
			where := func(list []*site) string {
				out := make([]string, len(list))
				for i, s := range list {
					out[i] = folders[s.key] + " for " + s.domain
				}
				return someOf(out)
			}
			switch {
			case rel == "":
				b.warn(key, lead+"kept to the account's whole folder, as it was kept to the whole home", u.Login, password, login, u.Login)
			case in != nil && len(below) > 0:
				b.warn(key, lead+"kept to %s, where %s's files go when the site is imported under the name %s, while the sites whose directories were "+
					"within %s, which it was kept to, bring their files to folders of their own, which it doesn't reach: %s; check the folders once the sites are imported",
					u.Login, password, login, u.Login, folder, in.domain, folderName(folders[in.key]), u.Path, where(below))
			case in != nil:
				b.warn(key, lead+"kept to %s, where %s's files go when the site is imported under the name %s; check the folder once it is imported",
					u.Login, password, login, u.Login, folder, in.domain, folderName(folders[in.key]))
			case holds && len(below) == 1:
				b.warn(key, lead+"kept to %s, where %s's files go when the site is imported under the name %s, as those are what comes over of %s, "+
					"which it was kept to; check the folder once it is imported",
					u.Login, password, login, u.Login, folder, below[0].domain, folderName(folders[below[0].key]), u.Path)
			case holds:
				b.warn(key, lead+"kept to %s, which holds the folders the sites whose directories were within %s, which it was kept to, bring their files to: "+
					"%s; check the folders once the sites are imported",
					u.Login, password, login, u.Login, folder, u.Path, where(below))
			case len(below) > 0:
				b.warn(key, lead+"kept to %s in the account's folder, which starts empty, as the sites whose directories were within %s, which it was kept to, "+
					"bring their files to folders of their own, and no folder holds those alone: %s; give it one of them once the sites are imported "+
					"if it should reach their files",
					u.Login, password, login, u.Login, folder, u.Path, where(below))
			default:
				b.warn(key, lead+"kept to %s in the account's folder, which starts empty, as the files it was kept to don't come over",
					u.Login, password, login, u.Login, folder)
			}
		}
	}
}

// folderName is the name of the site whose files a folder of folders
// holds.
func folderName(folder string) string {
	return strings.TrimSuffix(strings.TrimPrefix(folder, "sites/"), "/files")
}

// folderOf is the folder here, within the account's, that holds what was
// at rel in the old home, and the site whose files those are; none when
// they don't come over. The home's public_html leads to the main domain's,
// as DirectAdmin links it. below are the sites whose directories were
// within rel, whose files go to folders of their own.
func (b *backup) folderOf(rel string, sites []site, folders map[string]string) (folder string, in *site, below []*site) {
	if main := b.mainDomain(); main != nil && (rel == "public_html" || strings.HasPrefix(rel, "public_html/")) {
		rel = "domains/" + main.name + "/" + rel
	}
	for i, s := range sites {
		switch {
		case folders[s.key] == "":
		// The deepest site, as a subdomain's is within its domain's.
		case rel == s.dir || strings.HasPrefix(rel, s.dir+"/"):
			if in == nil || len(s.dir) > len(in.dir) {
				in = &sites[i]
			}
		case strings.HasPrefix(s.dir, rel+"/"):
			below = append(below, &sites[i])
		}
	}
	if in == nil {
		return "", nil, below
	}
	within := strings.TrimPrefix(strings.TrimPrefix(rel, in.dir), "/")
	for _, skip := range in.skip {
		if within == skip || strings.HasPrefix(within, skip+"/") {
			return "", nil, below
		}
	}
	return path.Join(folders[in.key], within), in, below
}

// holding is the deepest folder here that holds the folders of sites,
// when it holds no other site's, so that a user kept to it reaches no
// files it couldn't before.
func holding(sites []*site, folders map[string]string) (string, bool) {
	common := folders[sites[0].key]
	for _, s := range sites[1:] {
		f := folders[s.key]
		for common != "" && f != common && !strings.HasPrefix(f, common+"/") {
			if common = path.Dir(common); common == "." {
				common = ""
			}
		}
	}
	if common == "" {
		return "", false
	}
	mine := map[string]bool{}
	for _, s := range sites {
		mine[s.key] = true
	}
	for key, f := range folders {
		if !mine[key] && (f == common || strings.HasPrefix(f, common+"/")) {
			return "", false
		}
	}
	return common, true
}

// siteFolders are the folders here, within the account's, that hold the
// files of the sites among items, by their keys: sites/<name>/files, by
// the name the web module gives each site it imports, in order.
func siteFolders(items []capabilities.ArchiveItem) map[string]string {
	out := map[string]string{}
	taken := map[string]bool{}
	for _, it := range items {
		if it.Type == capabilities.ItemSite && it.Site != nil {
			out[it.Key] = "sites/" + siteName(it.Site.Domain, taken) + "/files"
		}
	}
	return out
}

var nonName = lazyregexp.New(`[^a-z0-9-]+`)

// siteName is the name the web module gives a site it imports for a
// domain: the domain's first label but www, made unique among those taken.
// The web module's tests check its names against the same cases as this
// package's, so the two can't drift apart.
func siteName(domain string, taken map[string]bool) string {
	base := strings.TrimPrefix(strings.ToLower(domain), "www.")
	if i := strings.IndexByte(base, '.'); i > 0 {
		base = base[:i]
	}
	base = strings.Trim(nonName.ReplaceAllString(base, "-"), "-")
	if base == "" || base[0] < 'a' || base[0] > 'z' {
		base = "site-" + base
	}
	if len(base) > 28 {
		base = strings.TrimRight(base[:28], "-")
	}
	name := base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	taken[name] = true
	return name
}

var nonLogin = lazyregexp.New(`[^a-z0-9_-]+`)

// sftpName is the name the files module gives an SFTP user it imports for
// an FTP login into the account of a slug, which signs in after the slug
// and a dash: the login before its @, without the slug in front, in the
// characters a login takes, up to 15 of them, made unique among those
// taken with a number. The files module's tests check its
// names against the same cases as this package's.
func sftpName(slug, login string, taken map[string]bool) string {
	own := strings.ToLower(login)
	own = strings.TrimPrefix(own, slug+"-")
	own = strings.TrimPrefix(own, slug+"_")
	if at := strings.IndexByte(own, '@'); at > 0 {
		own = own[:at]
	}
	own = strings.Trim(nonLogin.ReplaceAllString(own, "-"), "-_")
	if len(own) > 15 {
		own = strings.Trim(own[:15], "-_")
	}
	if own == "" || own == "shell" {
		own = "user"
	}
	name := own
	for i := 2; taken[name]; i++ {
		suffix := strconv.Itoa(i)
		name = strings.TrimRight(own[:min(len(own), 15-len(suffix))], "-_") + suffix
	}
	taken[name] = true
	return name
}
