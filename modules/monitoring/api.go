package monitoring

import (
	"cmp"
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's operations beyond those of its kinds: the overview, metrics
// and their charts, services, logs, the access log archive, sites'
// analytics and bots, alerts, early warnings, security, and the
// Prometheus endpoint.

const tag = "Monitoring"

func authServer() auth.Target { return auth.Target{Scope: store.ServerScope()} }

func badQuery(err error) error { return i18n.ErrBadRequest.New("reason", err.Error()) }

// RangeParams choose a time range. Types embedded in operations' inputs are
// exported, or huma doesn't read their fields.
type RangeParams struct {
	From time.Time `query:"from" doc:"Where the range starts; a day before its end when left out"`
	To   time.Time `query:"to" doc:"Where the range ends; now when left out"`
}

// span returns the range, checked.
func (m *Module) span(p RangeParams, def time.Duration) (time.Time, time.Time, error) {
	to := p.To.UTC()
	if to.IsZero() {
		to = m.now()
	}
	from := p.From.UTC()
	if from.IsZero() {
		from = to.Add(-def)
	}
	switch {
	case !from.Before(to):
		return from, to, ErrBadRange.New("reason", "ends before it starts")
	case to.Sub(from) > 3*366*24*time.Hour:
		return from, to, ErrBadRange.New("reason", "can't span more than three years")
	}
	return from, to, nil
}

// SystemOverview is the server now.
type SystemOverview struct {
	CPU           *float64             `json:"cpu,omitempty" doc:"The share of CPU time spent working over the last minute, in percent"`
	Load          *float64             `json:"load,omitempty" doc:"The run queue averaged over a minute"`
	MemoryUsed    *float64             `json:"memoryUsed,omitempty" doc:"Memory in use, in bytes"`
	MemoryPercent *float64             `json:"memoryPercent,omitempty" doc:"The share of memory in use, in percent"`
	Swap          *float64             `json:"swap,omitempty" doc:"Swap in use, in bytes"`
	Filesystems   []FilesystemOverview `json:"filesystems" doc:"Every filesystem with its use"`
	CPUs          int                  `json:"cpus" doc:"How many CPUs the server has"`
	MemoryTotal   int64                `json:"memoryTotal" doc:"How much memory the server has, in bytes"`
	Uptime        float64              `json:"uptime" doc:"How long the server has been up, in seconds"`
}

// FilesystemOverview is a filesystem's use.
type FilesystemOverview struct {
	Mount   string  `json:"mount" doc:"Where it is mounted"`
	Used    int64   `json:"used" doc:"Space in use, in bytes"`
	Size    int64   `json:"size" doc:"Space it has for files, in bytes"`
	Percent float64 `json:"percent" doc:"The share in use, in percent"`
}

// TopUser is a resource and what it uses.
type TopUser struct {
	Key      string      `json:"key" doc:"What its metrics are about"`
	Name     string      `json:"name" doc:"What it is"`
	Resource store.ID    `json:"resource,omitempty" doc:"The resource"`
	Kind     string      `json:"kind,omitempty" doc:"Its kind"`
	Scope    store.Scope `json:"scope" doc:"Who it belongs to"`
	CPU      float64     `json:"cpu" doc:"The CPU it took over the last minute, in percent of one CPU"`
	Memory   float64     `json:"memory" doc:"The memory it uses, in bytes"`
}

// Overview is monitoring at a glance, as far as the caller may see.
type Overview struct {
	System *SystemOverview `json:"system,omitempty" doc:"The server now, for those who may see it, once its first minute is recorded"`
	// Collected is when metrics were last recorded.
	Collected       *time.Time `json:"collected,omitempty" doc:"When metrics were last recorded"`
	Running         bool       `json:"running" doc:"Whether the module records metrics now"`
	Services        int        `json:"services" doc:"How many services there are"`
	ServicesDown    int        `json:"servicesDown" doc:"How many services are down or degraded"`
	Checks          int        `json:"checks" doc:"How many checks there are"`
	ChecksDown      int        `json:"checksDown" doc:"How many checks are down"`
	AlertsFiring    int        `json:"alertsFiring" doc:"How many alerts fire"`
	Warnings        int        `json:"warnings" doc:"How many early warnings hold"`
	SecurityUpdates *int       `json:"securityUpdates,omitempty" doc:"How many Debian security updates are waiting, for those who may see the server's"`
	Vulnerabilities *int       `json:"vulnerabilities,omitempty" doc:"How many known vulnerabilities the runtimes have, for those who may see the server's"`
	Top             []TopUser  `json:"top" doc:"What uses the most CPU and memory"`
}

type overviewOutput struct{ Body Overview }

// MetricsCatalog lists the metrics Racksail records.
type MetricsCatalog struct {
	Metrics []MetricInfo `json:"metrics" doc:"Every metric the module records itself, and the modules' own it has recorded"`
}

type metricsCatalogOutput struct{ Body MetricsCatalog }

type seriesInput struct {
	Target   string   `query:"target" maxLength:"256" doc:"Only the series about this: a resource's ID, a mount point, a disk, an interface or a check's ID"`
	Resource store.ID `query:"resource" doc:"Only the series about this resource"`
	Prefix   string   `query:"prefix" maxLength:"128" doc:"Only metrics whose names start with this, such as system. or resource."`
	Cursor   string   `query:"cursor" maxLength:"1024" doc:"Continues a list where the page before it ended"`
	Limit    int      `query:"limit" minimum:"0" maximum:"5000" doc:"How many series a page holds; 500 when left out"`
}

// seriesPage is how many series a page of the list holds when the
// request doesn't say.
const seriesPage = 500

// SeriesList lists series of metrics.
type SeriesList struct {
	Series []SeriesInfo `json:"series" doc:"The series the caller may see on this page, by metric, then target"`
	Next   string       `json:"next,omitempty" doc:"The cursor of the next page; empty on the last one"`
}

type seriesOutput struct{ Body SeriesList }

type queryInput struct {
	RangeParams
	Names  []string `query:"name,explode" minItems:"1" maxItems:"20" doc:"The metrics to chart; repeat it for several"`
	Target string   `query:"target" maxLength:"256" doc:"What the series are about: a resource's ID, a mount point, a disk, an interface or a check's ID; the server when left out"`
	Step   int      `query:"step" minimum:"0" maximum:"31536000" doc:"How many seconds each point sums up; chosen for about 300 points when left out"`
}

// ChartSeries is one series of a chart.
type ChartSeries struct {
	Name   string            `json:"name" doc:"The metric"`
	Target string            `json:"target,omitempty" doc:"What it is about"`
	Labels map[string]string `json:"labels,omitempty" doc:"What tells it apart from the metric's other series"`
	Unit   string            `json:"unit" doc:"What its values count"`
	Points []Point           `json:"points" doc:"Its values, oldest first"`
}

// Chart is metrics over a range.
type Chart struct {
	From       time.Time     `json:"from" doc:"Where the range starts"`
	To         time.Time     `json:"to" doc:"Where the range ends"`
	Resolution int64         `json:"resolution" doc:"The resolution the values were kept at, in seconds: 60, 3600 or 86400"`
	Step       int64         `json:"step" doc:"How many seconds each point sums up"`
	Series     []ChartSeries `json:"series" doc:"The series of the metrics asked for"`
}

type chartOutput struct{ Body Chart }

// ServiceList lists the services that run.
type ServiceList struct {
	Services []Service `json:"services" doc:"What runs, as far as the caller may see"`
}

type servicesOutput struct{ Body ServiceList }

type logsInput struct {
	LogFilter
	After  string `query:"after" maxLength:"512" doc:"Carry on after this line's cursor"`
	Limit  int    `query:"limit" minimum:"0" maximum:"5000" doc:"How many lines; 200 when left out"`
	Newest bool   `query:"newest" doc:"The newest lines first"`
}

type logsOutput struct{ Body LogPage }

type logStreamInput struct {
	LogFilter
	LastEventID string `header:"Last-Event-ID" maxLength:"512" doc:"The last line the client got, to resume after it"`
}

type siteInput struct {
	ID store.ID `path:"id" doc:"The site's ID"`
	RangeParams
}

type accessInput struct {
	ID store.ID `path:"id" doc:"The site's ID"`
	RangeParams
	Grep   string `query:"grep" maxLength:"256" doc:"Only entries whose path, host, address, referrer or user agent contain this, ignoring case"`
	Status int    `query:"status" minimum:"0" maximum:"599" doc:"Only answers of one class, 1 to 5 for 1xx to 5xx, or one status"`
	Limit  int    `query:"limit" minimum:"0" maximum:"2000" doc:"How many entries; 200 when left out"`
}

// AccessEntry is one request a site answered, as its access log keeps it.
type AccessEntry struct {
	Time       time.Time `json:"time" doc:"When the request arrived"`
	Host       string    `json:"host" doc:"The host asked for"`
	Method     string    `json:"method" doc:"The request's method"`
	Path       string    `json:"path" doc:"The path asked for, without the query"`
	Status     int       `json:"status" doc:"The status of the answer"`
	Bytes      int64     `json:"bytes" doc:"The bytes of the answer's body"`
	DurationMS float64   `json:"durationMs" doc:"How long the answer took, in milliseconds"`
	IP         string    `json:"ip" doc:"The client's address"`
	Referer    string    `json:"referer,omitempty" doc:"The page that linked to it"`
	UserAgent  string    `json:"userAgent,omitempty" doc:"The client's user agent"`
	Bot        string    `json:"bot,omitempty" doc:"The class of client: human, search, ai or other"`
	Cache      string    `json:"cache,omitempty" doc:"What the page cache did: hit, miss or bypass"`
	WAF        string    `json:"waf,omitempty" doc:"What the firewall did: detected or blocked"`
}

// AccessSearch is what a search of a site's access log found.
type AccessSearch struct {
	Entries []AccessEntry `json:"entries" doc:"The entries, newest first"`
	Days    []ArchiveDay  `json:"days" doc:"The days the archive keeps, oldest first"`
}

type accessOutput struct{ Body AccessSearch }

type analyticsOutput struct{ Body AnalyticsReport }

type botsOutput struct{ Body SiteBots }

type botsChangeInput struct {
	api.ChangeParams
	ID   store.ID `path:"id" doc:"The site's ID"`
	Body BotsChange
}

// FiringAlert is an alert that fires now.
type FiringAlert struct {
	Rule     store.ID     `json:"rule" doc:"The alert rule"`
	Name     string       `json:"name" doc:"The rule's name"`
	Scope    store.Scope  `json:"scope" doc:"Who the rule belongs to"`
	Severity string       `json:"severity" doc:"How urgent it is"`
	Since    *time.Time   `json:"since,omitempty" doc:"When it started firing"`
	Detail   string       `json:"detail,omitempty" doc:"What made it fire, in English"`
	Reason   *AlertReason `json:"reason,omitempty" doc:"What made it fire, for screens to put in their own words"`
	Value    *float64     `json:"value,omitempty" doc:"The value it fires with"`
	Held     bool         `json:"held,omitempty" doc:"Whether its notifications are held back, until it is no longer muted or no hook holds them back"`
}

type alertsInput struct {
	Days int `query:"days" minimum:"0" maximum:"90" doc:"How many days of history; 7 when left out"`
}

// AlertsView is the alerts that fire and when alerts fired.
type AlertsView struct {
	Firing  []FiringAlert `json:"firing" doc:"The alerts that fire now"`
	History []AlertRecord `json:"history" doc:"When alerts fired, newest first"`
}

type alertsOutput struct{ Body AlertsView }

// WarningList lists early warnings.
type WarningList struct {
	Warnings []Warning `json:"warnings" doc:"The early warnings that hold, and those that cleared in the last week"`
}

type warningsOutput struct{ Body WarningList }

type dismissWarningInput struct {
	ID string `path:"id" maxLength:"512" doc:"The warning's ID, such as kernel_error"`
	api.KeyedParams
}

type warningOutput struct {
	Status int
	Body   Warning
}

// permDismissWarnings is what dismissing a warning takes: changing
// monitoring's settings, which can leave the warning out altogether.
var permDismissWarnings = auth.KindPermission(Settings.Name(), "update")

type securityInput struct {
	Days int `query:"days" minimum:"0" maximum:"90" doc:"How many days of security events; 7 when left out"`
}

type securityOutput struct{ Body SecurityReport }

type securityCheckInput struct {
	api.KeyedParams
}

// SecurityCheck is what checking for updates and vulnerabilities found.
type SecurityCheck struct {
	Updates         int    `json:"updates" doc:"Package updates waiting"`
	SecurityUpdates int    `json:"securityUpdates" doc:"Debian security updates among them"`
	Vulnerabilities int    `json:"vulnerabilities" doc:"Known vulnerabilities in the runtimes sites use"`
	Error           string `json:"error,omitempty" doc:"What couldn't be checked, and why"`
	// UpdatesOff and VulnerabilitiesOff say which checks the settings turn
	// off, which a check now doesn't run either.
	UpdatesOff         bool `json:"updatesOff,omitempty" doc:"Whether the monitoring settings turn off looking for updates, so they weren't looked for"`
	VulnerabilitiesOff bool `json:"vulnerabilitiesOff,omitempty" doc:"Whether the monitoring settings turn off asking osv.dev about vulnerabilities, so it wasn't asked"`
}

type securityCheckOutput struct {
	Status int
	Body   SecurityCheck
}

type prometheusOutput struct {
	ContentType string `header:"Content-Type" doc:"The Prometheus text format"`
	Body        []byte
}

// registerAPI adds the module's operations. It registers operations and
// nothing else, since it also runs to export the API document.
func (m *Module) registerAPI(a huma.API) {
	base := api.Prefix + "/monitoring"
	register := func(op huma.Operation, info api.Info) *huma.Operation {
		op.Tags, op.Security = []string{tag}, api.Protected
		api.Describe(&op, info)
		return &op
	}

	op := register(huma.Operation{
		OperationID: "getMonitoringOverview", Method: http.MethodGet, Path: base + "/overview",
		Summary: "Get monitoring at a glance",
		Description: "Answers with the server now, its CPU, memory and filesystems, for those who may see the server's metrics, how many services and checks " +
			"there are and how many are down, how many alerts fire and early warnings hold, the security updates and vulnerabilities waiting, and what uses " +
			"the most CPU and memory, as far as the caller may see.",
	}, api.Info{Operation: "overview", Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *struct{}) (*overviewOutput, error) {
		o, err := m.overview(ctx)
		if err != nil {
			return nil, err
		}
		return &overviewOutput{Body: o}, nil
	})

	m.registerStream(a, base)

	op = register(huma.Operation{
		OperationID: "listMonitoringMetrics", Method: http.MethodGet, Path: base + "/metrics",
		Summary:     "List the metrics Racksail records",
		Description: "Lists every metric the module records itself, with its unit and what its series are about, and the modules' own metrics it has recorded.",
	}, api.Info{Operation: "metrics", Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *struct{}) (*metricsCatalogOutput, error) {
		out := &metricsCatalogOutput{}
		out.Body.Metrics = slices.Clone(Metrics)
		if ds, err := m.store(ctx); err == nil {
			if names, err := ds.metrics.Names(ctx, "racksail_"); err == nil {
				for _, name := range names {
					if info, ok := metricInfo(name); ok {
						out.Body.Metrics = append(out.Body.Metrics, info)
					}
				}
			}
		}
		return out, nil
	})

	op = register(huma.Operation{
		OperationID: "listMonitoringSeries", Method: http.MethodGet, Path: base + "/series",
		Summary: "List the series of metrics",
		Description: "Lists the series of metrics the caller may see, each a metric about one target, a page at a time by metric, then target, " +
			"optionally only those about one target or resource, or of metrics with names that start with some text.",
	}, api.Info{Operation: "series", Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *seriesInput) (*seriesOutput, error) {
		ds, err := m.store(ctx)
		if err != nil {
			return nil, err
		}
		f := seriesFilter{Resource: in.Resource, Prefix: in.Prefix}
		if in.Target != "" {
			f.Target = &in.Target
		}
		if in.Cursor != "" {
			after, err := decodeSeriesCursor(in.Cursor)
			if err != nil {
				return nil, err
			}
			f.After = &after
		}
		out := &seriesOutput{}
		out.Body.Series, out.Body.Next, err = m.readableSeries(ctx, ds.metrics, f, cmp.Or(in.Limit, seriesPage))
		if err != nil {
			return nil, err
		}
		return out, nil
	})

	op = register(huma.Operation{
		OperationID: "queryMonitoringMetrics", Method: http.MethodGet, Path: base + "/query",
		Summary: "Chart metrics over a time range",
		Description: "Answers with the values of metrics about one target over a range, each point the average, lowest and highest value over a step: per minute " +
			"for the last two days, per hour for 90 days and per day after that. The server's own metrics need monitoring.server.read; a resource's, reading the resource.",
	}, api.Info{Operation: "query", Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *queryInput) (*chartOutput, error) {
		c, err := m.chart(ctx, in)
		if err != nil {
			return nil, err
		}
		return &chartOutput{Body: c}, nil
	})

	op = register(huma.Operation{
		OperationID: "listMonitoringServices", Method: http.MethodGet, Path: base + "/services",
		Summary: "List the services that run",
		Description: "Lists Racksail's own services and what every module that is on runs, as far as the caller may see: each with the state of its systemd units, " +
			"how its health checks go, the CPU and memory it uses and the resources it depends on.",
	}, api.Info{Operation: "services", Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *struct{}) (*servicesOutput, error) {
		list, err := m.servicesOf(ctx)
		if err != nil {
			return nil, err
		}
		out := &servicesOutput{}
		out.Body.Services = list
		return out, nil
	})

	op = register(huma.Operation{
		OperationID: "readMonitoringLogs", Method: http.MethodGet, Path: base + "/logs",
		Summary: "Read and search logs",
		Description: "Reads the server's journal, which needs monitoring.server.read, or an account's journal namespace, which every service of the account logs to, " +
			"which needs reading the account: only some units' lines, at least a level, with some text, in a time range, newest first or carrying on after a line.",
	}, api.Info{Operation: "logs", Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *logsInput) (*logsOutput, error) {
		q, err := m.journalQuery(ctx, in.LogFilter)
		if err != nil {
			return nil, err
		}
		q.After, q.Limit, q.Newest = in.After, in.Limit, in.Newest
		if err := q.Validate(); err != nil {
			return nil, badQuery(err)
		}
		page, err := m.readLogs(ctx, q)
		if err != nil {
			return nil, err
		}
		return &logsOutput{Body: page}, nil
	})

	op = register(huma.Operation{
		OperationID: "streamMonitoringLogs", Method: http.MethodGet, Path: base + "/logs/stream",
		Summary: "Follow logs",
		Description: "Sends new lines of the server's journal or an account's, with the filters of reading them, as Server-Sent Events as they are written. " +
			"The stream ends after a few minutes; reconnect with Last-Event-ID to carry on.",
		Responses: map[string]*huma.Response{"200": streamResponse[LogLine](a, lineEvent, "MonitoringLogLine", "A stream of Server-Sent Events, one line of the journal per event", "The line")},
	}, api.Info{Operation: "follow-logs", Risk: store.RiskRead, Stream: true})
	huma.Register(a, *op, func(ctx context.Context, in *logStreamInput) (*huma.StreamResponse, error) {
		q, err := m.journalQuery(ctx, in.LogFilter)
		if err != nil {
			return nil, err
		}
		if in.LastEventID != "" {
			check := q
			check.After = in.LastEventID
			if err := check.Validate(); err != nil {
				return nil, badQuery(err)
			}
		}
		return &huma.StreamResponse{Body: m.followLogs(q, in.LastEventID)}, nil
	})

	op = register(huma.Operation{
		OperationID: "searchMonitoringSiteAccess", Method: http.MethodGet, Path: base + "/sites/{id}/access",
		Summary: "Search a site's access log",
		Description: "Searches the compressed daily files a site's access log is kept in, newest first: requests in a range, of a status class or status, " +
			"with some text in their path, host, address, referrer or user agent. It also lists the days the archive keeps.",
	}, api.Info{Kind: webSiteKind, Operation: "access-log", Permission: "web.site.read", Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *accessInput) (*accessOutput, error) {
		st, err := m.readableSite(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		ds, err := m.store(ctx)
		if err != nil {
			return nil, err
		}
		from, to, err := m.span(in.RangeParams, 24*time.Hour)
		if err != nil {
			return nil, err
		}
		entries, err := m.archive(ds).Search(st.ID, AccessQuery{From: from, To: to, Grep: in.Grep, Status: in.Status, Limit: in.Limit})
		if err != nil {
			return nil, err
		}
		days, err := m.archive(ds).Days(st.ID)
		if err != nil {
			return nil, err
		}
		out := &accessOutput{}
		out.Body.Entries, out.Body.Days = make([]AccessEntry, 0, len(entries)), days
		for _, e := range entries {
			out.Body.Entries = append(out.Body.Entries, AccessEntry{
				Time: e.Time, Host: e.Host, Method: e.Method, Path: e.Path, Status: e.Status, Bytes: e.Bytes, DurationMS: e.DurationMS,
				IP: e.IP, Referer: e.Referer, UserAgent: e.UserAgent, Bot: e.Bot, Cache: e.Cache, WAF: e.WAF,
			})
		}
		return out, nil
	})

	op = register(huma.Operation{
		OperationID: "getMonitoringSiteReport", Method: http.MethodGet, Path: base + "/sites/{id}/analytics",
		Summary: "Get a site's traffic and visitor analytics",
		Description: "Answers with a site's requests, bandwidth, response times and status codes over a range, by hour or by day, which are " +
			"recorded for every site, and, while visitor analytics are on for it, its visitors, page views, top pages, referrers, countries, " +
			"devices, browsers and systems. They come from the edge's access log: no tracking script, no cookie. A visitor counts once a day, " +
			"by a hash of their address and browser with a salt that changes every day and is thrown away after it, so nobody can be " +
			"followed from one day to the next.",
	}, api.Info{Kind: webSiteKind, Operation: "analytics", Permission: "web.site.read", Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *siteInput) (*analyticsOutput, error) {
		st, err := m.readableSite(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		ds, err := m.store(ctx)
		if err != nil {
			return nil, err
		}
		from, to, err := m.span(in.RangeParams, 7*24*time.Hour)
		if err != nil {
			return nil, err
		}
		out, err := m.siteAnalytics(ctx, ds, st.ID, from, to)
		if err != nil {
			return nil, err
		}
		on, err := m.analyticsOf(ctx, st.ID)
		if err != nil {
			return nil, err
		}
		out.Off = !m.settings(ctx).analyticsOn()
		if on != nil {
			id := on.ID
			out.Analytics, out.Since = &id, on.Status.Since
			out.Counting = !out.Off && m.running()
		}
		return &analyticsOutput{Body: out}, nil
	})

	op = register(huma.Operation{
		OperationID: "getMonitoringSiteBots", Method: http.MethodGet, Path: base + "/sites/{id}/bots",
		Summary: "See who crawls a site",
		Description: "Answers with a site's requests over a range by class of client, people, search engines, AI crawlers and other bots, the bots that asked the " +
			"most, and what the edge does with each class now: lets it through, limits how often one address may ask, or blocks it, and what robots.txt says.",
	}, api.Info{Kind: webSiteKind, Operation: "bots", Permission: "web.site.read", Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *siteInput) (*botsOutput, error) {
		st, err := m.readableSite(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		ds, err := m.store(ctx)
		if err != nil {
			return nil, err
		}
		from, to, err := m.span(in.RangeParams, 7*24*time.Hour)
		if err != nil {
			return nil, err
		}
		out, err := m.siteBots(ctx, ds, st, from, to)
		if err != nil {
			return nil, err
		}
		return &botsOutput{Body: out}, nil
	})

	op = register(huma.Operation{
		OperationID: "setMonitoringSiteBots", Method: http.MethodPost, Path: base + "/sites/{id}/bots",
		Summary: "Change what the edge does with a site's bots",
		Description: "Changes a site's rules for search engines, AI crawlers and other bots, each allowed, limited to some requests a minute per address or blocked, " +
			"and optionally its robots.txt, as a change of the site: previewed with dryRun=true, applied by the edge without a reload, and undone like any change.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the site's settings"),
	}, api.Info{Kind: webSiteKind, Operation: "set-bots", Permission: "web.site.update", Risk: store.RiskLow, DryRun: true, Reversible: true})
	huma.Register(a, *op, func(ctx context.Context, in *botsChangeInput) (*api.ChangeSetOutput, error) {
		svc := m.services()
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			st, err := m.readableSite(ctx, in.ID)
			if err != nil {
				return changeset.Request{}, err
			}
			return botsChangeRequest(st.raw, in.Body)
		})
	})

	op = register(huma.Operation{
		OperationID: "listMonitoringAlerts", Method: http.MethodGet, Path: base + "/alerts",
		Summary:     "List the alerts that fire, and when alerts fired",
		Description: "Lists the alerts that fire now and when alerts fired and resolved over the days asked for, of the alert rules the caller may see.",
	}, api.Info{Kind: AlertRule.Name(), Operation: "alerts", Permission: "monitoring.alert_rule.read", Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *alertsInput) (*alertsOutput, error) {
		out, err := m.alertsView(ctx, orDefault(in.Days, 7))
		if err != nil {
			return nil, err
		}
		return &alertsOutput{Body: out}, nil
	})

	op = register(huma.Operation{
		OperationID: "listMonitoringWarnings", Method: http.MethodGet, Path: base + "/warnings",
		Summary: "List the early warnings",
		Description: "Lists the early warnings that hold, and those that cleared in the last week, as far as the caller may see: disks forecast to fill up, " +
			"memory that keeps growing, services restarting over and over, spikes of server errors, attacks on sign-ins, sudden rises of outgoing mail " +
			"and errors the kernel reported that can mean failing hardware.",
	}, api.Info{Operation: "warnings", Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *struct{}) (*warningsOutput, error) {
		ds, err := m.store(ctx)
		if err != nil {
			return nil, err
		}
		list, err := recentWarnings(ctx, ds.db, m.now().AddDate(0, 0, -7))
		if err != nil {
			return nil, err
		}
		out := &warningsOutput{}
		out.Body.Warnings = []Warning{}
		for _, w := range list {
			if m.mayReadResource(ctx, w.Scope, w.Resource) {
				out.Body.Warnings = append(out.Body.Warnings, w)
			}
		}
		return out, nil
	})

	op = register(huma.Operation{
		OperationID: "dismissMonitoringWarning", Method: http.MethodPost, Path: base + "/warnings/{id}/dismiss",
		Summary: "Dismiss an early warning",
		Description: "Clears a warning of kernel errors before the days the monitoring settings give have passed, such as once the memory was " +
			"tested or replaced. It is raised again when the kernel reports a new error. Warnings of what holds now, such as a disk filling up, " +
			"clear by themselves once it stops, so they can't be dismissed. Dismissing a warning that cleared already changes nothing. With " +
			"dryRun=true it checks the request and answers with the warning as it is.",
		Responses: api.ChangeResponses(a, reflect.TypeFor[Warning](),
			"The warning as it is, for a dry run", "The warning as it is now, cleared"),
	}, api.Info{Operation: "dismiss-warning", Permission: string(permDismissWarnings), Risk: store.RiskLow, DryRun: true})
	huma.Register(a, *op, func(ctx context.Context, in *dismissWarningInput) (*warningOutput, error) {
		svc := m.services()
		if err := api.Authorize(ctx, svc.Authorizer, permDismissWarnings, authServer()); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "dismissMonitoringWarning", in.KeyedParams, func() (*warningOutput, error) {
			w, dismissed, err := m.warnings.dismiss(ctx, in.ID, in.DryRun)
			if err != nil {
				return nil, err
			}
			if dismissed {
				m.audit(ctx, "monitoring.warning.dismiss", "Dismissed the warning: "+w.Title)
			}
			status := http.StatusAccepted
			if in.DryRun {
				status = http.StatusOK
			}
			return &warningOutput{Status: status, Body: w}, nil
		})
	})

	op = register(huma.Operation{
		OperationID: "getMonitoringSecurity", Method: http.MethodGet, Path: base + "/security",
		Summary: "Get the server's security at a glance",
		Description: "Answers with what happened that matters to security over the days asked for, failed sign-ins to the panel and over SSH, lockouts, bans, " +
			"firewall changes and malware found, the package updates waiting with Debian's security updates first, and the vulnerabilities osv.dev knows in " +
			"the runtimes sites use.",
	}, api.Info{Operation: "security", Permission: string(PermServerRead), Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *securityInput) (*securityOutput, error) {
		svc := m.services()
		if err := api.Authorize(ctx, svc.Authorizer, PermServerRead, authServer()); err != nil {
			return nil, err
		}
		r, err := m.securityReport(ctx, orDefault(in.Days, 7))
		if err != nil {
			return nil, err
		}
		return &securityOutput{Body: r}, nil
	})

	op = register(huma.Operation{
		OperationID: "checkMonitoringSecurity", Method: http.MethodPost, Path: base + "/security/check",
		Summary: "Look for security updates and vulnerabilities now",
		Description: "Lists the package updates waiting and asks osv.dev about the runtimes sites use right away, rather than on their schedule, and answers with " +
			"what they found. It runs only while the module is on, and leaves out the checks the monitoring settings turn off, as their schedule does: " +
			"updatesOff and vulnerabilitiesOff say which. With dryRun=true it checks the request and answers with what the last checks found, " +
			"looking for nothing.",
		Responses: api.ChangeResponses(a, reflect.TypeFor[SecurityCheck](),
			"What the last checks found, without looking again, for a dry run", "What the checks found just now"),
	}, api.Info{Operation: "security-check", Permission: string(PermServerRead), Risk: store.RiskLow, DryRun: true})
	huma.Register(a, *op, func(ctx context.Context, in *securityCheckInput) (*securityCheckOutput, error) {
		svc := m.services()
		if err := api.Authorize(ctx, svc.Authorizer, PermServerRead, authServer()); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "checkMonitoringSecurity", in.KeyedParams, func() (*securityCheckOutput, error) {
			out, err := m.checkSecurityNow(ctx, in.DryRun)
			if err != nil {
				return nil, err
			}
			status := http.StatusAccepted
			if in.DryRun {
				status = http.StatusOK
			}
			return &securityCheckOutput{Status: status, Body: out}, nil
		})
	})

	op = register(huma.Operation{
		OperationID: "getMonitoringPrometheus", Method: http.MethodGet, Path: base + "/prometheus",
		Summary: "Read every metric for Prometheus",
		Description: "Answers with the latest value of every metric in the Prometheus text format, for a Prometheus server to scrape with an API token that holds " +
			"monitoring.metrics.read: the server's, every resource's, every module's own, the checks', and how monitoring itself does.",
		Responses: map[string]*huma.Response{"200": {
			Description: "The metrics in the Prometheus text format, version 0.0.4",
			Content:     map[string]*huma.MediaType{"text/plain": {Schema: &huma.Schema{Type: huma.TypeString, Description: "The metrics in the Prometheus text format"}}},
		}},
	}, api.Info{Operation: "prometheus", Permission: string(PermMetricsRead), Risk: store.RiskRead})
	huma.Register(a, *op, func(ctx context.Context, in *struct{}) (*prometheusOutput, error) {
		svc := m.services()
		if err := api.Authorize(ctx, svc.Authorizer, PermMetricsRead, authServer()); err != nil {
			return nil, err
		}
		var b strings.Builder
		if err := writePrometheus(&b, m.families(ctx)); err != nil {
			return nil, err
		}
		return &prometheusOutput{ContentType: "text/plain; version=0.0.4; charset=utf-8", Body: []byte(b.String())}, nil
	})
}

