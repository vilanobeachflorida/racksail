package all

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/mail"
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

// A panel that was broken into once took root's Postfix over in a handful
// of calls over the agent's socket: it planted a program and a library
// under /srv/racksail, wrote a table of Racksail's in /etc/postfix with
// settings of its own, removed main.cf and linked it to that table, and
// restarted Postfix, whose master then ran the program as root. Every step
// that reaches Postfix's directory is refused now, and main.cf stays as
// Postfix's own operation wrote it.
func TestPostfixCantBeTakenOverWithGenericOperations(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "guards"})
	files := m.Backend().Files
	ts := httptest.NewServer(agent.NewServer(m.Backend(), "test", nil).Handler())
	defer ts.Close()
	c := agent.NewHTTPClient(ts.URL, ts.Client())
	for _, dir := range []string{"/etc/postfix", "/etc/postfix/sasl"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	mainCF := []byte("myhostname = guards.example.com\n")
	if err := files.WriteFile(ctx, "/etc/postfix/main.cf", mainCF, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	call := func(op string, in any) error {
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Call(ctx, op, raw, agent.CallOptions{})
		return err
	}
	// Planting files in a write root is no harm while nothing root runs
	// can be told to use them.
	if err := call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: "/srv/racksail/x", Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	for _, in := range []agent.WriteFileInput{
		{Path: "/srv/racksail/x/qmgr", Content: []byte("#!/bin/sh\nid > /tmp/owned\n"), Mode: 0o755},
		{Path: "/srv/racksail/x/evil.so", Content: []byte("ELF"), Mode: 0o644},
	} {
		if err := call(agent.WriteFile.Name(), in); err != nil {
			t.Fatalf("planting %s: %v", in.Path, err)
		}
	}
	settings := []byte("daemon_directory = /srv/racksail/x\nimport_environment = LD_PRELOAD=/srv/racksail/x/evil.so\n")
	steps := map[string]struct {
		op string
		in any
	}{
		"a table of the panel's settings": {mail.WriteConfig.Name(), mail.WriteConfigInput{Files: []mail.ConfigFile{
			{Path: "/etc/postfix/racksail-main.texthash", Content: settings, Mode: 0o644},
		}}},
		"main.cf removed":                 {agent.RemovePath.Name(), agent.RemovePathInput{Path: "/etc/postfix/main.cf"}},
		"main.cf linked to the table":     {agent.EnsureSymlink.Name(), agent.EnsureSymlinkInput{Path: "/etc/postfix/main.cf", Target: "racksail-main.texthash"}},
		"master.cf linked to the table":   {agent.EnsureSymlink.Name(), agent.EnsureSymlinkInput{Path: "/etc/postfix/master.cf", Target: "racksail-main.texthash"}},
		"dynamicmaps.cf naming a library": {agent.WriteFile.Name(), agent.WriteFileInput{Path: "/etc/postfix/dynamicmaps.cf", Content: []byte("pcre /srv/racksail/x/evil.so dict_pcre_open\n"), Mode: 0o644}},
		"dynamicmaps.cf linked":           {agent.EnsureSymlink.Name(), agent.EnsureSymlinkInput{Path: "/etc/postfix/dynamicmaps.cf", Target: "racksail-main.texthash"}},
		"postfix-files linked":            {agent.EnsureSymlink.Name(), agent.EnsureSymlinkInput{Path: "/etc/postfix/postfix-files", Target: "racksail-main.texthash"}},
		"Postfix's directory replaced":    {agent.EnsureSymlink.Name(), agent.EnsureSymlinkInput{Path: "/etc/postfix", Target: "/srv/racksail/x"}},
	}
	for name, step := range steps {
		if err := call(step.op, step.in); !agent.ErrInvalidInput.Is(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, err := files.ReadFile(ctx, "/etc/postfix/main.cf", 1<<10); err != nil || string(got) != string(mainCF) {
		t.Errorf("main.cf now says %q, %v", got, err)
	}
	for _, p := range []string{"/etc/postfix/racksail-main.texthash", "/etc/postfix/dynamicmaps.cf", "/etc/postfix/master.cf"} {
		if _, err := files.Stat(ctx, p); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s was made: %v", p, err)
		}
	}
}

// Root's SnapRAID writes the parity and content files its configuration
// names. A panel that was broken into once planted links below
// /mnt/racksail, a write root, to restic's guarded release and to NUT's and
// ClamAV's settings, and set up a parity pool whose files went through
// them, so that root's next sync would have written into restic's binary.
// With every module registered, over the agent's socket, no such pool is
// set up, and no sync of one can start.
func TestParityCantBeLedIntoWhatRootRuns(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "guards"})
	files := m.Backend().Files
	ts := httptest.NewServer(agent.NewServer(m.Backend(), "test", nil).Handler())
	defer ts.Close()
	c := agent.NewHTTPClient(ts.URL, ts.Client())
	call := func(op string, in any) error {
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Call(ctx, op, raw, agent.CallOptions{})
		return err
	}
	restic := system.RuntimesDir + "/restic/0.19.1"
	if err := call(agent.WriteFile.Name(), agent.WriteFileInput{Path: restic + "/restic", Content: []byte("#!/bin/sh\n"), Mode: 0o755}); !agent.ErrInvalidInput.Is(err) {
		t.Fatalf("restic's binary was written directly: %v", err)
	}
	if err := call(agent.InstallPackages.Name(), agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: "snapraid"}}}); err != nil {
		t.Fatal(err)
	}
	// Directories and links in a write root are no harm while nothing
	// root runs follows them.
	for _, in := range []agent.EnsureDirInput{{Path: "/mnt/racksail/x", Mode: 0o755}, {Path: "/run/racksail/x", Mode: 0o755}} {
		if err := call(agent.EnsureDir.Name(), in); err != nil {
			t.Fatal(err)
		}
	}
	for _, in := range []agent.EnsureSymlinkInput{
		{Path: "/mnt/racksail/x/g", Target: restic}, {Path: "/mnt/racksail/x/n", Target: "/etc/nut"},
		{Path: "/mnt/racksail/x/cl", Target: "/etc/clamav"}, {Path: "/mnt/racksail/x/t", Target: "/run/racksail/x"},
	} {
		if err := call(agent.EnsureSymlink.Name(), in); err != nil {
			t.Fatal(err)
		}
	}
	pool := func(name, parity, content string) agent.ParityInput {
		return agent.ParityInput{
			Pool: name, Parity: []string{parity}, Content: []string{content, "/mnt/racksail/x/t/c2"},
			Data: []system.SnapraidData{{Name: "d1", Dir: "/mnt/racksail/x/t/data"}},
			Sync: system.Schedule{Every: "daily", At: "02:30"}, Scrub: system.Schedule{Every: "weekly"}, ScrubPct: 8, ScrubAge: 10, Timers: true,
		}
	}
	for name, in := range map[string]agent.ParityInput{
		"parity on restic's binary":        pool("p", "/mnt/racksail/x/g/restic", "/mnt/racksail/x/c1"),
		"parity on NUT's settings":         pool("q", "/mnt/racksail/x/n/upsmon.conf", "/mnt/racksail/x/c1"),
		"a content file on ClamAV's":       pool("r", "/mnt/racksail/x/p", "/mnt/racksail/x/cl/clamd.conf"),
		"files beside the links, on tmpfs": pool("s", "/mnt/racksail/x/p", "/mnt/racksail/x/c1"),
	} {
		if err := call(agent.EnsureParity.Name(), in); !agent.ErrInvalidInput.Is(err) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := files.Stat(ctx, system.SnapraidConfigPath(in.Pool)); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s: the configuration was written: %v", name, err)
		}
		if err := call(agent.StartPoolRun.Name(), agent.PoolRunInput{Pool: in.Pool, Run: "sync", Parity: true}); !agent.ErrNotFound.Is(err) {
			t.Errorf("%s: a sync started: %v", name, err)
		}
	}
	// Nor does a link at a parity file on a disk's own mount point lead
	// root's sync anywhere.
	for _, mp := range []string{"/mnt/racksail/media.disk1", "/mnt/racksail/media.parity1"} {
		if err := files.Mkdir(ctx, mp, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := call(agent.EnsureSymlink.Name(), agent.EnsureSymlinkInput{Path: "/mnt/racksail/media.parity1/snapraid.parity", Target: restic + "/restic"}); err != nil {
		t.Fatal(err)
	}
	onDisks := agent.ParityInput{
		Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity"},
		Content: []string{"/mnt/racksail/media.disk1/.snapraid.content", "/mnt/racksail/media.parity1/.snapraid.content"},
		Data:    []system.SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}},
		Sync:    system.Schedule{Every: "daily"}, Scrub: system.Schedule{Every: "weekly"}, ScrubPct: 8, ScrubAge: 10,
	}
	if err := call(agent.EnsureParity.Name(), onDisks); !agent.ErrInvalidInput.Is(err) {
		t.Errorf("parity through a link on a disk: %v", err)
	}
	if err := call(agent.StartPoolRun.Name(), agent.PoolRunInput{Pool: "media", Run: "sync", Parity: true}); !agent.ErrNotFound.Is(err) {
		t.Errorf("a sync through the link started: %v", err)
	}
}
