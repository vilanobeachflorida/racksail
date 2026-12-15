package containers

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestComposeInterpolation(t *testing.T) {
	compose := `services:
  web:
    image: nginx:${TAG:-1.27}
    environment:
      A: ${SET}
      B: "${UNSET-fallback}"
      C: "${EMPTY:-empty fallback}"
      D: "${EMPTY-kept empty}"
      E: "$$HOME stays"
      F: "$SET and ${SET:+alternative}"
`
	p, err := ParseCompose([]byte(compose), map[string]string{"SET": "value", "EMPTY": ""})
	if err != nil {
		t.Fatal(err)
	}
	web, ok := p.Service("web")
	if !ok {
		t.Fatal("no web service")
	}
	want := map[string]string{
		"A": "value", "B": "fallback", "C": "empty fallback", "D": "", "E": "$HOME stays", "F": "value and alternative",
	}
	if web.Image != "nginx:1.27" {
		t.Errorf("image = %q", web.Image)
	}
	for k, v := range want {
		if web.Env[k] != v {
			t.Errorf("%s = %q, want %q", k, web.Env[k], v)
		}
	}
	_, err = ParseCompose([]byte("services:\n  web:\n    image: nginx\n    environment:\n      P: ${PASSWORD:?set a password}\n"), nil)
	if err == nil || !strings.Contains(err.Error(), "set a password") {
		t.Errorf("a required variable that isn't set: %v", err)
	}
}

func TestComposeNestedDefaults(t *testing.T) {
	in := &interpolator{vars: map[string]string{"SET": "value"}, p: &Project{}}
	for _, c := range []struct{ in, want string }{
		{"${A:-${B:-${SET}}}", "value"},
		{`${A:-{"a": ${B:-1}}}`, `{"a": 1}`},
		{"${SET:-${MISSING:?not needed}}", "value"},
		{"${SET:+${A:-on}}-${A:+off}", "on-"},
		{"${A:-$$}{}", "${}"},
		{"${A:-a}b}", "ab}"},
	} {
		got, err := in.expand(c.in, ".x")
		if err != nil || got != c.want {
			t.Errorf("%s = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, c := range []struct{ in, says string }{
		{"${A:x}", "isn't a substitution"},
		{"${A B}", "isn't a variable"},
		{"${A:-${B}", "without its }"},
		{"${A:?${B:-the key}}", "the key"},
	} {
		if _, err := in.expand(c.in, ".x"); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", c.in, err)
		}
	}
	deep := strings.Repeat("${A:-", maxNesting) + "x" + strings.Repeat("}", maxNesting)
	if got, err := in.expand(deep, ".x"); err != nil || got != "x" {
		t.Errorf("%d levels: %q, %v", maxNesting, got, err)
	}
	// Defaults nested past what any file needs are refused, rather than
	// read again at every level.
	deeper := strings.Repeat("${A:-", 30000) + "x" + strings.Repeat("}", 30000)
	if _, err := in.expand(deeper, ".x"); err == nil || !strings.Contains(err.Error(), "deep") {
		t.Errorf("30000 levels: %v", err)
	}
	// Variables that aren't set are warned of once each.
	in.p.Warnings = nil
	if _, err := in.expand(strings.Repeat("$UNSET ${UNSET} ", 1000), ".x"); err != nil {
		t.Fatal(err)
	}
	if len(in.p.Warnings) != 1 {
		t.Errorf("warnings %d", len(in.p.Warnings))
	}
}

func TestComposeSecretsAndConfigsWithTheirContents(t *testing.T) {
	compose := `services:
  web:
    image: nginx:1.27
    secrets: [db]
    configs:
      - source: site
        target: /etc/nginx/conf.d/site.conf
secrets:
  db: {environment: DB_PASSWORD}
configs:
  site:
    content: |
      server { listen ${PORT:-80}; }
`
	p, err := ParseCompose([]byte(compose), map[string]string{"DB_PASSWORD": "hunter2"})
	if err != nil {
		t.Fatal(err)
	}
	web, _ := p.Service("web")
	byTarget := map[string]ComposeMount{}
	for _, m := range web.Mounts {
		byTarget[m.Target] = m
	}
	db, site := byTarget["/run/secrets/db"], byTarget["/etc/nginx/conf.d/site.conf"]
	if db.Source != "./.compose/secrets/db" || db.Content == nil || *db.Content != "hunter2" || !db.File || !db.ReadOnly {
		t.Errorf("the secret is mounted as %+v", db)
	}
	if site.Source != "./.compose/configs/site" || site.Content == nil || *site.Content != "server { listen 80; }\n" {
		t.Errorf("the config is mounted as %+v", site)
	}
	// What is written is never part of what the file reads as.
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hunter2") {
		t.Errorf("the secret's value is in %s", raw)
	}
}

