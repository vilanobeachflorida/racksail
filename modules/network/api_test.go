package network

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestOperationsAreDescribed(t *testing.T) {
	_, a := humatest.New(t)
	New().RegisterAPI(a, &modules.Services{})
	count := 0
	for path, item := range a.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{http.MethodGet: item.Get, http.MethodPost: item.Post} {
			if op == nil {
				continue
			}
			count++
			if op.Summary == "" || op.Description == "" || op.Extensions["x-racksail-risk"] == nil {
				t.Errorf("%s %s (%s) needs a summary, a description and a risk", method, path, op.OperationID)
			}
		}
	}
	if count != 7 {
		t.Errorf("%d operations, want 7", count)
	}
}

// apiAs serves the module's operations to an actor.
func apiAs(t *testing.T, e *modulestest.Env, m *Module, actor *auth.Actor) humatest.TestAPI {
	t.Helper()
	_, a := humatest.New(t)
	a.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), actor)))
	})
	m.RegisterAPI(a, e.Services)
	return a
}

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return v
}

func TestNetworkOperations(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	api := apiAs(t, e, m, e.Admin)

	resp := api.Get("/api/v1/network/inventory")
	if resp.Code != http.StatusOK {
		t.Fatalf("inventory = %d %s", resp.Code, resp.Body)
	}
	inv := decode[Inventory](t, resp.Body.Bytes())
	var enp *InventoryInterface
	for i := range inv.Interfaces {
		if inv.Interfaces[i].Name == "enp1s0" {
			enp = &inv.Interfaces[i]
		}
	}
	if inv.Hostname != "sim" || enp == nil || enp.Resource != "" || len(enp.Addresses) != 3 || enp.Addresses[0].Resource == "" || enp.Addresses[0].Role == "" {
		t.Fatalf("inventory = %+v", inv)
	}

	resp = api.Get("/api/v1/network/changes/pending")
	if resp.Code != http.StatusOK || strings.Contains(resp.Body.String(), "deadline") {
		t.Errorf("nothing pending = %d %s", resp.Code, resp.Body)
	}
	takeOver(t, e)
	p := pending(t, e)
	resp = api.Post("/api/v1/network/changes/pending/confirm?dryRun=true", map[string]string{"token": p.Token})
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"done":true`) || pending(t, e) == nil {
		t.Errorf("a dry run = %d %s", resp.Code, resp.Body)
	}
	resp = api.Post("/api/v1/network/changes/pending/confirm", map[string]string{"token": p.Token})
	if resp.Code != http.StatusAccepted || !strings.Contains(resp.Body.String(), `"done":true`) || pending(t, e) != nil {
		t.Errorf("keeping = %d %s", resp.Code, resp.Body)
	}
	if settingsOf(t, e).Status.Confirmed == "" {
		t.Error("the kept configuration wasn't recorded")
	}
	resp = api.Post("/api/v1/network/changes/pending/confirm", map[string]string{"token": p.Token})
	if resp.Code != http.StatusAccepted || !strings.Contains(resp.Body.String(), `"done":false`) {
		t.Errorf("keeping twice = %d %s", resp.Code, resp.Body)
	}
	resp = api.Post("/api/v1/network/changes/pending/undo", map[string]string{"token": strings.Repeat("a", 32)})
	if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), string(ErrNoChangePending.Code)) {
		t.Errorf("undoing with nothing waiting = %d %s", resp.Code, resp.Body)
	}

	a := addressOf(t, e, "203.0.113.20")
	// A dry run asks nothing and records nothing.
	resp = api.Post("/api/v1/network/addresses/" + string(a.ID) + "/check?dryRun=true")
	if resp.Code != http.StatusOK || strings.Contains(resp.Body.String(), "blocklists") || addressOf(t, e, "203.0.113.20").Status.CheckedAt != nil {
		t.Errorf("a dry run of the check = %d %s", resp.Code, resp.Body)
	}
	resp = api.Post("/api/v1/network/addresses/" + string(a.ID) + "/check")
	if resp.Code != http.StatusAccepted || !strings.Contains(resp.Body.String(), `"address":"203.0.113.20"`) {
		t.Errorf("check = %d %s", resp.Code, resp.Body)
	}
	if addressOf(t, e, "203.0.113.20").Status.CheckedAt == nil {
		t.Error("the check wasn't recorded")
	}
	resp = api.Post("/api/v1/network/mail-check")
	if resp.Code != http.StatusAccepted || !strings.Contains(resp.Body.String(), `"open":true`) {
		t.Errorf("mail check = %d %s", resp.Code, resp.Body)
	}
	resp = api.Get("/api/v1/network/bans")
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"bans":[]`) {
		t.Errorf("bans = %d %s", resp.Code, resp.Body)
	}

	// Someone without a grant gets nothing, before anything is read.
	nobody := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "nobody", Source: auth.SourceUI}
	other := apiAs(t, e, New(), nobody)
	for _, path := range []string{"/api/v1/network/inventory", "/api/v1/network/changes/pending", "/api/v1/network/bans"} {
		if resp := other.Get(path); resp.Code != http.StatusForbidden {
			t.Errorf("%s without a grant = %d", path, resp.Code)
		}
	}
	if resp := other.Post("/api/v1/network/addresses/" + string(a.ID) + "/check"); resp.Code != http.StatusForbidden {
		t.Errorf("checking without a grant = %d", resp.Code)
	}
	// Checks ask outside servers and record what they found, which
	// reading doesn't cover.
	reader := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "reader", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleReadOnly, Scope: store.ServerScope()}}}
	readOnly := apiAs(t, e, New(), reader)
	if resp := readOnly.Get("/api/v1/network/inventory"); resp.Code != http.StatusOK {
		t.Errorf("reading the inventory read-only = %d", resp.Code)
	}
	for _, path := range []string{"/api/v1/network/addresses/" + string(a.ID) + "/check", "/api/v1/network/mail-check"} {
		if resp := readOnly.Post(path); resp.Code != http.StatusForbidden {
			t.Errorf("%s read-only = %d", path, resp.Code)
		}
	}

}
