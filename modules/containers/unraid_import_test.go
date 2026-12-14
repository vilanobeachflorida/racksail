package containers

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Templates as an Unraid server keeps them in templates-user, with the
// masked variable's value left out, as a migration carries them.
const (
	piholeUnraidTemplate = `<?xml version="1.0"?>
<Container version="2">
  <Name>pihole</Name>
  <Repository>pihole/pihole:2024.07.0</Repository>
  <Network>br0</Network>
  <MyIP>192.168.1.53</MyIP>
  <Privileged>false</Privileged>
  <ExtraParams>--cap-add=NET_ADMIN --restart=always --hostname pihole --dns 127.0.0.1</ExtraParams>
  <WebUI>http://[IP]:[PORT:80]/admin</WebUI>
  <Config Name="DNS" Target="53" Default="53" Mode="tcp" Type="Port">53</Config>
  <Config Name="DNS over UDP" Target="53" Default="53" Mode="udp" Type="Port">53</Config>
  <Config Name="Web" Target="80" Default="80" Mode="tcp" Type="Port">80</Config>
  <Config Name="Config" Target="/etc/pihole" Default="" Mode="rw" Type="Path">/mnt/user/appdata/pihole/pihole</Config>
  <Config Name="Admin password" Target="WEBPASSWORD" Default="" Mode="" Type="Variable" Mask="true"></Config>
  <Config Name="Unset secret" Target="API_TOKEN" Default="" Mode="" Type="Variable" Mask="true"></Config>
  <Config Name="Time zone" Target="TZ" Default="" Mode="" Type="Variable">Europe/Amsterdam</Config>
</Container>`
	plexUnraidTemplate = `<?xml version="1.0"?>
<Container version="2">
  <Name>Plex-Media-Server</Name>
  <Repository>plexinc/pms-docker:latest</Repository>
  <Network>bridge</Network>
  <ExtraParams>--device=/dev/dri --ip 172.17.0.9 --log-opt max-size=10m</ExtraParams>
  <WebUI>http://[IP]:[PORT:32400]/web</WebUI>
  <Overview>Plex organizes video, music and photos.</Overview>
  <Config Name="Web" Target="32400" Default="32400" Mode="tcp" Type="Port">32400</Config>
  <Config Name="Config" Target="/config" Default="" Mode="rw" Type="Path">/mnt/user/appdata/Plex-Media-Server</Config>
  <Config Name="Media" Target="/media" Default="" Mode="ro" Type="Path">/mnt/user/media</Config>
  <Config Name="Transcode" Target="/transcode" Default="" Mode="rw" Type="Path">/tmp</Config>
  <Config Name="Time zone file" Target="/etc/localtime" Default="" Mode="ro" Type="Path">/etc/localtime</Config>
  <Config Name="Tuner" Target="/dev/ttyUSB0" Default="" Mode="" Type="Device">/dev/ttyUSB0</Config>
  <Config Name="Role" Target="com.example.role" Default="" Mode="" Type="Label">media</Config>
</Container>`
	proxyTemplate = `<?xml version="1.0"?>
<Container version="2">
  <Name>NginxProxyManager</Name>
  <Repository>jlesage/nginx-proxy-manager:latest</Repository>
  <Network>proxynet</Network>
  <Config Name="HTTP" Target="8080" Default="" Mode="tcp" Type="Port">1880</Config>
  <Config Name="HTTPS" Target="4443" Default="" Mode="tcp" Type="Port">18443</Config>
</Container>`
	vaultTemplate = `<?xml version="1.0"?>
<Container version="2">
  <Name>vaultwarden</Name>
  <Repository>vaultwarden/server:1.32.0</Repository>
  <Network>proxynet</Network>
  <ExtraParams>--restart unless-stopped</ExtraParams>
</Container>`
	torrentTemplate = `<?xml version="1.0"?>
<Container version="2">
  <Name>qbittorrent</Name>
  <Repository>lscr.io/linuxserver/qbittorrent:latest</Repository>
  <Network>container:gluetun</Network>
  <Config Name="Web" Target="8080" Default="" Mode="tcp" Type="Port">8080</Config>
</Container>`
	tunnelTemplate = `<?xml version="1.0"?>
<Container version="2">
  <Name>sabnzbd</Name>
  <Repository>lscr.io/linuxserver/sabnzbd:latest</Repository>
  <Network>wg2</Network>
  <Config Name="Web" Target="8080" Default="" Mode="tcp" Type="Port">8085</Config>
</Container>`
	toolTemplate = `<?xml version="1.0"?>
<Container version="2">
  <Name>tool</Name>
  <Repository>alpine:3.20</Repository>
  <Privileged>true</Privileged>
  <PostArgs>sleep infinity</PostArgs>
  <Config Name="Engine" Target="/var/run/docker.sock" Default="" Mode="rw" Type="Path">/var/run/docker.sock</Config>
</Container>`
	// Templates an Unraid server keeps of containers removed and made
	// again, which map the ports and take the names of the ones in use.
	oldPlexTemplate = `<Container version="2"><Name>Plex-old</Name><Repository>plexinc/pms-docker:latest</Repository><Config Name="Web" Target="32400" Mode="tcp" Type="Port">32400</Config></Container>`
	twinTemplate    = `<Container version="2"><Name>PiHole</Name><Repository>pihole/pihole:latest</Repository><Network>br0</Network></Container>`
	takenTemplate   = `<Container version="2"><Name>jellyfin</Name><Repository>jellyfin/jellyfin:10.10</Repository><Config Name="Web" Target="8096" Mode="tcp" Type="Port">8097</Config></Container>`
)

