package containers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server's Podman ships the socket and the service that
// start it, and the service that starts containers at boot, as Debian's
// package does. dockerd and podman read settings as the real ones do, for
// the checks settings go through before they're written.
func init() {
	sim.RegisterPackage("podman", sim.PackageInfo{
		Version: "5.4.2+ds1-2", DownloadBytes: 14 << 20, InstalledBytes: 50 << 20,
		Units: []string{"podman.socket", "podman.service", podmanRestart},
	})
	sim.RegisterPackage("uidmap", sim.PackageInfo{Version: "1:4.17.4-2", DownloadBytes: 30 << 10, InstalledBytes: 120 << 10})
	sim.RegisterPackage("passt", sim.PackageInfo{Version: "0.0~git20250503.587980c-2", DownloadBytes: 200 << 10, InstalledBytes: 700 << 10})
	sim.RegisterPackage("dbus-user-session", sim.PackageInfo{Version: "1.16.2-2", DownloadBytes: 100 << 10, InstalledBytes: 300 << 10})
	sim.RegisterPackage("systemd-container", sim.PackageInfo{Version: "257.8-1", DownloadBytes: 500 << 10, InstalledBytes: 2 << 20, Units: []string{"systemd-machined.service"}})
	sim.RegisterProgram(progDockerd, simDockerd)
	sim.RegisterProgram(progPodman, simPodman)
}

// failed is a program that exited as the real one does when it refuses.
func failed(code int, format string, args ...any) (system.Output, error) {
	return system.Output{ExitCode: code, Stderr: []byte(fmt.Sprintf(format, args...) + "\n")}, nil
}

// optionValue returns the value of an option given as --name value or
// --name=value.
func optionValue(args []string, name string) (string, bool) {
	for i, a := range args {
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v, true
		}
		if a == name && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// simDockerd is dockerd as far as checking its settings goes: --validate
// reads daemon.json as Docker Engine 26 does, which is what Debian 13
// ships.
func simDockerd(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if !slices.Contains(cmd.Args, "--validate") {
		return failed(1, "dockerd runs as docker.service on the simulated server")
	}
	file, ok := optionValue(cmd.Args, "--config-file")
	if !ok {
		file = dockerConfigFile
	}
	raw := cmd.Stdin
	if file != "/dev/stdin" {
		data, err := m.Backend().Files.ReadFile(ctx, file, maxEngineConfig)
		if err != nil {
			return failed(1, "unable to configure the Docker daemon with file %s: %v", file, err)
		}
		raw = data
	}
	if err := dockerdReads(raw); err != nil {
		return failed(1, "unable to configure the Docker daemon with file %s: %v", file, err)
	}
	return system.Output{Stdout: []byte("configuration OK\n")}, nil
}

// The settings of daemon.json Racksail and the hooks that patch it may
// write, by the kind of value Docker Engine reads into them.
var (
	dockerStrings = []string{"log-driver", "data-root", "storage-driver", "default-runtime", "fixed-cidr", "fixed-cidr-v6", "bip", "cgroup-parent",
		"exec-root", "group", "log-level", "default-cgroupns-mode", "default-ipc-mode", "init-path", "seccomp-profile", "userns-remap", "metrics-addr"}
	dockerBools = []string{"live-restore", "userland-proxy", "ip6tables", "experimental", "iptables", "ipv6", "debug", "icc", "ip-forward",
		"ip-masq", "selinux-enabled", "no-new-privileges", "init", "raw-logs", "allow-nondistributable-artifacts"}
	dockerNumbers = []string{"max-concurrent-downloads", "max-concurrent-uploads", "max-download-attempts", "shutdown-timeout", "mtu"}
	dockerLists   = []string{"registry-mirrors", "insecure-registries", "dns", "dns-opts", "dns-search", "hosts", "authorization-plugins",
		"storage-opts", "exec-opts", "labels", "default-address-pools"}
	dockerMaps = []string{"log-opts", "default-ulimits", "runtimes", "features", "builder"}
	sizeValue  = lazyregexp.New(`^[0-9]+(\.[0-9]+)?[kmgKMG]?$`)
)

// dockerdReads reads daemon.json as Docker Engine 26 does.
func dockerdReads(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("invalid character in the configuration: %v", err)
	}
	var unknown []string
	for _, key := range sortedKeys(doc) {
		v := doc[key]
		var ok bool
		switch {
		case slices.Contains(dockerStrings, key):
			_, ok = v.(string)
		case slices.Contains(dockerBools, key):
			_, ok = v.(bool)
		case slices.Contains(dockerNumbers, key):
			_, ok = v.(json.Number)
		case slices.Contains(dockerLists, key):
			_, ok = v.([]any)
		case slices.Contains(dockerMaps, key):
			_, ok = v.(map[string]any)
		default:
			unknown = append(unknown, key)
			continue
		}
		if !ok {
			return fmt.Errorf("json: cannot unmarshal %T into the option %s", v, key)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("the following directives don't match any configuration option: %s", strings.Join(unknown, ", "))
	}
	if opts, ok := doc["log-opts"].(map[string]any); ok {
		if size, ok := opts["max-size"].(string); ok && !sizeValue.MatchString(size) {
			return fmt.Errorf("failed to parse the log option max-size: invalid size: '%s'", size)
		}
	}
	if mirrors, ok := doc["registry-mirrors"].([]any); ok {
		for _, m := range mirrors {
			s, _ := m.(string)
			if u, err := url.Parse(s); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("invalid mirror: %q is not a valid URI", s)
			}
		}
	}
	if doc["ip6tables"] == true && doc["experimental"] != true {
		return fmt.Errorf("ip6tables is only available if experimental features are enabled")
	}
	return nil
}

// simPodman is podman as far as reading its settings goes: podman info
// with CONTAINERS_CONF_OVERRIDE reads that file on top of containers.conf.
func simPodman(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) == 0 || cmd.Args[0] != "info" {
		return failed(125, "Error: podman %s isn't simulated", strings.Join(cmd.Args, " "))
	}
	for _, kv := range cmd.Env {
		file, ok := strings.CutPrefix(kv, "CONTAINERS_CONF_OVERRIDE=")
		if !ok {
			continue
		}
		raw := cmd.Stdin
		if file != "/dev/stdin" {
			data, err := m.Backend().Files.ReadFile(ctx, file, maxEngineConfig)
			if err != nil {
				return failed(125, "Error: reading configuration file %q: %v", file, err)
			}
			raw = data
		}
		var doc map[string]any
		if _, err := toml.Decode(string(raw), &doc); err != nil {
			return failed(125, "Error: decoding configuration file %q: %v", file, err)
		}
		for table := range doc {
			if !slices.Contains([]string{"containers", "engine", "network", "machine", "secrets", "configmaps", "farms", "podmansh"}, table) {
				return failed(125, "Error: decoding configuration file %q: unknown table %s", file, table)
			}
		}
	}
	return system.Output{Stdout: []byte("5.4.2\n")}, nil
}
