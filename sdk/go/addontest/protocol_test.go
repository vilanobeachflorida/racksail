package addontest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// protocol is spec/addon-protocol.json, which what the fake panel sends
// and what the SDK answers are held to.
type protocol struct {
	paths   map[string]map[string]any
	schemas map[string]any

	mu       sync.Mutex
	patterns map[string]*regexp.Regexp
}

func loadProtocol(t testing.TB) *protocol {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "addon-protocol.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths      map[string]map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return &protocol{paths: doc.Paths, schemas: doc.Components.Schemas, patterns: map[string]*regexp.Regexp{}}
}

// operation finds what the document says of a method and path: a path of
// its own before a template, in which {path} takes the rest of the path.
func (p *protocol) operation(method, path string) (map[string]any, bool) {
	method = strings.ToLower(method)
	if op, ok := p.paths[path][method].(map[string]any); ok {
		return op, true
	}
	got := strings.Split(path, "/")
	for tmpl, ops := range p.paths {
		want := strings.Split(tmpl, "/")
		if !strings.Contains(tmpl, "{") || len(got) < len(want) {
			continue
		}
		ok := true
		for i, w := range want {
			switch {
			case w == "{path}" && i == len(want)-1:
			case strings.HasPrefix(w, "{"):
				ok = ok && got[i] != "" && i < len(got)
			default:
				ok = ok && w == got[i]
			}
		}
		if ok && (len(got) == len(want) || want[len(want)-1] == "{path}") {
			if op, found := ops[method].(map[string]any); found {
				return op, true
			}
		}
	}
	return nil, false
}

// body is the schema of a body of mediaType in content, the JSON of a
// request or of a response's status.
func body(content any, mediaType string) (any, bool) {
	c, _ := content.(map[string]any)
	if c == nil {
		return nil, false
	}
	m, ok := c[mediaType].(map[string]any)
	if !ok {
		return nil, false
	}
	return m["schema"], true
}

// check reports where v doesn't follow schema, as JSON Schema reads the
// keywords the document uses.
func (p *protocol) check(schema, v any, at string) []string {
	var errs []string
	p.walk(schema, v, at, &errs)
	return errs
}

func (p *protocol) walk(schema, v any, at string, errs *[]string) {
	bad := func(format string, args ...any) { *errs = append(*errs, at+": "+fmt.Sprintf(format, args...)) }
	switch s := schema.(type) {
	case bool:
		if !s {
			bad("nothing may be here")
		}
		return
	case map[string]any:
		if ref, ok := s["$ref"].(string); ok {
			target, found := p.schemas[strings.TrimPrefix(ref, "#/components/schemas/")]
			if !found {
				bad("the document has no %s", ref)
				return
			}
			p.walk(target, v, at, errs)
		}
		if t, ok := s["type"]; ok && !typeIs(t, v) {
			bad("%s isn't of type %v", short(v), t)
			return
		}
		if enum, ok := s["enum"].([]any); ok && !slices.ContainsFunc(enum, func(e any) bool { return fmt.Sprint(e) == fmt.Sprint(v) }) {
			bad("%s isn't one of %v", short(v), enum)
		}
		switch x := v.(type) {
		case map[string]any:
			props, _ := s["properties"].(map[string]any)
			required, _ := s["required"].([]any)
			for _, r := range required {
				if _, ok := x[fmt.Sprint(r)]; !ok {
					bad("%s is missing", r)
				}
			}
			for k, val := range x {
				if ps, ok := props[k]; ok {
					p.walk(ps, val, at+"."+k, errs)
					continue
				}
				switch more := s["additionalProperties"].(type) {
				case bool:
					if !more {
						bad("%s isn't a field the document has", k)
					}
				case map[string]any:
					p.walk(more, val, at+"."+k, errs)
				}
			}
		case []any:
			if n, ok := s["maxItems"].(float64); ok && float64(len(x)) > n {
				bad("%d items, more than %v", len(x), n)
			}
			if items, ok := s["items"]; ok {
				for i, it := range x {
					p.walk(items, it, at+"["+strconv.Itoa(i)+"]", errs)
				}
			}
		case string:
			n := float64(utf8.RuneCountInString(x))
			if limit, ok := s["minLength"].(float64); ok && n < limit {
				bad("%q is shorter than %v", x, limit)
			}
			if limit, ok := s["maxLength"].(float64); ok && n > limit {
				bad("%q is longer than %v", x, limit)
			}
			if pattern, ok := s["pattern"].(string); ok && !p.pattern(pattern).MatchString(x) {
				bad("%q doesn't match %s", x, pattern)
			}
			if f, ok := s["format"].(string); ok && !formatted(f, x) {
				bad("%q isn't a %s", x, f)
			}
		case float64:
			if limit, ok := s["minimum"].(float64); ok && x < limit {
				bad("%v is below %v", x, limit)
			}
			if limit, ok := s["maximum"].(float64); ok && x > limit {
				bad("%v is above %v", x, limit)
			}
			if f, ok := s["format"].(string); ok && (f == "int32" && (x < math.MinInt32 || x > math.MaxInt32) || f == "int64" && math.Abs(x) > math.MaxInt64) {
				bad("%v isn't an %s", x, f)
			}
		}
	}
}

