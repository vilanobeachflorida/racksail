package publishingapi

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/ownca"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// PermAuthorityReplace is for making the server's own authority anew.
var PermAuthorityReplace = auth.RegisterPermission("core.certificate.replace",
	"Make the server's own certificate authority anew, which every device then has to be told to trust.", store.ScopeServer)

// ErrNoAuthority says that the panel couldn't make an authority yet.
var ErrNoAuthority = i18n.Define("edge.no_authority", http.StatusNotFound,
	"The server has no certificate authority of its own yet. The panel makes one as it starts, and tries again every few minutes when it can't.")

// authorityType is what browsers and phones take the authority's file for:
// a certificate they offer to trust.
const authorityType = "application/x-x509-ca-cert"

// CertificateAuthority is the server's own certificate authority, whose
// file devices are given to trust.
type CertificateAuthority struct {
	State         ownca.State `json:"state" enum:"valid,early,ending,ended,unreadable" doc:"Whether it is valid by the server's clock. Early is not yet, so the clock is wrong, or was when it was made; ending is for less than two more months; and unreadable means that the panel can't read it, and knows none of the rest"`
	Name          string      `json:"name,omitempty" doc:"What it is called among a device's certificates" example:"Racksail on harbour (2026-12-29)"`
	Fingerprint   string      `json:"fingerprint,omitempty" doc:"The SHA-256 of its certificate, as devices show it"`
	NotBefore     time.Time   `json:"notBefore,omitzero" doc:"When it becomes valid, two days before it was made"`
	NotAfter      time.Time   `json:"notAfter,omitzero" doc:"When it expires"`
	FirstDownload time.Time   `json:"firstDownload,omitzero" doc:"When its file was first downloaded; from then on it stays until someone replaces it"`
	Names         []string    `json:"names,omitempty" doc:"The server's names and addresses it vouches for"`
	Uncovered     []string    `json:"uncovered,omitempty" doc:"The server's names and addresses it may not vouch for, since the server had none of them when it was made; a new one would"`
	Panel         bool        `json:"panel" doc:"Whether the panel's own port uses its certificate where no public authority certifies the panel, as it does unless the panel's settings name a certificate"`
}

type authorityOutput struct {
	Body CertificateAuthority
}

// authorityFileInput is a request for the authority's file.
type authorityFileInput struct {
	host string
}

// Resolve implements huma.Resolver.
func (in *authorityFileInput) Resolve(ctx huma.Context) []error {
	in.host = ctx.Host()
	return nil
}

type replaceAuthorityInput struct {
	api.KeyedParams
}

// ownAuthority is the server's authority, as the API describes it.
func ownAuthority(svc *modules.Services) (*ownca.Service, *authorityOutput, error) {
	if svc == nil || svc.OwnCA == nil {
		return nil, nil, ErrNoAuthority.New()
	}
	st, ok := svc.OwnCA.Status()
	if !ok {
		return nil, nil, ErrNoAuthority.New()
	}
	return svc.OwnCA, &authorityOutput{Body: CertificateAuthority{
		State: st.State, Name: st.Name, Fingerprint: st.Fingerprint, NotBefore: st.NotBefore, NotAfter: st.NotAfter, FirstDownload: st.Given,
		Names: st.Covers, Uncovered: st.Uncovered, Panel: st.Panel,
	}}, nil
}

