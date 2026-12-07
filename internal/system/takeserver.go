package system

import (
	"path"
	"slices"
	"strings"
)

// PrivilegedContainersMarker is the file root makes, in the agent's own
// state, to let the server's own engines run containers that could take
// the server over. No operation writes there, so a panel that was broken
// into can't allow them itself.
const PrivilegedContainersMarker = AgentStateDir + "/allow-privileged-containers"

// RiskyCapabilities give a container much of the server, as running
// privileged does.
var RiskyCapabilities = []string{"ALL", "SYS_ADMIN", "SYS_MODULE", "SYS_RAWIO", "SYS_PTRACE", "SYS_BOOT", "DAC_READ_SEARCH", "MAC_ADMIN", "MAC_OVERRIDE", "SYS_TIME", "BPF", "PERFMON"}

// RiskyCapability reports whether a capability, named as the engines take
// it, in any case and with or without CAP_, is one of RiskyCapabilities.
func RiskyCapability(c string) bool {
	return slices.Contains(RiskyCapabilities, capabilityName(c))
}

func capabilityName(c string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(c)), "CAP_")
}

// engineSockets are where the engines and the containerd under Docker
// listen.
var engineSockets = []string{DockerSocket, PodmanSocket, "/run/containerd/containerd.sock", "/var/run/docker.sock", "/var/run/podman/podman.sock"}

// GivesEngine reports whether binding source into a container gives it an
// engine's socket: the socket itself or a directory it is in.
func GivesEngine(source string) bool {
	source = strings.TrimSuffix(source, "/")
	return source == "" || slices.ContainsFunc(engineSockets, func(s string) bool {
		return s == source || strings.HasPrefix(s, source+"/")
	})
}

// serverDevice says what of the server a container reaches through a
// device that could take the server over, "" when nothing: its input
// devices, or uinput, which makes them, since reading the console's
// keyboard is reading what admins type there, their passwords included,
// and a device that types can sign in with them or press the power key;
// its USB bus, through which a container can take a keyboard or a disk
// from the driver that has it and talk to it directly; and its consoles
// and serial ports, which carry what admins type at a console, such as
// the serial one cloud images run a login on. Any other device but those
// harmlessDevice names is among them too: no container Racksail makes is
// given one, but one made elsewhere could have the server's disks or
// memory.
func serverDevice(d string) string {
	d = path.Clean(d)
	switch {
	case d == "/dev/uinput" || d == "/dev/input" || strings.HasPrefix(d, "/dev/input/") || strings.HasPrefix(d, "/dev/hidraw"):
		return "input devices"
	case d == "/dev/bus" || strings.HasPrefix(d, "/dev/bus/"):
		return "USB devices"
	case harmlessDevice(d):
		return ""
	case d == "/dev/console" || strings.HasPrefix(d, "/dev/tty") || strings.HasPrefix(d, "/dev/serial") ||
		strings.HasPrefix(d, "/dev/vcs") || strings.HasPrefix(d, "/dev/hvc") || strings.HasPrefix(d, "/dev/pts"):
		return "consoles and serial ports"
	}
	return "devices"
}

// harmlessDevice reports whether a device gives a container nothing that
// could take the server over: the GPU, a USB serial adapter, such as a
// Zigbee stick, sound, cameras, KVM, TUN, FUSE, a Coral accelerator and
// the devices every container has.
func harmlessDevice(d string) bool {
	switch {
	case d == "/dev/dri" || strings.HasPrefix(d, "/dev/dri/"), d == "/dev/snd" || strings.HasPrefix(d, "/dev/snd/"), strings.HasPrefix(d, "/dev/v4l/"):
		return true
	case slices.Contains([]string{"/dev/kvm", "/dev/net/tun", "/dev/fuse", "/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom"}, d):
		return true
	case numbered(d, "/dev/ttyUSB"), numbered(d, "/dev/ttyACM"), numbered(d, "/dev/video"), numbered(d, "/dev/apex_"):
		return true
	}
	// udev names the links of USB serial adapters after the bus; a link of
	// another name could lead to one of the server's own serial ports.
	if name, ok := strings.CutPrefix(d, "/dev/serial/by-id/"); ok {
		return strings.HasPrefix(name, "usb-") && !strings.Contains(name, "/")
	}
	if name, ok := strings.CutPrefix(d, "/dev/serial/by-path/"); ok {
		return strings.Contains(name, "-usb-") && !strings.Contains(name, "/")
	}
	return false
}

// numbered reports whether d is prefix followed by a number.
func numbered(d, prefix string) bool {
	n, ok := strings.CutPrefix(d, prefix)
	return ok && n != "" && strings.Trim(n, "0123456789") == ""
}

// takesServer says what a container of the server's own engine was given
// that could take the server over, "" when nothing: every privilege, an
// engine's socket, through which it could start any container, a
// capability that gives as much as running privileged does, or devices
// of the server's that could (serverDevice). The server's own network
// isn't among them: it gives the server's addresses, ports and loopback,
// which the panel warns about, but none of its files, devices or
// processes, and the agent takes calls only on its socket, which no
// network reaches, and from the panel over mutual TLS.
func takesServer(privileged bool, binds, capAdd, devices []string) string {
	if privileged {
		return "every privilege of the server"
	}
	for _, b := range binds {
		if GivesEngine(b) {
			return "the container engine's socket, through " + b
		}
	}
	for _, c := range capAdd {
		if RiskyCapability(c) {
			return "the " + capabilityName(c) + " capability"
		}
	}
	for _, d := range devices {
		if what := serverDevice(d); what != "" {
			return "the server's " + what + ", through " + d
		}
	}
	return ""
}

// TakesServer says what the container would be given that could take the
// server over on the server's own engine, "" when nothing.
func (s ContainerSpec) TakesServer() string {
	var binds []string
	for _, m := range s.Mounts {
		if m.Type == "bind" {
			binds = append(binds, m.Source)
		}
	}
	return takesServer(s.Privileged, binds, s.CapAdd, s.Devices)
}

// TakesServer says what the container was given that could take the
// server over on the server's own engine, "" when nothing.
func (c ContainerInfo) TakesServer() string {
	return takesServer(c.Privileged, c.Binds, c.CapAdd, c.Devices)
}
