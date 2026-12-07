package addons

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// kindsManifest is the site guard as an add-on that adds a kind of its
// own: rules, whose resources it plans and applies.
var kindsManifest = strings.Replace(strings.Replace(guardManifest,
	"hooks: [validate, modify, observe]", "hooks: [validate, modify, observe, system]", 1),
	"routes:", `kinds:
  - name: guard.rule
    prefix: grule
    scope: server
    title: Guard rule
    plural: rules
    description: A pattern the site guard watches for.
    schema:
      type: object
      additionalProperties: false
      required: [pattern]
      properties:
        pattern: {type: string, minLength: 2, description: What to watch for}
    status:
      type: object
      properties:
        watching: {type: string}
    actions:
      - name: purge
        summary: Forget what the rule caught
        risk: low
        input:
          type: object
          additionalProperties: false
          properties:
            older: {type: string, pattern: "^[0-9]+h$"}
routes:`, 1)

func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

// waitFor waits for something the background work brings about.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// withKinds is a server admin's own site guard that adds rules.
func withKinds(t *testing.T, manifest string) AddonSpec {
	t.Helper()
	s := guard(true)
	man, err := hooks.ParseAddonManifest([]byte(manifest))
	if err != nil {
		t.Fatal(err)
	}
	s.Manifest, s.Approved, s.Catalog, s.Item = manifest, man.Permissions, "", ""
	return s
}

func TestKindManifests(t *testing.T) {
	if _, err := hooks.ParseAddonManifest([]byte(kindsManifest)); err != nil {
		t.Fatal(err)
	}
	for name, manifest := range map[string]string{
		"without the system level":       strings.Replace(kindsManifest, "hooks: [validate, modify, observe, system]", "hooks: [validate, modify, observe]", 1),
		"in the core's namespace":        strings.Replace(kindsManifest, "name: guard.rule", "name: core.rule", 1),
		"where the panel's settings are": strings.Replace(kindsManifest, "name: guard.rule", "name: settings.rule", 1),
		"where its own add-ons are":      strings.Replace(kindsManifest, "name: guard.rule", "name: addons.rule", 1),
		"where every resource is listed": strings.Replace(kindsManifest, "name: guard.rule", "name: resources.rule", 1),
		"in two namespaces":              strings.Replace(kindsManifest, "routes:", "  - {name: other.thing, prefix: oth, scope: server, title: Thing, plural: things, description: A thing., schema: {type: object}}\nroutes:", 1),
		"with an action of no risk":      strings.Replace(kindsManifest, "risk: low", "risk: none", 1),
		"for an account to install":      kindsManifest,
	} {
		man, err := hooks.ParseAddonManifest([]byte(manifest))
		if name == "for an account to install" {
			if err != nil {
				t.Fatal(err)
			}
			err = man.AccountInstalled()
		}
		if err == nil {
			t.Errorf("a manifest whose kinds are %s is accepted", name)
		}
	}
	// A schema may only refer to itself.
	_, err := NewKind("site-guard", "Site guard", hooks.AddonKind{
		Name: "guard.rule", Prefix: "grule", Scope: "server", Title: "Guard rule", Plural: "rules", Description: "A rule.",
		Schema: map[string]any{"$ref": "file:///etc/shadow"},
	})
	if !errors.Is(err, ErrKindSchema) {
		t.Errorf("a schema that reaches for a file: %v", err)
	}
}

