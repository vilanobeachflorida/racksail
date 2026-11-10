package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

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
	ID       string    `json:"id" doc:"The report's ID"`
	Check    string    `json:"check" enum:"site-down,site-slow,mail-delivery,dns,certificates,disk,migration" doc:"What was diagnosed"`
	Title    string    `json:"title" doc:"What the report is about"`
	Target   string    `json:"target,omitempty" doc:"The site, domain or mail domain diagnosed"`
	Status   string    `json:"status" enum:"ok,warning,problem,unknown" doc:"The worst of what it found"`
	Summary  string    `json:"summary" doc:"What it found, in a sentence"`
	Findings []Finding `json:"findings" doc:"What each check found"`
	Ran      time.Time `json:"ran" doc:"When it ran"`
}

// Finding is what one check of a diagnosis found.
type Finding struct {
	Name   string `json:"name" doc:"What was checked"`
	Status string `json:"status" enum:"ok,warning,problem,skipped" doc:"How it went"`
	Detail string `json:"detail,omitempty" doc:"What was found"`
	// Evidence is the operation whose answer the finding comes from, and
	// Link the panel page that shows it.
	Evidence string `json:"evidence,omitempty" doc:"The API operation the finding comes from"`
	Link     string `json:"link,omitempty" doc:"The panel page that shows it"`
}

// Finding states.
const (
	FindingOK      = "ok"
	FindingWarning = "warning"
	FindingProblem = "problem"
	FindingSkipped = "skipped"
)

// diagnosis runs the checks of one report.
type diagnosis struct {
	m      *Module
	ctx    context.Context
	report *Report
}

// get calls a reading operation of the API as whoever asked.
func (d *diagnosis) get(opID string, args map[string]any) (int, []byte, bool) {
	tool, ok := d.m.chat.cat.Tool(d.m.chat.apiDoc(), opID)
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

func (d *diagnosis) add(f Finding) { d.report.Findings = append(d.report.Findings, f) }

func (d *diagnosis) skip(name, why string) {
	d.add(Finding{Name: name, Status: FindingSkipped, Detail: why})
}

// find looks up one resource by ID, or by what a search for the target
// finds first.
func (d *diagnosis) find(listOp, getOp, prefix, target string) (map[string]any, bool) {
	if strings.HasPrefix(target, prefix+"_") {
		if status, body, ok := d.get(getOp, map[string]any{"id": target}); ok && status == 200 {
			var obj map[string]any
			if json.Unmarshal(body, &obj) == nil {
				return obj, true
			}
		}
		return nil, false
	}
	args := map[string]any{"limit": 1}
	if target != "" {
		args["search"] = target
	}
	status, body, ok := d.get(listOp, args)
	if !ok || status != 200 {
		return nil, false
	}
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if json.Unmarshal(body, &page) != nil || len(page.Items) == 0 {
		return nil, false
	}
	return page.Items[0], true
}

// diagnose runs a diagnosis.
func (m *Module) diagnose(ctx context.Context, svc *modules.Services, check, target string) (*Report, error) {
	known := false
	for _, c := range diagnoses {
		known = known || c == check
	}
	if !known {
		return nil, ErrDiagnosisUnknown.New("check", check)
	}
	rep := &Report{ID: "diag_" + randomHex(8), Check: check, Target: target, Ran: m.clock(), Findings: []Finding{}}
	d := &diagnosis{m: m, ctx: ctx, report: rep}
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
	rep.Status, rep.Summary = summarize(rep.Findings)
	if rep.Title == "" {
		rep.Title = check
	}
	return rep, nil
}

// summarize finds a report's status and says what it found.
func summarize(fs []Finding) (string, string) {
	problems, warnings, oks := 0, 0, 0
	for _, f := range fs {
		switch f.Status {
		case FindingProblem:
			problems++
		case FindingWarning:
			warnings++
		case FindingOK:
			oks++
		}
	}
	switch {
	case problems > 0:
		return "problem", fmt.Sprintf("%d problems and %d warnings found.", problems, warnings)
	case warnings > 0:
		return "warning", fmt.Sprintf("%d warnings found, nothing broken.", warnings)
	case oks > 0:
		return "ok", "Everything checked works."
	}
	return "unknown", "Nothing could be checked."
}

// phaseFinding says how a resource's reconcile went.
func phaseFinding(name string, obj map[string]any, link string) Finding {
	status, _ := obj["status"].(map[string]any)
	phase, _ := status["phase"].(string)
	msg, _ := status["message"].(string)
	f := Finding{Name: name, Detail: msg, Link: link}
	switch store.Phase(phase) {
	case store.PhaseReady:
		f.Status = FindingOK
	case store.PhaseFailed:
		f.Status = FindingProblem
	case store.PhaseDegraded, store.PhaseApplying, store.PhasePending:
		f.Status = FindingWarning
	default:
		f.Status = FindingWarning
	}
	if f.Detail == "" {
		f.Detail = "The panel finds it " + phase + "."
	}
	return f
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
		f := Finding{Name: typ, Detail: msg, Evidence: evidence, Link: link, Status: FindingOK}
		if st == "False" {
			f.Status = FindingProblem
		} else if st == "Unknown" {
			f.Status = FindingWarning
		}
		d.add(f)
	}
}

