package capabilities

import (
	"context"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The web module, which runs the edge's routing for sites, provides two
// capabilities to the rest: publishing web interfaces through the edge,
// and certificates for services that aren't websites.
var (
	// Edge is edge.routes: an app's or a VM's web interface served at a
	// host name through the edge, with HTTPS and, when asked, the panel's
	// sign-in in front. Containers, VMs and home use it.
	Edge = Define[EdgePublishing](Info{
		Name: "edge.routes", Title: "Publishing through the edge",
		Description: "Serves an app's or a VM's web interface at a host name through the edge, with HTTPS and optionally the panel's sign-in in front.",
	})
	// Certificates is edge.certificates: certificates the edge obtains and
	// renews for services that aren't websites, such as mail's IMAP and
	// SMTP or DNS over TLS, installed where the service reads them. Mail
	// and DNS use it.
	Certificates = Define[ServiceCertificates](Info{
		Name: "edge.certificates", Title: "Certificates for services",
		Description: "Obtains and renews certificates for services that aren't websites, such as mail and DNS over TLS, and installs them where the service reads them.",
	})
)

// EdgePublishing serves resources' web interfaces through the edge.
type EdgePublishing interface {
	// Publish returns the changes that make an owner's publications the
	// ones asked for, replacing those it asked for before, with the
	// certificates they need and DNS records where this server serves
	// their zones. Asking for none unpublishes them all.
	Publish(ctx context.Context, rd store.Reader, req PublishRequest) (PublishPlan, error)
	// Unpublish returns the changes that take every publication of an
	// owner off the edge.
	Unpublish(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error)
	// Publications lists what is published for an owner, with the host
	// names it got.
	Publications(ctx context.Context, rd store.Reader, owner store.ID) ([]EdgePublication, error)
}

// EdgeAccess is who may reach a publication.
type EdgeAccess string

// Access modes.
const (
	// EdgePublic lets everyone through, for interfaces with sign-ins of
	// their own.
	EdgePublic EdgeAccess = "public"
	// EdgePanel lets through only people signed in to the panel who may
	// use the owner: the edge asks the panel about every request first
	// (forward authentication) and passes the person's name on. The
	// provider brings the edge's check and the panel's answer to it, as
	// internals.md says, and refuses EdgePanel while it has neither.
	EdgePanel EdgeAccess = "panel"
)

// EdgeUpstream is where the edge sends a publication's requests.
type EdgeUpstream struct {
	// Network is tcp or unix; Address is host:port, or the socket's path.
	Network string `json:"network" enum:"tcp,unix" doc:"tcp or unix"`
	Address string `json:"address" doc:"host:port for tcp, the socket's path for unix" example:"127.0.0.1:8096"`
	// TLS speaks HTTPS to the upstream, trusting its certificate, as for
	// interfaces that only serve HTTPS on loopback.
	TLS bool `json:"tls,omitempty" doc:"Whether the upstream only speaks HTTPS"`
}

// EdgePublication is one web interface served through the edge.
type EdgePublication struct {
	// Name tells the owner's publications apart, such as "web" or
	// "console".
	Name string `json:"name" doc:"What the owner calls the publication" example:"web"`
	// Host is the name it is served at; empty asks for a temporary name
	// under the server's hostname, which Publish answers with.
	Host string `json:"host,omitempty" doc:"The host name it is served at; a temporary name under the server's when left out" example:"media.example.com"`
	// Path is a path prefix; the whole host when empty.
	Path     string       `json:"path,omitempty" doc:"The path prefix it is served under; the whole host when left out"`
	Upstream EdgeUpstream `json:"upstream" doc:"Where the edge sends its requests"`
	// StripPath removes Path before requests go upstream.
	StripPath bool       `json:"stripPath,omitempty" doc:"Whether the path prefix is removed before requests go upstream"`
	Access    EdgeAccess `json:"access" enum:"public,panel" doc:"Who may reach it: everyone, or people signed in to the panel who may use what it belongs to"`
	// Permission is what panel access asks of the person, on the owner;
	// the owner kind's read permission when empty.
	Permission string `json:"permission,omitempty" doc:"The permission on what it belongs to that people need when the panel signs them in"`
	// HealthPath has the edge check the upstream there and say when it
	// doesn't answer.
	HealthPath string `json:"healthPath,omitempty" doc:"A path the edge checks the upstream on"`
}

// PublishRequest asks for an owner's publications.
type PublishRequest struct {
	Owner        Owner
	Publications []EdgePublication
}

// PublishPlan is what Publish answers.
type PublishPlan struct {
	Changes []changeset.Change
	// Publications are those asked for, with temporary host names filled
	// in.
	Publications []EdgePublication
	// URLs are where people reach each publication, by its name.
	URLs map[string]string
	// Manual are DNS records to make where a host's zone is hosted, when
	// this server serves none for it.
	Manual []DNSRecord
}

// ServiceCertificates keeps certificates for services that aren't
// websites.
type ServiceCertificates interface {
	// Request returns the changes that have a certificate for names a
	// service answers on obtained, renewed, installed where the service
	// reads it, and the service's units reloaded whenever it changes.
	// Asking again with the owner's same name changes what was asked.
	Request(ctx context.Context, rd store.Reader, req CertificateRequest) (CertificatePlan, error)
	// Release returns the changes that stop keeping an owner's
	// certificates and remove them from the server.
	Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error)
	// Certificates lists an owner's certificates as they stand.
	Certificates(ctx context.Context, rd store.Reader, owner store.ID) ([]ServiceCertificate, error)
}

// CertificateRequest asks for a certificate.
type CertificateRequest struct {
	Owner Owner
	// Name tells the owner's certificates apart and names the installed
	// files, /etc/racksail/certs/<name>/fullchain.pem and privkey.pem.
	Name string
	// Hosts are the names the certificate is for.
	Hosts []string
	// Group is the system group that may read the key, the service's own,
	// such as mail or knot.
	Group string
	// Reload are the units reloaded when the certificate is installed or
	// renewed.
	Reload []string
}

// CertificatePlan is what Request answers.
type CertificatePlan struct {
	Changes     []changeset.Change
	Certificate ServiceCertificate
}

// ServiceCertificate is a certificate kept for a service.
type ServiceCertificate struct {
	Name  string   `json:"name" doc:"What the owner calls the certificate, which names its files" example:"mail"`
	Hosts []string `json:"hosts" doc:"The names it is for"`
	// Chain and Key are the paths of the installed files, which the
	// service's configuration names before the certificate first arrives.
	Chain string `json:"chain" doc:"Where the certificate chain is installed" example:"/etc/racksail/certs/mail/fullchain.pem"`
	Key   string `json:"key" doc:"Where its private key is installed" example:"/etc/racksail/certs/mail/privkey.pem"`
	// NotAfter is when the installed certificate expires; zero until one
	// is installed.
	NotAfter time.Time `json:"notAfter,omitzero" doc:"When the installed certificate expires"`
	Issuer   string    `json:"issuer,omitempty" doc:"Who issued it"`
	// Error says why the last attempt to obtain or renew it failed.
	Error string `json:"error,omitempty" doc:"Why the certificate couldn't be obtained or renewed the last time"`
}
