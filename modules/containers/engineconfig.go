package containers

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The agent writes the engines' settings files as root, and the engines run
// as root, so it holds what they say to what keeps the engines Racksail's,
// whoever asks: hooks' patches and the panel itself. Settings may not make
// an engine answer anywhere but its own socket, which only root reaches,
// put anything between the panel and the engine, run programs other than
// the engine's own, keep the engine's state anywhere but its own
// directories, or give every container more than the engine's defaults.

// dockerRefused are the keys of daemon.json no settings may have.
var dockerRefused = map[string]string{
	"hosts":                 "Docker Engine answers only on its own socket",
	"tls":                   "Docker Engine answers only on its own socket",
	"tlsverify":             "Docker Engine answers only on its own socket",
	"tlscacert":             "Docker Engine answers only on its own socket",
	"tlscert":               "Docker Engine answers only on its own socket",
	"tlskey":                "Docker Engine answers only on its own socket",
	"api-cors-header":       "Docker Engine answers only on its own socket",
	"metrics-addr":          "Docker Engine answers only on its own socket",
	"group":                 "only root may use Docker Engine's socket",
	"authorization-plugins": "nothing stands between the panel and Docker Engine",
	"runtimes":              "containers run with Docker Engine's own runtime",
	"init-path":             "Docker Engine runs only its own programs",
	"userland-proxy-path":   "Docker Engine runs only its own programs",
	"containerd":            "Docker Engine runs only its own containerd",
	"cdi-spec-dirs":         "devices are given to containers through their own settings",
	"exec-root":             "Docker Engine keeps its state in its own directories",
	"pidfile":               "Docker Engine keeps its state in its own directories",
	"cluster-store":         "Docker Engine answers only on its own socket",
	"cluster-store-opts":    "Docker Engine answers only on its own socket",
	"cluster-advertise":     "Docker Engine answers only on its own socket",
}

// dockerRuntimes are the runtimes Docker Engine has without settings.
var dockerRuntimes = []string{"runc", "io.containerd.runc.v2"}

// podmanRefused are the keys of containers.conf no settings may have, by
// table; a table refused whole has "*".
var podmanRefused = map[string]map[string]string{
	"engine": {
		"remote": "Podman answers only on its own socket", "remote_uri": "Podman answers only on its own socket",
		"active_service": "Podman answers only on its own socket", "service_destinations": "Podman answers only on its own socket",
		"runtime": "containers run with Podman's own runtime", "runtimes": "containers run with Podman's own runtime",
		"runtime_supports_json": "containers run with Podman's own runtime", "runtime_supports_kvm": "containers run with Podman's own runtime",
		"runtime_supports_nocgroups": "containers run with Podman's own runtime",
		"conmon_path":                "Podman runs only its own programs", "conmon_env_vars": "Podman runs only its own programs",
		"helper_binaries_dir": "Podman runs only its own programs", "hooks_dir": "Podman runs only its own programs",
		"network_cmd_path": "Podman runs only its own programs", "infra_command": "Podman runs only its own programs",
		"compose_providers": "Podman runs only its own programs", "volume_plugins": "Podman runs only its own programs",
		"env":        "Podman runs only its own programs",
		"static_dir": "Podman keeps its state in its own directories", "tmp_dir": "Podman keeps its state in its own directories",
		"volume_path": "Podman keeps its state in its own directories", "image_copy_tmp_dir": "Podman keeps its state in its own directories",
		"podmansh_timeout": "Podman runs only its own programs",
	},
	"containers": {
		"volumes": "containers mount only what their own settings say", "devices": "containers get only the devices their own settings give",
		"default_capabilities": "containers get only the capabilities their own settings give", "env_host": "containers get only their own variables",
		"init_path": "Podman runs only its own programs",
	},
	"network": {
		"cni_plugin_dirs": "Podman runs only its own programs", "netavark_plugin_dirs": "Podman runs only its own programs",
		"network_config_dir": "Podman keeps its state in its own directories",
	},
	"secrets":  {"*": "Podman keeps secrets only in its own store"},
	"machine":  {"*": "Podman answers only on its own socket"},
	"farms":    {"*": "Podman answers only on its own socket"},
	"podmansh": {"*": "Podman runs only its own programs"},
}

// podmanNamespaces are the namespaces a container may not share with the
// server through settings for every container.
var podmanNamespaces = []string{"cgroupns", "ipcns", "netns", "pidns", "userns", "utsns"}

// settingsRefused is why the agent refuses an engine's settings.
func settingsRefused(engine, key, why string) error {
	return fmt.Errorf("%s's settings can't have %s: %s", engine, key, why)
}

