package backups

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// InboxSources implements modules.InboxProvider: backups that failed,
// destinations whose check or restore test found something wrong, copies
// to a standby that failed, a backup key due for a new one, and a server
// that has nothing backed up yet.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.use(svc)
	return []inbox.Registration{{Name: "backups", Source: inbox.SourceFunc(m.inboxItems)}}
}

// reaches reports whether a query reaches the server's own things, which
// every policy, destination and replication is.
func reaches(q inbox.Query) bool {
	if q.All {
		return true
	}
	for _, s := range q.Scopes {
		if s.Level == store.ScopeServer {
			return true
		}
	}
	return false
}

func (m *Module) inboxItems(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
	svc := m.services()
	if svc == nil || svc.Store == nil || !reaches(q) {
		return nil, nil
	}
	now := q.Now
	if now.IsZero() {
		now = m.clock()
	}
	var out []inbox.Item
	policies, err := listAll(ctx, svc.Store, Policy.Name(), nil)
	if err != nil {
		return nil, err
	}
	for _, res := range policies {
		p, err := Policy.Decode(res)
		if err != nil || p.Deleted() || p.Spec.Paused || p.Status.Last == nil {
			continue
		}
		last := p.Status.Last
		if last.Outcome != OutcomeFailed && last.Outcome != OutcomePartial {
			continue
		}
		meta := p.Meta
		at := last.Finished
		if at.IsZero() {
			at = last.Started
		}
		severity, title := events.SeverityError, fmt.Sprintf("The backup of %s failed", p.Spec.Name)
		if last.Outcome == OutcomePartial {
			severity, title = events.SeverityWarning, fmt.Sprintf("The backup of %s worked only in part", p.Spec.Name)
		}
		out = append(out, inbox.Item{
			ID: "backups.run/" + string(p.ID), Category: inbox.CategoryAlert, Severity: severity,
			Code: "backup_failed", Params: map[string]string{"policy": p.Spec.Name, "outcome": last.Outcome, "reason": last.Message, "time": at.Format(time.RFC3339)},
			Title: title, Message: last.Message, Time: at, Subject: p.ID, Kind: Policy.Name(), Scope: p.Scope, Version: string(last.Run),
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the policy", Target: string(p.ID)}},
			Access:  inbox.Access{Resource: &meta},
		})
	}
	dests, err := listAll(ctx, svc.Store, Destination.Name(), nil)
	if err != nil {
		return nil, err
	}
	for _, res := range dests {
		d, err := Destination.Decode(res)
		if err != nil || d.Deleted() {
			continue
		}
		meta := d.Meta
		for _, t := range []struct {
			code, what string
			sum        *TestSummary
		}{{"check_failed", "integrity check", d.Status.Check}, {"test_failed", "restore test", d.Status.Test}} {
			if t.sum == nil || t.sum.Passed {
				continue
			}
			out = append(out, inbox.Item{
				ID: "backups." + t.code + "/" + string(d.ID), Category: inbox.CategoryAlert, Severity: events.SeverityError,
				Code: t.code, Params: map[string]string{"destination": d.Spec.Name, "reason": t.sum.Message, "time": t.sum.At.Format(time.RFC3339)},
				Title:   fmt.Sprintf("The %s of %s found something wrong", t.what, d.Spec.Name),
				Message: t.sum.Message, Time: t.sum.At, Subject: d.ID, Kind: Destination.Name(), Scope: d.Scope, Version: t.sum.At.Format(time.RFC3339),
				Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the destination", Target: string(d.ID)}},
				Access:  inbox.Access{Resource: &meta},
			})
		}
	}
	replications, err := listAll(ctx, svc.Store, Replication.Name(), nil)
	if err != nil {
		return nil, err
	}
	for _, res := range replications {
		rp, err := Replication.Decode(res)
		if err != nil || rp.Deleted() || rp.Spec.Paused || rp.Status.Error == "" {
			continue
		}
		meta := rp.Meta
		out = append(out, inbox.Item{
			ID: "backups.replica/" + string(rp.ID), Category: inbox.CategoryAlert, Severity: events.SeverityError,
			Code: "replica_failed", Params: map[string]string{"replication": rp.Spec.Name, "reason": rp.Status.Error},
			Title: fmt.Sprintf("The copy of %s to its standby failed", rp.Spec.Name), Message: rp.Status.Error,
			Time: rp.UpdatedAt, Subject: rp.ID, Kind: Replication.Name(), Scope: rp.Scope, Version: rp.Status.Error,
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the replication", Target: string(rp.ID)}},
			Access:  inbox.Access{Resource: &meta},
		})
	}
	keys, _, err := Key.List(ctx, svc.Store, store.Query{Limit: 1})
	if err != nil {
		return nil, err
	}
	switch {
	case len(keys) == 0 || keys[0].Deleted():
		out = append(out, inbox.Item{
			ID: "backups.setup", Category: inbox.CategorySuggestion, Severity: events.SeverityNotice,
			Code: "setup", Title: "Nothing is backed up yet",
			Message: "Make the backup key, add a destination and choose what to back up.",
			Time:    now, Scope: store.ServerScope(), Version: "setup",
			Actions: []inbox.Action{{Type: inbox.ActionDocs, Title: "How backups work", Target: "modules/backups"}},
			Access:  inbox.Access{Permission: PermKey, Scope: store.ServerScope()},
		})
	case keyRotationDays(keys[0].Spec.Confirmed, now, m.settingsOf(ctx)) >= 0:
		k := keys[0]
		meta := k.Meta
		age := int(now.Sub(k.Spec.Confirmed).Hours() / 24)
		out = append(out, inbox.Item{
			ID: "backups.key_rotation", Category: inbox.CategorySuggestion, Severity: events.SeverityNotice,
			Code: "key_rotation_due", Params: map[string]string{"days": strconv.Itoa(age), "fingerprint": k.Spec.Fingerprint},
			Title:   fmt.Sprintf("The backup key is %d days old", age),
			Message: "Make a new one with the key ceremony; the destinations move to it and the old one stops opening them.",
			Time:    k.Spec.Confirmed, Subject: k.ID, Kind: Key.Name(), Scope: k.Scope, Version: k.Spec.Fingerprint,
			Actions: []inbox.Action{{Type: inbox.ActionDocs, Title: "Replace the backup key", Target: "modules/backups#replace-the-key"}},
			Access:  inbox.Access{Resource: &meta},
		})
	}
	return out, nil
}

