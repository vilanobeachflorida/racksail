package automations

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// A workflow file is YAML: a comment saying what it is, the format, and
// the workflow's settings in the order the API documents them. Webhooks'
// nonces and the person responsible for runs are the panel's own, so they
// are left out: a workflow imported anew has no webhook addresses until
// someone makes them on that panel, and whoever imports it is responsible
// for its runs, while one imported over another keeps both.

// fileFormat is the version of the file's layout.
const fileFormat = 1

const fileHeader = "# A Racksail workflow. Import it under Automations, or with importAutomationsWorkflow.\n"

// exportFilename is the file a workflow is exported as: its name in
// lowercase words joined by hyphens, as a name may hold anything.
func exportFilename(name string) string {
	var b strings.Builder
	for _, word := range strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if b.Len() > 0 {
			b.WriteByte('-')
		}
		b.WriteString(word)
	}
	if b.Len() == 0 {
		b.WriteString("workflow")
	}
	return b.String() + ".workflow.yaml"
}

// exportYAML writes a workflow as a file.
func exportYAML(spec WorkflowSpec) (string, error) {
	spec.Triggers = append([]Trigger(nil), spec.Triggers...)
	for i := range spec.Triggers {
		spec.Triggers[i].Nonce = ""
	}
	spec.Identity.Owner = ""
	raw, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	node, err := jsonNode(json.NewDecoder(bytes.NewReader(raw)))
	if err != nil {
		return "", err
	}
	doc := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		scalar("format"), {Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprint(fileFormat)},
		scalar("kind"), scalar(Workflow.Name()),
		scalar("workflow"), node,
	}}
	var b strings.Builder
	b.WriteString(fileHeader)
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return b.String(), nil
}

func scalar(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }

// jsonNode turns JSON into YAML nodes, keeping the order of its fields.
func jsonNode(dec *json.Decoder) (*yaml.Node, error) {
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	return tokenNode(dec, tok)
}

func tokenNode(dec *json.Decoder, tok json.Token) (*yaml.Node, error) {
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			n := &yaml.Node{Kind: yaml.MappingNode}
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return nil, err
				}
				next, err := dec.Token()
				if err != nil {
					return nil, err
				}
				v, err := tokenNode(dec, next)
				if err != nil {
					return nil, err
				}
				n.Content = append(n.Content, scalar(fmt.Sprint(key)), v)
			}
			_, err := dec.Token()
			return n, err
		case '[':
			n := &yaml.Node{Kind: yaml.SequenceNode}
			for dec.More() {
				next, err := dec.Token()
				if err != nil {
					return nil, err
				}
				v, err := tokenNode(dec, next)
				if err != nil {
					return nil, err
				}
				n.Content = append(n.Content, v)
			}
			_, err := dec.Token()
			return n, err
		}
	case string:
		n := scalar(t)
		if strings.Contains(t, "\n") {
			n.Style = yaml.LiteralStyle
		}
		return n, nil
	case json.Number:
		tag := "!!int"
		if strings.ContainsAny(string(t), ".eE") {
			tag = "!!float"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: string(t)}, nil
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprint(t)}, nil
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}
	return nil, fmt.Errorf("unexpected %v", tok)
}

// importYAML reads a workflow file. Fields the workflow doesn't have are
// refused rather than dropped, so a typo doesn't go unnoticed.
func importYAML(text string) (WorkflowSpec, error) {
	var file struct {
		Format   int    `yaml:"format"`
		Kind     string `yaml:"kind"`
		Workflow any    `yaml:"workflow"`
	}
	dec := yaml.NewDecoder(strings.NewReader(text))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		if errors.Is(err, io.EOF) {
			return WorkflowSpec{}, ErrBadYAML.New("reason", "the file is empty")
		}
		return WorkflowSpec{}, ErrBadYAML.New("reason", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	switch {
	case file.Kind != "" && file.Kind != Workflow.Name():
		return WorkflowSpec{}, ErrBadYAML.New("reason", "it holds a "+file.Kind+", not a workflow")
	case file.Format > fileFormat:
		return WorkflowSpec{}, ErrBadYAML.New("reason", fmt.Sprintf("it is in format %d, newer than this panel reads", file.Format))
	case file.Workflow == nil:
		return WorkflowSpec{}, ErrBadYAML.New("reason", "it has no workflow")
	}
	raw, err := json.Marshal(file.Workflow)
	if err != nil {
		return WorkflowSpec{}, ErrBadYAML.New("reason", err.Error())
	}
	var spec WorkflowSpec
	jd := json.NewDecoder(bytes.NewReader(raw))
	jd.DisallowUnknownFields()
	if err := jd.Decode(&spec); err != nil {
		return WorkflowSpec{}, ErrBadYAML.New("reason", strings.TrimPrefix(err.Error(), "json: "))
	}
	for i := range spec.Triggers {
		spec.Triggers[i].Nonce = ""
	}
	spec.Identity.Owner = ""
	return spec, nil
}

func jsonOf(v any) (json.RawMessage, error) { return json.Marshal(v) }
