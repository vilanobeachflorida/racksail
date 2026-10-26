package hosting

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's operations beyond those of its kinds: meters, an account's
// usage, the business overview, and the provisioning API billing systems
// open and change accounts with.

const tag = "Hosting"

// Errors of the API.
var (
	ErrNoPlan = i18n.Define("hosting.no_such_plan", http.StatusUnprocessableEntity, "There is no plan {plan} for this account: name one by its ID or its code.")
	// ErrServiceAmbiguous refuses a service reference several accounts
	// have, as two billing systems that number their services alike do.
	ErrServiceAmbiguous = i18n.Define("hosting.service_ambiguous", http.StatusConflict, "{count} accounts have the service reference {service}. Name the billing system with system=, or the account by its ID or short name.")
)

// MeterInfo is a meter plans can limit.
type MeterInfo struct {
	capabilities.UsageMeter
	// Module is the module that measures it.
	Module string `json:"module" doc:"The module that measures it"`
	// Available says the module is on, so the meter is measured.
	Available bool `json:"available" doc:"Whether the module that measures it is on, so it is measured"`
}

type metersInput struct {
	Scope string `query:"scope" doc:"Whose plans the meters are for: server, the default, or reseller:<id>"`
}

type metersOutput struct {
	Body struct {
		Meters []MeterInfo `json:"meters" doc:"Every meter plans can limit, those of modules that are off included"`
	}
}

type usageInput struct {
	Account store.ID `path:"account" doc:"The account"`
	Days    int      `query:"days" minimum:"1" maximum:"400" default:"30" doc:"How many days of history to answer with"`
}

// AccountUsage is what an account uses, now and over the days asked for.
type AccountUsage struct {
	Account store.ID    `json:"account" doc:"The account"`
	Lines   []UsageLine `json:"lines" doc:"The account's usage of every meter it has a limit on or was measured on"`
	// Resources are what the account's slice uses now.
	Resources ResourceUsage `json:"resources" doc:"What the account's processes use now"`
	// History is the highest value of each day, by meter.
	History map[string][]DayValue `json:"history" doc:"The highest usage of each day, by meter"`
	At      *time.Time            `json:"at,omitempty" doc:"When the account was last measured"`
}

// ResourceUsage is what an account's slice uses.
type ResourceUsage struct {
	MemoryBytes  int64 `json:"memoryBytes" doc:"Memory its processes use, in bytes"`
	CPUSeconds   int64 `json:"cpuSeconds" doc:"CPU time its processes used since the slice started, in seconds"`
	Processes    int64 `json:"processes" doc:"Processes and threads it runs"`
	IOReadBytes  int64 `json:"ioReadBytes" doc:"What it read from disk since the slice started, in bytes"`
	IOWriteBytes int64 `json:"ioWriteBytes" doc:"What it wrote to disk since the slice started, in bytes"`
}

type usageOutput struct {
	Body AccountUsage
}

// Overview is the hosting business at a glance.
type Overview struct {
	Accounts   int `json:"accounts" doc:"How many accounts have hosting"`
	Active     int `json:"active" doc:"How many are active"`
	Suspended  int `json:"suspended" doc:"How many are suspended"`
	Terminated int `json:"terminated" doc:"How many are terminated, waiting for their data to be removed"`
	Throttled  int `json:"throttled" doc:"How many are slowed down"`
	// OverLimit counts accounts over at least one limit.
	OverLimit int `json:"overLimit" doc:"How many are over at least one limit"`
	Warning   int `json:"warning" doc:"How many are close to at least one limit"`
	// RemovingSoon are terminated accounts removed within a week.
	RemovingSoon []store.ID `json:"removingSoon,omitempty" doc:"Terminated accounts whose data is removed within a week"`
}

type overviewOutput struct {
	Body Overview
}

