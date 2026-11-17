package addon

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Manifest is an add-on's addon.yaml. An add-on built with this SDK keeps
// its manifest in code: the hooks, capabilities, routes and kinds it
// registers on its Addon are added to it, with the hook levels they need,
// so the manifest always says what the program answers. Addon.ManifestYAML
// writes it out, and the program prints it with its manifest command.
type Manifest struct {
	Format      int           `json:"format"`
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Version     string        `json:"version"`
	License     string        `json:"license"`
	Source      string        `json:"source"`
	Author      string        `json:"author"`
	Description string        `json:"description"`
	APIVersions []string      `json:"apiVersions"`
	Hooks       []HookDecl    `json:"hooks,omitempty"`
	Provides    []string      `json:"provides,omitempty"`
	Permissions Permissions   `json:"permissions"`
	UI          []UIExtension `json:"ui,omitempty"`
	Routes      []RouteDecl   `json:"routes,omitempty"`
	Kinds       []KindDecl    `json:"kinds,omitempty"`
}

// Failure modes of a synchronous hook: what happens to the change when the
// hook errs or runs out of time.
const (
	FailureAllow = "allow"
	FailureBlock = "block"
)

// Deadlines of synchronous hooks.
const (
	DefaultDeadline = 2 * time.Second
	MaxDeadline     = 10 * time.Second
)

// HookDecl is a hook as the manifest declares it.
type HookDecl struct {
	// Point is where it attaches, such as web.site.deploy.validate; * stands
	// for one part of the name in validate, modify and observe hooks.
	Point string `json:"point"`
	Kind  string `json:"kind"`
	// Priority orders hooks, lower first; ties go by owner.
	Priority int `json:"priority,omitempty"`
	// Deadline is how long the panel waits, such as 5s; two seconds when
	// empty, ten at most.
	Deadline string `json:"deadline,omitempty"`
	// FailureMode is block or allow.
	FailureMode string `json:"failureMode,omitempty"`
	// Security marks a validate hook as a security policy, whose failure
	// mode is block unless it says otherwise.
	Security bool `json:"security,omitempty"`
}

// Permissions are what an add-on may see and do, approved by whoever
// installs it.
type Permissions struct {
	// Hooks are the hook levels it may use: observe, validate, modify and
	// system. Registering a hook adds its level.
	Hooks []string `json:"hooks,omitempty"`
	// Read and Write are the kinds, and the fields of them, it may see and
	// change.
	Read  []DataScope `json:"read,omitempty"`
	Write []DataScope `json:"write,omitempty"`
	// Secrets lets it read the secrets of the resources it may see.
	Secrets bool `json:"secrets,omitempty"`
	// Network lists the hosts, addresses or networks it may reach.
	Network   []string   `json:"network,omitempty"`
	Resources *Resources `json:"resources,omitempty"`
	// Override grants core.override, which only a server admin approves.
	Override bool `json:"override,omitempty"`
}

// DataScope grants access to a kind, or to some of it. A scope that names
// only its kind covers all of it; one that names fields covers those, and
// labels, deleting and actions only as it lists them.
type DataScope struct {
	Kind    string   `json:"kind"`
	Fields  []string `json:"fields,omitempty"`
	Labels  bool     `json:"labels,omitempty"`
	Delete  bool     `json:"delete,omitempty"`
	Actions []string `json:"actions,omitempty"`
}

// Resources caps the add-on's process.
type Resources struct {
	// CPU is in percent of one CPU, such as 10%.
	CPU      string `json:"cpu,omitempty"`
	MemoryMB int    `json:"memoryMB,omitempty"`
}

// UIExtension is an entry the add-on adds to the panel.
type UIExtension struct {
	// Type is nav, tab, card, command, settings or column.
	Type  string `json:"type"`
	Label string `json:"label"`
	// Icon is a Lucide icon's name, such as shield.
	Icon string `json:"icon,omitempty"`
	// Kind is the kind whose screens a tab or column goes on.
	Kind string `json:"kind,omitempty"`
	// Path is the page under the add-on's /ui/ the entry shows, or for a
	// column the GET route that answers its values.
	Path string `json:"path,omitempty"`
}

