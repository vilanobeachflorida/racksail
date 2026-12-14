package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// everyModule is every module the data has something of.
var everyModule = []string{
	"ai", "automations", "backups", "builder", "cluster", "containers", "databases", "dns", "files", "home",
	"hosting", "mail", "monitoring", "network", "performance", "security", "shares", "storage", "vms", "web",
}

// testSeeding is the seeding newSeeding would read from a panel with the
// given modules on, with a prefix for each kind the data gives IDs ahead.
func testSeeding(d Data, on ...string) *seeding {
	s := &seeding{
		data: d, on: map[string]bool{}, prefixes: map[string]string{}, developer: string(store.NewID("user")),
		disks: []string{"D1", "D2", "D3"}, providerType: "compatible",
	}
	for _, module := range on {
		s.on[module] = true
	}
	for _, kind := range []string{
		"backups.destination", "core.account", "databases.database", "databases.server", "dns.zone", "home.vpn",
		"hosting.plan", "hosting.reseller", "mail.mailbox", "shares.group", "storage.pool", "web.site",
	} {
		s.prefixes[kind] = strings.NewReplacer(".", "", "_", "").Replace(kind)
	}
	return s
}

// ids walks a spec for the IDs it refers to: strings with a prefix the
// data gives IDs with.
func ids(v any, prefixes map[string]string, found func(string)) {
	switch v := v.(type) {
	case string:
		for _, prefix := range prefixes {
			if strings.HasPrefix(v, prefix+"_") && store.ID(v).Valid() {
				found(v)
			}
		}
	case map[string]any:
		for _, inner := range v {
			ids(inner, prefixes, found)
		}
	case []map[string]any:
		for _, inner := range v {
			ids(inner, prefixes, found)
		}
	case []string:
		for _, inner := range v {
			ids(inner, prefixes, found)
		}
	case []any:
		for _, inner := range v {
			ids(inner, prefixes, found)
		}
	}
}

// Every change refers only to what a stage before it made, or a change
// before it in its own set, so the panel has it by then.
func TestEveryChangeRefersToWhatIsMadeBeforeIt(t *testing.T) {
	s := testSeeding(Data{Admins: 3, Accounts: 4, SitesPerAccount: 3}, everyModule...)
	made := map[string]bool{}
	for i, stage := range s.stages() {
		var madeInStage []string
		for _, set := range stage {
			inSet := map[string]bool{}
			for _, c := range set.Changes {
				refer := func(id string) {
					if !made[id] && !inSet[id] && id != c.ID {
						t.Errorf("stage %d, %s: %s refers to %s, which nothing made before it", i, set.Title, c.Kind, id)
					}
				}
				ids(c.Spec, s.prefixes, refer)
				if c.Scope != nil && c.Scope.ID != "" {
					refer(c.Scope.ID)
				}
				if c.ID == "" {
					continue
				}
				if prefix := s.prefixes[c.Kind]; !strings.HasPrefix(c.ID, prefix+"_") {
					t.Errorf("%s: the ID %s doesn't start with its kind's prefix %s", c.Kind, c.ID, prefix)
				}
				if made[c.ID] || inSet[c.ID] {
					t.Errorf("%s: the ID %s is given twice", c.Kind, c.ID)
				}
				inSet[c.ID] = true
				madeInStage = append(madeInStage, c.ID)
			}
		}
		for _, id := range madeInStage {
			made[id] = true
		}
	}
	if len(made) == 0 {
		t.Fatal("the data gave no IDs ahead")
	}
}

func titles(sets []changeSet) []string {
	out := make([]string, len(sets))
	for i, set := range sets {
		out[i] = set.Title
	}
	return out
}

func kindsOf(stages [][]changeSet) map[string]int {
	kinds := map[string]int{}
	for _, stage := range stages {
		for _, set := range stage {
			for _, c := range set.Changes {
				kinds[c.Kind]++
			}
		}
	}
	return kinds
}

