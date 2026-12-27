package monitoring

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An account's checks and alert rules travel in its portable archive, so
// an account moved to another server, or brought back from its archive, is
// watched as it was. What they watch of the account's travels by the key
// of its item: a check's own, or the key the module of a site or another
// resource gives it in the archive. How they went stays behind: a check's
// uptime and results, and an alert's firing, start over where they arrive.
// A site's analytics travel too, by the key of the site's item, with what
// was counted of the site and its access logs as their data.

// accountArchive is the module's accounts.archive.
type accountArchive struct{ m *Module }

// Kinds implements capabilities.AccountArchive.
func (a accountArchive) Kinds() []string {
	return []string{Check.Name(), AlertRule.Name(), SiteAnalytics.Name()}
}

// Types implements capabilities.AccountArchive.
func (a accountArchive) Types() []capabilities.ItemType {
	return []capabilities.ItemType{capabilities.ItemCheck, capabilities.ItemAlertRule, capabilities.ItemSiteAnalytics}
}

func checkItemKey(id store.ID) string { return string(capabilities.ItemCheck) + ":" + string(id) }
func ruleItemKey(id store.ID) string  { return string(capabilities.ItemAlertRule) + ":" + string(id) }
func analyticsItemKey(id store.ID) string {
	return string(capabilities.ItemSiteAnalytics) + ":" + string(id)
}

// staysBehind says why a resource doesn't go along with its account.
func staysBehind(reason string, args ...any) error {
	return capabilities.StaysBehindError{Reason: fmt.Sprintf(reason, args...)}
}

// Export implements capabilities.AccountArchive: a check is an item with
// what it runs; an alert rule an item with its condition and what it
// watches. A rule that watches something the archive doesn't carry isn't
// exported, which the archive lists, rather than come back watching
// everything; a check of such a resource comes back on its own.
func (a accountArchive) Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	var it capabilities.ArchiveItem
	switch r.Kind {
	case Check.Name():
		c, err := Check.Decode(r)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		s := c.Spec
		if !slices.Contains(capabilities.CheckTypes, s.Type) {
			return capabilities.ArchiveExport{}, staysBehind("the check %s watches a systemd unit, which only the server's checks do", s.Name)
		}
		item := &capabilities.CheckItem{
			Name: s.Name, Type: s.Type, Target: s.Target, Expect: s.Expect, Contains: s.Contains, IntervalSeconds: s.IntervalSeconds,
			TimeoutSeconds: s.TimeoutSeconds, Failures: s.Failures, CertificateDays: s.CertificateDays, Paused: s.Paused, Note: s.Note,
		}
		if s.Resource != "" {
			if key, _, ok := a.itemKey(ctx, rd, s.Resource, c.Scope, dir); ok {
				item.Resource = key
			}
		}
		it = capabilities.ArchiveItem{Type: capabilities.ItemCheck, Key: checkItemKey(c.ID), Title: s.Name, Resource: c.ID, Check: item}
	case AlertRule.Name():
		ar, err := AlertRule.Decode(r)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		s, cond := ar.Spec, ar.Spec.Condition
		item := &capabilities.AlertRuleItem{
			Name: s.Name, Condition: cond.Type, Metric: cond.Metric, Aggregate: cond.Aggregate, Operator: cond.Operator,
			Threshold: cond.Threshold, WindowMinutes: cond.WindowMinutes, Warning: cond.Warning, Events: cond.Events,
			MinSeverity: string(cond.MinSeverity), Count: cond.Count, ForMinutes: s.ForMinutes, Severity: string(s.Severity),
			Disabled: s.Disabled, Note: s.Note,
		}
		// watched is the key of what the rule watches, and whether it is
		// a check.
		watched := func(id store.ID) (string, bool, error) {
			if key, check, ok := a.itemKey(ctx, rd, id, ar.Scope, dir); ok {
				return key, check, nil
			}
			return "", false, staysBehind("the alert rule %s watches %s, which the archive doesn't carry", s.Name, id)
		}
		switch cond.Type {
		case CondSecurity:
			return capabilities.ArchiveExport{}, staysBehind("the alert rule %s watches security updates, which are the server's", s.Name)
		case CondMetric:
			key, check, err := watched(store.ID(cond.Target))
			if err != nil {
				return capabilities.ArchiveExport{}, err
			}
			if check {
				item.Check = key
			} else {
				item.Resource = key
			}
		case CondCheck:
			if cond.Check != "" {
				key, check, err := watched(cond.Check)
				if err != nil {
					return capabilities.ArchiveExport{}, err
				}
				if !check {
					return capabilities.ArchiveExport{}, staysBehind("the alert rule %s watches %s, which isn't a check", s.Name, cond.Check)
				}
				item.Check = key
			}
		case CondService:
			if cond.Resource != "" {
				key, _, err := watched(cond.Resource)
				if err != nil {
					return capabilities.ArchiveExport{}, err
				}
				item.Resource = key
			}
		}
		it = capabilities.ArchiveItem{Type: capabilities.ItemAlertRule, Key: ruleItemKey(ar.ID), Title: s.Name, Resource: ar.ID, AlertRule: item}
	case SiteAnalytics.Name():
		return a.exportAnalytics(ctx, rd, r, dir)
	default:
		return capabilities.ArchiveExport{}, fmt.Errorf("the monitoring module doesn't archive %s", r.Kind)
	}
	// What an archive's item holds is held to its shape, which an older
	// check's target, such as one with a space in its path, may not be.
	if err := it.Validate(); err != nil {
		return capabilities.ArchiveExport{}, err
	}
	return capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{it}}, nil
}

