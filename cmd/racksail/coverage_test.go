package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/all"
)

// The panel as racksail dev builds it, with every module and every kind
// of the core's, is held to what registering something promises, for
// everything registered in it at runtime: every operation and stage of
// every kind, and every module, has its hook points; the operations it
// serves are those of the API document, which the permission matrix
// covers, each with a summary, a description and a description of every
// field it takes and answers with; every capability a module's manifest
// needs has a provider, and of the capabilities with a contract, a module
// provides those its manifest lists; a kind whose module contributes the
// data its resources hold, and that an account can own, has that data
// exported with the account's archive unless it says why not, and no kind
// that opts out of backups has its data contributed or exported; and every
// kind has the words the screens show for it in catalogs those screens
// load, so they can be translated: its names, description, groups and
// actions, what its actions' forms ask and their results say and, for
// every kind the generic screens show, the labels, help and values of its
// spec's and status's fields.
func TestEverythingRegisteredIsCovered(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	svc := d.core.services
	kinds := svc.Kinds.All()
	if len(kinds) < 100 {
		t.Fatalf("the panel has only %d kinds", len(kinds))
	}

	t.Run("hook points", func(t *testing.T) {
		stages := []changeset.Stage{changeset.StageValidate, changeset.StagePlan, changeset.StageApplied}
		for _, k := range kinds {
			info := k.Info()
			ops := []string{"create", "update", "delete"}
			for _, a := range info.Actions {
				ops = append(ops, a.Name)
			}
			for _, op := range ops {
				for _, st := range stages {
					if p := hooks.KindPoint(info.Name, op, st); !svc.Hooks.Registry.Known(p) {
						t.Errorf("%s has no hook point %s in the panel", info.Name, p)
					}
				}
			}
		}
		for _, m := range d.core.modules.All() {
			for _, p := range hooks.ModulePoints(m.Manifest().ID) {
				if !svc.Hooks.Registry.Known(p) {
					t.Errorf("module %s has no hook point %s in the panel", m.Manifest().ID, p)
				}
			}
		}
	})

	t.Run("operations", func(t *testing.T) {
		srv, err := d.core.apiServer(testActors{}, false)
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		// The document racksail openapi prints, which spec/openapi.json,
		// the command line and the assistant's tools are made from.
		doc := api.New(api.Options{Modules: modules.Default(), Services: &modules.Services{}})
		defer doc.Close()
		served := srv.Catalog()
		documented := map[string]api.Operation{}
		for _, op := range doc.Catalog() {
			documented[op.ID] = op
		}
		seen := map[string]bool{}
		for _, op := range served {
			seen[op.ID] = true
			want, ok := documented[op.ID]
			switch {
			case !ok:
				t.Errorf("the panel serves %s %s (%s), which the API document leaves out, and with it the API reference, the command line and the assistant's tools", op.Method, op.Path, op.ID)
			case !reflect.DeepEqual(op, want):
				t.Errorf("the panel serves %s as\n%+v\nand the API document describes it as\n%+v", op.ID, op, want)
			}
		}
		for id, op := range documented {
			if !seen[id] {
				t.Errorf("the API document has %s %s (%s), which the panel doesn't serve", op.Method, op.Path, id)
			}
		}
		if len(served) < 500 {
			t.Errorf("the panel serves only %d operations", len(served))
		}
		if problems := api.CheckMatrix(served, kinds); len(problems) > 0 {
			t.Errorf("operations the permission matrix doesn't cover:\n%s", strings.Join(problems, "\n"))
		}
		// What the API reference, the command line's help and the
		// assistant's tools say of an operation and of every field it takes
		// and answers with.
		fields := 0
		for _, op := range served {
			if strings.TrimSpace(op.Summary) == "" || strings.TrimSpace(op.Description) == "" {
				t.Errorf("%s has no summary or no description", op.ID)
			}
			for _, field := range undescribedFields(srv.API().OpenAPI().Components, &fields, op.Request, op.Response, op.Output) {
				t.Errorf("%s: %s has no description", op.ID, field)
			}
		}
		if fields < 5000 {
			t.Errorf("only %d fields of operations were checked", fields)
		}
	})

	t.Run("capabilities", func(t *testing.T) {
		caps := svc.Capabilities
		if err := d.core.modules.Err(); err != nil {
			t.Error(err)
		}
		for _, c := range capabilities.Known() {
			if c.Core && !slices.Contains(caps.Providers(c.Name), capabilities.Core) {
				t.Errorf("the panel doesn't provide %s, which it provides itself", c.Name)
			}
		}
		needed := 0
		for _, m := range d.core.modules.All() {
			man := m.Manifest()
			var listed, held []string
			for _, c := range man.Capabilities.Provides {
				if _, defined := capabilities.Lookup(capabilities.Name(c)); defined {
					listed = append(listed, c)
				}
			}
			for _, n := range caps.Provides(man.ID) {
				held = append(held, string(n))
			}
			slices.Sort(listed)
			if !slices.Equal(listed, held) {
				t.Errorf("%s's manifest lists %v under capabilities.provides, and the panel has %v from it", man.ID, listed, held)
			}
			for _, need := range man.Capabilities.Needs {
				needed++
				name := capabilities.Name(need)
				info, defined := capabilities.Lookup(name)
				providers := caps.Providers(name)
				switch {
				case !defined:
					t.Errorf("%s needs %s, which isn't a capability anything can provide", man.ID, need)
				case len(providers) == 0:
					t.Errorf("%s needs %s, which nothing in the panel provides", man.ID, need)
				case info.Core && !slices.Equal(providers, []string{capabilities.Core}):
					t.Errorf("%s needs %s, which the panel provides itself, and %v provide it", man.ID, need, providers)
				}
			}
		}
		if needed == 0 {
			t.Error("no module needs a capability, so nothing was checked")
		}
	})

	t.Run("backups and the account archive", func(t *testing.T) {
		caps := svc.Capabilities
		data, err := capabilities.Data.Get(caps)
		if err != nil {
			t.Fatal(err)
		}
		archived := map[string]string{}
		for _, p := range capabilities.Archive.Every(caps) {
			for _, k := range p.Impl.Kinds() {
				if other, taken := archived[k]; taken {
					t.Errorf("%s and %s both export %s into the account archive", other, p.Module, k)
				}
				archived[k] = p.Module
			}
		}
		known := map[string]bool{}
		holding := 0
		for _, k := range kinds {
			info := k.Info()
			known[info.Name] = true
			_, holds := data.Backup(info.Name)
			by, exported := archived[info.Name]
			account := info.OwnedAt(store.ScopeAccount)
			b := info.Backup
			if holds {
				holding++
			}
			switch {
			case b.Exclude && holds:
				t.Errorf("%s opts out of backups (%s), and its module contributes the data it holds", info.Name, b.Reason)
			case b.Exclude && exported:
				t.Errorf("%s opts out of backups (%s), and %s exports it into the account archive", info.Name, b.Reason, by)
			case exported && by != info.Module():
				t.Errorf("%s exports %s, a kind of %s, into the account archive", by, info.Name, info.Module())
			case exported && !account:
				t.Errorf("%s exports %s into the account archive, and no account can own one", by, info.Name)
			case exported && b.ArchiveExclude:
				t.Errorf("%s says the account archive leaves its data out (%s), and %s exports it", info.Name, b.ArchiveReason, by)
			case b.ArchiveExclude && !holds:
				t.Errorf("%s says the account archive leaves its data out, and its module says it holds none", info.Name)
			case holds && account && !exported && !b.ArchiveExclude:
				t.Errorf("an account's %s holds data, which backups take and its module's archive contribution doesn't export: "+
					"export it with accounts.archive, or say why the account archive leaves it out (store.Backup.ArchiveExclude)", info.Name)
			}
		}
		for _, k := range data.Kinds() {
			if !known[k] {
				t.Errorf("the data of %s is contributed, and the panel has no such kind", k)
			}
		}
		for k, by := range archived {
			if !known[k] {
				t.Errorf("%s exports %s into the account archive, and the panel has no such kind", by, k)
			}
		}
		if holding < 10 {
			t.Errorf("only %d kinds hold data", holding)
		}
	})

	// The panel's English is what the screens fall back on, which no
	// translation reaches; the words of an add-on's kinds, which bring no
	// catalogs, stay in it.
	t.Run("UI words", func(t *testing.T) {
		ui := filepath.Join("..", "..", "ui", "src")
		catalogs := map[string]map[string]string{}
		load := func(file string) map[string]string {
			if c, ok := catalogs[file]; ok {
				return c
			}
			c := map[string]string{}
			raw, err := os.ReadFile(file)
			switch {
			case errors.Is(err, fs.ErrNotExist):
			case err != nil:
				t.Fatal(err)
			default:
				if err := json.Unmarshal(raw, &c); err != nil {
					t.Fatalf("%s: %v", file, err)
				}
			}
			catalogs[file] = c
			return c
		}
		for _, id := range append([]string{"core"}, all.IDs...) {
			for _, part := range []string{"title", "description", "fields"} {
				for _, hidden := range []bool{false, true} {
					for _, file := range kindCatalogs(ui, id, part, hidden) {
						load(file)
					}
				}
			}
		}
		for _, file := range []string{"messages", "screens/messages", "screens/inbox/messages"} {
			load(filepath.Join(ui, "app", file, "en.json"))
		}

		described := describeKinds(t, d)
		known := map[string]*store.KindInfo{}
		shown := map[string]map[string]bool{}
		checked := 0
		for _, k := range kinds {
			info := k.Info()
			known[info.Name] = info
			words, err := kindWords(info, described[info.Name])
			if err != nil {
				t.Errorf("%s: %v", info.Name, err)
				continue
			}
			shown[info.Name] = words
			for part, required := range words {
				if !required {
					continue
				}
				checked++
				id := kindMessageID(info.Name, part)
				files := kindCatalogs(ui, info.Module(), part, info.UI.Hidden)
				text, found := "", false
				for _, file := range files {
					if s, ok := load(file)[id]; ok {
						text, found = s, true
					}
				}
				switch {
				case !found:
					t.Errorf("%s needs %q, which the screens show for %s", files[0], id, info.Name)
				case strings.TrimSpace(text) == "":
					t.Errorf("%q is blank", id)
				case messageArgument.MatchString(quotedLiteral.ReplaceAllString(text, "")):
					t.Errorf("%q takes an argument or a tag, which the screens never give a kind's words: %q", id, text)
				}
			}
		}
		if checked < 4000 {
			t.Fatalf("only %d words of kinds were checked", checked)
		}

		// Words for what the panel doesn't have or show, or in a catalog
		// the screens that show them don't load.
		for file, c := range catalogs {
			for id := range c {
				module, rest, ok := strings.Cut(id, ".kinds.")
				if !ok || (module != "core" && !slices.Contains(all.IDs, module)) {
					continue
				}
				name, part, _ := strings.Cut(rest, ".")
				info, ok := known[module+"."+name]
				if !ok {
					t.Errorf("%s has %q, and the panel has no kind %s.%s", file, id, module, name)
					continue
				}
				switch _, shows := shown[info.Name][part]; {
				case !shows:
					t.Errorf("%s has %q, which no screen shows for %s: its fields, status, choices, groups and actions are as the API describes them", file, id, info.Name)
				case !slices.Contains(kindCatalogs(ui, module, part, info.UI.Hidden), file):
					t.Errorf("%s has %q, which belongs in %s", file, id, kindCatalogs(ui, module, part, info.UI.Hidden)[0])
				}
			}
		}
	})
}