// ProvisionInput opens an account on a plan, as a billing system does when
// a customer orders hosting.
type ProvisionInput struct {
	Slug string `json:"slug" minLength:"3" maxLength:"16" pattern:"^[a-z][a-z0-9]*$" doc:"The account's short name, which is also its Linux user" example:"acme"`
	Name string `json:"name" minLength:"1" maxLength:"128" doc:"What the account is called, such as the customer's name" example:"Acme Inc."`
	// Plan is a plan's ID or its code.
	Plan string `json:"plan" minLength:"1" maxLength:"64" doc:"The plan, by its ID or its code" example:"starter"`
	// Reseller opens the account as one of the reseller's customers; a
	// reseller's own token leaves it out.
	Reseller  store.ID          `json:"reseller,omitempty" doc:"The reseller whose customer the account is; left out, the server's own, or the reseller's for a reseller's token"`
	Contact   Contact           `json:"contact,omitzero" doc:"Who customer emails go to"`
	Owner     *api.AccountOwner `json:"owner,omitempty" doc:"A user to own the account; the billing system then gets them a sign-in link with POST /api/v1/core/users/{id}/link"`
	Billing   BillingRef        `json:"billing,omitzero" doc:"Where the billing system keeps the account, so it can find it again by its service"`
	Overrides map[string]int64  `json:"overrides,omitempty" doc:"Limits that differ from the plan's for this account, by meter"`
	Note      string            `json:"note,omitempty" maxLength:"1000" doc:"Notes for the people who run the server"`
	// NoWelcome leaves out the welcome email, as when the billing system
	// sends its own.
	NoWelcome bool `json:"noWelcome,omitempty" doc:"Leave out the welcome email, as when the billing system sends one of its own"`
}

type provisionInput struct {
	api.ChangeParams
	Body ProvisionInput
}

// Provisioned is an account opened through the provisioning API.
type Provisioned struct {
	ChangeSet *changeset.ChangeSet `json:"changeSet" doc:"The change set that opens the account with its hosting and owner, together"`
	Account   store.ID             `json:"account" doc:"The new account"`
	Customer  store.ID             `json:"customer" doc:"The account as a hosting customer: its plan, state and usage"`
	Owner     store.ID             `json:"owner,omitempty" doc:"Its owner, when one was asked for"`
}

type provisionOutput struct {
	Status int
	Body   Provisioned
}

type refInput struct {
	Ref    string `path:"ref" minLength:"1" maxLength:"140" doc:"The account: its ID, its customer record's ID, its short name, or service:<reference> for the billing system's reference of its service" example:"service:7781"`
	System string `query:"system" maxLength:"64" doc:"For service:<reference>, the billing system that opened the account, as it named itself in billing.system; only its accounts match" example:"fossbilling"`
}

// ProvisionedAccount is an account as a billing system sees it.
type ProvisionedAccount struct {
	Account    store.ID      `json:"account" doc:"The account's ID"`
	Slug       string        `json:"slug" doc:"Its short name"`
	Name       string        `json:"name" doc:"What it is called"`
	Reseller   store.ID      `json:"reseller,omitempty" doc:"The reseller whose customer it is"`
	Customer   store.ID      `json:"customer" doc:"The account as a hosting customer: its plan, state and usage"`
	State      State         `json:"state" enum:"active,suspended,terminated" doc:"Where it is in its life as a customer"`
	Plan       PlanSummary   `json:"plan" doc:"The plan it is on"`
	Billing    BillingRef    `json:"billing,omitzero" doc:"Where the billing system keeps it"`
	Suspension *Suspension   `json:"suspension,omitempty" doc:"Why it is suspended, while it is"`
	RemoveAt   *time.Time    `json:"removeAt,omitempty" doc:"When a terminated account is removed for good"`
	Usage      []UsageLine   `json:"usage,omitempty" doc:"Its usage, as last measured"`
	Owners     []AccountUser `json:"owners,omitempty" doc:"Its owners, who a billing system signs in to the panel with POST /api/v1/core/users/{id}/link"`
	PanelURL   string        `json:"panelUrl,omitempty" doc:"Where its people sign in"`
}

// AccountUser is one of an account's people.
type AccountUser struct {
	ID       store.ID `json:"id" doc:"The user"`
	Username string   `json:"username" doc:"What they sign in with"`
	Email    string   `json:"email,omitempty" doc:"Their email address"`
}