// itemKey is the key of the item the archive carries a resource of an
// owner's as, and whether it is a check: a check's own, or the key the
// resource's own module gives it, as that module's export says.
func (a accountArchive) itemKey(ctx context.Context, rd store.Reader, id store.ID, scope store.Scope, dir string) (string, bool, bool) {
	if !id.Valid() {
		return "", false, false
	}
	r, err := rd.Get(ctx, id)
	if err != nil || r.Deleted() || r.Scope != scope {
		return "", false, false
	}
	switch r.Kind {
	case Check.Name():
		c, err := Check.Decode(r)
		if err != nil || !slices.Contains(capabilities.CheckTypes, c.Spec.Type) {
			return "", false, false
		}
		return checkItemKey(r.ID), true, true
	case AlertRule.Name(), SiteAnalytics.Name():
		return "", false, false
	}
	it, ok := a.exportedItem(ctx, rd, r, dir)
	return it.Key, false, ok
}

// exportedItem is the item the module of a resource's kind gives it in an
// archive, as that module's export says.
func (a accountArchive) exportedItem(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveItem, bool) {
	svc := a.m.services()
	if svc == nil || svc.Capabilities == nil {
		return capabilities.ArchiveItem{}, false
	}
	for _, p := range capabilities.Archive.Every(svc.Capabilities) {
		if !slices.Contains(p.Impl.Kinds(), r.Kind) {
			continue
		}
		ex, err := p.Impl.Export(ctx, rd, r, dir)
		if err != nil {
			return capabilities.ArchiveItem{}, false
		}
		for _, it := range ex.Items {
			if it.Resource == r.ID {
				return it, true
			}
		}
		return capabilities.ArchiveItem{}, false
	}
	return capabilities.ArchiveItem{}, false
}

