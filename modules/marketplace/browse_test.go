package marketplace

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

type itemList struct {
	Items []recipes.ListedItem `json:"items"`
}

func ids(items []recipes.ListedItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

// Browsing lists what the catalog offers, featured items first, and leaves
// out what its maintainers mark broken or unmaintained unless asked; kinds,
// categories and words narrow it down.
func TestBrowsingListsTheCatalog(t *testing.T) {
	te := newEnv(t)
	te.catalog.Featured = []string{"sunrise"}
	te.catalog.Broken = []string{"old-notes"}
	te.catalog.Unmaintained = []string{"archive"}
	te.republish(t)

	var list itemList
	if code := te.call(t, http.MethodGet, "/api/v1/catalog/items", nil, &list); code != http.StatusOK {
		t.Fatalf("items = %d", code)
	}
	got := ids(list.Items)
	if len(got) == 0 || got[0] != "sunrise" {
		t.Errorf("featured items come first: %v", got)
	}
	if slices.Contains(got, "old-notes") || slices.Contains(got, "archive") {
		t.Errorf("broken and unmaintained items are left out: %v", got)
	}
	if !slices.Contains(got, "notes") || !slices.Contains(got, "site-notes") {
		t.Errorf("items = %v", got)
	}
	te.call(t, http.MethodGet, "/api/v1/catalog/items?hidden=true", nil, &list)
	if got := ids(list.Items); !slices.Contains(got, "old-notes") || !slices.Contains(got, "archive") {
		t.Errorf("asked for, broken and unmaintained items are listed: %v", got)
	}
	for _, it := range list.Items {
		if it.Official || it.CatalogName != "test" {
			t.Errorf("%s is from a third-party catalog: %+v", it.ID, it)
		}
	}
	te.call(t, http.MethodGet, "/api/v1/catalog/items?kind=addon", nil, &list)
	if got := ids(list.Items); !slices.Equal(got, []string{"note-mirror", "site-notes"}) {
		t.Errorf("add-ons = %v", got)
	}
	te.call(t, http.MethodGet, "/api/v1/catalog/items?category=productivity", nil, &list)
	if got := ids(list.Items); !slices.Equal(got, []string{"notes", "site-notes"}) {
		t.Errorf("productivity = %v", got)
	}
	te.call(t, http.MethodGet, "/api/v1/catalog/items?q=shop", nil, &list)
	if got := ids(list.Items); !slices.Equal(got, []string{"shop"}) {
		t.Errorf("search = %v", got)
	}
}

// The install wizard says beside an empty domain what the app gets in its
// place: a temporary name under the server's, or a port on a server without
// a full name to put one under.
func TestItemsSayWhatAnEmptyDomainComesTo(t *testing.T) {
	te := newEnv(t)
	for host, want := range map[string]bool{"server.example.test": true, "nas": false, "192.0.2.10": false, "": false} {
		te.Services.Config.Panel.Hostname = host
		var item map[string]any
		if code := te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/notes", nil, &item); code != http.StatusOK || item["temporaryNames"] != want {
			t.Errorf("on a server called %q, temporary names = %d %v, not %v", host, code, item["temporaryNames"], want)
		}
	}
}

// An item's description has what the install wizard needs: its recipe, how
// far it is trusted, where it can go, whether it fits this server, and
// where it is installed already.
func TestDescribingAnItem(t *testing.T) {
	te := newEnv(t)
	var item Item
	if code := te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/notes", nil, &item); code != http.StatusOK {
		t.Fatalf("item = %d", code)
	}
	if item.ID != "notes" || item.Trust != TrustThirdParty || item.License != "MIT" || item.Notice != "" {
		t.Errorf("item = %+v", item)
	}
	if !slices.Equal(item.Places, []store.ScopeLevel{store.ScopeAccount, store.ScopeServer}) || item.Place != store.ScopeAccount {
		t.Errorf("places = %v, checked for %s", item.Places, item.Place)
	}
	if !item.Fit.OK || len(item.Fit.Checks) != 3 {
		t.Errorf("fit = %+v", item.Fit)
	}
	for _, c := range item.Fit.Checks {
		if c.Check == CheckDisk && (c.Path != "/srv/racksail/accounts" || c.NeedMB != 10 || c.HaveMB <= 10) {
			t.Errorf("disk = %+v", c)
		}
	}
	if !strings.Contains(string(item.Recipe), `"password"`) || len(item.Maintainers) != 1 || len(item.Installed) != 0 {
		t.Errorf("item = %+v", item)
	}
	if code := te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/notes?place=server", nil, &item); code != http.StatusOK || item.Place != store.ScopeServer {
		t.Errorf("fit for the server = %d %s", code, item.Place)
	}
	for _, c := range item.Fit.Checks {
		if c.Check == CheckDisk && c.Path != "/opt/racksail/runtimes" {
			t.Errorf("a server's items keep their data with the runtimes: %+v", c)
		}
	}

	te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/notes-engine", nil, &item)
	if !slices.Equal(item.Places, []store.ScopeLevel{store.ScopeServer}) {
		t.Errorf("what only the server can have goes on the server: %v", item.Places)
	}

	te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/shop", nil, &item)
	if item.LicenseClass != recipes.FreeToUse || !strings.Contains(item.Notice, "isn't open source") {
		t.Errorf("shop = %s %q", item.LicenseClass, item.Notice)
	}

	te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/huge", nil, &item)
	if item.Fit.OK {
		t.Fatalf("huge fits: %+v", item.Fit)
	}
	failed := map[string]bool{}
	for _, c := range item.Fit.Checks {
		if !c.OK {
			failed[c.Check] = true
		}
	}
	if !failed[CheckMemory] || !failed[CheckArch] || !failed[CheckFeature] || failed[CheckModule] {
		t.Errorf("failed checks = %v in %+v", failed, item.Fit.Checks)
	}

	// A module it needs that is off is a check like the others.
	te.TurnOff(t, "notes")
	te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/notes", nil, &item)
	if item.Fit.OK || item.Fit.Checks[0].Check != CheckModule || item.Fit.Checks[0].OK {
		t.Errorf("with notes off = %+v", item.Fit)
	}

	var p problem
	if code := te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/nothing", nil, &p); code != http.StatusNotFound || p.Code != "recipes.no_item" {
		t.Errorf("an item that isn't there = %d %+v", code, p)
	}
}