// checkFindings take what a checking operation answered with: every
// object with a name and a state of its own, such as a deliverability
// check's SPF and DKIM.
func (d *diagnosis) checkFindings(body []byte, evidence, link string) int {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return 0
	}
	n := 0
	var walk func(any, int)
	walk = func(v any, depth int) {
		if depth > 5 || n >= 40 {
			return
		}
		switch t := v.(type) {
		case map[string]any:
			name := firstString(t, "name", "title", "check", "record", "nameserver", "server")
			state, known := stateOf(t)
			if name != "" && known {
				detail := firstString(t, "message", "detail", "reason", "error", "value", "found")
				d.add(Finding{Name: name, Status: state, Detail: detail, Evidence: evidence, Link: link})
				n++
				return
			}
			for _, val := range t {
				walk(val, depth+1)
			}
		case []any:
			for _, val := range t {
				walk(val, depth+1)
			}
		}
	}
	walk(v, 0)
	return n
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// stateOf reads how a check went from the fields checks answer with.
func stateOf(m map[string]any) (string, bool) {
	for _, k := range []string{"ok", "passed", "pass", "valid", "matches", "delegated", "propagated"} {
		if b, ok := m[k].(bool); ok {
			if b {
				return FindingOK, true
			}
			return FindingProblem, true
		}
	}
	for _, k := range []string{"status", "state", "result", "level"} {
		s, ok := m[k].(string)
		if !ok {
			continue
		}
		switch strings.ToLower(s) {
		case "ok", "pass", "passed", "good", "valid", "ready", "healthy", "success", "true":
			return FindingOK, true
		case "warn", "warning", "degraded", "pending", "partial", "unknown":
			return FindingWarning, true
		case "fail", "failed", "error", "bad", "invalid", "missing", "problem", "critical", "false":
			return FindingProblem, true
		}
	}
	return "", false
}

func (d *diagnosis) site(slow bool) {
	site, ok := d.m.chatFind(d, "listWebSites", "getWebSite", "site")
	if !ok {
		return
	}
	id, _ := site["id"].(string)
	spec, _ := site["spec"].(map[string]any)
	name := firstString(spec, "name", "domain", "primaryDomain")
	if name == "" {
		name = id
	}
	link := "/web/sites/" + id
	d.report.Title = "Site " + name
	d.add(phaseFinding("The site's setup", site, link))
	d.conditionFindings(site, link, "getWebSite")
	if status, body, ok := d.get("getWebSiteDns", map[string]any{"id": id}); ok && status == 200 {
		if d.checkFindings(body, "getWebSiteDns", link) == 0 {
			d.add(Finding{Name: "DNS", Status: FindingOK, Detail: "The panel found the site's DNS records.", Evidence: "getWebSiteDns", Link: link})
		}
	} else {
		d.skip("DNS", "The site's DNS couldn't be read.")
	}
	errorsFound := 0
	for _, source := range []string{"app", "php", "access"} {
		status, body, ok := d.get("getWebSiteLogs", map[string]any{"id": id, "source": source, "lines": 200})
		if !ok || status != 200 {
			continue
		}
		lower := strings.ToLower(string(body))
		n := strings.Count(lower, "error") + strings.Count(lower, "fatal") + strings.Count(lower, "\" 50")
		if slow {
			n += strings.Count(lower, "timeout") + strings.Count(lower, "slow")
		}
		errorsFound += n
	}
	switch {
	case errorsFound > 20:
		d.add(Finding{Name: "Recent logs", Status: FindingProblem, Detail: fmt.Sprintf("%d lines of the last logs report errors or timeouts.", errorsFound), Evidence: "getWebSiteLogs", Link: link + "/logs"})
	case errorsFound > 0:
		d.add(Finding{Name: "Recent logs", Status: FindingWarning, Detail: fmt.Sprintf("%d lines of the last logs report errors or timeouts.", errorsFound), Evidence: "getWebSiteLogs", Link: link + "/logs"})
	default:
		d.add(Finding{Name: "Recent logs", Status: FindingOK, Detail: "The last lines of its logs report no errors.", Evidence: "getWebSiteLogs", Link: link + "/logs"})
	}
	if slow {
		if status, body, ok := d.get("getWebSiteUsage", map[string]any{"id": id}); ok && status == 200 {
			if d.checkFindings(body, "getWebSiteUsage", link) == 0 {
				d.add(Finding{Name: "Resource usage", Status: FindingOK, Detail: summarizeJSON(body), Evidence: "getWebSiteUsage", Link: link})
			}
		}
	}
}

