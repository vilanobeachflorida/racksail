package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A command the shell tool is given is checked before it reaches the
// agent, and what is wrong with it is an invalid input.
func TestShellInputValidates(t *testing.T) {
	for name, cmd := range map[string]string{
		"empty":    "  ",
		"too long": strings.Repeat("x", maxCommand+1),
		"not text": "echo \x00",
		"bad utf8": "echo \xff",
	} {
		err := ShellInput{Command: cmd}.Validate()
		if !errors.Is(err, system.ErrInvalid) {
			t.Errorf("%s: %v isn't an invalid input", name, err)
		}
	}
	if err := (ShellInput{Command: "df -h"}).Validate(); err != nil {
		t.Errorf("a command was refused: %v", err)
	}
}

// Every command the shell tool runs as root, or is refused or fails to
// run, is kept in the panel's audit log: who approved it, how it went,
// how it exited and what it printed, with secrets redacted.
func TestShellCommandsAreAudited(t *testing.T) {
	te := newTestEnv(t)
	te.settings(map[string]any{"shellTool": true})
	conv := te.conversation("admin", ModeAuto)
	path := "/api/v1/ai/conversations/" + string(conv.ID)
	run := func(command string) {
		t.Helper()
		te.chat.script(use(toolShell, map[string]string{"command": command, "reason": "to check"}))
		d := te.ask("admin", conv.ID, map[string]any{"text": "Run " + command})
		if len(d.Waiting) != 1 {
			t.Fatalf("waiting = %v", d.Waiting)
		}
		te.chat.script(say("Done."))
		if c, body := te.do("admin", http.MethodPost, path+"/shell/"+d.Waiting[0], nil); c != http.StatusAccepted {
			t.Fatalf("running %q = %d %s", command, c, body)
		}
		te.settle("admin", conv.ID)
	}

	// Root on the server hasn't allowed the tool yet, so the agent refuses.
	run("uptime")
	_ = te.e.Machine.Backend().Files.Mkdir(ctx, system.AgentStateDir, 0o700, system.Owner{})
	if err := te.e.Machine.Backend().Files.WriteFile(ctx, shellMarker, nil, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	te.e.Machine.SetProgram("/bin/sh", func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		if cmd.Args[1] == "false" {
			return system.Output{ExitCode: 1, Stderr: []byte("it failed\n")}, nil
		}
		return system.Output{Stdout: []byte("DB_PASSWORD=hunter2hunter2\nok\n")}, nil
	})
	run("cat /root/.env")
	run("false")

	recs, _, err := te.e.Events.QueryAudit(ctx, events.Query{Types: []string{string(PermShell)}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("audit records = %+v", recs)
	}
	// Newest first.
	refused, ran, failed := recs[2], recs[1], recs[0]
	details := func(r events.AuditRecord) shellAudit {
		var d shellAudit
		if err := json.Unmarshal(r.Details, &d); err != nil {
			t.Fatalf("details = %s", r.Details)
		}
		return d
	}
	if d := details(refused); refused.Outcome != events.OutcomeDenied || d.Command != "uptime" || d.ExitCode != nil || refused.Reason == "" {
		t.Errorf("the refused command = %+v %+v", refused, d)
	}
	d := details(ran)
	if ran.Outcome != events.OutcomeSuccess || d.Command != "cat /root/.env" || d.ExitCode == nil || *d.ExitCode != 0 || d.Conversation != conv.ID {
		t.Errorf("the command that ran = %+v %+v", ran, d)
	}
	if strings.Contains(string(ran.Details), "hunter2") || !strings.Contains(d.Stdout, "DB_PASSWORD=[secret-") || !strings.Contains(d.Stdout, "ok") {
		t.Errorf("what it printed = %q", d.Stdout)
	}
	if ran.Actor.User == "" || ran.Actor.Type != "assistant" || !strings.Contains(ran.Summary, "cat /root/.env") {
		t.Errorf("who ran it = %+v, %q", ran.Actor, ran.Summary)
	}
	if d := details(failed); failed.Outcome != events.OutcomeFailed || d.ExitCode == nil || *d.ExitCode != 1 || d.Stderr != "it failed\n" || failed.Reason != "It exited with code 1." {
		t.Errorf("the command that failed = %+v %+v", failed, d)
	}
}

// Nothing proposed in a conversation runs once it is read-only: making it
// read-only refuses what waits for approval, and an approval racing the
// switch is refused too.
func TestReadOnlyRunsNothingProposedBefore(t *testing.T) {
	te := newTestEnv(t)
	te.settings(map[string]any{"shellTool": true})
	_ = te.e.Machine.Backend().Files.Mkdir(ctx, system.AgentStateDir, 0o700, system.Owner{})
	if err := te.e.Machine.Backend().Files.WriteFile(ctx, shellMarker, nil, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	ran := false
	te.e.Machine.SetProgram("/bin/sh", func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		ran = true
		return system.Output{}, nil
	})
	conv := te.conversation("admin", ModeAsk)
	path := "/api/v1/ai/conversations/" + string(conv.ID)
	propose := func() string {
		t.Helper()
		te.chat.script(use(toolShell, map[string]string{"command": "reboot", "reason": "to restart"}))
		d := te.ask("admin", conv.ID, map[string]any{"text": "Restart the server"})
		if len(d.Waiting) != 1 {
			t.Fatalf("waiting = %v", d.Waiting)
		}
		return d.Waiting[0]
	}

	// An approval that comes after the conversation became read-only.
	call := propose()
	c, err := te.m.records().Conversation(ctx, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	c.Mode = ModeReadOnly
	if err := te.m.records().PutConversation(ctx, c); err != nil {
		t.Fatal(err)
	}
	if code1, body := te.do("admin", http.MethodPost, path+"/shell/"+call, nil); code1 != http.StatusConflict || code(t, body) != "ai.read_only" {
		t.Errorf("approving in a read-only conversation = %d %s", code1, body)
	}
	te.chat.script(say("Fine."))
	if code2, body := te.do("admin", http.MethodPost, path+"/approvals/"+call, map[string]bool{"approve": false}); code2 != http.StatusAccepted {
		t.Errorf("refusing in a read-only conversation = %d %s", code2, body)
	}
	te.settle("admin", conv.ID)

	// Making it read-only refuses what waits.
	c.Mode = ModeAsk
	if err := te.m.records().PutConversation(ctx, c); err != nil {
		t.Fatal(err)
	}
	call = propose()
	code3, body := te.do("admin", http.MethodPatch, path, map[string]any{"mode": ModeReadOnly})
	var d ConversationDetail
	if err := json.Unmarshal(body, &d); code3 != http.StatusOK || err != nil {
		t.Fatalf("making it read-only = %d %s", code3, body)
	}
	if len(d.Waiting) != 0 || d.Mode != ModeReadOnly {
		t.Errorf("after making it read-only: mode %s, waiting %v", d.Mode, d.Waiting)
	}
	r := toolResults(d)
	if last := r[len(r)-1]; last.Tool.CallID != call || last.Tool.State != CallDenied || !strings.Contains(last.Text, "read-only") {
		t.Errorf("the call = %+v", last)
	}
	if ran {
		t.Error("a command ran")
	}
}

// The approval of a command says why the assistant wants it, which the
// person reads before running it as root; a command proposed without a
// reason, or with a placeholder for a secret it would run as that text,
// doesn't wait for anyone, and the model is told why.
func TestShellApprovalsSayWhy(t *testing.T) {
	te := newTestEnv(t)
	allowShell(t, te)
	conv := te.conversation("admin", ModeAsk)
	reason := "nginx stopped answering after the certificate renewed " + strings.Repeat("and more ", 200)
	te.chat.script(use(toolShell, map[string]string{"command": "systemctl restart nginx", "reason": reason}))
	d := te.ask("admin", conv.ID, map[string]any{"text": "Restart nginx"})
	r := toolResults(d)
	if len(d.Waiting) != 1 || len(r) != 1 || len(r[0].Cards) != 1 {
		t.Fatalf("the proposal = %+v", r)
	}
	var card struct{ Command, Reason string }
	if err := json.Unmarshal(r[0].Cards[0].Data, &card); err != nil || card.Command != "systemctl restart nginx" ||
		!strings.HasPrefix(card.Reason, "nginx stopped answering after the certificate renewed") || len(card.Reason) > maxReason+len("… (cut short)") {
		t.Errorf("the approval's card = %s", r[0].Cards[0].Data)
	}

	for what, c := range map[string]struct {
		args map[string]string
		told string
	}{
		"without a reason":     {map[string]string{"command": "systemctl restart nginx", "reason": "  "}, "say why the command is needed"},
		"with a placeholder":   {map[string]string{"command": "mysql -p[secret-1] -e 'show databases'", "reason": "to list the databases"}, "is a placeholder for a secret"},
		"that isn't a command": {map[string]string{"command": "echo \x00", "reason": "to check"}, "isn't"},
	} {
		te.chat.script(use(toolShell, c.args), say("I can't."))
		d := te.ask("admin", conv.ID, map[string]any{"text": "Try " + what})
		r := toolResults(d)
		if last := r[len(r)-1]; len(d.Waiting) != 0 || last.Tool.State != CallFailed || !strings.Contains(last.Text, c.told) {
			t.Errorf("a command %s = %+v, waiting %v", what, last, d.Waiting)
		}
	}
}

// A dry run of running a command checks it may run as the agent would,
// which refuses it until root on the server allows the shell tool, and
// runs nothing either way.
func TestShellDryRunChecksTheCommandMayRun(t *testing.T) {
	te := newTestEnv(t)
	te.settings(map[string]any{"shellTool": true})
	ran := false
	te.e.Machine.SetProgram("/bin/sh", func(_ context.Context, _ *sim.Machine, _ system.Command) (system.Output, error) {
		ran = true
		return system.Output{}, nil
	})
	conv := te.conversation("admin", ModeAsk)
	te.chat.script(use(toolShell, map[string]string{"command": "uptime", "reason": "to see the load"}))
	d := te.ask("admin", conv.ID, map[string]any{"text": "How loaded is the server?"})
	if len(d.Waiting) != 1 {
		t.Fatalf("waiting = %v", d.Waiting)
	}
	path := "/api/v1/ai/conversations/" + string(conv.ID) + "/shell/" + d.Waiting[0] + "?dryRun=true"
	if c, body := te.do("admin", http.MethodPost, path, nil); c != http.StatusForbidden || code(t, body) != "ai.shell_off" {
		t.Errorf("a dry run before root allowed the shell tool = %d %s", c, body)
	}
	allowShell(t, te)
	c, body := te.do("admin", http.MethodPost, path, nil)
	if err := json.Unmarshal(body, &d); c != http.StatusOK || err != nil || len(d.Waiting) != 1 || d.Running {
		t.Errorf("a dry run once it is allowed = %d %s", c, body)
	}
	if ran {
		t.Error("a dry run ran the command")
	}
}
