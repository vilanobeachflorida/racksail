package storage

import (
	"context"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

type settingsReconciler struct{ m *Module }

// Plan has smartd watch the disks as the settings say, once Racksail watches
// a disk; until then nothing is installed.
func (r *settingsReconciler) Plan(ctx context.Context, obj *store.Object[SettingsSpec, SettingsStatus], req reconcile.Request) (reconcile.Plan, error) {
	disks, err := listAll(ctx, req.Read, Disk, store.Query{})
	if err != nil || len(disks) == 0 {
		return reconcile.Plan{}, err
	}
	s := withSettingDefaults(obj.Spec)
	if obj.Deleted() {
		s = defaultSettingsSpec
	}
	steps, err := r.m.install(ctx, req.Read, "smartmontools")
	if err != nil {
		return reconcile.Plan{}, err
	}
	in := agent.DiskMonitoringInput{Config: s.smartd(), Off: !s.Monitoring}
	if !in.Off {
		if err := r.m.patchSmartd(ctx, &in.Config); err != nil {
			return reconcile.Plan{}, err
		}
	}
	return reconcile.Plan{Steps: append(steps, agent.ConfigureDiskMonitoring.Titled("Watch the disks with smartd", in))}, nil
}

func (r *settingsReconciler) Apply(ctx context.Context, obj *store.Object[SettingsSpec, SettingsStatus], plan reconcile.Plan, ex reconcile.Executor) (SettingsStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	return st, err
}
