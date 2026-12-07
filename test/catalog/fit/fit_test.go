package fit

import (
	"encoding/json"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	_ "github.com/vilanobeachflorida/racksail/modules/all"
)

// unbounded is the length of a value nothing bounds.
const unbounded = math.MaxInt

// Bounds on inputs the engine checks by their type: a domain name has at
// most 253 characters and an email address 254, and a resource's id is its
// kind's prefix of at most 16 letters, an underscore and 26 characters.
const (
	domainLen = 253
	emailLen  = 254
	idLen     = 16 + 1 + 26
)

var reference = regexp.MustCompile(`\$\{([a-z]+)\.([a-zA-Z0-9]+)(\.id)?\}`)

// recipe is a recipe to check and where it comes from.
type recipe struct {
	where string
	r     *recipes.Recipe
}

func allRecipes(t *testing.T) []recipe {
	t.Helper()
	var out []recipe
	paths, err := filepath.Glob(filepath.Join("..", "..", "..", "catalog", "*", "*", "recipe.yaml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no recipes in the catalog: %v", err)
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out = append(out, recipe{strings.TrimPrefix(filepath.ToSlash(p), "../../../"), r})
	}
	for _, m := range modules.Default().All() {
		rp, ok := m.(modules.RecipeProvider)
		if !ok {
			continue
		}
		err := fs.WalkDir(rp.Recipes(), ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".yaml") {
				return err
			}
			data, err := fs.ReadFile(rp.Recipes(), path)
			if err != nil {
				return err
			}
			r, err := recipes.Parse(data)
			if err != nil {
				return err
			}
			out = append(out, recipe{"the " + m.Manifest().ID + " module's " + path, r})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// Every value a recipe's inputs fill in fits the field it goes into: with
// the longest values its inputs take, it is no longer than the field's
// maxLength. A description that names the site's domain, which may be 253
// characters long, can't go into a field of 200, as the databases'
// descriptions are.
func TestRecipesFitTheirKinds(t *testing.T) {
	kinds := map[string]store.Kind{}
	for _, k := range store.Kinds().All() {
		kinds[k.Info().Name] = k
	}
	checked := 0
	for _, rc := range allRecipes(t) {
		inputs := map[string]recipes.Input{}
		for _, in := range rc.r.Inputs {
			inputs[in.Name] = in
		}
		made := map[string]string{}
		for _, res := range rc.r.Resources {
			made[res.Name] = res.Kind
		}
		lengths := func(ref []string) int {
			if ref[1] == "resources" {
				if k, ok := kinds[made[ref[2]]]; ok {
					return len(k.Info().Prefix) + 1 + 26
				}
				return idLen
			}
			return inputLen(t, inputs[ref[2]])
		}
		for _, res := range rc.r.Resources {
			k, ok := kinds[res.Kind]
			if !ok {
				t.Errorf("%s makes a %s, which no module adds", rc.where, res.Kind)
				continue
			}
			fill(res.Spec, k.SpecType(), res.Name, 0, func(path, value string, limit int) {
				checked++
				longest := utf8.RuneCountInString(reference.ReplaceAllString(value, ""))
				for _, ref := range reference.FindAllStringSubmatch(value, -1) {
					if n := lengths(ref); n == unbounded || longest == unbounded {
						longest = unbounded
					} else {
						longest += n
					}
				}
				// An input nothing bounds is held to the field when the change
				// is checked, as a value typed into the field itself would be.
				if longest != unbounded && longest > limit {
					t.Errorf("%s: %s can be %d characters long from %q, longer than the %d a %s takes", rc.where, path, longest, value, limit, res.Kind)
				}
			})
		}
	}
	if checked == 0 {
		t.Fatal("no field with a maxLength was checked")
	}
}

// fill calls check for each string in a resource's settings that goes into
// a field with a maxLength, with the field's path and its maxLength.
func fill(v any, typ reflect.Type, path string, limit int, check func(path, value string, limit int)) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch x := v.(type) {
	case string:
		if typ.Kind() == reflect.String && limit > 0 {
			check(path, x, limit)
		}
	case map[string]any:
		for key, val := range x {
			switch typ.Kind() {
			case reflect.Struct:
				if f, ok := field(typ, key); ok {
					n, _ := strconv.Atoi(f.Tag.Get("maxLength"))
					fill(val, f.Type, path+"."+key, n, check)
				}
			case reflect.Map:
				fill(val, typ.Elem(), path+"."+key, 0, check)
			}
		}
	case []any:
		if typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
			for i, val := range x {
				fill(val, typ.Elem(), path+"["+strconv.Itoa(i)+"]", 0, check)
			}
		}
	}
}

