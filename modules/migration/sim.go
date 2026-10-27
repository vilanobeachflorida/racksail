package migration

import (
	"net/netip"

	"github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	"github.com/vilanobeachflorida/racksail/modules/migration/generic"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// A simulated server has no network, so racksail dev reaches two
// simulated servers to migrate from, which test/fixtures/migration keeps:
// a CWP server at 192.0.2.10 and a plain Debian web server at 192.0.2.20,
// both addresses for documentation, which no real server has. Root's
// password of each is in its source.json.
var (
	// DemoCWP is the simulated CWP server's address.
	DemoCWP = netip.MustParseAddr("192.0.2.10")
	// DemoSSH is the simulated plain server's address.
	DemoSSH = netip.MustParseAddr("192.0.2.20")
)

func init() {
	if src, _, err := remote.LoadSimSource(fixtures.CWP(), cwp.Queries); err == nil {
		remote.SimulateSource(DemoCWP, src)
	}
	if src, _, err := remote.LoadSimSource(fixtures.Generic(), generic.Queries); err == nil {
		remote.SimulateSource(DemoSSH, src)
	}
}
