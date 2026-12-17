package home

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// headscaleRelease is the Headscale release Racksail installs: one file per
// architecture, checked against the SHA-256 its project published in the
// release's checksums.txt, pinned here so nothing fetched alongside it
// decides what is trusted.
var headscaleRelease = struct {
	Version string
	Files   map[string]headscaleFile
}{
	Version: "0.29.5",
	Files: map[string]headscaleFile{
		"amd64": {
			URL:    "https://github.com/juanfont/headscale/releases/download/v0.29.5/headscale_0.29.5_linux_amd64",
			SHA256: "e979d27fe17d924d33bb6ab7504f6338d0635989a0cfdcfbc0ceb637dbcbe980", Size: 52510882,
		},
		"arm64": {
			URL:    "https://github.com/juanfont/headscale/releases/download/v0.29.5/headscale_0.29.5_linux_arm64",
			SHA256: "3afddd207b89ac22cfad4235cc163c6e538cc59ada139e7c0bf47640c5d9e945", Size: 49348770,
		},
	},
}

// Downloads are Headscale's builds.
func Downloads() []modules.Download {
	var out []modules.Download
	for _, f := range headscaleRelease.Files {
		out = append(out, modules.Download{URL: f.URL, SHA256: f.SHA256, Size: f.Size})
	}
	return out
}

type headscaleFile struct {
	URL    string
	SHA256 string
	Size   int64
}

// Where Headscale lives on the server.
const (
	headscaleUpstream = "headscale"
	headscaleUser     = "racksail-headscale"
	headscaleUnit     = "racksail-headscale.service"
	headscaleConfDir  = "/etc/racksail/headscale"
	headscaleConfig   = headscaleConfDir + "/config.yaml"
	headscaleState    = "/var/lib/racksail-headscale"
	headscaleRunDir   = "racksail-headscale"
	headscaleSocket   = "/run/" + headscaleRunDir + "/headscale.sock"
	// Headscale answers on loopback alone; the edge serves it with HTTPS.
	headscaleListen  = "127.0.0.1:7360"
	headscaleMetrics = "127.0.0.1:7361"
	headscaleGRPC    = "127.0.0.1:7362"
	// stunPort is where an embedded relay answers STUN.
	stunPort = 3478
)

// headscaleBinary is the release's program.
func headscaleBinary() string {
	return modules.RuntimeDir(headscaleUpstream, headscaleRelease.Version) + "/headscale"
}

// HeadscaleConfig is what Racksail sets of Headscale's configuration; the
// rest is fixed.
type HeadscaleConfig struct {
	// Host is the name devices reach Headscale at, through the edge.
	Host        string   `json:"host" doc:"The host name devices reach Headscale at"`
	BaseDomain  string   `json:"baseDomain" doc:"The domain MagicDNS names devices under"`
	MagicDNS    bool     `json:"magicDns,omitempty" doc:"Whether devices find each other by name"`
	Nameservers []string `json:"nameservers,omitempty" doc:"The resolvers devices use"`
	Prefix4     string   `json:"prefix4" doc:"The IPv4 addresses devices get"`
	Prefix6     string   `json:"prefix6" doc:"The IPv6 addresses devices get"`
	// EmbeddedRelay runs a DERP relay inside Headscale instead of using
	// Tailscale's.
	EmbeddedRelay bool `json:"embeddedRelay,omitempty" doc:"Whether Headscale runs its own relay, answering STUN on UDP port 3478"`
	ExpiryDays    int  `json:"expiryDays,omitempty" doc:"How many days devices stay signed in; forever when 0"`
}

// Check validates the configuration before it is rendered.
func (c HeadscaleConfig) Check() error {
	var errs []error
	if !capabilities.ValidDNSName(c.Host) || strings.HasPrefix(c.Host, "*.") {
		errs = append(errs, fmt.Errorf("host %q isn't a host name", c.Host))
	}
	if !capabilities.ValidDNSName(c.BaseDomain) || strings.HasPrefix(c.BaseDomain, "*.") || c.BaseDomain == c.Host || strings.HasSuffix(c.Host, "."+c.BaseDomain) {
		errs = append(errs, fmt.Errorf("base domain %q can't name devices beside %s", c.BaseDomain, c.Host))
	}
	for _, n := range c.Nameservers {
		if a, err := netip.ParseAddr(n); err != nil || a.Zone() != "" {
			errs = append(errs, fmt.Errorf("nameserver %q isn't an address", n))
		}
	}
	if p, err := netip.ParsePrefix(c.Prefix4); err != nil || !headscaleV4.Contains(p.Addr()) {
		errs = append(errs, fmt.Errorf("prefix %q isn't inside %s", c.Prefix4, headscaleV4))
	}
	if p, err := netip.ParsePrefix(c.Prefix6); err != nil || !headscaleV6.Contains(p.Addr()) {
		errs = append(errs, fmt.Errorf("prefix %q isn't inside %s", c.Prefix6, headscaleV6))
	}
	if c.ExpiryDays < 0 || c.ExpiryDays > 3650 {
		errs = append(errs, fmt.Errorf("expiry of %d days is out of range", c.ExpiryDays))
	}
	return errors.Join(errs...)
}