// readableSite returns a website the caller may read.
func (m *Module) readableSite(ctx context.Context, id store.ID) (site, error) {
	svc := m.services()
	r, err := svc.Store.Get(ctx, id)
	if err != nil {
		return site{}, err
	}
	if err := api.AuthorizeRead(ctx, svc.Authorizer, r.Meta); err != nil {
		return site{}, err
	}
	if r.Kind != webSiteKind {
		return site{}, ErrNotSite.New("id", string(id))
	}
	return siteOf(r)
}

// mayReadSeries reports whether the caller may see a series.
func (m *Module) mayReadSeries(ctx context.Context, s SeriesInfo) bool {
	if s.aboutServer() {
		return m.mayRead(ctx, store.ServerScope(), "", "")
	}
	return m.mayReadResource(ctx, s.Scope, s.Resource)
}

// aboutServer says whether a series is for those who may see the server's
// own metrics: one of those metrics, or a series about no resource. Who may
// see any other series is who may read its resource.
func (s SeriesInfo) aboutServer() bool { return serverMetric(s.Name) || s.Resource == "" }

// authorizeTarget checks that the caller may read what a chart's series
// are about before anything is read: a resource, such as a site or a
// check, by its own read permission, and anything else, the server or its
// disks, mounts, interfaces and the services modules run, by
// monitoring.server.read.
func (m *Module) authorizeTarget(ctx context.Context, target string) error {
	svc := m.services()
	if id := store.ID(target); target != "" && id.Valid() {
		r, err := svc.Store.Get(ctx, id)
		if err != nil {
			return err
		}
		return api.AuthorizeRead(ctx, svc.Authorizer, r.Meta)
	}
	return api.Authorize(ctx, svc.Authorizer, PermServerRead, authServer())
}

