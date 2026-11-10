package ai

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestPartyOf(t *testing.T) {
	grant := func(role auth.Role, sc store.Scope) auth.Grant { return auth.Grant{Role: role, Scope: sc} }
	cases := []struct {
		name   string
		grants []auth.Grant
		want   store.ID
		scope  store.Scope
		admin  bool
	}{
		{"an admin", []auth.Grant{grant(auth.RoleAdmin, store.ServerScope())}, "", store.ServerScope(), true},
		{"an admin naming an account", []auth.Grant{grant(auth.RoleAdmin, store.ServerScope())}, "acc_b", store.ServerScope(), true},
		{"a reseller", []auth.Grant{grant(auth.RoleReseller, store.ResellerScope("rsl_1"))}, "", store.ResellerScope("rsl_1"), false},
		{"a reseller naming an account", []auth.Grant{grant(auth.RoleReseller, store.ResellerScope("rsl_1"))}, "acc_b", store.AccountScope("acc_b"), false},
		{"an owner", []auth.Grant{grant(auth.RoleOwner, store.AccountScope("acc_a"))}, "", store.AccountScope("acc_a"), false},
		{"the people of two accounts", []auth.Grant{grant(auth.RoleOwner, store.AccountScope("acc_c")), grant(auth.RoleCollaborator, store.AccountScope("acc_a"))}, "",
			store.AccountScope("acc_a"), false},
		{"the people of two accounts naming one", []auth.Grant{grant(auth.RoleOwner, store.AccountScope("acc_a")), grant(auth.RoleOwner, store.AccountScope("acc_c"))}, "acc_c",
			store.AccountScope("acc_c"), false},
	}
	for _, c := range cases {
		p := partyOf(&auth.Actor{Type: auth.ActorUser, ID: "usr_1", Name: "Ida", Grants: c.grants}, c.want)
		if p.scope() != c.scope || p.Admin != c.admin {
			t.Errorf("%s: scope %v admin %v, want %v and %v", c.name, p.scope(), p.Admin, c.scope, c.admin)
		}
	}
}

// Resellers use the assistant as themselves, and the people of several
// accounts as the account they name or their first, with its plan.
func TestResellersAndPeopleOfSeveralAccounts(t *testing.T) {
	te := newTestEnv(t)
	second := te.e.Account(t).ID
	first, other := te.account, second
	if other < first {
		first, other = other, first
	}
	te.actors["reseller"] = &auth.Actor{Type: auth.ActorUser, ID: "usr_reseller", Name: "Rei", SessionID: "ses_reseller",
		Grants: []auth.Grant{{Role: auth.RoleReseller, Scope: store.ResellerScope("rsl_1")}}}
	te.actors["both"] = &auth.Actor{Type: auth.ActorUser, ID: "usr_both", Name: "Bea", SessionID: "ses_both",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(other)}, {Role: auth.RoleOwner, Scope: store.AccountScope(first)}}}

	if c, body := te.do("reseller", http.MethodGet, "/api/v1/ai/status", nil); c != http.StatusOK {
		t.Fatalf("a reseller's status = %d %s", c, body)
	}
	conv := te.conversation("reseller", ModeAsk)
	if conv.Account != "" {
		t.Errorf("a reseller's conversation is in %q", conv.Account)
	}
	te.chat.script(say("Hello, Rei."))
	if d := te.ask("reseller", conv.ID, map[string]any{"text": "Hello"}); lastText(d) != "Hello, Rei." {
		t.Errorf("a reseller's answer = %q", lastText(d))
	}
	if c, body := te.do("reseller", http.MethodGet, "/api/v1/ai/conversations", nil); c != http.StatusOK {
		t.Errorf("a reseller's conversations = %d %s", c, body)
	}
	init := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": mcpVersions[0]}}
	if c, body := te.do("reseller", http.MethodPost, "/api/v1/ai/mcp", init); c != http.StatusOK {
		t.Errorf("a reseller's MCP = %d %s", c, body)
	}

	te.plans.Put(other, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic"})
	te.plans.Put(first, capabilities.AccountPlan{ID: "plan_pro", Name: "Pro", Features: []string{capabilities.FeatureAssistant},
		Limits: map[string]int64{meterTokens: 1000}})
	conv = te.conversation("both", ModeAsk)
	if conv.Account != first {
		t.Errorf("a conversation naming no account is in %q, want the first, %q", conv.Account, first)
	}
	c, body := te.do("both", http.MethodPost, "/api/v1/ai/conversations", map[string]any{"account": other})
	if c != http.StatusUnprocessableEntity || code(t, body) != "capabilities.not_in_plan" {
		t.Errorf("a conversation in the account whose plan leaves the assistant out = %d %s", c, body)
	}
	if c, body := te.do("both", http.MethodGet, "/api/v1/ai/status?account="+string(other), nil); c != http.StatusUnprocessableEntity {
		t.Errorf("that account's status = %d %s", c, body)
	}
	te.chat.script(say("Hello, Bea."))
	te.ask("both", conv.ID, map[string]any{"text": "Hello"})
	c, body = te.do("both", http.MethodGet, "/api/v1/ai/status?account="+string(first), nil)
	var st Status
	if err := json.Unmarshal(body, &st); c != http.StatusOK || err != nil || st.Budget == nil || *st.Budget != 1000 || st.UsedTokens != 120 {
		t.Errorf("the first account's status = %d %s", c, body)
	}
	if c, body := te.do("both", http.MethodGet, "/api/v1/ai/status?account=acc_none", nil); c != http.StatusForbidden {
		t.Errorf("an account of someone else's = %d %s", c, body)
	}

	// Their conversation stays in its account: its plan decides.
	te.plans.Put(first, capabilities.AccountPlan{ID: "plan_basic", Name: "Basic"})
	if c, body := te.do("both", http.MethodPost, "/api/v1/ai/conversations/"+string(conv.ID)+"/messages", map[string]any{"text": "Again"}); c != http.StatusUnprocessableEntity {
		t.Errorf("a message once the first account's plan left the assistant out = %d %s", c, body)
	}
}
