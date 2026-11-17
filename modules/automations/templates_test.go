package automations

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// TestCatalogTemplates checks that every workflow the official catalog's
// automations make, with the values of their install tests, is one the
// change pipeline takes, and that their notifications read for a run
// started by hand as well as for the events that start them.
func TestCatalogTemplates(t *testing.T) {
	e := newEnv(t)
	files, err := filepath.Glob(filepath.Join("..", "..", "catalog", "automations", "*", "recipe.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("templates = %v, %v", files, err)
	}
	kinds := store.NewKindRegistry()
	if err := kinds.Register(Workflow); err != nil {
		t.Fatal(err)
	}
	event := map[string]any{"type": "web.site.unreachable", "message": "shop.example.com doesn't answer", "time": "2026-11-09T10:00:00Z", "subject": "site_1"}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		values, err := r.Values(r.Tests.Inputs)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		req, err := r.Request(values, store.ServerScope(), kinds)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if len(req.Changes) != 1 || req.Changes[0].Kind != Workflow.Name() {
			t.Errorf("%s makes %+v, not one workflow", file, req.Changes)
			continue
		}
		var spec WorkflowSpec
		dec := json.NewDecoder(bytes.NewReader(req.Changes[0].Spec))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&spec); err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if err := validateSpec(store.ServerScope(), spec); err != nil {
			t.Errorf("%s: %v", file, err)
		}
		// The pipeline checks the spec against the kind's schema as well,
		// as installing the template does.
		req.DryRun = true
		if _, err := e.Submit(t, req); err != nil {
			t.Errorf("%s: %v %+v", file, err, i18n.From(err).Fields)
		}
		for _, ev := range []any{nil, event} {
			vars, err := e.m.sampleScope(spec, ev, nil)
			if err != nil {
				t.Errorf("%s with event %v: %v", file, ev, err)
				continue
			}
			for _, st := range spec.Steps {
				if st.Notify == nil {
					continue
				}
				title, err := e.m.exprs.renderText(st.Notify.Title, vars)
				if err != nil || title == "" {
					t.Errorf("%s, step %s with event %v: the title is %q, %v", file, st.ID, ev, title, err)
				}
				if _, err := e.m.exprs.renderText(st.Notify.Body, vars); err != nil {
					t.Errorf("%s, step %s with event %v: the body: %v", file, st.ID, ev, err)
				}
			}
		}
	}
}

// sampleScope is what a template's notifications read in a run started
// by hand, or by ev, whose reads found what found has by step, or nothing:
// its variables, and those its steps set from what they read.
func (m *Module) sampleScope(spec WorkflowSpec, ev any, found map[string]any) (scope, error) {
	run := &Run{ID: "aurun_sample", Workflow: "auwf_sample", WorkflowName: spec.Name, Spec: spec, Inputs: map[string]any{}, Vars: map[string]any{},
		Trigger: RunTrigger{Type: TriggerManual}}
	if ev != nil {
		run.Trigger = RunTrigger{Type: TriggerEvent, Data: ev}
	}
	for name, tpl := range spec.Variables {
		v, err := m.exprs.render(tpl, m.scopeOf(run, nil))
		if err != nil {
			return nil, err
		}
		run.Vars[name] = v
	}
	for _, st := range spec.Steps {
		rec := StepRecord{ID: st.ID, Type: st.Type, State: StepSucceeded}
		if st.Read != nil {
			rec.Result = map[string]any{"items": []any{}, "count": 0}
		}
		if r, ok := found[st.ID]; ok {
			rec.Result = r
		}
		run.Steps = append(run.Steps, rec)
		vars := m.scopeOf(run, nil)
		vars["result"] = rec.Result
		for name, expr := range st.Set {
			v, err := m.exprs.evaluate(expr, vars)
			if err != nil {
				return nil, fmt.Errorf("step %s sets %s: %w", st.ID, name, err)
			}
			run.Vars[name] = v
		}
	}
	return m.scopeOf(run, nil), nil
}

