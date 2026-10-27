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
	"slices"
	"strconv"
	"strings"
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

// dialer is how the run connects: anywhere for the server's own checks,
// public addresses only for accounts'.
func (p probe) dialer() *net.Dialer {
	if p.Public {
		d := notify.Guard{}.Dialer()
		d.Timeout = p.Timeout
		return d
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
		res.Error = probeError(err)
		return res
	}
	res.Up = true
	return res
}

// probeError says why a run failed in plain words.
func probeError(err error) string {
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "no answer in time"
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return "the name doesn't resolve"
	}
	return err.Error()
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
			return st.ActiveState, nil, fmt.Errorf("%s is %s, not %s", p.Target, st.ActiveState, want)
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
		slices.Sort(addrs)
		detail := strings.Join(addrs, ", ")
		if p.Expect != "" && !slices.Contains(addrs, p.Expect) {
			return detail, nil, fmt.Errorf("%s resolves to %s, not %s", p.Target, detail, p.Expect)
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
			return errors.New("more than five redirects")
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
			return detail, cert, fmt.Errorf("the page answered %d, not %s", resp.StatusCode, p.Expect)
		}
	} else if resp.StatusCode >= 400 {
		return detail, cert, fmt.Errorf("the page answered %d", resp.StatusCode)
	}
	if p.Contains != "" {
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxCheckBody))
		if err != nil {
			return detail, cert, err
		}
		if !strings.Contains(string(body), p.Contains) {
			return detail, cert, fmt.Errorf("the page doesn't contain %q", p.Contains)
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
		return fmt.Errorf("the certificate expires in %d days, on %s", cert.Days, cert.NotAfter.Format(time.DateOnly))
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
