package addontest

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// Submitted is a change the add-on asked the fake panel's API for.
type Submitted struct {
	// Op is create, update, delete or action.
	Op     string
	Kind   string
	ID     string
	Action string
	// Spec is the settings a create or update asked for, and Input an
	// action's input.
	Spec   json.RawMessage
	Input  json.RawMessage
	Labels map[string]string
	DryRun bool
}

// Put puts a resource in the fake panel, for the add-on to read and change
// through its Panel client. A resource without an ID gets one made from its
// kind, and one without a scope belongs to the server. It returns the ID.
func (p *Panel) Put(kind string, r addon.Resource) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.put(kind, r)
}

func (p *Panel) put(kind string, r addon.Resource) string {
	if r.ID == "" {
		p.serial++
		_, name, _ := strings.Cut(kind, ".")
		r.ID = fmt.Sprintf("%s_test%04d", strings.ReplaceAll(name, "_", ""), p.serial)
	}
	r.Kind = kind
	if r.Scope.Level == "" {
		r.Scope = addon.ServerScope()
	}
	if len(r.Spec) == 0 {
		r.Spec = json.RawMessage("{}")
	}
	now := time.Now().UTC().Truncate(time.Second)
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	r.UpdatedAt = now
	r.Generation++
	r.Revision++
	p.objects[r.ID] = &r
	return r.ID
}

// PutSecret keeps a secret for the add-on to read with Panel.Secret: ref is
// <owner resource ID>/<name>, as a resource's secret field holds it.
func (p *Panel) PutSecret(ref, value string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.secrets[ref] = value
}

// PutSecrets sets secret fields of a resource the fake panel holds as a
// change that brought their values would: each value is kept as one of the
// resource's secrets and the field holds its reference, which it returns
// by field. The fields are dotted paths, such as a kind's secret fields.
func (p *Panel) PutSecrets(id string, values map[string]string) map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	obj, ok := p.objects[id]
	if !ok {
		return nil
	}
	var doc map[string]any
	if json.Unmarshal(obj.Spec, &doc) != nil || doc == nil {
		doc = map[string]any{}
	}
	p.serial++
	cs := fmt.Sprintf("chg_test%04d", p.serial)
	refs := map[string]string{}
	for path, v := range values {
		ref := secretRef(id, path, cs)
		p.secrets[ref] = v
		setPath(doc, path, ref)
		refs[path] = ref
	}
	obj.Spec, _ = json.Marshal(doc)
	return refs
}

