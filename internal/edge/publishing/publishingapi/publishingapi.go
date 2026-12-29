// Package publishingapi adds to the API what the panel does with the edge
// itself: the route where the browser comes to sign in to a web interface
// published with the panel's sign-in in front, and the operations that
// list the certificates the edge serves, follow them and renew one, and
// those that hand out the server's own certificate authority.
//
// The sign-in answers the browser with redirects and short pages rather
// than JSON, so it is a route of its own rather than an operation, signed
// in as the API's routes are: by the panel's session.
package publishingapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func init() {
	api.RegisterExtension(api.Extension{
		Name: "edge", Reserved: []string{"edge"}, Operations: register, Streams: streams,
		Routes: map[string]func(svc *modules.Services) http.Handler{
			"GET " + publishing.StartPath: signIn,
		},
	})
}

// signIn is the panel's publishing's, when the panel has it.
func signIn(svc *modules.Services) http.Handler {
	if svc == nil || svc.Publishing == nil {
		return http.NotFoundHandler()
	}
	return svc.Publishing.SignIn()
}

// Permissions of the edge's certificates, which name every site's and
// service's names, so they are the server's.
var (
	PermCertificateRead  = auth.RegisterPermission("core.certificate.read", "See every certificate the edge serves, with its names, expiry and status.", store.ScopeServer)
	PermCertificateRenew = auth.RegisterPermission("core.certificate.renew", "Have the edge renew a certificate it obtained now, ahead of its schedule.", store.ScopeServer)
)

// Errors the operations answer with.
var (
	ErrNoEdge          = i18n.Define("edge.no_edge", http.StatusConflict, "The edge isn't serving anything here yet, so it has no certificates.")
	ErrNotRenewable    = i18n.Define("edge.not_renewable", http.StatusConflict, "The edge doesn't renew {subject} itself: it is uploaded, obtained at visits, or shared by a service's names. Renew it where it comes from.")
	ErrNoCertificate   = i18n.Define("edge.no_certificate", http.StatusNotFound, "The edge has no certificate for {subject}.")
	ErrRenewFailed     = i18n.Define("edge.renew_failed", http.StatusBadGateway, "The edge couldn't start renewing {subject}: {reason}")
	errNoCertificateOp = errors.New("the edge here doesn't list its certificates")
)

var tags = []string{"Edge"}

// EdgeCertificate is a certificate the edge serves.
type EdgeCertificate struct {
	Subject   string     `json:"subject" doc:"What the edge keeps it under: a host name, an address, or an uploaded certificate's name"`
	Names     []string   `json:"names,omitempty" doc:"The names and addresses it is for"`
	Source    string     `json:"source,omitempty" enum:"acme,local,uploaded" doc:"Where it comes from: a public authority over ACME, the edge's local authority, or an upload; left out while the edge doesn't know which authority takes its names"`
	Issuer    string     `json:"issuer,omitempty" doc:"Who issued it"`
	NotBefore time.Time  `json:"notBefore,omitzero" doc:"When it starts being valid"`
	NotAfter  time.Time  `json:"notAfter,omitzero" doc:"When it expires"`
	Status    string     `json:"status" enum:"obtaining,valid,failed,missing,expired" doc:"Whether the edge has it: being obtained, valid, failing to be obtained, not there yet, or expired"`
	Error     string     `json:"error,omitempty" doc:"Why the last attempt to obtain it failed"`
	Owners    []store.ID `json:"owners,omitempty" doc:"The resources whose routes use it, such as sites"`
	Panel     bool       `json:"panel,omitempty" doc:"Whether the panel's own routes use it, as at the panel's host name; the panel is no resource, so it isn't among the owners"`
	Bundle    string     `json:"bundle,omitempty" doc:"The route whose names share it, as owner/route, for a service's certificate"`
	Renewable bool       `json:"renewable,omitempty" doc:"Whether the edge obtains and renews it ahead of any visit, and so renews it when asked"`
}

type certificateList struct {
	Body struct {
		Certificates []EdgeCertificate `json:"certificates" doc:"The certificates the edge serves, by subject"`
	}
}

// EdgeCertificatesChange is every certificate the edge serves, as the
// stream sends them whenever one changes.
type EdgeCertificatesChange struct {
	Certificates []EdgeCertificate `json:"certificates" doc:"The certificates the edge serves, by subject"`
}

