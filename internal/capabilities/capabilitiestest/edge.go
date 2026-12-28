package capabilitiestest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Edge is a fake of edge.routes.
type Edge struct {
	// Err, when set, is what every call answers.
	Err error
	// Hostname is the server's, which temporary names are under;
	// server.example.com when empty.
	Hostname string
	// Nameless is set for a server without a full hostname, as many at home
	// are: publications without a host get ports of the server from 62000
	// on in place of temporary names.
	Nameless bool
	// Manual are the DNS records Publish answers to make by hand for a
	// host, as the panel does for one whose zone this server doesn't
	// serve.
	Manual map[string][]capabilities.DNSRecord

	mu        sync.Mutex
	published map[store.ID][]capabilities.EdgePublication
	scopes    map[store.ID]store.Scope
}

var _ capabilities.EdgePublishing = (*Edge)(nil)

// NewEdge returns a fake publishing nothing yet.
func NewEdge() *Edge {
	return &Edge{published: map[store.ID][]capabilities.EdgePublication{}, scopes: map[store.ID]store.Scope{}}
}

func (e *Edge) hostname() string {
	if e.Hostname == "" {
		return "server.example.com"
	}
	return e.Hostname
}

// firstPort is the first port a nameless server's publications get.
const firstPort = 62000

// port is the port a publication without a host gets on a nameless server:
// the one it has, else one of the owner's others with nothing at its path,
// else the first that nothing has.
func (e *Edge) port(owner store.ID, p capabilities.EdgePublication, asked []capabilities.EdgePublication) int {
	for _, q := range e.published[owner] {
		if q.Name == p.Name && q.Port != 0 {
			return q.Port
		}
	}
	at := map[int][]string{}
	for _, q := range asked {
		at[q.Port] = append(at[q.Port], q.Path)
	}
	for _, q := range asked {
		if q.Port != 0 && !slices.Contains(at[q.Port], p.Path) {
			return q.Port
		}
	}
	for _, list := range e.published {
		for _, q := range list {
			at[q.Port] = append(at[q.Port], q.Path)
		}
	}
	port := firstPort
	for at[port] != nil {
		port++
	}
	return port
}

