package ai

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's own permissions, beyond its kinds' operations.
var (
	PermChat = auth.RegisterPermission("ai.chat.use",
		"Talk to the assistant, keep conversations and delete them.", store.ScopeServer, store.ScopeReseller, store.ScopeAccount)
	PermUsage = auth.RegisterPermission("ai.usage.read",
		"See how many tokens the assistant used, by account, person and model.", store.ScopeServer, store.ScopeReseller, store.ScopeAccount)
	PermMCP = auth.RegisterPermission("ai.mcp.use",
		"Use the API's tools from outside assistant apps through the MCP server.", store.ScopeServer, store.ScopeReseller, store.ScopeAccount)
	PermShell = auth.RegisterPermission("ai.shell.run",
		"Approve the shell commands the assistant proposes, which run as root.", store.ScopeServer)
	PermTerminal = auth.RegisterPermission("ai.terminal.open",
		"Open your own assistant terminal, whose program uses the API's tools with your permissions.", store.ScopeServer)
)

// localProvider is the provider name local models go by.
const localProvider = "local"

// party is who talks to the assistant: the person, and the account whose
// budget and plan they use, which is none for the server's people and for
// resellers outside their accounts.
type party struct {
	Person store.ID
	Name   string
	// Account is the account they talk as, when they are one of an
	// account's people or a reseller asking about one of their accounts.
	Account store.ID
	// Reseller is the reseller they talk as, when they resell accounts and
	// ask about none of them.
	Reseller store.ID
	// Admin says the person runs the server.
	Admin bool
}

// partyOf resolves who talks to the assistant. want is the account the
// request or its conversation is about, if any: a reseller talks as that
// account, which their grant must cover, and one of an account's people
// as it, which their grants must cover. One of the people of several
// accounts who names none talks as the first of them.
func partyOf(a *auth.Actor, want store.ID) party {
	p := party{Person: a.Person(), Name: a.Name}
	if a.Type != auth.ActorUser && a.UserName != "" {
		p.Name = a.UserName
	}
	server := false
	var accounts []store.ID
	for _, g := range a.Grants {
		switch g.Scope.Level {
		case store.ScopeServer:
			server = true
			if g.Role == auth.RoleAdmin {
				p.Admin = true
			}
		case store.ScopeReseller:
			if p.Reseller == "" {
				p.Reseller = g.Scope.ID
			}
		case store.ScopeAccount:
			accounts = append(accounts, g.Scope.ID)
		}
	}
	switch {
	case server:
		p.Reseller = ""
	case want != "":
		p.Account, p.Reseller = want, ""
	case p.Reseller != "":
	case len(accounts) > 0:
		slices.Sort(accounts)
		p.Account = accounts[0]
	}
	return p
}

// scope is where the person's use of the assistant is authorized.
func (p party) scope() store.Scope {
	switch {
	case p.Account != "":
		return store.AccountScope(p.Account)
	case p.Reseller != "":
		return store.ResellerScope(p.Reseller)
	}
	return store.ServerScope()
}

// authorize checks the person may use the assistant as the account they
// name, if any: the permission, the account's plan, which must turn the
// assistant on, and the account's access, which mustn't turn it off.
func (m *Module) authorize(ctx context.Context, svc *modules.Services, perm auth.Permission, account store.ID) (*auth.Actor, party, error) {
	actor, err := api.Actor(ctx)
	if err != nil {
		return nil, party{}, err
	}
	p := partyOf(actor, account)
	if err := api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: p.scope()}); err != nil {
		return nil, p, err
	}
	if err := m.allowedByPlan(ctx, svc, p); err != nil {
		return nil, p, err
	}
	if p.Account != "" {
		acc, err := accessOf(ctx, svc.Store, p.Account)
		if err != nil {
			return nil, p, err
		}
		if acc != nil && acc.Disabled {
			return nil, p, ErrAccessDisabled.New()
		}
	}
	return actor, p, nil
}

