package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// testCluster is a panel CA with credentials for the panel and agents.
type testCluster struct {
	ca    *CA
	panel Credentials
}

func newTestCluster(t *testing.T) testCluster {
	t.Helper()
	ca, _, err := NewCA("Racksail test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return testCluster{ca: ca, panel: issue(t, ca, Identity{Role: RolePanel})}
}

func issue(t *testing.T, ca *CA, id Identity) Credentials {
	t.Helper()
	keyPEM, csrPEM, err := NewKeyAndCSR(id.String())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.SignCSR(csrPEM, id, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return Credentials{CertPEM: cert, KeyPEM: keyPEM, CAPEM: ca.CertPEM()}
}

func TestCertificateAuthority(t *testing.T) {
	c := newTestCluster(t)
	agentCreds := issue(t, c.ca, Identity{Role: RoleAgent, Server: "web-1"})
	id, err := agentCreds.Identity()
	if err != nil || id != (Identity{Role: RoleAgent, Server: "web-1"}) || id.String() != "racksail://agent/web-1" {
		t.Fatalf("identity = %+v, %v", id, err)
	}
	cert, _ := agentCreds.TLSCertificate()
	if got, err := c.ca.Verify(cert.Leaf, time.Now()); err != nil || got != id {
		t.Errorf("verify = %+v, %v", got, err)
	}
	if _, err := c.ca.Verify(cert.Leaf, time.Now().Add(2*CertValidity)); err == nil {
		t.Error("an expired certificate must not verify")
	}
	other, _, _ := NewCA("Someone else", time.Now())
	if _, err := other.Verify(cert.Leaf, time.Now()); err == nil {
		t.Error("a certificate from another CA must not verify")
	}
	if agentCreds.NeedsRenewal(time.Now()) || !agentCreds.NeedsRenewal(time.Now().Add(CertValidity-RenewBefore+time.Hour)) {
		t.Error("renewal is due in the last month only")
	}
	for _, bad := range []Identity{{Role: RoleAgent}, {Role: RoleAgent, Server: "Web 1"}, {Role: RolePanel, Server: "x"}, {Role: "root"}} {
		if _, err := c.ca.Issue(bad, cert.Leaf.PublicKey, time.Now()); err == nil {
			t.Errorf("identity %+v must be refused", bad)
		}
	}
	// The panel decides the identity, whatever the request asks for.
	_, csrPEM, _ := NewKeyAndCSR("racksail://panel")
	issued, err := c.ca.SignCSR(csrPEM, Identity{Role: RoleAgent, Server: "web-2"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(issued)
	parsed, _ := x509.ParseCertificate(block.Bytes)
	if id, _ := IdentityOf(parsed); id.Server != "web-2" {
		t.Errorf("issued identity = %+v", id)
	}
	if _, err := c.ca.SignCSR([]byte("not a request"), id, time.Now()); err == nil {
		t.Error("garbage must not be signed")
	}
	// A CA survives being written out and read back.
	ca2, key2, _ := NewCA("Round trip", time.Now())
	if _, err := LoadCA(ca2.CertPEM(), key2); err != nil {
		t.Errorf("LoadCA: %v", err)
	}
	if _, err := LoadCA(c.ca.CertPEM(), key2); err == nil {
		t.Error("a certificate with another CA's key must not load")
	}
}

// serveTLS runs an agent with mutual TLS on a loopback port.
// serveTLSWith serves with a runtime on the given clock, or the real one
// when it is nil.
func serveTLSWith(t *testing.T, creds Credentials, clock func() time.Time) (addr string, srv *Server) {
	t.Helper()
	m := sim.New(sim.Options{Hostname: "remote"})
	b := m.Backend()
	srv = NewServerWith(ServerOptions{Backend: b, Runtime: NewRuntime(b, RuntimeOptions{Clock: clock}), Version: "test"})
	cfg, err := ServerTLSConfig(creds)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.ServeTLS(ctx, ln, cfg) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return ln.Addr().String(), srv
}

// tlsClient calls the agent of server at addr with mutual TLS, as a panel
// holding creds would call an agent's --listen-tls address.
func tlsClient(t *testing.T, creds Credentials, server, addr string) *HTTPClient {
	t.Helper()
	cert, err := creds.TLSCertificate()
	if err != nil {
		t.Fatal(err)
	}
	pool, err := creds.Pool()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		// The identity in the certificate is checked instead of a host
		// name, so the agent can be reached at any address.
		InsecureSkipVerify: true,
		VerifyConnection:   verifyPeer(pool, RoleAgent, server),
		NextProtos:         []string{"http/1.1"},
	}
	return NewHTTPClient("https://"+addr, &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}, Timeout: 10 * time.Second})
}

func TestMutualTLS(t *testing.T) {
	ctx := context.Background()
	c := newTestCluster(t)
	agentCreds := issue(t, c.ca, Identity{Role: RoleAgent, Server: "web-1"})
	// Each refusal is recorded when they're far enough apart.
	var clockMu sync.Mutex
	now := time.Now()
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		now = now.Add(time.Minute)
		return now
	}
	addr, srv := serveTLSWith(t, agentCreds, clock)

	panel := tlsClient(t, c.panel, "web-1", addr)
	facts, err := GetFacts.Call(ctx, panel, Empty{}, CallOptions{})
	if err != nil || facts.Hostname != "remote" {
		t.Fatalf("facts = %+v, %v", facts, err)
	}
	records, _ := srv.Runtime().Audit().Recent(AuditFilter{Op: "GetFacts"})
	if len(records) != 1 || records[0].Caller != "racksail://panel" {
		t.Errorf("the audit trail should name the remote panel: %+v", records)
	}

	// The panel refuses an agent with another server's certificate.
	wrongServer := tlsClient(t, c.panel, "web-2", addr)
	if _, err := wrongServer.Health(ctx); !errors.Is(err, ErrUnreachable) {
		t.Errorf("calling web-2 at web-1's address: %v", err)
	}
	// The agent refuses other agents, and certificates of other CAs.
	peer := issue(t, c.ca, Identity{Role: RoleAgent, Server: "web-3"})
	if _, err := tlsClient(t, peer, "web-1", addr).Health(ctx); err == nil {
		t.Error("an agent's certificate must not call another agent")
	}
	foreignCA, _, _ := NewCA("Foreign", time.Now())
	foreign := issue(t, foreignCA, Identity{Role: RolePanel})
	foreign.CAPEM = c.ca.CertPEM()
	if _, err := tlsClient(t, foreign, "web-1", addr).Health(ctx); err == nil {
		t.Error("a panel certificate from another CA must be refused")
	}
	// No certificate at all.
	plain := NewHTTPClient("https://"+addr, &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}})
	if _, err := plain.Health(ctx); err == nil {
		t.Error("a client without a certificate must be refused")
	}
	// Every peer refused during the handshake is in the audit trail.
	callers := map[string]bool{}
	deadline := time.Now().Add(5 * time.Second)
	for len(callers) < 3 && time.Now().Before(deadline) {
		records, _ := srv.Runtime().Audit().Recent(AuditFilter{Op: "connect"})
		for _, r := range records {
			if r.Code != string(ErrNotAllowed.Code) || r.Remote == "" {
				t.Errorf("refusal = %+v", r)
			}
			callers[r.Caller] = true
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, want := range []string{"racksail://agent/web-3", "racksail://panel", "unknown"} {
		if !callers[want] {
			t.Errorf("no refusal recorded for %s: %v", want, callers)
		}
	}
}

// A request whose certificate may not call the agent is refused and
// recorded, even where the TLS configuration lets the certificate through.
func TestRefusedCallersAreAudited(t *testing.T) {
	c := newTestCluster(t)
	m := sim.New(sim.Options{Hostname: "remote"})
	b := m.Backend()
	now := time.Now()
	srv := NewServerWith(ServerOptions{Backend: b, Runtime: NewRuntime(b, RuntimeOptions{Clock: func() time.Time { return now }}), Version: "test"})
	ts := httptest.NewUnstartedServer(srv.Handler())
	ts.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	ts.StartTLS()
	defer ts.Close()
	peer := issue(t, c.ca, Identity{Role: RoleAgent, Server: "web-3"})
	cert, _ := peer.TLSCertificate()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, Certificates: []tls.Certificate{cert}}}}
	for range 3 {
		resp, err := client.Post(ts.URL+"/v1/ops/GetFacts", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("status = %d", resp.StatusCode)
		}
	}
	records, _ := srv.Runtime().Audit().Recent(AuditFilter{})
	if len(records) != 1 {
		t.Fatalf("records = %+v", records)
	}
	r := records[0]
	if r.Op != "GetFacts" || r.Caller != "racksail://agent/web-3" || r.Code != string(ErrNotAllowed.Code) || r.Remote == "" || !strings.Contains(r.Error, "only the panel") {
		t.Errorf("record = %+v", r)
	}
	// Refusals in quick succession are counted into the next record.
	now = now.Add(refusalEvery)
	resp, err := client.Post(ts.URL+"/v1/streams/Download", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	records, _ = srv.Runtime().Audit().Recent(AuditFilter{})
	if len(records) != 2 || records[0].Op != "streams/Download" || !strings.Contains(records[0].Error, "2 more refused") {
		t.Errorf("records = %+v", records)
	}
}

