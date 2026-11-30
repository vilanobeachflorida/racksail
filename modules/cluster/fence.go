package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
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
//
// Deleting what the standby runs from such an old copy removes it from the
// standby alone, and once it is gone nothing knows what the old copy holds
// any more, so the old copy would stay on the primary and run again there
// after a restart or a failback. Such a deletion waits for the failback.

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

// checkOldCopy refuses deleting what a standby pair keeps another copy of
// until it fails back: what its failover took to the standby, while it
// runs there, and while the pair fails back, what it takes back, on
// either server.
func (m *Module) checkOldCopy(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op != changeset.OpDelete {
		return nil
	}
	svc := m.services()
	rd := readerOf(ctx, svc)
	if rd == nil {
		return nil
	}
	pairs, _, err := Standby.List(ctx, rd, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	for _, p := range pairs {
		other, ok := otherCopy(p, ch.ID, ch.Server)
		if !ok {
			continue
		}
		reg := store.Kinds()
		if svc != nil && svc.Kinds != nil {
			reg = svc.Kinds
		}
		return ErrStandbyOldCopy.New("resource", changeLabel(reg, ch), "server", serverLabel(ctx, rd, other), "name", p.Spec.Name)
	}
	return nil
}

// otherCopy returns the server of a pair that keeps another copy of a
// resource that runs on server, which deleting the resource would leave
// there: the primary, of what the failover took to the standby, and while
// the pair fails back, the server it doesn't run on of what goes back.
func otherCopy(p *store.Object[StandbySpec, StandbyStatus], id, server store.ID) (store.ID, bool) {
	if p.Deleted() || !slices.Contains(p.Status.Resources, id) {
		return "", false
	}
	switch p.Status.State {
	case StateFailingOver, StateFailedOver:
		if server == p.Spec.Standby {
			return p.Spec.Primary, true
		}
	case StateFailingBack:
		switch server {
		case p.Spec.Standby:
			return p.Spec.Primary, true
		case p.Spec.Primary:
			return p.Spec.Standby, true
		}
	}
	return "", false
}

// changeLabel names the resource of a change for a message, such as the
// account Acme: its kind's title with its title field, or its ID.
func changeLabel(reg *store.KindRegistry, ch *changeset.ResourceChange) string {
	title, name := ch.Kind, string(ch.ID)
	if k, ok := reg.Get(ch.Kind); ok {
		info := k.Info()
		title = strings.ToLower(info.Title)
		spec := ch.Before
		if len(spec) == 0 {
			spec = ch.After
		}
		var fields map[string]any
		if f := info.UI.TitleField; f != "" && json.Unmarshal(spec, &fields) == nil {
			if v, ok := fields[f].(string); ok && v != "" {
				name = v
			}
		}
	}
	return "the " + title + " " + name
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
