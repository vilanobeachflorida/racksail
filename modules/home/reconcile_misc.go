package home

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// wakeCount is how many packets a wake-up sends.
const wakeCount = 3

// wakeReconciler keeps nothing on the server: a machine to wake is only
// its settings until someone wakes it.
type wakeReconciler struct{ m *Module }

func (r *wakeReconciler) Plan(context.Context, *store.Object[WakeDeviceSpec, WakeDeviceStatus], reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *wakeReconciler) Apply(ctx context.Context, obj *store.Object[WakeDeviceSpec, WakeDeviceStatus], plan reconcile.Plan, ex reconcile.Executor) (WakeDeviceStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	return st, err
}

// PlanAction implements reconcile.ActionPlanner. Waking sends packets
// through the agent from ApplyAction, which resolves the SecureOn password
// there: the steps of an action are kept with its change set, and no
// secret may be.
func (r *wakeReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != "wake" {
		return reconcile.ActionPlan{}, fmt.Errorf("Wake-on-LAN devices have no action %q", req.Action)
	}
	obj, err := WakeDevice.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	to := obj.Spec.Broadcast
	if to == "" {
		to = "255.255.255.255"
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{{
		Type: system.EffectNetwork, Action: "send", Target: obj.Spec.MAC,
		Detail: fmt.Sprintf("%d Wake-on-LAN packets to %s port %d", wakeCount, to, obj.Spec.Port),
	}}}}, nil
}

func wakeInput(ctx context.Context, sec secrets.Reader, obj *store.Object[WakeDeviceSpec, WakeDeviceStatus]) (WakeInput, error) {
	pw, err := secretOf(ctx, sec, obj.Spec.SecureOn)
	if err != nil {
		return WakeInput{}, fmt.Errorf("the SecureOn password of %s: %w", obj.Spec.Name, err)
	}
	return WakeInput{
		MAC: obj.Spec.MAC, SecureOn: pw, Interface: obj.Spec.Interface, Broadcast: obj.Spec.Broadcast,
		Port: obj.Spec.Port, Count: wakeCount,
	}, nil
}

// ApplyAction implements reconcile.ActionApplier: it sends the packets
// once the change set is applied, and records the wake-up.
func (r *wakeReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := WakeDevice.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	svc := r.m.services()
	if svc == nil || svc.Agent == nil {
		return nil, fmt.Errorf("the panel has no agent to send packets with")
	}
	in, err := wakeInput(ctx, req.Secrets, obj)
	if err != nil {
		return nil, err
	}
	out, err := SendWake.Call(ctx, svc.Agent, in, agent.CallOptions{Owner: obj.ID})
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	err = r.m.updateStatus(ctx, obj.ID, func(res *store.Resource) error {
		o, err := WakeDevice.Decode(res)
		if err != nil {
			return err
		}
		o.Status.LastWokenAt = now
		o.Status.Sent += out.Sent
		return encodeStatus(res, o.Status)
	})
	return out, err
}

// encodeStatus writes a typed status back into a resource.
func encodeStatus(r *store.Resource, status any) error {
	raw, err := json.Marshal(status)
	if err != nil {
		return err
	}
	r.Status = raw
	return nil
}

// updateStatus changes a resource's status with what fn makes of it. Status
// writes don't change the resource's revision, so they never conflict with
// changes of its settings.
func (m *Module) updateStatus(ctx context.Context, id store.ID, fn func(*store.Resource) error) error {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil
	}
	err := svc.Store.Write(ctx, store.WriteMeta{Actor: "system:home"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := fn(r); err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, r.Status)
	})
	if store.ErrNotFound.Is(err) {
		return nil
	}
	return err
}

// ddnsReconciler keeps nothing on the server either: the records live in
// a zone this server serves, which the DNS module keeps, or at an outside
// provider, which Apply keeps current with the address last seen.
type ddnsReconciler struct{ m *Module }

func (r *ddnsReconciler) Plan(context.Context, *store.Object[DynamicDNSSpec, DynamicDNSStatus], reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *ddnsReconciler) Apply(ctx context.Context, obj *store.Object[DynamicDNSSpec, DynamicDNSStatus], plan reconcile.Plan, ex reconcile.Executor) (DynamicDNSStatus, error) {
	st := obj.Status
	now := time.Now()
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, now); err != nil {
		return st, err
	}
	var err error
	if obj.Deleted() {
		err = r.m.forgetName(ctx, obj)
	} else {
		err = r.m.publishChecked(ctx, obj, &st)
	}
	if err != nil {
		failed(&st.Status, obj.Generation, err, now)
	}
	return st, err
}