// RouteDecl is an API route the add-on serves under /api/v1/addons/<id>/.
type RouteDecl struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Summary string `json:"summary"`
}

// KindDecl is a kind the add-on adds, described by JSON Schema.
type KindDecl struct {
	// Name is <namespace>.<name>, such as guard.rule.
	Name   string `json:"name"`
	Prefix string `json:"prefix"`
	// Scope is server, reseller or account.
	Scope       string         `json:"scope"`
	Title       string         `json:"title"`
	Plural      string         `json:"plural"`
	Description string         `json:"description"`
	Schema      map[string]any `json:"schema"`
	Status      map[string]any `json:"status,omitempty"`
	// Secrets are the settings that hold secrets, such as a token or a
	// webhook's address, as dotted paths of string properties of Schema.
	// The panel keeps their values as the resource's secrets, so the
	// settings the add-on gets hold a reference to each, which it reads
	// with Panel.Secret. That takes Permissions.Secrets.
	Secrets []string     `json:"secrets,omitempty"`
	Actions []ActionDecl `json:"actions,omitempty"`
}

// ActionDecl is an action of a kind the add-on adds.
type ActionDecl struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Summary     string `json:"summary"`
	Description string `json:"description,omitempty"`
	// Risk is low, medium, high or critical.
	Risk        string         `json:"risk"`
	Destructive bool           `json:"destructive,omitempty"`
	Reversible  bool           `json:"reversible,omitempty"`
	Input       map[string]any `json:"input,omitempty"`
}

// Capabilities are the names manifests use under provides.
var Capabilities = []string{"dns", "registrar", "backup-target", "notifier", "ai", "billing", "importer", "failover-ip", "auth-provider", "mfa"}

var (
	idPattern         = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)
	versionPattern    = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)
	apiVersionPattern = regexp.MustCompile(`^v[0-9]+$`)
	pointPattern      = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z0-9*][a-z0-9_*-]*)+$`)
	deadlinePattern   = regexp.MustCompile(`^([1-9][0-9]{0,3}ms|([1-9]|10)s)$`)
	routePattern      = regexp.MustCompile(`^/[A-Za-z0-9/{}._-]*$`)
	kindNamePattern   = regexp.MustCompile(`^[a-z][a-z0-9]*\.[a-z][a-z0-9_]*$`)
	prefixPattern     = regexp.MustCompile(`^[a-z]{1,16}$`)
	pluralPattern     = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	actionPattern     = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	cpuPattern        = regexp.MustCompile(`^[0-9]{1,3}%$`)
	secretPathPattern = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*(\.[a-z][a-zA-Z0-9]*)*$`)
)

// reservedNamespaces are the names the panel keeps for itself, which no
// add-on's kinds may take.
var reservedNamespaces = []string{
	"core", "settings", "jobs", "changes", "events", "search", "resources", "addons", "users", "accounts", "roles", "audit",
	"health", "version", "operations", "kinds", "changesets", "stream", "metrics", "inbox",
	"notifications", "catalog", "hooks", "rules", "modules", "auth", "me", "session", "themes",
}

