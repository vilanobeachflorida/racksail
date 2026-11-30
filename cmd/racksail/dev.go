package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/modules/dns"
)

func newDevCommand() *cobra.Command {
	var addrs config.DevAddresses
	var dataDir, downloads string
	var fresh, signIn bool
	cmd := &cobra.Command{
		Use:   "dev",
		Short: "Run the panel, agent and edge in one process against a simulated server",
		Long: "Runs everything in one process with the simulated backend and a data directory inside the " +
			"repository, so the whole product works on macOS or Linux without root. The simulated server is kept in " +
			"the data directory between runs, with the timings of a small real server; --fresh starts over with a newly " +
			"installed one. The edge serves what the simulated server holds, with certificates from a local CA. " +
			"Everyone who reaches it is signed in as the developer, an admin, unless they sign in themselves, so it only listens on loopback " +
			"addresses; --sign-in makes it ask, as a server does. Give each " +
			"instance its own addresses and data directory to run several side by side. The simulated server has no " +
			"network: it downloads what modules register, and with --downloads the files of a directory, such as stand-ins " +
			"for the archives a catalog's items download. `make dev` also starts the UI dev server with hot reload.",
		Example: "  racksail dev\n  racksail dev --addr 127.0.0.1:7170 --edge-http 127.0.0.1:0 --edge-https 127.0.0.1:0 --data .dev-2",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, a := range [][2]string{{"--addr", addrs.Panel}, {"--edge-http", addrs.EdgeHTTP}, {"--edge-https", addrs.EdgeHTTPS}} {
				if err := loopback(a[0], a[1]); err != nil {
					return err
				}
			}
			cfg, err := config.Dev(dataDir, addrs)
			if err != nil {
				return err
			}
			log := useLogger(os.Stderr, cfg.Log)
			ctx := cmd.Context()
			d, err := newDevServer(ctx, cfg, dataDir, fresh, log)
			if err != nil {
				return err
			}
			defer d.close(context.WithoutCancel(ctx))
			if downloads != "" {
				n, err := d.addDownloads(downloads)
				if err != nil {
					return err
				}
				log.Info("the simulated server downloads the files of a directory", "dir", downloads, "files", n)
			}
			var authn auth.Authenticator = d.core.identity
			if signIn {
				if err := d.core.bootstrap(ctx, cmd.ErrOrStderr()); err != nil {
					return err
				}
			} else {
				dev, err := d.core.identity.Developer(ctx)
				if err != nil {
					return err
				}
				authn = identity.DevAuthenticator{Service: d.core.identity, User: dev}
				log.Warn("development mode: requests without a session or token are signed in as the developer, an admin; the panel only listens on loopback addresses")
			}
			apiServer, err := d.core.apiServer(authn, true)
			if err != nil {
				return err
			}
			srv := newHTTPServer(cfg.Panel.Listen, d.core.handler(apiServer), apiServer, log)
			log.Info("racksail dev is running", "panel", "http://"+cfg.Panel.Listen, "data", dataDir, "edge", "https://"+cfg.Edge.HTTPS)
			return serveUntilDone(ctx, srv, false)
		},
	}
	cmd.Flags().StringVar(&addrs.Panel, "addr", config.DevPanel, "address the panel listens on")
	cmd.Flags().StringVar(&addrs.EdgeHTTP, "edge-http", config.DevEdgeHTTP, "address the edge serves HTTP on once a module adds a route; port 0 picks a free one")
	cmd.Flags().StringVar(&addrs.EdgeHTTPS, "edge-https", config.DevEdgeHTTPS, "address the edge serves HTTPS on once a module adds a route; port 0 picks a free one")
	cmd.Flags().StringVar(&dataDir, "data", "./.dev", "directory for the development state")
	cmd.Flags().BoolVar(&fresh, "fresh", false, "start over with a newly installed simulated server and no saved state")
	cmd.Flags().BoolVar(&signIn, "sign-in", false, "sign in as on a server instead of as the developer; the first start prints a setup code for the first admin")
	cmd.Flags().StringVar(&downloads, "downloads", "", "directory whose files the simulated server downloads, each at https:// and its path there, such as DIR/example.com/app.zip at https://example.com/app.zip")
	return cmd
}

// devServer is the panel, the simulated agent and the edge in one process.
type devServer struct {
	log     *slog.Logger
	machine *sim.Machine
	runtime *agent.Runtime
	core    *core
	edge    *edge.Edge
	cancel  context.CancelFunc
	done    chan struct{}
}

