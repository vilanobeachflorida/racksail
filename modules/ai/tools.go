package ai

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Tool is an API operation the assistant may call, with the permissions
// of the person it talks to.
type Tool struct {
	Name        string     `json:"name" doc:"The tool's name, which is the operation's ID"`
	Group       string     `json:"group" doc:"The group it is in: the module whose operation it is, or core"`
	Summary     string     `json:"summary" doc:"What it does, in a few words"`
	Description string     `json:"description,omitempty" doc:"What it does, in full"`
	Method      string     `json:"method" doc:"The HTTP method"`
	Path        string     `json:"path" doc:"The operation's path"`
	Kind        string     `json:"kind,omitempty" doc:"The kind it is about"`
	Permission  string     `json:"permission,omitempty" doc:"The permission it needs"`
	Risk        store.Risk `json:"risk" enum:"read,low,medium,high,critical" doc:"How much harm it can do"`
	Mutating    bool       `json:"mutating" doc:"Whether it changes anything"`
	DryRun      bool       `json:"dryRun,omitempty" doc:"Whether it can be previewed as a change set first"`
	Reversible  bool       `json:"reversible,omitempty" doc:"Whether what it does can be undone"`
	Destructive bool       `json:"destructive,omitempty" doc:"Whether it removes data"`
	// Approval says every call needs the person's approval, in auto mode
	// too, and AsksFor the fields that make a call need it: they route mail
	// to, send data to or fetch from an address the call names, or accept
	// something for the person, such as a license. Calls whose arguments
	// don't show all they change, such as a restore's or an add-on kind's,
	// always need it.
	Approval bool     `json:"approval,omitempty" doc:"Whether every call needs your approval, in auto mode too: what it changes routes mail or reaches addresses its arguments name, or isn't all in its arguments, as with a restore or an add-on's kind"`
	AsksFor  []string `json:"asksFor,omitempty" doc:"The fields that make a call need your approval, in auto mode too, when it sets them: they route mail to, send data to or fetch from an address the call names, or accept something for you, such as a license"`
	// Schema is what the tool takes: the operation's path and query
	// parameters, and its body under body.
	Schema json.RawMessage `json:"schema" doc:"What it takes, as a JSON schema: the operation's parameters, and its body under body"`

	params []toolParam
}

type toolParam struct {
	Name string
	In   string
}

// Internal tools, which the assistant runs itself rather than through the
// API.
const (
	toolFindTools  = "find_tools"
	toolSearchDocs = "search_docs"
	toolDiagnose   = "diagnose"
	toolShell      = "run_shell"
)

// Tools left out of what the assistant may call: whatever sends email or
// requests to addresses of someone's choosing, or runs commands of their
// choosing. The assistant has no free-form command, HTTP or email tool.
var deniedTools = map[string]bool{
	"sendHostingNotice": true, "notifyHostingCustomer": true, "sendTestMailServer": true, "sendTestNotification": true,
	"testCoreSmtpRelay": true, "testCoreNotificationChannel": true, "testMyAlerts": true, "testCoreWebhook": true,
	"redeliverCoreWebhook": true, "createCoreWebhook": true, "updateCoreWebhook": true, "runWebSite": true, "receiveWebSiteWebhook": true,
}

// opaqueTools are left out too: what they change isn't in their
// arguments, which are all the reach rules read. Submitting takes changes
// of any kind, those deniedKinds keeps away included; applying a preview
// and undoing a change take only an ID, and would apply what was only
// previewed or bring back a forwarding someone removed; an archive's
// import makes again whatever the archive holds, and starts its job only
// when called, so its preview can't stand in for it; and retrying a job
// takes only its ID, runs again whatever the job does, and has no preview.
// People submit, apply, undo, import and retry in the panel.
var opaqueTools = map[string]bool{"submitChangeSet": true, "applyChangeSet": true, "undoChangeSet": true, "importBackupsArchive": true, "retryJob": true}

// deniedKinds are the kinds that say where the panel sends its events,
// mail and billing notices: notification channels, mail relays, webhooks
// and billing connections. A change to one could send them to an address
// a prompt injection chose, so no tool changes them. reachRules adds the
// fields of other kinds that do the same, such as people's own addresses.
var deniedKinds = map[string]bool{"core.notification_channel": true, "core.smtp_relay": true, "core.webhook": true, "hosting.billing": true}

// deniedActions are actions that send a message, whatever their kind.
var deniedActions = map[string]bool{"notify": true, "send": true, "send_test": true, "test": true, "redeliver": true}

var deniedPattern = regexp.MustCompile(`(?i)(terminal|console|exec|shell)`)

// catalog is the tools of an API document, made once for each document.
type catalog struct {
	mu    sync.Mutex
	doc   *huma.OpenAPI
	count int
	tools []Tool
	index map[string]int
}