// templateSpec is the workflow a catalog template makes with the values
// of its install test.
func templateSpec(t *testing.T, id string) WorkflowSpec {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "catalog", "automations", id, "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := recipes.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	values, err := r.Values(r.Tests.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	kinds := store.NewKindRegistry()
	if err := kinds.Register(Workflow); err != nil {
		t.Fatal(err)
	}
	req, err := r.Request(values, store.ServerScope(), kinds)
	if err != nil {
		t.Fatal(err)
	}
	var spec WorkflowSpec
	if err := json.Unmarshal(req.Changes[0].Spec, &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

// The certificate watch lists the certificates checks saw and services
// keep that expire within its days, and nothing else.
func TestCertificateWatch(t *testing.T) {
	m := New()
	now := time.Date(2026, 11, 9, 7, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	spec := templateSpec(t, "certificate-watch")
	check := func(name string, status any) map[string]any {
		return map[string]any{"spec": map[string]any{"name": name}, "status": status}
	}
	seen := func(subject string, days float64) map[string]any {
		return map[string]any{"state": "up", "certificate": map[string]any{"subject": subject, "days": days}}
	}
	service := func(name string, expires time.Time) map[string]any {
		return map[string]any{"spec": map[string]any{"name": name}, "status": map[string]any{"notAfter": expires.Format(time.RFC3339)}}
	}
	vars, err := m.sampleScope(spec, nil, map[string]any{
		"checks": map[string]any{"items": []any{
			check("Shop", seen("shop.example.com", 5)), check("Blog", seen("blog.example.com", 30)),
			check("New", nil), check("Port", map[string]any{"state": "up"}),
		}},
		"services": map[string]any{"items": []any{
			service("mail.example.com", now.Add(72*time.Hour)), service("imap.example.com", now.Add(60*24*time.Hour)), check("Pending", map[string]any{}),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	found, _ := vars["vars"].(map[string]any)["found"].([]any)
	want := []any{"Shop: shop.example.com, 5 days left", "mail.example.com: expires 2026-11-12T07:00:00Z"}
	if len(found) != len(want) || found[0] != want[0] || found[1] != want[1] {
		t.Fatalf("found = %v, want %v", found, want)
	}
	for _, st := range spec.Steps {
		if st.Notify == nil {
			continue
		}
		if title, err := m.exprs.renderText(st.Notify.Title, vars); err != nil || title != "2 certificates expire within 14 days" {
			t.Errorf("the title = %q, %v", title, err)
		}
		if body, err := m.exprs.renderText(st.Notify.Body, vars); err != nil || body != want[0].(string)+"\n"+want[1].(string) {
			t.Errorf("the body = %q, %v", body, err)
		}
	}
}

// The staged WordPress updates go on to the approval only when every
// update worked, and a dry run passes the check, as it runs no tool.
func TestStagedUpdatesCheck(t *testing.T) {
	m := New()
	spec := templateSpec(t, "staged-wordpress-updates")
	var check *ConditionStep
	for _, st := range spec.Steps {
		if st.ID == "updated" {
			check = st.Condition
		}
	}
	if check == nil {
		t.Fatal("no update check")
	}
	ran := func(code float64) map[string]any {
		return map[string]any{"changeSet": "chg_1", "output": map[string]any{"exitCode": code, "output": "done"}}
	}
	for name, c := range map[string]struct {
		failed string
		dry    bool
		want   bool
	}{"every update worked": {want: true}, "a plugin failed": {failed: "plugins"}, "the files differ": {failed: "verify"}, "a dry run": {dry: true, want: true}} {
		found := map[string]any{}
		for _, id := range []string{"refresh", "core", "plugins", "themes", "database", "verify"} {
			switch {
			case c.dry:
				found[id] = map[string]any{"changeSet": "chg_1", "dryRun": true}
			case id == c.failed:
				found[id] = ran(1)
			default:
				found[id] = ran(0)
			}
		}
		vars, err := m.sampleScope(spec, nil, found)
		if err != nil {
			t.Fatal(err)
		}
		vars["run"].(map[string]any)["dryRun"] = c.dry
		if got, err := m.exprs.truth(check.Expression, vars); err != nil || got != c.want {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}
