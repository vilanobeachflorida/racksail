package performance

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors the module answers with. Every code has a message with the same
// English text in ui/src/modules/performance/messages/errors/en.json.
var (
	ErrProfileTaken     = i18n.Define("performance.profile_taken", http.StatusConflict, "{value} already has a performance profile. Change that one instead.")
	ErrPresetTaken      = i18n.Define("performance.preset_taken", http.StatusConflict, "{value} already has an app preset. Change it, or remove it first.")
	ErrObjectCacheTaken = i18n.Define("performance.object_cache_taken", http.StatusConflict, "{value} already has an object cache.")
	ErrImagesTaken      = i18n.Define("performance.images_taken", http.StatusConflict, "{value} already has image optimization. Change that one instead.")
	ErrNotTarget        = i18n.Define("performance.not_target", http.StatusUnprocessableEntity, "{what} isn't a site or a database server, which are what performance tunes.")
	ErrNotPHP           = i18n.Define("performance.not_php", http.StatusUnprocessableEntity, "{site} doesn't run PHP, so it has no {what}.")
	ErrOtherAccount     = i18n.Define("performance.other_account", http.StatusUnprocessableEntity, "{what} belongs to another account.")
	ErrNothingToApply   = i18n.Define("performance.nothing_to_apply", http.StatusUnprocessableEntity, "This suggestion only says what was found; there's no setting for Racksail to change.")
	ErrRolledBack       = i18n.Define("performance.rolled_back", http.StatusConflict, "This change was rolled back already.")
	ErrNotMeasured      = i18n.Define("performance.not_measured", http.StatusConflict, "This change hasn't been measured yet, so there is nothing to compare.")
	ErrNoHost           = i18n.Define("performance.no_host", http.StatusUnprocessableEntity, "{site} isn't served at {host}. Choose one of the names the edge serves it at.")
	ErrNotServed        = i18n.Define("performance.not_served", http.StatusConflict, "{site} has no name the edge serves it at yet, so there is nothing to test.")
	ErrPageCacheOn      = i18n.Define("performance.page_cache_on", http.StatusConflict, "{site} answers anonymous visitors from the page cache already.")
	ErrUnknownRule      = i18n.Define("performance.unknown_rule", http.StatusUnprocessableEntity, "{rule} isn't one of the rules performance suggestions come from.")
	ErrNoSiteFiles      = i18n.Define("performance.no_site_files", http.StatusConflict, "{site} hasn't been set up on the server yet, so its files can't be reached. Try again once it is ready.")
	ErrToolFailed       = i18n.Define("performance.tool_failed", http.StatusBadGateway, "{tool} didn't finish: {reason}.")
	ErrEdgeNotLocal     = i18n.Define("performance.edge_not_local", http.StatusConflict, "The edge serves HTTPS on {address} only, which capacity tests can't reach from this server. Let it listen on every address, or on the loopback address too.")
	ErrEdgeNotListening = i18n.Define("performance.edge_not_listening", http.StatusServiceUnavailable, "The edge serves HTTPS on {address}, a port the system picks once it starts listening, and it doesn't say which yet, so capacity tests can't reach it. Try again in a moment.")
	ErrNotWorse         = i18n.Define("performance.not_worse", http.StatusConflict, "Only a change that measured worse waits for you to keep it.")
	ErrNotMaker         = i18n.Define("performance.not_maker", http.StatusUnprocessableEntity, "Racksail records who made a change from the change itself, so it can't name someone else.")
	ErrNotRemovable     = i18n.Define("performance.not_removable", http.StatusUnprocessableEntity, "{what} isn't an object cache or an app preset of {target}, the only things rolling a change of it back removes.")
	ErrNotChangeable    = i18n.Define("performance.not_changeable", http.StatusUnprocessableEntity, "Only someone who may change {target} can record a change of its settings.")
	ErrLoadTestRunning  = i18n.Define("performance.load_test_running", http.StatusConflict, "A capacity test is running on this server already. Try again once it finishes.")
	ErrAutoTuneDenied   = i18n.Define("performance.auto_tune_not_allowed", http.StatusUnprocessableEntity, "Auto-tune changes the settings of {target} on its own, so only someone who may change them can turn it on or let it change more.")
	ErrMeasuredRecently = i18n.Define("performance.measured_recently", http.StatusTooManyRequests, "{target} was measured on request less than a minute ago. Measure it again in {retryAfter, plural, one {# second} other {# seconds}}.")
)
