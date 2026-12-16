package ai

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/stick"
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
	// to, send data to or fetch from an address the call names, run a
	// command it names, let in a key or an address it names, change who may
	// reach the server or what it serves, set a secret, or accept something
	// for the person, such as a license. Calls whose arguments don't show
	// all they change, such as a restore's or an add-on kind's, and those
	// that answer with a way in always need it.
	Approval bool     `json:"approval,omitempty" doc:"Whether every call needs your approval, in auto mode too: what it changes routes mail, reaches addresses its arguments name, makes new ways in or decides who may reach the server, or isn't all in its arguments, as with a restore or an add-on's kind, or what it answers with lets someone in"`
	AsksFor  []string `json:"asksFor,omitempty" doc:"The fields that make a call need your approval, in auto mode too, when it sets them: they route mail to, send data to or fetch from an address the call names, run a command it names, let in a key or an address it names, change who may reach the server or what it serves, set a secret, or accept something for you, such as a license"`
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

// Tools left out of what the assistant may call, each with why: whatever
// sends email or requests to addresses of someone's choosing, or runs
// commands of their choosing. The assistant has no free-form command, HTTP
// or email tool. Reads count too, though they change nothing and never
// wait for approval: looking up a name the call made up, or connecting to
// a host it names, reaches servers a prompt injection chose, and the name
// itself can carry what the model read to them.
var deniedTools = map[string]string{
	"scanBackupsHostKey":          "it connects to a host and port the call names to read their SSH host keys, which people compare with what the server's owner says in the panel",
	"lookUpMigrationHostKeys":     "it connects to a host the call names to read its SSH host keys, which people compare with what the server's owner says in the panel",
	"previewDnsImport":            "its zone transfers and scans query a server and names the call gives",
	"checkSetup":                  "it looks up the names the call gives",
	"checkDnsPropagation":         "it asks the zone's name servers and public resolvers about a name the call gives, which needn't be one the zone has; checkDnsRecordPropagation asks about one of its records",
	"sendHostingNotice":           "it emails a notice to the customers it is for",
	"notifyHostingCustomer":       "it emails a customer",
	"sendTestMailServer":          "it sends a message to an address the call names",
	"sendTestNotification":        "it emails the caller a notification",
	"testCoreSmtpRelay":           "it sends an email through a relay to an address the call names",
	"testCoreNotificationChannel": "it sends a notification through a channel",
	"testMyAlerts":                "it sends the caller an alert",
	"testCoreWebhook":             "it sends a request to a webhook's address",
	"redeliverCoreWebhook":        "it sends a webhook's delivery to its address again",
	"createCoreWebhook":           "it has the panel send its events to an address the call names",
	"updateCoreWebhook":           "it changes the address the panel sends a webhook's events to",
	"runWebSite":                  "it runs a command the call names in a site's sandbox",
	"receiveWebSiteWebhook":       "a Git host calls it when someone pushes; it isn't for the person the assistant talks to",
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
var opaqueTools = map[string]string{
	"submitChangeSet":      "it takes changes of any kind, so what it changes isn't in arguments the reach rules can read",
	"applyChangeSet":       "it takes only a preview's ID and would apply what was only previewed",
	"undoChangeSet":        "it takes only a change's ID and could bring back what someone removed, such as a forwarding",
	"importBackupsArchive": "it makes again whatever the archive holds, and starts its job when called, so no preview stands in for it",
	"retryJob":             "it takes only a job's ID and runs again whatever the job does, without a preview",
}

// deniedKinds are the kinds that say where the panel sends its events,
// mail and billing notices: notification channels, mail relays, webhooks
// and billing connections. A change to one could send them to an address
// a prompt injection chose, so no tool changes them. reachRules adds the
// fields of other kinds that do the same, such as people's own addresses.
var deniedKinds = map[string]bool{"core.notification_channel": true, "core.smtp_relay": true, "core.webhook": true, "hosting.billing": true}

// deniedActions are actions that send a message, whatever their kind.
var deniedActions = map[string]bool{"notify": true, "send": true, "send_test": true, "test": true, "redeliver": true}

// catalog is the tools of the panel's API, made once for each API. They
// come from its whole document, which the panel builds when asked for
// (api.Document), and which the catalog doesn't keep.
type catalog struct {
	mu    sync.Mutex
	api   huma.API
	stick bool
	tools []Tool
	index map[string]int
}

// Tools returns the tools of an API: every operation people may use that
// the assistant may call, grouped by module. On a server that doesn't run
// from a USB stick, which onStick says, those about its stick are left out:
// they could only answer that there is none, in the place of tools that are
// of use.
func (c *catalog) Tools(a huma.API, onStick bool) []Tool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if a == nil {
		return nil
	}
	if c.api == a && c.stick == onStick && c.tools != nil {
		return c.tools
	}
	c.api, c.stick = a, onStick
	c.tools = buildTools(api.Document(a))
	if !onStick {
		c.tools = slices.DeleteFunc(c.tools, func(t Tool) bool { return t.Kind == stick.Kind.Name() })
	}
	c.index = make(map[string]int, len(c.tools))
	for i, t := range c.tools {
		c.index[t.Name] = i
	}
	return c.tools
}

