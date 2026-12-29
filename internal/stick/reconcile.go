package stick

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// Reconciler returns the reconciler of core.usb_stick.
func (s *Service) Reconciler() reconcile.Reconciler {
	return reconcile.Typed(Kind, reconciler{s})
}

type reconciler struct{ s *Service }

// Plan has nothing to do: what the stick has to have is kept on it by the
// machine itself, whenever it changes.
func (r reconciler) Plan(ctx context.Context, obj *store.Object[USBStickSpec, USBStickStatus], req reconcile.Request) (reconcile.Plan, error) {
	if !obj.Deleted() && req.Facts.Stick == nil {
		return reconcile.Plan{}, ErrNoStick.New()
	}
	return reconcile.Plan{}, nil
}

func (r reconciler) Apply(ctx context.Context, obj *store.Object[USBStickSpec, USBStickStatus], plan reconcile.Plan, ex reconcile.Executor) (USBStickStatus, error) {
	if obj.Deleted() {
		return obj.Status, nil
	}
	st, err := r.s.look(ctx)
	if err != nil {
		return obj.Status, err
	}
	st = st.over(obj.Status)
	err = reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.s.opts.Now())
	r.s.announce(ctx, obj.ID, obj.Status, st)
	return st, err
}

func (r reconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Facts.Stick == nil {
		return reconcile.ActionPlan{}, ErrNoStick.New()
	}
	switch req.Action {
	case "use_pool":
		return r.planUsePool(ctx, req)
	case "bring_back":
		return r.planBringBack(ctx, req)
	case "make_spare":
		return r.planMakeSpare(ctx, req)
	case "check_image":
		return reconcile.ActionPlan{}, nil
	case "install_image":
		return r.planInstallImage(ctx, req)
	case "restart":
		st, err := statusOf(req)
		switch {
		case err != nil:
			return reconcile.ActionPlan{}, err
		case st.Data != DataPool:
			return reconcile.ActionPlan{}, ErrNotKept.New()
		case !st.Present:
			return reconcile.ActionPlan{}, ErrAway.New()
		}
		return r.restarts(ctx, req, agent.RestartServer.Titled("Restart the server", agent.Empty{}))
	case "go_back":
		st, err := statusOf(req)
		switch {
		case err != nil:
			return reconcile.ActionPlan{}, err
		case st.Data != DataPool:
			return reconcile.ActionPlan{}, ErrNotKept.New()
		case st.Previous == "":
			return reconcile.ActionPlan{}, ErrNoOther.New()
		case !st.Present:
			return reconcile.ActionPlan{}, ErrAway.New()
		}
		return r.restarts(ctx, req, agent.GoBackToImage.Titled("Start the image "+st.Previous+" again and restart", agent.Empty{}))
	case "keep_image":
		st, err := statusOf(req)
		switch {
		case err != nil:
			return reconcile.ActionPlan{}, err
		case !st.Chosen:
			return reconcile.ActionPlan{}, ErrNotPicked.New("image", st.Image)
		case !st.Present:
			return reconcile.ActionPlan{}, ErrAway.New()
		}
		step := agent.StayOnImage.Titled("Start the image "+st.Image+" from now on", agent.Empty{})
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{step}}}, nil
	}
	return reconcile.ActionPlan{}, errNoAction
}

// restarts plans a step that restarts the server. What the server refuses,
// as while its packages change, is refused before anyone confirms it, and
// the preview names what the restart breaks into.
func (r reconciler) restarts(ctx context.Context, req reconcile.ActionRequest, step agent.Step) (reconcile.ActionPlan, error) {
	steps := []agent.Step{step}
	if _, err := agent.Execute(ctx, r.s.opts.Agent, steps, agent.CallOptions{Check: true, Owner: req.Resource.ID}, nil); err != nil {
		return reconcile.ActionPlan{}, err
	}
	effects, err := r.s.opts.Interrupts(ctx, req.Read)
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: steps, Effects: effects}}, err
}

func statusOf(req reconcile.ActionRequest) (USBStickStatus, error) {
	var st USBStickStatus
	if len(req.Resource.Status) == 0 {
		return st, nil
	}
	return st, json.Unmarshal(req.Resource.Status, &st)
}

