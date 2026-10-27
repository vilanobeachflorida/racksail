package monitoring

import (
	"context"
	"encoding/json"
	"math"
	"sort"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A site's analytics over a range: totals, a series by hour or by day, and
// the top values of each dimension. Requests, bandwidth, statuses and
// response times are recorded for every site; visitors, page views, pages,
// referrers, countries and devices only while analytics are on for it.
// Visitors are counted once a day, so over several days they add up the
// days' visitors: telling the same visitor apart from one day to the next
// is exactly what the daily salt prevents.

// AnalyticsTotals are a site's figures over a range.
type AnalyticsTotals struct {
	Visitors  int64   `json:"visitors" doc:"Visitors, counted once a day each, added up over the days"`
	Pageviews int64   `json:"pageviews" doc:"Pages people looked at"`
	Requests  int64   `json:"requests" doc:"Every request the site answered, bots' included"`
	Bytes     int64   `json:"bytes" doc:"What the site sent, in bytes"`
	Bots      int64   `json:"bots" doc:"Requests from bots"`
	BotBytes  int64   `json:"botBytes" doc:"What the site sent bots, in bytes"`
	S2xx      int64   `json:"s2xx" doc:"Answers with a 2xx status"`
	S3xx      int64   `json:"s3xx" doc:"Answers with a 3xx status"`
	S4xx      int64   `json:"s4xx" doc:"Answers with a 4xx status"`
	S5xx      int64   `json:"s5xx" doc:"Answers with a 5xx status"`
	AvgMS     float64 `json:"avgMs" doc:"How long answers took on average, in milliseconds"`
	P50MS     float64 `json:"p50Ms" doc:"How long half the answers took at most, in milliseconds"`
	P95MS     float64 `json:"p95Ms" doc:"How long 95 in 100 answers took at most, in milliseconds"`
}

// AnalyticsPoint is a site's traffic over one hour or one day.
type AnalyticsPoint struct {
	T         int64   `json:"t" doc:"When the hour or day starts, in milliseconds since 1970"`
	Visitors  int64   `json:"visitors" doc:"Visitors first seen that day in this hour or day"`
	Pageviews int64   `json:"pageviews" doc:"Pages people looked at"`
	Requests  int64   `json:"requests" doc:"Requests the site answered"`
	Bytes     int64   `json:"bytes" doc:"What the site sent, in bytes"`
	Bots      int64   `json:"bots" doc:"Requests from bots"`
	Errors    int64   `json:"errors" doc:"Answers with a server error, 500 or more"`
	AvgMS     float64 `json:"avgMs" doc:"How long answers took on average, in milliseconds"`
}

// Breakdown is one value of a dimension, such as a page or a country.
type Breakdown struct {
	Key      string `json:"key" doc:"The value: a page's path, a referring site, a country's code, a device, a browser, a system, a status code or a bot; empty for a page reached directly or a country the registries don't know"`
	Hits     int64  `json:"hits" doc:"Page views for pages, referrers, countries, devices, browsers and systems; requests for status codes and bots"`
	Visitors int64  `json:"visitors" doc:"Visitors, counted once a day each"`
	Bytes    int64  `json:"bytes,omitempty" doc:"What was sent, in bytes, for bots"`
}

// AnalyticsReport is a site's traffic and visitor analytics over a range.
type AnalyticsReport struct {
	Site store.ID `json:"site" doc:"The site"`
	// Analytics is the site's monitoring.site_analytics, while visitor
	// analytics are on.
	Analytics *store.ID  `json:"analytics,omitempty" doc:"The site's analytics, while visitor analytics are on for it"`
	Since     *time.Time `json:"since,omitempty" doc:"Since when the site's visitors are counted"`
	// Counting says whether visitors are counted now.
	Counting bool `json:"counting" doc:"Whether visitors are counted now: analytics are on for the site, the settings don't turn them off for every site, and the module is on"`
	// Off says the settings turn visitor analytics off for every site.
	Off       bool             `json:"off,omitempty" doc:"Whether the monitoring settings turn visitor analytics off for every site"`
	From      time.Time        `json:"from" doc:"Where the range starts"`
	To        time.Time        `json:"to" doc:"Where the range ends"`
	Step      string           `json:"step" enum:"hour,day" doc:"Whether the series is by hour or by day"`
	Totals    AnalyticsTotals  `json:"totals" doc:"The figures over the whole range"`
	Series    []AnalyticsPoint `json:"series" doc:"The traffic by hour or by day"`
	Pages     []Breakdown      `json:"pages" doc:"The pages looked at most"`
	Referrers []Breakdown      `json:"referrers" doc:"Where visitors came from; empty for direct visits"`
	Countries []Breakdown      `json:"countries" doc:"Where visitors are, by the country their address is held in"`
	Devices   []Breakdown      `json:"devices" doc:"What visitors use: desktop, mobile, tablet or other"`
	Browsers  []Breakdown      `json:"browsers" doc:"Visitors' browsers"`
	Systems   []Breakdown      `json:"systems" doc:"Visitors' operating systems"`
	Statuses  []Breakdown      `json:"statuses" doc:"The statuses the site answered with"`
}

// topN is how many values of a dimension an answer lists.
const topN = 20

// siteAnalytics reads a site's analytics.
func (m *Module) siteAnalytics(ctx context.Context, ds *dataStore, id store.ID, from, to time.Time) (AnalyticsReport, error) {
	out := AnalyticsReport{Site: id, From: from, To: to, Step: "hour", Series: []AnalyticsPoint{}}
	step := int64(resHour)
	if to.Sub(from) > 72*time.Hour {
		out.Step, step = "day", resDay
	}
	rows, err := ds.db.Reader().QueryContext(ctx, `SELECT hour, requests, pageviews, visitors, bytes, s2xx, s3xx, s4xx, s5xx, dur_sum, dur_hist, bots, bot_bytes
		FROM monitoring_site_hours WHERE site = ? AND hour >= ? AND hour < ? ORDER BY hour`, string(id), from.Unix()/resHour*resHour, to.Unix())
	if err != nil {
		return out, err
	}
	defer rows.Close()
	hist := make([]int64, len(durationBuckets)+1)
	var durSum float64
	points := map[int64]*AnalyticsPoint{}
	durs := map[int64]float64{}
	for rows.Next() {
		var hour int64
		var r AnalyticsTotals
		var ds float64
		var h string
		if err := rows.Scan(&hour, &r.Requests, &r.Pageviews, &r.Visitors, &r.Bytes, &r.S2xx, &r.S3xx, &r.S4xx, &r.S5xx, &ds, &h, &r.Bots, &r.BotBytes); err != nil {
			return out, err
		}
		t := &out.Totals
		t.Requests += r.Requests
		t.Pageviews += r.Pageviews
		t.Visitors += r.Visitors
		t.Bytes += r.Bytes
		t.S2xx += r.S2xx
		t.S3xx += r.S3xx
		t.S4xx += r.S4xx
		t.S5xx += r.S5xx
		t.Bots += r.Bots
		t.BotBytes += r.BotBytes
		durSum += ds
		var hh []int64
		_ = json.Unmarshal([]byte(h), &hh)
		for i := range hist {
			if i < len(hh) {
				hist[i] += hh[i]
			}
		}
		key := hour / step * step
		p, ok := points[key]
		if !ok {
			p = &AnalyticsPoint{T: key * 1000}
			points[key] = p
		}
		p.Visitors += r.Visitors
		p.Pageviews += r.Pageviews
		p.Requests += r.Requests
		p.Bytes += r.Bytes
		p.Bots += r.Bots
		p.Errors += r.S5xx
		durs[key] += ds
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	for key, p := range points {
		if p.Requests > 0 {
			p.AvgMS = math.Round(durs[key]/float64(p.Requests)*10) / 10
		}
		out.Series = append(out.Series, *p)
	}
	sort.Slice(out.Series, func(i, j int) bool { return out.Series[i].T < out.Series[j].T })
	if out.Totals.Requests > 0 {
		out.Totals.AvgMS = math.Round(durSum/float64(out.Totals.Requests)*10) / 10
		out.Totals.P50MS = percentile(hist, 0.5)
		out.Totals.P95MS = percentile(hist, 0.95)
	}
	fromDay, toDay := from.UTC().Format(time.DateOnly), to.Add(-time.Nanosecond).UTC().Format(time.DateOnly)
	for _, d := range []struct {
		dim   string
		into  *[]Breakdown
		order string
	}{
		{DimPage, &out.Pages, "hits"}, {DimReferrer, &out.Referrers, "hits"}, {DimCountry, &out.Countries, "visitors"},
		{DimDevice, &out.Devices, "visitors"}, {DimBrowser, &out.Browsers, "visitors"}, {DimOS, &out.Systems, "visitors"},
		{DimStatus, &out.Statuses, "hits"},
	} {
		list, err := breakdown(ctx, ds, id, d.dim, fromDay, toDay, d.order, topN)
		if err != nil {
			return out, err
		}
		*d.into = list
	}
	return out, nil
}

// breakdown lists the top values of a dimension over days.
func breakdown(ctx context.Context, ds *dataStore, id store.ID, dim, fromDay, toDay, order string, limit int) ([]Breakdown, error) {
	orderBy := "sum(hits) DESC, sum(visitors) DESC, key"
	if order == "visitors" {
		orderBy = "sum(visitors) DESC, sum(hits) DESC, key"
	}
	rows, err := ds.db.Reader().QueryContext(ctx, `SELECT key, sum(hits), sum(visitors), sum(bytes) FROM monitoring_site_days
		WHERE site = ? AND dim = ? AND day >= ? AND day <= ? GROUP BY key ORDER BY `+orderBy+` LIMIT ?`, string(id), dim, fromDay, toDay, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Breakdown{}
	for rows.Next() {
		var b Breakdown
		if err := rows.Scan(&b.Key, &b.Hits, &b.Visitors, &b.Bytes); err != nil {
			return nil, err
		}
		if b.Hits == 0 && b.Visitors == 0 {
			continue
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// percentile estimates a percentile of response times from their
// histogram, spreading each bucket's answers evenly over it.
func percentile(hist []int64, q float64) float64 {
	var total int64
	for _, n := range hist {
		total += n
	}
	if total == 0 {
		return 0
	}
	want := q * float64(total)
	var seen float64
	for i, n := range hist {
		if seen+float64(n) >= want && n > 0 {
			lower := 0.0
			if i > 0 {
				lower = durationBuckets[i-1]
			}
			upper := lower * 2
			if i < len(durationBuckets) {
				upper = durationBuckets[i]
			}
			return math.Round(lower + (upper-lower)*(want-seen)/float64(n))
		}
		seen += float64(n)
	}
	return durationBuckets[len(durationBuckets)-1]
}