// Tool returns one tool by name.
func (c *catalog) Tool(a huma.API, onStick bool, name string) (Tool, bool) {
	tools := c.Tools(a, onStick)
	c.mu.Lock()
	defer c.mu.Unlock()
	i, ok := c.index[name]
	if !ok {
		return Tool{}, false
	}
	return tools[i], true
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
	tools, _ := catalogFrom(raw, ops)
	return tools
}

// catalogFrom makes the tools of the operations of an API document, given
// as JSON, and says by operation ID why each of the others isn't one.
func catalogFrom(raw []byte, ops []api.Operation) ([]Tool, map[string]string) {
	var full struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &full); err != nil {
		return nil, nil
	}
	var tools []Tool
	held := map[string]string{}
	for _, op := range ops {
		if why := heldBack(op); why != "" {
			held[op.ID] = why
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
			held[op.ID] = "the API document doesn't describe it as an operation: " + err.Error()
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
			c, ok := detail.RequestBody.Content["application/json"]
			if !ok {
				held[op.ID] = fileBody
				continue
			}
			props["body"] = inline(c.Schema, full.Components.Schemas, 0)
			paths = append(paths, schemaPaths(c.Schema, full.Components.Schemas, "body")...)
			if detail.RequestBody.Required {
				required = append(required, "body")
			}
		}
		var always bool
		var asksFor []string
		if op.Mutating && op.Risk != store.RiskRead {
			var denied bool
			denied, always, asksFor = classify(op.Kind, op.ID, paths)
			if denied {
				held[op.ID] = deniedField
				continue
			}
		}
		schema := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			schema["required"] = required
		}
		rawSchema, err := json.Marshal(schema)
		if err != nil {
			held[op.ID] = "what it takes can't be written as a tool's schema: " + err.Error()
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
	return tools, held
}

// panelDocsSearch is the panel's help's search of the documentation, in
// the index search_docs searches.
const panelDocsSearch = "searchDocs"

// heldBack says why the assistant may not call an operation, or nothing
// when it may: not its own, nor the search of the documentation it runs
// itself, nothing only a person in the panel may do, nothing that streams,
// nothing critical, no email, outside requests or commands, and nothing
// whose changes its arguments don't show. What toolsFrom finds in an
// operation's parameters and body holds back the rest (fileBody,
// deniedField), so every operation of the API is a tool or held back for a
// stated reason.
func heldBack(op api.Operation) string {
	switch {
	case op.ID == "":
		return "it has no ID to name a tool by"
	case op.Public:
		return "it works without signing in, for sign-in screens, health checks and calls from outside the panel"
	case op.Session:
		return "only a person in the panel may use it"
	case op.Stream:
		return "it answers with a stream of events, which a tool's answer can't hold"
	case op.StepUp:
		return "it needs the person to have confirmed it's them just now, which only they can do in the panel"
	case op.Risk == store.RiskCritical:
		return "it is critical, which people do themselves in the panel"
	case strings.HasPrefix(op.Path, api.Prefix+"/ai/"):
		return "it is the assistant's own, which people manage in the panel"
	case op.ID == panelDocsSearch:
		return "it searches the documentation the assistant searches itself, with " + toolSearchDocs
	case deniedTools[op.ID] != "":
		return deniedTools[op.ID]
	case opaqueTools[op.ID] != "":
		return opaqueTools[op.ID]
	case op.Mutating && deniedKinds[op.Kind]:
		return "it changes where the panel sends its notifications, mail, webhooks or billing events"
	case op.Mutating && deniedActions[op.Operation]:
		return "it sends a message"
	case op.Mutating && strings.Contains(strings.ToLower(op.ID), "webhook"):
		return "it is about webhooks, which send requests to addresses of someone's choosing"
	}
	return ""
}

// fileBody is why an operation whose body is a file's bytes, such as a
// piece of an upload, isn't a tool: a tool's arguments are JSON.
const fileBody = "it takes a file's bytes as its body, which a tool's arguments can't carry; people upload files in the panel"

// deniedField is why an operation with a field reachRules denies isn't a
// tool.
const deniedField = "one of its fields says where the panel sends notifications, customers' emails or billing events"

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
