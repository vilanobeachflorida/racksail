package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The shell tool is off unless both the module's settings turn it on and
// root on the server allows it, by making shellMarker. The marker lives in
// the agent's own state, which no operation writes, so a panel that was
// broken into can't allow itself a root shell.
const shellMarker = system.AgentStateDir + "/allow-assistant-shell"

// ShellInput is one command the person approved.
type ShellInput struct {
	Command string `json:"command" doc:"The command, which /bin/sh runs as root"`
}

// Validate implements agent.Input.
func (in ShellInput) Validate() error {
	switch {
	case strings.TrimSpace(in.Command) == "":
		return fmt.Errorf("no command was given: %w", system.ErrInvalid)
	case len(in.Command) > maxCommand:
		return fmt.Errorf("the command is longer than %d bytes: %w", maxCommand, system.ErrInvalid)
	case strings.ContainsRune(in.Command, 0) || !utf8.ValidString(in.Command):
		return fmt.Errorf("the command isn't text: %w", system.ErrInvalid)
	}
	return nil
}

// ShellOutput is what a command printed.
type ShellOutput struct {
	ExitCode int    `json:"exitCode" doc:"How it exited: 0 when it went well"`
	Stdout   string `json:"stdout" doc:"What it printed"`
	Stderr   string `json:"stderr" doc:"What it printed as errors"`
}

const (
	maxCommand     = 4096
	shellTimeout   = 2 * time.Minute
	shellMaxOutput = 64 << 10
)

