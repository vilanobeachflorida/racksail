package performance

import (
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// apiAs serves the module's operations to an actor.
func (e *env) apiAs(t *testing.T, actor *auth.Actor) humatest.TestAPI {
	t.Helper()
	_, a := humatest.New(t)
	a.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), actor)))
	})
	e.m.RegisterAPI(a, e.Services)
	return a
}

// Whoever may read a site can have it measured now, which answers 202 with
// what measuring found once it is done, as the API answers what it changes,
// but each site only once a minute: asking again sooner is refused with
// how long to wait, and a dry run checks the same without taking the turn
// or measuring anything, answering 200.
func TestMeasuringNowIsOnceAMinute(t *testing.T) {
	e := newEnv(t)
	shop := e.site(t, "shop", nil)
	blog := e.site(t, "blog", nil)
	e.runPHP(t, shop, 5, 128)
	e.runPHP(t, blog, 5, 128)
	reader := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "reader", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleReadOnly, Scope: e.scope}}}
	e.users.add(reader)
	a := e.apiAs(t, reader)
	probes := func() int {
		n := 0
		for _, c := range e.Machine.Calls() {
			if c.Area == "probe" && c.Op == "fastcgi" {
				n++
			}
		}
		return n
	}
	measure := func(id store.ID, dryRun bool) (int, []byte) {
		t.Helper()
		p := "/api/v1/performance/targets/" + string(id) + "/measure"
		if dryRun {
			p += "?dryRun=true"
		}
		resp := a.Post(p)
		return resp.Code, resp.Body.Bytes()
	}
	refused := func(id store.ID, dryRun bool, wait int) {
		t.Helper()
		before := probes()
		code, body := measure(id, dryRun)
		var p struct {
			Code   string         `json:"code"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal(body, &p); err != nil || code != http.StatusTooManyRequests || p.Code != string(ErrMeasuredRecently.Code) {
			t.Fatalf("asking too soon answered %d %s", code, body)
		}
		if got, _ := p.Params["retryAfter"].(float64); int(got) != wait {
			t.Errorf("wait %v seconds, want %d", p.Params["retryAfter"], wait)
		}
		if !strings.Contains(string(body), "shop") {
			t.Errorf("the refusal doesn't name the site: %s", body)
		}
		if probes() != before {
			t.Error("a refused request measured the site")
		}
	}

	before := probes()
	if code, body := measure(shop.ID, true); code != http.StatusOK {
		t.Fatalf("a dry run answered %d %s", code, body)
	}
	if probes() != before {
		t.Fatal("a dry run measured the site")
	}
	code, body := measure(shop.ID, false)
	var f Findings
	if err := json.Unmarshal(body, &f); err != nil || code != http.StatusAccepted {
		t.Fatalf("measuring answered %d %s", code, body)
	}
	if f.State != stateMeasured || !f.At.Equal(e.clock.Now()) || probes() == before {
		t.Errorf("measuring found %+v", f)
	}

	refused(shop.ID, false, 60)
	refused(shop.ID, true, 60)
	if code, body := measure(blog.ID, false); code != http.StatusAccepted {
		t.Errorf("the blog has a turn of its own, but answered %d %s", code, body)
	}
	e.clock.Add(25 * time.Second)
	refused(shop.ID, false, 35)
	e.clock.Add(35 * time.Second)
	if code, body := measure(shop.ID, false); code != http.StatusAccepted {
		t.Errorf("a minute later, measuring answered %d %s", code, body)
	}

	// A measurement that fails took its turn all the same, since it ran.
	e.clock.Add(time.Minute)
	e.Machine.FailNext("probe.fastcgi", path.Join(sitesRunDir, e.slug+"-shop", "status.sock"), errors.New("the pool hung up"))
	if code, _ := measure(shop.ID, false); code < 400 || code == http.StatusTooManyRequests {
		t.Errorf("a measurement that failed answered %d", code)
	}
	refused(shop.ID, false, 60)
}

// Every operation of the module that takes dryRun says so in the catalog,
// as the command line and the assistant only send it to those that do, and
// documents both of its answers and the problem of a refusal rather than
// huma's bare defaults, so clients made from the document read them.
func TestDryRunsAreDescribed(t *testing.T) {
	_, a := humatest.New(t)
	m := New()
	m.RegisterAPI(a, &modules.Services{})
	takes := 0
	for p, item := range a.OpenAPI().Paths {
		for _, op := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch, item.Delete} {
			if op == nil || !slices.ContainsFunc(op.Parameters, func(q *huma.Param) bool { return q.In == "query" && q.Name == "dryRun" }) {
				continue
			}
			takes++
			if op.Extensions[api.ExtDryRun] != true {
				t.Errorf("%s (%s) takes dryRun but the catalog doesn't say so", op.OperationID, p)
			}
			for _, status := range []string{"200", "202", "default"} {
				r := op.Responses[status]
				if r == nil || r.Description == "" || r.Description == "OK" || r.Description == "Error" || len(r.Content) == 0 {
					t.Errorf("%s (%s) doesn't document its %s answer", op.OperationID, p, status)
				}
			}
		}
	}
	if takes == 0 {
		t.Fatal("no operation takes dryRun")
	}
}

// The assistant's brief holds only the hints of the kinds of the tools it
// offers, so every operation the module adds is named by a hint of its own
// kind, the one-click page cache's under web hosting's sites. The hints are
// about the module's kinds and their actions, or the sites it adds to.
func TestHintsNameEveryOperation(t *testing.T) {
	_, a := humatest.New(t)
	m := New()
	m.RegisterAPI(a, &modules.Services{})
	hints := m.Hints()
	count := 0
	for p, item := range a.OpenAPI().Paths {
		for _, op := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch, item.Delete} {
			if op == nil {
				continue
			}
			count++
			kind, _ := op.Extensions[api.ExtKind].(string)
			if !slices.ContainsFunc(hints, func(h modules.Hint) bool { return h.Kind == kind && strings.Contains(h.Description, op.OperationID) }) {
				t.Errorf("no hint about %q names %s (%s)", kind, op.OperationID, p)
			}
		}
	}
	if count != 9 {
		t.Errorf("%d operations, want 9", count)
	}
	for _, h := range hints {
		if h.Description == "" || len(h.Examples) == 0 {
			t.Errorf("the hint about %s %s needs a description and examples", h.Kind, h.Action)
		}
		if h.Kind == kindSite && h.Action == "" {
			continue
		}
		i := slices.IndexFunc(kinds, func(k store.Kind) bool { return k.Info().Name == h.Kind })
		if i < 0 {
			t.Errorf("a hint is about %q, which isn't one of the module's kinds", h.Kind)
			continue
		}
		if _, ok := kinds[i].Info().Action(h.Action); h.Action != "" && !ok {
			t.Errorf("a hint is about %s's action %q, which it doesn't have", h.Kind, h.Action)
		}
	}
	for _, k := range kinds {
		for _, act := range k.Info().Actions {
			if !slices.ContainsFunc(hints, func(h modules.Hint) bool { return h.Kind == k.Info().Name && h.Action == act.Name }) {
				t.Errorf("%s's action %s has no hint", k.Info().Name, act.Name)
			}
		}
	}
}
