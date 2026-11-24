package recipes

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

type adoptSpec struct {
	Ref        string   `json:"ref"`
	Extensions []string `json:"extensions,omitempty"`
	Uses       string   `json:"uses,omitempty"`
}

// adoptEnv is an engine over a store of runtimes, whose refs are unique on
// the whole server, tools, whose refs are unique within each account, both
// taken over by the installs that would make them, and domains, which
// installs never take over.
func adoptEnv(t *testing.T) (*Engine, store.Store) {
	t.Helper()
	kinds := store.NewKindRegistry()
	define := func(name, prefix string, ix store.Index) store.Kind {
		return store.Define[adoptSpec, store.Status](store.KindInfo{
			Name: name, Prefix: prefix, Scope: store.ScopeAccount, Title: name, Plural: prefix + "s", Description: "A test resource.",
			Indexes: []store.Index{ix},
		})
	}
	for _, k := range []store.Kind{
		define("test.runtime", "rt", store.Index{Name: "ref", Path: "ref", Unique: true, Adopt: true}),
		define("test.tool", "tool", store.Index{Name: "ref", Path: "ref", Unique: true, PerScope: true, Adopt: true}),
		define("test.domain", "dom", store.Index{Name: "ref", Path: "ref", Unique: true}),
		InstallationKind, ServerInstallationKind,
	} {
		if err := kinds.Register(k); err != nil {
			t.Fatal(err)
		}
	}
	st := store.NewMemory(kinds)
	return NewEngine(EngineOptions{Store: st, Kinds: kinds}), st
}

func put(t *testing.T, st store.Store, kind string, scope store.Scope, spec string, labels map[string]string) *store.Resource {
	t.Helper()
	r := &store.Resource{Meta: store.Meta{Kind: kind, Scope: scope, Labels: labels}, Spec: json.RawMessage(spec)}
	if err := st.Write(context.Background(), store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(context.Background(), r) }); err != nil {
		t.Fatal(err)
	}
	return r
}

func create(kind string, scope store.Scope, spec string) changeset.Change {
	return changeset.Change{Op: changeset.OpCreate, Kind: kind, ID: store.NewID(map[string]string{"test.runtime": "rt", "test.tool": "tool", "test.domain": "dom"}[kind]),
		Scope: scope, Spec: json.RawMessage(spec), Labels: map[string]string{}}
}

// An install takes over the resource that holds the unique value its
// recipe's resource would, where the kind's index says so: the create
// becomes an update of it at the revision it has, which keeps what the
// recipe doesn't set, and what refers to the new resource refers to it.
func TestAdoptTakesOverWhatStandsForAResource(t *testing.T) {
	ctx := context.Background()
	e, st := adoptEnv(t)
	acct := store.AccountScope(store.NewID("acct"))
	php := put(t, st, "test.runtime", acct, `{"ref":"php/8.4","extensions":["redis"]}`, nil)
	changes := []changeset.Change{
		create("test.runtime", acct, `{"ref":"php/8.4"}`),
		create("test.domain", acct, `{"ref":"shop.example.com"}`),
	}
	planned := changes[0].ID
	changes[1].Spec = json.RawMessage(`{"ref":"shop.example.com","uses":"` + string(planned) + `"}`)
	if err := e.adopt(ctx, changes); err != nil {
		t.Fatal(err)
	}
	ch := changes[0]
	if ch.Op != changeset.OpUpdate || ch.ID != php.ID || ch.Revision != php.Revision || ch.Scope != (store.Scope{}) {
		t.Fatalf("the runtime's change is %s of %s at revision %d", ch.Op, ch.ID, ch.Revision)
	}
	var spec adoptSpec
	if err := json.Unmarshal(ch.Spec, &spec); err != nil || spec.Ref != "php/8.4" || !slices.Equal(spec.Extensions, []string{"redis"}) {
		t.Errorf("the runtime taken over would have %s: %v", ch.Spec, err)
	}
	if err := json.Unmarshal(changes[1].Spec, &spec); err != nil || spec.Uses != string(php.ID) {
		t.Errorf("the domain uses %s, not the runtime taken over", spec.Uses)
	}
	if changes[1].Op != changeset.OpCreate {
		t.Errorf("a domain, whose kind isn't taken over, is %s", changes[1].Op)
	}

	// The update is guarded by the revision it read, so a second install
	// that took the runtime over at the same time can't write it.
	php.Spec = json.RawMessage(`{"ref":"php/8.4","extensions":["redis","apcu"]}`)
	if err := st.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Update(ctx, php) }); err != nil {
		t.Fatal(err)
	}
	stale := &store.Resource{Meta: store.Meta{ID: ch.ID, Kind: ch.Kind, Scope: acct, Revision: ch.Revision}, Spec: ch.Spec}
	if err := st.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Update(ctx, stale) }); !store.ErrConflict.Is(err) {
		t.Errorf("writing the runtime at the revision it was taken over at, after it changed: %v", err)
	}
}

// What an install doesn't take over: a resource an installation that is
// still there holds, one of another account, and, for a value unique
// within each account, another account's alone.
func TestAdoptLeavesWhatIsntFree(t *testing.T) {
	ctx := context.Background()
	e, st := adoptEnv(t)
	acct, other := store.AccountScope(store.NewID("acct")), store.AccountScope(store.NewID("acct"))
	inst := put(t, st, InstallationKind.Name(), acct, `{"source":"module","item":"php-8-3","itemKind":"runtime","name":"PHP 8.3","version":"8.3",`+
		`"license":"PHP-3.01","licenseClass":"open-source","recipeSha256":"","recipe":"","resources":[]}`, nil)
	put(t, st, "test.runtime", acct, `{"ref":"php/8.3"}`, map[string]string{"racksail.com/installation": string(inst.ID)})
	gone := put(t, st, "test.runtime", acct, `{"ref":"php/8.2"}`, map[string]string{"racksail.com/installation": string(store.NewID("inst"))})
	put(t, st, "test.runtime", other, `{"ref":"node/24"}`, nil)
	put(t, st, "test.tool", other, `{"ref":"composer"}`, nil)
	mine := put(t, st, "test.tool", acct, `{"ref":"wp-cli"}`, nil)
	put(t, st, "test.tool", other, `{"ref":"wp-cli"}`, nil)
	put(t, st, "test.domain", acct, `{"ref":"shop.example.com"}`, nil)

	changes := []changeset.Change{
		create("test.runtime", acct, `{"ref":"php/8.3"}`),
		create("test.runtime", acct, `{"ref":"php/8.2"}`),
		create("test.runtime", acct, `{"ref":"node/24"}`),
		create("test.tool", acct, `{"ref":"composer"}`),
		create("test.tool", acct, `{"ref":"wp-cli"}`),
		create("test.domain", acct, `{"ref":"shop.example.com"}`),
	}
	if err := e.adopt(ctx, changes); err != nil {
		t.Fatal(err)
	}
	for i, want := range []store.ID{"", gone.ID, "", "", mine.ID, ""} {
		ch := changes[i]
		switch {
		case want == "" && ch.Op != changeset.OpCreate:
			t.Errorf("%s %s is taken over: %s of %s", ch.Kind, ch.Spec, ch.Op, ch.ID)
		case want != "" && (ch.Op != changeset.OpUpdate || ch.ID != want):
			t.Errorf("%s %s is %s of %s, not an update of %s", ch.Kind, ch.Spec, ch.Op, ch.ID, want)
		}
	}
}
