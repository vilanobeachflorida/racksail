package hooksapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// ask sends a request for one of the add-on's routes or screens, with a
// session cookie, or a token as "Bearer <token>".
func ask(h http.Handler, method, path, who string) *httptest.ResponseRecorder {
	var req *http.Request
	if method == http.MethodGet {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer, ok := strings.CutPrefix(who, "Bearer "); ok {
		req.Header.Set("Authorization", "Bearer "+bearer)
	} else {
		req.Header.Set("Cookie", who)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// asked is who the add-on was told asks for its route.
type asked struct {
	Type             string   `json:"type"`
	ID               string   `json:"id"`
	User             string   `json:"user"`
	Impersonator     string   `json:"impersonator"`
	ImpersonatorName string   `json:"impersonatorName"`
	Permissions      []string `json:"permissions"`
}

func scanAsker(t *testing.T, rec *httptest.ResponseRecorder) asked {
	t.Helper()
	var out struct{ Actor string }
	var who asked
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || json.Unmarshal([]byte(out.Actor), &who) != nil {
		t.Fatalf("the add-on's answer = %s", rec.Body)
	}
	return who
}

const scanPath = "/api/v1/addons/site-guard/sites/site_1/scan"

// A token narrowed to some permissions or accounts uses a server's add-on
// only when its narrowing lets it use add-ons, since what the add-on's
// routes do is the add-on's to say: otherwise its routes, its screens and
// its entries are nowhere to be found. One it lets through reaches the
// add-on with what it was narrowed to, which the add-on holds it to.
func TestNarrowedTokensUseAddonsOnlyWhenTheyMay(t *testing.T) {
	ada := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "ada", Source: auth.SourceUI, SessionID: "sess_ada",
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: store.ServerScope()}}}
	acct := store.NewID("acct")
	token := func(name string, limit []string, accounts ...store.ID) *auth.Actor {
		g := auth.Grant{Role: auth.RoleCollaborator, Scope: store.ServerScope(), Limit: limit}
		if len(accounts) > 0 {
			g.Scope = store.AccountScope(accounts[0])
		}
		return &auth.Actor{Type: auth.ActorToken, ID: store.NewID("tok"), Name: name, User: ada.ID, UserName: "ada", Source: auth.SourceAPI,
			Grants: []auth.Grant{g}, Limit: limit, Accounts: accounts}
	}
	tokens := map[string]*auth.Actor{
		"rst_whole":   token("everything", nil),
		"rst_look":    token("only look", []string{"*.read"}),
		"rst_records": token("dns-reader", []string{"dns.record.read"}, acct),
		"rst_account": token("one account", nil, acct),
		"rst_addons":  token("guard scans", []string{"dns.*", string(auth.PermAddonUse)}),
		"rst_pattern": token("add-ons", []string{"core.addon.*"}),
	}
	dir := &people{off: map[store.ID]bool{}, ended: map[string]bool{}}
	h, _ := withAddon(t, signedIn{actor: ada, tokens: tokens}, dir)

	for bearer, may := range map[string]bool{"rst_whole": true, "rst_look": false, "rst_records": false, "rst_account": false, "rst_addons": true, "rst_pattern": true} {
		who := "Bearer " + bearer
		rec := ask(h, http.MethodPost, scanPath, who)
		if may != (rec.Code == http.StatusOK) || (!may && rec.Code != http.StatusNotFound) {
			t.Errorf("%s scanning a site = %d %s", bearer, rec.Code, rec.Body)
			continue
		}
		if rec := ask(h, http.MethodGet, "/api/v1/addons/site-guard/ui/overview.html", who); may != (rec.Code == http.StatusSeeOther) {
			t.Errorf("%s opening the screen = %d %s", bearer, rec.Code, rec.Body)
		}
		entries := ask(h, http.MethodGet, "/api/v1/addons/entries", who)
		if entries.Code != http.StatusOK || may != strings.Contains(entries.Body.String(), `"addon":"site-guard"`) {
			t.Errorf("%s's entries = %d %s", bearer, entries.Code, entries.Body)
		}
		if !may {
			continue
		}
		got := scanAsker(t, rec)
		if got.Type != "token" || got.ID != string(tokens[bearer].ID) || got.User != string(ada.ID) || !slices.Equal(got.Permissions, tokens[bearer].Limit) {
			t.Errorf("the add-on was told %s asks as %+v", bearer, got)
		}
	}

	// A frame opened with a token is told the same, and closes once the
	// token may no longer use the add-on.
	frame := openScreen(t, h, "/api/v1/addons/site-guard/ui/overview.html", "Bearer rst_addons")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, frame, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"permissions":["dns.*","core.addon.use"]`) {
		t.Errorf("the frame of a narrowed token = %d %s", rec.Code, rec.Body)
	}
}

// Someone viewing the panel as a person uses the add-on as them, and the
// add-on is told who is viewing, as the audit log is.
func TestAddonsKnowWhoViewsAsSomeone(t *testing.T) {
	ada := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "ada", Source: auth.SourceUI, SessionID: "sess_ada",
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: store.ServerScope()}}}
	root := store.NewID("user")
	viewing := ada.Clone()
	viewing.SessionID, viewing.Impersonator, viewing.ImpersonatorName = "sess_view", root, "root"
	dir := &people{off: map[store.ID]bool{}, ended: map[string]bool{}}
	h, _ := withAddon(t, signedIn{actor: ada, sessions: map[string]*auth.Actor{"racksail_session=view": viewing}}, dir)

	rec := ask(h, http.MethodPost, scanPath, "racksail_session=view")
	if rec.Code != http.StatusOK {
		t.Fatalf("scanning a site while viewing as ada = %d %s", rec.Code, rec.Body)
	}
	if got := scanAsker(t, rec); got.ID != string(ada.ID) || got.Impersonator != string(root) || got.ImpersonatorName != "root" || got.Permissions != nil {
		t.Errorf("the add-on was told %+v", got)
	}
	rec = ask(h, http.MethodPost, scanPath, adaSession)
	if got := scanAsker(t, rec); rec.Code != http.StatusOK || got.ID != string(ada.ID) || got.Impersonator != "" {
		t.Errorf("ada herself = %d %+v", rec.Code, got)
	}
}

// Someone who must choose a new password or set up a second step does
// nothing else in the panel until they have, its add-ons included.
func TestAddonsWaitForWhatSomeoneMustDoFirst(t *testing.T) {
	ada := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "ada", Source: auth.SourceUI, SessionID: "sess_ada",
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: store.ServerScope()}}}
	pending := func(what string) *auth.Actor {
		a := ada.Clone()
		a.SessionID, a.Pending = "sess_"+what, what
		return a
	}
	dir := &people{off: map[store.ID]bool{}, ended: map[string]bool{}}
	h, _ := withAddon(t, signedIn{actor: ada, sessions: map[string]*auth.Actor{
		"racksail_session=two-factor": pending("two-factor"),
		"racksail_session=password":   pending("password"),
	}}, dir)

	for cookie, code := range map[string]string{"racksail_session=two-factor": "auth.two_factor_required", "racksail_session=password": "auth.password_change_required"} {
		for _, rec := range []*httptest.ResponseRecorder{
			ask(h, http.MethodPost, scanPath, cookie),
			ask(h, http.MethodGet, "/api/v1/addons/site-guard/ui/overview.html", cookie),
			ask(h, http.MethodGet, "/api/v1/addons/entries", cookie),
		} {
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"code":"`+code+`"`) {
				t.Errorf("%s = %d %s", cookie, rec.Code, rec.Body)
			}
		}
	}
	if rec := ask(h, http.MethodPost, scanPath, adaSession); rec.Code != http.StatusOK {
		t.Errorf("ada with nothing to do first = %d %s", rec.Code, rec.Body)
	}
}