// Validate checks the manifest as the panel does when it installs an
// add-on, so a mistake shows up in the add-on's own tests: the fields
// addon.schema.json requires and their shapes, hooks with the permission
// for their level, a hook API version this SDK speaks, and kinds, routes
// and entries the panel can place. It reports every problem it finds.
func (m Manifest) Validate() error {
	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if m.Format != 1 {
		bad("format is %d; it must be 1", m.Format)
	}
	if !idPattern.MatchString(m.ID) {
		bad("id %q must be 2 to 63 lowercase letters, digits and hyphens", m.ID)
	}
	if n := len(m.Name); n == 0 || n > 80 {
		bad("name must be 1 to 80 characters")
	}
	if !versionPattern.MatchString(m.Version) {
		bad("version %q isn't a semantic version such as 1.0.0", m.Version)
	}
	for field, v := range map[string]string{"license": m.License, "author": m.Author, "description": m.Description} {
		if strings.TrimSpace(v) == "" {
			bad("%s is empty", field)
		}
	}
	if !strings.HasPrefix(m.Source, "https://") && !strings.HasPrefix(m.Source, "http://") {
		bad("source %q must be the URL of the add-on's source", m.Source)
	}
	speaks := false
	for _, v := range m.APIVersions {
		if !apiVersionPattern.MatchString(v) {
			bad("apiVersions has %q, which isn't a version such as v1", v)
		}
		speaks = speaks || Supports(v)
	}
	if len(m.APIVersions) == 0 || !speaks {
		bad("apiVersions %v names no hook API version this SDK speaks (%v)", m.APIVersions, APIVersions)
	}
	levels := []string{KindObserve, KindValidate, KindModify, KindSystem}
	for _, l := range m.Permissions.Hooks {
		if !slices.Contains(levels, l) {
			bad("permissions.hooks has %q, which isn't observe, validate, modify or system", l)
		}
	}
	for _, h := range m.Hooks {
		switch {
		case !pointPattern.MatchString(h.Point):
			bad("hook point %q isn't a point's name", h.Point)
		case !slices.Contains(levels, h.Kind):
			bad("the hook on %s has kind %q, which isn't observe, validate, modify or system", h.Point, h.Kind)
		case !slices.Contains(m.Permissions.Hooks, h.Kind):
			bad("the %s hook on %s needs %s under permissions.hooks", h.Kind, h.Point, h.Kind)
		}
		if h.Deadline != "" && !deadlinePattern.MatchString(h.Deadline) {
			bad("the hook on %s has deadline %q; it must be like 500ms or 5s, ten seconds at most", h.Point, h.Deadline)
		}
		if h.FailureMode != "" && h.FailureMode != FailureAllow && h.FailureMode != FailureBlock {
			bad("the hook on %s has failure mode %q; it must be block or allow", h.Point, h.FailureMode)
		}
		if h.Kind == KindSystem && strings.Contains(h.Point, "*") {
			bad("the system hook on %s names a pattern; system hooks name one service's configuration", h.Point)
		}
	}
	// The panel calls an add-on once for each of its hooks that covers a
	// point, and the call doesn't say which hook it is for, so two hooks of
	// one kind covering the same point would each be answered twice.
	for i, a := range m.Hooks {
		for _, b := range m.Hooks[i+1:] {
			if a.Kind != b.Kind || !Overlap(a.Point, b.Point) {
				continue
			}
			where := "on " + a.Point
			if a.Point != b.Point {
				where += " and " + b.Point
			}
			bad("the %s hooks %s cover the same points; the panel calls the add-on once for each hook and the call "+
				"doesn't say which, so declare one hook there and tell the points apart by the call's point", a.Kind, where)
		}
	}
	for _, c := range m.Provides {
		if !slices.Contains(Capabilities, c) {
			bad("provides has %q, which isn't one of %v", c, Capabilities)
		}
	}
	for _, s := range m.Permissions.Read {
		if s.Delete || len(s.Actions) > 0 {
			bad("reading %s can't delete or run actions; that takes permissions.write", s.Kind)
		}
	}
	for _, s := range append(slices.Clone(m.Permissions.Read), m.Permissions.Write...) {
		if strings.TrimSpace(s.Kind) == "" {
			bad("a data scope names no kind")
		}
		for _, a := range s.Actions {
			if !actionPattern.MatchString(a) {
				bad("the scope of %s names the action %q, which isn't an action's name", s.Kind, a)
			}
		}
	}
	if r := m.Permissions.Resources; r != nil {
		if r.CPU != "" && !cpuPattern.MatchString(r.CPU) {
			bad("permissions.resources.cpu %q must be a percentage such as 10%%", r.CPU)
		}
		if r.MemoryMB != 0 && r.MemoryMB < 16 {
			bad("permissions.resources.memoryMB must be at least 16")
		}
	}
	for _, r := range m.Routes {
		switch {
		case !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, r.Method):
			bad("the route %s %s has a method the panel doesn't pass on", r.Method, r.Path)
		case !routePattern.MatchString(r.Path):
			bad("the route path %q must start with / and hold letters, digits, {, }, ., _ and -", r.Path)
		case strings.TrimSpace(r.Summary) == "":
			bad("the route %s %s has no summary", r.Method, r.Path)
		}
		first, _, _ := strings.Cut(strings.Trim(r.Path, "/"), "/")
		if first == "ui" || first == "frames" {
			bad("the route %s %s is under /%s/, where the panel serves the add-on's screens", r.Method, r.Path, first)
		}
	}
	for _, e := range m.UI {
		if !slices.Contains([]string{"nav", "tab", "card", "command", "settings", "column"}, e.Type) {
			bad("the entry %q has type %q, which isn't nav, tab, card, command, settings or column", e.Label, e.Type)
		}
		if strings.TrimSpace(e.Label) == "" {
			bad("an entry of type %s has no label", e.Type)
		}
		if (e.Type == "tab" || e.Type == "column") && strings.TrimSpace(e.Kind) == "" {
			bad("the %s %q needs the kind whose screens it goes on", e.Type, e.Label)
		}
		if e.Type == "column" && !slices.ContainsFunc(m.Routes, func(r RouteDecl) bool {
			return r.Method == "GET" && strings.Trim(r.Path, "/") == strings.Trim(e.Path, "/") && strings.Trim(e.Path, "/") != ""
		}) {
			bad("the column %q needs the path of one of the add-on's GET routes, which answers its values", e.Label)
		}
	}
	problems = append(problems, m.kindProblems()...)
	if len(problems) > 0 {
		return fmt.Errorf("the manifest of %s isn't one the panel installs:\n- %s", m.ID, strings.Join(problems, "\n- "))
	}
	return nil
}