// An add-on's description is its permissions screen: what it asks to see
// and do, what of that only a server admin may approve, whether an
// account's owner may install it, and the program this server downloads.
func TestDescribingAnAddon(t *testing.T) {
	te := newEnv(t)
	var item Item
	if code := te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/site-notes", nil, &item); code != http.StatusOK {
		t.Fatalf("item = %d", code)
	}
	a := item.Addon
	if a == nil || a.Name != "Site notes" || !a.Accounts || len(a.AdminOnly) != 0 || len(a.Hooks) != 2 {
		t.Fatalf("addon = %+v", a)
	}
	if !slices.Equal(a.Permissions.Hooks, []hooks.Kind{hooks.Validate, hooks.Observe}) || len(a.Permissions.Read) != 1 || a.Permissions.Read[0].Kind != "notes.page" {
		t.Errorf("permissions = %+v", a.Permissions)
	}
	// The simulated server is an amd64 one.
	if a.Program == nil || !strings.Contains(a.Program.URL, "linux-amd64") {
		t.Errorf("program = %+v", a.Program)
	}
	if !slices.Equal(item.Places, []store.ScopeLevel{store.ScopeAccount, store.ScopeServer}) {
		t.Errorf("places = %v", item.Places)
	}

	te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/note-mirror", nil, &item)
	a = item.Addon
	if a == nil || a.Accounts || a.AccountsReason == "" || !slices.Equal(a.AdminOnly, []string{string(auth.PermSecretsRead)}) {
		t.Errorf("note-mirror = %+v", a)
	}
	if !slices.Equal(item.Places, []store.ScopeLevel{store.ScopeServer}) {
		t.Errorf("an add-on only a server admin may install goes on the server: %v", item.Places)
	}
	if a.Program == nil || !strings.HasSuffix(a.Program.URL, "note-mirror-2.0.0.tar.gz") {
		t.Errorf("the one archive there is serves every architecture: %+v", a.Program)
	}
}

// A theme's description has its colors, from the package its catalog
// signed, checked as an uploaded one is.
func TestDescribingATheme(t *testing.T) {
	te := newEnv(t)
	var item Item
	if code := te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/sunrise", nil, &item); code != http.StatusOK {
		t.Fatalf("item = %d", code)
	}
	th := item.Theme
	if th == nil || th.Name != "Sunrise" || th.Files != 1 || th.Density != "comfortable" || !strings.Contains(string(th.Light), `"surface"`) {
		t.Fatalf("theme = %+v", th)
	}
	if !slices.Equal(item.Places, []store.ScopeLevel{store.ScopeServer}) {
		t.Errorf("places = %v", item.Places)
	}
	// A theme whose package doesn't check out is refused with why.
	te.catalog.Edit("themes/sunrise/theme.yaml", "text: '#0B1B33'", "text: '#F7F9FC'")
	te.republish(t)
	var p problem
	if code := te.call(t, http.MethodGet, "/api/v1/marketplace/items/test/sunrise", nil, &p); code != http.StatusBadGateway || p.Code != "marketplace.theme_package" || !strings.Contains(p.Detail, "contrast") {
		t.Errorf("unreadable theme = %d %+v", code, p)
	}
}