// An add-on that adds a kind: its resources go through the change
// pipeline, with hook points, validation against the kind's schema and a
// preview the add-on plans, and the add-on applies them, within what it may
// do on the server.
func TestAddonKinds(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, withKinds(t, kindsManifest))})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("installing: %v %+v", err, cs)
	}
	addonID := cs.Changes[0].ID
	k, ok := e.kinds.Get("guard.rule")
	if !ok {
		t.Fatal("the kind isn't registered")
	}
	if _, isSchema := k.(store.SchemaKind); !isSchema {
		t.Fatal("the kind isn't described by its schema")
	}
	for _, p := range []hooks.Point{"guard.rule.create.validate", "guard.rule.purge.applied", "guard.rule.delete.plan"} {
		if !e.registry.Known(p) {
			t.Errorf("%s isn't a hook point", p)
		}
	}

	// Its settings are checked against its schema.
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"x"}`)}); !errors.Is(err, i18n.ErrInvalid) || !strings.Contains(string(mustJSON(i18n.From(err))), "spec.pattern") {
		t.Errorf("a pattern too short: %v", err)
	}
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"wp-admin","extra":1}`)}); !errors.Is(err, i18n.ErrInvalid) {
		t.Errorf("a field the schema doesn't have: %v", err)
	}

	// The preview shows what the add-on planned, as its own.
	rule := changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"wp-admin"}`)}
	preview, err := e.engine.Submit(ctx, changeset.Request{Actor: e.admin, DryRun: true, Changes: []changeset.Change{rule}})
	if err != nil {
		t.Fatal(err)
	}
	var watched, wrote bool
	for _, eff := range preview.Effects {
		if eff.Action == "watch" && eff.Target == "wp-admin" && eff.Contributor == "addon:site-guard" {
			watched = true
		}
		if eff.Type == system.EffectFile && strings.HasPrefix(eff.Target, KindDir("site-guard")+"/") {
			wrote = true
		}
	}
	if !watched || !wrote {
		t.Errorf("the preview = %+v", preview.Effects)
	}
	cs, err = e.submit(e.admin, rule)
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("a rule: %v %+v", err, cs)
	}
	ruleID := cs.Changes[0].ID
	file := KindDir("site-guard") + "/" + string(ruleID) + ".conf"
	if got, err := e.machine.Backend().Files.ReadFile(ctx, file, 0); err != nil || string(got) != "wp-admin\n" {
		t.Errorf("the rule's file = %q, %v", got, err)
	}
	res, _ := e.store.Get(ctx, ruleID)
	var status map[string]any
	json.Unmarshal(res.Status, &status)
	if status["watching"] != "wp-admin" || status["phase"] != string(store.PhaseReady) {
		t.Errorf("the status = %s", res.Status)
	}

	// Its actions are checked against their input's schema, and answer
	// with what the add-on returns.
	purge := changeset.Change{Op: changeset.OpAction, Kind: "guard.rule", ID: ruleID, Action: "purge", Input: json.RawMessage(`{"older":"soon"}`)}
	if _, err := e.submit(e.admin, purge); !errors.Is(err, i18n.ErrInvalid) {
		t.Errorf("an input its schema refuses: %v", err)
	}
	purge.Input = json.RawMessage(`{"older":"24h"}`)
	if cs, err := e.submit(e.admin, purge); err != nil || cs.State != changeset.StateApplied || string(cs.Changes[0].Output) != `{"purged":3}` {
		t.Errorf("a purge = %v %+v", err, cs)
	}

	// The add-on's failures fail the change, with what it said.
	cs, err = e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"fail"}`)})
	if err != nil || cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "refused the rule") {
		t.Errorf("a rule the add-on can't apply = %v %+v", err, cs)
	}
	e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "guard.rule", ID: cs.Changes[0].ID})

	// Its plans only touch its own directory.
	e.fake.mu.Lock()
	e.fake.stray = true
	e.fake.mu.Unlock()
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"etc"}`)}); !ErrKindStep.Is(err) {
		t.Errorf("a plan that writes in /etc/racksail: %v", err)
	}
	e.fake.mu.Lock()
	e.fake.stray = false
	e.fake.mu.Unlock()

	// Nobody else takes its namespace or its prefix.
	other := withKinds(t, strings.NewReplacer("id: site-guard", "id: copycat", "name: Site guard", "name: Copycat").Replace(kindsManifest))
	other.ID = "copycat"
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, other)}); !ErrKindTaken.Is(err) {
		t.Errorf("another add-on adding guard.rule: %v", err)
	}
	web := withKinds(t, strings.NewReplacer("id: site-guard", "id: copycat", "name: guard.rule", "name: web.rule").Replace(kindsManifest))
	web.ID = "copycat"
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, web)}); !ErrKindTaken.Is(err) {
		t.Errorf("an add-on adding kinds in the web module's namespace: %v", err)
	}
	// Nor a module's, though the module has no kinds yet.
	dns := withKinds(t, strings.NewReplacer("id: site-guard", "id: copycat", "name: guard.rule", "name: dns.zone", "prefix: grule", "prefix: cpz").Replace(kindsManifest))
	dns.ID = "copycat"
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, dns)}); !ErrKindTaken.Is(err) ||
		!strings.Contains(i18n.From(err).Message, "the dns module") {
		t.Errorf("an add-on adding kinds in the namespace of a module without kinds: %v", err)
	}

	// While it doesn't run, its kind's resources can't change; and while it
	// runs, it can't go, or drop the kind, while they exist.
	off := withKinds(t, kindsManifest)
	off.Enabled = false
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpUpdate, Kind: "core.addon", ID: addonID, Spec: spec(t, off)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"while off"}`)}); !ErrKindOff.Is(err) {
		t.Errorf("a rule while the add-on is off: %v", err)
	}
	if _, ok := e.kinds.Get("guard.rule"); !ok {
		t.Error("an add-on that is off still has its kind, so its resources stay readable")
	}
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpUpdate, Kind: "core.addon", ID: addonID, Spec: spec(t, withKinds(t, kindsManifest))}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "core.addon", ID: addonID}); !ErrKindRemove.Is(err) {
		t.Errorf("removing the add-on while a rule exists: %v", err)
	}
	dropped := withKinds(t, guardManifest)
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpUpdate, Kind: "core.addon", ID: addonID, Spec: spec(t, dropped)}); !ErrKindInUse.Is(err) {
		t.Errorf("a version without the kind while a rule exists: %v", err)
	}

	// Deleting the rule has the add-on undo it, and then the add-on can go,
	// with its kind.
	if cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "guard.rule", ID: ruleID}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("deleting the rule: %v %+v", err, cs)
	}
	waitFor(t, "the rule is gone", func() bool {
		_, err := e.store.Get(ctx, ruleID)
		return store.ErrNotFound.Is(err)
	})
	if _, err := e.machine.Backend().Files.ReadFile(ctx, file, 0); err == nil {
		t.Error("the rule's file is still there")
	}
	e.fake.mu.Lock()
	var undone bool
	for _, c := range e.fake.kindCalls {
		undone = undone || (c.what == "apply" && c.call.Resource.ID == ruleID && c.call.Resource.Deleted)
	}
	e.fake.mu.Unlock()
	if !undone {
		t.Error("the add-on wasn't asked to undo the rule")
	}
	// Nor while a rule it failed to undo is still being deleted, which only
	// it can finish.
	cs, err = e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"sticky"}`)})
	if err != nil {
		t.Fatal(err)
	}
	sticky := cs.Changes[0].ID
	e.fake.mu.Lock()
	e.fake.failDeletes = true
	e.fake.mu.Unlock()
	if cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "guard.rule", ID: sticky}); err != nil || cs.State != changeset.StateFailed {
		t.Fatalf("a delete the add-on can't undo = %v %+v", err, cs)
	}
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "core.addon", ID: addonID}); !ErrKindRemove.Is(err) {
		t.Errorf("removing the add-on while a rule is still being deleted: %v", err)
	}
	e.fake.mu.Lock()
	e.fake.failDeletes = false
	e.fake.mu.Unlock()
	if err := e.runner.Reconcile(ctx, sticky, nil); err != nil {
		t.Fatal(err)
	}
	// Deleting rules and the add-on in one change set works, rules first.
	cs, err = e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"last"}`)})
	if err != nil {
		t.Fatal(err)
	}
	last := cs.Changes[0].ID
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "core.addon", ID: addonID}, changeset.Change{Op: changeset.OpDelete, Kind: "guard.rule", ID: last}); !ErrKindRemove.Is(err) {
		t.Errorf("the add-on before its last rule: %v", err)
	}
	if cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "guard.rule", ID: last}, changeset.Change{Op: changeset.OpDelete, Kind: "core.addon", ID: addonID}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("removing the last rule and the add-on: %v %+v", err, cs)
	}
	waitFor(t, "the add-on is gone", func() bool {
		_, ok := e.kinds.Get("guard.rule")
		return !ok && !e.registry.Known("guard.rule.create.validate")
	})
}

