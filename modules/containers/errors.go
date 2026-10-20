package containers

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors. Each has a message with the same words in the UI's catalog, as
// error.<code>.
var (
	ErrNameTaken           = i18n.Define("containers.name_taken", http.StatusConflict, "{value} is already the name of another one here.")
	ErrNameClash           = i18n.Define("containers.name_clash", http.StatusConflict, "{name} would have the same container name as {other}. Choose another name.")
	ErrBadImage            = i18n.Define("containers.bad_image", http.StatusUnprocessableEntity, "{image} isn't an image reference: {reason}.")
	ErrRiskNotAccepted     = i18n.Define("containers.risk_not_accepted", http.StatusUnprocessableEntity, "{setting} gives the containers {what}. Accept the risk by adding {risk} to acceptRisks to go ahead.")
	ErrServerOnly          = i18n.Define("containers.server_only", http.StatusUnprocessableEntity, "Only the server's own apps can {what}; an account's apps run in its own rootless Podman.")
	ErrPortTaken           = i18n.Define("containers.port_taken", http.StatusConflict, "Port {port}/{protocol} is already published by {owner}.")
	ErrSecretUnset         = i18n.Define("containers.secret_unset", http.StatusUnprocessableEntity, "The secret variable {name} has no value. Set it with the other secret variables, or stop naming it.")
	ErrAccountPort         = i18n.Define("containers.account_port", http.StatusUnprocessableEntity, "An account's apps publish ports from {first} to {last}, which nothing else on the server uses. Choose a port in that range.")
	ErrPathNotAllowed      = i18n.Define("containers.path_not_allowed", http.StatusUnprocessableEntity, "{path} can't be used: {reason}.")
	ErrNetworkMissing      = i18n.Define("containers.network_missing", http.StatusUnprocessableEntity, "The network {network} isn't one of this owner's container networks. Create it first, or choose another.")
	ErrNetworkInUse        = i18n.Define("containers.network_in_use", http.StatusConflict, "The network {network} is used by {users}. Move them to another network first.")
	ErrRuntimeInUse        = i18n.Define("containers.runtime_in_use", http.StatusConflict, "The server's apps, stacks and networks run in {runtime}, and they can't move to another engine. Remove them first to change the engine.")
	ErrDataPathInUse       = i18n.Define("containers.data_path_in_use", http.StatusConflict, "Apps keep their data in {path}. Move or remove them before the app data location changes.")
	ErrEngineStopped       = i18n.Define("containers.engine_stopped", http.StatusConflict, "{engine} isn't running. Turn the Containers module on, or wait for it to start.")
	ErrEngineFailed        = i18n.Define("containers.engine_failed", http.StatusBadGateway, "{engine} refused: {reason}.")
	ErrComposeInvalid      = i18n.Define("containers.compose_invalid", http.StatusUnprocessableEntity, "The compose file can't be used: {reason}.")
	ErrTemplateInvalid     = i18n.Define("containers.template_invalid", http.StatusUnprocessableEntity, "The template can't be read: {reason}.")
	ErrNoPreviousImage     = i18n.Define("containers.no_previous_image", http.StatusConflict, "{name} has run no earlier image to roll back to.")
	ErrDatabaseUnreachable = i18n.Define("containers.database_unreachable", http.StatusConflict, "The database of {name} is reached only through its server's socket, which containers aren't given. The Databases module has to offer it over the network.")
	ErrDatabasesOff        = i18n.Define("containers.databases_off", http.StatusConflict, "{name} asks for a database, which the Databases module makes. Turn it on first.")
	ErrShareUnavailable    = i18n.Define("containers.share_unavailable", http.StatusConflict, "Where the share {share} is isn't known, because the Storage module is off. Turn it on to mount shares.")
	ErrNotAShare           = i18n.Define("containers.not_a_share", http.StatusUnprocessableEntity, "{share} isn't a file share this app may mount. Choose one of its owner's shares.")
	ErrNotRunning          = i18n.Define("containers.not_running", http.StatusConflict, "{name} isn't running. Start it first.")
	ErrServiceUnknown      = i18n.Define("containers.service_unknown", http.StatusNotFound, "The stack {stack} has no service called {service}.")
	ErrWebSocket           = i18n.Define("containers.websocket_required", http.StatusUpgradeRequired, "This opens a terminal over a WebSocket. Connect with a WebSocket client, such as the panel's console.")
	ErrExecUnavailable     = i18n.Define("containers.exec_unavailable", http.StatusNotImplemented, "The agent this panel talks to can't run commands in containers.")
	ErrFollowUnavailable   = i18n.Define("containers.follow_unavailable", http.StatusNotImplemented, "The agent this panel talks to can't follow what containers write.")
	ErrWebUnreachable      = i18n.Define("containers.web_unreachable", http.StatusUnprocessableEntity, "Apps with their own address on the LAN are reached at that address, which the edge can't reach, so their web interface can't be published. Reach it at its LAN address instead.")
	ErrNoLocalPort         = i18n.Define("containers.no_local_port", http.StatusConflict, "Every port the server keeps for web interfaces is taken. Remove an app's web interface first.")
	ErrNoSnapshot          = i18n.Define("containers.no_snapshot", http.StatusConflict, "There is no snapshot of {name}'s data from before an update to put back. Roll back without its data.")
	ErrNoParent            = i18n.Define("containers.no_parent", http.StatusUnprocessableEntity, "The server has no LAN bridge or main interface to put the network on. Name the interface in parent.")
	ErrCheckFailed         = i18n.Define("containers.check_failed", http.StatusBadGateway, "The registry of {image} couldn't be asked: {reason}.")
	// ErrSettingsRefused and ErrSettingsRolledBack are settings an engine
	// didn't take: refused when it read them, before they were written, or
	// put back after it didn't come back with them.
	ErrSettingsRefused    = i18n.Define("containers.settings_refused", http.StatusUnprocessableEntity, "{engine} refused its new settings: {reason}. They weren't written, and the ones before stay.")
	ErrSettingsRolledBack = i18n.Define("containers.settings_rolled_back", http.StatusBadGateway, "{engine} didn't come back with its new settings, so the ones before were put back: {reason}.")
)
