package containers

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestTheAgentKeepsEnginesRacksails(t *testing.T) {
	settings := EngineSpec{RegistryMirrors: []string{"https://mirror.gcr.io"}}
	for _, c := range []struct {
		name, runtime, config, registries string
		ok                                bool
	}{
		{"what Racksail renders for Docker Engine", system.RuntimeDocker, string(DaemonConfig(settings, DaemonNeeds{IPv6: true})), "", true},
		{"what Racksail renders for Podman", system.RuntimePodman, string(PodmanConfig(settings)), string(PodmanRegistries(settings)), true},
		{"a patch hooks may make", system.RuntimeDocker, `{"log-driver": "journald", "dns": ["192.168.1.1"], "default-runtime": "runc", "data-root": "/mnt/racksail/tank/docker"}`, "", true},
		{"listening on TCP", system.RuntimeDocker, `{"hosts": ["tcp://0.0.0.0:2375"]}`, "", false},
		{"TLS for TCP", system.RuntimeDocker, `{"tlsverify": false}`, "", false},
		{"the socket for a group", system.RuntimeDocker, `{"group": "users"}`, "", false},
		{"an authorization plugin", system.RuntimeDocker, `{"authorization-plugins": ["block"]}`, "", false},
		{"a runtime of its own", system.RuntimeDocker, `{"runtimes": {"evil": {"path": "/tmp/evil"}}}`, "", false},
		{"a default runtime of its own", system.RuntimeDocker, `{"default-runtime": "evil"}`, "", false},
		{"another init", system.RuntimeDocker, `{"init-path": "/tmp/init"}`, "", false},
		{"data in an account's directory", system.RuntimeDocker, `{"data-root": "/srv/racksail/accounts/acme/docker"}`, "", false},
		{"data in a system directory", system.RuntimeDocker, `{"data-root": "/etc/docker-data"}`, "", false},
		{"containers without a security profile", system.RuntimeDocker, `{"seccomp-profile": "unconfined"}`, "", false},
		{"settings that aren't an object", system.RuntimeDocker, `["hosts"]`, "", false},
		{"a Podman patch", system.RuntimePodman, "[containers]\nlog_size_max = 1048576\ntz = \"local\"\n[engine]\nevents_logger = \"file\"\n", "", true},
		{"Podman's runtime", system.RuntimePodman, "[engine]\nruntime = \"/tmp/evil\"\n", "", false},
		{"Podman's hooks", system.RuntimePodman, "[engine]\nhooks_dir = [\"/tmp/hooks\"]\n", "", false},
		{"Podman's remote connections", system.RuntimePodman, "[engine.service_destinations.evil]\nuri = \"ssh://evil\"\n", "", false},
		{"every container mounting the server", system.RuntimePodman, "[containers]\nvolumes = [\"/:/host\"]\n", "", false},
		{"every container in the server's processes", system.RuntimePodman, "[containers]\npidns = \"host\"\n", "", false},
		{"secrets read by a program", system.RuntimePodman, "[secrets]\ndriver = \"shell\"\n", "", false},
		{"a table Racksail doesn't set", system.RuntimePodman, "[machine]\ncpus = 4\n", "", false},
		{"settings that aren't TOML", system.RuntimePodman, "[containers\n", "", false},
		{"registries beyond mirrors", system.RuntimePodman, string(PodmanConfig(settings)), "unqualified-search-registries = [\"evil.example\"]\n", false},
		{"an insecure mirror", system.RuntimePodman, string(PodmanConfig(settings)), "[[registry]]\nprefix = \"docker.io\"\nlocation = \"docker.io\"\n[[registry.mirror]]\nlocation = \"evil.example\"\ninsecure = true\n", false},
	} {
		err := checkEngineSettings(c.runtime, []byte(c.config), []byte(c.registries))
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestTheAgentRefusesEnginesSettingsItWouldNotWrite(t *testing.T) {
	in := EnsureEngineInput{Engine: docker, Config: []byte(`{"hosts": ["tcp://0.0.0.0:2375"], "live-restore": true}`)}
	err := in.Validate()
	if err == nil || !strings.Contains(err.Error(), "hosts") {
		t.Errorf("listening on TCP: %v", err)
	}
	check := SettingsInput{Runtime: system.RuntimePodman, Config: []byte("[engine]\nconmon_path = [\"/tmp/conmon\"]\n")}
	if err := check.Validate(); err == nil {
		t.Error("a conmon of its own was taken")
	}
}

func FuzzEngineSettings(f *testing.F) {
	f.Add(true, DaemonConfig(EngineSpec{}, DaemonNeeds{}))
	f.Add(false, PodmanConfig(EngineSpec{}))
	f.Add(false, []byte("[engine]\nruntime = \"x\"\n[[registry]]\nprefix = \"a\"\n"))
	f.Fuzz(func(t *testing.T, docker bool, raw []byte) {
		runtime := system.RuntimePodman
		if docker {
			runtime = system.RuntimeDocker
		}
		_ = checkEngineSettings(runtime, raw, raw)
	})
}
