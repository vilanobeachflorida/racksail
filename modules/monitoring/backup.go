package monitoring

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A site's figures, its traffic by hour and its visitors, pages,
// referrers, countries, devices and bots by day, live in the panel's
// database. Backing up a site's analytics dumps them as compressed JSON
// lines, and restoring them loads the dump back, keeping what was counted
// since the backup.

// figuresFormat is the version of a dump's lines.
const figuresFormat = 1

// figuresChunk bounds what one dump file holds before it is compressed,
// so even incompressible lines stay well within what an agent writes and
// reads as one file.
const figuresChunk = 24 << 20

// maxFigureFile is the most a dump file may unpack to: a chunk and the
// line that went over it.
const maxFigureFile = 2 * figuresChunk

// maxFigureRead is the most the agent reads of one dump file.
const maxFigureRead = 64 << 20

// figuresFile names a dump's files: analytics-0001.jsonl.gz and on.
var figuresFile = lazyregexp.New(`^analytics-[0-9]{4}\.jsonl\.gz$`)

// figureLine is one line of a dump: its header, which comes first, an
// hour or a day.
type figureLine struct {
	Format int          `json:"format,omitempty"`
	Taken  *time.Time   `json:"taken,omitempty"`
	Hour   *hourFigures `json:"h,omitempty"`
	Day    *dayFigures  `json:"d,omitempty"`
}

// hourFigures is a site's traffic in one hour.
type hourFigures struct {
	Hour      int64   `json:"hour"`
	Requests  int64   `json:"requests,omitempty"`
	Pageviews int64   `json:"pageviews,omitempty"`
	Visitors  int64   `json:"visitors,omitempty"`
	Bytes     int64   `json:"bytes,omitempty"`
	S2        int64   `json:"s2xx,omitempty"`
	S3        int64   `json:"s3xx,omitempty"`
	S4        int64   `json:"s4xx,omitempty"`
	S5        int64   `json:"s5xx,omitempty"`
	DurSum    float64 `json:"durSum,omitempty"`
	DurHist   []int64 `json:"durHist,omitempty"`
	Bots      int64   `json:"bots,omitempty"`
	BotBytes  int64   `json:"botBytes,omitempty"`
}

// dayFigures is one value of one of a site's dimensions on one day.
type dayFigures struct {
	Day      string `json:"day"`
	Dim      string `json:"dim"`
	Key      string `json:"key"`
	Hits     int64  `json:"hits,omitempty"`
	Visitors int64  `json:"visitors,omitempty"`
	Bytes    int64  `json:"bytes,omitempty"`
}

// knownDims are the dimensions a dump may hold.
var knownDims = []string{DimPage, DimReferrer, DimCountry, DimDevice, DimBrowser, DimOS, DimStatus, DimBotClass, DimBot, DimWAF}

// check holds an hour to what the module records.
func (h hourFigures) check() error {
	switch {
	case h.Hour <= 0 || h.Hour%resHour != 0:
		return fmt.Errorf("%d isn't the start of an hour", h.Hour)
	case h.Requests < 0 || h.Pageviews < 0 || h.Visitors < 0 || h.Bytes < 0 || h.S2 < 0 || h.S3 < 0 || h.S4 < 0 || h.S5 < 0 ||
		h.Bots < 0 || h.BotBytes < 0 || !(h.DurSum >= 0):
		return fmt.Errorf("the hour %d has a count below zero", h.Hour)
	// The legacy buckets, which older dumps hold, or today's.
	case !legacyHist(h.DurHist) && len(h.DurHist) != len(durationBuckets)+1:
		return fmt.Errorf("the hour %d has durations in buckets the module doesn't have", h.Hour)
	}
	for _, n := range h.DurHist {
		if n < 0 {
			return fmt.Errorf("the hour %d has a count below zero", h.Hour)
		}
	}
	return nil
}