// Tools returns the tools of the API document: every operation people
// may use that the assistant may call, grouped by module.
func (c *catalog) Tools(doc *huma.OpenAPI) []Tool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if doc == nil {
		return nil
	}
	n := 0
	for _, p := range doc.Paths {
		n += len(operationsOf(p))
	}
	if c.doc == doc && c.count == n && c.tools != nil {
		return c.tools
	}
	c.doc, c.count = doc, n
	c.tools = buildTools(doc)
	c.index = make(map[string]int, len(c.tools))
	for i, t := range c.tools {
		c.index[t.Name] = i
	}
	return c.tools
}

// Tool returns one tool by name.
func (c *catalog) Tool(doc *huma.OpenAPI, name string) (Tool, bool) {
	tools := c.Tools(doc)
	c.mu.Lock()
	defer c.mu.Unlock()
	i, ok := c.index[name]
	if !ok {
		return Tool{}, false
	}
	return tools[i], true
}

func operationsOf(p *huma.PathItem) []*huma.Operation {
	var out []*huma.Operation
	for _, op := range []*huma.Operation{p.Get, p.Post, p.Put, p.Patch, p.Delete} {
		if op != nil {
			out = append(out, op)
		}
	}
	return out
}

// buildTools makes the tools of an API document.
func buildTools(doc *huma.OpenAPI) []Tool {
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil
	}
	return toolsFrom(raw, api.Catalog(doc))
}

