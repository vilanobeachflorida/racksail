package publishing

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Errors reconciling what is published.
var (
	ErrEdge = i18n.Define("edge.unavailable", http.StatusServiceUnavailable,
		"The edge couldn't take the change: {reason}")
	ErrNoForwardAuth = i18n.Define("edge.no_forward_auth", http.StatusConflict,
		"{host} can't have the panel's sign-in in front, because the edge can't reach the panel to ask about requests. Publish it for everyone if it has a sign-in of its own.")
)

// bundlePriority puts a certificate's route behind the other routes of its
// hosts, so a site on the same name still answers there.
const bundlePriority = -1000

// route is the edge's route of a publication: a proxy to its upstream,
// asking the panel about every request first when it has the panel's
// sign-in in front.
func (s *Service) route(obj *publication) (edge.Route, error) {
	p := obj.Spec
	if p.Port != 0 && obj.Server != "" {
		// Its owner was moved to another server of the cluster since.
		return edge.Route{}, ErrNoHostname.New("what", p.Name)
	}
	r := edge.Route{
		ID: webRouteID, Owner: obj.ID, Port: p.Port, Path: p.Path, TLS: edge.TLS{Mode: edge.TLSAuto},
		SignIns: string(p.SignIns),
		Handler: edge.Handler{
			Type: edge.HandleProxy, StripPath: p.StripPath, HealthPath: p.HealthPath,
			Upstreams: []edge.Upstream{{Network: p.Upstream.Network, Address: p.Upstream.Address, TLS: p.Upstream.TLS}},
		},
	}
	if p.Host != "" {
		r.Hosts = []string{p.Host}
	}
	if p.Access == capabilities.EdgePanel {
		// The edge of another server of a cluster can't reach the panel's
		// edge-facing socket to ask about requests.
		if obj.Server != "" {
			return edge.Route{}, ErrNoForwardAuth.New("host", p.at())
		}
		panel, err := s.panelUpstream()
		if err != nil {
			return edge.Route{}, ErrNoForwardAuth.Wrap(err, "host", p.at())
		}
		r.Auth = &edge.Auth{
			Panel: panel, Check: checkPath(obj), SignIn: SignInPath, SignInTo: CallbackPrefix + string(obj.ID),
			Headers: capabilities.EdgeHeaders, Cookie: cookieName(p.Port),
		}
	}
	if err := r.Validate(); err != nil {
		return edge.Route{}, ErrEdge.Wrap(err, "reason", err.Error())
	}
	return r, nil
}

// ready marks a status as carrying out the resource's generation.
func ready(st *store.Status, generation int64, now time.Time) {
	st.ObservedGeneration = generation
	st.Phase = store.PhaseReady
	st.Message, st.Code, st.Params = "", "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: generation}, now)
}

// failed marks a status as not carried out, for err.
func failed(st *store.Status, generation int64, err error, now time.Time) {
	e := i18n.From(err)
	st.ObservedGeneration = generation
	st.Phase = store.PhaseFailed
	st.Message, st.Code, st.Params = e.Message, e.Code, e.Params
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, now)
}

// edgeError says what the edge answered, as an error with a code.
func edgeError(err error) error {
	if i18n.CodeOf(err) != "" {
		return err
	}
	return ErrEdge.Wrap(err, "reason", err.Error())
}

// pageRules dress the edge's own pages for a publication, such as the one
// for an upstream that doesn't answer, in the theme of the reseller that
// hosts it. They are nil for the server's theme, which the edge wears for
// every route without an error template of its own.
func (s *Service) pageRules(ctx context.Context, obj *publication) *edge.Rules {
	if s.opts.Themes == nil || s.opts.Store == nil {
		return nil
	}
	page, err := s.opts.Themes.ErrorTemplate(ctx, s.opts.Store, obj.Scope)
	if err != nil {
		s.opts.Log.Warn("dressing a publication's error pages in its host's theme", "publication", obj.ID, "error", err)
	}
	if page == "" {
		return nil
	}
	return &edge.Rules{ErrorTemplate: page}
}

type publicationReconciler struct{ s *Service }

// Plan has nothing to do on the machine: the edge is the panel's to
// change. It refuses what the edge wouldn't take, such as the panel's
// sign-in in front where the edge can't reach the panel, so the preview
// says so.
func (r publicationReconciler) Plan(ctx context.Context, obj *publication, req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	_, err := r.s.route(obj)
	return reconcile.Plan{}, err
}

