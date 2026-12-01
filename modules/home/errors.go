package home

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors the module answers with. Each has the same English text in
// ui/src/modules/home/messages/errors/en.json as error.<code>.
var (
	ErrUPSTaken         = i18n.Define("home.ups_taken", http.StatusConflict, "A UPS called {value} is set up already.")
	ErrVPNTaken         = i18n.Define("home.vpn_taken", http.StatusConflict, "A VPN uses the interface {value} already.")
	ErrVPNPortTaken     = i18n.Define("home.vpn_port_taken", http.StatusConflict, "Another VPN listens on port {value} already.")
	ErrPeerKeyTaken     = i18n.Define("home.peer_key_taken", http.StatusConflict, "Another peer has that public key already. Every peer needs keys of its own.")
	ErrPeerAddressTaken = i18n.Define("home.peer_address_taken", http.StatusConflict, "Another peer has the address {value} already.")
	ErrNoFreeAddress    = i18n.Define("home.no_free_address", http.StatusConflict, "The VPN {vpn} has no free address left in {network}. Remove a peer or give the VPN a larger network.")
	ErrMeshUserTaken    = i18n.Define("home.mesh_user_taken", http.StatusConflict, "The mesh network has a user called {value} already.")
	ErrWakeTaken        = i18n.Define("home.wake_taken", http.StatusConflict, "A machine with the hardware address {value} is set up already.")
	ErrDDNSTaken        = i18n.Define("home.ddns_taken", http.StatusConflict, "{value} is kept current already.")
	ErrClientTaken      = i18n.Define("home.client_taken", http.StatusConflict, "Another app has the client ID {value} already.")
	ErrUnknownProvider  = i18n.Define("home.unknown_provider", http.StatusUnprocessableEntity, "There is no DNS provider called {provider}. Install the add-on that brings it, or keep the name in a zone this server serves.")
	ErrNoZone           = i18n.Define("home.no_zone", http.StatusUnprocessableEntity, "{provider} holds no zone that {name} is in.")
	ErrNoEdge           = i18n.Define("home.no_edge", http.StatusConflict, "{what} is served through the edge, which isn't available on this server.")
	ErrNotLocalUPS      = i18n.Define("home.not_local_ups", http.StatusUnprocessableEntity, "{ups} is plugged into another machine, which decides when it shuts down.")
	ErrUPSPowersOther   = i18n.Define("home.ups_powers_other", http.StatusUnprocessableEntity, "{ups} powers other equipment, not this server, so the server doesn't shut down for it.")
	ErrNoMesh           = i18n.Define("home.no_mesh", http.StatusConflict, "The mesh network isn't set up yet. Set it up first.")
	ErrMeshNotReady     = i18n.Define("home.mesh_not_ready", http.StatusConflict, "Headscale isn't running yet. Wait for it to start, then try again.")
	ErrMeshUserNotReady = i18n.Define("home.mesh_user_not_ready", http.StatusConflict, "{user} isn't in Headscale yet. Wait for it to be added, then try again.")
	ErrMeshUserDetails  = i18n.Define("home.mesh_user_details", http.StatusConflict, "Headscale had {user} already, with another display name or email address, which it can't change. Remove the user and add them again to use these; their devices leave the network until they join again.")
	ErrNoNode           = i18n.Define("home.no_node", http.StatusNotFound, "The mesh network has no device {node}.")
	ErrNoKey            = i18n.Define("home.no_key", http.StatusNotFound, "{user} has no pre-auth key {key}.")
	ErrNoUPSRead        = i18n.Define("home.ups_unreadable", http.StatusBadGateway, "{ups} didn't answer: {reason}.")
	ErrHeadscale        = i18n.Define("home.headscale_failed", http.StatusBadGateway, "Headscale refused: {reason}.")
	ErrNotPeer          = i18n.Define("home.not_peer", http.StatusNotFound, "There is no VPN peer {peer}.")
	ErrVPNNotReady      = i18n.Define("home.vpn_not_ready", http.StatusConflict, "The VPN {vpn} isn't set up yet, so it has no key for peers to trust. Wait for it to be ready, then try again.")
	ErrAddressUnreached = i18n.Define("home.address_unreached", http.StatusBadGateway, "No address service could be reached over IPv{family}.")
	ErrAddressUnusable  = i18n.Define("home.address_unusable", http.StatusBadGateway, "The address service gave no usable answer.")
	ErrAddressFamily    = i18n.Define("home.address_family", http.StatusBadGateway, "The address service was asked for an IPv{family} address and answered {address}.")
	ErrAddressPrivate   = i18n.Define("home.address_private", http.StatusBadGateway, "The address service answered {address}, which the internet doesn't reach.")
	ErrAddressExample   = i18n.Define("home.address_example", http.StatusBadGateway, "The address service answered {address}, an address set aside for examples, which the internet doesn't reach.")
	ErrCarrierNAT       = i18n.Define("home.carrier_nat", http.StatusConflict, "The internet connection is behind the carrier's own NAT, at {address}, so nothing outside can reach this server at its address. Ask your provider for a public address, or use the mesh network or the VPN through another server.")
	ErrNoDNS            = i18n.Define("home.no_dns", http.StatusConflict, "{name} is kept in a zone this server serves, which needs the DNS module. Turn it on, or keep the name at an outside DNS provider.")
	ErrNotServedHere    = i18n.Define("home.not_served_here", http.StatusConflict, "This server serves no zone that {name} is in. Add the zone, or keep the name at an outside DNS provider.")
	ErrSignInFailed     = i18n.Define("home.sign_in_failed", http.StatusBadRequest, "The sign-in to {app} can't go on: {reason}.")
)
