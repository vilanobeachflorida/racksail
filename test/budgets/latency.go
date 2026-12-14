package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	pathpkg "path"
	"slices"
	"strings"
	"time"
)

// operation is an entry of the operations catalog, GET /api/v1/operations.
type operation struct {
	ID        string `json:"id"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Operation string `json:"operation"`
	Stream    bool   `json:"stream"`
}

// covered says whether the latency budget covers an operation: every list
// and get in the catalog, the kinds' histories among them. Streams never
// end, and the other reads aren't lists or gets: checks that ask the
// network, exports, downloads and terminals.
func covered(op operation) bool {
	if op.Method != http.MethodGet || op.Stream {
		return false
	}
	switch op.Operation {
	case "list", "get", "history":
		return true
	}
	return strings.HasPrefix(op.ID, "list") || strings.HasPrefix(op.ID, "get")
}

// outside says whether an operation is a read the budget leaves out.
func outside(op operation) bool {
	return op.Method == http.MethodGet && !op.Stream && !covered(op)
}

// beyond are the lists and gets that ask beyond the server whenever they
// answer, as the catalog describes them, so their time is the network's.
// The latency round leaves them out rather than send the network requests.
var beyond = map[string]string{
	"getWebSiteDns":        "it asks outside name servers",
	"getHomePublicAddress": "it asks an address echo service on the internet",
	"getCatalogItem":       "it fetches the item from its catalog",
	"getCatalogItemIcon":   "it fetches the item's icon from its catalog",
	"getMarketplaceItem":   "it fetches the item and its catalog's signed index",
}

// scraped are the gets that programs read rather than screens. The budget
// is a screen's, so the latency round leaves them out.
var scraped = map[string]string{
	"getMonitoringPrometheus": "a Prometheus server scrapes it; no screen reads it",
}

// kindRead says whether an operation reads one resource of a kind: its get
// or its history, which must be timed whenever the kind has resources.
func kindRead(op operation) bool {
	return op.Kind != "" && (op.Operation == "get" || op.Operation == "history")
}

// Timing is how long one operation took to answer, over every time it was
// called.
type Timing struct {
	ID      string        `json:"id"`
	Path    string        `json:"path"`
	Samples int           `json:"samples"`
	P50     time.Duration `json:"p50"`
	P95     time.Duration `json:"p95"`
	Max     time.Duration `json:"max"`
	// First is the 95th percentile the first time the operation was timed,
	// when that was over the budget and it was timed again; the rest is the
	// second time's.
	First time.Duration `json:"first,omitempty"`
}

func timingOf(op operation, took []time.Duration) Timing {
	sorted := slices.Clone(took)
	slices.Sort(sorted)
	return Timing{
		ID: op.ID, Path: op.Path, Samples: len(sorted),
		P50: percentile(sorted, 50), P95: percentile(sorted, 95), Max: sorted[len(sorted)-1],
	}
}

// percentile is the nearest-rank percentile of sorted durations.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

// Why a list or get wasn't timed.
const (
	// It asks beyond the server, as beyond says.
	whyBeyond = "beyond"
	// Programs read it rather than screens, as scraped says.
	whyScraped = "scraped"
	// Its module is off, so the scenario has nothing of it to read.
	whyOff = "off"
	// The kind is one the data leaves empty, as unfilled says.
	whyExcused = "excused"
	// The list its parameter comes from is empty.
	whyEmpty = "empty"
	// No list gives its parameter, or it needs query parameters.
	whyUnresolved = "unresolved"
	// It answered with an error: a kind's read called with what its list
	// gave, or any read with a server error.
	whyAnswered = "answered"
	// Its kind's module is on and the kind isn't excused, yet it had
	// nothing to get.
	whyMissing = "missing"
)

// Untimed is a list or get that wasn't timed, and why.
type Untimed struct {
	ID     string `json:"id"`
	Kind   string `json:"kind,omitempty"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// Missed says the read should have been timed: a kind's get or history
// that had nothing to get though its module is on, or that answered with
// an error, and any read that failed with a server error.
func (u Untimed) Missed() bool { return u.Reason == whyMissing || u.Reason == whyAnswered }

// LatencyResult is the latency round of a scenario.
type LatencyResult struct {
	Operations []Timing `json:"operations"`
	Slowest    Timing   `json:"slowest"`
	// Untimed are the reads the budget covers that weren't timed, with
	// why; Outside, the reads that aren't lists or gets.
	Untimed []Untimed `json:"untimed,omitempty"`
	Outside []string  `json:"outside,omitempty"`
}

// Over lists the operations over the budget, slowest first.
func (l LatencyResult) Over(budget time.Duration) []Timing {
	var over []Timing
	for _, t := range l.Operations {
		if t.P95 >= budget {
			over = append(over, t)
		}
	}
	slices.SortFunc(over, func(a, b Timing) int { return cmp.Compare(b.P95, a.P95) })
	return over
}

// TimedAgain lists the operations timed a second time, after they were
// over the budget the first.
func (l LatencyResult) TimedAgain() []Timing {
	var again []Timing
	for _, t := range l.Operations {
		if t.First > 0 {
			again = append(again, t)
		}
	}
	return again
}

// Missed lists the reads that should have been timed and weren't.
func (l LatencyResult) Missed() []Untimed {
	var missed []Untimed
	for _, u := range l.Untimed {
		if u.Missed() {
			missed = append(missed, u)
		}
	}
	return missed
}

// untimed lists the untimed reads of one reason.
func (l LatencyResult) untimed(reason string) []Untimed {
	var out []Untimed
	for _, u := range l.Untimed {
		if u.Reason == reason {
			out = append(out, u)
		}
	}
	return out
}

// samplesPerRead is how many resources each get is timed on, and how many
// values a read's parameters take, each the number of times a list is
// called.
const samplesPerRead = 3

// kindInfo is what the latency round needs of a kind.
type kindInfo struct {
	Name   string `json:"name"`
	Module string `json:"module"`
	Path   string `json:"path"`
}

// measureLatency times every read the budget covers, one request at a
// time, after two that warm it up. A read with path parameters is timed on
// values the panel's own lists give: a kind's get on the first resources
// the list on the same path answered with. A read over the budget is timed
// again once the rest are, and the second time counts.
func measureLatency(ctx context.Context, p *panel, requests int) (LatencyResult, error) {
	var catalog struct {
		Operations []operation `json:"operations"`
	}
	if err := p.getJSON(ctx, "/api/v1/operations", &catalog); err != nil {
		return LatencyResult{}, err
	}
	var kinds struct {
		Kinds []kindInfo `json:"kinds"`
	}
	if err := p.getJSON(ctx, "/api/v1/kinds", &kinds); err != nil {
		return LatencyResult{}, err
	}
	modules, err := p.modules(ctx)
	if err != nil {
		return LatencyResult{}, err
	}
	m := newMeasurer(p, kinds.Kinds, modules, requests)
	for _, op := range catalog.Operations {
		switch {
		case outside(op):
			m.result.Outside = append(m.result.Outside, op.ID)
		case covered(op) && beyond[op.ID] != "":
			m.result.Untimed = append(m.result.Untimed, Untimed{ID: op.ID, Kind: op.Kind, Reason: whyBeyond, Detail: beyond[op.ID]})
		case covered(op) && scraped[op.ID] != "":
			m.result.Untimed = append(m.result.Untimed, Untimed{ID: op.ID, Kind: op.Kind, Reason: whyScraped, Detail: scraped[op.ID]})
		case covered(op):
			if err := m.measure(ctx, op); err != nil {
				return m.result, fmt.Errorf("%s: %w", op.ID, err)
			}
		}
	}
	if err := m.timeAgain(ctx, latencyBudget); err != nil {
		return m.result, err
	}
	result := m.result
	for _, t := range result.Operations {
		if t.P95 > result.Slowest.P95 || result.Slowest.ID == "" {
			result.Slowest = t
		}
	}
	log.Printf("  timed %d operations, %d times on each path; the slowest at the 95th percentile, %s, took %s; %d timed again, %d not timed, %d missed",
		len(result.Operations), requests, result.Slowest.ID, millis(result.Slowest.P95), len(result.TimedAgain()), len(result.Untimed), len(result.Missed()))
	return result, nil
}

// measurer times the reads of one scenario.
type measurer struct {
	p     *panel
	kinds map[string]kindInfo
	// modules are every module's ID, and on those that are on.
	modules, on map[string]bool
	requests    int
	lists       map[string]listAnswer
	// timed are the paths each read was timed on, by its operation's ID.
	timed map[string][]string
	// addOnKinds are the values of {name} in addOnKindsPath.
	addOnKinds []value
	result     LatencyResult
}

// addOnKindsPath is where the resources of the kinds add-ons add are read.
// The panel answers there for those kinds alone, the ones whose own path
// it is, and tells of every other kind that its resources are elsewhere.
const addOnKindsPath = "/api/v1/kinds/{name}/resources"

func newMeasurer(p *panel, kinds []kindInfo, modules []moduleState, requests int) *measurer {
	m := &measurer{p: p, kinds: map[string]kindInfo{}, modules: map[string]bool{}, on: onSet(modules), requests: requests, lists: map[string]listAnswer{}, timed: map[string][]string{}}
	for _, mod := range modules {
		m.modules[mod.Manifest.ID] = true
	}
	for _, k := range kinds {
		m.kinds[k.Name] = k
		if k.Path == strings.Replace(addOnKindsPath, "{name}", url.PathEscape(k.Name), 1) && len(m.addOnKinds) < samplesPerRead {
			m.addOnKinds = append(m.addOnKinds, value{k.Name, map[string]any{"name": k.Name}})
		}
	}
	return m
}

// offModule says whether a module a read belongs to is off, and which:
// the module whose ID starts its path after the API's prefix, as a
// module's own operations' paths do, or its kind's, since a module's
// operations may be about a kind of the core's. The core is always on, and
// a kind the panel doesn't list is of a module that is off.
func (m *measurer) offModule(op operation) (string, bool) {
	isOff := func(module string) bool { return module != "" && module != "core" && !m.on[module] }
	if first, _, _ := strings.Cut(strings.TrimPrefix(op.Path, "/api/v1/"), "/"); m.modules[first] && isOff(first) {
		return first, true
	}
	if op.Kind == "" {
		return "", false
	}
	k, ok := m.kinds[op.Kind]
	if !ok {
		return "", true
	}
	return k.Module, isOff(k.Module)
}

// nobodyAsks says whether a kind is one the data can't fill without other
// modules, with every one of them off.
func (m *measurer) nobodyAsks(kind string) bool {
	need, ok := needsModules[kind]
	return ok && !slices.ContainsFunc(need.modules, func(module string) bool { return m.on[module] })
}

// measure times one read, or says why it can't be timed.
func (m *measurer) measure(ctx context.Context, op operation) error {
	untimed := func(reason, detail string) {
		m.result.Untimed = append(m.result.Untimed, Untimed{ID: op.ID, Kind: op.Kind, Reason: reason, Detail: detail})
	}
	if module, off := m.offModule(op); off {
		detail := "its module is off"
		if module != "" {
			detail = "the " + module + " module is off"
		}
		untimed(whyOff, detail)
		return nil
	}
	paths, why, err := m.resolve(ctx, op, op.Path, nil, samplesPerRead)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		switch {
		case kindRead(op) && unfilled[op.Kind] != "":
			untimed(whyExcused, unfilled[op.Kind])
		case kindRead(op) && m.nobodyAsks(op.Kind):
			need, off := needsModules[op.Kind], "they are off"
			if len(need.modules) == 1 {
				off = "it is off"
			}
			untimed(whyExcused, need.why+", and "+off)
		case kindRead(op):
			untimed(whyMissing, "it had nothing to get, though its module is on")
		case strings.HasPrefix(why, nothingToRead):
			untimed(whyEmpty, strings.TrimPrefix(why, nothingToRead))
		default:
			untimed(whyUnresolved, why)
		}
		return nil
	}
	var took []time.Duration
	var timed []string
	for _, path := range paths {
		path, err := m.queried(ctx, op, path)
		if err != nil {
			return err
		}
		timed = append(timed, path)
		t, status, err := timeRequests(ctx, m.p, path, m.requests)
		if err != nil {
			return err
		}
		// The health check answers 503, with its report, when a check
		// fails.
		if status != http.StatusOK && !(op.ID == "getHealth" && status == http.StatusServiceUnavailable) {
			// A kind's resources come from its own list, so any error is the
			// read's; other reads may need what the data doesn't give them.
			reason := whyAnswered
			if !kindRead(op) && status < 500 {
				reason = whyUnresolved
			}
			detail := fmt.Sprintf("%d for %s", status, path)
			if code := errorCode(ctx, m.p, path); code != "" {
				detail = fmt.Sprintf("%d, %s, for %s", status, code, path)
			}
			untimed(reason, detail)
			return nil
		}
		took = append(took, t...)
	}
	m.result.Operations = append(m.result.Operations, timingOf(op, took))
	m.timed[op.ID] = timed
	return nil
}

