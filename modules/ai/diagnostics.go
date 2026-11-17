package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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

// getJSON calls a reading operation and decodes what it answered into
// out, reporting whether it answered 200 with JSON of that shape.
func (d *diagnosis) getJSON(opID string, args map[string]any, out any) bool {
	status, body, ok := d.get(opID, args)
	return ok && status == 200 && json.Unmarshal(body, out) == nil
}

func (d *diagnosis) add(f Finding) { d.report.Findings = append(d.report.Findings, f) }

func (d *diagnosis) skip(name, why string) {
	d.add(Finding{Name: name, Status: FindingSkipped, Detail: why})
}

// lookup says how to find the resource a diagnosis is about.
type lookup struct {
	list, get, prefix string
	// exact are the list's filters that match a field exactly, tried in
	// order before a search.
	exact []string
	// parents tries the domains the target is under too, for a target
	// such as www.example.com whose zone is example.com.
	parents bool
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
// Without a target, it is the only resource of its kind there is. It
// answers with why nothing was chosen otherwise.
func (d *diagnosis) find(l lookup, target string) (map[string]any, string) {
	if strings.HasPrefix(target, l.prefix+"_") {
		var obj map[string]any
		if d.getJSON(l.get, map[string]any{"id": target}, &obj) {
			return obj, ""
		}
		return nil, "Nothing with the ID " + target + " was found that you may see."
	}
	tool, _ := d.m.chat.cat.Tool(d.m.chat.apiDoc(), l.list)
	if target == "" {
		var p page
		if !d.getJSON(l.list, map[string]any{"limit": maxChoices + 1}, &p) {
			return nil, "The list couldn't be read."
		}
		switch len(p.Items) {
		case 0:
			return nil, "There are none you may see."
		case 1:
			return p.Items[0], ""
		}
		return nil, "Say which one to diagnose: " + names(p.Items) + "."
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
				return p.Items[0], ""
			}
		}
	}
	if tool.takes("q") {
		var p page
		if d.getJSON(l.list, map[string]any{"q": target, "limit": maxChoices + 1}, &p) {
			switch len(p.Items) {
			case 0:
			case 1:
				return p.Items[0], ""
			default:
				return nil, target + " matches several: " + names(p.Items) + ". Say which one."
			}
		}
	}
	return nil, "Nothing called " + target + " was found that you may see."
}

// takes reports whether a tool has a parameter.
func (t Tool) takes(name string) bool {
	return slices.ContainsFunc(t.params, func(p toolParam) bool { return p.Name == name })
}

// names lists resources by their names, for a finding.
func names(items []map[string]any) string {
	var out []string
	for i, it := range items {
		if i == maxChoices {
			out = append(out, "and more")
			break
		}
		out = append(out, nameOf(it))
	}
	return strings.Join(out, ", ")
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
		return "problem", counted(problems, "problem", "problems") + " and " + counted(warnings, "warning", "warnings") + " found."
	case warnings > 0:
		return "warning", counted(warnings, "warning", "warnings") + " found, nothing broken."
	case oks > 0:
		return "ok", "Everything checked works."
	}
	return "unknown", "Nothing could be checked."
}

// counted says how many of something there are, as "1 error" or "3 errors".
func counted[N int | int64](n N, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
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
	default:
		f.Status = FindingWarning
	}
	if f.Detail == "" {
		if phase == "" {
			phase = "without a state yet"
		}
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
		switch st {
		case "False":
			f.Status = FindingProblem
		case "Unknown":
			f.Status = FindingWarning
		}
		d.add(f)
	}
}

// checkFindings take what a checking operation answered with: every
// object with a name and a state of its own, such as the panel's health
// checks.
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
	for _, k := range []string{"ok", "passed", "pass", "valid", "match", "matches", "delegated", "propagated", "found", "answers"} {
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
		case "ok", "pass", "passed", "good", "valid", "ready", "healthy", "success", "true", "match":
			return FindingOK, true
		case "warn", "warning", "degraded", "pending", "partial", "unknown":
			return FindingWarning, true
		case "fail", "failed", "failing", "error", "bad", "invalid", "missing", "differs", "problem", "critical", "false":
			return FindingProblem, true
		}
	}
	return "", false
}

