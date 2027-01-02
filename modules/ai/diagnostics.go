package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Diagnoses the assistant runs, each a series of checks through the API,
// with the permissions of whoever asks, ending in a structured report.
const (
	CheckSiteDown     = "site-down"
	CheckSiteSlow     = "site-slow"
	CheckMailDelivery = "mail-delivery"
	CheckDNS          = "dns"
	CheckCertificates = "certificates"
	CheckDisk         = "disk"
	CheckMigration    = "migration"
)

var diagnoses = []string{CheckSiteDown, CheckSiteSlow, CheckMailDelivery, CheckDNS, CheckCertificates, CheckDisk, CheckMigration}

// Report is what a diagnosis found.
type Report struct {
	ID    string `json:"id" doc:"The report's ID"`
	Check string `json:"check" enum:"site-down,site-slow,mail-delivery,dns,certificates,disk,migration" doc:"What was diagnosed"`
	Title string `json:"title" doc:"What the report is about, in English"`
	// Code and Params say what Title says, for clients that word it in
	// their reader's language, as the panel's pages do.
	Code   string            `json:"code" enum:"site,sites,mail,mail_domains,dns,zones,certificates,certificates_of,disk,migration,migrations" doc:"What the report is about, as a code: site, mail, dns, certificates_of and migration name what they are about, sites, mail_domains, zones, certificates, disk and migrations don't"`
	Params map[string]string `json:"params,omitempty" doc:"The values the title names: name"`
	Target string            `json:"target,omitempty" doc:"The site, domain or mail domain diagnosed"`
	Status string            `json:"status" enum:"ok,warning,problem,unknown" doc:"The worst of what it found"`
	// Summary says in English what Status, Problems and Warnings count.
	Summary  string    `json:"summary" doc:"What it found, in a sentence, in English"`
	Problems int       `json:"problems" doc:"How many of its findings are problems"`
	Warnings int       `json:"warnings" doc:"How many of its findings are warnings"`
	Findings []Finding `json:"findings" doc:"What each check found"`
	Ran      time.Time `json:"ran" doc:"When it ran"`
}

// Finding is what one check of a diagnosis found.
type Finding struct {
	Name   string `json:"name" doc:"What was checked, in English"`
	Status string `json:"status" enum:"ok,warning,problem,skipped" doc:"How it went"`
	Detail string `json:"detail,omitempty" doc:"What was found, in English"`
	// What, Params and Facts say what Name and Detail say, for clients
	// that word them in their reader's language, as the panel's pages do.
	What   string            `json:"what" doc:"What was checked, as a code, such as site_setup, dns_record or pool"`
	Params map[string]string `json:"params,omitempty" doc:"The values the name names, such as name, record or type"`
	Facts  []Fact            `json:"facts,omitempty" doc:"What was found, a sentence each, as codes with the values they name"`
	// Evidence is the operation whose answer the finding comes from, and
	// Link the panel page that shows it.
	Evidence string `json:"evidence,omitempty" doc:"The API operation the finding comes from"`
	Link     string `json:"link,omitempty" doc:"The panel page that shows it"`
}

// Fact is one sentence of what a check found.
type Fact struct {
	Code   string            `json:"code" doc:"The sentence, as a code, such as full or record_missing"`
	Params map[string]string `json:"params,omitempty" doc:"The values it names, such as percent, record or date, a date as RFC 3339"`
}

// Finding states.
const (
	FindingOK      = "ok"
	FindingWarning = "warning"
	FindingProblem = "problem"
	FindingSkipped = "skipped"
)