// field finds a struct's field by its name in JSON, among the fields of
// the structs it embeds too, as encoding/json does.
func field(typ reflect.Type, name string) (reflect.StructField, bool) {
	for i := range typ.NumField() {
		f := typ.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if tag == "-" {
			continue
		}
		if f.Anonymous && tag == "" {
			inner := f.Type
			if inner.Kind() == reflect.Pointer {
				inner = inner.Elem()
			}
			if inner.Kind() == reflect.Struct {
				if found, ok := field(inner, name); ok {
					return found, true
				}
			}
			continue
		}
		if tag == name || (tag == "" && f.Name == name) {
			return f, true
		}
	}
	return reflect.StructField{}, false
}

// inputLen is the most characters an input can fill in.
func inputLen(t *testing.T, in recipes.Input) int {
	t.Helper()
	switch in.Type {
	case "boolean":
		return len("false")
	case "integer":
		if in.Min == nil || in.Max == nil {
			return len(strconv.FormatInt(math.MinInt64, 10))
		}
		return max(len(strconv.FormatFloat(*in.Min, 'f', -1, 64)), len(strconv.FormatFloat(*in.Max, 'f', -1, 64)))
	case "select":
		n := 0
		for _, o := range in.Options {
			n = max(n, utf8.RuneCountInString(o.Value))
		}
		return n
	case "resource":
		return idLen
	}
	n := unbounded
	switch in.Type {
	case "domain":
		n = domainLen
	case "email":
		n = emailLen
	}
	if in.Pattern != "" {
		re, err := syntax.Parse("^(?:"+in.Pattern+")$", syntax.Perl)
		if err != nil {
			t.Fatalf("the input %s has the pattern %q, which doesn't parse: %v", in.Name, in.Pattern, err)
		}
		n = min(n, longestMatch(re.Simplify()))
	}
	return n
}

// longestMatch is the most characters a regular expression matches.
func longestMatch(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune)
	case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return 1
	case syntax.OpCapture, syntax.OpQuest:
		return longestMatch(re.Sub[0])
	case syntax.OpStar, syntax.OpPlus:
		if longestMatch(re.Sub[0]) == 0 {
			return 0
		}
		return unbounded
	case syntax.OpRepeat:
		n := longestMatch(re.Sub[0])
		switch {
		case n == 0:
			return 0
		case re.Max < 0 || n == unbounded:
			return unbounded
		}
		return re.Max * n
	case syntax.OpConcat:
		total := 0
		for _, sub := range re.Sub {
			n := longestMatch(sub)
			if n == unbounded {
				return unbounded
			}
			total += n
		}
		return total
	case syntax.OpAlternate:
		most := 0
		for _, sub := range re.Sub {
			most = max(most, longestMatch(sub))
		}
		return most
	}
	return 0
}

func TestLongestMatch(t *testing.T) {
	for pattern, want := range map[string]int{
		"[a-z]([a-z0-9-]{0,30}[a-z0-9])?": 32,
		"[a-z][a-z0-9_]{0,31}":            32,
		"[A-Za-z0-9._~-]{16,128}":         128,
		"[a-z]+":                          unbounded,
		"ab|cde":                          3,
		"x*":                              unbounded,
	} {
		re, err := syntax.Parse("^(?:"+pattern+")$", syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		if got := longestMatch(re.Simplify()); got != want {
			t.Errorf("%s matches at most %d characters, not %d", pattern, want, got)
		}
	}
}

// The check reads maxLength where the kinds put it, so a field it can't
// find would pass unseen; the databases' descriptions are among those it
// finds.
func TestFieldsWithALimitAreFound(t *testing.T) {
	k, ok := store.Kinds().Get("databases.database")
	if !ok {
		t.Fatal("no databases.database kind")
	}
	spec := map[string]any{}
	if err := json.Unmarshal([]byte(`{"name": "app", "description": "The database of ${inputs.domain}"}`), &spec); err != nil {
		t.Fatal(err)
	}
	var found []string
	fill(spec, k.SpecType(), "database", 0, func(path, value string, limit int) {
		found = append(found, path+" "+strconv.Itoa(limit))
	})
	if !strings.Contains(strings.Join(found, ","), "database.description 200") {
		t.Errorf("the fields with a limit found are %v", found)
	}
}
