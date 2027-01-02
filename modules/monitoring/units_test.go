package monitoring

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	file := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v (run go test ./modules/monitoring -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from what is rendered now; run go test ./modules/monitoring -update after an intended change:\n%s", file, got)
	}
}

// The journals' settings are rendered the same way every time, for the
// server's journal and every account's namespace.
func TestJournaldRender(t *testing.T) {
	sys, acct := journalSettings(settingsOf{})
	golden(t, "journald-system.conf", renderJournald(sys))
	golden(t, "journald-account.conf", renderJournald(acct))
	sys, acct = journalSettings(settingsOf{SettingsSpec: SettingsSpec{Logs: LogSettings{
		SystemMaxMB: 4096, SystemDays: 90, AccountMaxMB: 64, AccountDays: 7, ForwardSyslog: true,
	}}})
	golden(t, "journald-system-custom.conf", renderJournald(sys))
	golden(t, "journald-account-custom.conf", renderJournald(acct))
	for _, bad := range []map[string]string{{"Storage": "volatile\n[Journal]"}, {"ExecStart": "/bin/sh"}, {"SystemMaxUse": ""}} {
		if err := (ConfigureJournalsInput{System: bad}).Validate(); err == nil {
			t.Errorf("%v was taken", bad)
		}
	}
	if err := (ConfigureJournalsInput{Namespaces: map[string]map[string]string{"../etc": {}}}).Validate(); err == nil {
		t.Error("a namespace that isn't a name was taken")
	}
	// The input names the files it writes, as the agent's audit trail
	// records them, and only those.
	in := journalsInput(sys, map[string]map[string]string{"shop": acct, "blog": acct})
	if err := in.Validate(); err != nil || !slices.Equal(in.Paths, []string{journaldDropIn, "/etc/systemd/journald@blog.conf", "/etc/systemd/journald@shop.conf"}) {
		t.Errorf("the input's paths = %v, %v", in.Paths, err)
	}
	in.Paths = in.Paths[1:]
	if err := in.Validate(); err == nil {
		t.Error("paths that leave a file out were taken")
	}
	if err := journalsInput(nil, nil).Validate(); err != nil {
		t.Errorf("giving the journals their own settings back = %v", err)
	}
}

// The settings write the journals' retention for the server and every
// account, hooks patch them within what keeps the panel reading the
// journals, a file someone else wrote stays theirs, and deleting the
// settings takes Racksail's files away.
func TestJournalsFollowTheSettings(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	files := e.Machine.Backend().Files
	acct, err := account.Kind.Get(ctx, e.Store, e.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Services.Hooks.Registry.Register(hooks.Registration{
		Point: pointJournald, Kind: hooks.System, Owner: "addon:journal-tuning",
		OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
			sys := p.Config["system"].(map[string]any)
			sys["MaxLevelStore"] = "info"
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Services.Hooks.Registry.Register(hooks.Registration{
		Point: pointJournald, Kind: hooks.System, Owner: "addon:volatile",
		OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
			p.Config["system"].(map[string]any)["Storage"] = "volatile"
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Settings that don't ask for the journals' limits leave journald alone.
	cs := e.MustApply(t, changeset.Request{Title: "Keep access logs a week", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, SettingsSpec{Logs: LogSettings{SystemDays: 60, AccessDays: 7}}),
	}}})
	e.Settle(t)
	for _, p := range []string{journaldDropIn, namespaceConfig(acct.Spec.Slug)} {
		if _, err := files.Stat(ctx, p); err == nil {
			t.Errorf("settings without the journals' limits wrote %s", p)
		}
	}

	e.MustApply(t, changeset.Request{Title: "Keep logs longer", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Settings.Name(), ID: cs.Changes[0].ID,
		Spec: modulestest.JSON(t, SettingsSpec{Logs: LogSettings{Journals: true, SystemDays: 60}}),
	}}})
	e.Settle(t)
	sys, err := files.ReadFile(ctx, journaldDropIn, maxJournalConfig)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"MaxRetentionSec=60day", "MaxLevelStore=info", "Storage=persistent"} {
		if !strings.Contains(string(sys), want) {
			t.Errorf("the system journal's settings lack %s:\n%s", want, sys)
		}
	}
	if _, err := files.ReadFile(ctx, namespaceConfig(acct.Spec.Slug), maxJournalConfig); err != nil {
		t.Errorf("the account's namespace has no settings: %v", err)
	}
	obj, err := Settings.Get(ctx, e.Store, cs.Changes[0].ID)
	if err != nil || !slices.Contains(obj.Status.Journals, acct.Spec.Slug) {
		t.Errorf("the settings' status = %+v, %v", obj.Status, err)
	}

	// A namespace's file that Racksail didn't write is left alone, and
	// says why the settings can't be applied.
	other := e.Account(t)
	otherAcct, err := account.Kind.Get(ctx, e.Store, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, namespaceConfig(otherAcct.Spec.Slug), []byte("[Journal]\nSystemMaxUse=1G\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Submit(t, changeset.Request{Title: "Keep logs even longer", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Settings.Name(), ID: obj.ID, Spec: modulestest.JSON(t, SettingsSpec{Logs: LogSettings{Journals: true, SystemDays: 90}}),
	}}}); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if obj, err = Settings.Get(ctx, e.Store, obj.ID); err != nil || obj.Status.Phase != store.PhaseFailed || !strings.Contains(obj.Status.Message, "wasn't written by Racksail") {
		t.Errorf("the settings applied over someone else's file: %+v, %v", obj.Status, err)
	}
	theirs, _ := files.ReadFile(ctx, namespaceConfig(otherAcct.Spec.Slug), maxJournalConfig)
	if string(theirs) != "[Journal]\nSystemMaxUse=1G\n" {
		t.Errorf("someone else's file was changed: %q", theirs)
	}
	if err := files.Remove(ctx, namespaceConfig(otherAcct.Spec.Slug)); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Keep logs even longer", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Settings.Name(), ID: obj.ID, Spec: modulestest.JSON(t, SettingsSpec{Logs: LogSettings{Journals: true, SystemDays: 90}}),
	}}})
	e.Settle(t)
	if _, err := files.ReadFile(ctx, namespaceConfig(otherAcct.Spec.Slug), maxJournalConfig); err != nil {
		t.Errorf("the other account's namespace has no settings: %v", err)
	}

	// Turning the limits off takes back what Racksail wrote.
	e.MustApply(t, changeset.Request{Title: "Leave the journals alone", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Settings.Name(), ID: obj.ID, Spec: modulestest.JSON(t, SettingsSpec{Logs: LogSettings{SystemDays: 90}}),
	}}})
	e.Settle(t)
	for _, p := range []string{journaldDropIn, namespaceConfig(acct.Spec.Slug), namespaceConfig(otherAcct.Spec.Slug)} {
		if _, err := files.Stat(ctx, p); err == nil {
			t.Errorf("%s is still there once the limits are off", p)
		}
	}
	if obj, err = Settings.Get(ctx, e.Store, obj.ID); err != nil || len(obj.Status.Journals) != 0 {
		t.Errorf("the settings' status once the limits are off = %+v, %v", obj.Status, err)
	}

	// So does deleting the settings.
	e.MustApply(t, changeset.Request{Title: "Set the limits again", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Settings.Name(), ID: obj.ID, Spec: modulestest.JSON(t, SettingsSpec{Logs: LogSettings{Journals: true}}),
	}}})
	e.Settle(t)
	if _, err := files.Stat(ctx, journaldDropIn); err != nil {
		t.Errorf("the limits turned on again aren't written: %v", err)
	}
	e.MustApply(t, changeset.Request{Title: "Forget the settings", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Settings.Name(), ID: obj.ID,
	}}})
	e.Settle(t)
	for _, p := range []string{journaldDropIn, namespaceConfig(acct.Spec.Slug), namespaceConfig(otherAcct.Spec.Slug)} {
		if _, err := files.Stat(ctx, p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
}

// The registries' files become ranges of addresses by country, which look
// addresses up, and a file whose checksum doesn't match is left out.
func TestCountriesFromTheRegistries(t *testing.T) {
	file := `2|ripencc|20261018|5|19830101|20261017|+0000
ripencc|*|ipv4|*|3|summary
ripencc|DE|ipv4|198.19.160.0|4096|20100101|allocated|abc
ripencc|DE|ipv4|198.19.176.0|1024|20100101|assigned|abc
ripencc|NL|ipv4|203.0.113.0|256|20100101|allocated|def
ripencc|RU|ipv6|2001:db8:8000::|35|20100101|allocated|ghi
ripencc|ZZ|ipv4|198.19.240.0|4096|20100101|available|
`
	name, ranges, err := parseRegistry(strings.NewReader(file))
	if err != nil || name != "ripencc" || len(ranges) != 4 {
		t.Fatalf("parse = %q, %v, %v", name, ranges, err)
	}
	merged := mergeRanges(ranges)
	if len(merged) != 3 {
		t.Errorf("the touching German ranges weren't merged: %v", merged)
	}
	data, err := encodeGeo(merged)
	if err != nil {
		t.Fatal(err)
	}
	g, err := decodeGeo(data)
	if err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]string{
		"198.19.160.1": "DE", "198.19.179.255": "DE", "198.19.180.0": "", "203.0.113.77": "NL",
		"2001:db8:8000::1": "RU", "2001:db8:a000::1": "", "::ffff:203.0.113.5": "NL",
	} {
		if got := g.country(netip.MustParseAddr(addr)); got != want {
			t.Errorf("country(%s) = %q, want %q", addr, got, want)
		}
	}
	if _, err := decodeGeo([]byte("not gzip")); err == nil {
		t.Error("data that isn't the module's was read")
	}

	// Downloaded through the agent, checked against the checksums.
	for _, r := range registries {
		body := []byte(strings.ReplaceAll(file, "ripencc", r.Name))
		sum := md5.Sum(body)
		if r.Name == "apnic" {
			sum = md5.Sum([]byte("something else"))
		}
		sim.RegisterDownload(r.URL, body)
		sim.RegisterDownload(r.URL+".md5", fmt.Appendf(nil, "MD5 (delegated-%s-extended-latest) = %x\n", r.Name, sum))
	}
	e := newTestEnv(t)
	res, err := FetchCountryData.Call(context.Background(), e.Services.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Registries) != 4 || !strings.Contains(res.Failed["apnic"], "MD5") {
		t.Errorf("fetched %v, failed %v", res.Registries, res.Failed)
	}
}

