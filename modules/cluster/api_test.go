package cluster

import (
	"bufio"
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

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api/httpapi"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// apiEnv is a panel with the module on and its operations served to an
// actor.
func apiEnv(t *testing.T) (*modulestest.Env, *Module) {
	t.Helper()
	m := testModule()
	e := modulestest.New(t, modulestest.Options{}, withStandIns([]modules.Module{modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())), modulestest.StandIn("dns"), m})...)
	e.TurnOn(t, "network")
	e.TurnOn(t, "cluster")
	return e, m
}

func serve(t *testing.T, e *modulestest.Env, m *Module, actor *auth.Actor) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	a := humago.New(mux, httpapi.Config("test", "1.0.0"))
	m.RegisterAPI(a, e.Services)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(auth.WithActor(r.Context(), actor)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// post sends a JSON body and decodes the answer when it succeeds.
func post(t *testing.T, url string, body, out any) int {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 300 && out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s: %v: %s", url, err, data)
		}
	}
	if resp.StatusCode >= 300 {
		t.Logf("POST %s = %d %s", url, resp.StatusCode, data)
	}
	return resp.StatusCode
}

// Adding a server previews without a token, applies with one that works
// once, and a new token replaces the old; a server that joined gets none,
// and only someone who may add servers gets any.
func TestJoinTokensThroughTheAPI(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	srv := serve(t, e, m, e.Admin)

	var preview JoinTicket
	if code := post(t, srv.URL+"/api/v1/cluster/servers/add?dryRun=true", AddServerBody{Name: "web2", Address: "10.0.0.12", Roles: []string{RoleWeb}}, &preview); code != http.StatusOK {
		t.Fatalf("previewing = %d", code)
	}
	if preview.Token != "" || preview.Command != "" || preview.ChangeSet == nil || !preview.ChangeSet.DryRun {
		t.Fatalf("a preview made a token: %+v", preview)
	}
	if list, _ := listServers(ctx, e.Store); len(list) != 0 {
		t.Fatalf("a preview added %d servers", len(list))
	}

	if code := post(t, srv.URL+"/api/v1/cluster/servers/add", AddServerBody{Name: "web2", Address: "10.0.0.12", Roles: []string{RoleWeb}, Hours: 169}, nil); code < 400 {
		t.Errorf("a token for longer than a week = %d", code)
	}

	var first JoinTicket
	if code := post(t, srv.URL+"/api/v1/cluster/servers/add", AddServerBody{Name: "web2", Address: "10.0.0.12", Roles: []string{RoleWeb}, Hours: 2}, &first); code >= 300 {
		t.Fatalf("adding = %d", code)
	}
	if len(first.Token) != 64 || first.Fingerprint == "" || first.Expires == nil || !strings.Contains(first.Command, first.Token) {
		t.Fatalf("ticket = %+v", first)
	}
	if left := time.Until(*first.Expires); left < 110*time.Minute || left > 2*time.Hour {
		t.Errorf("the token works for %v, want 2 hours", left)
	}
	if code := post(t, srv.URL+"/api/v1/cluster/servers/add", AddServerBody{Name: "web2"}, nil); code != http.StatusConflict {
		t.Errorf("adding a second web2 = %d, want 409", code)
	}
	e.Settle(t)

	var second JoinTicket
	if code := post(t, srv.URL+"/api/v1/cluster/servers/"+string(first.Server)+"/token", TokenBody{}, &second); code >= 300 {
		t.Fatalf("a new token = %d", code)
	}
	if second.Token == "" || second.Token == first.Token {
		t.Fatalf("new token = %q", second.Token)
	}
	e.Settle(t)
	h, addr := m.running()
	if h == nil {
		t.Fatal("the hub doesn't run")
	}
	if _, err := agent.Join(ctx, addr, first.Token, first.Fingerprint, "web2.example.net"); err == nil {
		t.Error("the replaced token still joins")
	}
	if _, err := agent.Join(ctx, addr, second.Token, second.Fingerprint, "web2.example.net"); err != nil {
		t.Fatalf("joining with the new token: %v", err)
	}
	if err := e.Runner.Reconcile(ctx, first.Server, nil); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if code := post(t, srv.URL+"/api/v1/cluster/servers/"+string(first.Server)+"/token", TokenBody{}, nil); code != http.StatusConflict {
		t.Errorf("a token for a server that joined = %d, want 409", code)
	}

	reader := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "reader", Source: auth.SourceUI, SessionID: "s2",
		Grants: []auth.Grant{{Role: auth.RoleReadOnly, Scope: store.ServerScope()}}}
	readOnly := serve(t, e, m, reader)
	if code := post(t, readOnly.URL+"/api/v1/cluster/servers/add", AddServerBody{Name: "web3"}, nil); code != http.StatusForbidden {
		t.Errorf("adding as a reader = %d, want 403", code)
	}
	// A reader can't tell a server that exists from one that doesn't.
	for _, id := range []store.ID{first.Server, store.NewID(Server.Info().Prefix)} {
		if code := post(t, readOnly.URL+"/api/v1/cluster/servers/"+string(id)+"/token", TokenBody{}, nil); code != http.StatusForbidden {
			t.Errorf("a new token for %s as a reader = %d, want 403", id, code)
		}
	}
}

