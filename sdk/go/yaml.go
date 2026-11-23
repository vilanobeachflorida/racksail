package addon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// The manifest is written as YAML without a YAML library: it is marshalled
// to JSON, which keeps the struct's field order and sorts map keys, and the
// JSON is written out in YAML's block style. Strings are written plain
// where YAML reads them back as the same string, and as JSON strings, which
// YAML reads as double-quoted ones, everywhere else.

// node is a JSON value with its object keys in order.
type node struct {
	keys   []string
	values []*node
	items  []*node
	scalar any
	object bool
	array  bool
}

func parseNode(dec *json.Decoder) (*node, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		n := &node{object: t == '{', array: t == '['}
		for dec.More() {
			if n.object {
				k, err := dec.Token()
				if err != nil {
					return nil, err
				}
				v, err := parseNode(dec)
				if err != nil {
					return nil, err
				}
				n.keys, n.values = append(n.keys, k.(string)), append(n.values, v)
				continue
			}
			v, err := parseNode(dec)
			if err != nil {
				return nil, err
			}
			n.items = append(n.items, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return n, nil
	default:
		return &node{scalar: t}, nil
	}
}

// encodeYAML writes v, which must marshal to a JSON object, as YAML.
func encodeYAML(v any) ([]byte, error) {
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(&raw)
	dec.UseNumber()
	root, err := parseNode(dec)
	if err != nil {
		return nil, err
	}
	if !root.object {
		return nil, fmt.Errorf("only objects are written as YAML documents")
	}
	var out strings.Builder
	writeMapping(&out, root, 0)
	return []byte(out.String()), nil
}

func writeMapping(out *strings.Builder, n *node, indent int) {
	pad := strings.Repeat(" ", indent)
	for i, k := range n.keys {
		out.WriteString(pad + yamlString(k, false) + ":")
		writeValue(out, n.values[i], indent)
	}
}

// writeValue writes what follows a key or a sequence's dash.
func writeValue(out *strings.Builder, v *node, indent int) {
	switch {
	case v.object && len(v.keys) == 0:
		out.WriteString(" {}\n")
	case v.array && len(v.items) == 0:
		out.WriteString(" []\n")
	case v.object:
		out.WriteString("\n")
		writeMapping(out, v, indent+2)
	case v.array:
		if flow, ok := flowSequence(v); ok && indent+len(flow) < 100 {
			out.WriteString(" " + flow + "\n")
			return
		}
		out.WriteString("\n")
		writeSequence(out, v, indent+2)
	default:
		out.WriteString(" " + yamlScalar(v.scalar, false) + "\n")
	}
}

func writeSequence(out *strings.Builder, n *node, indent int) {
	pad := strings.Repeat(" ", indent)
	for _, item := range n.items {
		if item.object && len(item.keys) > 0 {
			// The first key goes after the dash, the rest line up with it.
			var inner strings.Builder
			writeMapping(&inner, item, indent+2)
			out.WriteString(pad + "- " + strings.TrimPrefix(inner.String(), pad+"  "))
			continue
		}
		out.WriteString(pad + "-")
		writeValue(out, item, indent)
	}
}

// flowSequence writes a sequence of scalars as [a, b].
func flowSequence(n *node) (string, bool) {
	parts := make([]string, 0, len(n.items))
	for _, item := range n.items {
		if item.object || item.array {
			return "", false
		}
		parts = append(parts, yamlScalar(item.scalar, true))
	}
	return "[" + strings.Join(parts, ", ") + "]", true
}

func yamlScalar(v any, flow bool) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		if t {
			return "true"
		}
		return "false"
	case json.Number:
		return t.String()
	case string:
		return yamlString(t, flow)
	}
	return fmt.Sprint(v)
}

var (
	// YAML 1.1 and 1.2 read these as something other than strings.
	yamlSpecial = regexp.MustCompile(`(?i)^(y|n|yes|no|on|off|true|false|null|~|[-+]?\.?(inf|nan))$`)
	yamlNumber  = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9][0-9_]*(\.[0-9_]*)?)([eE][-+]?[0-9]+)?$|^0[xXoObB][0-9a-fA-F_]+$|^[0-9]+(:[0-5]?[0-9])+$`)
)

// yamlString writes s plain when YAML reads it back as s, and quoted
// otherwise.
func yamlString(s string, flow bool) string {
	if plainSafe(s, flow) {
		return s
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

func plainSafe(s string, flow bool) bool {
	if s == "" || s != strings.TrimSpace(s) || yamlSpecial.MatchString(s) || yamlNumber.MatchString(s) {
		return false
	}
	if strings.ContainsAny(s[:1], "-?:,[]{}#&*!|>'\"%@`") {
		return false
	}
	if strings.Contains(s, ": ") || strings.Contains(s, " #") || strings.HasSuffix(s, ":") {
		return false
	}
	if flow && strings.ContainsAny(s, ",[]{}") {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 || r == 0xfeff {
			return false
		}
	}
	return true
}