// timeAgain times each read that was over the budget once more, on the
// paths it was timed on, and keeps the second time: a runner busy with
// something else for a moment slows every request a read sends while it
// is, and a read that is slow is slow both times. A read that answers
// otherwise the second time keeps the first.
func (m *measurer) timeAgain(ctx context.Context, budget time.Duration) error {
	for i, t := range m.result.Operations {
		if t.P95 < budget {
			continue
		}
		var took []time.Duration
		for _, path := range m.timed[t.ID] {
			again, _, err := timeRequests(ctx, m.p, path, m.requests)
			if err != nil {
				return fmt.Errorf("%s: %w", t.ID, err)
			}
			if len(again) == 0 {
				took = nil
				break
			}
			took = append(took, again...)
		}
		if len(took) == 0 {
			continue
		}
		second := timingOf(operation{ID: t.ID, Path: t.Path}, took)
		second.First = t.P95
		m.result.Operations[i] = second
	}
	return nil
}

// resolve fills in the path's parameters from left to right, each with
// values from the list at the path before it, and returns up to n paths
// to time. When the panel has no list there, the value comes from the item
// that gave the parameter before, or from the list a parameter of its name
// stands for. Without paths, why says what is missing.
func (m *measurer) resolve(ctx context.Context, op operation, path string, from map[string]any, n int) (paths []string, why string, err error) {
	start := strings.Index(path, "{")
	if start < 0 {
		return []string{path}, "", nil
	}
	end := strings.Index(path[start:], "}") + start
	param, prefix, rest := path[start+1:end], strings.TrimSuffix(path[:start], "/"), path[end+1:]
	values, why, err := m.values(ctx, op, prefix, param, from)
	if err != nil || len(values) == 0 {
		return nil, why, err
	}
	for _, v := range values {
		more, w, err := m.resolve(ctx, op, prefix+"/"+url.PathEscape(v.value)+rest, v.item, n-len(paths))
		if err != nil {
			return nil, "", err
		}
		if len(more) == 0 && why == "" {
			why = w
		}
		paths = append(paths, more...)
		if len(paths) >= n {
			break
		}
	}
	if len(paths) > 0 {
		why = ""
	}
	return paths, why, nil
}