// otherPool returns a pool that the server's own data isn't on but could
// be, and the server whose data is there, if any is.
func (r reconciler) otherPool(ctx context.Context, req reconcile.ActionRequest, id store.ID) (capabilities.ServerDataPool, *usb.FoundServer, error) {
	pools, err := r.s.pools(ctx, req.Read, req.Facts)
	if err != nil {
		return capabilities.ServerDataPool{}, nil, err
	}
	i := slices.IndexFunc(pools, func(p capabilities.ServerDataPool) bool { return p.ID == id })
	if i < 0 {
		return capabilities.ServerDataPool{}, nil, ErrNoPool.New()
	}
	pool := pools[i]
	switch {
	case pool.Name == req.Facts.DataPool():
		return pool, nil, ErrSamePool.New("pool", pool.Name)
	case pool.Refused != nil:
		return pool, nil, pool.Refused
	}
	found, err := r.s.serverOn(ctx, pool)
	return pool, found, err
}

func (r reconciler) planBringBack(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	var in BringBackInput
	if err := json.Unmarshal(req.Input, &in); err != nil {
		return reconcile.ActionPlan{}, err
	}
	if req.Facts.Stick.Phase != system.StickNew {
		return reconcile.ActionPlan{}, ErrHasData.New()
	}
	pool, found, err := r.otherPool(ctx, req, in.Pool)
	switch {
	case err != nil:
		return reconcile.ActionPlan{}, err
	case found == nil:
		return reconcile.ActionPlan{}, ErrNoServer.New("pool", pool.Name)
	case found.Damaged:
		return reconcile.ActionPlan{}, ErrDamaged.New("pool", pool.Name)
	case found.Newer:
		return reconcile.ActionPlan{}, ErrOlder.New("server", found.Name, "version", found.Racksail)
	}
	return r.restarts(ctx, req, agent.BringServerBack.Titled("Bring the server "+found.Name+" back and restart", agent.ServerDataInput{Pool: pool.Name, Mount: pool.Place}))
}

func (r reconciler) planUsePool(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	var in UsePoolInput
	if err := json.Unmarshal(req.Input, &in); err != nil {
		return reconcile.ActionPlan{}, err
	}
	pool, found, err := r.otherPool(ctx, req, in.Pool)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if found != nil && !in.Instead {
		return reconcile.ActionPlan{}, ErrOther.New("pool", pool.Name)
	}
	return r.restarts(ctx, req, agent.MoveServerData.Titled("Move the server's own data to "+pool.Name+" and restart",
		agent.MoveServerDataInput{ServerDataInput: agent.ServerDataInput{Pool: pool.Name, Mount: pool.Place}, Instead: in.Instead}))
}

// wantedImage is the image an install_image asks for, as the last look
// found it.
func wantedImage(req reconcile.ActionRequest) (updates.SystemImage, UseImageInput, error) {
	var in UseImageInput
	if len(req.Input) > 0 {
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return updates.SystemImage{}, in, err
		}
	}
	st, err := statusOf(req)
	switch {
	case err != nil:
		return updates.SystemImage{}, in, err
	case st.Data != DataPool:
		return updates.SystemImage{}, in, ErrNotKept.New()
	case st.Trial:
		return updates.SystemImage{}, in, ErrTrial.New("image", st.Image)
	case st.Available == nil:
		return updates.SystemImage{}, in, updates.ErrNothingToInstall.New()
	case in.Version != "" && in.Version != st.Available.Version:
		return updates.SystemImage{}, in, updates.ErrStaleCheck.New("found", st.Available.Version, "version", in.Version)
	case !st.Present:
		return updates.SystemImage{}, in, ErrAway.New()
	}
	return *st.Available, in, nil
}

func (r reconciler) planInstallImage(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	image, in, err := wantedImage(req)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	effects, err := r.s.opts.Images.PlanImage(ctx, image, in.KeepRacksail)
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: effects}}, err
}

// ApplyAction looks for images and puts them on the stick, and has the
// panel see what else was done to it.
func (r reconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	switch req.Action {
	case "check_image":
		return r.s.CheckImage(ctx)
	case "install_image":
		image, in, err := wantedImage(req)
		if err != nil {
			return nil, err
		}
		if err := r.s.opts.Images.InstallImage(ctx, image, in.KeepRacksail, agent.CallOptions{Owner: req.Resource.ID}); err != nil {
			return nil, err
		}
		if err := r.s.Refresh(ctx); err != nil {
			return nil, err
		}
		obj, err := r.s.get(ctx)
		if err != nil || obj == nil {
			return nil, err
		}
		return NextImage{Image: obj.Status.Next}, nil
	case "keep_image":
		return nil, r.s.Refresh(ctx)
	}
	return nil, nil
}