type provisionedOutput struct {
	Body ProvisionedAccount
}

// AccountChange is a change a billing system makes to an account.
type AccountChange struct {
	Action        string           `json:"action" enum:"suspend,unsuspend,terminate,reinstate,change_plan" doc:"What to do: suspend or unsuspend it, terminate or reinstate it, or move it to another plan"`
	Reason        SuspensionReason `json:"reason,omitempty" enum:"billing,over_limit,abuse,requested,other" doc:"Why it is suspended; billing when left out"`
	Message       string           `json:"message,omitempty" maxLength:"500" doc:"What the customer, and visitors of a suspended account's sites, are told"`
	RetentionDays int              `json:"retentionDays,omitempty" minimum:"0" maximum:"3650" doc:"How many days a terminated account's data is kept; the module's setting when left out"`
	Plan          string           `json:"plan,omitempty" maxLength:"64" doc:"The plan to move to, by its ID or its code"`
}

type resellerRemovalInput struct {
	api.ChangeParams
	ID store.ID `path:"id" doc:"The reseller"`
}

type changeInput struct {
	api.ChangeParams
	Ref    string `path:"ref" minLength:"1" maxLength:"140" doc:"The account: its ID, its customer record's ID, its short name, or service:<reference> for the billing system's reference of its service" example:"service:7781"`
	System string `query:"system" maxLength:"64" doc:"For service:<reference>, the billing system that opened the account, as it named itself in billing.system; only its accounts match" example:"fossbilling"`
	Body   AccountChange
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)

	op := huma.Operation{
		OperationID: "listHostingMeters", Method: http.MethodGet, Path: api.Prefix + "/hosting/meters", Tags: []string{tag}, Security: api.Protected,
		Summary: "List the meters plans can limit",
		Description: "Lists what plans can set limits on: the account's disk space, measured by the hosting module, and what each module " +
			"whose resources plans limit measures, such as web.sites or mail.storage, with whether that module is on. Plans may name meters of modules that are off.",
	}
	api.Describe(&op, api.Info{Kind: Plan.Name(), Operation: "meters", Permission: "hosting.plan.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *metersInput) (*metersOutput, error) {
		scope := store.ServerScope()
		if in.Scope != "" {
			s, err := store.ParseScope(in.Scope)
			if err != nil || (s.Level != store.ScopeServer && s.Level != store.ScopeReseller) {
				return nil, i18n.Invalid(i18n.Field("scope", i18n.ErrBadValue, "reason", "use server or reseller:<id>"))
			}
			scope = s
		}
		if err := api.Authorize(ctx, m.services().Authorizer, "hosting.plan.read", auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		out := &metersOutput{}
		out.Body.Meters = m.meterInfo()
		return out, nil
	})

	op = huma.Operation{
		OperationID: "getHostingAccountUsage", Method: http.MethodGet, Path: api.Prefix + "/hosting/accounts/{account}/usage", Tags: []string{tag}, Security: api.Protected,
		Summary: "Get an account's usage",
		Description: "Answers with what an account uses of each meter its plan limits or that was measured, against its limits, what its processes " +
			"use now, and the highest usage of each day for the days asked for. The hosting module measures every account on its interval.",
	}
	api.Describe(&op, api.Info{Kind: Customer.Name(), Operation: "usage", Permission: "hosting.customer.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *usageInput) (*usageOutput, error) {
		svc := m.services()
		sub, err := customerOf(ctx, svc.Store, in.Account)
		if err != nil {
			return nil, err
		}
		if sub == nil {
			return nil, store.ErrNotFound.New("what", "The hosting of account "+string(in.Account))
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, sub.Meta); err != nil {
			return nil, err
		}
		usage, err := m.accountUsage(ctx, sub, in.Days)
		if err != nil {
			return nil, err
		}
		return &usageOutput{Body: usage}, nil
	})

	op = huma.Operation{
		OperationID: "getHostingOverview", Method: http.MethodGet, Path: api.Prefix + "/hosting/overview", Tags: []string{tag}, Security: api.Protected,
		Summary: "Get the hosting business at a glance",
		Description: "Counts the accounts with hosting the caller may see, by where they are in their life as customers and how they stand against " +
			"their limits, and lists the terminated ones whose data is removed within a week.",
	}
	api.Describe(&op, api.Info{Kind: Customer.Name(), Operation: "overview", Permission: "hosting.customer.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*overviewOutput, error) {
		o, err := m.overview(ctx)
		if err != nil {
			return nil, err
		}
		return &overviewOutput{Body: o}, nil
	})

	op = huma.Operation{
		OperationID: "provisionHostingAccount", Method: http.MethodPost, Path: api.Prefix + "/hosting/provisioning/accounts", Tags: []string{tag}, Security: api.Protected,
		Summary: "Open an account on a plan",
		Description: "Opens an account as a hosting customer on a plan, named by its ID or its code, and optionally an owner, in one change set, " +
			"as a billing system does when a customer orders hosting. The account's slice gets the plan's limits, and the customer a welcome email. " +
			"Admins open accounts for anyone; resellers for themselves. With dryRun=true the answer is the preview and nothing is added. " +
			"A retry with the first request's Idempotency-Key answers with the same account.",
		Responses: api.ChangeResponses(a, typeOfProvisioned, "The preview, for a dry run", "The account's change set, applied to the settings, with what it opened"),
	}
	api.Describe(&op, api.Info{Kind: Customer.Name(), Operation: "provision", Permission: "core.account.create", Risk: store.RiskLow, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *provisionInput) (*provisionOutput, error) {
		return m.provision(ctx, in)
	})

	op = huma.Operation{
		OperationID: "getHostingProvisionedAccount", Method: http.MethodGet, Path: api.Prefix + "/hosting/provisioning/accounts/{ref}", Tags: []string{tag}, Security: api.Protected,
		Summary: "Find an account as a billing system knows it",
		Description: "Finds an account by its ID, its customer record's ID, its short name, or service:<reference>, the billing system's reference of its service, " +
			"and answers with its state, plan, usage, owners and where its people sign in. A service reference finds the accounts the caller may see whose billing " +
			"system gave it, narrowed to one billing system with system=; when it finds several, the answer is hosting.service_ambiguous rather than any one of them.",
	}
	api.Describe(&op, api.Info{Kind: Customer.Name(), Operation: "find", Permission: "hosting.customer.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *refInput) (*provisionedOutput, error) {
		sub, err := m.findAccount(ctx, in.Ref, in.System)
		if err != nil {
			return nil, err
		}
		view, err := m.provisionedView(ctx, sub)
		if err != nil {
			return nil, err
		}
		return &provisionedOutput{Body: view}, nil
	})

	op = huma.Operation{
		OperationID: "changeHostingProvisionedAccount", Method: http.MethodPost, Path: api.Prefix + "/hosting/provisioning/accounts/{ref}", Tags: []string{tag}, Security: api.Protected,
		Summary: "Suspend, unsuspend, terminate, reinstate or move an account",
		Description: "Changes an account found as for GET, as a billing system does when an invoice is overdue or paid, a service is cancelled or upgraded: " +
			"suspend, unsuspend, terminate, reinstate, or change_plan with the plan's ID or code. Each is a change set like the customer's own actions, " +
			"previewed with dryRun=true and undone the same way.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the settings"),
	}
	api.Describe(&op, api.Info{Kind: Customer.Name(), Operation: "change", Permission: "hosting.customer.update", Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *changeInput) (*api.ChangeSetOutput, error) {
		return api.SubmitFunc(ctx, m.services().Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			sub, err := m.findAccount(ctx, in.Ref, in.System)
			if err != nil {
				return changeset.Request{}, err
			}
			return m.changeRequest(ctx, sub, in.Body)
		})
	})

	op = huma.Operation{
		OperationID: "removeHostingReseller", Method: http.MethodPost, Path: api.Prefix + "/hosting/resellers/{id}/removal", Tags: []string{tag}, Security: api.Protected,
		Summary: "Remove a reseller with everything it has",
		Description: "Removes a reseller together with everything that belongs to it, in one change set: its plans, customer emails, notices and billing connections, " +
			"its theme and rules and its people first, then the reseller itself, whose name servers' records and addresses are released. A reseller that still has " +
			"accounts can't be removed; move or remove them first. A plain delete of a reseller that still has any of these is refused. With dryRun=true the answer " +
			"is the preview and nothing is removed, and undoing the change set puts it all back.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the settings"),
	}
	api.Describe(&op, api.Info{Kind: Reseller.Name(), Operation: "removal", Permission: "hosting.reseller.delete", Risk: store.RiskHigh, DryRun: true, Destructive: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *resellerRemovalInput) (*api.ChangeSetOutput, error) {
		return api.SubmitFunc(ctx, m.services().Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			svc := m.services()
			target := auth.Target{Scope: store.ResellerScope(in.ID), Object: in.ID}
			if err := api.Authorize(ctx, svc.Authorizer, "hosting.reseller.delete", target); err != nil {
				return changeset.Request{}, err
			}
			r, err := Reseller.Get(ctx, svc.Store, in.ID)
			if err == nil && r.Deleted() {
				err = store.ErrNotFound.New("what", "The reseller "+string(in.ID))
			}
			if err != nil {
				return changeset.Request{}, err
			}
			return resellerRemoval(ctx, svc.Store, svc.Kinds, r)
		})
	})

	m.registerPreview(a)
}