var siteLookup = lookup{list: "listWebSites", get: "getWebSite", prefix: "site", exact: []string{"domain", "name"}}

func (d *diagnosis) site(slow bool) {
	site, ok := d.target(siteLookup)
	if !ok {
		return
	}
	id, _ := site["id"].(string)
	link := "/web/sites/" + id
	d.report.Title = "Site " + nameOf(site)
	d.add(phaseFinding("The site's setup", site, link))
	d.conditionFindings(site, link, "getWebSite")
	if st, _ := site["status"].(map[string]any); st["suspended"] == true {
		d.add(Finding{Name: "Suspension", Status: FindingProblem, Detail: "The site is offline because it is suspended.", Evidence: "getWebSite", Link: link})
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
		d.skip("DNS", "The site's DNS couldn't be read.")
		return
	}
	missing := 0
	for _, r := range dns.Records {
		if r.Found {
			continue
		}
		missing++
		detail := fmt.Sprintf("The world doesn't see %s %s %s yet.", r.Name, r.Type, r.Value)
		if r.Error != "" {
			detail = fmt.Sprintf("%s %s couldn't be checked: %s", r.Name, r.Type, r.Error)
		}
		status := FindingProblem
		if r.Purpose == "verification" {
			status = FindingWarning
		}
		d.add(Finding{Name: "DNS " + r.Name + " " + r.Type, Status: status, Detail: detail, Evidence: "getWebSiteDns", Link: link})
	}
	switch {
	case len(dns.Records) == 0:
		d.add(Finding{Name: "DNS", Status: FindingWarning, Detail: "The site has no domain, so it answers at its temporary address only.", Evidence: "getWebSiteDns", Link: link})
	case missing == 0:
		detail := fmt.Sprintf("The world sees all %d records the site's domains need.", len(dns.Records))
		if len(dns.Records) == 1 {
			detail = "The world sees the record the site's domains need."
		}
		d.add(Finding{Name: "DNS", Status: FindingOK, Detail: detail, Evidence: "getWebSiteDns", Link: link})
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
			case l.Access == nil && (l.Level == "error" || strings.Contains(lower, "fatal") || strings.Contains(lower, "error")):
				errorsFound++
				if sample == "" {
					sample = truncate(l.Message, 200)
				}
			}
			if slow && l.Access != nil && l.Access.DurationMs >= slowRequest {
				slowAnswers++
			}
		}
	}
	if !read {
		d.skip("Recent logs", "The site's logs couldn't be read.")
		return
	}
	f := Finding{Name: "Recent logs", Status: FindingOK, Detail: "The newest lines of its logs report no errors.", Evidence: "getWebSiteLogs", Link: link + "/logs"}
	switch n := errorsFound + serverErrors; {
	case n > 20:
		f.Status = FindingProblem
	case n > 0:
		f.Status = FindingWarning
	}
	if f.Status != FindingOK {
		f.Detail = "The newest lines report " + counted(errorsFound, "error", "errors") + " and " + counted(serverErrors, "answer", "answers") + " with a server error."
		if sample != "" {
			f.Detail += " The first: " + sample
		}
	}
	d.add(f)
	if slow {
		s := Finding{Name: "Slow answers", Status: FindingOK, Detail: "No recent answer took 2 seconds or more.", Evidence: "getWebSiteLogs", Link: link + "/logs"}
		if slowAnswers > 0 {
			s.Status, s.Detail = FindingWarning, counted(slowAnswers, "recent answer", "recent answers")+" took 2 seconds or more."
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
		MemoryBytes      int64 `json:"memoryBytes"`
		MemoryLimitBytes int64 `json:"memoryLimitBytes"`
	}
	if !d.getJSON("getWebSiteUsage", map[string]any{"id": id}, &u) {
		d.skip("Processes", "What the site's processes use couldn't be read.")
		return
	}
	if u.Units > 0 {
		f := Finding{Name: "Processes", Status: FindingOK, Detail: fmt.Sprintf("All %d of its units run.", u.Units), Evidence: "getWebSiteUsage", Link: link}
		switch {
		case u.Units == 1 && u.Running < 1:
			f.Status, f.Detail = FindingProblem, "Its unit doesn't run."
		case u.Units == 1:
			f.Detail = "Its unit runs."
		case u.Running < 1:
			f.Status, f.Detail = FindingProblem, "None of its units run."
		case u.Running < u.Units:
			f.Status, f.Detail = FindingProblem, fmt.Sprintf("%d of its %d units run.", u.Running, u.Units)
		}
		d.add(f)
	}
	if slow && u.MemoryLimitBytes > 0 {
		pct := u.MemoryBytes * 100 / u.MemoryLimitBytes
		f := Finding{Name: "Memory", Status: FindingOK, Detail: fmt.Sprintf("Its processes use %d%% of the memory they may.", pct), Evidence: "getWebSiteUsage", Link: link}
		if pct >= 90 {
			f.Status = FindingWarning
			f.Detail += " Near the limit, they slow down and may be stopped."
		}
		d.add(f)
	}
}

