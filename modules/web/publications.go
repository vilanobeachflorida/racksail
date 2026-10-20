package web

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The web module runs the edge's routing, so it publishes other modules'
// web interfaces through it (edge.routes) and keeps certificates for their
// services that aren't websites (edge.certificates). Each owner's
// publications are one web.publication, and each certificate a
// web.certificate, made through the owner's own change sets.

// PublicationSpec is what an owner publishes through the edge.
type PublicationSpec struct {
	Owner        store.ID                       `json:"owner" doc:"The resource whose web interfaces these are"`
	OwnerKind    string                         `json:"ownerKind" doc:"Its kind"`
	Publications []capabilities.EdgePublication `json:"publications" maxItems:"20" doc:"The web interfaces served"`
}

// PublicationStatus is what the reconciler last saw of a publication.
type PublicationStatus struct {
	store.Status
	URLs map[string]string `json:"urls,omitempty" doc:"Where each web interface is, by name"`
}

// Publication is web.publication.
var Publication = store.Define[PublicationSpec, PublicationStatus](store.KindInfo{
	Name: "web.publication", Prefix: "pub", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer, store.ScopeReseller},
	Title: "Publication", Plural: "publications",
	Description: "Web interfaces of an app, a VM or another resource, served through the edge with HTTPS at host names of their own. " +
		"The modules whose resources they are make them; they go when those resources do.",
	Indexes: []store.Index{{Name: "owner", Path: "owner"}, {Name: "host", Path: "publications.host", Fold: true}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "share-2", TitleField: "ownerKind",
		Columns: []store.Column{{Field: "spec.owner", Format: "link"}, {Field: "spec.publications.host"}, {Field: "status.phase", Format: "status"}},
	},
	Backup: store.Backup{Exclude: true, Reason: "A publication is settings its owner makes again; the owner's backup holds its data."},
}).WithValidator(validatePublication)

var publicationName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

