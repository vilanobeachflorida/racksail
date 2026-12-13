package files

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What the module does besides answering: when the hosting module holds
// an account back, its open sessions end and its logins lock until it is
// back; when people change their keys or grants, the shells that list them
// follow; and every few hours what stayed in trashes past the days the
// settings keep it is deleted, with unfinished uploads and the terminal
// log's old entries.

// held ends what an account has open once the hosting module holds it
// back, and has its logins locked.
func (m *Module) held(ctx context.Context, acctID store.ID, state string) {
	svc := m.services()
	if svc == nil {
		return
	}
	acct, err := account.Kind.Get(ctx, svc.Store, acctID)
	if err != nil {
		return
	}
	closed := m.terminals.closeAccount(acct.ID, reasonSuspended, msgSuspendedShell)
	var res SessionsEnded
	client, err := agentFor(ctx, svc, acct)
	if err == nil {
		res, err = EndSessions.Call(ctx, client, EndSessionsInput{Account: acct.Spec.Slug}, agent.CallOptions{Owner: acct.ID})
	}
	if err != nil {
		m.log().Warn("ending a suspended account's sessions", "account", acct.Spec.Slug, "error", err)
	}
	m.requeueAccount(ctx, acct.ID, "the account was suspended")
	if res.Ended+closed > 0 {
		m.publish(ctx, events.Event{
			Type: EventSessionsEnded, Severity: events.SeverityNotice, Scope: store.AccountScope(acct.ID), Subject: acct.ID, Kind: account.Kind.Name(),
			Message: "The open sessions of " + acct.Spec.Slug + " were ended.",
		}, SessionsEvent{Account: acct.ID, Ended: res.Ended + closed, Reason: state})
	}
}

// requeueAccount has an account's logins reconciled again.
func (m *Module) requeueAccount(ctx context.Context, acct store.ID, reason string) {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return
	}
	scope := store.AccountScope(acct)
	for _, kind := range []string{kindSFTPUser, kindShell} {
		page, err := svc.Store.List(ctx, store.Query{Kind: kind, Scope: &scope, Limit: 1000})
		if err != nil {
			continue
		}
		for _, r := range page.Items {
			svc.Modules.Enqueue(r.ID, reason)
		}
	}
}

// requeuePerson has the shells that list a person reconciled again, so
// their keys follow what they have and may do now.
func (m *Module) requeuePerson(ctx context.Context, user store.ID) {
	svc := m.services()
	if svc == nil || svc.Modules == nil || user == "" {
		return
	}
	_ = eachKind(ctx, svc.Store, kindShell, func(r *store.Resource) {
		var spec ShellSpec
		if json.Unmarshal(r.Spec, &spec) == nil && slices.Contains(spec.People, user) {
			svc.Modules.Enqueue(r.ID, "a person it lists changed")
		}
	})
}

// housekeepEvery is how often old trash and log entries go.
const housekeepEvery = 6 * time.Hour

// forgetUploadsEvery is how often uploads that were let go are removed: a
// small part of the hour an upload waits for its next piece, so the pieces
// of one nobody carries on with don't take the server's room for long.
const forgetUploadsEvery = 15 * time.Minute

// housekeep empties old trash and forgets old log entries, shortly after
// the module starts and then every few hours, and removes the uploads that
// were let go every few minutes.
func (m *Module) housekeep(ctx context.Context) {
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()
	uploads := time.NewTicker(forgetUploadsEvery)
	defer uploads.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-uploads.C:
			m.forgetUploads(ctx)
		case <-timer.C:
			m.sweep(ctx)
			timer.Reset(housekeepEvery)
		}
	}
}

// sweep does one round of housekeeping.
func (m *Module) sweep(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	s := m.settingsOf(ctx)
	before := time.Now().Add(-time.Duration(s.TrashDays) * 24 * time.Hour)
	_ = eachKind(ctx, svc.Store, account.Kind.Name(), func(r *store.Resource) {
		acct, err := account.Kind.Decode(r)
		if err != nil || acct.Status.UID == 0 {
			return
		}
		client, err := agentFor(ctx, svc, acct)
		if err != nil {
			m.log().Warn("emptying old trash", "account", acct.Spec.Slug, "error", err)
			return
		}
		res, err := EmptyTrash.Call(ctx, client, EmptyTrashInput{accountInput: accountInput{Account: acct.Spec.Slug}, Before: before}, agent.CallOptions{Owner: acct.ID})
		if err != nil {
			m.log().Warn("emptying old trash", "account", acct.Spec.Slug, "error", err)
			return
		}
		if res.Kept > 0 {
			m.log().Info("left old trash that holds what the account's user may not delete", "account", acct.Spec.Slug, "items", res.Kept)
		}
		if res.Items > 0 {
			m.publish(ctx, events.Event{
				Type: EventTrashEmptied, Severity: events.SeverityInfo, Scope: store.AccountScope(acct.ID), Subject: acct.ID, Kind: account.Kind.Name(),
				Message: "What stayed in the trash of " + acct.Spec.Slug + " past its days was deleted for good.",
			}, FileEvent{Account: acct.ID, Bytes: res.Bytes})
		}
	})
	m.forgetUploads(ctx)
	if _, err := m.sessionLog().Prune(ctx, time.Now().Add(-time.Duration(s.SessionLogDays)*24*time.Hour)); err != nil {
		m.log().Warn("forgetting old terminal log entries", "error", err)
	}
}
