package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/ownca"
)

// The edge serves the panel at the server's shared public addresses as
// well as under its hostname, which has it keep a short-lived certificate
// from Let's Encrypt for each address. The panel's own port serves the
// certificates the edge keeps for it in place of the one it has from the
// server's own certificate authority. The edge only runs while it serves
// sites, so until it does, and at addresses that aren't public, the panel's
// own certificate stays. The edge is told all this in turn, since it serves
// the apps at ports of the server the way the panel serves itself.

// panelRefresh is how often the panel looks again at the addresses it is
// reached at, and fetches the certificates the edge renewed.
const panelRefresh = 5 * time.Minute

// maxNames is how many names and addresses the panel's own certificate has
// besides those the server knows it goes by.
const maxNames = 16

// panelEdge is what the panel asks of the edge about its own route.
type panelEdge interface {
	SetPanel(ctx context.Context, route *edge.Route) error
	SetPanelTLS(ctx context.Context, t edge.PanelTLS) error
	ExportCertificate(ctx context.Context, subject string) (edge.ExportedCertificate, error)
}

var _ panelEdge = (*edge.Link)(nil)

// panelCA gives the panel certificates of its own.
type panelCA interface {
	Refresh(ctx context.Context, addresses []netip.Addr, also ...string) error
	Authority() []byte
	Certificate() *tls.Certificate
	For(hello *tls.ClientHelloInfo) *tls.Certificate
	ForStranger(host string) *tls.Certificate
	Elsewhere(hosts []string)
}

var _ panelCA = (*ownca.Service)(nil)

// panelHosts keeps the panel's route on the edge at its hostname and the
// server's shared public addresses, and the certificates the edge keeps for
// them, which the panel's port serves.
type panelHosts struct {
	cfg    config.Config
	socket bool
	edge   panelEdge
	ca     panelCA
	// addresses lists the server's addresses as the network module keeps
	// them, and interfaces those the machine has at the moment.
	addresses  func(ctx context.Context) ([]capabilities.NetworkAddress, error)
	interfaces func() []netip.Addr
	// public says which addresses a public CA certifies, and stranger which
	// are of people on the internet, outside the networks the server is in;
	// nil takes nobody's for one.
	public   func(netip.Addr) bool
	stranger func(netip.Addr) bool
	// serve says whether the panel's port serves the edge's certificates:
	// not when it has one configured, or speaks plain HTTP.
	serve bool
	log   *slog.Logger
	now   func() time.Time

	// sent are the hosts of the route the edge has; only refresh uses it.
	sent []string
	// woken has run refresh at once.
	woken chan struct{}

	mu sync.RWMutex
	// names are the names and addresses people reached the panel at that
	// its own certificate didn't have.
	names []string
	// own is the panel's own certificate, served when the edge has none:
	// the configured one, or the one from the server's authority.
	own *tls.Certificate
	// certs are the edge's certificates by subject, and at the subject a
	// connection that arrives at each of the server's addresses is for.
	certs map[string]*tls.Certificate
	at    map[netip.Addr]string
}

// newPanelHosts starts from the route edgeLink gave the link, under the
// panel's hostname alone; the addresses come with the first refresh.
func newPanelHosts(cfg config.Config, socket bool, e panelEdge, ca panelCA, addresses func(context.Context) ([]capabilities.NetworkAddress, error), public, stranger func(netip.Addr) bool, log *slog.Logger) *panelHosts {
	return &panelHosts{
		cfg: cfg, socket: socket, edge: e, ca: ca, addresses: addresses, interfaces: interfaceAddresses, public: public, stranger: stranger,
		serve: !cfg.Panel.Insecure && cfg.Panel.TLSCert == "", log: log, now: time.Now,
		sent: hostnameOf(cfg), woken: make(chan struct{}, 1), certs: map[string]*tls.Certificate{}, at: map[netip.Addr]string{},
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
		case <-p.woken:
		}
	}
}

