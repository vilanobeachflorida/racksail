package containers

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors. Each has a message with the same words in the UI's catalog, as
// error.<code>, and parameters that are names, numbers and paths, never
// words, so every language says them in its own.
var (
	ErrNameTaken           = i18n.Define("containers.name_taken", http.StatusConflict, "{value} is already the name of another one here.")
	ErrNameClash           = i18n.Define("containers.name_clash", http.StatusConflict, "{name} would give a container the name {container}, which another app or stack here has already. Choose another name.")
	ErrBadImage            = i18n.Define("containers.bad_image", http.StatusUnprocessableEntity, "{image} isn't an image reference. Use one such as nginx:1.27 or ghcr.io/owner/image:tag.")
	ErrPortTaken           = i18n.Define("containers.port_taken", http.StatusConflict, "Port {port}/{protocol} is already published by {name}. Choose another port.")
	ErrPortTakenElsewhere  = i18n.Define("containers.port_taken_elsewhere", http.StatusConflict, "Port {port}/{protocol} is already taken on this server. Choose another port.")
	ErrSecretUnset         = i18n.Define("containers.secret_unset", http.StatusUnprocessableEntity, "The secret variable {name} has no value. Set it with the other secret variables, or stop naming it.")
	ErrAccountPort         = i18n.Define("containers.account_port", http.StatusUnprocessableEntity, "An account's apps publish ports from {first} to {last}, which the panel gives nothing else. Choose a port in that range.")
	ErrPathNotClean        = i18n.Define("containers.path_not_clean", http.StatusUnprocessableEntity, "{path} can't be used: use a clean absolute path, such as /srv/racksail/media.")
	ErrPathOutsideAccount  = i18n.Define("containers.path_outside_account", http.StatusUnprocessableEntity, "{path} can't be used: an account's apps keep their data in, and mount directories of, the account's own directory.")
	ErrPathInAccount       = i18n.Define("containers.path_in_account", http.StatusUnprocessableEntity, "{path} can't be used: it is in an account's directory.")
	ErrDataDirPlace        = i18n.Define("containers.data_dir_place", http.StatusUnprocessableEntity, "{path} can't be used: deleting the app or stack deletes its data directory with everything in it, so it is a directory of its own, such as one in {root}.")
	ErrDataDirInUse        = i18n.Define("containers.data_dir_in_use", http.StatusConflict, "{path} can't be used: {name} keeps its data there, in it or around it, and deleting either would delete the other's.")
	ErrPathOutsideData     = i18n.Define("containers.path_outside_data", http.StatusUnprocessableEntity, "{path} can't be used: the server's apps keep their data in, and mount directories of, /srv/racksail or a data disk under /mnt/racksail.")
	ErrPathReserved        = i18n.Define("containers.path_reserved", http.StatusUnprocessableEntity, "{path} can't be used: it holds Racksail's own sockets.")
	ErrHostPathMissing     = i18n.Define("containers.host_path_missing", http.StatusUnprocessableEntity, "{path} isn't on the server, so it can't be mounted into a container. Make it first, or choose a path that is there.")
	ErrNetworkMissing      = i18n.Define("containers.network_missing", http.StatusUnprocessableEntity, "The network {network} isn't one of this owner's container networks. Create it first, or choose another.")
	ErrNetworkInUse        = i18n.Define("containers.network_in_use", http.StatusConflict, "The network {network} is used by {users}. Move them to another network first.")
	ErrRuntimeInUse        = i18n.Define("containers.runtime_in_use", http.StatusConflict, "The server's apps, stacks and networks run in {runtime}, and they can't move to another engine. Remove them first to change the engine.")
	ErrDataPathInUse       = i18n.Define("containers.data_path_in_use", http.StatusConflict, "Apps keep their data in {path}. Move or remove them before the app data location changes.")
	ErrDataPoolSet         = i18n.Define("containers.data_pool_set", http.StatusConflict, "The app data volume stays on the storage pool it was made on. To use another pool, clear the storage pool once no app or stack keeps its data there, then choose the new one.")
	ErrEngineStopped       = i18n.Define("containers.engine_stopped", http.StatusConflict, "{engine} isn't running. Turn the Containers module on, or wait for it to start.")
	ErrEngineFailed        = i18n.Define("containers.engine_failed", http.StatusBadGateway, "{engine} refused: {reason}.")
	ErrAccountStopped      = i18n.Define("containers.account_engine_stopped", http.StatusConflict, "The Podman of the account {account} isn't running. Turn the Containers module on, or wait for it to start.")
	ErrAccountFailed       = i18n.Define("containers.account_engine_failed", http.StatusBadGateway, "The Podman of the account {account} refused: {reason}.")
	ErrComposeInvalid      = i18n.Define("containers.compose_invalid", http.StatusUnprocessableEntity, "The compose file can't be used: {reason}.")
	ErrTemplateInvalid     = i18n.Define("containers.template_invalid", http.StatusUnprocessableEntity, "The template can't be read: {reason}.")
	ErrNoPreviousImage     = i18n.Define("containers.no_previous_image", http.StatusConflict, "{name} has run no earlier image to roll back to.")
	ErrDatabaseUnreachable = i18n.Define("containers.database_unreachable", http.StatusConflict, "The database of {name} is reached only through its server's socket, which containers aren't given. The Databases module has to offer it over the network.")
	ErrDatabasesOff        = i18n.Define("containers.databases_off", http.StatusConflict, "{name} asks for a database, which the Databases module makes. Turn it on first.")
	ErrShareUnavailable    = i18n.Define("containers.share_unavailable", http.StatusConflict, "Where the share {share} is isn't known, because the Storage module is off. Turn it on to mount shares.")
	ErrNotAShare           = i18n.Define("containers.not_a_share", http.StatusUnprocessableEntity, "{share} isn't a file share this app may mount. Choose one of the server's shares.")
	ErrNotRunning          = i18n.Define("containers.not_running", http.StatusConflict, "{name} isn't running. Start it first.")
	ErrServiceUnknown      = i18n.Define("containers.service_unknown", http.StatusNotFound, "The stack {stack} has no service called {service}.")
	ErrWebSocket           = i18n.Define("containers.websocket_required", http.StatusUpgradeRequired, "This opens a terminal over a WebSocket. Connect with a WebSocket client, such as the panel's console.")
	ErrExecUnavailable     = i18n.Define("containers.exec_unavailable", http.StatusNotImplemented, "The agent this panel talks to can't run commands in containers.")
	ErrFollowUnavailable   = i18n.Define("containers.follow_unavailable", http.StatusNotImplemented, "The agent this panel talks to can't follow what containers write.")
	ErrWebUnreachable      = i18n.Define("containers.web_unreachable", http.StatusUnprocessableEntity, "Apps with their own address on the LAN are reached at that address, which the edge can't reach, so their web interface can't be published. Reach it at its LAN address instead.")
	ErrNotPublished        = i18n.Define("containers.not_published", http.StatusConflict, "The web interface isn't published through the edge yet. Racksail publishes it again within a few minutes.")
	ErrNoLocalPort         = i18n.Define("containers.no_local_port", http.StatusConflict, "Every port the server keeps for web interfaces is taken. Remove an app's web interface first.")
	ErrNoSnapshot          = i18n.Define("containers.no_snapshot", http.StatusConflict, "There is no snapshot of {name}'s data from before an update to put back. Roll back without its data.")
	ErrNoParent            = i18n.Define("containers.no_parent", http.StatusUnprocessableEntity, "The server has no LAN bridge or main interface to put the network on. Name the interface in parent.")
	// ErrSettingsRefused and ErrSettingsRolledBack are settings an engine
	// didn't take: refused when it read them, before they were written, or
	// put back after it didn't come back with them.
	ErrSettingsRefused    = i18n.Define("containers.settings_refused", http.StatusUnprocessableEntity, "{engine} refused its new settings: {reason}. They weren't written, and the ones before stay.")
	ErrSettingsRolledBack = i18n.Define("containers.settings_rolled_back", http.StatusBadGateway, "{engine} didn't come back with its new settings, so the ones before were put back: {reason}.")
)