func templateItem(key, name, image, template string, volumes ...capabilities.AppVolume) capabilities.ArchiveItem {
	it := capabilities.ArchiveItem{Type: capabilities.ItemApp, Key: key, Title: name, App: &capabilities.AppItem{
		Name: name, Image: image, Volumes: volumes, Template: template,
	}}
	for _, v := range volumes {
		if v.Data != "" {
			it.Data = append(it.Data, capabilities.ItemData{Name: v.Data, Type: capabilities.ContentAppData, Format: capabilities.FormatTar})
		}
	}
	return it
}

func importedApps(t *testing.T, plan capabilities.ArchivePlan) map[string]AppSpec {
	t.Helper()
	out := map[string]AppSpec{}
	for _, c := range plan.Changes {
		if c.Kind != AppKind.Name() {
			continue
		}
		var s AppSpec
		if err := json.Unmarshal(c.Spec, &s); err != nil {
			t.Fatal(err)
		}
		out[s.Name] = s
	}
	return out
}

func mkdirAll(t *testing.T, e *modulestest.Env, dir string) {
	t.Helper()
	var dirs []string
	for d := dir; d != "/"; d = path.Dir(d) {
		dirs = append([]string{d}, dirs...)
	}
	for _, d := range dirs {
		if err := e.Machine.Backend().Files.Mkdir(context.Background(), d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
}

func TestUnraidTemplatesComeOverWhole(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	archive := &appArchive{m: moduleOf(t, e)}
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "jellyfin", Image: "jellyfin/jellyfin:10.10", Ports: []AppPort{{Container: 8096, Host: 8096}},
	}, nil)
	inPlace := path.Join(system.DataDisksDir, "cache/appdata/pihole/pihole")
	mkdirAll(t, e, inPlace)
	mkdirAll(t, e, "/etc")
	if err := e.Machine.Backend().Files.WriteFile(ctx, "/etc/localtime", []byte("TZif"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	req := capabilities.ArchiveImport{
		Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: "unraid"},
		Items: []capabilities.ArchiveItem{
			templateItem("app:pihole", "pihole", "pihole/pihole:2024.07.0", piholeUnraidTemplate, capabilities.AppVolume{Data: "appdata", Path: "/etc/pihole"}),
			templateItem("app:plex-media-server", "Plex-Media-Server", "plexinc/pms-docker:latest", plexUnraidTemplate,
				capabilities.AppVolume{Data: "appdata", Path: "/config"}, capabilities.AppVolume{Share: "share:media", Path: "/media", ReadOnly: true}),
			templateItem("app:nginxproxymanager", "NginxProxyManager", "jlesage/nginx-proxy-manager:latest", proxyTemplate),
			templateItem("app:vaultwarden", "vaultwarden", "vaultwarden/server:1.32.0", vaultTemplate),
			templateItem("app:qbittorrent", "qbittorrent", "lscr.io/linuxserver/qbittorrent:latest", torrentTemplate),
			templateItem("app:sabnzbd", "sabnzbd", "lscr.io/linuxserver/sabnzbd:latest", tunnelTemplate),
			templateItem("app:tool", "tool", "alpine:3.20", toolTemplate),
			templateItem("app:plex-old", "Plex-old", "plexinc/pms-docker:latest", oldPlexTemplate),
			templateItem("app:pihole-2", "PiHole", "pihole/pihole:latest", twinTemplate),
			templateItem("app:jellyfin", "jellyfin", "jellyfin/jellyfin:10.10", takenTemplate),
		},
		Secrets: []capabilities.ArchiveSecret{{Item: "app:pihole", Name: "spec.secretEnv", Value: "WEBPASSWORD=synthetic-admin-password\n"}},
		Data: []capabilities.ImportData{
			{Item: "app:pihole", Name: "appdata", Type: capabilities.ContentAppData, Path: inPlace, Unpacked: true, InPlace: true},
			{Item: "app:plex-media-server", Name: "appdata", Type: capabilities.ContentAppData, Path: "/srv/racksail/import/plex", Unpacked: true},
		},
	}
	// Without the share it mounts, Plex is left out, as an app imported
	// from its fields is.
	plan, err := archive.Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(plan.Skipped, func(s capabilities.SkippedItem) bool {
		return s.Key == "app:plex-media-server" && strings.Contains(s.Reason, "share:media")
	}) {
		t.Errorf("skipped %+v", plan.Skipped)
	}

	share := store.NewID("shr")
	req.IDs = map[string]store.ID{"share:media": share}
	plan, err = archive.Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	apps := importedApps(t, plan)

	// Templates of one app, or of the server's own, are left out with why
	// rather than stop the import.
	reasons := map[string]string{}
	for _, s := range plan.Skipped {
		reasons[s.Key] = s.Reason
	}
	if len(reasons) != 3 || !strings.Contains(reasons["app:plex-old"], "32400/tcp") || !strings.Contains(reasons["app:plex-old"], "plex-media-server") ||
		!strings.Contains(reasons["app:pihole-2"], "app:pihole") || !strings.Contains(reasons["app:jellyfin"], "jellyfin") {
		t.Errorf("skipped %v", reasons)
	}

	// Plex keeps its device, GPU, label, ports, time zone file and the
	// share; what the server doesn't have, such as /tmp, is left out, and
	// so is the old bridge's address.
	plex := apps["plex-media-server"]
	if !plex.GPU || !slices.Equal(plex.Devices, []string{"/dev/ttyUSB0"}) || plex.ContainerLabels["com.example.role"] != "media" {
		t.Errorf("plex %+v", plex)
	}
	if plex.Network.Mode != NetworkBridge || plex.Network.IPv4 != "" || len(plex.Ports) != 1 || plex.Ports[0].Host != 32400 || plex.Web == nil || plex.Web.Path != "/web" {
		t.Errorf("plex's network %+v, ports %+v, web %+v", plex.Network, plex.Ports, plex.Web)
	}
	if plex.Description != "Plex organizes video, music and photos." || plex.Source != "Unraid template Plex-Media-Server" {
		t.Errorf("plex is described as %q, from %q", plex.Description, plex.Source)
	}
	paths := map[string]AppVolume{}
	for _, v := range plex.Volumes {
		paths[v.Path] = v
	}
	if len(paths) != 3 || paths["/config"].Type != VolumeData || paths["/media"].Share != share || !paths["/media"].ReadOnly || paths["/etc/localtime"].Source != "/etc/localtime" {
		t.Errorf("plex mounts %+v", plex.Volumes)
	}

	// Pi-hole had its own address on the LAN, which no network here gives
	// yet: it waits, stopped and publishing no ports, which would take the
	// server's own DNS and web ports.
	pihole := apps["pihole"]
	if pihole.Network.Mode != NetworkBridge || len(pihole.Ports) != 0 || !pihole.Stopped {
		t.Errorf("pi-hole without a LAN network: %+v, ports %+v", pihole.Network, pihole.Ports)
	}
	if !slices.Equal(pihole.CapAdd, []string{"NET_ADMIN"}) || pihole.Restart != "always" || pihole.Hostname != "pihole" || pihole.Env["TZ"] != "Europe/Amsterdam" {
		t.Errorf("pi-hole %+v", pihole)
	}
	// The masked variable the source gives a value for is a secret one;
	// the one it gives none for isn't named without a value.
	if !slices.Equal(pihole.SecretEnvNames, []string{"WEBPASSWORD"}) {
		t.Errorf("pi-hole's secret variables %v", pihole.SecretEnvNames)
	}
	for _, c := range plan.Changes {
		if c.Kind == AppKind.Name() && plan.IDs["app:pihole"] == c.ID && c.Secrets["secretEnv"] != "WEBPASSWORD=synthetic-admin-password\n" {
			t.Errorf("pi-hole's secrets %v", c.Secrets)
		}
	}
	// Its appdata stays on the disk that became the server's.
	if !slices.ContainsFunc(pihole.Volumes, func(v AppVolume) bool { return v.Type == VolumeHost && v.Source == inPlace && v.Path == "/etc/pihole" }) {
		t.Errorf("pi-hole mounts %+v", pihole.Volumes)
	}

	// The apps that shared a network of the old server's own share a
	// bridge made for it, and find each other by their old names.
	npm, vault := apps["nginxproxymanager"], apps["vaultwarden"]
	nets := 0
	var made NetworkSpec
	for _, c := range plan.Changes {
		if c.Kind == NetworkKind.Name() {
			nets++
			if err := json.Unmarshal(c.Spec, &made); err != nil {
				t.Fatal(err)
			}
			if npm.Network.Network != c.ID || vault.Network.Network != c.ID {
				t.Errorf("the apps join %s and %s, not the network made, %s", npm.Network.Network, vault.Network.Network, c.ID)
			}
		}
	}
	if nets != 1 || made.Name != "proxynet" || made.Driver != "bridge" {
		t.Errorf("networks made: %d, %+v", nets, made)
	}
	if len(npm.Ports) != 2 || npm.Ports[0].Host != 1880 || npm.Ports[0].Container != 8080 || !slices.Contains(npm.Network.Aliases, "NginxProxyManager") {
		t.Errorf("the proxy %+v, ports %+v", npm.Network, npm.Ports)
	}
	if vault.Restart != "unless-stopped" || len(vault.Network.Aliases) != 0 {
		t.Errorf("vaultwarden %+v", vault)
	}

	// An app whose traffic went through another container, or through one
	// of the old server's WireGuard tunnels, waits stopped, so its traffic
	// doesn't leave through this server's own connection unseen; no
	// network is made of the tunnel's name.
	if q := apps["qbittorrent"]; !q.Stopped || len(q.Ports) != 0 || q.Network.Mode != NetworkBridge {
		t.Errorf("qbittorrent %+v", q)
	}
	if s := apps["sabnzbd"]; !s.Stopped || len(s.Ports) != 0 || s.Network.Mode != NetworkBridge || s.Network.Network != "" {
		t.Errorf("sabnzbd %+v", s)
	}
	// A privileged app with the engine's socket keeps both, as the plan
	// said, and the risks are accepted for it.
	if tool := apps["tool"]; !tool.Privileged || !tool.DockerSocket || !slices.Contains(tool.AcceptRisks, RiskPrivileged) ||
		!slices.Contains(tool.AcceptRisks, RiskDockerSocket) || !slices.Equal(tool.Command, []string{"sleep", "infinity"}) || len(tool.Volumes) != 0 {
		t.Errorf("tool %+v", tool)
	}

	// With a LAN network here, Pi-hole joins it at its old address.
	lan := create(t, e, NetworkKind.Name(), store.ServerScope(), NetworkSpec{
		Name: "lan", Driver: "macvlan", Subnet: "192.168.1.0/24", Gateway: "192.168.1.1", IPRange: "192.168.1.192/27",
	}, nil)
	req.Items[1].App.Volumes = req.Items[1].App.Volumes[:1]
	plan, err = archive.Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	apps = importedApps(t, plan)
	if p := apps["pihole"]; p.Network.Mode != NetworkCustom || p.Network.Network != lan || p.Network.IPv4 != "192.168.1.53" || len(p.Ports) != 0 {
		t.Errorf("pi-hole with a LAN network: %+v, ports %+v", p.Network, p.Ports)
	}
	if _, ok := paths["/media"]; !ok || slices.ContainsFunc(apps["plex-media-server"].Volumes, func(v AppVolume) bool { return v.Path == "/media" }) {
		t.Errorf("plex mounts a share its item doesn't: %+v", apps["plex-media-server"].Volumes)
	}

	// The panel takes it all as the import planned it, once root on the
	// server allowed what the privileged tool could do with it.
	if _, err := e.Submit(t, changeset.Request{Changes: plan.Changes}); !has(err, agent.ErrTakesServer) {
		t.Errorf("the privileged tool without root's leave: %v", err)
	}
	allowPrivileged(t, e)
	cs := e.MustApply(t, changeset.Request{Changes: plan.Changes})
	if len(cs.Changes) != len(plan.Changes) {
		t.Fatalf("applied %d of %d changes", len(cs.Changes), len(plan.Changes))
	}
	for key, id := range plan.IDs {
		app, err := AppKind.Get(ctx, e.Store, id)
		if err != nil || app.Deleted() {
			t.Errorf("%s wasn't made: %v", key, err)
		}
	}
}

func TestAnAccountsImportJoinsNoNetworkOfItsOwn(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	archive := &appArchive{m: moduleOf(t, e)}
	req := capabilities.ArchiveImport{
		Scope: e.Account(t), Source: capabilities.ArchiveSource{Product: "unraid"},
		Items: []capabilities.ArchiveItem{
			templateItem("app:vaultwarden", "vaultwarden", "vaultwarden/server:1.32.0", vaultTemplate),
			templateItem("app:pihole", "pihole", "pihole/pihole:2024.07.0", piholeUnraidTemplate),
		},
	}
	plan, err := archive.Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	// Pi-hole's added capability is one an account's app may have, but no
	// network is made for it or for vaultwarden.
	for _, c := range plan.Changes {
		if c.Kind == NetworkKind.Name() {
			t.Errorf("an account's import makes the network %s", c.Spec)
		}
	}
	apps := importedApps(t, plan)
	if v, ok := apps["vaultwarden"]; !ok || v.Network.Mode != NetworkBridge {
		t.Errorf("vaultwarden %+v, skipped %+v", v, plan.Skipped)
	}
}

// dockerMan gives a container on the LAN every address its template's
// MyIP names, split at spaces and commas, one with a colon as its IPv6
// address: an app with both keeps both here, on the LAN network whose
// range has its IPv4 address.
func TestUnraidAddressesOfBothFamilies(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	archive := &appArchive{m: moduleOf(t, e)}
	create(t, e, NetworkKind.Name(), store.ServerScope(), NetworkSpec{
		Name: "iot", Driver: "macvlan", Subnet: "192.168.20.0/24", Gateway: "192.168.20.1",
	}, nil)
	lan := create(t, e, NetworkKind.Name(), store.ServerScope(), NetworkSpec{
		Name: "lan", Driver: "macvlan", Subnet: "192.168.1.0/24", Gateway: "192.168.1.1", IPRange: "192.168.1.192/27",
		IPv6: true, Subnet6: "fd00:1::/64",
	}, nil)
	for _, addrs := range []string{"192.168.1.53 fd00:1::53", "fd00:1::53,192.168.1.53", " 192.168.1.53 , fd00:1::53 "} {
		tmpl := `<Container version="2"><Name>adguard</Name><Repository>adguard/adguardhome:v0.107.55</Repository>` +
			`<Network>br0</Network><MyIP>` + addrs + `</MyIP></Container>`
		plan, err := archive.Import(ctx, e.Store, capabilities.ArchiveImport{
			Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: "unraid"},
			Items: []capabilities.ArchiveItem{templateItem("app:adguard", "adguard", "adguard/adguardhome:v0.107.55", tmpl)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if a := importedApps(t, plan)["adguard"]; a.Network.Network != lan || a.Network.IPv4 != "192.168.1.53" || a.Network.IPv6 != "fd00:1::53" {
			t.Errorf("%q: adguard joins %+v", addrs, a.Network)
		}
	}
}
