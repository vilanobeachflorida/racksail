package monitoring

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Every minute the ingester reads what the edge logged for each site since
// the last time: it appends the entries to the site's compressed daily
// file, counts the site's server errors and response times by minute, adds
// its requests, bandwidth, statuses, response times and bots to its
// traffic, and, for a site with visitor analytics on, counts its visitors,
// pages, referrers, countries and devices too.
//
// The edge writes an entry when the answer is done, so entries can come in
// a little out of order; each read goes back a few seconds before the last
// entry read and leaves out the entries it already took, by a fingerprint.

// Limits of reading the access logs.
const (
	ingestOverlap  = 10 * time.Second
	ingestPage     = 5000
	ingestMaxPages = 40
	// ingestMaxBytes is about how much of a site's log a round holds.
	ingestMaxBytes = 64 << 20
	maxPathLength  = 512
	webSiteKind    = "web.site"
)

// dayLimits bound what a day of a site's analytics holds of what anyone who
// sends requests makes up: the pages they ask for, where they say they come
// from, the bots they say they are and how many visitors they seem to be.
type dayLimits struct {
	// values is how many values a dimension may have.
	values   map[string]int
	visitors int
}

func defaultDayLimits() dayLimits {
	return dayLimits{values: map[string]int{DimPage: 5000, DimReferrer: 1000, DimBot: 1000}, visitors: 1_000_000}
}

// durationBuckets are the upper bounds of the response time histogram,
// in milliseconds; the last bucket is everything slower. Answers from the
// page cache and static files take from a fraction of a millisecond to a
// few, so the first buckets are narrow: the percentiles spread a bucket's
// answers over it, which in a wide first bucket reads far above them.
var durationBuckets = []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000}

// legacyDurationBuckets are the bounds of the histograms recorded before
// the narrow first buckets, which earlier hours and older backups hold. A
// stored histogram with no more counts than they have is in them. Each is
// one of durationBuckets, so such an hour reads in today's buckets, its
// first bucket's answers spread over the narrower ones it covers.
var legacyDurationBuckets = []float64{5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000}

func durationBucket(ms float64) int {
	for i, b := range durationBuckets {
		if ms <= b {
			return i
		}
	}
	return len(durationBuckets)
}

// legacyHist reports whether a stored histogram is in the legacy buckets.
func legacyHist(hist []int64) bool { return len(hist) <= len(legacyDurationBuckets)+1 }

// bucketRange is the range of bucket i of bounds, in milliseconds; the last
// one has no upper bound.
func bucketRange(bounds []float64, i int) (lower, upper float64) {
	if i > 0 {
		lower = bounds[i-1]
	}
	if i < len(bounds) {
		return lower, bounds[i]
	}
	return lower, math.Inf(1)
}

// legacyShares says, for each legacy bucket, which of today's buckets it
// covers and what share of its width each is.
var legacyShares = func() [][]bucketShare {
	out := make([][]bucketShare, len(legacyDurationBuckets)+1)
	for i := range out {
		lower, upper := bucketRange(legacyDurationBuckets, i)
		for j := range len(durationBuckets) + 1 {
			lo, hi := bucketRange(durationBuckets, j)
			if lo < lower || hi > upper {
				continue
			}
			share := 1.0
			if !math.IsInf(upper, 1) {
				share = (hi - lo) / (upper - lower)
			}
			out[i] = append(out[i], bucketShare{bucket: j, share: share})
		}
	}
	return out
}()

type bucketShare struct {
	bucket int
	share  float64
}

// durationCounts reads a stored histogram in today's buckets, spreading a
// legacy bucket's answers over the buckets it covers by their widths.
func durationCounts(hist []int64) []float64 {
	out := make([]float64, len(durationBuckets)+1)
	if !legacyHist(hist) {
		for i := range min(len(hist), len(out)) {
			out[i] = float64(hist[i])
		}
		return out
	}
	for i, n := range hist {
		for _, s := range legacyShares[i] {
			out[s.bucket] += float64(n) * s.share
		}
	}
	return out
}