// The first account goes in alone, as it sets up what the others share,
// then the others together, then what only it has.
func TestStagesPutTheFirstAccountInAlone(t *testing.T) {
	stages := testSeeding(Data{Admins: 3, Accounts: 4, SitesPerAccount: 3}, everyModule...).stages()
	if len(stages) != 5 {
		t.Fatalf("%d stages, want 5", len(stages))
	}
	if got := titles(stages[0]); got[0] != "Add the admins" || got[1] != "Set up the panel" || !slices.Contains(got, "Set up backups") {
		t.Errorf("the first stage = %v", got)
	}
	if got := titles(stages[2]); !slices.Equal(got, []string{"Add cust001"}) {
		t.Errorf("the third stage = %v, want the first account alone", got)
	}
	if got := titles(stages[3]); !slices.Equal(got, []string{"Add cust002", "Add cust003", "Add cust004"}) {
		t.Errorf("the fourth stage = %v, want the other accounts", got)
	}
	if got := titles(stages[4]); !slices.Equal(got, []string{"Tune cust001's sites", "Archive cust001", "Upload cust001's shop certificate"}) {
		t.Errorf("the last stage = %v, want the first account's extras", got)
	}
	for _, c := range stages[0][0].Changes {
		if c.Kind != "core.user" || c.Scope.Level != "server" {
			t.Errorf("an admin is %+v", c)
		}
	}
	kinds := kindsOf(stages)
	for kind, n := range map[string]int{"core.account": 4, "core.user": 3 + 4, "web.site": 4*3 + 1, "mail.mailbox": 4 * 5, "dns.record": 4 * 8, "hosting.customer": 4} {
		if kinds[kind] != n {
			t.Errorf("%d of %s, want %d", kinds[kind], kind, n)
		}
	}
}

// With modules off, the data has nothing of theirs: the core scenario has
// the core's kinds and the network's, which is always on.
func TestOnlyModulesThatAreOnGetData(t *testing.T) {
	stages := testSeeding(Data{Admins: 3, Accounts: 4}, "network").stages()
	if len(stages) != 4 {
		t.Errorf("%d stages, want the server's, the route, the first account and the others", len(stages))
	}
	for kind := range kindsOf(stages) {
		if module, _, _ := strings.Cut(kind, "."); module != "core" && module != "network" {
			t.Errorf("the core scenario has %s", kind)
		}
	}

	s := testSeeding(Data{Admins: 3, Accounts: 4, SitesPerAccount: 3}, "network", "web")
	stages = s.stages()
	kinds := kindsOf(stages)
	if kinds["web.runtime"] != 0 || kinds["hosting.customer"] != 0 || kinds["dns.zone"] != 0 {
		t.Errorf("web hosting alone has %v", kinds)
	}
	// The first account's shop runs on PHP, which installs the runtime
	// the web module keeps only while a site needs it.
	first := stages[2][0]
	var stacks []string
	for _, c := range first.Changes {
		if c.Kind == "web.site" {
			stacks = append(stacks, c.Spec["stack"].(string))
		}
	}
	if !slices.Equal(stacks, []string{"static", "static", "static", "php"}) || s.first.shop == "" {
		t.Errorf("the first account's sites run on %v", stacks)
	}
}

func TestDescribeSaysWhatEachAccountHas(t *testing.T) {
	s := testSeeding(Data{Admins: 3, Accounts: 100, SitesPerAccount: 3}, "network", "web")
	s.stages()
	if got, want := s.describe(s.account(2)), "3 admins and 100 accounts, each with an owner and 3 sites, the first with a PHP shop besides, "+
		"and the server-wide resources of the modules that are on"; got != want {
		t.Errorf("web hosting is described as %q, want %q", got, want)
	}
	s = testSeeding(Data{Admins: 3, Accounts: 25}, "network")
	s.stages()
	if got, want := s.describe(s.account(2)), "3 admins and 25 accounts, each with an owner, and the server-wide resources of the modules that are on"; got != want {
		t.Errorf("the core is described as %q, want %q", got, want)
	}
	// Every kind of an account has words of its own.
	s = testSeeding(Data{Admins: 3, Accounts: 100, SitesPerAccount: 3}, everyModule...)
	s.stages()
	if got := s.describe(s.account(2)); strings.Contains(got, ".") || !strings.HasPrefix(got, "3 admins and 100 accounts, each with an owner, a hosting plan, 3 sites, a DNS zone, 8 DNS records") {
		t.Errorf("everything is described as %q", got)
	}
}

