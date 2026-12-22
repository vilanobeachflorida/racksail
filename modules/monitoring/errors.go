package monitoring

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors the module's operations answer with.
var (
	// ErrNotSite refuses analytics of a resource that isn't a website.
	ErrNotSite = i18n.Define("monitoring.not_a_site", http.StatusUnprocessableEntity, "{id} isn't a site, so it has no visitor analytics or bots.")
	// ErrAnalyticsTaken refuses turning analytics on for a site that has
	// them already.
	ErrAnalyticsTaken = i18n.Define("monitoring.analytics_taken", http.StatusConflict, "Visitor analytics are already on for that site.")
	// ErrBadRange refuses a time range that ends before it starts or
	// reaches too far.
	ErrBadRange = i18n.Define("monitoring.bad_range", http.StatusUnprocessableEntity, "The time range {reason}.")
	// ErrUnknownMetric refuses a question about a metric the module doesn't
	// record.
	ErrUnknownMetric = i18n.Define("monitoring.unknown_metric", http.StatusUnprocessableEntity, "{metric} isn't a metric Racksail records.")
	// ErrNoLogs answers a log question about an account the server keeps no
	// journal namespace for.
	ErrNoLogs = i18n.Define("monitoring.no_logs", http.StatusNotFound, "{what} has no logs on this server.")
	// ErrNoChannels refuses testing a rule that has nowhere to send to.
	ErrNoChannels = i18n.Define("monitoring.no_channels", http.StatusUnprocessableEntity, "The rule names no notification channel to send a test to; people get its alerts by their own notification settings.")
	// ErrNotifyUnavailable answers a test while the panel has no
	// notification service, as in some tools.
	ErrNotifyUnavailable = i18n.Define("monitoring.notify_unavailable", http.StatusServiceUnavailable, "Notifications can't be sent from here.")
	// ErrModuleOff refuses running checks now while the module is off,
	// since it makes no network calls then.
	ErrModuleOff = i18n.Define("monitoring.off", http.StatusConflict, "The monitoring module is off, so it doesn't check anything. Turn it on first.")
	// ErrNoWarning answers about an early warning there isn't.
	ErrNoWarning = i18n.Define("monitoring.no_warning", http.StatusNotFound, "There is no early warning {id}.")
	// ErrNotDismissible refuses dismissing a warning of what holds now,
	// which clears by itself once it stops.
	ErrNotDismissible = i18n.Define("monitoring.not_dismissible", http.StatusConflict,
		"Only a warning of kernel errors can be dismissed; the others clear by themselves once what they found stops, or the monitoring settings leave them out.")
	// ErrBotsNoChange refuses a change of a site's bot rules that changes
	// nothing.
	ErrBotsNoChange = i18n.Define("monitoring.bots_unchanged", http.StatusUnprocessableEntity, "The site's bot rules are already set that way.")
)
