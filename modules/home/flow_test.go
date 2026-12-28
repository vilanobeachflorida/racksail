package home

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A UPS plugged in by USB installs NUT and runs it; what NUT reports
// becomes the UPS's status, its events alerts, and sharing it opens NUT's
// port to the home network.
func TestUPSFlow(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	rack := store.NewID(UPS.Info().Prefix)
	te.apply(t, "Set up the UPS", create(t, UPS.Name(), rack, UPSSpec{Name: "rack", Connection: "usb", ShutdownAfter: 300}, nil))
	te.RequireUnit(t, nutServerUnit, "active")
	te.RequireUnit(t, nutMonitorUnit, "active")
	if conf := te.readFile(t, nutDir+"/"+upsmonConf); !strings.Contains(conf, "MONITOR rack@localhost 1 racksail") {
		t.Errorf("upsmon.conf:\n%s", conf)
	}
	if sched := te.readFile(t, nutDir+"/"+upsschedConf); !strings.Contains(sched, "START-TIMER rack.deadline 300") {
		t.Errorf("upssched.conf:\n%s", sched)
	}
	if u := get(t, te, UPS, rack); u.Spec.Driver != "usbhid-ups" || u.Spec.Load != "server" {
		t.Errorf("the defaults: %+v", u.Spec)
	}

	// The status follows what upsc reports.
	if err := te.m.watchUPS(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	u := get(t, te, UPS, rack)
	if !u.Status.Reachable || u.Status.Charge == nil || *u.Status.Charge != 100 || u.Status.Model != "Back-UPS RS 1500G" || u.Status.OnBattery {
		t.Errorf("the status: %+v", u.Status)
	}
	var reading UPSReading
	te.getJSON(t, "/api/v1/home/ups/"+string(rack)+"/readings", &reading)
	if !reading.Reachable || reading.Status.Model == "" {
		t.Errorf("the live reading: %+v", reading)
	}

	// The power goes out: NUT's event becomes an alert, the UPS runs on its
	// battery, and other modules hear the server does.
	writeEvent(t, te, UPSEvent{UPS: "rack", Event: "onbatt", Time: time.Now().UTC()})
	te.Machine.SetProgram(progUpsc, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte("battery.charge: 87\nbattery.runtime: 1500\nups.status: OB DISCHRG\n")}, nil
	})
	if err := te.m.watchUPS(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if got := te.eventsOf(t, EventOnBattery); len(got) != 1 || !strings.Contains(got[0], "rack runs on its battery") {
		t.Errorf("on battery: %v", got)
	}
	u = get(t, te, UPS, rack)
	if !u.Status.OnBattery || u.Status.PowerLostAt.IsZero() || u.Status.ShutdownAt.Sub(u.Status.PowerLostAt) != 5*time.Minute {
		t.Errorf("on battery: %+v", u.Status)
	}
	power, err := (&power{m: te.m}).Power(ctx, te.Store)
	if err != nil || !power.OnBattery || power.Charge == nil || *power.Charge != 87 || !slices.Equal(power.UPS, []string{"rack"}) {
		t.Errorf("home.ups says %+v, %v", power, err)
	}
	items, err := te.m.inboxItems(ctx, te.Services)
	if err != nil || len(items) != 1 || items[0].Code != "on_battery" || items[0].Params["charge"] != "87" {
		t.Errorf("the inbox: %+v, %v", items, err)
	}

	// Sharing the UPS lets other machines watch it as a user of their own,
	// from the home network.
	shared := u.Spec
	shared.Share = UPSShare{Enabled: true, Password: "pending"}
	shared.Share.Password = ""
	te.apply(t, "Share the UPS", changeset.Change{Op: changeset.OpUpdate, Kind: UPS.Name(), ID: rack, Spec: mustJSON(shared),
		Secrets: map[string]string{"share.password": "watch-the-rack"}})
	if users := te.readFile(t, nutDir+"/"+upsdUsers); !strings.Contains(users, "[rack-monitor]") || !strings.Contains(users, "watch-the-rack") {
		t.Errorf("upsd.users:\n%s", users)
	}
	if listen := te.readFile(t, nutDir+"/"+upsdConf); !strings.Contains(listen, "LISTEN 0.0.0.0 3493") {
		t.Errorf("upsd.conf:\n%s", listen)
	}
	if !te.firewall.Opened("tcp", 3493) {
		t.Error("NUT's port isn't open for the machines watching")
	}
	if openings, _ := te.firewall.Openings(ctx, te.Store, rack); len(openings) != 1 || !slices.Contains(openings[0].From, netip.MustParsePrefix("192.168.0.0/16")) {
		t.Errorf("the opening: %+v", openings)
	}

	// Shutting down now goes through upsmon.
	te.Machine.ResetCalls()
	te.apply(t, "Shut down", action(UPS.Name(), rack, "shutdown_server", nil))
	if !te.ran(progUpsmon) {
		t.Error("upsmon -c fsd didn't run")
	}

	// Another machine's UPS is watched, and its shutdown is that machine's.
	nas := store.NewID(UPS.Info().Prefix)
	te.apply(t, "Watch the NAS's UPS", create(t, UPS.Name(), nas,
		UPSSpec{Name: "nas", Connection: "network", Host: "fd00::5", RemoteName: "ups", Username: "monuser", Load: "other"},
		map[string]string{"password": "secret"}))
	if conf := te.readFile(t, nutDir+"/"+upsmonConf); !strings.Contains(conf, `MONITOR ups@[fd00::5]:3493 0 monuser "secret" secondary`) {
		t.Errorf("upsmon.conf:\n%s", conf)
	}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{action(UPS.Name(), nas, "shutdown_server", nil)}}); !ErrNotLocalUPS.Is(err) {
		t.Errorf("shutting down for another machine's UPS: %v", err)
	}

	// A UPS here that powers other equipment is watched alone: never
	// shut down with the server, and never a reason to shut it down.
	lab := store.NewID(UPS.Info().Prefix)
	te.apply(t, "Watch the lab's UPS", create(t, UPS.Name(), lab, UPSSpec{Name: "lab", Connection: "usb", Load: "other"}, nil))
	if conf := te.readFile(t, nutDir+"/"+upsmonConf); !strings.Contains(conf, "MONITOR lab@localhost 0 racksail ") || !strings.Contains(conf, `" secondary`) {
		t.Errorf("upsmon.conf:\n%s", conf)
	}
	if conf := te.readFile(t, nutDir+"/"+upsConf); !strings.Contains(conf, "[lab]\n\tdriver = usbhid-ups\n\tport = \"auto\"\n\tsdorder = -1\n") {
		t.Errorf("ups.conf:\n%s", conf)
	}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{action(UPS.Name(), lab, "shutdown_server", nil)}}); !ErrUPSPowersOther.Is(err) {
		t.Errorf("shutting down for a UPS that powers other equipment: %v", err)
	}
	te.apply(t, "Stop watching the lab's UPS", remove(UPS.Name(), lab))

	// What can't work is refused before anything changes.
	for name, spec := range map[string]UPSSpec{
		"serial without a port":   {Name: "old", Connection: "serial", Driver: "apcsmart"},
		"serial at a file":        {Name: "old", Connection: "serial", Driver: "apcsmart", Port: "/etc/passwd"},
		"network without a login": {Name: "far", Connection: "network", Host: "nas"},
		"shared from elsewhere":   {Name: "far", Connection: "network", Host: "nas", Username: "u", Password: "x", Share: UPSShare{Enabled: true, Password: "y"}},
		"taken name":              {Name: "rack", Connection: "usb"},
	} {
		if _, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{create(t, UPS.Name(), "", spec, nil)}}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// Without a UPS, NUT stops.
	te.apply(t, "Remove the UPSes", remove(UPS.Name(), rack), remove(UPS.Name(), nas))
	if st, _ := te.Machine.Backend().Units.Status(ctx, nutMonitorUnit); st.Active() {
		t.Error("upsmon runs without a UPS")
	}
	if te.firewall.Opened("tcp", 3493) {
		t.Error("NUT's port stayed open")
	}
}

