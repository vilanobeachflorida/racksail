package capabilities

import (
	"context"
	"net/http"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The edge is the core's, so the panel provides what it does for the rest
// itself, whichever modules are on: publishing web interfaces through the
// edge, with the panel's sign-in in front when asked, and certificates for
// services that aren't websites.
var (
	// Edge is edge.routes: an app's or a VM's web interface served at a
	// host name through the edge, or at a port of a server that has no name
	// for it, with HTTPS and, when asked, the panel's sign-in in front.
	// Containers, VMs and home use it.
	Edge = Define[EdgePublishing](Info{
		Name: "edge.routes", Title: "Publishing through the edge", Core: true,
		Description: "Serves an app's or a VM's web interface through the edge at a host name, or at a port of a server that has no name for it, with HTTPS and optionally the panel's sign-in in front.",
	})
	// Certificates is edge.certificates: certificates the edge obtains and
	// renews for services that aren't websites, such as mail's IMAP and
	// SMTP or DNS over TLS, installed where the service reads them. Mail
	// and DNS use it.
	Certificates = Define[ServiceCertificates](Info{
		Name: "edge.certificates", Title: "Certificates for services", Core: true,
		Description: "Obtains and renews certificates for services that aren't sites, such as mail and DNS over TLS, and installs them where the service reads them.",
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
	// names or ports it got.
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
	// (forward authentication) and passes who the person is on in the
	// headers EdgeHeaders lists.
	EdgePanel EdgeAccess = "panel"
)

// What Publish and Request refuse about the names asked for, so one
// owner can't take over another's: a host another account publishes or
// whose DNS zone is another's here, the panel's own names, and a
// certificate name another owner's service has, since it names the files.
var (
	ErrHostTaken = i18n.Define("capabilities.host_taken", http.StatusConflict,
		"{host} belongs to someone else on this server, so {what} can't use it. Choose another host name.")
	ErrHostReserved = i18n.Define("capabilities.host_reserved", http.StatusConflict,
		"{host} is one of the server's own names, so {what} can't use it. Leave the host out to have the server give it an address, or choose a name of your own.")
	ErrCertificateNameTaken = i18n.Define("capabilities.certificate_name_taken", http.StatusConflict,
		"Another service keeps a certificate called {name} on this server already. Choose another name.")
)

// The headers the edge passes upstream about the person panel access let
// through. It removes any of them a client sent first, so an app that
// trusts them, as single sign-on for apps configures it to, signs the
// person in as the panel did.
const (
	// EdgeUserHeader holds the person's username.
	EdgeUserHeader = "Remote-User"
	// EdgeEmailHeader holds their email address, when they have one.
	EdgeEmailHeader = "Remote-Email"
	// EdgeNameHeader holds their display name.
	EdgeNameHeader = "Remote-Name"
	// EdgeGroupsHeader holds their roles on the publication's owner, such
	// as admin or owner, separated by commas.
	EdgeGroupsHeader = "Remote-Groups"
)

// EdgeHeaders are every header the edge passes upstream about the person.
var EdgeHeaders = []string{EdgeUserHeader, EdgeEmailHeader, EdgeNameHeader, EdgeGroupsHeader}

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
	// Host is the name it is served at. Empty asks for whatever the server
	// has for it: a temporary name under its hostname, or a port while it
	// has no full one. Publish answers with which it is.
	Host string `json:"host,omitempty" doc:"The host name it is served at; when left out, a temporary name under the server's, or a port of the server while the panel has no full host name" example:"media.example.com"`
	// Port is the port of the server it is served at in place of a host,
	// whatever name or address of the server people use. Publish gives it
	// and answers with it; what a request has here counts for nothing.
	Port int `json:"port,omitempty" doc:"The port of the server it is served at when there is no host name for it, which the panel gives it" example:"62000"`
	// Path is a path prefix; the whole host when empty.
	Path     string       `json:"path,omitempty" doc:"The path prefix it is served under; the whole host when left out"`
	Upstream EdgeUpstream `json:"upstream" doc:"Where the edge sends its requests"`
	// StripPath removes Path before requests go upstream.
	StripPath bool       `json:"stripPath,omitempty" doc:"Whether the path prefix is removed before requests go upstream"`
	Access    EdgeAccess `json:"access" enum:"public,panel" doc:"Who may reach it: everyone, or people signed in to the panel who may use what it belongs to"`
	// Permission is what panel access asks of the person, on the owner;
	// the owner kind's read permission when empty.
	Permission string `json:"permission,omitempty" doc:"The permission on what it belongs to that people need when the panel signs them in"`
	// HealthPath is a path that answers when the upstream works.
	HealthPath string `json:"healthPath,omitempty" doc:"A path that answers when the upstream works"`
	// SignIns has the edge log the upstream's sign-ins that fail, so the
	// network module bans the addresses that keep failing, for upstreams
	// that only see the edge's.
	SignIns EdgeSignIns `json:"signIns,omitempty" enum:"webdav" doc:"The sign-ins the upstream asks for, whose failures the edge logs so the addresses that keep failing are banned: webdav for HTTP sign-ins, which a 401 answer refuses"`
}

// EdgeSignIns names the sign-ins a publication's upstream asks for.
type EdgeSignIns string

// EdgeWebDAVSignIns are HTTP sign-ins, as WebDAV clients give: the edge
// counts a 401 answer to a request with credentials as one that failed.
const EdgeWebDAVSignIns EdgeSignIns = edge.AppWebDAV

// PublishRequest asks for an owner's publications.
type PublishRequest struct {
	Owner        Owner
	Publications []EdgePublication
}

// PublishPlan is what Publish answers.
type PublishPlan struct {
	Changes []changeset.Change
	// Publications are those asked for, with temporary host names and
	// ports filled in.
	Publications []EdgePublication
	// URLs are where people reach each publication that has a host, by its
	// name. One at a port is wherever people reach the server.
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
	// Whenever what is installed, or why it couldn't be obtained, changes,
	// the owner is reconciled again, so its configuration and status can
	// follow.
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
	// Chain and Key are the paths of the installed files, known before
	// the certificate first arrives; nothing is there until NotAfter says
	// one is installed.
	Chain string `json:"chain" doc:"Where the certificate chain is installed" example:"/etc/racksail/certs/mail/fullchain.pem"`
	Key   string `json:"key" doc:"Where its private key is installed" example:"/etc/racksail/certs/mail/privkey.pem"`
	// NotAfter is when the installed certificate expires; zero until one
	// is installed.
	NotAfter time.Time `json:"notAfter,omitzero" doc:"When the installed certificate expires"`
	Issuer   string    `json:"issuer,omitempty" doc:"Who issued it"`
	// Error says why the last attempt to obtain or renew it failed.
	Error string `json:"error,omitempty" doc:"Why the certificate couldn't be obtained or renewed the last time"`
}
