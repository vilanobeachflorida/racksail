package sim

import (
	"fmt"
	"sync"
	"testing"
)

// Machines on a network reach each other by address, machines on another
// network at the same addresses are apart from them, and a machine is on
// one network at a time, at one address.
func TestLANs(t *testing.T) {
	panel, db1 := New(Options{Hostname: "panel"}), New(Options{Hostname: "db1"})
	if panel.LAN() != nil {
		t.Fatal("a new machine is on a network")
	}
	lan := NewLAN()
	lan.Join("10.0.0.10", panel)
	lan.Join("10.0.0.13", db1)
	if panel.LAN() != lan || lan.At("10.0.0.13") != db1 || lan.AddressOf(panel) != "10.0.0.10" {
		t.Fatalf("on the network: %p at %q, 10.0.0.13 is %p", panel.LAN(), lan.AddressOf(panel), lan.At("10.0.0.13"))
	}
	if lan.At("10.0.0.99") != nil {
		t.Error("an address nobody has answers")
	}

	// Another network at the same addresses changes nothing on this one.
	other, otherDB := New(Options{Hostname: "panel"}), New(Options{Hostname: "db1"})
	apart := NewLAN()
	apart.Join("10.0.0.10", other)
	apart.Join("10.0.0.13", otherDB)
	if lan.At("10.0.0.13") != db1 || apart.At("10.0.0.13") != otherDB || lan.AddressOf(other) != "" {
		t.Error("two networks at the same addresses share machines")
	}

	// Joining again moves the machine: to another address, then off this
	// network onto the other.
	lan.Join("10.0.0.14", db1)
	if lan.At("10.0.0.13") != nil || lan.AddressOf(db1) != "10.0.0.14" {
		t.Errorf("after moving to 10.0.0.14: 10.0.0.13 is %p, db1 is at %q", lan.At("10.0.0.13"), lan.AddressOf(db1))
	}
	apart.Join("10.0.0.20", db1)
	if db1.LAN() != apart || lan.AddressOf(db1) != "" || lan.At("10.0.0.14") != nil || apart.AddressOf(db1) != "10.0.0.20" {
		t.Errorf("after moving to the other network: on %p, at %q there and %q here", db1.LAN(), apart.AddressOf(db1), lan.AddressOf(db1))
	}

	// A machine that takes an address another had leaves that one with
	// none.
	apart.Join("10.0.0.13", panel)
	if apart.At("10.0.0.13") != panel || apart.AddressOf(otherDB) != "" || otherDB.LAN() != apart {
		t.Errorf("after the panel took 10.0.0.13: it is %p, and the machine that had it is at %q", apart.At("10.0.0.13"), apart.AddressOf(otherDB))
	}
}

// Machines join and are looked up from many goroutines at once, as tests
// running in parallel do.
func TestLANsInParallel(t *testing.T) {
	lan := NewLAN()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, addr := New(Options{}), fmt.Sprintf("10.0.1.%d", i)
			lan.Join(addr, m)
			if lan.At(addr) != m || lan.AddressOf(m) != addr || m.LAN() != lan {
				t.Errorf("%s isn't where it joined", addr)
			}
		}()
	}
	wg.Wait()
}

// A machine that joins several networks at once ends up on one of them,
// the one it says it is on, and the others no longer have it.
func TestLANJoinsOfOneMachineAtOnce(t *testing.T) {
	for round := range 500 {
		m := New(Options{})
		lans := make([]*LAN, 8)
		for i := range lans {
			lans[i] = NewLAN()
		}
		var wg sync.WaitGroup
		for _, lan := range lans {
			wg.Add(1)
			go func() {
				defer wg.Done()
				lan.Join("10.0.0.13", m)
			}()
		}
		wg.Wait()
		for i, lan := range lans {
			if on := lan.AddressOf(m) != ""; on != (m.LAN() == lan) {
				t.Fatalf("round %d: network %d has the machine: %v, and it says it is on it: %v", round, i, on, m.LAN() == lan)
			}
		}
	}
}

// Every machine on a network reaches the same outside, which no machine on
// another network reaches and which has no address on the network.
func TestLANOutside(t *testing.T) {
	panel, db1 := New(Options{Hostname: "panel"}), New(Options{Hostname: "db1"})
	lan := NewLAN()
	lan.Join("10.0.0.10", panel)
	lan.Join("10.0.0.13", db1)
	outside := lan.Outside()
	if outside == nil || outside == panel || outside == db1 {
		t.Fatalf("the outside is %p, the panel %p and db1 %p", outside, panel, db1)
	}
	if panel.LAN().Outside() != outside || db1.LAN().Outside() != outside {
		t.Error("the machines on one network reach different outsides")
	}
	if lan.AddressOf(outside) != "" {
		t.Errorf("the outside is at %q on the network", lan.AddressOf(outside))
	}
	if NewLAN().Outside() == outside {
		t.Error("two networks share their outside")
	}
}
