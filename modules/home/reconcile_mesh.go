package home

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// headscaleConfigOf is the configuration a mesh network's settings give.
func headscaleConfigOf(s MeshSpec) HeadscaleConfig {
	return HeadscaleConfig{
		Host: s.Host, BaseDomain: s.BaseDomain, MagicDNS: s.MagicDNS != "off", Nameservers: s.Nameservers,
		Prefix4: s.Prefix4, Prefix6: s.Prefix6, EmbeddedRelay: s.Relay == "embedded", ExpiryDays: s.ExpiryDays,
	}
}

type meshReconciler struct{ m *Module }

func (r *meshReconciler) Plan(ctx context.Context, obj *store.Object[MeshSpec, MeshStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{
			Steps: []agent.Step{
				agent.RemoveUnit.Titled("Stop and remove Headscale's service", agent.UnitInput{Name: headscaleUnit}),
				RemoveHeadscaleData.Titled("Remove Headscale's users and devices", NoInput{}),
				agent.DeleteUser.Titled("Remove the user Headscale ran as", agent.DeleteUserInput{Name: headscaleUser}),
				agent.DeleteGroup.Step(agent.NameInput{Name: headscaleUser}),
			},
			Effects: []system.Effect{{
				Type: system.EffectStorage, Action: "delete", Target: headscaleState, Destructive: true,
				Detail: "the mesh network's users and devices, which join again with new keys if it comes back",
			}},
		}, nil
	}
	if _, ok := headscaleRelease.Files[req.Facts.Arch]; !ok && req.Facts.Arch != "" {
		return reconcile.Plan{}, fmt.Errorf("headscale has no build for %s servers", req.Facts.Arch)
	}
	cfg, patched, err := r.m.patchHeadscale(ctx, headscaleConfigOf(obj.Spec))
	if err != nil {
		return reconcile.Plan{}, err
	}
	unit, err := headscaleUnitFile(cfg)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps := []agent.Step{
		InstallHeadscale.Titled("Install Headscale "+headscaleRelease.Version, NoInput{}),
		agent.EnsureUser.Titled("Make the user Headscale runs as", agent.EnsureUserInput{
			Name: headscaleUser, System: true, Home: "/nonexistent", Locked: true, Comment: "Racksail mesh network",
		}),
		ConfigureHeadscale.Titled("Configure Headscale for "+cfg.Host, HeadscaleInput{Config: cfg}),
		agent.EnsureUnit.Titled("Install Headscale's service", agent.EnsureUnitInput{Name: headscaleUnit, Content: unit}),
		agent.EnableUnits.Step(agent.UnitsInput{Names: []string{headscaleUnit}}),
	}
	plan := reconcile.Plan{
		Effects: append([]system.Effect{{Type: system.EffectProcess, Action: "run", Target: "Headscale", MemoryBytes: 60 << 20}}, patched...),
	}
	// A restore that puts its users and devices back starts it once it did.
	waits, err := r.awaitsData(ctx, req.Read, obj.ID)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if !waits {
		steps = append(steps, agent.StartUnit.Titled("Start Headscale", agent.UnitInput{Name: headscaleUnit}))
		// A release comes with Racksail's, into a directory of its own that the
		// service names: the Headscale that runs keeps running the one before
		// until it starts again.
		if v := obj.Status.Version; v != "" && v != headscaleRelease.Version {
			steps = append(steps, agent.RestartUnit.Titled("Restart Headscale with "+headscaleRelease.Version, agent.UnitInput{Name: headscaleUnit}))
		}
		plan.Checks = []reconcile.HealthCheck{{Name: "Headscale", Type: reconcile.CheckUnit, Target: headscaleUnit}}
	}
	plan.Steps = steps
	return plan, nil
}

// awaitsData reports whether the mesh network waits for a restore to put its
// data back.
func (r *meshReconciler) awaitsData(ctx context.Context, rd store.Reader, id store.ID) (bool, error) {
	svc := r.m.services()
	if svc == nil {
		return false, nil
	}
	return capabilities.AwaitsData(ctx, svc.Capabilities, rd, id)
}

func (r *meshReconciler) Apply(ctx context.Context, obj *store.Object[MeshSpec, MeshStatus], plan reconcile.Plan, ex reconcile.Executor) (MeshStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err != nil || obj.Deleted() {
		return st, err
	}
	if len(plan.Checks) > 0 {
		st.Version = headscaleRelease.Version
	} else {
		e := i18n.From(ErrAwaitsData.New())
		st.Phase, st.Message, st.Code, st.Params = store.PhasePending, e.Message, e.Code, e.Params
	}
	st.URL = headscaleConfigOf(obj.Spec).ServerURL()
	if prefixes := configuredPrefixes(plan); len(prefixes) > 0 {
		st.Prefixes = prefixes
	}
	owner := capabilities.Owner{ID: obj.ID, Kind: obj.Kind, Scope: obj.Scope}
	st.Manual, err = r.m.manualRecords(ctx, owner, []capabilities.EdgePublication{meshPublicationOf(obj.Spec)})
	return st, err
}

