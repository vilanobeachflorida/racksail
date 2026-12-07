package installer

import (
	"context"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A mirror on the local network that the answers name gives way to
// Debian's own, both when it can't be reached and when it takes the
// connection but fails partway, and the installed system's sources name the
// mirror Debian came from. A retry of the install would only try the same
// mirror again.
func TestInstallFallsBackFromALocalMirror(t *testing.T) {
	ctx := context.Background()
	for _, reachable := range []bool{false, true} {
		m := installerMachine(t)
		b := m.Backend()
		var tried []string
		m.SetProgram("/usr/bin/mmdebstrap", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
			source := cmd.Args[slices.Index(cmd.Args, "--")+3]
			tried = append(tried, strings.Fields(source)[1])
			if strings.HasPrefix(source, "deb http://mirror.lan/debian ") {
				if err := simWrite(ctx, m.Backend().Files, path.Join(system.InstallTarget, "/usr/lib/half-unpacked.so"), nil, 0o644); err != nil {
					return system.Output{}, err
				}
				return system.Output{ExitCode: 1, Stderr: []byte("E: Failed to fetch http://mirror.lan/debian/pool/main/s/systemd/systemd_257.9-1_amd64.deb  Hash Sum mismatch\n")}, nil
			}
			return simMmdebstrap(ctx, m, cmd)
		})
		if reachable {
			m.SetReachable("mirror.lan:80", true, "")
		}
		a, err := ParseAnswers([]byte(`
format: 1
mode: install
mirror: http://mirror.lan/debian
network: {mode: dhcp}
disks: {layout: single, devices: [/dev/vda], confirmWipe: true}
account: {username: admin, sshKeys: ["` + testKey + `"]}
`))
		if err != nil {
			t.Fatal(err)
		}
		steps, err := InstallSteps(a, inventory(t, m), Options{Arch: "amd64", Source: ImageSource})
		if err != nil {
			t.Fatal(err)
		}
		if err := RunSteps(ctx, agent.NewLocal(b, nil), steps, nil); err != nil {
			t.Fatalf("reachable %v: %v", reachable, err)
		}
		want := []string{Mirrors[0]}
		if reachable {
			want = []string{"http://mirror.lan/debian", Mirrors[0]}
		}
		if !slices.Equal(tried, want) {
			t.Errorf("reachable %v: mmdebstrap tried %q", reachable, tried)
		}
		sources, err := b.Files.ReadFile(ctx, path.Join(system.InstallTarget, "/etc/apt/sources.list"), 0)
		if err != nil || !strings.HasPrefix(string(sources), "deb "+Mirrors[0]+" "+Suite+" main\n") {
			t.Errorf("reachable %v: sources.list = %q, %v", reachable, sources, err)
		}
		if _, err := b.Files.Stat(ctx, path.Join(system.InstallTarget, "/usr/lib/half-unpacked.so")); err == nil {
			t.Errorf("reachable %v: what the failed mirror left is still there", reachable)
		}
	}
}
