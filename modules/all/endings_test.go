package all

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An event type that ends others names alerts that are published, about
// the same things: the types it ends name the same fields of their data,
// which the data has. Otherwise a service working again could end the alert
// of another service, or nothing would end an alert at all.
func TestEventsEndAlertsAboutTheSameThing(t *testing.T) {
	if err := modules.Default().Err(); err != nil {
		t.Fatal(err)
	}
	if err := events.Err(); err != nil {
		t.Fatal(err)
	}
	var declared [][]events.Type
	for _, m := range modules.Default().All() {
		if ep, ok := m.(modules.EventProvider); ok {
			declared = append(declared, ep.Events())
		}
	}
	catalog := map[string]events.Type{}
	for _, typ := range events.Catalog(store.Kinds().All(), declared...) {
		catalog[typ.Name] = typ
	}
	enders := 0
	for _, typ := range catalog {
		for _, field := range typ.About {
			if !slices.Contains(jsonFields(reflect.TypeOf(typ.Data)), field) {
				t.Errorf("%s is about %q, which its data doesn't have", typ.Name, field)
			}
		}
		if len(typ.Ends) > 0 {
			enders++
		}
		for _, name := range typ.Ends {
			ended, ok := catalog[name]
			switch {
			case !ok:
				t.Errorf("%s ends %s, which nothing publishes", typ.Name, name)
			case !ended.Severity.AtLeast(events.SeverityWarning):
				t.Errorf("%s ends %s, which is no alert", typ.Name, name)
			case !slices.Equal(ended.About, typ.About):
				t.Errorf("%s, about %q, ends %s, about %q", typ.Name, typ.About, name, ended.About)
			}
		}
	}
	if enders == 0 {
		t.Error("no event ends another")
	}
}

// jsonFields lists the names a struct's fields have in JSON, those of the
// structs it embeds included.
func jsonFields(t reflect.Type) []string {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	var out []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case name == "-" || !f.IsExported():
		case f.Anonymous && name == "":
			out = append(out, jsonFields(f.Type)...)
		case name == "":
			out = append(out, f.Name)
		default:
			out = append(out, name)
		}
	}
	return out
}
