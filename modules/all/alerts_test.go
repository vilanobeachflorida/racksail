package all

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The setup wizard says alerts such as failed backups, expiring certificates
// and full disks go to the channels added there, which keep the defaults
// unless someone types patterns. The defaults are held to the events the
// modules really publish, so renaming one can't quietly stop its alert.
func TestDefaultAlertsReachWhatTheWizardPromises(t *testing.T) {
	if err := modules.Default().Err(); err != nil {
		t.Fatal(err)
	}
	var declared [][]events.Type
	for _, m := range modules.Default().All() {
		if ep, ok := m.(modules.EventProvider); ok {
			declared = append(declared, ep.Events())
		}
	}
	catalog := map[string]events.Type{}
	for _, typ := range events.Catalog(store.Kinds().All(), declared...) {
		catalog[typ.Name] = typ
	}
	alerts := map[string]string{
		"backups.run.failed":         "a failed backup",
		"monitoring.check.down":      "a check that fails, such as a certificate about to expire",
		"monitoring.warning.raised":  "an early warning, such as a disk filling up",
		"monitoring.alert.fired":     "an alert rule that fires",
		"monitoring.service.down":    "a service that stops answering",
		"web.site.unreachable":       "a site nobody can reach",
		"storage.disk.health_failed": "a failing disk",
		"storage.disk.health_warned": "a disk whose health is slipping",
		"storage.pool.degraded":      "a pool that lost a disk",
		"storage.pool.faulted":       "a pool that stopped",
		"containers.app.crashed":     "an app that crashed",
		"cluster.server.offline":     "a server of the cluster that went offline",
		"security.finding.created":   "malware a scan found",
	}
	for name, what := range alerts {
		if _, ok := catalog[name]; !ok {
			t.Errorf("no module publishes %s (%s) any more", name, what)
			continue
		}
		if !events.MatchTypes(notify.DefaultEvents, name) {
			t.Errorf("channels and people that keep the defaults miss %s (%s)", name, what)
		}
	}
	for _, name := range []string{"web.site.created", "core.changeset.applied", "monitoring.check.up", "monitoring.warning.cleared", "monitoring.alert.resolved", "storage.disk.health_recovered", "backups.run.finished"} {
		if _, ok := catalog[name]; ok && events.MatchTypes(notify.DefaultEvents, name) {
			t.Errorf("the defaults send %s, which needs nobody's attention", name)
		}
	}
	// Every pattern the defaults name is about events that exist, apart from
	// the core's own that no module or kind declares.
	for _, pattern := range notify.DefaultEvents {
		if strings.HasPrefix(pattern, "core.") {
			continue
		}
		if !slices.ContainsFunc(slices.Collect(maps.Keys(catalog)), func(name string) bool { return events.MatchTypes([]string{pattern}, name) }) {
			t.Errorf("the default %s matches no event the modules publish", pattern)
		}
	}
}
