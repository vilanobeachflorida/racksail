package dns

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors the DNS module answers with. Each has a message of the same
// English text in ui/src/modules/dns/messages/errors/en.json, as
// error.<code>, which only other languages load: in English the panel's
// answer explains the error itself.
var (
	ErrZoneTaken         = i18n.Define("dns.zone_taken", http.StatusConflict, "{value} is already a zone on this server.")
	ErrZoneMissing       = i18n.Define("dns.zone_missing", http.StatusUnprocessableEntity, "The zone {zone} doesn't exist or is being deleted.")
	ErrZoneScope         = i18n.Define("dns.zone_scope", http.StatusUnprocessableEntity, "A record belongs to whoever its zone {zone} belongs to.")
	ErrZoneNested        = i18n.Define("dns.zone_nested", http.StatusConflict, "{name} can't be a zone here: the zone {zone} on this server belongs to someone else.")
	ErrNameInUse         = i18n.Define("dns.name_in_use", http.StatusConflict, "{zone} can't be a zone here: someone else's site or mail domain on this server uses {name}.")
	ErrServerName        = i18n.Define("dns.server_name", http.StatusConflict, "{zone} can't be a zone here: it holds this server's own name, {name}, which sites' temporary addresses are under.")
	ErrReverseOwned      = i18n.Define("dns.reverse_owned", http.StatusForbidden, "{zone} is a reverse zone, which only the server's administrators create, for the address blocks the server owns.")
	ErrPublicSuffix      = i18n.Define("dns.public_suffix", http.StatusUnprocessableEntity, "{name} is a public suffix, which its registry hands out names under, so it can't be a zone. Add the domain registered under it instead.")
	ErrSharedSuffix      = i18n.Define("dns.shared_suffix", http.StatusForbidden, "{name} is a domain whose owner hands out names under it to others, so only the server's administrators can make it a zone.")
	ErrDelegationCNAME   = i18n.Define("dns.delegation_cname", http.StatusConflict, "{zone} has a CNAME record at {name}. Remove it before {name} becomes a zone of its own.")
	ErrRecordInvalid     = i18n.Define("dns.record_invalid", http.StatusUnprocessableEntity, "{message}")
	ErrConnectionMissing = i18n.Define("dns.connection_missing", http.StatusUnprocessableEntity, "The connection {connection} doesn't exist, or belongs to someone else.")
	ErrProviderMissing   = i18n.Define("dns.provider_missing", http.StatusConflict, "Nothing provides the DNS service {provider}. Install the add-on that does, or choose another connection.")
	ErrProviderFailed    = i18n.Define("dns.provider_failed", http.StatusBadGateway, "{provider} answered with an error: {reason}.")
	ErrProviderZone      = i18n.Define("dns.provider_zone", http.StatusConflict, "{provider} doesn't hold the zone {zone} for this connection. Add it there first.")
	ErrNotPrimary        = i18n.Define("dns.not_primary", http.StatusConflict, "{zone} is served by an outside DNS service, which does that itself.")
	ErrUnsigned          = i18n.Define("dns.unsigned", http.StatusConflict, "{zone} isn't signed. Turn DNSSEC on for it first.")
	ErrBadZoneFile       = i18n.Define("dns.bad_zone_file", http.StatusUnprocessableEntity, "The zone file can't be read: {reason}.")
	ErrTransferFailed    = i18n.Define("dns.transfer_failed", http.StatusBadGateway, "{server} didn't hand over {zone}: {reason}.")
	ErrLookupFailed      = i18n.Define("dns.lookup_failed", http.StatusBadGateway, "Looking up {name} failed: {reason}.")
	ErrNotServed         = i18n.Define("dns.not_served", http.StatusNotFound, "No zone on this server serves {name}.")
	ErrBadBlock          = i18n.Define("dns.bad_block", http.StatusUnprocessableEntity, "{block} can't have a reverse zone: {reason}.")
	ErrNothingToImport   = i18n.Define("dns.nothing_to_import", http.StatusUnprocessableEntity, "There are no records to import.")
	ErrClusterPlacement  = i18n.Define("dns.cluster_placement", http.StatusUnprocessableEntity, "A cluster secondary is placed on the server of the cluster that serves the zones, not on this one.")
	ErrChallengeZone     = i18n.Define("dns.challenge_zone", http.StatusNotFound, "No zone on this server serves {name}, so its certificate's challenge can't be published here.")
	ErrServiceDown       = i18n.Define("dns.service_down", http.StatusServiceUnavailable, "{service} is {state}, not running.")
)