// An add-on that doesn't run can still be removed, as safe mode is there
// for: the resources of its kinds go with it, those still being deleted
// included, without the add-on to undo what it did for them, which the
// preview says. Until it goes, they stay as they are.
func TestRemovingAnAddonThatDoesntRun(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, withKinds(t, kindsManifest))})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("installing: %v %+v", err, cs)
	}
	addonID := cs.Changes[0].ID
	rule := func(pattern string) store.ID {
		t.Helper()
		cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"` + pattern + `"}`)})
		if err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("a rule: %v %+v", err, cs)
		}
		return cs.Changes[0].ID
	}
	kept, stuck := rule("wp-admin"), rule("xmlrpc")
	e.fake.mu.Lock()
	e.fake.failDeletes = true
	e.fake.mu.Unlock()
	if cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "guard.rule", ID: stuck}); err != nil || cs.State != changeset.StateFailed {
		t.Fatalf("a delete the add-on can't undo = %v %+v", err, cs)
	}
	if err := e.runtime.EnterSafeMode(ctx, e.admin, "the site guard crashes"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, ok := e.runtime.Running("site-guard"); ok {
		t.Fatal("the add-on runs in safe mode")
	}
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "guard.rule", ID: kept}); !ErrKindOff.Is(err) {
		t.Errorf("deleting a rule while the add-on doesn't run: %v", err)
	}

	removal := changeset.Request{Actor: e.admin, DryRun: true, Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: "core.addon", ID: addonID}}}
	preview, err := e.engine.Submit(ctx, removal)
	if err != nil {
		t.Fatalf("previewing the removal: %v", err)
	}
	if len(preview.Changes) != 2 || preview.Changes[1].Op != changeset.OpDelete || preview.Changes[1].ID != kept ||
		preview.Changes[1].Source.Type != hooks.OwnerCore || preview.Changes[1].Source.Name != "addons" {
		t.Fatalf("the removal's changes = %s", mustJSON(preview.Changes))
	}
	var says bool
	for _, eff := range preview.Effects {
		says = says || (eff.Action == "keep" && eff.Target == string(kept) && strings.Contains(eff.Detail, "Site guard"))
	}
	if !says {
		t.Errorf("the preview doesn't say what stays: %s", mustJSON(preview.Effects))
	}
	removal.DryRun = false
	removed, err := e.engine.Submit(ctx, removal)
	if err != nil {
		t.Fatalf("removing the add-on: %v", err)
	}
	if _, err := e.queue.Wait(ctx, removed.Job); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the add-on and its rules are gone", func() bool {
		_, errAddon := e.store.Get(ctx, addonID)
		_, errKept := e.store.Get(ctx, kept)
		_, errStuck := e.store.Get(ctx, stuck)
		_, registered := e.kinds.Get("guard.rule")
		return store.ErrNotFound.Is(errAddon) && store.ErrNotFound.Is(errKept) && store.ErrNotFound.Is(errStuck) && !registered
	})
	e.fake.mu.Lock()
	for _, c := range e.fake.kindCalls {
		if c.call.Resource.ID == kept && c.call.Resource.Deleted {
			t.Errorf("the add-on that doesn't run was asked to %s the rule", c.what)
		}
	}
	e.fake.mu.Unlock()
	// The rules went with the add-on's kind, so the removal can't be
	// undone, and the refusal says why.
	if _, err := e.engine.Undo(ctx, changeset.UndoRequest{Actor: e.admin, ChangeSet: removed.ID}); !changeset.ErrUndoKindGone.Is(err) {
		t.Errorf("undoing the removal without the kind: %v", err)
	}
}

// The resources that went with an add-on's kinds can't be put back: an
// undo of the change set that removed them with the add-on is refused, and
// says why, rather than failing on a kind there is no longer. A rule
// removed on its own before comes back with an undo once the add-on is
// installed again, which brings the kind back.
func TestUndoingWhatWentWithAnAddonsKinds(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	install := func() store.ID {
		t.Helper()
		cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, withKinds(t, kindsManifest))})
		if err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("installing: %v %+v", err, cs)
		}
		return cs.Changes[0].ID
	}
	rule := func(pattern string) store.ID {
		t.Helper()
		cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"` + pattern + `"}`)})
		if err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("a rule: %v %+v", err, cs)
		}
		return cs.Changes[0].ID
	}
	addonID := install()
	alone := rule("wp-admin")
	removedAlone, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "guard.rule", ID: alone})
	if err != nil || removedAlone.State != changeset.StateApplied {
		t.Fatalf("removing a rule: %v %+v", err, removedAlone)
	}
	last := rule("xmlrpc")
	together, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "guard.rule", ID: last}, changeset.Change{Op: changeset.OpDelete, Kind: "core.addon", ID: addonID})
	if err != nil || together.State != changeset.StateApplied {
		t.Fatalf("removing the last rule and the add-on: %v %+v", err, together)
	}
	waitFor(t, "the kind is gone", func() bool {
		_, ok := e.kinds.Get("guard.rule")
		return !ok
	})
	for _, cs := range []*changeset.ChangeSet{together, removedAlone} {
		for _, dry := range []bool{true, false} {
			_, err := e.engine.Undo(ctx, changeset.UndoRequest{Actor: e.admin, ChangeSet: cs.ID, DryRun: dry})
			if !changeset.ErrUndoKindGone.Is(err) || !strings.Contains(i18n.From(err).Message, "guard.rule") {
				t.Errorf("undoing %s without the kind (dry run %v): %v", cs.Title, dry, err)
			}
		}
	}

	install()
	undo, err := e.engine.Undo(ctx, changeset.UndoRequest{Actor: e.admin, ChangeSet: removedAlone.ID})
	if err != nil {
		t.Fatalf("undoing the rule's removal with the add-on back: %v", err)
	}
	if _, err := e.queue.Wait(ctx, undo.Job); err != nil {
		t.Fatal(err)
	}
	if res, err := e.store.Get(ctx, alone); err != nil || !strings.Contains(string(res.Spec), "wp-admin") {
		t.Errorf("the rule removed on its own isn't back: %v", err)
	}
	// What went with the add-on stays gone: undoing its removal would put
	// the add-on back beside the one installed again.
	if _, err := e.engine.Undo(ctx, changeset.UndoRequest{Actor: e.admin, ChangeSet: together.ID}); !i18n.ErrAlreadyExists.Is(err) {
		t.Errorf("undoing the removal of the add-on and its last rule beside the add-on installed again: %v", err)
	}
	if _, err := e.store.Get(ctx, last); !store.ErrNotFound.Is(err) {
		t.Errorf("the rule removed with the add-on is back: %v", err)
	}
}

