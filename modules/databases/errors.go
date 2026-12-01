package databases

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors the module answers with. Each has the same English text in
// ui/src/modules/databases/messages/en.json as error.<code>.
var (
	ErrServerTaken      = i18n.Define("databases.server_taken", http.StatusConflict, "A database server called {value} exists already.")
	ErrPortTaken        = i18n.Define("databases.port_taken", http.StatusConflict, "Another database server listens on port {value} already.")
	ErrDatabaseTaken    = i18n.Define("databases.database_taken", http.StatusConflict, "The server {server} has a database called {name} already.")
	ErrUserTaken        = i18n.Define("databases.user_taken", http.StatusConflict, "The server {server} has a user called {name} already.")
	ErrNotSQL           = i18n.Define("databases.not_sql", http.StatusUnprocessableEntity, "{engine} keeps no databases or users; use it as a cache.")
	ErrOtherAccount     = i18n.Define("databases.other_account", http.StatusUnprocessableEntity, "{what} belongs to another account's dedicated server.")
	ErrNamePrefix       = i18n.Define("databases.name_prefix", http.StatusUnprocessableEntity, "Names on a shared server start with the account's name and an underscore, such as {example}.")
	ErrNoRemoteAccess   = i18n.Define("databases.no_remote_access", http.StatusUnprocessableEntity, "The server {server} only listens on this machine. Turn on its remote access before letting users connect from elsewhere.")
	ErrSwitchFamily     = i18n.Define("databases.switch_family", http.StatusUnprocessableEntity, "A {from} server can switch to another engine of its family or a newer version, not to {to}.")
	ErrSwitchBlocked    = i18n.Define("databases.switch_blocked", http.StatusConflict, "The server can't switch to {target} yet: {problems}.")
	ErrNoUserForAdminer = i18n.Define("databases.adminer_no_user", http.StatusConflict, "{database} has no user who may change it, which Adminer signs in as. Give a user all access to it first.")
	ErrAdminerNotReady  = i18n.Define("databases.adminer_not_ready", http.StatusConflict, "Adminer isn't ready yet. Set it up, or wait for it to finish starting.")
	ErrAdminerNoEdge    = i18n.Define("databases.adminer_no_edge", http.StatusConflict, "Adminer is reached through the edge, which isn't available on this server, so databases can't be opened in it.")
	ErrFilesElsewhere   = i18n.Define("databases.files_elsewhere", http.StatusConflict, "{database} is on a database server on {server}, and its account's files are on another server of the cluster, so it can't import a file from them or export one into them. Its dumps are kept beside it.")
	ErrCopyElsewhere    = i18n.Define("databases.copy_elsewhere", http.StatusConflict, "{source} is on a database server on {from} and {database} on one on {to}, and a database is copied between database servers on the same server of the cluster.")
	ErrAdminerElsewhere = i18n.Define("databases.adminer_elsewhere", http.StatusConflict, "{database} is on a database server that runs on {server}, and Adminer runs on the panel's own server, where it opens the databases of the servers that run there.")
	ErrNoDump           = i18n.Define("databases.no_dump", http.StatusNotFound, "{database} has no dump called {dump}.")
	ErrBadPath          = i18n.Define("databases.bad_path", http.StatusUnprocessableEntity, "{path} isn't a file in the account's directory: {reason}.")
	ErrCloneFamily      = i18n.Define("databases.clone_family", http.StatusUnprocessableEntity, "{source} runs on {from}, so its copy needs a server of the same family, not {to}.")
	ErrNoEngine         = i18n.Define("databases.no_engine", http.StatusUnprocessableEntity, "There is no {engine} server to put the database on, and none can be made for it here.")
	ErrUnknownServer    = i18n.Define("databases.unknown_server", http.StatusUnprocessableEntity, "{server} isn't a database server.")
	ErrVendorKey        = i18n.Define("databases.vendor_key", http.StatusBadGateway, "The key {key} isn't the one Racksail trusts for {vendor}: its fingerprint is {fingerprint}.")
	ErrNotRunning       = i18n.Define("databases.not_running", http.StatusConflict, "The database server {server} isn't answering. Check that it runs, then try again.")
	ErrCacheNoSignIn    = i18n.Define("databases.cache_no_sign_in", http.StatusUnprocessableEntity, "Memcached runs without a sign-in, which few of its clients could use, so a cache for {owner} would be open to every account on this server. Use Valkey for it.")
	ErrNoBuild          = i18n.Define("databases.no_build", http.StatusUnprocessableEntity, "{engine} has no build for {arch} servers. Choose another version.")
	ErrCloneBlocked     = i18n.Define("databases.clone_blocked", http.StatusConflict, "{source} can't be copied to {target} yet: {problems}.")
	ErrWriteLocked      = i18n.Define("databases.write_locked", http.StatusConflict, "{database} is over its quota, so writes to it are locked. Make room in it or raise its quota first.")
	ErrNoClusterAddress = i18n.Define("databases.no_cluster_address", http.StatusConflict, "The server the database server {server} runs on has no address the cluster's other servers reach it at.")
	ErrCacheElsewhere   = i18n.Define("databases.cache_elsewhere", http.StatusConflict, "The cache {server} runs on another server than what uses it, and a cache is reached beside it alone.")
	ErrGrantTooWide     = i18n.Define("databases.grant_too_wide", http.StatusForbidden, "You may let users read {name}, but not change it, because you can't change it yourself.")
	ErrNoReplicaWanted  = i18n.Define("databases.no_replica_wanted", http.StatusConflict, "The database server {server} keeps no replica on another server of the cluster.")
	ErrReplicaSeed      = i18n.Define("databases.replica_seed", http.StatusConflict, "The replica of {server} couldn't be seeded: {reason}.")
	ErrReplicaMissing   = i18n.Define("databases.replica_missing", http.StatusConflict, "The database server {server} has no replica to take over from it yet.")
	ErrReplicaBehind    = i18n.Define("databases.replica_behind", http.StatusConflict, "The replica of {server} didn't catch up with it within two minutes, so it doesn't take over, and the server takes writes again: {reason}.")
	ErrReplicaManaged   = i18n.Define("databases.replica_managed", http.StatusForbidden, "Where a database server keeps a replica is set by the standby pair of the server it runs on, not by hand. To keep replicas, pair that server with a standby in the Multi-server module.")
)
