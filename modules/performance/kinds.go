package performance

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The kinds of the other modules the performance module tunes. It reads
// and changes their resources through the store and the change pipeline,
// never by importing the modules.
const (
	kindSite     = "web.site"
	kindServer   = "databases.server"
	kindDatabase = "databases.database"
)

// Rollback modes of a change, once its comparison is decided.
const (
	// RollbackAutomatic undoes a change that made things worse on its own.
	RollbackAutomatic = "automatic"
	// RollbackAsk leaves it for a person to keep or roll back.
	RollbackAsk = "ask"
)

// What made a change that is compared before and after.
const (
	SourceSuggestion = "suggestion"
	SourcePreset     = "preset"
	SourceAutoTune   = "autotune"
	SourceOneClick   = "one-click"
	SourceManual     = "manual"
)

// ProfileSpec is how the performance module treats one site or database
// server: what it leaves out, what it may change on its own, and what it
// does with changes that make things worse.
type ProfileSpec struct {
	Target store.ID `json:"target" doc:"The site or database server the settings are for"`
	// SlowRequestMS is when a request counts as slow.
	SlowRequestMS int `json:"slowRequestMs,omitempty" minimum:"0" maximum:"600000" doc:"Requests slower than this many milliseconds are listed as slow; the module's setting, 1000 unless changed, when left out"`
	// Ignore lists rules whose suggestions aren't made for the target.
	Ignore   []string       `json:"ignore,omitempty" maxItems:"50" doc:"Rules whose suggestions aren't made for the target, such as php-workers-saturated"`
	AutoTune AutoTune       `json:"autoTune,omitzero" doc:"Whether Racksail applies some suggestions on its own, and within which bounds"`
	Rollback RollbackPolicy `json:"rollback,omitzero" doc:"What happens to a change that makes things worse"`
}

// AutoTune lets the module apply safe suggestions for a target on its own,
// one at a time, within bounds and the account's plan.
type AutoTune struct {
	Enabled bool `json:"enabled,omitempty" doc:"Apply suggestions that are safe to apply on their own, one at a time, each with a before-and-after comparison that rolls it back when worse"`
	// Rules are the rules auto-tune may apply; all of those it can when
	// empty.
	Rules []string `json:"rules,omitempty" maxItems:"30" doc:"The rules auto-tune may apply; every rule that can be applied on its own when left out"`
	// The bounds no auto-tuned value goes past, besides the plan's.
	MaxWorkers     int `json:"maxWorkers,omitempty" minimum:"0" maximum:"256" doc:"The most PHP workers auto-tune gives a site; twice the measured default when left out"`
	MaxOPcacheMB   int `json:"maxOpcacheMB,omitempty" minimum:"0" maximum:"4096" doc:"The most OPcache memory auto-tune gives a site, in MiB; 512 when left out"`
	MaxMemoryMB    int `json:"maxMemoryMB,omitempty" minimum:"0" maximum:"1048576" doc:"The most memory auto-tune gives a database or cache server, in MB; the measured default when left out"`
	MaxConnections int `json:"maxConnections,omitempty" minimum:"0" maximum:"100000" doc:"The most connections auto-tune lets a database server take; 1000 when left out"`
	// CooldownHours is how long auto-tune leaves a target alone after a
	// change it made.
	CooldownHours int `json:"cooldownHours,omitempty" minimum:"0" maximum:"720" doc:"How long auto-tune leaves the target alone after a change it made, in hours; 24 when left out"`
}

// cooldown is how long auto-tune waits after a change it made.
func (a AutoTune) cooldown() time.Duration {
	return time.Duration(orDefault(a.CooldownHours, 24)) * time.Hour
}

// The bounds auto-tune keeps to where a profile leaves them out, besides
// those measured for the server.
const (
	autoTuneOPcacheMB   = 512
	autoTuneConnections = 1000
)

// autoTuned lists the rules auto-tune may apply to a target of the kind
// under p: those that can be applied on their own, that its rules name or
// all of them when they name none, less those p ignores, since an ignored
// rule makes no suggestion to apply.
func (p ProfileSpec) autoTuned(kind string) []string {
	var out []string
	for _, r := range rules {
		if r.Kind == kind && r.AutoTune && (len(p.AutoTune.Rules) == 0 || slices.Contains(p.AutoTune.Rules, r.ID)) && !slices.Contains(p.Ignore, r.ID) {
			out = append(out, r.ID)
		}
	}
	return out
}