// authorizeIn authorizes the use of one of the person's conversations as
// the account it was started in. A conversation that is someone else's,
// or gone, authorizes as the person's own party, and ownConversation then
// answers that it is gone.
func (m *Module) authorizeIn(ctx context.Context, svc *modules.Services, perm auth.Permission, id store.ID) (*auth.Actor, party, error) {
	account := store.ID("")
	if actor, err := api.Actor(ctx); err == nil {
		if c, err := m.records().Conversation(ctx, id); err == nil && c.User == actor.Person() {
			account = c.Account
		}
	}
	return m.authorize(ctx, svc, perm, account)
}

// assistantActor is who the assistant acts as: the person, through the
// assistant, for one conversation, with only the grants the conversation
// has, and whether a reseller's grant gave way (assistantGrants). It never
// counts as having confirmed who it is, so whatever needs that is left to
// the person.
func (m *Module) assistantActor(ctx context.Context, svc *modules.Services, person *auth.Actor, p party, model resolvedModel, conv store.ID) (*auth.Actor, bool, error) {
	grants, narrowed, err := m.assistantGrants(ctx, svc, person, p, model)
	if err != nil {
		return nil, false, err
	}
	a := person.Clone()
	a.Type, a.ID, a.Name, a.Source = auth.ActorAssistant, conv, "assistant", auth.SourceAssistant
	a.User = person.Person()
	if person.Type == auth.ActorUser {
		a.UserName = person.Name
	}
	a.Grants = grants
	a.SteppedUpAt = time.Time{}
	return a, narrowed, nil
}

// assistantGrants are the person's grants as the assistant has them in a
// conversation, which reach no further than the rules that were checked
// for it:
//
//   - talking as an account, as one of its people or a reseller who named
//     it does, the grants that reach the account, on it alone, a grant on
//     a reseller as the account's owner, as an API token narrowed to
//     accounts has it, so the conversation reaches none of the person's
//     other accounts, whose plans and rules for the assistant weren't
//     checked;
//   - talking as a reseller, the grants on the reseller and its accounts,
//     but for the accounts whose rules keep the conversation's model away
//     (allowsModel). A grant on a reseller reaches all its accounts, so
//     while one of them keeps the model away, the grant gives way to
//     grants on the accounts that don't, and narrowed says so;
//   - talking as the server, every grant: the server's people talk outside
//     any account, held to the server's own settings.
func (m *Module) assistantGrants(ctx context.Context, svc *modules.Services, person *auth.Actor, p party, model resolvedModel) (grants []auth.Grant, narrowed bool, err error) {
	var authz auth.Authorizer
	if svc != nil {
		authz = svc.Authorizer
	}
	var out []auth.Grant
	switch {
	case p.Account != "":
		account := store.AccountScope(p.Account)
		for _, g := range person.Grants {
			ok, err := covers(ctx, authz, g.Scope, account)
			if err != nil {
				return nil, false, err
			}
			if ok {
				out = append(out, onAccount(g, p.Account))
			}
		}
		return out, false, nil
	case p.Reseller == "":
		for _, g := range person.Grants {
			out = append(out, g.Clone())
		}
		return out, false, nil
	}
	kept, err := keptAway(ctx, svc.Store, model)
	if err != nil {
		return nil, false, err
	}
	for _, g := range person.Grants {
		switch g.Scope.Level {
		case store.ScopeAccount:
			if !kept[g.Scope.ID] {
				out = append(out, g.Clone())
			}
		case store.ScopeReseller:
			blocked := false
			for id := range kept {
				ok, err := covers(ctx, authz, g.Scope, store.AccountScope(id))
				if err != nil {
					return nil, false, err
				}
				blocked = blocked || ok
			}
			if !blocked {
				out = append(out, g.Clone())
				continue
			}
			narrowed = true
			accounts, err := accountsOf(ctx, authz, g)
			if err != nil {
				return nil, false, err
			}
			for _, id := range accounts {
				if !kept[id] {
					out = append(out, onAccount(g, id))
				}
			}
		}
	}
	return out, narrowed, nil
}

