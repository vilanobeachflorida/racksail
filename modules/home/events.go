package home

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// Events the module publishes beyond its kinds' own.
const (
	EventOnBattery      = "home.ups.on_battery"
	EventOnLine         = "home.ups.on_line"
	EventLowBattery     = "home.ups.low_battery"
	EventForcedShutdown = "home.ups.forced_shutdown"
	EventShuttingDown   = "home.ups.shutting_down"
	EventDeadline       = "home.ups.deadline_reached"
	EventCommLost       = "home.ups.connection_lost"
	EventCommRestored   = "home.ups.connection_restored"
	EventReplaceBattery = "home.ups.replace_battery"
	EventPeerConnected  = "home.vpn_peer.connected"
	EventPeerGone       = "home.vpn_peer.disconnected"
	EventKeysIssued     = "home.vpn_peer.keys_issued"
	EventMeshKey        = "home.mesh_user.key_created"
	EventMeshKeyExpired = "home.mesh_user.key_expired"
	EventMeshNodeGone   = "home.mesh.device_removed"
	EventMeshRoutes     = "home.mesh.routes_approved"
	EventAddressChanged = "home.dynamic_dns.address_changed"
	EventUpdateFailed   = "home.dynamic_dns.update_failed"
	EventCarrierNAT     = "home.dynamic_dns.carrier_nat_found"
	EventSensorAlert    = "home.sensors.alert_raised"
	EventSensorCleared  = "home.sensors.alert_cleared"
	EventAppSignIn      = "home.oidc_client.signed_in"
)

// UPSEventData says which UPS an event is about and what NUT reported.
type UPSEventData struct {
	UPS     string   `json:"ups" doc:"The UPS's name"`
	Event   string   `json:"event" doc:"What NUT reported, such as onbatt"`
	Charge  *float64 `json:"charge,omitempty" doc:"The battery's charge then, in percent"`
	Runtime *int     `json:"runtime,omitempty" doc:"How long the battery would last then, in seconds"`
}

// PeerData names a VPN peer.
type PeerData struct {
	Peer     string `json:"peer" doc:"The peer's name"`
	VPN      string `json:"vpn" doc:"The VPN's interface"`
	Endpoint string `json:"endpoint,omitempty" doc:"Where the peer connected from"`
}

// MeshKeyData says what a pre-auth key is.
type MeshKeyData struct {
	User      string `json:"user" doc:"The mesh user it belongs to"`
	ID        uint64 `json:"id" doc:"The key's ID in Headscale"`
	Reusable  bool   `json:"reusable,omitempty" doc:"Whether it signs in several devices"`
	Ephemeral bool   `json:"ephemeral,omitempty" doc:"Whether its devices leave once offline"`
	Hours     int    `json:"hours,omitempty" doc:"How many hours it works for"`
}

// MeshNodeData names a device of the mesh network.
type MeshNodeData struct {
	Node   string   `json:"node" doc:"The device's name"`
	ID     uint64   `json:"id" doc:"The device's ID in Headscale"`
	Routes []string `json:"routes,omitempty" doc:"The networks it may route"`
}

// AddressData says what a dynamic DNS name points at.
type AddressData struct {
	Name   string `json:"name" doc:"The name kept current"`
	IPv4   string `json:"ipv4,omitempty" doc:"Its IPv4 address"`
	IPv6   string `json:"ipv6,omitempty" doc:"Its IPv6 address"`
	Was4   string `json:"was4,omitempty" doc:"The IPv4 address it had before"`
	Was6   string `json:"was6,omitempty" doc:"The IPv6 address it had before"`
	Reason string `json:"reason,omitempty" doc:"Why the update failed"`
}

// SensorData says which sensor went past which limit.
type SensorData struct {
	Chip  string  `json:"chip" doc:"The sensor's chip"`
	Label string  `json:"label" doc:"The sensor's name on its chip"`
	Type  string  `json:"type" doc:"What it measures"`
	Value float64 `json:"value" doc:"Its reading"`
	Limit float64 `json:"limit" doc:"The limit it went past"`
}

// SignInData says who signed in to which app.
type SignInData struct {
	App      string `json:"app" doc:"The app's name"`
	ClientID string `json:"clientId" doc:"Its client ID"`
	Username string `json:"username" doc:"Who signed in"`
}