func validatePublication(_ context.Context, obj, _ *store.Object[PublicationSpec, PublicationStatus]) error {
	var fields []i18n.FieldError
	bad := func(path, reason string, args ...any) {
		fields = append(fields, i18n.Field("spec."+path, i18n.ErrBadValue, "reason", fmt.Sprintf(reason, args...)))
	}
	names := map[string]bool{}
	for i, p := range obj.Spec.Publications {
		if !publicationName.MatchString(p.Name) || names[p.Name] {
			bad(fmt.Sprintf("publications[%d].name", i), "names are unique, of lowercase letters, digits and dashes, starting with a letter")
		}
		names[p.Name] = true
		if p.Host != "" {
			if err := checkHost(p.Host); err != nil {
				bad(fmt.Sprintf("publications[%d].host", i), "%v", err)
			}
		}
		if p.Access != "" && p.Access != capabilities.EdgePublic {
			return capabilities.ErrPanelAccessUnavailable.New("publication", p.Name)
		}
		if p.Upstream.Network != "tcp" && p.Upstream.Network != "unix" {
			bad(fmt.Sprintf("publications[%d].upstream.network", i), "use tcp or unix")
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// CertificateSpec is a certificate kept for a service.
type CertificateSpec struct {
	Owner     store.ID `json:"owner" doc:"The resource the certificate is for"`
	OwnerKind string   `json:"ownerKind" doc:"Its kind"`
	Name      string   `json:"name" pattern:"^[a-z0-9][a-z0-9._-]{0,62}$" doc:"Names the installed files, /etc/racksail/certs/<name>" example:"mail"`
	Hosts     []string `json:"hosts" maxItems:"50" doc:"The names the certificate is for" example:"mail.example.com"`
	Group     string   `json:"group,omitempty" doc:"The system group that may read the key" example:"mail"`
	Reload    []string `json:"reload,omitempty" maxItems:"10" doc:"The units reloaded when the certificate changes"`
}

// CertificateStatus is what the reconciler last saw of a certificate.
type CertificateStatus struct {
	store.Status
	NotAfter    *time.Time `json:"notAfter,omitempty" doc:"When the installed certificate expires"`
	Issuer      string     `json:"issuer,omitempty" doc:"Who issued it"`
	Error       string     `json:"error,omitempty" doc:"Why the last attempt to obtain it failed"`
	Fingerprint string     `json:"fingerprint,omitempty" doc:"The SHA-256 fingerprint of the installed certificate"`
}

// Certificate is web.certificate.
var Certificate = store.Define[CertificateSpec, CertificateStatus](store.KindInfo{
	Name: "web.certificate", Prefix: "svccert", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount, store.ScopeReseller},
	Title: "Service certificate", Plural: "certificates",
	Description: "A certificate the edge obtains and renews for a service that isn't a website, such as mail or DNS over TLS, " +
		"installed where the service reads it, which is reloaded whenever it changes.",
	Indexes: []store.Index{{Name: "owner", Path: "owner"}, {Name: "certName", Path: "name", Unique: true}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "shield-check", TitleField: "name", SubtitleField: "hosts",
		Columns: []store.Column{{Field: "spec.hosts"}, {Field: "status.notAfter", Format: "date"}, {Field: "status.phase", Format: "status"}},
	},
	Backup: store.Backup{Exclude: true, Reason: "Certificates are obtained again from their authority whenever they are needed."},
}).WithValidator(validateCertificate)

func validateCertificate(_ context.Context, obj, old *store.Object[CertificateSpec, CertificateStatus]) error {
	var fields []i18n.FieldError
	bad := func(path, reason string, args ...any) {
		fields = append(fields, i18n.Field("spec."+path, i18n.ErrBadValue, "reason", fmt.Sprintf(reason, args...)))
	}
	if !system.ValidCertName(obj.Spec.Name) {
		bad("name", "use lowercase letters, digits, dots, dashes and underscores")
	}
	if old != nil && old.Spec.Name != obj.Spec.Name {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
	}
	if len(obj.Spec.Hosts) == 0 {
		bad("hosts", "name at least one host the certificate is for")
	}
	for i, h := range obj.Spec.Hosts {
		if err := checkHost(h); err != nil {
			bad(fmt.Sprintf("hosts[%d]", i), "%v", err)
		}
	}
	for i, u := range obj.Spec.Reload {
		if !system.ValidUnitName(u) {
			bad(fmt.Sprintf("reload[%d]", i), "%q isn't a unit's name", u)
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// certificatePaths are where a certificate is installed.
func certificatePaths(name string) (chain, key string) {
	dir := path.Join(system.CertsDir, name)
	return path.Join(dir, "fullchain.pem"), path.Join(dir, "privkey.pem")
}

// edgePublishing implements capabilities.EdgePublishing.
type edgePublishing struct{ m *Module }

// Supports implements capabilities.EdgePublishing: panel access needs the
// core's forward authentication, which isn't there yet.
func (e edgePublishing) Supports(access capabilities.EdgeAccess) bool {
	return access == capabilities.EdgePublic
}

// Publish implements capabilities.EdgePublishing.
func (e edgePublishing) Publish(ctx context.Context, rd store.Reader, req capabilities.PublishRequest) (capabilities.PublishPlan, error) {
	if err := req.Owner.Validate(); err != nil {
		return capabilities.PublishPlan{}, err
	}
	pubs := slices.Clone(req.Publications)
	plan := capabilities.PublishPlan{URLs: map[string]string{}}
	for i := range pubs {
		p := &pubs[i]
		if p.Access == "" {
			p.Access = capabilities.EdgePublic
		}
		if !e.Supports(p.Access) {
			return capabilities.PublishPlan{}, capabilities.ErrPanelAccessUnavailable.New("publication", p.Name)
		}
		if p.Host == "" {
			fqdn, addr := e.m.serverName()
			p.Host = temporaryHost(p.Name+"-"+shortID(req.Owner.ID), fqdn, addr)
		}
		plan.URLs[p.Name] = "https://" + p.Host + p.Path
	}
	existing, err := capabilities.OwnedBy(ctx, rd, Publication.Name(), req.Owner.ID)
	if err != nil {
		return capabilities.PublishPlan{}, err
	}
	if len(pubs) == 0 {
		changes, err := e.Unpublish(ctx, rd, req.Owner.ID)
		plan.Changes = changes
		return plan, err
	}
	spec := PublicationSpec{Owner: req.Owner.ID, OwnerKind: req.Owner.Kind, Publications: pubs}
	var id store.ID
	if len(existing) > 0 {
		id = existing[0].ID
		plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpUpdate, Kind: Publication.Name(), ID: id, Spec: mustJSON(spec), Labels: req.Owner.Labels(existing[0].Labels)})
	} else {
		id = store.NewID("pub")
		plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: Publication.Name(), ID: id, Scope: req.Owner.Scope, Spec: mustJSON(spec), Labels: req.Owner.Labels(nil)})
	}
	plan.Publications = pubs
	if dns, err := capabilities.DNS.Get(e.m.caps()); err == nil {
		var hosts []string
		for _, p := range pubs {
			hosts = append(hosts, p.Host)
		}
		pubOwner := capabilities.Owner{ID: id, Kind: Publication.Name(), Scope: req.Owner.Scope}
		records := e.m.addressRecords(ctx, rd, pubOwner, hosts)
		recPlan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{Owner: pubOwner, Records: records})
		if err != nil {
			return capabilities.PublishPlan{}, err
		}
		plan.Changes = append(plan.Changes, recPlan.Changes...)
		plan.Manual = recPlan.Manual
	}
	return plan, nil
}

