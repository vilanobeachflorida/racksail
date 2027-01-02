package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coreos/go-systemd/v22/activation"
	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/ownca"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

func newPanelCommand() *cobra.Command {
	var configPath string
	cmd := &cobra.Command{
		Use:   "panel",
		Short: "Run the panel: API, web UI, state and the change pipeline",
		Long: "Runs the panel as the racksail user. It serves the API and the web UI over HTTPS on port 8443, " +
			"keeps the desired state, and asks the agent to change the machine.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig(configPath)
			if err != nil {
				return err
			}
			return runPanel(cmd.Context(), cfg, cmd.ErrOrStderr(), useLogger(os.Stderr, cfg.Log))
		},
	}
	addConfigFlag(cmd, &configPath)
	return cmd
}

// runPanel runs the panel until ctx ends, and writes the address to set a
// new server up at to errOut.
func runPanel(ctx context.Context, cfg config.Config, errOut io.Writer, log *slog.Logger) error {
	started := startingUp()
	// The edge reaches the panel over the Unix socket systemd passes
	// in, where requests carry a forwarded client address the panel
	// believes, and add-ons call it over another. Started by hand, or
	// by units from before the sockets, there are none: the panel only
	// serves its own port, and the edge reaches it there.
	sockets, err := panelSockets(log)
	if err != nil {
		return err
	}
	if sockets.edge == nil {
		log.Info("no edge socket from systemd; the panel serves its own port only, which the edge reaches it on")
	}
	agentClient := agent.DialUnix(cfg.Agent.Socket)
	// Without its data a server that runs from a USB stick has no
	// panel, only a page that says what is missing. The sockets lead
	// to neither.
	stick, err := stickStart()
	if err != nil {
		return err
	}
	if stick != nil && stick.Phase == usb.PhaseWaiting {
		sockets.close()
		started(ctx)
		return serveWaiting(ctx, cfg, *stick, agentClient, log)
	}
	link := edgeLink(ctx, cfg, agentClient, sockets.edge != nil, log)
	defer link.Close()
	reach := outside{visits: visitClient(servedHere(link))}
	c, err := newCore(ctx, cfg, log, agentClient, link, sockets, reach, stick != nil)
	if err != nil {
		return err
	}
	defer c.stop(context.WithoutCancel(ctx))
	if err := c.bootstrap(ctx, errOut); err != nil {
		return err
	}
	// The server's own certificate authority certifies the edge's private
	// names too.
	defer edge.DefaultAnswers.SetSigner(c.services.OwnCA)()
	// The edge serves the panel at the server's addresses too, and
	// the certificates it keeps for them reach the panel's port.
	hosts := newPanelHosts(cfg, sockets.edge != nil, link, c.services.OwnCA, c.serverAddresses, system.PublicAddress, c.visitors.stranger, log)
	c.front = hosts
	// The panel's own certificate serves the apps at ports of the server
	// too, which speak HTTPS even when the panel itself doesn't.
	panelTLS, err := hosts.tlsConfig(ctx)
	if err != nil {
		if !cfg.Panel.Insecure {
			return err
		}
		log.Warn("apps at ports of the server have no certificate", "error", err)
	}
	c.background(func(ctx context.Context) { hosts.run(ctx, panelRefresh) })
	c.serveConsoleRequests(ctx)
	apiServer, err := c.apiServer(c.identity, false)
	if err != nil {
		return err
	}
	if len(cfg.Panel.AllowFrom) > 0 {
		log.Info("the panel only accepts requests from panel.allow_from", "networks", cfg.Panel.AllowFrom)
	}
	if sockets.edge != nil {
		servePanelSocket(ctx, sockets.edge, c.handler(apiServer), log)
	}
	srv := newHTTPServer(cfg.Panel.Listen, c.handler(apiServer), apiServer, log)
	started(ctx)
	if cfg.Panel.Insecure {
		return serveUntilDone(ctx, srv, false)
	}
	srv.TLSConfig = panelTLS
	log.Info("panel listening", "address", "https://"+cfg.Panel.Listen)
	return serveUntilDone(ctx, srv, true)
}

