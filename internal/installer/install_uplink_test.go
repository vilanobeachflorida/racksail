package installer

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestPinUplink(t *testing.T) {
	ifaces := []system.Interface{
		{Name: "lo", Type: "loopback"},
		{Name: "eno1", Type: "ether", MAC: "52:54:00:AA:00:01"},
		{Name: "eno2", Type: "ether", MAC: "52:54:00:AA:00:02", Carrier: true},
	}
	static := func() *Answers {
		return &Answers{Network: Network{Mode: "static", Address: "203.0.113.10/24", Gateway: "203.0.113.1"}}
	}

	a := static()
	if err := PinUplink(a, ifaces); err != nil || a.Network.Interface != "52:54:00:aa:00:02" {
		t.Errorf("static: interface %q, err %v; want the port with a carrier", a.Network.Interface, err)
	}
	a = static()
	if err := PinUplink(a, ifaces[:2]); err != nil || a.Network.Interface != "52:54:00:aa:00:01" {
		t.Errorf("no carrier: interface %q, err %v; want the first port", a.Network.Interface, err)
	}
	a = static()
	a.Network.Interface = "eno1"
	if err := PinUplink(a, ifaces); err != nil || a.Network.Interface != "eno1" {
		t.Errorf("a named port was replaced with %q", a.Network.Interface)
	}
	a = &Answers{Network: Network{Mode: "dhcp"}}
	if err := PinUplink(a, ifaces); err != nil || a.Network.Interface != "" {
		t.Errorf("dhcp without a VLAN was pinned to %q", a.Network.Interface)
	}
	a = static()
	if err := PinUplink(a, ifaces[:1]); err == nil {
		t.Error("no Ethernet port: no error")
	}
	files, err := func() (map[string][]byte, error) {
		a := static()
		if err := PinUplink(a, ifaces); err != nil {
			return nil, err
		}
		return a.Network.Render()
	}()
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if strings.Contains(string(body), "Name=e*") {
			t.Errorf("%s still matches every port:\n%s", name, body)
		}
	}
}

func TestUplinkFilesAreTheInstallers(t *testing.T) {
	files, err := Network{Mode: "static", Interface: "eno1", Address: "203.0.113.10/24", Gateway: "203.0.113.1", VLAN: 20}.Render()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 {
		t.Fatalf("files = %d", len(files))
	}
	for name, body := range files {
		// The network module replaces every 50-racksail-* file with its
		// own, so the installer's live beside them.
		if !strings.HasPrefix(name, agent.UplinkPrefix) {
			t.Errorf("%s isn't named after %s", name, agent.UplinkPrefix)
		}
		if !strings.HasPrefix(string(body), "# Written by the Racksail installer.") {
			t.Errorf("%s:\n%s", name, body)
		}
		if err := (agent.UplinkInput{Files: map[string]string{name: string(body)}}).Validate(); err != nil {
			t.Errorf("the console couldn't apply %s again: %v", name, err)
		}
	}
}
