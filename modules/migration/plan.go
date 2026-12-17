package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// chosenAccount is an account of the source that comes over.
type chosenAccount struct {
	source string
	slug   string
	email  string
	plan   string
	items  []capabilities.ArchiveItem
}

// chosen is what of a source comes over: its accounts with their items,
// and the source's own items they need, such as their plans.
type chosen struct {
	accounts []chosenAccount
	// plans are the source's plans the accounts are on that come over as
	// copies, rather than going on plans here.
	plans  []capabilities.ArchiveItem
	server []capabilities.ArchiveItem
}

// slugOf is the name an account of the source gets here.
func slugOf(spec MigrationSpec, name string) (string, bool) {
	for _, a := range spec.Selection.Accounts {
		if a.Source == name {
			if a.Skip {
				return "", false
			}
			if a.Slug != "" {
				return a.Slug, true
			}
		}
	}
	return slugFor(name), true
}

// choose is what of the inventory comes over as the selection says.
func choose(spec MigrationSpec, inv *hooks.ImportInventory) chosen {
	var out chosen
	if inv == nil {
		return out
	}
	skip := map[string]bool{}
	for _, k := range spec.Selection.Skip {
		skip[k] = true
	}
	plans := map[string]bool{}
	for _, a := range inv.Accounts {
		slug, ok := slugOf(spec, a.Account.Slug)
		if !ok {
			continue
		}
		c := chosenAccount{source: a.Account.Slug, slug: slug, email: a.Account.Email, plan: a.Account.Plan}
		for _, it := range a.Items {
			if !skip[it.Key] {
				c.items = append(c.items, it)
			}
		}
		if c.plan != "" && spec.Selection.Plans[c.plan] == "" {
			plans[c.plan] = true
		}
		out.accounts = append(out.accounts, c)
	}
	for _, it := range inv.Items {
		switch {
		case skip[it.Key]:
		case it.Type == capabilities.ItemPlan:
			if plans[it.Key] {
				out.plans = append(out.plans, it)
			}
		default:
			out.server = append(out.server, it)
		}
	}
	return out
}

// allItems are every item that comes over, the server's and the accounts'.
func (c chosen) allItems() []capabilities.ArchiveItem {
	out := slices.Concat(c.plans, c.server)
	for _, a := range c.accounts {
		out = append(out, a.items...)
	}
	return out
}

// copiedPlans are the source's plans that come over as copies, each with
// the plan features the items of the chosen accounts on it need here, as
// the importers say, such as scheduled jobs for their cron jobs: the
// source let those accounts have them.
func (c chosen) copiedPlans(archives map[string]capabilities.AccountArchive) []capabilities.ArchiveItem {
	out := make([]capabilities.ArchiveItem, 0, len(c.plans))
	for _, it := range c.plans {
		if it.Plan == nil {
			out = append(out, it)
			continue
		}
		var items []capabilities.ArchiveItem
		for _, a := range c.accounts {
			if a.plan == it.Key {
				items = append(items, a.items...)
			}
		}
		p := *it.Plan
		p.Features = slices.Clone(p.Features)
		for _, id := range slices.Sorted(maps.Keys(archives)) {
			checker, ok := archives[id].(capabilities.ArchivePlanChecker)
			if !ok {
				continue
			}
			for _, f := range checker.PlanFeatures(items) {
				if !slices.Contains(p.Features, f) {
					p.Features = append(p.Features, f)
				}
			}
		}
		it.Plan = &p
		out = append(out, it)
	}
	return out
}

// accountOf returns the source's account an item belongs to.
func (c chosen) accountOf(key string) string {
	for _, a := range c.accounts {
		for _, it := range a.items {
			if it.Key == key {
				return a.source
			}
		}
	}
	return ""
}

// providers are the modules that import each item type, by module id,
// with whether they are on.
type providers struct {
	on    map[string]capabilities.AccountArchive
	every map[string]capabilities.AccountArchive
}