// joinTokens is a token checker that redeems each token once.
type joinTokens struct {
	mu     sync.Mutex
	tokens map[string]string
}

func (j *joinTokens) check(ctx context.Context, token, hostname string) (string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	server, ok := j.tokens[token]
	if !ok {
		return "", errors.New("unknown token")
	}
	delete(j.tokens, token)
	return server, nil
}

// clusterMembers is the panel's list of servers.
type clusterMembers struct {
	mu      sync.Mutex
	servers map[string]bool
}

func (c *clusterMembers) check(ctx context.Context, server string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.servers[server], nil
}

func (c *clusterMembers) set(server string, member bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.servers[server] = member
}

func TestHubJoinRenewAndReverseCalls(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newTestCluster(t)
	tokens := &joinTokens{tokens: map[string]string{"tok-1": "web-1"}}
	members := &clusterMembers{servers: map[string]bool{"web-1": true}}
	hub, err := NewHub(HubOptions{CA: c.ca, Credentials: c.panel, Tokens: tokens.check, Members: members.check})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewHub(HubOptions{CA: c.ca, Credentials: c.panel, Tokens: tokens.check}); err == nil {
		t.Error("a hub needs to know the cluster's servers")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hubDone := make(chan error, 1)
	go func() { hubDone <- hub.Serve(ctx, ln) }()
	addr := ln.Addr().String()

	// A server that doesn't pin the panel's CA can't join, and a token
	// works once.
	if _, err := Join(ctx, addr, "tok-1", strings.Repeat("0", 64), "web-1.example.net"); err == nil {
		t.Fatal("joining with the wrong CA fingerprint must fail")
	}
	creds, err := Join(ctx, addr, "tok-1", c.ca.Fingerprint(), "web-1.example.net")
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if id, _ := creds.Identity(); id != (Identity{Role: RoleAgent, Server: "web-1"}) {
		t.Errorf("joined as %+v", id)
	}
	if _, err := Join(ctx, addr, "tok-1", c.ca.Fingerprint(), "web-1.example.net"); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("a used token: %v", err)
	}

	renewed, err := Renew(ctx, addr, creds)
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if id, _ := renewed.Identity(); id.Server != "web-1" || string(renewed.KeyPEM) == string(creds.KeyPEM) {
		t.Errorf("renewed = %+v", id)
	}

	// The agent connects out and serves the panel over its connections.
	m := sim.New(sim.Options{Hostname: "web-1"})
	agentSrv := NewServer(m.Backend(), "test", nil)
	conn := &Connector{Addr: addr, Credentials: renewed, Server: agentSrv, Conns: 2}
	connDone := make(chan error, 1)
	go func() { connDone <- conn.Run(ctx) }()

	client := hub.Client("web-1")
	callCtx, callCancel := context.WithTimeout(ctx, 10*time.Second)
	defer callCancel()
	facts, err := GetFacts.Call(callCtx, client, Empty{}, CallOptions{})
	if err != nil || facts.Hostname != "web-1" {
		t.Fatalf("facts through the hub = %+v, %v", facts, err)
	}
	for range 5 {
		if _, err := GetFacts.Call(callCtx, client, Empty{}, CallOptions{}); err != nil {
			t.Fatalf("repeated call: %v", err)
		}
	}
	records, _ := agentSrv.Runtime().Audit().Recent(AuditFilter{Op: "GetFacts"})
	if len(records) != 6 || records[0].Caller != "racksail://panel" {
		t.Errorf("calls through the hub carry the panel's identity: %+v", records)
	}
	if got := hub.Connected(); len(got) != 1 || got[0].Server != "web-1" {
		t.Errorf("connected = %+v", got)
	}
	short, shortCancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer shortCancel()
	if _, err := hub.Client("web-9").Health(short); err == nil {
		t.Error("a server that never connected can't be called")
	}

	// A server removed from the cluster is cut off at once, can't connect
	// again and can't renew its still valid certificate.
	members.set("web-1", false)
	hub.Remove("web-1")
	gone, goneCancel := context.WithTimeout(ctx, time.Second)
	defer goneCancel()
	if _, err := GetFacts.Call(gone, hub.Client("web-1"), Empty{}, CallOptions{}); err == nil {
		t.Error("a removed server can still be called")
	}
	if got := hub.Connected(); len(got) != 0 {
		t.Errorf("connected after removal = %+v", got)
	}
	if _, err := Renew(ctx, addr, renewed); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("renewing a removed server's certificate: %v", err)
	}

	cancel()
	if err := <-connDone; err != nil {
		t.Errorf("connector: %v", err)
	}
	if err := <-hubDone; err != nil {
		t.Errorf("hub: %v", err)
	}
}

