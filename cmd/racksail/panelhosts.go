package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io/fs"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
)

// The edge serves the panel at the server's shared public addresses as
// well as under its hostname, which has it keep a short-lived certificate
// from Let's Encrypt for each address. The panel's own port serves the
// certificates the edge keeps for it in place of the one the panel made
// itself. The edge only runs while it serves sites, so until it does, and
// at addresses that aren't public, the panel's own certificate stays. The
// edge is told all this in turn, since it serves the apps at ports of the
// server the way the panel serves itself.

// panelRefresh is how often the panel looks again at the addresses it is
// reached at, and fetches the certificates the edge renewed.
const panelRefresh = 5 * time.Minute

// panelEdge is what the panel asks of the edge about its own route.
type panelEdge interface {
	SetPanel(ctx context.Context, route *edge.Route) error
	SetPanelTLS(ctx context.Context, t edge.PanelTLS) error
	ExportCertificate(ctx context.Context, subject string) (edge.ExportedCertificate, error)
}

var _ panelEdge = (*edge.Link)(nil)

// panelHosts keeps the panel's route on the edge at its hostname and the
// server's shared public addresses, and the certificates the edge keeps for
// them, which the panel's port serves.
type panelHosts struct {
	cfg    config.Config
	socket bool
	edge   panelEdge
	// addresses lists the server's shared addresses.
	addresses func(ctx context.Context) ([]capabilities.NetworkAddress, error)
	// public says which addresses a public CA certifies.
	public func(netip.Addr) bool
	// serve says whether the panel's port serves the edge's certificates:
	// not when it has one configured, or speaks plain HTTP.
	serve bool
	log   *slog.Logger
	now   func() time.Time

	// sent are the hosts of the route the edge has; only refresh uses it.
	sent []string

	mu sync.RWMutex
	// own is the panel's own certificate, served when the edge has none.
	own *tls.Certificate
	// certs are the edge's certificates by subject, and at the subject a
	// connection that arrives at each of the server's addresses is for.
	certs map[string]*tls.Certificate
	at    map[netip.Addr]string
}

// newPanelHosts starts from the route edgeLink gave the link, under the
// panel's hostname alone; the addresses come with the first refresh.
func newPanelHosts(cfg config.Config, socket bool, e panelEdge, addresses func(context.Context) ([]capabilities.NetworkAddress, error), public func(netip.Addr) bool, log *slog.Logger) *panelHosts {
	return &panelHosts{
		cfg: cfg, socket: socket, edge: e, addresses: addresses, public: public,
		serve: !cfg.Panel.Insecure && cfg.Panel.TLSCert == "", log: log, now: time.Now,
		sent: hostnameOf(cfg), certs: map[string]*tls.Certificate{}, at: map[netip.Addr]string{},
	}
}

// hostnameOf is the panel's hostname as the first of its route's hosts,
// or nothing when it has none of its own.
func hostnameOf(cfg config.Config) []string {
	h := strings.TrimSuffix(strings.ToLower(cfg.Panel.Hostname), ".")
	if h == "" || h == "localhost" {
		return nil
	}
	return []string{h}
}

// run refreshes now and then every so often, until ctx ends.
func (p *panelHosts) run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		p.refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// refresh sends the edge the panel's route when the addresses changed, and
// fetches the certificates the edge has for its hosts.
func (p *panelHosts) refresh(ctx context.Context) {
	list, err := p.addresses(ctx)
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("reading the server's addresses the panel is reached at", "error", err)
		}
		return
	}
	hosts, at := p.hostsOf(list)
	if !slices.Equal(hosts, p.sent) {
		route, err := panelRoute(p.cfg, p.socket, hosts)
		if err == nil {
			err = p.edge.SetPanel(ctx, route)
		}
		if err != nil {
			p.log.Warn("the edge won't serve the panel at its hostname and addresses", "hosts", hosts, "error", err)
		} else {
			p.sent = hosts
		}
	}
	if !p.serve {
		p.tellEdge(ctx, nil, nil)
		return
	}
	p.tellEdge(ctx, hosts, at)
	certs := map[string]*tls.Certificate{}
	for _, h := range hosts {
		cert, err := p.fetch(ctx, h)
		if err == nil {
			certs[h] = cert
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) && ctx.Err() == nil {
			p.log.Warn("fetching the edge's certificate for the panel", "subject", h, "error", err)
		}
		// One fetched before keeps serving while it lasts, as when the
		// edge stopped with the last site.
		if old := p.cert(h); old != nil && p.now().Before(old.Leaf.NotAfter) {
			certs[h] = old
		}
	}
	p.mu.Lock()
	p.certs, p.at = certs, at
	p.mu.Unlock()
}

// tellEdge tells the edge how the panel serves itself: its own certificate,
// and the hosts and addresses it serves the edge's at instead.
func (p *panelHosts) tellEdge(ctx context.Context, hosts []string, at map[netip.Addr]string) {
	p.mu.RLock()
	own := p.own
	p.mu.RUnlock()
	if own == nil {
		return
	}
	t, err := edge.NewPanelTLS(*own, hosts, at)
	if err == nil {
		err = p.edge.SetPanelTLS(ctx, t)
	}
	if err != nil && ctx.Err() == nil {
		p.log.Warn("telling the edge which certificate apps at ports of the server have", "error", err)
	}
}

// hostsOf returns the hosts of the panel's route, its hostname first, and
// the host a connection that arrives at each of the server's addresses is
// for: the public address NAT maps it to, when it does.
func (p *panelHosts) hostsOf(list []capabilities.NetworkAddress) ([]string, map[netip.Addr]string) {
	hosts := hostnameOf(p.cfg)
	at := map[netip.Addr]string{}
	for _, a := range list {
		reached := a.Reached().Unmap()
		if !reached.IsValid() || !p.public(reached) {
			continue
		}
		s := reached.String()
		if !slices.Contains(hosts, s) {
			hosts = append(hosts, s)
		}
		at[a.IP.Unmap()], at[reached] = s, s
	}
	return hosts, at
}

// fetch returns the edge's certificate for a subject; fs.ErrNotExist says
// it has none, or doesn't run.
func (p *panelHosts) fetch(ctx context.Context, subject string) (*tls.Certificate, error) {
	out, err := p.edge.ExportCertificate(ctx, subject)
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair([]byte(out.Certificate), []byte(out.Key))
	if err != nil {
		return nil, err
	}
	if !p.now().Before(pair.Leaf.NotAfter) {
		return nil, fs.ErrNotExist
	}
	return &pair, nil
}

func (p *panelHosts) cert(subject string) *tls.Certificate {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.certs[subject]
}

// tlsConfig is the panel's port's TLS: the configured certificate alone,
// or else the edge's certificate for the name the client asked for or
// the address it reached, and the panel's own when the edge has none.
func (p *panelHosts) tlsConfig(own tls.Certificate) *tls.Config {
	p.mu.Lock()
	p.own = &own
	p.mu.Unlock()
	if !p.serve {
		return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{own}}
	}
	// Without Certificates, crypto/tls asks GetCertificate about clients
	// that send no name too, as clients reaching an address do.
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: p.certificate}
}

// certificate implements tls.Config.GetCertificate.
func (p *panelHosts) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	// A name the edge has no certificate for gets the panel's own, which
	// names the hostname and which the racksail command trusts.
	if cert := p.certs[edge.PanelSubject(hello, p.at)]; cert != nil && p.now().Before(cert.Leaf.NotAfter) {
		return cert, nil
	}
	if p.own == nil {
		return nil, errors.New("the panel has no certificate yet")
	}
	return p.own, nil
}
