package sim

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The simulated registry's images run nothing, except traefik/whoami, the
// small image people try publishing apps with: it answers with what it
// got, as the real one does, so an app published through the edge shows
// the request that reached it.
func init() {
	RegisterImage("docker.io/traefik/whoami", Image{Ports: whoamiPorts, Serve: whoami})
}

// whoamiPorts is where whoami listens: port 80, or what its --port flag or
// WHOAMI_PORT_NUMBER says.
func whoamiPorts(spec system.ContainerSpec) []uint16 {
	port := whoamiSetting(spec, "port", "WHOAMI_PORT_NUMBER")
	if port == "" {
		return []uint16{80}
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil
	}
	return []uint16{uint16(n)}
}

// whoamiSetting reads one of whoami's settings: its flag, given as -name
// or --name with the value after it or after =, or else its variable.
func whoamiSetting(spec system.ContainerSpec, flag, env string) string {
	args := spec.Command
	for i, a := range args {
		for _, prefix := range []string{"-" + flag, "--" + flag} {
			if v, ok := strings.CutPrefix(a, prefix+"="); ok {
				return v
			}
			if a == prefix && i+1 < len(args) {
				return args[i+1]
			}
		}
	}
	for _, kv := range spec.Env {
		if v, ok := strings.CutPrefix(kv, env+"="); ok {
			return v
		}
	}
	return ""
}

func whoami(m *Machine, c Container, w http.ResponseWriter, r *http.Request) {
	name := whoamiSetting(c.Spec, "name", "WHOAMI_NAME")
	switch r.URL.Path {
	case "/health":
		w.WriteHeader(http.StatusOK)
	case "/bench":
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "1")
	case "/api":
		ips := make([]string, len(c.Addresses))
		for i, a := range c.Addresses {
			ips[i] = a.String()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"hostname": c.Hostname, "ip": ips, "headers": r.Header, "url": r.URL.RequestURI(),
			"host": r.Host, "method": r.Method, "name": name, "remoteAddr": r.RemoteAddr,
		})
	default:
		fmt.Fprintln(w, "Hostname:", c.Hostname)
		if name != "" {
			fmt.Fprintln(w, "Name:", name)
		}
		for _, a := range c.Addresses {
			fmt.Fprintln(w, "IP:", a)
		}
		fmt.Fprintln(w, "RemoteAddr:", r.RemoteAddr)
		_ = r.Write(w)
	}
}