var typeOfProvisioned = reflect.TypeFor[Provisioned]()

// meterInfo describes every meter plans can limit.
func (m *Module) meterInfo() []MeterInfo {
	svc := m.services()
	available := map[string]bool{"hosting": true}
	if svc != nil {
		for _, p := range capabilities.Usage.All(svc.Capabilities) {
			available[p.Module] = true
		}
	}
	var out []MeterInfo
	for _, meter := range m.meters().list() {
		module, _, _ := strings.Cut(meter.Name, ".")
		out = append(out, MeterInfo{UsageMeter: meter, Module: module, Available: available[module]})
	}
	return out
}

// accountUsage gathers what an account uses.
func (m *Module) accountUsage(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], days int) (AccountUsage, error) {
	svc := m.services()
	if days <= 0 {
		days = 30
	}
	out := AccountUsage{Account: sub.Scope.ID, History: map[string][]DayValue{}}
	limits := sub.Status.Limits
	if plan, err := Plan.Get(ctx, svc.Store, sub.Spec.Plan); err == nil {
		limits = sub.Spec.Limits(plan.Spec)
	}
	lines, at, err := m.usageLines(ctx, sub, limits)
	if err != nil {
		return out, err
	}
	out.Lines, out.At = lines, at
	if out.Lines == nil {
		out.Lines = []UsageLine{}
	}
	usage := m.usageStore()
	latest, err := usage.Latest(ctx, sub.Scope.ID)
	if err != nil {
		return out, err
	}
	out.Resources = ResourceUsage{
		MemoryBytes: latest[MeterMemory].Value, CPUSeconds: latest[MeterCPU].Value, Processes: latest[MeterProcesses].Value,
		IOReadBytes: latest[MeterIORead].Value, IOWriteBytes: latest[MeterIOWrite].Value,
	}
	since := time.Now().UTC().AddDate(0, 0, -days)
	for meter := range latest {
		history, err := usage.History(ctx, sub.Scope.ID, meter, since)
		if err != nil {
			return out, err
		}
		out.History[meter] = history
	}
	return out, nil
}

