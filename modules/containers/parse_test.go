package containers

import (
	"strings"
	"testing"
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

func TestComposeRefusesWhatStacksCantRun(t *testing.T) {
	for _, c := range []struct{ name, compose, says string }{
		{"empty", "", "empty"},
		{"not yaml", "services: [", "valid YAML"},
		{"no services", "volumes: {}\n", "no services"},
		{"secrets", "services:\n  a: {image: nginx}\nsecrets: {x: {file: ./x}}\n", "secrets"},
		{"build only", "services:\n  a:\n    build: .\n", "builds its image"},
		{"no image", "services:\n  a:\n    command: true\n", "no image"},
		{"bad image", "services:\n  a:\n    image: 'Not An Image'\n", "isn't an image reference"},
		{"env file", "services:\n  a:\n    image: nginx\n    env_file: .env\n", "env_file"},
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
	joined := strings.Join(p.Warnings, "\n")
	for _, says := range []string{"build is left out", "3 replicas", "device reservations", "only reachable from other containers"} {
		if !strings.Contains(joined, says) {
			t.Errorf("the warnings don't say %q:\n%s", says, joined)
		}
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
	joined := strings.Join(app.Warnings, "\n")
	for _, says := range []string{"privileged", "server's own network", "NVIDIA", "--init"} {
		if !strings.Contains(joined, says) {
			t.Errorf("the warnings don't say %q:\n%s", says, joined)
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
