package recipes

import (
	"encoding"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// fields is what a place in a kind's settings holds, as far as filling in
// a recipe's references goes: whether it takes text, and what is below it.
// A kind with Go types is read from them, and one JSON Schema describes,
// as an add-on's kinds are, from its schema. The zero value knows nothing,
// so values keep their types there.
type fields struct {
	typ    reflect.Type
	schema map[string]any
}

func fieldsOf(k store.Kind) fields {
	if sk, ok := k.(store.SchemaKind); ok {
		var schema map[string]any
		if json.Unmarshal(sk.SpecSchema(), &schema) != nil {
			return fields{}
		}
		return fields{schema: schema}
	}
	return fields{typ: k.SpecType()}
}

var (
	jsonNumber      = reflect.TypeFor[json.Number]()
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// text reports whether the place takes text and nothing else, such as a
// name or a variable's value.
func (f fields) text() bool {
	if f.typ != nil {
		t := deref(f.typ)
		if t.Kind() != reflect.String || t == jsonNumber {
			return false
		}
		// A type that reads JSON its own way may take a number too, while
		// one that reads text takes text only.
		p := reflect.PointerTo(t)
		return !p.Implements(jsonUnmarshaler) || p.Implements(textUnmarshaler)
	}
	var types []any
	switch ty := f.schema["type"].(type) {
	case string:
		types = []any{ty}
	case []any:
		types = ty
	}
	return slices.Contains(types, any("string")) &&
		!slices.ContainsFunc(types, func(t any) bool { return t == "integer" || t == "number" || t == "boolean" })
}

// key is what the setting of a name holds, in an object.
func (f fields) key(name string) fields {
	if f.typ != nil {
		t := deref(f.typ)
		switch t.Kind() {
		case reflect.Struct:
			if sf, ok := jsonField(t, name); ok {
				return fields{typ: sf.Type}
			}
		case reflect.Map:
			return fields{typ: t.Elem()}
		}
		return fields{}
	}
	if props, ok := f.schema["properties"].(map[string]any); ok {
		if p, ok := props[name].(map[string]any); ok {
			return fields{schema: p}
		}
	}
	if more, ok := f.schema["additionalProperties"].(map[string]any); ok {
		return fields{schema: more}
	}
	return fields{}
}

// item is what each item holds, in a list.
func (f fields) item() fields {
	if f.typ != nil {
		if t := deref(f.typ); t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
			return fields{typ: t.Elem()}
		}
		return fields{}
	}
	if items, ok := f.schema["items"].(map[string]any); ok {
		return fields{schema: items}
	}
	return fields{}
}

func deref(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// jsonField finds a struct's field by its name in JSON, among the fields of
// the structs it embeds too, as encoding/json does.
func jsonField(t reflect.Type, name string) (reflect.StructField, bool) {
	for i := range t.NumField() {
		f := t.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if tag == "-" {
			continue
		}
		if f.Anonymous && tag == "" {
			if inner := deref(f.Type); inner.Kind() == reflect.Struct {
				if found, ok := jsonField(inner, name); ok {
					return found, true
				}
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		if tag == name || (tag == "" && f.Name == name) {
			return f, true
		}
	}
	return reflect.StructField{}, false
}

// asText writes an input's value as text: a whole number with its digits,
// as people write it, rather than in the exponent form fmt gives large
// floats.
func asText(v any) string {
	switch n := v.(type) {
	case float64:
		if n == math.Trunc(n) && math.Abs(n) < 1<<53 {
			return strconv.FormatInt(int64(n), 10)
		}
		return strconv.FormatFloat(n, 'f', -1, 64)
	case float32:
		return asText(float64(n))
	}
	return fmt.Sprint(v)
}