// The ranking and the hub stream as events, each sent again only when it
// changes.
func TestClusterStream(t *testing.T) {
	e, m := apiEnv(t)
	srv := serve(t, e, m, e.Admin)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/cluster/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	seen := map[string]json.RawMessage{}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	event := ""
	for sc.Scan() && (seen["hub"] == nil || seen["ranking"] == nil) {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			if _, again := seen[event]; again {
				t.Errorf("%s was sent again unchanged", event)
			}
			seen[event] = json.RawMessage(strings.TrimPrefix(line, "data: "))
		}
	}
	var hub HubInfo
	if err := json.Unmarshal(seen["hub"], &hub); err != nil || hub.Version == "" {
		t.Errorf("hub = %s, %v", seen["hub"], err)
	}
	var ranking PlacementRanking
	if err := json.Unmarshal(seen["ranking"], &ranking); err != nil || len(ranking.Servers) == 0 {
		t.Errorf("ranking = %s, %v", seen["ranking"], err)
	}
}

// The ranking says what a resource placed on another server than the
// panel's own goes without, of what the modules that are on run on the
// panel's server alone.
func TestRankingSaysWhatRunsOnThePanelAlone(t *testing.T) {
	e, m := apiEnv(t)
	srv := serve(t, e, m, e.Admin)
	panelOnly := func(role string) string {
		t.Helper()
		resp, err := http.Get(srv.URL + "/api/v1/cluster/placement/ranking?role=" + role)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var ranking PlacementRanking
		if err := json.NewDecoder(resp.Body).Decode(&ranking); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("ranking for %s = %d, %v", role, resp.StatusCode, err)
		}
		return strings.Join(ranking.PanelOnly, ", ")
	}
	if got := panelOnly(RoleWeb); got != "" {
		t.Errorf("with none of their modules on, an account goes without %q", got)
	}
	e.TurnOn(t, "mail")
	e.TurnOn(t, "databases")
	if got := panelOnly(RoleWeb); got != "adminer, mail" {
		t.Errorf("an account goes without %q", got)
	}
	if got := panelOnly(RoleDatabase); got != "adminer" {
		t.Errorf("a database server goes without %q", got)
	}
	if got := panelOnly(RoleDNS); got != "" {
		t.Errorf("a secondary goes without %q", got)
	}
}

// With every module behind them on, an account on another server goes
// without all of them, and a database server without Adminer alone.
func TestGoesWithout(t *testing.T) {
	all := func(string) bool { return true }
	if got := strings.Join(goesWithout(RoleWeb, all), ", "); got != "scanning, adminer, builder, mail" {
		t.Errorf("an account goes without %q", got)
	}
	if got := strings.Join(goesWithout(RoleDatabase, all), ", "); got != "adminer" {
		t.Errorf("a database server goes without %q", got)
	}
	for _, role := range []string{RoleDNS, RoleStorage, RoleVMs} {
		if got := goesWithout(role, all); len(got) != 0 {
			t.Errorf("%s goes without %q", role, got)
		}
	}
	builder := func(module string) bool { return module == "builder" }
	if got := strings.Join(goesWithout(RoleWeb, builder), ", "); got != "builder" {
		t.Errorf("with the builder alone on, an account goes without %q", got)
	}
}
