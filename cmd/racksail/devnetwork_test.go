package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/monitoring"
)

// In racksail dev, monitoring's checks reach the simulated server and the
// edge in this process, never the developer's own network: names resolve
// as the simulated server resolves them, the loopback and its own
// addresses reach what it runs and what the panel's process listens on,
// and no other address answers.
func TestDevChecksReachTheSimulatedServer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	n := d.network
	backend := d.machine.Backend()

	// Sites' temporary addresses are made under the server's name, which
	// is the one it was made with until /etc/hosts says otherwise: they
	// lead to the server's own addresses.
	for _, name := range []string{"racksail-dev.racksail.test", "icsite-icacct.racksail-dev.racksail.test."} {
		if got, err := n.LookupHost(ctx, name); err != nil || !slices.Equal(got, []string{"203.0.113.10", "2001:db8::10"}) {
			t.Errorf("%s resolves to %v, %v", name, got, err)
		}
	}

	// The simulated server's /etc/hosts comes first, then localhost's
	// names, sslip.io's, the server's name and those under it, and the
	// simulated world's DNS, which knows no other name.
	hosts := "127.0.0.1\tlocalhost\n203.0.113.10\tracksail-dev.example.net racksail-dev\n::1\tlocalhost ip6-localhost\n"
	if err := backend.Files.WriteFile(ctx, system.HostsFile, []byte(hosts), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{
		"racksail-dev":                       {"203.0.113.10"},
		"localhost":                          {"127.0.0.1", "::1"},
		"demo.localhost.":                    {"127.0.0.1", "::1"},
		"blog-acme.203-0-113-10.sslip.io":    {"203.0.113.10"},
		"blog-acme.2001-db8--10.sslip.io":    {"2001:db8::10"},
		"www.203.0.113.10.sslip.io":          {"203.0.113.10"},
		"192.0.2.80":                         {"192.0.2.80"},
		"racksail-dev.example.net":           {"203.0.113.10"},
		"blog-acme.racksail-dev.example.net": {"203.0.113.10", "2001:db8::10"},
	} {
		if got, err := n.LookupHost(ctx, name); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s resolves to %v, %v, not %v", name, got, err, want)
		}
	}
	for _, name := range []string{"nowhere.example.com", "blog.racksail-dev.racksail.test", "notracksail-dev.example.net"} {
		var dnsErr *net.DNSError
		if got, err := n.LookupHost(ctx, name); !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
			t.Errorf("%s, which nobody serves, resolves to %v, %v", name, got, err)
		}
	}

	// The simulated server's own addresses stand for public ones; its
	// loopback and the networks behind it aren't public.
	for addr, want := range map[string]bool{"203.0.113.10": true, "2001:db8::10": true, "1.1.1.1": true, "127.0.0.1": false, "10.0.0.5": false, "192.0.2.80": false} {
		if got := n.Public(ctx, netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s is public: %v", addr, got)
		}
	}

	// Postfix answers on the simulated server while it runs, as the mail
	// module's check of 127.0.0.1:25 expects.
	unit := []byte("[Unit]\nDescription=Postfix\n[Service]\nExecStart=/usr/sbin/postfix start-fg\n")
	if err := backend.Units.WriteUnit(ctx, "postfix.service", unit); err != nil {
		t.Fatal(err)
	}
	if err := backend.Units.Start(ctx, "postfix.service"); err != nil {
		t.Fatal(err)
	}
	greeting := func(address string, public bool) (string, error) {
		conn, err := n.Dial(ctx, "tcp", address, public)
		if err != nil {
			return "", err
		}
		defer conn.Close()
		if got := conn.RemoteAddr().String(); got != "127.0.0.1:25" && got != "203.0.113.10:25" {
			t.Errorf("a connection to %s reached %s", address, got)
		}
		return bufio.NewReader(conn).ReadString('\n')
	}
	for _, c := range []struct {
		address string
		public  bool
	}{{"127.0.0.1:25", false}, {"localhost:25", false}, {"blog-acme.203-0-113-10.sslip.io:25", true}} {
		if got, err := greeting(c.address, c.public); err != nil || got != "220 racksail-dev ESMTP\r\n" {
			t.Errorf("%s greets with %q, %v", c.address, got, err)
		}
	}
	for _, c := range []struct {
		address string
		public  bool
		want    error
	}{
		{"localhost:25", true, monitoring.ErrNotPublic},
		{"127.0.0.1:2525", false, syscall.ECONNREFUSED},
		{"192.0.2.80:25", false, syscall.EHOSTUNREACH},
	} {
		if _, err := greeting(c.address, c.public); !errors.Is(err, c.want) {
			t.Errorf("%s answers %v, not %v", c.address, err, c.want)
		}
	}
	if err := backend.Units.Stop(ctx, "postfix.service"); err != nil {
		t.Fatal(err)
	}
	if _, err := greeting("127.0.0.1:25", false); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("with Postfix stopped, port 25 answers %v", err)
	}

	// A site's page is served by the edge here, on the server's web ports
	// and on the edge's own address, with a certificate from the local CA
	// the network trusts, at its temporary address under the server's name
	// too.
	root := "/srv/racksail/accounts/demo/sites/www"
	steps := []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: root, Mode: 0o755, Parents: true}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: root + "/index.html", Content: []byte("checked"), Mode: 0o644}),
	}
	if _, err := agent.Execute(ctx, d.core.agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := d.machine.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := d.core.services.Edge.SetRoutes(ctx, store.NewID("site"), []edge.Route{{
		ID: "main", Hosts: []string{"demo.localhost", "demo-acme.racksail-dev.example.net"},
		Handler: edge.Handler{Type: edge.HandleStatic, Root: root},
	}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for !d.edge.Running() {
		if time.Now().After(deadline) {
			t.Fatalf("the edge never started: %+v", d.edge.Health())
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, httpsAddr := d.edge.Addrs()
	_, httpsPort, _ := net.SplitHostPort(httpsAddr)
	// get fetches a page as monitoring's checks do.
	get := func(url string) (string, error) {
		client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				return n.Dial(ctx, network, address, false)
			},
			TLSClientConfig:   &tls.Config{RootCAs: n.RootCAs(), MinVersion: tls.VersionTLS12},
			DisableKeepAlives: true,
		}}
		resp, err := client.Get(url)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			return string(body), errors.New(resp.Status)
		}
		return string(body), err
	}
	for _, url := range []string{"https://demo.localhost/", "https://demo.localhost:" + httpsPort + "/", "https://demo-acme.racksail-dev.example.net/"} {
		// The edge makes its local CA once it serves a name of its own.
		var body string
		for body, err = get(url); err != nil && time.Now().Before(deadline); body, err = get(url) {
			time.Sleep(50 * time.Millisecond)
		}
		if err != nil || body != "checked" {
			t.Errorf("%s = %q, %v", url, body, err)
		}
	}
}
