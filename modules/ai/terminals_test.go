package ai

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// terminalPattern finds the operations whose IDs or paths speak of
// terminals, consoles, shells or running commands.
var terminalPattern = regexp.MustCompile(`(?i)(terminal|console|exec|shell)`)

// opensNoTerminal are such operations that are offered as tools, as they
// open no terminal and run nothing, with why.
var opensNoTerminal = map[string]string{
	"listFilesShells":            "reads the accounts' shell access",
	"getFilesShell":              "reads an account's shell access",
	"getFilesShellHistory":       "reads the changes made to an account's shell access",
	"createFilesShell":           "turns on an account's shell access; the keys and people it lets in ask",
	"updateFilesShell":           "changes an account's shell access; the keys and people it lets in ask",
	"deleteFilesShell":           "turns off an account's shell access",
	"disconnectFilesShell":       "ends the SSH sessions open to an account's shell",
	"listFilesTerminalSessions":  "reads who opened terminals, and when",
	"getFilesTerminalTranscript": "reads what a root terminal showed, which reaches the model as data, with its secrets taken out",
}

// runsCommands are the operations that open a terminal or a console, or
// run a command the call names, none of which is ever a tool.
var runsCommands = []string{"openFilesTerminal", "connectFilesTerminal", "openFilesRootTerminal", "connectFilesRootTerminal",
	"openVmsMachineConsole", "execContainersApp", "execContainersStack", "runWebSite", "runAiShellCommand", "openAiTerminal", "connectAiTerminal"}

// An operation that speaks of terminals, consoles, shells or commands is
// held back for what it does, as every one that opens a terminal or a
// console or runs a command the call names is, or is offered as it does
// neither: an account's shell access, whose keys and people ask, and the
// terminals' logs, which are reads.
func TestTerminalsAndCommandsAreHeldBack(t *testing.T) {
	raw, err := os.ReadFile("../../spec/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	ops := generatedOperations(t)
	tools, held := catalogFrom(raw, ops)
	offered := map[string]Tool{}
	for _, tool := range tools {
		offered[tool.Name] = tool
	}
	ids := map[string]bool{}
	used := map[string]bool{}
	for _, op := range ops {
		ids[op.ID] = true
		if _, ok := offered[op.ID]; !ok || (!terminalPattern.MatchString(op.ID) && !terminalPattern.MatchString(op.Path)) {
			continue
		}
		if opensNoTerminal[op.ID] == "" {
			t.Errorf("%s is offered and speaks of terminals or commands: hold it back, or say in opensNoTerminal why it opens none and runs nothing", op.ID)
		}
		used[op.ID] = true
	}
	for id := range opensNoTerminal {
		if !used[id] {
			t.Errorf("opensNoTerminal lists %s, which is no offered tool that speaks of terminals any more", id)
		}
	}
	for _, id := range runsCommands {
		if _, ok := offered[id]; !ids[id] || ok || strings.TrimSpace(held[id]) == "" {
			t.Errorf("%s: an operation %v, offered %v, held back because %q", id, ids[id], ok, held[id])
		}
	}
	for _, name := range []string{"createFilesShell", "updateFilesShell"} {
		for _, field := range []string{"body.spec.keys", "body.spec.people"} {
			if tool := offered[name]; tool.Approval || !slices.Contains(tool.AsksFor, field) {
				t.Errorf("%s asks for %v, not for %s", name, tool.AsksFor, field)
			}
		}
	}
}
