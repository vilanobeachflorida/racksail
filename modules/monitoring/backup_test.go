package monitoring

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A site's figures are dumped with its analytics' backup and loaded back
// by a restore: what was lost comes back, and what was counted since the
// backup stays.
func TestFiguresDumpAndRestore(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	shop := e.site(t, "shop", "shop.example.com")
	cs := e.MustApply(t, e.analyticsRequest(t, shop.ID))
	analytics, err := e.Store.Get(ctx, cs.Changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	e.edge.served(shop.ID,
		entry(e.clock().Add(time.Second), "203.0.113.5", "/", 200, firefox),
		entry(e.clock().Add(2*time.Second), "203.0.113.6", "/shop", 200, iphone),
		entry(e.clock().Add(3*time.Second), "203.0.113.6", "/missing", 404, iphone),
	)
	e.minutes(t, 1)
	ds, _ := e.m.store(ctx)
	before, err := e.m.siteAnalytics(ctx, ds, shop.ID, start, start.Add(24*time.Hour))
	if err != nil || before.Totals.Visitors != 2 || before.Totals.Requests != 3 {
		t.Fatalf("the figures before the backup = %+v, %v", before.Totals, err)
	}

	data, err := capabilities.Data.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	b, ok := data.Backup(SiteAnalytics.Name())
	if !ok || b.Dump == nil || b.Restore == nil {
		t.Fatalf("the site analytics' backup = %+v, %v", b, ok)
	}
	dir := system.StateDir + "/backups/staging/test/dumps/" + string(analytics.ID)
	steps, err := b.Dump(ctx, analytics, dir)
	if err != nil || len(steps) != 1 {
		t.Fatalf("the dump's steps = %+v, %v", steps, err)
	}
	if _, err := agent.Execute(ctx, e.Agent, append([]agent.Step{agent.EnsureDir.Step(agent.EnsureDirInput{Path: dir, Mode: 0o700, Parents: true})}, steps...), agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}

	// What happens after the backup: the visitors are forgotten, and a
	// later hour counts a visit of its own.
	if err := e.m.forgetVisitors(ctx, shop.ID); err != nil {
		t.Fatal(err)
	}
	e.advance(2 * time.Hour)
	e.edge.served(shop.ID, entry(e.clock().Add(time.Second), "198.51.100.1", "/later", 200, firefox))
	e.minutes(t, 1)

	restored, err := b.Restore(ctx, analytics, dir)
	if err != nil || len(restored) != 0 {
		t.Fatalf("restoring = %+v, %v", restored, err)
	}
	after, err := e.m.siteAnalytics(ctx, ds, shop.ID, start, start.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if after.Totals.Requests != 4 || after.Totals.Visitors != 3 {
		t.Errorf("the figures after the restore = %+v", after.Totals)
	}
	pages := map[string]int64{}
	for _, p := range after.Pages {
		pages[p.Key] = p.Hits
	}
	if pages["/"] != 1 || pages["/shop"] != 1 || pages["/later"] != 1 {
		t.Errorf("the pages after the restore = %+v", after.Pages)
	}

	// A dump that isn't there restores nothing.
	if _, err := b.Restore(ctx, analytics, system.StateDir+"/backups/staging/test/nothing"); err == nil {
		t.Error("restoring from a directory without a dump worked")
	}
}

// A site without figures yet dumps a file with just its header, which
// loads back as nothing.
func TestFiguresOfANewSite(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	ds, _ := e.m.store(ctx)
	files, err := dumpFigures(ctx, ds.db, store.NewID("tsite"), start)
	if err != nil || len(files) != 1 {
		t.Fatalf("the dump = %d files, %v", len(files), err)
	}
	hours, days, err := readFigures(files)
	if err != nil || len(hours) != 0 || len(days) != 0 {
		t.Errorf("reading it = %+v, %+v, %v", hours, days, err)
	}
}

func gzipped(t *testing.T, lines ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	for _, l := range lines {
		zw.Write([]byte(l + "\n"))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A dump comes back from backups people may have brought back from
// anywhere, so every line is held to what the module itself writes.
func TestReadFiguresRefusesWhatIsntADump(t *testing.T) {
	header := `{"format":1,"taken":"2026-10-19T09:00:00Z"}`
	hour := `{"h":{"hour":1792400400,"requests":3}}`
	day := `{"d":{"day":"2026-10-19","dim":"page","key":"/","hits":1}}`
	if hours, days, err := readFigures([][]byte{gzipped(t, header, hour, day)}); err != nil || len(hours) != 1 || len(days) != 1 {
		t.Fatalf("a dump = %+v, %+v, %v", hours, days, err)
	}
	// Response times in the legacy buckets, as older dumps hold them, and
	// in today's.
	for _, n := range []int{len(legacyDurationBuckets) + 1, len(durationBuckets) + 1} {
		hist, _ := json.Marshal(make([]int64, n))
		if _, _, err := readFigures([][]byte{gzipped(t, header, `{"h":{"hour":1792400400,"durHist":`+string(hist)+`}}`)}); err != nil {
			t.Errorf("a dump with %d buckets of response times: %v", n, err)
		}
	}
	tooMany, _ := json.Marshal(make([]int64, len(durationBuckets)+2))
	cases := map[string][]byte{
		"not compressed":       []byte(header + "\n" + hour + "\n"),
		"empty":                gzipped(t),
		"no header":            gzipped(t, hour),
		"another format":       gzipped(t, `{"format":2}`, hour),
		"a field it hasn't":    gzipped(t, header, `{"h":{"hour":1792400400,"rows":1}}`),
		"a second header":      gzipped(t, header, header),
		"an hour and a day":    gzipped(t, header, `{"h":{"hour":1792400400},"d":{"day":"2026-10-19","dim":"page","key":"/"}}`),
		"not an hour":          gzipped(t, header, `{"h":{"hour":1792400401}}`),
		"a count below zero":   gzipped(t, header, `{"h":{"hour":1792400400,"requests":-1}}`),
		"too many durations":   gzipped(t, header, `{"h":{"hour":1792400400,"durHist":[1,1,1,1,1,1,1,1,1,1,1,1]}}`),
		"more than today's":    gzipped(t, header, `{"h":{"hour":1792400400,"durHist":`+string(tooMany)+`}}`),
		"not a day":            gzipped(t, header, `{"d":{"day":"2026-02-30","dim":"page","key":"/"}}`),
		"another dimension":    gzipped(t, header, `{"d":{"day":"2026-10-19","dim":"cookies","key":"x"}}`),
		"a key with a nul":     gzipped(t, header, `{"d":{"day":"2026-10-19","dim":"page","key":"/\u0000"}}`),
		"a very long key":      gzipped(t, header, `{"d":{"day":"2026-10-19","dim":"page","key":"/`+strings.Repeat("a", 2000)+`"}}`),
		"not JSON":             gzipped(t, header, `hour 1792400400`),
		"more after the JSON":  gzipped(t, header, `{"h":{"hour":1792400400}}0`),
		"neither hour nor day": gzipped(t, header, `{}`),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, _, err := readFigures([][]byte{raw}); err == nil {
				t.Error("it was read")
			}
		})
	}
}

// A dump file that unpacks to far more than the module writes in one is
// refused before it fills the panel's memory.
func TestReadFiguresBoundsAFile(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write([]byte(`{"format":1}` + "\n"))
	line := []byte(`{"h":{"hour":1792400400,"requests":1}}` + "\n")
	for written := 0; written <= maxFigureFile; written += len(line) {
		zw.Write(line)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readFigures([][]byte{buf.Bytes()}); err == nil || !strings.Contains(err.Error(), "unpacks to more") {
		t.Errorf("a file too large = %v", err)
	}
}

// A dump is split into files that each stay within what the agent writes,
// and the files read back as one.
func TestFiguresWriterSplitsLargeDumps(t *testing.T) {
	w := &figuresWriter{taken: start}
	key := strings.Repeat("p", 900)
	n := 0
	put := func() {
		n++
		if err := w.put(figureLine{Day: &dayFigures{Day: "2026-10-19", Dim: DimPage, Key: key + strconv.Itoa(n), Hits: int64(n)}}); err != nil {
			t.Fatal(err)
		}
	}
	for len(w.files) == 0 {
		put()
	}
	for range 100 {
		put()
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	if len(w.files) != 2 {
		t.Fatalf("%d lines went into %d files", n, len(w.files))
	}
	for _, f := range w.files {
		if len(f) > maxFigureRead {
			t.Errorf("a file of %d bytes", len(f))
		}
	}
	_, days, err := readFigures(w.files)
	if err != nil || len(days) != n {
		t.Errorf("reading the files = %d days of %d, %v", len(days), n, err)
	}
}

// Loading a dump over figures the site has keeps, for each hour and each
// day's value, whichever counted more, and the dump's when they counted
// the same.
func TestLoadFiguresKeepsWhatCountedMore(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	ds, _ := e.m.store(ctx)
	site := store.NewID("tsite")
	hour := start.Truncate(time.Hour).Unix()
	if err := loadFigures(ctx, ds.db, site,
		[]hourFigures{{Hour: hour, Requests: 10, Visitors: 4}, {Hour: hour + resHour, Requests: 2, Bots: 1}},
		[]dayFigures{{Day: "2026-10-19", Dim: DimPage, Key: "/", Hits: 10}, {Day: "2026-10-19", Dim: DimCountry, Key: "PT", Hits: 3, Visitors: 1}},
	); err != nil {
		t.Fatal(err)
	}
	if err := loadFigures(ctx, ds.db, site,
		[]hourFigures{{Hour: hour, Requests: 6, Visitors: 6}, {Hour: hour + resHour, Requests: 3, Visitors: 2}, {Hour: hour + 2*resHour, Requests: 1}},
		[]dayFigures{{Day: "2026-10-19", Dim: DimPage, Key: "/", Hits: 7}, {Day: "2026-10-19", Dim: DimCountry, Key: "PT", Hits: 3, Visitors: 2}, {Day: "2026-10-18", Dim: DimPage, Key: "/old", Hits: 1}},
	); err != nil {
		t.Fatal(err)
	}
	files, err := dumpFigures(ctx, ds.db, site, start)
	if err != nil {
		t.Fatal(err)
	}
	hours, days, err := readFigures(files)
	if err != nil {
		t.Fatal(err)
	}
	gotHours := map[int64][2]int64{}
	for _, h := range hours {
		gotHours[h.Hour-hour] = [2]int64{h.Requests, h.Visitors}
	}
	wantHours := map[int64][2]int64{0: {10, 4}, resHour: {3, 2}, 2 * resHour: {1, 0}}
	if !maps.Equal(gotHours, wantHours) {
		t.Errorf("the hours = %v, want %v", gotHours, wantHours)
	}
	gotDays := map[string][2]int64{}
	for _, d := range days {
		gotDays[d.Day+" "+d.Key] = [2]int64{d.Hits, d.Visitors}
	}
	wantDays := map[string][2]int64{"2026-10-19 /": {10, 0}, "2026-10-19 PT": {3, 2}, "2026-10-18 /old": {1, 0}}
	if !maps.Equal(gotDays, wantDays) {
		t.Errorf("the days = %v, want %v", gotDays, wantDays)
	}
}

// The module keeps settings of its own, every default, once it runs, so
// the access log archive they hold is in the server's backups; settings
// someone made are left as they are.
func TestEnsureSettings(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	if err := e.m.ensureSettings(ctx); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	obj, err := settingsResource(ctx, e.Store)
	if err != nil || obj == nil || obj.Scope != store.ServerScope() {
		t.Fatalf("the settings = %+v, %v", obj, err)
	}
	if string(e.mustResource(t, obj.ID).Spec) != "{}" {
		t.Errorf("the settings' spec = %s", e.mustResource(t, obj.ID).Spec)
	}
	// Once they are there, nothing more is made.
	if err := e.m.ensureSettings(ctx); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if page, _, err := Settings.List(ctx, e.Store, store.Query{Limit: 10}); err != nil || len(page) != 1 {
		t.Errorf("the settings after keeping them again = %d, %v", len(page), err)
	}
	data, err := capabilities.Data.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	e.Services.Config.Paths.State = "/var/lib/racksail"
	b, _ := data.Backup(Settings.Name())
	paths, err := b.Paths(ctx, e.mustResource(t, obj.ID))
	if err != nil || len(paths) != 1 || paths[0] != "/var/lib/racksail/monitoring/access" {
		t.Errorf("the settings' data = %v, %v", paths, err)
	}
	// racksail dev keeps the panel's state, the archive included, under its
	// data directory, where the agent doesn't go. Its backups still name
	// where a server keeps the archive, which the agent may read, rather
	// than fail, and so hold none of the panel's archive.
	e.Services.Config.Paths.State = filepath.Join(t.TempDir(), "state")
	paths, err = b.Paths(ctx, e.mustResource(t, obj.ID))
	if err != nil || len(paths) != 1 || paths[0] != "/var/lib/racksail/monitoring/access" || agent.CheckRead(paths[0]) != nil {
		t.Errorf("with the panel's state elsewhere, the settings' data = %v, %v", paths, err)
	}

	// What monitoring made leaves journald's own settings alone.
	files := e.Machine.Backend().Files
	if _, err := files.Stat(ctx, journaldDropIn); err == nil {
		t.Errorf("settings nobody saved set the system journal's limits")
	}

	// Settings someone deleted stay deleted.
	e.MustApply(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Settings.Name(), ID: obj.ID}}})
	if err := e.m.ensureSettings(ctx); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if again, err := settingsResource(ctx, e.Store); err != nil || again != nil {
		t.Errorf("the settings came back after they were deleted: %+v, %v", again, err)
	}

	// Settings that were there before are taken as made.
	other := newTestEnv(t)
	other.MustApply(t, changeset.Request{Title: "Save", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, SettingsSpec{Logs: LogSettings{AccessDays: 7}}),
	}}})
	if err := other.m.ensureSettings(ctx); err != nil {
		t.Fatal(err)
	}
	ds, err := other.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, made, err := readCursor(ctx, ds.db, settingsMade); err != nil || !made {
		t.Errorf("settings someone saved aren't taken as made: %v, %v", made, err)
	}
	if page, _, err := Settings.List(ctx, other.Store, store.Query{Limit: 10}); err != nil || len(page) != 1 || page[0].Spec.Logs.AccessDays != 7 {
		t.Errorf("the settings someone saved = %+v, %v", page, err)
	}
}