// overview counts the accounts the caller may see.
func (m *Module) overview(ctx context.Context) (Overview, error) {
	svc := m.services()
	var o Overview
	q := store.Query{Kind: Customer.Name(), Limit: store.MaxLimit}
	soon := time.Now().UTC().Add(7 * 24 * time.Hour)
	for {
		page, err := api.List(ctx, svc.Authorizer, svc.Store, q)
		if err != nil {
			return o, err
		}
		for _, r := range page.Items {
			sub, err := Customer.Decode(r)
			if err != nil || sub.Deleted() {
				continue
			}
			o.Accounts++
			switch sub.Spec.effectiveState() {
			case StateSuspended:
				o.Suspended++
			case StateTerminated:
				o.Terminated++
				if sub.Status.RemoveAt != nil && sub.Status.RemoveAt.Before(soon) {
					o.RemovingSoon = append(o.RemovingSoon, sub.Scope.ID)
				}
			default:
				o.Active++
			}
			if sub.Spec.Throttle != nil {
				o.Throttled++
			}
			over, warn := false, false
			for _, l := range sub.Status.Usage {
				over = over || l.Level == LevelOver
				warn = warn || l.Level == LevelWarning
			}
			switch {
			case over:
				o.OverLimit++
			case warn:
				o.Warning++
			}
		}
		if page.Next == "" {
			return o, nil
		}
		q.Cursor = page.Next
	}
}

