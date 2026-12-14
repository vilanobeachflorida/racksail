package api

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// camel joins words, each starting with a capital letter.
func camel(words ...string) string {
	var b strings.Builder
	for _, w := range words {
		for _, part := range strings.FieldsFunc(w, func(r rune) bool { return r == '.' || r == '_' || r == '-' || r == ' ' }) {
			r := []rune(part)
			r[0] = unicode.ToUpper(r[0])
			b.WriteString(string(r))
		}
	}
	return b.String()
}

// kindDoc holds the schemas of one kind in the API document.
type kindDoc struct {
	name                         string
	resource, list, create, edit *huma.Schema
	spec, status                 *huma.Schema
	inputs, outputs              map[string]*huma.Schema
}

// register adds a schema the document builds rather than takes from a Go
// type, under name, or name and a suffix when a Go type already took the
// name, and returns a reference to it.
func (s *Server) register(name string, schema *huma.Schema) *huma.Schema {
	reg := s.api.OpenAPI().Components.Schemas
	if _, taken := reg.Map()[name]; taken {
		name += "Resource"
	}
	reg.Map()[name] = schema
	return &huma.Schema{Ref: "#/components/schemas/" + name}
}

// kindSchemas builds the schemas of a kind: its spec and status from their
// Go types, the resource with them, a page of resources, the bodies of
// create and update requests, and its actions' inputs and outputs.
func (s *Server) kindSchemas(k store.Kind) kindDoc {
	info := k.Info()
	name := info.TypeName()
	reg := s.api.OpenAPI().Components.Schemas
	d := kindDoc{name: name}
	d.spec, d.status = settingsSchemas(reg, k)
	base := reg.SchemaFromRef(reg.Schema(reflect.TypeFor[store.Resource](), true, "Resource").Ref)
	props := map[string]*huma.Schema{}
	for key, p := range base.Properties {
		props[key] = p
	}
	title := sentenceTitle(info)
	props["spec"] = described(d.spec, "What the "+title+" should be: its settings")
	props["status"] = described(d.status, "What Racksail last saw of the "+title+", as its reconciler reports")
	d.resource = s.register(name, &huma.Schema{
		Type: huma.TypeObject, Description: info.Title + ": " + info.Description,
		Properties: props, Required: base.Required, AdditionalProperties: false,
	})
	d.list = s.register(name+"List", &huma.Schema{
		Type:        huma.TypeObject,
		Description: "One page of " + plural(info) + ".",
		Properties: map[string]*huma.Schema{
			"items": {Type: huma.TypeArray, Items: d.resource, Description: "The " + plural(info) + " on this page"},
			"next":  {Type: huma.TypeString, Description: "The cursor of the next page; empty on the last one"},
		},
		Required:             []string{"items"},
		AdditionalProperties: false,
	})
	labels := &huma.Schema{Type: huma.TypeObject, AdditionalProperties: &huma.Schema{Type: huma.TypeString}, Description: "Labels for grouping and filtering"}
	secrets := &huma.Schema{
		Type: huma.TypeObject, AdditionalProperties: &huma.Schema{Type: huma.TypeString},
		Description: "Values for the secret fields, by field path; they are stored apart from the settings and never shown again",
	}
	if len(store.SensitiveFields(info)) > 0 {
		secrets.Description += ". Secret fields: " + strings.Join(store.SensitiveFields(info), ", ")
	}
	createProps := map[string]*huma.Schema{
		"id":      {Type: huma.TypeString, Description: "An ID chosen up front, starting with " + info.Prefix + "_; one is made when left out"},
		"server":  {Type: huma.TypeString, Description: "The cluster server to place it on; the panel's own server when left out"},
		"labels":  labels,
		"spec":    described(d.spec, "The new "+title+"'s settings"),
		"secrets": secrets,
	}
	if info.ConfirmCreate != "" {
		createProps["confirm"] = &huma.Schema{Type: huma.TypeString, Description: "The new " + title + "'s " + info.ConfirmCreate +
			" again, typed to confirm creating it when that removes data that is there now; a create that doesn't needs none"}
	}
	required := []string{"spec"}
	switch {
	case len(info.Levels) > 0:
		levels := append([]string{string(info.Scope)}, levelNames(info.Levels)...)
		description := "Where it belongs: the " + strings.Join(levels[:len(levels)-1], ", the ") + " or the " + levels[len(levels)-1]
		if info.Scope == store.ScopeServer {
			description += "; the server when left out"
		} else {
			required = append(required, "scope")
		}
		createProps["scope"] = &huma.Schema{AllOf: []*huma.Schema{s.schemaOf(reflect.TypeFor[store.Scope](), "Scope")}, Description: description}
	case info.Scope != store.ScopeServer:
		createProps["scope"] = s.schemaOf(reflect.TypeFor[store.Scope](), "Scope")
		createProps["scope"] = &huma.Schema{AllOf: []*huma.Schema{createProps["scope"]}, Description: "The " + string(info.Scope) + " it belongs to"}
		required = append(required, "scope")
	}
	d.create = s.register(name+"CreateRequest", &huma.Schema{
		Type: huma.TypeObject, Description: "A new " + strings.ToLower(info.Title) + ".",
		Properties: createProps, Required: required, AdditionalProperties: false,
	})
	d.edit = s.register(name+"UpdateRequest", &huma.Schema{
		Type: huma.TypeObject, Description: "New settings for a " + strings.ToLower(info.Title) + ".",
		Properties: map[string]*huma.Schema{
			"spec":     described(d.spec, "The "+title+"'s new settings, which replace the old ones whole"),
			"labels":   labels,
			"secrets":  secrets,
			"revision": {Type: huma.TypeInteger, Format: "int64", Description: "The revision the settings were read at; when someone changed them since, the update fails with a conflict"},
		},
		Required: []string{"spec"}, AdditionalProperties: false,
	})
	d.inputs, d.outputs = actionSchemas(reg, k)
	return d
}