func archiveProviders(caps *capabilities.Registry) providers {
	p := providers{on: map[string]capabilities.AccountArchive{}, every: map[string]capabilities.AccountArchive{}}
	if caps == nil {
		return p
	}
	for _, a := range capabilities.Archive.All(caps) {
		p.on[a.Module] = a.Impl
	}
	for _, a := range capabilities.Archive.Every(caps) {
		p.every[a.Module] = a.Impl
	}
	return p
}

// imports reports whether a module of this server, on or off, imports items
// of a type, so an import brings them: the source's pools come over with
// the copies instead, and what nothing imports stays behind.
func (p providers) imports(t capabilities.ItemType) bool {
	id, _ := p.moduleFor(t)
	return id != ""
}

// keeperFor is the module that keeps what items of a type become, and
// whether it is on: the one that imports them, or for the source's pools,
// which no import makes, the one that takes their disks in.
func (p providers) keeperFor(caps *capabilities.Registry, t capabilities.ItemType) (string, bool) {
	if t != capabilities.ItemPool || caps == nil {
		return p.moduleFor(t)
	}
	if on := capabilities.Storage.All(caps); len(on) > 0 {
		return on[0].Module, true
	}
	if every := capabilities.Storage.Every(caps); len(every) > 0 {
		return every[0].Module, false
	}
	return "", false
}

// moduleFor is the module that imports items of a type.
func (p providers) moduleFor(t capabilities.ItemType) (string, bool) {
	for _, id := range slices.Sorted(maps.Keys(p.every)) {
		if slices.Contains(p.every[id].Types(), t) {
			_, on := p.on[id]
			return id, on
		}
	}
	return "", false
}

