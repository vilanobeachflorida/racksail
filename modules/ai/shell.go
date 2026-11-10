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
		return errors.New("no command was given")
	case len(in.Command) > maxCommand:
		return fmt.Errorf("the command is longer than %d bytes", maxCommand)
	case strings.ContainsRune(in.Command, 0) || !utf8.ValidString(in.Command):
		return errors.New("the command isn't text")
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
func (m *Module) runShell(ctx context.Context, svc *modules.Services, call ToolCall, result Message) Message {
	result.Tool.Risk = store.RiskHigh
	var args struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(argumentsOrEmpty(call.Arguments), &args)
	if svc == nil || svc.Agent == nil {
		result.Tool.State, result.Tool.Error = CallFailed, "the server can't be reached"
		result.Text = "The command didn't run: the server can't be reached."
		return result
	}
	out, err := RunShell.Call(ctx, svc.Agent, ShellInput{Command: args.Command}, agent.CallOptions{})
	if err != nil {
		result.Tool.State, result.Tool.Error = CallFailed, err.Error()
		result.Text = "The command didn't run: " + err.Error()
		return result
	}
	red := newRedactor()
	text := fmt.Sprintf("exit code %d\n--- stdout\n%s\n--- stderr\n%s", out.ExitCode, red.Text(out.Stdout), red.Text(out.Stderr))
	result.Tool.State = CallDone
	result.Text = wrapData("shell command", truncate(text, maxResult))
	lines, _ := json.Marshal(strings.Split(strings.TrimRight(red.Text(out.Stdout+out.Stderr), "\n"), "\n"))
	result.Cards = append(result.Cards, Card{Type: "log", Title: args.Command, Data: lines})
	return result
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
	api.Describe(&op, api.Info{Operation: "run-shell", Permission: string(PermShell), Risk: store.RiskHigh, DryRun: true, Long: true, StepUp: true, Session: true})
	huma.Register(a, op, func(ctx context.Context, in *shellInput) (*conversationOutput, error) {
		actor, p, err := m.authorize(ctx, svc, PermChat)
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
			if err := m.decide(ctx, svc, actor, p, c, in.Call, true, in.DryRun, true); err != nil {
				return nil, err
			}
			d, err := m.detail(ctx, c)
			if err != nil {
				return nil, err
			}
			return &conversationOutput{Status: answerStatus(in.DryRun), Body: d}, nil
		})
	})
}