// widensAutoTune says whether auto-tune under p may change more of a
// target of the kind than it could under was: turned on, let apply a rule
// it couldn't, whether by naming it or by no longer ignoring it, given a
// higher bound or a shorter cooldown. was is nil for a profile being
// made. A bound left out is its default, and a change to or from a bound
// whose default is measured, which can be anything, counts as a higher
// one.
func (p ProfileSpec) widensAutoTune(was *ProfileSpec, kind string) bool {
	a := p.AutoTune
	if !a.Enabled {
		return false
	}
	if was == nil || !was.AutoTune.Enabled {
		return true
	}
	before := was.autoTuned(kind)
	if slices.ContainsFunc(p.autoTuned(kind), func(r string) bool { return !slices.Contains(before, r) }) {
		return true
	}
	return a.higher(was.AutoTune)
}

// higher says whether a has a higher bound or a shorter cooldown than was.
func (a AutoTune) higher(was AutoTune) bool {
	higher := func(now, before, def int) bool {
		if def == 0 && (now == 0) != (before == 0) {
			return true
		}
		return orDefault(now, def) > orDefault(before, def)
	}
	return higher(a.MaxWorkers, was.MaxWorkers, 0) || higher(a.MaxOPcacheMB, was.MaxOPcacheMB, autoTuneOPcacheMB) ||
		higher(a.MaxMemoryMB, was.MaxMemoryMB, 0) || higher(a.MaxConnections, was.MaxConnections, autoTuneConnections) ||
		a.cooldown() < was.cooldown()
}

// RollbackPolicy says what happens to a change once it is compared.
type RollbackPolicy struct {
	Mode string `json:"mode,omitempty" enum:"automatic,ask" doc:"automatic rolls a change back on its own when it makes things worse; ask leaves it to you. automatic when left out"`
	// TolerancePercent is how much worse a measurement may get before the
	// change counts as worse.
	TolerancePercent int `json:"tolerancePercent,omitempty" minimum:"0" maximum:"100" doc:"How much worse, in percent, a measurement may get before a change counts as making things worse; 10 when left out"`
	WindowMinutes    int `json:"windowMinutes,omitempty" minimum:"0" maximum:"10080" doc:"How long a change is measured before it is compared with how things were before, in minutes; 60 when left out"`
}

// ProfileStatus is what the module last found for the target.
type ProfileStatus struct {
	store.Status
	Collected   *time.Time `json:"collected,omitempty" doc:"When the target was last measured"`
	Suggestions int        `json:"suggestions,omitempty" doc:"How many suggestions there are for the target"`
	AutoTuned   *time.Time `json:"autoTuned,omitempty" doc:"When auto-tune last changed the target"`
}