func (p *protocol) pattern(s string) *regexp.Regexp {
	p.mu.Lock()
	defer p.mu.Unlock()
	re, ok := p.patterns[s]
	if !ok {
		re = regexp.MustCompile(s)
		p.patterns[s] = re
	}
	return re
}

func typeIs(t, v any) bool {
	if list, ok := t.([]any); ok {
		return slices.ContainsFunc(list, func(one any) bool { return typeIs(one, v) })
	}
	switch t {
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "integer":
		n, ok := v.(float64)
		return ok && n == math.Trunc(n)
	case "number":
		_, ok := v.(float64)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "null":
		return v == nil
	}
	return false
}

func formatted(format, s string) bool {
	switch format {
	case "date-time":
		_, err := time.Parse(time.RFC3339Nano, s)
		return err == nil
	case "uri":
		u, err := url.Parse(s)
		return err == nil && u.Scheme != ""
	case "ip":
		_, err := netip.ParseAddr(s)
		return err == nil
	}
	return true
}

func short(v any) string {
	raw, _ := json.Marshal(v)
	if len(raw) > 80 {
		return string(raw[:80]) + "…"
	}
	return string(raw)
}

// checked is a transport that holds every call the fake panel makes, and
// every answer, to the document.
type checked struct {
	t     testing.TB
	doc   *protocol
	next  http.RoundTripper
	mu    sync.Mutex
	calls int
}

func (c *checked) RoundTrip(req *http.Request) (*http.Response, error) {
	c.t.Helper()
	where := req.Method + " " + req.URL.Path
	op, ok := c.doc.operation(req.Method, req.URL.Path)
	if !ok {
		c.t.Errorf("%s isn't in the protocol document", where)
		return c.next.RoundTrip(req)
	}
	if req.Body != nil {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(raw))
		if rb, ok := op["requestBody"].(map[string]any); ok {
			if schema, ok := body(rb["content"], "application/json"); ok {
				c.report(where+" sent", schema, raw)
			}
		}
	}
	resp, err := c.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	responses, _ := op["responses"].(map[string]any)
	answer, ok := responses[strconv.Itoa(resp.StatusCode)].(map[string]any)
	if !ok {
		answer, _ = responses["default"].(map[string]any)
	}
	if answer == nil {
		c.t.Errorf("%s answered %d, which the document doesn't have", where, resp.StatusCode)
		return resp, nil
	}
	if answer["content"] == nil || !strings.HasPrefix(req.URL.Path, "/hooks/") && !strings.HasPrefix(req.URL.Path, "/provide/") &&
		!strings.HasPrefix(req.URL.Path, "/kinds/") && req.URL.Path != "/health" {
		// Routes and screens answer whatever they serve.
		return resp, nil
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	schema, ok := body(answer["content"], mediaType)
	if !ok {
		c.t.Errorf("%s answered %d with %s, which the document doesn't have", where, resp.StatusCode, mediaType)
		return resp, nil
	}
	c.report(fmt.Sprintf("%s answered %d", where, resp.StatusCode), schema, raw)
	return resp, nil
}

func (c *checked) report(what string, schema any, raw []byte) {
	c.t.Helper()
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		c.t.Errorf("%s %q, which isn't JSON: %v", what, raw, err)
		return
	}
	for _, e := range c.doc.check(schema, v, "body") {
		c.t.Errorf("%s what the protocol doesn't allow: %s", what, e)
	}
}

// newChecked is New, with every call and answer held to the document.
func newChecked(t *testing.T, a *addon.Addon) (*Panel, *checked) {
	p := New(t, a)
	c := &checked{t: t, doc: loadProtocol(t), next: p.client.Transport}
	p.client.Transport = c
	return p, c
}