// Apply has the edge serve the publication, or no longer serve it; the
// sign-ins to one that goes end with it.
func (r publicationReconciler) Apply(ctx context.Context, obj *publication, plan reconcile.Plan, ex reconcile.Executor) (PublicationStatus, error) {
	s := r.s
	st := obj.Status
	now := s.opts.Now()
	s.seen.forget(obj.ID)
	// The edge of the server the publication's owner runs on serves it,
	// since only that edge reaches the owner's upstream.
	router, err := capabilities.EdgeOf(ctx, s.opts.Capabilities, s.opts.Router, obj.Server)
	if err != nil {
		err = edgeError(err)
		if !obj.Deleted() {
			failed(&st.Status, obj.Generation, err, now)
		}
		return st, err
	}
	if obj.Deleted() {
		if err := router.DeleteRoutes(ctx, obj.ID); err != nil {
			return st, edgeError(err)
		}
		return st, s.opts.Sessions.DeletePublication(ctx, obj.ID)
	}
	route, err := s.route(obj)
	if err == nil {
		route.Rules = s.pageRules(ctx, obj)
		if err = router.SetRoutes(ctx, obj.ID, []edge.Route{route}); err != nil {
			err = edgeError(err)
		}
	}
	if err != nil {
		failed(&st.Status, obj.Generation, err, now)
		return st, err
	}
	if obj.Spec.Access != capabilities.EdgePanel {
		if err := s.opts.Sessions.DeletePublication(ctx, obj.ID); err != nil {
			s.opts.Log.Warn("ending sign-ins to a publication open to everyone", "publication", obj.ID, "error", err)
		}
	}
	ready(&st.Status, obj.Generation, now)
	st.URL = publicationURL(obj.Spec)
	return st, nil
}

type certificate = store.Object[ServiceCertificateSpec, ServiceCertificateStatus]

type certificateReconciler struct{ s *Service }

// Plan removes the installed files of a certificate that goes. Installing
// waits for Apply, since only the edge has the certificate, once it got
// it.
func (r certificateReconciler) Plan(ctx context.Context, obj *certificate, req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{agent.RemoveCertificate.Step(agent.CertNameInput{Name: obj.Spec.Name})}}, nil
	}
	return reconcile.Plan{}, nil
}

// bundleRoute is the edge's route that keeps a certificate for all of a
// service's hosts. It answers nothing of its own: other routes of the
// hosts come first.
func bundleRoute(obj *certificate) edge.Route {
	return edge.Route{
		ID: certRouteID, Owner: obj.ID, Hosts: obj.Spec.Hosts, Priority: bundlePriority, TLS: edge.TLS{Mode: edge.TLSBundle},
		Handler: edge.Handler{Type: edge.HandleRespond, Code: http.StatusNotFound, Body: bundleTarget},
	}
}