// passedSockets are the Unix sockets systemd passes the panel, each nil
// when it passed none, as for a panel started by hand, by units from before
// the socket or by racksail dev.
type passedSockets struct {
	// edge is racksail-panel.socket's, where the edge reaches the panel.
	edge net.Listener
	// addons is racksail-addons.socket's, where add-ons call the panel.
	addons net.Listener
}

func (s passedSockets) close() {
	for _, ln := range []net.Listener{s.edge, s.addons} {
		if ln != nil {
			ln.Close()
		}
	}
}

// panelSockets returns the sockets systemd passes in, told apart by the
// names of the units they come from, which systemd passes with them. Any
// other socket is closed: the panel believes where requests on the edge's
// socket say they come from, so no other socket may be taken for that one.
func panelSockets(log *slog.Logger) (passedSockets, error) {
	named, err := activation.ListenersWithNames()
	if err != nil {
		return passedSockets{}, err
	}
	var s passedSockets
	for name, listeners := range named {
		for _, ln := range listeners {
			_, unix := ln.Addr().(*net.UnixAddr)
			switch {
			case unix && name == system.PanelSocketUnit && s.edge == nil:
				s.edge = ln
			case unix && name == system.AddonsSocketUnit && s.addons == nil:
				s.addons = ln
			default:
				log.Warn("the panel doesn't take a socket systemd passed in", "name", name, "address", ln.Addr().String())
				ln.Close()
			}
		}
	}
	return s, nil
}

// servePanelSocket answers the panel's API on the Unix socket systemd passes
// in for the edge, with handler. Requests that arrive there are the only
// ones whose forwarded client address the panel believes, since account
// sandboxes can't reach /run/racksail. The socket server shuts down with
// ctx.
func servePanelSocket(ctx context.Context, ln net.Listener, handler http.Handler, log *slog.Logger) {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	log.Info("panel answering the edge", "socket", ln.Addr())
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("serving the panel's edge socket", "error", err)
		}
	}()
	context.AfterFunc(ctx, func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			srv.Close()
		}
	})
}

// edgeLink is how the panel reaches the edge, which systemd starts on the
// first request to its socket: only once modules route something through
// it. The panel then answers the edge's questions, such as which names may
// have on-demand certificates, is served under its own hostname and at the
// server's addresses on 443, and has the edge start at boot. socket says
// whether the panel answers the edge on the socket systemd passed in.
func edgeLink(ctx context.Context, cfg config.Config, agentClient agent.Client, socket bool, log *slog.Logger) *edge.Link {
	opts := edge.LinkOptions{
		Client: edge.DialAdmin(cfg.Edge.Socket), Responder: edge.DefaultAnswers, Signs: true, Log: log,
		Running: func(ctx context.Context) (bool, error) {
			st, err := agent.UnitStatus.Call(ctx, agentClient, agent.UnitStatusInput{Name: system.EdgeUnit}, agent.CallOptions{})
			return st.Active() || st.ActiveState == "activating", err
		},
		Boot: func(ctx context.Context, start bool) error {
			in := agent.UnitsInput{Names: []string{system.EdgeUnit}}
			op := agent.DisableUnits
			if start {
				op = agent.EnableUnits
			}
			_, err := op.Call(ctx, agentClient, in, agent.CallOptions{})
			return err
		},
	}
	// The server's addresses join the hostname once the panel has read
	// them; see panelHosts.
	route, err := panelRoute(cfg, socket, hostnameOf(cfg))
	if err != nil {
		log.Warn("the edge won't serve the panel under its hostname", "hostname", cfg.Panel.Hostname, "error", err)
	}
	opts.Panel = route
	return edge.NewLink(ctx, opts)
}

// panelRoute is the route that serves the panel at hosts, its hostname and
// the server's addresses, or nil without any. The edge reaches the panel
// over the Unix socket systemd creates, when the panel answers on it, so
// the panel can tell the edge's requests from a site's; otherwise over the
// panel's own port, which keeps the route working for a panel started
// without the socket.
func panelRoute(cfg config.Config, socket bool, hosts []string) (*edge.Route, error) {
	if len(hosts) == 0 {
		return nil, nil
	}
	path := ""
	if socket {
		path = system.PanelSocket
	}
	route, err := edge.PanelRouteAt(hosts, cfg.Panel.Listen, path, !cfg.Panel.Insecure)
	if err != nil {
		return nil, err
	}
	return &route, nil
}