// shortID is the end of a resource's ID, for temporary host names.
func shortID(id store.ID) string {
	s := strings.ToLower(string(id))
	if i := strings.LastIndexByte(s, '_'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 8 {
		s = s[len(s)-8:]
	}
	return s
}

// Unpublish implements capabilities.EdgePublishing.
func (e edgePublishing) Unpublish(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	owned, err := capabilities.OwnedBy(ctx, rd, Publication.Name(), owner)
	if err != nil {
		return nil, err
	}
	var out []changeset.Change
	if dns, err := capabilities.DNS.Get(e.m.caps()); err == nil {
		for _, p := range owned {
			changes, err := dns.Release(ctx, rd, p.ID)
			if err != nil {
				return nil, err
			}
			out = append(out, changes...)
		}
	}
	for _, p := range owned {
		out = append(out, changeset.Change{Op: changeset.OpDelete, Kind: Publication.Name(), ID: p.ID})
	}
	return out, nil
}

// Publications implements capabilities.EdgePublishing.
func (e edgePublishing) Publications(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.EdgePublication, error) {
	owned, err := capabilities.OwnedBy(ctx, rd, Publication.Name(), owner)
	if err != nil {
		return nil, err
	}
	var out []capabilities.EdgePublication
	for _, r := range owned {
		p, err := Publication.Decode(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Spec.Publications...)
	}
	return out, nil
}

// publicationReconciler gives the edge an owner's publications.
type publicationReconciler struct{ m *Module }

// publicationRoutes are the routes of a publication.
func publicationRoutes(p *store.Object[PublicationSpec, PublicationStatus]) ([]edge.Route, error) {
	var routes []edge.Route
	for _, pub := range p.Spec.Publications {
		tls := edge.TLS{Mode: edge.TLSAuto}
		if strings.HasSuffix(pub.Host, ".sslip.io") || strings.HasSuffix(pub.Host, ".localhost") {
			tls = edge.TLS{Mode: edge.TLSOnDemand, Ask: true}
		}
		r := edge.Route{
			ID: pub.Name, Owner: p.ID, Hosts: []string{pub.Host}, Path: pub.Path, TLS: tls,
			Handler: edge.Handler{
				Type: edge.HandleProxy, StripPath: pub.StripPath, HealthPath: pub.HealthPath,
				Upstreams: []edge.Upstream{{Network: pub.Upstream.Network, Address: pub.Upstream.Address, TLS: pub.Upstream.TLS}},
			},
			Headers: securityHeaders("basic"),
		}
		if err := r.Validate(); err != nil {
			return nil, err
		}
		routes = append(routes, r)
	}
	return routes, nil
}

func (r publicationReconciler) Plan(_ context.Context, obj *store.Object[PublicationSpec, PublicationStatus], _ reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	routes, err := publicationRoutes(obj)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Effects: routeEffects(routes)}, nil
}

