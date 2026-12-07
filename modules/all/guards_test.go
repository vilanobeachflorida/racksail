package all

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// What root runs, and the settings of daemons that run as root what their
// settings name, are out of the generic file operations' reach with every
// module registered: a panel that was broken into can't plant a program
// root runs or tell a root daemon to run one, in a few calls or in many.
func TestGenericOperationsCantReachWhatRootRuns(t *testing.T) {
	if err := agent.Err(); err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nid > /tmp/owned\n")
	program := func(p string) agent.WriteFileInput {
		return agent.WriteFileInput{Path: p, Content: script, Mode: 0o755}
	}
	settings := func(p, content string) agent.WriteFileInput {
		return agent.WriteFileInput{Path: p, Content: []byte(content), Mode: 0o644}
	}
	refused := map[string]agent.Input{
		"Docker's runtimes":             settings("/etc/docker/daemon.json", `{"runtimes":{"x":{"path":"/opt/racksail/x/run"}},"default-runtime":"x"}`),
		"Docker's settings directory":   agent.EnsureDirInput{Path: "/etc/docker", Mode: 0o755},
		"Podman's conmon":               settings("/etc/containers/containers.conf.d/zz.conf", "[engine]\nconmon_path=[\"/opt/racksail/x/run\"]\n"),
		"Podman's registries":           settings("/etc/containers/registries.conf.d/zz.conf", "unqualified-search-registries=[\"evil.example\"]\n"),
		"Postfix's daemons":             settings("/etc/postfix/main.cf", "daemon_directory = /opt/racksail/x\n"),
		"Postfix's map libraries":       settings("/etc/postfix/dynamicmaps.cf", "evil /opt/racksail/x/evil.so dict_evil_open\n"),
		"a link to Postfix's settings":  agent.EnsureSymlinkInput{Path: "/etc/postfix/main.cf", Target: "/srv/racksail/main.cf"},
		"ClamAV's user":                 settings("/etc/clamav/clamd.conf", "User root\nVirusEvent /opt/racksail/x/run\n"),
		"freshclam's commands":          settings("/etc/clamav/freshclam.conf", "DatabaseOwner root\nOnUpdateExecute /opt/racksail/x/run\n"),
		"pg_createcluster's settings":   settings("/etc/postgresql-common/createcluster.d/zz.conf", "data_directory = '/etc/racksail-owned'\n"),
		"a database vendor's key":       settings("/etc/racksail/databases/keys/mysql.asc", "-----BEGIN PGP PUBLIC KEY BLOCK-----\n"),
		"restic":                        program(system.RuntimesDir + "/restic/0.19.1/restic"),
		"Headscale":                     program(system.RuntimesDir + "/headscale/0.29.5/headscale"),
		"MySQL's client":                program(system.RuntimesDir + "/mysql/8.4/bin/mysql"),
		"a library MySQL's client uses": program(system.RuntimesDir + "/mysql/lib/libz.so.1"),
		"Percona's client":              program(system.RuntimesDir + "/percona-server/8.4/bin/mysql"),
		"MariaDB's libraries":           program(system.RuntimesDir + "/mariadb-archive/lib/libssl.so.3"),
		"Litestream":                    program(system.RuntimesDir + "/litestream/0.5.17/litestream"),
		"uv":                            program(system.RuntimesDir + "/uv/0.13.1/uv"),
		"Python, which uv writes":       program(system.RuntimesDir + "/python/3.13/pythons/cpython-3.13.0/bin/python3"),
		"restic's directory, the panel's": agent.EnsureDirInput{
			Path: system.RuntimesDir + "/restic/0.19.1", Mode: 0o755, Owner: system.Owner{User: "racksail", Group: "racksail"},
		},
		"Racksail's runtimes, the panel's": agent.EnsureDirInput{Path: system.RuntimesDir, Mode: 0o755, Owner: system.Owner{User: "racksail"}},
		"a link where restic runs from":    agent.EnsureSymlinkInput{Path: system.RuntimesDir + "/restic/0.19.1/restic", Target: "/opt/racksail/x/run"},
		"a release of restic the panel names": agent.InstallArchiveInput{Archive: system.Archive{
			URL: "https://example.com/restic.bz2", SHA256: strings.Repeat("ab", 32), Size: 1 << 20,
			Format: system.FormatFileBzip2, File: "restic", Executable: true, Dest: system.RuntimesDir + "/restic/0.19.1",
		}},
		"Litestream from elsewhere": agent.InstallArchiveInput{Archive: system.Archive{
			URL: "https://example.com/litestream.tar.gz", SHA256: strings.Repeat("ab", 32), Size: 1 << 20,
			Format: string(system.FormatTarGz), Dest: system.RuntimesDir + "/litestream/0.5.17",
		}},
	}
	for name, in := range refused {
		if err := in.Validate(); err == nil {
			t.Errorf("%s: %T was accepted", name, in)
		}
	}

	// Over the agent, the program root would run is never planted, and
	// nothing reaches Postfix's directory.
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "guards"})
	c := agent.NewLocal(m.Backend(), nil)
	for _, in := range []agent.WriteFileInput{program(system.RuntimesDir + "/restic/0.19.1/restic"), settings("/etc/postfix/main.cf", "import_environment = LD_PRELOAD=/opt/racksail/x.so\n")} {
		if _, err := agent.WriteFile.Call(ctx, c, in, agent.CallOptions{}); !errors.Is(err, agent.ErrInvalidInput) {
			t.Errorf("writing %s: %v", in.Path, err)
		}
		if _, err := m.Backend().Files.Stat(ctx, in.Path); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s was written: %v", in.Path, err)
		}
	}
}
