package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/cli"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// racksail dev's newly installed simulated server has the kernel and clock
// defaults the installer applies, while the one it kept from an earlier
// run stays as it was left.
func TestDevStartsWithTheInstallersDefaults(t *testing.T) {
	ctx := context.Background()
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
	b := d.machine.Backend()
	if v, err := b.Sysctl.Get(ctx, "net.ipv4.tcp_congestion_control"); err != nil || v != "bbr" {
		t.Errorf("congestion control = %q, %v; want bbr", v, err)
	}
	for _, p := range []string{system.KernelSysctlFile, system.ZramGeneratorFile, system.TimesyncdDropIn} {
		if _, err := b.Files.Stat(ctx, p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if err := b.Sysctl.Set(ctx, "net.ipv4.tcp_congestion_control", "cubic"); err != nil {
		t.Fatal(err)
	}
	d.close(ctx)

	d, err = newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(ctx)
	if v, _ := d.machine.Backend().Sysctl.Get(ctx, "net.ipv4.tcp_congestion_control"); v != "cubic" {
		t.Errorf("the kept server was tuned again: congestion control = %q", v)
	}
}

// The panel, the simulated agent and the edge run in one process, as
// racksail dev runs them: a module's route goes through the panel's edge
// router, its files through the agent, and the page comes out of the edge.
func TestPanelAgentAndEdgeInOneProcess(t *testing.T) {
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

	// A site's files arrive through the agent, as a module's reconciler
	// writes them.
	root := "/srv/racksail/accounts/demo/sites/www"
	steps := []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: root, Mode: 0o755, Parents: true}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: root + "/index.html", Content: []byte("<h1>Hello from the simulated server</h1>"), Mode: 0o644}),
	}
	if _, err := agent.Execute(ctx, d.core.agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := d.machine.Flush(); err != nil {
		t.Fatal(err)
	}
	// The route goes through the edge router modules get from the panel.
	site := store.NewID("site")
	if err := d.core.services.Edge.SetRoutes(ctx, site, []edge.Route{{
		ID: "main", Hosts: []string{"demo.localhost"},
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
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, httpsAddr)
		},
		// The local CA signed the certificate; the handshake still has to
		// produce one for the route's name.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
	resp, err := client.Get("https://demo.localhost/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "<h1>Hello from the simulated server</h1>" {
		t.Fatalf("GET = %d %q", resp.StatusCode, body)
	}
	if names := resp.TLS.PeerCertificates[0].DNSNames; len(names) != 1 || names[0] != "demo.localhost" {
		t.Errorf("certificate names = %v", names)
	}
	// Recipes' health checks reach the same page through the edge, whose
	// local CA they trust, without asking anyone's DNS, on whichever port
	// they name: https meets the edge's TLS, http its plain listener.
	check := reconcile.AgentChecker{Agent: d.core.agent, HTTP: edgeVisitor(d.edge)}
	for _, url := range []string{"https://demo.localhost/", "http://demo.localhost/", "https://demo.localhost:8443/", "http://demo.localhost:8080/", "http://demo.localhost:443/"} {
		if err := check.Check(ctx, "", reconcile.HealthCheck{Name: url, Type: reconcile.CheckHTTP, Target: url, Timeout: 10 * time.Second}); err != nil {
			t.Errorf("the health check of %s didn't pass: %v", url, err)
		}
	}
	// The panel's own route waits passively for sites; with one, it serves.
	if routes, _ := d.core.services.Edge.Routes(ctx); len(routes) != 2 {
		t.Errorf("routes = %+v", routes)
	}

	// The attention inbox asks the edge in the same process about its
	// certificates, and suggests Storage for the simulated server's empty
	// disks.
	lister, ok := d.core.services.Edge.(certificateLister)
	if !ok {
		t.Fatal("the dev edge router lists no certificates")
	}
	certs, err := lister.Certificates(ctx)
	if err != nil || !slices.ContainsFunc(certs, func(c edge.Certificate) bool { return c.Subject == "demo.localhost" }) {
		t.Errorf("certificates = %+v, %v", certs, err)
	}
	res, err := d.core.inbox.List(ctx, inbox.Query{All: true}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Items, func(it inbox.Item) bool { return it.ID == "suggestion:storage" }) {
		t.Errorf("inbox = %+v", res)
	}

	// The panel's publishing follows the resellers' themes, which dress
	// the edge's pages for what their customers publish.
	for _, op := range []string{"create", "update", "delete"} {
		point := hooks.KindPoint(themes.Kind.Name(), op, changeset.StageApplied)
		if !slices.ContainsFunc(d.core.services.Hooks.Registry.For(point, hooks.Observe), func(r hooks.Registration) bool {
			return r.Owner == hooks.OwnerCore+":publishing"
		}) {
			t.Errorf("publishing doesn't follow %s", point)
		}
	}
}

// What racksail dev's developer does is recorded with the address the
// request came from, without its ephemeral port, and with the surface it
// came through: the panel's pages, the racksail command or another program.
func TestDevRecordsWhereRequestsComeFrom(t *testing.T) {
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
	dev, err := d.core.identity.Developer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	apiServer, err := d.core.apiServer(identity.DevAuthenticator{Service: d.core.identity, User: dev}, true)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(apiServer.Handler())
	defer srv.Close()
	defer apiServer.Close()
	for i, tc := range []struct {
		header map[string]string
		want   auth.Source
	}{
		{map[string]string{"Sec-Fetch-Site": "same-origin", "User-Agent": "Mozilla/5.0"}, auth.SourceUI},
		{map[string]string{"User-Agent": cli.UserAgent}, auth.SourceCLI},
		{map[string]string{"User-Agent": "curl/8.14.1"}, auth.SourceAPI},
	} {
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/api/v1/me", strings.NewReader(`{"name":"Developer `+strconv.Itoa(i)+`"}`))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range tc.header {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var cs changeset.ChangeSet
		err = json.NewDecoder(resp.Body).Decode(&cs)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusAccepted {
			t.Fatalf("%s: %d, %v", tc.want, resp.StatusCode, err)
		}
		if cs.Actor.IP != "127.0.0.1" || cs.Actor.Source != tc.want || cs.Actor.ID != dev {
			t.Errorf("the change set's actor = %+v, want %s from 127.0.0.1", cs.Actor, tc.want)
		}
	}
	records, _, err := d.core.timeline.QueryAudit(ctx, events.Query{Types: []string{"core.user.update_profile"}, Limit: 10})
	if err != nil || len(records) != 3 {
		t.Fatalf("audit = %+v, %v", records, err)
	}
	for _, r := range records {
		if r.Actor.IP != "127.0.0.1" {
			t.Errorf("an audit record says the developer came from %q", r.Actor.IP)
		}
	}
}

// --downloads makes a directory's files what the simulated server downloads,
// at https:// and their path there, leaving hidden files out.
func TestDevDownloadsADirectorysFiles(t *testing.T) {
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

	files := t.TempDir()
	for name, content := range map[string]string{
		"example.com/releases/v1/app.zip": "a stand-in archive",
		"example.com/.hidden":             "left out",
		".git/config":                     "left out too",
	} {
		p := filepath.Join(files, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	n, err := d.addDownloads(files)
	if err != nil || n != 1 {
		t.Fatalf("addDownloads = %d, %v", n, err)
	}
	packages := d.machine.Backend().Packages
	body, err := packages.Fetch(ctx, "https://example.com/releases/v1/app.zip")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(body)
	body.Close()
	if err != nil || string(data) != "a stand-in archive" {
		t.Errorf("the download is %q, %v", data, err)
	}
	for _, url := range []string{"https://example.com/.hidden", "https://.git/config"} {
		if body, err := packages.Fetch(ctx, url); err == nil {
			body.Close()
			t.Errorf("%s was made downloadable", url)
		}
	}
	if _, err := d.addDownloads(filepath.Join(files, "missing")); err == nil {
		t.Error("a directory that isn't there was taken")
	}

	// Recipes' downloads are checked against the same files, and nothing
	// else is reached.
	client := simulatedUpstream(d.machine.Backend())
	if client == nil {
		t.Fatal("the simulated server makes no requests")
	}
	resp, err := client.Get("https://example.com/releases/v1/app.zip")
	if err != nil {
		t.Fatal(err)
	}
	data, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || string(data) != "a stand-in archive" {
		t.Errorf("the check got %d %q, %v", resp.StatusCode, data, err)
	}
	resp, err = client.Get("https://example.org/elsewhere.zip")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("a file the simulated server doesn't have answered %d", resp.StatusCode)
	}
}

// The simulated agent's socket gets its server, whose API takes memory,
// only once a tool connects, and that first connection is answered.
func TestDevAgentSocketServesOnFirstConnection(t *testing.T) {
	dir := shortTemp(t)
	sock := filepath.Join(dir, "agent.sock")
	ln, err := agent.ListenUnix(sock, 0o600, -1)
	if err != nil {
		t.Fatal(err)
	}
	backend := sim.New(sim.Options{Hostname: "racksail-dev"}).Backend()
	built := make(chan struct{}, 2)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serveOnFirstConnection(ctx, ln, func() *agent.Server {
			built <- struct{}{}
			return agent.NewServerWith(agent.ServerOptions{Backend: backend, Log: slog.New(slog.DiscardHandler)})
		})
	}()
	time.Sleep(50 * time.Millisecond)
	if len(built) != 0 {
		t.Fatal("the server was built before anything connected")
	}
	facts, err := agent.GetFacts.Call(ctx, agent.DialUnix(sock), agent.Empty{}, agent.CallOptions{})
	if err != nil || facts.Hostname != "racksail-dev" {
		t.Fatalf("the first call to the socket: %+v, %v", facts, err)
	}
	if _, err := agent.GetFacts.Call(ctx, agent.DialUnix(sock), agent.Empty{}, agent.CallOptions{}); err != nil {
		t.Fatalf("a second call: %v", err)
	}
	if len(built) != 1 {
		t.Errorf("the server was built %d times", len(built))
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serving the socket ended with %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("serving the socket didn't stop with its context")
	}

	// Stopped before anything connected, nothing is built.
	ln, err = agent.ListenUnix(sock, 0o600, -1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if err := serveOnFirstConnection(ctx, ln, func() *agent.Server {
		t.Error("the server was built after its context ended")
		return nil
	}); err != nil {
		t.Errorf("stopping before any connection: %v", err)
	}
}

// failingListener fails its first Accepts with err, then accepts as its
// listener does.
type failingListener struct {
	net.Listener
	mu    sync.Mutex
	fails int
	err   error
}

func (l *failingListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if l.fails > 0 {
		l.fails--
		l.mu.Unlock()
		return nil, l.err
	}
	l.mu.Unlock()
	return l.Listener.Accept()
}

// Running out of file descriptors, or a connection reset before the
// socket accepted it, passes: the simulated agent waits it out and serves
// the next tool that connects rather than end racksail dev, as an HTTP
// server does. Any other error of the socket still ends it.
func TestDevAgentSocketWaitsOutErrorsThatPass(t *testing.T) {
	backend := sim.New(sim.Options{Hostname: "racksail-dev"}).Backend()
	build := func() *agent.Server {
		return agent.NewServerWith(agent.ServerOptions{Backend: backend, Log: slog.New(slog.DiscardHandler)})
	}
	for _, errno := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE, syscall.ECONNABORTED, syscall.ECONNRESET} {
		sock := filepath.Join(shortTemp(t), "agent.sock")
		raw, err := agent.ListenUnix(sock, 0o600, -1)
		if err != nil {
			t.Fatal(err)
		}
		ln := &failingListener{Listener: raw, fails: 3, err: &net.OpError{Op: "accept", Net: "unix", Err: os.NewSyscallError("accept", errno)}}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- serveOnFirstConnection(ctx, ln, build) }()
		call, called := context.WithTimeout(ctx, 20*time.Second)
		facts, err := agent.GetFacts.Call(call, agent.DialUnix(sock), agent.Empty{}, agent.CallOptions{})
		called()
		if err != nil || facts.Hostname != "racksail-dev" {
			t.Errorf("a call after %v: %+v, %v", errno, facts, err)
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serving the socket after %v ended with %v", errno, err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("serving the socket didn't stop with its context after %v", errno)
		}
	}

	sock := filepath.Join(shortTemp(t), "agent.sock")
	raw, err := agent.ListenUnix(sock, 0o600, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	gone := errors.New("the socket's directory is gone")
	ln := &failingListener{Listener: raw, fails: 1, err: &net.OpError{Op: "accept", Net: "unix", Err: gone}}
	done := make(chan error, 1)
	go func() {
		done <- serveOnFirstConnection(context.Background(), ln, func() *agent.Server {
			t.Error("a server was built though the socket failed")
			return nil
		})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, gone) {
			t.Errorf("an error that doesn't pass ended serving the socket with %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("an error that doesn't pass didn't end serving the socket")
	}
}

// The simulated agent checks its backend before it does anything, as the
// agent does before it serves, and stops racksail dev with what is
// missing.
func TestDevAgentChecksItsBackendFirst(t *testing.T) {
	backend := &system.Backend{Name: "broken"}
	rt := agent.NewRuntime(backend, agent.RuntimeOptions{Log: slog.New(slog.DiscardHandler)})
	err := runDevAgent(context.Background(), backend, rt, nil, func() *agent.Server {
		t.Error("a server was built on a backend that failed its check")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "has no adapter") {
		t.Errorf("running the agent on a backend without adapters: %v", err)
	}
}

// The edge or the simulated agent stopping, as when the agent's check
// fails, ends racksail dev with why, though the panel was serving.
func TestDevStopsWhenTheAgentStops(t *testing.T) {
	d := &devServer{done: make(chan struct{})}
	srv := &http.Server{Addr: "127.0.0.1:0", Handler: http.NotFoundHandler()}
	served := make(chan error, 1)
	go func() { served <- d.serve(context.Background(), srv) }()
	d.err = errors.New("the agent's operations: one is defined twice")
	close(d.done)
	select {
	case err := <-served:
		if err == nil || !strings.Contains(err.Error(), "one is defined twice") {
			t.Errorf("serving ended with %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("racksail dev kept serving after the agent stopped")
	}

	// They end it with an error too when they stop without one, since
	// nothing asked them to.
	d = &devServer{done: make(chan struct{})}
	go func() {
		served <- d.serve(context.Background(), &http.Server{Addr: "127.0.0.1:0", Handler: http.NotFoundHandler()})
	}()
	close(d.done)
	select {
	case err := <-served:
		if err == nil {
			t.Error("serving ended without an error though the edge and the agent stopped")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("racksail dev kept serving after the edge and the agent stopped")
	}

	// Stopping racksail dev itself is no error.
	d = &devServer{done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { served <- d.serve(ctx, &http.Server{Addr: "127.0.0.1:0", Handler: http.NotFoundHandler()}) }()
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("stopping racksail dev: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("racksail dev kept serving after it was stopped")
	}
}

// Without a socket, the simulated agent still starts its runtime, which
// looks for what drifted on the machine, and runs until its context ends.
func TestDevAgentStartsItsRuntimeWithoutASocket(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backend := sim.New(sim.Options{Hostname: "racksail-dev"}).Backend()
	rt := agent.NewRuntime(backend, agent.RuntimeOptions{DriftInterval: 20 * time.Millisecond, Log: slog.New(slog.DiscardHandler)})
	path := "/etc/racksail/generated/dev.conf"
	if _, err := agent.WriteFile.Call(ctx, agent.NewLocalRuntime(rt), agent.WriteFileInput{Path: path, Content: []byte("kept"), Mode: 0o644}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := backend.Files.WriteFile(ctx, path, []byte("changed by hand"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	events, stop := rt.Subscribe()
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- runDevAgent(ctx, backend, rt, nil, func() *agent.Server {
			t.Error("a server was built without a socket")
			return nil
		})
	}()
	select {
	case e := <-events:
		if e.Type != agent.EventDrift || e.Drift == nil || e.Drift.Target != path {
			t.Errorf("the runtime's first event: %+v", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the runtime never looked for drift")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the agent stopped with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the agent didn't stop with its context")
	}
}