// check holds a day's value to what the module records.
func (d dayFigures) check() error {
	if t, err := time.Parse(time.DateOnly, d.Day); err != nil || t.Format(time.DateOnly) != d.Day {
		return fmt.Errorf("%q isn't a day", d.Day)
	}
	switch {
	case !slices.Contains(knownDims, d.Dim):
		return fmt.Errorf("%q isn't a dimension of the analytics", d.Dim)
	case len(d.Key) > 1024 || !utf8.ValidString(d.Key) || strings.ContainsRune(d.Key, 0):
		return fmt.Errorf("a value of %s on %s isn't one the analytics keep", d.Dim, d.Day)
	case d.Hits < 0 || d.Visitors < 0 || d.Bytes < 0:
		return fmt.Errorf("a value of %s on %s has a count below zero", d.Dim, d.Day)
	}
	return nil
}

// figuresWriter writes a dump's lines into files of a bounded size, each
// starting with the header.
type figuresWriter struct {
	taken time.Time
	files [][]byte
	buf   *bytes.Buffer
	zw    *gzip.Writer
	raw   int
}

func (w *figuresWriter) put(l figureLine) error {
	if w.zw == nil {
		w.buf = &bytes.Buffer{}
		w.zw = gzip.NewWriter(w.buf)
		w.raw = 0
		if err := w.write(figureLine{Format: figuresFormat, Taken: &w.taken}); err != nil {
			return err
		}
	}
	if err := w.write(l); err != nil {
		return err
	}
	if w.raw >= figuresChunk {
		return w.close()
	}
	return nil
}

func (w *figuresWriter) write(l figureLine) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	w.raw += len(b)
	_, err = w.zw.Write(b)
	return err
}

// close ends the file being written.
func (w *figuresWriter) close() error {
	if w.zw == nil {
		return nil
	}
	if err := w.zw.Close(); err != nil {
		return err
	}
	w.files = append(w.files, w.buf.Bytes())
	w.zw, w.buf = nil, nil
	return nil
}