// configuredCertificate is the certificate the panel's settings name, nil
// when they name none.
func configuredCertificate(cfg config.Config) (*tls.Certificate, error) {
	if cfg.Panel.TLSCert == "" {
		return nil, nil
	}
	pair, err := tls.LoadX509KeyPair(cfg.Panel.TLSCert, cfg.Panel.TLSKey)
	if err != nil {
		return nil, err
	}
	return &pair, nil
}

// storedCertificate is the certificate the panel had last, or one it makes
// for this machine by itself, when the server's certificate authority is out
// of reach.
func storedCertificate(cfg config.Config) (*tls.Certificate, error) {
	var hosts []string
	if cfg.Panel.Hostname != "" {
		hosts = append(hosts, cfg.Panel.Hostname)
	}
	if name, err := os.Hostname(); err == nil {
		hosts = append(hosts, name)
	}
	for _, a := range interfaceAddresses() {
		hosts = append(hosts, a.String())
	}
	return ownca.Stored(filepath.Join(cfg.Paths.State, "tls"), hosts, time.Now())
}

// bridges start the names of the interfaces container and VM software
// makes, whose addresses only what runs on the server reaches it at.
var bridges = []string{"docker", "br-", "podman", "cni-", "incusbr", "lxdbr", "virbr", "veth"}

// interfaceAddresses are the addresses others reach the machine at, but for
// those that come and go.
func interfaceAddresses() []netip.Addr {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var passing []netip.Addr
	if f, err := os.Open(inet6File); err == nil {
		passing = passingAddresses(f)
		f.Close()
	}
	var out []netip.Addr
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || slices.ContainsFunc(bridges, func(b string) bool { return strings.HasPrefix(i.Name, b) }) {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.IsGlobalUnicast() {
				if addr, ok := netip.AddrFromSlice(n.IP); ok && !slices.Contains(passing, addr.Unmap()) {
					out = append(out, addr.Unmap())
				}
			}
		}
	}
	return out
}

// inet6File lists the machine's IPv6 addresses with their flags, in the
// part of /proc about the panel itself, which is all it sees of that.
const inet6File = "/proc/self/net/if_inet6"

// Flags of the addresses there, from the kernel's linux/if_addr.h.
const (
	addressTemporary = 0x01
	addressPermanent = 0x80
)

// passingAddresses are the IPv6 addresses in inet6File that a machine has
// for a while only: those it makes up for its privacy, a new one every day,
// and public ones in a network that is lent to it, which many providers
// change as often.
func passingAddresses(r io.Reader) []netip.Addr {
	var out []netip.Addr
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		// The address, the interface's number, the prefix's length, the
		// scope, the flags and the interface's name.
		f := strings.Fields(sc.Text())
		if len(f) != 6 {
			continue
		}
		raw, err := hex.DecodeString(f[0])
		if err != nil {
			continue
		}
		flags, err := strconv.ParseUint(f[4], 16, 32)
		if err != nil {
			continue
		}
		addr, ok := netip.AddrFromSlice(raw)
		if ok && (flags&addressTemporary != 0 || flags&addressPermanent == 0 && system.PublicAddress(addr)) {
			out = append(out, addr)
		}
	}
	return out
}

// serveUntilDone serves until ctx is done, then shuts down gracefully.
func serveUntilDone(ctx context.Context, srv *http.Server, secure bool) error {
	errs := make(chan error, 1)
	go func() {
		var err error
		if secure {
			err = srv.ListenAndServeTLS("", "")
		} else {
			err = srv.ListenAndServe()
		}
		errs <- err
	}()
	select {
	case err := <-errs:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serving %s: %w", srv.Addr, err)
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		// Whatever is still going on is cut off, so nothing is left
		// answering once the panel's database closes.
		srv.Close()
		return fmt.Errorf("shutting down %s: %w", srv.Addr, err)
	}
	return nil
}
