package publishing

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// PublicationSpec is a web interface served through the edge, which
// Publish keeps for the resource it belongs to.
type PublicationSpec struct {
	Owner store.ID `json:"owner" doc:"The resource whose web interface this is"`
	Name  string   `json:"name" doc:"What the resource calls it, such as web or console" example:"web"`
	Host  string   `json:"host,omitempty" doc:"The host name it is served at; none when it has a port of the server instead" example:"media.example.com"`
	// Port is where it is served in place of a host while there is no name
	// for it, whatever name or address people reach the server by.
	Port int    `json:"port,omitempty" minimum:"1024" maximum:"65535" doc:"The port of the server it is served at when there is no host name for it, whatever name or address people reach the server by" example:"62000"`
	Path string `json:"path,omitempty" doc:"The path prefix it is served under; the whole host when left out"`
	// Temporary says Host is a name the panel chose under the server's.
	Temporary bool                      `json:"temporary,omitempty" doc:"Whether the host is a temporary name under the server's own"`
	Upstream  capabilities.EdgeUpstream `json:"upstream" doc:"Where the edge sends its requests"`
	StripPath bool                      `json:"stripPath,omitempty" doc:"Whether the path prefix is removed before requests go upstream"`
	Access    capabilities.EdgeAccess   `json:"access" enum:"public,panel" doc:"Who may reach it: everyone, or people signed in to the panel who may use what it belongs to"`
	// Permission is what panel access asks of the person on the owner.
	Permission string `json:"permission,omitempty" doc:"The permission on what it belongs to that people need when the panel signs them in"`
	HealthPath string `json:"healthPath,omitempty" doc:"A path that answers when the upstream works"`
	// SignIns has the edge log the upstream's sign-ins that fail.
	SignIns capabilities.EdgeSignIns `json:"signIns,omitempty" enum:"webdav" doc:"The sign-ins the upstream asks for, whose failures the edge logs so the addresses that keep failing are banned"`
}

// PublicationStatus is how a publication stands.
type PublicationStatus struct {
	store.Status
	URL string `json:"url,omitempty" doc:"Where people reach it, when it has a host name"`
}

// ServiceCertificateSpec is a certificate the edge keeps for a service
// that isn't a website, which Request keeps for the resource it belongs
// to.
type ServiceCertificateSpec struct {
	Owner store.ID `json:"owner" doc:"The resource the certificate is for"`
	// Name names the installed files, so it is the server's to give once.
	Name   string   `json:"name" doc:"What the resource calls the certificate, which names its files under /etc/racksail/certs" example:"mail"`
	Hosts  []string `json:"hosts" doc:"The names it is for"`
	Group  string   `json:"group,omitempty" doc:"The system group that may read its key, the service's own" example:"mail"`
	Reload []string `json:"reload,omitempty" doc:"The units reloaded whenever it is installed or renewed"`
}

// ServiceCertificateStatus is how a certificate for a service stands.
type ServiceCertificateStatus struct {
	store.Status
	NotAfter time.Time `json:"notAfter,omitzero" doc:"When the installed certificate expires"`
	Issuer   string    `json:"issuer,omitempty" doc:"Who issued the installed certificate"`
	// Fingerprint is the installed certificate's SHA-256, so a renewal the
	// edge made is told from what is installed.
	Fingerprint string `json:"fingerprint,omitempty" doc:"The SHA-256 fingerprint of the installed certificate"`
	Error       string `json:"error,omitempty" doc:"Why the certificate couldn't be obtained or renewed the last time"`
}