// covers says whether a grant on outer reaches inner, as the authorizer
// decides: without one that can tell, a grant reaches its own scope, and
// one on the server everything.
func covers(ctx context.Context, authz auth.Authorizer, outer, inner store.Scope) (bool, error) {
	if outer == inner || outer.Level == store.ScopeServer {
		return true, nil
	}
	if gc, ok := authz.(auth.GrantChecker); ok {
		return gc.Covers(ctx, outer, inner)
	}
	return false, nil
}

// onAccount is a grant narrowed to one account it reaches: a grant on the
// server or a reseller becomes the account owner's there, as an API
// token's does.
func onAccount(g auth.Grant, account store.ID) auth.Grant {
	on := g.Clone()
	on.Scope = store.AccountScope(account)
	if on.Role == auth.RoleAdmin || on.Role == auth.RoleReseller {
		on.Role = auth.RoleOwner
	}
	return on
}

// accountsOf lists the accounts a grant on a reseller reaches, none when
// the authorizer can't tell.
func accountsOf(ctx context.Context, authz auth.Authorizer, g auth.Grant) ([]store.ID, error) {
	sa, ok := authz.(auth.ScopeAuthorizer)
	if !ok {
		return nil, nil
	}
	scopes, _, err := sa.Scopes(ctx, &auth.Actor{Grants: []auth.Grant{g}}, "")
	if err != nil {
		return nil, err
	}
	var out []store.ID
	for _, sc := range scopes {
		if sc.Level == store.ScopeAccount {
			out = append(out, sc.ID)
		}
	}
	return out, nil
}

