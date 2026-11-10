package addontest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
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
		if !ok || obj.DeletedAt != nil {
			apiProblem(w, http.StatusNotFound, "core.not_found", "There is no resource "+r.PathValue("id")+".")
			return
		}
		if _, readable := p.grants.canRead(obj.Kind); !readable {
			apiProblem(w, http.StatusNotFound, "core.not_found", "There is no resource "+r.PathValue("id")+".")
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
			_, ok = p.grants.canRead(obj.Kind)
		}
		if !ok || !has {
			apiProblem(w, http.StatusNotFound, "core.not_found", "There is no secret "+ref+".")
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
	if !p.grants.canReadLabels(r.Kind) {
		r.Labels = nil
	}
	return r
}

func (p *Panel) forbidden(w http.ResponseWriter, what string) {
	apiProblem(w, http.StatusForbidden, "core.forbidden", p.man.Name+" may not "+what+".")
}

func (p *Panel) list(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if _, ok := p.grants.canRead(kind); !ok {
		p.forbidden(w, "read "+kind)
		return
	}
	p.mu.Lock()
	items := []addon.Resource{}
	for _, obj := range p.objects {
		if obj.Kind == kind && obj.DeletedAt == nil && matchLabels(obj.Labels, r.URL.Query()["label"]) {
			items = append(items, p.readable(*obj))
		}
	}
	p.mu.Unlock()
	slices.SortFunc(items, func(a, b addon.Resource) int { return strings.Compare(a.ID, b.ID) })
	apiJSON(w, http.StatusOK, addon.ResourceList{Items: items})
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

func (p *Panel) find(w http.ResponseWriter, r *http.Request) (*addon.Resource, bool) {
	kind, id := r.PathValue("kind"), r.PathValue("id")
	p.mu.Lock()
	obj, ok := p.objects[id]
	p.mu.Unlock()
	if !ok || obj.Kind != kind || obj.DeletedAt != nil {
		apiProblem(w, http.StatusNotFound, "core.not_found", "There is no "+kind+" "+id+".")
		return nil, false
	}
	return obj, true
}

func (p *Panel) get(w http.ResponseWriter, r *http.Request) {
	if _, ok := p.grants.canRead(r.PathValue("kind")); !ok {
		p.forbidden(w, "read "+r.PathValue("kind"))
		return
	}
	if obj, ok := p.find(w, r); ok {
		apiJSON(w, http.StatusOK, p.readable(*obj))
	}
}

// answer records a change the add-on asked for and answers with its change
// set, or with the first answer to a request with the same idempotency
// key.
func (p *Panel) answer(w http.ResponseWriter, r *http.Request, s Submitted, apply func()) {
	key := r.Header.Get("Idempotency-Key")
	p.mu.Lock()
	defer p.mu.Unlock()
	if prev, ok := p.keys[key]; ok && key != "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		w.Write(prev)
		return
	}
	s.DryRun = r.URL.Query().Get("dryRun") == "true"
	p.changes = append(p.changes, s)
	p.serial++
	cs := addon.ChangeSet{
		ID: fmt.Sprintf("chg_api%04d", p.serial), Title: s.Op + " " + s.Kind, Risk: "low", State: "applied", DryRun: s.DryRun,
		Actor:   &addon.Actor{Type: "addon", ID: "addon_test", Name: p.man.Name, Source: "api"},
		Changes: []addon.ResourceChange{{Op: s.Op, Kind: s.Kind, ID: s.ID, Action: s.Action, Scope: addon.ServerScope(), After: s.Spec, Input: s.Input, Source: addon.Source{Type: "request"}}},
		Effects: []addon.Effect{}, CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	status := http.StatusAccepted
	if s.DryRun {
		cs.State, status = "planned", http.StatusOK
	} else {
		apply()
	}
	raw, _ := json.Marshal(cs)
	if key != "" {
		p.keys[key] = raw
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(raw)
}

func readBody(r *http.Request, v any) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// writableSpec reports the first field of a spec a write scope doesn't let
// the add-on set, comparing with what the resource had.
func writableSpec(s addon.DataScope, before, after json.RawMessage) (string, bool) {
	for _, f := range changedFields(before, after) {
		if !fieldWritable(s, f) {
			return f, false
		}
	}
	return "", true
}

func (p *Panel) create(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	s, ok := p.grants.canWrite(kind)
	if !ok {
		p.forbidden(w, "create "+kind)
		return
	}
	var in struct {
		ID      string            `json:"id"`
		Spec    json.RawMessage   `json:"spec"`
		Labels  map[string]string `json:"labels"`
		Secrets map[string]string `json:"secrets"`
	}
	if err := readBody(r, &in); err != nil || len(in.Spec) == 0 {
		apiProblem(w, http.StatusUnprocessableEntity, "core.invalid", "A new resource needs its settings as spec.")
		return
	}
	if f, ok := writableSpec(s, nil, in.Spec); !ok {
		p.forbidden(w, "set "+f+" of "+kind)
		return
	}
	if len(in.Labels) > 0 && !whole(s) && !s.Labels {
		p.forbidden(w, "label "+kind)
		return
	}
	p.answer(w, r, Submitted{Op: addon.OpCreate, Kind: kind, ID: in.ID, Spec: in.Spec, Labels: in.Labels}, func() {
		id := p.put(kind, addon.Resource{ID: in.ID, Spec: in.Spec, Labels: in.Labels})
		p.changes[len(p.changes)-1].ID = id
		for field, v := range in.Secrets {
			p.secrets[id+"/"+field] = v
		}
	})
}

func (p *Panel) update(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	s, ok := p.grants.canWrite(kind)
	if !ok {
		p.forbidden(w, "change "+kind)
		return
	}
	obj, found := p.find(w, r)
	if !found {
		return
	}
	var in struct {
		Spec     json.RawMessage   `json:"spec"`
		Labels   map[string]string `json:"labels"`
		Revision int64             `json:"revision"`
	}
	if err := readBody(r, &in); err != nil || len(in.Spec) == 0 {
		apiProblem(w, http.StatusUnprocessableEntity, "core.invalid", "New settings need the whole spec.")
		return
	}
	if in.Revision != 0 && in.Revision != obj.Revision {
		apiProblem(w, http.StatusConflict, "core.conflict", "Someone changed "+obj.ID+" since it was read.")
		return
	}
	// The add-on sends what it reads, which may be part of the settings;
	// the rest stays as it is.
	fields, _ := p.grants.canRead(kind)
	if f, ok := writableSpec(s, project(obj.Spec, fields), in.Spec); !ok {
		p.forbidden(w, "change "+f+" of "+kind)
		return
	}
	if in.Labels != nil && !jsonEqual(in.Labels, obj.Labels) && !whole(s) && !s.Labels {
		p.forbidden(w, "relabel "+kind)
		return
	}
	p.answer(w, r, Submitted{Op: addon.OpUpdate, Kind: kind, ID: obj.ID, Spec: in.Spec, Labels: in.Labels}, func() {
		merged := mergeSpec(obj.Spec, in.Spec, fields)
		next := *obj
		next.Spec = merged
		if in.Labels != nil {
			next.Labels = in.Labels
		}
		p.put(kind, next)
	})
}

// mergeSpec takes the fields the add-on sent over a resource's settings,
// keeping those it couldn't read.
func mergeSpec(full, sent json.RawMessage, readable []string) json.RawMessage {
	if readable == nil {
		return sent
	}
	var doc, in map[string]any
	json.Unmarshal(full, &doc)
	json.Unmarshal(sent, &in)
	if doc == nil {
		doc = map[string]any{}
	}
	for k, v := range in {
		doc[k] = v
	}
	out, _ := json.Marshal(doc)
	return out
}

func (p *Panel) remove(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	s, ok := p.grants.canWrite(kind)
	if !ok || !whole(s) && !s.Delete {
		p.forbidden(w, "delete "+kind)
		return
	}
	obj, found := p.find(w, r)
	if !found {
		return
	}
	p.answer(w, r, Submitted{Op: addon.OpDelete, Kind: kind, ID: obj.ID}, func() {
		now := time.Now().UTC()
		obj.DeletedAt = &now
	})
}

func (p *Panel) action(w http.ResponseWriter, r *http.Request) {
	kind, action := r.PathValue("kind"), r.PathValue("action")
	s, ok := p.grants.canWrite(kind)
	if !ok || !whole(s) && !slices.Contains(s.Actions, action) {
		p.forbidden(w, "run "+action+" on "+kind)
		return
	}
	obj, found := p.find(w, r)
	if !found {
		return
	}
	var input json.RawMessage
	if err := readBody(r, &input); err != nil {
		input = nil
	}
	p.answer(w, r, Submitted{Op: addon.OpAction, Kind: kind, ID: obj.ID, Action: action, Input: input}, func() {})
}
