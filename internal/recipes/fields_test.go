package recipes

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

const forge = `
format: 1
kind: app
id: forge
name: Forge
version: "1.0.0"
summary: A forge.
license: MIT
licenseClass: open-source
maintainers: [{name: Racksail maintainers}]
inputs:
  - {name: port, type: integer, label: SSH port, default: 2222, min: 1024, max: 65535}
  - {name: big, type: integer, label: Upload limit, default: 1000000}
  - {name: on, type: boolean, label: Mirrors, default: true}
  - {name: title, type: string, label: Title, default: Forge}
resources:
  - name: app
    kind: containers.app
    spec:
      name: "${inputs.port}"
      env: {SSH_PORT: "${inputs.port}", LIMIT: "${inputs.big}", MIRRORS: "${inputs.on}", ADDRESS: "git.example.com:${inputs.big}", TITLE: "${inputs.title}"}
      args: ["${inputs.port}"]
      ports: [{name: ssh, host: "${inputs.port}"}]
      mode: "${inputs.port}"
      label: "${inputs.port}"
      limit: "${inputs.big}"
      anything: "${inputs.port}"
  - name: note
    kind: forge.note
    spec:
      title: "${inputs.port}"
      count: "${inputs.port}"
      tags: ["${inputs.port}"]
      labels: {port: "${inputs.port}"}
      either: "${inputs.port}"
`

// mode is text, read as text.
type mode string

func (m *mode) UnmarshalText(b []byte) error { *m = mode(b); return nil }

// limit reads JSON its own way, which may take a number.
type limit string

func (l *limit) UnmarshalJSON(b []byte) error { *l = limit(b); return nil }

type labelled struct {
	Label string `json:"label"`
}

type appSpec struct {
	labelled
	Name  string            `json:"name"`
	Env   map[string]string `json:"env"`
	Args  []string          `json:"args"`
	Ports []struct {
		Name string `json:"name"`
		Host int    `json:"host"`
	} `json:"ports"`
	Mode  mode  `json:"mode"`
	Limit limit `json:"limit"`
}

// schemaKind is a kind JSON Schema describes, as an add-on's kinds are.
type schemaKind struct {
	store.Kind
	schema string
}

func (k schemaKind) SpecSchema() json.RawMessage        { return json.RawMessage(k.schema) }
func (k schemaKind) StatusSchema() json.RawMessage      { return json.RawMessage(`{"type": "object"}`) }
func (k schemaKind) InputSchema(string) json.RawMessage { return nil }

// A string that is exactly one input reference keeps the input's type, a
// number for a port, unless it goes into a field that only takes text,
// such as a variable's value, which gets the value as text.
func TestReferencesFitTheirFields(t *testing.T) {
	kinds := store.NewKindRegistry()
	for _, k := range []store.Kind{
		store.Define[appSpec, store.Status](store.KindInfo{Name: "containers.app", Prefix: "app", Scope: store.ScopeAccount, Title: "App", Plural: "apps", Description: "An app."}),
		schemaKind{
			Kind: store.Define[struct{}, store.Status](store.KindInfo{Name: "forge.note", Prefix: "fnote", Scope: store.ScopeAccount, Title: "Note", Plural: "notes", Description: "A note."}),
			schema: `{"type": "object", "properties": {
				"title": {"type": "string"}, "count": {"type": "integer"}, "either": {"type": ["string", "integer"]},
				"tags": {"type": "array", "items": {"type": "string"}},
				"labels": {"type": "object", "additionalProperties": {"type": ["string", "null"]}}}}`,
		},
	} {
		if err := kinds.Register(k); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Parse([]byte(forge))
	if err != nil {
		t.Fatal(err)
	}
	// Defaults come from YAML as ints, and inputs from the API as JSON
	// numbers: both are written with their digits.
	for _, given := range []map[string]any{{}, {"port": float64(2222), "big": float64(1000000)}} {
		values, err := r.Values(given)
		if err != nil {
			t.Fatal(err)
		}
		req, err := r.Request(values, store.AccountScope(store.NewID("acct")), kinds)
		if err != nil {
			t.Fatal(err)
		}
		specs := map[string]map[string]any{}
		for _, ch := range req.Changes {
			var spec map[string]any
			if err := json.Unmarshal(ch.Spec, &spec); err != nil {
				t.Fatal(err)
			}
			specs[ch.Kind] = spec
		}
		app, note := specs["containers.app"], specs["forge.note"]
		want := map[string]any{
			"name": "2222",
			"env": map[string]any{
				"SSH_PORT": "2222", "LIMIT": "1000000", "MIRRORS": "true", "ADDRESS": "git.example.com:1000000", "TITLE": "Forge",
			},
			"args":  []any{"2222"},
			"ports": []any{map[string]any{"name": "ssh", "host": float64(2222)}},
			"mode":  "2222", "label": "2222",
			// Fields that may take a number, or that the kind doesn't have,
			// get what the input is.
			"limit": float64(1000000), "anything": float64(2222),
		}
		if !reflect.DeepEqual(app, want) {
			t.Errorf("given %v, the app's settings are\n%v\nnot\n%v", given, app, want)
		}
		wantNote := map[string]any{
			"title": "2222", "count": float64(2222), "either": float64(2222), "tags": []any{"2222"}, "labels": map[string]any{"port": "2222"},
		}
		if !reflect.DeepEqual(note, wantNote) {
			t.Errorf("given %v, the note's settings are\n%v\nnot\n%v", given, note, wantNote)
		}
	}
}
