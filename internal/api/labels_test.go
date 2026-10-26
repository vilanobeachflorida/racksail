package api

import (
	"net/http"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The changes the API's operations take in their body come from outside
// the panel's own code, so the labels Racksail sets itself stay out of
// their reach, the way the core's hooks keep them: creating a resource
// with one, or changing or dropping one, is refused, and an edit that
// sends them back as they are goes through.
func TestTheAPIKeepsReservedLabels(t *testing.T) {
	s := newStack(t, RateLimit{})
	for _, h := range hooks.ReservedLabelHooks() {
		if err := s.hooks.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	scope := map[string]any{"level": "account", "id": s.account}
	site := store.NewID("tsite")
	owner := map[string]string{store.ReservedLabelPrefix + "owner": string(store.NewID("app"))}
	create := map[string]any{"scope": scope, "labels": owner, "spec": map[string]any{"domains": []string{"owned.example.com"}, "content": "x"}}
	resp := s.call("admin", "POST", "/api/v1/test/sites?dryRun=true", create, nil)
	if resp.StatusCode != http.StatusForbidden || s.problem(resp) != hooks.ErrDenied.Code {
		t.Fatalf("a create with a reserved label = %d %s", resp.StatusCode, bodyOf(resp))
	}
	batch := map[string]any{"changes": []map[string]any{{
		"op": "create", "kind": "test.site", "id": site, "scope": scope, "labels": owner,
		"spec": map[string]any{"domains": []string{"owned.example.com"}, "content": "x"},
	}}}
	if resp := s.call("admin", "POST", "/api/v1/changesets?dryRun=true", batch, nil); resp.StatusCode != http.StatusForbidden || s.problem(resp) != hooks.ErrDenied.Code {
		t.Fatalf("several changes with a reserved label = %d %s", resp.StatusCode, bodyOf(resp))
	}

	// What the panel's own code makes carries them, and people's edits
	// keep them.
	ctx := t.Context()
	cs, err := s.server.services().Pipeline.Submit(ctx, changeset.Request{Actor: s.actors["admin"], Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: "test.site", ID: site, Scope: store.AccountScope(s.account), Labels: owner,
		Spec: []byte(`{"domains":["owned.example.com"],"content":"x"}`),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if final := s.finish("admin", cs); final.State != changeset.StateApplied {
		t.Fatalf("the panel's own create = %s %s", final.State, final.Error)
	}
	kept := map[string]string{store.ReservedLabelPrefix + "owner": owner[store.ReservedLabelPrefix+"owner"], "team": "web"}
	path := "/api/v1/test/sites/" + string(site)
	update := map[string]any{"labels": kept, "spec": map[string]any{"domains": []string{"owned.example.com"}, "content": "y"}}
	var edited changeset.ChangeSet
	if resp := s.call("admin", "PUT", path, update, &edited); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("an edit keeping the reserved labels = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if final := s.finish("admin", &edited); final.State != changeset.StateApplied {
		t.Fatalf("the edit = %s %s", final.State, final.Error)
	}
	for name, labels := range map[string]map[string]string{
		"dropping one":  {"team": "web"},
		"changing one":  {store.ReservedLabelPrefix + "owner": string(store.NewID("app")), "team": "web"},
		"adding a kind": {store.ReservedLabelPrefix + "owner": owner[store.ReservedLabelPrefix+"owner"], store.ReservedLabelPrefix + "recipe": "shop"},
	} {
		body := map[string]any{"labels": labels, "spec": map[string]any{"domains": []string{"owned.example.com"}, "content": "z"}}
		if resp := s.call("admin", "PUT", path+"?dryRun=true", body, nil); resp.StatusCode != http.StatusForbidden || s.problem(resp) != hooks.ErrDenied.Code {
			t.Errorf("%s = %d %s", name, resp.StatusCode, bodyOf(resp))
		}
	}
}