func TestComposeRefusesWhatStacksCantRun(t *testing.T) {
	for _, c := range []struct{ name, compose, says string }{
		{"empty", "", "empty"},
		{"not yaml", "services: [", "valid YAML"},
		{"no services", "volumes: {}\n", "no services"},
		{"external secret", "services:\n  a: {image: nginx}\nsecrets: {x: {external: true}}\n", "swarm"},
		{"secret from a variable that isn't set", "services:\n  a: {image: nginx}\nsecrets: {x: {environment: PASSWORD}}\n", "doesn't set"},
		{"secret from nowhere", "services:\n  a: {image: nginx}\nsecrets: {x: {content: hunter2}}\n", "from a file or a variable"},
		{"config named as a path", "services:\n  a: {image: nginx}\nconfigs: {'..': {content: x}}\n", "name a file"},
		{"undefined secret", "services:\n  a: {image: nginx, secrets: [y]}\nsecrets: {x: {file: ./x}}\n", "isn't defined"},
		{"secret outside the stack", "services:\n  a: {image: nginx}\nsecrets: {x: {file: ../x}}\n", "leaves"},
		{"absolute env file", "services:\n  a:\n    image: nginx\n    env_file: /etc/app.env\n", "relative"},
		{"env file outside the stack", "services:\n  a:\n    image: nginx\n    env_file: ../app.env\n", "leaves"},
		{"another file's service", "services:\n  a:\n    image: nginx\n    extends: {file: base.yml, service: web}\n", "base.yml"},
		{"extending a missing service", "services:\n  a:\n    image: nginx\n    extends: web\n", "doesn't have"},
		{"extending in a circle", "services:\n  a: {image: nginx, extends: b}\n  b: {image: nginx, extends: a}\n", "circle"},
		{"network of a missing service", "services:\n  a: {image: nginx, network_mode: 'service:vpn'}\n", "doesn't run"},
		{"ports on a shared network", "services:\n  vpn: {image: nginx}\n  a: {image: nginx, network_mode: 'service:vpn', ports: ['80:80']}\n", "move them to vpn"},
		{"build only", "services:\n  a:\n    build: .\n", "builds its image"},
		{"no image", "services:\n  a:\n    command: true\n", "no image"},
		{"bad image", "services:\n  a:\n    image: 'Not An Image'\n", "isn't an image reference"},
		{"unknown network", "services:\n  a:\n    image: nginx\n    networks: [nowhere]\n", "doesn't define"},
		{"cycle", "services:\n  a: {image: nginx, depends_on: [b]}\n  b: {image: nginx, depends_on: [a]}\n", "circle"},
		{"container network", "services:\n  a: {image: nginx, network_mode: 'container:b'}\n", "network_mode"},
		{"ipc host", "services:\n  a: {image: nginx, ipc: host}\n", "IPC"},
		{"external volume", "services:\n  a: {image: nginx}\nvolumes:\n  v: {external: true}\n", "external"},
		{"bad restart", "services:\n  a: {image: nginx, restart: sometimes}\n", "restarts"},
		{"two mounts at one place", "services:\n  a:\n    image: nginx\n    volumes: [./a:/data, ./b:/data]\n", "two things"},
		{"bad tmpfs size", "services:\n  a:\n    image: nginx\n    tmpfs: ['/tmp:size=lots']\n", "size"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseCompose([]byte(c.compose), nil)
			if err == nil {
				t.Fatal("the file was accepted")
			}
			if !strings.Contains(err.Error(), c.says) {
				t.Errorf("error %q doesn't say %q", err, c.says)
			}
		})
	}
}

