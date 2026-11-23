package automations

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// The module's errors. Every code has a message in
// ui/src/modules/automations/messages/errors/en.json.
var (
	ErrNameTaken   = i18n.Define("automations.name_taken", http.StatusConflict, "There is already a workflow called {value} here.")
	ErrNoRun       = i18n.Define("automations.run_not_found", http.StatusNotFound, "There's no run {run} of this workflow.")
	ErrNotWaiting  = i18n.Define("automations.not_waiting", http.StatusConflict, "The run {run} isn't waiting for approval.")
	ErrNotApprover = i18n.Define("automations.not_approver", http.StatusForbidden, "The approval step names who may decide, and you aren't one of them.")
	ErrRunEnded    = i18n.Define("automations.run_ended", http.StatusConflict, "The run {run} has ended already.")
	ErrPaused      = i18n.Define("automations.paused", http.StatusConflict, "The workflow {name} is paused. Resume it to run it.")
	ErrMissing     = i18n.Define("automations.input_missing", http.StatusUnprocessableEntity, "The run needs a value for {input}.")
	ErrNoTrigger   = i18n.Define("automations.no_webhook", http.StatusUnprocessableEntity, "The workflow has no webhook trigger {trigger}.")
	ErrBadYAML     = i18n.Define("automations.bad_yaml", http.StatusUnprocessableEntity, "The file can't be read as a workflow: {reason}.")
	ErrBadSignal   = i18n.Define("automations.bad_signature", http.StatusNotFound, "There's no webhook at this address.")
	ErrQueueFull   = i18n.Define("automations.queue_full", http.StatusTooManyRequests, "{name} has as many runs waiting in the queue as the module's settings allow. Wait for them to start.")
	ErrOff         = i18n.Define("automations.off", http.StatusConflict, "The automations module is turned off, so workflows don't run.")
)
