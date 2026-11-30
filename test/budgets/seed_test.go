package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestChangeSetsPutEachAccountInWithItsOwnerAndSites(t *testing.T) {
	sets := changeSets(Data{Admins: 2, Accounts: 3, SitesPerAccount: 2})
	if len(sets) != 1+3 {
		t.Fatalf("%d change sets, want one for the admins and one per account", len(sets))
	}
	admins := sets[0].Changes
	if len(admins) != 2 || admins[0].Kind != "core.user" || admins[0].Scope.Level != "server" || admins[1].Spec["username"] != "admin2" {
		t.Errorf("admins = %+v", admins)
	}
	ids := map[string]bool{}
	for i, set := range sets[1:] {
		if len(set.Changes) != 2+2 {
			t.Fatalf("%s: %d changes, want the account, its owner and 2 sites", set.Title, len(set.Changes))
		}
		account := set.Changes[0]
		if account.Kind != "core.account" || account.Spec["slug"] != fmt.Sprintf("cust%03d", i+1) {
			t.Errorf("account = %+v", account)
		}
		if _, err := store.ParseID(account.ID); err != nil || !strings.HasPrefix(account.ID, "acct_") || ids[account.ID] {
			t.Errorf("account ID %q: %v", account.ID, err)
		}
		ids[account.ID] = true
		for _, c := range set.Changes {
			if c.Scope == nil || c.Scope.Level != "account" || c.Scope.ID != account.ID {
				t.Errorf("%s %v isn't the account's: %+v", c.Kind, c.Spec, c.Scope)
			}
		}
		if owner := set.Changes[1]; owner.Kind != "core.user" || owner.Spec["username"] != fmt.Sprintf("cust%03d-owner", i+1) {
			t.Errorf("owner = %+v", owner)
		}
		site := set.Changes[3]
		domains, _ := site.Spec["domains"].([]map[string]any)
		if site.Kind != "web.site" || site.Spec["name"] != "site2" || len(domains) != 1 || domains[0]["name"] != fmt.Sprintf("site2.cust%03d.example.com", i+1) {
			t.Errorf("site = %+v", site)
		}
	}
	if sets := changeSets(Data{Accounts: 1}); len(sets) != 1 || len(sets[0].Changes) != 2 {
		t.Errorf("without admins or sites: %+v", sets)
	}
}

func TestDataSaysWhatGoesIn(t *testing.T) {
	if got := (Data{Admins: 3, Accounts: 100, SitesPerAccount: 3}).String(); got != "100 accounts with an owner each, 3 admins, 300 sites" {
		t.Errorf("String = %q", got)
	}
	if got := (Data{Admins: 3, Accounts: 25}).String(); strings.Contains(got, "sites") {
		t.Errorf("String = %q mentions sites", got)
	}
}

func TestOffListsModulesThatArentOn(t *testing.T) {
	var modules []moduleState
	for id, state := range map[string]string{"web": "on", "dns": "off", "network": "active", "mail": "stopping"} {
		m := moduleState{State: state}
		m.Manifest.ID = id
		modules = append(modules, m)
	}
	got := off(modules, nil)
	slices.Sort(got)
	if want := []string{"dns", "mail"}; !slices.Equal(got, want) {
		t.Errorf("off = %v, want %v", got, want)
	}
	if got := off(modules, []string{"web", "dns"}); !slices.Equal(got, []string{"dns"}) {
		t.Errorf("off of web and dns = %v, want dns", got)
	}
}

// fakeModules answers like a panel's modules API: the profile turns on
// what it lists, turning a module on turns on what it needs too, and
// asking for one that's already on is refused.
type fakeModules struct {
	mu      sync.Mutex
	states  map[string]string
	needs   map[string]string
	profile []string
	posts   []string
}

func (f *fakeModules) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/api/v1/metrics":
		fmt.Fprintf(w, metrics, 0, 0)
	case r.URL.Path == "/api/v1/modules":
		var modules []moduleState
		for id, state := range f.states {
			m := moduleState{State: state}
			m.Manifest.ID = id
			modules = append(modules, m)
		}
		slices.SortFunc(modules, func(a, b moduleState) int { return strings.Compare(a.Manifest.ID, b.Manifest.ID) })
		json.NewEncoder(w).Encode(map[string]any{"modules": modules})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/modules/profiles/all-in-one":
		f.posts = append(f.posts, "profile")
		for _, id := range f.profile {
			f.states[id] = "on"
		}
		w.WriteHeader(http.StatusAccepted)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/actions/turn_on"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/modules/"), "/actions/turn_on")
		f.posts = append(f.posts, id)
		if f.states[id] != "off" {
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"code":"modules.already_on"}`))
			return
		}
		f.states[id] = "on"
		if need := f.needs[id]; need != "" {
			f.states[need] = "on"
		}
		w.WriteHeader(http.StatusAccepted)
	default:
		http.NotFound(w, r)
	}
}

func TestTurnOnTurnsEveryModuleOn(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the panel to be idle twice")
	}
	f := &fakeModules{
		states:  map[string]string{"network": "active", "web": "off", "dns": "off", "ai": "off", "cluster": "off"},
		profile: []string{"web", "dns"},
		needs:   map[string]string{"ai": "cluster"},
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client()}
	// Turning ai on brings cluster with it before cluster's own turn comes,
	// which is then refused as already on.
	if err := turnOn(context.Background(), p, nil, true); err != nil {
		t.Fatal(err)
	}
	if want := []string{"profile", "ai", "cluster"}; !slices.Equal(f.posts, want) {
		t.Errorf("posts = %v, want %v", f.posts, want)
	}
	for id, state := range f.states {
		if state == "off" {
			t.Errorf("%s is still off", id)
		}
	}
}

func TestTurnOnFailsWhenAModuleDoesntComeOn(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the panel to be idle")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/metrics":
			fmt.Fprintf(w, metrics, 0, 0)
		case "/api/v1/modules":
			w.Write([]byte(`{"modules":[{"manifest":{"id":"web"},"state":"off"}]}`))
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client()}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := turnOn(ctx, p, []string{"web"}, false); err == nil || !strings.Contains(err.Error(), "didn't come on: web") {
		t.Errorf("err = %v", err)
	}
	if err := turnOn(ctx, p, nil, false); err != nil {
		t.Errorf("turning nothing on: %v", err)
	}
}
