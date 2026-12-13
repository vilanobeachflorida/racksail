package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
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

// useLocalModel downloads a model and has the local model service answer
// with it.
func useLocalModel(t *testing.T, te *testEnv) {
	t.Helper()
	spec := testModel(te.e)
	model := store.NewID(Model.Info().Prefix)
	te.e.MustApply(t, changeset.Request{Title: "Use a local model", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: Model.Name(), ID: model, Scope: store.ServerScope(), Spec: mustRaw(spec)},
		{Op: changeset.OpCreate, Kind: Local.Name(), Scope: store.ServerScope(), Spec: mustRaw(LocalSpec{Model: model, MemoryMaxMB: 2048})},
	}})
	te.e.Settle(t)
}

func setAccess(t *testing.T, te *testEnv, spec AccessSpec) {
	t.Helper()
	setAccessOf(t, te, te.account, spec)
}

// setAccessOf sets an account's rules for the assistant.
func setAccessOf(t *testing.T, te *testEnv, account store.ID, spec AccessSpec) {
	t.Helper()
	spec.Account = account
	change := changeset.Change{Op: changeset.OpCreate, Kind: Access.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec)}
	list, _, err := Access.List(ctx, te.e.Store, store.Query{Kind: Access.Name(), Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	for _, acc := range list {
		if acc.Spec.Account == account {
			change.Op, change.ID = changeset.OpUpdate, acc.ID
		}
	}
	te.e.MustApply(t, changeset.Request{Title: "Access", Changes: []changeset.Change{change}})
}

// resold says which accounts each reseller resells, as the module that
// keeps resellers tells the authorizer.
type resold map[store.ID][]store.ID

func (r resold) ResellerOf(_ context.Context, account store.ID) (store.ID, error) {
	for reseller, accounts := range r {
		if slices.Contains(accounts, account) {
			return reseller, nil
		}
	}
	return "", nil
}

func (r resold) AccountsOf(_ context.Context, reseller store.ID) ([]store.ID, error) {
	return r[reseller], nil
}

// callsOf are the results of a tool's calls in a conversation, in order.
func callsOf(d ConversationDetail, tool string) []ToolResult {
	var out []ToolResult
	for _, msg := range toolResults(d) {
		if msg.Tool.Name == tool {
			out = append(out, *msg.Tool)
		}
	}
	return out
}

// resultText is what the model read of a tool's calls, in order.
func resultText(d ConversationDetail, tool string) []string {
	var out []string
	for _, msg := range toolResults(d) {
		if msg.Tool.Name == tool {
			out = append(out, msg.Text)
		}
	}
	return out
}

// A conversation reaches only the account it is in: one of the people of
// two accounts who talks as the first can't have the assistant read the
// other, whose rules weren't checked for the conversation's model, such as
// being kept to local models while a provider's model answers.
func TestConversationsReachOnlyTheirAccount(t *testing.T) {
	te := newTestEnv(t)
	other := te.e.Account(t).ID
	te.actors["both"] = &auth.Actor{Type: auth.ActorUser, ID: "usr_both", Name: "Bea", SessionID: "ses_both",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(te.account)}, {Role: auth.RoleOwner, Scope: store.AccountScope(other)}}}
	setAccessOf(t, te, other, AccessSpec{LocalOnly: true})
	c, body := te.do("both", http.MethodPost, "/api/v1/ai/conversations", map[string]any{"mode": ModeAsk, "account": te.account})
	var conv ConversationDetail
	if err := json.Unmarshal(body, &conv); c != http.StatusCreated || err != nil || conv.Account != te.account {
		t.Fatalf("starting a conversation in the first account = %d %s", c, body)
	}
	te.chat.script(use("getCoreAccount", map[string]any{"id": string(other)}), use("getCoreAccount", map[string]any{"id": string(te.account)}),
		use("listCoreAccounts", map[string]any{}), say("Only this account."))
	d := te.ask("both", conv.ID, map[string]any{"text": "What do my accounts hold?", "context": accountsPage})
	if last := te.chat.models[len(te.chat.models)-1]; last.Local {
		t.Fatalf("a provider's model was to answer, not %+v", last)
	}
	got := callsOf(d, "getCoreAccount")
	if len(got) != 2 || got[0].State != CallFailed || got[0].Status < 400 || got[1].State != CallDone {
		t.Errorf("reading the other account, then the conversation's = %+v", got)
	}
	listed := resultText(d, "listCoreAccounts")
	if len(listed) != 1 || !strings.Contains(listed[0], string(te.account)) || strings.Contains(listed[0], string(other)) {
		t.Errorf("listing the accounts = %q", listed)
	}
	if read := resultText(d, "getCoreAccount"); len(read) != 2 || strings.Contains(read[0], "Test account") || !strings.Contains(read[1], "Test account") {
		t.Errorf("what the model read of the accounts = %q", read)
	}
}

