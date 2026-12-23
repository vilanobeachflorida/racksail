package home

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Backups implements modules.BackupProvider. A VPN keeps its server's
// private key on the server, without which every peer needs a new
// configuration; the mesh network keeps Headscale's database of users and
// devices with its keys, which is quiet while Headscale is stopped. The
// other kinds hold nothing beyond their settings and secrets, which the
// panel keeps.
func (m *Module) Backups() []modules.Backup {
	return []modules.Backup{
		{
			Kind: VPN.Name(),
			Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
				vpn, err := VPN.Decode(r)
				if err != nil {
					return nil, err
				}
				return []string{ServerKeyPath(vpn.Spec.Interface), peerKeyDir(vpn.Spec.Interface)}, nil
			},
		},
		{
			Kind: Mesh.Name(),
			Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
				return []string{headscaleState}, nil
			},
			Exclude: []string{"*.sqlite-shm"},
			Quiesce: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) {
				return []agent.Step{agent.StopUnit.Titled("Stop Headscale while its database is copied", agent.UnitInput{Name: headscaleUnit})}, nil
			},
			Resume: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) {
				return []agent.Step{agent.StartUnit.Titled("Start Headscale again", agent.UnitInput{Name: headscaleUnit})}, nil
			},
			Stop: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) {
				return []agent.Step{agent.StopUnit.Titled("Stop Headscale while its database is put back", agent.UnitInput{Name: headscaleUnit})}, nil
			},
			Start: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) {
				return []agent.Step{agent.StartUnit.Titled("Start Headscale again", agent.UnitInput{Name: headscaleUnit})}, nil
			},
		},
	}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: UPS.Name(), Description: "A UPS Network UPS Tools watches: connection usb for one plugged in by USB (the driver usbhid-ups is found by itself), serial with a driver and a port, " +
			"or network for one plugged into another machine's NUT server, with its host, username and password. load other watches a UPS that doesn't power this server. " +
			"shutdownAfter shuts the server down that many seconds after the power goes out instead of on a low battery. share lets other machines watch it, signing in as <name>-monitor. " +
			"getHomeUpsReadings reads it live.",
			Examples: []string{"Set up the APC UPS plugged in by USB", "Shut the server down five minutes after the power goes out", "Watch the UPS of the Synology at 192.168.1.5"}},
		{Kind: UPS.Name(), Action: "shutdown_server", Description: "Shuts the server down now as a low battery would, with the machines watching the UPS, which then turns off. Only for a UPS plugged into this server.",
			Examples: []string{"Shut everything down on the UPS before the long power cut"}},
		{Kind: VPN.Name(), Description: "A WireGuard VPN: an interface such as wg0 on a UDP port, 51820 unless set, with a network inside the tunnel. tunnel full sends everything through the server, split only routes. " +
			"Add peers with addHomeVpnPeer, which makes their keys and answers with their configuration and QR code once.",
			Examples: []string{"Set up a VPN so my phone reaches home", "Send only 192.168.1.0/24 through the VPN", "Use 192.168.1.1 as the VPN's DNS server"}},
		{Kind: VPNPeer.Name(), Description: "A device of a VPN. addHomeVpnPeer adds one with new keys; rekeyHomeVpnPeer gives it new ones, for a lost phone; getHomeVpnPeerConfig shows its configuration without the private key. disabled turns it off.",
			Examples: []string{"Add Ann's phone to the VPN", "Turn the old laptop's VPN access off", "Which VPN peers are connected?"}},
		{Kind: Mesh.Name(), Description: "Headscale, the mesh network's coordination server, served at host through the edge. Devices run Tailscale with --login-server set to its URL and join with a pre-auth key of a mesh user.",
			Examples: []string{"Set up a mesh network at mesh.example.com", "Run the mesh network's own relay"}},
		{Kind: MeshUser.Name(), Description: "A user of the mesh network. createHomeMeshUserKey makes a pre-auth key a device joins with; listHomeMeshNodes lists the devices.",
			Examples: []string{"Add a mesh user for Ann", "Make a key for Ann's laptop that works for a day", "Which devices are on the mesh network?"}},
		{Kind: WakeDevice.Name(), Description: "A machine on the local network that its Wake-on-LAN magic packet switches on.",
			Examples: []string{"Add the desktop with MAC 52:54:00:12:34:56", "Wake up the desktop"}},
		{Kind: WakeDevice.Name(), Action: "wake", Description: "Sends the machine's magic packet three times as a broadcast; it changes no settings.",
			Examples: []string{"Turn on the gaming PC"}},
		{Kind: DynamicDNS.Name(), Description: "A name kept pointing at the address the internet sees this server at, in a zone this server serves (provider racksail) or at an outside DNS provider an add-on brings.",
			Examples: []string{"Keep home.example.com pointing at this server", "Keep home.example.com current at Cloudflare"}},
		{Kind: DynamicDNS.Name(), Action: "check", Description: "Checks the public address now and updates the name when it changed.",
			Examples: []string{"Has my public address changed?"}},
		{Kind: Sensors.Name(), Description: "The sensors' settings: setting them up installs lm-sensors; alerts raise an alert when a reading goes past a limit. readHomeSensors reads them live.",
			Examples: []string{"How hot is the CPU?", "Alert me when the CPU goes above 85 °C", "Are the fans spinning?"}},
		{Kind: SSOApp.Name(), Description: "An app served through the edge with the panel's sign-in in front: only people allowed to use it (home.sso_app.use) get through, and the app learns who they are from the Remote-User, Remote-Email, Remote-Name and Remote-Groups headers.",
			Examples: []string{"Put Home Assistant at 192.168.1.20:8123 behind sign-in at ha.example.com", "Let Ann use the media server"}},
		{Kind: OIDCClient.Name(), Description: "An app that signs people in with Racksail through OpenID Connect. Set it up with the issuer its status gives, its clientId and its secret; only people allowed to (home.oidc_client.use) sign in.",
			Examples: []string{"Let Nextcloud sign people in with Racksail", "Which apps sign in with Racksail?"}},
	}
}