// The kinds the data leaves empty are never made, and those that need
// other modules name every module they need.
func TestUnfilledKindsAreNeverMade(t *testing.T) {
	kinds := kindsOf(testSeeding(Data{Admins: 3, Accounts: 4, SitesPerAccount: 3}, everyModule...).stages())
	for kind := range unfilled {
		if kinds[kind] > 0 {
			t.Errorf("the data makes %s, which it says it leaves empty", kind)
		}
	}
	for kind, need := range needsModules {
		if _, ok := unfilled[kind]; ok {
			t.Errorf("%s is both unfilled and in need of modules", kind)
		}
		for _, module := range need.modules {
			if !strings.Contains(need.why, module) {
				t.Errorf("%s: why it needs modules doesn't name %s: %s", kind, module, need.why)
			}
		}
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

// seedingPanel answers what newSeeding reads, and the backup key's
// ceremony, which it confirms only with the key it gave.
type seedingPanel struct {
	mu        sync.Mutex
	confirmed bool
}

func (f *seedingPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/kinds":
		w.Write([]byte(`{"kinds":[{"name":"core.account","prefix":"acct"},{"name":"web.site","prefix":"site"}]}`))
	case "GET /api/v1/modules":
		w.Write([]byte(`{"modules":[{"manifest":{"id":"storage"},"state":"on"},{"manifest":{"id":"backups"},"state":"active"},{"manifest":{"id":"web"},"state":"off"},
			{"manifest":{"id":"ai"},"state":"on"}]}`))
	case "GET /api/v1/ai/provider-types":
		// An add-on's type needs its add-on, which racksail dev doesn't have.
		w.Write([]byte(`{"types":[{"type":"addon","addon":"gateway","title":"Gateway"},{"type":"compatible","title":"Compatible"},{"type":"other","title":"Other"}]}`))
	case "GET /api/v1/session":
		w.Write([]byte(`{"user":{"id":"user_dev"}}`))
	case "GET /api/v1/storage/inventory":
		w.Write([]byte(`{"disks":[{"serial":"SYS","system":true,"available":false},{"serial":"USED","available":false},
			{"serial":"A","available":true},{"serial":"","available":true},{"serial":"B","available":true}]}`))
	case "POST /api/v1/backups/key/ceremony":
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"ceremony":"cer_1","key":"correct horse battery"}`))
	case "POST /api/v1/backups/key/ceremony/cer_1/confirm":
		var body struct {
			Key string `json:"key"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Key != "correct horse battery" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		f.confirmed = true
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func TestNewSeedingReadsWhatTheChangeSetsNeed(t *testing.T) {
	f := &seedingPanel{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	s, err := newSeeding(context.Background(), &panel{base: srv.URL, client: srv.Client()}, Data{Accounts: 1})
	if err != nil {
		t.Fatal(err)
	}
	if s.prefixes["core.account"] != "acct" || s.prefixes["web.site"] != "site" {
		t.Errorf("prefixes = %v", s.prefixes)
	}
	if !s.has("storage") || !s.has("backups") || s.has("web") || !s.has("") {
		t.Errorf("on = %v", s.on)
	}
	if s.developer != "user_dev" {
		t.Errorf("developer = %q", s.developer)
	}
	// Only disks nothing uses, with a serial to name them by.
	if !slices.Equal(s.disks, []string{"A", "B"}) {
		t.Errorf("disks = %v, want A and B", s.disks)
	}
	// The assistant's provider speaks the first API it speaks itself.
	if s.providerType != "compatible" {
		t.Errorf("providerType = %q, want the first that isn't an add-on's", s.providerType)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.confirmed {
		t.Error("the backup key wasn't confirmed")
	}
}

// changeSetsPanel takes change sets, says how each went, and is idle.
type changeSetsPanel struct {
	mu     sync.Mutex
	titles []string
	// failing are the titles of the change sets that fail, with why.
	failing map[string]string
}

func (f *changeSetsPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/api/v1/metrics":
		fmt.Fprintf(w, metrics, 0, 0)
	case r.URL.Path == "/api/v1/kinds":
		w.Write([]byte(`{"kinds":[{"name":"core.account","prefix":"acct"}]}`))
	case r.URL.Path == "/api/v1/modules":
		w.Write([]byte(`{"modules":[]}`))
	case r.URL.Path == "/api/v1/session":
		w.Write([]byte(`{"user":{"id":"user_dev"}}`))
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/changesets":
		var set changeSet
		body, _ := io.ReadAll(r.Body)
		if json.Unmarshal(body, &set) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.titles = append(f.titles, set.Title)
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprintf(w, `{"id":"chg_%d","state":"applying"}`, len(f.titles))
	case strings.HasPrefix(r.URL.Path, "/api/v1/changesets/chg_"):
		var n int
		fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/api/v1/changesets/chg_"), "%d", &n)
		if n < 1 || n > len(f.titles) {
			http.NotFound(w, r)
			return
		}
		if why, ok := f.failing[f.titles[n-1]]; ok {
			json.NewEncoder(w).Encode(map[string]string{"state": "failed", "error": why})
			return
		}
		w.Write([]byte(`{"state":"applied"}`))
	default:
		http.NotFound(w, r)
	}
}

func TestCarriedOutNamesTheChangeSetsThatFailed(t *testing.T) {
	f := &changeSetsPanel{titles: []string{"Add cust001", "Add cust002", "Add cust003"}, failing: map[string]string{"Add cust002": "The disk is full."}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client()}
	ctx := context.Background()
	if err := carriedOut(ctx, p, []takenSet{{"chg_1", "Add cust001"}, {"chg_3", "Add cust003"}}); err != nil {
		t.Errorf("change sets that were carried out: %v", err)
	}
	err := carriedOut(ctx, p, []takenSet{{"chg_1", "Add cust001"}, {"chg_2", "Add cust002"}})
	if err == nil || !strings.Contains(err.Error(), "didn't carry out 1 of the data's change sets: Add cust002, failed: The disk is full.") {
		t.Errorf("a change set that failed: %v", err)
	}
	if err := carriedOut(ctx, p, []takenSet{{"chg_9", "Add cust009"}}); err == nil {
		t.Error("a change set the panel doesn't know passed")
	}
}

// A stage the panel didn't carry out stops the data there: the stages
// after it refer to what it was to make.
func TestSeedStopsAtAStageThePanelDidntCarryOut(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the panel to be idle")
	}
	f := &changeSetsPanel{failing: map[string]string{"Set up the panel": "The theme is invalid."}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	p := &panel{base: srv.URL, client: srv.Client()}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err := seed(ctx, p, Data{Admins: 1, Accounts: 2})
	if err == nil || !strings.Contains(err.Error(), "Set up the panel, failed: The theme is invalid.") {
		t.Errorf("err = %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.titles, []string{"Add the admins", "Set up the panel"}) {
		t.Errorf("the panel was sent %v, want the first stage alone", f.titles)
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
	if on := onSet(modules); len(on) != 2 || !on["web"] || !on["network"] {
		t.Errorf("on = %v, want web and network", on)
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

// The assistant's provider is set up with an API the panel says the
// assistant speaks, under names of the data's own.
func TestTheAssistantsProviderSpeaksAnAPIThePanelLists(t *testing.T) {
	s := testSeeding(Data{Admins: 1, Accounts: 1}, "ai")
	var provider *change
	for _, set := range s.serverWide() {
		for i, c := range set.Changes {
			if c.Kind == "ai.provider" {
				provider = &set.Changes[i]
			}
		}
	}
	if provider == nil {
		t.Fatal("the assistant has no provider")
	}
	if provider.Spec["type"] != "compatible" || provider.Spec["name"] != "primary" || len(provider.Secrets["apiKey"]) == 0 {
		t.Errorf("the provider = %+v", provider)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"types":[{"type":"addon","addon":"gateway"}]}`))
	}))
	defer srv.Close()
	if _, err := providerType(context.Background(), &panel{base: srv.URL, client: srv.Client()}); err == nil {
		t.Error("a panel whose assistant speaks no API itself gave a provider type")
	}
}

// jobsPanel lists failed jobs a page at a time.
type jobsPanel struct {
	pages [][]string
}

func (f *jobsPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/v1/jobs" || r.URL.Query().Get("state") != "failed" {
		http.NotFound(w, r)
		return
	}
	n := 0
	if c := r.URL.Query().Get("cursor"); c != "" {
		fmt.Sscanf(c, "page%d", &n)
	}
	var jobs []map[string]any
	for _, id := range f.pages[n] {
		jobs = append(jobs, map[string]any{"id": id, "type": "backups.archive", "title": "Make an archive of the account", "resource": "bkarch_1",
			"error": map[string]string{"code": "core.internal", "message": "The server ran into an unexpected error."}})
	}
	next := ""
	if n+1 < len(f.pages) {
		next = fmt.Sprintf("page%d", n+1)
	}
	json.NewEncoder(w).Encode(map[string]any{"jobs": jobs, "next": next})
}

func TestFailedJobsListsEveryPage(t *testing.T) {
	srv := httptest.NewServer(&jobsPanel{pages: [][]string{{"job_1", "job_2"}, {"job_3"}}})
	defer srv.Close()
	got, err := failedJobs(context.Background(), &panel{base: srv.URL, client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, j := range got {
		ids = append(ids, j.ID)
	}
	if !slices.Equal(ids, []string{"job_1", "job_2", "job_3"}) {
		t.Errorf("failed jobs = %v", ids)
	}
	if want := "Make an archive of the account (backups.archive of bkarch_1, job_1): The server ran into an unexpected error."; got[0].String() != want {
		t.Errorf("a failed job reads %q, want %q", got[0], want)
	}
}

// A job that fails fails the run, but those of a known fault of the
// product's, which the report names with the fault.
func TestJobsCheckFailsOnJobsThatFailedThroughNoKnownFault(t *testing.T) {
	if c := jobsCheck(nil, sampleFaults); !c.Passed || c.Missed() || c.Detail != "" || c.Measured != "0 failed" {
		t.Errorf("no failed jobs: %+v", c)
	}
	archive := archiveJob(archiveError(t, "data/web/cust001.example.com.tar.zst", "data/mail/box0@cust001.example.com.tar"))
	c := jobsCheck([]failedJob{archive}, sampleFaults)
	if !c.Passed || !strings.Contains(c.Detail, "known fault") || !strings.Contains(c.Detail, "archive schema") || c.Measured != "0 failed, 1 through known faults" {
		t.Errorf("a job of a known fault: %+v", c)
	}
	site := failedJob{ID: "job_2", Type: "web.deploy", Title: "Deploy shop", Error: "The disk is full."}
	c = jobsCheck([]failedJob{archive, site}, sampleFaults)
	if c.Passed || !c.Missed() || !strings.Contains(c.Detail, "failed: Deploy shop (web.deploy, job_2): The disk is full.") {
		t.Errorf("a job that failed otherwise: %+v", c)
	}
	// A job of the fault's type that failed otherwise, which says no more
	// than the fault's do, fails the run.
	packing := archiveJob("packing cust001.example.com: making data/web: too many levels of symbolic links")
	c = jobsCheck([]failedJob{packing}, sampleFaults)
	if c.Passed || !c.Missed() || c.Measured != "1 failed" || !strings.Contains(c.Detail, "racksail dev logged: packing cust001.example.com") {
		t.Errorf("an archive that failed otherwise: %+v", c)
	}
	// Archiving an account with mailboxes works now, so an archive that
	// fails fails the run.
	if c := jobsCheck([]failedJob{archive}, faults); c.Passed || !c.Missed() {
		t.Errorf("an archive that failed, with the faults known today: %+v", c)
	}
}