// Somebody at the hub's port who isn't an agent can't hold a connection for
// as long as they like, whether they stop halfway or ask for nothing more.
func TestHubHangsUpOnStrangers(t *testing.T) {
	c := newTestCluster(t)
	hub, err := NewHub(HubOptions{
		CA: c.ca, Credentials: c.panel,
		Tokens:  func(context.Context, string, string) (string, error) { return "", errors.New("no") },
		Members: func(context.Context, string) (bool, error) { return false, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if hub.patience <= 0 || hub.patience > time.Minute {
		t.Errorf("the hub waits %v for a client", hub.patience)
	}
	hub.patience = 50 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- hub.Serve(ctx, ln) }()
	for name, request := range map[string]string{
		"a body that never comes": "POST /v1/join HTTP/1.1\r\nHost: hub\r\nContent-Length: 10\r\n\r\n",
		"nothing more to ask":     "GET / HTTP/1.1\r\nHost: hub\r\n\r\n",
		"the server itself":       "OPTIONS * HTTP/1.1\r\nHost: hub\r\nContent-Length: 10\r\n\r\n",
	} {
		conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err := io.WriteString(conn, request); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(conn); errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("%s: the hub doesn't hang up", name)
		}
		conn.Close()
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("hub: %v", err)
	}
}

func TestHubKeepsFewConnectionsPerServer(t *testing.T) {
	c := newTestCluster(t)
	hub, err := NewHub(HubOptions{
		CA: c.ca, Credentials: c.panel, MaxConnsPerServer: 3,
		Tokens:  func(context.Context, string, string) (string, error) { return "", errors.New("no") },
		Members: func(context.Context, string) (bool, error) { return true, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	var far []net.Conn
	for range 5 {
		near, other := net.Pipe()
		far = append(far, other)
		hub.add("web-1", near)
	}
	if got := hub.Connected(); len(got) != 1 || got[0].Idle != 3 {
		t.Fatalf("connected = %+v", got)
	}
	// The oldest two made way and were closed.
	for i, conn := range far {
		conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		_, err := conn.Read(make([]byte, 1))
		closed := errors.Is(err, io.EOF)
		if closed != (i < 2) {
			t.Errorf("connection %d closed = %v (%v)", i, closed, err)
		}
	}
	// A taken connection is still cut when its server is removed.
	taken, err := hub.take(context.Background(), "web-1")
	if err != nil {
		t.Fatal(err)
	}
	hub.Remove("web-1")
	if _, err := taken.Write([]byte("x")); err == nil {
		t.Error("a connection in use outlives its server's removal")
	}
	if got := hub.Connected(); len(got) != 0 {
		t.Errorf("connected after removal = %+v", got)
	}
}

// TestHubJoinChecksRequestFirstAndLimitsAttempts refuses a certificate
// request the CA couldn't sign before the token is spent on it, and an
// address that keeps trying once it has had its attempts.
func TestHubJoinChecksRequestFirstAndLimitsAttempts(t *testing.T) {
	c := newTestCluster(t)
	tokens := &joinTokens{tokens: map[string]string{"tok-1": "web-1"}}
	members := &clusterMembers{servers: map[string]bool{}}
	hub, err := NewHub(HubOptions{CA: c.ca, Credentials: c.panel, Tokens: tokens.check, Members: members.check})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	hub.now = func() time.Time { return now }
	post := func(remote, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/join", strings.NewReader(body))
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		hub.Handler().ServeHTTP(rec, req)
		return rec
	}

	// "bm90IGEgcmVxdWVzdA==" is "not a request".
	if rec := post("192.0.2.1:4000", `{"token":"tok-1","csr":"bm90IGEgcmVxdWVzdA==","hostname":"web-1"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a bad certificate request: %d %s", rec.Code, rec.Body)
	}
	tokens.mu.Lock()
	_, kept := tokens.tokens["tok-1"]
	tokens.mu.Unlock()
	if !kept {
		t.Error("a bad certificate request used the join token up")
	}

	for i := 2; i <= joinLimit; i++ {
		if rec := post("192.0.2.1:4000", `{"token":"wrong"}`); rec.Code == http.StatusTooManyRequests {
			t.Fatalf("attempt %d was refused for too many attempts", i)
		}
	}
	rec := post("192.0.2.1:4001", `{"token":"wrong"}`)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "60" {
		t.Errorf("an attempt beyond the limit: %d, retry after %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if rec := post("198.51.100.7:4000", `{"token":"wrong"}`); rec.Code == http.StatusTooManyRequests {
		t.Error("another address was refused for the first one's attempts")
	}
	now = now.Add(joinWindow)
	if rec := post("192.0.2.1:4000", `{"token":"wrong"}`); rec.Code == http.StatusTooManyRequests {
		t.Error("an address was still refused a window later")
	}
}