// computePlan works out the plan of a migration from what its last scan
// found and what is on this server: what comes over and where, and what
// to know first. It reads and changes nothing else.
func computePlan(ctx context.Context, rd store.Reader, caps *capabilities.Registry, mig *store.Object[MigrationSpec, MigrationStatus]) (*Plan, error) {
	inv := mig.Status.Inventory
	if inv == nil {
		return nil, nil
	}
	plan := &Plan{Items: map[string]int{}}
	warn := func(w Warning) {
		if w.Severity == "" {
			w.Severity = SeverityWarning
		}
		plan.Warnings = append(plan.Warnings, w)
		if w.Severity == SeverityBlocking {
			plan.Blocked = true
		}
	}
	for _, w := range inv.Warnings {
		warn(Warning{Code: "source", Item: w.Item, Message: w.Message, Params: map[string]string{"message": w.Message}})
	}
	c := choose(mig.Spec, inv)
	chosenKeys := map[string]string{}
	for _, it := range c.allItems() {
		chosenKeys[it.Key] = it.Title
	}
	for _, u := range mig.Status.Unsupported {
		title, ok := chosenKeys[u.Item]
		if !ok {
			continue
		}
		// The screens put the reason in words from why, with what it
		// names, and fall back to reason, in English.
		params := map[string]string{"item": title, "data": u.Data, "method": u.Method, "reason": u.Reason, "why": u.Why}
		for k, v := range u.Params {
			if _, taken := params[k]; !taken {
				params[k] = v
			}
		}
		warn(Warning{Code: "transfer_unsupported", Item: u.Item, Account: c.accountOf(u.Item), Params: params,
			Message: fmt.Sprintf("The %s of %s can't be copied here by %s, so it stays behind: %s", u.Data, title, u.Method, u.Reason)})
	}
	imported := map[string]store.ID{}
	for _, rec := range mig.Status.Imports {
		if rec.State == "rolled_back" {
			continue
		}
		maps.Copy(imported, rec.Accounts)
	}
	slugs := map[string]string{}
	for _, a := range inv.Accounts {
		slug, ok := slugOf(mig.Spec, a.Account.Slug)
		ap := AccountPlan{Source: a.Account.Slug, Slug: slug, Skip: !ok, Plan: a.Account.Plan, Account: imported[a.Account.Slug]}
		if ok {
			ca := c.accounts[slices.IndexFunc(c.accounts, func(x chosenAccount) bool { return x.source == a.Account.Slug })]
			for _, it := range ca.items {
				ap.Items++
				for _, d := range it.Data {
					ap.SizeBytes += d.SizeBytes
				}
			}
			params := map[string]string{"account": a.Account.Slug, "slug": slug}
			if ca.email != "" && ap.Account == "" {
				if taken, err := usernameTaken(ctx, rd, slug); err != nil {
					return nil, err
				} else if taken {
					warn(Warning{Code: "owner_taken", Account: a.Account.Slug, Params: params,
						Message: fmt.Sprintf("A user called %s is on this server already, so %s comes over without a user for its owner", slug, a.Account.Slug)})
				} else {
					ap.Owner = ca.email
				}
			}
			switch {
			case ap.Account != "":
			case !slugPattern.MatchString(slug) || slices.Contains(reservedSlug, slug):
				warn(Warning{Code: "account_name", Severity: SeverityBlocking, Account: a.Account.Slug, Params: params,
					Message: fmt.Sprintf("%s needs a name here: 3 to 16 lowercase letters and digits, starting with a letter", a.Account.Slug)})
			case slugs[slug] != "":
				warn(Warning{Code: "account_twice", Severity: SeverityBlocking, Account: a.Account.Slug, Params: map[string]string{"account": a.Account.Slug, "slug": slug, "other": slugs[slug]},
					Message: fmt.Sprintf("%s and %s would both be called %s here", slugs[slug], a.Account.Slug, slug)})
			default:
				if taken, err := slugTaken(ctx, rd, slug); err != nil {
					return nil, err
				} else if taken {
					warn(Warning{Code: "account_taken", Severity: SeverityBlocking, Account: a.Account.Slug, Params: params,
						Message: fmt.Sprintf("An account called %s is on this server already; give %s another name", slug, a.Account.Slug)})
				}
			}
			slugs[slug] = a.Account.Slug
		}
		plan.Accounts = append(plan.Accounts, ap)
	}
	for _, p := range c.plans {
		plan.Plans = append(plan.Plans, p.Key)
	}
	provs := archiveProviders(caps)
	for _, it := range c.server {
		if provs.imports(it.Type) {
			plan.Server = append(plan.Server, it.Key)
		}
	}
	needs := map[string]*ModuleNeed{}
	missing := map[capabilities.ItemType]bool{}
	for _, it := range c.allItems() {
		plan.Items[string(it.Type)]++
		for _, d := range it.Data {
			plan.SizeBytes += d.SizeBytes
		}
		id, on := provs.keeperFor(caps, it.Type)
		if id == "" {
			missing[it.Type] = true
			continue
		}
		n := needs[id]
		if n == nil {
			n = &ModuleNeed{ID: id, On: on}
			needs[id] = n
		}
		if !slices.Contains(n.Types, string(it.Type)) {
			n.Types = append(n.Types, string(it.Type))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(needs)) {
		n := needs[id]
		slices.Sort(n.Types)
		plan.Modules = append(plan.Modules, *n)
		if !n.On {
			warn(Warning{Code: "module_off", Params: map[string]string{"module": id, "types": strings.Join(n.Types, ", ")},
				Message: fmt.Sprintf("The %s module is off; turn it on before importing, or its items stay behind", id)})
		}
	}
	for _, t := range slices.Sorted(maps.Keys(missing)) {
		warn(Warning{Code: "no_importer", Severity: SeverityInfo, Params: map[string]string{"type": string(t)},
			Message: fmt.Sprintf("Nothing on this server imports %s items yet, so they stay behind", t)})
	}
	// What the importers would leave out for what the items say, such as
	// a scheduled job whose command needs a shell, which the import would
	// otherwise only say once it is done.
	for _, id := range slices.Sorted(maps.Keys(provs.every)) {
		checker, ok := provs.every[id].(capabilities.ArchiveItemChecker)
		if !ok {
			continue
		}
		for _, sk := range checker.CheckItems(c.allItems()) {
			title, chosen := chosenKeys[sk.Key]
			if !chosen {
				continue
			}
			warn(Warning{Code: "item_left_out", Item: sk.Key, Account: c.accountOf(sk.Key), Params: map[string]string{"item": title, "reason": sk.Reason},
				Message: fmt.Sprintf("%s doesn't come over: %s", title, sk.Reason)})
		}
	}
	// What the plans the accounts go on here hold back, such as cron jobs
	// on a plan without scheduled jobs, which the import would leave out.
	onPlans, err := accountPlans(ctx, rd, caps, provs, mig.Spec, inv.Source, c)
	if err != nil {
		return nil, err
	}
	for _, a := range c.accounts {
		p, ok := onPlans[a.source]
		if !ok {
			continue
		}
		for _, id := range slices.Sorted(maps.Keys(provs.every)) {
			checker, ok := provs.every[id].(capabilities.ArchivePlanChecker)
			if !ok {
				continue
			}
			for _, sk := range checker.CheckPlanItems(p, a.items) {
				title, chosen := chosenKeys[sk.Key]
				if !chosen {
					continue
				}
				warn(Warning{Code: "item_left_out", Item: sk.Key, Account: a.source, Params: map[string]string{"item": title, "reason": sk.Reason},
					Message: fmt.Sprintf("%s doesn't come over: %s", title, sk.Reason)})
			}
		}
	}
	// What the sites' .htaccess files came to: the sites that read them
	// run on the Apache-compatible stack, and those whose runtime doesn't
	// read them lose what only Apache does.
	for _, it := range c.allItems() {
		if it.Type != capabilities.ItemSite {
			continue
		}
		params := map[string]string{"site": it.Site.Domain, "runtime": it.Site.Runtime}
		switch {
		case it.Site.Htaccess:
			warn(Warning{Code: "htaccess_apache", Severity: SeverityInfo, Item: it.Key, Params: params,
				Message: fmt.Sprintf("%s runs on the Apache-compatible stack, since its .htaccess files say things only Apache does", it.Site.Domain)})
		case mig.Status.Htaccess[it.Key].Apache:
			warn(Warning{Code: "htaccess_unread", Item: it.Key, Params: params,
				Message: fmt.Sprintf("%s's .htaccess files say things only Apache does, which a %s site here doesn't read", it.Site.Domain, it.Site.Runtime)})
		}
		rep := mig.Status.Htaccess[it.Key]
		copied, byHand := sitePasswordFiles(rep)
		if len(copied) > 0 && it.Site.Htaccess {
			files := strings.Join(copied, ", ")
			p := map[string]string{"site": it.Site.Domain, "files": files}
			if caps != nil && capabilities.Files.Available(caps) {
				warn(Warning{Code: "htaccess_passwords", Severity: SeverityInfo, Item: it.Key, Params: p,
					Message: fmt.Sprintf("%s's password-protected directories read %s, which come over into the account's %s directory", it.Site.Domain, files, passwordsDir)})
			} else {
				warn(Warning{Code: "htaccess_passwords_off", Item: it.Key, Params: p,
					Message: fmt.Sprintf("%s's password-protected directories read %s, which only come over while the files module is on", it.Site.Domain, files)})
			}
		}
		for _, f := range byHand {
			p := map[string]string{"site": it.Site.Domain, "file": f.path}
			switch f.reason {
			case handOutside:
				if rep.Home == "" {
					warn(Warning{Code: "htaccess_password_unbound", Item: it.Key, Params: p,
						Message: fmt.Sprintf("%s's .htaccess files name the password file %s, which the source doesn't say the account may read, so it doesn't come over; copy it and set its path by hand",
							it.Site.Domain, f.path)})
					continue
				}
				p["home"] = rep.Home
				warn(Warning{Code: "htaccess_password_outside", Item: it.Key, Params: p,
					Message: fmt.Sprintf("%s's .htaccess files name the password file %s, which isn't within %s on the old server, so it doesn't come over; copy it and set its path by hand",
						it.Site.Domain, f.path, rep.Home)})
			case handLimit:
				p["max"] = strconv.Itoa(maxPasswordFiles)
				warn(Warning{Code: "htaccess_password_limit", Item: it.Key, Params: p,
					Message: fmt.Sprintf("%s's .htaccess files name more than %d password files, so %s doesn't come over; copy it and set its path by hand", it.Site.Domain, maxPasswordFiles, f.path)})
			default:
				warn(Warning{Code: "htaccess_password_by_hand", Item: it.Key, Params: p,
					Message: fmt.Sprintf("%s's .htaccess files name the password file %s by a path the old server's Apache resolves; copy it and set its path by hand", it.Site.Domain, f.path)})
			}
		}
	}
	// VMs' network cards that can't be had here as they were come over
	// behind NAT, as the VMs module imports them: an account's machine
	// reaches the network through NAT alone, and a card of the server's on
	// the local network needs an interface this server bridges.
	for _, a := range c.accounts {
		for _, it := range a.items {
			if it.Type == capabilities.ItemVM && it.VM != nil && slices.ContainsFunc(it.VM.Networks, func(n string) bool { return n != "nat" }) {
				warn(Warning{Code: "vm_account_nat", Severity: SeverityInfo, Item: it.Key, Account: a.source, Params: map[string]string{"vm": it.Title},
					Message: fmt.Sprintf("%s comes over behind NAT, since an account's machine reaches the network through NAT alone", it.Title)})
			}
		}
	}
	var bridged *bool
	for _, it := range c.server {
		if it.Type != capabilities.ItemVM || it.VM == nil || !slices.Contains(it.VM.Networks, "lan") {
			continue
		}
		if bridged == nil {
			ok, err := lanBridged(ctx, rd, caps)
			if err != nil {
				return nil, err
			}
			bridged = &ok
		}
		if !*bridged {
			warn(Warning{Code: "vm_lan_nat", Item: it.Key, Params: map[string]string{"vm": it.Title},
				Message: fmt.Sprintf("%s comes over behind NAT, since this server can't bridge onto its network until Racksail configures the interface it reaches it through; configure that interface in the network settings before importing to keep it on the local network", it.Title)})
		}
	}
	if len(c.accounts) == 0 && len(c.server) == 0 {
		warn(Warning{Code: "nothing_selected", Severity: SeverityBlocking, Message: "Nothing is chosen to come over"})
	}
	return plan, nil
}

// accountPlans is what the plan each chosen account goes on here gives it,
// worked out as the import puts the account there, against an overlay that
// writes nothing: the hosting module imports the plans that come over as
// copies, reusing a plan of the same code, and makes each account its
// customer on its plan, the one the selection names here or the copy, and
// hosting.plans reads that back. Accounts on no plan, and every account
// while the hosting module is off, are left out, as no plan holds them
// back.
func accountPlans(ctx context.Context, rd store.Reader, caps *capabilities.Registry, provs providers, spec MigrationSpec,
	src capabilities.ArchiveSource, c chosen) (map[string]capabilities.AccountPlan, error) {
	if caps == nil {
		return nil, nil
	}
	plans, err := capabilities.Plans.Get(caps)
	if err != nil {
		return nil, nil
	}
	hosting, on := providerOf(provs, capabilities.ItemPlan)
	if on == "" {
		return nil, nil
	}
	overlay := store.NewOverlay(rd, store.Kinds())
	ids := map[string]store.ID{}
	maps.Copy(ids, spec.Selection.Plans)
	if copies := c.copiedPlans(provs.every); len(copies) > 0 {
		out, err := hosting.Import(ctx, overlay, capabilities.ArchiveImport{Scope: planScopeOf(spec), Source: src, Items: copies})
		if err != nil {
			return nil, err
		}
		for _, ch := range out.Changes {
			overlayPut(overlay, ch)
		}
		maps.Copy(ids, out.IDs)
	}
	got := map[string]capabilities.AccountPlan{}
	for _, a := range c.accounts {
		if a.plan == "" || ids[a.plan] == "" {
			continue
		}
		acct := store.NewID(account.Kind.Info().Prefix)
		out, err := hosting.Import(ctx, overlay, capabilities.ArchiveImport{Scope: store.AccountScope(acct), Source: src, IDs: map[string]store.ID{a.plan: ids[a.plan]}})
		if err != nil {
			return nil, err
		}
		for _, ch := range out.Changes {
			overlayPut(overlay, ch)
		}
		p, has, err := plans.Plan(ctx, overlay, acct)
		if err != nil {
			return nil, err
		}
		if has {
			got[a.source] = p
		}
	}
	return got, nil
}

// planScopeOf is where the plans the accounts are on come over: at the
// reseller the accounts go to, or the server.
func planScopeOf(spec MigrationSpec) store.Scope {
	if r := spec.Selection.Reseller; r != "" {
		return store.ResellerScope(r)
	}
	return store.ServerScope()
}

// lanBridged reports whether a VM's card on the local network can be
// bridged onto this server's, as the network module tells; true when
// nothing here says otherwise.
func lanBridged(ctx context.Context, rd store.Reader, caps *capabilities.Registry) (bool, error) {
	if caps == nil {
		return true, nil
	}
	bridges, err := capabilities.Bridges.Get(caps)
	if err != nil {
		return true, nil
	}
	uplinks, ok := bridges.(capabilities.LANUplinks)
	if !ok {
		return true, nil
	}
	_, ok, err = uplinks.LANUplink(ctx, rd, "")
	return ok, err
}

// slugTaken reports whether an account here has a slug.
func slugTaken(ctx context.Context, rd store.Reader, slug string) (bool, error) {
	page, err := rd.List(ctx, store.Query{Kind: account.Kind.Name(), Index: map[string]string{"slug": slug}, Limit: 1})
	if err != nil {
		return false, err
	}
	return len(page.Items) > 0, nil
}

// safeName makes a name a file name of the staging directory: letters,
// digits, dots, dashes and underscores, with a hash of the name when it
// had anything else, so two names never share a file.
func safeName(s string) string {
	var b strings.Builder
	changed := false
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == '.' && i > 0:
			b.WriteRune(r)
		default:
			b.WriteByte('_')
			changed = true
		}
	}
	out := b.String()
	if changed || len(out) > 80 || out == "" {
		sum := sha256.Sum256([]byte(s))
		if len(out) > 60 {
			out = out[:60]
		}
		out += "-" + hex.EncodeToString(sum[:4])
	}
	return out
}

// serverItems is where the source's own items' data goes, beside its
// accounts'.
const serverItems = "_server"

// directoryData reports whether data of a format is copied as a directory:
// files and Maildirs are, dumps and certificates are single files.
func directoryData(f capabilities.ContentFormat) bool {
	return f == capabilities.FormatTar || f == capabilities.FormatMaildir
}

// dataPath is where an item's data is kept in the migration's staging
// directory, and whether it is a directory.
func dataPath(id store.ID, acct, item string, d capabilities.ItemData) (string, bool) {
	if acct == "" {
		acct = serverItems
	}
	base := path.Join(remote.StagingDir(id), safeName(acct), safeName(item), safeName(d.Name))
	if directoryData(d.Format) {
		return base, true
	}
	ext := map[capabilities.ContentFormat]string{capabilities.FormatSQL: ".sql", capabilities.FormatPEM: ".pem", capabilities.FormatZone: ".zone"}[d.Format]
	if ext == "" {
		ext = ".raw"
	}
	return base + ext, false
}
