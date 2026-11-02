package monitoring

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/notify"
)

// Checks run from the panel, as visitors' requests would reach what they
// check, except unit checks, which ask the agent. Each run is one attempt
// with a timeout; a check is down only after the failures in a row it
// allows.

// Limits of a check's run.
const (
	defaultCheckTimeout  = 10 * time.Second
	defaultCheckInterval = time.Minute
	minCheckInterval     = 15
	defaultFailures      = 2
	defaultCertDays      = 7
	maxCheckBody         = 1 << 20
	checkUserAgent       = "Racksail-Monitor/1.0 (+https://racksail.com)"
)

// probe is one check to run.
type probe struct {
	Type     string
	Target   string
	Expect   string
	Contains string
	Timeout  time.Duration
	CertDays int
	// Public keeps the run to public addresses, for accounts' checks.
	Public bool
}

func probeOf(s CheckSpec, account bool) probe {
	p := probe{Type: s.Type, Target: s.Target, Expect: s.Expect, Contains: s.Contains, Public: account, CertDays: orDefault(s.CertificateDays, defaultCertDays)}
	p.Timeout = time.Duration(orDefault(s.TimeoutSeconds, int(defaultCheckTimeout/time.Second))) * time.Second
	return p
}

// Why a check's run failed, as CheckResult.Problem says it for screens to
// put in their own words.
const (
	ProblemTimeout    = "timeout"
	ProblemUnresolved = "unresolved"
	ProblemNotPublic  = "not_public"
	ProblemNoPublic   = "no_public_address"
	ProblemRefused    = "refused"
	ProblemStatus     = "status"
	ProblemText       = "text"
	ProblemExpiring   = "certificate_expiring"
	ProblemUntrusted  = "certificate_untrusted"
	ProblemTLS        = "tls"
	ProblemAddress    = "address"
	ProblemUnitState  = "unit_state"
	ProblemRedirects  = "redirects"
	ProblemOther      = "other"
)

// problem is why a run failed: a code and the English of it.
type problem struct {
	code string
	err  error
}

func (p problem) Error() string { return p.err.Error() }
func (p problem) Unwrap() error { return p.err }

// failed is a run that failed for a reason the checks tell apart.
func failed(code, format string, args ...any) error {
	return problem{code: code, err: fmt.Errorf(format, args...)}
}

// errNotPublic is why an account's check didn't connect. It doesn't say
// where the name led, since that may be an address only the server's own
// network knows.
var errNotPublic = problem{code: ProblemNotPublic, err: errors.New("it leads to an address that isn't public, and an account's checks may only reach public addresses")}

// publicOnly refuses connections to addresses that aren't public, checked
// once a name is resolved, so a name that resolves to a private address
// is refused however it was written.
func publicOnly(network, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !(notify.Guard{}).Allowed(ap.Addr()) {
		return errNotPublic
	}
	return nil
}

// dialer is how the run connects: anywhere for the server's own checks,
// public addresses only for accounts'.
func (p probe) dialer() *net.Dialer {
	if p.Public {
		return &net.Dialer{Timeout: p.Timeout, Control: publicOnly}
	}
	return &net.Dialer{Timeout: p.Timeout}
}