// The words of reports, in English with the placeholders of the UI's
// messages: its catalog words each title as ai.report.title.<code>, each
// summary as ai.report.summary.<code>, the name of each finding as
// ai.report.what.<what> and each fact as ai.report.fact.<code>, and a test
// holds the two to each other. A fact named message is another part's
// own words, such as a resource's status message, which stay as they are.
var (
	reportTitles = map[string]string{
		"site":            "Site {name}",
		"sites":           "Sites",
		"mail":            "Mail for {name}",
		"mail_domains":    "Mail domains",
		"dns":             "DNS of {name}",
		"zones":           "DNS zones",
		"certificates":    "Certificates",
		"certificates_of": "Certificates of {name}",
		"disk":            "Disk space",
		"migration":       "Migration {name}",
		"migrations":      "Migrations",
	}

	reportSummaries = map[string]string{
		"problems_and_warnings": "{problems, plural, one {# problem} other {# problems}} and {warnings, plural, one {# warning} other {# warnings}} found.",
		"problems":              "{problems, plural, one {# problem found.} other {# problems found.}}",
		"warnings":              "{warnings, plural, one {# warning found} other {# warnings found}}, nothing broken.",
		"ok":                    "Everything checked works.",
		"unknown":               "Nothing could be checked.",
	}

	findingNames = map[string]string{
		"lookup":            "Lookup",
		"site_setup":        "The site's setup",
		"mail_setup":        "The mail domain's setup",
		"zone_setup":        "The zone's setup",
		"condition":         "{condition}",
		"suspension":        "Suspension",
		"dns":               "DNS",
		"dns_record":        "DNS {record} {type}",
		"logs":              "Recent logs",
		"slow":              "Slow answers",
		"processes":         "Processes",
		"memory":            "Memory",
		"deliverability":    "Deliverability",
		"mail_check":        "{check}",
		"delegation":        "Delegation",
		"name_server":       "Name server {server}",
		"glue":              "Glue for {server}",
		"dnssec":            "DNSSEC",
		"propagation":       "Propagation",
		"propagation_of":    "Propagation of {record} {type}",
		"certificates":      "Certificates",
		"site_certificates": "Sites' certificates",
		"site":              "{name}",
		"domain":            "{name}",
		"certificate":       "{name}",
		"storage":           "Pools and disks",
		"pool":              "{name}",
		"disk":              "{name}",
		"filesystems":       "Filesystems",
		"filesystem":        "{mount}",
		"health":            "{check}",
		"migrations":        "Migrations",
		"migration":         "{name}",
	}

	factWords = map[string]string{
		"message":    "{message}",
		"module_off": "{module} isn't on, so what it keeps isn't checked.",
		"phase":      "The panel finds it {phase, select, pending {waiting} applying {being carried out} ready {ready} degraded {working in part} failed {failed} deleting {being removed} other {without a state yet}}.",

		"no_id":      "Nothing with the ID {target} was found that you may see.",
		"unreadable": "The list couldn't be read.",
		"none":       "There are none you may see.",
		"choose":     "Say which one to diagnose: {names}{more, select, yes {, and more} other {}}.",
		"several":    "{target} matches several: {names}{more, select, yes {, and more} other {}}. Say which one.",
		"not_found":  "Nothing called {target} was found that you may see.",

		"suspended":          "The site is offline because it is suspended.",
		"dns_unreadable":     "The site's DNS couldn't be read.",
		"record_missing":     "The world doesn't see {record} {type} {value} yet.",
		"record_error":       "{record} {type} couldn't be checked: {error}",
		"no_domain":          "The site has no domain, so it answers at its temporary address only.",
		"records_seen":       "{count, plural, one {The world sees the record the site's domains need.} other {The world sees all # records the site's domains need.}}",
		"logs_unreadable":    "The site's logs couldn't be read.",
		"logs_clean":         "The newest lines of its logs report no errors.",
		"logs_errors":        "The newest lines report {errors, plural, one {# error} other {# errors}}. The first: {sample}",
		"logs_server_errors": "The newest lines report {answers, plural, one {# answer} other {# answers}} with a server error.",
		"logs_both":          "The newest lines report {errors, plural, one {# error} other {# errors}} and {answers, plural, one {# answer} other {# answers}} with a server error. The first: {sample}",
		"slow_none":          "No recent answer took 2 seconds or more.",
		"slow_answers":       "{count, plural, one {# recent answer} other {# recent answers}} took 2 seconds or more.",
		"usage_unreadable":   "What the site's processes use couldn't be read.",
		"units_all":          "{count, plural, one {Its unit runs.} other {All # of its units run.}}",
		"units_asleep":       "It sleeps until the next request wakes it, as a site that isn't always on does when idle.",
		"units_awake":        "{running} of its {count} units run, and the others sleep until the next request wakes them.",
		"unit_down":          "Its unit doesn't run.",
		"units_none":         "None of its units run.",
		"units_some":         "{running} of its {count} units run{sleeping, plural, =0 {} one {, and # sleeps until the next request wakes it} other {, and # sleep until the next request wakes them}}.",
		"memory_use":         "Its processes use {percent}% of the memory they may.",
		"memory_near":        "Near the limit, they slow down and may be stopped.",

		"deliverability_unreadable": "The deliverability check couldn't run.",

		"delegation_unreadable":  "The delegation check couldn't run.",
		"delegated":              "The {parent} zone delegates the zone to its name servers.",
		"parent_error":           "The parent zone couldn't be asked: {error}",
		"not_delegated":          "The {parent} zone doesn't delegate the zone: set its name servers at the registrar to {expected}.",
		"delegated_elsewhere":    "The {parent} zone delegates it to {nameservers}, not to {expected}.",
		"server_silent":          "{server} doesn't answer for the zone.",
		"server_error":           "{server} couldn't be asked: {error}",
		"glue_differs":           "The parent zone's addresses for {server} aren't the ones it has here.",
		"ds_missing":             "The zone is signed, but the parent zone has none of its keys' DS records, so resolvers that check DNSSEC fail.",
		"propagation_unreadable": "The propagation check couldn't run.",
		"no_records":             "The zone has no records of {name}, so there is nothing whose propagation to check.",
		"propagation_match":      "{count, plural, one {The server asked answers with what the zone has.} other {All # servers asked answer with what the zone has.}}",
		"propagation_nobody":     "No server could be asked.",
		"propagation_none":       "None of the servers asked answers with what the zone has: {servers}.",
		"propagation_some":       "Some servers still answer with something else, as caches do until their TTL runs out: {servers}.",

		"certificates_unreadable": "Neither sites nor the server's own certificates could be read.",
		"no_certificates":         "There are no certificates to check.",
		"panel_certificate":       "It has no domain of its own, so the edge serves it with the panel's certificate.",
		"certificate_renews":      "It points here and is verified, so the edge obtains and renews its certificate.",
		"not_pointing":            "It doesn't point at this server, so the edge can't obtain or renew its certificate.",
		"not_verified":            "It isn't verified yet, so it has no certificate until it is.",
		"certificate_failed":      "It couldn't be obtained: {error}",
		"certificate_pending":     "It hasn't been obtained yet.",
		"certificate_expired":     "It expired on {date, date, medium}.",
		"certificate_expiring":    "It expires on {date, date, medium} and hasn't been renewed yet.",
		"last_try_failed":         "The last try failed: {error}",
		"certificate_valid":       "It is valid until {date, date, medium}.",

		"storage_unreadable":     "Its pools and disks couldn't be read.",
		"storage_none":           "There are no pools or disks you may see.",
		"full":                   "It is {percent}% full.",
		"health":                 "Its health is {health, select, degraded {degraded} warning {in question} failing {failing} other {{health}}}.",
		"filesystems_unreadable": "The server's filesystems couldn't be read.",
		"filesystems_none":       "Monitoring hasn't recorded the server's filesystems yet, or you may not see the server's metrics.",

		"job_failed": "Its last job failed: {error}",
		"stage":      "It is at the {stage, select, new {new} scanned {scanned} synced {synced} imported {imported} cutover {cutover} finished {finished} rolled_back {rolled back} other {{stage}}} stage.",
	}
)

// found starts a finding of what was checked: a code of findingNames
// with the values its name names, given as name and value pairs.
func found(what, status string, params ...any) Finding {
	values := valuesOf(params)
	return Finding{What: what, Status: status, Name: i18n.Format(findingNames[what], values), Params: textsOf(values)}
}

// says adds a sentence to what a finding found: a code of factWords with
// the values it names, given as name and value pairs.
func (f Finding) says(code string, params ...any) Finding {
	values := valuesOf(params)
	return f.saysIn(code, values, values)
}

// saysIn adds a sentence whose English names other values than its
// params, such as a module's name for its ID.
func (f Finding) saysIn(code string, params, english map[string]any) Finding {
	f.Facts = append(f.Facts, Fact{Code: code, Params: textsOf(params)})
	f.Detail = strings.TrimSpace(f.Detail + " " + i18n.Format(factWords[code], english))
	return f
}

// from says where a finding comes from: the operation and its page.
func (f Finding) from(evidence, link string) Finding {
	f.Evidence, f.Link = evidence, link
	return f
}

