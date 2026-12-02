package ai

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Every operation of the whole API is a tool the assistant may call, at
// the risk level the operation declares, or is held back from the tool
// catalog for a stated reason. An operation without a risk level of its
// own, which the catalog would only guess from its method, fails, and so
// does a list of what is held back that names an operation gone.
func TestEveryOperationIsAToolOrHeldBack(t *testing.T) {
	raw, err := os.ReadFile("../../spec/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	declared := map[string]string{}
	for _, item := range doc.Paths {
		for _, rawOp := range item {
			var op struct {
				ID   string `json:"operationId"`
				Risk string `json:"x-racksail-risk"`
			}
			if json.Unmarshal(rawOp, &op) == nil && op.ID != "" {
				declared[op.ID] = op.Risk
			}
		}
	}

	ops := generatedOperations(t)
	tools, held := catalogFrom(raw, ops)
	offered := map[string]Tool{}
	for _, tool := range tools {
		offered[tool.Name] = tool
	}
	seen := map[string]bool{}
	for _, op := range ops {
		name := op.Method + " " + op.Path + " (" + op.ID + ")"
		switch {
		case op.ID == "":
			t.Errorf("%s has no operation ID", name)
			continue
		case seen[op.ID]:
			t.Errorf("%s shares its ID with another operation", name)
		}
		seen[op.ID] = true
		if risk := store.Risk(declared[op.ID]); !risk.Valid() {
			t.Errorf("%s declares no risk level; record it with api.Describe", name)
		}
		tool, isTool := offered[op.ID]
		why := held[op.ID]
		switch {
		case isTool && why != "":
			t.Errorf("%s is a tool and held back too: %s", name, why)
		case isTool && tool.Risk != store.Risk(declared[op.ID]):
			t.Errorf("the tool %s is of risk %q, and its operation declares %q", op.ID, tool.Risk, declared[op.ID])
		case isTool && tool.Group == "":
			t.Errorf("the tool %s is in no group", op.ID)
		case !isTool && strings.TrimSpace(why) == "":
			t.Errorf("%s is neither a tool nor held back for a reason", name)
		}
	}
	if len(offered) < 100 {
		t.Errorf("only %d operations are tools; the API document is incomplete", len(offered))
	}
	for _, list := range []map[string]string{deniedTools, opaqueTools} {
		for id, why := range list {
			if !seen[id] {
				t.Errorf("%s is held back from the tools, and no operation has that ID", id)
			}
			if strings.TrimSpace(why) == "" {
				t.Errorf("%s is held back from the tools without a reason", id)
			}
		}
	}

	// Each way an operation is held back, by what it is.
	for id, want := range map[string]string{
		"putVmsUploadChunk":     fileBody,
		"uploadWebSiteArchive":  fileBody,
		"createHostingCustomer": deniedField,
		"submitChangeSet":       opaqueTools["submitChangeSet"],
		"runWebSite":            deniedTools["runWebSite"],
		panelDocsSearch:         "it searches the documentation the assistant searches itself, with " + toolSearchDocs,
	} {
		if held[id] != want {
			t.Errorf("%s is held back because %q, not %q", id, held[id], want)
		}
	}
	for _, id := range []string{"listCoreNotificationChannels", "createMailAlias", "updateWebSite", "getVmsUpload", "cancelVmsUpload"} {
		if _, ok := offered[id]; !ok {
			t.Errorf("%s isn't a tool: %s", id, held[id])
		}
	}
	if _, ok := offered["getHealth"]; ok || !strings.Contains(heldBack(api.Operation{ID: "getHealth", Public: true}), "without signing in") {
		t.Error("an operation that works without signing in is a tool")
	}
}