func (r publicationReconciler) Apply(ctx context.Context, obj *store.Object[PublicationSpec, PublicationStatus], plan reconcile.Plan, ex reconcile.Executor) (PublicationStatus, error) {
	st := obj.Status
	var err error
	router := r.m.edge()
	switch {
	case obj.Deleted():
		if router != nil {
			err = router.DeleteRoutes(ctx, obj.ID)
		}
	default:
		var routes []edge.Route
		if routes, err = publicationRoutes(obj); err == nil && router != nil {
			err = router.SetRoutes(ctx, obj.ID, routes)
		}
		st.URLs = map[string]string{}
		for _, p := range obj.Spec.Publications {
			st.URLs[p.Name] = "https://" + p.Host + p.Path
		}
	}
	return st, reconcile.ApplySteps(ctx, obj.Generation, reconcile.Plan{}, failedRun{err}, &st.Status, time.Now())
}

// serviceCertificates implements capabilities.ServiceCertificates.
type serviceCertificates struct{ m *Module }

// Request implements capabilities.ServiceCertificates.
func (s serviceCertificates) Request(ctx context.Context, rd store.Reader, req capabilities.CertificateRequest) (capabilities.CertificatePlan, error) {
	if err := req.Owner.Validate(); err != nil {
		return capabilities.CertificatePlan{}, err
	}
	spec := CertificateSpec{Owner: req.Owner.ID, OwnerKind: req.Owner.Kind, Name: req.Name, Hosts: req.Hosts, Group: req.Group, Reload: req.Reload}
	owned, err := capabilities.OwnedBy(ctx, rd, Certificate.Name(), req.Owner.ID)
	if err != nil {
		return capabilities.CertificatePlan{}, err
	}
	chain, key := certificatePaths(req.Name)
	plan := capabilities.CertificatePlan{Certificate: capabilities.ServiceCertificate{Name: req.Name, Hosts: req.Hosts, Chain: chain, Key: key}}
	for _, r := range owned {
		c, err := Certificate.Decode(r)
		if err != nil {
			return plan, err
		}
		if c.Spec.Name == req.Name {
			plan.Changes = []changeset.Change{{Op: changeset.OpUpdate, Kind: Certificate.Name(), ID: c.ID, Spec: mustJSON(spec), Labels: req.Owner.Labels(c.Labels)}}
			if c.Status.NotAfter != nil {
				plan.Certificate.NotAfter = *c.Status.NotAfter
			}
			plan.Certificate.Issuer, plan.Certificate.Error = c.Status.Issuer, c.Status.Error
			return plan, nil
		}
	}
	plan.Changes = []changeset.Change{{Op: changeset.OpCreate, Kind: Certificate.Name(), ID: store.NewID("svccert"), Scope: req.Owner.Scope, Spec: mustJSON(spec), Labels: req.Owner.Labels(nil)}}
	return plan, nil
}

// Release implements capabilities.ServiceCertificates.
func (s serviceCertificates) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	return capabilities.ReleaseOwned(ctx, rd, owner, Certificate.Name())
}

// Certificates implements capabilities.ServiceCertificates.
func (s serviceCertificates) Certificates(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.ServiceCertificate, error) {
	owned, err := capabilities.OwnedBy(ctx, rd, Certificate.Name(), owner)
	if err != nil {
		return nil, err
	}
	var out []capabilities.ServiceCertificate
	for _, r := range owned {
		c, err := Certificate.Decode(r)
		if err != nil {
			return nil, err
		}
		chain, key := certificatePaths(c.Spec.Name)
		sc := capabilities.ServiceCertificate{Name: c.Spec.Name, Hosts: c.Spec.Hosts, Chain: chain, Key: key, Issuer: c.Status.Issuer, Error: c.Status.Error}
		if c.Status.NotAfter != nil {
			sc.NotAfter = *c.Status.NotAfter
		}
		out = append(out, sc)
	}
	return out, nil
}

// certificateReconciler has the edge obtain a service's certificate, by
// routing its names, and installs it where the service reads it.
type certificateReconciler struct{ m *Module }