// keyRotationDays is how many days past its time a key confirmed at
// confirmed is: negative while it isn't due, and always while the
// settings never suggest a new key.
func keyRotationDays(confirmed, now time.Time, s settings) int {
	if s.RotateKeyDays <= 0 || confirmed.IsZero() {
		return -1
	}
	return int(now.Sub(confirmed).Hours()/24) - s.RotateKeyDays
}

// keyRotationDue publishes that the backup key is due for a new one: the
// day it becomes due, and every thirty days after while it stays.
func (m *Module) keyRotationDue(ctx context.Context, svc *modules.Services, now time.Time) {
	keys, _, err := Key.List(ctx, svc.Store, store.Query{Limit: 1})
	if err != nil || len(keys) == 0 || keys[0].Deleted() {
		return
	}
	k := keys[0]
	past := keyRotationDays(k.Spec.Confirmed, now, m.settingsOf(ctx))
	if past < 0 || past%30 != 0 {
		return
	}
	age := int(now.Sub(k.Spec.Confirmed).Hours() / 24)
	publish(ctx, svc, events.Event{
		Type: EventKeyRotationDue, Severity: events.SeverityNotice, Subject: k.ID, Kind: Key.Name(), Scope: k.Scope,
		Message: fmt.Sprintf("The backup key is %d days old. Make a new one with the key ceremony.", age),
	}, KeyEvent{Fingerprint: k.Spec.Fingerprint, AgeDays: age})
}