// RunShell runs one command an admin approved, as root, when root on the
// server allowed the assistant's shell tool.
var RunShell = agent.Register(agent.Def[ShellInput, ShellOutput]{
	Name:    "ai.RunShell",
	Summary: "Run a command an admin approved",
	Description: "Runs one command with /bin/sh as root, for the assistant's shell tool, after an admin approved it in the panel. It is refused unless " +
		"root on the server made " + shellMarker + ", so the panel can't allow it alone. Commands stop after two minutes.",
	Effects: func(in ShellInput) []system.Effect {
		return []system.Effect{{Type: system.EffectProcess, Action: "run", Target: "/bin/sh", Detail: in.Command}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ShellInput) (ShellOutput, error) {
		if _, err := env.System.Files.Stat(ctx, shellMarker); err != nil {
			return ShellOutput{}, ErrShellOff.New()
		}
		if env.Check {
			return ShellOutput{}, nil
		}
		out, err := env.System.Exec.Run(ctx, system.Command{
			Path: "/bin/sh", Args: []string{"-c", in.Command}, Dir: "/root",
			Env:     []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LANG=C.UTF-8"},
			Timeout: shellTimeout, MaxOutput: shellMaxOutput,
		})
		res := ShellOutput{ExitCode: out.ExitCode, Stdout: string(out.Stdout), Stderr: string(out.Stderr)}
		var exit *system.ExitError
		if errors.As(err, &exit) {
			res.ExitCode = exit.ExitCode
			return res, nil
		}
		return res, err
	},
})

// runShell runs an approved shell call and returns its result message.
// What reaches the model, why the command didn't run included, is marked
// as data and passes the conversation's redactor, as every tool's result
// does.
func (m *Module) runShell(ctx context.Context, svc *modules.Services, conv store.ID, call ToolCall, result Message) Message {
	result.Tool.Risk = store.RiskHigh
	command := shellCommand(call)
	red := m.chat.redactorOf(conv)
	// A command whose run panics, which fails the answer, is in the audit
	// log as failed too, as every command is.
	audited := false
	defer func() {
		if p := recover(); p != nil {
			if !audited {
				audited = true
				m.auditShell(ctx, svc, conv, command, nil, i18n.ErrInternal.New())
			}
			panic(p)
		}
	}()
	didntRun := func(err error) Message {
		result.Tool.State, result.Tool.Error = CallFailed, err.Error()
		result.Text = "The command didn't run: " + wrapData("error", red.Text(err.Error()))
		audited = true
		m.auditShell(ctx, svc, conv, command, nil, err)
		return result
	}
	if svc == nil || svc.Agent == nil {
		return didntRun(errors.New("the server can't be reached"))
	}
	out, err := RunShell.Call(ctx, svc.Agent, ShellInput{Command: command}, agent.CallOptions{})
	if err != nil {
		return didntRun(err)
	}
	audited = true
	m.auditShell(ctx, svc, conv, command, &out, nil)
	text := fmt.Sprintf("exit code %d\n--- stdout\n%s\n--- stderr\n%s", out.ExitCode, red.Text(out.Stdout), red.Text(out.Stderr))
	result.Tool.State = CallDone
	result.Text = wrapData("shell command", truncate(text, maxResult))
	lines, _ := json.Marshal(strings.Split(strings.TrimRight(red.Text(out.Stdout+out.Stderr), "\n"), "\n"))
	result.Cards = append(result.Cards, Card{Type: "log", Title: command, Data: lines})
	return result
}

// shellCommand is the command a shell call proposes.
func shellCommand(call ToolCall) string {
	var args struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(argumentsOrEmpty(call.Arguments), &args)
	return args.Command
}

// maxAuditOutput bounds how much of each stream a command printed its
// audit record keeps.
const maxAuditOutput = 8 << 10

// shellAudit is what the audit log keeps of a command run as root.
type shellAudit struct {
	Conversation store.ID `json:"conversation"`
	Command      string   `json:"command"`
	ExitCode     *int     `json:"exitCode,omitempty"`
	Stdout       string   `json:"stdout,omitempty"`
	Stderr       string   `json:"stderr,omitempty"`
}

// auditShell keeps in the panel's audit log every command the shell tool
// ran as root, or was refused or failed to run, with who approved it, how
// it exited and what it printed, redacted and shortened. The agent's own
// audit trail never keeps an operation's input, so this is the record of
// what ran.
func (m *Module) auditShell(ctx context.Context, svc *modules.Services, conv store.ID, command string, out *ShellOutput, cause error) {
	actor, ok := auth.ActorFrom(ctx)
	if svc == nil || svc.Audit == nil || !ok {
		return
	}
	red := newRedactor()
	shown := red.Text(command)
	d := shellAudit{Conversation: conv, Command: shown}
	rec := events.AuditRecord{
		Actor: *actor, Action: string(PermShell), Scope: store.ServerScope(), Outcome: events.OutcomeSuccess,
		Summary: "Ran a command the assistant proposed as root: " + truncate(shown, 200),
	}
	switch {
	case cause != nil && ErrShellOff.Is(cause):
		rec.Outcome, rec.Reason = events.OutcomeDenied, i18n.From(cause).Message
		rec.Summary = "Was refused a command the assistant proposed, as root on the server doesn't allow the shell tool: " + truncate(shown, 200)
	case cause != nil:
		rec.Outcome, rec.Reason = events.OutcomeFailed, i18n.From(cause).Message
		rec.Summary = "Couldn't run a command the assistant proposed as root: " + truncate(shown, 200)
	case out.ExitCode != 0:
		rec.Outcome, rec.Reason = events.OutcomeFailed, fmt.Sprintf("It exited with code %d.", out.ExitCode)
	}
	if out != nil {
		code := out.ExitCode
		d.ExitCode, d.Stdout, d.Stderr = &code, truncate(red.Text(out.Stdout), maxAuditOutput), truncate(red.Text(out.Stderr), maxAuditOutput)
	}
	rec.Details, _ = json.Marshal(d)
	if err := svc.Audit.Record(context.WithoutCancel(ctx), rec); err != nil && svc.Log != nil {
		svc.Log.Error("writing an audit record", "action", rec.Action, "error", err)
	}
}

type shellInput struct {
	ID   store.ID `path:"id" doc:"The conversation's ID"`
	Call string   `path:"call" maxLength:"200" doc:"The shell command waiting for approval"`
	api.KeyedParams
}

// registerShell adds approving a shell command, which needs a person in
// the panel who confirmed it's them recently, as a root terminal does.
func (m *Module) registerShell(a huma.API, svc *modules.Services, base string) {
	op := huma.Operation{OperationID: "runAiShellCommand", Method: http.MethodPost, Path: base + "/conversations/{id}/shell/{call}", Tags: []string{apiTag},
		Security: api.Protected, Summary: "Run a shell command the assistant proposed",
		Description: "Runs, as root, one shell command the assistant proposed in one of your conversations, then has the assistant carry on with what it printed. " +
			"Only the server's admins may, when the assistant's settings turn the shell tool on and root on the server allowed it. " +
			"Refuse a command with decideAiApproval. A dry run checks the command may run and runs nothing."}
	api.Describe(&op, api.Info{Operation: "run-shell", Permission: string(PermShell), Risk: store.RiskHigh, Long: true, StepUp: true, Session: true})
	huma.Register(a, op, func(ctx context.Context, in *shellInput) (*conversationOutput, error) {
		actor, p, err := m.authorizeIn(ctx, svc, PermChat, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, PermShell, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "runAiShellCommand", in.KeyedParams, func() (*conversationOutput, error) {
			c, err := m.ownConversation(ctx, p, in.ID)
			if err != nil {
				return nil, err
			}
			if !m.settingsOf(ctx).ShellTool || !p.Admin {
				return nil, ErrShellOff.New()
			}
			d, err := m.decide(ctx, svc, actor, p, c, in.Call, true, in.DryRun, true)
			if err != nil {
				return nil, err
			}
			return &conversationOutput{Status: answerStatus(in.DryRun), Body: d}, nil
		})
	})
}