// writeEvent leaves an event in the spool, as racksail ups-event does.
func writeEvent(t *testing.T, te *testEnv, ev UPSEvent) {
	t.Helper()
	raw, _ := json.Marshal(ev)
	name := nutSpoolDir + "/" + strconv.FormatInt(ev.Time.UnixNano(), 10) + "-1.json"
	if err := te.Machine.Backend().Files.WriteFile(context.Background(), name, raw, 0o640, system.Owner{Group: nutGroup}); err != nil {
		t.Fatal(err)
	}
}

// A VPN makes its key on the server; peers added through the panel get
// keys, an address and a configuration shown once, and connect.
func TestVPNFlow(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	vpn := store.NewID(VPN.Info().Prefix)
	te.apply(t, "Set up the VPN", create(t, VPN.Name(), vpn, VPNSpec{Interface: "wg0", Endpoint: "home.example.com", DNS: []string{"192.168.1.1"}}, nil))
	v := get(t, te, VPN, vpn)
	if v.Status.PublicKey == "" || v.Status.Address != "10.8.0.1" || v.Status.Endpoint != "home.example.com:51820" || v.Spec.Tunnel != "full" {
		t.Fatalf("the VPN: %+v %+v", v.Spec, v.Status)
	}
	if !te.firewall.Opened("udp", 51820) {
		t.Error("WireGuard's port isn't open")
	}
	// Its peers reach the network beyond the server through the firewall,
	// which forwards and hides them behind the server's address.
	if routes := te.firewall.Routes(vpn); len(routes) != 1 || routes[0].Interface != "wg0" ||
		!slices.Equal(routes[0].Networks, []netip.Prefix{netip.MustParsePrefix("10.8.0.0/24")}) {
		t.Errorf("the VPN's routes: %+v", routes)
	}

	// A dry run makes no keys and shows nothing.
	code, body := te.post(t, "/api/v1/home/vpns/"+string(vpn)+"/peers?dryRun=true", PeerBody{Name: "Ann's phone"})
	var keys PeerKeys
	if err := json.Unmarshal(body, &keys); err != nil || code != 200 || keys.Config != "" || !keys.ChangeSet.DryRun {
		t.Fatalf("the dry run: %d %s", code, body)
	}
	code, body = te.post(t, "/api/v1/home/vpns/"+string(vpn)+"/peers", PeerBody{Name: "Ann's phone"})
	keys = PeerKeys{}
	if err := json.Unmarshal(body, &keys); err != nil || code != 202 {
		t.Fatalf("adding a peer: %d %s", code, body)
	}
	te.Settle(t)
	for _, want := range []string{"PrivateKey = ", "Address = 10.8.0.2/24", "DNS = 192.168.1.1", "PublicKey = " + v.Status.PublicKey, "PresharedKey = ", "AllowedIPs = 0.0.0.0/0, ::/0", "Endpoint = home.example.com:51820"} {
		if !strings.Contains(keys.Config, want) {
			t.Errorf("the configuration lacks %q:\n%s", want, keys.Config)
		}
	}
	if !strings.HasPrefix(keys.QR, "data:image/png;base64,") || keys.FileName != "ann-s-phone.conf" {
		t.Errorf("the QR code and file: %.40s %s", keys.QR, keys.FileName)
	}
	phone := get(t, te, VPNPeer, keys.Peer)
	if phone.Spec.Address != "10.8.0.2" || !strings.HasPrefix(phone.Spec.PresharedKey, string(phone.ID)+"/") {
		t.Errorf("the peer: %+v", phone.Spec)
	}
	// The private key is in the answer alone.
	private := strings.TrimPrefix(strings.Split(keys.Config, "\n")[1], "PrivateKey = ")
	if spec, _ := json.Marshal(phone.Spec); strings.Contains(string(spec), private) {
		t.Error("the private key was kept")
	}
	netdev := te.readFile(t, system.NetworkdDir+"/60-racksail-wg0.netdev")
	if !strings.Contains(netdev, "PublicKey="+phone.Spec.PublicKey) || !strings.Contains(netdev, "AllowedIPs=10.8.0.2/32") {
		t.Errorf("the netdev:\n%s", netdev)
	}
	if !te.exists(PresharedKeyPath("wg0", string(phone.ID))) {
		t.Error("the preshared key isn't on the server")
	}

	// The next peer gets the next address, and a split tunnel reaches the
	// home network alone.
	code, body = te.post(t, "/api/v1/home/vpns/"+string(vpn)+"/peers", PeerBody{Name: "Laptop", Tunnel: "split", Routes: []string{"192.168.1.0/24"}})
	laptop := PeerKeys{}
	if err := json.Unmarshal(body, &laptop); err != nil || code != 202 {
		t.Fatalf("adding the laptop: %d %s", code, body)
	}
	if !strings.Contains(laptop.Config, "Address = 10.8.0.3/24") || !strings.Contains(laptop.Config, "AllowedIPs = 10.8.0.0/24, 192.168.1.0/24") {
		t.Errorf("the laptop's configuration:\n%s", laptop.Config)
	}

	// The configuration without its private key, for a peer's device that
	// made its own.
	var cfg struct {
		Config string `json:"config"`
	}
	te.getJSON(t, "/api/v1/home/vpn-peers/"+string(phone.ID)+"/config", &cfg)
	if !strings.Contains(cfg.Config, privateKeyPlaceholder) || strings.Contains(cfg.Config, private) {
		t.Errorf("the configuration without its key:\n%s", cfg.Config)
	}

	// A lost phone gets new keys; its old ones stop working.
	code, body = te.post(t, "/api/v1/home/vpn-peers/"+string(phone.ID)+"/rekey", nil)
	rekeyed := PeerKeys{}
	if err := json.Unmarshal(body, &rekeyed); err != nil || code != 202 || rekeyed.Config == "" || rekeyed.Config == keys.Config {
		t.Fatalf("new keys: %d %s", code, body)
	}
	te.Settle(t)
	if again := get(t, te, VPNPeer, phone.ID); again.Spec.PublicKey == phone.Spec.PublicKey || again.Spec.Address != phone.Spec.Address {
		t.Errorf("after new keys: %+v", again.Spec)
	}
	if len(te.eventsOf(t, EventKeysIssued)) != 3 {
		t.Errorf("keys issued: %v", te.eventsOf(t, EventKeysIssued))
	}

	// A peer that connects is seen as connected.
	phone = get(t, te, VPNPeer, phone.ID)
	te.Machine.SetProgram(progWG, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		out := "PRIV\t" + v.Status.PublicKey + "\t51820\toff\n" +
			phone.Spec.PublicKey + "\t(hidden)\t198.51.100.20:51000\t10.8.0.2/32\t" + itoa(time.Now().Unix()) + "\t4096\t8192\t0\n"
		return system.Output{Stdout: []byte(out)}, nil
	})
	if err := te.m.watchPeers(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if p := get(t, te, VPNPeer, phone.ID); !p.Status.Connected || p.Status.Endpoint != "198.51.100.20:51000" || p.Status.SentBytes != 8192 {
		t.Errorf("the phone's status: %+v", p.Status)
	}
	if got := te.eventsOf(t, EventPeerConnected); len(got) != 1 {
		t.Errorf("connected: %v", got)
	}
	if v := get(t, te, VPN, vpn); v.Status.Peers != 2 || v.Status.Connected != 1 || !v.Status.Up {
		t.Errorf("the VPN's status: %+v", v.Status)
	}

	// Its network is one other services can let in.
	nets, err := (&vpnProvider{m: te.m}).Networks(ctx, te.Store)
	if err != nil || len(nets) != 1 || nets[0].Prefixes[0] != netip.MustParsePrefix("10.8.0.0/24") {
		t.Errorf("home.vpn says %+v, %v", nets, err)
	}

	// A second VPN can't overlap the first, nor take addresses that
	// aren't private.
	if _, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{create(t, VPN.Name(), "", VPNSpec{Interface: "wg1", Port: 51821, Network: "10.8.0.128/25"}, nil)}}); err == nil {
		t.Error("an overlapping VPN was accepted")
	}
	if _, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{create(t, VPN.Name(), "", VPNSpec{Interface: "wg1", Port: 51821, Network: "100.70.0.0/24"}, nil)}}); err == nil {
		t.Error("a VPN on addresses that aren't private was accepted")
	}

	// The network moves only where its peers still fit: their devices are
	// set up with their addresses.
	moved := get(t, te, VPN, vpn).Spec
	moved.Network = "10.9.0.0/24"
	_, err = te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: VPN.Name(), ID: vpn, Spec: mustJSON(moved)}}})
	if fields := i18n.From(err).Fields; len(fields) != 1 || fields[0].Path != "spec.network" {
		t.Errorf("moving the network away from its peers: %v", err)
	}
	moved.Network = "10.8.0.0/16"
	if _, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: VPN.Name(), ID: vpn, Spec: mustJSON(moved)}}}); err != nil {
		t.Errorf("growing the network around its peers: %v", err)
	}

	// Peers that reach the server alone aren't routed past it.
	toServer := get(t, te, VPN, vpn).Spec
	toServer.Reach = "server"
	te.apply(t, "Keep peers to the server", changeset.Change{Op: changeset.OpUpdate, Kind: VPN.Name(), ID: vpn, Spec: mustJSON(toServer)})
	if routes := te.firewall.Routes(vpn); len(routes) != 0 || !te.firewall.Opened("udp", 51820) {
		t.Errorf("a VPN to the server alone routes %+v", routes)
	}

	// Deleting the VPN takes its peers, its key and its port.
	te.apply(t, "Remove the VPN", remove(VPN.Name(), vpn))
	if peers, _ := listAll(ctx, te.Store, VPNPeer, nil); len(peers) != 0 {
		t.Errorf("%d peers stayed", len(peers))
	}
	if te.exists(ServerKeyPath("wg0")) || te.firewall.Opened("udp", 51820) {
		t.Error("the VPN's key or port stayed")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// eventsAudit selects the audit records of an action.
func eventsAudit(action string) events.Query {
	return events.Query{Types: []string{action}, Limit: 100}
}

// Headscale installs from its pinned release behind the edge; its users
// get keys their devices join with, and devices can be managed.
func TestMeshFlow(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	// A user needs the mesh network first.
	if _, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{create(t, MeshUser.Name(), "", MeshUserSpec{Name: "ann"}, nil)}}); !ErrNoMesh.Is(err) {
		t.Errorf("a user without the mesh network: %v", err)
	}
	mesh := store.NewID(Mesh.Info().Prefix)
	ann := store.NewID(MeshUser.Info().Prefix)
	te.apply(t, "Set up the mesh network",
		create(t, Mesh.Name(), mesh, MeshSpec{Host: "mesh.example.com", Relay: "embedded"}, nil),
		create(t, MeshUser.Name(), ann, MeshUserSpec{Name: "ann", DisplayName: "Ann"}, nil),
	)
	te.RequireUnit(t, headscaleUnit, "active")
	m := get(t, te, Mesh, mesh)
	if m.Status.URL != "https://mesh.example.com" || m.Status.Version != headscaleRelease.Version || m.Spec.BaseDomain != defaultBaseDomain || len(m.Status.Manual) != 0 {
		t.Errorf("the mesh network: %+v %+v", m.Spec, m.Status)
	}
	pubs, err := te.edge.Publications(ctx, te.Store, mesh)
	if err != nil || len(pubs) != 1 || pubs[0].Host != "mesh.example.com" || pubs[0].Upstream.Address != headscaleListen || pubs[0].Access != capabilities.EdgePublic {
		t.Errorf("Headscale's publication: %+v, %v", pubs, err)
	}
	if !te.firewall.Opened("udp", stunPort) {
		t.Error("the relay's STUN port isn't open")
	}
	if u := get(t, te, MeshUser, ann); u.Status.HeadscaleID == 0 || !u.Status.IsTrue(conditionDetails) {
		t.Errorf("ann isn't in Headscale: %+v", u.Status)
	}

	// Headscale keeps a user's name, display name and email address as it
	// made the user, so they stay as they were set.
	for path, change := range map[string]func(*MeshUserSpec){
		"spec.name":        func(s *MeshUserSpec) { s.Name = "anna" },
		"spec.displayName": func(s *MeshUserSpec) { s.DisplayName = "Ann Lee" },
		"spec.email":       func(s *MeshUserSpec) { s.Email = "ann@example.com" },
	} {
		spec := get(t, te, MeshUser, ann).Spec
		change(&spec)
		_, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: MeshUser.Name(), ID: ann, Spec: mustJSON(spec)}}})
		if fields := i18n.From(err).Fields; len(fields) != 1 || fields[0].Path != path {
			t.Errorf("changing %s: %v", path, err)
		}
	}

	// A user Headscale had already keeps its own details, which the
	// user's status says: the user works, degraded rather than ready.
	byHand, err := te.Machine.Backend().Exec.Run(ctx, system.Command{
		Path: headscaleBinary(), Args: []string{"--config", headscaleConfig, "users", "create", "bob", "--display-name=Robert", "--output", "json"},
	})
	if err != nil || byHand.ExitCode != 0 {
		t.Fatalf("making bob in Headscale: %v %s", err, byHand.Stderr)
	}
	bob := store.NewID(MeshUser.Info().Prefix)
	te.apply(t, "Add bob", create(t, MeshUser.Name(), bob, MeshUserSpec{Name: "bob", DisplayName: "Bob"}, nil))
	if u := get(t, te, MeshUser, bob); u.Status.Phase != store.PhaseDegraded || u.Status.Code != ErrMeshUserDetails.Code || u.Status.HeadscaleID == 0 || u.Status.IsTrue(conditionDetails) {
		t.Errorf("bob's details: %+v", u.Status)
	} else if c, _ := u.Status.Condition(conditionDetails); c.Code != ErrMeshUserDetails.Code {
		t.Errorf("bob's details say %+v", c)
	}
	te.apply(t, "Remove bob", remove(MeshUser.Name(), bob))

	// A key for ann's laptop, shown once with the command that joins it.
	code, body := te.post(t, "/api/v1/home/mesh-users/"+string(ann)+"/keys?dryRun=true", map[string]any{"hours": 48})
	if code != 200 || strings.Contains(string(body), "hskey") {
		t.Fatalf("the dry run: %d %s", code, body)
	}
	code, body = te.post(t, "/api/v1/home/mesh-users/"+string(ann)+"/keys", map[string]any{"hours": 48, "reusable": true})
	var made struct {
		Key     NewMeshKey `json:"key"`
		Command string     `json:"command"`
	}
	if err := json.Unmarshal(body, &made); err != nil || code != 200 || made.Key.Key == "" ||
		made.Command != "tailscale up --login-server https://mesh.example.com --auth-key "+made.Key.Key {
		t.Fatalf("making a key: %d %s", code, body)
	}
	// A second key, for a phone; Headscale lists both by their prefixes,
	// which tell them apart and never show the keys.
	code, body = te.post(t, "/api/v1/home/mesh-users/"+string(ann)+"/keys", map[string]any{"hours": 24})
	var phone struct {
		Key NewMeshKey `json:"key"`
	}
	if err := json.Unmarshal(body, &phone); err != nil || code != 200 || phone.Key.Key == "" {
		t.Fatalf("making a second key: %d %s", code, body)
	}
	var keys MeshKeys
	te.getJSON(t, "/api/v1/home/mesh-users/"+string(ann)+"/keys", &keys)
	listed := map[uint64]string{}
	for _, k := range keys.Keys {
		listed[k.ID] = k.Prefix
	}
	if len(keys.Keys) != 2 || listed[made.Key.ID] != made.Key.Prefix || listed[phone.Key.ID] != phone.Key.Prefix ||
		made.Key.Prefix == phone.Key.Prefix || !strings.HasPrefix(made.Key.Key, made.Key.Prefix+"-") ||
		len(made.Key.Prefix) != len(keyScheme)+keyPrefixLength {
		t.Errorf("the keys: %+v, made %+v and %+v", keys, made.Key, phone.Key)
	}
	shown := string(mustJSON(keys))
	for _, k := range []NewMeshKey{made.Key, phone.Key} {
		if secret := strings.TrimPrefix(k.Key, k.Prefix+"-"); secret == k.Key || strings.Contains(shown, secret) {
			t.Errorf("the list shows the key %s: %s", k.Prefix, shown)
		}
	}
	if got := te.eventsOf(t, EventMeshKey); len(got) != 2 {
		t.Errorf("key events: %v", got)
	}
	records, _, err := te.Events.QueryAudit(ctx, eventsAudit(string(PermMeshKeys)))
	if err != nil || len(records) != 2 || strings.Contains(records[0].Summary, made.Key.Key) || strings.Contains(records[1].Summary, made.Key.Key) {
		t.Errorf("the audit log: %+v, %v", records, err)
	}
	code, body = te.post(t, "/api/v1/home/mesh-users/"+string(ann)+"/keys/"+itoa(int64(made.Key.ID))+"/expire", nil)
	if code != 200 || !strings.Contains(string(body), `"done":true`) {
		t.Errorf("expiring the key: %d %s", code, body)
	}

	// The laptop joins and offers the home network; its route is
	// approved, then it is removed.
	node, err := simJoinNode(ctx, te.Machine, "ann", "laptop", "192.168.1.0/24")
	if err != nil {
		t.Fatal(err)
	}
	var nodes MeshNodes
	te.getJSON(t, "/api/v1/home/mesh/nodes", &nodes)
	if len(nodes.Nodes) != 1 || nodes.Nodes[0].Name != "laptop" || !slices.Equal(nodes.Nodes[0].AvailableRoutes, []string{"192.168.1.0/24"}) {
		t.Fatalf("the devices: %+v", nodes)
	}
	resp := te.api.PutCtx(te.ctx(), "/api/v1/home/mesh/nodes/"+itoa(int64(node))+"/routes", map[string]any{"routes": []string{"192.168.1.0/24"}})
	if resp.Code != 200 {
		t.Fatalf("approving the route: %d %s", resp.Code, resp.Body)
	}
	if err := te.m.watchMesh(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if m := get(t, te, Mesh, mesh); m.Status.Nodes != 1 || m.Status.Online != 1 || m.Status.Users != 1 {
		t.Errorf("the mesh network's status: %+v", m.Status)
	}
	if u := get(t, te, MeshUser, ann); u.Status.Nodes != 1 {
		t.Errorf("ann's devices: %+v", u.Status)
	}
	resp = te.api.DeleteCtx(te.ctx(), "/api/v1/home/mesh/nodes/"+itoa(int64(node)))
	if resp.Code != 200 {
		t.Fatalf("removing the laptop: %d %s", resp.Code, resp.Body)
	}
	te.getJSON(t, "/api/v1/home/mesh/nodes", &nodes)
	if len(nodes.Nodes) != 0 {
		t.Errorf("the laptop stayed: %+v", nodes)
	}

	// The network's devices come from its prefixes, which other services
	// can let in.
	nets, err := (&vpnProvider{m: te.m}).Networks(ctx, te.Store)
	if err != nil || len(nets) != 1 || nets[0].Kind != "mesh" || len(nets[0].Prefixes) != 2 {
		t.Errorf("home.vpn says %+v, %v", nets, err)
	}

	// Removing the mesh network takes its users, Headscale and its data.
	te.apply(t, "Remove the mesh network", remove(Mesh.Name(), mesh))
	if users, _ := listAll(ctx, te.Store, MeshUser, nil); len(users) != 0 {
		t.Errorf("%d users stayed", len(users))
	}
	if te.exists(headscaleState) || te.exists(headscaleConfig) {
		t.Error("Headscale's data stayed")
	}
	if pubs, _ := te.edge.Publications(ctx, te.Store, mesh); len(pubs) != 0 {
		t.Errorf("Headscale is still published: %+v", pubs)
	}
}

