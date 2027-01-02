package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// consoleActor is an admin at the server's console, named by their Linux
// login, which the console's menu checked against the server's passwords
// and its sudo group. The menu's shell makes them root, so the actor holds
// the special permissions too: only someone holding every permission a
// user holds may make that user a sign-in link, and the first admin holds
// one, viewing the panel as customers.
func consoleActor(by string) *auth.Actor {
	a := auth.System("console")
	a.Name = "console:" + by
	a.Grants = []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope(), Permissions: auth.SpecialPermissions()}}
	return a
}

// serveConsoleRequests answers what the server's console asks of the
// panel: sign-in links for panel users who lost their password, records of
// what was done at the console for the audit log, and how the panel is, for
// root who runs racksail status. Serving that
// stops on an error, as when the directory can't be read, starts again,
// and the health check and the metrics say so meanwhile.
func (c *core) serveConsoleRequests(ctx context.Context) {
	// Linux wakes the panel when a request lands; elsewhere, as in
	// development, it looks every second.
	reqs := installer.Requests{Dir: filepath.Join(c.services.Config.Paths.State, installer.RequestsDir), Poll: time.Second, Stats: &c.consoleRequests}
	go serveRetrying(ctx, reqs, c.answerConsole, c.log, consoleRetry)
}

// consoleRetry is the longest serving the console's requests waits to
// start again; it waits a second at first and twice as long each time
// after.
const consoleRetry = time.Minute

// serveRetrying serves the console's requests until ctx ends, starting
// again after an error, a little later each time it stops, at most longest.
func serveRetrying(ctx context.Context, reqs installer.Requests, handle func(context.Context, installer.ConsoleRequest) installer.ConsoleResponse, log *slog.Logger, longest time.Duration) {
	wait := min(time.Second, longest)
	for {
		start := time.Now()
		err := reqs.Serve(ctx, handle)
		if ctx.Err() != nil {
			return
		}
		// Serving that went on for a while starts again soon.
		if time.Since(start) > longest {
			wait = min(time.Second, longest)
		}
		log.Warn("answering the server's console; trying again", "error", err, "in", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, longest)
	}
}

func (c *core) answerConsole(ctx context.Context, req installer.ConsoleRequest) installer.ConsoleResponse {
	actor := consoleActor(req.By)
	ctx = auth.WithActor(ctx, actor)
	switch req.Action {
	case installer.RequestReset:
		u, err := c.identity.UserByName(ctx, req.Username)
		if err != nil {
			return installer.ConsoleResponse{Error: "the panel has no user " + req.Username}
		}
		res, err := c.identity.ResetUser(ctx, actor, u.ID, identity.ResetInput{Link: true, Unlock: true, RemoveTwoFactor: req.RemoveTwoFactor})
		if err != nil {
			return installer.ConsoleResponse{Error: i18n.From(err).Message}
		}
		link := res.Link.URL
		if link == "" {
			link = res.Link.Path
		}
		return installer.ConsoleResponse{Link: link, ExpiresAt: res.Link.ExpiresAt}
	case installer.RequestAudit:
		outcome := events.OutcomeSuccess
		if req.Outcome == string(events.OutcomeFailed) {
			outcome = events.OutcomeFailed
		}
		if c.services.Audit == nil {
			return installer.ConsoleResponse{}
		}
		err := c.services.Audit.Record(ctx, events.AuditRecord{
			Time: req.Time, Actor: *actor, Action: req.What, Scope: store.ServerScope(), Outcome: outcome, Summary: req.Summary,
		})
		if err != nil {
			return installer.ConsoleResponse{Error: err.Error()}
		}
		return installer.ConsoleResponse{}
	case installer.RequestStatus:
		build := updates.Build()
		raw, err := json.Marshal(panelStatus{Health: api.CheckHealth(ctx, c.health, c.log), Version: &build})
		if err != nil {
			return installer.ConsoleResponse{Error: err.Error()}
		}
		return installer.ConsoleResponse{Status: raw}
	}
	return installer.ConsoleResponse{Error: "the panel doesn't know the request " + req.Action}
}