// PlanAction implements reconcile.ActionPlanner: a check runs in the panel.
func (r *ddnsReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != "check" {
		return reconcile.ActionPlan{}, fmt.Errorf("dynamic DNS names have no action %q", req.Action)
	}
	return reconcile.ActionPlan{}, nil
}

// ApplyAction implements reconcile.ActionApplier: it looks the address up
// and updates the name now.
func (r *ddnsReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := DynamicDNS.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	return r.m.checkName(ctx, obj.ID)
}

// sensorsReconciler installs lm-sensors, which reading the sensors needs.
type sensorsReconciler struct{ m *Module }

func (r *sensorsReconciler) Plan(ctx context.Context, obj *store.Object[SensorsSpec, SensorsStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	steps, err := modules.InstallSteps(ctx, req.Read, r.m.Manifest(), "lm-sensors", modules.Install{})
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Steps: steps}, nil
}

func (r *sensorsReconciler) Apply(ctx context.Context, obj *store.Object[SensorsSpec, SensorsStatus], plan reconcile.Plan, ex reconcile.Executor) (SensorsStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err == nil && !obj.Deleted() {
		st.Installed = true
	}
	return st, err
}

// ssoReconciler keeps nothing on the server: the edge serves the app, with
// the panel's sign-in in front, from the publication the app's change
// set brings.
type ssoReconciler struct{ m *Module }

func (r *ssoReconciler) Plan(context.Context, *store.Object[SSOAppSpec, SSOAppStatus], reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *ssoReconciler) Apply(ctx context.Context, obj *store.Object[SSOAppSpec, SSOAppStatus], plan reconcile.Plan, ex reconcile.Executor) (SSOAppStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err != nil || obj.Deleted() {
		return st, err
	}
	svc := r.m.services()
	if svc == nil {
		return st, nil
	}
	edge, err := capabilities.Edge.Get(svc.Capabilities)
	if err != nil {
		return st, nil
	}
	pubs, err := edge.Publications(ctx, svc.Store, obj.ID)
	if err != nil {
		return st, err
	}
	for _, p := range pubs {
		if p.Name == appPublication {
			st.Host, st.Port, st.URL = p.Host, p.Port, ""
			if p.Host != "" {
				st.URL = "https://" + p.Host + "/"
			}
		}
	}
	want, err := appPublications(obj.Spec, st.Host)
	if err != nil {
		return st, err
	}
	st.Manual, err = r.m.manualRecords(ctx, capabilities.Owner{ID: obj.ID, Kind: obj.Kind, Scope: obj.Scope}, want)
	return st, err
}

// clientReconciler keeps nothing on the server: the panel answers for the
// app as its OpenID Connect provider.
type clientReconciler struct{ m *Module }

// minClientSecret is the fewest characters an app's client secret has, so
// guessing it at the token endpoint is hopeless; the secrets the module
// makes for other modules' apps have 43.
const minClientSecret = 32

// Plan checks the app's secret, whose value only the plan sees: the
// spec holds a reference to it.
func (r *clientReconciler) Plan(ctx context.Context, obj *store.Object[OIDCClientSpec, OIDCClientStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() || obj.Spec.Public || obj.Spec.Secret == "" {
		return reconcile.Plan{}, nil
	}
	secret, err := secretOf(ctx, req.Secrets, obj.Spec.Secret)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if utf8.RuneCountInString(strings.TrimSpace(secret)) < minClientSecret {
		return reconcile.Plan{}, i18n.Invalid(i18n.Field("spec.secret", i18n.ErrBadValue,
			"reason", fmt.Sprintf("use at least %d characters, such as a random secret openssl rand -hex 32 makes", minClientSecret)))
	}
	return reconcile.Plan{}, nil
}

func (r *clientReconciler) Apply(ctx context.Context, obj *store.Object[OIDCClientSpec, OIDCClientStatus], plan reconcile.Plan, ex reconcile.Executor) (OIDCClientStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err == nil && !obj.Deleted() {
		st.Issuer = r.m.issuer()
		st.Discovery = st.Issuer + "/.well-known/openid-configuration"
	}
	return st, err
}