// dumpFigures writes a site's figures as compressed JSON lines, hours then
// days, oldest first, in as many files as they need: at least one, which
// a site that has none yet leaves with just its header.
func dumpFigures(ctx context.Context, db *store.DB, site store.ID, taken time.Time) ([][]byte, error) {
	w := &figuresWriter{taken: taken.UTC()}
	rows, err := db.Reader().QueryContext(ctx, `SELECT hour, requests, pageviews, visitors, bytes, s2xx, s3xx, s4xx, s5xx, dur_sum, dur_hist, bots, bot_bytes
		FROM monitoring_site_hours WHERE site = ? ORDER BY hour`, string(site))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var h hourFigures
		var hist string
		if err := rows.Scan(&h.Hour, &h.Requests, &h.Pageviews, &h.Visitors, &h.Bytes, &h.S2, &h.S3, &h.S4, &h.S5, &h.DurSum, &hist, &h.Bots, &h.BotBytes); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal([]byte(hist), &h.DurHist)
		if err := w.put(figureLine{Hour: &h}); err != nil {
			rows.Close()
			return nil, err
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	rows, err = db.Reader().QueryContext(ctx, `SELECT day, dim, key, hits, visitors, bytes FROM monitoring_site_days WHERE site = ? ORDER BY day, dim, key`, string(site))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var d dayFigures
		if err := rows.Scan(&d.Day, &d.Dim, &d.Key, &d.Hits, &d.Visitors, &d.Bytes); err != nil {
			rows.Close()
			return nil, err
		}
		if err := w.put(figureLine{Day: &d}); err != nil {
			rows.Close()
			return nil, err
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(w.files) == 0 && w.zw == nil {
		w.buf = &bytes.Buffer{}
		w.zw = gzip.NewWriter(w.buf)
		if err := w.write(figureLine{Format: figuresFormat, Taken: &w.taken}); err != nil {
			return nil, err
		}
	}
	if err := w.close(); err != nil {
		return nil, err
	}
	return w.files, nil
}

// readFigures reads the lines of a dump's files, checking each, and
// returns its hours and days.
func readFigures(files [][]byte) ([]hourFigures, []dayFigures, error) {
	var hours []hourFigures
	var days []dayFigures
	for i, raw := range files {
		h, d, err := readFigureFile(i, raw)
		if err != nil {
			return nil, nil, err
		}
		hours, days = append(hours, h...), append(days, d...)
	}
	return hours, days, nil
}

// readFigureFile reads the lines of the file of a dump at index i, which
// starts with the dump's header, checking each.
func readFigureFile(i int, raw []byte) ([]hourFigures, []dayFigures, error) {
	var hours []hourFigures
	var days []dayFigures
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("file %d of the dump isn't compressed as dumps are: %w", i+1, err)
	}
	limited := &io.LimitedReader{R: zr, N: maxFigureFile + 1}
	sc := bufio.NewScanner(limited)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	first := true
	for sc.Scan() {
		var l figureLine
		dec := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		dec.DisallowUnknownFields()
		err := dec.Decode(&l)
		if err == nil {
			if _, more := dec.Token(); more != io.EOF {
				err = errors.New("more follows the line's JSON")
			}
		}
		if err != nil {
			if limited.N <= 0 {
				return nil, nil, fmt.Errorf("file %d of the dump unpacks to more than a dump file holds", i+1)
			}
			return nil, nil, fmt.Errorf("file %d of the dump has a line that isn't one of a dump: %w", i+1, err)
		}
		if first {
			if l.Format != figuresFormat || l.Hour != nil || l.Day != nil {
				return nil, nil, fmt.Errorf("file %d of the dump doesn't start as a dump of format %d does", i+1, figuresFormat)
			}
			first = false
			continue
		}
		switch {
		case l.Format != 0 || l.Taken != nil || (l.Hour == nil) == (l.Day == nil):
			return nil, nil, fmt.Errorf("file %d of the dump has a line that is neither an hour nor a day", i+1)
		case l.Hour != nil:
			if err := l.Hour.check(); err != nil {
				return nil, nil, err
			}
			hours = append(hours, *l.Hour)
		default:
			if err := l.Day.check(); err != nil {
				return nil, nil, err
			}
			days = append(days, *l.Day)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, fmt.Errorf("reading file %d of the dump: %w", i+1, err)
	}
	if limited.N <= 0 {
		return nil, nil, fmt.Errorf("file %d of the dump unpacks to more than a dump file holds", i+1)
	}
	if first {
		return nil, nil, fmt.Errorf("file %d of the dump is empty", i+1)
	}
	return hours, days, nil
}

// loadFigures puts a dump's figures back as a site's. An hour or a day's
// value the site has no figures for is the dump's; one it has keeps
// whichever counted more, the dump's when they counted the same, so a
// restore brings back what was lost and never takes away traffic counted
// since the backup, as the hour or day it was taken in may have.
func loadFigures(ctx context.Context, db *store.DB, site store.ID, hours []hourFigures, days []dayFigures) error {
	return db.Write(ctx, func(tx *sql.Tx) error {
		for _, h := range hours {
			hist := h.DurHist
			if hist == nil {
				hist = []int64{}
			}
			histRaw, err := json.Marshal(hist)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO monitoring_site_hours (site, hour, requests, pageviews, visitors, bytes, s2xx, s3xx, s4xx, s5xx, dur_sum, dur_hist, bots, bot_bytes)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (site, hour) DO UPDATE SET requests = excluded.requests, pageviews = excluded.pageviews, visitors = excluded.visitors,
					bytes = excluded.bytes, s2xx = excluded.s2xx, s3xx = excluded.s3xx, s4xx = excluded.s4xx, s5xx = excluded.s5xx,
					dur_sum = excluded.dur_sum, dur_hist = excluded.dur_hist, bots = excluded.bots, bot_bytes = excluded.bot_bytes
				WHERE excluded.requests + excluded.bots >= monitoring_site_hours.requests + monitoring_site_hours.bots`,
				string(site), h.Hour, h.Requests, h.Pageviews, h.Visitors, h.Bytes, h.S2, h.S3, h.S4, h.S5, h.DurSum, string(histRaw), h.Bots, h.BotBytes); err != nil {
				return err
			}
		}
		for _, d := range days {
			if _, err := tx.ExecContext(ctx, `INSERT INTO monitoring_site_days (site, day, dim, key, hits, visitors, bytes) VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (site, day, dim, key) DO UPDATE SET hits = excluded.hits, visitors = excluded.visitors, bytes = excluded.bytes
				WHERE excluded.hits >= monitoring_site_days.hits`,
				string(site), d.Day, d.Dim, d.Key, d.Hits, d.Visitors, d.Bytes); err != nil {
				return err
			}
		}
		return nil
	})
}

// dumpSteps are the steps that write a site's figures under dir.
func (m *Module) dumpSteps(ctx context.Context, site store.ID, dir string) ([]agent.Step, error) {
	ds, err := m.store(ctx)
	if err != nil {
		return nil, err
	}
	files, err := dumpFigures(ctx, ds.db, site, m.now())
	if err != nil {
		return nil, fmt.Errorf("reading the figures of %s: %w", site, err)
	}
	name := m.resourceName(ctx, site)
	steps := make([]agent.Step, 0, len(files))
	for i, raw := range files {
		steps = append(steps, agent.WriteFile.Titled("Write the visitor figures of "+name, agent.WriteFileInput{
			Path: path.Join(dir, fmt.Sprintf("analytics-%04d.jsonl.gz", i+1)), Content: raw, Mode: 0o600,
		}))
	}
	return steps, nil
}

// restoreFigures loads a dump under dir back as a site's figures. They
// live in the panel's database, which no agent operation reaches, so the
// agent only reads the dump's files and the module loads them itself,
// leaving no steps to run. Each file is read, checked and loaded in turn,
// so the panel holds one file's figures at a time; loading a file again
// changes nothing, so a load that stops at a damaged file can be retried.
func (m *Module) restoreFigures(ctx context.Context, site store.ID, dir string) error {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return errNoServices
	}
	ds, err := m.store(ctx)
	if err != nil {
		return err
	}
	list, err := agent.ListDir.Call(ctx, svc.Agent, agent.PathInput{Path: dir}, agent.CallOptions{})
	if err != nil {
		return fmt.Errorf("listing the dump of %s's figures: %w", site, err)
	}
	var names []string
	for _, e := range list.Entries {
		if name := path.Base(e.Path); figuresFile.MatchString(name) && e.Mode.IsRegular() {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	if len(names) == 0 {
		return fmt.Errorf("the dump of %s's figures has no files", site)
	}
	for i, name := range names {
		got, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: path.Join(dir, name), MaxBytes: maxFigureRead}, agent.CallOptions{})
		if err != nil {
			return fmt.Errorf("reading %s of the dump: %w", name, err)
		}
		hours, days, err := readFigureFile(i, got.Content)
		if err != nil {
			return err
		}
		if err := loadFigures(ctx, ds.db, site, hours, days); err != nil {
			return err
		}
	}
	return nil
}

// Figures an archive brings wait under the module's state, in imports, in
// a directory named after their site with a mark beside it, written last,
// that says the directory is whole.
const (
	importsDir = "imports"
	readyMark  = ".ready"
	// maxImportedFigures and maxFigureFiles bound what the figures an
	// archive brings may unpack to.
	maxImportedFigures = 512 << 20
	maxFigureFiles     = 128
)

// panelOwner owns what the panel reads and writes itself.
var panelOwner = system.Owner{User: "racksail", Group: "racksail"}

// machineState is where the module's files are on the server, for what the
// agent reads and writes there. On a server the panel keeps them there too
// (Config.Paths.State), but racksail dev keeps the panel's under its data
// directory, where the agent doesn't go.
var machineState = path.Join(system.StateDir, "monitoring")

// loadImports loads the figures archives brought, once their steps have
// put them in place, into their sites, when those still count their
// visitors. What an import left unfinished goes after a day.
func (m *Module) loadImports(ctx context.Context) error {
	svc := m.services()
	if svc == nil || svc.Agent == nil || svc.Config.Paths.State == "" {
		return nil
	}
	dir := path.Join(machineState, importsDir)
	info, err := agent.StatPath.Call(ctx, svc.Agent, agent.PathInput{Path: dir}, agent.CallOptions{})
	if err != nil || !info.Exists {
		return err
	}
	list, err := agent.ListDir.Call(ctx, svc.Agent, agent.PathInput{Path: dir}, agent.CallOptions{})
	if err != nil {
		return err
	}
	dirs, marks := map[string]bool{}, map[string]bool{}
	for _, e := range list.Entries {
		name := path.Base(e.Path)
		if site, ok := strings.CutSuffix(name, readyMark); ok && e.Mode.IsRegular() {
			marks[site] = true
		} else if e.Mode.IsDir() {
			dirs[name] = true
		}
	}
	var errs []error
	remove := func(p string) {
		if _, err := agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: p, Recursive: true}, agent.CallOptions{}); err != nil {
			errs = append(errs, err)
		}
	}
	for _, e := range list.Entries {
		name := path.Base(e.Path)
		switch {
		case marks[name] && dirs[name]:
			site := store.ID(name)
			if site.Valid() {
				a, err := m.analyticsOf(ctx, site)
				if err != nil {
					errs = append(errs, err)
					continue
				}
				if a != nil {
					if err := m.restoreFigures(ctx, site, e.Path); err != nil {
						errs = append(errs, fmt.Errorf("loading the visitor figures of %s an archive brought: %w", site, err))
					}
				}
			}
			remove(e.Path)
			remove(e.Path + readyMark)
		case strings.HasSuffix(name, readyMark) && !dirs[strings.TrimSuffix(name, readyMark)],
			!marks[name] && m.now().Sub(e.ModTime) > 24*time.Hour:
			remove(e.Path)
		}
	}
	return errors.Join(errs...)
}

// settingsMade is the cursor that says monitoring made its settings, and
// settingsAsked the one that names the change set that asked for them
// last, while it may still be held back.
const (
	settingsMade  = "settings.made"
	settingsAsked = "settings.asked"
)

// ensureSettings makes the server's monitoring settings, with every
// default, the first time the module runs, since the access log archive
// is their data: without them, the logs of sites whose visitors aren't
// counted would be in no backup. It makes them once, so settings someone
// deleted stay deleted, and what they make leaves journald's own settings
// alone. A change set held back, for an approval say, isn't asked for
// again while it waits: only once it ended without the settings, or is
// gone, as a preview nobody applied goes.
func (m *Module) ensureSettings(ctx context.Context) error {
	svc := m.services()
	if svc == nil || svc.Pipeline == nil {
		return nil
	}
	ds, err := m.store(ctx)
	if err != nil {
		return err
	}
	if _, made, err := readCursor(ctx, ds.db, settingsMade); err != nil || made {
		return err
	}
	// Settings deleted but not yet purged count as made too.
	page, _, err := Settings.List(ctx, svc.Store, store.Query{Limit: 1, IncludeDeleted: true})
	if err != nil {
		return err
	}
	if len(page) == 0 {
		asked, err := m.settingsAsked(ctx, ds, svc.Pipeline)
		switch {
		case err != nil || asked == askWaits:
			return err
		case asked == askAgain:
			cs, err := svc.Pipeline.Submit(ctx, changeset.Request{
				Actor: systemActor, Title: "Make monitoring's settings, so the access logs are backed up",
				Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(), Spec: json.RawMessage(`{}`)}},
			})
			if err != nil {
				return err
			}
			if obj, err := settingsResource(ctx, svc.Store); err != nil || obj == nil {
				if err != nil || cs == nil {
					return err
				}
				return setCursor(ctx, ds.db, settingsAsked, string(cs.ID))
			}
		}
		// askMade: the settings it asked for were made, and deleted since.
	}
	return ds.db.Write(ctx, func(tx *sql.Tx) error {
		return writeCursor(ctx, tx, settingsMade, m.now().UTC().Format(time.RFC3339))
	})
}

// What became of the change set that asked for the settings last.
type askState int

const (
	// askAgain: nothing asked for them, or what did ended without them or
	// is gone.
	askAgain askState = iota
	// askWaits: it waits, held back as a preview or being applied.
	askWaits
	// askMade: it was applied, so the settings were made.
	askMade
)

// settingsAsked says what became of the change set that asked for the
// settings last.
func (m *Module) settingsAsked(ctx context.Context, ds *dataStore, pipe changeset.Pipeline) (askState, error) {
	id, ok, err := readCursor(ctx, ds.db, settingsAsked)
	if err != nil || !ok {
		return askAgain, err
	}
	cs, err := pipe.Get(ctx, store.ID(id))
	switch {
	case store.ErrNotFound.Is(err):
		return askAgain, nil
	case err != nil:
		return askAgain, err
	case cs.DryRun || cs.State == changeset.StatePlanned || cs.State == changeset.StateApplying:
		return askWaits, nil
	case cs.State == changeset.StateApplied:
		return askMade, nil
	}
	return askAgain, nil
}