// phase sets a finding's status from how the resource's reconcile went,
// and says what its status says, or its phase.
func (f Finding) phase(obj map[string]any) Finding {
	status, _ := obj["status"].(map[string]any)
	phase, _ := status["phase"].(string)
	switch store.Phase(phase) {
	case store.PhaseReady:
		f.Status = FindingOK
	case store.PhaseFailed:
		f.Status = FindingProblem
	default:
		f.Status = FindingWarning
	}
	if msg, _ := status["message"].(string); msg != "" {
		return f.says("message", "message", msg)
	}
	if phase == "" {
		phase = "none"
	}
	return f.says("phase", "phase", phase)
}

// worse raises a finding's status to s, never lowering it.
func (f *Finding) worse(s string) {
	rank := map[string]int{FindingSkipped: 0, FindingOK: 1, FindingWarning: 2, FindingProblem: 3}
	if rank[s] > rank[f.Status] {
		f.Status = s
	}
}

func valuesOf(params []any) map[string]any {
	values := map[string]any{}
	for i := 0; i+1 < len(params); i += 2 {
		values[fmt.Sprint(params[i])] = params[i+1]
	}
	return values
}

// textsOf is values as the API gives them: text, with dates in RFC 3339.
func textsOf(values map[string]any) map[string]string {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		if t, ok := v.(time.Time); ok {
			out[k] = t.UTC().Format(time.RFC3339)
			continue
		}
		out[k] = fmt.Sprint(v)
	}
	return out
}

// diagnosis runs the checks of one report.
type diagnosis struct {
	m      *Module
	svc    *modules.Services
	ctx    context.Context
	report *Report
}

// get calls a reading operation of the API as whoever asked.
func (d *diagnosis) get(opID string, args map[string]any) (int, []byte, bool) {
	tool, ok := d.m.chat.tool(opID)
	if !ok {
		return 0, nil, false
	}
	raw := map[string]json.RawMessage{}
	for k, v := range args {
		b, _ := json.Marshal(v)
		raw[k] = b
	}
	status, body, err := d.m.chat.dispatch(d.ctx, tool, raw, false)
	if err != nil {
		return 0, nil, false
	}
	return status, body, true
}

// getJSON calls a reading operation and decodes what it answered into
// out, reporting whether it answered 200 with JSON of that shape.
func (d *diagnosis) getJSON(opID string, args map[string]any, out any) bool {
	status, body, ok := d.get(opID, args)
	return ok && status == 200 && json.Unmarshal(body, out) == nil
}

func (d *diagnosis) add(f Finding) { d.report.Findings = append(d.report.Findings, f) }

// on reports whether a module is on. A module's operations stay in the
// API while it is off and answer with nothing, so a diagnosis asks this
// before it reads what the module keeps.
func (d *diagnosis) on(module string) bool {
	if d.svc == nil || d.svc.Modules == nil {
		return true
	}
	return d.svc.Modules.State(module).IsOn()
}

// off adds a finding that what a module keeps isn't checked, the module
// being off.
func (d *diagnosis) off(what, module string) {
	name := module
	if d.svc != nil && d.svc.Modules != nil {
		if mod, ok := d.svc.Modules.Registry().Get(module); ok {
			name = mod.Manifest().Name
		}
	}
	d.add(found(what, FindingSkipped).saysIn("module_off", map[string]any{"module": module}, map[string]any{"module": name}))
}

// titled says what the report is about: a code of reportTitles, with the
// name it names, if any.
func (d *diagnosis) titled(code string, name ...string) {
	values := map[string]any{}
	if len(name) > 0 {
		values["name"] = name[0]
	}
	d.report.Code, d.report.Params, d.report.Title = code, textsOf(values), i18n.Format(reportTitles[code], values)
}

// lookup says how to find the resource a diagnosis is about.
type lookup struct {
	list, get, prefix string
	// module keeps the resources.
	module string
	// exact are the list's filters that match a field exactly, tried in
	// order before a search.
	exact []string
	// parents tries the domains the target is under too, for a target
	// such as www.example.com whose zone is example.com.
	parents bool
	// title and all are the codes of the report's title, with and
	// without a target.
	title, all string
}

// maxChoices is how many resources a lookup names when the target
// matches several.
const maxChoices = 5

// page is the items of a list operation's answer.
type page struct {
	Items []map[string]any `json:"items"`
}

// find looks up the resource a diagnosis is about: by ID; else the one a
// filter matches exactly, such as a site's domain or a zone's name; else
// the one whose name or title contains the target, when only one does.
// Without a target, it is the only resource of its kind there is.
// Otherwise it answers with why nothing was chosen: a code of factWords
// and the values it names.
func (d *diagnosis) find(l lookup, target string) (map[string]any, string, []any) {
	if strings.HasPrefix(target, l.prefix+"_") {
		var obj map[string]any
		if d.getJSON(l.get, map[string]any{"id": target}, &obj) {
			return obj, "", nil
		}
		return nil, "no_id", []any{"target", target}
	}
	tool, _ := d.m.chat.tool(l.list)
	if target == "" {
		var p page
		if !d.getJSON(l.list, map[string]any{"limit": maxChoices + 1}, &p) {
			return nil, "unreadable", nil
		}
		switch len(p.Items) {
		case 0:
			return nil, "none", nil
		case 1:
			return p.Items[0], "", nil
		}
		list, more := names(p.Items)
		return nil, "choose", []any{"names", list, "more", more}
	}
	candidates := []string{strings.ToLower(strings.TrimSuffix(target, "."))}
	if l.parents {
		labels := strings.Split(candidates[0], ".")
		for i := 1; i < len(labels)-1; i++ {
			candidates = append(candidates, strings.Join(labels[i:], "."))
		}
	}
	for _, c := range candidates {
		for _, filter := range l.exact {
			if !tool.takes(filter) {
				continue
			}
			var p page
			if d.getJSON(l.list, map[string]any{filter: c, "limit": 2}, &p) && len(p.Items) == 1 {
				return p.Items[0], "", nil
			}
		}
	}
	if tool.takes("q") {
		var p page
		if d.getJSON(l.list, map[string]any{"q": target, "limit": maxChoices + 1}, &p) {
			switch len(p.Items) {
			case 0:
			case 1:
				return p.Items[0], "", nil
			default:
				list, more := names(p.Items)
				return nil, "several", []any{"target", target, "names", list, "more", more}
			}
		}
	}
	return nil, "not_found", []any{"target", target}
}

