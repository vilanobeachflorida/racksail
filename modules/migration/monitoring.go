package migration

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// monitoring is the module's part of monitoring.targets: migrations run
// no service of their own, only jobs, so their metrics are what is under
// way.
type monitoring struct{ m *Module }

func (monitoring) Targets(context.Context, store.Reader) ([]capabilities.MonitoringTarget, error) {
	return nil, nil
}

func (mo monitoring) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := mo.m.services()
	if svc == nil {
		return nil, nil
	}
	var out []capabilities.MetricSample
	stages := map[Stage]float64{}
	var staged, failed float64
	err := eachMigration(ctx, svc.Store, func(mig *store.Object[MigrationSpec, MigrationStatus]) {
		stage := mig.Status.Stage
		if stage == "" {
			stage = StageNew
		}
		stages[stage]++
		for _, t := range mig.Status.Transfers {
			staged += float64(t.SizeBytes)
			if t.Error != "" {
				failed++
			}
		}
	})
	if err != nil {
		return nil, err
	}
	for _, s := range append(stageOrder, StageRolledBack) {
		out = append(out, capabilities.MetricSample{Name: "racksail_migration_migrations", Help: "Migrations, by where they are", Labels: map[string]string{"stage": string(s)}, Value: stages[s]})
	}
	out = append(out,
		capabilities.MetricSample{Name: "racksail_migration_staged_bytes", Help: "What migrations copied and keep in their staging directories, in bytes", Value: staged},
		capabilities.MetricSample{Name: "racksail_migration_failed_copies", Help: "Copies of migrations whose last try failed", Value: failed},
	)
	return out, nil
}