// The kinds the panel keeps for what it publishes through the edge. Their
// resources belong where their owners do; only Publish and Request make,
// change or remove them (ManagedHooks).
var (
	PublicationKind = store.Define[PublicationSpec, PublicationStatus](store.KindInfo{
		Name: "core.publication", Prefix: "pub", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeReseller, store.ScopeServer},
		Title: "Publication", Plural: "publications",
		Description: "A web interface of an app, a VM or another resource, served through the edge with HTTPS at a host name, or at a port " +
			"of a server that has no name for it, and with the panel's sign-in in front when it asks for it. The resource it belongs to keeps it.",
		// Publications of one owner may share a port at different paths.
		Indexes: []store.Index{{Name: "host", Path: "host", Fold: true}, {Name: "port", Path: "port"}, {Name: "owner", Path: "owner"}},
		// It comes and goes with what it belongs to, whose own change says
		// how risky that is.
		Risks:  store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
		UI:     store.UIHints{Icon: "globe", TitleField: "host", SubtitleField: "name", Hidden: true},
		Backup: store.Backup{Exclude: true, Reason: "A publication is settings what it belongs to makes again; that resource's backup holds its data."},
	}).WithValidator(validatePublication)
	CertificateKind = store.Define[ServiceCertificateSpec, ServiceCertificateStatus](store.KindInfo{
		Name: "core.service_certificate", Prefix: "svccert", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeReseller, store.ScopeServer},
		Title: "Service certificate", Plural: "service-certificates",
		Description: "A certificate the edge obtains and renews for a service that isn't a site, such as mail's IMAP and SMTP, " +
			"installed where the service reads it. The resource it belongs to keeps it.",
		Indexes: []store.Index{{Name: "certificate", Path: "name", Unique: true}, {Name: "host", Path: "hosts", Fold: true}, {Name: "owner", Path: "owner"}},
		// It comes and goes with the service it is for, whose own change
		// says how risky that is.
		Risks:  store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
		UI:     store.UIHints{Icon: "shield-check", TitleField: "name", Hidden: true},
		Backup: store.Backup{Exclude: true, Reason: "Certificates are obtained again from their authority whenever they are needed, and what they are for asks for them again."},
	}).WithValidator(validateCertificate)
)

func init() {
	store.RegisterKind(PublicationKind)
	store.RegisterKind(CertificateKind)
}

// Limits of what is published.
const (
	maxHosts    = 100
	maxPathLen  = 1024
	maxUnits    = 16
	maxUpstream = 512
)