func certificateRoute(c *store.Object[CertificateSpec, CertificateStatus]) edge.Route {
	return edge.Route{
		ID: "certificate", Owner: c.ID, Hosts: c.Spec.Hosts, TLS: edge.TLS{Mode: edge.TLSAuto},
		Handler: edge.Handler{Type: edge.HandleRespond, Code: 404, Body: "This name is for a service other than a website."},
	}
}

func (r certificateReconciler) Plan(_ context.Context, obj *store.Object[CertificateSpec, CertificateStatus], _ reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{agent.RemoveCertificate.Step(agent.CertNameInput{Name: obj.Spec.Name})}}, nil
	}
	return reconcile.Plan{Effects: []system.Effect{{Type: system.EffectCertificate, Action: "obtain", Target: strings.Join(obj.Spec.Hosts, ", ")}}}, nil
}

func (r certificateReconciler) Apply(ctx context.Context, obj *store.Object[CertificateSpec, CertificateStatus], plan reconcile.Plan, ex reconcile.Executor) (CertificateStatus, error) {
	st := obj.Status
	now := time.Now()
	router := r.m.edge()
	if obj.Deleted() {
		_, err := ex.Run(ctx, plan.Steps)
		if err == nil && router != nil {
			err = router.DeleteRoutes(ctx, obj.ID)
		}
		return st, reconcile.ApplySteps(ctx, obj.Generation, reconcile.Plan{}, failedRun{err}, &st.Status, now)
	}
	var err error
	if router != nil {
		err = router.SetRoutes(ctx, obj.ID, []edge.Route{certificateRoute(obj)})
	}
	if err == nil {
		err = r.install(ctx, obj, &st, ex)
	}
	err = reconcile.ApplySteps(ctx, obj.Generation, reconcile.Plan{}, failedRun{err}, &st.Status, now)
	if err == nil && st.Fingerprint == "" {
		st.Phase, st.Message = store.PhasePending, "The edge is obtaining the certificate."
	}
	return st, err
}

// install exports the certificate the edge obtained and installs it when
// it is new, reloading the service.
func (r certificateReconciler) install(ctx context.Context, obj *store.Object[CertificateSpec, CertificateStatus], st *CertificateStatus, ex reconcile.Executor) error {
	exporter, ok := r.m.edge().(edge.CertificateExporter)
	if !ok {
		return nil
	}
	subject := obj.Spec.Hosts[0]
	if certs, err := exporter.Certificates(ctx); err == nil {
		for _, c := range certs {
			if c.Subject == subject {
				st.Issuer, st.Error = c.Issuer, c.Error
			}
		}
	}
	cert, err := exporter.ExportCertificate(ctx, subject)
	if err != nil {
		// Not obtained yet; the next reconcile tries again.
		return nil
	}
	block, _ := pem.Decode([]byte(cert.Certificate))
	if block == nil {
		return fmt.Errorf("the edge's certificate for %s can't be read", subject)
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return err
	}
	fp := fingerprint(block.Bytes)
	if fp == st.Fingerprint {
		return nil
	}
	steps := []agent.Step{agent.InstallCertificate.Step(agent.CertificateInput{Name: obj.Spec.Name, Chain: []byte(cert.Certificate), Key: []byte(cert.Key), Group: obj.Spec.Group})}
	for _, u := range obj.Spec.Reload {
		steps = append(steps, agent.UnitStatus.Step(agent.UnitStatusInput{Name: u}))
	}
	results, err := ex.Run(ctx, steps)
	if err != nil {
		return err
	}
	// Only services that run are reloaded; one that is stopped reads the
	// new certificate when it starts.
	var reload []agent.Step
	for i, u := range obj.Spec.Reload {
		var state system.UnitState
		if i+1 < len(results) && json.Unmarshal(results[i+1].Output, &state) == nil && state.ActiveState == "active" {
			reload = append(reload, agent.ReloadUnit.Step(agent.UnitInput{Name: u}))
		}
	}
	if len(reload) > 0 {
		if _, err := ex.Run(ctx, reload); err != nil {
			return err
		}
	}
	na := leaf.NotAfter.UTC()
	st.NotAfter, st.Issuer, st.Fingerprint = &na, leaf.Issuer.CommonName, fp
	return nil
}