// newDevServer starts the simulated server, the agent and edge sockets and
// the edge, and builds the panel's core around them. The caller serves the
// panel's API and closes the server.
func newDevServer(ctx context.Context, cfg config.Config, dataDir string, fresh bool, log *slog.Logger) (*devServer, error) {
	machineDir := filepath.Join(dataDir, "machine")
	if fresh {
		// Only what dev itself keeps goes, never the directory as a whole,
		// which --data may point anywhere.
		for _, dir := range []string{machineDir, cfg.Paths.State} {
			if err := os.RemoveAll(dir); err != nil {
				return nil, err
			}
		}
	}
	for _, dir := range []string{cfg.Paths.Config, cfg.Paths.State, cfg.Paths.Run} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	machine, err := sim.Open(machineDir, sim.Options{Hostname: "racksail-dev", Realistic: true})
	if err != nil {
		return nil, err
	}
	d := &devServer{log: log, machine: machine, done: make(chan struct{})}
	backend := machine.Backend()
	// The panel in this process and tools on the socket share one runtime,
	// so they see the same audit trail and pending changes.
	d.runtime = agent.NewRuntime(backend, agent.RuntimeOptions{Log: log})
	table := edge.NewTable()
	edgeState := filepath.Join(cfg.Paths.State, "edge")
	keepCaddyData(edgeState)
	// The edge reads what the agent wrote on the simulated server from its
	// copy on disk, and answers the panel's questions in this process.
	d.edge, err = edge.New(edge.Options{
		Table: table, HTTP: cfg.Edge.HTTP, HTTPS: cfg.Edge.HTTPS,
		StateDir: edgeState, Dev: true,
		Certs: edge.FileCerts{Dir: machine.HostPath(system.CertsDir)}, MapPath: machine.HostPath,
		Responder: edge.DefaultAnswers, Log: log,
	})
	if err != nil {
		machine.Close()
		return nil, err
	}
	// Nothing reaches outside the simulated server: recipes' downloads come
	// from its own, and their health checks visit sites on the edge here.
	reach := outside{downloads: simulatedUpstream(backend), visits: edgeVisitor(d.edge)}
	// What the world's DNS answers, which deliverability and propagation
	// checks ask, is what the simulated server's name server serves.
	if m, ok := modules.Default().Get("dns"); ok {
		if names, ok := m.(*dns.Module); ok {
			names.UseResolver(dns.SimulatedWorld(machine))
		}
	}
	if d.core, err = newCore(ctx, cfg, log, agent.NewLocalRuntime(d.runtime), devRouter{Table: table, edge: d.edge}, false, reach); err != nil {
		machine.Close()
		return nil, err
	}
	if route, err := edge.PanelRoute(cfg.Panel.Hostname, cfg.Panel.Listen, "", false); err == nil {
		if err := table.SetRoutes(ctx, edge.PanelOwner, []edge.Route{route}); err != nil {
			log.Warn("serving the panel on the edge", "error", err)
		}
	}

	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	d.cancel = cancel
	// The simulated agent and the edge also answer on their sockets, so
	// tools can talk to them as the panel talks to real ones. The panel
	// itself uses both in-process, so a socket that can't be created (paths
	// over about 100 bytes) only costs that convenience.
	var agentLn net.Listener
	if agentLn, err = agent.ListenUnix(cfg.Agent.Socket, 0o600, -1); err != nil {
		log.Warn("the simulated agent has no socket", "path", cfg.Agent.Socket, "error", err)
		agentLn = nil
	}
	var admin net.Listener
	if err := os.Remove(cfg.Edge.Socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("the edge has no admin socket", "path", cfg.Edge.Socket, "error", err)
	} else if admin, err = net.Listen("unix", cfg.Edge.Socket); err != nil {
		log.Warn("the edge has no admin socket", "path", cfg.Edge.Socket, "error", err)
		admin = nil
	}
	go func() {
		defer close(d.done)
		tasks := []func() error{func() error { return d.edge.Run(runCtx, admin) }}
		if agentLn != nil {
			srv := agent.NewServerWith(agent.ServerOptions{Backend: backend, Runtime: d.runtime, Version: updates.Build().Version, Log: log})
			tasks = append(tasks, func() error { return srv.Serve(runCtx, agentLn) })
		}
		if err := runAll(cancel, tasks...); err != nil {
			log.Error("racksail dev stopped serving", "error", err)
		}
	}()
	return d, nil
}

// simulatedUpstream is what the panel checks recipes' downloads with in
// racksail dev: the simulated server's own downloads, so an install checks
// the very file it unpacks, such as a stand-in --downloads gives.
func simulatedUpstream(backend *system.Backend) *http.Client {
	rq, ok := backend.Packages.(system.Requester)
	if !ok {
		return nil
	}
	return &http.Client{Transport: requesterTransport{rq}}
}