// expectedFor is how long an account a reseller opens is taken to be
// theirs before it is stored, which covers a preview applied later.
const expectedFor = time.Hour

// provision opens an account with its customer, and an owner when one
// is asked for, in one change set.
func (m *Module) provision(ctx context.Context, in *provisionInput) (*provisionOutput, error) {
	svc := m.services()
	actor, err := api.Actor(ctx)
	if err != nil {
		return nil, err
	}
	if earlier, err := api.Replayed(ctx, svc.Pipeline, in.ChangeParams); earlier != nil || err != nil {
		if err != nil {
			return nil, err
		}
		return &provisionOutput{Status: earlier.Status, Body: provisioned(earlier.Body)}, nil
	}
	b := in.Body
	reseller := b.Reseller
	if reseller == "" {
		reseller = resellerOf(actor)
	}
	seller := store.ServerScope()
	if reseller != "" {
		seller = store.ResellerScope(reseller)
	}
	if err := api.Authorize(ctx, svc.Authorizer, "core.account.create", auth.Target{Scope: seller}); err != nil {
		return nil, err
	}
	plan, err := findPlan(ctx, svc.Store, seller, b.Plan)
	if err != nil {
		return nil, err
	}
	acctID := store.NewID(account.Kind.Info().Prefix)
	if reseller != "" {
		m.ownership.expect(acctID, reseller, expectedFor)
	}
	home := store.AccountScope(acctID)
	acctSpec, err := json.Marshal(account.AccountSpec{Slug: b.Slug, Name: b.Name, Reseller: reseller, Limits: plan.Spec.Resources.AccountLimits(), Note: b.Note})
	if err != nil {
		return nil, err
	}
	changes := []changeset.Change{{Op: changeset.OpCreate, Kind: account.Kind.Name(), ID: acctID, Scope: home, Spec: acctSpec}}
	if o := b.Owner; o != nil {
		owner, err := json.Marshal(identity.UserSpec{
			Username: o.Username, Name: o.Name, Email: o.Email, Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: home}},
		})
		if err != nil {
			return nil, err
		}
		changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: identity.KindUser, ID: store.NewID(identity.PrefixUser), Scope: home, Spec: owner})
	}
	contact := b.Contact
	if contact.Email == "" && b.Owner != nil {
		contact.Email = b.Owner.Email
	}
	if contact.Name == "" && b.Owner != nil {
		contact.Name = b.Owner.Name
	}
	// The customer is called what the account is until it says otherwise.
	if contact.Name == "" {
		contact.Name = b.Name
	}
	subSpec, err := json.Marshal(CustomerSpec{Plan: plan.ID, Contact: contact, Billing: b.Billing, Overrides: b.Overrides})
	if err != nil {
		return nil, err
	}
	var labels map[string]string
	if b.NoWelcome {
		labels = map[string]string{LabelNoWelcome: "true"}
	}
	changes = append(changes, changeset.Change{
		Op: changeset.OpCreate, Kind: Customer.Name(), ID: store.NewID(Customer.Info().Prefix), Scope: home, Spec: subSpec, Labels: labels,
	})
	res, err := api.Submit(ctx, svc.Pipeline, in.ChangeParams, changeset.Request{Title: "Open the account " + b.Name + " on " + plan.Spec.Name, Changes: changes})
	if err != nil {
		return nil, err
	}
	return &provisionOutput{Status: res.Status, Body: provisioned(res.Body)}, nil
}