// Profile is performance.profile.
var Profile = store.Define[ProfileSpec, ProfileStatus](store.KindInfo{
	Name: "performance.profile", Prefix: "perfprof", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
	Title: "Performance profile", Plural: "profiles",
	Description: "How the performance module treats one site or database server: the suggestions it leaves out, when a request " +
		"counts as slow, whether it applies safe suggestions on its own within bounds and the account's plan, and whether a change " +
		"that makes things worse is rolled back on its own. Every site and server is measured and gets suggestions without one.",
	Indexes: []store.Index{{Name: "target", Path: "target", Unique: true, Conflict: ErrProfileTaken}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "gauge", TitleField: "target",
		Columns: []store.Column{{Field: "spec.target", Format: "link"}, {Field: "spec.autoTune.enabled"}, {Field: "status.suggestions"}, {Field: "status.phase", Format: "status"}},
		Fields:  map[string]store.FieldHint{"target": {Widget: "resource", CreateOnly: true}},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// PresetPHP are the PHP settings an app preset gives a site. A setting
// left out keeps the site's own.
type PresetPHP struct {
	Workers       int `json:"workers,omitempty" minimum:"0" maximum:"256" doc:"How many requests PHP handles at once; the site's own when left out"`
	MemoryLimitMB int `json:"memoryLimitMB,omitempty" minimum:"0" maximum:"8192" doc:"The memory one PHP request may use, in MiB"`
	MaxExecutionS int `json:"maxExecutionSeconds,omitempty" minimum:"0" maximum:"3600" doc:"How long a script may run, in seconds"`
	MaxInputVars  int `json:"maxInputVars,omitempty" minimum:"0" maximum:"100000" doc:"How many form fields a request may send"`
	UploadMaxMB   int `json:"uploadMaxMB,omitempty" minimum:"0" maximum:"4096" doc:"The largest file a form may upload, in MiB"`
	// OPcache settings.
	OPcacheMB       int `json:"opcacheMB,omitempty" minimum:"0" maximum:"4096" doc:"The memory the OPcache takes, in MiB"`
	OPcacheMaxFiles int `json:"opcacheMaxFiles,omitempty" minimum:"0" maximum:"1000000" doc:"How many scripts the OPcache holds"`
	// OPcacheCheckFiles is a pointer, since leaving it out keeps the
	// site's choice and false turns the checks off.
	OPcacheCheckFiles *bool `json:"opcacheCheckFiles,omitempty" doc:"Check scripts for changes as requests arrive, for sites whose files change in place, such as through plugin updates; the site's own choice when left out"`
	JIT               bool  `json:"jit,omitempty" doc:"Turn on PHP's JIT compiler"`
}

// PresetPageCache are the page cache settings an app preset gives a site.
type PresetPageCache struct {
	Enabled       bool     `json:"enabled,omitempty" doc:"Answer anonymous visitors from the page cache"`
	TTLSeconds    int      `json:"ttlSeconds,omitempty" minimum:"0" maximum:"604800" doc:"How long a page is kept, in seconds"`
	BypassCookies []string `json:"bypassCookies,omitempty" maxItems:"30" doc:"Prefixes of cookie names that mark signed-in visitors, who always reach the site"`
	Exclude       []string `json:"exclude,omitempty" maxItems:"50" doc:"Paths never cached"`
}

// PresetSpec is an app preset applied to a site: measured settings for
// WordPress, WooCommerce, Laravel or Magento, from the module's own
// recipes or the catalog's tuning presets.
type PresetSpec struct {
	Site      store.ID        `json:"site" doc:"The site the preset tunes"`
	App       string          `json:"app" enum:"wordpress,woocommerce,laravel,magento" doc:"The app the settings were measured for"`
	PHP       PresetPHP       `json:"php,omitzero" doc:"The PHP settings the preset gives the site"`
	PageCache PresetPageCache `json:"pageCache,omitzero" doc:"The page cache settings the preset gives the site"`
	Rollback  string          `json:"rollback,omitempty" enum:"automatic,ask" doc:"Whether the preset's settings are rolled back on their own when they make the site slower; the site's profile decides when left out"`
	// Previous are the site's settings the preset replaced, by path, which
	// removing the preset puts back. A setting the site didn't have is
	// kept as null.
	Previous map[string]json.RawMessage `json:"previous,omitempty" doc:"The site's settings the preset replaced, which removing it puts back; Racksail fills it in"`
}

// PresetStatus says how the preset was applied.
type PresetStatus struct {
	store.Status
	// Applied are the settings the preset gave the site, which may be less
	// than it asks for where the account's plan or the server holds less.
	Applied map[string]json.RawMessage `json:"applied,omitempty" doc:"The settings the site has of those the preset sets, within the account's plan and what the server has"`
	// HeldBack lists the settings the preset asks for that the site didn't
	// get, by path.
	HeldBack []string `json:"heldBack,omitempty" doc:"The settings the preset asks for that the account's plan or the server held back"`
}

// Preset is performance.preset.
var Preset = store.Define[PresetSpec, PresetStatus](store.KindInfo{
	Name: "performance.preset", Prefix: "perfset", Scope: store.ScopeAccount,
	Title: "App preset", Plural: "presets",
	Description: "Measured settings for a popular app applied to one site: PHP workers, memory, OPcache and the page cache for WordPress, " +
		"WooCommerce, Laravel or Magento. Applying one changes the site within the account's plan and starts a before-and-after " +
		"comparison; removing it puts back the settings it replaced. The module's recipes and the catalog's tuning presets create these.",
	Indexes: []store.Index{{Name: "site", Path: "site", Unique: true, Conflict: ErrPresetTaken}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "sliders-horizontal", TitleField: "app", SubtitleField: "site",
		Columns: []store.Column{{Field: "spec.site", Format: "link"}, {Field: "spec.app", Format: "badge"}, {Field: "status.phase", Format: "status"}},
		Fields:  map[string]store.FieldHint{"site": {Widget: "resource", Kind: kindSite, CreateOnly: true}, "previous": {Advanced: true}},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// FieldChange is one setting a change sets, with what it was.
type FieldChange struct {
	// Path is the setting's place in the target's settings, such as
	// php.workers.
	Path   string          `json:"path" maxLength:"200" doc:"The setting, as its path in the target's settings" example:"php.workers"`
	Before json.RawMessage `json:"before,omitempty" doc:"Its value before the change; left out when it wasn't set"`
	After  json.RawMessage `json:"after,omitempty" doc:"Its value after the change; left out when the change unsets it"`
}

// RolledBack says a change was rolled back, why, and by whom.
type RolledBack struct {
	Reason string `json:"reason,omitempty" maxLength:"300" doc:"Why the change was rolled back"`
	// By is who rolled it back, which the roll_back action records.
	By string `json:"by,omitempty" maxLength:"200" doc:"Who rolled it back: Racksail on its own, or the person who did"`
}

// Maker is who made a change that a comparison measures.
type Maker struct {
	Type string   `json:"type" enum:"user,token,automation,addon,assistant,system" doc:"What made the change: a person, an API token, an automation, an add-on, the assistant or Racksail itself"`
	ID   store.ID `json:"id,omitempty" doc:"The user, token, automation or add-on; empty for Racksail itself"`
	Name string   `json:"name,omitempty" doc:"Its name, as it was then"`
	// User is the person responsible, whose access a rollback Racksail
	// makes on its own has.
	User store.ID `json:"user,omitempty" doc:"The person responsible for the change, whose access a rollback Racksail makes on its own has"`
	// Limit and Accounts are what an API token that made the change was
	// narrowed to, which narrow its rollback the same way.
	Limit    []string   `json:"limit,omitempty" doc:"The permissions the API token that made the change was narrowed to"`
	Accounts []store.ID `json:"accounts,omitempty" doc:"The accounts the API token that made the change was narrowed to"`
}

// ComparisonSpec is a change to a site or database server measured before
// and after.
type ComparisonSpec struct {
	Target store.ID `json:"target" doc:"The site or database server that was changed"`
	Title  string   `json:"title" minLength:"1" maxLength:"200" doc:"What changed, in a few words" example:"Raise PHP workers from 5 to 8"`
	Source string   `json:"source" enum:"suggestion,preset,autotune,one-click,manual" doc:"What made the change: a suggestion someone applied, an app preset, auto-tune, a one-click change or a person"`
	// Rule is the rule whose suggestion the change applies.
	Rule string `json:"rule,omitempty" maxLength:"64" doc:"The rule whose suggestion the change applies"`
	// Params are the values the title names, so the panel says it in the
	// person's language: the rule's for a suggestion, the app and the site
	// for a preset.
	Params  map[string]string `json:"params,omitempty" doc:"The values the title names, which the panel says it in other languages with"`
	Changes []FieldChange     `json:"changes,omitempty" maxItems:"30" doc:"The settings the change set on the target, with what they were"`
	// Resources were made by the change, such as an object cache, which
	// rolling it back removes. Only the target's own object cache and app
	// preset are taken.
	Resources []store.ID `json:"resources,omitempty" maxItems:"10" doc:"What the change made, which rolling it back removes: the target's own object cache or app preset"`
	// MadeBy is who made the change, which the module records from the
	// change set; a rollback it makes on its own has no more access than
	// they have.
	MadeBy *Maker `json:"madeBy,omitempty" doc:"Who made the change; Racksail fills it in from the change set, and a rollback it makes on its own has no more access than they have now"`
	// Metrics are compared; those of the target's kind when left out.
	Metrics          []string `json:"metrics,omitempty" maxItems:"10" doc:"The measurements compared; those of the target's kind when left out"`
	WindowMinutes    int      `json:"windowMinutes,omitempty" minimum:"0" maximum:"10080" doc:"How long the change is measured before it is compared, in minutes; 60 when left out"`
	Rollback         string   `json:"rollback,omitempty" enum:"automatic,ask" doc:"automatic rolls the change back on its own when it makes things worse; ask leaves it to you. automatic when left out"`
	TolerancePercent int      `json:"tolerancePercent,omitempty" minimum:"0" maximum:"100" doc:"How much worse, in percent, a measurement may get before the change counts as worse; 10 when left out"`
	// RolledBack and Kept are what became of the change, which the
	// comparison's actions set.
	RolledBack *RolledBack `json:"rolledBack,omitempty" doc:"Set once the change is rolled back, with why; the roll_back action sets it"`
	Kept       bool        `json:"kept,omitempty" doc:"Whether you chose to keep a change that measured worse; the keep action sets it"`
}

// window is how long the change is measured.
func (s ComparisonSpec) window() time.Duration {
	return time.Duration(orDefault(s.WindowMinutes, defaultWindowMinutes)) * time.Minute
}

// tolerance is how much worse a measurement may get, in percent.
func (s ComparisonSpec) tolerance() float64 {
	if s.TolerancePercent > 0 {
		return float64(s.TolerancePercent)
	}
	return defaultTolerance
}

// automatic says a change that makes things worse is rolled back on its
// own.
func (s ComparisonSpec) automatic() bool { return s.Rollback != RollbackAsk }

// The defaults of comparisons.
const (
	defaultWindowMinutes = 60
	defaultTolerance     = 10
)

// MetricWindow is a measurement over a window of time.
type MetricWindow struct {
	Value   float64   `json:"value" doc:"The measurement's average over the window"`
	Samples int       `json:"samples" doc:"How many measurements the average is of"`
	From    time.Time `json:"from" doc:"When the window starts"`
	To      time.Time `json:"to" doc:"When the window ends"`
}

// MetricResult compares one measurement before and after a change.
type MetricResult struct {
	Metric string       `json:"metric" doc:"The measurement" example:"app.time.p95"`
	Unit   string       `json:"unit,omitempty" enum:"count,percent,ms,mb,rpm,qps,per_round" doc:"The measurement's unit"`
	Before MetricWindow `json:"before" doc:"How it was before the change"`
	After  MetricWindow `json:"after" doc:"How it was after the change"`
	// ChangePercent is how much it moved, positive when it went up.
	ChangePercent float64 `json:"changePercent" doc:"How much it moved, in percent; positive when it went up"`
	Outcome       string  `json:"outcome" enum:"better,unchanged,worse,unknown" doc:"Whether the move is for the better, given which way is better for it; unknown when there was too little to measure"`
}

// Verdicts of a comparison.
const (
	VerdictMeasuring    = "measuring"
	VerdictBetter       = "better"
	VerdictUnchanged    = "unchanged"
	VerdictWorse        = "worse"
	VerdictInconclusive = "inconclusive"
)

// ComparisonStatus is how the change measured.
type ComparisonStatus struct {
	store.Status
	// Started is when the change was in place.
	Started *time.Time     `json:"started,omitempty" doc:"When the change was in place and measuring started"`
	Ends    *time.Time     `json:"ends,omitempty" doc:"When the change is compared"`
	Verdict string         `json:"verdict,omitempty" enum:",measuring,better,unchanged,worse,inconclusive" doc:"How the change compares: measuring until its window ends, then better, unchanged, worse, or inconclusive when there was too little to measure"`
	Results []MetricResult `json:"results,omitempty" doc:"Each measurement before and after"`
	Decided *time.Time     `json:"decided,omitempty" doc:"When the comparison was decided"`
	// Waiting says a change that made things worse waits for a person to
	// keep it or roll it back.
	Waiting bool `json:"waiting,omitempty" doc:"Whether a change that made things worse waits for you to keep it or roll it back"`
	// RolledBackAt and RolledBackBy say when the change was undone, and
	// who did it.
	RolledBackAt *time.Time `json:"rolledBackAt,omitempty" doc:"When the change was rolled back"`
	RolledBackBy string     `json:"rolledBackBy,omitempty" doc:"Who rolled it back: Racksail on its own, or a person"`
}

// RollBackInput says why a change is rolled back.
type RollBackInput struct {
	Reason string `json:"reason,omitempty" maxLength:"300" doc:"Why the change is rolled back, for the timeline"`
}

// RollBackOutput says what rolling back put back.
type RollBackOutput struct {
	Restored []string `json:"restored,omitempty" doc:"The settings put back as they were"`
	// Kept are settings changed again since, which are left as they are.
	Kept    []string   `json:"kept,omitempty" doc:"The settings changed again since, which were left as they are"`
	Removed []store.ID `json:"removed,omitempty" doc:"What the change made that was removed"`
}

// Comparison is performance.comparison.
var Comparison = store.Define[ComparisonSpec, ComparisonStatus](store.KindInfo{
	Name: "performance.comparison", Prefix: "perfcmp", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
	Title: "Before-and-after comparison", Plural: "comparisons",
	Description: "A change to a site or database server, measured for a while after it was made and compared with how the same " +
		"measurements were before it: response times, saturation, cache hit rates. A change that makes things worse is rolled back " +
		"on its own unless its rollback is left to you; rolling it back puts back only the settings that still hold its values.",
	Indexes: []store.Index{{Name: "target", Path: "target"}, {Name: "rule", Path: "rule"}, {Name: "source", Path: "source"}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	Actions: []store.Action{{
		Name: "roll_back", Title: "Roll back", ChangeTitle: "Roll back a change", Summary: "Put back the settings the change replaced",
		Description: "Puts back the target's settings as they were before the change, those that still hold the change's values, removes " +
			"what the change made, and marks the comparison as rolled back. Settings changed again since are left as they are.",
		Risk: store.RiskMedium, Input: RollBackInput{}, Output: RollBackOutput{}, Past: "rolled_back", Reversible: true,
	}, {
		Name: "keep", Title: "Keep", ChangeTitle: "Keep a change", Summary: "Keep a change that measured worse",
		Description: "Keeps a change whose comparison found it made things worse, when its rollback is left to you, so it no longer waits " +
			"for a decision. Nothing on the target changes.",
		Risk: store.RiskLow, Past: "kept", Reversible: true,
	}},
	UI: store.UIHints{
		Icon: "git-compare", TitleField: "title", SubtitleField: "target",
		Columns: []store.Column{{Field: "spec.title"}, {Field: "spec.target", Format: "link"}, {Field: "status.verdict", Format: "badge"}, {Field: "status.ends", Format: "date"}},
		Fields: map[string]store.FieldHint{
			"target": {Widget: "resource", CreateOnly: true}, "changes": {CreateOnly: true}, "resources": {Advanced: true},
			"rolledBack": {Advanced: true}, "kept": {Advanced: true}, "madeBy": {Advanced: true}, "params": {Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// CapacityTestSpec is a load test of one of the account's own sites.
type CapacityTestSpec struct {
	Site store.ID `json:"site" doc:"The site the test loads; only sites of the test's own account"`
	// Host is one of the names the edge serves the site at.
	Host string `json:"host,omitempty" maxLength:"253" doc:"The name the requests go to, one the edge serves the site at; its main domain, or its temporary address, when left out" example:"www.example.com"`
	Path string `json:"path,omitempty" maxLength:"500" pattern:"^(/[^\\s]*)?$" doc:"The page requested; the home page when left out" example:"/shop"`
	// The ramp: concurrency grows in steps up to MaxConcurrency, each step
	// lasting StepSeconds, and stops at the first step past a threshold.
	MaxConcurrency int `json:"maxConcurrency,omitempty" minimum:"0" maximum:"500" doc:"The most requests in flight at once at the last step; 50 when left out"`
	Steps          int `json:"steps,omitempty" minimum:"0" maximum:"12" doc:"How many steps the load grows in; 5 when left out"`
	StepSeconds    int `json:"stepSeconds,omitempty" minimum:"0" maximum:"120" doc:"How long each step lasts, in seconds, at least 5; 15 when left out"`
	// The thresholds past which the site counts as saturated.
	LatencyMS    int `json:"latencyMs,omitempty" minimum:"0" maximum:"60000" doc:"The 95th percentile response time past which the site counts as saturated, in milliseconds; 1000 when left out"`
	ErrorPercent int `json:"errorPercent,omitempty" minimum:"0" maximum:"100" doc:"The share of failed requests past which the site counts as saturated, in percent; 2 when left out"`
}

// The defaults of capacity tests.
const (
	defaultMaxConcurrency = 50
	defaultSteps          = 5
	defaultStepSeconds    = 15
	defaultLatencyMS      = 1000
	defaultErrorPercent   = 2
)

// LoadStep is one step of a capacity test.
type LoadStep struct {
	Concurrency  int            `json:"concurrency" doc:"How many requests were in flight at once"`
	Requests     int64          `json:"requests" doc:"How many requests were answered"`
	RPS          float64        `json:"rps" doc:"Requests answered per second"`
	P50MS        float64        `json:"p50Ms" doc:"The median response time, in milliseconds"`
	P95MS        float64        `json:"p95Ms" doc:"The 95th percentile response time, in milliseconds"`
	P99MS        float64        `json:"p99Ms" doc:"The 99th percentile response time, in milliseconds"`
	ErrorPercent float64        `json:"errorPercent" doc:"The share of requests that failed or answered with a server error, in percent"`
	Statuses     map[string]int `json:"statuses,omitempty" doc:"How many answers had each status code"`
	Errors       map[string]int `json:"errors,omitempty" doc:"How many requests failed, by what went wrong"`
}

// CapacityRun is one run of a capacity test.
type CapacityRun struct {
	Started  time.Time  `json:"started" doc:"When the run started"`
	Finished time.Time  `json:"finished" doc:"When it finished"`
	URL      string     `json:"url" doc:"What was requested"`
	Steps    []LoadStep `json:"steps" doc:"Each step of the ramp"`
	// Capacity is the best step within the thresholds.
	CapacityRPS         float64 `json:"capacityRps" doc:"The most requests per second the site answered within the thresholds"`
	CapacityConcurrency int     `json:"capacityConcurrency" doc:"How many requests in flight it took to get there"`
	// LimitedBy says what stopped the ramp: latency, errors, or the
	// test's own maximum when the site never saturated.
	LimitedBy string `json:"limitedBy" enum:"latency,errors,maximum" doc:"What stopped the ramp: response times, errors, or the test's maximum when the site never saturated"`
	Tool      string `json:"tool,omitempty" doc:"The load generator and its version"`
}

// CapacitySummary is what one run found.
type CapacitySummary struct {
	Finished            time.Time `json:"finished" doc:"When the run finished"`
	CapacityRPS         float64   `json:"capacityRps" doc:"The most requests per second within the thresholds"`
	CapacityConcurrency int       `json:"capacityConcurrency" doc:"How many requests in flight it took"`
	LimitedBy           string    `json:"limitedBy" enum:"latency,errors,maximum" doc:"What stopped the ramp"`
	P95MS               float64   `json:"p95Ms" doc:"The 95th percentile response time at the best step, in milliseconds"`
}

// CapacityTestStatus is how the test last ran.
type CapacityTestStatus struct {
	store.Status
	Last *CapacityRun `json:"last,omitempty" doc:"The latest run"`
	// History keeps the latest runs' results, newest first.
	History []CapacitySummary `json:"history,omitempty" doc:"The latest runs, newest first"`
}

// maxHistory is how many runs a capacity test keeps.
const maxHistory = 20

// CapacityTest is performance.capacity_test.
var CapacityTest = store.Define[CapacityTestSpec, CapacityTestStatus](store.KindInfo{
	Name: "performance.capacity_test", Prefix: "perfload", Scope: store.ScopeAccount,
	Title: "Capacity test", Plural: "capacity-tests",
	Description: "A load test of one of the account's own sites, run from the server against the edge, so it never leaves the machine: " +
		"the load grows in steps until response times or errors pass their thresholds, and the result is the most requests per second " +
		"the site answers well. Running it installs oha the first time. A test only ever loads a site of its own account.",
	Indexes: []store.Index{{Name: "site", Path: "site"}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	Actions: []store.Action{{
		Name: "run", Title: "Run", ChangeTitle: "Run a capacity test", Summary: "Run the capacity test now",
		Description: "Sends a growing load to the site, step by step, until it saturates or reaches the test's maximum, and records what " +
			"each step measured. Visitors share the site with the test while it runs, so run it when traffic is low.",
		Risk: store.RiskMedium, Output: CapacityRun{}, Long: true, Past: "ran",
	}},
	UI: store.UIHints{
		Icon: "activity", TitleField: "site", SubtitleField: "path",
		Columns: []store.Column{{Field: "spec.site", Format: "link"}, {Field: "status.last.capacityRps"}, {Field: "status.last.finished", Format: "date"}, {Field: "status.phase", Format: "status"}},
		Fields:  map[string]store.FieldHint{"site": {Widget: "resource", Kind: kindSite, CreateOnly: true}},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// ObjectCacheSpec is an object cache for a site.
type ObjectCacheSpec struct {
	Site     store.ID `json:"site" doc:"The site the cache is for"`
	Engine   string   `json:"engine,omitempty" enum:"valkey,memcached" doc:"The cache server's engine; valkey when left out"`
	MemoryMB int      `json:"memoryMB,omitempty" minimum:"0" maximum:"65536" doc:"The memory the cache keeps objects in, in MB; the measured default when left out"`
	// Server is the cache server made for the site, which Racksail fills in.
	Server store.ID `json:"server,omitempty" doc:"The cache server made for the site; Racksail fills it in"`
	// Previous are the site's settings the cache replaced, by path, which
	// removing it puts back.
	Previous map[string]json.RawMessage `json:"previous,omitempty" doc:"The site's settings the cache replaced, which removing it puts back; Racksail fills it in"`
}

// engine is the cache's engine, valkey when left out.
func (s ObjectCacheSpec) engine() string {
	if s.Engine == "" {
		return engineValkey
	}
	return s.Engine
}

// ObjectCacheStatus is how the cache is reached and how well it works.
type ObjectCacheStatus struct {
	store.Status
	Socket    string  `json:"socket,omitempty" doc:"Where the site's processes reach the cache"`
	HitRate   float64 `json:"hitRate,omitempty" doc:"The share of lookups the cache answered, in percent, over the last day"`
	MemoryMB  float64 `json:"memoryMB,omitempty" doc:"The memory the cache uses now, in MB"`
	Keys      int64   `json:"keys,omitempty" doc:"How many keys the cache holds now"`
	Evictions int64   `json:"evictions,omitempty" doc:"Keys dropped for want of memory over the last day"`
}

// ObjectCache is performance.object_cache.
var ObjectCache = store.Define[ObjectCacheSpec, ObjectCacheStatus](store.KindInfo{
	Name: "performance.object_cache", Prefix: "perfobj", Scope: store.ScopeAccount,
	Title: "Object cache", Plural: "object-caches",
	Description: "A Valkey or Memcached server of the site's own, reached on a socket only its account reaches, with its connection given " +
		"to the site's processes as environment variables that Laravel and WordPress's object cache plugins read, and the PHP extension " +
		"that speaks to it. The account's plan must include the object cache. Removing it removes the cache server and puts back the " +
		"site's settings.",
	Indexes: []store.Index{{Name: "site", Path: "site", Unique: true, Conflict: ErrObjectCacheTaken}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "database-zap", TitleField: "engine", SubtitleField: "site",
		Columns: []store.Column{{Field: "spec.site", Format: "link"}, {Field: "spec.engine", Format: "badge"}, {Field: "status.hitRate"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"site": {Widget: "resource", Kind: kindSite, CreateOnly: true}, "engine": {CreateOnly: true},
			"server": {Widget: "resource", Kind: kindServer, Advanced: true}, "previous": {Advanced: true},
		},
	},
	// A cache fills again.
	Backup: store.Backup{SettingsOnly: true},
})

// ImageOptimizationSpec says how a site's images are made smaller.
type ImageOptimizationSpec struct {
	Site store.ID `json:"site" doc:"The site whose images are optimized"`
	// Paths are folders of the site's files; the app's uploads when empty.
	Paths []string `json:"paths,omitempty" maxItems:"20" doc:"Folders of the site's files whose images are optimized, such as wp-content/uploads; the app's uploads folder, or all of the site's files, when left out" example:"wp-content/uploads"`
	// Lossy recompresses images, which loses some quality; otherwise only
	// what changes nothing in an image is removed.
	Lossy   bool `json:"lossy,omitempty" doc:"Recompress JPEG images at the quality below, which makes them much smaller and changes them slightly; otherwise images keep every pixel"`
	Quality int  `json:"quality,omitempty" minimum:"0" maximum:"100" doc:"The JPEG quality lossy recompression and WebP copies keep, from 1 to 100; 82 when left out"`
	WebP    bool `json:"webp,omitempty" doc:"Also write a WebP copy beside each image"`
	// Schedule runs it again for images added since.
	Schedule string `json:"schedule,omitempty" enum:"off,daily,weekly" doc:"Optimize images added since on a schedule: off, daily or weekly; off when left out"`
}

// every is how often the schedule runs, or zero when it doesn't.
func (s ImageOptimizationSpec) every() time.Duration {
	switch s.Schedule {
	case "daily":
		return 24 * time.Hour
	case "weekly":
		return 7 * 24 * time.Hour
	}
	return 0
}

// ImageRun is what one run of image optimization did.
type ImageRun struct {
	Started     time.Time `json:"started" doc:"When the run started"`
	Finished    time.Time `json:"finished" doc:"When it finished"`
	Files       int       `json:"files" doc:"How many images were looked at"`
	Optimized   int       `json:"optimized" doc:"How many were made smaller"`
	WebP        int       `json:"webp,omitempty" doc:"How many WebP copies were written"`
	BytesBefore int64     `json:"bytesBefore" doc:"What the images took before, in bytes"`
	BytesAfter  int64     `json:"bytesAfter" doc:"What they take now, in bytes"`
	Failed      int       `json:"failed,omitempty" doc:"How many couldn't be optimized"`
	// More says the run stopped at its limit with images left for the next.
	More bool `json:"more,omitempty" doc:"Whether images are left for the next run, which stops at a limit of its own"`
}

// ImageOptimizationStatus is how image optimization went.
type ImageOptimizationStatus struct {
	store.Status
	Last       *ImageRun  `json:"last,omitempty" doc:"The latest run"`
	SavedBytes int64      `json:"savedBytes,omitempty" doc:"What every run saved together, in bytes"`
	Runs       int        `json:"runs,omitempty" doc:"How many runs there were"`
	NextRun    *time.Time `json:"nextRun,omitempty" doc:"When the schedule runs it next"`
	// Since is the last run's start, which the next run looks at images
	// changed after.
	Since *time.Time `json:"since,omitempty" doc:"Images changed after this are looked at in the next run"`
}

// ImageOptimization is performance.image_optimization.
var ImageOptimization = store.Define[ImageOptimizationSpec, ImageOptimizationStatus](store.KindInfo{
	Name: "performance.image_optimization", Prefix: "perfimg", Scope: store.ScopeAccount,
	Title: "Image optimization", Plural: "image-optimizations",
	Description: "Makes a site's JPEG and PNG images smaller with jpegoptim and optipng, run as the account's own user in its sandbox, " +
		"keeping every pixel unless lossy recompression is on, and optionally writes WebP copies with cwebp. Runs look at images added or " +
		"changed since the last one; a schedule runs it daily or weekly. The tools are installed the first time it runs.",
	Indexes: []store.Index{{Name: "site", Path: "site", Unique: true, Conflict: ErrImagesTaken}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	Actions: []store.Action{{
		Name: "run", Title: "Optimize now", ChangeTitle: "Optimize images", Summary: "Optimize the site's images now",
		Description: "Makes the images added or changed since the last run smaller, at most a few thousand in a run, and records how much it saved.",
		Risk:        store.RiskMedium, Output: ImageRun{}, Long: true, Past: "ran",
	}},
	UI: store.UIHints{
		Icon: "image-down", TitleField: "site",
		Columns: []store.Column{{Field: "spec.site", Format: "link"}, {Field: "spec.schedule", Format: "badge"}, {Field: "status.savedBytes", Format: "bytes"}, {Field: "status.phase", Format: "status"}},
		Fields:  map[string]store.FieldHint{"site": {Widget: "resource", Kind: kindSite, CreateOnly: true}},
	},
	// What it writes is in the site's files, which the site's kind contributes.
	Backup: store.Backup{SettingsOnly: true},
})

// kinds lists the module's kinds.
var kinds = []store.Kind{Profile, Preset, Comparison, CapacityTest, ObjectCache, ImageOptimization}
