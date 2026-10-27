package migration

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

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

// The module's operations: the sources, a server's host keys, and an
// import previewed, then made, through the API as the screens make them.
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
	if mig := f.get(t, id); len(mig.Status.Imports) != 0 {
		t.Error("a preview recorded an import")
	}
	var cs changeset.ChangeSet
	if code := call(t, http.MethodPost, base+"/migrations/"+string(id)+"/import", map[string]any{"accounts": []string{"bluebird"}}, &cs); code != http.StatusAccepted {
		t.Fatalf("the import = %d", code)
	}
	f.Settle(t)
	mig := f.get(t, id)
	if len(mig.Status.Imports) != 1 || mig.Status.Imports[0].ChangeSet != cs.ID || mig.Status.Imports[0].State != "loaded" {
		t.Fatalf("imports = %+v", mig.Status.Imports)
	}
	// What was imported isn't imported twice.
	var again changeset.ChangeSet
	call(t, http.MethodPost, base+"/migrations/"+string(id)+"/import?dryRun=true", map[string]any{}, &again)
	for _, c := range again.Changes {
		if c.Kind == "core.account" && c.ID == mig.Status.Imports[0].Accounts["bluebird"] {
			t.Error("bluebird would be imported again")
		}
	}

	// Someone without grants on the server sees none of it.
	nobody := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "nobody"}
	other := f.server(t, nobody)
	if code := call(t, http.MethodGet, other.URL+"/api/v1/migration/sources", nil, nil); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Errorf("sources for someone without grants = %d", code)
	}
}
