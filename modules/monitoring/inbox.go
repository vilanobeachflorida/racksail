package monitoring

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The attention inbox shows Debian's security updates waiting and the
// vulnerabilities known in the runtimes, while there are any. Alerts,
// early warnings and checks that go down are events of warning or worse,
// which the inbox shows as alerts already.

// inboxSources are the module's sources of the attention inbox.
func (m *Module) inboxSources() []inbox.Registration {
	return []inbox.Registration{{
		Name: "monitoring", Owner: "monitoring", Keep: 5 * time.Minute,
		Source: inbox.SourceFunc(m.inboxItems),
	}}
}

// inboxItems finds what needs attention.
func (m *Module) inboxItems(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
	ds, err := m.store(ctx)
	if err != nil {
		return nil, err
	}
	access := inbox.Access{Permission: PermServerRead, Scope: store.ServerScope()}
	var out []inbox.Item
	updates, err := listUpdates(ctx, ds.db)
	if err != nil {
		return nil, err
	}
	var names []string
	var oldest time.Time
	for _, u := range updates {
		if !u.Security {
			continue
		}
		names = append(names, u.Name)
		if oldest.IsZero() || u.Seen.Before(oldest) {
			oldest = u.Seen
		}
	}
	if len(names) > 0 {
		sev := events.SeverityWarning
		// Security updates left for more than a week are urgent.
		if q.Now.Sub(oldest) > 7*24*time.Hour {
			sev = events.SeverityError
		}
		out = append(out, inbox.Item{
			ID: "monitoring:security_updates", Category: inbox.CategoryUpdate, Severity: sev, Code: "security_updates",
			Params:  map[string]string{"count": fmt.Sprint(len(names)), "packages": strings.Join(names, ", ")},
			Title:   plural(len(names), "Debian security update") + " waiting to be installed",
			Message: "Install them from the updates settings, or let unattended upgrades do it: " + strings.Join(names, ", ") + ".",
			Time:    oldest, Scope: store.ServerScope(), Version: strings.Join(names, ","), Access: access,
			Actions: []inbox.Action{{Type: inbox.ActionDocs, Title: "How updates work", Target: "install/updates"}},
		})
	}
	vulns, err := listVulnerabilities(ctx, ds.db)
	if err != nil {
		return nil, err
	}
	byRuntime := map[string][]Vulnerability{}
	var runtimes []string
	for _, v := range vulns {
		if _, ok := byRuntime[v.Runtime]; !ok {
			runtimes = append(runtimes, v.Runtime)
		}
		byRuntime[v.Runtime] = append(byRuntime[v.Runtime], v)
	}
	for _, rt := range runtimes {
		list := byRuntime[rt]
		ids := make([]string, 0, len(list))
		fixed := ""
		seen := list[0].Seen
		sev := events.SeverityNotice
		for _, v := range list {
			ids = append(ids, v.ID)
			if v.Fixed != "" && (fixed == "" || compareVersions(v.Fixed, fixed) > 0) {
				fixed = v.Fixed
			}
			if s := strings.ToUpper(v.Severity); s == "HIGH" || s == "CRITICAL" {
				sev = events.SeverityWarning
			}
			if v.Seen.Before(seen) {
				seen = v.Seen
			}
		}
		msg := "osv.dev knows " + strings.Join(ids, ", ") + " in " + rt + " " + list[0].Version + "."
		if fixed != "" {
			msg += " Version " + fixed + " fixes them; sites move to new patch releases with Racksail's updates."
		}
		out = append(out, inbox.Item{
			ID: "monitoring:vulnerabilities:" + rt, Category: inbox.CategoryUpdate, Severity: sev, Code: "runtime_vulnerabilities",
			Params: map[string]string{
				"runtime": rt, "version": list[0].Version, "count": fmt.Sprint(len(list)), "ids": strings.Join(ids, ", "),
				"fixed": fixed, "known": map[bool]string{true: "yes", false: "no"}[fixed != ""],
			},
			Title:   plural(len(list), "known vulnerability") + " in " + rt,
			Message: msg, Time: seen, Scope: store.ServerScope(), Version: strings.Join(ids, ","), Access: access,
		})
	}
	return out, nil
}
