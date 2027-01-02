package ownca

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Options configure a Service.
type Options struct {
	// Secrets keep the authority, as a secret of the resource Owner names:
	// the server's own.
	Secrets secrets.Store
	Owner   func(ctx context.Context) (store.ID, error)
	// Dir keeps the panel's certificate and key, for what needs them while
	// the panel doesn't run: the racksail command, and the page a server
	// shows whose USB stick started without its data.
	Dir string
	// Hostname is the panel's own host name, when its settings give one.
	Hostname string
	// Configured says that the panel's settings name a certificate, which
	// the panel then serves instead of this one.
	Configured bool
	// Host is the server's name, and Search are the domains its network
	// looks names up in; the machine's own when nil.
	Host   func() (string, error)
	Search func() []string
	Log    *slog.Logger
	Now    func() time.Time
}

// Service keeps the authority, and the certificate it gives the panel for
// the names and addresses the server has at the moment.
type Service struct {
	opts Options

	// changing is held while the authority or the certificate is replaced.
	changing sync.Mutex

	mu    sync.RWMutex
	ca    *authority
	given time.Time
	own   *tls.Certificate
	// refreshed says that Refresh ran, with these addresses and other names,
	// and unread that it couldn't read the authority the secrets hold.
	refreshed bool
	addresses []netip.Addr
	also      []string
	unread    bool
	// uncovered are the server's names and addresses the authority may not
	// certify, and elsewhere those another authority certifies.
	uncovered []string
	elsewhere []string
	// others are the certificates made for names and addresses the panel
	// was asked for that its own certificate doesn't have.
	others map[string]*tls.Certificate
}

// kept is the authority as the secrets hold it.
type kept struct {
	Certificate string `json:"certificate"`
	Key         string `json:"key"`
	// Given is when the first device got its file.
	Given time.Time `json:"given,omitzero"`
}

// secretName is the authority's among the server's secrets.
const secretName = "certificate-authority"

// maxOthers is how many certificates are kept for other names and
// addresses. Anyone who reaches the panel can ask for some.
const maxOthers = 64