// A status the add-on reports that its kind's status schema doesn't allow
// fails the change, and the resource says why, rather than the panel
// keeping it.
func TestAddonKindStatusFollowsItsSchema(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	manifest := strings.Replace(kindsManifest, "watching: {type: string}", "watching: {type: integer}", 1)
	if cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, withKinds(t, manifest))}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("installing: %v %+v", err, cs)
	}
	cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"wp-admin"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "status schema doesn't allow") || !strings.Contains(cs.Error, "status.watching") {
		t.Fatalf("a status its schema refuses = %s %q", cs.State, cs.Error)
	}
	res, err := e.store.Get(ctx, cs.Changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	common, _ := res.CommonStatus()
	var own map[string]any
	json.Unmarshal(res.Status, &own)
	if common.Phase != store.PhaseFailed || common.Code != ErrKindStatus.Code || own["watching"] != nil {
		t.Errorf("the rule's status = %s", res.Status)
	}
}

// The kinds of installed add-ons are there as the panel starts, before the
// add-ons themselves are reconciled: registered with the store, with their
// hook points and the reconciler that asks the add-on, and their resources
// readable. An add-on being removed adds none.
func TestLoadKindsAsThePanelStarts(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, withKinds(t, kindsManifest))})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("installing: %v %+v", err, cs)
	}
	cs, err = e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"wp-admin"}`)})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("a rule: %v %+v", err, cs)
	}
	rule := cs.Changes[0].ID

	// The panel starts again: new registries over the same store.
	start := func() (*store.KindRegistry, *hooks.Registry, *reconcile.Registry) {
		kinds := store.NewKindRegistry()
		for _, k := range []store.Kind{siteKind, Addon, AccountAddon, recipes.CatalogKind} {
			if err := kinds.Register(k); err != nil {
				t.Fatal(err)
			}
		}
		reg, recs := hooks.NewRegistry(), reconcile.NewRegistry()
		rt := NewRuntime(Options{Registry: reg, Store: e.store, Kinds: kinds, Reconcilers: recs, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		rt.LoadKinds(ctx)
		return kinds, reg, recs
	}
	kinds, reg, recs := start()
	k, ok := kinds.Get("guard.rule")
	if !ok {
		t.Fatal("the kind isn't registered as the panel starts")
	}
	if _, schema := k.(store.SchemaKind); !schema || k.Info().Prefix != "grule" {
		t.Errorf("the kind registered = %+v", k.Info())
	}
	for _, p := range []hooks.Point{"guard.rule.create.validate", "guard.rule.update.plan", "guard.rule.purge.applied"} {
		if !reg.Known(p) {
			t.Errorf("%s isn't a hook point as the panel starts", p)
		}
	}
	if rec, ok := recs.For("guard.rule"); !ok || rec.Kind() != "guard.rule" {
		t.Error("nothing reconciles the kind as the panel starts")
	}
	res, err := e.store.Get(ctx, rule)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Validate(ctx, res, nil); err != nil {
		t.Errorf("the rule as the kind sees it: %v", err)
	}

	// An add-on on its way out adds nothing.
	addon, _, err := Addon.List(ctx, e.store, store.Query{Limit: 1})
	if err != nil || len(addon) != 1 {
		t.Fatalf("listing add-ons: %v %d", err, len(addon))
	}
	if err := e.store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Delete(ctx, addon[0].ID, 0)
	}); err != nil {
		t.Fatal(err)
	}
	if kinds, _, _ := start(); func() bool { _, ok := kinds.Get("guard.rule"); return ok }() {
		t.Error("the kind of an add-on being removed is registered")
	}
}

// An add-on installed before a check it doesn't pass, as one with two
// hooks of a level covering the same points was before the panel refused
// them, is checked again as the panel starts: its kinds aren't added, it
// doesn't start, and its status says why.
func TestAnInstalledAddonIsCheckedAgainAsThePanelStarts(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	old := withKinds(t, kindsManifest)
	old.Manifest = strings.Replace(kindsManifest, "  - {point: web.site.*.plan, kind: modify}\n",
		"  - {point: web.site.*.plan, kind: modify}\n  - {point: web.*.update.plan, kind: modify}\n", 1)
	if _, err := hooks.ParseAddonManifest([]byte(old.Manifest)); err == nil || !strings.Contains(err.Error(), "cover the same points") {
		t.Fatalf("the old manifest passes today's checks: %v", err)
	}
	id := store.NewID("addon")
	if err := e.store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: Addon.Name(), Scope: store.ServerScope()}, Spec: spec(t, old)})
	}); err != nil {
		t.Fatal(err)
	}
	kinds := store.NewKindRegistry()
	for _, k := range []store.Kind{siteKind, Addon, AccountAddon, recipes.CatalogKind} {
		if err := kinds.Register(k); err != nil {
			t.Fatal(err)
		}
	}
	rt := NewRuntime(Options{Registry: hooks.NewRegistry(), Store: e.store, Kinds: kinds, Reconcilers: reconcile.NewRegistry(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	rt.LoadKinds(ctx)
	if _, ok := kinds.Get("guard.rule"); ok {
		t.Error("the kind of an add-on that doesn't pass the checks was added")
	}
	e.runtime.Load(ctx)
	var common store.Status
	waitFor(t, "the add-on fails to start", func() bool {
		res, err := e.store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		common, _ = res.CommonStatus()
		return common.Phase == store.PhaseFailed
	})
	if common.Code != ErrManifest.Code || !strings.Contains(common.Message, "cover the same points") {
		t.Errorf("the add-on's status = %+v", common)
	}
	if _, ok := e.kinds.Get("guard.rule"); ok || e.registry.Known("guard.rule.create.validate") {
		t.Error("the add-on's kinds were added as it was reconciled")
	}
}

// A kind in the namespace of a module, as one installed before the module
// was there could be, isn't registered as the panel starts, so the module's
// kinds never meet it; its add-on's status says so.
func TestLoadKindsLeavesModulesTheirNamespaces(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	man := strings.NewReplacer("name: guard.rule", "name: dns.rule", "prefix: grule", "prefix: dnsr").Replace(kindsManifest)
	raw := spec(t, withKinds(t, man))
	if err := e.store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: store.NewID("addon"), Kind: Addon.Name(), Scope: store.ServerScope()}, Spec: raw})
	}); err != nil {
		t.Fatal(err)
	}
	kinds := store.NewKindRegistry()
	for _, k := range []store.Kind{siteKind, Addon, AccountAddon, recipes.CatalogKind} {
		if err := kinds.Register(k); err != nil {
			t.Fatal(err)
		}
	}
	rt := NewRuntime(Options{Registry: hooks.NewRegistry(), Store: e.store, Kinds: kinds, Reconcilers: reconcile.NewRegistry(), Modules: []string{"dns"}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	rt.LoadKinds(ctx)
	if _, ok := kinds.Get("dns.rule"); ok {
		t.Error("an add-on's kind took the dns module's namespace")
	}
	if problems := rt.declareKinds("site-guard", "", mustManifest(t, man)); len(problems) != 1 || !strings.Contains(problems[0], "the dns module keeps") {
		t.Errorf("what declaring it says = %v", problems)
	}
}

func mustManifest(t *testing.T, manifest string) *hooks.AddonManifest {
	t.Helper()
	man, err := hooks.ParseAddonManifest([]byte(manifest))
	if err != nil {
		t.Fatal(err)
	}
	return man
}

// A new version of an add-on brings a new definition of its kind: the
// store's registry holds the new one, whose schema decides from then on,
// and the kind keeps its hook points, its resources and its reconciler. A
// version that changes the kind's prefix is refused while resources of it
// exist.
func TestAddonKindsFollowTheirAddon(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, withKinds(t, kindsManifest))})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("installing: %v %+v", err, cs)
	}
	addonID := cs.Changes[0].ID
	before, _ := e.kinds.Get("guard.rule")
	cs, err = e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"wp-admin"}`)})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("a rule: %v %+v", err, cs)
	}
	rule := cs.Changes[0].ID
	severe := changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"xmlrpc","severity":"high"}`)}
	if _, err := e.submit(e.admin, severe); !errors.Is(err, i18n.ErrInvalid) {
		t.Fatalf("a field the first version's schema doesn't have: %v", err)
	}

	upgraded := strings.NewReplacer(
		"version: 0.3.0", "version: 0.4.0",
		"pattern: {type: string, minLength: 2, description: What to watch for}",
		"pattern: {type: string, minLength: 2, description: What to watch for}\n        severity: {type: string, enum: [low, high]}",
	).Replace(kindsManifest)
	next := withKinds(t, upgraded)
	next.Package.URL = "https://example.com/site-guard-0.4.0.tar.gz"
	if cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpUpdate, Kind: "core.addon", ID: addonID, Spec: spec(t, next)}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("upgrading: %v %+v", err, cs)
	}
	after, ok := e.kinds.Get("guard.rule")
	if !ok || after == before {
		t.Fatal("the upgrade didn't replace the kind's definition")
	}
	if !strings.Contains(string(after.(store.SchemaKind).SpecSchema()), "severity") {
		t.Errorf("the kind's schema after the upgrade = %s", after.(store.SchemaKind).SpecSchema())
	}
	if !e.registry.Known("guard.rule.purge.applied") {
		t.Error("the kind lost its hook points with the upgrade")
	}
	if cs, err := e.submit(e.admin, severe); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("a rule the new schema allows: %v %+v", err, cs)
	}
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"xmlrpc","severity":"extreme"}`)}); !errors.Is(err, i18n.ErrInvalid) {
		t.Errorf("a severity the new schema doesn't allow: %v", err)
	}
	if res, err := e.store.Get(ctx, rule); err != nil || after.Validate(ctx, res, nil) != nil {
		t.Errorf("the first rule under the new definition: %v", err)
	}

	moved := withKinds(t, strings.Replace(upgraded, "prefix: grule", "prefix: grl", 1))
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpUpdate, Kind: "core.addon", ID: addonID, Spec: spec(t, moved)}); !ErrKindInUse.Is(err) {
		t.Errorf("a version that changes the prefix while rules exist: %v", err)
	}
	if k, _ := e.kinds.Get("guard.rule"); k.Info().Prefix != "grule" {
		t.Errorf("the prefix after the refused version = %s", k.Info().Prefix)
	}
}