// provisioned is what opening an account made, from its change set.
func provisioned(cs *changeset.ChangeSet) Provisioned {
	out := Provisioned{ChangeSet: cs}
	for _, c := range cs.Changes {
		switch c.Kind {
		case account.Kind.Name():
			out.Account = c.ID
		case Customer.Name():
			out.Customer = c.ID
		case identity.KindUser:
			out.Owner = c.ID
		}
	}
	return out
}

// resellerOf is the reseller an actor works for, when its grants are on
// one reseller.
func resellerOf(actor *auth.Actor) store.ID {
	var found store.ID
	for _, g := range actor.Grants {
		switch g.Scope.Level {
		case store.ScopeServer:
			return ""
		case store.ScopeReseller:
			if found != "" && found != g.Scope.ID {
				return ""
			}
			found = g.Scope.ID
		}
	}
	return found
}

// findPlan finds a plan a seller sells by its ID or its code.
func findPlan(ctx context.Context, rd store.Reader, seller store.Scope, ref string) (*store.Object[PlanSpec, PlanStatus], error) {
	if id, err := store.ParseID(ref); err == nil && id.Prefix() == Plan.Info().Prefix {
		plan, err := Plan.Get(ctx, rd, id)
		if err == nil && plan.Scope == seller && !plan.Deleted() {
			return plan, nil
		}
		return nil, ErrNoPlan.New("plan", ref)
	}
	list, _, err := Plan.List(ctx, rd, store.Query{Scope: &seller, Index: map[string]string{"code": ref}, Limit: 2})
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		if !p.Deleted() && p.Scope == seller {
			return p, nil
		}
	}
	return nil, ErrNoPlan.New("plan", ref)
}

// findAccount finds the customer of an account a billing system names,
// as the caller may read it. A service reference matches every account
// whose billing system gave it, of the billing system named when one is,
// and must match one.
func (m *Module) findAccount(ctx context.Context, ref, system string) (*store.Object[CustomerSpec, CustomerStatus], error) {
	svc := m.services()
	// An account the caller may not read is one there isn't, as the
	// authorizer answers.
	notFound := store.ErrNotFound.New("what", "The account "+ref)
	var sub *store.Object[CustomerSpec, CustomerStatus]
	switch {
	case strings.HasPrefix(ref, "service:"):
		service := strings.TrimPrefix(ref, "service:")
		var found []*store.Object[CustomerSpec, CustomerStatus]
		q := store.Query{Kind: Customer.Name(), Index: map[string]string{"billingService": service}}
		all, err := listAll(ctx, svc.Store, q)
		if err != nil {
			return nil, err
		}
		for _, r := range all {
			s, err := Customer.Decode(r)
			if err != nil {
				return nil, err
			}
			if s.Spec.Billing.Service != service || (system != "" && !strings.EqualFold(s.Spec.Billing.System, system)) {
				continue
			}
			if api.AuthorizeRead(ctx, svc.Authorizer, s.Meta) == nil {
				found = append(found, s)
			}
		}
		switch len(found) {
		case 0:
		case 1:
			sub = found[0]
		default:
			return nil, ErrServiceAmbiguous.New("count", len(found), "service", service)
		}
	default:
		acct := store.ID(ref)
		if id, err := store.ParseID(ref); err == nil && id.Prefix() == Customer.Info().Prefix {
			s, err := Customer.Get(ctx, svc.Store, id)
			if err != nil {
				return nil, notFound
			}
			acct = s.Scope.ID
		} else if err != nil {
			list, _, err := account.Kind.List(ctx, svc.Store, store.Query{Index: map[string]string{"slug": ref}, Limit: 2})
			if err != nil {
				return nil, err
			}
			if len(list) == 0 {
				return nil, notFound
			}
			acct = list[0].ID
		}
		s, err := customerOf(ctx, svc.Store, acct)
		if err != nil {
			return nil, err
		}
		sub = s
	}
	if sub == nil || api.AuthorizeRead(ctx, svc.Authorizer, sub.Meta) != nil {
		return nil, notFound
	}
	return sub, nil
}

