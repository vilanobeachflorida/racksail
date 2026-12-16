package backups

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// The module's errors. Every code has a message in
// ui/src/modules/backups/messages/en.json.
var (
	ErrArchitecture  = i18n.Define("backups.architecture", http.StatusUnprocessableEntity, "restic publishes no build for {arch} servers.")
	ErrNoKey         = i18n.Define("backups.no_key", http.StatusConflict, "Backups need the backup key first. Make it under Backups, Key, and keep it somewhere safe.")
	ErrKeyManaged    = i18n.Define("backups.key_managed", http.StatusForbidden, "The backup key is only made and replaced through the key ceremony, which shows it once.")
	ErrCeremonyGone  = i18n.Define("backups.ceremony_gone", http.StatusNotFound, "That key was shown too long ago, or to someone else. Make a new one.")
	ErrCeremonyTyped = i18n.Define("backups.ceremony_mismatch", http.StatusUnprocessableEntity, "What you typed isn't the key that was shown. Paste or type it as you saved it.")
	ErrDestTaken     = i18n.Define("backups.destination_taken", http.StatusConflict, "There is already a destination called {value}.")
	ErrPolicyTaken   = i18n.Define("backups.policy_taken", http.StatusConflict, "There is already a policy called {value}.")
	ErrSchedTaken    = i18n.Define("backups.schedule_taken", http.StatusConflict, "There is already a snapshot schedule called {value}.")
	ErrReplTaken     = i18n.Define("backups.replication_taken", http.StatusConflict, "There is already a replication called {value}.")
	ErrDestination   = i18n.Define("backups.destination_unknown", http.StatusUnprocessableEntity, "{destination} isn't a destination of this server.")
	ErrNothing       = i18n.Define("backups.nothing_to_back_up", http.StatusUnprocessableEntity, "The {what} takes nothing. Choose the server, accounts, resources or paths.")
	ErrTargetPath    = i18n.Define("backups.target_path", http.StatusUnprocessableEntity, "{path} isn't a directory Racksail keeps data in: use one under /srv/racksail or /mnt/racksail.")
	ErrNoPoint       = i18n.Define("backups.point_not_found", http.StatusNotFound, "There's no restore point {point}.")
	ErrPointOf       = i18n.Define("backups.point_scope", http.StatusForbidden, "The restore point {point} holds another account's data, which this restore can't use.")
	ErrRestoreTo     = i18n.Define("backups.restore_target", http.StatusUnprocessableEntity, "The restore can't go there: {reason}.")
	ErrRestoreWhat   = i18n.Define("backups.restore_nothing", http.StatusUnprocessableEntity, "Say what to restore: files and folders, or resources the restore point holds.")
	ErrNotInPoint    = i18n.Define("backups.not_in_point", http.StatusUnprocessableEntity, "The restore point {point} doesn't hold {what}.")
	ErrRestic        = i18n.Define("backups.restic_failed", http.StatusBadGateway, "restic couldn't {action} at {destination}: {reason}")
	ErrWrongKey      = i18n.Define("backups.wrong_key", http.StatusConflict, "The repository at {destination} opens with another key. Give the destination a location of its own, or the key it was made with.")
	ErrLocked        = i18n.Define("backups.repository_locked", http.StatusConflict, "Something else is using the repository at {destination}. Try again once it is done, or unlock it if nothing is.")
	ErrNoRepository  = i18n.Define("backups.no_repository", http.StatusNotFound, "There's no repository at {destination}.")
	ErrHostKey       = i18n.Define("backups.host_key", http.StatusUnprocessableEntity, "{host} answered with no key, or one that isn't valid: {reason}.")
	ErrRunning       = i18n.Define("backups.running", http.StatusConflict, "The {what} is running already. Wait for it to end.")
	ErrNoServers     = i18n.Define("backups.no_servers", http.StatusConflict, "Replication reaches other servers through Multi-server, which is off. Turn on Multi-server to replicate.")
	ErrSameServer    = i18n.Define("backups.same_server", http.StatusUnprocessableEntity, "A replica goes to another server than the one it comes from.")
	ErrNoStandby     = i18n.Define("backups.no_standby", http.StatusUnprocessableEntity, "{server} isn't a server of the cluster. Choose one of the servers that joined it.")
	ErrImportAway    = i18n.Define("backups.import_elsewhere", http.StatusConflict, "{what} runs on {server}, another server of the cluster, and archives are imported only into accounts on the panel's own server. Move the account there first.")
	ErrUnreachable   = i18n.Define("backups.unreachable", http.StatusBadGateway, "{server} can't be reached: {reason}.")
	ErrLocalAway     = i18n.Define("backups.local_elsewhere", http.StatusConflict, "{what} runs on {server}, and {destination} keeps its backups on the panel's own server, out of that server's reach. Use a destination that server reaches over the network.")
	ErrSnapshotAway  = i18n.Define("backups.snapshot_elsewhere", http.StatusConflict, "The restore point's snapshots are on {server}, and {what} runs on {target} now. Restore it from a backup instead.")
	ErrNotReady      = i18n.Define("backups.archive_not_ready", http.StatusConflict, "The archive isn't ready yet. It can be downloaded once it is made.")
	ErrBadArchive    = i18n.Define("backups.bad_archive", http.StatusUnprocessableEntity, "The archive can't be read: {reason}.")
	ErrProvider      = i18n.Define("backups.provider", http.StatusUnprocessableEntity, "The destination's provider {provider} answered with what Racksail can't use: {reason}.")
	ErrServerRestore = i18n.Define("backups.server_restore", http.StatusConflict, "The server can't be restored: {reason}.")
	ErrNoPolicy      = i18n.Define("backups.no_policy", http.StatusConflict, "No backup policy takes this account yet, so it can't be backed up now. Ask whoever runs the server to add it to one.")
	ErrSecrets       = i18n.Define("backups.secrets", http.StatusUnprocessableEntity, "The archive's secrets can't be read with the key given: {reason}.")
	ErrStorageNeeded = i18n.Define("backups.storage_needed", http.StatusConflict, "A destination on a storage pool needs the Storage module: {reason}.")
	ErrTooSoon       = i18n.Define("backups.too_soon", http.StatusTooManyRequests, "The account's plan, {plan}, backs it up {frequency, select, hourly {every hour} daily {every day} weekly {every week} other {{frequency}}}, and it was last backed up on request at {last}. It can be backed up on request again from {next}.")
	ErrCopyKey       = i18n.Define("backups.copy_key", http.StatusUnprocessableEntity, "This key doesn't open the copy. Use the backup key of the server the copy is from, as you saved it.")
	ErrCopyFile      = i18n.Define("backups.copy_file", http.StatusUnprocessableEntity, "This isn't a copy of a panel's settings, or it is damaged.")
	ErrCopyNewer     = i18n.Define("backups.copy_newer", http.StatusConflict, "The copy is from a newer version of Racksail than this one. Update Racksail first.")
	ErrImportTooBig  = i18n.Define("backups.import_too_big", http.StatusRequestEntityTooLarge, "The archive unpacks to {over, select, yes {more than {size}} other {{size}}}, and {limit, select, plan {the account's plan leaves room for {room}} other {the server has room for {room}}}.")
)
