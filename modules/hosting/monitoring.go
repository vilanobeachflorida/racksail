package hosting

import (
	"context"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The module gives monitoring every customer's account to watch, through
// the slice everything of the account runs in, and its own metrics: where
// the accounts are in their life as customers, what each uses against its
// limits, and how the rounds that measure them go.

// roundStats are how the rounds that measure accounts went.
type roundStats struct {
	rounds atomic.Int64
	// lastNanos is how long the last round took, and lastAt when it
	// finished, in Unix nanoseconds.
	lastNanos atomic.Int64
	lastAt    atomic.Int64
}

// done records a round that started at start.
func (s *roundStats) done(start time.Time) {
	s.rounds.Add(1)
	s.lastNanos.Store(int64(time.Since(start)))
	s.lastAt.Store(time.Now().UnixNano())
}

// monitor implements capabilities.MonitoringTargets.
type monitor struct{ m *Module }

// Targets implements capabilities.MonitoringTargets: every customer's
// account, by the slice its sites, apps and processes run in.
func (mon monitor) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	subs, err := allCustomers(ctx, rd)
	if err != nil {
		return nil, err
	}
	out := make([]capabilities.MonitoringTarget, 0, len(subs))
	for _, sub := range subs {
		acct, err := account.Kind.Get(ctx, rd, sub.Scope.ID)
		if err != nil {
			if store.ErrNotFound.Is(err) {
				continue
			}
			return nil, err
		}
		out = append(out, capabilities.MonitoringTarget{
			Name: acct.Spec.Name, Resource: sub.ID, Kind: Customer.Name(), Scope: sub.Scope,
			Slice: system.AccountSlice(acct.Spec.Slug),
		})
	}
	return out, nil
}

// Collect implements capabilities.MonitoringTargets.
func (mon monitor) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	m := mon.m
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil, nil
	}
	subs, err := allCustomers(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	states := map[State]float64{}
	var throttled, over float64
	var out []capabilities.MetricSample
	for _, sub := range subs {
		states[sub.Spec.effectiveState()]++
		if sub.Spec.Throttle != nil {
			throttled++
		}
		overNow := false
		for _, l := range sub.Status.Usage {
			labels := map[string]string{"meter": l.Meter}
			out = append(out, capabilities.MetricSample{
				Name: "racksail_hosting_usage", Help: "What an account uses of a meter, in the meter's unit, as last measured",
				Labels: labels, Value: float64(l.Value), Resource: sub.ID,
			})
			if l.Limit != nil {
				out = append(out, capabilities.MetricSample{
					Name: "racksail_hosting_limit", Help: "An account's limit on a meter, in the meter's unit",
					Labels: maps.Clone(labels), Value: float64(*l.Limit), Resource: sub.ID,
				})
			}
			overNow = overNow || l.Level == LevelOver
		}
		if overNow {
			over++
		}
	}
	for _, state := range []State{StateActive, StateSuspended, StateTerminated} {
		out = append(out, capabilities.MetricSample{
			Name: "racksail_hosting_accounts", Help: "Accounts with hosting, by where they are in their life as customers",
			Labels: map[string]string{"state": string(state)}, Value: states[state],
		})
	}
	out = append(out,
		capabilities.MetricSample{Name: "racksail_hosting_throttled_accounts", Help: "Accounts slowed down", Value: throttled},
		capabilities.MetricSample{Name: "racksail_hosting_over_limit_accounts", Help: "Accounts over at least one limit", Value: over},
		capabilities.MetricSample{Name: "racksail_hosting_usage_rounds_total", Help: "Rounds that measured every account", Counter: true, Value: float64(m.stats.rounds.Load())},
		capabilities.MetricSample{Name: "racksail_hosting_usage_round_seconds", Help: "How long the last round that measured every account took", Value: time.Duration(m.stats.lastNanos.Load()).Seconds()},
	)
	if at := m.stats.lastAt.Load(); at > 0 {
		out = append(out, capabilities.MetricSample{
			Name: "racksail_hosting_usage_last_round_timestamp_seconds", Help: "When the last round that measured every account finished, in seconds since 1970",
			Value: float64(at) / float64(time.Second),
		})
	}
	slices.SortStableFunc(out, func(a, b capabilities.MetricSample) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	return out, nil
}