// A mesh network set up with an older release of Headscale runs the new one
// once Racksail's update brings it: the panel reconciles everything when it
// starts, and Headscale starts again with the release its service names.
// Afterwards a reconcile leaves it running.
func TestMeshRunsANewRelease(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	mesh := store.NewID(Mesh.Info().Prefix)
	te.apply(t, "Set up the mesh network", create(t, Mesh.Name(), mesh, MeshSpec{Host: "mesh.example.com"}, nil))
	units := te.Machine.Backend().Units
	pid := func() int {
		t.Helper()
		st, err := units.Status(ctx, headscaleUnit)
		if err != nil || !st.Active() {
			t.Fatalf("Headscale = %+v, %v; want it running", st, err)
		}
		return st.MainPID
	}
	st := get(t, te, Mesh, mesh).Status
	st.Version = "0.29.4"
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.UpdateStatus(ctx, mesh, mustJSON(st))
	}); err != nil {
		t.Fatal(err)
	}
	before := pid()
	if err := te.Runner.Reconcile(ctx, mesh, nil); err != nil {
		t.Fatal(err)
	}
	after := pid()
	if after == before {
		t.Error("Headscale didn't start again with the new release")
	}
	if got := get(t, te, Mesh, mesh).Status.Version; got != headscaleRelease.Version {
		t.Errorf("the mesh network runs Headscale %q, not %q", got, headscaleRelease.Version)
	}
	if err := te.Runner.Reconcile(ctx, mesh, nil); err != nil {
		t.Fatal(err)
	}
	if pid() != after {
		t.Error("Headscale started again with the release it had")
	}
}

