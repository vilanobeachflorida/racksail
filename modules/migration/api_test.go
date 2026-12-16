package migration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/vilanobeachflorida/racksail/internal/api/httpapi"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func (f *flow) server(t *testing.T, actor *auth.Actor) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	a := humago.New(mux, httpapi.Config("test", "1.0.0"))
	f.m.RegisterAPI(a, f.Services)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(auth.WithActor(r.Context(), actor)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func call(t *testing.T, method, url string, body any, out any) int {
	t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, url, err, data)
		}
	}
	if resp.StatusCode >= 300 {
		t.Logf("%s %s: %d %s", method, url, resp.StatusCode, data)
	}
	return resp.StatusCode
}

// waitFor waits until a migration's status is as ok says, as the hook that
// records an applied import leaves it a moment after the change set.
func waitFor(t *testing.T, f *flow, id store.ID, ok func(MigrationStatus) bool) *store.Object[MigrationSpec, MigrationStatus] {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		mig := f.get(t, id)
		if ok(mig.Status) {
			return mig
		}
		if time.Now().After(deadline) {
			t.Fatalf("the migration's status stayed %+v", mig.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The module's operations: the sources, a server's host keys, and imports
// previewed, then made, through the API as the screens make them, one
// applied from its preview and one at once.
func TestAPI(t *testing.T) {
	f := newFlow(t, "192.0.2.130")
	srv := f.server(t, f.Admin)
	base := srv.URL + "/api/v1/migration"

	var sources struct {
		Sources []SourceInfo `json:"sources"`
	}
	if code := call(t, http.MethodGet, base+"/sources", nil, &sources); code != http.StatusOK || len(sources.Sources) < 2 {
		t.Fatalf("sources = %d %+v", code, sources)
	}
	var keys struct {
		Address string `json:"address"`
		Keys    []struct {
			Fingerprint string `json:"fingerprint"`
		} `json:"keys"`
	}
	if code := call(t, http.MethodPost, base+"/host-keys", map[string]any{"host": f.src.Addr.String()}, &keys); code != http.StatusOK ||
		len(keys.Keys) != 1 || keys.Keys[0].Fingerprint != f.src.Fingerprint {
		t.Fatalf("host keys = %d %+v", code, keys)
	}
	if code := call(t, http.MethodPost, base+"/host-keys", map[string]any{"host": "127.0.0.1"}, nil); code < 400 {
		t.Errorf("looking up this server's own host keys = %d", code)
	}

	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	// Importing before anything is copied is refused.
	if code := call(t, http.MethodPost, base+"/migrations/"+string(id)+"/import?dryRun=true", map[string]any{}, nil); code != http.StatusConflict {
		t.Errorf("an import before the copy = %d", code)
	}
	f.act(t, id, ActionSync, nil)
	var preview changeset.ChangeSet
	if code := call(t, http.MethodPost, base+"/migrations/"+string(id)+"/import?dryRun=true", map[string]any{"accounts": []string{"bluebird"}}, &preview); code != http.StatusOK {
		t.Fatalf("the import's preview = %d", code)
	}
	accounts := 0
	for _, c := range preview.Changes {
		if c.Kind == "core.account" {
			accounts++
		}
	}
	if accounts != 1 {
		t.Errorf("the preview makes %d accounts: %+v", accounts, preview.Changes)
	}
	if mig := f.get(t, id); len(mig.Status.Imports) != 0 || len(mig.Status.Pending) != 1 || mig.Status.Pending[0].ChangeSet != preview.ID {
		t.Fatalf("after the preview: imports %+v, pending %+v", mig.Status.Imports, mig.Status.Pending)
	}
	// A second preview of the same account goes once the first is applied.
	var second changeset.ChangeSet
	if code := call(t, http.MethodPost, base+"/migrations/"+string(id)+"/import?dryRun=true", map[string]any{"accounts": []string{"bluebird"}}, &second); code != http.StatusOK {
		t.Fatalf("the second preview = %d", code)
	}

	// The preview applied by its ID, as the changes screen applies one,
	// becomes the import, and its data is put in place.
	ctx := context.Background()
	applied, err := f.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: f.Admin, ChangeSet: preview.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Queue.Wait(ctx, applied.Job); err != nil {
		t.Fatal(err)
	}
	// The import is recorded before the job that puts its data in place is
	// queued, so it is the data's arrival that is waited for.
	waitFor(t, f, id, func(st MigrationStatus) bool { return len(st.Imports) == 1 && st.Imports[0].State != "loading" })
	f.Settle(t)
	mig := f.get(t, id)
	if rec := mig.Status.Imports[0]; rec.ChangeSet != preview.ID || rec.State != "loaded" || rec.Accounts["bluebird"] == "" || len(mig.Status.Pending) != 0 {
		t.Fatalf("imports %+v, pending %+v", mig.Status.Imports, mig.Status.Pending)
	}
	if _, err := f.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: f.Admin, ChangeSet: second.ID}); err == nil {
		t.Error("a second preview of an imported account was applied")
	}

	var cs changeset.ChangeSet
	if code := call(t, http.MethodPost, base+"/migrations/"+string(id)+"/import", map[string]any{"accounts": []string{"acme"}}, &cs); code != http.StatusAccepted {
		t.Fatalf("the import = %d", code)
	}
	f.Settle(t)
	mig = f.get(t, id)
	if len(mig.Status.Imports) != 2 || mig.Status.Imports[1].ChangeSet != cs.ID || mig.Status.Imports[1].State != "loaded" || len(mig.Status.Pending) != 0 {
		t.Fatalf("imports %+v, pending %+v", mig.Status.Imports, mig.Status.Pending)
	}
	// What was imported isn't imported twice.
	var again changeset.ChangeSet
	call(t, http.MethodPost, base+"/migrations/"+string(id)+"/import?dryRun=true", map[string]any{}, &again)
	for _, c := range again.Changes {
		if c.Kind == "core.account" && !strings.Contains(string(c.After), `"olduser"`) {
			t.Errorf("an imported account would be imported again: %s", c.After)
		}
	}

	// Someone without grants on the server sees none of it.
	nobody := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "nobody"}
	other := f.server(t, nobody)
	if code := call(t, http.MethodGet, other.URL+"/api/v1/migration/sources", nil, nil); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Errorf("sources for someone without grants = %d", code)
	}
}