// target finds the resource a diagnosis is about, or adds a finding that
// says why it can't.
func (d *diagnosis) target(l lookup) (map[string]any, bool) {
	if _, ok := d.m.chat.cat.Tool(d.m.chat.apiDoc(), l.list); !ok {
		d.skip("Lookup", "The module that keeps these isn't on, or you may not see them.")
		return nil, false
	}
	obj, why := d.find(l, d.report.Target)
	if obj == nil {
		d.add(Finding{Name: "Lookup", Status: FindingProblem, Detail: why, Evidence: l.list})
		return nil, false
	}
	return obj, true
}

var mailLookup = lookup{list: "listMailDomains", get: "getMailDomain", prefix: "maildom", exact: []string{"name"}, parents: true}

func (d *diagnosis) mail() {
	dom, ok := d.target(mailLookup)
	if !ok {
		return
	}
	id, _ := dom["id"].(string)
	d.report.Title = "Mail for " + nameOf(dom)
	link := "/mail/domains/" + id
	d.add(phaseFinding("The mail domain's setup", dom, link))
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
		d.skip("Deliverability", "The deliverability check couldn't run.")
		return
	}
	for _, c := range rep.Checks {
		f := Finding{Name: c.Title, Detail: c.Detail, Evidence: "checkMailDeliverability", Link: link}
		if f.Name == "" {
			f.Name = c.ID
		}
		switch c.State {
		case "pass":
			f.Status = FindingOK
		case "fail":
			f.Status = FindingProblem
		default:
			f.Status = FindingWarning
		}
		d.add(f)
	}
}

var zoneLookup = lookup{list: "listDnsZones", get: "getDnsZone", prefix: "dnszone", exact: []string{"name"}, parents: true}

