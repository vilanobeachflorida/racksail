package monitoring

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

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

// accountArchive is the module's accounts.archive.
type accountArchive struct{ m *Module }

// Kinds implements capabilities.AccountArchive.
func (a accountArchive) Kinds() []string { return []string{Check.Name(), AlertRule.Name()} }

// Types implements capabilities.AccountArchive.
func (a accountArchive) Types() []capabilities.ItemType {
	return []capabilities.ItemType{capabilities.ItemCheck, capabilities.ItemAlertRule}
}

func checkItemKey(id store.ID) string { return string(capabilities.ItemCheck) + ":" + string(id) }
func ruleItemKey(id store.ID) string  { return string(capabilities.ItemAlertRule) + ":" + string(id) }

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
			return capabilities.ArchiveExport{}, fmt.Errorf("the check %s watches a systemd unit, which only the server's checks do", s.Name)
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
			return "", false, fmt.Errorf("the alert rule %s watches %s, which the archive doesn't carry", s.Name, id)
		}
		switch cond.Type {
		case CondSecurity:
			return capabilities.ArchiveExport{}, fmt.Errorf("the alert rule %s watches security updates, which are the server's", s.Name)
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
					return capabilities.ArchiveExport{}, fmt.Errorf("the alert rule %s watches %s, which isn't a check", s.Name, cond.Check)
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
	case AlertRule.Name():
		return "", false, false
	}
	svc := a.m.services()
	if svc == nil || svc.Capabilities == nil {
		return "", false, false
	}
	for _, p := range capabilities.Archive.Every(svc.Capabilities) {
		if !slices.Contains(p.Impl.Kinds(), r.Kind) {
			continue
		}
		ex, err := p.Impl.Export(ctx, rd, r, dir)
		if err != nil {
			return "", false, false
		}
		for _, it := range ex.Items {
			if it.Resource == r.ID {
				return it.Key, false, true
			}
		}
		return "", false, false
	}
	return "", false, false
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
	// Checks first, so the rules that watch them find them.
	items := slices.Clone(req.Items)
	capabilities.SortItems(items)
	for _, it := range items {
		var (
			kind store.Kind
			spec any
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
	}
	return plan, nil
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
