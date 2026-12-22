package home

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// listAll lists a kind's resources that aren't being deleted.
func listAll[S, T any](ctx context.Context, rd store.Reader, kind *store.KindOf[S, T], index map[string]string) ([]*store.Object[S, T], error) {
	var out []*store.Object[S, T]
	q := store.Query{Index: index, Limit: store.MaxLimit}
	for {
		objs, next, err := kind.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			if !o.Deleted() {
				out = append(out, o)
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// secretRef is the reference of one of the module's own secrets, which
// belong to its own resource.
func (m *Module) secretRef(name string) (*modules.Services, secrets.Ref, error) {
	svc := m.services()
	if svc == nil || svc.Secrets == nil || svc.Modules == nil {
		return nil, "", fmt.Errorf("the home module can't keep secrets before it starts")
	}
	id, ok := svc.Modules.Resource(m.Manifest().ID)
	if !ok {
		return nil, "", fmt.Errorf("the home module isn't registered with the panel")
	}
	return svc, secrets.NewRef(id, name), nil
}

// keptSecret reads one of the module's own secrets; empty when it has
// none.
func (m *Module) keptSecret(ctx context.Context, name string) (string, error) {
	svc, ref, err := m.secretRef(name)
	if err != nil {
		return "", err
	}
	v, err := svc.Secrets.Get(ctx, ref)
	if secrets.ErrNotFound.Is(err) {
		return "", nil
	}
	return string(v), err
}

// putSecret keeps one of the module's own secrets.
func (m *Module) putSecret(ctx context.Context, name string, value []byte) error {
	svc, ref, err := m.secretRef(name)
	if err != nil {
		return err
	}
	return svc.Secrets.Put(ctx, ref, value)
}

// moduleSecret returns a random secret the module keeps for itself, making
// it the first time it is needed.
func (m *Module) moduleSecret(ctx context.Context, name string) (string, error) {
	m.secretMu.Lock()
	defer m.secretMu.Unlock()
	if v, err := m.keptSecret(ctx, name); err != nil || v != "" {
		return v, err
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	v := base64.RawURLEncoding.EncodeToString(raw)
	return v, m.putSecret(ctx, name, []byte(v))
}

// secretOf resolves a resource's secret reference; empty when it names
// none.
func secretOf(ctx context.Context, sec secrets.Reader, ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	if sec == nil {
		return "", fmt.Errorf("secrets can't be read here")
	}
	v, err := sec.Get(ctx, secrets.Ref(ref))
	if err != nil {
		return "", err
	}
	return string(v), nil
}

// nutConfig works out NUT's configuration from every UPS set up.
func (m *Module) nutConfig(ctx context.Context, rd store.Reader, sec secrets.Reader) (NUTConfig, error) {
	all, err := listAll(ctx, rd, UPS, nil)
	if err != nil {
		return NUTConfig{}, err
	}
	slices.SortFunc(all, func(a, b *store.Object[UPSSpec, UPSStatus]) int { return strings.Compare(a.Spec.Name, b.Spec.Name) })
	var c NUTConfig
	shared := false
	for _, u := range all {
		s := u.Spec
		powers := s.Load != "other"
		switch s.Connection {
		case "network":
			pw, err := secretOf(ctx, sec, s.Password)
			if err != nil {
				return NUTConfig{}, fmt.Errorf("the password of %s: %w", s.Name, err)
			}
			remote := s.RemoteName
			if remote == "" {
				remote = s.Name
			}
			c.Remote = append(c.Remote, RemoteUPS{
				Name: s.Name, RemoteName: remote, Host: s.Host, Port: s.HostPort, User: s.Username, Password: pw,
				Powers: powers, ShutdownAfter: s.ShutdownAfter,
			})
		default:
			d := UPSDevice{
				Name: s.Name, Driver: s.Driver, Port: s.Port, Description: s.Description, VendorID: s.VendorID, ProductID: s.ProductID, Serial: s.Serial,
				Powers: powers, ShutdownAfter: s.ShutdownAfter,
			}
			if s.Connection == "usb" {
				d.Port = "auto"
			}
			if s.Share.Enabled {
				pw, err := secretOf(ctx, sec, s.Share.Password)
				if err != nil {
					return NUTConfig{}, fmt.Errorf("the sharing password of %s: %w", s.Name, err)
				}
				d.SharePassword, shared = pw, true
			}
			c.UPS = append(c.UPS, d)
		}
	}
	if shared {
		c.Listen = []netip.Addr{netip.IPv4Unspecified(), netip.IPv6Unspecified()}
	}
	if c.Mode() != NUTNone {
		if c.Password, err = m.moduleSecret(ctx, "nut-password"); err != nil {
			return NUTConfig{}, err
		}
	}
	return c, nil
}

type upsReconciler struct{ m *Module }

// Concurrency keeps two UPSes from writing NUT's configuration at once.
func (r *upsReconciler) Concurrency() int { return 1 }

func (r *upsReconciler) Plan(ctx context.Context, obj *store.Object[UPSSpec, UPSStatus], req reconcile.Request) (reconcile.Plan, error) {
	c, err := r.m.nutConfig(ctx, req.Read, req.Secrets)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if c.Mode() == NUTNone {
		return reconcile.Plan{Steps: []agent.Step{RemoveNUT.Titled("Stop Network UPS Tools", NoInput{})}}, nil
	}
	c, patched, err := r.m.patchNUT(ctx, c)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps, err := modules.InstallSteps(ctx, req.Read, r.m.Manifest(), "nut", modules.Install{})
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps = append(steps, ConfigureNUT.Titled("Configure Network UPS Tools for "+upsList(c), NUTInput{Config: c}))
	plan := reconcile.Plan{
		Steps:   steps,
		Effects: append([]system.Effect{{Type: system.EffectProcess, Action: "run", Target: "Network UPS Tools", MemoryBytes: 8 << 20}}, patched...),
	}
	for _, unit := range upsUnits(c) {
		if strings.HasPrefix(unit, "nut-driver@") {
			continue
		}
		plan.Checks = append(plan.Checks, reconcile.HealthCheck{Name: strings.TrimSuffix(unit, ".service"), Type: reconcile.CheckUnit, Target: unit})
	}
	return plan, nil
}

// upsList names the UPSes of a configuration, for step titles.
func upsList(c NUTConfig) string {
	var names []string
	for _, u := range c.UPS {
		names = append(names, u.Name)
	}
	for _, u := range c.Remote {
		names = append(names, u.Name)
	}
	return strings.Join(names, ", ")
}

func (r *upsReconciler) Apply(ctx context.Context, obj *store.Object[UPSSpec, UPSStatus], plan reconcile.Plan, ex reconcile.Executor) (UPSStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	return st, err
}

// PlanAction implements reconcile.ActionPlanner for UPSes.
func (r *upsReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := UPS.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	switch req.Action {
	case "shutdown_server":
		if obj.Spec.Connection == "network" {
			return reconcile.ActionPlan{}, ErrNotLocalUPS.New("ups", obj.Spec.Name)
		}
		if obj.Spec.Load == "other" {
			return reconcile.ActionPlan{}, ErrUPSPowersOther.New("ups", obj.Spec.Name)
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
			ForceShutdown.Titled("Shut the server down as if "+obj.Spec.Name+"'s battery ran low", NoInput{}),
		}}}, nil
	}
	return reconcile.ActionPlan{}, fmt.Errorf("UPSes have no action %q", req.Action)
}