// exportAnalytics makes a site's analytics an item that names the site by
// the key of its item, with what was counted of the site as its data and,
// when the site has any, its access logs. Analytics of a site the archive
// doesn't carry aren't exported.
func (a accountArchive) exportAnalytics(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	sa, err := SiteAnalytics.Decode(r)
	if err != nil {
		return capabilities.ArchiveExport{}, err
	}
	var site capabilities.ArchiveItem
	ok := false
	if sr, err := rd.Get(ctx, sa.Spec.Site); err == nil && !sr.Deleted() && sr.Scope == sa.Scope {
		site, ok = a.exportedItem(ctx, rd, sr, dir)
	}
	if !ok {
		return capabilities.ArchiveExport{}, staysBehind("the analytics of %s are of a site the archive doesn't carry", sa.Spec.Site)
	}
	key := analyticsItemKey(sa.ID)
	it := capabilities.ArchiveItem{
		Type: capabilities.ItemSiteAnalytics, Key: key, Title: site.Title, Resource: sa.ID,
		SiteAnalytics: &capabilities.SiteAnalyticsItem{Site: site.Key, Ignore: sa.Spec.Ignore},
		Data:          []capabilities.ItemData{{Name: capabilities.SiteAnalyticsFigures, Type: capabilities.ContentAppData, Format: capabilities.FormatTar}},
	}
	work := path.Join(dir, ".monitoring-"+string(sa.ID))
	dump, err := a.m.dumpSteps(ctx, sa.Spec.Site, work)
	if err != nil {
		return capabilities.ArchiveExport{}, err
	}
	figures := "data/monitoring/" + string(sa.ID) + "-figures.tar"
	ex := capabilities.ArchiveExport{
		Contents: []capabilities.ArchiveContent{{
			Type: capabilities.ContentAppData, Resource: sa.ID, Item: key, Name: capabilities.SiteAnalyticsFigures, Path: figures, Format: capabilities.FormatTar,
		}},
		Steps: []agent.Step{
			agent.EnsureDir.Titled("Make room for the visitor figures in the archive", agent.EnsureDirInput{Path: path.Join(dir, "data/monitoring"), Mode: 0o750, Parents: true}),
			agent.EnsureDir.Titled("Make room to write the visitor figures of "+site.Title, agent.EnsureDirInput{Path: work, Mode: 0o700}),
		},
	}
	ex.Steps = append(ex.Steps, dump...)
	ex.Steps = append(ex.Steps,
		agent.CreateArchive.Titled("Pack the visitor figures of "+site.Title, agent.CreateArchiveInput{
			Root: dir, Source: path.Base(work), Dest: figures, Format: system.FormatTar, Mode: 0o600,
		}),
		agent.RemovePath.Titled("Clean up after the export", agent.RemovePathInput{Path: work, Recursive: true}),
	)
	if svc := a.m.services(); svc != nil && svc.Agent != nil && svc.Config.Paths.State != "" {
		logs := path.Join(machineState, "access", string(sa.Spec.Site))
		size, err := filesSize(ctx, svc.Agent, logs)
		if err != nil {
			return capabilities.ArchiveExport{}, fmt.Errorf("looking at the access logs of %s: %w", site.Title, err)
		}
		file := "data/monitoring/" + string(sa.ID) + "-access-logs.tar"
		if pack, ok := packInput(logs, path.Join(dir, file)); size > 0 && ok {
			it.Data = append(it.Data, capabilities.ItemData{Name: capabilities.SiteAnalyticsAccessLogs, Type: capabilities.ContentAppData, Format: capabilities.FormatTar, SizeBytes: size})
			ex.Contents = append(ex.Contents, capabilities.ArchiveContent{
				Type: capabilities.ContentAppData, Resource: sa.ID, Item: key, Name: capabilities.SiteAnalyticsAccessLogs, Path: file, Format: capabilities.FormatTar,
			})
			ex.Steps = append(ex.Steps, agent.CreateArchive.Titled("Pack the access logs of "+site.Title, pack))
		}
	}
	if err := it.Validate(); err != nil {
		return capabilities.ArchiveExport{}, err
	}
	ex.Items = []capabilities.ArchiveItem{it}
	return ex, nil
}

// filesSize is how much the files in a directory and the directories in
// it take, such as the access logs an earlier import brought, and nothing
// when there is no such directory.
func filesSize(ctx context.Context, c agent.Client, dir string) (int64, error) {
	info, err := agent.StatPath.Call(ctx, c, agent.PathInput{Path: dir}, agent.CallOptions{})
	if err != nil || !info.Exists || !info.Info.IsDir() {
		return 0, err
	}
	return treeSize(ctx, c, dir, 0)
}

// maxTreeDepth bounds how deep filesSize looks: a site moved this many
// times over still has its access logs counted.
const maxTreeDepth = 32

func treeSize(ctx context.Context, c agent.Client, dir string, depth int) (int64, error) {
	list, err := agent.ListDir.Call(ctx, c, agent.PathInput{Path: dir}, agent.CallOptions{})
	if err != nil {
		return 0, err
	}
	var size int64
	for _, e := range list.Entries {
		switch {
		case e.Mode.IsRegular():
			size += e.Size
		case e.Mode.IsDir() && depth < maxTreeDepth:
			n, err := treeSize(ctx, c, e.Path, depth+1)
			if err != nil {
				return 0, err
			}
			size += n
		}
	}
	return size, nil
}