func TestComposeSaysWhatItLeavesOut(t *testing.T) {
	p, err := ParseCompose([]byte(`services:
  web:
    image: nginx:1.27
    build: .
    expose: ["9000"]
    ports: ["9000"]
    deploy:
      replicas: 3
      resources:
        reservations:
          devices:
            - capabilities: [gpu]
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"compose.build", "compose.one_container", "compose.device_reservations", "compose.port_unpublished"} {
		if !slices.ContainsFunc(p.Warnings, func(w Warning) bool { return w.Code == code && w.Params["service"] != nil }) {
			t.Errorf("no %s warning in %+v", code, p.Warnings)
		}
	}
	if w := p.Warnings[slices.IndexFunc(p.Warnings, func(w Warning) bool { return w.Code == "compose.one_container" })]; w.Params["count"] != 3 || !strings.Contains(w.Message, "not 3") {
		t.Errorf("the replicas' warning: %+v", w)
	}
}

func TestComposePorts(t *testing.T) {
	p, err := ParseCompose([]byte(`services:
  web:
    image: nginx
    ports:
      - "127.0.0.1:8080:80"
      - "9000-9001:9000-9001/udp"
      - 53:53/udp
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	web, _ := p.Service("web")
	want := []ComposePort{
		{HostIP: "127.0.0.1", Host: 8080, Container: 80, Protocol: "tcp"},
		{Host: 9000, Container: 9000, Protocol: "udp"},
		{Host: 9001, Container: 9001, Protocol: "udp"},
		{Host: 53, Container: 53, Protocol: "udp"},
	}
	if len(web.Ports) != len(want) {
		t.Fatalf("ports = %+v", web.Ports)
	}
	for i := range want {
		if web.Ports[i] != want[i] {
			t.Errorf("port %d = %+v, want %+v", i, web.Ports[i], want[i])
		}
	}
}

func FuzzParseCompose(f *testing.F) {
	for _, seed := range []string{
		nextcloud,
		"services:\n  web:\n    image: nginx:1.27\n    ports: ['8080:80']\n",
		"services:\n  a:\n    image: x\n    environment: [A=${B:-c}]\n    volumes: [./d:/d:ro, v:/v]\nvolumes: {v: {}}\n",
		"services: {a: {image: x, depends_on: {b: {condition: service_healthy}}}, b: {image: y}}\n",
		"services:\n  a:\n    image: x\n    tmpfs: ['/run:size=1m,mode=1777']\n    healthcheck: {test: [CMD, true], interval: 5s}\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := ParseCompose(data, map[string]string{"B": "b"})
		if err != nil {
			return
		}
		if len(p.Services) == 0 || len(p.Services) > maxComposeServices {
			t.Fatalf("a file with %d services was accepted", len(p.Services))
		}
		for _, s := range p.Services {
			if s.Image == "" || !serviceNamePattern.MatchString(s.Name) {
				t.Fatalf("service %+v was accepted", s)
			}
		}
	})
}

const plexTemplate = `<?xml version="1.0"?>
<Container version="2">
  <Name>Plex-Media-Server</Name>
  <Repository>plexinc/pms-docker</Repository>
  <Network>bridge</Network>
  <Privileged>false</Privileged>
  <Overview>Plex organizes video, music and photos from personal media libraries.[br]Stream them anywhere.</Overview>
  <WebUI>http://[IP]:[PORT:32400]/web</WebUI>
  <ExtraParams>--device=/dev/dri --restart unless-stopped --memory=4g --cpus=2 --cap-add=NET_ADMIN</ExtraParams>
  <Config Name="Web" Target="32400" Default="32400" Mode="tcp" Type="Port">32400</Config>
  <Config Name="DLNA" Target="1900" Default="1900" Mode="udp" Type="Port">1900</Config>
  <Config Name="Config" Target="/config" Default="/mnt/user/appdata/plex" Mode="rw" Type="Path">/mnt/user/appdata/plex</Config>
  <Config Name="Media" Target="/data" Default="" Mode="ro" Type="Path">/mnt/user/media</Config>
  <Config Name="Transcode" Target="/transcode" Default="/tmp" Mode="rw" Type="Path">/tmp</Config>
  <Config Name="Time zone" Target="TZ" Default="UTC" Mode="" Type="Variable">Europe/Lisbon</Config>
  <Config Name="Claim token" Target="PLEX_CLAIM" Default="" Mode="" Type="Variable" Mask="true">claim-123</Config>
  <Config Name="Version" Target="VERSION" Default="docker" Mode="" Type="Variable">docker</Config>
  <Config Name="GPU" Target="/dev/dri" Default="" Mode="" Type="Device">/dev/dri</Config>
  <Config Name="Label" Target="com.example.app" Default="" Mode="" Type="Label">plex</Config>
</Container>
`

func TestUnraidTemplateGolden(t *testing.T) {
	app, err := ParseUnraidTemplate([]byte(plexTemplate))
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "unraid-plex.json", indented(t, app))
	if app.Spec.Name != "plex-media-server" || app.Secrets["PLEX_CLAIM"] != "claim-123" {
		t.Errorf("name %q, secrets %v", app.Spec.Name, app.Secrets)
	}
	if _, kept := app.Spec.Env["PLEX_CLAIM"]; kept {
		t.Error("the masked variable is kept in plain sight")
	}
}