func registerAuthority(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "getCertificateAuthority", Method: http.MethodGet, Path: api.Prefix + "/edge/authority", Tags: tags, Security: api.Protected,
		Summary: "See the server's own certificate authority",
		Description: "No public authority certifies an address or a name on a private network, so the server has an authority of its own that does. Browsers " +
			"warn about its certificates until the device trusts its file, which downloadCertificateAuthority answers with. It can vouch for the server's " +
			"own names and addresses and for private networks, and for nothing else.",
	}
	api.Describe(&op, api.Info{Permission: string(PermCertificateRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*authorityOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermCertificateRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		_, out, err := ownAuthority(svc)
		return out, err
	})

	// Where browsers warn about the panel, a device needs the file to sign
	// in safely. What the server is called and the networks it may vouch
	// for are nobody's business on the internet, and once someone has the
	// file, the panel no longer makes another by itself when the server
	// gets a name this one can't vouch for. A request at a public name may
	// come from there too, through a proxy on a network of the server's.
	op = huma.Operation{
		OperationID: "downloadCertificateAuthority", Method: http.MethodGet, Path: api.Prefix + "/edge/authority/file", Tags: tags,
		Summary: "Download the file that has a device trust the server",
		Description: "Answers with the certificate of the server's own authority, in PEM. A device that trusts it opens the panel without a warning, also " +
			"once the panel's certificate is renewed or the server's address changes. It holds no key. On the server's own networks it works without " +
			"signing in, at an address or a name of a private network, since a device needs it to sign in safely.",
		Responses: map[string]*huma.Response{"200": {Description: "The certificate, in PEM", Content: map[string]*huma.MediaType{
			authorityType: {Schema: &huma.Schema{Type: "string", Format: "binary"}},
		}}},
	}
	api.Describe(&op, api.Info{Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *authorityFileInput) (*huma.StreamResponse, error) {
		if _, ok := auth.ActorFrom(ctx); !ok && (auth.ClientFrom(ctx).Stranger || edge.PublicName(edge.NormalizeHost(in.host))) {
			return nil, i18n.ErrUnauthenticated.New()
		}
		ca, _, err := ownAuthority(svc)
		if err != nil {
			return nil, err
		}
		name, file, err := ca.File(ctx)
		if errors.Is(err, ownca.ErrNone) {
			err = ErrNoAuthority.Wrap(err)
		}
		if err != nil {
			return nil, err
		}
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			hc.SetHeader("Content-Type", authorityType)
			// A phone offers to trust a certificate it opens, and only
			// saves one it's told to download.
			hc.SetHeader("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": name}))
			hc.SetHeader("Content-Length", strconv.Itoa(len(file)))
			hc.SetHeader("Cache-Control", "no-store")
			_, _ = hc.BodyWriter().Write(file)
		}}, nil
	})

	op = huma.Operation{
		OperationID: "replaceCertificateAuthority", Method: http.MethodPost, Path: api.Prefix + "/edge/authority/replace", Tags: tags, Security: api.Protected,
		Summary: "Make the server's own certificate authority anew",
		Description: "Gives the server a new authority with a new key, for every name and address it has now, and the panel a certificate from it. Browsers " +
			"warn about the panel again on every device until the device trusts the new file. It's for when the old one doesn't vouch for a name the " +
			"server got since, runs out soon, can't be read, or its key may have got out. The audit log records it as core.certificate.replace. A dry run " +
			"only checks that there is one to replace.",
	}
	api.Describe(&op, api.Info{Permission: string(PermAuthorityReplace), Risk: store.RiskMedium})
	huma.Register(a, op, func(ctx context.Context, in *replaceAuthorityInput) (*authorityOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermAuthorityReplace, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		ca, before, err := ownAuthority(svc)
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "replaceCertificateAuthority", in.KeyedParams, func() (*authorityOutput, error) {
			if in.DryRun {
				return before, nil
			}
			err := ca.Replace(ctx)
			if errors.Is(err, ownca.ErrNone) {
				err = ErrNoAuthority.Wrap(err)
			}
			_, after, readErr := ownAuthority(svc)
			if err == nil {
				err = readErr
			}
			auditReplacement(ctx, svc, before, after, err)
			if err != nil {
				return nil, err
			}
			return after, nil
		})
	})
}

// auditReplacement records that someone made the server's authority anew,
// or tried to: failed, with the reason, when cause isn't nil.
func auditReplacement(ctx context.Context, svc *modules.Services, before, after *authorityOutput, cause error) {
	actor, ok := auth.ActorFrom(ctx)
	if svc.Audit == nil || !ok {
		return
	}
	rec := events.AuditRecord{
		Actor: *actor, Action: string(PermAuthorityReplace), Scope: store.ServerScope(), Outcome: events.OutcomeSuccess,
		Summary: "Made the server's own certificate authority anew", RequestID: events.RequestID(ctx),
	}
	fingerprints := map[string]string{}
	if before.Body.Fingerprint != "" {
		fingerprints["before"] = before.Body.Fingerprint
	}
	if cause != nil {
		rec.Outcome, rec.Reason = events.OutcomeFailed, i18n.From(cause).Message
		rec.Summary = "Make the server's own certificate authority anew"
	} else {
		fingerprints["after"] = after.Body.Fingerprint
	}
	rec.Details, _ = json.Marshal(fingerprints)
	if err := svc.Audit.Record(context.WithoutCancel(ctx), rec); err != nil && svc.Log != nil {
		svc.Log.Error("writing an audit record", "action", rec.Action, "error", err)
	}
}
