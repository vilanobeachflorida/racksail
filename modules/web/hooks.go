package web

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// The module's hooks keep what sites need in the same change set as the
// sites: the runtimes they run on, installed on first use and removed when
// no site needs them, their previews, which go with them, and their DNS
// records where this server serves their zones.

// ErrZoneElsewhere is what a site hears when another account's DNS zone
// holds its domain.
var ErrZoneElsewhere = i18n.Define("web.zone_elsewhere", 403, "{domain} is in a DNS zone another account has on this server, so only that account can serve it.")

const hookOwner = "module:web"

// Hooks implements modules.HookProvider.
func (m *Module) Hooks(svc *servicesT) []hooks.Registration {
	m.setServices(svc)
	if err := declareConfigs(svc.Hooks); err != nil {
		m.log().Error("declaring the module's configuration hook points", "error", err)
	}
	modify := func(op string, fn func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(Site.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Web hosting", OnModify: fn,
		}
	}
	regs := []hooks.Registration{
		modify("create", m.siteNeeds),
		modify("update", m.siteNeeds),
		modify("delete", m.siteGone),
		modify(actionPush, m.pushedRelease),
		{
			Point: hooks.KindPoint(Site.Name(), "*", changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
			Security: true, Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Web hosting", OnValidate: m.checkNames,
		},
		{
			Point: hooks.KindPoint(Site.Name(), "*", changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Web hosting", OnValidate: m.checkPlan,
		},
		{
			Point: hooks.KindPoint(Site.Name(), "*", changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
			Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Web hosting", OnValidate: m.checkBuilder,
		},
	}
	regs = append(regs, m.runtimeHooks(svc)...)
	// The pages visitors see instead of a site, its error pages included,
	// wear the host's theme, so sites follow a change of it, where the
	// panel keeps themes.
	if svc.Kinds == nil {
		return regs
	}
	if _, ok := svc.Kinds.Get(themes.Kind.Name()); !ok {
		return regs
	}
	for _, op := range []string{"create", "update", "delete"} {
		regs = append(regs, hooks.Registration{
			Point: hooks.KindPoint(themes.Kind.Name(), op, changeset.StageApplied), Kind: hooks.Observe, Owner: hookOwner,
			Label: "Web hosting", OnObserve: m.themeChanged,
		})
	}
	return regs
}

// themeChanged has the sites whose pages wear a theme that changed
// reconciled again, so the pages their visitors see instead of them, and
// their error pages, wear it as it is now.
func (m *Module) themeChanged(ctx context.Context, c *hooks.Context) {
	svc := m.svc()
	if svc == nil || svc.Store == nil || svc.Modules == nil || c == nil || c.ChangeSet == nil {
		return
	}
	w := themeWearers{rd: svc.Store, resellers: map[store.ID]bool{}, accounts: map[store.ID]bool{}, own: map[store.ID]bool{}}
	for _, i := range c.Changes {
		if i < 0 || i >= len(c.ChangeSet.Changes) {
			continue
		}
		switch scope := c.ChangeSet.Changes[i].Scope; scope.Level {
		case store.ScopeServer:
			w.server = true
		case store.ScopeReseller:
			w.resellers[scope.ID] = true
		}
	}
	if !w.server && len(w.resellers) == 0 {
		return
	}
	err := eachSite(ctx, svc.Store, store.Query{}, func(s *store.Object[SiteSpec, SiteStatus]) {
		wears, err := w.wear(ctx, s.Scope.ID)
		if err != nil {
			// A site reconciled for nothing costs less than pages left in
			// a theme that changed.
			m.log().Warn("finding the theme a site's pages wear", "site", s.ID, "error", err)
			w.accounts[s.Scope.ID], wears = true, true
		}
		if wears {
			svc.Modules.Enqueue(s.ID, "the theme of its pages changed")
		}
	})
	if err != nil {
		m.log().Warn("finding the sites whose pages wear a theme", "error", err)
	}
}

// themeWearers works out whose sites wear the themes a change set changed,
// as hostLook picks a theme: a reseller's dresses its customers' sites
// alone, and the server's those of the accounts without a reseller or
// whose reseller has no theme of its own.
type themeWearers struct {
	rd store.Reader
	// server and resellers are whose themes changed.
	server    bool
	resellers map[store.ID]bool
	// accounts are whether each account's sites wear one of them, and own
	// whether each reseller has a theme of its own, as far as they were
	// read.
	accounts map[store.ID]bool
	own      map[store.ID]bool
}

// wear reports whether the sites of an account wear one of the themes that
// changed.
func (w *themeWearers) wear(ctx context.Context, acct store.ID) (bool, error) {
	if wears, ok := w.accounts[acct]; ok {
		return wears, nil
	}
	obj, err := account.Kind.Get(ctx, w.rd, acct)
	if err != nil {
		return false, err
	}
	reseller := obj.Spec.Reseller
	wears := reseller != "" && w.resellers[reseller]
	if !wears && w.server {
		wears = reseller == ""
		if !wears {
			own, ok := w.own[reseller]
			if !ok {
				t, err := themes.Of(ctx, w.rd, store.ResellerScope(reseller))
				if err != nil {
					return false, err
				}
				own = t != nil
				w.own[reseller] = own
			}
			wears = !own
		}
	}
	w.accounts[acct] = wears
	return wears, nil
}

// sites lists every site as the change set leaves them.
func sitesIn(ctx context.Context, rd store.Reader) ([]*store.Object[SiteSpec, SiteStatus], error) {
	var out []*store.Object[SiteSpec, SiteStatus]
	err := eachSite(ctx, rd, store.Query{}, func(s *store.Object[SiteSpec, SiteStatus]) { out = append(out, s) })
	return out, err
}

// needed lists the runtimes the sites need, by ref, with the PHP extensions
// each PHP line needs.
func needed(sites []*store.Object[SiteSpec, SiteStatus]) map[string]RuntimeSpec {
	out := map[string]RuntimeSpec{}
	add := func(spec RuntimeSpec) {
		ref := runtimeRef(spec.Name, spec.Version, spec.Build)
		cur, ok := out[ref]
		if !ok {
			spec.Ref = ref
			out[ref] = spec
			return
		}
		cur.Extensions = mergeStrings(cur.Extensions, spec.Extensions)
		out[ref] = cur
	}
	for _, s := range sites {
		// The builder keeps the runtime it makes for a site.
		if name := runtimeNameOf(s.Spec); name != "" && !buildsRuntime(s.Spec) {
			spec := RuntimeSpec{Name: name, Version: s.Spec.Runtime.Version, Build: s.Spec.Runtime.Build}
			if name == RuntimePHP {
				spec.Extensions = slices.Clone(s.Spec.PHP.Extensions)
			}
			add(spec)
		}
		p, _ := presetByID(s.Spec.Framework)
		for _, t := range siteTools(s.Spec, &p) {
			add(RuntimeSpec{Name: t.Name, Version: t.Version})
		}
	}
	for ref, spec := range out {
		slices.Sort(spec.Extensions)
		out[ref] = spec
	}
	return out
}

// runtimeChanges are the changes that install the runtimes the sites need
// and remove those they don't, unless a catalog item installed them:
// installing on first use, and extensions added to a PHP line as a site
// asks for them.
func runtimeChanges(ctx context.Context, rd store.Reader, sites []*store.Object[SiteSpec, SiteStatus], removing bool) ([]changeset.Change, error) {
	want := needed(sites)
	have, _, err := Runtime.List(ctx, rd, store.Query{Kind: Runtime.Name(), Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	var out []changeset.Change
	seen := map[string]bool{}
	for _, rt := range have {
		if rt.Deleted() {
			continue
		}
		seen[rt.Spec.Ref] = true
		w, ok := want[rt.Spec.Ref]
		switch {
		case !ok && removing:
			held, err := heldByInstallation(ctx, rd, rt)
			if err != nil {
				return nil, err
			}
			if !held {
				out = append(out, changeset.Change{Op: changeset.OpDelete, Kind: Runtime.Name(), ID: rt.ID})
			}
		case ok && rt.Spec.Name == RuntimePHP:
			exts := mergeStrings(rt.Spec.Extensions, w.Extensions)
			slices.Sort(exts)
			if !slices.Equal(exts, rt.Spec.Extensions) {
				spec := rt.Spec
				spec.Extensions = exts
				out = append(out, changeset.Change{Op: changeset.OpUpdate, Kind: Runtime.Name(), ID: rt.ID, Spec: mustJSON(spec)})
			}
		}
	}
	refs := make([]string, 0, len(want))
	for ref := range want {
		refs = append(refs, ref)
	}
	slices.Sort(refs)
	// Tools go last, so a Python line finds uv and PHP is there for
	// Composer.
	slices.SortStableFunc(refs, func(a, b string) int {
		ta, tb := isTool(want[a].Name), isTool(want[b].Name)
		switch {
		case ta == tb:
			return 0
		case ta:
			return 1
		}
		return -1
	})
	for _, ref := range refs {
		if seen[ref] {
			continue
		}
		out = append(out, changeset.Change{Op: changeset.OpCreate, Kind: Runtime.Name(), Scope: store.ServerScope(), Spec: mustJSON(want[ref])})
	}
	return out, nil
}

func isTool(name string) bool {
	info, _ := runtimeInfo(name)
	return info.Tool
}

// siteNeeds adds what new and changed sites need: their runtimes, the
// builds the builder makes of them, and their DNS records.
func (m *Module) siteNeeds(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	sites, err := sitesIn(ctx, rd)
	if err != nil {
		return err
	}
	changes, err := runtimeChanges(ctx, rd, sites, true)
	if err != nil {
		return err
	}
	for _, i := range c.Changes {
		rc := c.ChangeSet.Changes[i]
		var spec SiteSpec
		if err := json.Unmarshal(rc.After, &spec); err != nil {
			return err
		}
		if follow, ok := followNewRelease(ctx, rd, rc, spec); ok {
			after, err := json.Marshal(follow)
			if err != nil {
				return err
			}
			c.ChangeSet.Changes[i].After = after
			spec = follow
		}
		builds, err := m.siteBuild(ctx, rd, rc, spec)
		if err != nil {
			return err
		}
		records, err := m.siteRecords(ctx, rd, rc, spec)
		if err != nil {
			return err
		}
		changes = append(append(changes, builds...), records...)
	}
	return capabilities.Contribute(c.ChangeSet, changes)
}

// followNewRelease lets go of the release a site is held at when its
// settings name a release of its app it never had, such as an upgrade from
// the catalog: the site deploys the new release rather than stay on an old
// one a rollback or a deploy left it at. A release it had before, as
// undoing an upgrade names, leaves it where the change puts it.
func followNewRelease(ctx context.Context, rd store.Reader, rc changeset.ResourceChange, after SiteSpec) (SiteSpec, bool) {
	if rc.Op != changeset.OpUpdate || after.Source.Type != SourceArchive || after.Source.Archive == nil || after.Release == "" {
		return after, false
	}
	var before SiteSpec
	if err := json.Unmarshal(rc.Before, &before); err != nil {
		return after, false
	}
	if before.Source.Archive != nil && before.Source.Archive.SHA256 == after.Source.Archive.SHA256 {
		return after, false
	}
	if cur, err := Site.Get(ctx, rd, rc.ID); err == nil && releaseOf(cur.Status.Releases, after.Source.Archive.SHA256) != "" {
		return after, false
	}
	after.Release = ""
	return after, true
}

// pushedRelease keeps production at the release a push of a staging copy's
// files makes live. Production's settings name the release it runs, which
// its reconciles keep live, so the push changes them in its own change set:
// otherwise production's next reconcile would go back to the release it ran
// before, and undoing the push now goes back to it.
func (m *Module) pushedRelease(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var changes []changeset.Change
	for _, i := range c.Changes {
		rc := c.ChangeSet.Changes[i]
		var in PushInput
		if err := decodeInput(rc.Input, &in); err != nil {
			return err
		}
		if !in.Files {
			continue
		}
		staging, err := Site.Get(ctx, rd, rc.ID)
		if err != nil {
			return err
		}
		// The action itself refuses a site that isn't a staging copy.
		if staging.Spec.Staging == nil {
			continue
		}
		prod, err := Site.Get(ctx, rd, staging.Spec.Staging.Of)
		if err != nil {
			return err
		}
		// A site edited in place has its files replaced, with no release.
		if prod.Spec.Source.Type == SourceDirect {
			continue
		}
		spec := prod.Spec
		spec.Release = nextRelease(prod.Status, prod.Spec)
		changes = append(changes, changeset.Change{Op: changeset.OpUpdate, Kind: Site.Name(), ID: prod.ID, Spec: mustJSON(spec)})
	}
	return capabilities.Contribute(c.ChangeSet, changes)
}

// siteGone takes away what deleted sites had: their previews, their
// records, their builds, and the runtimes nothing else needs.
func (m *Module) siteGone(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var changes []changeset.Change
	for _, i := range c.Changes {
		rc := c.ChangeSet.Changes[i]
		previews, _, err := Preview.List(ctx, rd, store.Query{Kind: Preview.Name(), Index: map[string]string{"site": string(rc.ID)}, Limit: store.MaxLimit})
		if err != nil {
			return err
		}
		for _, p := range previews {
			if !p.Deleted() {
				changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: Preview.Name(), ID: p.ID})
			}
		}
		if dns, err := capabilities.DNS.Get(m.caps()); err == nil {
			release, err := dns.Release(ctx, rd, rc.ID)
			if err != nil {
				return err
			}
			changes = append(changes, release...)
		}
		builds, err := m.releaseBuilds(ctx, rd, rc)
		if err != nil {
			return err
		}
		changes = append(changes, builds...)
	}
	sites, err := sitesIn(ctx, rd)
	if err != nil {
		return err
	}
	runtimes, err := runtimeChanges(ctx, rd, sites, true)
	if err != nil {
		return err
	}
	return capabilities.Contribute(c.ChangeSet, append(changes, runtimes...))
}

// siteRecords are the changes that point a site's names at this server,
// in the zones it serves.
func (m *Module) siteRecords(ctx context.Context, rd store.Reader, rc changeset.ResourceChange, spec SiteSpec) ([]changeset.Change, error) {
	dns, err := capabilities.DNS.Get(m.caps())
	if err != nil {
		// Without the DNS module the site's screen says what records to
		// make where the domain's DNS is hosted.
		return nil, nil
	}
	owner := capabilities.Owner{ID: rc.ID, Kind: Site.Name(), Scope: rc.Scope}
	plan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{Owner: owner, Records: m.addressRecords(ctx, rd, owner, siteNames(spec))})
	if err != nil {
		return nil, err
	}
	return plan.Changes, nil
}

// siteNames are the names a site needs records for: its domains with their
// www names.
func siteNames(spec SiteSpec) []string {
	var out []string
	for _, d := range spec.Domains {
		out = append(out, d.Name)
		if alt := alternateName(d.Name); alt != "" && spec.WWW != WWWOff {
			out = append(out, alt)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// addressRecords are A and AAAA records pointing names at where an owner
// is reached.
func (m *Module) addressRecords(ctx context.Context, rd store.Reader, owner capabilities.Owner, names []string) []capabilities.DNSRecord {
	list, err := m.reachedAt(ctx, rd, owner)
	if err != nil {
		return nil
	}
	var out []capabilities.DNSRecord
	for _, name := range names {
		if !capabilities.ValidDNSName(name) {
			continue
		}
		v4, v6 := false, false
		for _, ip := range list {
			switch {
			case ip.Is4() && !v4:
				out = append(out, capabilities.DNSRecord{Name: name, Type: capabilities.DNSA, Value: ip.String()})
				v4 = true
			case ip.Is6() && !ip.Is4In6() && !v6:
				out = append(out, capabilities.DNSRecord{Name: name, Type: capabilities.DNSAAAA, Value: ip.String()})
				v6 = true
			}
		}
	}
	return out
}