// settingsSchemas builds the schemas of a kind's spec and status in reg.
// Every resource, request and form shows the spec under one heading; kinds
// that share a spec type share its schema.
func settingsSchemas(reg huma.Registry, k store.Kind) (spec, status *huma.Schema) {
	name := k.Info().TypeName()
	spec = reg.Schema(k.SpecType(), true, name+"Spec")
	status = reg.Schema(k.StatusType(), true, name+"Status")
	def := spec
	if spec.Ref != "" {
		def = reg.SchemaFromRef(spec.Ref)
	}
	if def.Description == "" {
		def.Description = "The settings: what should exist, which Racksail puts in place"
	}
	return spec, status
}

// actionSchemas builds the schemas of a kind's actions' inputs and outputs
// in reg, by action.
func actionSchemas(reg huma.Registry, k store.Kind) (inputs, outputs map[string]*huma.Schema) {
	info := k.Info()
	name := info.TypeName()
	inputs, outputs = map[string]*huma.Schema{}, map[string]*huma.Schema{}
	for _, a := range info.Actions {
		if a.Input != nil {
			inputs[a.Name] = reg.Schema(reflect.TypeOf(a.Input), true, name+camel(a.Name)+"Input")
		}
		if a.Output != nil {
			outputs[a.Name] = reg.Schema(reflect.TypeOf(a.Output), true, name+camel(a.Name)+"Output")
		}
	}
	return inputs, outputs
}

// described returns a copy of a schema, usually a reference to a named
// one, that says what the field holding it is.
func described(schema *huma.Schema, description string) *huma.Schema {
	c := *schema
	c.Description = description
	return &c
}

// plural names a kind's resources in sentences: "sites", "mail domains".
func plural(info *store.KindInfo) string { return strings.ReplaceAll(info.Plural, "-", " ") }

