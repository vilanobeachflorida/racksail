package ai

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors of the assistant.
var (
	ErrProviderTaken      = i18n.Define("ai.provider_taken", http.StatusConflict, "There is already a provider called {value}.")
	ErrModelTaken         = i18n.Define("ai.model_taken", http.StatusConflict, "There is already a model called {value}.")
	ErrAccessTaken        = i18n.Define("ai.access_taken", http.StatusConflict, "The account already has its assistant access set; change that one instead.")
	ErrBadProviderName    = i18n.Define("ai.provider_name", http.StatusUnprocessableEntity, "{value} isn't the name of a provider: names are lowercase letters, digits and hyphens.")
	ErrNoAccount          = i18n.Define("ai.no_account", http.StatusUnprocessableEntity, "Choose the account the access is for.")
	ErrProviderType       = i18n.Define("ai.provider_type", http.StatusUnprocessableEntity, "{type} isn't an API the assistant speaks.")
	ErrAddonOnly          = i18n.Define("ai.addon_only", http.StatusUnprocessableEntity, "Only an add-on's provider takes an add-on and settings.")
	ErrAddonMissing       = i18n.Define("ai.addon_missing", http.StatusUnprocessableEntity, "Choose the add-on whose provider it is.")
	ErrAddonBaseURL       = i18n.Define("ai.addon_base_url", http.StatusUnprocessableEntity, "An add-on's provider has no address: the add-on reaches its API itself.")
	ErrAddonSetting       = i18n.Define("ai.addon_setting", http.StatusUnprocessableEntity, "{name} won't do as a setting: names are letters, digits, dots, hyphens and underscores, apiKey is the API key's, and values are one line of at most 1000 characters.")
	ErrAddonProvider      = i18n.Define("ai.addon_provider", http.StatusConflict, "No add-on provides models as {addon}: install the add-on again, or choose another provider.")
	ErrBaseURL            = i18n.Define("ai.base_url", http.StatusUnprocessableEntity, "{url} isn't the http or https address of an API.")
	ErrModelID            = i18n.Define("ai.model_id", http.StatusUnprocessableEntity, "{model} isn't a model name a provider gives, or it is listed twice.")
	ErrModelURL           = i18n.Define("ai.model_url", http.StatusUnprocessableEntity, "Models download over https; {url} won't do.")
	ErrModelSize          = i18n.Define("ai.model_size", http.StatusUnprocessableEntity, "Give the model file's size in bytes, which its download is checked against.")
	ErrNoModel            = i18n.Define("ai.no_model", http.StatusConflict, "No model is set up for the assistant. Add a provider or download a local model in its settings.")
	ErrModelRef           = i18n.Define("ai.model_ref", http.StatusUnprocessableEntity, "{model} isn't a model of a provider set up here, or the local model.")
	ErrProviderNotAllowed = i18n.Define("ai.provider_not_allowed", http.StatusForbidden, "This account's people may not use {provider}.")
	ErrLocalOnly          = i18n.Define("ai.local_only", http.StatusForbidden, "Only local models may be used here, and {model} isn't one.")
	ErrBudgetSpent        = i18n.Define("ai.budget_spent", http.StatusTooManyRequests, "The account used its {budget} assistant tokens for this month.")
	ErrAccessDisabled     = i18n.Define("ai.access_disabled", http.StatusForbidden, "The assistant is turned off for this account.")
	ErrAppsKeptAway       = i18n.Define("ai.apps_kept_away", http.StatusForbidden, "This account's assistant is kept to local models or some providers, which an outside app's model isn't, so outside apps can't use its tools.")
	ErrConversationGone   = i18n.Define("ai.conversation_not_found", http.StatusNotFound, "There is no such conversation.")
	ErrBusy               = i18n.Define("ai.busy", http.StatusConflict, "The assistant is still answering in this conversation. Wait for it, or stop it.")
	ErrNoApproval         = i18n.Define("ai.approval_not_found", http.StatusNotFound, "Nothing is waiting for your approval with that ID.")
	ErrReadOnly           = i18n.Define("ai.read_only", http.StatusConflict, "The conversation is read-only, so nothing proposed in it runs. Change its mode first.")
	ErrProviderFailed     = i18n.Define("ai.provider_failed", http.StatusBadGateway, "{provider} answered with an error: {reason}")
	ErrLocalUnavailable   = i18n.Define("ai.local_unavailable", http.StatusServiceUnavailable, "The local model service isn't set up, or didn't answer.")
	ErrDiagnosisUnknown   = i18n.Define("ai.diagnosis_unknown", http.StatusUnprocessableEntity, "{check} isn't a diagnosis the assistant runs.")
	ErrModelInUse         = i18n.Define("ai.model_in_use", http.StatusConflict, "The local model service answers with {model}. Use another model, or turn the service off, to delete this one.")
	ErrModelNotReady      = i18n.Define("ai.model_not_ready", http.StatusConflict, "{model} isn't downloaded and verified yet.")
	ErrArchitecture       = i18n.Define("ai.architecture", http.StatusUnprocessableEntity, "llama.cpp publishes no build for {arch} servers.")
	ErrContextShort       = i18n.Define("ai.context_short", http.StatusUnprocessableEntity, "A context of {tokens} tokens can't hold the assistant's instructions, its tools and a question. Keep at least 2048, or leave it empty.")
	ErrShellOff           = i18n.Define("ai.shell_off", http.StatusForbidden, "The assistant's shell tool is turned off.")
	ErrEmptyMessage       = i18n.Define("ai.empty_message", http.StatusUnprocessableEntity, "Write something for the assistant to answer.")
	ErrShellConfirm       = i18n.Define("ai.shell_confirm", http.StatusConflict, "Shell commands run from their own approval, which asks you to confirm it's you.")
	ErrMCPRequest         = i18n.Define("ai.mcp_request", http.StatusBadRequest, "That isn't a JSON-RPC message the MCP server takes.")
	ErrPlanAsks           = i18n.Define("ai.plan_asks", http.StatusConflict, "The change holds {what}, which waits for a person's approval, so nothing was changed.")
)