// chart answers a query of metrics.
func (m *Module) chart(ctx context.Context, in *queryInput) (Chart, error) {
	if err := m.authorizeTarget(ctx, in.Target); err != nil {
		return Chart{}, err
	}
	from, to, err := m.span(in.RangeParams, 24*time.Hour)
	if err != nil {
		return Chart{}, err
	}
	ds, err := m.store(ctx)
	if err != nil {
		return Chart{}, err
	}
	now := m.now()
	res, step := resolutionFor(from, to, now, m.settings(ctx).retention(), time.Duration(in.Step)*time.Second)
	out := Chart{From: from, To: to, Resolution: res, Step: step, Series: []ChartSeries{}}
	svc := m.services()
	target := in.Target
	for _, name := range in.Names {
		info, ok := metricInfo(name)
		if !ok {
			return out, ErrUnknownMetric.New("metric", name)
		}
		series, err := ds.metrics.Series(ctx, seriesFilter{Names: []string{name}, Target: &target})
		if err != nil {
			return out, err
		}
		for _, s := range series {
			// The server's own metrics about a resource, such as a site's
			// share of the disk, still need the server's permission.
			if !m.mayReadSeries(ctx, s) {
				if err := api.Authorize(ctx, svc.Authorizer, PermServerRead, authServer()); err != nil {
					return out, err
				}
			}
			points, err := ds.metrics.Points(ctx, s.id, from, to, res, step)
			if err != nil {
				return out, err
			}
			out.Series = append(out.Series, ChartSeries{Name: s.Name, Target: s.Target, Labels: s.Labels, Unit: info.Unit, Points: points})
		}
	}
	return out, nil
}

