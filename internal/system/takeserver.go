package system

import (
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

// takesServer says what a container of the server's own engine was given
// that could take the server over, "" when nothing: every privilege, an
// engine's socket, through which it could start any container, or a
// capability that gives as much as running privileged does.
func takesServer(privileged bool, binds, capAdd []string) string {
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
	return takesServer(s.Privileged, binds, s.CapAdd)
}

// TakesServer says what the container was given that could take the
// server over on the server's own engine, "" when nothing.
func (c ContainerInfo) TakesServer() string {
	return takesServer(c.Privileged, c.Binds, c.CapAdd)
}