// reached hears of a request of someone who is signed in. A router may call
// the server something it never hears of. The panel's port has a certificate
// made for such a name as it is asked for, but the apps at ports of the
// server have the panel's own, so the name joins that. The edge gets that
// one with its key, and a request can name any host at all, such as the
// router. So it takes someone who may do as they like with the authority,
// as manages reports.
func (p *panelHosts) reached(r *http.Request, manages func() bool) {
	host := edge.NormalizeHost(r.Host)
	if p.cfg.Panel.TLSCert != "" || overEdge(r) || !ownca.Private(host) || p.covers(host) || !manages() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.names) == maxNames || slices.Contains(p.names, host) {
		return
	}
	p.names = append(p.names, host)
	select {
	case p.woken <- struct{}{}:
	default:
	}
}

// covers reports whether the panel's own certificate has a host, or gets it
// anyway.
func (p *panelHosts) covers(host string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return slices.Contains(p.names, host) || p.own != nil && p.own.Leaf.VerifyHostname(host) == nil
}

// strict reports whether browsers are told to use nothing but HTTPS with
// the host a request names, which they then do for a year and at every port
// of it, letting nobody past a warning. So it takes a name on the internet
// with a certificate every browser trusts. At home, an app may well speak
// plain HTTP at another port of the server, and devices no longer trust the
// server's own authority once it is made anew.
func (p *panelHosts) strict(r *http.Request) bool {
	host := edge.NormalizeHost(r.Host)
	if p.cfg.Panel.Insecure || !edge.PublicName(host) {
		return false
	}
	// The edge has a certificate for what it passes on.
	if overEdge(r) || p.cfg.Panel.TLSCert != "" {
		return true
	}
	cert := p.cert(host)
	return cert != nil && p.now().Before(cert.Leaf.NotAfter)
}

// overEdge reports whether a request came in through the edge, which
// reaches the panel at a socket nothing else gets to.
func overEdge(r *http.Request) bool {
	at, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	return ok && at.Network() == "unix"
}

// refresh sees to the panel's own certificate, sends the edge the panel's
// route when the addresses changed, and fetches the certificates the edge
// has for its hosts.
func (p *panelHosts) refresh(ctx context.Context) {
	list, err := p.addresses(ctx)
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("reading the server's addresses the panel is reached at", "error", err)
		}
		return
	}
	if err := p.refreshOwn(ctx, list); err != nil && ctx.Err() == nil {
		p.log.Warn("the server's certificate authority can't be used, so browsers may warn about the panel", "error", err)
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
	certs := map[string]*tls.Certificate{}
	theirs := make([]string, 0, len(hosts))
	for _, h := range hosts {
		cert, err := p.fetch(ctx, h)
		if err == nil && stopgap(h, cert) {
			continue
		}
		theirs = append(theirs, h)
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
	p.tellEdge(ctx, theirs, at)
	p.mu.Lock()
	p.certs, p.at = certs, at
	p.mu.Unlock()
	p.ca.Elsewhere(slices.Collect(maps.Keys(certs)))
}

// stopgap reports whether the edge's certificate for a name on a private
// network comes from its local CA, which no device trusts, unlike the
// server's own authority the panel's certificate comes from.
func stopgap(host string, cert *tls.Certificate) bool {
	_, err := netip.ParseAddr(host)
	return err != nil && edge.IssuedByLocalCA(cert.Leaf.Issuer.CommonName)
}

// refreshOwn has the server's authority certify the panel for the names and
// addresses the server has now.
func (p *panelHosts) refreshOwn(ctx context.Context, list []capabilities.NetworkAddress) error {
	p.mu.RLock()
	names := slices.Clone(p.names)
	p.mu.RUnlock()
	if err := p.ca.Refresh(ctx, p.ownAddresses(list), names...); err != nil {
		return err
	}
	if p.cfg.Panel.TLSCert == "" {
		p.serveOwn(p.ca.Certificate())
	}
	return nil
}

// ownAddresses are the addresses the panel's own certificate is for: those
// the machine has now, which a router may change any day, and the shared
// ones the network module knows of, with what NAT maps to them. A public
// one that is there for something else, such as an account, doesn't tell
// its visitors which server it belongs to.
func (p *panelHosts) ownAddresses(list []capabilities.NetworkAddress) []netip.Addr {
	other := map[netip.Addr]bool{}
	var known []netip.Addr
	for _, a := range list {
		if a.Role != capabilities.AddressShared {
			other[a.IP.Unmap()] = p.public(a.IP.Unmap())
			continue
		}
		known = append(known, a.IP.Unmap())
		if a.Public.IsValid() {
			known = append(known, a.Public.Unmap())
		}
	}
	var out []netip.Addr
	for _, ip := range slices.Concat(p.interfaces(), known) {
		if !other[ip] && !slices.Contains(out, ip) {
			out = append(out, ip)
		}
	}
	return out
}

func (p *panelHosts) serveOwn(own *tls.Certificate) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.own = own
}