// provisionedView is an account as a billing system sees it.
func (m *Module) provisionedView(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus]) (ProvisionedAccount, error) {
	svc := m.services()
	acct, err := account.Kind.Get(ctx, svc.Store, sub.Scope.ID)
	if err != nil {
		return ProvisionedAccount{}, err
	}
	view := ProvisionedAccount{
		Account: acct.ID, Slug: acct.Spec.Slug, Name: acct.Spec.Name, Reseller: acct.Spec.Reseller, Customer: sub.ID,
		State: sub.Spec.effectiveState(), Plan: sub.Status.Plan, Billing: sub.Spec.Billing, Suspension: sub.Spec.Suspension,
		RemoveAt: sub.Status.RemoveAt, Usage: sub.Status.Usage,
	}
	if plan, err := Plan.Get(ctx, svc.Store, sub.Spec.Plan); err == nil {
		view.Plan = summary(plan.ID, plan.Spec)
	}
	if c, err := m.addresseeOf(ctx, svc.Store, sub); err == nil {
		view.PanelURL = c.panelURL
	}
	if svc.Identity != nil {
		members, err := svc.Identity.Members(ctx, acct.ID)
		if err != nil {
			return view, err
		}
		for _, u := range members {
			if slices.ContainsFunc(u.Grants, func(g auth.Grant) bool { return g.Scope == acct.Scope && g.Role == auth.RoleOwner }) {
				view.Owners = append(view.Owners, AccountUser{ID: u.ID, Username: u.Username, Email: u.Email})
			}
		}
	}
	return view, nil
}

// changeRequest is the change a billing system asks of an account.
func (m *Module) changeRequest(ctx context.Context, sub *store.Object[CustomerSpec, CustomerStatus], b AccountChange) (changeset.Request, error) {
	svc := m.services()
	action := func(name string, input any) (changeset.Request, error) {
		var raw json.RawMessage
		if input != nil {
			var err error
			if raw, err = json.Marshal(input); err != nil {
				return changeset.Request{}, err
			}
		}
		return changeset.Request{
			Title:   actionTitle(name),
			Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Customer.Name(), ID: sub.ID, Action: name, Input: raw}},
		}, nil
	}
	switch b.Action {
	case ActionSuspendAccount:
		reason := b.Reason
		if reason == "" {
			reason = ReasonBilling
		}
		return action(ActionSuspendAccount, SuspendInput{Reason: reason, Message: b.Message})
	case ActionUnsuspendAccount, ActionReinstateAccount:
		return action(b.Action, nil)
	case ActionTerminateAccount:
		return action(ActionTerminateAccount, TerminateInput{RetentionDays: b.RetentionDays, Reason: b.Message})
	case "change_plan":
		acct, err := account.Kind.Get(ctx, svc.Store, sub.Scope.ID)
		if err != nil {
			return changeset.Request{}, err
		}
		seller := store.ServerScope()
		if acct.Spec.Reseller != "" {
			seller = store.ResellerScope(acct.Spec.Reseller)
		}
		plan, err := findPlan(ctx, svc.Store, seller, b.Plan)
		if err != nil {
			return changeset.Request{}, err
		}
		spec := sub.Spec
		spec.Plan = plan.ID
		raw, err := json.Marshal(spec)
		if err != nil {
			return changeset.Request{}, err
		}
		return changeset.Request{
			Title:   "Move an account to " + plan.Spec.Name,
			Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Customer.Name(), ID: sub.ID, Spec: raw, Revision: sub.Revision}},
		}, nil
	}
	return changeset.Request{}, i18n.Invalid(i18n.Field("body.action", i18n.ErrBadValue, "reason", "use suspend, unsuspend, terminate, reinstate or change_plan"))
}

// actionTitle names a change set of a customer action.
func actionTitle(action string) string {
	switch action {
	case ActionSuspendAccount:
		return "Suspend an account"
	case ActionUnsuspendAccount:
		return "Unsuspend an account"
	case ActionTerminateAccount:
		return "Terminate an account"
	case ActionReinstateAccount:
		return "Reinstate an account"
	}
	return "Change an account"
}
