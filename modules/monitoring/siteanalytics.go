package monitoring

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Visitor analytics are counted in the panel from the edge's access log,
// so turning them on for a site puts nothing on the server: the ingester
// counts the visitors of every site with analytics on from the next
// minute.

// analyticsReconciler keeps a site's analytics' status.
type analyticsReconciler struct{ m *Module }

// Plan implements reconcile.TypedReconciler.
func (r *analyticsReconciler) Plan(ctx context.Context, obj *store.Object[SiteAnalyticsSpec, SiteAnalyticsStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

// Apply implements reconcile.TypedReconciler.
func (r *analyticsReconciler) Apply(ctx context.Context, obj *store.Object[SiteAnalyticsSpec, SiteAnalyticsStatus], plan reconcile.Plan, ex reconcile.Executor) (SiteAnalyticsStatus, error) {
	st := obj.Status
	now := r.m.now()
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, now)
	if err == nil && !obj.Deleted() && st.Since == nil {
		st.Since = &now
	}
	return st, err
}