// sentenceTitle is a kind's title inside a sentence: Sign-in policy becomes
// sign-in policy, and abbreviations such as DNS zone stay as they are.
func sentenceTitle(info *store.KindInfo) string {
	r := []rune(info.Title)
	if len(r) == 0 || (len(r) > 1 && unicode.IsUpper(r[1])) {
		return info.Title
	}
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

// withArticle puts "a" or "an" before a noun, by how its first word
// sounds: an account, a user, an IP address, a DNS zone.
func withArticle(noun string) string {
	word, _, _ := strings.Cut(noun, " ")
	word, _, _ = strings.Cut(word, "-")
	if word == "" {
		return noun
	}
	if vowelSound(word) {
		return "an " + noun
	}
	return "a " + noun
}

// Abbreviations read as words rather than letter by letter, and words whose
// first letter doesn't sound as it's written.
var (
	readAsWords = []string{"NAT", "NAS", "LAN", "SAN", "LUN", "RAID", "SIM", "SAML", "SASL", "SOAP"}
	vowelAhead  = []string{"hour", "honest", "honor", "heir"}
	vowelLetter = []string{"uni", "use", "usa", "usu", "uti", "ure", "uri", "ura", "ubi", "eu", "ewe", "one", "once"}
)

func vowelSound(word string) bool {
	lower := strings.ToLower(word)
	if len(word) > 1 && strings.ToUpper(word) == word && !slices.Contains(readAsWords, word) {
		// Spelled out: an IP, an SSH key, an HTTP route, a DNS zone.
		return strings.ContainsRune("AEFHILMNORSX8", rune(word[0]))
	}
	for _, p := range vowelAhead {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	for _, p := range vowelLetter {
		if strings.HasPrefix(lower, p) {
			return false
		}
	}
	return strings.ContainsRune("aeiou", rune(lower[0]))
}

// forgetAnswers drops the answers from the operations of a server that
// serves requests, and their schemas from its registry: only the document
// reads them, and the document comes from a documented server
// (documentation). Huma checks parameters and request bodies against the
// registry's schemas as requests come, so theirs stay, with every schema
// they refer to.
func (s *Server) forgetAnswers() {
	doc := s.api.OpenAPI()
	reg := doc.Components.Schemas
	keep := map[string]bool{}
	var walk func(schema *huma.Schema)
	walk = func(schema *huma.Schema) {
		if schema == nil {
			return
		}
		refs := []string{schema.Ref}
		if schema.Discriminator != nil {
			for _, ref := range schema.Discriminator.Mapping {
				refs = append(refs, ref)
			}
		}
		for _, ref := range refs {
			if name, ok := strings.CutPrefix(ref, "#/components/schemas/"); ok && !keep[name] {
				keep[name] = true
				walk(reg.Map()[name])
			}
		}
		walk(schema.Items)
		walk(schema.Not)
		if more, ok := schema.AdditionalProperties.(*huma.Schema); ok {
			walk(more)
		}
		for _, p := range schema.Properties {
			walk(p)
		}
		for _, subs := range [][]*huma.Schema{schema.OneOf, schema.AnyOf, schema.AllOf} {
			for _, sub := range subs {
				walk(sub)
			}
		}
	}
	for _, item := range doc.Paths {
		for _, op := range []*huma.Operation{item.Get, item.Head, item.Post, item.Put, item.Patch, item.Delete, item.Options, item.Trace} {
			if op == nil {
				continue
			}
			for _, p := range op.Parameters {
				walk(p.Schema)
			}
			if op.RequestBody != nil {
				for _, mt := range op.RequestBody.Content {
					walk(mt.Schema)
				}
			}
			op.Responses = nil
		}
	}
	for name := range reg.Map() {
		if !keep[name] {
			delete(reg.Map(), name)
		}
	}
}

var refPattern = lazyregexp.New(`"#/components/schemas/([^"]+)"`)

// standaloneIn turns a schema of a registry into a JSON Schema document of
// its own, with the schemas it refers to under $defs, for forms that build
// themselves from a kind's schema.
func standaloneIn(reg huma.Registry, schema *huma.Schema) (json.RawMessage, error) {
	// Forms read the root's properties, so a root that only points at a
	// named schema becomes that schema.
	if schema.Ref != "" {
		if def := reg.SchemaFromRef(schema.Ref); def != nil {
			schema = def
		}
	}
	root, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	defs := map[string]json.RawMessage{}
	queue := []json.RawMessage{root}
	for len(queue) > 0 {
		doc := queue[0]
		queue = queue[1:]
		for _, m := range refPattern.FindAllSubmatch(doc, -1) {
			name := string(m[1])
			if _, done := defs[name]; done {
				continue
			}
			def := reg.Map()[name]
			if def == nil {
				continue
			}
			raw, err := json.Marshal(def)
			if err != nil {
				return nil, err
			}
			defs[name] = raw
			queue = append(queue, raw)
		}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(root, &top); err != nil {
		return nil, err
	}
	if len(defs) > 0 {
		names := make([]string, 0, len(defs))
		for name := range defs {
			names = append(names, name)
		}
		sort.Strings(names)
		var b bytes.Buffer
		b.WriteByte('{')
		for i, name := range names {
			if i > 0 {
				b.WriteByte(',')
			}
			key, _ := json.Marshal(name)
			b.Write(key)
			b.WriteByte(':')
			b.Write(defs[name])
		}
		b.WriteByte('}')
		top["$defs"] = b.Bytes()
	}
	top["$schema"] = json.RawMessage(`"https://json-schema.org/draft/2020-12/schema"`)
	out, err := json.Marshal(top)
	if err != nil {
		return nil, err
	}
	return bytes.ReplaceAll(out, []byte(`"#/components/schemas/`), []byte(`"#/$defs/`)), nil
}

func levelNames(levels []store.ScopeLevel) []string {
	out := make([]string, len(levels))
	for i, l := range levels {
		out[i] = string(l)
	}
	return out
}