// ServerURL is where devices reach Headscale, which their --login-server
// takes.
func (c HeadscaleConfig) ServerURL() string {
	return (&url.URL{Scheme: "https", Host: c.Host}).String()
}

// yamlString quotes a value for YAML. Values are checked before, so this
// only keeps YAML from reading them as anything but strings.
func yamlString(s string) string { return strconv.Quote(s) }

// Render writes Headscale's config.yaml, with the keys of the pinned
// release's config-example.yaml, which a new pin is checked against.
func (c HeadscaleConfig) Render() ([]byte, error) {
	if err := c.Check(); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	w("%s\n", system.GeneratedHeader)
	w("server_url: %s\n", yamlString(c.ServerURL()))
	w("listen_addr: %s\n", yamlString(headscaleListen))
	w("metrics_listen_addr: %s\n", yamlString(headscaleMetrics))
	w("grpc_listen_addr: %s\n", yamlString(headscaleGRPC))
	w("grpc_allow_insecure: false\n")
	// The edge proxies to Headscale from loopback and says who it serves.
	w("trusted_proxies:\n  - \"127.0.0.1/32\"\n  - \"::1/128\"\n")
	w("noise:\n  private_key_path: %s\n", yamlString(headscaleState+"/noise_private.key"))
	w("prefixes:\n  v4: %s\n  v6: %s\n  allocation: sequential\n", yamlString(c.Prefix4), yamlString(c.Prefix6))
	w("derp:\n  server:\n    enabled: %t\n", c.EmbeddedRelay)
	if c.EmbeddedRelay {
		w("    region_id: 999\n    region_code: \"racksail\"\n    region_name: \"Racksail\"\n    verify_clients: true\n")
		w("    stun_listen_addr: %s\n", yamlString(fmt.Sprintf("0.0.0.0:%d", stunPort)))
		w("    private_key_path: %s\n", yamlString(headscaleState+"/derp_server_private.key"))
		w("    automatically_add_embedded_derp_region: true\n")
		w("  urls: []\n")
	} else {
		w("  urls:\n    - \"https://controlplane.tailscale.com/derpmap/default\"\n")
	}
	w("  paths: []\n  auto_update_enabled: true\n  update_frequency: 3h\n")
	w("disable_check_updates: true\n")
	expiry := "0"
	if c.ExpiryDays > 0 {
		expiry = yamlString(strconv.Itoa(c.ExpiryDays*24) + "h")
	}
	w("node:\n  expiry: %s\n  ephemeral:\n    inactivity_timeout: 30m\n", expiry)
	w("database:\n  type: sqlite\n  sqlite:\n    path: %s\n    write_ahead_log: true\n", yamlString(headscaleState+"/db.sqlite"))
	w("log:\n  level: info\n  format: text\n")
	w("policy:\n  mode: file\n  path: \"\"\n")
	w("dns:\n  magic_dns: %t\n  base_domain: %s\n", c.MagicDNS, yamlString(c.BaseDomain))
	w("  override_local_dns: %t\n  nameservers:\n", len(c.Nameservers) > 0)
	if len(c.Nameservers) == 0 {
		w("    global: []\n")
	} else {
		w("    global:\n")
		for _, n := range c.Nameservers {
			w("      - %s\n", yamlString(n))
		}
	}
	w("    split: {}\n  search_domains: []\n  extra_records: []\n")
	w("unix_socket: %s\nunix_socket_permission: \"0770\"\n", yamlString(headscaleSocket))
	w("logtail:\n  enabled: false\n")
	w("taildrop:\n  enabled: true\n")
	return b.Bytes(), nil
}

// headscaleUnitFile is Headscale's service: its own user, sandboxed to its
// state, binding only its ports.
func headscaleUnitFile(c HeadscaleConfig) ([]byte, error) {
	binds := []string{"tcp:" + portOf(headscaleListen), "tcp:" + portOf(headscaleMetrics), "tcp:" + portOf(headscaleGRPC)}
	if c.EmbeddedRelay {
		binds = append(binds, "udp:"+strconv.Itoa(stunPort))
	}
	return system.ServiceSpec{
		Description:      "Headscale, the coordination server of Racksail's mesh network",
		After:            []string{"network-online.target"},
		Wants:            []string{"network-online.target"},
		Type:             "exec",
		ExecStart:        []string{headscaleBinary(), "serve", "--config", headscaleConfig},
		RuntimeDirectory: headscaleRunDir,
		Restart:          "on-failure",
		RestartDelay:     5 * time.Second,
		SyslogIdentifier: "headscale",
		Sandbox: &system.Sandbox{
			User: headscaleUser, Group: headscaleUser,
			BindPaths:       []string{headscaleState},
			SocketBindAllow: binds,
		},
		WantedBy: []string{"multi-user.target"},
	}.Render()
}

func portOf(hostport string) string {
	_, port, _ := strings.Cut(hostport, ":")
	return port
}
