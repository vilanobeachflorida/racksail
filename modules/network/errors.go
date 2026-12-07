package network

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors of the network module. Every code has a message with the same
// English text in ui/src/modules/network/messages/errors/en.json, which
// only other languages load: in English the panel's answers say it.
var (
	ErrInterfaceTaken     = i18n.Define("network.interface_taken", http.StatusConflict, "{value} is already one of the interfaces Racksail configures.")
	ErrAddressTaken       = i18n.Define("network.address_taken", http.StatusConflict, "{value} is already one of the server's addresses.")
	ErrInterfaceUnknown   = i18n.Define("network.interface_unknown", http.StatusUnprocessableEntity, "Racksail doesn't configure an interface or bridge called {interface}. Configure the interface first, or mark the address as configured elsewhere.")
	ErrInterfaceInUse     = i18n.Define("network.interface_in_use", http.StatusConflict, "{interface} is already used by {by}.")
	ErrSubnetTaken        = i18n.Define("network.subnet_taken", http.StatusConflict, "{subnet} overlaps the network of the bridge {bridge}.")
	ErrSubnetInUse        = i18n.Define("network.subnet_in_use", http.StatusConflict, "{subnet} overlaps {network}, a network the server is on. Pick another network for the bridge.")
	ErrNoFreeAddress      = i18n.Define("network.no_free_address", http.StatusConflict, "No address is free to dedicate. Add one, or free one that is dedicated to something else.")
	ErrNotFree            = i18n.Define("network.not_free", http.StatusConflict, "{address} isn't free to dedicate.")
	ErrNoUplink           = i18n.Define("network.no_uplink", http.StatusConflict, "None of the interfaces Racksail configures has the server's default route, so there is no interface to bridge onto the local network. Configure the interface the server reaches its network through in the network settings, or name one Racksail configures.")
	ErrNoSubnet           = i18n.Define("network.no_subnet", http.StatusConflict, "Every private network Racksail gives bridges is taken.")
	ErrChangePending      = i18n.Define("network.change_pending", http.StatusConflict, "A network change is waiting to be kept. Keep it or undo it, then try again.")
	ErrChangeWaits        = i18n.Define("network.change_waits", http.StatusConflict, "Another network change is waiting to be kept. This one is applied, with a countdown of its own, once that one is kept or undone.")
	ErrNoChangePending    = i18n.Define("network.no_change_pending", http.StatusConflict, "No network change is waiting to be kept.")
	ErrChangeGone         = i18n.Define("network.change_gone", http.StatusConflict, "That network change is no longer waiting: {reason}")
	ErrRolledBack         = i18n.Define("network.rolled_back", http.StatusConflict, "The network change wasn't kept in time, so the server went back to its previous configuration. Undo the change, or apply it again from the network settings.")
	ErrWentBack           = i18n.Define("network.went_back", http.StatusConflict, "The network change was undone from the panel, so the server is back on its previous configuration. Undo the change, or apply it again from the network settings.")
	ErrAllowed            = i18n.Define("network.allowed", http.StatusConflict, "{address} is on the allow list, so it can't be banned.")
	ErrLockout            = i18n.Define("network.lockout", http.StatusConflict, "This would shut out the address you're connected from, {address}. Leave it out, or make the change from somewhere else.")
	ErrLockoutCountry     = i18n.Define("network.lockout_country", http.StatusConflict, "{address}, which you're connected from, is in {country}. Put it on the allow list first, or leave {country} out.")
	ErrCountriesUnknown   = i18n.Define("network.countries_unknown", http.StatusConflict, "The country lists haven't been downloaded yet, so the panel can't tell whether blocking {countries} would shut you out. Refresh them first.")
	ErrCountryData        = i18n.Define("network.country_data", http.StatusBadGateway, "The countries' address lists couldn't be downloaded: {reason}")
	ErrProvider           = i18n.Define("network.provider", http.StatusBadGateway, "{provider} answered: {reason}")
	ErrNoProvider         = i18n.Define("network.no_provider", http.StatusConflict, "There is no failover provider called {provider}. It may have come from an add-on that was removed.")
	ErrNotFailover        = i18n.Define("network.not_failover", http.StatusConflict, "{address} has no failover provider to move it.")
	ErrNotAtProvider      = i18n.Define("network.not_at_provider", http.StatusConflict, "{provider} doesn't have {address}.")
	ErrBadBan             = i18n.Define("network.bad_ban", http.StatusUnprocessableEntity, "{address} isn't an address or network that can be banned.")
	ErrKeepDHCP           = i18n.Define("network.keep_dhcp", http.StatusConflict, "{interface} has its IPv4 address from DHCP. Have it ask DHCP for one, or give it an address, or the server loses the one it has.")
	ErrCantTakeOver       = i18n.Define("network.cant_take_over", http.StatusConflict, "{interface} is a {type} something else made, which Racksail can't take over. Configure what it is made of instead.")
	ErrUplinkMissing      = i18n.Define("network.uplink_missing", http.StatusConflict, "The server has no interface called {interface} to build on.")
	ErrForwardReserved    = i18n.Define("network.forward_reserved", http.StatusConflict, "The forward {forward} would send on port {port}, where {service} answers, and shut everyone out of it. Forward another port.")
	ErrOwnerForward       = i18n.Define("network.owner_forward", http.StatusForbidden, "The opening {opening} forwards a port on addresses that aren't dedicated to its account. Name addresses dedicated to it, or ask a server admin to make the forward.")
	ErrOwnerForwardTarget = i18n.Define("network.owner_forward_target", http.StatusForbidden, "The opening {opening} forwards to {address}, which isn't on a bridge it is attached to. Forward to its own address, or ask a server admin to make the forward.")
	ErrOwnerPortTaken     = i18n.Define("network.owner_port_taken", http.StatusForbidden, "The opening {opening} would open port {port} on the server's shared addresses, which {by} uses. Open it on an address dedicated to its account, or ask a server admin.")
	ErrOwnerAddress       = i18n.Define("network.owner_address", http.StatusForbidden, "The opening {opening} would open port {port} on {address}, which isn't one of the addresses its account is reached at. Open it on the account's own or the shared addresses, or ask a server admin.")
	ErrOwnerBridge        = i18n.Define("network.owner_bridge", http.StatusForbidden, "The bridge {bridge} is for what another account or the server has, so {owner} can't join it. Leave it to Racksail to make a bridge of its own, or ask a server admin.")
	ErrForwardTaken       = i18n.Define("network.forward_taken", http.StatusConflict, "The forward {forward} takes traffic the forward {other} already takes. Give it other ports or another of the server's addresses.")
	ErrRouteElsewhere     = i18n.Define("network.route_elsewhere", http.StatusConflict, "What the opening is for runs on another server of the cluster, and only the panel's own server routes traffic for what runs on it, so the opening's routes can't be applied. Run it on the panel's own server to route its traffic.")
)
