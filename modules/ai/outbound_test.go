package ai

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// sendsPattern finds the operations whose summaries say they send email,
// messages or events, or forward them somewhere.
var sendsPattern = regexp.MustCompile(`(?i)^(send|resend|e-?mail|notify|tell|redeliver|forward)\b`)

// sendsToItsOwn are operations whose summaries say they send, but that
// send only to where a resource of their own kind already says, or only
// to the server, never to an address the call names.
var sendsToItsOwn = map[string]string{
	"syncDnsZone":         "the zone's records go to the DNS service its provider names",
	"putFilesUploadPiece": "the caller sends a piece of a file to the server; nothing leaves it",
}

// generatedOperations reads every operation of the whole API from the
// generated API document, as api.Catalog reads the live one.
func generatedOperations(t *testing.T) []api.Operation {
	t.Helper()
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
	var out []api.Operation
	for path, item := range doc.Paths {
		for method, rawOp := range item {
			method = strings.ToUpper(method)
			switch method {
			case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			default:
				continue
			}
			var o map[string]any
			if err := json.Unmarshal(rawOp, &o); err != nil {
				t.Fatal(err)
			}
			text := func(key string) string { s, _ := o[key].(string); return s }
			flag := func(key string) bool { b, _ := o[key].(bool); return b }
			security, _ := o["security"].([]any)
			op := api.Operation{ID: text("operationId"), Method: method, Path: path, Summary: text("summary"),
				Kind: text(api.ExtKind), Operation: text(api.ExtOperation), Risk: store.Risk(text(api.ExtRisk)), Mutating: method != http.MethodGet,
				DryRun: flag(api.ExtDryRun), Reversible: flag(api.ExtReversible), Stream: flag(api.ExtStream), StepUp: flag(api.ExtStepUp),
				Session: flag(api.ExtSession), Public: len(security) == 0}
			if !op.Risk.Valid() {
				op.Risk = store.RiskRead
				if op.Mutating {
					op.Risk = store.RiskMedium
				}
			}
			out = append(out, op)
		}
	}
	return out
}

// No operation of the whole API that sends email or messages, or decides
// where the panel sends them, is offered as a tool.
func TestNoToolSendsAnything(t *testing.T) {
	ops := generatedOperations(t)
	offered := map[string]bool{}
	for _, op := range ops {
		if !allowedOperation(op) {
			continue
		}
		offered[op.ID] = true
		if !op.Mutating {
			continue
		}
		if sendsPattern.MatchString(op.Summary) && sendsToItsOwn[op.ID] == "" {
			t.Errorf("%s is offered as a tool, and its summary says it sends: %q", op.ID, op.Summary)
		}
		if deniedKinds[op.Kind] {
			t.Errorf("%s changes where the panel sends things (%s) and is offered as a tool", op.ID, op.Kind)
		}
	}
	if len(offered) < 100 {
		t.Errorf("only %d operations are offered as tools; the API document is incomplete", len(offered))
	}
	for _, id := range []string{"notifyHostingCustomer", "sendHostingNotice", "createCoreNotificationChannel", "updateCoreNotificationChannel",
		"createCoreSmtpRelay", "updateCoreSmtpRelay", "createCoreWebhook", "updateCoreWebhook", "sendTestMailServer"} {
		if offered[id] {
			t.Errorf("%s is offered as a tool", id)
		}
	}
	for _, id := range []string{"listCoreNotificationChannels", "createMailAlias", "updateWebSite"} {
		if !offered[id] {
			t.Errorf("%s isn't offered as a tool", id)
		}
	}
}

// Changes that route mail to addresses they name always ask first, in auto
// mode too.
func TestMailRoutingAlwaysAsks(t *testing.T) {
	for _, op := range generatedOperations(t) {
		switch {
		case op.ID == "createMailAlias" || op.ID == "updateMailFilter" || op.ID == "createMailImport":
			if !alwaysAsks(op) {
				t.Errorf("%s doesn't always ask", op.ID)
			}
		case !op.Mutating || op.ID == "updateWebSite":
			if alwaysAsks(op) {
				t.Errorf("%s always asks", op.ID)
			}
		}
	}
}
