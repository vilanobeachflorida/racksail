package containers

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var update = flag.Bool("update", false, "rewrite golden files")

// golden compares what a test made with the file in testdata, which -update
// writes instead.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func indented(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(raw, '\n')
}

func TestEngineConfigGolden(t *testing.T) {
	s := EngineSpec{
		LogMaxSizeMB: 20, LogMaxFiles: 5, IPv6: true, IPv6Subnet: "fd00:dead:beef::/64",
		DefaultSubnet: "172.30.0.0/16", RegistryMirrors: []string{"https://mirror.gcr.io"},
	}
	applyEngineDefaults(&s)
	// With IPv6, on the Docker Engine Debian 13 ships, which has ip6tables
	// among its experimental features.
	golden(t, "daemon.json", DaemonConfig(s, DaemonNeeds{IPv6: true, Version: "26.1.5"}))
	golden(t, "podman-containers.conf", PodmanConfig(s))
	golden(t, "podman-registries.conf", PodmanRegistries(s))
	// The defaults alone, as a server that never changed them has them.
	var plain EngineSpec
	applyEngineDefaults(&plain)
	golden(t, "daemon-defaults.json", DaemonConfig(plain, DaemonNeeds{}))
	// From 27 on, ip6tables is a feature like any other.
	var doc map[string]any
	if err := json.Unmarshal(DaemonConfig(s, DaemonNeeds{IPv6: true, Version: "27.3.1"}), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["ip6tables"] != true || doc["experimental"] != nil {
		t.Errorf("daemon.json for Docker Engine 27 = %v", doc)
	}
	// The drop-in the golden file holds is the one written, through the
	// hooks of system.podman.containers.
	written, err := renderPodmanConfig(podmanConfigDoc(s))
	if err != nil || !bytes.Equal(written, PodmanConfig(s)) {
		t.Errorf("the drop-in written differs from the golden one: %s (%v)", written, err)
	}
}

// jellyfin is an app with a little of everything an app can have.
func jellyfin() AppSpec {
	return AppSpec{
		Name: "jellyfin", Image: "jellyfin/jellyfin:10.10", Description: "Films",
		Command: []string{"--ffmpeg", "/usr/lib/jellyfin-ffmpeg/ffmpeg"},
		Env:     map[string]string{"TZ": "Europe/Lisbon", "JELLYFIN_PublishedServerUrl": "https://media.example.com"},
		Ports: []AppPort{
			{Name: "dlna", Container: 1900, Host: 1900, Protocol: "udp", Open: true, From: []string{"192.168.1.0/24"}},
			{Container: 8920, Host: 8920, Address: "127.0.0.1"},
		},
		Volumes: []AppVolume{
			{Type: VolumeData, Name: "config", Path: "/config"},
			{Type: VolumeData, Name: "cache", Path: "/cache", Exclude: true},
			{Type: VolumeHost, Source: "/mnt/racksail/tank/media", Path: "/media", ReadOnly: true},
			{Type: VolumeTmpfs, Path: "/transcode", SizeMB: 2048},
		},
		DataDir:   "/srv/racksail/apps/jellyfin",
		Resources: AppResources{CPUs: 2.5, MemoryMB: 4096, MemoryReservationMB: 1024, Pids: 512, ShmSizeMB: 256},
		Restart:   "unless-stopped",
		HealthCheck: &AppHealthCheck{
			Shell: "curl -f http://localhost:8096/health", IntervalSeconds: 60, TimeoutSeconds: 5, Retries: 2, StartPeriodSeconds: 30,
		},
		Web:             &AppWeb{Port: 8096, Publish: true, Host: "media.example.com", Access: AccessPanel, LocalPort: 56001},
		GPU:             true,
		Devices:         []string{"/dev/ttyUSB0"},
		CapAdd:          []string{"NET_ADMIN"},
		User:            "1000:1000",
		Hostname:        "media",
		ContainerLabels: map[string]string{"com.example.backup": "skip"},
		Network:         AppNetwork{Mode: NetworkBridge, Aliases: []string{"films"}, DNS: []string{"192.168.1.1"}, ExtraHosts: []string{"nas:192.168.1.5"}},
	}
}

func TestAppContainerGolden(t *testing.T) {
	c, err := appContainer("app_01jq0000000000000000000001", jellyfin(), docker, defaultNetworkName, map[string]string{"API_KEY": "s3cret"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("the container isn't one the engines take: %v", err)
	}
	golden(t, "app-jellyfin.json", indented(t, c))
	body, err := c.CreateBody("sha256:" + strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	golden(t, "app-jellyfin-create.json", indented(t, doc))
	// An account's app runs in its rootless Podman, under its own name.
	rootless := system.EngineRef{Runtime: system.RuntimePodman, User: "acme", UID: 20001}
	spec := jellyfin()
	spec.GPU, spec.Devices, spec.CapAdd, spec.DataDir = false, nil, nil, "/srv/racksail/accounts/acme/apps/jellyfin"
	spec.Volumes = spec.Volumes[:2]
	c, err = appContainer("app_01jq0000000000000000000002", spec, rootless, defaultNetworkName, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "app-rootless.json", indented(t, c))
}

const nextcloud = `
name: cloud
x-common: &common
  restart: unless-stopped
services:
  app:
    <<: *common
    image: nextcloud:${NEXTCLOUD_VERSION:-30}-apache
    depends_on:
      db:
        condition: service_healthy
      redis:
        condition: service_started
    ports:
      - "8080:80"
      - target: 3478
        published: "3478"
        protocol: udp
    environment:
      - POSTGRES_HOST=db
      - POSTGRES_PASSWORD=${DB_PASSWORD:?the database needs a password}
      - REDIS_HOST=redis
      - NEXTCLOUD_TRUSTED_DOMAINS=cloud.example.com
    volumes:
      - html:/var/www/html
      - ./config:/var/www/html/config
      - /mnt/racksail/tank/files:/data:ro
    healthcheck:
      test: ["CMD", "curl", "-f", "http://localhost/status.php"]
      interval: 1m
      timeout: 10s
      retries: 3
      start_period: 2m
    deploy:
      resources:
        limits:
          cpus: "2"
          memory: 2g
        reservations:
          memory: 512M
    labels:
      - com.example.role=frontend
    networks:
      - front
      - back
  db:
    <<: *common
    image: postgres:17-alpine
    environment:
      POSTGRES_PASSWORD: ${DB_PASSWORD}
      POSTGRES_DB: nextcloud
    volumes:
      - type: volume
        source: db
        target: /var/lib/postgresql/data
    healthcheck:
      test: pg_isready -U postgres
      interval: 10s
    shm_size: 256m
    networks:
      back:
        aliases: [postgres]
  redis:
    image: redis:7
    command: redis-server --save "" --appendonly no
    tmpfs:
      - /tmp:size=64m
    networks: [back]
  cron:
    image: nextcloud:30-apache
    profiles: [maintenance]
volumes:
  html: {}
  db:
networks:
  front: {}
  back:
    internal: true
    ipam:
      config:
        - subnet: 10.89.10.0/24
`

func TestStackContainersGolden(t *testing.T) {
	vars := map[string]string{"DB_PASSWORD": "hunter2"}
	p, err := ParseCompose([]byte(nextcloud), vars)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "compose-nextcloud.json", indented(t, p))
	// The firewall lets others reach 3478/udp; 8080 is for the server alone.
	spec := StackSpec{Name: "cloud", Compose: nextcloud, DataDir: "/srv/racksail/apps/cloud", Openings: []StackOpening{{Port: 3478, Protocol: "udp"}}}
	containers, networks, volumes, err := stackContainers(store.ID("stack_01jq0000000000000000000001"), spec, p, docker, vars, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range containers {
		if err := c.Validate(); err != nil {
			t.Fatalf("%s isn't a container the engines take: %v", c.Name, err)
		}
	}
	golden(t, "stack-cloud.json", indented(t, map[string]any{"containers": containers, "networks": networks, "volumes": volumes}))
}

func TestClosedPortsArePublishedOnLoopback(t *testing.T) {
	s := AppSpec{Name: "tool", Image: "nginx:1.27", DataDir: "/srv/racksail/apps/tool", Network: AppNetwork{Mode: NetworkBridge}, Ports: []AppPort{
		{Container: 80, Host: 8080, Protocol: "tcp", Open: true},
		{Container: 443, Host: 8443, Protocol: "tcp", Open: true, Address: "192.168.1.10"},
		{Container: 9000, Host: 9000, Protocol: "tcp"},
		{Container: 9001, Host: 9001, Protocol: "tcp", Address: "192.168.1.10"},
		{Container: 9002, Host: 9002, Protocol: "udp", Address: "::1"},
	}}
	c, err := appContainer(store.ID("app_01jq0000000000000000000001"), s, docker, "racksail", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uint16]string{8080: "", 8443: "192.168.1.10", 9000: "127.0.0.1", 9001: "127.0.0.1", 9002: "::1"}
	for _, p := range c.Ports {
		if got := p.HostIP; got != want[p.HostPort] {
			t.Errorf("port %d is published on %q, want %q", p.HostPort, got, want[p.HostPort])
		}
	}
}
