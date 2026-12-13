package docs

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// agentState names a file in the agent's own state, which only root makes.
var agentState = regexp.MustCompile(`/var/lib/racksail-agent/[a-z-]+`)

// noShellClaims are what pages once said of the agent while one of its
// operations ran a command it was given.
var noShellClaims = []string{
	"There is no such operation",
	"There is no operation that runs",
	"no operation that runs an arbitrary command",
}

// TestPagesSayWhichOperationsRunAShell holds the pages that say what the
// agent runs to the agent's operations that run a command with /bin/sh, as
// its protocol describes them: the security model and the agent's page
// name each, the security model with the file root makes to allow it, and
// no page, the architecture's included, says the agent has no such
// operation.
func TestPagesSayWhichOperationsRunAShell(t *testing.T) {
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Description string `json:"description"`
		} `json:"paths"`
	}
	if err := json.Unmarshal([]byte(read(t, "../spec/agent-protocol.json")), &doc); err != nil {
		t.Fatal(err)
	}
	var shells []string
	markers := map[string]string{}
	for _, ops := range doc.Paths {
		for _, op := range ops {
			if strings.Contains(op.Description, "/bin/sh") {
				shells = append(shells, op.OperationID)
				markers[op.OperationID] = agentState.FindString(op.Description)
			}
		}
	}
	if len(shells) == 0 {
		t.Fatal("found no operation of the agent that runs /bin/sh, as the assistant's shell tool's does")
	}
	slices.Sort(shells)
	model, agent := read(t, page("security/model")), read(t, page("architecture/agent"))
	for _, id := range shells {
		if !strings.Contains(model, "`"+id+"`") || !strings.Contains(agent, "`"+id+"`") {
			t.Errorf("%s runs a command with /bin/sh, which the security model and the agent's page don't both name", id)
		}
		if m := markers[id]; m != "" && !strings.Contains(model, m) {
			t.Errorf("the security model doesn't name %s, which allows %s", m, id)
		}
	}
	files := map[string]string{"architecture/overview.md": read(t, "architecture/overview.md"), "architecture/internals.md": read(t, "architecture/internals.md")}
	for _, p := range pages(t) {
		files[p.file] = p.body
	}
	for file, body := range files {
		for _, claim := range noShellClaims {
			if strings.Contains(body, claim) {
				t.Errorf("%s says %q, though %s runs a command it is given", file, claim, strings.Join(shells, " and "))
			}
		}
	}
}