// What only the server's own apps may have: an account's apps run in its
// rootless Podman, which has none of it.
var (
	ErrServerOnlyPrivileged  = i18n.Define("containers.server_only_privileged", http.StatusUnprocessableEntity, "Only the server's own apps can run privileged; an account's apps run in its own rootless Podman.")
	ErrServerOnlyHostNetwork = i18n.Define("containers.server_only_host_network", http.StatusUnprocessableEntity, "Only the server's own apps can use the server's own network; an account's apps run in its own rootless Podman.")
	ErrServerOnlyDevices     = i18n.Define("containers.server_only_devices", http.StatusUnprocessableEntity, "Only the server's own apps can use devices of the server; an account's apps run in its own rootless Podman.")
	ErrServerOnlyGPU         = i18n.Define("containers.server_only_gpu", http.StatusUnprocessableEntity, "Only the server's own apps can use the server's GPU; an account's apps run in its own rootless Podman.")
	ErrServerOnlySocket      = i18n.Define("containers.server_only_socket", http.StatusUnprocessableEntity, "Only the server's own apps can control the container engine; an account's apps run in its own rootless Podman.")
	ErrServerOnlyLAN         = i18n.Define("containers.server_only_lan", http.StatusUnprocessableEntity, "Only the server's own apps can have networks on the LAN; an account's apps run in its own rootless Podman.")
	ErrServerOnlyCapability  = i18n.Define("containers.server_only_capability", http.StatusUnprocessableEntity, "Only the server's own apps can get {capability}; an account's apps run in its own rootless Podman.")
	ErrServerOnlyShares      = i18n.Define("containers.server_only_shares", http.StatusUnprocessableEntity, "Only the server's own apps can mount file shares; an account's apps run in its own rootless Podman, as the account's user, who can't reach a share's files.")
)