// edgeVisitor is what health checks visit sites with in racksail dev:
// whatever name a check visits, it reaches the edge in this process, as the
// name's DNS would send a visitor to the server, trusting the local CA the
// edge's certificates come from. Like the checks' own client, it doesn't
// follow redirects, so a check can expect one.
func edgeVisitor(e *edge.Edge) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		httpAddr, httpsAddr := e.Addrs()
		target := httpAddr
		if _, port, _ := net.SplitHostPort(addr); port == "443" {
			target = httpsAddr
		}
		if target == "" {
			return nil, errors.New("the edge doesn't serve yet")
		}
		return dialer.DialContext(ctx, network, target)
	}
	dialTLS := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		// The edge makes its CA when it first starts, after the panel.
		root, err := e.LocalRoot()
		if err != nil {
			return nil, fmt.Errorf("the edge's local CA: %w", err)
		}
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(root)
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		tc := tls.Client(conn, &tls.Config{ServerName: host, RootCAs: roots, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, err
		}
		return tc, nil
	}
	return &http.Client{
		Transport:     &http.Transport{DialContext: dial, DialTLSContext: dialTLS},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// requesterTransport sends an HTTP client's requests through a Requester.
type requesterTransport struct{ system.Requester }

// RoundTrip implements http.RoundTripper.
func (t requesterTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.Do(req)
}

// devRouter is the routing table the panel writes to in racksail dev, and
// the edge in the same process that serves it, which the inbox asks about
// certificates.
type devRouter struct {
	*edge.Table
	edge *edge.Edge
}

// Traffic says what the edge served for each owner since it started.
func (r devRouter) Traffic(context.Context) (edge.Traffic, error) {
	return r.edge.Traffic(), nil
}

// Certificates lists the certificates the edge serves.
func (r devRouter) Certificates(ctx context.Context) ([]edge.Certificate, error) {
	return r.edge.Certificates(ctx), nil
}

// ExportCertificate returns a certificate the edge obtained, and its key.
func (r devRouter) ExportCertificate(ctx context.Context, subject string) (edge.ExportedCertificate, error) {
	cert, key, err := r.edge.ExportCertificate(ctx, subject)
	return edge.ExportedCertificate{Certificate: string(cert), Key: string(key)}, err
}

// Activity says how much each route was used.
func (r devRouter) Activity(context.Context) ([]edge.RouteActivity, error) {
	return r.edge.Activity(), nil
}

// PurgeCache drops an owner's cached answers.
func (r devRouter) PurgeCache(_ context.Context, owner store.ID, paths []string) (int, error) {
	return r.edge.PurgeCache(owner, paths), nil
}

// AccessLog reads an owner's access log.
func (r devRouter) AccessLog(_ context.Context, owner store.ID, q edge.AccessQuery) ([]edge.AccessEntry, error) {
	return r.edge.AccessLog(owner, q)
}

// RouteCertificate returns a bundle route's certificate and key.
func (r devRouter) RouteCertificate(ctx context.Context, owner store.ID, route string) (edge.ExportedCertificate, error) {
	return r.edge.RouteCertificate(ctx, owner, route)
}

// addDownloads makes the files under dir downloadable on the simulated
// server, each at https:// and its path under dir: dir/example.com/app.zip
// at https://example.com/app.zip. A simulated server has no network, so
// this is how a catalog whose items download upstream archives is tried
// with stand-ins for them. Hidden files and directories are left out.
func (d *devServer) addDownloads(dir string) (int, error) {
	n := 0
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir && strings.HasPrefix(e.Name(), ".") {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		d.machine.SetDownload("https://"+filepath.ToSlash(rel), data)
		n++
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("--downloads: %w", err)
	}
	return n, nil
}

// close stops the edge and the sockets, then the panel's modules, and
// saves the simulated server.
func (d *devServer) close(ctx context.Context) {
	d.cancel()
	<-d.done
	d.core.stop(ctx)
	if err := d.machine.Close(); err != nil {
		d.log.Error("saving the simulated server", "error", err)
	}
}

// loopback refuses addresses other machines could reach, because racksail
// dev signs everyone in as the admin and serves simulated sites.
func loopback(flag, addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s %q: %w", flag, addr, err)
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("%s %s isn't a loopback address; racksail dev signs everyone in as the admin, so it only listens on 127.0.0.1, ::1 or localhost", flag, addr)
	}
	return nil
}