// run runs a check once.
func (m *Module) runProbe(ctx context.Context, p probe) CheckResult {
	if p.Timeout <= 0 {
		p.Timeout = defaultCheckTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	res := CheckResult{At: m.now()}
	start := time.Now()
	detail, cert, err := m.attempt(ctx, p)
	res.LatencyMS = float64(time.Since(start).Microseconds()) / 1000
	res.Detail, res.Certificate = detail, cert
	if err != nil {
		res.Problem, res.Error = probeError(err)
		return res
	}
	res.Up = true
	return res
}

// probeError says why a run failed, by its code and in plain words. What
// it says of an account's check reveals nothing of the server's own
// network: where a name led that isn't public, or which resolver the
// server asks.
func probeError(err error) (string, string) {
	var p problem
	var dnsErr *net.DNSError
	var netErr net.Error
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var host x509.HostnameError
	var tlsErr *tls.CertificateVerificationError
	switch {
	case errors.As(err, &p):
		return p.code, p.err.Error()
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return ProblemTimeout, "no answer in time"
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return ProblemUnresolved, "the name doesn't resolve"
	case errors.As(err, &dnsErr):
		return ProblemUnresolved, "the name couldn't be resolved: " + dnsErr.Err
	case errors.Is(err, syscall.ECONNREFUSED):
		return ProblemRefused, "the connection was refused"
	case errors.As(err, &unknown), errors.As(err, &invalid), errors.As(err, &host), errors.As(err, &tlsErr):
		return ProblemUntrusted, err.Error()
	case strings.Contains(err.Error(), "tls: "):
		return ProblemTLS, err.Error()
	}
	return ProblemOther, err.Error()
}

func (m *Module) attempt(ctx context.Context, p probe) (string, *CertificateInfo, error) {
	switch p.Type {
	case CheckUnit:
		svc := m.services()
		if svc == nil || svc.Agent == nil {
			return "", nil, errNoServices
		}
		st, err := agent.UnitStatus.Call(ctx, svc.Agent, agent.UnitStatusInput{Name: p.Target}, agent.CallOptions{})
		if err != nil {
			return "", nil, err
		}
		want := p.Expect
		if want == "" {
			want = "active"
		}
		if st.ActiveState != want {
			return st.ActiveState, nil, failed(ProblemUnitState, "%s is %s, not %s", p.Target, st.ActiveState, want)
		}
		return st.ActiveState, nil, nil
	case CheckTCP:
		conn, err := p.dialer().DialContext(ctx, "tcp", p.Target)
		if err != nil {
			return "", nil, err
		}
		addr := conn.RemoteAddr().String()
		conn.Close()
		return addr, nil, nil
	case CheckTLS:
		host, _, err := net.SplitHostPort(p.Target)
		if err != nil {
			return "", nil, err
		}
		name := p.Expect
		if name == "" {
			name = host
		}
		d := tls.Dialer{NetDialer: p.dialer(), Config: &tls.Config{ServerName: name, MinVersion: tls.VersionTLS12}}
		conn, err := d.DialContext(ctx, "tcp", p.Target)
		if err != nil {
			return "", nil, err
		}
		defer conn.Close()
		cert := certificateOf(conn.(*tls.Conn).ConnectionState().PeerCertificates, m.now())
		if err := p.checkCertificate(cert); err != nil {
			return "", cert, err
		}
		return conn.RemoteAddr().String(), cert, nil
	case CheckDNS:
		addrs, err := net.DefaultResolver.LookupHost(ctx, strings.TrimSuffix(p.Target, "."))
		if err != nil {
			return "", nil, err
		}
		if p.Public {
			// An account learns the public addresses of a name, never those
			// only the server's own network knows.
			addrs = slices.DeleteFunc(addrs, func(a string) bool {
				ip, err := netip.ParseAddr(a)
				return err != nil || !(notify.Guard{}).Allowed(ip)
			})
			if len(addrs) == 0 {
				return "", nil, failed(ProblemNoPublic, "%s resolves to no public address", p.Target)
			}
		}
		slices.Sort(addrs)
		detail := strings.Join(addrs, ", ")
		if p.Expect != "" && !slices.Contains(addrs, p.Expect) {
			return detail, nil, failed(ProblemAddress, "%s resolves to %s, not %s", p.Target, detail, p.Expect)
		}
		return detail, nil, nil
	case CheckHTTP:
		return m.attemptHTTP(ctx, p)
	}
	return "", nil, fmt.Errorf("%q isn't a type of check", p.Type)
}

func (m *Module) attemptHTTP(ctx context.Context, p probe) (string, *CertificateInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.Target, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("User-Agent", checkUserAgent)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = p.dialer().DialContext
	transport.DisableKeepAlives = true
	// A check that expects a redirect sees it; the others follow up to
	// five, as browsers would.
	follow := !strings.HasPrefix(p.Expect, "3")
	client := &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if !follow {
			return http.ErrUseLastResponse
		}
		if len(via) >= 5 {
			return failed(ProblemRedirects, "more than five redirects")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	var cert *CertificateInfo
	if resp.TLS != nil {
		cert = certificateOf(resp.TLS.PeerCertificates, m.now())
	}
	detail := strconv.Itoa(resp.StatusCode)
	if p.Expect != "" {
		if detail != p.Expect {
			return detail, cert, failed(ProblemStatus, "the page answered %d, not %s", resp.StatusCode, p.Expect)
		}
	} else if resp.StatusCode >= 400 {
		return detail, cert, failed(ProblemStatus, "the page answered %d", resp.StatusCode)
	}
	if p.Contains != "" {
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxCheckBody))
		if err != nil {
			return detail, cert, err
		}
		if !strings.Contains(string(body), p.Contains) {
			return detail, cert, failed(ProblemText, "the page doesn't contain %q", p.Contains)
		}
	}
	if err := p.checkCertificate(cert); err != nil {
		return detail, cert, err
	}
	return detail, cert, nil
}

// checkCertificate fails a run whose certificate expires too soon.
func (p probe) checkCertificate(cert *CertificateInfo) error {
	if cert == nil || p.CertDays <= 0 {
		return nil
	}
	if cert.Days < p.CertDays {
		return failed(ProblemExpiring, "the certificate expires in %d days, on %s", cert.Days, cert.NotAfter.Format(time.DateOnly))
	}
	return nil
}

// certificateOf describes the leaf of a chain.
func certificateOf(chain []*x509.Certificate, now time.Time) *CertificateInfo {
	if len(chain) == 0 {
		return nil
	}
	c := chain[0]
	subject := c.Subject.CommonName
	if len(c.DNSNames) > 0 {
		subject = c.DNSNames[0]
	}
	issuer := c.Issuer.CommonName
	if issuer == "" && len(c.Issuer.Organization) > 0 {
		issuer = c.Issuer.Organization[0]
	}
	return &CertificateInfo{Subject: subject, Issuer: issuer, NotAfter: c.NotAfter.UTC(), Days: int(c.NotAfter.Sub(now).Hours() / 24)}
}
