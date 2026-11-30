package cluster

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors the module answers with. Each has the same English text in
// ui/src/modules/cluster/messages/errors/en.json as error.<code>.
var (
	ErrServerTaken        = i18n.Define("cluster.server_taken", http.StatusConflict, "A server called {value} is in the cluster already.")
	ErrAlreadyJoined      = i18n.Define("cluster.already_joined", http.StatusConflict, "{server} has joined the cluster already, so it needs no join token. Remove it and add it again to join it anew.")
	ErrNotPlaceable       = i18n.Define("cluster.not_placeable", http.StatusUnprocessableEntity, "Nothing new can go on {server}: {reason}.")
	ErrNoServer           = i18n.Define("cluster.no_server", http.StatusUnprocessableEntity, "{server} isn't a server of the cluster.")
	ErrNoCapacity         = i18n.Define("cluster.no_capacity", http.StatusConflict, "No server of the cluster has room for it: {reason}.")
	ErrHubUnavailable     = i18n.Define("cluster.hub_unavailable", http.StatusServiceUnavailable, "The cluster's hub isn't running, so servers can't join or connect: {reason}.")
	ErrServerOffline      = i18n.Define("cluster.server_offline", http.StatusConflict, "{server} doesn't answer: its agent isn't connected to the panel.")
	ErrSkew               = i18n.Define("cluster.version_skew", http.StatusConflict, "{server} runs Racksail {version}, which this panel ({panel}) doesn't work with: {reason}.")
	ErrUpgrade            = i18n.Define("cluster.upgrade_failed", http.StatusConflict, "The panel can't upgrade {server}: {reason}.")
	ErrServerHosts        = i18n.Define("cluster.server_hosts", http.StatusConflict, "{count} resources are still placed on {server}, such as {example}. Remove them, or move those that can move to other servers, before removing it.")
	ErrServerPanel        = i18n.Define("cluster.server_panel_standby", http.StatusConflict, "{server} keeps the standby panel. Have the standby panel use another server, or remove it, before removing {server}.")
	ErrServerMoving       = i18n.Define("cluster.server_moving", http.StatusConflict, "The move {move} of the account {account} still uses {server}. Let it finish, or remove it, before removing {server}.")
	ErrTokenByHand        = i18n.Define("cluster.token_by_hand", http.StatusForbidden, "Join tokens are made only by adding a server or giving it a new join token, which needs the cluster.server.join permission.")
	ErrMoveAccount        = i18n.Define("cluster.move_account", http.StatusUnprocessableEntity, "{account} isn't an account here, so it can't move.")
	ErrMoveSame           = i18n.Define("cluster.move_same", http.StatusUnprocessableEntity, "The account {account} already runs on that server.")
	ErrMoveBusy           = i18n.Define("cluster.move_busy", http.StatusConflict, "The account {account} is moving already; finish or remove that move first.")
	ErrMoveFailover       = i18n.Define("cluster.move_failover", http.StatusConflict, "The standby pair {name} is failing over or back, which moves the accounts between its servers itself; move the account {account} once it is done.")
	ErrMoveStage          = i18n.Define("cluster.move_stage", http.StatusConflict, "The move can't do that while it is {stage}.")
	ErrMoveResource       = i18n.Define("cluster.move_resource", http.StatusConflict, "{resource} doesn't run on its new server: {reason}.")
	ErrMoveDatabaseServer = i18n.Define("cluster.move_database_server", http.StatusConflict, "The account {account} has a database server of its own, {server}, which runs beside its files and doesn't move between servers. Move its databases to a shared server first, or keep the account where it is.")
	ErrMoveServed         = i18n.Define("cluster.move_served", http.StatusConflict, "The account {account} has an app at {host} with the panel's sign-in in front, which only the panel's own server can put there, so moving it to {server} would take it offline. Publish it for everyone if it has a sign-in of its own, or keep the account on the panel's server.")
	ErrMoveBuilt          = i18n.Define("cluster.move_built", http.StatusConflict, "The account {account} has the site {site}, whose runtime comes from the builder, which builds and keeps runtimes on the panel's own server alone, so the site wouldn't start on {server}. Have the site use a stock runtime, or keep the account on the panel's server.")
	ErrBuiltElsewhere     = i18n.Define("cluster.built_elsewhere", http.StatusUnprocessableEntity, "The site {site} runs on {server}, but the builder builds and keeps runtimes on the panel's own server alone, so a runtime from it can't run the site there. Use a stock runtime, or move the account to the panel's server first.")
	ErrMachineElsewhere   = i18n.Define("cluster.machine_elsewhere", http.StatusUnprocessableEntity, "The machine {machine} can't run on {server}: {reason}. Keep it on the panel's own server, or take those out first.")
	ErrStandbyTaken       = i18n.Define("cluster.standby_taken", http.StatusConflict, "There is already a standby pair called {value}.")
	ErrStandbyPaired      = i18n.Define("cluster.standby_paired", http.StatusConflict, "One of the servers is in the standby pair {name} already; a server is in one pair at most.")
	ErrStandbyState       = i18n.Define("cluster.standby_state", http.StatusConflict, "The standby pair can't do that while it is {state}.")
	ErrStandbyDatabase    = i18n.Define("cluster.standby_database", http.StatusConflict, "The dump of {database} didn't load: {reason}.")
	ErrStandbyAddress     = i18n.Define("cluster.standby_address", http.StatusUnprocessableEntity, "{address} isn't a failover address, so it can't move to the standby.")
	ErrArchitecture       = i18n.Define("cluster.architecture", http.StatusUnprocessableEntity, "Litestream has no build for {arch} servers.")
	ErrPanelStandbyBehind = i18n.Define("cluster.panel_standby_behind", http.StatusServiceUnavailable, "The panel's replica hasn't reached the standby panel on {server} for {minutes, plural, one {# minute} other {# minutes}}, so the standby is that far behind.")
	ErrLitestreamDown     = i18n.Define("cluster.litestream_down", http.StatusServiceUnavailable, "Litestream hasn't run on the panel's server for {minutes, plural, one {# minute} other {# minutes}}, so the replica doesn't follow the panel's database: {reason}.")
	ErrPanelPromoted      = i18n.Define("cluster.panel_standby_promoted", http.StatusConflict, "{server} is the panel now, so the standby panel ships nothing there. Have it name another server of the cluster, or remove it.")
	ErrStandbyBehind      = i18n.Define("cluster.standby_behind", http.StatusServiceUnavailable, "The standby pair {name} hasn't copied for {minutes, plural, one {# minute} other {# minutes}}, longer than three of its copies take.")
	ErrStandbyCopyFirst   = i18n.Define("cluster.standby_copy_first", http.StatusConflict, "The standby pair {name} already ran accounts on the standby in a failover that failed, which a copy of the primary no longer holds; fail over again without copying first.")
	ErrStandbyPrimaryUp   = i18n.Define("cluster.standby_primary_up", http.StatusConflict, "The primary of the standby pair {name}, {server}, answers while the standby serves its accounts, of which no copies are made until the pair fails back: fail back soon.")
	ErrStandbyNotFrozen   = i18n.Define("cluster.standby_not_frozen", http.StatusConflict, "{server}, the primary of the standby pair {name}, may still run what it ran for the accounts the standby serves, since freezing it there failed: {reason}")
	ErrStandbyHeld        = i18n.Define("cluster.standby_held", http.StatusConflict, "The panel doesn't reach {server}, the primary of the standby pair {name}, but the standby reaches its websites, so the pair doesn't fail over on its own while they still serve visitors.")
	ErrStandbyUnchecked   = i18n.Define("cluster.standby_unchecked", http.StatusConflict, "The panel doesn't reach {server}, the primary of the standby pair {name}, and the standby couldn't tell whether its websites still answer, so the pair doesn't fail over on its own: {reason}")
	ErrStandbyOldCopy     = i18n.Define("cluster.standby_old_copy", http.StatusConflict, "Deleting {resource} now would leave its other copy on {server}, which keeps it until the standby pair {name} fails back. Fail back first, or remove the pair if its primary is gone for good.")
)