// Headscale stops while a restore puts its users and devices back, and
// nothing starts it on the ones before until that is done: neither a
// reconcile nor a person.
func TestMeshWaitsForItsData(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "backups")
	ctx := context.Background()
	mesh := store.NewID(Mesh.Info().Prefix)
	te.apply(t, "Set up the mesh network", create(t, Mesh.Name(), mesh, MeshSpec{Host: "mesh.example.com"}, nil))
	te.RequireUnit(t, headscaleUnit, "active")
	backups := te.m.Backups()
	i := slices.IndexFunc(backups, func(b modules.Backup) bool { return b.Kind == Mesh.Name() })
	run := func(steps func(context.Context, *store.Resource) ([]agent.Step, error)) {
		t.Helper()
		list, err := steps(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := agent.Execute(ctx, te.Agent, list, agent.CallOptions{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	te.restores.Await(mesh)
	run(backups[i].Stop)
	if err := te.Runner.Reconcile(ctx, mesh, nil); err != nil {
		t.Fatal(err)
	}
	te.RequireUnit(t, headscaleUnit, "inactive")
	if st := get(t, te, Mesh, mesh).Status; st.Phase != store.PhasePending || st.Code != ErrAwaitsData.Code {
		t.Errorf("while its data is put back, its status = %+v", st.Status)
	}
	restart := changeset.Change{Op: changeset.OpAction, Kind: Mesh.Name(), ID: mesh, Action: "restart"}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{restart}}); !ErrAwaitsData.Is(err) {
		t.Errorf("starting it by hand was refused with %v", err)
	}
	run(backups[i].Start)
	te.RequireUnit(t, headscaleUnit, "active")
	te.restores.Await()
	if err := te.Runner.Reconcile(ctx, mesh, nil); err != nil {
		t.Fatal(err)
	}
	if st := get(t, te, Mesh, mesh).Status; st.Phase != store.PhaseReady || st.Version != headscaleRelease.Version {
		t.Errorf("once its data is back, its status = %+v", st)
	}
}

// A mesh network on a host an account's site publishes is refused with the
// edge's own answer however often it's asked for, as previews are.
// Refusing isn't failing, so the hook that publishes Headscale stays on
// and goes on refusing the host.
func TestMeshOnATakenHostIsRefused(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	site := capabilities.Owner{ID: store.NewID("site"), Kind: "web.site", Scope: te.Account(t)}
	if _, err := te.edge.Publish(ctx, te.Store, capabilities.PublishRequest{Owner: site, Publications: []capabilities.EdgePublication{{
		Name: "site", Host: "mesh.example.com", Access: capabilities.EdgePublic,
		Upstream: capabilities.EdgeUpstream{Network: "unix", Address: "/run/racksail/site.sock"},
	}}}); err != nil {
		t.Fatal(err)
	}
	mesh := create(t, Mesh.Name(), "", MeshSpec{Host: "mesh.example.com"}, nil)
	for i := range hooks.BreakerThreshold + 1 {
		_, err := te.Submit(t, changeset.Request{Title: "Set up the mesh network", DryRun: i < hooks.BreakerThreshold, Changes: []changeset.Change{mesh}})
		if !capabilities.ErrHostTaken.Is(err) || errors.Is(err, hooks.ErrHookFailed) || i18n.From(err).Status != http.StatusConflict {
			t.Fatalf("the mesh network on a taken host, the %d. time: %v", i+1, err)
		}
	}
	point := hooks.KindPoint(Mesh.Name(), "create", changeset.StagePlan)
	if off := te.Hooks.Registry.Disabled(); len(off) != 0 || len(te.Hooks.Registry.For(point, hooks.Modify)) == 0 {
		t.Errorf("refusals switched hooks off: %+v", off)
	}
}

// A machine on the network is woken with its magic packet, its SecureOn
// password included, and the wake-up is recorded.
func TestWakeFlow(t *testing.T) {
	te := newEnv(t)
	pc := store.NewID(WakeDevice.Info().Prefix)
	te.apply(t, "Add the desktop", create(t, WakeDevice.Name(), pc, WakeDeviceSpec{Name: "Desktop", MAC: "52-54-00-AA-BB-CC", Interface: "enp1s0"},
		map[string]string{"secureOn": "11:22:33:44:55:66"}))
	if d := get(t, te, WakeDevice, pc); d.Spec.MAC != "52:54:00:aa:bb:cc" || d.Spec.Port != 9 {
		t.Errorf("the defaults: %+v", d.Spec)
	}
	preview, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{action(WakeDevice.Name(), pc, "wake", nil)}})
	if err != nil || len(te.Machine.SentPackets()) != 0 {
		t.Fatalf("the preview sent packets: %v", err)
	}
	if steps, _ := json.Marshal(preview); strings.Contains(string(steps), "11:22:33:44:55:66") {
		t.Error("the SecureOn password is in the change set")
	}
	cs := te.apply(t, "Wake the desktop", action(WakeDevice.Name(), pc, "wake", nil))
	sent := te.Machine.SentPackets()
	want, _ := system.WakePacket{MAC: "52:54:00:aa:bb:cc", SecureOn: "11:22:33:44:55:66"}.Bytes()
	if len(sent) != wakeCount || string(sent[0].Payload) != string(want) || sent[0].Address.String() != "255.255.255.255" || sent[0].Interface != "enp1s0" {
		t.Fatalf("sent %+v", sent)
	}
	if raw, _ := json.Marshal(cs); strings.Contains(string(raw), "11:22:33:44:55:66") {
		t.Error("the SecureOn password is in the change set")
	}
	if d := get(t, te, WakeDevice, pc); d.Status.LastWokenAt.IsZero() || d.Status.Sent != wakeCount {
		t.Errorf("the status: %+v", d.Status)
	}
	if got := te.eventsOf(t, "home.wake_device.woken"); len(got) != 1 {
		t.Errorf("woken: %v", got)
	}
}