// New returns a Service, which has no authority before Refresh.
func New(opts Options) *Service {
	if opts.Host == nil {
		opts.Host = os.Hostname
	}
	if opts.Search == nil {
		opts.Search = searchDomains
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Service{opts: opts, others: map[string]*tls.Certificate{}}
}

// Refresh sees to it that the panel's certificate has every name the server
// goes by and the addresses it has now, and lasts. The names and addresses
// in also, which people were seen to reach the server at, join them as far
// as the authority may certify them.
//
// Once a device may trust the authority, only Replace makes another, even
// when it isn't valid by the server's clock, which may be what is wrong.
// Until then there is a new one whenever it couldn't certify one of the
// server's names and addresses, or isn't valid for much longer.
func (s *Service) Refresh(ctx context.Context, addresses []netip.Addr, also ...string) error {
	s.changing.Lock()
	defer s.changing.Unlock()
	now := s.opts.Now()
	s.mu.Lock()
	s.refreshed, s.addresses, s.also = true, slices.Clone(addresses), slices.Clone(also)
	ca, given, own := s.ca, s.given, s.own
	s.mu.Unlock()
	hosts := s.hosts(addresses)
	if ca == nil {
		var err error
		ca, given, err = s.load(ctx)
		s.mu.Lock()
		s.unread = err != nil
		s.mu.Unlock()
		if err != nil {
			return err
		}
	}
	if ca == nil || given.IsZero() && (ca.state(now) != Valid || slices.ContainsFunc(hosts, func(h string) bool { return !ca.permits(h) })) {
		var err error
		if ca, err = s.replace(ctx, hosts, now); err != nil {
			return err
		}
		given = time.Time{}
	}
	return s.certify(ca, given, own, hosts, now)
}

// certify gives the panel a certificate for hosts and the other names
// people reach the server at, unless own already is one.
func (s *Service) certify(ca *authority, given time.Time, own *tls.Certificate, hosts []string, now time.Time) error {
	var covered, uncovered []string
	for _, h := range hosts {
		if ca.permits(h) {
			covered = append(covered, h)
		} else {
			uncovered = append(uncovered, h)
		}
	}
	for _, h := range s.also {
		if h = plainHost(h); h != "" && ca.permits(h) && !slices.Contains(covered, h) {
			covered = append(covered, h)
		}
	}
	if own == nil {
		if pair, err := tls.LoadX509KeyPair(files(s.opts.Dir)); err == nil {
			own = &pair
		}
	}
	if own == nil || !ca.issued(own) || ca.stale(own.Leaf, now) || slices.ContainsFunc(covered, func(h string) bool { return !names(own, h) }) {
		var err error
		if own, err = ca.issue(covered, ca.clock(now, own)); err != nil {
			return err
		}
		if err := save(s.opts.Dir, own); err != nil {
			// The panel serves it all the same.
			s.opts.Log.Warn("keeping the panel's certificate", "dir", s.opts.Dir, "error", err)
		}
		s.opts.Log.Info("made the panel's certificate", "for", covered)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ca != ca {
		clear(s.others)
	}
	s.ca, s.given, s.own, s.uncovered, s.unread = ca, given, own, uncovered, false
	return nil
}

// names reports whether a certificate is for a name or an address.
func names(cert *tls.Certificate, host string) bool { return cert.Leaf.VerifyHostname(host) == nil }

// Certificate is the panel's certificate, nil before the first Refresh.
func (s *Service) Certificate() *tls.Certificate {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.own
}

// For is the certificate for a connection to the panel: its own, or one
// made for the name the client asked for or the address it reached when
// its own doesn't have that. A router may well call the server something
// the server never hears about.
func (s *Service) For(hello *tls.ClientHelloInfo) *tls.Certificate {
	host := asked(hello)
	now := s.opts.Now()
	s.mu.RLock()
	ca, own, other := s.ca, s.own, s.others[host]
	s.mu.RUnlock()
	// A browser that was told to go past its warning about one certificate
	// warns about the next, so a name keeps the one it has.
	if other != nil && !ca.stale(other.Leaf, now) {
		return other
	}
	if own == nil || host == "" || names(own, host) || !ca.permits(host) {
		return own
	}
	made, err := ca.issue([]string{host}, ca.clock(now, own))
	if err != nil {
		s.opts.Log.Warn("making a certificate for a name the panel was asked for", "name", host, "error", err)
		return own
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ca != ca {
		return s.own
	}
	if len(s.others) >= maxOthers {
		clear(s.others)
	}
	s.others[host] = made
	return made
}

// ForStranger is the certificate for a connection from the internet that
// asks for a name or an address of the server: for that alone. The panel's
// own tells what else the server is called and which addresses it has at
// home. Where the connection asks for nothing, as at the address of a router
// in front of the server, or for what the authority may not certify, the
// certificate names nothing. It is nil as long as the panel has none of its
// own.
func (s *Service) ForStranger(host string) *tls.Certificate {
	s.mu.RLock()
	ca, own := s.ca, s.own
	s.mu.RUnlock()
	if ca == nil || own == nil {
		return nil
	}
	if host = plainHost(host); host != "" && !ca.permits(host) {
		host = ""
	}
	cert, err := ca.alone(own, host)
	if err != nil {
		s.opts.Log.Warn("making a certificate for someone on the internet", "name", host, "error", err)
		return nil
	}
	return cert
}

// asked is the name a client asks for, or the address it reached when it
// names none, as browsers don't at an address.
func asked(hello *tls.ClientHelloInfo) string {
	if hello.ServerName != "" {
		return plainHost(hello.ServerName)
	}
	if hello.Conn == nil {
		return ""
	}
	local, ok := hello.Conn.LocalAddr().(*net.TCPAddr)
	if !ok {
		return ""
	}
	return local.AddrPort().Addr().Unmap().WithZone("").String()
}

// Status describes the authority and what its certificate for the panel is
// for.
type Status struct {
	Name        string
	Fingerprint string
	NotBefore   time.Time
	NotAfter    time.Time
	// State says whether it is valid by the server's clock, or that it
	// can't be read, when nothing but Panel is known.
	State State
	// Given is when its file was first downloaded, zero when it never was.
	Given time.Time
	// Panel says whether the panel serves the authority's certificate.
	Panel bool
	// Covers are the names and addresses of the server the panel's
	// certificate is for, and Uncovered those that have none, since the
	// authority may not certify them and no other one does.
	Covers    []string
	Uncovered []string
}

// Elsewhere tells the service at which of the server's names and addresses
// the panel serves another authority's certificate, as from Let's Encrypt.
func (s *Service) Elsewhere(hosts []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.elsewhere = slices.Clone(hosts)
}

// Status describes the authority, and reports whether there is one.
func (s *Service) Status() (Status, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.ca == nil {
		return Status{State: Unreadable, Panel: !s.opts.Configured}, s.unread
	}
	st := Status{
		Name: s.ca.cert.Subject.CommonName, Fingerprint: s.ca.fingerprint(), Given: s.given,
		NotBefore: s.ca.cert.NotBefore, NotAfter: s.ca.cert.NotAfter, State: s.ca.state(s.opts.Now()),
		Panel:  !s.opts.Configured,
		Covers: slices.Clone(s.own.Leaf.DNSNames),
	}
	for _, ip := range s.own.Leaf.IPAddresses {
		st.Covers = append(st.Covers, ip.String())
	}
	if s.opts.Configured {
		// The panel serves the certificate its settings name everywhere.
		return st, true
	}
	for _, h := range s.uncovered {
		if !slices.Contains(s.elsewhere, h) {
			st.Uncovered = append(st.Uncovered, h)
		}
	}
	return st, true
}

// ErrNone says that there is no authority, as while the panel can't keep
// one.
var ErrNone = errors.New("the server has no certificate authority of its own")

// File is the authority's certificate in PEM, for a device to trust, and
// the name to save it under. From then on the authority stays.
func (s *Service) File(ctx context.Context) (name string, data []byte, err error) {
	s.changing.Lock()
	defer s.changing.Unlock()
	s.mu.RLock()
	ca, given := s.ca, s.given
	s.mu.RUnlock()
	if ca == nil {
		return "", nil, ErrNone
	}
	if given.IsZero() {
		given = s.opts.Now().UTC().Truncate(time.Second)
		if err := s.keep(ctx, ca, given); err != nil {
			return "", nil, err
		}
		s.mu.Lock()
		s.given = given
		s.mu.Unlock()
	}
	name = "racksail"
	if host, err := s.opts.Host(); err == nil {
		if host, ok := hostName(host); ok && host != "racksail" {
			name += "-" + host
		}
	}
	return name + ".crt", ca.certPEM(), nil
}

// Authority is the authority's certificate in PEM, for those who go by it
// on the server itself, or nil while there is none.
func (s *Service) Authority() []byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.ca == nil {
		return nil
	}
	return s.ca.certPEM()
}

// maxNames is how many names and addresses one certificate may have.
const maxNames = 100

// SignCertificate certifies the key of a certificate request in PEM for the
// names and addresses it asks for, and returns the certificate with the
// authority's behind it. Nothing else in the request counts, so whoever
// asks gets the certificate of a server and never more. Which names they
// may ask for is for the caller to know.
func (s *Service) SignCertificate(request []byte) ([]byte, error) {
	s.mu.RLock()
	ca, own := s.ca, s.own
	s.mu.RUnlock()
	if ca == nil {
		return nil, ErrNone
	}
	block, _ := pem.Decode(request)
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		return nil, errors.New("there is no certificate request in it")
	}
	req, err := x509.ParseCertificateRequest(block.Bytes)
	if err == nil {
		err = req.CheckSignature()
	}
	if err != nil {
		return nil, fmt.Errorf("the certificate request: %w", err)
	}
	if _, ok := req.PublicKey.(*ecdsa.PublicKey); !ok {
		return nil, fmt.Errorf("the certificate request has a %s key, not an elliptic one", req.PublicKeyAlgorithm)
	}
	hosts := slices.Clone(req.DNSNames)
	for i, h := range hosts {
		name, ok := hostName(strings.TrimPrefix(h, "*."))
		if !ok {
			return nil, fmt.Errorf("the certificate request is for %q, which isn't a host name", h)
		}
		if strings.HasPrefix(h, "*.") {
			name = "*." + name
		}
		hosts[i] = name
	}
	for _, ip := range req.IPAddresses {
		hosts = append(hosts, ip.String())
	}
	if len(hosts) == 0 || len(hosts) > maxNames {
		return nil, fmt.Errorf("the certificate request is for %d names, not one to %d", len(hosts), maxNames)
	}
	for _, h := range hosts {
		if !ca.permits(h) {
			return nil, fmt.Errorf("the server's certificate authority can't certify %s", h)
		}
	}
	now := ca.clock(s.opts.Now(), own)
	tmpl, err := serverCertificate(hosts, now)
	if err != nil {
		return nil, err
	}
	// People who look at the certificate find the site's name on it, unless
	// that is longer than a common name may be.
	if tmpl.Subject.CommonName = hosts[0]; len(hosts[0]) > 64 {
		tmpl.Subject.CommonName = "Racksail"
	}
	tmpl.NotAfter = now.Add(siteValidity)
	der, err := ca.sign(tmpl, req.PublicKey)
	if err != nil {
		return nil, err
	}
	return append(certificatePEM(der), ca.certPEM()...), nil
}

// Replace makes a new authority for the names and addresses the server has
// now, which no device trusts until it gets the new file, and the panel's
// certificate with it.
func (s *Service) Replace(ctx context.Context) error {
	s.changing.Lock()
	defer s.changing.Unlock()
	now := s.opts.Now()
	s.mu.RLock()
	refreshed, addresses := s.refreshed, s.addresses
	s.mu.RUnlock()
	if !refreshed {
		return ErrNone
	}
	hosts := s.hosts(addresses)
	ca, err := s.replace(ctx, hosts, now)
	if err != nil {
		return err
	}
	return s.certify(ca, time.Time{}, nil, hosts, now)
}

// load reads the authority from the secrets, nil when they have none.
func (s *Service) load(ctx context.Context) (*authority, time.Time, error) {
	ref, err := s.ref(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	raw, err := s.opts.Secrets.Get(ctx, ref)
	if secrets.ErrNotFound.Is(err) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	var k kept
	if err := json.Unmarshal(raw, &k); err != nil {
		return nil, time.Time{}, err
	}
	ca, err := readAuthority([]byte(k.Certificate), []byte(k.Key))
	return ca, k.Given, err
}

// replace makes an authority for hosts, and keeps it.
func (s *Service) replace(ctx context.Context, hosts []string, now time.Time) (*authority, error) {
	host, err := s.opts.Host()
	if err != nil {
		return nil, err
	}
	ca, err := newAuthority(host, hosts, now)
	if err != nil {
		return nil, err
	}
	if err := s.keep(ctx, ca, time.Time{}); err != nil {
		return nil, err
	}
	s.opts.Log.Info("made the server's certificate authority", "name", ca.cert.Subject.CommonName, "fingerprint", ca.fingerprint())
	return ca, nil
}

func (s *Service) keep(ctx context.Context, ca *authority, given time.Time) error {
	ref, err := s.ref(ctx)
	if err != nil {
		return err
	}
	key, err := keyPEM(ca.key)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(kept{Certificate: string(ca.certPEM()), Key: string(key), Given: given})
	if err != nil {
		return err
	}
	return s.opts.Secrets.Put(ctx, ref, raw)
}

func (s *Service) ref(ctx context.Context) (secrets.Ref, error) {
	owner, err := s.opts.Owner(ctx)
	if err != nil {
		return "", err
	}
	return secrets.NewRef(owner, secretName), nil
}

// hosts are the names and addresses the panel's certificate is for: those
// that always mean this machine, the names it goes by, and its addresses.
func (s *Service) hosts(addresses []netip.Addr) []string {
	out := append([]string{"localhost", "127.0.0.1", "::1"}, s.ownNames()...)
	for _, a := range addresses {
		if a = a.Unmap(); !a.IsGlobalUnicast() {
			continue
		}
		if h := a.WithZone("").String(); !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// ownNames are the names people reach the panel at that the server knows of:
// the panel's own host name, and the server's name by itself and in the
// domains of its network. A router may well give it others.
func (s *Service) ownNames() []string {
	var out []string
	add := func(name string) {
		h, ok := hostName(name)
		if ok && h != "localhost" && !slices.Contains(out, h) && (inDomains(privateDomains, h) || certifiable(h)) {
			out = append(out, h)
		}
	}
	add(s.opts.Hostname)
	if host, err := s.opts.Host(); err == nil {
		add(host)
		if short, _, _ := strings.Cut(host, "."); short != "" && short != "localhost" {
			add(short + ".local")
			for _, d := range s.opts.Search() {
				add(short + "." + d)
			}
		}
	}
	return out
}

// GoesBy reports whether people may reach the panel at a name, or at one a
// wildcard covers, as far as the server can tell: at one of ownNames, or at
// the server's name in any domain that is only for private networks, since a
// router gives it one of those without a word, such as nas.fritz.box.
func (s *Service) GoesBy(name string) bool {
	label, domain, _ := strings.Cut(strings.TrimSuffix(strings.ToLower(name), "."), ".")
	if host, err := s.opts.Host(); err == nil {
		short, _, _ := strings.Cut(strings.ToLower(host), ".")
		switch {
		case short == "":
		case label == short && (domain == "" || inDomains(privateDomains, domain)),
			label == "*" && slices.Contains(privateDomains, domain):
			return true
		}
	}
	return slices.ContainsFunc(s.ownNames(), func(own string) bool {
		first, rest, _ := strings.Cut(own, ".")
		return rest == domain && (first == label || label == "*")
	})
}

var hostNamePattern = lazyregexp.New(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// hostName is a name the way certificates have it, and whether it is one.
func hostName(name string) (string, bool) {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if len(name) > 253 || !hostNamePattern.MatchString(name) {
		return "", false
	}
	return name, true
}

// plainHost is a name or an address the way certificates have it, empty when
// it is neither.
func plainHost(host string) string {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap().WithZone("").String()
	}
	name, _ := hostName(host)
	return name
}

// searchDomains are the domains the machine looks names without a domain up
// in, which its network told it.
func searchDomains() []string {
	f, err := os.Open("/etc/resolv.conf")
	if err != nil {
		return nil
	}
	defer f.Close()
	return readSearch(f)
}

func readSearch(r io.Reader) []string {
	var out []string
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		// The last of these lines counts.
		if f := strings.Fields(sc.Text()); len(f) > 1 && (f[0] == "search" || f[0] == "domain") {
			out = f[1:]
		}
	}
	return out
}
