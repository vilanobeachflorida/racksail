package main

import (
	"cmp"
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
	"unicode"
	"unicode/utf8"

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
// every kind, and every module, has its hook points; every action whose
// title is more than its verb has a change title, so the changes that run
// it are titled in words that read; the operations it
// serves are those of the API document, which the permission matrix
// covers and TestEveryOperationIsDescribed holds to a summary, a
// description and a description of every field; every capability a
// module's manifest needs has a provider, and of the capabilities with a
// contract, a module provides those its manifest lists; every kind has
// the data its resources hold contributed, says its settings are all
// there is of it to keep or opts out of backups, and only one of them; a
// kind whose data is contributed, and that an account can own, has that
// data exported with the account's archive unless it says why not, and
// no kind that opts out of backups has its data exported; and every kind,
// and every notification channel type, has the words the screens show
// for it in catalogs those screens load, so they can be translated: a
// kind's names, description, groups and actions, what its actions' forms
// ask and their results say and, for every kind the generic screens show,
// the labels, help, examples and values of its spec's and status's
// fields, and those of its spec's for a hidden kind unless its own
// screens show its spec in words of their own (ownWords); a channel
// type's name, description and the words of its settings' form.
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

	t.Run("hook names", func(t *testing.T) {
		// Previews, events and the hooks list name a module's hooks by
		// the module's name, which people know it by.
		names := map[string]string{}
		for _, m := range d.core.modules.All() {
			names[hooks.OwnerModule+":"+m.Manifest().ID] = m.Manifest().Name
		}
		for _, h := range svc.Hooks.Registry.Hooks() {
			if name, ok := names[h.Owner]; ok && h.Label == "" {
				t.Errorf("%s's hook on %s has no name; it would go by %s rather than %s", h.Owner, h.Point, h.Owner, name)
			}
		}
	})

	t.Run("change titles", func(t *testing.T) {
		for _, k := range kinds {
			info := k.Info()
			for _, a := range info.Actions {
				if a.ChangeTitle == "" {
					// The change is titled with the action's title and the
					// kind's name, as in "Deploy site", which reads only
					// when the title is the verb alone.
					if title := cmp.Or(a.Title, a.Name); strings.ContainsAny(title, " _") {
						t.Errorf("%s's action %s is titled %q, which the kind's name can't follow in the title of a change that runs it; it needs a change title", info.Name, a.Name, title)
					}
					continue
				}
				if problem := changeTitleProblem(a.ChangeTitle); problem != "" {
					t.Errorf("the change that runs %s's action %s is titled %q, which %s", info.Name, a.Name, a.ChangeTitle, problem)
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
		doc := api.New(api.Options{Modules: modules.Default(), Services: &modules.Services{}, Documented: true})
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
			case !holds && !b.Exclude && !b.SettingsOnly:
				t.Errorf("nothing says where the data of %s is: contribute it with capabilities.Data, say its settings are all "+
					"there is of it to keep (store.Backup.SettingsOnly), or say why backups leave it out (store.Backup.Exclude)", info.Name)
			case b.SettingsOnly && holds:
				t.Errorf("%s says its settings are all there is of it to keep, and its module contributes data it holds", info.Name)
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
			// A hidden kind's own screens edit its spec with the generic
			// form, as the sign-in providers' editor and the monitoring
			// settings do, so the catalogs need every word of its fields,
			// unless it is one of ownWords, whose screens show what they
			// choose of it in words of their own. A form shows help under
			// its fields, so such a kind with help in the catalogs is
			// edited with it after all.
			edited := !info.UI.Hidden || !ownWords[info.Name]
			if info.UI.Hidden && ownWords[info.Name] {
				for file := range catalogs {
					for id := range catalogs[file] {
						if strings.HasPrefix(id, kindMessageID(info.Name, "help.")) {
							t.Errorf("%s has %q, help only the generic form shows: if the screens of %s edit it with that form, it's no longer one of ownWords", file, id, info.Name)
						}
					}
				}
			}
			words, err := kindWords(info, described[info.Name], edited)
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
		for _, name := range slices.Sorted(maps.Keys(ownWords)) {
			if info, ok := known[name]; !ok || !info.UI.Hidden {
				t.Errorf("ownWords lists %s, and the panel has no hidden kind of that name", name)
			}
		}

		// The channel types built into the panel, whose settings the
		// notification settings and people's own security alerts edit
		// with the generic form, have their words in the screens'
		// catalog, which both load; an add-on's types, like its kinds,
		// bring none.
		screensCatalog := filepath.Join(ui, "app", "screens", "messages", "en.json")
		screens := load(screensCatalog)
		types := describeChannelTypes(t, d)
		channels := map[string]map[string]bool{}
		for _, ct := range types {
			words, err := channelTypeWords(ct)
			if err != nil {
				t.Errorf("the channel type %s: %v", ct.Name, err)
				continue
			}
			channels[ct.Name] = words
			for part, required := range words {
				id := channelMessagePrefix + ct.Name + "." + part
				text, found := screens[id]
				switch {
				case !required:
				case !found:
					t.Errorf("%s needs %q, which the screens show for the channel type %s", screensCatalog, id, ct.Name)
				case strings.TrimSpace(text) == "":
					t.Errorf("%q is blank", id)
				case messageArgument.MatchString(quotedLiteral.ReplaceAllString(text, "")):
					t.Errorf("%q takes an argument or a tag, which the screens never give a channel type's words: %q", id, text)
				}
			}
		}
		if len(types) < 7 {
			t.Errorf("the panel serves only %d channel types", len(types))
		}
		for _, alert := range d.core.identity.AlertChannelTypes() {
			if _, served := channels[alert.ID]; !served && !strings.HasPrefix(alert.ID, "provider:") {
				t.Errorf("security alerts can go to %s, which isn't a channel type the panel serves, so its words aren't checked", alert.ID)
			}
		}
		for file, c := range catalogs {
			for id := range c {
				rest, ok := strings.CutPrefix(id, channelMessagePrefix)
				if !ok {
					continue
				}
				name, part, _ := strings.Cut(rest, ".")
				switch words, served := channels[name]; {
				case !served:
					t.Errorf("%s has %q, and the panel has no channel type %s", file, id, name)
				case !hasKey(words, part):
					t.Errorf("%s has %q, which no screen shows for the channel type %s: its settings are as the API describes them", file, id, name)
				case file != screensCatalog:
					t.Errorf("%s has %q, which belongs in %s", file, id, screensCatalog)
				}
			}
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

// commonStatus are the fields of every kind's status, which the screens
// show in words of their own.
// changeTitleProblem says what is wrong with an action's change title,
// which titles the change in the history long after it ran.
func changeTitleProblem(title string) string {
	first, _ := utf8.DecodeRuneInString(title)
	switch {
	case !unicode.IsUpper(first):
		return "doesn't start with a capital letter"
	case !strings.Contains(title, " "):
		return "doesn't say what the action acts on"
	case strings.HasSuffix(title, ".") || strings.HasSuffix(title, " now"):
		return "doesn't read as the title of something done"
	}
	return ""
}

var commonStatus = []string{"phase", "message", "code", "params", "observedGeneration", "conditions"}

// ownWords are the hidden kinds whose own screens show what they choose
// of their spec in words of their own, never with the generic form. Every
// other hidden kind needs the words of its spec's fields, as a kind the
// generic screens show does, so a new one is held to them until its
// screens say otherwise here.
var ownWords = map[string]bool{
	"backups.key":                   true,
	"builder.cache":                 true,
	"core.module":                   true,
	"core.notification_preferences": true,
	"core.publication":              true,
	"core.service_certificate":      true,
	"core.signin_policy":            true,
	"core.smtp_relay":               true,
	"core.theme":                    true,
	"core.update_settings":          true,
	"core.user":                     true,
	"databases.adminer":             true,
	"dns.record":                    true,
	"migration.migration":           true,
	"storage.settings":              true,
}

// kindWords are the parts of a kind's words the screens may show, each
// <module>.kinds.<name>.<part> in the UI's catalogs, and whether it must be
// there: its names and description, its form's groups, its actions' names
// and what their forms and results show, and, as the generic screens of a
// kind its UI hints don't hide show them, the labels of its spec's fields
// and of its status's, the help under the fields its form has and the
// examples they show while empty, and the names of their values. A hidden
// kind's own screens show what they choose of its fields, so their words
// may be anywhere they load, but for those of its spec when edited says
// they edit it with the generic form. Paths are as the UI's catalogs name
// them (ui/src/app/screens/resources/words.ts), with [] for a list's
// items, whose choices are named as the list's own.
func kindWords(info *store.KindInfo, d api.KindDescription, edited bool) (map[string]bool, error) {
	words := map[string]bool{"title": true, "plural": true, "noun": true, "nouns": true, "description": true}
	for _, g := range info.UI.Groups {
		words["groups."+g.Name] = true
	}
	if err := schemaWords(words, d.Spec, "", "fields", "values", true, info.UI.Fields, nil, edited); err != nil {
		return nil, fmt.Errorf("its spec: %w", err)
	}
	if err := schemaWords(words, d.Status, "", "status", "statusValues", false, nil, commonStatus, !info.UI.Hidden); err != nil {
		return nil, fmt.Errorf("its status: %w", err)
	}
	for _, a := range info.Actions {
		prefix := "actions." + a.Name + "."
		words[prefix+"title"], words[prefix+"description"] = true, true
		if in, ok := d.Inputs[a.Name]; ok {
			if err := schemaWords(words, in, prefix, "fields", "values", true, nil, nil, true); err != nil {
				return nil, fmt.Errorf("the input of %s: %w", a.Name, err)
			}
		}
		if out, ok := d.Outputs[a.Name]; ok {
			if err := schemaWords(words, out, prefix, "output", "outputValues", false, nil, nil, true); err != nil {
				return nil, fmt.Errorf("the result of %s: %w", a.Name, err)
			}
		}
	}
	return words, nil
}

// schemaWords adds to words the parts a screen may show of a schema's
// fields, each under prefix, and whether they must be there: the labels of
// its fields, under label, and the names of their choices, under choices,
// and for a form, which hints shape, the help under each field it has and
// the example it shows while empty, a list's items' among them, which are
// named after their list. What a screen only shows has no help or
// examples, and the values of a message with its error code show inside
// the message. The fields under skip, by the name of the top one, have
// words of the screens' own. A hint's example on a field no form shows one in,
// such as a list rather than its items, is an error: nothing shows it.
func schemaWords(words map[string]bool, schema json.RawMessage, prefix, label, choices string, form bool, hints map[string]store.FieldHint, skip []string, required bool) error {
	fields, err := schemaFields(schema)
	if err != nil {
		return err
	}
	paths := map[string]bool{}
	for _, f := range fields {
		paths[f.path] = true
	}
	examples := map[string]bool{}
	for _, f := range fields {
		top, _, _ := strings.Cut(f.path, ".")
		if slices.Contains(skip, strings.TrimSuffix(top, "[]")) || (!form && codedParams(f.path, paths)) {
			continue
		}
		choicesAt := strings.TrimSuffix(f.path, "[]")
		for _, v := range f.enum {
			words[prefix+choices+"."+choicesAt+"."+v] = required
		}
		item := strings.HasSuffix(f.path, "[]")
		if !item {
			words[prefix+label+"."+f.path] = required
		}
		if form && !f.readOnly {
			if !item {
				words[prefix+"help."+f.path] = required && f.described
			}
			if showsExample(f, hints[f.path]) {
				words[prefix+"placeholders."+f.path] = required
				examples[f.path] = true
			}
		}
	}
	for _, path := range slices.Sorted(maps.Keys(hints)) {
		if hints[path].Placeholder != "" && !examples[path] {
			return fmt.Errorf("the hint of %s gives an example, which no form shows in that field", path)
		}
	}
	return nil
}

// codedParams says whether a field is, or is inside, the values of a
// message with its error code, which the screens show inside the message,
// said in the person's language (SchemaFields in
// ui/src/app/screens/resources/values.tsx).
func codedParams(path string, paths map[string]bool) bool {
	parts := strings.Split(path, ".")
	for i, part := range parts {
		if part != "params" {
			continue
		}
		parent := strings.Join(parts[:i], ".")
		if parent != "" {
			parent += "."
		}
		if paths[parent+"code"] && paths[parent+"message"] {
			return true
		}
	}
	return false
}

// channelMessagePrefix starts the ids of the words of the notification
// channel types in the UI's catalogs, as the screens make them
// (channelTypeWord in ui/src/app/screens/resources/words.ts).
const channelMessagePrefix = "app.notifications.types."

// channelType is a notification channel type as the panel describes it to
// the UI, with the JSON Schema of its settings.
type channelType struct {
	Name    string          `json:"name"`
	Secrets []string        `json:"secrets"`
	Schema  json.RawMessage `json:"schema"`
}

// channelTypeWords are the parts of a channel type's words the screens may
// show, each app.notifications.types.<type>.<part> in the UI's catalogs,
// and whether it must be there: its name and description, and the words of
// its settings' form, whose secrets are typed into password fields.
func channelTypeWords(ct channelType) (map[string]bool, error) {
	words := map[string]bool{"title": true, "description": true}
	hints := map[string]store.FieldHint{}
	for _, name := range ct.Secrets {
		hints[name] = store.FieldHint{Widget: "password", Sensitive: true}
	}
	if err := schemaWords(words, ct.Schema, "", "fields", "values", true, hints, nil, true); err != nil {
		return nil, fmt.Errorf("its settings: %w", err)
	}
	return words, nil
}

func hasKey[V any](m map[string]V, key string) bool {
	_, ok := m[key]
	return ok
}

// showsExample says whether a form shows an example in a field while it is
// empty (placeholderFor in ui/src/design/components/schema-form.tsx): its
// hint's, or a text field's first, in a field typed into rather than
// switched, chosen from a list or edited as code.
func showsExample(f schemaField, hint store.FieldHint) bool {
	switch {
	case slices.Contains([]string{"object", "array", "boolean", "enum", "json"}, f.form):
		return false
	case slices.Contains([]string{"toggle", "select", "code"}, hint.Widget), hint.Widget == "resource" && hint.Kind != "":
		return false
	}
	return hint.Placeholder != "" || (f.form == "string" && f.example != "")
}

// schemaField is a field of a JSON Schema as the UI's screens walk it
// (buildField in ui/src/lib/forms/model.ts): its path, with [] for a list's
// items, how a form shows it, the values it may hold, whether forms leave
// it out or say what it is, and the first of its examples that is text.
type schemaField struct {
	path      string
	form      string
	enum      []string
	readOnly  bool
	described bool
	example   string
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
			f := schemaField{path: path, form: form}
			if examples, ok := s["examples"].([]any); ok && len(examples) > 0 {
				f.example, _ = examples[0].(string)
			}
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

// adminGet reads the panel's API as an admin would, each answer into into.
func adminGet(t *testing.T, d *devServer) func(path string, into any) {
	t.Helper()
	admin := testActors{"admin": {Type: auth.ActorUser, ID: store.NewID(identity.PrefixUser), Name: "admin", Source: auth.SourceUI,
		SessionID: string(store.NewID(identity.PrefixSession)), SteppedUpAt: time.Now(), Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}}
	srv, err := d.core.apiServer(admin, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	h := srv.Handler()
	return func(path string, into any) {
		t.Helper()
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
}

// describeChannelTypes is every notification channel type as the panel
// describes it to the UI, with the schema of its settings (GET
// /api/v1/notifications/types).
func describeChannelTypes(t *testing.T, d *devServer) []channelType {
	t.Helper()
	var list struct {
		Types []channelType `json:"types"`
	}
	adminGet(t, d)("/api/v1/notifications/types", &list)
	return list.Types
}

// describeKinds is every kind as the panel describes it to the UI, with its
// schemas (GET /api/v1/kinds/{name}).
func describeKinds(t *testing.T, d *devServer) map[string]api.KindDescription {
	t.Helper()
	get := adminGet(t, d)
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