// commonRoot is the deepest directory two absolute paths are both in.
func commonRoot(a, b string) string {
	as, bs := strings.Split(path.Clean(a), "/"), strings.Split(path.Clean(b), "/")
	n := 0
	for n < len(as) && n < len(bs) && as[n] == bs[n] {
		n++
	}
	if root := strings.Join(as[:n], "/"); root != "" {
		return root
	}
	return "/"
}

// relativeTo is p relative to root, a directory p is in.
func relativeTo(root, p string) string {
	if root == "/" {
		return strings.TrimPrefix(p, "/")
	}
	return strings.TrimPrefix(p, root+"/")
}

// packInput packs the directory src into the tar dest, from the deepest
// directory both are in; ok is false when that is no directory the agent
// writes in.
func packInput(src, dest string) (agent.CreateArchiveInput, bool) {
	root := commonRoot(src, path.Dir(dest))
	in := agent.CreateArchiveInput{Root: root, Source: relativeTo(root, src), Dest: relativeTo(root, dest), Format: system.FormatTar, Mode: 0o600}
	return in, in.Validate() == nil
}

// unpackInput unpacks the tar archive into the directory dest, as the
// panel's own, from the deepest directory both are in; ok is false when
// that is no directory the agent writes in.
func unpackInput(archive, dest string) (agent.ExtractArchiveInput, bool) {
	root := commonRoot(path.Dir(archive), dest)
	format := system.FormatOf(path.Base(archive))
	if format == "" || format == system.FormatZip {
		format = system.FormatTar
	}
	in := agent.ExtractArchiveInput{Root: root, Archive: relativeTo(root, archive), Dest: relativeTo(root, dest), Format: format, Owner: panelOwner}
	return in, in.Validate() == nil
}