// The checks find what the document doesn't allow, or the round trip
// below would pass whatever went over.
func TestProtocolChecksFindWhatTheDocumentDoesntAllow(t *testing.T) {
	doc := loadProtocol(t)
	for name, tc := range map[string]struct {
		schema string
		body   string
		says   string
	}{
		"a missing field":     {"HookCall", `{"point": "web.site.create.validate"}`, "kind is missing"},
		"an unknown field":    {"HookReply", `{"deny": true, "why": "x"}`, "why isn't a field"},
		"a wrong type":        {"HookReply", `{"deny": "yes"}`, "isn't of type boolean"},
		"a value not listed":  {"HookCall", `{"point": "a.b", "kind": "approve"}`, "isn't one of"},
		"a nested field":      {"KindPlan", `{"steps": [{"op": 7}]}`, "body.steps[0].op"},
		"a pattern":           {"SSHEndpoint", `{"host": "h", "user": "-oProxyCommand=x", "hostKey": "SHA256:x"}`, "doesn't match"},
		"a format":            {"BillingPeriod", `{"start": "yesterday", "end": "2026-11-01T00:00:00Z"}`, "isn't a date-time"},
		"a minimum":           {"SSHEndpoint", `{"host": "h", "user": "u", "hostKey": "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8", "port": -1}`, "below"},
		"an address":          {"FailoverRoute", `{"address": "198.51.100", "server": "1"}`, "isn't a ip"},
		"a length":            {"ImportWarning", `{"message": ""}`, "shorter than"},
		"a list or nothing":   {"FailoverAddressList", `{"addresses": {}}`, "isn't of type"},
		"a referenced schema": {"HookReply", `{"changeSet": {"changes": "all"}}`, "body.changeSet.changes"},
	} {
		var v any
		if err := json.Unmarshal([]byte(tc.body), &v); err != nil {
			t.Fatal(err)
		}
		errs := doc.check(map[string]any{"$ref": "#/components/schemas/" + tc.schema}, v, "body")
		if !strings.Contains(strings.Join(errs, "; "), tc.says) {
			t.Errorf("%s: the checks found %q, not %q", name, errs, tc.says)
		}
	}
	if _, ok := doc.operation("POST", "/provide/dns/zones"); !ok {
		t.Error("the dns methods aren't found")
	}
	if op, ok := doc.operation("POST", "/provide/notifier/send"); !ok || op["operationId"] != "provide" {
		t.Errorf("a method the document doesn't describe on its own found %v", op["operationId"])
	}
	if op, ok := doc.operation("GET", "/ui/assets/app.js"); !ok || op["operationId"] != "screen" {
		t.Errorf("a screen's file found %v", op["operationId"])
	}
}

type roundTripModel struct{}

func (roundTripModel) Chat(ctx context.Context, req addon.AIChatRequest) (addon.AIChatAnswer, error) {
	return addon.AIChatAnswer{Text: "Nothing is down.", ToolCalls: []addon.AIToolCall{{ID: "call_1", Name: "list_sites"}}, Usage: addon.AIUsage{Input: 9, Output: 4}, Stop: "end_turn"}, nil
}

type roundTripBilling struct{}

func (roundTripBilling) Notify(ctx context.Context, n addon.BillingNotice) error { return nil }

type roundTripFailover struct{}

func (roundTripFailover) List(ctx context.Context) ([]addon.FailoverAddress, error) {
	return []addon.FailoverAddress{{Address: "198.51.100.40", Target: "101", ID: "ip-1"}, {Address: "2001:db8:1::/64"}}, nil
}

func (roundTripFailover) Route(ctx context.Context, address netip.Addr, server string) error {
	return nil
}

type roundTripDNS struct{}

func (roundTripDNS) Zones(ctx context.Context) ([]string, error) { return []string{"example.com"}, nil }

func (roundTripDNS) Records(ctx context.Context, zone string) ([]addon.DNSRecord, error) {
	return []addon.DNSRecord{{Name: "www.example.com", Type: "A", TTL: 300, Value: "192.0.2.10"}, {Name: "example.com", Type: "TXT", Value: "v=spf1 -all"}}, nil
}

func (roundTripDNS) SetRecords(ctx context.Context, zone string, set addon.DNSRecordSet) error {
	return nil
}

type roundTripRooms struct{}