// toolsFrom makes the tools of the operations of an API document, given
// as JSON.
func toolsFrom(raw []byte, ops []api.Operation) []Tool {
	var full struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &full); err != nil {
		return nil
	}
	var tools []Tool
	for _, op := range ops {
		if !allowedOperation(op) {
			continue
		}
		var detail struct {
			Parameters []struct {
				Name        string          `json:"name"`
				In          string          `json:"in"`
				Description string          `json:"description"`
				Required    bool            `json:"required"`
				Schema      json.RawMessage `json:"schema"`
			} `json:"parameters"`
			RequestBody *struct {
				Required bool `json:"required"`
				Content  map[string]struct {
					Schema json.RawMessage `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
		}
		if err := json.Unmarshal(full.Paths[op.Path][strings.ToLower(op.Method)], &detail); err != nil {
			continue
		}
		props := map[string]any{}
		var required, paths []string
		var params []toolParam
		for _, p := range detail.Parameters {
			if p.In == "header" || p.In == "cookie" || (p.In == "query" && p.Name == "dryRun") {
				continue
			}
			paths = append(paths, p.Name)
			s := inline(p.Schema, full.Components.Schemas, 0)
			if m, ok := s.(map[string]any); ok && p.Description != "" {
				m["description"] = p.Description
			}
			props[p.Name] = s
			params = append(params, toolParam{Name: p.Name, In: p.In})
			if p.Required {
				required = append(required, p.Name)
			}
		}
		if detail.RequestBody != nil {
			if c, ok := detail.RequestBody.Content["application/json"]; ok {
				props["body"] = inline(c.Schema, full.Components.Schemas, 0)
				paths = append(paths, schemaPaths(c.Schema, full.Components.Schemas, "body")...)
				if detail.RequestBody.Required {
					required = append(required, "body")
				}
			}
		}
		var always bool
		var asksFor []string
		if op.Mutating && op.Risk != store.RiskRead {
			var denied bool
			denied, always, asksFor = classify(op.Kind, op.ID, paths)
			if denied {
				continue
			}
		}
		schema := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			schema["required"] = required
		}
		rawSchema, err := json.Marshal(schema)
		if err != nil {
			continue
		}
		tools = append(tools, Tool{
			Name: op.ID, Group: groupOf(op), Summary: op.Summary, Description: op.Description,
			Method: op.Method, Path: op.Path, Kind: op.Kind, Permission: op.Permission, Risk: op.Risk, Mutating: op.Mutating,
			DryRun: op.DryRun, Reversible: op.Reversible, Destructive: op.Destructive, Approval: always, AsksFor: asksFor,
			Schema: rawSchema, params: params,
		})
	}
	sort.Slice(tools, func(i, j int) bool {
		if tools[i].Group != tools[j].Group {
			return tools[i].Group < tools[j].Group
		}
		return tools[i].Name < tools[j].Name
	})
	return tools
}

// allowedOperation reports whether the assistant may call an operation:
// not its own, nothing only a person in the panel may do, nothing that
// streams, nothing critical, no email, outside requests or commands, and
// nothing whose changes its arguments don't show.
func allowedOperation(op api.Operation) bool {
	switch {
	case op.ID == "" || op.Public || op.Session || op.Stream || op.StepUp:
		return false
	case op.Risk == store.RiskCritical:
		return false
	case strings.HasPrefix(op.Path, api.Prefix+"/ai/"):
		return false
	case deniedTools[op.ID] || opaqueTools[op.ID] || deniedPattern.MatchString(op.ID) || deniedPattern.MatchString(op.Path):
		return false
	case op.Mutating && (deniedKinds[op.Kind] || deniedActions[op.Operation]):
		return false
	case op.Mutating && strings.Contains(strings.ToLower(op.ID), "webhook"):
		return false
	}
	return true
}

// groupOf is the module an operation belongs to: the first part of its
// kind, or of its path.
func groupOf(op api.Operation) string {
	if i := strings.IndexByte(op.Kind, '.'); i > 0 {
		return op.Kind[:i]
	}
	rest := strings.TrimPrefix(op.Path, api.Prefix+"/")
	if i := strings.IndexByte(rest, '/'); i > 0 {
		rest = rest[:i]
	}
	if rest == "" || rest == "me" || rest == "kinds" || rest == "jobs" || rest == "changesets" {
		return "core"
	}
	return rest
}

// maxInline bounds how deep schemas are copied into a tool's schema; what
// is deeper is described as any object.
const maxInline = 6

// inline copies a schema, with the component schemas it refers to in
// place of their references, which models can't follow, and without
// what only documents the API.
func inline(raw json.RawMessage, components map[string]json.RawMessage, depth int) any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return map[string]any{}
	}
	return inlineValue(v, components, depth)
}

func inlineValue(v any, components map[string]json.RawMessage, depth int) any {
	switch t := v.(type) {
	case map[string]any:
		if ref, ok := t["$ref"].(string); ok {
			name := strings.TrimPrefix(ref, "#/components/schemas/")
			if depth >= maxInline || components[name] == nil {
				return map[string]any{"type": "object"}
			}
			return inline(components[name], components, depth+1)
		}
		out := make(map[string]any, len(t))
		for k, val := range t {
			switch k {
			case "$schema", "examples", "example", "readOnly", "x-go-name":
				continue
			}
			if k == "properties" {
				if props, ok := val.(map[string]any); ok {
					clean := make(map[string]any, len(props))
					for name, p := range props {
						if name == "$schema" {
							continue
						}
						clean[name] = inlineValue(p, components, depth+1)
					}
					out[k] = clean
					continue
				}
			}
			out[k] = inlineValue(val, components, depth+1)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = inlineValue(val, components, depth)
		}
		return out
	}
	return v
}

// maxOffered is how many API tools a round offers at most.
const maxOffered = 60

// scopedTools picks the tools offered for a page: those of the module the
// page belongs to, and of the groups the conversation asked for, reading
// tools first, without changes in read-only mode.
func scopedTools(all []Tool, groups []string, extra []string, mode string) []Tool {
	var out []Tool
	seen := map[string]bool{}
	add := func(t Tool) {
		if seen[t.Name] || (mode == ModeReadOnly && t.Mutating) {
			return
		}
		seen[t.Name] = true
		out = append(out, t)
	}
	for _, name := range extra {
		for _, t := range all {
			if t.Name == name {
				add(t)
			}
		}
	}
	for _, mutating := range []bool{false, true} {
		for _, t := range all {
			if len(out) >= maxOffered {
				return out
			}
			if t.Mutating == mutating && slices.Contains(groups, t.Group) {
				add(t)
			}
		}
	}
	return out
}

// findTools searches the tools by words, for the find_tools tool.
func findTools(all []Tool, query string, mode string, limit int) []Tool {
	words := strings.Fields(strings.ToLower(query))
	type scored struct {
		t     Tool
		score int
	}
	var hits []scored
	for _, t := range all {
		if mode == ModeReadOnly && t.Mutating {
			continue
		}
		text := strings.ToLower(t.Name + " " + t.Group + " " + t.Kind + " " + t.Summary + " " + t.Description)
		score := 0
		for _, w := range words {
			if strings.Contains(text, w) {
				score++
				if strings.Contains(strings.ToLower(t.Summary), w) {
					score++
				}
			}
		}
		if score > 0 {
			hits = append(hits, scored{t, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	out := make([]Tool, 0, limit)
	for _, h := range hits {
		if len(out) == limit {
			break
		}
		out = append(out, h.t)
	}
	return out
}

// permittedTools leaves out the tools whose permission none of the
// person's grants carry, so the model isn't offered what would be refused.
// Calls are still authorized when they run.
func permittedTools(ctx context.Context, authz auth.Authorizer, actor *auth.Actor, tools []Tool) []Tool {
	sa, ok := authz.(auth.ScopeAuthorizer)
	if !ok || actor == nil {
		return tools
	}
	oa, _ := authz.(auth.ObjectAuthorizer)
	memo := map[string]bool{}
	out := make([]Tool, 0, len(tools))
	for _, t := range tools {
		if t.Permission == "" || auth.SelfAllowed(actor, auth.Permission(t.Permission)) {
			out = append(out, t)
			continue
		}
		allowed, seen := memo[t.Permission]
		if !seen {
			scopes, all, err := sa.Scopes(ctx, actor, auth.Permission(t.Permission))
			allowed = err == nil && (all || len(scopes) > 0)
			if !allowed && oa != nil {
				ids, err := oa.Objects(ctx, actor, auth.Permission(t.Permission), nil)
				allowed = err == nil && len(ids) > 0
			}
			memo[t.Permission] = allowed
		}
		if allowed {
			out = append(out, t)
		}
	}
	return out
}