// A name in a zone this server serves follows the public address through
// the DNS module, says what to do without it, and one at an outside
// provider is kept there.
func TestDynamicDNSFlow(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	home := store.NewID(DynamicDNS.Info().Prefix)
	te.apply(t, "Keep home.example.com current", create(t, DynamicDNS.Name(), home, DynamicDNSSpec{Name: "Home.Example.com.", Addresses: "both"}, nil))
	// A new name is checked at once, by the background work.
	eventually(t, "the first check", func() bool { return len(te.eventsOf(t, EventAddressChanged)) == 1 })
	n := get(t, te, DynamicDNS, home)
	if n.Spec.Name != "home.example.com" || n.Status.IPv4 != "203.0.113.10" || n.Status.IPv6 != "2001:db8::10" || n.Status.Zone != "example.com" || n.Status.Phase != store.PhaseReady {
		t.Fatalf("the name: %+v %+v", n.Spec, n.Status)
	}
	owned := te.dns.Owned(home)
	if len(owned) != 2 || !slices.ContainsFunc(owned, func(r capabilities.DNSRecord) bool { return r.Type == capabilities.DNSA && r.Value == "203.0.113.10" }) {
		t.Errorf("the records: %+v", owned)
	}
	if got := te.eventsOf(t, EventAddressChanged); len(got) != 1 {
		t.Errorf("address changes: %v", got)
	}

	// The address changes; the next check follows it.
	te.Machine.SetDownload(addressServices[4][0], []byte("198.51.100.77\n"))
	cs := te.apply(t, "Check now", action(DynamicDNS.Name(), home, "check", nil))
	var out CheckOutput
	_ = json.Unmarshal(cs.Changes[0].Output, &out)
	if !out.Changed || out.IPv4 != "198.51.100.77" {
		t.Errorf("the check: %+v", out)
	}
	if owned := te.dns.Owned(home); !slices.ContainsFunc(owned, func(r capabilities.DNSRecord) bool { return r.Value == "198.51.100.77" }) {
		t.Errorf("the records after the change: %+v", owned)
	}

	// A name in no zone here waits, with the records to make by hand.
	other := store.NewID(DynamicDNS.Info().Prefix)
	te.apply(t, "Keep home.example.org current", create(t, DynamicDNS.Name(), other, DynamicDNSSpec{Name: "home.example.org"}, nil))
	_, err := te.m.checkName(ctx, other)
	if !ErrNotServedHere.Is(err) {
		t.Errorf("a name in no zone here: %v", err)
	}
	n = get(t, te, DynamicDNS, other)
	if n.Status.Phase != store.PhaseDegraded || len(n.Status.Manual) != 1 || n.Status.Manual[0].Value != "198.51.100.77" {
		t.Errorf("the name waits as %+v", n.Status)
	}
	items, _ := te.m.inboxItems(ctx, te.Services)
	if !slices.ContainsFunc(items, func(i inbox.Item) bool { return i.Code == "name_stale" && i.Subject == other }) {
		t.Errorf("the inbox: %+v", items)
	}

	// Without the DNS module, names wait for it.
	te.SetAvailable(t, "dns", false)
	if _, err := te.m.checkName(ctx, home); err != nil && !ErrNoDNS.Is(err) {
		t.Fatal(err)
	}
	te.Machine.SetDownload(addressServices[4][0], []byte("198.51.100.78\n"))
	if _, err := te.m.checkName(ctx, home); !ErrNoDNS.Is(err) {
		t.Errorf("without the DNS module: %v", err)
	}
	if n := get(t, te, DynamicDNS, home); n.Status.Phase != store.PhaseDegraded || n.Status.Code != "home.no_dns" {
		t.Errorf("the name without DNS: %+v", n.Status)
	}
	te.SetAvailable(t, "dns", true)

	// Behind the carrier's NAT nothing can help, which the inbox says.
	te.Machine.SetDownload(addressServices[4][0], []byte("100.90.1.2\n"))
	if _, err := te.m.checkName(ctx, home); !ErrCarrierNAT.Is(err) {
		t.Errorf("behind the carrier's NAT: %v", err)
	}
	if n := get(t, te, DynamicDNS, home); !n.Status.CarrierNAT {
		t.Errorf("the status: %+v", n.Status)
	}
	if got := te.eventsOf(t, EventCarrierNAT); len(got) != 1 {
		t.Errorf("carrier NAT: %v", got)
	}
	te.Machine.SetDownload(addressServices[4][0], []byte("198.51.100.77\n"))

	// An outside provider an add-on brings keeps the name there.
	cloud := capabilitiestest.NewDNSProvider("example.net")
	if err := te.Hooks.Registry.Register(hooks.Registration{
		Point: hooks.ProvideDNS, Kind: hooks.Provide, Owner: "addon:cloud-dns",
		Provider: &hooks.Provider{Name: "cloud", Title: "Cloud DNS", Open: func(ctx context.Context, settings json.RawMessage) (any, error) {
			var s map[string]any
			_ = json.Unmarshal(settings, &s)
			if s["secret"] != "api-token" || s["account"] != "home" {
				return nil, i18n.ErrBadRequest.New("reason", "wrong settings")
			}
			return cloud, nil
		}},
	}); err != nil {
		t.Fatal(err)
	}
	var providers struct {
		Providers []DNSProvider `json:"providers"`
	}
	te.getJSON(t, "/api/v1/home/dns-providers", &providers)
	if len(providers.Providers) != 1 || providers.Providers[0].Name != "cloud" {
		t.Errorf("providers: %+v", providers)
	}
	if _, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{create(t, DynamicDNS.Name(), "", DynamicDNSSpec{Name: "x.example.net", Provider: "nobody"}, nil)}}); !ErrUnknownProvider.Is(err) {
		t.Errorf("an unknown provider: %v", err)
	}
	away := store.NewID(DynamicDNS.Info().Prefix)
	te.apply(t, "Keep vpn.example.net current at the cloud", create(t, DynamicDNS.Name(), away,
		DynamicDNSSpec{Name: "vpn.example.net", Provider: "cloud", Settings: map[string]any{"account": "home"}}, map[string]string{"secret": "api-token"}))
	if _, err := te.m.checkName(ctx, away); err != nil {
		t.Fatal(err)
	}
	if recs, _ := cloud.Records(ctx, "example.net"); len(recs) != 1 || recs[0].Name != "vpn.example.net" || recs[0].Value != "198.51.100.77" {
		t.Errorf("the provider's records: %+v", recs)
	}
	if n := get(t, te, DynamicDNS, away); n.Status.Zone != "example.net" || n.Status.Phase != store.PhaseReady {
		t.Errorf("the name at the provider: %+v", n.Status)
	}
	te.apply(t, "Stop keeping it", remove(DynamicDNS.Name(), away))
	if recs, _ := cloud.Records(ctx, "example.net"); len(recs) != 0 {
		t.Errorf("the provider kept %+v", recs)
	}
	// Deleting a name in a zone here releases its records.
	te.apply(t, "Stop keeping home.example.com", remove(DynamicDNS.Name(), home))
	if owned := te.dns.Owned(home); len(owned) != 0 {
		t.Errorf("the records stayed: %+v", owned)
	}
}

