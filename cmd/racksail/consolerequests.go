package main

import (
	"context"
	"path/filepath"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// consoleActor is an admin at the server's console, named by their Linux
// login, which the console's menu checked against the server's passwords.
func consoleActor(by string) *auth.Actor {
	a := auth.System("console")
	a.Name = "console:" + by
	return a
}

// serveConsoleRequests answers what the server's console asks of the
// panel: sign-in links for panel users who lost their password, and
// records of what was done at the console for the audit log.
func (c *core) serveConsoleRequests(ctx context.Context) {
	// Linux wakes the panel when a request lands; elsewhere, as in
	// development, it looks every second.
	reqs := installer.Requests{Dir: filepath.Join(c.services.Config.Paths.State, installer.RequestsDir), Poll: time.Second}
	go func() {
		if err := reqs.Serve(ctx, c.answerConsole); err != nil {
			c.log.Warn("answering the server's console", "error", err)
		}
	}()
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
	}
	return installer.ConsoleResponse{Error: "the panel doesn't know the request " + req.Action}
}