// Publish implements capabilities.EdgePublishing. Publications without a
// host, or with the temporary one they were given, get
// <name>-<owner's ID ending>.<hostname>, or a port when the server is
// Nameless. Like the panel, it refuses paths the edge can't serve or check.
// It also refuses a host another scope publishes, or that another owner
// publishes at the same path, with capabilities.ErrHostTaken, and with
// capabilities.ErrHostReserved the hostname itself, and names under it
// unless the owner is the server's.
func (e *Edge) Publish(ctx context.Context, rd store.Reader, req capabilities.PublishRequest) (capabilities.PublishPlan, error) {
	if e.Err != nil {
		return capabilities.PublishPlan{}, e.Err
	}
	if err := req.Owner.Validate(); err != nil {
		return capabilities.PublishPlan{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	plan := capabilities.PublishPlan{URLs: map[string]string{}}
	for _, p := range req.Publications {
		switch {
		case p.Name == "" || slices.ContainsFunc(plan.Publications, func(q capabilities.EdgePublication) bool { return q.Name == p.Name }):
			return capabilities.PublishPlan{}, fmt.Errorf("the publications of %s need names of their own", req.Owner.ID)
		case p.Upstream.Network != "tcp" && p.Upstream.Network != "unix" || p.Upstream.Address == "":
			return capabilities.PublishPlan{}, fmt.Errorf("publication %s needs an upstream", p.Name)
		case p.Access != capabilities.EdgePublic && p.Access != capabilities.EdgePanel:
			return capabilities.PublishPlan{}, fmt.Errorf("publication %s: access %q", p.Name, p.Access)
		case p.Path != "" && (p.Path == "/" || !edge.ValidPath(p.Path)):
			return capabilities.PublishPlan{}, fmt.Errorf("publication %s: path %q", p.Name, p.Path)
		case p.HealthPath != "" && !edge.ValidHealthPath(p.HealthPath):
			return capabilities.PublishPlan{}, fmt.Errorf("publication %s: health path %q", p.Name, p.HealthPath)
		}
		p.Port = 0
		if p.Host == "" && e.Nameless {
			p.Port = e.port(req.Owner.ID, p, plan.Publications)
			plan.Publications = append(plan.Publications, p)
			continue
		}
		id := string(req.Owner.ID)
		temporary := fmt.Sprintf("%s-%s.%s", p.Name, strings.ToLower(id[len(id)-8:]), e.hostname())
		switch {
		case p.Host == "" || p.Host == temporary:
			p.Host = temporary
		case p.Host == e.hostname(),
			strings.HasSuffix(p.Host, "."+e.hostname()) && req.Owner.Scope.Level != store.ScopeServer:
			return capabilities.PublishPlan{}, capabilities.ErrHostReserved.New("host", p.Host, "what", p.Name)
		}
		for other, list := range e.published {
			if other == req.Owner.ID {
				continue
			}
			for _, q := range list {
				if q.Host == p.Host && (e.scopes[other] != req.Owner.Scope || q.Path == p.Path) {
					return capabilities.PublishPlan{}, capabilities.ErrHostTaken.New("host", p.Host, "what", p.Name)
				}
			}
		}
		if !slices.ContainsFunc(plan.Publications, func(q capabilities.EdgePublication) bool { return q.Host == p.Host }) {
			plan.Manual = append(plan.Manual, e.Manual[p.Host]...)
		}
		plan.Publications = append(plan.Publications, p)
		path := p.Path
		if path == "" {
			path = "/"
		}
		plan.URLs[p.Name] = "https://" + p.Host + path
	}
	if len(plan.Publications) == 0 {
		delete(e.published, req.Owner.ID)
		delete(e.scopes, req.Owner.ID)
	} else {
		e.published[req.Owner.ID] = plan.Publications
		e.scopes[req.Owner.ID] = req.Owner.Scope
	}
	return plan, nil
}

// Unpublish implements capabilities.EdgePublishing.
func (e *Edge) Unpublish(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	if e.Err != nil {
		return nil, e.Err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.published, owner)
	delete(e.scopes, owner)
	return nil, nil
}

// Publications implements capabilities.EdgePublishing.
func (e *Edge) Publications(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.EdgePublication, error) {
	if e.Err != nil {
		return nil, e.Err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.published[owner]), nil
}

// Certificates is a fake of edge.certificates. Certificates it is asked
// for are kept, but only have an expiry once Issue says they were issued.
type Certificates struct {
	// Err, when set, is what every call answers.
	Err error

	mu    sync.Mutex
	certs map[store.ID][]capabilities.ServiceCertificate
	asked []capabilities.CertificateRequest
}

var _ capabilities.ServiceCertificates = (*Certificates)(nil)

// NewCertificates returns a fake keeping no certificates yet.
func NewCertificates() *Certificates {
	return &Certificates{certs: map[store.ID][]capabilities.ServiceCertificate{}}
}

// Requests lists what Request was asked, in order.
func (c *Certificates) Requests() []capabilities.CertificateRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

// Issue marks every kept certificate called name as issued, to expire at
// notAfter, or as failing with reason when it isn't empty.
func (c *Certificates) Issue(name string, notAfter time.Time, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for owner, list := range c.certs {
		for i, cert := range list {
			if cert.Name == name {
				cert.Error = reason
				if reason == "" {
					cert.NotAfter, cert.Issuer = notAfter, "Racksail test CA"
				}
				list[i] = cert
			}
		}
		c.certs[owner] = list
	}
}

// Request implements capabilities.ServiceCertificates. Like the panel, it
// refuses a name another owner keeps a certificate under with
// capabilities.ErrCertificateNameTaken, since the name names the files.
func (c *Certificates) Request(ctx context.Context, rd store.Reader, req capabilities.CertificateRequest) (capabilities.CertificatePlan, error) {
	if c.Err != nil {
		return capabilities.CertificatePlan{}, c.Err
	}
	if err := req.Owner.Validate(); err != nil {
		return capabilities.CertificatePlan{}, err
	}
	if req.Name == "" || len(req.Hosts) == 0 {
		return capabilities.CertificatePlan{}, fmt.Errorf("a certificate for %s needs a name and the hosts it is for", req.Owner.ID)
	}
	for _, h := range req.Hosts {
		if !capabilities.ValidDNSName(h) {
			return capabilities.CertificatePlan{}, fmt.Errorf("%q isn't a host name", h)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for other, list := range c.certs {
		if other != req.Owner.ID && slices.ContainsFunc(list, func(have capabilities.ServiceCertificate) bool { return have.Name == req.Name }) {
			return capabilities.CertificatePlan{}, capabilities.ErrCertificateNameTaken.New("name", req.Name)
		}
	}
	c.asked = append(c.asked, req)
	dir := "/etc/racksail/certs/" + req.Name + "/"
	cert := capabilities.ServiceCertificate{Name: req.Name, Hosts: slices.Clone(req.Hosts), Chain: dir + "fullchain.pem", Key: dir + "privkey.pem"}
	list := c.certs[req.Owner.ID]
	if i := slices.IndexFunc(list, func(have capabilities.ServiceCertificate) bool { return have.Name == req.Name }); i >= 0 {
		if slices.Equal(list[i].Hosts, req.Hosts) {
			cert = list[i]
		}
		list[i] = cert
	} else {
		list = append(list, cert)
	}
	c.certs[req.Owner.ID] = list
	return capabilities.CertificatePlan{Certificate: cert}, nil
}

// Release implements capabilities.ServiceCertificates.
func (c *Certificates) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	if c.Err != nil {
		return nil, c.Err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.certs, owner)
	return nil, nil
}

// Certificates implements capabilities.ServiceCertificates.
func (c *Certificates) Certificates(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.ServiceCertificate, error) {
	if c.Err != nil {
		return nil, c.Err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.certs[owner]), nil
}
