package setupapi

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// SetupPort is a port the internet reaches the server on.
type SetupPort struct {
	Port     int    `json:"port" minimum:"1" maximum:"65535" doc:"The port" example:"443"`
	Protocol string `json:"protocol" enum:"tcp,udp" doc:"tcp or udp"`
	For      string `json:"for" doc:"What serves it: the panel, a module that is on, or the edge, which publishes the web interfaces of modules" example:"Web hosting"`
}

// panelName is what the panel's port is for.
const panelName = "The panel"

// forwarded lists the ports a router in front of the server forwards to
// it, as the firewall opens them: the panel's, those of the modules meant
// to be on, and those the edge keeps open whichever modules are, sorted
// by port. The network module's own SSH port is left out: reaching SSH
// from the internet is a choice to make, not something the server needs.
func (e *extension) forwarded(ctx context.Context) []SetupPort {
	seen := map[string]bool{}
	var out []SetupPort
	add := func(port int, protocol, by string) {
		key := fmt.Sprintf("%s/%d", protocol, port)
		if port < 1 || port > 65535 || (protocol != "tcp" && protocol != "udp") || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, SetupPort{Port: port, Protocol: protocol, For: by})
	}
	add(listenPort(e.svc.Config.Panel.Listen), "tcp", panelName)
	if mgr := e.svc.Modules; mgr != nil {
		for _, mod := range mgr.Registry().All() {
			man := mod.Manifest()
			if man == nil || man.ID == "network" || !mgr.Enabled(man.ID) {
				continue
			}
			for _, p := range man.Ports {
				add(p.Port, p.Protocol, man.Name)
			}
		}
	}
	if keeper, ok := e.svc.Publishing.(modules.PortKeeper); ok && e.svc.Store != nil {
		kept, err := keeper.KeptPorts(ctx, e.svc.Store)
		if err != nil {
			e.warn("listing the ports the edge keeps open", "error", err)
		}
		for _, name := range slices.Sorted(maps.Keys(kept)) {
			protocol, port, ok := strings.Cut(name, "/")
			if n, err := strconv.Atoi(port); ok && err == nil {
				add(n, protocol, kept[name])
			}
		}
	}
	slices.SortStableFunc(out, func(a, b SetupPort) int {
		return cmp.Or(cmp.Compare(a.Port, b.Port), cmp.Compare(a.Protocol, b.Protocol))
	})
	return out
}

// listenPort reads the port of where the panel listens, 8443 when it
// can't be read, as the firewall does.
func listenPort(listen string) int {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return 8443
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return 8443
	}
	return n
}
