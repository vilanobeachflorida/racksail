package home

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// lifecycleUse sets every feature up: a UPS, a VPN with a peer, the mesh
// network with a user, a machine to wake, a dynamic DNS name, the sensors,
// an app behind sign-in and an app that signs in with OpenID Connect.
func lifecycleUse() modulestest.Use {
	return modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			create := func(kind string, id store.ID, spec any, secrets map[string]string) changeset.Change {
				return changeset.Change{Op: changeset.OpCreate, Kind: kind, ID: id, Scope: store.ServerScope(), Spec: mustJSON(spec), Secrets: secrets}
			}
			vpn, mesh := store.NewID(VPN.Info().Prefix), store.NewID(Mesh.Info().Prefix)
			peer, _ := NewWireGuardPrivateKey()
			pub, _ := peer.PublicKey()
			return []changeset.Change{
				create(UPS.Name(), "", UPSSpec{Name: "rack", Connection: "usb", ShutdownAfter: 300}, nil),
				create(VPN.Name(), vpn, VPNSpec{Interface: "wg0"}, nil),
				create(VPNPeer.Name(), "", VPNPeerSpec{VPN: vpn, Name: "Phone", PublicKey: pub.String()}, map[string]string{"presharedKey": pub.String()}),
				create(Mesh.Name(), mesh, MeshSpec{Host: "mesh.example.com"}, nil),
				create(MeshUser.Name(), "", MeshUserSpec{Name: "ann"}, nil),
				create(WakeDevice.Name(), "", WakeDeviceSpec{Name: "Desktop", MAC: "52:54:00:aa:bb:cc"}, nil),
				create(DynamicDNS.Name(), "", DynamicDNSSpec{Name: "home.example.com"}, nil),
				create(Sensors.Name(), "", SensorsSpec{}, nil),
				create(SSOApp.Name(), "", SSOAppSpec{Name: "Home Assistant", Host: "ha.example.com", Upstream: "192.168.1.20:8123"}, nil),
				create(OIDCClient.Name(), "", OIDCClientSpec{Name: "Wiki", RedirectURIs: []string{"https://wiki.example.com/callback"}}, map[string]string{"secret": "wiki-client-secret-0123456789abcdef"}),
			}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			e.RequireUnit(t, nutServerUnit, "active")
			e.RequireUnit(t, nutMonitorUnit, "active")
			e.RequireUnit(t, headscaleUnit, "active")
		},
		Packages: []string{"nut", "wireguard-tools", "lm-sensors"},
	}
}

// TestLifecycle turns the module on, uses every feature, and removes it
// with its data: nothing it installed, wrote or started is left.
func TestLifecycle(t *testing.T) {
	opts := modulestest.Options{Capabilities: map[string][]capabilities.Provision{
		capabilities.Core: {capabilities.Edge.Provide(capabilitiestest.NewEdge())},
	}}
	modulestest.LifecycleWith(t, opts, New(), lifecycleUse(),
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())),
		modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS("example.com"))),
	)
}