// checkDockerSettings holds daemon.json to what keeps Docker Engine
// Racksail's.
func checkDockerSettings(raw []byte) error {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return fmt.Errorf("the settings of Docker Engine must be a JSON object")
	}
	for _, key := range sortedKeys(doc) {
		if why, refused := dockerRefused[key]; refused {
			return settingsRefused("Docker Engine", key, why)
		}
	}
	if v, ok := doc["default-runtime"]; ok {
		if s, _ := v.(string); !slices.Contains(dockerRuntimes, s) {
			return settingsRefused("Docker Engine", "default-runtime", "containers run with Docker Engine's own runtime")
		}
	}
	if v, ok := doc["seccomp-profile"]; ok {
		if s, _ := v.(string); s == "unconfined" {
			return settingsRefused("Docker Engine", "seccomp-profile", "containers keep the engine's security profile")
		}
	}
	if v, ok := doc["data-root"]; ok {
		s, _ := v.(string)
		if !engineDataPath(s) {
			return settingsRefused("Docker Engine", "data-root", "it keeps its images and containers below /var/lib, /srv/racksail or a data disk, out of accounts' directories")
		}
	}
	return nil
}

// engineDataPath reports whether an engine may keep its images and
// containers in a directory.
func engineDataPath(p string) bool {
	if !path.IsAbs(p) || path.Clean(p) != p {
		return false
	}
	if under(p, system.AccountsDir) || p == system.AccountsDir || under(p, system.RunDir) || reservedAgentPath(p) {
		return false
	}
	return under(p, "/var/lib") || under(p, "/srv/racksail") || under(p, system.DataDisksDir)
}

// checkPodmanSettings holds a containers.conf drop-in to what keeps Podman
// Racksail's, root and rootless alike.
func checkPodmanSettings(raw []byte) error {
	var doc map[string]any
	if _, err := toml.Decode(string(raw), &doc); err != nil {
		return fmt.Errorf("the settings of Podman must be TOML: %w", err)
	}
	for _, table := range sortedKeys(doc) {
		refused, known := podmanRefused[table]
		values, isTable := doc[table].(map[string]any)
		if !isTable {
			return settingsRefused("Podman", table, "its settings are in tables, such as [containers] and [engine]")
		}
		if why, whole := refused["*"]; whole {
			return settingsRefused("Podman", "["+table+"]", why)
		}
		if !known {
			return settingsRefused("Podman", "["+table+"]", "Racksail sets only what is in [containers], [engine] and [network]")
		}
		for _, key := range sortedKeys(values) {
			if why, ok := refused[key]; ok {
				return settingsRefused("Podman", table+"."+key, why)
			}
			s, _ := values[key].(string)
			switch {
			case table == "containers" && slices.Contains(podmanNamespaces, key) && strings.EqualFold(s, "host"):
				return settingsRefused("Podman", table+"."+key, "containers keep namespaces of their own")
			case table == "containers" && (key == "seccomp_profile" || key == "apparmor_profile") && s == "unconfined":
				return settingsRefused("Podman", table+"."+key, "containers keep the engine's security profile")
			}
		}
	}
	return nil
}

// podmanRegistryKeys are what a registries.conf drop-in may say: the
// mirrors Docker Hub images are pulled through, as PodmanRegistries
// renders them.
var podmanRegistryKeys = []string{"prefix", "location", "mirror"}

// checkPodmanRegistries holds a registries.conf drop-in to mirrors.
func checkPodmanRegistries(raw []byte) error {
	if len(raw) == 0 {
		return nil
	}
	var doc map[string]any
	if _, err := toml.Decode(string(raw), &doc); err != nil {
		return fmt.Errorf("the registries of Podman must be TOML: %w", err)
	}
	for _, key := range sortedKeys(doc) {
		if key != "registry" {
			return settingsRefused("Podman", key, "Racksail sets only the mirrors images are pulled through")
		}
	}
	registries, ok := doc["registry"].([]map[string]any)
	if !ok {
		return settingsRefused("Podman", "registry", "its registries are tables of mirrors")
	}
	for _, r := range registries {
		for _, key := range sortedKeys(r) {
			if !slices.Contains(podmanRegistryKeys, key) {
				return settingsRefused("Podman", "registry."+key, "Racksail sets only the mirrors images are pulled through")
			}
		}
		if mirrors, ok := r["mirror"]; ok {
			list, isList := mirrors.([]map[string]any)
			if !isList {
				return settingsRefused("Podman", "registry.mirror", "its mirrors are tables with a location")
			}
			for _, m := range list {
				for _, key := range sortedKeys(m) {
					if key != "location" {
						return settingsRefused("Podman", "registry.mirror."+key, "a mirror has only its location")
					}
				}
			}
		}
	}
	return nil
}

// checkEngineSettings holds an engine's settings files to what keeps it
// Racksail's.
func checkEngineSettings(runtime string, config, registries []byte) error {
	if runtime == system.RuntimeDocker {
		return checkDockerSettings(config)
	}
	if err := checkPodmanSettings(config); err != nil {
		return err
	}
	return checkPodmanRegistries(registries)
}