// currentHist puts a stored histogram in today's buckets as whole counts,
// for an hour still being counted: a legacy bucket's answers are spread as
// durationCounts spreads them, rounded so none is lost or made up.
func currentHist(hist []int64) []int64 {
	out := make([]int64, len(durationBuckets)+1)
	if !legacyHist(hist) {
		copy(out, hist)
		return out
	}
	for i, n := range hist {
		shares := legacyShares[i]
		left := n
		rest := make([]float64, len(shares))
		for k, s := range shares {
			exact := float64(n) * s.share
			whole := int64(math.Floor(exact))
			out[s.bucket] += whole
			left -= whole
			rest[k] = exact - float64(whole)
		}
		for ; left > 0; left-- {
			k := 0
			for j := range rest {
				if rest[j] > rest[k] {
					k = j
				}
			}
			out[shares[k].bucket]++
			rest[k] = -1
		}
	}
	return out
}

// site is a website as the module reads it from the web module's
// resources.
type site struct {
	ID      store.ID
	Scope   store.Scope
	Name    string
	Domains []string
	Rules   siteRules
	raw     *store.Resource
	// Analytics turns counting visitors on; nil while it is off.
	Analytics *store.Object[SiteAnalyticsSpec, SiteAnalyticsStatus]
}

// siteSpec is the part of web.site's spec the module reads.
type siteSpec struct {
	Name    string `json:"name"`
	Domains []struct {
		Name string `json:"name"`
	} `json:"domains"`
	Rules siteRules `json:"rules"`
}

// siteRules are a site's bot and robots.txt rules.
type siteRules struct {
	Bots   *BotRules   `json:"bots,omitempty"`
	Robots *RobotsRule `json:"robots,omitempty"`
}

// siteOf reads a web.site resource.
func siteOf(r *store.Resource) (site, error) {
	var spec siteSpec
	if err := json.Unmarshal(r.Spec, &spec); err != nil {
		return site{}, err
	}
	s := site{ID: r.ID, Scope: r.Scope, Name: spec.Name, Rules: spec.Rules, raw: r}
	for _, d := range spec.Domains {
		s.Domains = append(s.Domains, strings.ToLower(d.Name))
	}
	if s.Name == "" && len(s.Domains) > 0 {
		s.Name = s.Domains[0]
	}
	return s, nil
}

// own reports whether a host is one of the site's.
func (s site) own(host string) bool {
	host = strings.TrimPrefix(host, "www.")
	for _, d := range s.Domains {
		if host == strings.TrimPrefix(d, "www.") {
			return true
		}
	}
	return false
}

// sites lists the websites with their analytics; none while web hosting
// isn't there.
func (m *Module) sites(ctx context.Context) ([]site, error) {
	svc := m.services()
	if svc == nil {
		return nil, errNoServices
	}
	if svc.Kinds != nil {
		if _, ok := svc.Kinds.Get(webSiteKind); !ok {
			return nil, nil
		}
	}
	analytics, err := m.allAnalytics(ctx)
	if err != nil {
		return nil, err
	}
	var out []site
	q := store.Query{Kind: webSiteKind, Limit: store.MaxLimit}
	for {
		page, err := svc.Store.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if r.Deleted() {
				continue
			}
			if s, err := siteOf(r); err == nil {
				s.Analytics = analytics[s.ID]
				out = append(out, s)
			}
		}
		if page.Next == "" {
			return out, nil
		}
		q.Cursor = page.Next
	}
}