func (roundTripRooms) Plan(ctx context.Context, call *addon.KindCall) (addon.KindPlan, error) {
	if call.Action != nil {
		return addon.KindPlan{Spec: json.RawMessage(`{"name": "ops", "topic": "renamed"}`)}, nil
	}
	return addon.KindPlan{
		Steps:   []addon.Step{addon.WriteFile("Write the room", filepath.Join(call.Dir, string(call.Resource.ID)+".json"), call.Resource.Spec, 0o600)},
		Effects: []addon.Effect{{Type: "network", Action: "create", Target: "chat.example.com", Detail: "the room"}},
	}, nil
}

func (roundTripRooms) Apply(ctx context.Context, call *addon.KindCall) (addon.KindApplied, error) {
	if call.Action != nil {
		return addon.KindApplied{Output: json.RawMessage(`{"renamed": true}`)}, nil
	}
	return addon.KindApplied{Status: map[string]any{"members": 3}}, nil
}

// Everything the fake panel sends an add-on built with the SDK, and
// everything the add-on answers, is what spec/addon-protocol.json says:
// the SDK's types and the fake panel stay with the panel's protocol.
func TestCallsAndAnswersFollowTheProtocol(t *testing.T) {
	a := addon.New(addon.Manifest{
		ID: "roundtrip", Name: "Round trip", Version: "1.0.0", License: "MIT", Source: "https://example.com/roundtrip",
		Author: "Example", Description: "Answers everything the panel calls.",
		Permissions: addon.Permissions{
			Read:  []addon.DataScope{{Kind: "web.site", Fields: []string{"domains"}, Labels: true}, {Kind: "chat.room"}},
			Write: []addon.DataScope{{Kind: "backups.policy", Fields: []string{"retention.days"}}},
		},
	})
	a.Validate(addon.Hook{Point: "web.site.create.validate"}, func(ctx context.Context, c *addon.ValidateCall) error {
		var s struct {
			Domains []string `json:"domains"`
		}
		if err := c.After(&s); err != nil {
			return err
		}
		if slices.Contains(s.Domains, "blocked.example.com") {
			return addon.Deny("blocked.example.com may not be hosted here")
		}
		return nil
	})
	a.Validate(addon.Hook{Point: "core.user.signin.validate"}, func(ctx context.Context, c *addon.ValidateCall) error { return nil })
	a.Modify(addon.Hook{Point: "backups.policy.*.plan"}, func(ctx context.Context, c *addon.ModifyCall) error {
		return c.Each(func(ch *addon.ResourceChange) error {
			s := map[string]any{}
			if err := json.Unmarshal(ch.After, &s); err != nil {
				return err
			}
			s["retention"] = map[string]any{"days": 30}
			return addon.SetAfter(ch, s)
		})
	})
	a.Observe(addon.Hook{Point: "web.site.*.applied"}, func(ctx context.Context, c *addon.ObserveCall) error { return nil })
	a.Observe(addon.Hook{Point: "core.user.signin"}, func(ctx context.Context, c *addon.ObserveCall) error { return nil })
	a.System("system.caddy.config", func(ctx context.Context, c *addon.SystemCall) error {
		c.Config["admin"] = map[string]any{"disabled": true}
		return nil
	})
	a.ProvideDNS(func(ctx context.Context, settings json.RawMessage) (addon.DNSProvider, error) {
		return roundTripDNS{}, nil
	})
	a.ProvideAI(func(ctx context.Context, settings json.RawMessage) (addon.AIProvider, error) {
		return roundTripModel{}, nil
	})
	a.ProvideBilling(func(ctx context.Context, settings json.RawMessage) (addon.BillingSystem, error) {
		return roundTripBilling{}, nil
	})
	a.ProvideFailoverIPs(func(ctx context.Context, settings json.RawMessage) (addon.FailoverIPs, error) {
		return roundTripFailover{}, nil
	})
	a.Provide("importer", "scan", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		return nil, addon.Failed("the source can't be reached")
	})
	a.Kind(addon.KindDecl{
		Name: "chat.room", Prefix: "room", Scope: "server", Title: "Room", Plural: "rooms", Description: "A chat room.",
		Schema:  map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}, "topic": map[string]any{"type": "string"}}},
		Status:  map[string]any{"type": "object", "properties": map[string]any{"members": map[string]any{"type": "integer"}}},
		Actions: []addon.ActionDecl{{Name: "rename", Summary: "Rename the room", Risk: "low"}},
	}, roundTripRooms{})
	p, c := newChecked(t, a)

	if h := p.Health(); h.Status != "ok" {
		t.Errorf("health %+v", h)
	}
	site := addon.ResourceChange{Op: addon.OpCreate, Kind: "web.site", ID: "site_01", After: json.RawMessage(`{"domains": ["blocked.example.com"]}`)}
	if d, err := p.Validate("web.site.create.validate", site); err != nil || !d.Denied {
		t.Errorf("validate %+v, %v", d, err)
	}
	site.After = json.RawMessage(`{"domains": ["example.com"]}`)
	if d, err := p.Validate("web.site.create.validate", site); err != nil || d.Denied {
		t.Errorf("validate %+v, %v", d, err)
	}
	if _, err := p.Check("core.user.signin.validate", map[string]any{"user": "ada", "source": "ui"}); err != nil {
		t.Error(err)
	}
	policy := json.RawMessage(`{"name": "nightly", "retention": {"days": 7}}`)
	if _, err := p.Modify("backups.policy.update.plan", addon.ResourceChange{Op: addon.OpUpdate, Kind: "backups.policy", ID: "bpol_01", Before: policy, After: policy}); err != nil {
		t.Error(err)
	}
	if err := p.Observe("web.site.create.applied", site); err != nil {
		t.Error(err)
	}
	if err := p.Notify("core.user.signin", map[string]any{"user": "ada"}); err != nil {
		t.Error(err)
	}
	if _, err := p.System("system.caddy.config", "caddy", map[string]any{"apps": map[string]any{}}); err != nil {
		t.Error(err)
	}
	dns := p.DNS(map[string]string{"token": "t"})
	if _, err := dns.Zones(); err != nil {
		t.Error(err)
	}
	if _, err := dns.Records("example.com"); err != nil {
		t.Error(err)
	}
	if err := dns.SetRecords("example.com", addon.DNSRecordSet{Name: "www.example.com", Type: "A", TTL: 300, Values: []string{"192.0.2.11"}}); err != nil {
		t.Error(err)
	}
	round := addon.AIChatRequest{
		Model: "large-2", MaxTokens: 256, Messages: []addon.AIMessage{{Role: addon.AIRoleUser, Content: "Is anything down?"}},
		Tools: []addon.AITool{{Name: "list_sites", Schema: json.RawMessage(`{"type": "object"}`)}},
	}
	if err := p.Provide(addon.CapabilityAI, "chat", map[string]string{"apiKey": "k"}, round, &addon.AIChatAnswer{}); err != nil {
		t.Error(err)
	}
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	notice := addon.BillingNotice{
		ID: "evt_01", Event: "hosting.usage.monthly", Time: start.AddDate(0, 1, 0), Account: addon.BillingAccount{ID: "acct_01", Slug: "acme"},
		Usage:  []addon.BillingUsage{{Meter: "hosting.bandwidth", Unit: "bytes", Value: 1 << 30}},
		Period: &addon.BillingPeriod{Start: start, End: start.AddDate(0, 1, 0)},
	}
	if err := p.Provide(addon.CapabilityBilling, "notify", nil, notice, nil); err != nil {
		t.Error(err)
	}
	if err := p.Provide(addon.CapabilityFailoverIP, "list", nil, nil, nil); err != nil {
		t.Error(err)
	}
	if err := p.Provide(addon.CapabilityFailoverIP, "route", nil, map[string]string{"address": "198.51.100.40", "server": "102"}, nil); err != nil {
		t.Error(err)
	}
	// A failure is answered as problem details.
	if err := p.Provide("importer", "scan", nil, nil, nil); err == nil {
		t.Error("the scan of a source that can't be reached passed")
	}
	room := addon.KindResource{ID: "room_01", Kind: "chat.room", Spec: json.RawMessage(`{"name": "ops"}`)}
	if _, _, err := p.Apply(room, nil); err != nil {
		t.Error(err)
	}
	if _, _, err := p.Apply(room, &addon.KindAction{Name: "rename", Input: json.RawMessage(`{"topic": "renamed"}`)}); err != nil {
		t.Error(err)
	}
	room.Deleted = true
	if _, err := p.Plan(room, nil); err != nil {
		t.Error(err)
	}
	p.addon.Wait()
	// Two validate calls, a check, a modify, two observe calls, a system
	// call, three dns calls, four of other capabilities, the scan, and three
	// plans and two applies, each with its answer, and health's answer.
	if want := 2*20 + 1; c.calls < want {
		t.Errorf("%d bodies were checked, not %d", c.calls, want)
	}
}
