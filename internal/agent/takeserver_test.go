package agent

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A command in a container of the server's engine has whatever the
// container was given, so the agent runs one in a container that could
// take the server over, such as one root ran privileged or one made
// before the agent asked for root's leave, only once root on the server
// allowed such containers. Others take commands as before.
func TestExecInContainersThatCouldTakeTheServerNeedsRoot(t *testing.T) {
	ctx := context.Background()
	m := runningContainer(t)
	b := m.Backend()
	docker := system.EngineRef{Runtime: system.RuntimeDocker}
	for _, spec := range []system.ContainerSpec{
		{Name: "privileged", Privileged: true},
		{Name: "socket", Mounts: []system.ContainerMount{{Type: "bind", Source: system.DockerSocket, Target: "/var/run/docker.sock"}}},
		{Name: "admin", CapAdd: []string{"cap_sys_admin"}},
		{Name: "keyboard", Devices: []string{"/dev/uinput"}},
		{Name: "usb", Devices: []string{"/dev/bus/usb/001/002"}},
		{Name: "console", Devices: []string{"/dev/ttyS0"}},
		{Name: "disk", Devices: []string{"/dev/sda"}},
		{Name: "tools", CapAdd: []string{"NET_ADMIN"}, Network: "host", Devices: []string{"/dev/ttyUSB0", "/dev/serial/by-id/usb-zigbee-if00"}},
	} {
		spec.Image = "docker.io/library/nginx:1.27"
		if spec.Network == "" {
			spec.Network = "none"
		}
		if _, err := b.Containers.CreateContainer(ctx, docker, spec); err != nil {
			t.Fatal(err)
		}
		if err := b.Containers.StartContainer(ctx, docker, spec.Name); err != nil {
			t.Fatal(err)
		}
	}
	srv := NewServer(b, "test", nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	clients := map[string]ContainerExec{"locally": NewLocal(b, nil), "over HTTP": NewHTTPClient(ts.URL, ts.Client())}
	exec := func(c ContainerExec, name string) error {
		s, err := c.ExecContainer(ctx, ExecContainerInput{Engine: docker, Name: name, Command: []string{"true"}})
		if err == nil {
			s.Close()
		}
		return err
	}
	for how, c := range clients {
		for _, name := range []string{"privileged", "socket", "admin", "keyboard", "usb", "console", "disk"} {
			if err := exec(c, name); !errors.Is(err, ErrTakesServer) {
				t.Errorf("%s, a command ran in %s without root's leave: %v", how, name, err)
			}
		}
		if err := exec(c, "tools"); err != nil {
			t.Errorf("%s, a command in a container that can't take the server: %v", how, err)
		}
	}
	if err := b.Files.Mkdir(ctx, system.AgentStateDir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, system.PrivilegedContainersMarker, nil, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	for how, c := range clients {
		for _, name := range []string{"privileged", "socket", "admin", "keyboard", "usb", "console", "disk"} {
			if err := exec(c, name); err != nil {
				t.Errorf("%s, with root's leave, a command in %s: %v", how, name, err)
			}
		}
	}
}

func TestWhatCouldTakeTheServer(t *testing.T) {
	for _, c := range []struct {
		spec system.ContainerSpec
		want bool
	}{
		{system.ContainerSpec{Privileged: true}, true},
		{system.ContainerSpec{CapAdd: []string{"SYS_MODULE"}}, true},
		{system.ContainerSpec{CapAdd: []string{"all"}}, true},
		{system.ContainerSpec{CapAdd: []string{" CAP_DAC_READ_SEARCH"}}, true},
		{system.ContainerSpec{Mounts: []system.ContainerMount{{Type: "bind", Source: system.DockerSocket}}}, true},
		{system.ContainerSpec{Mounts: []system.ContainerMount{{Type: "bind", Source: system.PodmanSocket}}}, true},
		{system.ContainerSpec{Mounts: []system.ContainerMount{{Type: "bind", Source: "/run"}}}, true},
		{system.ContainerSpec{Mounts: []system.ContainerMount{{Type: "bind", Source: "/var/run/docker.sock"}}}, true},
		{system.ContainerSpec{Mounts: []system.ContainerMount{{Type: "bind", Source: "/run/containerd/containerd.sock"}}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/uinput"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/ttyUSB0", "/dev/input/event3"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/input/by-id/usb-keyboard-event-kbd"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/hidraw0"}}, true},
		// The USB bus, through which a keyboard or a disk can be taken
		// from its driver, and the server's own consoles and serial
		// ports, which carry what admins type at a console.
		{system.ContainerSpec{Devices: []string{"/dev/bus/usb/001/004"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/bus/usb"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/ttyS0"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/ttyAMA0"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/serial0"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/serial/by-path/platform-fe201000.serial"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/serial/by-id/pci-serial-port0"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/tty1"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/console"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/hvc0"}}, true},
		// Devices no container Racksail makes is given, such as the
		// server's disks and memory, which one made elsewhere could have.
		{system.ContainerSpec{Devices: []string{"/dev/sda"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/mem"}}, true},
		{system.ContainerSpec{Devices: []string{"/dev/nvme0n1p2"}}, true},
		{system.ContainerSpec{CapAdd: []string{"NET_ADMIN", "NET_BIND_SERVICE"}, Network: "host", Devices: []string{"/dev/dri"}}, false},
		{system.ContainerSpec{Devices: []string{"/dev/ttyACM0", "/dev/ttyUSB1", "/dev/serial/by-id/usb-zigbee-if00", "/dev/serial/by-path/pci-0000:00:14.0-usb-0:2:1.0-port0",
			"/dev/kvm", "/dev/net/tun", "/dev/video0", "/dev/v4l/by-id/usb-camera-video-index0", "/dev/snd", "/dev/dri/renderD128", "/dev/apex_0", "/dev/fuse"}}, false},
		{system.ContainerSpec{Mounts: []system.ContainerMount{{Type: "bind", Source: "/srv/racksail/apps/web"}, {Type: "tmpfs", Target: "/run"}}}, false},
		{system.ContainerSpec{Mounts: []system.ContainerMount{{Type: "bind", Source: "/run/docker.sockets"}}}, false},
	} {
		if got := c.spec.TakesServer(); (got != "") != c.want {
			t.Errorf("%+v: %q", c.spec, got)
		}
	}
}
