package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/api"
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
// every kind has its hook points; the operations it serves are those of
// the API document, which the permission matrix covers and whose tests
// hold every one to a summary, a description and described fields; every
// capability a module's manifest needs is there, and what each provides is
// what its manifest lists; every kind whose resources hold data has it
// backed up and, when an account can own one, exported with the account's
// archive, unless the kind says why not; and every kind has the words the
// screens show for it in the UI's catalogs, so they can be translated.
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
				for _, file := range kindCatalogs(ui, id, part) {
					load(file)
				}
			}
		}
		for _, file := range []string{"messages", "screens/messages", "screens/inbox/messages"} {
			load(filepath.Join(ui, "app", file, "en.json"))
		}

		known := map[string]*store.KindInfo{}
		for _, k := range kinds {
			info := k.Info()
			known[info.Name] = info
			parts := []string{"title", "plural", "noun", "nouns", "description"}
			for _, g := range info.UI.Groups {
				parts = append(parts, "groups."+g.Name)
			}
			for _, a := range info.Actions {
				parts = append(parts, "actions."+a.Name+".title", "actions."+a.Name+".description")
			}
			for _, part := range parts {
				id := kindMessageID(info.Name, part)
				files := kindCatalogs(ui, info.Module(), part)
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
				case messageArgument.MatchString(text):
					t.Errorf("%q takes an argument or a tag, which the screens never give a kind's words: %q", id, text)
				}
			}
		}
		if len(known) == 0 {
			t.Fatal("no kinds were checked")
		}

		// Words for what the panel doesn't have, or in another's catalog.
		for file, c := range catalogs {
			for id := range c {
				module, rest, ok := strings.Cut(id, ".kinds.")
				if !ok || (module != "core" && !slices.Contains(all.IDs, module)) {
					continue
				}
				name, part, _ := strings.Cut(rest, ".")
				info, ok := known[module+"."+name]
				switch {
				case !slices.Contains(kindCatalogs(ui, module, part), file):
					t.Errorf("%s has %q, which belongs in %s", file, id, kindCatalogs(ui, module, part)[0])
				case !ok:
					t.Errorf("%s has %q, and the panel has no kind %s.%s", file, id, module, name)
				case strings.HasPrefix(part, "actions."):
					action, _, _ := strings.Cut(strings.TrimPrefix(part, "actions."), ".")
					if _, ok := info.Action(action); !ok {
						t.Errorf("%s has %q, and %s has no action %s", file, id, info.Name, action)
					}
				case strings.HasPrefix(part, "groups."):
					group := strings.TrimPrefix(part, "groups.")
					if !slices.ContainsFunc(info.UI.Groups, func(g store.FieldGroup) bool { return g.Name == group }) {
						t.Errorf("%s has %q, and %s's form has no group %q", file, id, info.Name, group)
					}
				}
			}
		}
	})
}

// messageArgument finds what a message formats with: an argument, or a
// tag around some of its words.
var messageArgument = regexp.MustCompile(`[{}]|</?[A-Za-z]`)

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
// panel's own screens, such as the list of every kind, the search and the
// command bar, show a kind's names, description, groups and actions
// without the module's screens' catalogs, so only the words of its fields,
// status and values, which its screens show, may be in those. The core's
// kinds have a catalog of their own, which the panel's screens and the
// home screen load, but for the descriptions of the kinds and their
// actions, which only screens show, so they are in the screens' catalog
// and the home screen doesn't download them.
func kindCatalogs(ui, module, part string) []string {
	if module == "core" {
		if part == "description" || strings.HasPrefix(part, "actions.") && strings.HasSuffix(part, ".description") {
			return []string{filepath.Join(ui, "app", "screens", "messages", "en.json")}
		}
		return []string{filepath.Join(ui, "app", "screens", "kinds", "messages", "en.json")}
	}
	dir := filepath.Join(ui, "modules", module)
	shell := []string{
		filepath.Join(dir, "messages", "rest", "en.json"),
		filepath.Join(dir, "messages", "en.json"),
	}
	section, _, _ := strings.Cut(part, ".")
	if section != "fields" && section != "status" && section != "values" {
		return shell
	}
	return append(shell,
		filepath.Join(dir, "messages", "screens", "en.json"),
		filepath.Join(dir, "screens", "messages", "en.json"),
	)
}