// undescribedFields are the fields of the named schemas of an API
// document's components without a description, following their references
// once each, with checked counting every field looked at.
func undescribedFields(components *huma.Components, checked *int, names ...string) []string {
	schemas := components.Schemas.Map()
	var missing []string
	seen := map[string]bool{}
	var schema func(s *huma.Schema, at string)
	named := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		schema(schemas[name], name)
	}
	schema = func(s *huma.Schema, at string) {
		if s == nil {
			return
		}
		if s.Ref != "" {
			named(strings.TrimPrefix(s.Ref, "#/components/schemas/"))
			return
		}
		for _, key := range slices.Sorted(maps.Keys(s.Properties)) {
			p := s.Properties[key]
			if key == "$schema" {
				continue
			}
			*checked++
			// A reference is described where it points.
			if p.Ref == "" && strings.TrimSpace(p.Description) == "" {
				missing = append(missing, at+"."+key)
			}
			schema(p, at+"."+key)
		}
		schema(s.Items, at+"[]")
		if more, ok := s.AdditionalProperties.(*huma.Schema); ok {
			schema(more, at+"{}")
		}
		for _, alternatives := range [][]*huma.Schema{s.OneOf, s.AnyOf, s.AllOf} {
			for _, alt := range alternatives {
				schema(alt, at)
			}
		}
	}
	for _, name := range names {
		named(name)
	}
	return missing
}

