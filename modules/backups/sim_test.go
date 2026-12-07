package backups

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The repositories a simulated server reaches over the network are kept
// where every server on its network reaches them, apart from those of
// other networks, and on its own disk while it is on none.
func TestSimulatedRemotesFollowTheNetwork(t *testing.T) {
	lone := newMachine()
	if simNetworkOf(lone) != lone {
		t.Error("a server on no network keeps its remote repositories off its own disk")
	}
	panel, web2 := newMachine(), newMachine()
	lan := sim.NewLAN()
	lan.Join("10.0.0.1", panel)
	lan.Join("10.0.0.2", web2)
	shared := simNetworkOf(panel)
	if shared == panel || shared == web2 || simNetworkOf(web2) != shared {
		t.Errorf("the servers of one network keep their remote repositories apart: %p and %p", shared, simNetworkOf(web2))
	}
	apart := sim.NewLAN()
	apart.Join("10.0.0.2", web2)
	if got := simNetworkOf(web2); got == shared || got != apart.Outside() {
		t.Error("a server moved to another network still reaches the first one's remote repositories")
	}
	if simNetworkOf(panel) != shared {
		t.Error("the server left behind lost its network's remote repositories")
	}
}