// configuredPrefixes are the networks the plan configures Headscale to give
// devices addresses in, with what hooks changed.
func configuredPrefixes(plan reconcile.Plan) []string {
	for _, step := range plan.Steps {
		if step.Op != ConfigureHeadscale.Name() {
			continue
		}
		in, ok := step.Input.(HeadscaleInput)
		if !ok {
			raw, err := json.Marshal(step.Input)
			if err != nil || json.Unmarshal(raw, &in) != nil {
				return nil
			}
		}
		var out []string
		for _, s := range []string{in.Config.Prefix4, in.Config.Prefix6} {
			if p, err := netip.ParsePrefix(s); err == nil {
				out = append(out, p.Masked().String())
			}
		}
		return out
	}
	return nil
}

// PlanAction implements reconcile.ActionPlanner for the mesh network.
func (r *meshReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != "restart" {
		return reconcile.ActionPlan{}, fmt.Errorf("the mesh network has no action %q", req.Action)
	}
	waits, err := r.awaitsData(ctx, req.Read, req.Resource.ID)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if waits {
		return reconcile.ActionPlan{}, ErrAwaitsData.New()
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{
		Steps:  []agent.Step{agent.RestartUnit.Titled("Restart Headscale", agent.UnitInput{Name: headscaleUnit})},
		Checks: []reconcile.HealthCheck{{Name: "Headscale", Type: reconcile.CheckUnit, Target: headscaleUnit}},
	}}, nil
}

// theMesh returns the mesh network, if there is one that isn't being
// deleted.
func theMesh(ctx context.Context, rd store.Reader) (*store.Object[MeshSpec, MeshStatus], error) {
	all, err := listAll(ctx, rd, Mesh, nil)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return all[0], nil
}

type meshUserReconciler struct{ m *Module }

func (r *meshUserReconciler) Plan(ctx context.Context, obj *store.Object[MeshUserSpec, MeshUserStatus], req reconcile.Request) (reconcile.Plan, error) {
	mesh, err := theMesh(ctx, req.Read)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if obj.Deleted() {
		if mesh == nil {
			// The mesh network's data went with it.
			return reconcile.Plan{}, nil
		}
		return reconcile.Plan{Steps: []agent.Step{
			RemoveHeadscaleUser.Titled("Remove "+obj.Spec.Name+" and their devices from the mesh network", HeadscaleNameInput{Name: obj.Spec.Name}),
		}}, nil
	}
	if mesh == nil {
		return reconcile.Plan{}, ErrNoMesh.New()
	}
	return reconcile.Plan{Steps: []agent.Step{
		EnsureHeadscaleUser.Titled("Add "+obj.Spec.Name+" to the mesh network", HeadscaleUserInput{
			Name: obj.Spec.Name, DisplayName: obj.Spec.DisplayName, Email: obj.Spec.Email,
		}),
	}}, nil
}

func (r *meshUserReconciler) Apply(ctx context.Context, obj *store.Object[MeshUserSpec, MeshUserStatus], plan reconcile.Plan, ex reconcile.Executor) (MeshUserStatus, error) {
	st := obj.Status
	results, err := ex.Run(ctx, plan.Steps)
	now := time.Now()
	if err != nil {
		failed(&st.Status, obj.Generation, err, now)
		return st, err
	}
	ready(&st.Status, obj.Generation, now)
	for _, res := range results {
		if res.Step.Op != EnsureHeadscaleUser.Name() {
			continue
		}
		var out HeadscaleUserOutput
		if json.Unmarshal(res.Output, &out) == nil && out.ID != 0 {
			st.HeadscaleID = out.ID
			details := userDetails(obj, out)
			st.SetCondition(details, now)
			if details.Status == store.ConditionFalse {
				// The user's devices join all the same, but the user isn't
				// as it is set here, which the phase says rather than ready.
				st.Phase, st.Message, st.Code, st.Params = store.PhaseDegraded, details.Message, details.Code, details.Params
			}
		}
	}
	return st, nil
}

// conditionDetails says whether Headscale has a user's display name and
// email address as they are set here. A user it had before Racksail added
// them keeps its own, since it can't change them.
const conditionDetails = "Details"

func userDetails(obj *store.Object[MeshUserSpec, MeshUserStatus], have HeadscaleUserOutput) store.Condition {
	c := store.Condition{Type: conditionDetails, Status: store.ConditionTrue, Reason: "Current", ObservedGeneration: obj.Generation}
	if have.DisplayName != obj.Spec.DisplayName || have.Email != obj.Spec.Email {
		e := ErrMeshUserDetails.New("user", obj.Spec.Name)
		c.Status, c.Reason, c.Message, c.Code, c.Params = store.ConditionFalse, "KeptByHeadscale", e.Message, e.Code, e.Params
	}
	return c
}