func TestUnraidTemplateWarnings(t *testing.T) {
	app, err := ParseUnraidTemplate([]byte(`<Container version="2">
  <Name>Tool</Name>
  <Repository>ghcr.io/example/tool:1</Repository>
  <Network>host</Network>
  <Privileged>true</Privileged>
  <ExtraParams>--runtime=nvidia --gpus all --init</ExtraParams>
</Container>`))
	if err != nil {
		t.Fatal(err)
	}
	if !app.Spec.Privileged || app.Spec.Network.Mode != NetworkHost {
		t.Errorf("privileged %v, network %q", app.Spec.Privileged, app.Spec.Network.Mode)
	}
	for _, code := range []string{"unraid.privileged", "unraid.host_network", "unraid.nvidia", "unraid.flag_left_out"} {
		if !slices.ContainsFunc(app.Warnings, func(w Warning) bool { return w.Code == code && w.Message != "" }) {
			t.Errorf("no %s warning in %+v", code, app.Warnings)
		}
	}
	for _, bad := range []string{"", "<Container></Container>", "<Container><Repository>Not An Image</Repository></Container>", "not xml"} {
		if _, err := ParseUnraidTemplate([]byte(bad)); !ErrTemplateInvalid.Is(err) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := ParseUnraidTemplate([]byte(strings.Repeat(" ", maxTemplate+1))); !ErrTemplateInvalid.Is(err) {
		t.Errorf("a template too large: %v", err)
	}
}

// An app whose traffic went through one of Unraid's WireGuard tunnels
// gets the bridge, and says so, since the tunnel doesn't come along.
func TestUnraidTemplateOnATunnel(t *testing.T) {
	app, err := ParseUnraidTemplate([]byte(`<Container version="2"><Name>sabnzbd</Name><Repository>lscr.io/linuxserver/sabnzbd</Repository><Network>wg2</Network></Container>`))
	if err != nil {
		t.Fatal(err)
	}
	if app.Spec.Network.Mode != NetworkBridge || !slices.ContainsFunc(app.Warnings, func(w Warning) bool {
		return w.Code == "unraid.vpn_network" && w.Params["network"] == "wg2" && strings.Contains(w.Message, "wg2")
	}) {
		t.Errorf("network %+v, warnings %+v", app.Spec.Network, app.Warnings)
	}
}

// Unraid joins an app to a tailnet with a hook of its own, and to the
// networks its template's ExtraNetworks names besides its own, split at
// commas and spaces; an app here has neither, and the import says so.
func TestUnraidTemplateOnATailnetOrFurtherNetworks(t *testing.T) {
	for _, c := range []struct {
		fields string
		// tailnet and networks are what the warnings say, or empty for
		// none.
		tailnet, networks string
	}{
		{`<Network>bridge</Network><TailscaleEnabled>true</TailscaleEnabled><TailscaleHostname>plex-at-home</TailscaleHostname><ExtraNetworks>proxynet, Bridge,db proxynet</ExtraNetworks>`,
			"The template joins the app to your tailnet as plex-at-home through Unraid's Tailscale integration, which doesn't come here, so the app is reached like this server's other apps. To keep it on your tailnet, run it in a stack beside a Tailscale container.",
			"The template also joins the app to the networks proxynet, db on Unraid. An app here joins one network, so check that the apps it shared them with still reach it."},
		{`<Network>br0</Network><TailscaleEnabled> True </TailscaleEnabled><TailscaleHostname> </TailscaleHostname><ExtraNetworks>proxynet</ExtraNetworks>`,
			"The template joins the app to your tailnet through Unraid's Tailscale integration, which doesn't come here, so the app is reached like this server's other apps. To keep it on your tailnet, run it in a stack beside a Tailscale container.",
			"The template also joins the app to the network proxynet on Unraid. An app here joins one network, so check that the apps it shared it with still reach it."},
		{`<Network>proxynet</Network><TailscaleEnabled>false</TailscaleEnabled><TailscaleHostname>plex</TailscaleHostname><ExtraNetworks>ProxyNet</ExtraNetworks>`, "", ""},
		{`<Network>bridge</Network>`, "", ""},
	} {
		app, err := ParseUnraidTemplate([]byte(`<Container version="2"><Name>Plex</Name><Repository>plexinc/pms-docker</Repository>` + c.fields + `</Container>`))
		if err != nil {
			t.Fatal(err)
		}
		said := map[string]string{}
		for _, w := range app.Warnings {
			if w.Code == "unraid.tailscale" || w.Code == "unraid.extra_networks" {
				said[w.Code] = w.Message
			}
		}
		if said["unraid.tailscale"] != c.tailnet || said["unraid.extra_networks"] != c.networks {
			t.Errorf("%s: the import says %q", c.fields, said)
		}
	}
}

// Version 1 templates keep their ports, paths and variables in Networking,
// Data and Environment, and some keep them in Config elements as well:
// each comes over once.
// A template's WebUI may name the port its address is reached at as a
// number, or no port for the scheme's own: on the bridge that is the
// server's port, mapped to one of the app's; on the server's network or
// an address of the app's own on the LAN, the app's.
func TestUnraidTemplateWebPortsGivenAsNumbers(t *testing.T) {
	for _, c := range []struct {
		template string
		want     *AppWeb
	}{
		{`<Network>bridge</Network><WebUI>http://[IP]:8081/</WebUI><Config Name="Web" Target="80" Mode="tcp" Type="Port">8081</Config>`, &AppWeb{Port: 80, Scheme: "http"}},
		{`<Network>bridge</Network><WebUI>http://[IP]:8082/</WebUI><Config Name="Web" Target="80" Mode="tcp" Type="Port">8081</Config>`, nil},
		{`<Network>br0</Network><WebUI>http://[IP]/admin</WebUI>`, &AppWeb{Port: 80, Scheme: "http", Path: "/admin"}},
		{`<Network>host</Network><WebUI>https://[IP]:8443/</WebUI>`, &AppWeb{Port: 8443, Scheme: "https"}},
		{`<Network>bridge</Network><WebUI>https://github.com/pi-hole/docker-pi-hole</WebUI>`, nil},
	} {
		app, err := ParseUnraidTemplate([]byte(`<Container version="2"><Name>web</Name><Repository>nginx</Repository>` + c.template + `</Container>`))
		if err != nil {
			t.Fatal(err)
		}
		if got := app.Spec.Web; (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: the interface is %+v, want %+v", c.template, got, c.want)
		}
	}
}

func TestUnraidTemplateOfVersionOne(t *testing.T) {
	app, err := ParseUnraidTemplate([]byte(`<Container>
  <Name>couchpotato</Name>
  <Repository>linuxserver/couchpotato</Repository>
  <Networking><Mode>bridge</Mode><Publish>
    <Port><HostPort>5050</HostPort><ContainerPort>5050</ContainerPort><Protocol>tcp</Protocol></Port>
    <Port><HostPort>5151</HostPort><ContainerPort>5151</ContainerPort><Protocol>udp</Protocol></Port>
  </Publish></Networking>
  <Data>
    <Volume><HostDir>/mnt/user/appdata/couchpotato</HostDir><ContainerDir>/config</ContainerDir><Mode>rw</Mode></Volume>
    <Volume><HostDir>/mnt/user/downloads</HostDir><ContainerDir>/downloads/</ContainerDir><Mode>rw</Mode></Volume>
  </Data>
  <Environment>
    <Variable><Name>PUID</Name><Value>99</Value></Variable>
    <Variable><Name>TZ</Name><Value>UTC</Value></Variable>
  </Environment>
  <Config Name="Web" Target="5050" Default="5050" Mode="tcp" Type="Port">5050</Config>
  <Config Name="Downloads" Target="/downloads" Default="" Mode="rw" Type="Path">/mnt/user/downloads</Config>
  <Config Name="PUID" Target="PUID" Default="99" Mode="" Type="Variable">99</Config>
</Container>`))
	if err != nil {
		t.Fatal(err)
	}
	var ports []string
	for _, p := range app.Spec.Ports {
		ports = append(ports, fmt.Sprintf("%d:%d/%s", p.Host, p.Container, p.Protocol))
	}
	if !slices.Equal(ports, []string{"5050:5050/tcp", "5151:5151/udp"}) {
		t.Errorf("ports %q", ports)
	}
	var mounts []string
	for _, v := range app.Spec.Volumes {
		mounts = append(mounts, v.Path)
	}
	slices.Sort(mounts)
	if !slices.Equal(mounts, []string{"/config", "/downloads"}) {
		t.Errorf("volumes %+v", app.Spec.Volumes)
	}
	if app.Spec.Env["PUID"] != "99" || app.Spec.Env["TZ"] != "UTC" || len(app.Spec.Env) != 2 {
		t.Errorf("variables %v", app.Spec.Env)
	}
}

// capabilities.DockerRunFlags, which a migration's plan reads to say what
// an import keeps of a template's extra parameters, is what this reader
// keeps: a flag it keeps brings no warning, the others one each, and a
// flag that takes a value takes the word after it.
func TestDockerRunFlagsAreWhatTemplatesKeep(t *testing.T) {
	for flag, f := range capabilities.DockerRunFlags {
		params := flag
		if f.Value {
			params += " 1"
		}
		app, err := ParseUnraidTemplate([]byte(`<Container><Repository>nginx</Repository><ExtraParams>` + params + `</ExtraParams></Container>`))
		if err != nil {
			t.Fatal(err)
		}
		var said []string
		for _, w := range app.Warnings {
			switch w.Code {
			case "unraid.flag_left_out", "unraid.flag_value_left_out", "unraid.nvidia", "unraid.word_left_out":
				said = append(said, w.Code)
			}
		}
		want := 1
		if f.Kept {
			want = 0
		}
		if len(said) != want || slices.Contains(said, "unraid.word_left_out") {
			t.Errorf("%s: %v", params, said)
		}
	}
	app, err := ParseUnraidTemplate([]byte(`<Container><Repository>nginx</Repository><ExtraParams>--some-new-flag 1</ExtraParams></Container>`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(app.Warnings, func(w Warning) bool { return w.Code == "unraid.flag_left_out" }) ||
		!slices.ContainsFunc(app.Warnings, func(w Warning) bool { return w.Code == "unraid.word_left_out" }) {
		t.Errorf("a flag nothing knows: %+v", app.Warnings)
	}
}

func FuzzParseUnraidTemplate(f *testing.F) {
	f.Add([]byte(plexTemplate))
	f.Add([]byte(`<Container><Repository>nginx</Repository><Networking><Mode>bridge</Mode><Publish><Port><HostPort>8080</HostPort><ContainerPort>80</ContainerPort><Protocol>tcp</Protocol></Port></Publish></Networking></Container>`))
	f.Add([]byte(`<Container><Repository>x</Repository><ExtraParams>--env A=b -p 1:2 -v /a:/b</ExtraParams></Container>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		app, err := ParseUnraidTemplate(data)
		if err != nil {
			return
		}
		if !validAppName(app.Spec.Name) || app.Spec.Image == "" {
			t.Fatalf("settings %+v were made", app.Spec)
		}
	})
}

// validAppName is the pattern app names have.
func validAppName(name string) bool {
	if name == "" || len(name) > 40 {
		return false
	}
	for i, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' && i > 0) {
			return false
		}
	}
	return true
}

// What services share with each other and with files next to the compose
// file: a service extending another, env files, secrets and configs kept
// as files, and a service on another's network.
func TestComposeSharesBetweenServices(t *testing.T) {
	p, err := ParseCompose([]byte(`services:
  base:
    image: ghcr.io/example/app:2
    environment: {TZ: UTC, MODE: base}
    ports: ["8080:80"]
    volumes: ["./config:/config", "./data:/data"]
    depends_on: [db]
  app:
    extends: base
    environment: [MODE=app]
    ports: ["8443:443"]
    volumes: ["./app-data:/data:ro"]
    env_file:
      - .env
      - path: ./app.env
        required: false
    secrets: [db_password, {source: api_key, target: key}]
    configs: [{source: proxy, target: /etc/proxy.conf}]
  db:
    image: postgres:17
    secrets: [db_password]
  vpn:
    image: qmcgaw/gluetun
    ports: ["8888:8888"]
  torrent:
    image: linuxserver/qbittorrent
    network_mode: service:vpn
secrets:
  db_password: {file: ./secrets/db.txt}
  api_key: {file: secrets/api.txt}
configs:
  proxy: {file: ./proxy.conf}
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]ComposeService{}
	for _, s := range p.Services {
		byName[s.Name] = s
	}
	app := byName["app"]
	if app.Image != "ghcr.io/example/app:2" || app.Env["TZ"] != "UTC" || app.Env["MODE"] != "app" {
		t.Errorf("app didn't take base's image and environment: %+v", app)
	}
	if len(app.Ports) != 2 {
		t.Errorf("app publishes %+v, base's ports and its own", app.Ports)
	}
	if len(app.DependsOn) != 0 {
		t.Errorf("app took base's dependencies: %v", app.DependsOn)
	}
	mounts := map[string]ComposeMount{}
	for _, m := range app.Mounts {
		mounts[m.Target] = m
	}
	if m := mounts["/data"]; m.Source != "./app-data" || !m.ReadOnly {
		t.Errorf("app's /data is %+v, its own volume in place of base's", m)
	}
	if m := mounts["/config"]; m.Source != "./config" {
		t.Errorf("app's /config is %+v, base's", m)
	}
	for target, source := range map[string]string{"/run/secrets/db_password": "./secrets/db.txt", "/run/secrets/key": "./secrets/api.txt", "/etc/proxy.conf": "./proxy.conf"} {
		if m := mounts[target]; m.Source != source || !m.File || !m.ReadOnly {
			t.Errorf("app's %s is %+v, the file %s read-only", target, m, source)
		}
	}
	if want := []ComposeEnvFile{{Path: ".env", Required: true}, {Path: "app.env"}}; !slices.Equal(app.EnvFiles, want) {
		t.Errorf("app's env files are %+v, want %+v", app.EnvFiles, want)
	}
	if !app.EnvFiles[0].IsStackVariables() {
		t.Error(".env isn't the stack's variables")
	}
	torrent := byName["torrent"]
	if other, ok := torrent.sharedNetwork(); !ok || other != "vpn" || !slices.Contains(torrent.DependsOn, "vpn") || len(torrent.Networks) != 0 {
		t.Errorf("torrent isn't on vpn's network after it: %+v", torrent)
	}
	order := make([]string, 0, len(p.Services))
	for _, s := range p.Services {
		order = append(order, s.Name)
	}
	if slices.Index(order, "vpn") > slices.Index(order, "torrent") {
		t.Errorf("torrent starts before vpn: %v", order)
	}
}

// Env files read as compose reads them: comments and blank lines left
// out, export allowed, quotes taken off, and a name alone sets nothing.
func TestEnvFiles(t *testing.T) {
	got, err := parseEnvFile([]byte("# settings\n\nexport TZ=Europe/Lisbon\nNAME=\"two words\\n\"\nQUOTED='as $it is'\nTRAILING=value # a comment\nEMPTY=\nALONE\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"TZ": "Europe/Lisbon", "NAME": "two words\n", "QUOTED": "as $it is", "TRAILING": "value", "EMPTY": ""}
	if len(got) != len(want) {
		t.Errorf("read %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for _, bad := range []string{"1ABC=x\n", "=x\n", "A B=x\n", "Q=\"open\n"} {
		if _, err := parseEnvFile([]byte(bad)); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}

// Env files are read from accounts' directories as root, so whatever they
// hold is read into variables a container can take, or refused.
func FuzzParseEnvFile(f *testing.F) {
	f.Add([]byte("# settings\n\nexport TZ=Europe/Lisbon\nNAME=\"two words\\n\"\nQUOTED='as $it is'\nTRAILING=value # a comment\n"))
	f.Add([]byte("A=\"\\x00\"\r\nB='\nC=\"open\n"))
	f.Add([]byte("export\nexport A\n=\n\x00=1\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		vars, err := parseEnvFile(data)
		if err != nil {
			return
		}
		for k := range vars {
			if !envNamePattern.MatchString(k) {
				t.Fatalf("%q was read as a variable's name", k)
			}
		}
		if len(vars) > strings.Count(string(data), "\n")+1 {
			t.Fatalf("%d variables from %d lines", len(vars), strings.Count(string(data), "\n")+1)
		}
	})
}

// What a container reads from env files must lie in the directory it is
// given, which must be one apps may use.
func TestEnvFilesStayInTheirDirectory(t *testing.T) {
	spec := system.ContainerSpec{Name: "s-app", Image: "docker.io/library/nginx:1.27", Network: "bridge"}
	ok := EnsureContainerInput{Engine: docker, Name: "s-app", Spec: spec, EnvRoot: "/srv/racksail/apps/s", EnvFiles: []EnvFile{{Path: "/srv/racksail/apps/s/app.env"}, {Vars: map[string]string{"A": "b"}}}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("a stack's env file was refused: %v", err)
	}
	for name, in := range map[string]EnsureContainerInput{
		"outside":  {Engine: docker, Name: "s-app", Spec: spec, EnvRoot: "/srv/racksail/apps/s", EnvFiles: []EnvFile{{Path: "/etc/shadow"}}},
		"climbing": {Engine: docker, Name: "s-app", Spec: spec, EnvRoot: "/srv/racksail/apps/s", EnvFiles: []EnvFile{{Path: "/srv/racksail/apps/s/../t/app.env"}}},
		"no root":  {Engine: docker, Name: "s-app", Spec: spec, EnvFiles: []EnvFile{{Path: "/srv/racksail/apps/s/app.env"}}},
		"bad root": {Engine: docker, Name: "s-app", Spec: spec, EnvRoot: "/etc", EnvFiles: []EnvFile{{Path: "/etc/app.env"}}},
		"bad name": {Engine: docker, Name: "s-app", Spec: spec, EnvFiles: []EnvFile{{Vars: map[string]string{"A B": "c"}}}},
		"relative": {Engine: docker, Name: "s-app", Spec: spec, EnvRoot: "/srv/racksail/apps/s", EnvFiles: []EnvFile{{Path: "app.env"}}},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("%s: the env file was accepted", name)
		}
	}
}

// A web interface of a service on the server's network, its own or that
// of the service it shares one with, is reached at its own port; the
// others at the loopback port they are published on.
func TestStackWebInterfacesOnTheServersNetwork(t *testing.T) {
	spec := StackSpec{Name: "media", Compose: `services:
  hass:
    image: ghcr.io/home-assistant/home-assistant:stable
    network_mode: host
  addon:
    image: nginx:1.27
    network_mode: service:hass
  web:
    image: nginx:1.27
`, Web: []StackWeb{
		{Service: "hass", Port: 8123, LocalPort: 56001, Publish: true, Access: AccessPanel},
		{Service: "addon", Port: 8080, LocalPort: 56002, Publish: true, Access: AccessPanel},
		{Service: "web", Port: 80, LocalPort: 56003, Publish: true, Access: AccessPublic},
	}}
	got := map[string]string{}
	for _, pub := range stackPublications(spec) {
		got[pub.Name] = pub.Upstream.Address
	}
	want := map[string]string{
		publicationName("hass"): "127.0.0.1:8123", publicationName("addon"): "127.0.0.1:8080", publicationName("web"): "127.0.0.1:56003",
	}
	for name, address := range want {
		if got[name] != address {
			t.Errorf("%s is reached at %q, want %q", name, got[name], address)
		}
	}
}