func (d *diagnosis) dns() {
	zone, ok := d.target(zoneLookup)
	if !ok {
		return
	}
	id, _ := zone["id"].(string)
	name := nameOf(zone)
	d.report.Title = "DNS of " + name
	link := "/dns/zones/" + id
	d.add(phaseFinding("The zone's setup", zone, link))
	d.delegation(id, link)
	args := map[string]any{"id": id}
	if t := strings.ToLower(strings.TrimSuffix(d.report.Target, ".")); strings.HasSuffix(t, "."+name) {
		args["name"] = strings.TrimSuffix(t, "."+name)
	}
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
	if !d.getJSON("checkDnsPropagation", args, &prop) {
		d.skip("Propagation", "The propagation check couldn't run.")
		return
	}
	differs := []string{}
	for _, a := range prop.Answers {
		if a.Status != "match" {
			differs = append(differs, a.Server)
		}
	}
	f := Finding{Name: "Propagation of " + prop.Name + " " + prop.Type, Status: FindingOK, Evidence: "checkDnsPropagation", Link: link,
		Detail: fmt.Sprintf("All %d servers asked answer with what the zone has.", len(prop.Answers))}
	if len(prop.Answers) == 1 {
		f.Detail = "The server asked answers with what the zone has."
	}
	switch {
	case len(prop.Answers) == 0:
		f.Status, f.Detail = FindingWarning, "No server could be asked."
	case len(differs) == len(prop.Answers):
		f.Status, f.Detail = FindingProblem, "None of the servers asked answers with what the zone has: "+strings.Join(differs, ", ")+"."
	case len(differs) > 0:
		f.Status, f.Detail = FindingWarning, "Some servers still answer with something else, as caches do until their TTL runs out: "+strings.Join(differs, ", ")+"."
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
		d.skip("Delegation", "The delegation check couldn't run.")
		return
	}
	f := Finding{Name: "Delegation", Status: FindingOK, Evidence: "checkDnsDelegation", Link: link,
		Detail: "The " + rep.Parent + " zone delegates the zone to its name servers."}
	switch {
	case rep.Error != "":
		f.Status, f.Detail = FindingWarning, "The parent zone couldn't be asked: "+rep.Error
	case !rep.Delegated:
		f.Status, f.Detail = FindingProblem, "The "+rep.Parent+" zone doesn't delegate the zone: set its name servers at the registrar to "+strings.Join(rep.Expected, ", ")+"."
	case !rep.Match:
		f.Status, f.Detail = FindingProblem, "The "+rep.Parent+" zone delegates it to "+strings.Join(rep.Nameservers, ", ")+", not to "+strings.Join(rep.Expected, ", ")+"."
	}
	d.add(f)
	for _, s := range rep.Servers {
		if !s.Answers {
			detail := s.Name + " doesn't answer for the zone."
			if s.Error != "" {
				detail = s.Name + " couldn't be asked: " + s.Error
			}
			d.add(Finding{Name: "Name server " + s.Name, Status: FindingProblem, Detail: detail, Evidence: "checkDnsDelegation", Link: link})
		}
	}
	for _, g := range rep.Glue {
		if !g.Match {
			d.add(Finding{Name: "Glue for " + g.Name, Status: FindingProblem, Detail: "The parent zone's addresses for " + g.Name + " aren't the ones it has here.", Evidence: "checkDnsDelegation", Link: link})
		}
	}
	if rep.DS != nil && rep.DS.Signed && !rep.DS.Match {
		d.add(Finding{Name: "DNSSEC", Status: FindingProblem, Detail: "The zone is signed, but the parent zone has none of its keys' DS records, so resolvers that check DNSSEC fail.", Evidence: "checkDnsDelegation", Link: link})
	}
}

// expiringSoon is how close to its expiry a certificate gets a warning.
const expiringSoon = 14 * 24 * time.Hour

func (d *diagnosis) certificates() {
	d.report.Title = "Certificates"
	target := strings.ToLower(strings.TrimSuffix(d.report.Target, "."))
	if target != "" {
		d.report.Title = "Certificates of " + target
	}
	checked := d.siteCertificates(target)
	checked = d.serviceCertificates(target) || checked
	if !checked {
		d.skip("Certificates", "Neither sites nor the server's own certificates could be read.")
	}
}