// Settings that weaken isolation, each with the risk acceptRisks names to
// accept it.
var (
	ErrRiskPrivileged   = i18n.Define("containers.risk_privileged", http.StatusUnprocessableEntity, "{name} runs privileged, with every privilege of the server, so it can take the server over. Accept the risk by adding privileged to acceptRisks to go ahead.")
	ErrRiskDockerSocket = i18n.Define("containers.risk_docker_socket", http.StatusUnprocessableEntity, "{name} gets the container engine's socket, and with it control of every container and through them of the server. Accept the risk by adding docker-socket to acceptRisks to go ahead.")
	ErrRiskHostNetwork  = i18n.Define("containers.risk_host_network", http.StatusUnprocessableEntity, "{name} uses the server's own network, with every address and port of the server and the services listening on its loopback. Accept the risk by adding host-network to acceptRisks to go ahead.")
	ErrRiskCapability   = i18n.Define("containers.risk_capability", http.StatusUnprocessableEntity, "{name} gets {capability}, which gives power over the server as running privileged does. Accept the risk by adding privileged to acceptRisks to go ahead.")
)

// ErrAwaitsData is what the status of an app or a stack says while a
// restore puts its data back, and why it can't be started until then.
var ErrAwaitsData = i18n.Define("containers.awaits_data", http.StatusConflict, "{name} starts once the data it works with is in place. If a restore of that failed, try it again or delete it on the Restores page of Backups; if an import from another server did, try that again or finish its migration.")

// ErrUnhealthy is what the status of an app or a stack says while one of
// its containers fails its health check: it is degraded until the check
// passes again.
var ErrUnhealthy = i18n.Define("containers.unhealthy", http.StatusServiceUnavailable, "The health check of {container} fails.")

// ErrRestarting and ErrRestartingSaid are what the status of an app or a
// stack says while one of its containers keeps stopping and its engine
// keeps starting it again: it is degraded until the container stays up,
// and what the container last wrote, when it wrote anything, says why.
var (
	ErrRestarting     = i18n.Define("containers.restarting", http.StatusServiceUnavailable, "The container {container} keeps stopping, and the engine keeps starting it again.")
	ErrRestartingSaid = i18n.Define("containers.restarting_said", http.StatusServiceUnavailable, "The container {container} keeps stopping, and the engine keeps starting it again. It last said: {lines}")
)
