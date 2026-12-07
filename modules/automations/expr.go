package automations

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/ext"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Expressions are CEL, as in the panel's rules: they can't loop, change
// anything or reach the network, and each evaluation is bounded. Text
// fields hold them between {{ and }}; a field that is one expression and
// nothing else takes the expression's value as it is, a number or a list
// say, and any other text has each expression's value written into it.

// costLimit bounds one evaluation, in CEL's cost units.
const costLimit = 50_000

// maxExpression is the longest expression a workflow may hold.
const maxExpression = 2048

// exprVariables are what expressions see: the run's inputs and variables,
// the results of the steps before, what started the run, the run itself,
// the step's own result in set, and the time.
var exprVariables = []string{"inputs", "vars", "steps", "trigger", "run", "workflow", "result", "event"}

var (
	envOnce sync.Once
	env     *cel.Env
	envErr  error
)

// celEnv builds the environment expressions compile in, once.
func celEnv() (*cel.Env, error) {
	envOnce.Do(func() {
		opts := []cel.EnvOption{
			cel.CrossTypeNumericComparisons(true),
			cel.ParserExpressionSizeLimit(maxExpression),
			cel.OptionalTypes(),
			ext.Strings(),
			ext.Lists(),
			ext.Sets(),
			ext.Math(),
			ext.Encoders(),
			cel.Variable("now", cel.TimestampType),
		}
		for _, v := range exprVariables {
			opts = append(opts, cel.Variable(v, cel.DynType))
		}
		env, envErr = cel.NewEnv(opts...)
	})
	return env, envErr
}

// maxPrograms bounds the programs an exprs keeps; past it, it starts again.
const maxPrograms = 2000

// exprs evaluates expressions, keeping the programs it compiled, as runs
// evaluate the same few again and again: an event filter for every event,
// a wait's condition at every check. The engine's is the module's own.
type exprs struct {
	mu       sync.Mutex
	programs map[string]cel.Program
}

// program returns an expression's program, compiling it the first time.
func (x *exprs) program(source string) (cel.Program, error) {
	source = strings.TrimSpace(source)
	x.mu.Lock()
	prg, ok := x.programs[source]
	x.mu.Unlock()
	if ok {
		return prg, nil
	}
	prg, err := compile(source)
	if err != nil {
		return nil, err
	}
	x.mu.Lock()
	if x.programs == nil || len(x.programs) >= maxPrograms {
		x.programs = map[string]cel.Program{}
	}
	x.programs[source] = prg
	x.mu.Unlock()
	return prg, nil
}

// compile compiles an expression.
func compile(source string) (cel.Program, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return nil, errors.New("the expression is empty")
	}
	if len(source) > maxExpression {
		return nil, fmt.Errorf("the expression is longer than %d characters", maxExpression)
	}
	e, err := celEnv()
	if err != nil {
		return nil, err
	}
	ast, issues := e.Compile(source)
	if issues != nil && issues.Err() != nil {
		return nil, fmt.Errorf("the expression %q doesn't compile: %s", source, firstLine(issues.Err().Error()))
	}
	return e.Program(ast, cel.CostLimit(costLimit), cel.InterruptCheckFrequency(100))
}