// InboxSources implements modules.InboxProvider: a UPS on battery or asking
// for a new battery, sensors past their limits and a dynamic DNS name that
// can't be kept current, for as long as each lasts. They stand for the
// events that said so, whose alerts would show the same thing twice.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.use(svc)
	return []inbox.Registration{{
		Name:   "home",
		Covers: []string{EventOnBattery, EventReplaceBattery, EventCarrierNAT, EventSensorAlert},
		Source: inbox.SourceFunc(func(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
			return m.inboxItems(ctx, svc)
		}),
	}}
}

func (m *Module) inboxItems(ctx context.Context, svc *modules.Services) ([]inbox.Item, error) {
	var out []inbox.Item
	now := time.Now().UTC()
	open := func(id store.ID) []inbox.Action {
		return []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open", Target: string(id)}}
	}
	upses, err := listAll(ctx, svc.Store, UPS, nil)
	if err != nil {
		return nil, err
	}
	for _, u := range upses {
		meta := u.Meta
		if u.Status.OnBattery {
			params := map[string]string{"ups": u.Spec.Name}
			msg := "Save your work: the server shuts down before the battery runs out."
			if c := u.Status.Charge; c != nil {
				params["charge"] = fmt.Sprintf("%.0f", *c)
			}
			if !u.Status.ShutdownAt.IsZero() {
				// The panel shows a param called time in the person's own
				// format.
				params["time"] = u.Status.ShutdownAt.Format(time.RFC3339)
				msg = "The server shuts down at " + u.Status.ShutdownAt.Format("15:04 MST") + " unless the power comes back."
			}
			if u.Spec.Load == "other" {
				msg = "What the UPS powers runs on its battery."
			}
			out = append(out, inbox.Item{
				ID: "home.ups.battery." + string(u.ID), Category: inbox.CategoryResource, Severity: events.SeverityCritical,
				Code: "on_battery", Params: params, Title: "The power is out: " + u.Spec.Name + " runs on its battery", Message: msg,
				Time: u.Status.PowerLostAt, Subject: u.ID, Kind: UPS.Name(), Scope: u.Scope, Actions: open(u.ID),
				Version: u.Status.PowerLostAt.Format(time.RFC3339), Access: inbox.Access{Resource: &meta},
			})
		}
		if u.Status.ReplaceBattery {
			out = append(out, inbox.Item{
				ID: "home.ups.replace." + string(u.ID), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
				Code: "replace_battery", Params: map[string]string{"ups": u.Spec.Name},
				Title: u.Spec.Name + " needs a new battery", Message: "Its battery no longer holds enough charge to keep the server up through a power cut.",
				Time: now, Subject: u.ID, Kind: UPS.Name(), Scope: u.Scope, Actions: open(u.ID), Version: "replace", Access: inbox.Access{Resource: &meta},
			})
		}
	}
	if all, err := listAll(ctx, svc.Store, Sensors, nil); err != nil {
		return nil, err
	} else if len(all) > 0 {
		s := all[0]
		meta := s.Meta
		for _, a := range s.Status.Alerting {
			out = append(out, inbox.Item{
				ID: "home.sensor." + a.Chip + "." + a.Label, Category: inbox.CategoryAlert, Severity: events.SeverityWarning,
				Code:   "sensor_alert",
				Params: map[string]string{"sensor": a.Label, "chip": a.Chip, "value": fmt.Sprintf("%.1f", a.Value), "limit": fmt.Sprintf("%.1f", a.Limit)},
				Title:  a.Label + " is past its limit", Message: fmt.Sprintf("It reads %.1f, past %.1f.", a.Value, a.Limit),
				Time: a.Since, Subject: s.ID, Kind: Sensors.Name(), Scope: s.Scope, Actions: open(s.ID),
				Version: a.Since.Format(time.RFC3339), Access: inbox.Access{Resource: &meta},
			})
		}
	}
	names, err := listAll(ctx, svc.Store, DynamicDNS, nil)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		meta := n.Meta
		if n.Status.CarrierNAT {
			out = append(out, inbox.Item{
				ID: "home.ddns.cgnat." + string(n.ID), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
				Code: "carrier_nat", Params: map[string]string{"name": n.Spec.Name},
				Title:   n.Spec.Name + " can't reach this server",
				Message: "The internet connection is behind the carrier's own NAT. Ask your provider for a public address, or reach the server through the mesh network.",
				Time:    n.Status.CheckedAt, Subject: n.ID, Kind: DynamicDNS.Name(), Scope: n.Scope, Actions: open(n.ID), Version: "cgnat", Access: inbox.Access{Resource: &meta},
			})
		}
		if n.Status.Phase == store.PhaseDegraded && !n.Status.CarrierNAT && strings.TrimSpace(n.Status.Message) != "" {
			out = append(out, inbox.Item{
				ID: "home.ddns.stale." + string(n.ID), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
				Code: "name_stale", Params: map[string]string{"name": n.Spec.Name, "reason": n.Status.Message},
				Title: n.Spec.Name + " isn't kept current", Message: n.Status.Message,
				Time: n.Status.CheckedAt, Subject: n.ID, Kind: DynamicDNS.Name(), Scope: n.Scope, Actions: open(n.ID),
				Version: string(n.Status.Code), Access: inbox.Access{Resource: &meta},
			})
		}
	}
	return out, nil
}