// A reseller who talks as themselves reaches their accounts, but for those
// whose rules keep the conversation's model away, such as one kept to
// local models while a provider's model answers: while one does, the
// reseller's grant gives way to grants on the others, and the model is
// told why some are out of reach.
func TestResellersReachTheAccountsThatAllowTheModel(t *testing.T) {
	te := newTestEnv(t)
	kept := te.e.Account(t).ID
	te.e.Services.Authorizer.(*auth.RoleAuthorizer).SetOwnership(resold{"rsl_1": {te.account, kept}})
	te.actors["reseller"] = &auth.Actor{Type: auth.ActorUser, ID: "usr_reseller", Name: "Rei", SessionID: "ses_reseller",
		Grants: []auth.Grant{{Role: auth.RoleReseller, Scope: store.ResellerScope("rsl_1")}}}
	conv := te.conversation("reseller", ModeAsk)
	if conv.Account != "" {
		t.Fatalf("a reseller's conversation is in %q", conv.Account)
	}
	te.chat.script(use("listCoreAccounts", map[string]any{}), say("Two accounts."))
	d := te.ask("reseller", conv.ID, map[string]any{"text": "Which accounts do I resell?", "context": accountsPage})
	if listed := resultText(d, "listCoreAccounts"); len(listed) != 1 || !strings.Contains(listed[0], string(te.account)) || !strings.Contains(listed[0], string(kept)) {
		t.Fatalf("listing the accounts before any rules = %q", listed)
	}
	if system := te.chat.seen[0].System; strings.Contains(system, "keep this model away") {
		t.Errorf("the model was told accounts are out of reach while none is: %s", system)
	}

	setAccessOf(t, te, kept, AccessSpec{LocalOnly: true})
	seen := len(te.chat.seen)
	te.chat.script(use("getCoreAccount", map[string]any{"id": string(kept)}), use("getCoreAccount", map[string]any{"id": string(te.account)}),
		use("listCoreAccounts", map[string]any{}), say("One of them is kept to local models."))
	d = te.ask("reseller", conv.ID, map[string]any{"text": "And now?", "context": accountsPage})
	got := callsOf(d, "getCoreAccount")
	if len(got) != 2 || got[0].State != CallFailed || got[0].Status < 400 || got[1].State != CallDone {
		t.Errorf("reading the local-only account, then the other = %+v", got)
	}
	listed := resultText(d, "listCoreAccounts")
	if len(listed) != 2 || !strings.Contains(listed[1], string(te.account)) || strings.Contains(listed[1], string(kept)) {
		t.Errorf("listing the accounts once one is kept to local models = %q", listed)
	}
	if system := te.chat.seen[seen].System; !strings.Contains(system, "keep this model away") {
		t.Errorf("the model wasn't told why an account is out of reach: %s", system)
	}
}