// allAnalytics returns the analytics that are on, by site.
func (m *Module) allAnalytics(ctx context.Context) (map[store.ID]*store.Object[SiteAnalyticsSpec, SiteAnalyticsStatus], error) {
	svc := m.services()
	out := map[store.ID]*store.Object[SiteAnalyticsSpec, SiteAnalyticsStatus]{}
	q := store.Query{Limit: store.MaxLimit}
	for {
		page, next, err := SiteAnalytics.List(ctx, svc.Store, q)
		if err != nil {
			return nil, err
		}
		for _, a := range page {
			if !a.Deleted() {
				out[a.Spec.Site] = a
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// analyticsOf returns a site's analytics, or nil while they are off.
func (m *Module) analyticsOf(ctx context.Context, siteID store.ID) (*store.Object[SiteAnalyticsSpec, SiteAnalyticsStatus], error) {
	svc := m.services()
	if svc == nil {
		return nil, errNoServices
	}
	page, _, err := SiteAnalytics.List(ctx, svc.Store, store.Query{Index: map[string]string{"site": string(siteID)}, Limit: 1})
	if err != nil {
		return nil, err
	}
	for _, a := range page {
		if !a.Deleted() {
			return a, nil
		}
	}
	return nil, nil
}

// analyticsSiteOf reads the site of an analytics spec, as a change keeps
// it.
func analyticsSiteOf(raw json.RawMessage) (store.ID, bool) {
	var spec SiteAnalyticsSpec
	if len(raw) == 0 || json.Unmarshal(raw, &spec) != nil || spec.Site == "" {
		return "", false
	}
	return spec.Site, true
}

// minuteKey is one minute of one site.
type minuteKey struct {
	Site store.ID
	T    int64
}

// minuteAcc is what a minute of a site's answers came to.
type minuteAcc struct {
	Scope    store.Scope
	Errors   int64
	N        int64
	DurSum   float64
	Flushed  int64
	Written  bool
	Received time.Time
}

// ingester reads the edge's access logs.
type ingester struct {
	m      *Module
	limits dayLimits

	mu      sync.Mutex
	minutes map[minuteKey]*minuteAcc
	salts   map[string][]byte
	stats   ingestStats

	// saltMu has one salt made for a day at a time.
	saltMu sync.Mutex
}

// ingestStats are how reading the access logs goes.
type ingestStats struct {
	Entries int64
	Rounds  int64
	LastAt  time.Time
}

func newIngester(m *Module) *ingester {
	return &ingester{m: m, limits: defaultDayLimits(), minutes: map[minuteKey]*minuteAcc{}, salts: map[string][]byte{}}
}

// accessCursor is where reading a site's access log left off: the newest
// entry read, and the entries read within the overlap before it, which the
// next read sees again and leaves out by their fingerprints.
type accessCursor struct {
	T time.Time `json:"t"`
	// Seen are the entries read within the overlap before T.
	Seen []seenEntry `json:"seen,omitempty"`
	// Floor, when set, is the earliest time whose entries the cursor tells
	// apart: for a site so busy that its overlap held more entries than the
	// cursor keeps, those before it count as read.
	Floor time.Time `json:"floor,omitzero"`
}

// seenEntry is an entry read already: its fingerprint, and when it came, in
// nanoseconds since 1970.
type seenEntry struct {
	FP uint64 `json:"f"`
	T  int64  `json:"t"`
}

// maxCursorEntries bounds the entries a cursor keeps.
const maxCursorEntries = 20000

// advance moves the cursor past fresh entries read after it: it keeps the
// entries within the overlap before the newest of them, those read before
// as well as the fresh ones, and no more than limit of them, the newest.
func (cur accessCursor) advance(fresh []edge.AccessEntry, prints []uint64, limit int) accessCursor {
	next := accessCursor{T: cur.T}
	for _, e := range fresh {
		if e.Time.After(next.T) {
			next.T = e.Time
		}
	}
	edge := next.T.Add(-ingestOverlap)
	for _, s := range cur.Seen {
		if !time.Unix(0, s.T).Before(edge) {
			next.Seen = append(next.Seen, s)
		}
	}
	for i, e := range fresh {
		if !e.Time.Before(edge) {
			next.Seen = append(next.Seen, seenEntry{FP: prints[i], T: e.Time.UnixNano()})
		}
	}
	if cur.Floor.After(edge) {
		next.Floor = cur.Floor
	}
	if len(next.Seen) > limit {
		// The newest are kept, and every entry as old as the newest left
		// out, or older, counts as read from now on.
		slices.SortFunc(next.Seen, func(a, b seenEntry) int { return cmp.Compare(b.T, a.T) })
		cut := next.Seen[limit].T
		next.Seen = slices.DeleteFunc(next.Seen, func(s seenEntry) bool { return s.T <= cut })
		next.Floor = time.Unix(0, cut+1).UTC()
	}
	slices.SortFunc(next.Seen, func(a, b seenEntry) int { return cmp.Or(cmp.Compare(a.T, b.T), cmp.Compare(a.FP, b.FP)) })
	return next
}

// fingerprint tells entries apart, to leave out those read already.
func fingerprint(e edge.AccessEntry) uint64 {
	h := fnv.New64a()
	fmt.Fprintf(h, "%d|%s|%s|%s|%s|%d|%d|%g", e.Time.UnixNano(), e.Route, e.IP, e.Method, e.Path, e.Status, e.Bytes, e.DurationMS)
	return h.Sum64()
}

// round reads every site's new entries.
func (in *ingester) round(ctx context.Context, now time.Time) error {
	m := in.m
	svc := m.services()
	if svc == nil {
		return errNoServices
	}
	ds, err := m.store(ctx)
	if err != nil {
		return err
	}
	sites, err := m.sites(ctx)
	if err != nil || len(sites) == 0 {
		return err
	}
	s := m.settings(ctx)
	var errs []error
	for _, st := range sites {
		// A site's entries are on the edge of the server it runs on.
		router, err := capabilities.EdgeOf(ctx, svc.Capabilities, svc.Edge, st.raw.Server)
		if err != nil {
			errs = append(errs, fmt.Errorf("site %s: %w", st.ID, err))
			continue
		}
		reader, ok := router.(edge.AccessLogReader)
		if !ok {
			continue
		}
		if err := in.site(ctx, reader, ds, s, st, now); err != nil {
			errs = append(errs, fmt.Errorf("site %s: %w", st.ID, err))
		}
	}
	errs = append(errs, in.flush(ctx, ds, now), m.archive(ds).Trim())
	in.mu.Lock()
	in.stats.Rounds++
	in.stats.LastAt = now
	in.mu.Unlock()
	return errors.Join(errs...)
}

// read fetches a site's entries since a time, oldest first. Each page asks
// for what came before the oldest of the page before, that moment
// included, since several entries can share it; the entries read twice
// that way are left out by their fingerprints. Of more than a round holds,
// the newest are read.
func (in *ingester) read(ctx context.Context, reader edge.AccessLogReader, id store.ID, since time.Time) ([]edge.AccessEntry, error) {
	var out []edge.AccessEntry
	seen := map[uint64]bool{}
	q := edge.AccessQuery{Since: since, Limit: ingestPage}
	size := 0
	for page := 0; page < ingestMaxPages && size < ingestMaxBytes; page++ {
		entries, err := reader.AccessLog(ctx, id, q)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if fp := fingerprint(e); !seen[fp] {
				seen[fp] = true
				out = append(out, e)
				size += 256 + len(e.Host) + len(e.Path) + len(e.Referer) + len(e.UserAgent)
			}
		}
		if len(entries) < ingestPage {
			break
		}
		oldest := entries[len(entries)-1].Time.Add(time.Nanosecond)
		if !q.Before.IsZero() && !oldest.Before(q.Before) {
			break
		}
		q.Before = oldest
	}
	slices.Reverse(out)
	slices.SortStableFunc(out, func(a, b edge.AccessEntry) int { return a.Time.Compare(b.Time) })
	return out, nil
}

// site reads one site's new entries.
func (in *ingester) site(ctx context.Context, reader edge.AccessLogReader, ds *dataStore, s settingsOf, st site, now time.Time) error {
	name := "access:" + string(st.ID)
	var cur accessCursor
	if raw, ok, err := readCursor(ctx, ds.db, name); err != nil {
		return err
	} else if ok {
		_ = json.Unmarshal([]byte(raw), &cur)
	}
	since := cur.T.Add(-ingestOverlap)
	if cur.T.IsZero() {
		// A site read for the first time starts with the last hour.
		since = now.Add(-time.Hour)
	}
	entries, err := in.read(ctx, reader, st.ID, since)
	if err != nil {
		return err
	}
	floor := since
	if cur.Floor.After(floor) {
		floor = cur.Floor
	}
	seen := map[uint64]bool{}
	for _, s := range cur.Seen {
		seen[s.FP] = true
	}
	var fresh []edge.AccessEntry
	var prints []uint64
	for _, e := range entries {
		if e.Time.Before(floor) {
			continue
		}
		fp := fingerprint(e)
		if seen[fp] {
			continue
		}
		seen[fp] = true
		fresh = append(fresh, e)
		prints = append(prints, fp)
	}
	if len(fresh) == 0 {
		return nil
	}
	rawCursor, err := json.Marshal(cur.advance(fresh, prints, maxCursorEntries))
	if err != nil {
		return err
	}
	counting := s.analyticsOn() && st.Analytics != nil
	var geo *geoDB
	var salts map[string][]byte
	if counting {
		geo = in.m.countries(ctx, ds)
		if salts, err = in.daySalts(ds.dir, fresh); err != nil {
			return err
		}
	}
	err = ds.db.Write(ctx, func(tx *sql.Tx) error {
		if err := in.analyze(ctx, tx, s, st, geo, salts, fresh, counting); err != nil {
			return err
		}
		return writeCursor(ctx, tx, name, string(rawCursor))
	})
	if err != nil {
		// The cursor stays where it was and the next round reads these
		// entries again, so they are counted and archived only now, once.
		return err
	}
	in.count(st, fresh, now)
	in.mu.Lock()
	in.stats.Entries += int64(len(fresh))
	in.mu.Unlock()
	return in.m.archive(ds).Append(st.ID, fresh)
}

// count adds entries to their minutes' errors and response times.
func (in *ingester) count(st site, entries []edge.AccessEntry, now time.Time) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, e := range entries {
		k := minuteKey{Site: st.ID, T: e.Time.Unix() / resMinute * resMinute}
		acc, ok := in.minutes[k]
		if !ok {
			acc = &minuteAcc{Scope: st.Scope}
			in.minutes[k] = acc
		}
		acc.N++
		acc.DurSum += e.DurationMS
		if e.Status >= 500 {
			acc.Errors++
		}
		acc.Received = now
	}
}

// flush writes the minutes' errors and response times: errors added as
// they come in, so entries that arrive late count too, and the average
// response time of what came in.
func (in *ingester) flush(ctx context.Context, ds *dataStore, now time.Time) error {
	in.mu.Lock()
	byMinute := map[int64][]sample{}
	adds := map[int64][]sample{}
	for k, acc := range in.minutes {
		if acc.N == 0 {
			continue
		}
		if d := acc.Errors - acc.Flushed; d > 0 || !acc.Written {
			adds[k.T] = append(adds[k.T], sample{Key: seriesKey{Name: MetricErrors, Target: string(k.Site)}, Scope: acc.Scope, Resource: k.Site, Value: float64(acc.Errors - acc.Flushed)})
		}
		byMinute[k.T] = append(byMinute[k.T], sample{Key: seriesKey{Name: MetricLatency, Target: string(k.Site)}, Scope: acc.Scope, Resource: k.Site, Value: acc.DurSum / float64(acc.N)})
		acc.Flushed, acc.Written = acc.Errors, true
		if now.Sub(acc.Received) > 10*time.Minute {
			delete(in.minutes, k)
		}
	}
	in.mu.Unlock()
	var errs []error
	for t, samples := range adds {
		errs = append(errs, ds.metrics.WriteAdd(ctx, time.Unix(t, 0), samples))
	}
	for t, samples := range byMinute {
		errs = append(errs, ds.metrics.Write(ctx, time.Unix(t, 0), samples))
	}
	return errors.Join(errs...)
}

// hourAcc is what an hour of a site's traffic adds.
type hourAcc struct {
	Requests, Pageviews, Visitors, Bytes int64
	S2, S3, S4, S5                       int64
	DurSum                               float64
	Hist                                 []int64
	Bots, BotBytes                       int64
}

// dimKey is one value of one dimension on one day.
type dimKey struct{ Day, Dim, Key string }

// dimAcc is what a value of a dimension adds.
type dimAcc struct{ Hits, Visitors, Bytes int64 }

// Dimensions of a site's analytics.
const (
	DimPage     = "page"
	DimReferrer = "referrer"
	DimCountry  = "country"
	DimDevice   = "device"
	DimBrowser  = "browser"
	DimOS       = "os"
	DimStatus   = "status"
	DimBotClass = "botclass"
	DimBot      = "bot"
	DimWAF      = "waf"
)

// analyze adds entries to a site's traffic, and with counting to its
// visitor analytics, in the transaction that moves its cursor on.
func (in *ingester) analyze(ctx context.Context, tx *sql.Tx, s settingsOf, st site, geo *geoDB, salts map[string][]byte, entries []edge.AccessEntry, counting bool) error {
	hours := map[int64]*hourAcc{}
	dims := map[dimKey]*dimAcc{}
	dim := func(day, d, key string) *dimAcc {
		k := dimKey{day, d, key}
		acc, ok := dims[k]
		if !ok {
			acc = &dimAcc{}
			dims[k] = acc
		}
		return acc
	}
	known := map[string]map[int64]bool{}
	// visitors is how many each day has.
	visitors := map[string]int{}
	var ignore []netip.Prefix
	if counting {
		for _, n := range st.Analytics.Spec.Ignore {
			if p, ok := parseNetwork(n); ok {
				ignore = append(ignore, p)
			}
		}
	}
	for _, e := range entries {
		addr, _ := netip.ParseAddr(e.IP)
		hour := e.Time.Unix() / resHour * resHour
		day := e.Time.UTC().Format(time.DateOnly)
		h, ok := hours[hour]
		if !ok {
			h = &hourAcc{Hist: make([]int64, len(durationBuckets)+1)}
			hours[hour] = h
		}
		h.Requests++
		h.Bytes += e.Bytes
		switch e.Status / 100 {
		case 2:
			h.S2++
		case 3:
			h.S3++
		case 4:
			h.S4++
		case 5:
			h.S5++
		}
		h.DurSum += e.DurationMS
		h.Hist[durationBucket(e.DurationMS)]++
		dim(day, DimStatus, strconv.Itoa(e.Status)).Hits++
		if e.WAF != "" {
			w := dim(day, DimWAF, e.WAF)
			w.Hits++
			w.Bytes += e.Bytes
		}
		class := e.Bot
		if class == "" {
			class = string(edge.ClassifyBot(e.UserAgent))
		}
		if class != string(edge.BotHuman) {
			h.Bots++
			h.BotBytes += e.Bytes
			c := dim(day, DimBotClass, class)
			c.Hits++
			c.Bytes += e.Bytes
			b := dim(day, DimBot, class+"|"+botName(e.UserAgent))
			b.Hits++
			b.Bytes += e.Bytes
			continue
		}
		hc := dim(day, DimBotClass, string(edge.BotHuman))
		hc.Hits++
		hc.Bytes += e.Bytes
		// Requests the firewall stopped are attacks, not visits.
		if !counting || e.WAF == "blocked" || (addr.IsValid() && (s.ignored(addr) || slices.ContainsFunc(ignore, func(p netip.Prefix) bool { return p.Contains(addr.Unmap()) }))) {
			continue
		}
		pv := pageView(e.Method, e.Path, e.Status)
		var views int64
		if pv {
			views = 1
			h.Pageviews++
			path := e.Path
			if len(path) > maxPathLength {
				path = path[:maxPathLength]
			}
			dim(day, DimPage, path).Hits++
		}
		salt, ok := salts[day]
		if !ok {
			return fmt.Errorf("there is no salt for %s", day)
		}
		visitor := visitorHash(salt, st.ID, e.IP, e.UserAgent)
		if known[day] == nil {
			known[day] = map[int64]bool{}
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM monitoring_visitors WHERE site = ? AND day = ?`, string(st.ID), day).Scan(&n); err != nil {
				return err
			}
			visitors[day] = n
		}
		isNew := false
		if !known[day][visitor] && visitors[day] < in.limits.visitors {
			known[day][visitor] = true
			res, err := tx.ExecContext(ctx, `INSERT INTO monitoring_visitors (site, day, hash) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, string(st.ID), day, visitor)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				isNew = true
				visitors[day]++
			}
		}
		agentInfo := parseAgent(e.UserAgent)
		country := geo.country(addr)
		var newVisitor int64
		if isNew {
			newVisitor = 1
			h.Visitors++
		}
		for _, d := range []struct{ dim, key string }{{DimCountry, country}, {DimDevice, agentInfo.Device}, {DimBrowser, agentInfo.Browser}, {DimOS, agentInfo.OS}} {
			acc := dim(day, d.dim, d.key)
			acc.Hits += views
			acc.Visitors += newVisitor
		}
		if pv {
			ref := referrerHost(e.Referer, st.own)
			acc := dim(day, DimReferrer, ref)
			acc.Hits++
			acc.Visitors += newVisitor
		}
	}
	for _, hour := range slices.Sorted(maps.Keys(hours)) {
		h := hours[hour]
		var histRaw string
		err := tx.QueryRowContext(ctx, `SELECT dur_hist FROM monitoring_site_hours WHERE site = ? AND hour = ?`, string(st.ID), hour).Scan(&histRaw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var prev []int64
		_ = json.Unmarshal([]byte(histRaw), &prev)
		// An hour counted before the narrow buckets carries on in them.
		for i, n := range currentHist(prev) {
			h.Hist[i] += n
		}
		hist, _ := json.Marshal(h.Hist)
		if _, err := tx.ExecContext(ctx, `INSERT INTO monitoring_site_hours (site, hour, requests, pageviews, visitors, bytes, s2xx, s3xx, s4xx, s5xx, dur_sum, dur_hist, bots, bot_bytes)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (site, hour) DO UPDATE SET requests = requests + excluded.requests, pageviews = pageviews + excluded.pageviews,
				visitors = visitors + excluded.visitors, bytes = bytes + excluded.bytes, s2xx = s2xx + excluded.s2xx, s3xx = s3xx + excluded.s3xx,
				s4xx = s4xx + excluded.s4xx, s5xx = s5xx + excluded.s5xx, dur_sum = dur_sum + excluded.dur_sum, dur_hist = excluded.dur_hist,
				bots = bots + excluded.bots, bot_bytes = bot_bytes + excluded.bot_bytes`,
			string(st.ID), hour, h.Requests, h.Pageviews, h.Visitors, h.Bytes, h.S2, h.S3, h.S4, h.S5, h.DurSum, string(hist), h.Bots, h.BotBytes); err != nil {
			return err
		}
	}
	// What was asked for the most comes first, so that is what a day that
	// gets full still takes.
	had := map[dimKey]map[string]bool{}
	for _, k := range slices.SortedFunc(maps.Keys(dims), func(a, b dimKey) int {
		return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(a.Dim, b.Dim), cmp.Compare(dims[b].Hits, dims[a].Hits), cmp.Compare(a.Key, b.Key))
	}) {
		d := dims[k]
		if most, ok := in.limits.values[k.Dim]; ok {
			of := dimKey{Day: k.Day, Dim: k.Dim}
			if had[of] == nil {
				values, err := dayValues(ctx, tx, st.ID, of)
				if err != nil {
					return err
				}
				had[of] = values
			}
			switch {
			case had[of][k.Key]:
			case len(had[of]) < most:
				had[of][k.Key] = true
			case k.Dim == DimBot:
				class, _, _ := strings.Cut(k.Key, "|")
				k.Key = class + "|" + BotOther
			default:
				continue
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO monitoring_site_days (site, day, dim, key, hits, visitors, bytes) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (site, day, dim, key) DO UPDATE SET hits = hits + excluded.hits, visitors = visitors + excluded.visitors, bytes = bytes + excluded.bytes`,
			string(st.ID), k.Day, k.Dim, k.Key, d.Hits, d.Visitors, d.Bytes); err != nil {
			return err
		}
	}
	return nil
}

// dayValues are the values a dimension of a site's day has.
func dayValues(ctx context.Context, tx *sql.Tx, site store.ID, of dimKey) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT key FROM monitoring_site_days WHERE site = ? AND day = ? AND dim = ?`, string(site), of.Day, of.Dim)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out[key] = true
	}
	return out, rows.Err()
}

// visitorHash stands for a visitor of a site on one day: the day's salt
// makes it useless the day after, and nothing else of the visitor is kept.
func visitorHash(salt []byte, siteID store.ID, ip, ua string) int64 {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte{0})
	h.Write([]byte(siteID))
	h.Write([]byte{0})
	h.Write([]byte(ip))
	h.Write([]byte{0})
	h.Write([]byte(ua))
	return int64(binary.BigEndian.Uint64(h.Sum(nil)[:8]))
}