// The sensors are set up from the panel, which installs lm-sensors; a
// reading past a limit raises an alert, and clears it once it is back.
func TestSensorsFlow(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	var view SensorsView
	te.getJSON(t, "/api/v1/home/sensor-readings", &view)
	if view.SetUp || view.Installed || len(view.Readings) != 0 {
		t.Errorf("before the sensors are set up: %+v", view)
	}
	settings := store.NewID(Sensors.Info().Prefix)
	above := 40.0
	te.apply(t, "Set the sensors up", create(t, Sensors.Name(), settings, SensorsSpec{Alerts: []SensorAlert{{Chip: "coretemp-isa-0000", Label: "Package id 0", Above: &above}}}, nil))
	if installed, _ := te.Machine.Backend().Packages.Installed(ctx, "lm-sensors"); len(installed) != 1 {
		t.Fatal("lm-sensors isn't installed")
	}
	te.getJSON(t, "/api/v1/home/sensor-readings", &view)
	if !view.SetUp || !view.Installed || len(view.Readings) < 5 || len(view.Alerting) != 1 {
		t.Errorf("the sensors: %+v", view)
	}
	if err := te.m.watchSensors(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := te.eventsOf(t, EventSensorAlert); len(got) != 1 || !strings.Contains(got[0], "Package id 0") {
		t.Errorf("alerts: %v", got)
	}
	// The alert is a warning, which the home screen shows once: the
	// module's own item stands for it for as long as it lasts.
	alerts := inbox.Registration{Name: "alerts", Source: inbox.Alerts{Events: te.Events, Types: te.m.Events, Store: te.Store}}
	shown := func(sources ...inbox.Registration) []string {
		t.Helper()
		res, err := inbox.New(ctx, inbox.Options{Sources: sources}).List(ctx, inbox.Query{All: true}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range res.Items {
			if it.Subject == settings {
				out = append(out, it.ID)
			}
		}
		return out
	}
	all := append([]inbox.Registration{alerts}, te.m.InboxSources(te.Services)...)
	if got := shown(alerts); len(got) != 1 {
		t.Errorf("the alert alone = %v", got)
	}
	if got, want := shown(all...), []string{"home.sensor.coretemp-isa-0000.Package id 0"}; !slices.Equal(got, want) {
		t.Errorf("on the home screen = %v, want %v", got, want)
	}
	s := get(t, te, Sensors, settings)
	if len(s.Status.Alerting) != 1 || s.Status.Alerting[0].Limit != 40 || s.Status.Sensors < 5 {
		t.Errorf("the status: %+v", s.Status)
	}
	samples, err := (&monitoring{m: te.m}).Collect(ctx)
	if err != nil || !slices.ContainsFunc(samples, func(m capabilities.MetricSample) bool {
		return m.Name == "racksail_home_sensor_temperature_celsius" && m.Labels["label"] == "Package id 0" && m.Value == 48
	}) {
		t.Errorf("metrics: %+v, %v", samples, err)
	}
	// Watching again keeps when it went past.
	since := s.Status.Alerting[0].Since
	if err := te.m.watchSensors(ctx, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if s := get(t, te, Sensors, settings); !s.Status.Alerting[0].Since.Equal(since) || len(te.eventsOf(t, EventSensorAlert)) != 1 {
		t.Errorf("the alert moved: %+v", s.Status.Alerting)
	}
	higher := 90.0
	spec := s.Spec
	spec.Alerts[0].Above = &higher
	te.apply(t, "Raise the limit", changeset.Change{Op: changeset.OpUpdate, Kind: Sensors.Name(), ID: settings, Spec: mustJSON(spec)})
	if err := te.m.watchSensors(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := te.eventsOf(t, EventSensorCleared); len(got) != 1 {
		t.Errorf("cleared: %v", got)
	}
	if got := shown(all...); len(got) != 0 {
		t.Errorf("back within its limits, the home screen shows %v", got)
	}
	if got := shown(alerts); len(got) != 0 {
		t.Errorf("back within its limits, the alert shows: %v", got)
	}
}

// An app behind sign-in is published through the edge with the panel's
// sign-in in front, and its public paths without.
func TestSSOAppFlow(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	// The app's zone is hosted elsewhere, so its record is made by hand.
	record := capabilities.DNSRecord{Name: "ha.example.com", Type: capabilities.DNSA, Value: "203.0.113.10"}
	te.edge.Manual = map[string][]capabilities.DNSRecord{"ha.example.com": {record}}
	app := store.NewID(SSOApp.Info().Prefix)
	te.apply(t, "Put Home Assistant behind sign-in", create(t, SSOApp.Name(), app,
		SSOAppSpec{Name: "Home Assistant", Host: "ha.example.com", Upstream: "https://192.168.1.20:8123", PublicPaths: []string{"/api"}}, nil))
	pubs, err := te.edge.Publications(ctx, te.Store, app)
	if err != nil || len(pubs) != 2 {
		t.Fatalf("the publications: %+v, %v", pubs, err)
	}
	main := pubs[slices.IndexFunc(pubs, func(p capabilities.EdgePublication) bool { return p.Name == appPublication })]
	if main.Access != capabilities.EdgePanel || main.Permission != string(PermUseApp) || main.Upstream.Address != "192.168.1.20:8123" || !main.Upstream.TLS {
		t.Errorf("the app's publication: %+v", main)
	}
	public := pubs[slices.IndexFunc(pubs, func(p capabilities.EdgePublication) bool { return p.Path == "/api" })]
	if public.Access != capabilities.EdgePublic || public.Host != "ha.example.com" {
		t.Errorf("the public path: %+v", public)
	}
	if a := get(t, te, SSOApp, app); a.Status.URL != "https://ha.example.com/" || !slices.Equal(a.Status.Manual, []capabilities.DNSRecord{record}) {
		t.Errorf("the status: %+v", a.Status)
	}
	for name, spec := range map[string]SSOAppSpec{
		"no port":     {Name: "x", Upstream: "192.168.1.20"},
		"path":        {Name: "x", Upstream: "http://192.168.1.20:80/admin"},
		"whole app":   {Name: "x", Upstream: "192.168.1.20:80", PublicPaths: []string{"/"}},
		"bad host":    {Name: "x", Upstream: "192.168.1.20:80", Host: "Not a host"},
		"wildcard ip": {Name: "x", Upstream: "0.0.0.0:80"},
	} {
		if _, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{create(t, SSOApp.Name(), "", spec, nil)}}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	te.apply(t, "Take it off", remove(SSOApp.Name(), app))
	if pubs, _ := te.edge.Publications(ctx, te.Store, app); len(pubs) != 0 {
		t.Errorf("the app stayed published: %+v", pubs)
	}
}

// On a server without a full name an app behind sign-in without a host gets
// a port of the server, which its public paths are at too, until it is
// given a host.
func TestSSOAppAtAPort(t *testing.T) {
	te := newEnv(t)
	te.edge.Nameless = true
	ctx := context.Background()
	app := store.NewID(SSOApp.Info().Prefix)
	spec := SSOAppSpec{Name: "Home Assistant", Upstream: "192.168.1.20:8123", PublicPaths: []string{"/api"}}
	te.apply(t, "Put Home Assistant behind sign-in", create(t, SSOApp.Name(), app, spec, nil))
	pubs, err := te.edge.Publications(ctx, te.Store, app)
	if err != nil || len(pubs) != 2 || pubs[0].Port != 62000 || pubs[1].Port != 62000 {
		t.Fatalf("the publications: %+v, %v", pubs, err)
	}
	if a := get(t, te, SSOApp, app); a.Status.Port != 62000 || a.Status.URL != "" || a.Status.Host != "" {
		t.Errorf("the status at a port: %+v", a.Status)
	}
	spec.Host = "ha.example.com"
	te.apply(t, "Give it a name", changeset.Change{Op: changeset.OpUpdate, Kind: SSOApp.Name(), ID: app, Spec: mustJSON(spec)})
	if a := get(t, te, SSOApp, app); a.Status.Port != 0 || a.Status.URL != "https://ha.example.com/" || a.Status.Host != "ha.example.com" {
		t.Errorf("the status at a name: %+v", a.Status)
	}
}

// The people who may use an app are listed with how: through their role on
// the whole server, because it was given to them, or not at all.
func TestAccess(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	app := store.NewID(SSOApp.Info().Prefix)
	te.apply(t, "Put the wiki behind sign-in", create(t, SSOApp.Name(), app, SSOAppSpec{Name: "Wiki", Host: "wiki.example.com", Upstream: "192.168.1.30:8080"}, nil))
	people := []identity.UserSpec{
		{Username: "root", Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}},
		{Username: "ann", Name: "Ann", Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: store.ServerScope(), Object: app, Permissions: []auth.Permission{PermUseApp}}}},
		{Username: "bob", Disabled: true},
	}
	err := te.Store.Write(ctx, store.WriteMeta{Actor: "test"}, func(tx store.Tx) error {
		for _, p := range people {
			r := &store.Resource{Meta: store.Meta{ID: store.NewID(identity.UserKind.Info().Prefix), Kind: identity.UserKind.Name(), Scope: store.ServerScope()}, Spec: mustJSON(p)}
			if err := tx.Create(ctx, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Permission string   `json:"permission"`
		People     []Person `json:"people"`
	}
	te.getJSON(t, "/api/v1/home/access?resource="+string(app), &out)
	got := map[string]string{}
	for _, p := range out.People {
		got[p.Username] = p.Access
	}
	if out.Permission != string(PermUseApp) || len(got) != 3 || got["root"] != "admin" || got["ann"] != "granted" || got["bob"] != "none" {
		t.Errorf("access: %+v", out)
	}
	if resp := te.api.GetCtx(te.ctx(), "/api/v1/home/access?resource="+string(te.Admin.ID)); resp.Code != 404 {
		t.Errorf("access to what isn't an app: %d", resp.Code)
	}
}

// home.sso makes clients for other modules' apps, with a secret it keeps,
// and releases them with their owner.
func TestSignOnCapability(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	te.Services.Config.Panel.Hostname = "panel.example.com"
	sso := &singleSignOn{m: te.m}
	owner := capabilities.Owner{ID: store.NewID("tapp"), Kind: "containers.app", Scope: store.ServerScope()}
	plan, err := sso.Ensure(ctx, te.Store, capabilities.SignOnRequest{Owner: owner, Name: "Wiki", RedirectURIs: []string{"https://wiki.example.com/oauth"}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Issuer != "https://panel.example.com/api/v1/home/oidc" || !strings.HasPrefix(plan.ClientID, "wiki-") || len(plan.Changes) != 1 {
		t.Fatalf("the plan: %+v", plan)
	}
	if secret, err := te.Services.Secrets.Get(ctx, secrets.Ref(plan.Secret)); err != nil || len(secret) < 32 {
		t.Errorf("the client's secret: %v", err)
	}
	if err := capabilitiesContribute(t, te, plan.Changes); err != nil {
		t.Fatal(err)
	}
	clients, _ := listAll(ctx, te.Store, OIDCClient, nil)
	if len(clients) != 1 || clients[0].Labels[capabilities.OwnerLabel] != string(owner.ID) || clients[0].Spec.Secret != plan.Secret {
		t.Fatalf("the client: %+v", clients)
	}
	again, err := sso.Ensure(ctx, te.Store, capabilities.SignOnRequest{Owner: owner, Name: "Wiki", RedirectURIs: []string{"https://wiki.example.com/oauth2"}})
	if err != nil || again.ClientID != plan.ClientID || again.Changes[0].Op != changeset.OpUpdate {
		t.Errorf("asking again: %+v, %v", again, err)
	}
	release, err := sso.Release(ctx, te.Store, owner.ID)
	if err != nil || len(release) != 1 || release[0].Op != changeset.OpDelete {
		t.Errorf("releasing: %+v, %v", release, err)
	}
}

// capabilitiesContribute applies what a capability answered with as the
// owner's change set would.
func capabilitiesContribute(t *testing.T, te *testEnv, changes []changeset.Change) error {
	t.Helper()
	_, err := te.Submit(t, changeset.Request{Title: "Owner's change", Changes: changes})
	te.Settle(t)
	return err
}

// Everything the module runs is a monitoring target with checks, its
// metrics are valid, and its health checks pass while it works.
func TestMonitoringAndHealth(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	vpn := store.NewID(VPN.Info().Prefix)
	te.apply(t, "Set things up",
		create(t, UPS.Name(), "", UPSSpec{Name: "rack", Connection: "usb"}, nil),
		create(t, VPN.Name(), vpn, VPNSpec{Interface: "wg0"}, nil),
		create(t, Mesh.Name(), "", MeshSpec{Host: "mesh.example.com"}, nil),
	)
	if err := te.m.watchUPS(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	targets, err := (&monitoring{m: te.m}).Targets(ctx, te.Store)
	if err != nil || len(targets) != 3 {
		t.Fatalf("targets: %+v, %v", targets, err)
	}
	for _, tg := range targets {
		if len(tg.Units) == 0 || len(tg.Checks) == 0 {
			t.Errorf("%s has no units or checks", tg.Name)
		}
		// A check is named by a short noun, as the alert of one that
		// fails says "UPS rack is down: its nut-monitor check fails".
		for _, c := range tg.Checks {
			if strings.Contains(c.Name, " ") || strings.HasSuffix(c.Name, ".service") {
				t.Errorf("%s is down: its %s check fails: reads badly", tg.Name, c.Name)
			}
		}
	}
	samples, err := (&monitoring{m: te.m}).Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(samples, func(m capabilities.MetricSample) bool {
		return m.Name == "racksail_home_ups_battery_charge_percent" && m.Value == 100
	}) {
		t.Errorf("samples: %+v", samples)
	}
	for _, hc := range te.m.HealthChecks() {
		if err := hc.Check(ctx, te.Services); err != nil {
			t.Errorf("health check %s: %v", hc.Name, err)
		}
	}
	// A stopped Headscale fails its check.
	if err := te.Machine.Backend().Units.Stop(ctx, headscaleUnit); err != nil {
		t.Fatal(err)
	}
	for _, hc := range te.m.HealthChecks() {
		if hc.Name == "headscale" && hc.Check(ctx, te.Services) == nil {
			t.Error("a stopped Headscale passed its check")
		}
	}
}

// Client IDs other modules' apps get fit the pattern of a client ID,
// whatever their names, and differ by their owners.
func TestOwnedClientID(t *testing.T) {
	pattern := regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{2,63}$`)
	long := strings.Repeat("Photo library ", 10)
	for _, c := range []struct {
		name  string
		owner store.ID
	}{
		{"Immich", "app_01j9zq5m8x2v7b4n6c3d1e0f9g"},
		{long, "app_01j9zq5m8x2v7b4n6c3d1e0f9g"},
		{"", "app_01j9zq5m8x2v7b4n6c3d1e0f9g"},
		{"Grafana", "x"},
	} {
		id := ownedClientID(c.name, c.owner)
		if !pattern.MatchString(id) {
			t.Errorf("%q of %s: %q", c.name, c.owner, id)
		}
	}
	if a, b := ownedClientID("Immich", "app_01j9zq5m8x2v7b4n6c3d1e0f9g"), ownedClientID("Immich", "app_01j9zq5m8x2v7b4n6c3d1e0f9h"); a == b {
		t.Errorf("two owners got %q", a)
	}
}

// The module's events, hints and backups name what is there.
func TestModuleDeclarations(t *testing.T) {
	m := New()
	seen := map[string]bool{}
	for _, e := range m.Events() {
		if seen[e.Name] || !strings.HasPrefix(e.Name, "home.") || e.Description == "" || e.Severity == "" {
			t.Errorf("event %+v", e)
		}
		seen[e.Name] = true
	}
	for _, typ := range upsEventTypes {
		if !seen[typ] {
			t.Errorf("%s isn't declared", typ)
		}
	}
	names := map[string]store.Kind{}
	for _, k := range kinds {
		names[k.Info().Name] = k
	}
	for _, h := range m.Hints() {
		k, ok := names[h.Kind]
		if !ok || h.Description == "" || len(h.Examples) == 0 {
			t.Errorf("hint %+v", h)
			continue
		}
		if h.Action != "" {
			if _, ok := k.Info().Action(h.Action); !ok {
				t.Errorf("hint for %s.%s, which isn't an action", h.Kind, h.Action)
			}
		}
	}
	for _, b := range m.Backups() {
		if _, ok := names[b.Kind]; !ok || b.Paths == nil {
			t.Errorf("backup %+v", b.Kind)
		}
	}
	for _, p := range m.Manifest().Permissions {
		if !slices.Contains([]string{string(PermUseApp), string(PermSignIn), string(PermMeshKeys), string(PermPeerKeys)}, p.Name) {
			t.Errorf("the manifest lists %s", p.Name)
		}
	}
}