// takes reports whether a tool has a parameter.
func (t Tool) takes(name string) bool {
	return slices.ContainsFunc(t.params, func(p toolParam) bool { return p.Name == name })
}

// names lists resources by their names, for a finding: the first few,
// and yes when there are more.
func names(items []map[string]any) (string, string) {
	var out []string
	for i, it := range items {
		if i == maxChoices {
			return strings.Join(out, ", "), "yes"
		}
		out = append(out, nameOf(it))
	}
	return strings.Join(out, ", "), "no"
}

// nameOf is what a resource is called: its name or its main domain,
// else its ID.
func nameOf(obj map[string]any) string {
	spec, _ := obj["spec"].(map[string]any)
	if n := firstString(spec, "name", "title", "domain", "label", "device"); n != "" {
		return n
	}
	if n := mainDomain(spec); n != "" {
		return n
	}
	id, _ := obj["id"].(string)
	return id
}

// mainDomain is a site's first domain.
func mainDomain(spec map[string]any) string {
	domains, _ := spec["domains"].([]any)
	if len(domains) == 0 {
		return ""
	}
	first, _ := domains[0].(map[string]any)
	n, _ := first["name"].(string)
	return n
}

// diagnose runs a diagnosis.
func (m *Module) diagnose(ctx context.Context, svc *modules.Services, check, target string) (*Report, error) {
	if !slices.Contains(diagnoses, check) {
		return nil, ErrDiagnosisUnknown.New("check", check)
	}
	rep := &Report{ID: "diag_" + randomHex(8), Check: check, Target: target, Ran: m.clock(), Findings: []Finding{}}
	d := &diagnosis{m: m, svc: svc, ctx: ctx, report: rep}
	switch check {
	case CheckSiteDown, CheckSiteSlow:
		d.site(check == CheckSiteSlow)
	case CheckMailDelivery:
		d.mail()
	case CheckDNS:
		d.dns()
	case CheckCertificates:
		d.certificates()
	case CheckDisk:
		d.disk()
	case CheckMigration:
		d.migration()
	}
	rep.summarize()
	return rep, nil
}

// summarize finds a report's status, counts its problems and warnings
// and says what it found.
func (r *Report) summarize() {
	r.Problems, r.Warnings = 0, 0
	oks := 0
	for _, f := range r.Findings {
		switch f.Status {
		case FindingProblem:
			r.Problems++
		case FindingWarning:
			r.Warnings++
		case FindingOK:
			oks++
		}
	}
	code := "unknown"
	switch {
	case r.Problems > 0 && r.Warnings > 0:
		r.Status, code = "problem", "problems_and_warnings"
	case r.Problems > 0:
		r.Status, code = "problem", "problems"
	case r.Warnings > 0:
		r.Status, code = "warning", "warnings"
	case oks > 0:
		r.Status, code = "ok", "ok"
	default:
		r.Status = "unknown"
	}
	r.Summary = i18n.Format(reportSummaries[code], map[string]any{"problems": r.Problems, "warnings": r.Warnings})
}

// plain is what a model reads of a report: its English, without the
// codes the panel's pages word it with.
func (r *Report) plain() any {
	type finding struct {
		Name     string `json:"name"`
		Status   string `json:"status"`
		Detail   string `json:"detail,omitempty"`
		Evidence string `json:"evidence,omitempty"`
		Link     string `json:"link,omitempty"`
	}
	out := struct {
		Check    string    `json:"check"`
		Title    string    `json:"title"`
		Target   string    `json:"target,omitempty"`
		Status   string    `json:"status"`
		Summary  string    `json:"summary"`
		Findings []finding `json:"findings"`
	}{Check: r.Check, Title: r.Title, Target: r.Target, Status: r.Status, Summary: r.Summary, Findings: []finding{}}
	for _, f := range r.Findings {
		out.Findings = append(out.Findings, finding{Name: f.Name, Status: f.Status, Detail: f.Detail, Evidence: f.Evidence, Link: f.Link})
	}
	return out
}