// An add-on's kind comes back whenever the add-on brings it back: installed
// again after it was removed, in a version that changes its prefix while it
// has no resources, and in a version after one that dropped it. Each time
// the add-on isn't degraded and the kind takes resources.
func TestAddonKindsComeBack(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	install := func(manifest string) store.ID {
		t.Helper()
		cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, withKinds(t, manifest))})
		if err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("installing: %v %+v", err, cs)
		}
		return cs.Changes[0].ID
	}
	update := func(id store.ID, manifest, version string) {
		t.Helper()
		next := withKinds(t, strings.Replace(manifest, "version: 0.3.0", "version: "+version, 1))
		next.Package.URL = "https://example.com/site-guard-" + version + ".tar.gz"
		if cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpUpdate, Kind: "core.addon", ID: id, Spec: spec(t, next)}); err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("updating to %s: %v %+v", version, err, cs)
		}
	}
	works := func(id store.ID, prefix string) {
		t.Helper()
		res, err := e.store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if st, _ := res.CommonStatus(); st.Phase == store.PhaseDegraded {
			t.Fatalf("the add-on is degraded: %s", st.Message)
		}
		k, ok := e.kinds.Get("guard.rule")
		if !ok || k.Info().Prefix != prefix {
			t.Fatalf("guard.rule isn't registered with prefix %s: %v", prefix, ok)
		}
		cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(), Spec: json.RawMessage(`{"pattern":"wp-admin"}`)})
		if err != nil || cs.State != changeset.StateApplied || cs.Changes[0].ID.Prefix() != prefix {
			t.Fatalf("a rule: %v %+v", err, cs)
		}
		rule := cs.Changes[0].ID
		if cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "guard.rule", ID: rule}); err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("deleting the rule: %v %+v", err, cs)
		}
		waitFor(t, "the rule is gone", func() bool {
			_, err := e.store.Get(ctx, rule)
			return store.ErrNotFound.Is(err)
		})
	}

	// Removed and installed again.
	id := install(kindsManifest)
	works(id, "grule")
	if cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpDelete, Kind: "core.addon", ID: id}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("removing: %v %+v", err, cs)
	}
	waitFor(t, "the add-on and its kind are gone", func() bool {
		_, err := e.store.Get(ctx, id)
		_, registered := e.kinds.Get("guard.rule")
		return store.ErrNotFound.Is(err) && !registered
	})
	id = install(kindsManifest)
	works(id, "grule")

	// A new prefix while no rule exists.
	moved := strings.Replace(kindsManifest, "prefix: grule", "prefix: grl", 1)
	update(id, moved, "0.4.0")
	works(id, "grl")

	// Dropped, then back.
	update(id, guardManifest, "0.5.0")
	if _, ok := e.kinds.Get("guard.rule"); ok {
		t.Fatal("a version without the kind still has it")
	}
	update(id, kindsManifest, "0.6.0")
	works(id, "grule")
}