// What a user agent says about a visitor, the names of bots, which
// requests are page views and where visitors came from.
func TestVisitorsFromTheirRequests(t *testing.T) {
	for ua, want := range map[string]agentInfo{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36":                             {DeviceDesktop, "Chrome", "Windows"},
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1": {DeviceMobile, "Safari", "iOS"},
		"Mozilla/5.0 (Linux; Android 15; SM-X710) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36":                              {DeviceTablet, "Chrome", "Android"},
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36 Edg/131.0":                {DeviceDesktop, "Edge", "macOS"},
		"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0":                                                                  {DeviceDesktop, "Firefox", "Linux"},
		"curl/8.11.0": {DeviceOther, "Other", "Other"},
	} {
		if got := parseAgent(ua); got != want {
			t.Errorf("parseAgent(%q) = %+v, want %+v", ua, got, want)
		}
	}
	for ua, want := range map[string]string{
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2)": "GPTBot",
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)":   "Googlebot",
		"Mozilla/5.0 (compatible; Google-Extended)":                                  "Google-Extended",
		"SomeNewCrawler/0.1 (+https://crawler.example)":                              "SomeNewCrawler",
		"":                     BotNoAgent,
		"Mozilla/5.0 (X11)":    BotOther,
		"python-requests/2.32": "python-requests",
	} {
		if got := botName(ua); got != want {
			t.Errorf("botName(%q) = %q, want %q", ua, got, want)
		}
	}
	for _, c := range []struct {
		method, path string
		status       int
		want         bool
	}{
		{"GET", "/", 200, true}, {"GET", "/blog/post", 304, true}, {"GET", "/style.css", 200, false},
		{"POST", "/checkout", 200, false}, {"GET", "/missing", 404, false}, {"GET", "/old", 301, false},
		{"GET", "/wp-json/wp/v2/posts", 200, false}, {"GET", "/files/report.v2", 200, true},
	} {
		if got := pageView(c.method, c.path, c.status); got != c.want {
			t.Errorf("pageView(%s %s %d) = %v", c.method, c.path, c.status, got)
		}
	}
	own := func(host string) bool { return host == "shop.example.com" }
	for ref, want := range map[string]string{
		"https://www.news.example/story?id=1": "news.example",
		"https://shop.example.com/cart":       "",
		"http://user:pw@forum.example:8080/":  "forum.example",
		"android-app://com.example.app/":      "com.example.app",
		"https://[2001:db8::1]:8443/":         "2001:db8::1",
		"https://bad host.example/":           "",
		"android-app://<script>/":             "",
		"":                                    "",
		"not a url":                           "",
	} {
		if got := referrerHost(ref, own); got != want {
			t.Errorf("referrerHost(%q) = %q, want %q", ref, got, want)
		}
	}
}

// Forecasts fit a line to how a value grew, and only trust one that fits.
func TestForecasts(t *testing.T) {
	now := start
	var growing, noisy []TimedValue
	for i := range 48 {
		at := now.Add(time.Duration(i-48) * time.Hour)
		growing = append(growing, TimedValue{T: at, V: 20e9 + float64(i)*1e9})
		v := 50e9
		if i%2 == 0 {
			v = 70e9
		}
		noisy = append(noisy, TimedValue{T: at, V: v})
	}
	f, ok := forecastFull(growing, 100e9, now)
	// 68 GB of 100 GB by now, growing 24 GB a day: full in a day and a third.
	if !ok || f.PerDay < 23e9 || f.PerDay > 25e9 || f.Days < 1.2 || f.Days > 1.5 || f.Confidence < 0.99 {
		t.Errorf("forecast = %+v, %v", f, ok)
	}
	if f, ok := forecastFull(noisy, 100e9, now); ok {
		t.Errorf("a value that doesn't grow was forecast: %+v", f)
	}
	if _, ok := forecastFull(growing[:4], 100e9, now); ok {
		t.Error("four hours were enough for a forecast")
	}
	var leak, steady []TimedValue
	for i := range 24 {
		at := now.Add(time.Duration(i-24) * time.Hour)
		leak = append(leak, TimedValue{T: at, V: 200e6 + float64(i)*10e6})
		steady = append(steady, TimedValue{T: at, V: 400e6})
	}
	if from, to, ok := creeping(leak); !ok || to-from < 200e6 {
		t.Errorf("creeping(leak) = %v, %v, %v", from, to, ok)
	}
	if _, _, ok := creeping(steady); ok {
		t.Error("steady memory was said to creep")
	}
}

// The access log archive keeps a site's entries in a compressed file a
// day, searches them newest first, and drops what is older than kept.
func TestAccessLogArchive(t *testing.T) {
	a := newArchive(t.TempDir(), &archiveState{}, slog.New(slog.DiscardHandler))
	site := store.NewID("site")
	day1, day2 := start.Add(-24*time.Hour), start
	entry := func(at time.Time, path string, status int) edge.AccessEntry {
		return edge.AccessEntry{Time: at, Host: "shop.example.com", Method: "GET", Path: path, Status: status, Bytes: 100, IP: "198.51.100.7", UserAgent: "Firefox"}
	}
	if err := a.Append(site, []edge.AccessEntry{entry(day1, "/a", 200), entry(day2, "/b", 404)}); err != nil {
		t.Fatal(err)
	}
	// A minute later, another member of today's file.
	if err := a.Append(site, []edge.AccessEntry{entry(day2.Add(time.Minute), "/checkout", 500), entry(day2.Add(2*time.Minute), "/c", 200)}); err != nil {
		t.Fatal(err)
	}
	got, err := a.Search(site, AccessQuery{})
	if err != nil || len(got) != 4 || got[0].Path != "/c" || got[3].Path != "/a" {
		t.Fatalf("search = %+v, %v", got, err)
	}
	if got, _ := a.Search(site, AccessQuery{Status: 5}); len(got) != 1 || got[0].Path != "/checkout" {
		t.Errorf("5xx = %+v", got)
	}
	if got, _ := a.Search(site, AccessQuery{Grep: "CHECK"}); len(got) != 1 {
		t.Errorf("grep = %+v", got)
	}
	if got, _ := a.Search(site, AccessQuery{Limit: 2}); len(got) != 2 || got[0].Path != "/c" || got[1].Path != "/checkout" {
		t.Errorf("the newest two = %+v", got)
	}
	if got, _ := a.Search(site, AccessQuery{From: day2.Truncate(24 * time.Hour)}); len(got) != 3 {
		t.Errorf("today's = %+v", got)
	}
	days, err := a.Days(site)
	if err != nil || len(days) != 2 || days[0].Size == 0 {
		t.Errorf("days = %+v, %v", days, err)
	}
	if err := a.Prune(day2, 0); err != nil {
		t.Fatal(err)
	}
	if days, _ := a.Days(site); len(days) != 1 || days[0].Day != day2.Format(time.DateOnly) {
		t.Errorf("after pruning = %+v", days)
	}
	if _, err := a.Search(store.ID("../../etc"), AccessQuery{}); err == nil {
		t.Error("a path was taken for a site")
	}
	if err := a.Forget(site); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Search(site, AccessQuery{}); len(got) != 0 {
		t.Errorf("a forgotten site's log = %+v", got)
	}
}