// pruneAnalytics drops the hours and days of analytics the retention no
// longer keeps, and the visitors and salts of days that are over.
func (m *Module) pruneAnalytics(ctx context.Context, ds *dataStore, now time.Time, s settingsOf) error {
	r := s.retention()
	yesterday := now.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	err := ds.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitoring_visitors WHERE day < ?`, yesterday); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitoring_site_hours WHERE hour < ?`, now.Add(-r.Hours).Unix()); err != nil {
			return err
		}
		if r.Days > 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM monitoring_site_days WHERE day < ?`, now.Add(-r.Days).UTC().Format(time.DateOnly)); err != nil {
				return err
			}
		}
		return nil
	})
	return errors.Join(err, m.ingest.pruneSalts(ds.dir, yesterday))
}

// forgetSite drops everything kept of a site that was deleted: its
// traffic and analytics, its access log archive and where reading its log
// left off.
func (m *Module) forgetSite(ctx context.Context, id store.ID) error {
	ds, err := m.store(ctx)
	if err != nil {
		return err
	}
	err = ds.db.Write(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM monitoring_site_hours WHERE site = ?`,
			`DELETE FROM monitoring_site_days WHERE site = ?`,
			`DELETE FROM monitoring_visitors WHERE site = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, string(id)); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM monitoring_cursors WHERE name = ?`, "access:"+string(id))
		return err
	})
	return errors.Join(err, m.archive(ds).Forget(id), ds.metrics.Forget(ctx, id))
}

// visitorDims are the dimensions only counting visitors records.
var visitorDims = []string{DimPage, DimReferrer, DimCountry, DimDevice, DimBrowser, DimOS}

// forgetVisitors drops what was counted of a site's visitors once its
// analytics are turned off: who they were, the pages they looked at, where
// they came from and what they used. Its traffic stays, as it is recorded
// for every site.
func (m *Module) forgetVisitors(ctx context.Context, id store.ID) error {
	ds, err := m.store(ctx)
	if err != nil {
		return err
	}
	return ds.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitoring_visitors WHERE site = ?`, string(id)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE monitoring_site_hours SET visitors = 0, pageviews = 0 WHERE site = ?`, string(id)); err != nil {
			return err
		}
		args := []any{string(id)}
		for _, d := range visitorDims {
			args = append(args, d)
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM monitoring_site_days WHERE site = ? AND dim IN (`+placeholders(len(visitorDims))+`)`, args...)
		return err
	})
}