// secretRef names the secret holding a field's value as a change set set
// it, as the panel names them: <resource ID>/<field>.<change set ID>, with
// the field's capitals as a hyphen and the letter.
func secretRef(id, path, cs string) string {
	var b strings.Builder
	for _, r := range path {
		if r >= 'A' && r <= 'Z' {
			b.WriteByte('-')
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return id + "/" + b.String() + "." + cs
}

// pathValue returns the value at a dotted path of a decoded JSON object.
func pathValue(doc map[string]any, path string) any {
	var at any = doc
	for _, name := range strings.Split(path, ".") {
		m, ok := at.(map[string]any)
		if !ok {
			return nil
		}
		at = m[name]
	}
	return at
}

// setPath sets the value at a dotted path of a decoded JSON object,
// making the objects on the way.
func setPath(doc map[string]any, path string, v any) {
	names := strings.Split(path, ".")
	for _, name := range names[:len(names)-1] {
		next, ok := doc[name].(map[string]any)
		if !ok {
			next = map[string]any{}
			doc[name] = next
		}
		doc = next
	}
	doc[names[len(names)-1]] = v
}

// holdsRef reports whether a document holds a secret's reference as one of
// its values.
func holdsRef(doc json.RawMessage, ref string) bool {
	var v any
	if json.Unmarshal(doc, &v) != nil {
		return false
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch t := v.(type) {
		case string:
			return t == ref
		case []any:
			return slices.ContainsFunc(t, walk)
		case map[string]any:
			for _, child := range t {
				if walk(child) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

// secretFields returns the secret fields of a kind the add-on adds, and
// whether it adds the kind.
func (p *Panel) secretFields(kind string) ([]string, bool) {
	for _, k := range p.man.Kinds {
		if k.Name == kind {
			return k.Secrets, true
		}
	}
	return nil, false
}

// keepSecrets does with the values a change brings what the panel does.
// For a kind the add-on adds, each is the value of one of its secret
// fields, kept as a secret named for the field and the change set, whose
// reference the field then holds; a secret field never holds a value
// itself. Other kinds' values are kept by the name they came with. It
// returns the values by reference.
func (p *Panel) keepSecrets(c *addon.ResourceChange, cs string, values map[string]string) (map[string]string, *refusal) {
	kept := map[string]string{}
	fields, own := p.secretFields(c.Kind)
	if !own || c.Op == addon.OpDelete || c.Op == addon.OpAction {
		for name, v := range values {
			kept[c.ID+"/"+name] = v
		}
		return kept, nil
	}
	var doc map[string]any
	if json.Unmarshal(c.After, &doc) != nil || doc == nil {
		return nil, refuse(http.StatusUnprocessableEntity, "core.invalid", "The settings of a %s must be an object.", c.Kind)
	}
	for _, path := range fields {
		if v, _ := pathValue(doc, path).(string); v != "" && !strings.HasPrefix(v, c.ID+"/") {
			return nil, refuse(http.StatusUnprocessableEntity, "core.invalid",
				"%s of a %s holds a reference to one of the resource's own secrets, and its value is sent separately, in secrets.", path, c.Kind)
		}
	}
	for path, v := range values {
		if !slices.Contains(fields, path) {
			return nil, refuse(http.StatusUnprocessableEntity, "core.invalid", "%s isn't a secret field of %s.", path, c.Kind)
		}
		field := ""
		if v != "" {
			field = secretRef(c.ID, path, cs)
			kept[field] = v
		}
		setPath(doc, path, field)
	}
	c.After, _ = json.Marshal(doc)
	return kept, nil
}

// Resource returns a resource the fake panel holds, as the add-on's
// changes left it.
func (p *Panel) Resource(id string) (addon.Resource, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.objects[id]
	if !ok {
		return addon.Resource{}, false
	}
	return *r, true
}

// Submitted returns the changes the add-on asked for, in order.
func (p *Panel) Submitted() []Submitted {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.changes)
}

const resourcesPath = "/api/v1/kinds/"

// refusal is a problem the fake panel's API answers with.
type refusal struct {
	status       int
	code, detail string
}

func (r *refusal) Error() string { return r.detail }

func refuse(status int, code, format string, args ...any) *refusal {
	return &refusal{status: status, code: code, detail: fmt.Sprintf(format, args...)}
}

func apiProblem(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(addon.Problem{Title: http.StatusText(status), Status: status, Code: code, Detail: detail})
}

func apiJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func apiRefuse(w http.ResponseWriter, err *refusal) { apiProblem(w, err.status, err.code, err.detail) }

// api serves the part of the panel's API the add-on's Panel client calls.
func (p *Panel) api() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/kinds/{kind}", func(w http.ResponseWriter, r *http.Request) {
		kind := r.PathValue("kind")
		apiJSON(w, http.StatusOK, map[string]any{"name": kind, "path": resourcesPath + kind + "/resources"})
	})
	mux.HandleFunc("GET /api/v1/kinds/{kind}/resources", p.list)
	mux.HandleFunc("POST /api/v1/kinds/{kind}/resources", p.create)
	mux.HandleFunc("GET /api/v1/kinds/{kind}/resources/{id}", p.get)
	mux.HandleFunc("PUT /api/v1/kinds/{kind}/resources/{id}", p.update)
	mux.HandleFunc("DELETE /api/v1/kinds/{kind}/resources/{id}", p.remove)
	mux.HandleFunc("POST /api/v1/kinds/{kind}/resources/{id}/actions/{action}", p.action)
	mux.HandleFunc("GET /api/v1/resources/{id}", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		obj, ok := p.objects[r.PathValue("id")]
		p.mu.Unlock()
		if ok {
			_, ok = p.grants.canRead(obj.Kind)
		}
		if !ok || obj.DeletedAt != nil {
			apiProblem(w, http.StatusNotFound, "core.not_found", r.PathValue("id")+" doesn't exist or was deleted.")
			return
		}
		apiJSON(w, http.StatusOK, p.readable(*obj))
	})
	mux.HandleFunc("GET /secrets/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		ref := r.PathValue("ref")
		if !p.grants.perms.Secrets {
			apiProblem(w, http.StatusForbidden, "addons.no_secrets", p.man.Name+" wasn't allowed to read secrets.")
			return
		}
		owner, _, _ := strings.Cut(ref, "/")
		p.mu.Lock()
		obj, ok := p.objects[owner]
		value, has := p.secrets[ref]
		p.mu.Unlock()
		if ok {
			// One that may see some fields of a kind reads only the
			// secrets those fields hold.
			fields, readable := p.grants.canRead(obj.Kind)
			ok = readable && (fields == nil || holdsRef(project(obj.Spec, fields), ref))
		}
		if !ok || !has || obj.DeletedAt != nil {
			apiProblem(w, http.StatusNotFound, "core.not_found", ref+" doesn't exist or was deleted.")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		apiJSON(w, http.StatusOK, map[string]string{"ref": ref, "value": value})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+p.token {
			apiProblem(w, http.StatusUnauthorized, "addons.bad_token", "The request doesn't carry the token of a running add-on.")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// readable is what the add-on may read of a resource.
func (p *Panel) readable(r addon.Resource) addon.Resource {
	fields, _ := p.grants.canRead(r.Kind)
	r.Spec = project(r.Spec, fields)
	if fields != nil {
		r.Status = nil
	}
	if !p.grants.canReadLabels(r.Kind) {
		r.Labels = nil
	}
	return r
}

func (p *Panel) forbidden(what, kind string) *refusal {
	return refuse(http.StatusForbidden, "core.forbidden", "%s may not %s a %s.", p.man.Name, what, kind)
}

func (p *Panel) list(w http.ResponseWriter, r *http.Request) {
	kind, q := r.PathValue("kind"), r.URL.Query()
	fields, ok := p.grants.canRead(kind)
	if !ok {
		apiRefuse(w, p.forbidden("read", kind))
		return
	}
	// The panel lets an add-on search, filter and sort only by what it may
	// read.
	for param, allowed := range map[string]bool{"q": fields == nil, "label": p.grants.canReadLabels(kind)} {
		if q.Has(param) && !allowed {
			apiProblem(w, http.StatusForbidden, "addons.query_denied",
				fmt.Sprintf("%s may only search, filter and sort a %s list by what it may read, not by %s.", p.man.Name, kind, param))
			return
		}
	}
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 500 {
			apiProblem(w, http.StatusUnprocessableEntity, "core.invalid", "limit must be a number from 1 to 500.")
			return
		}
		limit = n
	}
	p.mu.Lock()
	var items []addon.Resource
	for _, obj := range p.objects {
		if obj.Kind == kind && obj.DeletedAt == nil && matchLabels(obj.Labels, q["label"]) && obj.ID > q.Get("cursor") {
			items = append(items, p.readable(*obj))
		}
	}
	p.mu.Unlock()
	slices.SortFunc(items, func(a, b addon.Resource) int { return strings.Compare(a.ID, b.ID) })
	page := addon.ResourceList{Items: []addon.Resource{}}
	if len(items) > limit {
		page.Next = items[limit-1].ID
		items = items[:limit]
	}
	page.Items = append(page.Items, items...)
	apiJSON(w, http.StatusOK, page)
}

func matchLabels(have map[string]string, selectors []string) bool {
	for _, s := range selectors {
		k, v, hasValue := strings.Cut(s, "=")
		if got, ok := have[k]; !ok || hasValue && got != v {
			return false
		}
	}
	return true
}

// find returns the resource a request names.
func (p *Panel) find(r *http.Request) (addon.Resource, *refusal) {
	kind, id := r.PathValue("kind"), r.PathValue("id")
	p.mu.Lock()
	defer p.mu.Unlock()
	obj, ok := p.objects[id]
	if !ok || obj.Kind != kind || obj.DeletedAt != nil {
		return addon.Resource{}, refuse(http.StatusNotFound, "core.not_found", "The %s %s doesn't exist or was deleted.", kind, id)
	}
	return *obj, nil
}

func (p *Panel) get(w http.ResponseWriter, r *http.Request) {
	if _, ok := p.grants.canRead(r.PathValue("kind")); !ok {
		apiRefuse(w, p.forbidden("read", r.PathValue("kind")))
		return
	}
	obj, err := p.find(r)
	if err != nil {
		apiRefuse(w, err)
		return
	}
	apiJSON(w, http.StatusOK, p.readable(obj))
}

// checkWrite refuses a change the add-on asked for that its permissions
// don't allow, as the panel does: a scope covering the whole kind allows
// anything, and one with limits allows its fields, beyond what the kind
// fills in by itself for a new resource, and labels only when it names
// them.
func (p *Panel) checkWrite(c addon.ResourceChange) *refusal {
	a := p.grants.writes(c.Kind)
	if a.whole || c.Op == addon.OpDelete || c.Op == addon.OpAction {
		return nil
	}
	if relabels(c) && !a.labels {
		return refuse(http.StatusForbidden, "addons.labels_denied", "%s may not change the labels of a %s.", p.man.Name, c.Kind)
	}
	var diffs []addon.FieldDiff
	var err error
	if c.Op == addon.OpCreate {
		p.mu.Lock()
		base := withDefaults(project(c.After, a.fields), p.defaults[c.Kind])
		p.mu.Unlock()
		diffs, err = Diff(base, c.After)
	} else {
		diffs, err = Diff(c.Before, c.After)
	}
	if err != nil {
		return refuse(http.StatusUnprocessableEntity, "core.invalid", "The settings aren't JSON: %v.", err)
	}
	for _, d := range diffs {
		if !PathAllowed(d.Path, a.fields) {
			return refuse(http.StatusForbidden, "addons.field_denied", "%s may not change %s of a %s.", p.man.Name, d.Path, c.Kind)
		}
	}
	return nil
}

// answer is the fake panel's answer to a change, kept for its idempotency
// key.
type answer struct {
	status int
	body   []byte
}

func writeAnswer(w http.ResponseWriter, a answer) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	w.Write(a.body)
}

// repeated answers a request with the idempotency key of one answered
// before, which the pipeline looks up before it reads anything, so a retry
// gets the first answer even once the resource is gone.
func (p *Panel) repeated(w http.ResponseWriter, r *http.Request) bool {
	key := r.Header.Get("Idempotency-Key")
	p.mu.Lock()
	prev, ok := p.keys[key]
	p.mu.Unlock()
	if ok && key != "" {
		writeAnswer(w, prev)
	}
	return ok && key != ""
}

// submit plans a change the add-on asked for as the panel would, applies it
// unless it is a dry run, and answers with what the add-on may read of the
// change set.
func (p *Panel) submit(w http.ResponseWriter, r *http.Request, c addon.ResourceChange, secrets map[string]string) {
	if err := p.checkWrite(c); err != nil {
		apiRefuse(w, err)
		return
	}
	key, dryRun := r.Header.Get("Idempotency-Key"), r.URL.Query().Get("dryRun") == "true"
	id := p.next("chg_api")
	kept, err := p.keepSecrets(&c, id, secrets)
	if err != nil {
		apiRefuse(w, err)
		return
	}
	p.mu.Lock()
	p.changes = append(p.changes, Submitted{Op: c.Op, Kind: c.Kind, ID: c.ID, Action: c.Action, Spec: c.After, Input: c.Input, Labels: c.Labels, DryRun: dryRun})
	planners := slices.Clone(p.planners)
	p.mu.Unlock()
	state := "applied"
	if dryRun {
		state = "planned"
	}
	cs := p.changeSet(state, &addon.Actor{Type: "addon", ID: "addon_test", Name: p.man.ID, Source: "addon"}, []addon.ResourceChange{c})
	cs.ID = id
	cs.DryRun = dryRun
	for _, fn := range planners {
		fn(cs)
	}
	status := http.StatusOK
	if !dryRun {
		status = http.StatusAccepted
		p.apply(cs, kept)
	}
	raw, _ := json.Marshal(p.grants.filterSet(cs))
	a := answer{status: status, body: raw}
	p.mu.Lock()
	if key != "" {
		p.keys[key] = a
	}
	p.mu.Unlock()
	writeAnswer(w, a)
}

// apply carries out a change set's changes in what the fake panel holds,
// with the secrets they keep, by reference.
func (p *Panel) apply(cs *addon.ChangeSet, secrets map[string]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, ch := range cs.Changes {
		switch ch.Op {
		case addon.OpCreate:
			id := p.put(ch.Kind, addon.Resource{ID: ch.ID, Scope: ch.Scope, Labels: ch.Labels, Spec: ch.After})
			cs.Changes[i].ID, cs.Changes[i].Revision = id, 1
		case addon.OpUpdate:
			if obj, ok := p.objects[ch.ID]; ok {
				next := *obj
				next.Spec = ch.After
				if ch.Labels != nil {
					next.Labels = ch.Labels
				}
				p.put(ch.Kind, next)
				cs.Changes[i].Revision = next.Revision + 1
			}
		case addon.OpDelete:
			if obj, ok := p.objects[ch.ID]; ok {
				now := time.Now().UTC()
				obj.DeletedAt = &now
			}
		}
	}
	p.changes[len(p.changes)-1].ID = cs.Changes[0].ID
	maps.Copy(p.secrets, secrets)
}

func readBody(r *http.Request, v any) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, v)
}

// The handlers of changes check what the panel's API and pipeline check,
// in their order: the body, the idempotency key, the permission for the
// operation, the resource, its revision, and what the add-on may write.

func (p *Panel) create(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	var in struct {
		ID      string            `json:"id"`
		Spec    json.RawMessage   `json:"spec"`
		Labels  map[string]string `json:"labels"`
		Secrets map[string]string `json:"secrets"`
	}
	if err := readBody(r, &in); err != nil || len(in.Spec) == 0 || in.Spec[0] != '{' {
		apiProblem(w, http.StatusUnprocessableEntity, "core.invalid", "A new resource needs its settings as spec.")
		return
	}
	if p.repeated(w, r) {
		return
	}
	if !p.grants.permits(addon.OpCreate, kind, "") {
		apiRefuse(w, p.forbidden("create", kind))
		return
	}
	if in.ID != "" {
		if obj, exists := p.Resource(in.ID); exists && obj.DeletedAt == nil {
			apiProblem(w, http.StatusConflict, "core.already_exists", in.ID+" already exists.")
			return
		}
	} else {
		_, name, _ := strings.Cut(kind, ".")
		in.ID = p.next(strings.ReplaceAll(name, "_", "") + "_test")
	}
	p.mu.Lock()
	defaults := p.defaults[kind]
	p.mu.Unlock()
	after := in.Spec
	if !p.grants.writes(kind).whole {
		after = withDefaults(in.Spec, defaults)
	}
	p.submit(w, r, addon.ResourceChange{Op: addon.OpCreate, Kind: kind, ID: in.ID, Scope: addon.ServerScope(), Labels: in.Labels, After: after}, in.Secrets)
}

func (p *Panel) update(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	var in struct {
		Spec     json.RawMessage   `json:"spec"`
		Labels   map[string]string `json:"labels"`
		Secrets  map[string]string `json:"secrets"`
		Revision int64             `json:"revision"`
	}
	if err := readBody(r, &in); err != nil || len(in.Spec) == 0 || in.Spec[0] != '{' {
		apiProblem(w, http.StatusUnprocessableEntity, "core.invalid", "New settings need the whole spec.")
		return
	}
	if p.repeated(w, r) {
		return
	}
	if !p.grants.permits(addon.OpUpdate, kind, "") {
		apiRefuse(w, p.forbidden("change", kind))
		return
	}
	obj, err := p.find(r)
	if err != nil {
		apiRefuse(w, err)
		return
	}
	if in.Revision != 0 && in.Revision != obj.Revision {
		apiProblem(w, http.StatusConflict, "core.conflict", fmt.Sprintf("The %s %s was changed by someone else. Reload it and try again.", kind, obj.ID))
		return
	}
	// An update replaces the whole spec, as the panel takes it.
	labels := in.Labels
	if labels == nil {
		labels = maps.Clone(obj.Labels)
	}
	p.submit(w, r, addon.ResourceChange{
		Op: addon.OpUpdate, Kind: kind, ID: obj.ID, Scope: obj.Scope, Revision: obj.Revision,
		Before: obj.Spec, After: in.Spec, Labels: labels, LabelsBefore: maps.Clone(obj.Labels),
	}, in.Secrets)
}

func (p *Panel) remove(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if p.repeated(w, r) {
		return
	}
	if !p.grants.permits(addon.OpDelete, kind, "") {
		apiRefuse(w, p.forbidden("delete", kind))
		return
	}
	obj, err := p.find(r)
	if err != nil {
		apiRefuse(w, err)
		return
	}
	p.submit(w, r, addon.ResourceChange{Op: addon.OpDelete, Kind: kind, ID: obj.ID, Scope: obj.Scope, Revision: obj.Revision, Before: obj.Spec}, nil)
}

func (p *Panel) action(w http.ResponseWriter, r *http.Request) {
	kind, action := r.PathValue("kind"), r.PathValue("action")
	var input json.RawMessage
	if err := readBody(r, &input); err != nil {
		apiProblem(w, http.StatusUnprocessableEntity, "core.invalid", "The action's input isn't JSON.")
		return
	}
	if p.repeated(w, r) {
		return
	}
	if !p.grants.permits(addon.OpAction, kind, action) {
		apiRefuse(w, p.forbidden("run the "+action+" action of", kind))
		return
	}
	obj, err := p.find(r)
	if err != nil {
		apiRefuse(w, err)
		return
	}
	p.submit(w, r, addon.ResourceChange{
		Op: addon.OpAction, Kind: kind, ID: obj.ID, Action: action, Scope: obj.Scope, Revision: obj.Revision, Input: input,
		Before: obj.Spec, After: obj.Spec, Labels: obj.Labels, LabelsBefore: obj.Labels,
	}, nil)
}