// commonStatus are the fields of every kind's status, which the screens
// show in words of their own.
var commonStatus = []string{"phase", "message", "code", "observedGeneration", "conditions"}

// kindWords are the parts of a kind's words the screens may show, each
// <module>.kinds.<name>.<part> in the UI's catalogs, and whether it must be
// there: its names and description, its form's groups, its actions' names
// and what their forms and results show, and, as the generic screens of a
// kind its UI hints don't hide show them, the labels of its spec's fields
// and of its status's, the help under the fields its form has, and the
// names of their values. A hidden kind's own screens show what they choose
// of its fields, so their words may be anywhere they load. Paths are as the
// UI's catalogs name them (ui/src/app/screens/resources/words.ts), with []
// for a list's items, whose choices are named as the list's own.
func kindWords(info *store.KindInfo, d api.KindDescription) (map[string]bool, error) {
	words := map[string]bool{"title": true, "plural": true, "noun": true, "nouns": true, "description": true}
	for _, g := range info.UI.Groups {
		words["groups."+g.Name] = true
	}
	visible := !info.UI.Hidden
	add := func(schema json.RawMessage, label, help, choices string, skip []string, required bool) error {
		fields, err := schemaFields(schema)
		if err != nil {
			return err
		}
		for _, f := range fields {
			top, _, _ := strings.Cut(f.path, ".")
			if slices.Contains(skip, strings.TrimSuffix(top, "[]")) {
				continue
			}
			choicesAt := strings.TrimSuffix(f.path, "[]")
			for _, v := range f.enum {
				words[choices+"."+choicesAt+"."+v] = required
			}
			if strings.HasSuffix(f.path, "[]") {
				continue
			}
			words[label+"."+f.path] = required
			if help != "" && !f.readOnly {
				words[help+"."+f.path] = required && f.described
			}
		}
		return nil
	}
	if err := add(d.Spec, "fields", "help", "values", nil, visible); err != nil {
		return nil, fmt.Errorf("its spec: %w", err)
	}
	if err := add(d.Status, "status", "", "statusValues", commonStatus, visible); err != nil {
		return nil, fmt.Errorf("its status: %w", err)
	}
	for _, a := range info.Actions {
		prefix := "actions." + a.Name + "."
		words[prefix+"title"], words[prefix+"description"] = true, true
		if in, ok := d.Inputs[a.Name]; ok {
			if err := add(in, prefix+"fields", prefix+"help", prefix+"values", nil, true); err != nil {
				return nil, fmt.Errorf("the input of %s: %w", a.Name, err)
			}
		}
		if out, ok := d.Outputs[a.Name]; ok {
			if err := add(out, prefix+"output", "", prefix+"outputValues", nil, true); err != nil {
				return nil, fmt.Errorf("the result of %s: %w", a.Name, err)
			}
		}
	}
	return words, nil
}