// Import implements capabilities.AccountArchive: checks come back as they
// were, watching the resource they watched when it came back too, or is
// still there; alert rules come back watching the check or resource they
// watched, and an alert rule whose check or resource is neither back nor
// still there is left out rather than watch everything. A rule's channels
// are the server's, so an account's rules have none; a mute was for a
// moment that passed.
func (a accountArchive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	// found are what the archive's keys name that is still here, worked
	// out when first needed.
	var found map[string]store.ID
	idOf := func(key string) (store.ID, bool) {
		if id, ok := plan.IDs[key]; ok {
			return id, true
		}
		if id, ok := req.IDs[key]; ok {
			return id, true
		}
		if found == nil {
			found = a.stillHere(ctx, rd, req)
		}
		id, ok := found[key]
		return id, ok
	}
	skip := func(it capabilities.ArchiveItem, reason string) {
		plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: reason})
	}
	// planRefusal says why the account's plan leaves analytics out, worked
	// out when first needed, and counted are the sites that count their
	// visitors already.
	var (
		planRefusal *string
		counted     map[store.ID]bool
	)
	// Checks first, so the rules that watch them find them.
	items := slices.Clone(req.Items)
	capabilities.SortItems(items)
	for _, it := range items {
		var (
			kind store.Kind
			spec any
			site store.ID
			// madeSite says the import makes the site rather than find
			// it still here.
			madeSite bool
		)
		switch it.Type {
		case capabilities.ItemCheck:
			ci := it.Check
			s := CheckSpec{
				Name: ci.Name, Type: ci.Type, Target: ci.Target, Expect: ci.Expect, Contains: ci.Contains,
				IntervalSeconds: ci.IntervalSeconds, TimeoutSeconds: ci.TimeoutSeconds, Failures: ci.Failures,
				CertificateDays: ci.CertificateDays, Paused: ci.Paused, Note: runesOf(ci.Note, maxCheckNote),
			}
			// A check whose resource didn't come back runs all the same,
			// shown with the account's checks rather than the resource's.
			if id, ok := idOf(ci.Resource); ok && ci.Resource != "" {
				s.Resource = id
			}
			kind, spec = Check, s
		case capabilities.ItemAlertRule:
			ri := it.AlertRule
			s := AlertRuleSpec{
				Name: ri.Name, Disabled: ri.Disabled, ForMinutes: ri.ForMinutes, Severity: events.Severity(ri.Severity),
				Note: runesOf(ri.Note, maxRuleNote),
				Condition: AlertCondition{
					Type: ri.Condition, Metric: ri.Metric, Aggregate: ri.Aggregate, WindowMinutes: ri.WindowMinutes,
					Operator: ri.Operator, Threshold: ri.Threshold, Warning: ri.Warning, Events: ri.Events,
					MinSeverity: events.Severity(ri.MinSeverity), Count: ri.Count,
				},
			}
			// An archive Racksail made says how often the alert repeats
			// and whether its resolving is told.
			if r, ok := req.Resources[it.Resource]; ok && r.Kind == AlertRule.Name() {
				var old AlertRuleSpec
				if json.Unmarshal(r.Spec, &old) == nil {
					s.RepeatMinutes, s.QuietResolve = old.RepeatMinutes, old.QuietResolve
				}
			}
			missing := ""
			if ri.Check != "" {
				if id, ok := idOf(ri.Check); ok {
					s.Condition.Check = id
				} else {
					missing = ri.Check
				}
			}
			if ri.Resource != "" {
				if id, ok := idOf(ri.Resource); ok {
					s.Condition.Resource = id
				} else {
					missing = ri.Resource
				}
			}
			if missing != "" {
				skip(it, fmt.Sprintf("%s watches %s, which wasn't imported", ri.Name, missing))
				continue
			}
			// A metric condition reads the check's or the resource's
			// series.
			if s.Condition.Type == CondMetric {
				s.Condition.Target = string(s.Condition.Check) + string(s.Condition.Resource)
				s.Condition.Check, s.Condition.Resource = "", ""
			}
			kind, spec = AlertRule, s
		case capabilities.ItemSiteAnalytics:
			if planRefusal == nil {
				reason, err := a.notInPlan(ctx, rd, req.Scope)
				if err != nil {
					return plan, err
				}
				planRefusal = &reason
			}
			if *planRefusal != "" {
				skip(it, *planRefusal)
				continue
			}
			ai := it.SiteAnalytics
			_, madeSite = req.IDs[ai.Site]
			id, ok := idOf(ai.Site)
			if !ok {
				skip(it, fmt.Sprintf("the analytics of %s are of a site that wasn't imported", it.Title))
				continue
			}
			if counted == nil {
				var err error
				if counted, err = countedSites(ctx, rd, req.Scope); err != nil {
					return plan, err
				}
			}
			if counted[id] {
				skip(it, it.Title+" counts its visitors already")
				continue
			}
			site, kind, spec = id, SiteAnalytics, SiteAnalyticsSpec{Site: id, Ignore: ai.Ignore}
		default:
			continue
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			return plan, err
		}
		id := store.NewID(kind.Info().Prefix)
		// The kind's own validation, without the store, which a context
		// of its own leaves out: what the rule or check watches is made
		// by this import, which the store doesn't have yet, and the change
		// pipeline checks it again with the changes before it.
		if err := kind.Validate(context.Background(), &store.Resource{Kind: kind.Info().Name, ID: id, Scope: req.Scope, Spec: raw}, nil); err != nil {
			skip(it, it.Title+" can't be imported: "+invalidReason(err))
			continue
		}
		plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: kind.Info().Name, ID: id, Scope: req.Scope, Spec: raw})
		plan.IDs[it.Key] = id
		if site != "" {
			counted[site] = true
			plan.Steps = append(plan.Steps, a.analyticsSteps(req, it, site, madeSite)...)
		}
	}
	return plan, nil
}

// notInPlan says why the plan of the account items go to leaves visitor
// analytics out, or nothing when it doesn't: without the hosting module,
// or for an account without hosting, no plan holds them back.
func (a accountArchive) notInPlan(ctx context.Context, rd store.Reader, scope store.Scope) (string, error) {
	svc := a.m.services()
	if svc == nil || scope.Level != store.ScopeAccount {
		return "", nil
	}
	plans, err := capabilities.Plans.Get(svc.Capabilities)
	if err != nil {
		return "", nil
	}
	p, has, err := plans.Plan(ctx, rd, scope.ID)
	if err != nil || !has || p.Has(capabilities.FeatureAnalytics) {
		return "", err
	}
	return p.NotInPlan(capabilities.FeatureAnalytics).Message, nil
}

