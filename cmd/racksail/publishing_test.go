package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// publishedApp is the web interface of an app on racksail dev's simulated
// server, which says who the edge said signed in.
const publishedApp = "publishing-test-app.service"

func init() {
	sim.RegisterService(publishedApp, "tcp", "127.0.0.1:8095", func(_ *sim.Machine, w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "user="+r.Header.Get("Remote-User")+" groups="+r.Header.Get("Remote-Groups")+" cookie="+r.Header.Get("Cookie"))
	})
}

// The core provides publishing through the edge whichever modules are on:
// in racksail dev, an app's web interface published with the panel's
// sign-in in front goes through the edge, which asks the panel about every
// request; a browser without a sign-in goes to the panel and comes back
// with a code, and the app sees who signed in, never the sign-in's cookie.
// A service's certificate names all its hosts and lands where the service
// reads it.
func TestTheCorePublishesThroughTheEdge(t *testing.T) {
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
	caps := d.core.services.Capabilities
	edges, err := capabilities.Edge.Get(caps)
	if err != nil {
		t.Fatalf("no module is on, and the core publishes all the same: %v", err)
	}
	certs, err := capabilities.Certificates.Get(caps)
	if err != nil {
		t.Fatal(err)
	}

	dev, err := d.core.identity.Developer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	apiServer, err := d.core.apiServer(identity.DevAuthenticator{Service: d.core.identity, User: dev}, true)
	if err != nil {
		t.Fatal(err)
	}
	panel := httptest.NewServer(d.core.handler(apiServer))
	defer panel.Close()
	defer apiServer.Close()
	d.core.publishing.UsePanel(edge.Upstream{Network: "tcp", Address: strings.TrimPrefix(panel.URL, "http://")}, panel.URL)
	// The app runs on the simulated server, where the edge reaches it.
	units := d.machine.Backend().Units
	if err := units.WriteUnit(ctx, publishedApp, []byte("[Unit]\nDescription=The app\n[Service]\nExecStart=/usr/bin/true\n")); err != nil {
		t.Fatal(err)
	}
	if err := units.Start(ctx, publishedApp); err != nil {
		t.Fatal(err)
	}

	// What the panel's code asks for goes through the pipeline as an app's
	// module's hook would contribute it.
	submit := func(changes []changeset.Change) {
		t.Helper()
		admin := &auth.Actor{Type: auth.ActorUser, ID: dev, Name: "developer", Source: auth.SourceUI, Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
		cs, err := d.core.services.Pipeline.Submit(ctx, changeset.Request{Actor: admin, Changes: changes})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.core.queue.Wait(ctx, cs.Job); err != nil {
			t.Fatal(err)
		}
		if final, _ := d.core.services.Pipeline.Get(ctx, cs.ID); final.State != changeset.StateApplied {
			t.Fatalf("the change set ended %s: %s", final.State, final.Error)
		}
	}
	owner := capabilities.Owner{ID: store.NewID("app"), Kind: "containers.app", Scope: store.ServerScope()}
	plan, err := edges.Publish(ctx, d.core.services.Store, capabilities.PublishRequest{Owner: owner, Publications: []capabilities.EdgePublication{{
		Name: "web", Host: "media.localhost", Access: capabilities.EdgePanel,
		Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: "127.0.0.1:8095"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	submit(plan.Changes)
	for deadline := time.Now().Add(15 * time.Second); !d.edge.Running(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the edge never started: %+v", d.edge.Health())
		}
	}

	_, httpsAddr := d.edge.Addrs()
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar, Timeout: 30 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var dialer net.Dialer
			if strings.HasSuffix(strings.Split(addr, ":")[0], ".localhost") {
				addr = httpsAddr
			}
			return dialer.DialContext(ctx, network, addr)
		},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
	resp, err := browser.Get("https://media.localhost/library?sort=new")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(string(body), "user=developer groups=admin") || strings.Contains(string(body), publishing.CookieName) {
		t.Fatalf("through the edge = %d %q", resp.StatusCode, body)
	}
	if resp.Request.URL.String() != "https://media.localhost/library?sort=new" {
		t.Errorf("the browser ended at %s", resp.Request.URL)
	}
	// Signed in, the next request goes straight through.
	resp, err = browser.Get("https://media.localhost/another")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Request.URL.Path != "/another" {
		t.Errorf("signed in = %d at %s", resp.StatusCode, resp.Request.URL)
	}

	// A certificate for a service: the edge gets one for all its hosts,
	// which the reconciler installs on the server.
	cp, err := certs.Request(ctx, d.core.services.Store, capabilities.CertificateRequest{
		Owner: owner, Name: "media-mail", Hosts: []string{"mail.media.localhost", "imap.media.localhost"},
	})
	if err != nil {
		t.Fatal(err)
	}
	submit(cp.Changes)
	id := cp.Changes[0].ID
	var installed agent.CertificateList
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if err := d.core.runner.Reconcile(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
		installed, err = agent.ListCertificates.Call(ctx, d.core.agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if hasCertificate(installed, "media-mail") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the certificate was never installed: %+v", installed)
		}
	}
	for _, c := range installed.Certificates {
		if c.Name == "media-mail" {
			names := slices.Clone(c.DNSNames)
			slices.Sort(names)
			if !slices.Equal(names, []string{"imap.media.localhost", "mail.media.localhost"}) {
				t.Errorf("the installed certificate is for %v", names)
			}
		}
	}
	list, err := certs.Certificates(ctx, d.core.services.Store, owner.ID)
	if err != nil || len(list) != 1 || list[0].NotAfter.IsZero() || list[0].Chain != "/etc/racksail/certs/media-mail/fullchain.pem" {
		t.Errorf("certificates = %+v, %v", list, err)
	}
	exported, err := d.edge.RouteCertificate(ctx, id, "certificate")
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode([]byte(exported.Certificate))
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !leaf.NotAfter.Equal(list[0].NotAfter) {
		t.Errorf("the edge's certificate = %v, %v", leaf.NotAfter, err)
	}
}

func hasCertificate(list agent.CertificateList, name string) bool {
	for _, c := range list.Certificates {
		if c.Name == name {
			return true
		}
	}
	return false
}

// A browser at an app that has a port of the server signs in to the panel
// where it is: on the panel's own port at the same name or address, or at
// the one address the panel listens on.
func TestPanelAt(t *testing.T) {
	for _, c := range []struct{ listen, hostname, host, want string }{
		{"[::]:8443", "", "nas", "https://nas:8443"},
		{"0.0.0.0:8443", "", "192.0.2.10", "https://192.0.2.10:8443"},
		{":8443", "panel.example.com", "2001:db8::10", "https://[2001:db8::10]:8443"},
		{"192.0.2.10:8443", "", "nas", "https://192.0.2.10:8443"},
		{"192.0.2.10:8443", "", "192.0.2.10", "https://192.0.2.10:8443"},
		{"127.0.0.1:8443", "panel.example.com", "panel.example.com", "https://panel.example.com"},
		{"[::]:8443", "", "", ""},
		{"nonsense", "", "nas", ""},
	} {
		cfg := config.Default()
		cfg.Panel.Listen, cfg.Panel.Hostname = c.listen, c.hostname
		if got := panelAt(cfg, c.host); got != c.want {
			t.Errorf("listening on %s, called %q, from %s: %q, want %q", c.listen, c.hostname, c.host, got, c.want)
		}
	}
	cfg := config.Default()
	cfg.Panel.Listen, cfg.Panel.Insecure = "[::]:8080", true
	if got := panelAt(cfg, "nas"); got != "http://nas:8080" {
		t.Errorf("over plain HTTP: %q", got)
	}
}

// A port something listens on, on any of the server's addresses, isn't
// free for the edge.
func TestPortFree(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if portFree("127.0.0.1:443", port) {
		t.Error("a port with a listener is free")
	}
	ln.Close()
	if !portFree("127.0.0.1:443", port) {
		t.Error("the port isn't free once nothing listens")
	}
}