// kindProblems checks the kinds the manifest adds.
func (m Manifest) kindProblems() []string {
	if len(m.Kinds) == 0 {
		return nil
	}
	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if !slices.Contains(m.Permissions.Hooks, KindSystem) {
		bad("adding kinds takes system under permissions.hooks")
	}
	ns, _, _ := strings.Cut(m.Kinds[0].Name, ".")
	seen := map[string]bool{}
	for _, k := range m.Kinds {
		kns, _, _ := strings.Cut(k.Name, ".")
		switch {
		case !kindNamePattern.MatchString(k.Name):
			bad("the kind %q isn't named <namespace>.<name> in lowercase", k.Name)
		case kns != ns:
			bad("the kinds %s and %s don't share the part of their names before the dot", m.Kinds[0].Name, k.Name)
		case slices.Contains(reservedNamespaces, kns):
			bad("the kind %s is in %s, which the panel keeps for itself", k.Name, kns)
		}
		if !prefixPattern.MatchString(k.Prefix) {
			bad("the kind %s has prefix %q; it must be up to 16 lowercase letters", k.Name, k.Prefix)
		}
		if !pluralPattern.MatchString(k.Plural) {
			bad("the kind %s has plural %q; it must be lowercase words joined by hyphens", k.Name, k.Plural)
		}
		if !slices.Contains([]string{ScopeServer, ScopeReseller, ScopeAccount}, k.Scope) {
			bad("the kind %s has scope %q; it must be server, reseller or account", k.Name, k.Scope)
		}
		if strings.TrimSpace(k.Title) == "" || strings.TrimSpace(k.Description) == "" {
			bad("the kind %s needs a title and a description", k.Name)
		}
		if k.Schema == nil {
			bad("the kind %s has no schema", k.Name)
		}
		for _, key := range []string{"name:" + k.Name, "prefix:" + k.Prefix, "plural:" + k.Plural} {
			if seen[key] {
				bad("the kind %s has a name, prefix or plural another of the add-on's kinds has", k.Name)
			}
			seen[key] = true
		}
		if len(k.Secrets) > 0 && !m.Permissions.Secrets {
			bad("the kind %s keeps secrets, which the add-on reads with secrets under permissions", k.Name)
		}
		secret := map[string]bool{}
		for _, path := range k.Secrets {
			prop, ok := SchemaProperty(k.Schema, path)
			switch {
			case len(path) > 48 || !secretPathPattern.MatchString(path):
				bad("the secret field %q of %s must be camelCase names joined by dots, at most 48 characters", path, k.Name)
			case secret[path]:
				bad("the kind %s names the secret field %s twice", k.Name, path)
			case !ok:
				bad("the secret field %s isn't a property of the schema of %s", path, k.Name)
			case prop["type"] != "string":
				bad("the secret field %s of %s must have type string, as its value is kept as text", path, k.Name)
			}
			secret[path] = true
		}
		for _, a := range k.Actions {
			if !actionPattern.MatchString(a.Name) || strings.TrimSpace(a.Summary) == "" {
				bad("the action %q of %s needs a lowercase name and a summary", a.Name, k.Name)
			}
			if !slices.Contains([]string{"low", "medium", "high", "critical"}, a.Risk) {
				bad("the action %s of %s needs a risk of low, medium, high or critical", a.Name, k.Name)
			}
		}
	}
	return problems
}

