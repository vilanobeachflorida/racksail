package cluster

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A primary that still answers once its pair failed over, or answers again
// later, still has its old copy of each account the standby now runs: the
// sites, scheduled jobs, workers and database servers of the account's
// own, which all run in the account's slice and start again with the
// server, on what it had before the failover. The pair freezes those
// slices there, as a suspension does, so that none of it acts on what
// visitors no longer see, such as by sending mail twice. Failing back,
// or moving one of the accounts there meanwhile, thaws them before it
// runs the accounts there again. A freeze doesn't last past a restart, so
// the watch freezes them again once the primary answers after one.

// accountSlices are the slices of the accounts among ids that keep
// passes. What else a pair runs, such as sites and databases, is left out
// by its ID before it is read, since the watch looks every minute.
func accountSlices(ctx context.Context, rd store.Reader, ids []store.ID, keep func(r *store.Resource) bool) []string {
	var out []string
	for _, id := range ids {
		if id.Prefix() != "acct" {
			continue
		}
		r, err := rd.Get(ctx, id)
		if err != nil || r.Deleted() || r.Kind != "core.account" || !keep(r) {
			continue
		}
		var spec struct {
			Slug string `json:"slug"`
		}
		if json.Unmarshal(r.Spec, &spec) != nil || spec.Slug == "" {
			continue
		}
		out = append(out, system.AccountSlice(spec.Slug))
	}
	return out
}

// freezeOldCopies freezes on a pair's primary the slices of the accounts
// its failover took to the standby that don't run on the primary now, but
// not those frozen already, nor those of an account that is moving, which
// a move to the primary thaws there before it runs the account.
func (m *Module) freezeOldCopies(ctx context.Context, pair, primary store.ID, ids []store.ID) error {
	svc := m.services()
	moves, _, err := Move.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	moving := map[store.ID]bool{}
	for _, mv := range moves {
		if !mv.Deleted() && mv.Status.Stage != StageCutOver && mv.Status.Stage != StageFinished {
			moving[mv.Spec.Account] = true
		}
	}
	old := accountSlices(ctx, svc.Store, ids, func(r *store.Resource) bool { return r.Server != primary && !moving[r.ID] })
	if len(old) == 0 {
		return nil
	}
	client, err := m.agentOf(ctx, primary)
	if err != nil {
		return err
	}
	opts := agent.CallOptions{Owner: pair}
	list, err := agent.ListUnits.Call(ctx, client, agent.ListUnitsInput{Patterns: []string{system.AccountSlice("*")}}, opts)
	if err != nil {
		return err
	}
	frozen := map[string]bool{}
	for _, u := range list.Units {
		frozen[u.Name] = u.Frozen()
	}
	var errs []error
	for _, s := range old {
		if frozen[s] {
			continue
		}
		if _, err := agent.FreezeUnit.Call(ctx, client, agent.FreezeInput{Name: s}, opts); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// freezeFailedOver freezes what a failed-over pair's primary runs for the
// accounts, and records on the pair why it couldn't, for its card and the
// health report. was is what the pair records now, which is written over
// only when it changes.
func (m *Module) freezeFailedOver(ctx context.Context, pair, primary store.ID, ids []store.ID, was string) {
	why := ""
	if err := m.freezeOldCopies(ctx, pair, primary, ids); err != nil {
		why = err.Error()
		if svc := m.services(); svc != nil && svc.Log != nil {
			svc.Log.Warn("freezing what a failed-over primary runs for its accounts", "pair", pair, "error", err)
		}
	}
	if why != was {
		_ = m.writeStandby(ctx, pair, func(st *StandbyStatus) { st.Unfrozen = why })
	}
}

// thawOldCopies thaws on a server the slices of the accounts among ids,
// which are about to run there. One that isn't frozen, or isn't there, is
// left as it is.
func (m *Module) thawOldCopies(ctx context.Context, client agent.Client, owner store.ID, ids []store.ID) error {
	for _, s := range accountSlices(ctx, m.services().Store, ids, func(*store.Resource) bool { return true }) {
		if _, err := agent.ThawUnit.Call(ctx, client, agent.FreezeInput{Name: s}, agent.CallOptions{Owner: owner}); err != nil {
			return err
		}
	}
	return nil
}