func firstLine(s string) string {
	s = strings.TrimPrefix(s, "ERROR: <input>:")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// checkExpression reports whether an expression compiles. Saving a
// workflow checks each of its expressions once, so nothing is kept.
func checkExpression(source string) error {
	_, err := compile(source)
	return err
}

// scope is what an evaluation sees.
type scope map[string]any

// evaluate runs an expression and returns its value as plain Go values:
// maps, lists, strings, numbers and booleans.
func (x *exprs) evaluate(source string, vars scope) (any, error) {
	prg, err := x.program(source)
	if err != nil {
		return nil, err
	}
	act := map[string]any{"now": time.Now().UTC()}
	if t, ok := vars["now"].(time.Time); ok {
		act["now"] = t
	}
	for _, name := range exprVariables {
		v, err := toCEL(vars[name])
		if err != nil {
			return nil, err
		}
		act[name] = v
	}
	out, _, err := prg.Eval(act)
	if err != nil {
		return nil, fmt.Errorf("%s: %s", source, err)
	}
	return fromCEL(out)
}

// truth evaluates an expression that has to give true or false.
func (x *exprs) truth(source string, vars scope) (bool, error) {
	v, err := x.evaluate(source, vars)
	if err != nil {
		return false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, withDetail(strings.TrimSpace(source)+" has to give true or false", "it gave "+text(v))
	}
	return b, nil
}

// toCEL turns a JSON-like value into what CEL reads: structpb values, so
// every map and list is dynamic.
func toCEL(v any) (any, error) {
	if v == nil {
		return structpb.NewNullValue(), nil
	}
	plain, err := plainJSON(v)
	if err != nil {
		return nil, err
	}
	return structpb.NewValue(plain)
}

// plainJSON turns a value into the maps, lists and scalars JSON decodes to.
func plainJSON(v any) (any, error) {
	switch v.(type) {
	case nil, string, bool, float64, map[string]any, []any:
		if m, ok := v.(map[string]any); ok {
			return normalizeMap(m)
		}
		return v, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// normalizeMap makes sure every value of a map is a plain JSON value.
func normalizeMap(m map[string]any) (any, error) {
	for _, item := range m {
		switch item.(type) {
		case nil, string, bool, float64:
		default:
			raw, err := json.Marshal(m)
			if err != nil {
				return nil, err
			}
			var out any
			return out, json.Unmarshal(raw, &out)
		}
	}
	return m, nil
}

// fromCEL turns a CEL value back into plain Go values.
func fromCEL(v ref.Val) (any, error) {
	switch v.Type() {
	case types.TimestampType:
		if t, ok := v.Value().(time.Time); ok {
			return t.UTC().Format(time.RFC3339), nil
		}
	case types.DurationType:
		if d, ok := v.Value().(time.Duration); ok {
			return d.String(), nil
		}
	case types.IntType:
		if i, ok := v.Value().(int64); ok {
			return float64(i), nil
		}
	case types.UintType:
		if i, ok := v.Value().(uint64); ok {
			return float64(i), nil
		}
	case types.NullType:
		return nil, nil
	}
	native, err := v.ConvertToNative(reflectJSON)
	if err != nil {
		return v.Value(), nil
	}
	pb, ok := native.(*structpb.Value)
	if !ok {
		return v.Value(), nil
	}
	return pb.AsInterface(), nil
}

// reflectJSON is the type CEL values are turned into before they become
// plain Go values.
var reflectJSON = reflect.TypeFor[*structpb.Value]()

// templatePattern finds the expressions in a text.
var templatePattern = lazyregexp.New(`\{\{(.*?)\}\}`)

// checkTemplate reports whether every expression in a text compiles.
func checkTemplate(s string) error {
	if !strings.Contains(s, "{{") {
		return nil
	}
	if strings.Count(s, "{{") != strings.Count(s, "}}") {
		return errors.New("every {{ needs a }}")
	}
	for _, m := range templatePattern.FindAllStringSubmatch(s, -1) {
		if err := checkExpression(m[1]); err != nil {
			return err
		}
	}
	return nil
}

// render fills in the expressions in a text. A text that is one
// expression alone keeps the expression's value, whatever its type.
func (x *exprs) render(s string, vars scope) (any, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	trimmed := strings.TrimSpace(s)
	if m := templatePattern.FindStringSubmatchIndex(trimmed); m != nil && m[0] == 0 && m[1] == len(trimmed) {
		return x.evaluate(trimmed[m[2]:m[3]], vars)
	}
	var firstErr error
	out := templatePattern.ReplaceAllStringFunc(s, func(match string) string {
		v, err := x.evaluate(match[2:len(match)-2], vars)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return ""
		}
		return text(v)
	})
	return out, firstErr
}

// renderText fills in a text and returns it as text.
func (x *exprs) renderText(s string, vars scope) (string, error) {
	v, err := x.render(s, vars)
	if err != nil {
		return "", err
	}
	return text(v), nil
}

// renderTree fills in every text of a JSON value.
func (x *exprs) renderTree(v any, vars scope) (any, error) {
	switch t := v.(type) {
	case string:
		return x.render(t, vars)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			r, err := x.renderTree(item, vars)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			r, err := x.renderTree(item, vars)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	}
	return v, nil
}

// text writes a value into a text: strings as they are, whole numbers
// without a fraction, and anything else as JSON.
func text(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%g", t)
	case bool:
		if t {
			return "true"
		}
		return "false"
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(raw)
}