// chatFind finds the target of a diagnosis, or says it couldn't.
func (m *Module) chatFind(d *diagnosis, listOp, getOp, prefix string) (map[string]any, bool) {
	if _, ok := m.chat.cat.Tool(m.chat.apiDoc(), listOp); !ok {
		d.skip("Lookup", "The module that keeps these isn't on, or you may not see them.")
		return nil, false
	}
	obj, ok := d.find(listOp, getOp, prefix, d.report.Target)
	if !ok {
		d.add(Finding{Name: "Lookup", Status: FindingProblem, Detail: "Nothing called " + d.report.Target + " was found that you may see.", Evidence: listOp})
		return nil, false
	}
	return obj, true
}

func (d *diagnosis) mail() {
	dom, ok := d.m.chatFind(d, "listMailDomains", "getMailDomain", "maildom")
	if !ok {
		return
	}
	id, _ := dom["id"].(string)
	spec, _ := dom["spec"].(map[string]any)
	d.report.Title = "Mail for " + firstString(spec, "name", "domain")
	link := "/mail/domains/" + id
	d.add(phaseFinding("The mail domain's setup", dom, link))
	if status, body, ok := d.get("checkMailDeliverability", map[string]any{"id": id}); ok && status == 200 {
		if d.checkFindings(body, "checkMailDeliverability", link) == 0 {
			d.add(Finding{Name: "Deliverability", Status: FindingWarning, Detail: summarizeJSON(body), Evidence: "checkMailDeliverability", Link: link})
		}
	} else {
		d.skip("Deliverability", "The deliverability check couldn't run.")
	}
}

func (d *diagnosis) dns() {
	zone, ok := d.m.chatFind(d, "listDnsZones", "getDnsZone", "dnszone")
	if !ok {
		return
	}
	id, _ := zone["id"].(string)
	spec, _ := zone["spec"].(map[string]any)
	d.report.Title = "DNS of " + firstString(spec, "name", "domain")
	link := "/dns/zones/" + id
	d.add(phaseFinding("The zone's setup", zone, link))
	for _, op := range []string{"checkDnsDelegation", "checkDnsPropagation"} {
		if status, body, ok := d.get(op, map[string]any{"id": id}); ok && status == 200 {
			if d.checkFindings(body, op, link) == 0 {
				d.add(Finding{Name: op, Status: FindingOK, Detail: summarizeJSON(body), Evidence: op, Link: link})
			}
		} else {
			d.skip(op, "The check couldn't run.")
		}
	}
}

func (d *diagnosis) certificates() {
	d.report.Title = "Certificates"
	status, body, ok := d.get("listWebSites", map[string]any{"limit": 200})
	if !ok || status != 200 {
		d.skip("Sites' certificates", "Sites aren't on, or you may not see them.")
		return
	}
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if json.Unmarshal(body, &page) != nil {
		return
	}
	soon := d.m.clock().Add(14 * 24 * time.Hour)
	for _, site := range page.Items {
		id, _ := site["id"].(string)
		spec, _ := site["spec"].(map[string]any)
		st, _ := site["status"].(map[string]any)
		name := firstString(spec, "name", "domain")
		f := Finding{Name: name, Status: FindingOK, Detail: "Its certificate is in order.", Evidence: "listWebSites", Link: "/web/sites/" + id}
		expiry := findTime(st, "notAfter", "expires", "certificateExpires", "expiresAt")
		switch {
		case expiry.IsZero():
			if c, ok := conditionOf(st, "Certificate"); ok && c != "True" {
				f.Status, f.Detail = FindingProblem, "Its certificate isn't issued."
			} else if !ok {
				f.Status, f.Detail = FindingSkipped, "The panel says nothing of its certificate."
			}
		case expiry.Before(d.m.clock()):
			f.Status, f.Detail = FindingProblem, "Its certificate expired on "+expiry.Format(time.DateOnly)+"."
		case expiry.Before(soon):
			f.Status, f.Detail = FindingWarning, "Its certificate expires on "+expiry.Format(time.DateOnly)+" and hasn't been renewed yet."
		default:
			f.Detail = "Its certificate is valid until " + expiry.Format(time.DateOnly) + "."
		}
		d.add(f)
	}
}