// SchemaProperty returns the schema of the property at a dotted path of a
// JSON Schema, stepping through the properties of objects, as the panel
// finds a kind's secret fields.
func SchemaProperty(schema map[string]any, path string) (map[string]any, bool) {
	at := schema
	for _, name := range strings.Split(path, ".") {
		props, ok := at["properties"].(map[string]any)
		if !ok {
			return nil, false
		}
		if at, ok = props[name].(map[string]any); !ok {
			return nil, false
		}
	}
	return at, true
}

// MatchPoint reports whether a hook point, as a call names it, is one a
// declared point covers, as the panel matches them: segment by segment,
// where * stands for any part of one segment.
func MatchPoint(declared, point string) bool {
	if !strings.Contains(declared, "*") {
		return declared == point
	}
	ds, ps := strings.Split(declared, "."), strings.Split(point, ".")
	if len(ds) != len(ps) {
		return false
	}
	for i := range ds {
		if ok, err := path.Match(ds[i], ps[i]); err != nil || !ok {
			return false
		}
	}
	return true
}

// Overlap reports whether two declared points cover a point in common.
func Overlap(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if !segmentsMeet(as[i], bs[i]) {
			return false
		}
	}
	return true
}

// segmentsMeet reports whether some segment matches both a and b, where *
// stands for any run of characters, by walking both patterns at once.
func segmentsMeet(a, b string) bool {
	type at struct{ i, j int }
	seen := map[at]bool{}
	pending := []at{{0, 0}}
	for len(pending) > 0 {
		p := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[p] {
			continue
		}
		seen[p] = true
		i, j := p.i, p.j
		if i == len(a) && j == len(b) {
			return true
		}
		if i < len(a) && a[i] == '*' {
			pending = append(pending, at{i + 1, j})
			if j < len(b) {
				pending = append(pending, at{i, j + 1})
			}
		}
		if j < len(b) && b[j] == '*' {
			pending = append(pending, at{i, j + 1})
			if i < len(a) {
				pending = append(pending, at{i + 1, j})
			}
		}
		if i < len(a) && j < len(b) && a[i] != '*' && b[j] != '*' && a[i] == b[j] {
			pending = append(pending, at{i + 1, j + 1})
		}
	}
	return false
}

// formatDeadline writes a deadline as the manifest expects it.
func formatDeadline(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	if d%time.Second == 0 {
		return fmt.Sprintf("%ds", d/time.Second)
	}
	return fmt.Sprintf("%dms", d/time.Millisecond)
}