// keptAway are the accounts whose access keeps a model away from them.
func keptAway(ctx context.Context, rd store.Reader, model resolvedModel) (map[store.ID]bool, error) {
	out := map[store.ID]bool{}
	q := store.Query{Kind: Access.Name(), Limit: store.MaxLimit}
	for {
		list, next, err := Access.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, acc := range list {
			if !acc.Deleted() && !acc.Spec.allowsModel(model) {
				out[acc.Spec.Account] = true
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// outsideApp is the model of an outside assistant app, as accounts' rules
// hold the MCP server to them: one the panel doesn't run, so neither the
// local model nor one of its providers'.
var outsideApp = resolvedModel{Ref: "outside app"}

// allowsModel says whether an account's access lets a model reach the
// account: none while the assistant is off for it, only the local model
// while it is kept to local models, and only its providers' models while
// it names some.
func (a *AccessSpec) allowsModel(model resolvedModel) bool {
	switch {
	case a == nil:
		return true
	case a.Disabled:
		return false
	case model.Local:
		return true
	case a.LocalOnly:
		return false
	}
	return len(a.Providers) == 0 || slices.Contains(a.Providers, model.Provider)
}

// allowedByPlan refuses the assistant to the people of an account whose
// hosting plan doesn't turn it on. Without hosting, or for an account on
// no plan, nothing is held back.
func (m *Module) allowedByPlan(ctx context.Context, svc *modules.Services, p party) error {
	if p.Account == "" {
		return nil
	}
	plans, err := capabilities.Plans.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	plan, has, err := plans.Plan(ctx, svc.Store, p.Account)
	if err != nil {
		return err
	}
	if has && !plan.Has(capabilities.FeatureAssistant) {
		return plan.NotInPlan(capabilities.FeatureAssistant)
	}
	return nil
}

// accessOf reads an account's assistant access, nil when it has none.
func accessOf(ctx context.Context, rd store.Reader, account store.ID) (*AccessSpec, error) {
	list, _, err := Access.List(ctx, rd, store.Query{Kind: Access.Name(), Index: map[string]string{"account": string(account)}, Limit: 1})
	if err != nil || len(list) == 0 || list[0].Deleted() {
		return nil, err
	}
	return &list[0].Spec, nil
}

// noBudget is the budget of an account nothing limits.
const noBudget = -1

// budget is how many tokens an account may use this month: the smaller
// of its plan's and its access's, or noBudget. A plan's limit of 0 allows
// none, as limits do.
func (m *Module) budget(ctx context.Context, svc *modules.Services, account store.ID) (int64, error) {
	limit := int64(noBudget)
	if plans, err := capabilities.Plans.Get(svc.Capabilities); err == nil {
		plan, has, err := plans.Plan(ctx, svc.Store, account)
		if err != nil {
			return 0, err
		}
		if n, ok := plan.Limits[meterTokens]; has && ok && n >= 0 {
			limit = n
		}
	}
	acc, err := accessOf(ctx, svc.Store, account)
	if err != nil {
		return 0, err
	}
	if acc != nil && acc.MonthlyTokens > 0 && (limit == noBudget || acc.MonthlyTokens < limit) {
		limit = acc.MonthlyTokens
	}
	return limit, nil
}

// budgetOf is an account's budget as answers show it: none when nothing
// limits it.
func (m *Module) budgetOf(ctx context.Context, svc *modules.Services, account store.ID) (*int64, error) {
	limit, err := m.budget(ctx, svc, account)
	if err != nil || limit == noBudget {
		return nil, err
	}
	return &limit, nil
}

// checkBudget refuses an account that used its tokens for the month.
func (m *Module) checkBudget(ctx context.Context, svc *modules.Services, p party) error {
	if p.Account == "" {
		return nil
	}
	limit, err := m.budget(ctx, svc, p.Account)
	if err != nil || limit == noBudget {
		return err
	}
	used, err := m.records().Tokens(ctx, p.Account, monthStart(m.clock()))
	if err != nil {
		return err
	}
	if used >= limit {
		return ErrBudgetSpent.New("budget", strconv.FormatInt(limit, 10))
	}
	return nil
}

// resolvedModel is a model a job runs on: a provider's, or a local one.
type resolvedModel struct {
	// Ref is how people choose it: provider/model, or local/name.
	Ref      string
	Provider string
	Model    string
	Type     string
	BaseURL  string
	APIKey   string
	// Addon and Settings are an add-on provider's name and settings.
	Addon    string
	Settings map[string]string
	Local    bool
	// Context is how many tokens of context the model keeps, when Racksail
	// decides it: the local model's.
	Context int
}

// resolveModel picks the model for a job: the one asked for, the job's
// route, the default model, then the first provider's first model, then
// the local model; within what the server and the account allow. A model
// asked for that they don't allow is refused; a route or default model
// they don't allow is passed over for one they do, so a local-only
// account answers with the local model whatever the server's default.
func (m *Module) resolveModel(ctx context.Context, svc *modules.Services, p party, job, asked string) (resolvedModel, error) {
	s := m.settingsOf(ctx)
	var acc *AccessSpec
	if p.Account != "" {
		a, err := accessOf(ctx, svc.Store, p.Account)
		if err != nil {
			return resolvedModel{}, err
		}
		acc = a
	}
	localOnly := s.LocalOnly || (acc != nil && acc.LocalOnly)
	allowed := func(provider string) bool {
		if provider == localProvider {
			return true
		}
		if localOnly {
			return false
		}
		return acc == nil || len(acc.Providers) == 0 || slices.Contains(acc.Providers, provider)
	}
	provs, _, err := Provider.List(ctx, svc.Store, store.Query{Kind: Provider.Name(), Limit: 100})
	if err != nil {
		return resolvedModel{}, err
	}
	local, err := singleLocal(ctx, svc.Store)
	if err != nil {
		return resolvedModel{}, err
	}
	lookup := func(ref string) (resolvedModel, error) {
		provider, model, _ := strings.Cut(ref, "/")
		if provider == localProvider {
			if local == nil || local.Spec.Model == "" {
				return resolvedModel{}, ErrLocalUnavailable.New()
			}
			mod, err := Model.Get(ctx, svc.Store, local.Spec.Model)
			if err != nil {
				return resolvedModel{}, ErrLocalUnavailable.New()
			}
			return resolvedModel{Ref: localProvider + "/" + mod.Spec.Name, Provider: localProvider, Model: mod.Spec.Name, Type: localProvider, Local: true,
				Context: contextLength(local.Spec, mod.Spec)}, nil
		}
		for _, pr := range provs {
			if pr.Spec.Name != provider || pr.Deleted() || pr.Spec.Disabled {
				continue
			}
			if model == "" {
				model = pr.Spec.Models[0]
			}
			if !slices.Contains(pr.Spec.Models, model) {
				return resolvedModel{}, ErrModelRef.New("model", ref)
			}
			if !allowed(provider) {
				if localOnly {
					return resolvedModel{}, ErrLocalOnly.New("model", ref)
				}
				return resolvedModel{}, ErrProviderNotAllowed.New("provider", provider)
			}
			return resolvedModel{Ref: provider + "/" + model, Provider: provider, Model: model, Type: pr.Spec.Type,
				BaseURL: pr.Spec.endpoint(), APIKey: pr.Spec.APIKey, Addon: pr.Spec.Addon, Settings: pr.Spec.Settings}, nil
		}
		return resolvedModel{}, ErrModelRef.New("model", ref)
	}
	if asked != "" {
		return lookup(asked)
	}
	// refused is the first model passed over, which the error names when
	// nothing allowed is left.
	refused := ""
	try := func(ref string) bool {
		provider, _, _ := strings.Cut(ref, "/")
		if allowed(provider) {
			return true
		}
		if refused == "" {
			refused = ref
		}
		return false
	}
	for _, ref := range []string{s.Routing.of(job), s.DefaultModel} {
		if ref != "" && try(ref) {
			return lookup(ref)
		}
	}
	for _, pr := range provs {
		if pr.Deleted() || pr.Spec.Disabled || len(pr.Spec.Models) == 0 {
			continue
		}
		if ref := pr.Spec.Name + "/" + pr.Spec.Models[0]; try(ref) {
			return lookup(ref)
		}
	}
	if local != nil && local.Spec.Model != "" {
		return lookup(localProvider)
	}
	switch {
	case refused != "" && localOnly:
		return resolvedModel{}, ErrLocalOnly.New("model", refused)
	case refused != "":
		provider, _, _ := strings.Cut(refused, "/")
		return resolvedModel{}, ErrProviderNotAllowed.New("provider", provider)
	}
	return resolvedModel{}, ErrNoModel.New()
}

// chatterFor makes the client of a model.
func (m *Module) chatterFor(ctx context.Context, r resolvedModel) (Chatter, error) {
	m.mu.Lock()
	custom := m.chatters
	m.mu.Unlock()
	if custom != nil {
		return custom(ctx, r)
	}
	if r.Local {
		return localChatter{openAI: &openAI{name: "The local model", baseURL: "http://local/v1", client: localHTTP()}}, nil
	}
	key := ""
	if r.APIKey != "" {
		svc := m.services()
		if svc == nil || svc.Secrets == nil {
			return nil, errors.New("the provider's API key can't be read")
		}
		raw, err := svc.Secrets.Get(ctx, secrets.Ref(r.APIKey))
		if err != nil {
			return nil, err
		}
		key = strings.TrimSpace(string(raw))
	}
	client := providerHTTP()
	switch r.Type {
	case TypeAddon:
		return m.openAddon(ctx, r, key)
	case TypeAnthropic:
		return &anthropic{name: r.Provider, baseURL: r.BaseURL, apiKey: key, client: client}, nil
	case TypeGemini:
		return &gemini{name: r.Provider, baseURL: r.BaseURL, apiKey: key, client: client}, nil
	}
	return &openAI{name: r.Provider, baseURL: r.BaseURL, apiKey: key, client: client, usageOption: true, completionTokens: officialOpenAI(r.BaseURL)}, nil
}

// localTimeout bounds how long the local service may take to start and
// begin an answer: loading a large model from disk takes a while.
const localTimeout = 3 * time.Minute
