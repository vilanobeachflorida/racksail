package docs

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events/webhook"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// literalBody is the object the clients page sends to create a webhook.
var literalBody = regexp.MustCompile(`(?s)const body = (\{.*?\n\});`)

// jsonOf turns the object literal of the page's TypeScript into JSON: its
// comments go, its keys are quoted, and what it reads from the environment
// becomes a value such as the person would set.
func jsonOf(t *testing.T, literal string) json.RawMessage {
	t.Helper()
	var lines []string
	for _, line := range strings.Split(literal, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "//") {
			lines = append(lines, line)
		}
	}
	s := strings.Join(lines, "\n")
	s = regexp.MustCompile(`process\.env\.[A-Z_]+(\s*\?\?\s*"[^"]*")?`).ReplaceAllString(s, `"a secret from the environment"`)
	s = regexp.MustCompile(`([{,]\s*)([A-Za-z_][A-Za-z0-9_]*)\s*:`).ReplaceAllString(s, `$1"$2":`)
	s = regexp.MustCompile(`,(\s*[}\]])`).ReplaceAllString(s, `$1`)
	if !json.Valid([]byte(s)) {
		t.Fatalf("the clients page's body isn't an object the test can read:\n%s", s)
	}
	return json.RawMessage(s)
}

// The webhook the clients page previews and creates is one the panel
// accepts: what the page sends goes through the change pipeline as a dry
// run, with the kind's own validation, which refuses a webhook without its
// signing secret.
func TestTheClientsPageCreatesAWebhookThePanelAccepts(t *testing.T) {
	page, ok := pages(t)["api/clients"]
	if !ok {
		t.Fatal("there is no clients page")
	}
	var literal string
	for _, block := range codeBlocks(page.body, "ts") {
		if m := literalBody.FindStringSubmatch(block); m != nil {
			literal = m[1]
		}
	}
	if literal == "" {
		t.Fatal("the clients page's TypeScript creates no webhook")
	}
	var body struct {
		Spec    json.RawMessage   `json:"spec"`
		Secrets map[string]string `json:"secrets"`
	}
	if err := json.Unmarshal(jsonOf(t, literal), &body); err != nil {
		t.Fatal(err)
	}
	env := modulestest.New(t, modulestest.Options{Kinds: []store.Kind{webhook.Kind}})
	create := changeset.Change{Op: changeset.OpCreate, Kind: webhook.Kind.Name(), Scope: store.ServerScope(), Spec: body.Spec, Secrets: body.Secrets}
	if _, err := env.Pipeline.Submit(context.Background(), changeset.Request{Actor: env.Admin, DryRun: true, Changes: []changeset.Change{create}}); err != nil {
		t.Errorf("the panel refuses the webhook the clients page creates: %v %s", err, mustJSON(i18n.From(err).Fields))
	}
	// Without the secret it would be refused, as it was before the page
	// sent one.
	create.Secrets = nil
	if _, err := env.Pipeline.Submit(context.Background(), changeset.Request{Actor: env.Admin, DryRun: true, Changes: []changeset.Change{create}}); err == nil {
		t.Error("a webhook without its signing secret was accepted, so this test checks nothing")
	}
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}