// overview gathers monitoring at a glance.
func (m *Module) overview(ctx context.Context) (Overview, error) {
	svc := m.services()
	out := Overview{Top: []TopUser{}, Running: m.running()}
	st := m.col.statistics()
	if !st.LastAt.IsZero() {
		at := st.LastAt
		out.Collected = &at
	}
	server := m.mayRead(ctx, store.ServerScope(), "", "")
	latest := m.col.current()
	m.col.mu.Lock()
	prev := m.col.prev
	m.col.mu.Unlock()
	// The server shows once its first minute is recorded.
	if server && prev != nil {
		sys := &SystemOverview{Filesystems: []FilesystemOverview{}}
		val := func(name string) *float64 {
			if v, ok := latest[seriesKey{Name: name}]; ok {
				x := v.Value
				return &x
			}
			return nil
		}
		sys.CPU, sys.Load, sys.MemoryUsed, sys.MemoryPercent, sys.Swap = val(MetricCPU), val(MetricLoad), val(MetricMemory), val(MetricMemoryPercent), val(MetricSwap)
		sys.CPUs, sys.MemoryTotal, sys.Uptime = prev.System.CPUs, prev.System.Memory.TotalBytes, prev.System.Uptime.Seconds()
		for _, fs := range prev.System.Filesystems {
			size := fs.UsedBytes + fs.FreeBytes
			f := FilesystemOverview{Mount: fs.Mount, Used: fs.UsedBytes, Size: size}
			if size > 0 {
				f.Percent = float64(int(1000*float64(fs.UsedBytes)/float64(size))) / 10
			}
			sys.Filesystems = append(sys.Filesystems, f)
		}
		out.System = sys
	}
	services, err := m.servicesOf(ctx)
	if err != nil {
		return out, err
	}
	out.Services = len(services)
	for _, s := range services {
		if s.State == ServiceDown || s.State == ServiceDegraded {
			out.ServicesDown++
		}
	}
	var checks, down int
	err = eachReadable(ctx, svc, store.Query{Kind: Check.Name(), Limit: store.MaxLimit}, func(r *store.Resource) {
		chk, err := Check.Decode(r)
		if err != nil || chk.Deleted() {
			return
		}
		checks++
		state := chk.Status.State
		if cs, ok := m.checks.stateOf(string(chk.ID)); ok {
			state = cs.State
		}
		if state == StateDown {
			down++
		}
	})
	if err == nil {
		out.Checks, out.ChecksDown = checks, down
	}
	// Someone who may see no alert rule sees no alert firing.
	if alerts, err := m.alertsView(ctx, 0); err == nil {
		out.AlertsFiring = len(alerts.Firing)
	}
	ds, err := m.store(ctx)
	if err != nil {
		return out, err
	}
	if list, err := activeWarnings(ctx, ds.db); err == nil {
		for _, w := range list {
			if m.mayReadResource(ctx, w.Scope, w.Resource) {
				out.Warnings++
			}
		}
	}
	if server {
		if updates, err := listUpdates(ctx, ds.db); err == nil {
			n := 0
			for _, u := range updates {
				if u.Security {
					n++
				}
			}
			out.SecurityUpdates = &n
		}
		if vulns, err := listVulnerabilities(ctx, ds.db); err == nil {
			n := len(vulns)
			out.Vulnerabilities = &n
		}
	}
	for _, t := range m.col.lastTargets() {
		cpu, okCPU := latest[seriesKey{Name: MetricResCPU, Target: t.Key}]
		mem, okMem := latest[seriesKey{Name: MetricResMemory, Target: t.Key}]
		if !okCPU && !okMem {
			continue
		}
		if !m.mayRead(ctx, t.Scope, t.Resource, t.Kind) {
			continue
		}
		out.Top = append(out.Top, TopUser{Key: t.Key, Name: t.Name, Resource: t.Resource, Kind: t.Kind, Scope: t.Scope, CPU: cpu.Value, Memory: mem.Value})
	}
	slices.SortFunc(out.Top, func(a, b TopUser) int {
		switch {
		case a.CPU != b.CPU:
			if a.CPU > b.CPU {
				return -1
			}
			return 1
		case a.Memory != b.Memory:
			if a.Memory > b.Memory {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	if len(out.Top) > 10 {
		out.Top = out.Top[:10]
	}
	return out, nil
}

// eachReadable calls fn with every resource a query finds that the caller
// may read, page after page.
func eachReadable(ctx context.Context, svc *modules.Services, q store.Query, fn func(*store.Resource)) error {
	for {
		page, err := api.List(ctx, svc.Authorizer, svc.Store, q)
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			fn(r)
		}
		if page.Next == "" {
			return nil
		}
		q.Cursor = page.Next
	}
}

// alertsView lists the alerts the caller may see that fire, and when
// alerts fired over the days given.
func (m *Module) alertsView(ctx context.Context, days int) (AlertsView, error) {
	var out AlertsView
	out.Firing, out.History = []FiringAlert{}, []AlertRecord{}
	svc := m.services()
	readable := map[store.ID]string{}
	var firing []FiringAlert
	err := eachReadable(ctx, svc, store.Query{Kind: AlertRule.Name(), Limit: store.MaxLimit}, func(r *store.Resource) {
		rule, err := AlertRule.Decode(r)
		if err != nil || rule.Deleted() {
			return
		}
		readable[rule.ID] = rule.Spec.Name
		if rule.Status.Firing {
			firing = append(firing, FiringAlert{
				Rule: rule.ID, Name: rule.Spec.Name, Scope: rule.Scope, Severity: string(severity(rule)),
				Since: rule.Status.Since, Detail: rule.Status.Detail, Reason: rule.Status.Reason, Value: rule.Status.Value, Held: rule.Status.Held,
			})
		}
	})
	if err != nil {
		return out, err
	}
	out.Firing = append(out.Firing, firing...)
	if days <= 0 {
		return out, nil
	}
	ds, err := m.store(ctx)
	if err != nil {
		return out, err
	}
	history, err := alertHistory(ctx, ds.db, m.now().AddDate(0, 0, -days), 500)
	if err != nil {
		return out, err
	}
	for _, h := range history {
		if _, ok := readable[h.Rule]; ok {
			out.History = append(out.History, h)
		}
	}
	return out, nil
}

// securityReport gathers the server's security at a glance.
func (m *Module) securityReport(ctx context.Context, days int) (SecurityReport, error) {
	ds, err := m.store(ctx)
	if err != nil {
		return SecurityReport{}, err
	}
	out := SecurityReport{}
	if out.Events, err = m.securityEvents(ctx, m.now().AddDate(0, 0, -days)); err != nil {
		return out, err
	}
	if out.Events == nil {
		out.Events = []SecurityEvent{}
	}
	if out.Updates, err = listUpdates(ctx, ds.db); err != nil {
		return out, err
	}
	if out.Vulnerabilities, err = listVulnerabilities(ctx, ds.db); err != nil {
		return out, err
	}
	if t, ok := cursorTime(ctx, ds.db, "security.updates"); ok {
		out.UpdatesChecked = &t
	}
	if t, ok := cursorTime(ctx, ds.db, "security.vulnerabilities"); ok {
		out.VulnsChecked = &t
	}
	m.security.mu.Lock()
	out.VulnsError = m.security.osvErr
	m.security.mu.Unlock()
	if out.Runtimes, err = m.runtimeInventory(ctx); err != nil {
		out.Runtimes = []RuntimeInfo{}
	}
	s := m.settings(ctx)
	out.UpdatesOff, out.VulnerabilitiesOff = s.Security.NoUpdates, s.Security.NoVulnerabilities
	return out, nil
}

// checkSecurityNow runs the security checks right away, while the module
// is on, leaving out those the settings turn off just as their schedule
// does: osv.dev isn't asked when the settings say not to ask it. A dry run
// answers with what the last checks found.
func (m *Module) checkSecurityNow(ctx context.Context, dryRun bool) (SecurityCheck, error) {
	var out SecurityCheck
	if !m.running() {
		return out, ErrModuleOff.New()
	}
	ds, err := m.store(ctx)
	if err != nil {
		return out, err
	}
	s := m.settings(ctx)
	out.UpdatesOff, out.VulnerabilitiesOff = s.Security.NoUpdates, s.Security.NoVulnerabilities
	now := m.now()
	var problems []string
	if !dryRun {
		if !out.UpdatesOff {
			if err := m.security.checkUpdates(ctx, ds, now); err != nil {
				problems = append(problems, "updates: "+err.Error())
			}
		}
		if !out.VulnerabilitiesOff {
			if err := m.security.checkVulnerabilities(ctx, ds, now); err != nil {
				problems = append(problems, "osv.dev: "+err.Error())
			}
		}
	}
	updates, err := listUpdates(ctx, ds.db)
	if err != nil {
		return out, err
	}
	for _, u := range updates {
		out.Updates++
		if u.Security {
			out.SecurityUpdates++
		}
	}
	vulns, err := listVulnerabilities(ctx, ds.db)
	if err != nil {
		return out, err
	}
	out.Vulnerabilities = len(vulns)
	out.Error = strings.Join(problems, "; ")
	return out, nil
}