// The kinds of an add-on are checked when it is installed against
// everything the store's registry would refuse later, so the add-on never
// installs only to sit degraded without them: a prefix the panel keeps for
// IDs that aren't resources, and operations or paths its own kinds would
// share.
func TestAddonKindsAreCheckedAsTheyWouldRegister(t *testing.T) {
	e := newEnv(t)
	second := func(name, prefix, plural string) string {
		return strings.Replace(kindsManifest, "routes:", "  - {name: "+name+", prefix: "+prefix+", scope: server, title: Thing, plural: "+plural+", description: A thing., schema: {type: object}}\nroutes:", 1)
	}
	for _, tc := range []struct {
		name, manifest, says string
	}{
		{"a prefix the panel keeps for jobs", strings.Replace(kindsManifest, "prefix: grule", "prefix: job", 1), "the prefix job_ for jobs"},
		{"a kind whose get is its other kind's history", second("guard.rule_history", "grhist", "rule-histories"), "its own guard.rule has an operation called getGuardRuleHistory"},
	} {
		if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, withKinds(t, tc.manifest))}); !ErrKindTaken.Is(err) ||
			!strings.Contains(i18n.From(err).Message, tc.says) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if _, ok := e.kinds.Get("guard.rule"); ok {
			t.Errorf("%s: guard.rule was registered", tc.name)
		}
	}
	// A schema that can't be compiled is refused, rather than the add-on
	// installing without its kind.
	broken := strings.Replace(kindsManifest, "pattern: {type: string, minLength: 2, description: What to watch for}", "pattern: {$ref: 'https://example.com/pattern.json'}", 1)
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, withKinds(t, broken))}); !ErrKindSchema.Is(err) {
		t.Errorf("a schema that reaches out: %v", err)
	}
	// The same checks pass the add-on as it is.
	if cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, withKinds(t, kindsManifest))}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("installing: %v %+v", err, cs)
	}
}