// schemaField is a field of a JSON Schema as the UI's screens walk it
// (buildField in ui/src/lib/forms/model.ts): its path, with [] for a list's
// items, the values it may hold, and whether forms leave it out or say
// what it is.
type schemaField struct {
	path      string
	enum      []string
	readOnly  bool
	described bool
}

// schemaFields walks a standalone JSON Schema, as the API describes a
// kind's, into its fields, following its references, as deep as forms go
// and no deeper than where a schema holds itself.
func schemaFields(doc json.RawMessage) ([]schemaField, error) {
	if len(doc) == 0 {
		return nil, nil
	}
	var root map[string]any
	if err := json.Unmarshal(doc, &root); err != nil {
		return nil, err
	}
	var out []schemaField
	var walk func(s map[string]any, path string, depth int, refs []string) error
	walk = func(s map[string]any, path string, depth int, refs []string) error {
		// A schema inside itself, such as a message's digest of messages,
		// takes the words of where it starts and is edited as JSON.
		ref, _ := s["$ref"].(string)
		inside := ref != "" && slices.Contains(refs, ref)
		if ref != "" {
			refs = append(slices.Clip(refs), ref)
		}
		s, err := resolveSchema(s, root)
		if err != nil {
			return err
		}
		form := schemaForm(s)
		if depth > 8 || inside {
			form = "json"
		}
		if path != "" {
			f := schemaField{path: path}
			if values, ok := s["enum"].([]any); ok {
				for _, v := range values {
					// An empty choice shows as nothing chosen.
					if v != nil && v != "" {
						f.enum = append(f.enum, fmt.Sprint(v))
					}
				}
			}
			f.readOnly, _ = s["readOnly"].(bool)
			description, _ := s["description"].(string)
			f.described = strings.TrimSpace(description) != ""
			out = append(out, f)
		}
		switch form {
		case "object":
			properties, _ := s["properties"].(map[string]any)
			for _, key := range slices.Sorted(maps.Keys(properties)) {
				child, _ := properties[key].(map[string]any)
				next := key
				if path != "" {
					next = path + "." + key
				}
				if err := walk(child, next, depth+1, refs); err != nil {
					return err
				}
			}
		case "array":
			if items, ok := s["items"].(map[string]any); ok {
				return walk(items, path+"[]", depth+1, refs)
			}
		}
		return nil
	}
	return out, walk(root, "", 0, nil)
}

