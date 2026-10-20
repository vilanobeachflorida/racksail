package vms

import (
	"strconv"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A machine that forwards the hub's or Incus's migration port would take
// the cluster's own traffic away from them.
func TestServerPortsHoldTheClustersOwn(t *testing.T) {
	ports := serverPorts()
	for _, key := range []string{
		"tcp/22", "tcp/8443",
		"tcp/" + strconv.Itoa(agent.DefaultHubPort),
		"tcp/" + strconv.Itoa(system.MigrationPort),
	} {
		if ports[key] == "" {
			t.Errorf("%s isn't held for the server", key)
		}
	}
}
