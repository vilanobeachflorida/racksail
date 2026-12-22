package monitoring

import (
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's kinds: its settings, the checks people add, and alert
// rules. What it records, metrics, analytics and logs, isn't settings, so
// it lives in the module's own tables and files instead.

// SettingsSpec is how the module keeps what it records and where it sends
// it. Every field may be left out for its default.
type SettingsSpec struct {
	Retention RetentionSettings `json:"retention,omitzero" doc:"How long metrics are kept at each resolution"`
	Logs      LogSettings       `json:"logs,omitzero" doc:"How much and how long the journals and access logs keep"`
	Analytics AnalyticsSettings `json:"analytics,omitzero" doc:"How visitors of sites are counted"`
	Warnings  WarningSettings   `json:"warnings,omitzero" doc:"Which early warnings are raised, and when"`
	Security  SecuritySettings  `json:"security,omitzero" doc:"Which security checks run"`
	Export    ExportSettings    `json:"export,omitzero" doc:"Where metrics are sent besides the panel"`
}

// RetentionSettings say how long metrics are kept per minute, per hour and
// per day.
type RetentionSettings struct {
	MinuteHours int `json:"minuteHours,omitempty" minimum:"0" maximum:"168" doc:"How many hours of per-minute metrics are kept; 48 when left out"`
	HourDays    int `json:"hourDays,omitempty" minimum:"0" maximum:"730" doc:"How many days of hourly metrics are kept; 90 when left out"`
	// DayDays of zero keeps daily metrics for good.
	DayDays int `json:"dayDays,omitempty" minimum:"0" maximum:"36500" doc:"How many days of daily metrics are kept; for good when left out"`
}

// LogSettings say how much the journals keep, and for how long the access
// logs are kept as compressed daily files.
type LogSettings struct {
	// Journals has Racksail write journald's limits. They make journald
	// drop what it kept beyond them, so it is never done unasked.
	Journals      bool `json:"journals,omitempty" doc:"Set how much and how long the server's journal and every account's keep, as these settings say; when off, journald keeps its own settings"`
	SystemMaxMB   int  `json:"systemMaxMb,omitempty" minimum:"0" maximum:"1048576" doc:"The most disk the server's own journal takes, in MB; 2048 when left out"`
	SystemDays    int  `json:"systemDays,omitempty" minimum:"0" maximum:"3650" doc:"How many days of the server's own logs are kept; 30 when left out"`
	AccountMaxMB  int  `json:"accountMaxMb,omitempty" minimum:"0" maximum:"1048576" doc:"The most disk each account's journal takes, in MB; 256 when left out"`
	AccountDays   int  `json:"accountDays,omitempty" minimum:"0" maximum:"3650" doc:"How many days of each account's logs are kept; 14 when left out"`
	AccessDays    int  `json:"accessDays,omitempty" minimum:"0" maximum:"3650" doc:"How many days of sites' access logs are kept, as compressed daily files; 30 when left out"`
	ForwardSyslog bool `json:"forwardSyslog,omitempty" doc:"Also pass the server's own logs to a syslog daemon, when one is installed"`
}

// AnalyticsSettings say how visitors are counted. Analytics read the
// edge's access logs; there is no script on the sites and no cookie.
type AnalyticsSettings struct {
	// Off stops counting visitors for every site.
	Off bool `json:"off,omitempty" doc:"Stop counting visitors on every site"`
	// Ignore leaves out visits from some addresses, such as an office's.
	Ignore []string `json:"ignore,omitempty" maxItems:"100" doc:"Addresses or networks whose visits aren't counted, such as your office's" example:"[\"203.0.113.0/24\"]"`
}

// Kinds of early warnings.
const (
	WarnDiskFull    = "disk_full"
	WarnMemoryCreep = "memory_creep"
	WarnRestartLoop = "restart_loop"
	WarnErrorSpike  = "error_spike"
	WarnLoginAttack = "login_attack"
	WarnMailVolume  = "mail_volume"
	WarnKernelError = "kernel_error"
)

// WarningKinds lists the early warnings, in the order screens list them.
var WarningKinds = []string{WarnDiskFull, WarnMemoryCreep, WarnRestartLoop, WarnErrorSpike, WarnLoginAttack, WarnMailVolume, WarnKernelError}

// WarningSettings say which early warnings are raised and when.
type WarningSettings struct {
	Off []string `json:"off,omitempty" maxItems:"7" enum:"disk_full,memory_creep,restart_loop,error_spike,login_attack,mail_volume,kernel_error" doc:"Early warnings to leave out: disk_full, memory_creep, restart_loop, error_spike, login_attack, mail_volume or kernel_error"`
	// DiskDays is how far ahead a disk filling up is a warning.
	DiskDays int `json:"diskDays,omitempty" minimum:"0" maximum:"90" doc:"Warn when a disk is forecast to fill up within this many days; 7 when left out"`
	// LoginFailures in ten minutes count as an attack.
	LoginFailures int `json:"loginFailures,omitempty" minimum:"0" maximum:"100000" doc:"How many failed sign-ins in ten minutes count as an attack; 30 when left out"`
	// ErrorFactor is how many times the usual rate of errors is a spike.
	ErrorFactor int `json:"errorFactor,omitempty" minimum:"0" maximum:"1000" doc:"How many times a site's usual rate of server errors counts as a spike; 5 when left out"`
	// MailFactor is how many times the usual mail volume is sudden.
	MailFactor int `json:"mailFactor,omitempty" minimum:"0" maximum:"1000" doc:"How many times the usual volume of outgoing mail counts as sudden; 4 when left out"`
	// KernelDays is how long kernel errors are warned of after the
	// latest.
	KernelDays int `json:"kernelDays,omitempty" minimum:"0" maximum:"30" doc:"How many days a warning of kernel errors holds after the latest error; 7 when left out"`
}

// SecuritySettings say which security checks run while the module is on.
type SecuritySettings struct {
	NoUpdates         bool `json:"noUpdates,omitempty" doc:"Don't look for Debian's security updates waiting to be installed"`
	NoVulnerabilities bool `json:"noVulnerabilities,omitempty" doc:"Don't ask osv.dev about known vulnerabilities in the runtimes sites use"`
}

// ExportSettings say where metrics go besides the panel. The Prometheus
// endpoint is always there for whoever may read it.
type ExportSettings struct {
	OTel *OTelExport `json:"otel,omitempty" doc:"Send metrics to an OpenTelemetry collector"`
}

// OTelExport sends metrics to an OpenTelemetry collector over OTLP/HTTP.
type OTelExport struct {
	Endpoint string `json:"endpoint" minLength:"1" maxLength:"2048" doc:"The collector's OTLP/HTTP address; metrics go to its /v1/metrics" example:"https://otel.example.com:4318"`
	// Headers is a reference to the headers sent with every export, one
	// "Name: value" a line, such as an API key.
	Headers         string `json:"headers,omitempty" doc:"A reference to the headers sent with every export, one Name: value a line, such as an API key; the value is kept as a secret"`
	IntervalSeconds int    `json:"intervalSeconds,omitempty" minimum:"0" maximum:"3600" doc:"How often metrics are sent, in seconds; every minute when left out"`
	Disabled        bool   `json:"disabled,omitempty" doc:"Stop sending without forgetting the collector"`
}

// SettingsStatus is what the module last did with its settings.
type SettingsStatus struct {
	store.Status
	// Journals are the journal namespaces whose retention is set.
	Journals []string      `json:"journals,omitempty" doc:"The accounts' journal namespaces whose retention Racksail sets"`
	Export   *ExportStatus `json:"export,omitempty" doc:"How sending metrics to OpenTelemetry goes"`
}

// ExportStatus is how the export to an OpenTelemetry collector goes.
type ExportStatus struct {
	LastAt    *time.Time `json:"lastAt,omitempty" doc:"When metrics last reached the collector"`
	LastError string     `json:"lastError,omitempty" doc:"Why the last export failed"`
	FailingAt *time.Time `json:"failingAt,omitempty" doc:"Since when exports fail"`
	Points    int        `json:"points,omitempty" doc:"How many values the last export sent"`
}

// Check types.
const (
	CheckHTTP = "http"
	CheckTCP  = "tcp"
	CheckTLS  = "tls"
	CheckDNS  = "dns"
	CheckUnit = "unit"
)

// CheckSpec is a health check someone adds: a page, a port, a
// certificate, a name or a unit that should keep working.
type CheckSpec struct {
	Name   string `json:"name" minLength:"1" maxLength:"80" doc:"What the check is called" example:"Shop checkout"`
	Type   string `json:"type" enum:"http,tcp,tls,dns,unit" doc:"What it checks: a page over HTTP or HTTPS, that a port answers, a TLS certificate, a DNS name, or a systemd unit"`
	Target string `json:"target" minLength:"1" maxLength:"2048" doc:"A URL for http, host:port for tcp and tls, a name for dns, a unit for unit" example:"https://example.com/checkout"`
	// Expect is what passes: a status code, an address, a certificate's
	// name or a unit's state.
	Expect string `json:"expect,omitempty" maxLength:"253" doc:"What passes: the status code an http check expects (any below 400 when empty), an address a dns name must resolve to, the name a tls certificate must be valid for, or the state a unit must be in (active when empty)"`
	// Contains is text an http check's page must have.
	Contains        string `json:"contains,omitempty" maxLength:"256" doc:"Text the page of an http check must contain"`
	IntervalSeconds int    `json:"intervalSeconds,omitempty" minimum:"0" maximum:"86400" doc:"How often it runs, in seconds; every minute when left out, and never more often than every 15 seconds"`
	TimeoutSeconds  int    `json:"timeoutSeconds,omitempty" minimum:"0" maximum:"60" doc:"How long it waits for an answer, in seconds; 10 when left out"`
	// Failures in a row make the check down, so one lost packet doesn't.
	Failures int `json:"failures,omitempty" minimum:"0" maximum:"20" doc:"How many failures in a row count as down; 2 when left out"`
	// CertificateDays makes an https or tls check fail when the
	// certificate expires sooner.
	CertificateDays int      `json:"certificateDays,omitempty" minimum:"0" maximum:"365" doc:"For https and tls checks, fail when the certificate expires within this many days; 7 when left out"`
	Paused          bool     `json:"paused,omitempty" doc:"Stop running the check without forgetting it"`
	Resource        store.ID `json:"resource,omitempty" doc:"The resource the check watches, such as a site, whose screens show it"`
	Note            string   `json:"note,omitempty" maxLength:"500" doc:"Notes for whoever looks at the check"`
}

// Check states.
const (
	StateUp      = "up"
	StateDown    = "down"
	StatePaused  = "paused"
	StateUnknown = "unknown"
)

// CheckStatus is how a check went.
type CheckStatus struct {
	store.Status
	State     string     `json:"state,omitempty" enum:",up,down,paused,unknown" doc:"up, down, paused, or unknown until it first runs"`
	Since     *time.Time `json:"since,omitempty" doc:"Since when it is in its state"`
	LastRun   *time.Time `json:"lastRun,omitempty" doc:"When it last ran"`
	LatencyMS float64    `json:"latencyMs,omitempty" doc:"How long the last answer took, in milliseconds"`
	LastError string     `json:"lastError,omitempty" doc:"Why the last run failed, in English"`
	// LastProblem and LastDetail say the same for screens.
	LastProblem string `json:"lastProblem,omitempty" enum:",timeout,unresolved,not_public,no_public_address,refused,status,text,certificate_expiring,certificate_untrusted,tls,address,unit_state,redirects,other" doc:"Why the last run failed, for screens to put in their own words"`
	LastDetail  string `json:"lastDetail,omitempty" doc:"What the last run found, such as the status code, the addresses or the unit's state"`
	// Certificate is what the last https or tls run found.
	Certificate *CertificateInfo `json:"certificate,omitempty" doc:"The certificate the last https or tls run was answered with"`
	Uptime      Uptime           `json:"uptime,omitzero" doc:"How much of the last day, week and month it was up"`
}

// CertificateInfo describes a certificate a check saw.
type CertificateInfo struct {
	Subject  string    `json:"subject" doc:"The name the certificate was issued to"`
	Issuer   string    `json:"issuer" doc:"Who issued it"`
	NotAfter time.Time `json:"notAfter" doc:"When it expires"`
	Days     int       `json:"days" doc:"How many days it has left"`
}

// Uptime is the share of runs that passed, in percent.
type Uptime struct {
	Day   *float64 `json:"day,omitempty" doc:"Over the last 24 hours, in percent"`
	Week  *float64 `json:"week,omitempty" doc:"Over the last 7 days, in percent"`
	Month *float64 `json:"month,omitempty" doc:"Over the last 30 days, in percent"`
}

// CheckResult is one run of a check.
type CheckResult struct {
	Up          bool             `json:"up" doc:"Whether it passed"`
	At          time.Time        `json:"at" doc:"When it ran"`
	LatencyMS   float64          `json:"latencyMs" doc:"How long the answer took, in milliseconds"`
	Detail      string           `json:"detail,omitempty" doc:"What was found, such as the status code or the addresses"`
	Error       string           `json:"error,omitempty" doc:"Why it failed, in English"`
	Problem     string           `json:"problem,omitempty" enum:",timeout,unresolved,not_public,no_public_address,refused,status,text,certificate_expiring,certificate_untrusted,tls,address,unit_state,redirects,other" doc:"Why it failed: no answer in time, the name doesn't resolve, an account's check led to an address that isn't public or a name resolves to none, the connection was refused, the page answered another status or lacks the text, the certificate expires too soon or isn't valid, the TLS handshake failed, the name resolves to other addresses, the unit is in another state, more than five redirects, or something else, which error says"`
	Certificate *CertificateInfo `json:"certificate,omitempty" doc:"The certificate an https or tls run was answered with"`
}

// Alert condition types.
const (
	CondMetric   = "metric"
	CondCheck    = "check"
	CondService  = "service"
	CondWarning  = "warning"
	CondEvent    = "event"
	CondSecurity = "security"
)

// AlertRuleSpec is an alert: a condition, how long it must hold, how
// urgent it is and who hears about it.
type AlertRuleSpec struct {
	Name      string         `json:"name" minLength:"1" maxLength:"80" doc:"What the alert is called" example:"Disk almost full"`
	Disabled  bool           `json:"disabled,omitempty" doc:"Stop evaluating the rule without forgetting it"`
	Condition AlertCondition `json:"condition" doc:"When the alert fires"`
	// ForMinutes is how long a metric condition must hold before firing.
	ForMinutes int             `json:"forMinutes,omitempty" minimum:"0" maximum:"1440" doc:"How many minutes a metric's condition must hold before the alert fires; at once when left out"`
	Severity   events.Severity `json:"severity,omitempty" enum:",notice,warning,error,critical" doc:"How urgent the alert is, which decides who hears about it and whether quiet hours hold it back; warning when left out"`
	// Channels get the alert directly, besides the people and channels
	// whose own settings pick alerts up.
	Channels []store.ID `json:"channels,omitempty" maxItems:"20" doc:"Notification channels the alert goes to, besides the people and channels whose own settings pick up monitoring.alert.* events"`
	// RepeatMinutes sends the alert again while it keeps firing.
	RepeatMinutes int        `json:"repeatMinutes,omitempty" minimum:"0" maximum:"10080" doc:"Send the alert again every this many minutes while it keeps firing; once when left out"`
	QuietResolve  bool       `json:"quietResolve,omitempty" doc:"Don't tell the channels when the alert resolves"`
	MutedUntil    *time.Time `json:"mutedUntil,omitempty" doc:"Hold back the alert's notifications until then; it still fires and shows in the panel"`
	Note          string     `json:"note,omitempty" maxLength:"1000" doc:"What to do when the alert fires, for whoever gets it"`
}

// AlertCondition is when an alert fires. Type picks which of the other
// fields apply.
type AlertCondition struct {
	Type string `json:"type" enum:"metric,check,service,warning,event,security" doc:"metric compares a metric with a threshold; check fires while a check is down; service while a service is down; warning on an early warning; event on events of some types; security on security updates or known vulnerabilities"`
	// Metric is a metric's name and Target what it is about.
	Metric string `json:"metric,omitempty" maxLength:"128" doc:"For metric: the metric, such as system.cpu, system.fs.percent or resource.memory" example:"system.fs.percent"`
	Target string `json:"target,omitempty" maxLength:"256" doc:"For metric: what it is about, such as a resource's ID, a mount point or a network interface; the server when left out" example:"/"`
	// Aggregate summarizes the window.
	Aggregate     string  `json:"aggregate,omitempty" enum:",avg,max,min,last" doc:"For metric: how the window's values are summed up; avg when left out"`
	WindowMinutes int     `json:"windowMinutes,omitempty" minimum:"0" maximum:"1440" doc:"For metric and event: how many minutes are looked at; 5 when left out"`
	Operator      string  `json:"operator,omitempty" enum:",above,below" doc:"For metric: whether the value has to be above or below the threshold; above when left out"`
	Threshold     float64 `json:"threshold,omitempty" doc:"For metric: the value the metric is compared with, in its own unit" example:"90"`
	// Check is a monitoring.check; empty means any of the rule's owner's.
	Check store.ID `json:"check,omitempty" doc:"For check: the check; any check of the rule's owner when left out"`
	// Resource is a service's resource; empty means any of the owner's.
	Resource store.ID `json:"resource,omitempty" doc:"For service: the resource whose service is watched; any of the rule's owner's when left out"`
	Warning  string   `json:"warning,omitempty" enum:",disk_full,memory_creep,restart_loop,error_spike,login_attack,mail_volume,kernel_error" doc:"For warning: the early warning; any when left out"`
	// Events are patterns of event types, such as backups.run.failed.
	Events      []string        `json:"events,omitempty" maxItems:"20" doc:"For event: the event types, as patterns such as backups.run.failed or *.failed" example:"[\"backups.run.failed\"]"`
	MinSeverity events.Severity `json:"minSeverity,omitempty" enum:",info,notice,warning,error,critical" doc:"For event: only events at least this urgent"`
	Count       int             `json:"count,omitempty" minimum:"0" maximum:"100000" doc:"For event: how many of them in the window fire the alert; 1 when left out"`
	Security    string          `json:"security,omitempty" enum:",updates,vulnerabilities" doc:"For security: security updates waiting to be installed, or known vulnerabilities in runtimes"`
}

// AlertRuleStatus is where an alert stands.
type AlertRuleStatus struct {
	store.Status
	Firing bool       `json:"firing,omitempty" doc:"Whether the alert fires now"`
	Since  *time.Time `json:"since,omitempty" doc:"Since when it fires, or since when it doesn't"`
	// Value is the metric's value when it was last evaluated.
	Value  *float64     `json:"value,omitempty" doc:"The value the condition was last evaluated with"`
	Detail string       `json:"detail,omitempty" doc:"What the condition came to, in English"`
	Reason *AlertReason `json:"reason,omitempty" doc:"What the condition came to, for screens to put in their own words"`
	// LastFired is when it last started firing.
	LastFired    *time.Time `json:"lastFired,omitempty" doc:"When it last fired"`
	LastResolved *time.Time `json:"lastResolved,omitempty" doc:"When it last resolved"`
	Fired        int        `json:"fired,omitempty" doc:"How many times it fired"`
	// Notified is when the alert was last announced: published as
	// monitoring.alert.fired and sent to its channels, or sent again.
	Notified *time.Time `json:"notified,omitempty" doc:"When people and channels were last told it fires"`
	// Held says the alert's notifications wait, for Muted until or a
	// monitoring.alert.notify hook.
	Held bool `json:"held,omitempty" doc:"Whether its notifications are held back, until it is no longer muted or no hook holds them back"`
}

// What an alert rule's condition came to, as AlertReason.Code says it.
const (
	ReasonOff               = "off"
	ReasonNoValue           = "no_value"
	ReasonAbove             = "above"
	ReasonBelow             = "below"
	ReasonValue             = "value"
	ReasonChecksDown        = "checks_down"
	ReasonChecksUp          = "checks_up"
	ReasonCheckGone         = "check_gone"
	ReasonServicesDown      = "services_down"
	ReasonServicesUp        = "services_up"
	ReasonWarnings          = "warnings"
	ReasonNoWarnings        = "no_warnings"
	ReasonEvents            = "events"
	ReasonFewEvents         = "few_events"
	ReasonUpdates           = "updates"
	ReasonNoUpdates         = "no_updates"
	ReasonVulnerabilities   = "vulnerabilities"
	ReasonNoVulnerabilities = "no_vulnerabilities"
)

// AlertReason is what an alert rule's condition came to: a code, and the
// figures and names it came to, which screens put in their own words. The
// detail beside it says the same in English, for events and notifications.
type AlertReason struct {
	Code string `json:"code" enum:"off,no_value,above,below,value,checks_down,checks_up,check_gone,services_down,services_up,warnings,no_warnings,events,few_events,updates,no_updates,vulnerabilities,no_vulnerabilities" doc:"What the condition came to: off for a rule turned off; for a metric, no_value, above or below the threshold, or its value; checks_down, checks_up or check_gone; services_down or services_up; warnings or no_warnings; events or few_events; updates or no_updates; vulnerabilities or no_vulnerabilities"`
	// Metric, Target and Unit say which metric a metric condition read.
	Metric string `json:"metric,omitempty" doc:"For a metric: its name" example:"system.fs.percent"`
	Target string `json:"target,omitempty" doc:"For a metric: what it is about, as people know it; the server when left out" example:"/"`
	Unit   string `json:"unit,omitempty" enum:",percent,bytes,bytes_per_second,per_second,count,milliseconds,seconds,load" doc:"For a metric: what its value and threshold count"`
	// Threshold is the rule's, when the value was above or below it.
	Threshold *float64 `json:"threshold,omitempty" doc:"For a metric above or below it: the threshold"`
	// Names are what is down, what holds or what waits.
	Names []string `json:"names,omitempty" doc:"The checks or services down, the kinds of early warnings that hold, or the packages with security updates waiting"`
	Count int      `json:"count,omitempty" doc:"How many checks, services, early warnings, events, updates or vulnerabilities it came to"`
	// WindowMinutes is how far back an event condition looked.
	WindowMinutes int `json:"windowMinutes,omitempty" doc:"For events: how many minutes were looked at"`
}

// SiteAnalyticsSpec turns visitor analytics on for a site. The edge's
// access log has every request either way; with analytics on, the module
// also counts the site's visitors, its pages, referrers, countries and
// devices.
type SiteAnalyticsSpec struct {
	Site store.ID `json:"site" doc:"The site whose visitors are counted"`
	// Ignore leaves out visits from some addresses, besides those the
	// settings leave out for every site.
	Ignore []string `json:"ignore,omitempty" maxItems:"50" doc:"Addresses or networks whose visits to this site aren't counted, such as the site owner's office" example:"[\"198.51.100.0/24\"]"`
}

// SiteAnalyticsStatus is since when a site's visitors are counted.
type SiteAnalyticsStatus struct {
	store.Status
	Since *time.Time `json:"since,omitempty" doc:"Since when the site's visitors are counted"`
}

// TestOutput is what testing an alert rule sent.
type TestOutput struct {
	Channels []store.ID `json:"channels" doc:"The channels a test notification was queued for"`
}

// Kind and action names.
const (
	ActionRun  = "run"
	ActionTest = "test"
)

// Settings is monitoring.settings.
var Settings = store.Define[SettingsSpec, SettingsStatus](store.KindInfo{
	Name: "monitoring.settings", Prefix: "monset", Scope: store.ScopeServer, Singleton: true,
	Title: "Monitoring settings", Plural: "settings",
	Description: "How long metrics and access logs are kept and, when asked, how much and how long the journals keep, how visitors are counted, " +
		"which early warnings and security checks run, and where metrics are sent besides the panel. Monitoring makes them with every default " +
		"the first time it runs, since the access logs are backed up with them, and doesn't make them again once they are deleted. Until " +
		"the journals' limits are turned on, journald keeps its own settings.",
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "settings",
		Groups: []store.FieldGroup{
			{Name: "Metrics", Fields: []string{"retention"}},
			{Name: "Logs", Fields: []string{"logs"}},
			{Name: "Analytics", Fields: []string{"analytics"}},
			{Name: "Warnings", Fields: []string{"warnings"}, Advanced: true},
			{Name: "Security", Fields: []string{"security"}},
			{Name: "Export", Fields: []string{"export"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"retention.minuteHours": {Order: 1}, "retention.hourDays": {Order: 2}, "retention.dayDays": {Order: 3},
			"logs.journals": {Order: 1}, "logs.systemMaxMb": {Order: 2}, "logs.systemDays": {Order: 3}, "logs.accountMaxMb": {Order: 4},
			"logs.accountDays": {Order: 5}, "logs.forwardSyslog": {Order: 6}, "logs.accessDays": {Order: 7},
			"analytics.off": {Order: 1}, "analytics.ignore": {Order: 2},
			"warnings.off": {Order: 1}, "warnings.diskDays": {Order: 2}, "warnings.loginFailures": {Order: 3}, "warnings.errorFactor": {Order: 4},
			"warnings.mailFactor": {Order: 5}, "warnings.kernelDays": {Order: 6},
			"security.noUpdates": {Order: 1}, "security.noVulnerabilities": {Order: 2},
			"export.otel.endpoint": {Order: 1}, "export.otel.headers": {Sensitive: true, Widget: "password", Order: 2},
			"export.otel.intervalSeconds": {Order: 3}, "export.otel.disabled": {Order: 4},
		},
		Hidden: true,
	},
}).WithValidator(validateSettings)

// Check is monitoring.check.
var Check = store.Define[CheckSpec, CheckStatus](store.KindInfo{
	Name: "monitoring.check", Prefix: "moncheck", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Check", Plural: "checks",
	Description: "A health check the panel runs on a schedule: that a page answers, with the status and text it should, that a port takes connections, " +
		"that a TLS certificate is valid and not about to expire, that a DNS name resolves, or that a systemd unit runs. It is down after the failures " +
		"in a row it allows, which fires the alert rules that watch it. An account's checks may only reach public addresses.",
	Actions: []store.Action{{
		Name: ActionRun, Title: "Run now", ChangeTitle: "Run a check", Summary: "Run a check now",
		Description: "Runs the check once, right away, and answers with what it found. Its state changes only on its schedule.",
		Risk:        store.RiskRead, Output: CheckResult{}, Past: "ran",
	}},
	Indexes: []store.Index{{Name: "type", Path: "type"}, {Name: "resource", Path: "resource"}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "activity", TitleField: "name", SubtitleField: "target",
		Columns: []store.Column{{Field: "spec.type", Format: "badge"}, {Field: "spec.target"}, {Field: "status.state", Format: "status"}, {Field: "status.lastRun", Format: "date"}},
		Fields: map[string]store.FieldHint{
			"name": {Order: 1}, "type": {Widget: "select", Order: 2}, "target": {Order: 3, Placeholder: "https://example.com/"},
			"expect": {Order: 4}, "contains": {Order: 5}, "intervalSeconds": {Order: 6}, "paused": {Order: 7},
			"timeoutSeconds": {Order: 8, Advanced: true}, "failures": {Order: 9, Advanced: true}, "certificateDays": {Order: 10, Advanced: true},
			"resource": {Widget: "resource", Order: 11, Advanced: true}, "note": {Widget: "textarea", Order: 12, Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateCheck)

// AlertRule is monitoring.alert_rule.
var AlertRule = store.Define[AlertRuleSpec, AlertRuleStatus](store.KindInfo{
	Name: "monitoring.alert_rule", Prefix: "monalert", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Alert rule", Plural: "alert-rules",
	Description: "When to raise an alert and who hears about it: a metric above or below a threshold for a while, a check or a service down, an early warning, " +
		"events of some types, or security updates and vulnerabilities. A firing alert publishes monitoring.alert.fired, which reaches people and " +
		"notification channels by their own settings, quiet hours included, and goes to the channels the rule names. An account's rules only see the account's own.",
	Actions: []store.Action{{
		Name: ActionTest, Title: "Send a test", ChangeTitle: "Test an alert rule", Summary: "Send a test of an alert",
		Description: "Sends the channels the rule names a test notification of the alert, right away, so you can see where it arrives and what it says.",
		Risk:        store.RiskLow, Output: TestOutput{}, Past: "tested",
	}},
	Indexes: []store.Index{{Name: "condition", Path: "condition.type"}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "bell-ring", TitleField: "name", SubtitleField: "condition.type",
		Columns: []store.Column{{Field: "spec.condition.type", Format: "badge"}, {Field: "spec.severity", Format: "badge"}, {Field: "status.firing", Format: "status"}, {Field: "status.lastFired", Format: "date"}},
		Fields: map[string]store.FieldHint{
			"name": {Order: 1}, "condition": {Order: 2}, "forMinutes": {Order: 3}, "severity": {Widget: "select", Order: 4},
			"channels": {Widget: "resource", Kind: "core.notification_channel", Order: 5}, "note": {Widget: "textarea", Order: 6},
			"disabled": {Order: 7}, "repeatMinutes": {Order: 8, Advanced: true}, "quietResolve": {Order: 9, Advanced: true},
			"mutedUntil":     {Order: 10, Advanced: true},
			"condition.type": {Widget: "select", Order: 1}, "condition.metric": {Order: 2}, "condition.target": {Order: 3},
			"condition.operator": {Order: 4}, "condition.threshold": {Order: 5}, "condition.aggregate": {Order: 6},
			"condition.windowMinutes": {Order: 7}, "condition.check": {Widget: "resource", Kind: Check.Name(), Order: 8},
			"condition.resource": {Widget: "resource", Order: 9}, "condition.warning": {Order: 10}, "condition.events": {Order: 11},
			"condition.minSeverity": {Order: 12}, "condition.count": {Order: 13}, "condition.security": {Order: 14},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateAlertRule)

// SiteAnalytics is monitoring.site_analytics.
var SiteAnalytics = store.Define[SiteAnalyticsSpec, SiteAnalyticsStatus](store.KindInfo{
	Name: "monitoring.site_analytics", Prefix: "monsa", Scope: store.ScopeAccount,
	Title: "Site analytics", Plural: "site-analytics",
	Description: "Visitor analytics for one site: who visits it, counted once a day each by a hash of their address and browser with a salt " +
		"that changes every day, which pages they look at, where they come from, which countries they are in and what devices they use. " +
		"They come from the edge's access log, with no tracking script and no cookie. An account's sites have them when its hosting plan " +
		"includes analytics. Deleting it stops counting and forgets what was counted of the site's visitors; requests, bandwidth, response " +
		"times and bots are recorded for every site either way.",
	Indexes: []store.Index{{Name: "site", Path: "site", Unique: true, Conflict: ErrAnalyticsTaken}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "chart-no-axes-column", TitleField: "site",
		Columns: []store.Column{{Field: "spec.site", Format: "link"}, {Field: "status.since", Format: "date"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"site":   {Widget: "resource", Kind: webSiteKind, CreateOnly: true, Order: 1},
			"ignore": {Order: 2, Advanced: true},
		},
	},
}).WithValidator(validateSiteAnalytics)

// allKinds are the module's kinds.
var allKinds = []store.Kind{Settings, Check, AlertRule, SiteAnalytics}