var (
	// publicationName is a name that, with the owner's, makes a DNS label
	// of a temporary host.
	publicationName = lazyregexp.New(`^[a-z]([a-z0-9-]{0,30}[a-z0-9])?$`)
	permissionName  = lazyregexp.New(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_-]*)+$`)
	groupName       = lazyregexp.New(`^[a-z_][a-z0-9_-]{0,31}$`)
)

// cleanPath reports whether p is a clean absolute path the edge takes as a
// route's path or a socket's.
func cleanPath(p string) bool {
	return len(p) <= maxPathLen && edge.ValidPath(p)
}

// validHost reports whether h is a host name a publication or certificate
// may name: a fully qualified name in lowercase without a wildcard.
func validHost(h string) bool {
	return capabilities.ValidDNSName(h) && !strings.HasPrefix(h, "*.")
}

// checkUpstream checks where the edge sends a publication's requests: a
// port on an address, or a socket, never one of the platform's own under
// runDir, such as the agent's or the panel's.
func checkUpstream(u capabilities.EdgeUpstream, runDir string) error {
	switch u.Network {
	case "tcp":
		host, port, err := net.SplitHostPort(u.Address)
		n, perr := strconv.Atoi(port)
		if err != nil || host == "" || perr != nil || n < 1 || n > 65535 || len(u.Address) > maxUpstream || strings.ContainsAny(u.Address, " /{}\x00\r\n") {
			return fmt.Errorf("use host:port for a TCP upstream, not %q", u.Address)
		}
		if u.TLS {
			if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
				return fmt.Errorf("an upstream that only speaks HTTPS must be on a loopback address, not %s", host)
			}
		}
	case "unix":
		if !cleanPath(u.Address) {
			return fmt.Errorf("use the absolute path of a socket, not %q", u.Address)
		}
		if u.TLS {
			return fmt.Errorf("a socket upstream speaks plain HTTP")
		}
		if runDir != "" && (u.Address == runDir || strings.HasPrefix(u.Address, strings.TrimSuffix(runDir, "/")+"/")) {
			return fmt.Errorf("%s is one of Racksail's own sockets", u.Address)
		}
	default:
		return fmt.Errorf("use tcp or unix, not %q", u.Network)
	}
	return nil
}

// checkPublication checks a publication's spec, by the field paths of its
// prefix.
func checkPublication(prefix string, s PublicationSpec, runDir string) []i18n.FieldError {
	var fields []i18n.FieldError
	bad := func(field, reason string) {
		fields = append(fields, i18n.Field(prefix+field, i18n.ErrBadValue, "reason", reason))
	}
	if !s.Owner.Valid() {
		bad("owner", "name the resource it belongs to")
	}
	if !publicationName.MatchString(s.Name) {
		bad("name", "use up to 32 lowercase letters, digits and dashes, starting with a letter")
	}
	switch {
	case s.Port == 0:
		if !validHost(s.Host) {
			bad("host", "use a fully qualified host name without a wildcard")
		}
	case s.Host != "" || s.Temporary:
		bad("host", "leave it out for a publication at a port of the server")
	case s.Port < 1024 || s.Port > 65535:
		bad("port", "use a port from 1024 to 65535")
	}
	if s.Path != "" && (s.Path == "/" || !cleanPath(s.Path)) {
		bad("path", "use a clean path such as /app, or none for the whole host")
	}
	if err := checkUpstream(s.Upstream, runDir); err != nil {
		bad("upstream", err.Error())
	}
	switch s.Access {
	case capabilities.EdgePublic, capabilities.EdgePanel:
	default:
		bad("access", "use public or panel")
	}
	if s.Permission != "" && (!permissionName.MatchString(s.Permission) || len(s.Permission) > 200) {
		bad("permission", "name a permission such as containers.app.read")
	}
	if s.HealthPath != "" && (len(s.HealthPath) > maxPathLen || !edge.ValidHealthPath(s.HealthPath)) {
		bad("healthPath", "use a clean path such as /health")
	}
	if s.SignIns != "" && s.SignIns != capabilities.EdgeWebDAVSignIns {
		bad("signIns", "use webdav, or leave it out")
	}
	return fields
}

// checkCertificate checks a service certificate's spec.
func checkCertificate(prefix string, s ServiceCertificateSpec) []i18n.FieldError {
	var fields []i18n.FieldError
	bad := func(field, reason string) {
		fields = append(fields, i18n.Field(prefix+field, i18n.ErrBadValue, "reason", reason))
	}
	if !s.Owner.Valid() {
		bad("owner", "name the resource it is for")
	}
	if !system.ValidCertName(s.Name) {
		bad("name", "use lowercase letters, digits, dots, dashes and underscores, starting with a letter or digit")
	}
	if len(s.Hosts) == 0 || len(s.Hosts) > maxHosts {
		bad("hosts", fmt.Sprintf("name between 1 and %d hosts", maxHosts))
	}
	for i, h := range s.Hosts {
		if !validHost(h) || slices.Index(s.Hosts, h) != i {
			bad(fmt.Sprintf("hosts[%d]", i), "name each host once, as a fully qualified name without a wildcard")
		}
	}
	if s.Group != "" && !groupName.MatchString(s.Group) {
		bad("group", "name a system group")
	}
	if len(s.Reload) > maxUnits {
		bad("reload", fmt.Sprintf("name at most %d units", maxUnits))
	}
	for i, u := range s.Reload {
		if !system.ValidUnitName(u) {
			bad(fmt.Sprintf("reload[%d]", i), "name a systemd unit such as postfix.service")
		}
	}
	return fields
}

func validatePublication(ctx context.Context, obj, old *store.Object[PublicationSpec, PublicationStatus]) error {
	if fields := checkPublication("spec.", obj.Spec, ""); len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	if old != nil && old.Spec.Owner != obj.Spec.Owner {
		return i18n.Invalid(i18n.Field("spec.owner", i18n.ErrBadValue, "reason", "a publication stays with the resource it belongs to"))
	}
	return nil
}

func validateCertificate(ctx context.Context, obj, old *store.Object[ServiceCertificateSpec, ServiceCertificateStatus]) error {
	if fields := checkCertificate("spec.", obj.Spec); len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	if old != nil && old.Spec.Owner != obj.Spec.Owner {
		return i18n.Invalid(i18n.Field("spec.owner", i18n.ErrBadValue, "reason", "a certificate stays with the resource it is for"))
	}
	return nil
}

// ErrManaged refuses a change to a publication or a service certificate
// that doesn't come from the panel's own code.
var ErrManaged = i18n.Define("edge.managed", http.StatusForbidden,
	"{what} are kept by what they belong to, so they can't be created, changed or deleted on their own. Change what they belong to instead.")

// ManagedHooks are the core's validate hooks that keep publications and
// service certificates to what Publish and Request make of them: people,
// API tokens, add-ons, workflows and rules can read them, never write
// them, so nobody points a publication of theirs at another upstream or
// puts the panel's sign-in check out of the way.
func ManagedHooks() []hooks.Registration {
	var out []hooks.Registration
	for _, kind := range []store.Kind{PublicationKind, CertificateKind} {
		info := kind.Info()
		what := info.Title + "s"
		check := func(ctx context.Context, c *hooks.Context) error {
			if c.Change == nil || hooks.FromPanel(ctx, c.Change) {
				return nil
			}
			return ErrManaged.New("what", what)
		}
		for _, op := range []changeset.Op{changeset.OpCreate, changeset.OpUpdate, changeset.OpDelete} {
			out = append(out, hooks.Registration{
				Point: hooks.Point(info.Name + "." + string(op) + ".validate"), Kind: hooks.Validate, Owner: "core:edge", Label: "Racksail",
				Security: true, Failure: hooks.Block, OnValidate: check,
			})
		}
	}
	return out
}
