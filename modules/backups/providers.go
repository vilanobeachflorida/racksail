package backups

import (
	"encoding/json"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
)

// Provider is a kind of destination a module or an add-on provides at
// provide.backup-target, which a destination of type provider names.
type Provider struct {
	Name        string          `json:"name" doc:"The provider's name, which a destination gives as provider.name" example:"dropbox"`
	Title       string          `json:"title" doc:"What the panel calls it"`
	Description string          `json:"description,omitempty" doc:"Where it keeps backups, in a sentence"`
	Owner       string          `json:"owner" doc:"The module or add-on that provides it, such as addon:dropbox"`
	Schema      json.RawMessage `json:"schema,omitempty" doc:"The JSON Schema of its settings; an add-on's takes any object"`
}

// providersOf lists the providers of destinations registered on the
// panel's hooks, in the order the panel offers them.
func providersOf(reg *hooks.Registry) ([]Provider, error) {
	out := []Provider{}
	if reg == nil {
		return out, nil
	}
	schemas := huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer)
	for _, r := range reg.Providers(hooks.ProvideBackupTarget) {
		p := Provider{Name: r.Provider.Name, Title: r.Provider.Title, Description: r.Provider.Description, Owner: r.Owner}
		if r.Provider.Settings != nil {
			raw, err := json.Marshal(inlineSchema(schemas, huma.SchemaFromType(schemas, reflect.TypeOf(r.Provider.Settings))))
			if err != nil {
				return nil, err
			}
			p.Schema = raw
		}
		out = append(out, p)
	}
	return out, nil
}

// inlineSchema replaces references to named schemas with the schemas, so
// a settings schema stands on its own.
func inlineSchema(reg huma.Registry, s *huma.Schema) *huma.Schema {
	if s == nil {
		return nil
	}
	if s.Ref != "" {
		if target := reg.SchemaFromRef(s.Ref); target != nil {
			return inlineSchema(reg, target)
		}
		return s
	}
	c := *s
	if c.Items != nil {
		c.Items = inlineSchema(reg, c.Items)
	}
	if len(c.Properties) > 0 {
		props := make(map[string]*huma.Schema, len(c.Properties))
		for k, v := range c.Properties {
			props[k] = inlineSchema(reg, v)
		}
		c.Properties = props
	}
	return &c
}