// certificatesEvery is how often the stream of the edge's certificates
// asks the edge for them: the edge doesn't say when one changes, so the
// stream asks while someone follows it, and the screen never polls. Tests
// shorten it.
var certificatesEvery = 5 * time.Second

type renewInput struct {
	api.KeyedParams
	Subject string `path:"subject" maxLength:"255" doc:"The certificate's subject, as the list names it" example:"shop.example.com"`
}

type renewOutput struct {
	Body struct {
		Subject string `json:"subject" doc:"The certificate being renewed"`
	}
}

// keeper is the panel's router when it reaches an edge that keeps
// certificates.
func keeper(svc *modules.Services) (edge.CertificateKeeper, error) {
	if svc == nil || svc.Edge == nil {
		return nil, ErrNoEdge.New()
	}
	k, ok := svc.Edge.(edge.CertificateKeeper)
	if !ok {
		return nil, i18n.ErrUnavailable.Wrap(errNoCertificateOp, "what", "The edge's certificates")
	}
	return k, nil
}

// certificates lists the certificates the edge serves, none without an
// edge.
func certificates(ctx context.Context, svc *modules.Services) ([]EdgeCertificate, error) {
	out := []EdgeCertificate{}
	k, err := keeper(svc)
	switch {
	case ErrNoEdge.Is(err):
		return out, nil
	case err != nil:
		return nil, err
	}
	certs, err := k.Certificates(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range certs {
		// The panel's own routes go by an owner that names no resource.
		owners := slices.DeleteFunc(slices.Clone(c.Owners), func(id store.ID) bool { return id == edge.PanelOwner })
		out = append(out, EdgeCertificate{
			Subject: c.Subject, Names: c.Names, Source: c.Source, Issuer: c.Issuer, NotBefore: c.NotBefore, NotAfter: c.NotAfter,
			Status: c.Status, Error: c.Error, Owners: owners, Panel: len(owners) < len(c.Owners), Bundle: c.Bundle, Renewable: c.Renewable,
		})
	}
	return out, nil
}

// streams follow the edge's certificates.
func streams(svc *modules.Services) []api.ExtensionStream {
	op := huma.Operation{
		OperationID: "streamEdgeCertificates", Method: http.MethodGet, Path: api.Prefix + "/edge/certificates/stream", Tags: tags, Security: api.Protected,
		Summary: "Follow the edge's certificates",
		Description: "Streams the certificates the edge serves, as Server-Sent Events: all of them once the stream opens, as the list " +
			"describes them, and all of them again whenever one changes, as when it's obtained, renewed, fails, expires, or comes or goes " +
			"with what uses it. The stream asks the edge every few seconds while it's open.",
	}
	api.Describe(&op, api.Info{Permission: string(PermCertificateRead), Risk: store.RiskRead, Stream: true})
	return []api.ExtensionStream{{
		Operation: op,
		Events:    map[string]any{"certificates": EdgeCertificatesChange{}},
		Open: func(ctx context.Context) (api.Follow, error) {
			if err := api.Authorize(ctx, svc.Authorizer, PermCertificateRead, auth.Target{Scope: store.ServerScope()}); err != nil {
				return nil, err
			}
			if _, err := keeper(svc); err != nil && !ErrNoEdge.Is(err) {
				return nil, err
			}
			return func(ctx context.Context, send func(event, id string, data any) error, ready func() error) error {
				return followCertificates(ctx, svc, certificatesEvery, send, ready)
			}, nil
		},
	}}
}

// followCertificates sends the edge's certificates, and again each time
// the edge, asked every so often, lists them differently. When the edge
// can't say, the list stays as it was last sent.
func followCertificates(ctx context.Context, svc *modules.Services, every time.Duration, send func(event, id string, data any) error, ready func() error) error {
	if err := ready(); err != nil {
		return err
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	// What was last sent, as the client got it.
	var last []byte
	for {
		if now, err := certificates(ctx, svc); err == nil {
			change := EdgeCertificatesChange{Certificates: now}
			raw, err := json.Marshal(change)
			if err != nil {
				return err
			}
			if !bytes.Equal(raw, last) {
				if err := send("certificates", "", change); err != nil {
					return err
				}
				last = raw
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func register(a huma.API, svc *modules.Services) {
	registerAuthority(a, svc)

	op := huma.Operation{
		OperationID: "listEdgeCertificates", Method: http.MethodGet, Path: api.Prefix + "/edge/certificates", Tags: tags, Security: api.Protected,
		Summary: "List the edge's certificates",
		Description: "Every certificate the edge serves: those it obtains for sites and the panel before anyone visits, those obtained " +
			"at a visit, uploaded ones and those it shares with services such as mail, with the names each is for, when it expires, " +
			"whether the edge has it and why not, and the resources whose routes use it. A stopped edge serves none.",
	}
	api.Describe(&op, api.Info{Permission: string(PermCertificateRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*certificateList, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermCertificateRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		certs, err := certificates(ctx, svc)
		if err != nil {
			return nil, err
		}
		out := &certificateList{}
		out.Body.Certificates = certs
		return out, nil
	})

	op = huma.Operation{
		OperationID: "renewEdgeCertificate", Method: http.MethodPost, Path: api.Prefix + "/edge/certificates/{subject}/renew", Tags: tags, Security: api.Protected,
		Summary: "Renew a certificate now",
		Description: "Has the edge renew a certificate it obtains itself now rather than when a third of its life is left, as after " +
			"its authority revoked it. The renewal goes on in the background; the list says when it is done, or why it failed. " +
			"Uploaded certificates, those obtained at a visit and those a service shares are renewed where they come from. " +
			"The audit log records each renewal asked for, and each that couldn't start, as core.certificate.renew. " +
			"A dry run checks that the edge would renew it, and records nothing.",
	}
	api.Describe(&op, api.Info{Permission: string(PermCertificateRenew), Risk: store.RiskLow})
	huma.Register(a, op, func(ctx context.Context, in *renewInput) (*renewOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermCertificateRenew, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		k, err := keeper(svc)
		if err != nil {
			return nil, err
		}
		renewer, ok := k.(edge.CertificateRenewer)
		if !ok {
			return nil, i18n.ErrUnavailable.Wrap(errNoCertificateOp, "what", "Renewing the edge's certificates")
		}
		certs, err := k.Certificates(ctx)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(certs, func(c edge.Certificate) bool { return c.Subject == in.Subject && c.Bundle == "" })
		if i < 0 {
			return nil, ErrNoCertificate.New("subject", in.Subject)
		}
		cert := certs[i]
		if !cert.Renewable {
			err := ErrNotRenewable.New("subject", in.Subject)
			if !in.DryRun {
				auditRenewal(ctx, svc, cert, err)
			}
			return nil, err
		}
		return api.Keyed(ctx, "renewEdgeCertificate", in.KeyedParams, func() (*renewOutput, error) {
			out := &renewOutput{}
			out.Body.Subject = in.Subject
			if in.DryRun {
				return out, nil
			}
			err := renewer.RenewCertificate(ctx, in.Subject)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				err = ErrNoCertificate.Wrap(err, "subject", in.Subject)
			case err != nil:
				err = ErrRenewFailed.Wrap(err, "subject", in.Subject, "reason", err.Error())
			}
			auditRenewal(ctx, svc, cert, err)
			if err != nil {
				return nil, err
			}
			return out, nil
		})
	})
}

// renewal is what the audit log keeps of a renewal: the certificate, the
// names it is for and the resources whose routes use it.
type renewal struct {
	Subject string     `json:"subject"`
	Names   []string   `json:"names,omitempty"`
	Owners  []store.ID `json:"owners,omitempty"`
}

// auditRenewal records that someone had the edge renew a certificate, or
// tried to: failed, with the reason, when cause isn't nil. The renewal
// goes on by then, so a record that can't be written is logged rather
// than failing the request.
func auditRenewal(ctx context.Context, svc *modules.Services, cert edge.Certificate, cause error) {
	actor, ok := auth.ActorFrom(ctx)
	if svc == nil || svc.Audit == nil || !ok {
		return
	}
	details, _ := json.Marshal(renewal{Subject: cert.Subject, Names: cert.Names, Owners: cert.Owners})
	rec := events.AuditRecord{
		Actor: *actor, Action: string(PermCertificateRenew), Scope: store.ServerScope(), Outcome: events.OutcomeSuccess,
		Summary: "Started renewing the certificate for " + cert.Subject, Details: details, RequestID: events.RequestID(ctx),
	}
	if cause != nil {
		rec.Outcome, rec.Reason = events.OutcomeFailed, i18n.From(cause).Message
		rec.Summary = "Renew the certificate for " + cert.Subject
	}
	if err := svc.Audit.Record(context.WithoutCancel(ctx), rec); err != nil && svc.Log != nil {
		svc.Log.Error("writing an audit record", "action", rec.Action, "error", err)
	}
}
