package ai

import (
	"encoding/json"
	"slices"
	"strings"
)

// reach is what a change does with an address or host its input names.
type reach int

const (
	// reachAsks: setting the field routes mail to an address the call
	// names, has the server send data to, fetch from or connect to an
	// address or host it names, or rewords what the panel emails
	// customers. Such a call waits for the person's approval whatever the
	// conversation's mode, as a prompt injection could have chosen the
	// address.
	reachAsks reach = iota + 1
	// reachDenied: the field says where the panel sends notifications,
	// customer emails or billing events, so no tool takes it.
	reachDenied
)

// reachRule is what the fields of one kind's changes reach.
type reachRule struct {
	// on is the kind, or the operation's ID for operations without one.
	on string
	// fields end the paths of the input fields the rule is about, as
	// forwardTo ends body.spec.forwardTo; without any, the rule is about
	// every change of the kind.
	fields []string
	reach  reach
}

// reachRules are the changes that reach addresses their input names, or
// that make what their input doesn't show. A test reads every field of
// the whole API document and fails on a field that names an address and
// none of these, or its own list of fields checked to reach nothing,
// account for; another fails on an operation that applies, undoes,
// imports, restores or rolls back without being left out, asking, or
// checked to bring back nothing that reaches an address.
var reachRules = []reachRule{
	// Where the panel sends people's notifications and customers' emails.
	{on: "core.user", fields: []string{"email"}, reach: reachDenied},
	{on: "updateMe", fields: []string{"email"}, reach: reachDenied},
	{on: "hosting.customer", fields: []string{"contact"}, reach: reachDenied},
	{on: "hosting.reseller", fields: []string{"contact", "supportEmail", "supportUrl"}, reach: reachDenied},

	// Mail routed to addresses and servers a change names.
	{on: "mail.alias", reach: reachAsks},
	{on: "mail.filter", reach: reachAsks},
	{on: "mail.autoresponder", reach: reachAsks},
	{on: "mail.import", reach: reachAsks},
	{on: "mail.mailbox", fields: []string{"forwardTo"}, reach: reachAsks},
	{on: "mail.server", fields: []string{"relay", "postmaster"}, reach: reachAsks},
	{on: "mail.domain", fields: []string{"relay"}, reach: reachAsks},

	// Email sent to an address the call names, and what customers' emails say.
	{on: "openCoreAccount", fields: []string{"owner"}, reach: reachAsks},
	{on: "migration.migration", fields: []string{"settings", "mapping.email"}, reach: reachAsks},
	{on: "hosting.email_template", reach: reachAsks},

	// Data sent to, fetched from or connected to an address a change names.
	{on: "backups.destination", reach: reachAsks},
	{on: "backups.archive", fields: []string{"recipients"}, reach: reachAsks},
	{on: "backups.key", fields: []string{"recipient"}, reach: reachAsks},
	{on: "cluster.server", fields: []string{"address"}, reach: reachAsks},
	{on: "monitoring.check", fields: []string{"target"}, reach: reachAsks},
	{on: "monitoring.settings", fields: []string{"export"}, reach: reachAsks},
	{on: "vms.iso", fields: []string{"source.url"}, reach: reachAsks},
	{on: "web.site", fields: []string{"source.archive.url", "source.git.url", "container.image"}, reach: reachAsks},
	{on: "core.catalog", fields: []string{"url", "mirrors"}, reach: reachAsks},
	{on: "core.addon", fields: []string{"package"}, reach: reachAsks},
	{on: "core.account_addon", fields: []string{"package"}, reach: reachAsks},
	{on: "core.update_settings", fields: []string{"mirrors"}, reach: reachAsks},
	{on: "core.signin_provider", reach: reachAsks},
	{on: "core.publication", fields: []string{"upstream"}, reach: reachAsks},
	{on: "builder.cache", fields: []string{"registry"}, reach: reachAsks},
	{on: "builder.recipe", fields: []string{"checks"}, reach: reachAsks},
	{on: "containers.app", fields: []string{"image", "registry"}, reach: reachAsks},
	{on: "containers.stack", fields: []string{"compose", "registry"}, reach: reachAsks},
	{on: "containers.engine", fields: []string{"registryMirrors"}, reach: reachAsks},
	{on: "home.oidc_client", fields: []string{"redirectUris", "logoutUris"}, reach: reachAsks},
	{on: "home.sso_app", fields: []string{"upstream"}, reach: reachAsks},
	{on: "home.ups", fields: []string{"host"}, reach: reachAsks},
	{on: "home.mesh", fields: []string{"relay"}, reach: reachAsks},
	{on: "dns.settings", fields: []string{"resolver.forwarders"}, reach: reachAsks},
	{on: "dns.secondary", fields: []string{"addresses"}, reach: reachAsks},
	{on: "dns.zone", fields: []string{"transfers"}, reach: reachAsks},
	{on: "network.opening", fields: []string{"forward"}, reach: reachAsks},
	{on: "network.firewall", fields: []string{"forwards"}, reach: reachAsks},

	// Where a domain's mail and visitors go: an MX record names the host
	// that gets the domain's mail.
	{on: "dns.record", reach: reachAsks},
	{on: "dns.zone", fields: []string{"records"}, reach: reachAsks},

	// Resources made again, or settings put back, from a backup, an earlier
	// version, the panel's database before an update or what a migration
	// copied, none of which the call's arguments show: they could bring
	// back a forwarding, a relay or an address someone removed.
	{on: "restoreBackupsAccount", reach: reachAsks},
	{on: "importMigrationAccounts", reach: reachAsks},
	{on: "rollbackBuilderRecipe", reach: reachAsks},
	{on: "rollbackCoreUpdateSettings", reach: reachAsks},

	// A file put back from quarantine is one a scan found to hold a web
	// shell or malware, code that can take commands from or send data to
	// addresses the call doesn't show.
	{on: "restoreSecurityQuarantined", reach: reachAsks},

	// Add-ons' kinds and actions, whose fields aren't known until the
	// add-on is installed, so no rule here can say which reach an address.
	{on: "createSchemaKindResource", reach: reachAsks},
	{on: "updateSchemaKindResource", reach: reachAsks},
	{on: "runSchemaKindAction", reach: reachAsks},

	// Workflows, whose steps make changes of any kind, which no rule here
	// reads inside a workflow, and whose notifications can email an
	// address. An import's workflow is in its YAML, and a run, or an
	// approval that lets one go on, makes changes the call doesn't show.
	{on: "automations.workflow", fields: []string{"steps", "onFailure"}, reach: reachAsks},
	{on: "importAutomationsWorkflow", reach: reachAsks},
	{on: "runAutomationsWorkflow", reach: reachAsks},
	{on: "approveAutomationsWorkflow", reach: reachAsks},
}