// sources are the lists parameters take their values from where neither
// the path nor the operation's kind says: what performance is measured of
// is a site, an account is found by its ID among other references, and
// who may use an app is asked of an app behind sign-in.
var sources = map[string]string{
	"/api/v1/performance/targets/{id}":            "/api/v1/web/sites",
	"/api/v1/hosting/provisioning/accounts/{ref}": "/api/v1/core/accounts",
	"/api/v1/home/access/{resource}":              "/api/v1/home/sso-apps",
}

// queried adds the query parameters a read answers that it needs, with
// values the panel's lists give, as path parameters get theirs.
func (m *measurer) queried(ctx context.Context, op operation, path string) (string, error) {
	status, body, err := m.p.call(ctx, http.MethodGet, path, nil)
	if err != nil || status != http.StatusUnprocessableEntity {
		return path, err
	}
	var answer struct {
		Errors []struct {
			Location string `json:"location"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return path, nil
	}
	query := url.Values{}
	for _, e := range answer.Errors {
		name, ok := strings.CutPrefix(e.Location, "query.")
		if !ok {
			return path, nil
		}
		values, _, err := m.values(ctx, op, path, name, nil)
		if err != nil || len(values) == 0 {
			return path, err
		}
		query.Set(name, values[0].value)
	}
	if len(query) == 0 {
		return path, nil
	}
	return path + "?" + query.Encode(), nil
}

// nothingToRead starts why a read wasn't timed when the list its parameter
// comes from is empty.
const nothingToRead = "nothing to read: "

// value is a parameter's value and the list item it came from.
type value struct {
	value string
	item  map[string]any
}

// values are the values a parameter takes: from the list at the path
// before it, or failing that from the field of its name in the item the
// previous parameter came from, or from the list its kind or its name
// stands for. The kind whose resources addOnKindsPath reads is an
// add-on's.
func (m *measurer) values(ctx context.Context, op operation, prefix, param string, from map[string]any) ([]value, string, error) {
	type source struct {
		path string
		// named takes only a field named like the parameter.
		named bool
	}
	if param == "name" && strings.HasPrefix(op.Path, addOnKindsPath) {
		if len(m.addOnKinds) == 0 {
			return nil, nothingToRead + "no kind is an add-on's", nil
		}
		return m.addOnKinds, "", nil
	}
	lists := []source{{path: prefix}}
	k, ok := m.kinds[op.Kind]
	switch src := sources[prefix+"/{"+param+"}"]; {
	case src != "":
		lists = append(lists, source{path: src})
	case param == "account", param == "id" && !ok:
		// An account stands for any resource where nothing else does.
		lists = append(lists, source{path: "/api/v1/core/accounts"})
	case ok && k.Path != prefix:
		// The kind's own list gives its IDs, and other parameters only
		// from a field of their name.
		lists = append(lists, source{path: k.Path, named: param != "id"})
	}
	for i, src := range lists {
		list, err := m.list(ctx, src.path)
		if err != nil {
			return nil, "", err
		}
		if !list.ok {
			if v := named(from, param); i == 0 && v != "" {
				return []value{{v, from}}, "", nil
			}
			continue
		}
		var values []value
		for _, item := range list.items {
			v := pick(item, param)
			if src.named {
				v = named(item, param)
			}
			if v != "" && len(values) < samplesPerRead {
				values = append(values, value{v, item})
			}
		}
		switch {
		case len(values) > 0:
			return values, "", nil
		case len(list.items) == 0:
			return nil, nothingToRead + src.path + " is empty", nil
		}
	}
	return nil, "no list gives {" + param + "}", nil
}

// listAnswer is what a list answered: whether it is a list at all, and its
// items.
type listAnswer struct {
	ok    bool
	items []map[string]any
}

func (m *measurer) list(ctx context.Context, path string) (listAnswer, error) {
	if l, ok := m.lists[path]; ok {
		return l, nil
	}
	status, body, err := m.p.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return listAnswer{}, err
	}
	var l listAnswer
	if status == http.StatusOK {
		l.items, l.ok = listItems(body, pathpkg.Base(path))
	}
	m.lists[path] = l
	return l, nil
}

// listItems reads a list's items: the answer itself when it is an array,
// its items, or the array of objects it has, named like the list when it
// has more, as the modules' list answers with its modules.
func listItems(body []byte, name string) ([]map[string]any, bool) {
	var items []map[string]any
	if json.Unmarshal(body, &items) == nil {
		return items, true
	}
	var answer map[string]json.RawMessage
	if json.Unmarshal(body, &answer) != nil {
		return nil, false
	}
	if raw, ok := answer["items"]; ok {
		err := json.Unmarshal(raw, &items)
		return items, err == nil
	}
	var arrays []string
	for field, raw := range answer {
		var objects []map[string]any
		if len(raw) > 0 && raw[0] == '[' && json.Unmarshal(raw, &objects) == nil {
			arrays = append(arrays, field)
		}
	}
	field := name
	if len(arrays) == 1 {
		field = arrays[0]
	}
	if !slices.Contains(arrays, field) {
		return nil, false
	}
	err := json.Unmarshal(answer[field], &items)
	return items, err == nil
}

// pick reads a parameter's value from a list item: the field named like
// the parameter, else the item's ID, its manifest's, as a module's, or its
// name.
func pick(item map[string]any, param string) string {
	if v := named(item, param); v != "" {
		return v
	}
	for _, v := range []any{item["id"], field(item, "manifest")["id"], item["name"]} {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// named reads the field named like a parameter from a list item, at its
// top or in its status or spec.
func named(item map[string]any, param string) string {
	for _, where := range []map[string]any{item, field(item, "status"), field(item, "spec")} {
		if s, ok := where[param].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// field is the object in a field of an item, or nil.
func field(item map[string]any, name string) map[string]any {
	m, _ := item[name].(map[string]any)
	return m
}

// errorCode is the code of the error a read answers with, if it says one.
func errorCode(ctx context.Context, p *panel, path string) string {
	_, body, err := p.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return ""
	}
	var answer struct {
		Code string `json:"code"`
	}
	json.Unmarshal(body, &answer)
	return answer.Code
}

// timeRequests calls path twice to warm it up, then n times, timing each
// call until its whole answer is read. A path that doesn't answer 200, or
// answers otherwise than at first, is given back with that status and no
// timings.
func timeRequests(ctx context.Context, p *panel, path string, n int) ([]time.Duration, int, error) {
	took := make([]time.Duration, 0, n)
	first := 0
	for i := range n + 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+path, nil)
		if err != nil {
			return nil, 0, err
		}
		start := time.Now()
		resp, err := p.client.Do(req)
		if err != nil {
			return nil, 0, err
		}
		_, err = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		elapsed := time.Since(start)
		if err != nil {
			return nil, 0, err
		}
		if i == 0 {
			first = resp.StatusCode
		}
		if resp.StatusCode != first || first != http.StatusOK && first != http.StatusServiceUnavailable {
			return nil, resp.StatusCode, nil
		}
		if i >= 2 {
			took = append(took, elapsed)
		}
	}
	return took, first, nil
}
