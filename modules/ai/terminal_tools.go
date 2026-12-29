package ai

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/shellhost"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/webterm"
)

// toolsAtOnce is how many of a program's messages are answered at once;
// more wait their turn.
const toolsAtOnce = 4

// rpcRefused is the code of a message the panel no longer answers.
const rpcRefused = -32000

// serveTools answers what the program in a terminal asks of the panel's
// tools, as the MCP server answers apps, until the terminal closes. Each
// message is answered for whoever opened the terminal as they are then, so
// a sign-in that ended or a grant that was taken away counts at once.
func (m *Module) serveTools(ctx context.Context, svc *modules.Services, con io.ReadWriter, opened *auth.Actor, terminal store.ID) {
	var (
		calls sync.WaitGroup
		write sync.Mutex
		slots = make(chan struct{}, toolsAtOnce)
		r     = bufio.NewReaderSize(con, 64<<10)
	)
	defer calls.Wait()
	for {
		line, err := shellhost.ReadLine(r, system.MaxProgramMessage)
		if err != nil {
			return
		}
		msg, err := shellhost.ParseMessage(line)
		if err != nil {
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		calls.Go(func() {
			defer func() { <-slots }()
			res, ok := m.answerProgram(ctx, svc, opened, terminal, msg.Message)
			if !ok {
				return
			}
			raw, err := json.Marshal(res)
			if err != nil {
				m.logger().Warn("answering an assistant terminal's program", "error", err)
				return
			}
			out, err := shellhost.FormatMessage(system.ProgramMessage{Client: msg.Client, Message: raw})
			if err != nil {
				return
			}
			write.Lock()
			defer write.Unlock()
			// A terminal that closed meanwhile has nobody to answer.
			_, _ = con.Write(out)
		})
	}
}

// answerProgram answers one message of a terminal's program: with the
// permissions its person has now, through the assistant, so nothing that
// takes confirming it's them, and nothing at all once the terminal
// couldn't be opened any more.
func (m *Module) answerProgram(ctx context.Context, svc *modules.Services, opened *auth.Actor, terminal store.ID, raw json.RawMessage) (rpcResponse, bool) {
	c, err := m.programClient(ctx, svc, opened, terminal)
	if err != nil {
		var msg rpcMessage
		if json.Unmarshal(raw, &msg) != nil || msg.Method == "" || len(msg.ID) == 0 {
			return rpcResponse{}, false
		}
		return rpcFailure(msg.ID, rpcRefused, i18n.From(err).Message), true
	}
	return m.mcpMessage(auth.WithActor(ctx, c.actor), svc, c, raw)
}

// programClient is who a terminal's program asks as.
func (m *Module) programClient(ctx context.Context, svc *modules.Services, opened *auth.Actor, terminal store.ID) (mcpClient, error) {
	now, reason, _, err := m.terminalPerson(ctx, svc, opened, terminal)
	if err != nil {
		return mcpClient{}, err
	}
	if reason != "" {
		return mcpClient{}, ErrTerminalClosing.New()
	}
	actor, narrowed, err := m.assistantActor(ctx, svc, now, partyOf(now, ""), outsideApp, terminal)
	if err != nil {
		return mcpClient{}, err
	}
	return mcpClient{actor: actor, narrowed: narrowed, terminal: true}, nil
}

// Why an open terminal closes once it couldn't be opened any more, besides
// what ends every terminal (webterm).
const (
	reasonTerminalGone = "removed"
	reasonLocalOnly    = "local_only"
	msgTerminalGone    = "Your assistant terminal was removed."
	msgLocalOnly       = "The assistant was kept to local models."
)

// terminalPerson is whoever opened a terminal as they are now, or why it
// can't stay open: the session it was opened with still works, from the
// address it was opened from, its person may still open it, with the
// grants they have now, it is still theirs, and the assistant isn't kept
// to local models. What can't be told just now, as when the panel's
// database is busy for a moment, is the error.
func (m *Module) terminalPerson(ctx context.Context, svc *modules.Services, opened *auth.Actor, terminal store.ID) (now *auth.Actor, reason, message string, err error) {
	if now, err = webterm.Current(ctx, svc.Identity, opened); err != nil {
		return nil, "", "", err
	}
	if now == nil {
		reason, message = webterm.Gone(ctx, svc.Identity, opened)
		return nil, reason, message, nil
	}
	if svc.Authorizer != nil {
		switch err := svc.Authorizer.Authorize(ctx, now, PermTerminal, auth.Target{Scope: store.ServerScope()}); {
		case i18n.ErrForbidden.Is(err):
			return nil, webterm.ReasonDenied, webterm.MsgDenied, nil
		case err != nil:
			return nil, "", "", err
		}
	}
	switch obj, err := Terminal.Get(ctx, svc.Store, terminal); {
	case store.ErrNotFound.Is(err):
		return nil, reasonTerminalGone, msgTerminalGone, nil
	case err != nil:
		return nil, "", "", err
	case obj.Deleted() || obj.Spec.User != now.Person():
		return nil, reasonTerminalGone, msgTerminalGone, nil
	}
	if m.settingsOf(ctx).LocalOnly {
		return nil, reasonLocalOnly, msgLocalOnly, nil
	}
	return now, "", "", nil
}