// What account archives brought of a site's access logs is read with the
// site's own, a day from all its files, newest first by time wherever an
// entry is; appends never touch it, and pruning drops it with its days.
func TestAccessLogArchiveWithImports(t *testing.T) {
	a := newArchive(t.TempDir(), &archiveState{}, slog.New(slog.DiscardHandler))
	site := store.NewID("site")
	entry := func(at time.Time, path string) edge.AccessEntry {
		return edge.AccessEntry{Time: at, Host: "shop.example.com", Method: "GET", Path: path, Status: 200, IP: "198.51.100.7"}
	}
	// What the site logged since it was made, today.
	if err := a.Append(site, []edge.AccessEntry{entry(start.Add(40*time.Minute), "/new"), entry(start.Add(50*time.Minute), "/newer")}); err != nil {
		t.Fatal(err)
	}
	// What two imports brought: the archive's today and yesterday, and,
	// a level deeper, what an earlier import had brought the site that
	// was exported.
	write := func(rel string, entries ...edge.AccessEntry) {
		t.Helper()
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		enc := json.NewEncoder(zw)
		for _, e := range entries {
			if err := enc.Encode(e); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(a.dir, string(site), rel)
		if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, buf.Bytes(), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	today, yesterday, before := start.Format(time.DateOnly), start.AddDate(0, 0, -1).Format(time.DateOnly), start.AddDate(0, 0, -2).Format(time.DateOnly)
	// One entry of the archive is later than some the site logged, as a
	// clock that was ahead leaves it.
	write(importedDir+"/"+today+dayFile, entry(start.Add(10*time.Minute), "/archived"), entry(start.Add(45*time.Minute), "/archived-late"))
	write(importedDir+"/"+yesterday+dayFile, entry(start.AddDate(0, 0, -1), "/yesterday"))
	write(importedDir+"/"+importedDir+"/"+before+dayFile, entry(start.AddDate(0, 0, -2), "/before"))

	got, err := a.Search(site, AccessQuery{})
	paths := make([]string, 0, len(got))
	for _, e := range got {
		paths = append(paths, e.Path)
	}
	if want := []string{"/newer", "/archived-late", "/new", "/archived", "/yesterday", "/before"}; err != nil || !slices.Equal(paths, want) {
		t.Fatalf("search = %v, %v, want %v", paths, err, want)
	}
	got, err = a.Search(site, AccessQuery{Limit: 2})
	if err != nil || len(got) != 2 || got[0].Path != "/newer" || got[1].Path != "/archived-late" {
		t.Errorf("the newest two = %+v, %v", got, err)
	}
	days, err := a.Days(site)
	if err != nil || len(days) != 3 || days[2].Day != today {
		t.Fatalf("days = %+v, %v", days, err)
	}
	own, _ := os.Stat(filepath.Join(a.dir, string(site), today+dayFile))
	brought, _ := os.Stat(filepath.Join(a.dir, string(site), importedDir, today+dayFile))
	if days[2].Size != own.Size()+brought.Size() {
		t.Errorf("today takes %d bytes, want %d", days[2].Size, own.Size()+brought.Size())
	}

	// Appending today adds to the site's own file alone.
	if err := a.Append(site, []edge.AccessEntry{entry(start.Add(55*time.Minute), "/newest")}); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.Stat(filepath.Join(a.dir, string(site), importedDir, today+dayFile)); again.Size() != brought.Size() {
		t.Error("an append changed what the archive brought")
	}

	// Pruning drops the old days wherever they are, and the directories
	// they leave empty.
	if err := a.Prune(start, 0); err != nil {
		t.Fatal(err)
	}
	if days, _ := a.Days(site); len(days) != 1 || days[0].Day != today {
		t.Errorf("after pruning = %+v", days)
	}
	if _, err := os.Stat(filepath.Join(a.dir, string(site), importedDir, importedDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("pruning left an empty directory: %v", err)
	}
	if got, _ := a.Search(site, AccessQuery{}); len(got) != 5 {
		t.Errorf("today after pruning = %+v", got)
	}
}

// Appends to one day's file at once don't interleave, every entry is
// read back, and no lock is left once they're done.
func TestAccessLogAppendsAtOnce(t *testing.T) {
	a := newArchive(t.TempDir(), &archiveState{}, slog.New(slog.DiscardHandler))
	site := store.NewID("site")
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 20 {
				e := edge.AccessEntry{Time: start.Add(time.Duration(w*20+i) * time.Second), Host: "shop.example.com", Method: "GET",
					Path: fmt.Sprintf("/%d/%d", w, i), Status: 200, IP: "198.51.100.7"}
				if err := a.Append(site, []edge.AccessEntry{e}); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	got, err := a.Search(site, AccessQuery{Limit: 1000})
	if err != nil || len(got) != 160 {
		t.Errorf("read back %d entries, %v", len(got), err)
	}
	if n := a.state.locks.held(); n != 0 {
		t.Errorf("%d locks are left", n)
	}
}

// A flood of requests to one site costs that site its older days, and the
// others nothing; what one day of it holds has an end too.
func TestAccessLogArchiveMakesRoom(t *testing.T) {
	const most = 400_000
	a := newArchive(t.TempDir(), &archiveState{}, slog.New(slog.DiscardHandler))
	a.room = func(int64) int64 { return most }
	quiet, flooded := store.NewID("site"), store.NewID("site")
	random := rand.New(rand.NewPCG(1, 2))
	flood := func(day int) {
		t.Helper()
		for m := range 60 {
			var entries []edge.AccessEntry
			for range 50 {
				entries = append(entries, edge.AccessEntry{Time: start.AddDate(0, 0, day).Add(time.Duration(m) * time.Second), Host: "shop.example.com",
					Method: "GET", Path: fmt.Sprintf("/%x%x%x%x", random.Uint64(), random.Uint64(), random.Uint64(), random.Uint64()), Status: 404, IP: "198.51.100.7"})
			}
			if err := a.Append(flooded, entries); err != nil {
				t.Fatal(err)
			}
		}
	}
	size := func() (int64, int64) {
		t.Helper()
		files, err := a.files()
		if err != nil {
			t.Fatal(err)
		}
		var all, largest int64
		for _, f := range files {
			all += f.Size
			largest = max(largest, f.Size)
		}
		return all, largest
	}
	if err := a.Append(quiet, []edge.AccessEntry{{Time: start, Host: "blog.example.com", Method: "GET", Path: "/", Status: 200}}); err != nil {
		t.Fatal(err)
	}
	for day := range 20 {
		flood(day)
		if err := a.Trim(); err != nil {
			t.Fatal(err)
		}
		all, largest := size()
		if used, err := a.used(); err != nil || used != all || all > most {
			t.Fatalf("on day %d the files take %d bytes, counted as %d, %v", day, all, used, err)
		}
		if largest < most/dayShare || largest > most/dayShare+5000 {
			t.Fatalf("on day %d a day's file takes %d bytes", day, largest)
		}
	}
	if got, err := a.Search(quiet, AccessQuery{}); err != nil || len(got) != 1 {
		t.Errorf("the quiet site's log = %+v, %v", got, err)
	}
	days, err := a.Days(flooded)
	if err != nil || len(days) < 5 || len(days) > 10 || days[len(days)-1].Day != start.AddDate(0, 0, 19).Format(time.DateOnly) {
		t.Errorf("the flooded site's days = %+v, %v", days, err)
	}
	// What is removed some other way is counted again.
	if err := a.Forget(flooded); err != nil {
		t.Fatal(err)
	}
	all, _ := size()
	if used, err := a.used(); err != nil || used != all || all == 0 {
		t.Errorf("once it is gone the files take %d bytes, counted as %d, %v", all, used, err)
	}
}

// Every metric's Prometheus name ends with its unit once, and no two
// metrics share a name.
func TestPrometheusNames(t *testing.T) {
	for info, want := range map[MetricInfo]string{
		{Name: MetricCPU, Unit: UnitPercent}:           "racksail_system_cpu_percent",
		{Name: MetricMemoryPercent, Unit: UnitPercent}: "racksail_system_memory_percent",
		{Name: MetricFSPercent, Unit: UnitPercent}:     "racksail_system_fs_percent",
		{Name: MetricFSUsed, Unit: UnitBytes}:          "racksail_system_fs_used_bytes",
		{Name: MetricNetRx, Unit: UnitBytesSec}:        "racksail_system_net_rx_bytes_per_second",
		{Name: MetricLoad, Unit: UnitLoad}:             "racksail_system_load",
	} {
		if got := promName(info); got != want {
			t.Errorf("promName(%s) = %q, want %q", info.Name, got, want)
		}
	}
	seen := map[string]string{}
	for _, info := range Metrics {
		name := promName(info)
		for _, unit := range []string{"percent", "bytes", "per_second", "milliseconds", "seconds"} {
			if strings.HasSuffix(name, "_"+unit+"_"+unit) {
				t.Errorf("%s is named %s, with its unit twice", info.Name, name)
			}
		}
		if other, ok := seen[name]; ok {
			t.Errorf("%s and %s are both named %s", info.Name, other, name)
		}
		seen[name] = info.Name
	}
}

// The Prometheus format, as Prometheus reads it.
func TestPrometheusText(t *testing.T) {
	var b bytes.Buffer
	err := writePrometheus(&b, []promFamily{
		{Name: "racksail_system_cpu_percent", Help: "The share of the server's CPU time spent working", Type: "gauge", Samples: []promSample{{Value: 23.5}}},
		{Name: "racksail_edge_requests_per_second", Help: "Requests the edge answered\nfor a site", Type: "gauge", Samples: []promSample{
			{Labels: map[string]string{"target": "site_1", "owner": "account:acct_1"}, Value: 1.25},
			{Labels: map[string]string{"target": `a "quoted" \ name`}, Value: 0},
		}},
		{Name: "racksail_monitoring_rounds_total", Help: "Rounds", Type: "counter", Samples: []promSample{{Value: 42}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "prometheus.txt", b.Bytes())
}

// The endpoint and the export send what monitoring records, and an export
// that fails says so until the collector answers again.
func TestPrometheusAndOpenTelemetry(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	e.minutes(t, 2)

	resp := e.api(t, e.Admin).Get("/api/v1/monitoring/prometheus")
	if resp.Code != http.StatusOK || !strings.HasPrefix(resp.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("prometheus = %d %s", resp.Code, resp.Header())
	}
	for _, want := range []string{"# TYPE racksail_system_cpu_percent gauge", "racksail_system_memory_percent ", "racksail_monitoring_rounds_total 2"} {
		if !strings.Contains(resp.Body.String(), want) {
			t.Errorf("the endpoint lacks %q:\n%s", want, resp.Body)
		}
	}
	if body := resp.Body.String(); strings.Contains(body, "_percent_percent") {
		t.Errorf("the endpoint names a metric with its unit twice:\n%s", body)
	}
	if resp := e.api(t, e.owner()).Get("/api/v1/monitoring/prometheus"); resp.Code != http.StatusForbidden {
		t.Errorf("an account's owner reading every metric = %d", resp.Code)
	}

	var mu sync.Mutex
	var bodies [][]byte
	var auth []string
	failing := true
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, body)
		auth = append(auth, r.Header.Get("Authorization"))
		if r.URL.Path != "/v1/metrics" || failing {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()
	e.m.client = collector.Client()
	cs := e.MustApply(t, changeset.Request{Title: "Send metrics to the collector", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(),
		Spec:    modulestest.JSON(t, SettingsSpec{Export: ExportSettings{OTel: &OTelExport{Endpoint: collector.URL}}}),
		Secrets: map[string]string{"export.otel.headers": "Authorization: Bearer s3cret"},
	}}})
	e.Settle(t)
	id := cs.Changes[0].ID

	e.m.exporter.tick(ctx, e.advance(time.Minute))
	if got := e.eventsOf(t, EventExportFailed); len(got) != 1 {
		t.Fatalf("export.failed events = %+v", got)
	}
	obj, _ := Settings.Get(ctx, e.Store, id)
	if obj.Status.Export == nil || obj.Status.Export.LastError == "" || obj.Status.Export.FailingAt == nil {
		t.Errorf("the settings don't say the export fails: %+v", obj.Status.Export)
	}

	mu.Lock()
	failing = false
	mu.Unlock()
	e.m.exporter.tick(ctx, e.advance(time.Minute))
	if got := e.eventsOf(t, EventExportRecovered); len(got) != 1 {
		t.Errorf("export.recovered events = %+v", got)
	}
	obj, _ = Settings.Get(ctx, e.Store, id)
	if obj.Status.Export == nil || obj.Status.Export.LastError != "" || obj.Status.Export.LastAt == nil || obj.Status.Export.Points == 0 {
		t.Errorf("the settings' export status = %+v", obj.Status.Export)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 || auth[1] != "Bearer s3cret" {
		t.Fatalf("the collector got %d exports, with %v", len(bodies), auth)
	}
	var sent struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []struct {
					Name  string `json:"name"`
					Gauge *struct {
						DataPoints []json.RawMessage `json:"dataPoints"`
					} `json:"gauge"`
					Sum *struct {
						IsMonotonic bool `json:"isMonotonic"`
					} `json:"sum"`
				} `json:"metrics"`
			} `json:"scopeMetrics"`
		} `json:"resourceMetrics"`
	}
	if err := json.Unmarshal(bodies[1], &sent); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, m := range sent.ResourceMetrics[0].ScopeMetrics[0].Metrics {
		names[m.Name] = true
		if m.Name == "racksail.monitoring.rounds.total" && (m.Sum == nil || !m.Sum.IsMonotonic) {
			t.Errorf("a counter went as %+v", m)
		}
	}
	if !names["racksail.system.cpu.percent"] || !names["racksail.monitoring.rounds.total"] {
		t.Errorf("the export's metrics = %v", names)
	}
}

// The server's journal is its admins', and an account's namespace is for
// whoever may see the account.
func TestLogsOfTheServerAndOfAnAccount(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	acct, err := account.Kind.Get(ctx, e.Store, e.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	units := e.Machine.Backend().Units
	unit := "racksail-site-shop.service"
	content := "[Unit]\nDescription=shop\n\n[Service]\nExecStart=/usr/bin/sleep infinity\nLogNamespace=" + acct.Spec.Slug + "\n"
	if err := units.WriteUnit(ctx, unit, []byte(content)); err != nil {
		t.Fatal(err)
	}
	e.Machine.Log(unit, system.PriorityError, "PHP Fatal error: Allowed memory size exhausted")
	e.Machine.Log("ssh.service", system.PriorityInfo, "Accepted publickey for ann from 198.51.100.7")

	owner := e.api(t, e.owner())
	resp := owner.Get("/api/v1/monitoring/logs?account=" + string(e.scope.ID) + "&level=error")
	if resp.Code != http.StatusOK {
		t.Fatalf("the account's logs = %d %s", resp.Code, resp.Body)
	}
	page := decode[LogPage](t, resp.Body.Bytes())
	if len(page.Lines) != 1 || page.Lines[0].Level != "error" || page.Namespace != acct.Spec.Slug || !strings.Contains(page.Lines[0].Message, "memory size") {
		t.Errorf("the account's logs = %s", resp.Body)
	}
	if resp := owner.Get("/api/v1/monitoring/logs"); resp.Code != http.StatusForbidden {
		t.Errorf("the owner reading the server's journal = %d", resp.Code)
	}
	other := e.Account(t)
	if resp := owner.Get("/api/v1/monitoring/logs?account=" + string(other.ID)); resp.Code != http.StatusNotFound && resp.Code != http.StatusForbidden {
		t.Errorf("the owner reading another account's journal = %d", resp.Code)
	}

	admin := e.api(t, e.Admin)
	resp = admin.Get("/api/v1/monitoring/logs?unit=ssh.service&grep=publickey&newest=true")
	page = decode[LogPage](t, resp.Body.Bytes())
	if resp.Code != http.StatusOK || len(page.Lines) != 1 || page.Lines[0].Unit != "ssh.service" {
		t.Errorf("the server's journal = %d %s", resp.Code, resp.Body)
	}
	if resp := admin.Get("/api/v1/monitoring/logs?unit=not%20a%20unit"); resp.Code != http.StatusBadRequest && resp.Code != http.StatusUnprocessableEntity {
		t.Errorf("a unit that isn't one = %d %s", resp.Code, resp.Body)
	}
}

// writeHistory keeps hourly values of a series, as the rollups would have
// made them over the hours before.
func writeHistory(t *testing.T, ds *dataStore, key seriesKey, scope store.Scope, resource store.ID, last time.Time, values []TimedValue) {
	t.Helper()
	ctx := context.Background()
	err := ds.db.Write(ctx, func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO monitoring_series (name, target, labels, scope, resource, last) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (name, target, labels) DO UPDATE SET last = excluded.last RETURNING id`,
			key.Name, key.Target, key.Labels, scope.String(), string(resource), last.Unix()).Scan(&id); err != nil {
			return err
		}
		for _, v := range values {
			if _, err := tx.ExecContext(ctx, `INSERT INTO monitoring_rollups (series, res, t, n, sum, min, max) VALUES (?, ?, ?, 60, ?, ?, ?)`,
				id, resHour, v.T.Unix()/resHour*resHour, v.V*60, v.V, v.V); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Early warnings come from what monitoring records, without any rule:
// a disk forecast to fill up, memory creeping up, a spike of server
// errors, someone trying passwords and sudden outgoing mail.
func TestEarlyWarnings(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	e.minutes(t, 1)
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := e.clock()

	// The root filesystem grows towards full within a few days.
	e.m.col.mu.Lock()
	var root system.FSUsage
	for _, fs := range e.m.col.prev.System.Filesystems {
		if fs.Mount == "/" {
			root = fs
		}
	}
	e.m.col.mu.Unlock()
	capacity := float64(root.UsedBytes + root.FreeBytes)
	perHour := float64(root.FreeBytes) / 72
	var disk []TimedValue
	for i := range 48 {
		disk = append(disk, TimedValue{T: now.Add(time.Duration(i-48) * time.Hour), V: float64(root.UsedBytes) - perHour*float64(48-i)})
	}
	writeHistory(t, ds, seriesKey{Name: MetricFSUsed, Target: "/"}, store.ServerScope(), "", now, disk)

	// A site's process keeps taking more memory.
	shop := e.site(t, "shop", "shop.example.com")
	var leak []TimedValue
	for i := range 24 {
		leak = append(leak, TimedValue{T: now.Add(time.Duration(i-24) * time.Hour), V: 100e6 + float64(i)*20e6})
	}
	writeHistory(t, ds, seriesKey{Name: MetricResMemory, Target: string(shop.ID)}, e.scope, shop.ID, now, leak)

	// The site answers with many more server errors than usual.
	var samples []sample
	key := seriesKey{Name: MetricErrors, Target: string(shop.ID)}
	if err := ds.metrics.Write(ctx, now.Add(-12*time.Hour), []sample{{Key: key, Scope: e.scope, Resource: shop.ID, Value: 1}}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		samples = []sample{{Key: key, Scope: e.scope, Resource: shop.ID, Value: 8}}
		if err := ds.metrics.Write(ctx, now.Add(-time.Duration(i)*time.Minute), samples); err != nil {
			t.Fatal(err)
		}
	}

	// Someone tries passwords over SSH.
	for range 31 {
		e.Machine.Log("ssh.service", system.PriorityInfo, "Failed password for root from 203.0.113.9 port 40022 ssh2")
	}

	// Mailboxes suddenly send much more mail than they usually do, as the
	// mail module counts it.
	writeMailCounts(t, ds, now, 10, 40, 260, 640)

	if err := e.m.warnings.round(ctx, now); err != nil {
		t.Fatal(err)
	}
	list, err := activeWarnings(ctx, ds.db)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Warning{}
	for _, w := range list {
		got[w.ID] = w
	}
	if w, ok := got["disk_full:/"]; !ok || w.Forecast == nil || w.Forecast.Days > 4 || w.Values["capacity"] != capacity {
		t.Errorf("the disk warning = %+v (of %v)", w, list)
	}
	if w, ok := got["memory_creep:"+string(shop.ID)]; !ok || w.Scope != e.scope || w.Resource != shop.ID {
		t.Errorf("the memory warning = %+v", w)
	}
	if w, ok := got["error_spike:"+string(shop.ID)]; !ok || w.Values["errors"] != 40 {
		t.Errorf("the error spike = %+v", w)
	}
	if w, ok := got[WarnLoginAttack]; !ok || w.Values["ssh"] < 31 || !strings.Contains(w.Message, "203.0.113.9") {
		t.Errorf("the sign-in attack = %+v", w)
	}
	if w, ok := got["mail_volume"]; !ok || w.Values["messages"] != 640 || w.Values["usual"] != 10 || w.Name != "" {
		t.Errorf("the mail volume warning = %+v (of %v)", w, list)
	}
	if raised := e.eventsOf(t, EventWarningRaised); len(raised) != len(list) {
		t.Errorf("%d warnings, %d raised", len(list), len(raised))
	}

	// The account's owner sees the site's warnings, not the server's.
	resp := e.api(t, e.owner()).Get("/api/v1/monitoring/warnings")
	seen := decode[WarningList](t, resp.Body.Bytes()).Warnings
	for _, w := range seen {
		if w.Scope != e.scope {
			t.Errorf("the owner sees %s", w.ID)
		}
	}
	if len(seen) != 2 {
		t.Errorf("the owner sees %d warnings", len(seen))
	}

	// Turned off in the settings, a warning clears.
	e.MustApply(t, changeset.Request{Title: "No sign-in warnings", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, SettingsSpec{Warnings: WarningSettings{Off: []string{WarnLoginAttack}}}),
	}}})
	e.Settle(t)
	if err := e.m.warnings.round(ctx, e.advance(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if list, _ := activeWarnings(ctx, ds.db); slices.ContainsFunc(list, func(w Warning) bool { return w.Kind == WarnLoginAttack }) {
		t.Errorf("the sign-in warning still holds: %+v", list)
	}
}

// The warning about someone who keeps trying to sign in holds for as long as
// they do, also once the audit log counts their attempts together, and the
// security page lists them all.
func TestSignInWarningLasts(t *testing.T) {
	ctx := t.Context()
	e := newTestEnv(t)
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tried := 0
	try := func(n int) {
		t.Helper()
		for range n {
			tried++
			name := fmt.Sprintf("name%d", tried)
			if err := e.Services.Audit.Record(ctx, events.AuditRecord{Time: e.clock(), Action: events.SignInAction, Outcome: events.OutcomeFailed,
				Summary: "Sign in as " + name, Actor: auth.Actor{Type: auth.ActorUser, Name: name, Source: auth.SourceUI, IP: fmt.Sprintf("203.0.113.%d", tried%200)}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	warning := func() (Warning, bool) {
		t.Helper()
		if err := e.m.warnings.round(ctx, e.clock()); err != nil {
			t.Fatal(err)
		}
		list, err := activeWarnings(ctx, ds.db)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range list {
			if w.Kind == WarnLoginAttack {
				return w, true
			}
		}
		return Warning{}, false
	}
	// As the panel starts, there is only the audit log to go by.
	try(40)
	if w, ok := warning(); !ok || w.Values["panel"] != 40 || len(w.Sources) != 3 {
		t.Errorf("the warning of 40 sign-ins that failed before the module started is %+v, %v", w, ok)
	}
	stop := e.m.warnings.followSignIns()
	defer stop()
	for minute := range 120 {
		e.advance(time.Minute)
		try(20)
		if minute < 10 || minute%5 != 0 {
			continue
		}
		// Ten minutes of 20 each, and those of the one that runs.
		if w, ok := warning(); !ok || w.Values["panel"] != 220 || len(w.Sources) != 3 {
			t.Fatalf("after %d minutes of an attack, the warning is %+v, %v", minute+1, w, ok)
		}
	}
	// What the audit log counts together is a row of the security page too.
	list, err := e.m.securityEvents(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(list, func(ev SecurityEvent) bool { return ev.Kind == "sign_in" && ev.Source == "" && ev.Count > 500 }) {
		t.Errorf("the security page lists %d rows, none of them for many sign-ins", len(list))
	}

	e.advance(12 * time.Minute)
	if w, ok := warning(); ok {
		t.Errorf("once the attack is over, the warning is still %+v", w)
	}
}

// writeMailCounts writes the mail module's counts of the messages sent in
// the hour before each minute: usual every five minutes from six hours to
// an hour and five minutes ago, then the latest counts, one a minute up to
// now.
func writeMailCounts(t *testing.T, ds *dataStore, now time.Time, usual float64, latest ...float64) {
	t.Helper()
	ctx := context.Background()
	key := seriesKey{Name: mailSentHour}
	for at := now.Add(-6 * time.Hour); at.Before(now.Add(-64 * time.Minute)); at = at.Add(5 * time.Minute) {
		if err := ds.metrics.Write(ctx, at, []sample{{Key: key, Scope: store.ServerScope(), Value: usual}}); err != nil {
			t.Fatal(err)
		}
	}
	for i, v := range latest {
		at := now.Add(-time.Duration(len(latest)-1-i) * time.Minute)
		if err := ds.metrics.Write(ctx, at, []sample{{Key: key, Scope: store.ServerScope(), Value: v}}); err != nil {
			t.Fatal(err)
		}
	}
}

// Sudden mail is the mail module's count of the last hour against what an
// hour usually brings, once it knows what is usual, and only when enough
// went out to matter.
func TestSuddenMail(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		write  func(t *testing.T, ds *dataStore, now time.Time)
		raised bool
	}{
		{"four times the usual", func(t *testing.T, ds *dataStore, now time.Time) { writeMailCounts(t, ds, now, 50, 120, 210) }, true},
		{"what the server usually sends", func(t *testing.T, ds *dataStore, now time.Time) { writeMailCounts(t, ds, now, 400, 450, 500) }, false},
		{"too little to matter", func(t *testing.T, ds *dataStore, now time.Time) { writeMailCounts(t, ds, now, 1, 20, 60) }, false},
		{"nothing usual yet", func(t *testing.T, ds *dataStore, now time.Time) {
			for i := range 30 {
				at := now.Add(-time.Duration(30-i) * time.Minute)
				if err := ds.metrics.Write(ctx, at, []sample{{Key: seriesKey{Name: mailSentHour}, Scope: store.ServerScope(), Value: float64(20 * i)}}); err != nil {
					t.Fatal(err)
				}
			}
		}, false},
		{"a count that stopped", func(t *testing.T, ds *dataStore, now time.Time) {
			writeMailCounts(t, ds, now.Add(-30*time.Minute), 5, 900)
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newTestEnv(t)
			ds, err := e.m.store(ctx)
			if err != nil {
				t.Fatal(err)
			}
			now := e.clock()
			c.write(t, ds, now)
			found, err := e.m.warnings.mailVolume(ctx, ds, e.m.settings(ctx), now)
			if err != nil {
				t.Fatal(err)
			}
			if raised := len(found) == 1; raised != c.raised {
				t.Errorf("warnings = %+v", found)
			}
		})
	}

	// What the mail module reports is what the warning reads.
	e := newTestEnv(t)
	e.mail.Set(capabilities.MetricSample{Name: mailSentHour, Help: "Messages mailboxes sent in the last hour", Value: 7})
	e.minutes(t, 1)
	ds, _ := e.m.store(ctx)
	if got, err := ds.metrics.RecentTimes(ctx, seriesKey{Name: mailSentHour}, start); err != nil || len(got) != 1 || got[0].V != 7 {
		t.Errorf("the mail module's count = %+v, %v", got, err)
	}
}

// A service systemd restarts three times within a quarter of an hour is
// in a restart loop, until it stops restarting.
func TestRestartLoops(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	e.startUnit(t, "racksail-site-shop.service")
	e.targets.SetTargets(capabilities.MonitoringTarget{Name: "shop.example.com", Resource: store.NewID("tsite"), Kind: webSiteKind, Scope: e.scope,
		Units: []string{"racksail-site-shop.service"}})
	e.minutes(t, 1)
	ds, _ := e.m.store(ctx)
	looping := func() *Warning {
		t.Helper()
		if err := e.m.warnings.round(ctx, e.clock()); err != nil {
			t.Fatal(err)
		}
		list, err := activeWarnings(ctx, ds.db)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range list {
			if w.Kind == WarnRestartLoop {
				return &w
			}
		}
		return nil
	}
	if w := looping(); w != nil {
		t.Fatalf("a service that runs = %+v", w)
	}

	// Twice in five minutes isn't a loop yet.
	e.advance(5 * time.Minute)
	e.Machine.RestartAfterFailure("racksail-site-shop.service", 2)
	if w := looping(); w != nil {
		t.Errorf("two restarts = %+v", w)
	}
	// A third within the quarter of an hour is.
	e.advance(5 * time.Minute)
	e.Machine.RestartAfterFailure("racksail-site-shop.service", 1)
	w := looping()
	if w == nil || w.Values["restarts"] != 3 || w.Values["total"] != 3 || w.Name != "shop.example.com" || w.Scope != e.scope {
		t.Fatalf("three restarts = %+v", w)
	}
	if raised := e.eventsOf(t, EventWarningRaised); len(raised) != 1 || raised[0].Scope != e.scope {
		t.Errorf("raised = %+v", raised)
	}

	// Restarts more than a quarter of an hour ago are over.
	e.advance(20 * time.Minute)
	if w := looping(); w != nil {
		t.Errorf("a service that stopped restarting = %+v", w)
	}
	if cleared := e.eventsOf(t, EventWarningCleared); len(cleared) != 1 {
		t.Errorf("cleared = %+v", cleared)
	}
}

// Response times are kept as a histogram, from which half and 95 in 100
// answers are estimated within their bucket.
func TestResponseTimePercentiles(t *testing.T) {
	hist := make([]float64, len(durationBuckets)+1)
	for _, ms := range []float64{0.4, 0.8, 1.2, 3, 4, 7, 9, 30, 80, 600} {
		hist[durationBucket(ms)]++
	}
	if p50 := percentile(hist, 0.5); p50 > 5 {
		t.Errorf("p50 = %v, want within the first bucket of 5 ms", p50)
	}
	if p95 := percentile(hist, 0.95); p95 < 500 || p95 > 1000 {
		t.Errorf("p95 = %v, want within the bucket of 600 ms", p95)
	}
	slow := make([]float64, len(durationBuckets)+1)
	slow[len(slow)-1] = 3
	if p := percentile(slow, 0.5); p <= 5000 {
		t.Errorf("answers slower than the last bucket = %v", p)
	}
	if p := percentile(make([]float64, len(durationBuckets)+1), 0.5); p != 0 {
		t.Errorf("no answers = %v", p)
	}

	// Answers far under a millisecond read as such, to a tenth of one,
	// rather than spread over the first few milliseconds.
	fast := make([]float64, len(durationBuckets)+1)
	for range 100 {
		fast[durationBucket(0.2)]++
	}
	fast[durationBucket(0.8)] += 4
	if p50 := percentile(fast, 0.5); p50 < 0.1 || p50 > 0.25 {
		t.Errorf("p50 of answers of 0.2 ms = %v", p50)
	}
	if p95 := percentile(fast, 0.95); p95 > 0.3 {
		t.Errorf("p95 of answers of 0.2 ms = %v", p95)
	}
}

// A site's fast answers read as fast in its analytics, and an hour an
// earlier version counted in the legacy buckets carries on in today's.
func TestFastAnswersInAnalytics(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	shop := e.site(t, "shop", "shop.example.com")
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	legacy := func(hour int64, answers int64) {
		hist, _ := json.Marshal([]int64{answers, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
		if err := ds.db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO monitoring_site_hours (site, hour, requests, pageviews, visitors, bytes, s2xx, s3xx, s4xx, s5xx, dur_sum, dur_hist, bots, bot_bytes)
				VALUES (?, ?, ?, 0, 0, 0, ?, 0, 0, 0, ?, ?, 0, 0)`, string(shop.ID), hour, answers, answers, float64(answers)*2, string(hist))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	legacy(start.Add(-time.Hour).Unix(), 10)
	legacy(start.Unix(), 2)
	at := e.clock().Add(10 * time.Second)
	for i := range 20 {
		en := edge.AccessEntry{Time: at.Add(time.Duration(i) * time.Second), Route: "site", Host: "shop.example.com", Method: http.MethodGet,
			Path: "/", Status: 200, DurationMS: 0.2, IP: "203.0.113.5"}
		e.edge.served(shop.ID, en)
	}
	e.minutes(t, 1)

	var raw string
	if err := ds.db.Reader().QueryRowContext(ctx, `SELECT dur_hist FROM monitoring_site_hours WHERE site = ? AND hour = ?`, string(shop.ID), start.Unix()).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var hist []int64
	if err := json.Unmarshal([]byte(raw), &hist); err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, n := range hist {
		total += n
	}
	if len(hist) != len(durationBuckets)+1 || total != 22 || hist[durationBucket(0.2)] < 20 {
		t.Errorf("the hour carried on = %v", hist)
	}

	owner := e.api(t, e.owner())
	for _, from := range []time.Time{start, start.Add(-time.Hour)} {
		resp := owner.Get("/api/v1/monitoring/sites/" + string(shop.ID) + "/analytics?from=" + url.QueryEscape(from.Format(time.RFC3339)))
		a := decode[AnalyticsReport](t, resp.Body.Bytes())
		if resp.Code != http.StatusOK || a.Totals.P50MS < 0.1 || a.Totals.P50MS > 0.25 {
			t.Errorf("from %s: p50 = %v, want about 0.2 ms: %s", from, a.Totals.P50MS, resp.Body)
		}
	}
}

// Hours counted in the legacy buckets, by an earlier version or in an
// older backup, read in today's buckets with nothing lost or made up.
func TestLegacyResponseTimes(t *testing.T) {
	legacy := []int64{50, 4, 3, 0, 0, 0, 0, 0, 0, 0, 2}
	got := durationCounts(legacy)
	var total float64
	for _, n := range got {
		total += n
	}
	if total != 59 {
		t.Errorf("the legacy hour reads %v answers, want 59", total)
	}
	// The first legacy bucket, up to 5 ms, is spread over today's buckets
	// up to 5 ms by their widths; the others are today's buckets.
	if first := got[durationBucket(0.05)]; math.Abs(first-1) > 1e-9 {
		t.Errorf("answers up to 0.1 ms = %v, want 1 of the 50 up to 5 ms", first)
	}
	if got[durationBucket(7)] != 4 || got[durationBucket(20)] != 3 || got[len(got)-1] != 2 {
		t.Errorf("the legacy hour in today's buckets = %v", got)
	}
	if p := percentile(got, 0.5); p > 5 {
		t.Errorf("p50 of a legacy hour = %v, want within its first bucket", p)
	}
	// Today's histograms read as they are.
	today := make([]int64, len(durationBuckets)+1)
	today[1] = 7
	if got := durationCounts(today); got[1] != 7 {
		t.Errorf("today's hour = %v", got)
	}

	// An hour still being counted carries on in today's buckets, whole.
	whole := currentHist(legacy)
	if len(whole) != len(durationBuckets)+1 {
		t.Fatalf("the hour carried on = %v", whole)
	}
	var n int64
	for _, c := range whole {
		n += c
	}
	if n != 59 || whole[durationBucket(7)] != 4 || whole[len(whole)-1] != 2 {
		t.Errorf("the hour carried on = %v", whole)
	}
	for i, c := range whole[:durationBucket(5)+1] {
		if exact := durationCounts(legacy)[i]; math.Abs(float64(c)-exact) >= 1 {
			t.Errorf("bucket %d carries %d answers, want about %v", i, c, exact)
		}
	}
}

// The cursor keeps the entries within the overlap before the newest it
// read, those of earlier reads among them, and drops what is older, so it
// stays small however long a site is read; one too busy for its limit
// keeps the newest and counts what is older as read.
func TestAccessCursor(t *testing.T) {
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	step := func(cur accessCursor, limit int, seconds ...int) accessCursor {
		var entries []edge.AccessEntry
		var prints []uint64
		for _, s := range seconds {
			e := edge.AccessEntry{Time: at(s), Path: fmt.Sprintf("/%d", s), Status: 200}
			entries = append(entries, e)
			prints = append(prints, fingerprint(e))
		}
		return cur.advance(entries, prints, limit)
	}
	seen := func(c accessCursor) []int {
		var out []int
		for _, s := range c.Seen {
			out = append(out, int(time.Unix(0, s.T).Sub(start)/time.Second))
		}
		return out
	}
	cur := step(accessCursor{}, maxCursorEntries, 0, 5, 12, 20)
	if !cur.T.Equal(at(20)) || !slices.Equal(seen(cur), []int{12, 20}) || !cur.Floor.IsZero() {
		t.Errorf("after the first read = %v %v", cur.T, seen(cur))
	}
	// The newest moves the overlap on.
	cur = step(cur, maxCursorEntries, 15, 28)
	if !cur.T.Equal(at(28)) || !slices.Equal(seen(cur), []int{20, 28}) {
		t.Errorf("after the second read = %v %v", cur.T, seen(cur))
	}
	// An entry that came late, within the overlap, joins what was read.
	cur = step(cur, maxCursorEntries, 25)
	if !cur.T.Equal(at(28)) || !slices.Equal(seen(cur), []int{20, 25, 28}) {
		t.Errorf("after a late entry = %v %v", cur.T, seen(cur))
	}
	// Past the limit, the newest stay and what is older counts as read.
	busy := step(accessCursor{}, 3, 30, 31, 32, 33, 34, 35)
	if !slices.Equal(seen(busy), []int{33, 34, 35}) || !busy.Floor.Equal(at(32).Add(time.Nanosecond)) {
		t.Errorf("a busy site's cursor = %v, from %v", seen(busy), busy.Floor)
	}
	// The floor stays while it is within the overlap, and goes after.
	if next := step(busy, 10, 36); !next.Floor.Equal(busy.Floor) || !slices.Equal(seen(next), []int{33, 34, 35, 36}) {
		t.Errorf("the floor within the overlap = %v %v", next.Floor, seen(next))
	}
	if next := step(busy, 10, 50); !next.Floor.IsZero() || !slices.Equal(seen(next), []int{50}) {
		t.Errorf("the floor past the overlap = %v %v", next.Floor, seen(next))
	}
}

// Reading a site's access log again over the overlap counts what came in
// late once and what was read already not again, however many rounds it
// takes.
func TestAccessLogsAreCountedOnce(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	shop := e.site(t, "shop", "shop.example.com")
	at := e.clock().Add(10 * time.Second)
	for i := range 5 {
		e.edge.served(shop.ID, entry(at.Add(time.Duration(i)*time.Second), "203.0.113.5", fmt.Sprintf("/%d", i), 200, firefox))
	}
	e.minutes(t, 1)
	// One that came in late, a few seconds before the newest read.
	e.edge.served(shop.ID, entry(at.Add(2500*time.Millisecond), "203.0.113.6", "/late", 200, firefox))
	for range 3 {
		e.minutes(t, 1)
	}
	ds, _ := e.m.store(ctx)
	report, err := e.m.siteAnalytics(ctx, ds, shop.ID, start, e.clock().Add(time.Hour))
	if err != nil || report.Totals.Requests != 6 {
		t.Errorf("requests = %+v, %v", report.Totals, err)
	}
	raw, ok, err := readCursor(ctx, ds.db, "access:"+string(shop.ID))
	if err != nil || !ok {
		t.Fatal(err)
	}
	var cur accessCursor
	if err := json.Unmarshal([]byte(raw), &cur); err != nil || len(cur.Seen) != 6 {
		t.Errorf("the cursor = %s", raw)
	}
}

// Strangers make up the pages they ask for, where they come from and who
// they are, so a day of a site's analytics holds only so much of each: what
// was asked for the most.
func TestAnalyticsHoldSoMuchADay(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	shop := e.site(t, "shop", "shop.example.com")
	e.MustApply(t, e.analyticsRequest(t, shop.ID))
	e.m.ingest.limits = dayLimits{values: map[string]int{DimPage: 10, DimReferrer: 4, DimBot: 3}, visitors: 30}
	at := e.clock().Add(5 * time.Second)
	serve := func(path, ua, ref string) {
		en := entry(at, "203.0.113.5", path, 200, ua)
		en.Referer = ref
		e.edge.served(shop.ID, en)
		at = at.Add(10 * time.Millisecond)
	}
	for range 2 {
		for i := range 500 {
			serve(fmt.Sprintf("/made-up/%d", at.UnixNano()), fmt.Sprintf("Mozilla/5.0 Firefox/%d", at.UnixNano()), fmt.Sprintf("https://www.s%d.example/", at.UnixNano()))
			serve("/", fmt.Sprintf("bot%dbot/1.0", at.UnixNano()), "")
			if i%10 == 0 {
				serve("/", firefox, "https://search.example/")
				serve("/", google, "")
			}
		}
		e.minutes(t, 1)
		at = e.clock().Add(5 * time.Second)
	}
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := ds.db.Reader().QueryRowContext(ctx, q, append([]any{string(shop.ID)}, args...)...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for dim, most := range map[string]int{DimPage: 10, DimReferrer: 4, DimBot: 4} {
		if n := rows(`SELECT count(*) FROM monitoring_site_days WHERE site = ? AND dim = ?`, dim); n != most {
			t.Errorf("%d values of %s are kept, want %d", n, dim, most)
		}
	}
	if n := rows(`SELECT count(*) FROM monitoring_visitors WHERE site = ?`); n != 30 {
		t.Errorf("%d visitors are kept", n)
	}
	report, err := e.m.siteAnalytics(ctx, ds, shop.ID, start, e.clock().Add(time.Hour))
	if err != nil || report.Totals.Requests != 2200 || report.Totals.Pageviews != 1100 || report.Totals.Visitors != 30 {
		t.Errorf("totals = %+v, %v", report.Totals, err)
	}
	if report.Pages[0].Key != "/" || report.Pages[0].Hits != 100 {
		t.Errorf("pages = %+v", report.Pages)
	}
	if !slices.ContainsFunc(report.Referrers, func(b Breakdown) bool { return b.Key == "search.example" && b.Hits == 100 }) {
		t.Errorf("referrers = %+v", report.Referrers)
	}
	bots, err := e.m.siteBots(ctx, ds, site{ID: shop.ID}, start, e.clock().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]int64{}
	var sum int64
	for _, b := range bots.Bots {
		named[b.Name] += b.Requests
		sum += b.Requests
	}
	if named["Googlebot"] != 100 || named[BotOther] != 998 || sum != 1100 {
		t.Errorf("bots = %+v", bots.Bots)
	}
}

// A round holds only so much of a busy site's log, the newest of it.
func TestRoundsHoldSoMuch(t *testing.T) {
	e := newTestEnv(t)
	shop := e.site(t, "shop", "shop.example.com")
	long := strings.Repeat("x", 10<<10)
	entries := make([]edge.AccessEntry, 3*ingestPage)
	for i := range entries {
		entries[i] = entry(start.Add(time.Duration(i)*time.Millisecond), "203.0.113.5", "/", 200, long)
	}
	e.edge.served(shop.ID, entries...)
	got, err := e.m.ingest.read(context.Background(), e.edge, shop.ID, start)
	if err != nil || len(got) < ingestPage || len(got) > 2*ingestPage || !got[len(got)-1].Time.Equal(entries[len(entries)-1].Time) {
		t.Errorf("a round read %d entries of %d, %v", len(got), len(entries), err)
	}
}

// A round whose write fails leaves nothing behind: the next one reads the
// same entries again, and counts and archives them once.
func TestAFailedRoundIsReadAgain(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	shop := e.site(t, "shop", "shop.example.com")
	at := e.clock().Add(10 * time.Second)
	for i := range 3 {
		e.edge.served(shop.ID, entry(at.Add(time.Duration(i)*time.Second), "203.0.113.5", fmt.Sprintf("/%d", i), 502, firefox))
	}
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fail := func(on bool) {
		t.Helper()
		q := `DROP TRIGGER monitoring_test_fail`
		if on {
			q = `CREATE TRIGGER monitoring_test_fail BEFORE INSERT ON monitoring_cursors WHEN NEW.name LIKE 'access:%'
				BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`
		}
		if err := ds.db.Write(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, q); return err }); err != nil {
			t.Fatal(err)
		}
	}
	fail(true)
	if err := e.m.ingest.round(ctx, e.advance(time.Minute)); err == nil {
		t.Fatal("a round whose write failed went well")
	}
	if got, _ := e.m.archive(ds).Search(shop.ID, AccessQuery{Limit: 100}); len(got) != 0 {
		t.Errorf("a failed round archived %d entries", len(got))
	}
	e.m.ingest.mu.Lock()
	counted := len(e.m.ingest.minutes)
	e.m.ingest.mu.Unlock()
	if counted != 0 {
		t.Errorf("a failed round counted %d minutes", counted)
	}

	fail(false)
	e.minutes(t, 2)
	if got, err := e.m.archive(ds).Search(shop.ID, AccessQuery{Limit: 100}); err != nil || len(got) != 3 {
		t.Errorf("archived %d entries, %v", len(got), err)
	}
	errs, err := ds.metrics.Recent(ctx, seriesKey{Name: MetricErrors, Target: string(shop.ID)}, start)
	var sum float64
	for _, v := range errs {
		sum += v
	}
	if err != nil || sum != 3 {
		t.Errorf("server errors = %v, %v", errs, err)
	}
}

// A day's salt is a file only the panel reads, out of the database that
// backups of the server copy: it is kept across restarts and goes after
// its day.
func TestSaltsStayOnTheServer(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	shop := e.site(t, "shop", "shop.example.com")
	e.MustApply(t, e.analyticsRequest(t, shop.ID))
	e.edge.served(shop.ID, entry(e.clock().Add(10*time.Second), "203.0.113.5", "/", 200, firefox))
	e.minutes(t, 1)
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	day := start.Format(time.DateOnly)
	p := filepath.Join(ds.dir, saltsDir, day)
	info, err := os.Stat(p)
	if err != nil || info.Size() != saltBytes || info.Mode().Perm() != 0o600 {
		t.Fatalf("the day's salt = %v, %v", info, err)
	}
	var tables int
	if err := ds.db.Reader().QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name = 'monitoring_salts'`).Scan(&tables); err != nil || tables != 0 {
		t.Errorf("the database keeps salts: %d, %v", tables, err)
	}

	// After a restart the day's visitors are told apart by the same salt.
	salt, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := newIngester(e.m).salt(ds.dir, day); err != nil || !bytes.Equal(got, salt) {
		t.Errorf("after a restart the salt = %x, %v", got, err)
	}
	// A damaged one is made anew rather than stopping the count.
	if err := os.WriteFile(p, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := newIngester(e.m).salt(ds.dir, day); err != nil || len(got) != saltBytes || bytes.Equal(got, salt) {
		t.Errorf("a damaged salt became %x, %v", got, err)
	}

	// Two days on, the day is over and its salt gone.
	if err := e.m.pruneAnalytics(ctx, ds, start.AddDate(0, 0, 2), e.m.settings(ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("the salt of a day that is over is still there: %v", err)
	}
	e.m.ingest.mu.Lock()
	cached := len(e.m.ingest.salts)
	e.m.ingest.mu.Unlock()
	if cached != 0 {
		t.Errorf("%d salts of days that are over are still in memory", cached)
	}
}

// The bots a site's rules add to the classes stay as the site has them when
// the Bots tab changes what the edge does, also when it lets every class
// in, which leaves no other bot rule.
func TestBotsChangeKeepsTheSitesBots(t *testing.T) {
	site := &store.Resource{Spec: json.RawMessage(`{"name":"shop","rules":{"bots":{"ai":"limit","userAgents":{"ai":["Helper-User"],"other":["Fetcher/2"]}},"waf":"block"}}`)}
	bots := func(in BotsChange) map[string]any {
		t.Helper()
		req, err := botsChangeRequest(site, in)
		if err != nil {
			t.Fatal(err)
		}
		var spec struct {
			Rules map[string]any `json:"rules"`
		}
		if err := json.Unmarshal(req.Changes[0].Spec, &spec); err != nil {
			t.Fatal(err)
		}
		if spec.Rules["waf"] != "block" {
			t.Errorf("the site's other rules changed: %v", spec.Rules)
		}
		b, _ := spec.Rules["bots"].(map[string]any)
		return b
	}
	want := map[string]any{"ai": []any{"Helper-User"}, "other": []any{"Fetcher/2"}}
	if b := bots(BotsChange{Rules: BotRules{AI: botBlock}}); b["ai"] != botBlock || !reflect.DeepEqual(b["userAgents"], want) {
		t.Errorf("blocking AI crawlers left the bots %v", b)
	}
	if b := bots(BotsChange{Rules: BotRules{}}); len(b) != 1 || !reflect.DeepEqual(b["userAgents"], want) {
		t.Errorf("letting every class in left the bots %v", b)
	}
}
