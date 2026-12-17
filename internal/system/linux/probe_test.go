package linux

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestParseNetworkctl(t *testing.T) {
	out := []byte(`{"Interfaces":[{"Index":1,"Name":"lo","AdministrativeState":"unmanaged"},` +
		`{"Index":2,"Name":"enp1s0","AdministrativeState":"configured","NetworkFile":"/etc/systemd/network/50-racksail-enp1s0.network",` +
		`"DHCPv4Client":{"ClientIdentifier":[255,13,150,143,105,0,2,0,0,171,17,53,3,36,193,169,69,82,64]}},` +
		`{"Index":3,"Name":"enp2s0","AdministrativeState":"configured","DHCPv4Client":{"ClientIdentifier":[1,82,84,0,18,52,86]}},` +
		`{"Index":4,"Name":"docker0","AdministrativeState":"unmanaged","DHCPv4Client":null}]}`)
	links := parseNetworkctl(out)
	if links["enp1s0"].NetworkFile != "/etc/systemd/network/50-racksail-enp1s0.network" || links["lo"].SetupState != "unmanaged" || len(links) != 4 {
		t.Errorf("links = %+v", links)
	}
	// The number is only in an identifier made of one, not in one that is
	// the card's address.
	for name, want := range map[string]uint32{"enp1s0": 227970921, "enp2s0": 0, "docker0": 0, "lo": 0} {
		if got := links[name].iaid(); got != want {
			t.Errorf("%s's number = %d, want %d", name, got, want)
		}
	}
	if links := parseNetworkctl([]byte("networkd isn't running")); links != nil {
		t.Errorf("output that isn't JSON = %+v", links)
	}
}

func TestNetworkInterfacesSayWhatConfiguresThem(t *testing.T) {
	ctx := context.Background()
	b, _, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		switch {
		case cmd.Path == progNetworkctl:
			return system.Output{Stdout: []byte(`{"Interfaces":[{"Name":"enp1s0","AdministrativeState":"configured","NetworkFile":"/etc/systemd/network/10-netplan-enp1s0.network","DHCPv4Client":{"ClientIdentifier":[255,0,0,1,2,0,2]}}]}`)}, nil
		case cmd.Path == progIP:
			return system.Output{Stdout: []byte(`[{"ifindex":2,"ifname":"enp1s0","flags":["UP","LOWER_UP"],"mtu":1500,"link_type":"ether","address":"52:54:00:12:34:56","addr_info":[]}]`)}, nil
		}
		return system.Output{}, nil
	})
	ifaces, err := b.Network.Interfaces(ctx)
	if err != nil || len(ifaces) != 1 || ifaces[0].NetworkFile != "/etc/systemd/network/10-netplan-enp1s0.network" || ifaces[0].SetupState != "configured" || ifaces[0].IAID != 258 {
		t.Errorf("interfaces = %+v, %v", ifaces, err)
	}
}

// fakeConn is a connection that sends a greeting.
type fakeConn struct {
	net.Conn
	greeting *strings.Reader
}

func (c fakeConn) Read(p []byte) (int, error)         { return c.greeting.Read(p) }
func (c fakeConn) Close() error                       { return nil }
func (c fakeConn) RemoteAddr() net.Addr               { return &net.TCPAddr{IP: net.ParseIP("192.0.2.25"), Port: 25} }
func (c fakeConn) SetReadDeadline(t time.Time) error  { return nil }
func (c fakeConn) SetWriteDeadline(t time.Time) error { return nil }

func TestProbeDial(t *testing.T) {
	ctx := context.Background()
	p := newProbe(nil)
	var from *net.TCPAddr
	p.dial = func(ctx context.Context, local *net.TCPAddr, address string) (net.Conn, error) {
		from = local
		if address == "192.0.2.26:25" {
			return nil, errors.New("dial tcp 192.0.2.26:25: i/o timeout")
		}
		return fakeConn{greeting: strings.NewReader("220 mx.example ESMTP\x07 ready\r\nmore\r\n")}, nil
	}
	res, err := p.Dial(ctx, system.DialRequest{Address: "192.0.2.25:25", Source: netip.MustParseAddr("203.0.113.10")})
	if err != nil || !res.Connected || res.Greeting != "220 mx.example ESMTP ready" || res.Remote != "192.0.2.25:25" {
		t.Errorf("dial = %+v, %v", res, err)
	}
	if from == nil || from.IP.String() != "203.0.113.10" {
		t.Errorf("connected from %v", from)
	}
	res, err = p.Dial(ctx, system.DialRequest{Address: "192.0.2.26:25"})
	if err != nil || res.Connected || !strings.Contains(res.Error, "timeout") {
		t.Errorf("a blocked port = %+v, %v", res, err)
	}
	for _, bad := range []system.DialRequest{{Address: "192.0.2.25"}, {Address: "192.0.2.25:0"}, {Address: "bad host:25"}, {Address: "192.0.2.25:25", Timeout: time.Hour}} {
		if _, err := p.Dial(ctx, bad); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("Dial(%+v) = %v", bad, err)
		}
	}
	if _, err := p.LookupIP(ctx, "-bad-"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a bad name: %v", err)
	}
	if !errors.Is(dnsNotFound(&net.DNSError{Err: "no such host", IsNotFound: true}, "x"), system.ErrNotFound) {
		t.Error("a name that doesn't exist isn't ErrNotFound")
	}
}