// tellEdge tells the edge how the panel serves itself: its own certificate,
// the ones for people on the internet, and the hosts and addresses it serves
// the edge's at instead. The server's own authority goes along, for the
// names the edge serves on private networks.
func (p *panelHosts) tellEdge(ctx context.Context, hosts []string, at map[netip.Addr]string) {
	p.mu.RLock()
	own := p.own
	p.mu.RUnlock()
	if own == nil {
		return
	}
	t, err := edge.NewPanelTLS(*own, p.ca.Authority(), hosts, at, p.forStrangers(own)...)
	if err == nil {
		err = p.edge.SetPanelTLS(ctx, t)
	}
	if err != nil && ctx.Err() == nil {
		p.log.Warn("telling the edge which certificate apps at ports of the server have", "error", err)
	}
}

// forStrangers are the certificates people on the internet get in place of
// the panel's own at ports of the server: one for each of its names and
// public addresses, and last the one that names nothing. A certificate from
// the settings is for everyone.
func (p *panelHosts) forStrangers(own *tls.Certificate) []*tls.Certificate {
	if p.cfg.Panel.TLSCert != "" {
		return nil
	}
	var asked []string
	for _, name := range own.Leaf.DNSNames {
		if name != "localhost" {
			asked = append(asked, name)
		}
	}
	for _, ip := range own.Leaf.IPAddresses {
		if addr, ok := netip.AddrFromSlice(ip); ok && p.public(addr.Unmap()) {
			asked = append(asked, addr.Unmap().String())
		}
	}
	var out []*tls.Certificate
	for _, host := range append(asked, "") {
		cert := p.ca.ForStranger(host)
		if cert == nil {
			return nil
		}
		out = append(out, cert)
	}
	return out
}

// hostsOf returns the hosts of the panel's route, its hostname first, and
// the host a connection that arrives at each of the server's addresses is
// for: the public address NAT maps it to, when it does.
func (p *panelHosts) hostsOf(list []capabilities.NetworkAddress) ([]string, map[netip.Addr]string) {
	hosts := hostnameOf(p.cfg)
	at := map[netip.Addr]string{}
	for _, a := range list {
		reached := a.Reached().Unmap()
		if a.Role != capabilities.AddressShared || !reached.IsValid() || !p.public(reached) {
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
func (p *panelHosts) tlsConfig(ctx context.Context) (*tls.Config, error) {
	own, err := configuredCertificate(p.cfg)
	if err != nil {
		return nil, err
	}
	if own != nil {
		p.serveOwn(own)
		return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{*own}}, nil
	}
	list, err := p.addresses(ctx)
	if err == nil {
		err = p.refreshOwn(ctx, list)
	}
	if err != nil {
		p.log.Warn("the server's certificate authority can't be used yet, so browsers may warn about the panel", "error", err)
		if own, err = storedCertificate(p.cfg); err != nil {
			return nil, err
		}
		p.serveOwn(own)
	}
	// Without Certificates, crypto/tls asks GetCertificate about clients
	// that send no name too, as clients reaching an address do.
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: p.certificate}, nil
}

// certificate implements tls.Config.GetCertificate.
func (p *panelHosts) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	// A name the edge has no certificate for gets one from the server's
	// authority, which the racksail command trusts, as do the devices that
	// were told to.
	subject := edge.PanelSubject(hello, p.at)
	if cert := p.certs[subject]; cert != nil && p.now().Before(cert.Leaf.NotAfter) {
		return cert, nil
	}
	if p.stranger != nil && p.stranger(edge.Caller(hello)) {
		if cert := p.ca.ForStranger(subject); cert != nil {
			return cert, nil
		}
	}
	if cert := p.ca.For(hello); cert != nil {
		return cert, nil
	}
	if p.own == nil {
		return nil, errors.New("the panel has no certificate yet")
	}
	return p.own, nil
}