// A route or default model that local-only mode or an account's
// providers don't allow is passed over for one they do, the local model
// last; only a model asked for by name is refused.
func TestModelsFallBackWithinWhatIsAllowed(t *testing.T) {
	te := newTestEnv(t)
	useLocalModel(t, te)
	te.e.MustApply(t, changeset.Request{Title: "Connect Mistral", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Provider.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ProviderSpec{Name: "mistral", Type: TypeOpenAI, BaseURL: "https://api.mistral.ai/v1", Models: []string{"mistral-small"}}),
	}}})
	te.settings(map[string]any{"defaultModel": "openai/gpt-4o-mini", "routing": map[string]any{"diagnosis": "openai/gpt-4o"}})
	owner, admin := partyOf(te.actors["owner"], ""), partyOf(te.actors["admin"], "")
	resolve := func(p party, job, asked string) string {
		t.Helper()
		r, err := te.m.resolveModel(ctx, te.e.Services, p, job, asked)
		if err != nil {
			return string(i18n.From(err).Code)
		}
		return r.Ref
	}
	if got := resolve(owner, JobChat, ""); got != "openai/gpt-4o-mini" {
		t.Errorf("without rules = %s", got)
	}

	setAccess(t, te, AccessSpec{Providers: []string{"mistral"}})
	for job, want := range map[string]string{JobChat: "mistral/mistral-small", JobDiagnosis: "mistral/mistral-small"} {
		if got := resolve(owner, job, ""); got != want {
			t.Errorf("an account that may use only Mistral, for %s = %s", job, got)
		}
	}
	if got := resolve(owner, JobChat, "openai/gpt-4o"); got != "ai.provider_not_allowed" {
		t.Errorf("asking for a provider the account may not use = %s", got)
	}

	setAccess(t, te, AccessSpec{LocalOnly: true})
	for job, want := range map[string]string{JobChat: "local/tiny-1b", JobDiagnosis: "local/tiny-1b"} {
		if got := resolve(owner, job, ""); got != want {
			t.Errorf("a local-only account, for %s = %s", job, got)
		}
	}
	if got := resolve(owner, JobChat, "mistral/mistral-small"); got != "ai.local_only" {
		t.Errorf("a local-only account asking for a provider's model = %s", got)
	}
	if got := resolve(admin, JobChat, ""); got != "openai/gpt-4o-mini" {
		t.Errorf("the server's admin, held to no account's rules = %s", got)
	}

	// The account's people get an answer from the local model without
	// picking it, and the dock shows it as the default.
	te.plans.Put(te.account, capabilities.AccountPlan{ID: "plan_pro", Name: "Pro", Features: []string{capabilities.FeatureAssistant}})
	c, body := te.do("owner", http.MethodGet, "/api/v1/ai/status", nil)
	var st Status
	if err := json.Unmarshal(body, &st); c != http.StatusOK || err != nil || !st.LocalOnly || len(st.Models) != 1 || !st.Models[0].Default || st.Models[0].Ref != "local/tiny-1b" {
		t.Errorf("the status = %d %s", c, body)
	}
	c, body = te.do("owner", http.MethodPost, "/api/v1/ai/conversations", map[string]any{})
	var d ConversationDetail
	if err := json.Unmarshal(body, &d); c != http.StatusCreated || err != nil {
		t.Fatalf("starting a conversation = %d %s", c, body)
	}
	te.chat.script(say("Hello."))
	te.ask("owner", d.ID, map[string]any{"text": "Hello"})
	if last := te.chat.models[len(te.chat.models)-1]; !last.Local || last.Ref != "local/tiny-1b" {
		t.Errorf("the answer came from %+v", last)
	}

	te.settings(map[string]any{"localOnly": true})
	if got := resolve(admin, JobDiagnosis, ""); got != "local/tiny-1b" {
		t.Errorf("the server's own local-only mode, for a routed job = %s", got)
	}
}

// With nothing allowed left, the error names the model passed over.
func TestLocalOnlyWithoutALocalModel(t *testing.T) {
	te := newTestEnv(t)
	te.settings(map[string]any{"localOnly": true, "defaultModel": "openai/gpt-4o"})
	_, err := te.m.resolveModel(ctx, te.e.Services, partyOf(te.actors["admin"], ""), JobChat, "")
	if ie := i18n.From(err); ie.Code != "ai.local_only" || ie.Params["model"] != "openai/gpt-4o" {
		t.Errorf("local-only without a local model = %v", err)
	}
}

// The server's people talk outside any account, and their status counts
// the tokens they used themselves: not an account's, nor anyone else's.
func TestTheServersPeopleSeeTheirOwnTokens(t *testing.T) {
	te := newTestEnv(t)
	te.plans.Put(te.account, capabilities.AccountPlan{ID: "plan_pro", Name: "Pro", Features: []string{capabilities.FeatureAssistant}})
	status := func(who string) Status {
		t.Helper()
		c, body := te.do(who, http.MethodGet, "/api/v1/ai/status", nil)
		var st Status
		if err := json.Unmarshal(body, &st); c != http.StatusOK || err != nil {
			t.Fatalf("the status of %s = %d %s", who, c, body)
		}
		return st
	}
	if st := status("admin"); st.UsedTokens != 0 || st.Budget != nil {
		t.Errorf("the admin's status before asking anything = %d tokens of %v", st.UsedTokens, st.Budget)
	}
	owner := te.conversation("owner", ModeAsk)
	te.chat.script(say("Hello, Olu."))
	te.ask("owner", owner.ID, map[string]any{"text": "Hello"})
	admin := te.conversation("admin", ModeAsk)
	te.chat.script(say("Hello, Ada."), say("Hello again."))
	te.ask("admin", admin.ID, map[string]any{"text": "Hello"})
	te.ask("admin", admin.ID, map[string]any{"text": "Hello again"})
	if st := status("admin"); st.UsedTokens != 240 || st.Budget != nil {
		t.Errorf("the admin's status after two answers = %d tokens of %v", st.UsedTokens, st.Budget)
	}
	if st := status("owner"); st.UsedTokens != 120 {
		t.Errorf("the account's status = %d tokens", st.UsedTokens)
	}
}
