package backups

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/vilanobeachflorida/racksail/internal/api/httpapi"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// apiServer serves the module's operations to an actor, as the panel
// would once it signed them in.
func (te *testEnv) apiServer(t *testing.T, actor *auth.Actor) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	a := humago.New(mux, httpapi.Config("test", "1.0.0"))
	te.m.RegisterAPI(a, te.Services)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(auth.WithActor(r.Context(), actor)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// call sends a request and decodes the answer into out when it worked.
func call(t *testing.T, method, u string, body io.Reader, out any) int {
	t.Helper()
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, u, err, data)
		}
	}
	if resp.StatusCode >= 300 {
		t.Logf("%s %s = %d %s", method, u, resp.StatusCode, data)
	}
	return resp.StatusCode
}

// pointIDs lists the restore points of a resource someone sees.
func pointIDs(t *testing.T, srv *httptest.Server, resource store.ID) []string {
	t.Helper()
	var out PointsOutput
	if code := call(t, http.MethodGet, srv.URL+"/api/v1/backups/points?resource="+url.QueryEscape(string(resource)), nil, &out.Body); code != http.StatusOK {
		t.Fatalf("listing the points of %s = %d", resource, code)
	}
	var ids []string
	for _, p := range out.Body.Points {
		ids = append(ids, p.ID)
	}
	return ids
}

// A point of the server's that holds an account's resource, as a change
// across accounts takes one, holds other accounts' resources too: listing
// the restore points of the account's resource shows it to the server's
// people, and not to the account's.
func TestResourcePointsStayInTheirScope(t *testing.T) {
	te := newEnv(t)
	scope, _ := te.account(t)
	other, _ := te.account(t)
	mine := te.site(t, scope, "mine", map[string]string{"index.html": "mine"})
	theirs := te.site(t, other, "theirs", map[string]string{"index.html": "theirs"})
	now := te.clock()
	across := Point{ID: "change:chg_01acrossaccounts", Source: SourceChange, Time: now, Scope: store.ServerScope(), Reason: "Before Delete sites",
		Resources: []PointResource{
			{ID: mine, Kind: siteKind.Name(), Title: "mine", Paths: []string{"/srv/racksail/accounts/a/sites/mine"}},
			{ID: theirs, Kind: siteKind.Name(), Title: "theirs", Paths: []string{"/srv/racksail/accounts/b/sites/theirs"}},
		}}
	own := Point{ID: "change:chg_01ownaccount", Source: SourceChange, Time: now, Scope: scope, Reason: "Before Update mine",
		Resources: []PointResource{{ID: mine, Kind: siteKind.Name(), Title: "mine", Paths: []string{"/srv/racksail/accounts/a/sites/mine"}}}}
	if err := te.m.records().PutPoints(ctx, []Point{across, own}); err != nil {
		t.Fatal(err)
	}
	if got := pointIDs(t, te.apiServer(t, owner(scope)), mine); !slices.Equal(got, []string{own.ID}) {
		t.Errorf("the account's people see %v of their site", got)
	}
	got := pointIDs(t, te.apiServer(t, te.Admin), mine)
	if !slices.Contains(got, across.ID) || !slices.Contains(got, own.ID) {
		t.Errorf("the server's people see %v of the site", got)
	}
}