// resolveSchema follows a schema's local reference, keeping what is said
// beside it, as resolveRef in ui/src/lib/schema.ts does.
func resolveSchema(s, root map[string]any) (map[string]any, error) {
	for range 32 {
		ref, ok := s["$ref"].(string)
		if !ok {
			return s, nil
		}
		target, ok := any(root).(map[string]any)
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
			if !ok {
				break
			}
			target, ok = target[part].(map[string]any)
		}
		if !ok || !strings.HasPrefix(ref, "#/") {
			return nil, fmt.Errorf("the reference %s points nowhere", ref)
		}
		merged := maps.Clone(target)
		for k, v := range s {
			if k != "$ref" {
				merged[k] = v
			}
		}
		s = merged
	}
	return s, nil
}

// schemaForm is how a form shows a schema (kindOf in
// ui/src/lib/forms/model.ts): a choice, a value of one type, an object of
// fields, a list, or JSON to edit as it is.
func schemaForm(s map[string]any) string {
	if values, ok := s["enum"].([]any); ok && len(values) > 0 {
		return "enum"
	}
	var types []string
	switch t := s["type"].(type) {
	case string:
		types = []string{t}
	case []any:
		for _, v := range t {
			if name, ok := v.(string); ok && name != "null" {
				types = append(types, name)
			}
		}
	}
	if len(types) == 0 {
		if _, ok := s["properties"].(map[string]any); ok {
			return "object"
		}
		return "json"
	}
	switch first := types[0]; first {
	case "string", "number", "integer", "boolean", "array":
		return first
	case "object":
		if len(types) > 1 {
			return "json"
		}
		if _, ok := s["properties"].(map[string]any); ok {
			return "object"
		}
		return "json"
	}
	return "json"
}