// rulesFor are the rules about an operation: its kind's, or its own.
func rulesFor(kind, id string) []reachRule {
	var out []reachRule
	for _, r := range reachRules {
		if (kind != "" && r.on == kind) || r.on == id {
			out = append(out, r)
		}
	}
	return out
}

// endsWith reports whether a field's path ends with the segments of field.
func endsWith(path, field string) bool {
	return path == field || strings.HasSuffix(path, "."+field)
}

// classify says what an operation's input fields reach: whether a field
// is one no tool may take, whether every call asks, and the fields that
// make a call ask.
func classify(kind, id string, paths []string) (denied, always bool, asksFor []string) {
	for _, r := range rulesFor(kind, id) {
		if len(r.fields) == 0 {
			if r.reach == reachDenied {
				return true, false, nil
			}
			always = true
			continue
		}
		for _, p := range paths {
			for _, f := range r.fields {
				if !endsWith(strings.ReplaceAll(p, "[]", ""), f) {
					continue
				}
				if r.reach == reachDenied {
					return true, false, nil
				}
				if !slices.Contains(asksFor, p) {
					asksFor = append(asksFor, p)
				}
			}
		}
	}
	slices.Sort(asksFor)
	return false, always, asksFor
}

// asks reports whether a call of the tool waits for the person's
// approval whatever the conversation's mode: every call of it does, or
// the call sets a field that reaches an address it names. The call's
// arguments are read whole, so a field the tool's schema left out of
// what it describes still counts.
func (t Tool) asks(args map[string]json.RawMessage) bool {
	if !t.Mutating {
		return false
	}
	if t.Approval {
		return true
	}
	set := setPaths(args)
	for _, r := range rulesFor(t.Kind, t.Name) {
		if len(r.fields) == 0 {
			return true
		}
		for _, f := range r.fields {
			for _, p := range set {
				if endsWith(p, f) {
					return true
				}
			}
		}
	}
	return false
}