// secretsManifest is the site guard with rules that hold a token for an
// outside service, which the panel keeps as one of the rule's secrets.
var secretsManifest = strings.NewReplacer(
	"  read: [{kind: web.site, fields: [domains]}]", "  read: [{kind: web.site, fields: [domains]}, {kind: guard.rule}]\n  secrets: true",
	"        pattern: {type: string, minLength: 2, description: What to watch for}",
	"        pattern: {type: string, minLength: 2, description: What to watch for}\n"+
		"        token: {type: string, pattern: \"^tok-[a-z0-9]+$\", description: The outside service's token}\n"+
		"    secrets: [token]",
).Replace(kindsManifest)

// A kind's secret fields work as the panel's own kinds' sensitive fields
// do: values arrive in a change's secrets and are kept as the resource's
// secrets, the settings hold a reference, previews never show the value,
// and the panel checks it against the schema without repeating it. The
// add-on reads it through the gateway.
func TestAddonKindSecretFields(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "core.addon", Scope: store.ServerScope(), Spec: spec(t, withKinds(t, secretsManifest))}); err != nil {
		t.Fatal(err)
	}
	k, ok := e.kinds.Get("guard.rule")
	if !ok {
		t.Fatal("the kind isn't registered")
	}
	if got := store.SensitiveFields(k.Info()); len(got) != 1 || got[0] != "token" {
		t.Errorf("the sensitive fields = %v", got)
	}
	var doc struct {
		Properties map[string]map[string]any `json:"properties"`
	}
	json.Unmarshal(k.(store.SchemaKind).SpecSchema(), &doc)
	if tok := doc.Properties["token"]; tok["type"] != "string" || tok["pattern"] != nil || !strings.Contains(tok["description"].(string), "send its value in the change's secrets") {
		t.Errorf("the settings' schema says of the token %v", tok)
	}

	cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(),
		Spec: json.RawMessage(`{"pattern":"wp-admin"}`), Secrets: map[string]string{"token": "tok-abc123"}})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("a rule with a token: %v %+v", err, cs)
	}
	if strings.Contains(string(mustJSON(cs)), "tok-abc123") {
		t.Errorf("the change set shows the token: %s", mustJSON(cs))
	}
	rule, _ := e.store.Get(ctx, cs.Changes[0].ID)
	var settings struct {
		Token string `json:"token"`
	}
	json.Unmarshal(rule.Spec, &settings)
	owner, _, err := secrets.Ref(settings.Token).Parse()
	if err != nil || owner != rule.ID {
		t.Fatalf("the settings hold %q", settings.Token)
	}
	if v, err := e.secrets.Get(ctx, secrets.Ref(settings.Token)); err != nil || string(v) != "tok-abc123" {
		t.Errorf("the secret = %q, %v", v, err)
	}
	e.fake.mu.Lock()
	for _, c := range e.fake.kindCalls {
		if strings.Contains(string(c.call.Resource.Spec), "tok-abc123") {
			t.Error("the add-on was sent the token rather than its reference")
		}
	}
	e.fake.mu.Unlock()

	// A value in the settings themselves is refused, and so is one the
	// schema doesn't allow, without saying it again.
	if _, err := e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(),
		Spec: json.RawMessage(`{"pattern":"wp-login","token":"tok-plain"}`)}); !errors.Is(err, i18n.ErrInvalid) || !strings.Contains(string(mustJSON(i18n.From(err))), "spec.token") {
		t.Errorf("a token in the settings: %v", err)
	}
	_, err = e.submit(e.admin, changeset.Change{Op: changeset.OpCreate, Kind: "guard.rule", Scope: store.ServerScope(),
		Spec: json.RawMessage(`{"pattern":"wp-login"}`), Secrets: map[string]string{"token": "Not-A-Token"}})
	if said := string(mustJSON(i18n.From(err))); !errors.Is(err, i18n.ErrInvalid) || !strings.Contains(said, "secrets.token") || strings.Contains(said, "Not-A-Token") {
		t.Errorf("a token the schema refuses: %v %s", err, said)
	}

	// The add-on reads the token of a rule it may see through the gateway;
	// one that may only see some fields of rules reads only what they hold.
	token, _ := os.ReadFile(filepath.Join(e.dir, "tokens", "site-guard.token"))
	g := &Gateway{Runtime: e.runtime, API: http.NotFoundHandler(), Store: e.store, Secrets: e.secrets}
	req, _ := http.NewRequest("GET", "/secrets/"+settings.Token, nil)
	req.Header.Set("Authorization", "Bearer "+string(token))
	rec := newRecorder()
	g.ServeHTTP(rec, req)
	if rec.status != http.StatusOK || !strings.Contains(rec.body.String(), `"value":"tok-abc123"`) {
		t.Errorf("the add-on reading the token = %d %s", rec.status, rec.body.String())
	}
	for fields, holds := range map[string]bool{"pattern": false, "token": true} {
		grants := NewGrants(hooks.Permissions{Read: []hooks.DataScope{{Kind: "guard.rule", Fields: []string{fields}}}, Secrets: true}, store.ServerScope()).WithKinds(e.kinds)
		if got := grants.holdsSecret(rule, secrets.Ref(settings.Token), []string{fields}); got != holds {
			t.Errorf("an add-on that may see %s reads the token: %v", fields, got)
		}
	}

	// The token isn't required, so clearing it leaves the rule without one,
	// although its schema allows no empty token.
	if cs, err := e.submit(e.admin, changeset.Change{Op: changeset.OpUpdate, Kind: "guard.rule", ID: rule.ID, Scope: store.ServerScope(),
		Spec: rule.Spec, Secrets: map[string]string{"token": ""}}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("clearing the token: %v %+v", err, cs)
	}
	cleared, _ := e.store.Get(ctx, rule.ID)
	if string(cleared.Spec) != `{"pattern":"wp-admin","token":""}` {
		t.Errorf("the settings once the token is cleared: %s", cleared.Spec)
	}
}