// conditionFindings add the conditions a resource's status reports.
func (d *diagnosis) conditionFindings(obj map[string]any, link, evidence string) {
	status, _ := obj["status"].(map[string]any)
	conds, _ := status["conditions"].([]any)
	for _, c := range conds {
		cm, _ := c.(map[string]any)
		typ, _ := cm["type"].(string)
		st, _ := cm["status"].(string)
		msg, _ := cm["message"].(string)
		f := found("condition", FindingOK, "condition", typ).from(evidence, link)
		switch store.ConditionStatus(strings.ToLower(st)) {
		case store.ConditionFalse:
			f.Status = FindingProblem
		case store.ConditionUnknown:
			f.Status = FindingWarning
		}
		if msg != "" {
			f = f.says("message", "message", msg)
		}
		d.add(f)
	}
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

var siteLookup = lookup{list: "listWebSites", get: "getWebSite", prefix: "site", module: "web", exact: []string{"domain", "name"}, title: "site", all: "sites"}

func (d *diagnosis) site(slow bool) {
	site, ok := d.target(siteLookup)
	if !ok {
		return
	}
	id, _ := site["id"].(string)
	link := "/web/sites/" + id
	d.titled("site", nameOf(site))
	d.add(found("site_setup", "").phase(site).from("", link))
	d.conditionFindings(site, link, "getWebSite")
	if st, _ := site["status"].(map[string]any); st["suspended"] == true {
		d.add(found("suspension", FindingProblem).says("suspended").from("getWebSite", link))
	}
	d.siteDNS(id, link)
	d.siteLogs(id, link, slow)
	d.siteUsage(id, link, slow)
}

// siteDNS checks that the world sees the records the site's domains need.
func (d *diagnosis) siteDNS(id, link string) {
	var dns struct {
		Records []struct {
			Name    string `json:"name"`
			Type    string `json:"type"`
			Value   string `json:"value"`
			Found   bool   `json:"found"`
			Error   string `json:"error"`
			Purpose string `json:"purpose"`
		} `json:"records"`
	}
	if !d.getJSON("getWebSiteDns", map[string]any{"id": id}, &dns) {
		d.add(found("dns", FindingSkipped).says("dns_unreadable"))
		return
	}
	missing := 0
	for _, r := range dns.Records {
		if r.Found {
			continue
		}
		missing++
		status := FindingProblem
		if r.Purpose == "verification" {
			status = FindingWarning
		}
		f := found("dns_record", status, "record", r.Name, "type", r.Type).from("getWebSiteDns", link)
		if r.Error != "" {
			f = f.says("record_error", "record", r.Name, "type", r.Type, "error", r.Error)
		} else {
			f = f.says("record_missing", "record", r.Name, "type", r.Type, "value", r.Value)
		}
		d.add(f)
	}
	switch {
	case len(dns.Records) == 0:
		d.add(found("dns", FindingWarning).says("no_domain").from("getWebSiteDns", link))
	case missing == 0:
		d.add(found("dns", FindingOK).says("records_seen", "count", len(dns.Records)).from("getWebSiteDns", link))
	}
}

// slowRequest is how long an answer takes before it counts as slow.
const slowRequest = 2000.0

// siteLogs counts the errors, and for a slow site the slow answers, in
// the newest lines of the site's logs.
func (d *diagnosis) siteLogs(id, link string, slow bool) {
	errorsFound, serverErrors, slowAnswers, read := 0, 0, 0, false
	var sample string
	for _, source := range []string{"app", "php", "access"} {
		var logs struct {
			Lines []struct {
				Level   string `json:"level"`
				Message string `json:"message"`
				Access  *struct {
					Status     int     `json:"status"`
					DurationMs float64 `json:"durationMs"`
					Path       string  `json:"path"`
				} `json:"access"`
			} `json:"lines"`
		}
		if !d.getJSON("getWebSiteLogs", map[string]any{"id": id, "source": source, "lines": 200}, &logs) {
			continue
		}
		read = true
		for _, l := range logs.Lines {
			lower := strings.ToLower(l.Message)
			switch {
			case l.Access != nil && l.Access.Status >= 500:
				serverErrors++
			// A line without words has nothing to say about the error.
			case l.Access == nil && strings.TrimSpace(l.Message) != "" &&
				(l.Level == "error" || strings.Contains(lower, "fatal") || strings.Contains(lower, "error")):
				errorsFound++
				if sample == "" {
					sample = truncate(strings.TrimSpace(l.Message), 200)
				}
			}
			if slow && l.Access != nil && l.Access.DurationMs >= slowRequest {
				slowAnswers++
			}
		}
	}
	if !read {
		d.add(found("logs", FindingSkipped).says("logs_unreadable"))
		return
	}
	f := found("logs", FindingOK).from("getWebSiteLogs", link+"/logs")
	switch n := errorsFound + serverErrors; {
	case n > 20:
		f.Status = FindingProblem
	case n > 0:
		f.Status = FindingWarning
	}
	switch {
	case errorsFound > 0 && serverErrors > 0:
		f = f.says("logs_both", "errors", errorsFound, "answers", serverErrors, "sample", sample)
	case errorsFound > 0:
		f = f.says("logs_errors", "errors", errorsFound, "sample", sample)
	case serverErrors > 0:
		f = f.says("logs_server_errors", "answers", serverErrors)
	default:
		f = f.says("logs_clean")
	}
	d.add(f)
	if slow {
		s := found("slow", FindingOK).from("getWebSiteLogs", link+"/logs")
		if slowAnswers > 0 {
			s.Status = FindingWarning
			s = s.says("slow_answers", "count", slowAnswers)
		} else {
			s = s.says("slow_none")
		}
		d.add(s)
	}
}

// siteUsage checks that the site's units run, and for a slow site how
// near its limits its processes are.
func (d *diagnosis) siteUsage(id, link string, slow bool) {
	var u struct {
		Units            int64 `json:"units"`
		Running          int64 `json:"running"`
		Sleeping         int64 `json:"sleeping"`
		MemoryBytes      int64 `json:"memoryBytes"`
		MemoryLimitBytes int64 `json:"memoryLimitBytes"`
	}
	if !d.getJSON("getWebSiteUsage", map[string]any{"id": id}, &u) {
		d.add(found("processes", FindingSkipped).says("usage_unreadable"))
		return
	}
	if u.Units > 0 {
		// A site that isn't always on sleeps when idle, which is up as
		// far as anyone visiting it can tell.
		f := found("processes", FindingProblem).from("getWebSiteUsage", link)
		down := u.Units - u.Running - u.Sleeping
		switch {
		case down <= 0 && u.Sleeping == 0:
			f.Status = FindingOK
			f = f.says("units_all", "count", u.Units)
		case down <= 0 && u.Running == 0:
			f.Status = FindingOK
			f = f.says("units_asleep")
		case down <= 0:
			f.Status = FindingOK
			f = f.says("units_awake", "running", u.Running, "count", u.Units)
		case u.Units == 1:
			f = f.says("unit_down")
		case u.Running == 0 && u.Sleeping == 0:
			f = f.says("units_none")
		default:
			f = f.says("units_some", "running", u.Running, "sleeping", u.Sleeping, "count", u.Units)
		}
		d.add(f)
	}
	if slow && u.MemoryLimitBytes > 0 {
		pct := u.MemoryBytes * 100 / u.MemoryLimitBytes
		f := found("memory", FindingOK).from("getWebSiteUsage", link).says("memory_use", "percent", pct)
		if pct >= 90 {
			f.Status = FindingWarning
			f = f.says("memory_near")
		}
		d.add(f)
	}
}

// target finds the resource a diagnosis is about, or adds a finding that
// says why it can't.
func (d *diagnosis) target(l lookup) (map[string]any, bool) {
	if d.report.Target != "" {
		d.titled(l.title, d.report.Target)
	} else {
		d.titled(l.all)
	}
	if _, ok := d.m.chat.tool(l.list); !ok || !d.on(l.module) {
		d.off("lookup", l.module)
		return nil, false
	}
	obj, code, params := d.find(l, d.report.Target)
	if obj == nil {
		d.add(found("lookup", FindingProblem).says(code, params...).from(l.list, ""))
		return nil, false
	}
	return obj, true
}

var mailLookup = lookup{list: "listMailDomains", get: "getMailDomain", prefix: "maildom", module: "mail", exact: []string{"name"}, parents: true,
	title: "mail", all: "mail_domains"}

func (d *diagnosis) mail() {
	dom, ok := d.target(mailLookup)
	if !ok {
		return
	}
	id, _ := dom["id"].(string)
	d.titled("mail", nameOf(dom))
	link := "/mail/domains/" + id
	d.add(found("mail_setup", "").phase(dom).from("", link))
	var rep struct {
		Score  int64 `json:"score"`
		Checks []struct {
			ID     string `json:"id"`
			Title  string `json:"title"`
			State  string `json:"state"`
			Detail string `json:"detail"`
		} `json:"checks"`
	}
	if !d.getJSON("checkMailDeliverability", map[string]any{"id": id}, &rep) {
		d.add(found("deliverability", FindingSkipped).says("deliverability_unreadable"))
		return
	}
	for _, c := range rep.Checks {
		name := c.Title
		if name == "" {
			name = c.ID
		}
		f := found("mail_check", FindingWarning, "check", name).from("checkMailDeliverability", link)
		switch c.State {
		case "pass":
			f.Status = FindingOK
		case "fail":
			f.Status = FindingProblem
		}
		// The mail module words its checks itself.
		if c.Detail != "" {
			f = f.says("message", "message", c.Detail)
		}
		d.add(f)
	}
}

var zoneLookup = lookup{list: "listDnsZones", get: "getDnsZone", prefix: "dnszone", module: "dns", exact: []string{"name"}, parents: true,
	title: "dns", all: "zones"}

// propagationTypes is the order the types of a name's records are checked
// in, its addresses first, and propagationChecks how many of them are.
var propagationTypes = []string{"A", "AAAA", "ALIAS", "CNAME", "MX", "TXT", "SRV", "CAA", "HTTPS", "SVCB", "TLSA", "NS", "PTR", "DS"}

const propagationChecks = 3

func (d *diagnosis) dns() {
	zone, ok := d.target(zoneLookup)
	if !ok {
		return
	}
	id, _ := zone["id"].(string)
	name := nameOf(zone)
	d.titled("dns", name)
	link := "/dns/zones/" + id
	d.add(found("zone_setup", "").phase(zone).from("", link))
	d.delegation(id, link)
	// What the world sees of the name is checked through the zone's
	// records of it, never by the name itself: the target may be made up,
	// and its labels would reach whichever servers answer for them.
	rel, fqdn := "@", name
	if t := strings.ToLower(strings.TrimSuffix(d.report.Target, ".")); strings.HasSuffix(t, "."+name) {
		rel, fqdn = strings.TrimSuffix(t, "."+name), t
	}
	var recs page
	if !d.getJSON("listDnsRecords", map[string]any{"zone": id, "name": rel, "limit": 100}, &recs) {
		d.add(found("propagation", FindingSkipped).says("propagation_unreadable"))
		return
	}
	byType := map[string]string{}
	for _, r := range recs.Items {
		spec, _ := r["spec"].(map[string]any)
		typ, _ := spec["type"].(string)
		if rid, _ := r["id"].(string); rid != "" && byType[typ] == "" {
			byType[typ] = rid
		}
	}
	checked := 0
	for _, typ := range propagationTypes {
		if byType[typ] != "" && checked < propagationChecks {
			d.propagation(byType[typ], link)
			checked++
		}
	}
	if checked == 0 {
		d.add(found("propagation", FindingWarning).says("no_records", "name", fqdn).from("listDnsRecords", link))
	}
}

// propagation checks what the public resolvers answer for one of the
// zone's records. The zone's own name servers aren't asked, as whoever
// edits the zone names them; the delegation check has them answer for it.
func (d *diagnosis) propagation(record, link string) {
	var prop struct {
		Name     string   `json:"name"`
		Type     string   `json:"type"`
		Expected []string `json:"expected"`
		Answers  []struct {
			Server string   `json:"server"`
			Status string   `json:"status"`
			Error  string   `json:"error"`
			Values []string `json:"values"`
		} `json:"answers"`
	}
	if !d.getJSON("checkDnsRecordPropagation", map[string]any{"id": record}, &prop) {
		d.add(found("propagation", FindingSkipped).says("propagation_unreadable"))
		return
	}
	differs := []string{}
	for _, a := range prop.Answers {
		if a.Status != "match" {
			differs = append(differs, a.Server)
		}
	}
	f := found("propagation_of", FindingOK, "record", prop.Name, "type", prop.Type).from("checkDnsRecordPropagation", link)
	switch {
	case len(prop.Answers) == 0:
		f.Status = FindingWarning
		f = f.says("propagation_nobody")
	case len(differs) == len(prop.Answers):
		f.Status = FindingProblem
		f = f.says("propagation_none", "servers", strings.Join(differs, ", "))
	case len(differs) > 0:
		f.Status = FindingWarning
		f = f.says("propagation_some", "servers", strings.Join(differs, ", "))
	default:
		f = f.says("propagation_match", "count", len(prop.Answers))
	}
	d.add(f)
}

// delegation checks that the parent zone delegates the zone to its name
// servers, which answer for it.
func (d *diagnosis) delegation(id, link string) {
	var rep struct {
		Parent      string   `json:"parent"`
		Delegated   bool     `json:"delegated"`
		Match       bool     `json:"match"`
		Error       string   `json:"error"`
		Expected    []string `json:"expected"`
		Nameservers []string `json:"nameservers"`
		Servers     []struct {
			Name    string `json:"name"`
			Answers bool   `json:"answers"`
			Error   string `json:"error"`
		} `json:"servers"`
		Glue []struct {
			Name  string `json:"name"`
			Match bool   `json:"match"`
		} `json:"glue"`
		DS *struct {
			Signed bool `json:"signed"`
			Match  bool `json:"match"`
		} `json:"ds"`
	}
	if !d.getJSON("checkDnsDelegation", map[string]any{"id": id}, &rep) {
		d.add(found("delegation", FindingSkipped).says("delegation_unreadable"))
		return
	}
	f := found("delegation", FindingOK).from("checkDnsDelegation", link)
	expected := strings.Join(rep.Expected, ", ")
	switch {
	case rep.Error != "":
		f.Status = FindingWarning
		f = f.says("parent_error", "error", rep.Error)
	case !rep.Delegated:
		f.Status = FindingProblem
		f = f.says("not_delegated", "parent", rep.Parent, "expected", expected)
	case !rep.Match:
		f.Status = FindingProblem
		f = f.says("delegated_elsewhere", "parent", rep.Parent, "nameservers", strings.Join(rep.Nameservers, ", "), "expected", expected)
	default:
		f = f.says("delegated", "parent", rep.Parent)
	}
	d.add(f)
	for _, s := range rep.Servers {
		if s.Answers {
			continue
		}
		f := found("name_server", FindingProblem, "server", s.Name).from("checkDnsDelegation", link)
		if s.Error != "" {
			f = f.says("server_error", "server", s.Name, "error", s.Error)
		} else {
			f = f.says("server_silent", "server", s.Name)
		}
		d.add(f)
	}
	for _, g := range rep.Glue {
		if !g.Match {
			d.add(found("glue", FindingProblem, "server", g.Name).says("glue_differs", "server", g.Name).from("checkDnsDelegation", link))
		}
	}
	if rep.DS != nil && rep.DS.Signed && !rep.DS.Match {
		d.add(found("dnssec", FindingProblem).says("ds_missing").from("checkDnsDelegation", link))
	}
}

// expiringSoon is how close to its expiry a certificate gets a warning.
const expiringSoon = 14 * 24 * time.Hour

func (d *diagnosis) certificates() {
	target := strings.ToLower(strings.TrimSuffix(d.report.Target, "."))
	if target != "" {
		d.titled("certificates_of", target)
	} else {
		d.titled("certificates")
	}
	webOn := d.on("web")
	if !webOn {
		d.off("site_certificates", "web")
	}
	start := len(d.report.Findings)
	read := webOn && d.siteCertificates(target)
	read = d.serviceCertificates(target) || read
	switch {
	case !read:
		d.add(found("certificates", FindingSkipped).says("certificates_unreadable"))
	case len(d.report.Findings) > start:
	case target != "" && webOn:
		d.add(found("lookup", FindingProblem).says("not_found", "target", target))
	case target != "":
		// Without sites, the finding that says so is all there is.
	default:
		d.add(found("certificates", FindingSkipped).says("no_certificates"))
	}
}

// siteCertificates checks that the domains of the sites, or of the one
// the target names, point here and are verified, which the edge needs to
// obtain and renew their certificates.
func (d *diagnosis) siteCertificates(target string) bool {
	if _, ok := d.m.chat.tool(siteLookup.list); !ok {
		return false
	}
	var sites []map[string]any
	if target != "" {
		site, _, _ := d.find(siteLookup, target)
		if site == nil {
			return false
		}
		sites = []map[string]any{site}
	} else {
		var p page
		if !d.getJSON(siteLookup.list, map[string]any{"limit": 200}, &p) {
			return false
		}
		sites = p.Items
	}
	for _, site := range sites {
		id, _ := site["id"].(string)
		st, _ := site["status"].(map[string]any)
		domains, _ := st["domains"].([]any)
		link := "/web/sites/" + id
		if len(domains) == 0 {
			d.add(found("site", FindingSkipped, "name", nameOf(site)).says("panel_certificate").from("listWebSites", link))
			continue
		}
		for _, raw := range domains {
			dom, _ := raw.(map[string]any)
			name, _ := dom["name"].(string)
			if target != "" && name != target && !strings.HasSuffix(target, "."+name) && nameOf(site) != target {
				continue
			}
			f := found("domain", FindingOK, "name", name).from("listWebSites", link)
			switch {
			case dom["pointing"] != true:
				f.Status = FindingProblem
				f = f.says("not_pointing")
			case dom["verified"] != true:
				f.Status = FindingWarning
				f = f.says("not_verified")
			default:
				f = f.says("certificate_renews")
			}
			d.add(f)
		}
	}
	return true
}

// serviceCertificates checks the certificates of the server's own
// services, such as mail's, or those for the target.
func (d *diagnosis) serviceCertificates(target string) bool {
	var p page
	if !d.getJSON("listCoreServiceCertificates", map[string]any{"limit": 200}, &p) {
		return false
	}
	now := d.m.clock()
	for _, c := range p.Items {
		spec, _ := c["spec"].(map[string]any)
		st, _ := c["status"].(map[string]any)
		hosts, _ := spec["hosts"].([]any)
		var names []string
		for _, h := range hosts {
			if s, ok := h.(string); ok {
				names = append(names, s)
			}
		}
		if target != "" && !slices.Contains(names, target) {
			continue
		}
		name := firstString(spec, "name")
		if len(names) > 0 {
			name += " (" + strings.Join(names, ", ") + ")"
		}
		f := found("certificate", FindingOK, "name", name).from("listCoreServiceCertificates", "")
		expiry, _ := time.Parse(time.RFC3339, firstString(st, "notAfter"))
		errText := firstString(st, "error")
		switch {
		case expiry.IsZero() && errText != "":
			f.Status = FindingProblem
			f = f.says("certificate_failed", "error", errText)
		case expiry.IsZero():
			f.Status = FindingWarning
			f = f.says("certificate_pending")
		case expiry.Before(now):
			f.Status = FindingProblem
			f = f.says("certificate_expired", "date", expiry)
		case expiry.Before(now.Add(expiringSoon)):
			f.Status = FindingWarning
			f = f.says("certificate_expiring", "date", expiry)
			if errText != "" {
				f = f.says("last_try_failed", "error", errText)
			}
		default:
			f = f.says("certificate_valid", "date", expiry)
		}
		d.add(f)
	}
	return true
}

// Shares of a pool or filesystem that is full enough to warn about, and
// to be a problem.
const (
	fullWarning = 85
	fullProblem = 95
)

// disk checks the pools and disks storage keeps, how full the server's
// filesystems are, which monitoring records, and the panel's own health
// checks.
func (d *diagnosis) disk() {
	d.titled("disk")
	mounts := d.storage()
	d.filesystems(mounts)
	d.health()
}

// storage checks the pools and disks and returns where the pools are
// mounted.
func (d *diagnosis) storage() []string {
	if !d.on("storage") {
		d.off("storage", "storage")
		return nil
	}
	var mounts []string
	read, count := false, 0
	for _, op := range []struct{ list, what, link string }{
		{"listStoragePools", "pool", "/storage/pools/"},
		{"listStorageDisks", "disk", "/storage/disks/"},
	} {
		var p page
		if !d.getJSON(op.list, map[string]any{"limit": 100}, &p) {
			continue
		}
		read = true
		for _, it := range p.Items {
			count++
			id, _ := it["id"].(string)
			st, _ := it["status"].(map[string]any)
			if m := firstString(st, "mount"); m != "" {
				mounts = append(mounts, m)
			}
			d.add(storageFinding(found(op.what, "", "name", nameOf(it)).from(op.list, op.link+id), it))
		}
	}
	switch {
	case !read:
		d.add(found("storage", FindingSkipped).says("storage_unreadable"))
	case count == 0:
		d.add(found("storage", FindingSkipped).says("storage_none"))
	}
	return mounts
}

// storageFinding says how full a pool or disk is and how healthy, with
// its state first when that isn't ready.
func storageFinding(f Finding, it map[string]any) Finding {
	st, _ := it["status"].(map[string]any)
	f = f.phase(it)
	if store.Phase(firstString(st, "phase")) == store.PhaseReady {
		// Ready says nothing the rest doesn't, so it is said only alone.
		f.Facts, f.Detail = nil, ""
	}
	if used, size := number(st, "usedBytes"), number(st, "sizeBytes"); size > 0 && used > 0 {
		pct := int(math.Round(used * 100 / size))
		f = f.says("full", "percent", pct)
		switch {
		case pct >= fullProblem:
			f.worse(FindingProblem)
		case pct >= fullWarning:
			f.worse(FindingWarning)
		}
	}
	// A pool runs degraded without its redundancy; a disk warns before
	// it fails.
	switch health := firstString(st, "health"); health {
	case "", "healthy", "unknown":
	case "failing":
		f.worse(FindingProblem)
		f = f.says("health", "health", health)
	default:
		f.worse(FindingWarning)
		f = f.says("health", "health", health)
	}
	if problems, _ := st["problems"].([]any); len(problems) > 0 {
		f.worse(FindingWarning)
		for _, pr := range problems {
			text, _ := pr.(string)
			if m, ok := pr.(map[string]any); ok {
				text = firstString(m, "message", "detail", "title")
			}
			if text != "" {
				f = f.says("message", "message", text)
			}
		}
	}
	if len(f.Facts) == 0 {
		f = f.says("phase", "phase", string(store.PhaseReady))
	}
	return f
}

// filesystems checks how full the server's filesystems are, but for the
// pools', which storage has checked.
func (d *diagnosis) filesystems(pools []string) {
	if !d.on("monitoring") {
		d.off("filesystems", "monitoring")
		return
	}
	var ov struct {
		System *struct {
			Filesystems []struct {
				Mount   string  `json:"mount"`
				Percent float64 `json:"percent"`
			} `json:"filesystems"`
		} `json:"system"`
	}
	if !d.getJSON("getMonitoringOverview", nil, &ov) {
		d.add(found("filesystems", FindingSkipped).says("filesystems_unreadable"))
		return
	}
	if ov.System == nil || len(ov.System.Filesystems) == 0 {
		d.add(found("filesystems", FindingSkipped).says("filesystems_none"))
		return
	}
	for _, fs := range ov.System.Filesystems {
		if slices.Contains(pools, fs.Mount) {
			continue
		}
		pct := int(math.Round(fs.Percent))
		f := found("filesystem", FindingOK, "mount", fs.Mount).from("getMonitoringOverview", "/monitoring").says("full", "percent", pct)
		switch {
		case pct >= fullProblem:
			f.Status = FindingProblem
		case pct >= fullWarning:
			f.Status = FindingWarning
		}
		d.add(f)
	}
}

// health adds the panel's own health checks.
func (d *diagnosis) health() {
	var health struct {
		Checks []struct {
			Name    string `json:"name"`
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"checks"`
	}
	// The health checks answer 503 when one fails, which is when they
	// matter most.
	status, body, err := d.m.chat.dispatch(d.ctx, healthTool, nil, false)
	if err != nil || (status != http.StatusOK && status != http.StatusServiceUnavailable) || json.Unmarshal(body, &health) != nil {
		return
	}
	for _, c := range health.Checks {
		f := found("health", FindingOK, "check", c.Name).from("getHealth", "/settings/general")
		if c.Status != "ok" {
			f.Status = FindingProblem
		}
		if c.Message != "" {
			f = f.says("message", "message", c.Message)
		}
		d.add(f)
	}
}

// healthTool reads the panel's health. Anyone may ask whether the panel
// works, so the tools leave it out, and whoever may see the server gets its
// checks.
var healthTool = Tool{Name: "getHealth", Method: http.MethodGet, Path: api.Prefix + "/health"}

func number(m map[string]any, key string) float64 {
	f, _ := m[key].(float64)
	return f
}

func (d *diagnosis) migration() {
	target := d.report.Target
	if target != "" {
		d.titled("migration", target)
	} else {
		d.titled("migrations")
	}
	var lists []Tool
	for _, t := range d.m.chat.tools() {
		if t.Group == "migration" && !t.Mutating && strings.HasPrefix(t.Name, "list") && t.Kind != "" {
			lists = append(lists, t)
		}
	}
	if len(lists) == 0 || !d.on("migration") {
		d.off("migrations", "migration")
		return
	}
	var matched []string
	for _, t := range lists {
		var p page
		if !d.getJSON(t.Name, map[string]any{"limit": 50}, &p) {
			continue
		}
		for _, it := range p.Items {
			id, _ := it["id"].(string)
			name := nameOf(it)
			if target != "" && id != target && !strings.EqualFold(name, target) {
				continue
			}
			matched = append(matched, name)
			link := "/migration/" + id
			d.add(migrationFinding(name, it).from(t.Name, link))
			d.conditionFindings(it, link, t.Name)
		}
	}
	switch {
	case len(matched) == 1 && target != "":
		d.titled("migration", matched[0])
	case len(matched) > 0:
	case target != "":
		d.add(found("lookup", FindingProblem).says("not_found", "target", target).from(lists[0].Name, ""))
	default:
		d.add(found("migrations", FindingSkipped).says("none"))
	}
}

// migrationFinding says where a migration is, or why its last job failed.
func migrationFinding(name string, it map[string]any) Finding {
	st, _ := it["status"].(map[string]any)
	f := found("migration", "", "name", name)
	if failed := firstString(st, "failed"); failed != "" {
		f.Status = FindingProblem
		return f.says("job_failed", "error", failed)
	}
	f = f.phase(it)
	if stage := firstString(st, "stage"); stage != "" && f.Status != FindingProblem {
		f = f.says("stage", "stage", stage)
	}
	return f
}