// heldPipeline holds back the changes monitoring asks for itself as
// previews, as an approval would, and counts them.
type heldPipeline struct {
	changeset.Pipeline
	mu    sync.Mutex
	asked int
}

func (p *heldPipeline) Submit(ctx context.Context, req changeset.Request) (*changeset.ChangeSet, error) {
	if req.Actor == systemActor {
		p.mu.Lock()
		p.asked++
		p.mu.Unlock()
		req.DryRun = true
	}
	return p.Pipeline.Submit(ctx, req)
}

func (p *heldPipeline) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asked
}

// The settings' change set, held back, isn't asked for again every hour
// while it waits; once someone applies it the settings are taken as made,
// and one that is gone is asked for again.
func TestEnsureSettingsWaitsForAHeldChange(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	held := &heldPipeline{Pipeline: e.Services.Pipeline}
	e.Services.Pipeline = held
	for range 3 {
		if err := e.m.ensureSettings(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := held.count(); n != 1 {
		t.Fatalf("the settings were asked for %d times while the first change set waited", n)
	}
	if obj, err := settingsResource(ctx, e.Store); err != nil || obj != nil {
		t.Fatalf("settings held back were made: %+v, %v", obj, err)
	}
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id, ok, err := readCursor(ctx, ds.db, settingsAsked)
	if err != nil || !ok {
		t.Fatalf("the change set that asked isn't remembered: %v", err)
	}
	cs, err := e.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: e.Admin, ChangeSet: store.ID(id)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Queue.Wait(ctx, cs.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	obj, err := settingsResource(ctx, e.Store)
	if err != nil || obj == nil {
		t.Fatalf("the settings once applied = %+v, %v", obj, err)
	}
	if err := e.m.ensureSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if _, made, err := readCursor(ctx, ds.db, settingsMade); err != nil || !made {
		t.Errorf("settings applied aren't taken as made: %v, %v", made, err)
	}
	if n := held.count(); n != 1 {
		t.Errorf("the settings were asked for again once applied: %d", n)
	}

	// A change set that is gone, as a preview nobody applied goes, is
	// asked for again.
	other := newTestEnv(t)
	again := &heldPipeline{Pipeline: other.Services.Pipeline}
	other.Services.Pipeline = again
	ods, err := other.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := setCursor(ctx, ods.db, settingsAsked, string(store.NewID(store.PrefixChangeSet))); err != nil {
		t.Fatal(err)
	}
	if err := other.m.ensureSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if n := again.count(); n != 1 {
		t.Errorf("a change set that is gone was asked for %d times, want once", n)
	}
}

func (e *testEnv) mustResource(t *testing.T, id store.ID) *store.Resource {
	t.Helper()
	r, err := e.Store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