// describeKinds is every kind as the panel describes it to the UI, with its
// schemas (GET /api/v1/kinds/{name}).
func describeKinds(t *testing.T, d *devServer) map[string]api.KindDescription {
	t.Helper()
	admin := testActors{"admin": {Type: auth.ActorUser, ID: store.NewID(identity.PrefixUser), Name: "admin", Source: auth.SourceUI,
		SessionID: string(store.NewID(identity.PrefixSession)), SteppedUpAt: time.Now(), Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}}
	srv, err := d.core.apiServer(admin, false)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := srv.Handler()
	get := func(path string, into any) {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Test admin")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
	}
	var list struct {
		Kinds []api.KindDescription `json:"kinds"`
	}
	get("/api/v1/kinds", &list)
	out := map[string]api.KindDescription{}
	for _, k := range list.Kinds {
		var full api.KindDescription
		get("/api/v1/kinds/"+k.Name, &full)
		out[k.Name] = full
	}
	return out
}

// messageArgument finds what a message formats with: an argument, or a
// tag around some of its words.
var messageArgument = regexp.MustCompile(`[{}]|</?[A-Za-z]`)

// quotedLiteral is what a message quotes to show as it is, such as
// '{ipv4}', which ICU message syntax doesn't format.
var quotedLiteral = regexp.MustCompile(`'[{}<>#|][^']*'`)

// kindMessageID is the id of one of a kind's words in the UI's catalogs,
// <module>.kinds.<name>.<part>, as the screens make it (kindMessageId in
// ui/src/app/screens/resources/kinds.ts).
func kindMessageID(kind, part string) string {
	module, name, _ := strings.Cut(kind, ".")
	return module + ".kinds." + name + "." + part
}

// kindCatalogs are the English catalogs that may hold one of the words of
// a module's kinds, part being what it is, such as title, the one new
// words go in first: the module's catalog of what its rest names, which
// loads with every screen once the module is on, or its entry's. The
// panel's own screens, such as the list of every kind, the search, the
// command bar and the generic screens of a kind, don't load the module's
// screens' catalogs, so only the words of a hidden kind's fields, status
// and values, which only its module's screens show, may be in those. The
// core's kinds have a catalog of their own, which the panel's screens and
// the home screen load, but for what only screens show, the descriptions
// of the kinds and their actions and the words of their fields and
// actions' forms and results, which are in the screens' catalog, so the
// home screen doesn't download them.
func kindCatalogs(ui, module, part string, hidden bool) []string {
	section, rest, _ := strings.Cut(part, ".")
	if section == "actions" {
		_, section, _ = strings.Cut(rest, ".")
		section, _, _ = strings.Cut(section, ".")
	}
	if module == "core" {
		if section == "title" || section == "plural" || section == "noun" || section == "nouns" || section == "groups" {
			return []string{filepath.Join(ui, "app", "screens", "kinds", "messages", "en.json")}
		}
		return []string{filepath.Join(ui, "app", "screens", "messages", "en.json")}
	}
	dir := filepath.Join(ui, "modules", module)
	shell := []string{
		filepath.Join(dir, "messages", "rest", "en.json"),
		filepath.Join(dir, "messages", "en.json"),
	}
	if !hidden || strings.HasPrefix(part, "actions.") || !slices.Contains([]string{"fields", "help", "values", "status", "statusValues"}, section) {
		return shell
	}
	return append(shell,
		filepath.Join(dir, "messages", "screens", "en.json"),
		filepath.Join(dir, "screens", "messages", "en.json"),
	)
}
