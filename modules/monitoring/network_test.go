package monitoring

import (
	"context"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// testNetwork is a network of the test's own, as racksail dev gives the
// module one: names lead where it says, its addresses reach the test's
// servers, and it says which of them are public.
type testNetwork struct {
	names   map[string][]string
	servers map[string]string
	public  map[string]bool
	roots   *x509.CertPool
}

func (n testNetwork) LookupHost(_ context.Context, name string) ([]string, error) {
	if _, err := netip.ParseAddr(name); err == nil {
		return []string{name}, nil
	}
	if addrs, ok := n.names[name]; ok {
		return slices.Clone(addrs), nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

func (n testNetwork) Dial(ctx context.Context, network, address string, public bool) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addrs, err := n.LookupHost(ctx, host)
	if err != nil {
		return nil, err
	}
	if public && !n.public[addrs[0]] {
		return nil, ErrNotPublic
	}
	at, ok := n.servers[net.JoinHostPort(addrs[0], port)]
	if !ok {
		return nil, &net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, at)
}

func (n testNetwork) Public(_ context.Context, a netip.Addr) bool { return n.public[a.String()] }

func (n testNetwork) RootCAs() *x509.CertPool { return n.roots }

// Checks reach what they check through the module's network, which
// racksail dev points at its simulated server: names resolve as it says,
// connections go where it sends them, certificates are checked against
// its authorities, and it decides what an account's checks may reach.
func TestChecksGoThroughTheModulesNetwork(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	// The test server's certificate names example.com, whose address on
	// the internet serves another page.
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "Hello from "+r.Host)
	}))
	defer site.Close()
	mail, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mail.Close()
	go func() {
		for {
			conn, err := mail.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	roots := x509.NewCertPool()
	roots.AddCert(site.Certificate())
	e.m.UseNetwork(testNetwork{
		names: map[string][]string{
			"example.com":          {"192.0.2.10"},
			"mail.example.net":     {"192.0.2.25"},
			"intranet.example.net": {"10.0.0.5"},
		},
		servers: map[string]string{
			"192.0.2.10:443": strings.TrimPrefix(site.URL, "https://"),
			"192.0.2.25:25":  mail.Addr().String(),
			"10.0.0.5:22":    mail.Addr().String(),
		},
		public: map[string]bool{"192.0.2.10": true, "192.0.2.25": true},
		roots:  roots,
	})

	cases := []struct {
		name    string
		p       probe
		up      bool
		problem string
		want    string
		// hidden is what an account's check mustn't learn.
		hidden string
	}{
		{"a page", probe{Type: CheckHTTP, Target: "https://example.com/", Contains: "Hello from example.com"}, true, "", "200", ""},
		{"an account's page", probe{Type: CheckHTTP, Target: "https://example.com/", Public: true}, true, "", "200", ""},
		{"a port", probe{Type: CheckTCP, Target: "mail.example.net:25"}, true, "", "", ""},
		{"a closed port", probe{Type: CheckTCP, Target: "example.com:8443"}, false, ProblemRefused, "refused", ""},
		{"a name", probe{Type: CheckDNS, Target: "example.com", Expect: "192.0.2.10"}, true, "", "192.0.2.10", ""},
		{"a name that doesn't resolve", probe{Type: CheckDNS, Target: "nothing.example.net"}, false, ProblemUnresolved, "doesn't resolve", ""},
		{"a name an account may not learn", probe{Type: CheckDNS, Target: "intranet.example.net", Public: true}, false, ProblemNoPublic, "no public address", "10.0.0.5"},
		{"an address an account may not reach", probe{Type: CheckTCP, Target: "intranet.example.net:22", Public: true}, false, ProblemNotPublic, "isn't public", "10.0.0.5"},
		{"the server's own address", probe{Type: CheckTCP, Target: "intranet.example.net:22"}, true, "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.p.Timeout = 5 * time.Second
			res := e.m.runProbe(ctx, c.p)
			if res.Up != c.up || res.Problem != c.problem || !strings.Contains(res.Error+res.Detail, c.want) {
				t.Errorf("%+v", res)
			}
			if c.hidden != "" && strings.Contains(res.Error+res.Detail, c.hidden) {
				t.Errorf("an account's check learned %s: %+v", c.hidden, res)
			}
		})
	}
	// A TLS check's handshake trusts the network's authorities, and the
	// certificate it finds is described.
	res := e.m.runProbe(ctx, probe{Type: CheckTLS, Target: "example.com:443", Timeout: 5 * time.Second, CertDays: 7})
	if !res.Up || res.Certificate == nil || res.Certificate.Subject != "example.com" {
		t.Errorf("the certificate of example.com = %+v", res)
	}

	// Without a network of its own, the module's checks use the panel's.
	e.m.UseNetwork(nil)
	if _, ok := e.m.network().(panelNetwork); !ok {
		t.Errorf("the module's network = %T", e.m.network())
	}
}