// findTime looks for a time in a status, at any depth.
func findTime(v any, keys ...string) time.Time {
	switch t := v.(type) {
	case map[string]any:
		for _, k := range keys {
			if s, ok := t[k].(string); ok {
				if tm, err := time.Parse(time.RFC3339, s); err == nil {
					return tm
				}
			}
		}
		for _, val := range t {
			if tm := findTime(val, keys...); !tm.IsZero() {
				return tm
			}
		}
	case []any:
		for _, val := range t {
			if tm := findTime(val, keys...); !tm.IsZero() {
				return tm
			}
		}
	}
	return time.Time{}
}

func conditionOf(st map[string]any, typ string) (string, bool) {
	conds, _ := st["conditions"].([]any)
	for _, c := range conds {
		cm, _ := c.(map[string]any)
		if t, _ := cm["type"].(string); strings.EqualFold(t, typ) {
			s, _ := cm["status"].(string)
			return s, true
		}
	}
	return "", false
}

func (d *diagnosis) disk() {
	d.report.Title = "Disks and pools"
	checked := false
	for _, op := range []struct{ list, prefix, link string }{{"listStoragePools", "pool", "/storage/pools/"}, {"listStorageDisks", "disk", "/storage/disks/"}} {
		status, body, ok := d.get(op.list, map[string]any{"limit": 100})
		if !ok || status != 200 {
			continue
		}
		checked = true
		var page struct {
			Items []map[string]any `json:"items"`
		}
		if json.Unmarshal(body, &page) != nil {
			continue
		}
		for _, it := range page.Items {
			id, _ := it["id"].(string)
			spec, _ := it["spec"].(map[string]any)
			name := firstString(spec, "name", "label", "device")
			if name == "" {
				name = id
			}
			f := phaseFinding(name, it, op.link+id)
			f.Evidence = op.list
			st, _ := it["status"].(map[string]any)
			used, size := number(st, "usedBytes"), number(st, "sizeBytes")
			if size > 0 {
				pct := used * 100 / size
				switch {
				case pct >= 95:
					f.Status, f.Detail = FindingProblem, fmt.Sprintf("It is %.0f%% full.", pct)
				case pct >= 85 && f.Status == FindingOK:
					f.Status, f.Detail = FindingWarning, fmt.Sprintf("It is %.0f%% full.", pct)
				case f.Status == FindingOK:
					f.Detail = fmt.Sprintf("It is %.0f%% full.", pct)
				}
			}
			d.add(f)
		}
	}
	if !checked {
		d.skip("Storage", "Storage isn't on, or you may not see its disks.")
	}
	if status, body, ok := d.get("getHealth", nil); ok && status == 200 {
		d.checkFindings(body, "getHealth", "/settings/general")
	}
}

func number(m map[string]any, key string) float64 {
	f, _ := m[key].(float64)
	return f
}

func (d *diagnosis) migration() {
	d.report.Title = "Migration"
	tools := d.m.chat.cat.Tools(d.m.chat.apiDoc())
	var lists []Tool
	for _, t := range tools {
		if t.Group == "migration" && !t.Mutating && strings.HasPrefix(t.Name, "list") {
			lists = append(lists, t)
		}
	}
	if len(lists) == 0 {
		d.skip("Migration", "Migration isn't on, so there is nothing to check.")
		return
	}
	for _, t := range lists {
		status, body, ok := d.get(t.Name, map[string]any{"limit": 50})
		if !ok || status != 200 {
			continue
		}
		var page struct {
			Items []map[string]any `json:"items"`
		}
		if json.Unmarshal(body, &page) != nil {
			continue
		}
		for _, it := range page.Items {
			id, _ := it["id"].(string)
			spec, _ := it["spec"].(map[string]any)
			name := firstString(spec, "name", "source", "host")
			if name == "" {
				name = id
			}
			f := phaseFinding(name, it, "/migration")
			f.Evidence = t.Name
			d.add(f)
			d.conditionFindings(it, "/migration", t.Name)
		}
	}
}

// summarizeJSON is a short account of an answer, for a finding.
func summarizeJSON(body []byte) string {
	s := strings.Join(strings.Fields(string(body)), " ")
	return truncate(s, 300)
}