// siteCertificates checks that the domains of the sites, or of the one
// the target names, point here and are verified, which the edge needs to
// obtain and renew their certificates.
func (d *diagnosis) siteCertificates(target string) bool {
	if _, ok := d.m.chat.cat.Tool(d.m.chat.apiDoc(), siteLookup.list); !ok {
		return false
	}
	var sites []map[string]any
	if target != "" {
		site, _ := d.find(siteLookup, target)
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
			d.add(Finding{Name: nameOf(site), Status: FindingSkipped, Detail: "It has no domain of its own, so the edge serves it with the panel's certificate.", Evidence: "listWebSites", Link: link})
			continue
		}
		for _, raw := range domains {
			dom, _ := raw.(map[string]any)
			name, _ := dom["name"].(string)
			if target != "" && name != target && !strings.HasSuffix(target, "."+name) && nameOf(site) != target {
				continue
			}
			f := Finding{Name: name, Status: FindingOK, Detail: "It points here and is verified, so the edge obtains and renews its certificate.", Evidence: "listWebSites", Link: link}
			switch {
			case dom["pointing"] != true:
				f.Status, f.Detail = FindingProblem, "It doesn't point at this server, so the edge can't obtain or renew its certificate."
			case dom["verified"] != true:
				f.Status, f.Detail = FindingWarning, "It isn't verified yet, so it has no certificate until it is."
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
		f := Finding{Name: name, Status: FindingOK, Evidence: "listCoreServiceCertificates"}
		expiry, _ := time.Parse(time.RFC3339, firstString(st, "notAfter"))
		errText := firstString(st, "error")
		switch {
		case expiry.IsZero() && errText != "":
			f.Status, f.Detail = FindingProblem, "It couldn't be obtained: "+errText
		case expiry.IsZero():
			f.Status, f.Detail = FindingWarning, "It hasn't been obtained yet."
		case expiry.Before(now):
			f.Status, f.Detail = FindingProblem, "It expired on "+expiry.Format(time.DateOnly)+"."
		case expiry.Before(now.Add(expiringSoon)):
			f.Status, f.Detail = FindingWarning, "It expires on "+expiry.Format(time.DateOnly)+" and hasn't been renewed yet."
			if errText != "" {
				f.Detail += " The last try failed: " + errText
			}
		default:
			f.Detail = "It is valid until " + expiry.Format(time.DateOnly) + "."
		}
		d.add(f)
	}
	return true
}

func (d *diagnosis) disk() {
	d.report.Title = "Disks and pools"
	checked := false
	for _, op := range []struct{ list, link string }{{"listStoragePools", "/storage/pools/"}, {"listStorageDisks", "/storage/disks/"}} {
		var p page
		if !d.getJSON(op.list, map[string]any{"limit": 100}, &p) {
			continue
		}
		checked = true
		for _, it := range p.Items {
			id, _ := it["id"].(string)
			f := phaseFinding(nameOf(it), it, op.link+id)
			f.Evidence = op.list
			st, _ := it["status"].(map[string]any)
			used, size := number(st, "usedBytes"), number(st, "sizeBytes")
			if size > 0 && used > 0 {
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
			if problems, _ := st["problems"].([]any); len(problems) > 0 {
				var text []string
				for _, pr := range problems {
					if s, ok := pr.(string); ok {
						text = append(text, s)
					} else if m, ok := pr.(map[string]any); ok {
						text = append(text, firstString(m, "message", "detail", "title"))
					}
				}
				if f.Status == FindingOK {
					f.Status = FindingWarning
				}
				f.Detail = strings.TrimSpace(f.Detail + " " + strings.Join(text, " "))
			}
			d.add(f)
		}
	}
	if !checked {
		d.skip("Storage", "Storage isn't on, or you may not see its disks.")
	}
	var health struct {
		Checks []struct {
			Name    string `json:"name"`
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"checks"`
	}
	if d.getJSON("getHealth", nil, &health) {
		for _, c := range health.Checks {
			f := Finding{Name: c.Name, Status: FindingOK, Detail: c.Message, Evidence: "getHealth", Link: "/settings/general"}
			if c.Status != "ok" {
				f.Status = FindingProblem
			}
			d.add(f)
		}
	}
}

func number(m map[string]any, key string) float64 {
	f, _ := m[key].(float64)
	return f
}

func (d *diagnosis) migration() {
	d.report.Title = "Migration"
	var lists []Tool
	for _, t := range d.m.chat.cat.Tools(d.m.chat.apiDoc()) {
		if t.Group == "migration" && !t.Mutating && strings.HasPrefix(t.Name, "list") && t.Kind != "" {
			lists = append(lists, t)
		}
	}
	if len(lists) == 0 {
		d.skip("Migration", "Migration isn't on, so there is nothing to check.")
		return
	}
	target := d.report.Target
	found := 0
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
			found++
			link := "/migration/" + id
			f := phaseFinding(name, it, link)
			f.Evidence = t.Name
			st, _ := it["status"].(map[string]any)
			if failed := firstString(st, "failed"); failed != "" {
				f.Status, f.Detail = FindingProblem, "Its last job failed: "+failed
			} else if stage := firstString(st, "stage"); stage != "" && f.Status != FindingProblem {
				f.Detail = strings.TrimSpace(f.Detail + " It is at the " + strings.ReplaceAll(stage, "_", " ") + " stage.")
			}
			d.add(f)
			d.conditionFindings(it, link, t.Name)
		}
	}
	if found == 0 {
		if target != "" {
			d.add(Finding{Name: "Lookup", Status: FindingProblem, Detail: "No migration called " + target + " was found that you may see.", Evidence: lists[0].Name})
			return
		}
		d.skip("Migration", "There are no migrations.")
	}
}