// sensorAbout says which sensor the sensors' alerts are about, as they all
// share the sensors' settings for their subject.
var sensorAbout = []string{"chip", "label"}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventOnBattery, Description: "A UPS runs on its battery: the power went out.", Severity: events.SeverityWarning, Data: UPSEventData{}},
		{Name: EventOnLine, Description: "A UPS runs on line power again.", Severity: events.SeverityNotice, Data: UPSEventData{}, Ends: []string{EventOnBattery, EventLowBattery}},
		{Name: EventLowBattery, Description: "A UPS's battery is low; the server shuts down if the UPS powers it.", Severity: events.SeverityError, Data: UPSEventData{}},
		{Name: EventForcedShutdown, Description: "A UPS's shutdown was raised, and the machines it powers shut down.", Severity: events.SeverityCritical, Data: UPSEventData{}},
		{Name: EventShuttingDown, Description: "The server shuts down for a UPS.", Severity: events.SeverityCritical, Data: UPSEventData{}},
		{Name: EventDeadline, Description: "The power stayed out as long as a UPS's settings allow, so the server shuts down.", Severity: events.SeverityCritical, Data: UPSEventData{}},
		{Name: EventCommLost, Description: "NUT lost the connection to a UPS.", Severity: events.SeverityWarning, Data: UPSEventData{}},
		{Name: EventCommRestored, Description: "NUT reaches a UPS again.", Severity: events.SeverityNotice, Data: UPSEventData{}, Ends: []string{EventCommLost}},
		{Name: EventReplaceBattery, Description: "A UPS asks for its battery to be replaced.", Severity: events.SeverityWarning, Data: UPSEventData{}},
		{Name: EventPeerConnected, Description: "A VPN peer connected.", Severity: events.SeverityInfo, Data: PeerData{}},
		{Name: EventPeerGone, Description: "A VPN peer hasn't been heard from for a while.", Severity: events.SeverityInfo, Data: PeerData{}},
		{Name: EventKeysIssued, Description: "A VPN peer got new keys, and its configuration was shown once.", Severity: events.SeverityNotice, Data: PeerData{}},
		{Name: EventMeshKey, Description: "A pre-auth key was made for a mesh user.", Severity: events.SeverityNotice, Data: MeshKeyData{}},
		{Name: EventMeshKeyExpired, Description: "A mesh user's pre-auth key was expired.", Severity: events.SeverityInfo, Data: MeshKeyData{}},
		{Name: EventMeshNodeGone, Description: "A device was removed from the mesh network.", Severity: events.SeverityNotice, Data: MeshNodeData{}},
		{Name: EventMeshRoutes, Description: "The networks a device of the mesh network routes were approved.", Severity: events.SeverityNotice, Data: MeshNodeData{}},
		{Name: EventAddressChanged, Description: "The address the internet sees this server at changed, and a dynamic DNS name followed it.", Severity: events.SeverityNotice, Data: AddressData{}, Ends: []string{EventUpdateFailed}},
		{Name: EventUpdateFailed, Description: "A dynamic DNS name couldn't be pointed at the server's new address.", Severity: events.SeverityWarning, Data: AddressData{}},
		{Name: EventCarrierNAT, Description: "The internet connection is behind the carrier's own NAT, so the internet can't reach the server at its address.", Severity: events.SeverityWarning, Data: AddressData{}},
		{Name: EventSensorAlert, Description: "A hardware sensor went past a limit.", Severity: events.SeverityWarning, Data: SensorData{}, About: sensorAbout},
		{Name: EventSensorCleared, Description: "A hardware sensor is back within its limits.", Severity: events.SeverityNotice, Data: SensorData{}, Ends: []string{EventSensorAlert}, About: sensorAbout},
		{Name: EventAppSignIn, Description: "Someone signed in to an app through OpenID Connect.", Severity: events.SeverityInfo, Data: SignInData{}},
	}
}

// publish publishes one of the module's events, logging what it couldn't.
func publish(ctx context.Context, svc *modules.Services, e events.Event, data any) {
	if svc == nil || svc.Events == nil {
		return
	}
	if data != nil {
		if raw, err := json.Marshal(data); err == nil {
			e.Data = raw
		}
	}
	if err := svc.Events.Publish(ctx, e); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing an event", "type", e.Type, "subject", e.Subject, "error", err)
	}
}

// upsEventTypes are the events of NUT's notifications, by what upssched
// hands racksail ups-event.
var upsEventTypes = map[string]string{
	"onbatt":   EventOnBattery,
	"online":   EventOnLine,
	"lowbatt":  EventLowBattery,
	"fsd":      EventForcedShutdown,
	"shutdown": EventShuttingDown,
	"deadline": EventDeadline,
	"commbad":  EventCommLost,
	"nocomm":   EventCommLost,
	"commok":   EventCommRestored,
	"replbatt": EventReplaceBattery,
}