// Apply has the edge keep the certificate, and installs it for the service
// once the edge has it, or whenever the edge renewed it, reloading the
// service's units that run. Until then the status says the certificate is
// on its way, and why the edge couldn't get it, if it couldn't.
func (r certificateReconciler) Apply(ctx context.Context, obj *certificate, plan reconcile.Plan, ex reconcile.Executor) (ServiceCertificateStatus, error) {
	s := r.s
	st := obj.Status
	now := s.opts.Now()
	if obj.Deleted() {
		if err := s.opts.Router.DeleteRoutes(ctx, obj.ID); err != nil {
			return st, edgeError(err)
		}
		_, err := ex.Run(ctx, plan.Steps)
		return st, err
	}
	fail := func(err error) (ServiceCertificateStatus, error) {
		failed(&st.Status, obj.Generation, err, now)
		return st, err
	}
	if err := s.opts.Router.SetRoutes(ctx, obj.ID, []edge.Route{bundleRoute(obj)}); err != nil {
		return fail(edgeError(err))
	}
	keeper, ok := s.opts.Router.(edge.CertificateKeeper)
	if !ok {
		return fail(ErrEdge.New("reason", "this edge doesn't hand out the certificates it keeps"))
	}
	state := edgeState(ctx, keeper, obj.ID)
	out, err := keeper.RouteCertificate(ctx, obj.ID, certRouteID)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		ready(&st.Status, obj.Generation, now)
		st.Phase = store.PhasePending
		st.Message = "Waiting for the certificate for " + strings.Join(obj.Spec.Hosts, ", ") + "."
		if state.Status == edge.CertFailed {
			st.Phase, st.Error = store.PhaseDegraded, state.Error
			st.Message = "The edge couldn't obtain the certificate for " + strings.Join(obj.Spec.Hosts, ", ") + " yet; it keeps trying."
		}
		return st, nil
	case err != nil:
		return fail(edgeError(err))
	}
	leaf, err := leafOf([]byte(out.Certificate))
	if err != nil {
		return fail(ErrEdge.New("reason", "the certificate it handed out doesn't parse: "+err.Error()))
	}
	results, err := ex.Run(ctx, []agent.Step{agent.InstallCertificate.Step(agent.CertificateInput{
		Name: obj.Spec.Name, Chain: []byte(out.Certificate), Key: []byte(out.Key), Group: obj.Spec.Group,
	})})
	if err != nil {
		return fail(err)
	}
	if len(results) > 0 && results[0].Result != nil && results[0].Result.Changed && len(obj.Spec.Reload) > 0 {
		if err := reloadRunning(ctx, ex, obj.Spec.Reload); err != nil {
			return fail(err)
		}
	}
	sum := sha256.Sum256(leaf.Raw)
	ready(&st.Status, obj.Generation, now)
	st.NotAfter, st.Issuer, st.Fingerprint, st.Error = leaf.NotAfter, leaf.Issuer.CommonName, hex.EncodeToString(sum[:]), ""
	if state.Status == edge.CertFailed {
		// The installed certificate still works while the edge retries its
		// renewal.
		st.Phase, st.Error = store.PhaseDegraded, state.Error
		st.Message = "The edge couldn't renew the certificate for " + strings.Join(obj.Spec.Hosts, ", ") + " yet; it keeps trying."
	}
	return st, nil
}

// Notify has the certificate's owner reconciled again whenever what is
// installed changed, or why the edge couldn't get it: the owner's
// configuration names the installed files once there are some, and its
// status says how its certificate stands, so both follow at once rather
// than at the next resync, which would take the change for drift.
func (r certificateReconciler) Notify(_ context.Context, before *store.Resource, applied json.RawMessage) []reconcile.Dependent {
	obj, err := CertificateKind.Decode(before)
	if err != nil || obj.Deleted() || obj.Spec.Owner == "" {
		return nil
	}
	var now ServiceCertificateStatus
	if err := json.Unmarshal(applied, &now); err != nil {
		return nil
	}
	was, name := obj.Status, obj.Spec.Name
	var reason string
	switch {
	case now.Fingerprint == was.Fingerprint && now.NotAfter.Equal(was.NotAfter):
		if now.Error == was.Error {
			return nil
		}
		reason = "what the edge says of its certificate " + name + " changed"
	case was.NotAfter.IsZero():
		reason = "its certificate " + name + " was installed"
	default:
		reason = "its certificate " + name + " was renewed"
	}
	return []reconcile.Dependent{{ID: obj.Spec.Owner, Reason: reason}}
}

// edgeState is what the edge says of a certificate's route.
func edgeState(ctx context.Context, keeper edge.CertificateKeeper, owner store.ID) edge.Certificate {
	certs, err := keeper.Certificates(ctx)
	if err != nil {
		return edge.Certificate{}
	}
	for _, c := range certs {
		if c.Bundle == string(owner)+"/"+certRouteID {
			return c
		}
	}
	return edge.Certificate{}
}

// reloadRunning reloads the units that are running, so they read the new
// certificate; those that don't run read it when they start.
func reloadRunning(ctx context.Context, ex reconcile.Executor, units []string) error {
	var asks []agent.Step
	for _, u := range units {
		asks = append(asks, agent.UnitStatus.Step(agent.UnitStatusInput{Name: u}))
	}
	results, err := ex.Run(ctx, asks)
	if err != nil {
		return err
	}
	var reload []agent.Step
	for i, res := range results {
		var unit system.UnitState
		if err := json.Unmarshal(res.Output, &unit); err != nil {
			return fmt.Errorf("reading the state of %s: %w", units[i], err)
		}
		if unit.Active() {
			reload = append(reload, agent.ReloadUnit.Step(agent.UnitInput{Name: units[i]}))
		}
	}
	if len(reload) == 0 {
		return nil
	}
	_, err = ex.Run(ctx, reload)
	return err
}

func leafOf(chain []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(chain)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("no PEM certificate")
	}
	return x509.ParseCertificate(block.Bytes)
}