// maxArgDepth bounds how deep a call's arguments are read.
const maxArgDepth = 16

// setPaths lists the paths of the arguments that hold something: a value
// that isn't null, empty, false or zero, or an object or array with one
// inside. Elements of arrays share their array's path. Whatever is nested
// deeper than maxArgDepth counts as set.
func setPaths(args map[string]json.RawMessage) []string {
	var out []string
	var walk func(v any, path string, depth int) bool
	walk = func(v any, path string, depth int) bool {
		set := false
		switch t := v.(type) {
		case nil:
			return false
		case bool:
			set = t
		case float64:
			set = t != 0
		case string:
			set = t != ""
		case []any:
			for _, e := range t {
				set = (depth >= maxArgDepth || walk(e, path, depth+1)) || set
			}
		case map[string]any:
			for k, e := range t {
				set = (depth >= maxArgDepth || walk(e, path+"."+k, depth+1)) || set
			}
		}
		if set {
			out = append(out, path)
		}
		return set
	}
	for k, raw := range args {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			walk(v, k, 0)
		}
	}
	return out
}

// maxSchemaDepth bounds how deep a schema's fields are listed.
const maxSchemaDepth = 24

// schemaPaths lists the paths of every field a schema describes, with
// the component schemas it refers to followed however deep they go, up to
// maxSchemaDepth, and each followed once on a path. Array elements add []
// to their array's path.
func schemaPaths(raw json.RawMessage, components map[string]json.RawMessage, prefix string) []string {
	var out []string
	var walk func(raw json.RawMessage, path string, depth int, seen []string)
	walk = func(raw json.RawMessage, path string, depth int, seen []string) {
		if depth > maxSchemaDepth || len(raw) == 0 {
			return
		}
		var s struct {
			Ref        string                     `json:"$ref"`
			Properties map[string]json.RawMessage `json:"properties"`
			Items      json.RawMessage            `json:"items"`
			Additional json.RawMessage            `json:"additionalProperties"`
			AnyOf      []json.RawMessage          `json:"anyOf"`
			OneOf      []json.RawMessage          `json:"oneOf"`
			AllOf      []json.RawMessage          `json:"allOf"`
		}
		if json.Unmarshal(raw, &s) != nil {
			return
		}
		if s.Ref != "" {
			name := strings.TrimPrefix(s.Ref, "#/components/schemas/")
			if slices.Contains(seen, name) {
				return
			}
			walk(components[name], path, depth+1, append(seen, name))
			return
		}
		for _, sub := range slices.Concat(s.AnyOf, s.OneOf, s.AllOf) {
			walk(sub, path, depth+1, seen)
		}
		if len(s.Items) > 0 && s.Items[0] == '{' {
			walk(s.Items, path+"[]", depth+1, seen)
		}
		if len(s.Additional) > 0 && s.Additional[0] == '{' {
			walk(s.Additional, path+"{}", depth+1, seen)
		}
		names := make([]string, 0, len(s.Properties))
		for name := range s.Properties {
			if name != "$schema" {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			p := name
			if path != "" {
				p = path + "." + name
			}
			out = append(out, p)
			walk(s.Properties[name], p, depth+1, seen)
		}
	}
	walk(raw, prefix, 0, nil)
	return out
}