// countedSites are the sites of an owner's whose visitors are counted.
func countedSites(ctx context.Context, rd store.Reader, scope store.Scope) (map[store.ID]bool, error) {
	out := map[store.ID]bool{}
	q := store.Query{Scope: &scope, Limit: store.MaxLimit}
	for {
		page, next, err := SiteAnalytics.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, sa := range page {
			if !sa.Deleted() {
				out[sa.Spec.Site] = true
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// analyticsSteps put a site's access logs and figures from an archive in
// place once its analytics are made: the access logs of a site the import
// makes, and the figures where the module loads them from (loadImports),
// with a mark written last that says they are all there. A site that is
// still here has kept its access logs all along, which are more than the
// archive's, as a restore onto the server the archive came from finds
// them, so they stay as they are; its figures, loaded, keep whichever
// counted more. Only Racksail's archives carry analytics, and they carry
// their data packed.
func (a accountArchive) analyticsSteps(req capabilities.ArchiveImport, it capabilities.ArchiveItem, site store.ID, made bool) []agent.Step {
	svc := a.m.services()
	if svc == nil || svc.Config.Paths.State == "" {
		return nil
	}
	var steps []agent.Step
	if d, ok := req.DataOf(it.Key, capabilities.SiteAnalyticsAccessLogs); ok && made && !d.Unpacked && !d.InPlace {
		// The site's first moments here may be logged already, in files of
		// the days the archive has too, so the archive's go where the site's
		// archive reads them with its own and nothing the site logs goes
		// (importedDir). Only imports write there, and a retried step
		// unpacks the same files again.
		if in, ok := unpackInput(d.Path, path.Join(machineState, "access", string(site), importedDir)); ok {
			in.Merge = true
			steps = append(steps, agent.ExtractArchive.Titled("Bring back the access logs of "+it.Title, in))
		}
	}
	if d, ok := req.DataOf(it.Key, capabilities.SiteAnalyticsFigures); ok && !d.Unpacked && !d.InPlace {
		dest := path.Join(machineState, importsDir, string(site))
		if in, ok := unpackInput(d.Path, dest); ok {
			in.MaxBytes, in.MaxEntries = maxImportedFigures, maxFigureFiles+8
			steps = append(steps,
				agent.RemovePath.Titled("Clear what an earlier import left of the visitor figures of "+it.Title, agent.RemovePathInput{Path: dest, Recursive: true}),
				agent.ExtractArchive.Titled("Unpack the visitor figures of "+it.Title, in),
				agent.WriteFile.Titled("Have monitoring load the visitor figures of "+it.Title, agent.WriteFileInput{
					Path: dest + readyMark, Content: []byte(it.Key + "\n"), Mode: 0o600, Owner: panelOwner,
				}),
			)
		}
	}
	return steps
}

// stillHere finds, by their keys, the resources of an archive that are
// still where it is imported: a restore makes again only what was deleted,
// and a check or a rule it brings back watches what wasn't as it is. A
// resource's key is the one its module gives it now; the steps an export
// asks for to find it are never run.
func (a accountArchive) stillHere(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) map[string]store.ID {
	found := map[string]store.ID{}
	for _, id := range slices.Sorted(maps.Keys(req.Resources)) {
		if key, _, ok := a.itemKey(ctx, rd, id, req.Scope, system.StateDir); ok {
			found[key] = id
		}
	}
	return found
}

// The notes the kinds keep, in characters.
const (
	maxCheckNote = 500
	maxRuleNote  = 1000
)

// runesOf keeps the first n characters of s.
func runesOf(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// invalidReason says in English what validation found wrong.
func invalidReason(err error) string {
	e := i18n.From(err)
	if len(e.Fields) == 0 {
		return e.Message
	}
	parts := make([]string, 0, len(e.Fields))
	for _, f := range e.Fields {
		parts = append(parts, f.Path+": "+f.Message)
	}
	return strings.Join(parts, "; ")
}
