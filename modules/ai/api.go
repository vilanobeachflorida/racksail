package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

const apiTag = "Assistant"

// RegisterAPI implements modules.APIProvider: conversations and their
// stream, approvals, usage, diagnostics, documentation search, the tools,
// the MCP server and assistant terminals.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)
	if svc != nil && svc.Store != nil {
		m.mu.Lock()
		m.api = a
		m.mu.Unlock()
	}
	base := api.Prefix + "/ai"
	m.registerStatus(a, svc, base)
	m.registerConversations(a, svc, base)
	m.registerStream(a, svc, base)
	m.registerUsage(a, svc, base)
	m.registerHelpers(a, svc, base)
	m.registerShell(a, svc, base)
	m.registerMCP(a, svc, base)
	m.registerProviderTypes(a, svc, base)
	m.registerTerminals(a, svc, base)
}

func answerStatus(dryRun bool) int {
	if dryRun {
		return http.StatusOK
	}
	return http.StatusAccepted
}

// Status is what the assistant offers whoever asks.
type Status struct {
	// Configured tells a server without a model yet, which is a state
	// rather than a failure, from models the person may not use.
	Configured  bool          `json:"configured" doc:"Whether the server has a model for the assistant: a provider that is on, or a local model. Without one nobody gets an answer, and the assistant's screens say how to add one"`
	Models      []ModelChoice `json:"models" doc:"The models they may use, the default first"`
	Mode        string        `json:"mode" enum:"ask,auto,read-only" doc:"The permission mode new conversations start in"`
	UsedTokens  int64         `json:"usedTokens" doc:"The tokens their account used this month; theirs for the server's people"`
	Budget      *int64        `json:"budget,omitempty" doc:"The tokens their account may use this month; no limit when left out"`
	LocalOnly   bool          `json:"localOnly,omitempty" doc:"Whether only local models may be used"`
	Recommended string        `json:"recommended,omitempty" enum:"small,medium,large" doc:"The size of local model the server's memory fits best; none when it fits none"`
	MemoryMB    int64         `json:"memoryMB,omitempty" doc:"The server's memory, in MB"`
	Shell       bool          `json:"shell,omitempty" doc:"Whether the shell tool is offered to them"`
	Retention   int           `json:"retentionDays" doc:"How many days conversations are kept after their last message"`
	// Preparing is the local model the service answers with once it is
	// downloaded, while it downloads: the assistant waits for it rather
	// than lacking a model.
	Preparing *PreparingModel `json:"preparing,omitempty" doc:"The local model being downloaded for the assistant to answer with, while it downloads"`
	// Terminal is the person's own, whose program answers them there
	// whether or not the server has a model.
	Terminal *OwnTerminal `json:"terminal,omitempty" doc:"Your assistant terminal, once you have set one up"`
	// LocalDown tells a local model that can't answer from one that sleeps
	// until it is asked, which the assistant's screens show alike.
	LocalDown bool `json:"localDown,omitempty" doc:"Whether the local model service is down: it was set up, but its socket doesn't listen, or llama.cpp or the proxy in front of it failed. Local models don't answer until it is back, and the service's log says why"`
}

// OwnTerminal is the assistant terminal of whoever asks.
type OwnTerminal struct {
	ID      store.ID `json:"id" doc:"The terminal"`
	Program string   `json:"program" enum:"claude-code" doc:"The program it runs"`
	Title   string   `json:"title" doc:"What the program's vendor calls it"`
	Ready   bool     `json:"ready" doc:"Whether it can be opened: the program is installed"`
	Failed  bool     `json:"failed,omitempty" doc:"Whether setting it up failed, which its status says more of"`
}

// PreparingModel is a local model the assistant waits for.
type PreparingModel struct {
	ID     store.ID `json:"id" doc:"The model, whose progress its download's stream sends"`
	Title  string   `json:"title" doc:"The model's title"`
	Failed bool     `json:"failed,omitempty" doc:"Whether its download failed, which its status says more of"`
}

// ModelChoice is a model someone may pick.
type ModelChoice struct {
	Ref      string `json:"ref" doc:"How it is chosen: provider/model, or local/name"`
	Provider string `json:"provider" doc:"The provider, or local"`
	Model    string `json:"model" doc:"The model's name"`
	Title    string `json:"title,omitempty" doc:"What people call it, such as Qwen3 4B, when it has a name besides its file's"`
	Local    bool   `json:"local,omitempty" doc:"Whether it runs on this server"`
	Default  bool   `json:"default,omitempty" doc:"Whether jobs without a model of their own use it"`
}

type statusOutput struct{ Body Status }

type statusInput struct {
	Account store.ID `query:"account" doc:"The account to answer for, when you are one of the people of several or resell it; the first of yours when left out"`
}

func (m *Module) registerStatus(a huma.API, svc *modules.Services, base string) {
	op := huma.Operation{OperationID: "getAiStatus", Method: http.MethodGet, Path: base + "/status", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Say what the assistant offers you",
		Description: "Answers with whether the server has a model for the assistant yet, the models you may use, the permission mode new conversations start in, " +
			"your account's tokens this month and its budget, and the size of local model this server's memory fits. " +
			"Accounts whose hosting plan leaves the assistant out are refused."}
	api.Describe(&op, api.Info{Operation: "status", Permission: string(PermChat), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *statusInput) (*statusOutput, error) {
		_, p, err := m.authorize(ctx, svc, PermChat, in.Account)
		if err != nil {
			return nil, err
		}
		s := m.settingsOf(ctx)
		out := Status{Mode: s.PermissionMode, Models: []ModelChoice{}, Retention: s.RetentionDays}
		if out.Configured, err = m.hasModel(ctx, svc.Store); err != nil {
			return nil, err
		}
		if out.Preparing, err = preparing(ctx, svc.Store); err != nil {
			return nil, err
		}
		if out.Preparing == nil {
			out.LocalDown = localDown(ctx, svc)
		}
		if out.Terminal, err = ownTerminal(ctx, svc, mustActor(ctx)); err != nil {
			return nil, err
		}
		def, defErr := m.resolveModel(ctx, svc, p, JobChat, "")
		choices, localOnly, err := m.choices(ctx, svc, p)
		if err != nil {
			return nil, err
		}
		for _, c := range choices {
			c.Default = defErr == nil && c.Ref == def.Ref
			if c.Default {
				out.Models = append([]ModelChoice{c}, out.Models...)
			} else {
				out.Models = append(out.Models, c)
			}
		}
		out.LocalOnly = localOnly
		// An account's people see what their account used and may use; the
		// server's people, who talk outside any account, what they used.
		if p.Account != "" {
			if out.UsedTokens, err = m.records().Tokens(ctx, p.Account, monthStart(m.clock())); err != nil {
				return nil, err
			}
			if out.Budget, err = m.budgetOf(ctx, svc, p.Account); err != nil {
				return nil, err
			}
		} else if out.UsedTokens, err = m.records().PersonTokens(ctx, p.Person, monthStart(m.clock())); err != nil {
			return nil, err
		}
		if facts, err := machineFacts(ctx, svc); err == nil && facts.MemoryBytes > 0 {
			out.MemoryMB = facts.UsableMemory() >> 20
			// The setup wizard suggests the same size.
			out.Recommended = recipes.ModelSizeFor(facts.UsableMemory())
		}
		out.Shell = (&engine{}).shellAllowed(&turn{svc: svc, party: p, person: mustActor(ctx), conv: Conversation{Mode: s.PermissionMode}}, s)
		return &statusOutput{Body: out}, nil
	})
}

func mustActor(ctx context.Context) *auth.Actor {
	a, _ := api.Actor(ctx)
	return a
}

// ownTerminal is the person's assistant terminal, for who may open one.
func ownTerminal(ctx context.Context, svc *modules.Services, person *auth.Actor) (*OwnTerminal, error) {
	if person == nil || (svc.Authorizer != nil && svc.Authorizer.Authorize(ctx, person, PermTerminal, auth.Target{Scope: store.ServerScope()}) != nil) {
		return nil, nil
	}
	obj, err := terminalOf(ctx, svc.Store, person.Person())
	if err != nil || obj == nil {
		return nil, err
	}
	return &OwnTerminal{
		ID: obj.ID, Program: obj.Spec.Program, Title: terminalPrograms[obj.Spec.Program].Title,
		Ready: terminalReady(obj), Failed: obj.Status.Phase == store.PhaseFailed,
	}, nil
}

// preparing is the local service's model while it isn't downloaded yet.
func preparing(ctx context.Context, rd store.Reader) (*PreparingModel, error) {
	local, err := singleLocal(ctx, rd)
	if err != nil || local == nil || local.Deleted() || local.Spec.Model == "" {
		return nil, err
	}
	model, err := Model.Get(ctx, rd, local.Spec.Model)
	if store.ErrNotFound.Is(err) {
		return nil, nil
	}
	if err != nil || model.Deleted() || model.Status.Verified {
		return nil, err
	}
	return &PreparingModel{ID: model.ID, Title: titleOf(model.Spec), Failed: model.Status.Phase == store.PhaseFailed}, nil
}

// choices lists the models someone may pick.
func (m *Module) choices(ctx context.Context, svc *modules.Services, p party) ([]ModelChoice, bool, error) {
	s := m.settingsOf(ctx)
	var acc *AccessSpec
	if p.Account != "" {
		a, err := accessOf(ctx, svc.Store, p.Account)
		if err != nil {
			return nil, false, err
		}
		acc = a
	}
	localOnly := s.LocalOnly || (acc != nil && acc.LocalOnly)
	var out []ModelChoice
	if !localOnly {
		provs, _, err := Provider.List(ctx, svc.Store, store.Query{Kind: Provider.Name(), Limit: 100})
		if err != nil {
			return nil, false, err
		}
		for _, pr := range provs {
			if pr.Deleted() || pr.Spec.Disabled || (acc != nil && len(acc.Providers) > 0 && !slices.Contains(acc.Providers, pr.Spec.Name)) {
				continue
			}
			for _, model := range pr.Spec.Models {
				out = append(out, ModelChoice{Ref: pr.Spec.Name + "/" + model, Provider: pr.Spec.Name, Model: model})
			}
		}
	}
	if local, err := singleLocal(ctx, svc.Store); err == nil && local != nil && local.Spec.Model != "" {
		if mod, err := Model.Get(ctx, svc.Store, local.Spec.Model); err == nil && !mod.Deleted() {
			out = append(out, ModelChoice{Ref: localProvider + "/" + mod.Spec.Name, Provider: localProvider, Model: mod.Spec.Name, Title: mod.Spec.Title, Local: true})
		}
	}
	return out, localOnly, nil
}

// ConversationDetail is a conversation with its messages.
type ConversationDetail struct {
	Conversation
	Messages []Message `json:"messages" doc:"Its messages, in order"`
	// Running says an answer is being written, or a call the person
	// decided on is running before the assistant carries on, which the
	// stream sends.
	Running bool `json:"running" doc:"Whether the assistant is at work in the conversation now, which the conversation's stream sends: writing an answer, or running a call you decided on before it carries on"`
	// Waiting are the tool calls waiting for the person's approval.
	Waiting []string `json:"waiting,omitempty" doc:"The tool calls waiting for your approval"`
	// LastEvent is the stream's latest event, to follow it from.
	LastEvent int64 `json:"lastEvent" doc:"The ID of the stream's latest event, to follow it from with Last-Event-ID"`
}

type conversationsOutput struct {
	Body struct {
		Items []Conversation `json:"items" doc:"Your conversations, the latest first"`
	}
}

type conversationInput struct {
	ID store.ID `path:"id" doc:"The conversation's ID"`
}

type conversationOutput struct {
	Status int
	Body   ConversationDetail
}

// NewConversation starts a conversation.
type NewConversation struct {
	Title string `json:"title,omitempty" maxLength:"200" doc:"What it is about; its first message names it when left out"`
	Mode  string `json:"mode,omitempty" enum:"ask,auto,read-only" doc:"What the assistant may do on its own; the server's default when left out"`
	// Account is the account it is about, whose plan and budget it uses.
	Account store.ID `json:"account,omitempty" doc:"The account it is about, whose plan and budget it uses, when you are one of the people of several or resell it; the first of yours when left out"`
}

type createConversationInput struct {
	api.KeyedParams
	Body NewConversation
}

// ConversationUpdate changes a conversation.
type ConversationUpdate struct {
	Title *string `json:"title,omitempty" maxLength:"200" doc:"What it is about"`
	Mode  *string `json:"mode,omitempty" enum:"ask,auto,read-only" doc:"What the assistant may do on its own from now on"`
}

type updateConversationInput struct {
	ID store.ID `path:"id" doc:"The conversation's ID"`
	api.KeyedParams
	Body ConversationUpdate
}

type deleteConversationInput struct {
	ID store.ID `path:"id" doc:"The conversation's ID"`
	api.KeyedParams
}

type deleteAllInput struct {
	api.KeyedParams
}

type deletedOutput struct {
	Status int
	Body   struct {
		Deleted int `json:"deleted" doc:"How many conversations were deleted, or would be on a dry run"`
	}
}

// NewMessage is what someone writes to the assistant.
type NewMessage struct {
	Text string `json:"text" minLength:"1" maxLength:"20000" doc:"What they write"`
	// Job says what the message is for, which picks its model.
	Job   string `json:"job,omitempty" enum:"command,chat,diagnosis,automations" doc:"What it is for, which picks the model: a question from the command bar, the chat, explaining a problem, or writing an automation; chat when left out"`
	Model string `json:"model,omitempty" maxLength:"200" doc:"The model to answer with, as provider/model or local/name; the job's when left out"`
	// Context is what they look at, which the assistant's tools follow.
	Context *PageContext `json:"context,omitempty" doc:"What they are looking at, which the assistant's tools follow"`
	// Language is the language to answer in, as the panel shows it.
	Language string `json:"language,omitempty" maxLength:"35" pattern:"^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$" doc:"The language to answer in, such as de or pt-BR; English when left out"`
}

type sendMessageInput struct {
	ID store.ID `path:"id" doc:"The conversation's ID"`
	api.KeyedParams
	Body NewMessage
}

var (
	// kindName is how kinds are named, such as web.site.
	kindName = lazyregexp.New(`^[a-z][a-z0-9]*\.[a-z][a-z0-9_]*$`)
	// idShape is how resources' IDs look, such as site_01j9x3k4m5n6p7q8r9s0t1u2v3.
	idShape = lazyregexp.New(`^[a-z][a-z0-9_]{0,62}_[0-9a-z]{26}$`)
)

// check refuses a page's context the panel never sends, words where a
// kind's name or a resource's ID goes among them, so only the page's
// address, which links someone else wrote can choose, is free text, and
// that reaches the model marked as data.
func (p *PageContext) check() error {
	if p == nil {
		return nil
	}
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field("body.context."+path, i18n.ErrBadValue, "reason", reason))
	}
	if p.Path != "" && (!strings.HasPrefix(p.Path, "/") || strings.ContainsFunc(p.Path, unicode.IsControl)) {
		bad("path", "use an address of the panel's, such as /web/sites")
	}
	if p.Kind != "" && !kindName.MatchString(p.Kind) {
		bad("kind", "use a kind's name, such as web.site")
	}
	if p.Resource != "" && !idShape.MatchString(string(p.Resource)) {
		bad("resource", "use a resource's ID")
	}
	for i, id := range p.Mentions {
		if !idShape.MatchString(string(id)) {
			bad("mentions["+itoa(i)+"]", "use a resource's ID")
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// Sent is a message the assistant is answering.
type Sent struct {
	Message Message `json:"message" doc:"The message, as the conversation keeps it"`
	Model   string  `json:"model" doc:"The model answering, as provider/model or local/name"`
	// After is the stream's latest event before the answer, to follow it
	// from.
	After int64 `json:"after" doc:"The ID of the stream's event before the answer, to follow it from with Last-Event-ID"`
}

type sentOutput struct {
	Status int
	Body   Sent
}

type approvalInput struct {
	ID   store.ID `path:"id" doc:"The conversation's ID"`
	Call string   `path:"call" maxLength:"200" doc:"The tool call waiting for approval"`
	api.KeyedParams
	Body struct {
		Approve bool `json:"approve" doc:"Whether to run it; false refuses it"`
	}
}

type stopInput struct {
	ID store.ID `path:"id" doc:"The conversation's ID"`
	api.KeyedParams
}

type stoppedOutput struct {
	Status int
	Body   struct {
		Stopped bool `json:"stopped" doc:"Whether an answer was being written, and was stopped"`
	}
}

// ownConversation reads a conversation of the signed-in person's.
func (m *Module) ownConversation(ctx context.Context, p party, id store.ID) (Conversation, error) {
	c, err := m.records().Conversation(ctx, id)
	if errors.Is(err, errNoConversation) || (err == nil && c.User != p.Person) {
		return Conversation{}, ErrConversationGone.New()
	}
	return c, err
}

func (m *Module) detail(ctx context.Context, c Conversation) (ConversationDetail, error) {
	msgs, err := m.records().Messages(ctx, c.ID)
	if err != nil {
		return ConversationDetail{}, err
	}
	if msgs == nil {
		msgs = []Message{}
	}
	// A call the person decided on no longer waits for them while it runs.
	running, deciding := m.chat.holding(c.ID)
	waiting := slices.DeleteFunc(waitingCalls(msgs), func(id string) bool { return id == deciding })
	return ConversationDetail{Conversation: c, Messages: msgs, Running: running, Waiting: waiting,
		LastEvent: m.chat.streamOf(c.ID).last()}, nil
}

// waitingCalls are the calls whose latest result waits for approval.
func waitingCalls(msgs []Message) []string {
	state := map[string]string{}
	var order []string
	for _, msg := range msgs {
		if msg.Role == RoleTool && msg.Tool != nil {
			if _, seen := state[msg.Tool.CallID]; !seen {
				order = append(order, msg.Tool.CallID)
			}
			state[msg.Tool.CallID] = msg.Tool.State
		}
	}
	var out []string
	for _, id := range order {
		if state[id] == CallWaiting {
			out = append(out, id)
		}
	}
	return out
}

func (m *Module) registerConversations(a huma.API, svc *modules.Services, base string) {
	op := huma.Operation{OperationID: "listAiConversations", Method: http.MethodGet, Path: base + "/conversations", Tags: []string{apiTag}, Security: api.Protected,
		Summary:     "List your conversations",
		Description: "Lists your conversations with the assistant, the latest first. Conversations are kept for as long as the assistant's settings say after their last message."}
	api.Describe(&op, api.Info{Operation: "list-conversations", Permission: string(PermChat), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*conversationsOutput, error) {
		_, p, err := m.authorize(ctx, svc, PermChat, "")
		if err != nil {
			return nil, err
		}
		list, err := m.records().Conversations(ctx, p.Person, 200)
		if err != nil {
			return nil, err
		}
		out := &conversationsOutput{}
		out.Body.Items = list
		if out.Body.Items == nil {
			out.Body.Items = []Conversation{}
		}
		return out, nil
	})

	op = huma.Operation{OperationID: "createAiConversation", Method: http.MethodPost, Path: base + "/conversations", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Start a conversation",
		Description: "Starts a conversation with the assistant, in the permission mode it asks for or the server's default: ask before every change, " +
			"apply changes that can be undone, or only look. A dry run checks you may use the assistant and starts nothing."}
	api.Describe(&op, api.Info{Operation: "create-conversation", Permission: string(PermChat), Risk: store.RiskLow})
	huma.Register(a, op, func(ctx context.Context, in *createConversationInput) (*conversationOutput, error) {
		_, p, err := m.authorize(ctx, svc, PermChat, in.Body.Account)
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "createAiConversation", in.KeyedParams, func() (*conversationOutput, error) {
			mode := in.Body.Mode
			if mode == "" {
				mode = m.settingsOf(ctx).PermissionMode
			}
			now := m.clock()
			c := Conversation{ID: store.NewID("aiconv"), User: p.Person, Account: p.Account, Title: strings.TrimSpace(in.Body.Title), Mode: mode, Created: now, Updated: now}
			if in.DryRun {
				return &conversationOutput{Status: http.StatusOK, Body: ConversationDetail{Conversation: c, Messages: []Message{}}}, nil
			}
			if err := m.records().PutConversation(ctx, c); err != nil {
				return nil, err
			}
			return &conversationOutput{Status: http.StatusCreated, Body: ConversationDetail{Conversation: c, Messages: []Message{}}}, nil
		})
	})

	op = huma.Operation{OperationID: "getAiConversation", Method: http.MethodGet, Path: base + "/conversations/{id}", Tags: []string{apiTag}, Security: api.Protected,
		Summary:     "Get a conversation",
		Description: "Answers with one of your conversations and its messages: what you wrote, what the assistant answered, the tools it ran and the cards it showed."}
	api.Describe(&op, api.Info{Operation: "get-conversation", Permission: string(PermChat), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *conversationInput) (*conversationOutput, error) {
		_, p, err := m.authorizeIn(ctx, svc, PermChat, in.ID)
		if err != nil {
			return nil, err
		}
		c, err := m.ownConversation(ctx, p, in.ID)
		if err != nil {
			return nil, err
		}
		d, err := m.detail(ctx, c)
		if err != nil {
			return nil, err
		}
		return &conversationOutput{Status: http.StatusOK, Body: d}, nil
	})

	op = huma.Operation{OperationID: "updateAiConversation", Method: http.MethodPatch, Path: base + "/conversations/{id}", Tags: []string{apiTag}, Security: api.Protected,
		Summary:     "Rename a conversation or change its mode",
		Description: "Renames one of your conversations, or changes what the assistant may do on its own in it from its next answer on."}
	api.Describe(&op, api.Info{Operation: "update-conversation", Permission: string(PermChat), Risk: store.RiskLow})
	huma.Register(a, op, func(ctx context.Context, in *updateConversationInput) (*conversationOutput, error) {
		_, p, err := m.authorizeIn(ctx, svc, PermChat, in.ID)
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "updateAiConversation", in.KeyedParams, func() (*conversationOutput, error) {
			c, err := m.ownConversation(ctx, p, in.ID)
			if err != nil {
				return nil, err
			}
			if in.DryRun {
				c = in.Body.applyTo(c)
			} else if c, err = m.changeConversation(ctx, p, c, in.Body); err != nil {
				return nil, err
			}
			d, err := m.detail(ctx, c)
			if err != nil {
				return nil, err
			}
			return &conversationOutput{Status: http.StatusOK, Body: d}, nil
		})
	})

	op = huma.Operation{OperationID: "deleteAiConversation", Method: http.MethodDelete, Path: base + "/conversations/{id}", Tags: []string{apiTag}, Security: api.Protected,
		Summary:     "Delete a conversation",
		Description: "Deletes one of your conversations with all its messages, stopping the answer being written in it. It can't be brought back."}
	api.Describe(&op, api.Info{Operation: "delete-conversation", Permission: string(PermChat), Risk: store.RiskLow})
	huma.Register(a, op, func(ctx context.Context, in *deleteConversationInput) (*deletedOutput, error) {
		_, p, err := m.authorizeIn(ctx, svc, PermChat, in.ID)
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "deleteAiConversation", in.KeyedParams, func() (*deletedOutput, error) {
			c, err := m.ownConversation(ctx, p, in.ID)
			if err != nil {
				return nil, err
			}
			out := &deletedOutput{Status: http.StatusOK}
			out.Body.Deleted = 1
			if in.DryRun {
				return out, nil
			}
			m.chat.stop(c.ID)
			if err := m.records().DeleteConversation(ctx, c.ID); err != nil {
				return nil, err
			}
			m.chat.forget(c.ID)
			return out, nil
		})
	})

	op = huma.Operation{OperationID: "deleteAiConversations", Method: http.MethodDelete, Path: base + "/conversations", Tags: []string{apiTag}, Security: api.Protected,
		Summary:     "Delete all your conversations",
		Description: "Deletes every conversation you had with the assistant, with their messages. They can't be brought back."}
	api.Describe(&op, api.Info{Operation: "delete-conversations", Permission: string(PermChat), Risk: store.RiskMedium})
	huma.Register(a, op, func(ctx context.Context, in *deleteAllInput) (*deletedOutput, error) {
		_, p, err := m.authorize(ctx, svc, PermChat, "")
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "deleteAiConversations", in.KeyedParams, func() (*deletedOutput, error) {
			list, err := m.records().Conversations(ctx, p.Person, 100000)
			if err != nil {
				return nil, err
			}
			out := &deletedOutput{Status: http.StatusOK}
			if in.DryRun {
				out.Body.Deleted = len(list)
				return out, nil
			}
			for _, c := range list {
				m.chat.stop(c.ID)
			}
			n, err := m.records().DeleteConversationsOf(ctx, p.Person)
			if err != nil {
				return nil, err
			}
			for _, c := range list {
				m.chat.forget(c.ID)
			}
			out.Body.Deleted = n
			return out, nil
		})
	})

	op = huma.Operation{OperationID: "sendAiMessage", Method: http.MethodPost, Path: base + "/conversations/{id}/messages", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Ask the assistant something",
		Description: "Adds your message to a conversation and has the assistant answer it in the background, with the model the job or the message asks for, " +
			"within what your account may use. Follow the answer on the conversation's stream. Calls waiting for your approval are refused by a new message. " +
			"A dry run checks the model and the budget and writes nothing."}
	api.Describe(&op, api.Info{Operation: "send-message", Permission: string(PermChat), Risk: store.RiskLow, Long: true})
	huma.Register(a, op, func(ctx context.Context, in *sendMessageInput) (*sentOutput, error) {
		actor, p, err := m.authorizeIn(ctx, svc, PermChat, in.ID)
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "sendAiMessage", in.KeyedParams, func() (*sentOutput, error) {
			c, err := m.ownConversation(ctx, p, in.ID)
			if err != nil {
				return nil, err
			}
			text := strings.TrimSpace(in.Body.Text)
			if text == "" {
				return nil, ErrEmptyMessage.New()
			}
			if err := in.Body.Context.check(); err != nil {
				return nil, err
			}
			job := in.Body.Job
			if job == "" {
				job = JobChat
			}
			model, err := m.resolveModel(ctx, svc, p, job, in.Body.Model)
			if err != nil {
				return nil, err
			}
			if err := m.checkBudget(ctx, svc, p); err != nil {
				return nil, err
			}
			msg := Message{Role: RoleUser, Text: text, Context: in.Body.Context, Job: job, Language: in.Body.Language, Created: m.clock()}
			if in.DryRun {
				if m.chat.busy(c.ID) {
					return nil, ErrBusy.New()
				}
				return &sentOutput{Status: http.StatusOK, Body: Sent{Message: msg, Model: model.Ref}}, nil
			}
			// The conversation is held from here until the answer is
			// written, so nothing else, such as an approval, runs meanwhile.
			h, err := m.chat.claim(ctx, c.ID, "")
			if err != nil {
				return nil, err
			}
			answering := false
			defer func() {
				if !answering {
					h.release()
				}
			}()
			// It may have changed since it was read, such as been made
			// read-only, or be gone.
			if c, err = m.ownConversation(ctx, p, c.ID); err != nil {
				return nil, err
			}
			if err := m.denyWaiting(ctx, c.ID, "The person moved on without approving this, so it didn't run."); err != nil {
				return nil, err
			}
			msg, err = m.records().AppendMessage(ctx, c.ID, msg)
			if err != nil {
				return nil, err
			}
			if c.Title == "" {
				c.Title = titleFrom(text)
			}
			c.Updated = m.clock()
			if err := m.records().PutConversation(ctx, c); err != nil {
				return nil, err
			}
			after := h.st.last()
			h.st.publish(StreamEvent{Type: "message", Message: &msg})
			m.chat.answer(h, &turn{svc: svc, person: actor, party: p, conv: c, job: job, model: model, language: in.Body.Language, page: in.Body.Context})
			answering = true
			return &sentOutput{Status: http.StatusAccepted, Body: Sent{Message: msg, Model: model.Ref, After: after}}, nil
		})
	})

	op = huma.Operation{OperationID: "decideAiApproval", Method: http.MethodPost, Path: base + "/conversations/{id}/approvals/{call}", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Approve or refuse what the assistant wants to run",
		Description: "Runs, or refuses, a tool call the assistant made that waits for your approval, such as a change that can't be previewed or a shell command, " +
			"and has the assistant carry on with what it did. It runs with your permissions, as you."}
	api.Describe(&op, api.Info{Operation: "decide-approval", Permission: string(PermChat), Risk: store.RiskMedium, Long: true})
	huma.Register(a, op, func(ctx context.Context, in *approvalInput) (*conversationOutput, error) {
		actor, p, err := m.authorizeIn(ctx, svc, PermChat, in.ID)
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "decideAiApproval", in.KeyedParams, func() (*conversationOutput, error) {
			c, err := m.ownConversation(ctx, p, in.ID)
			if err != nil {
				return nil, err
			}
			d, err := m.decide(ctx, svc, actor, p, c, in.Call, in.Body.Approve, in.DryRun, false)
			if err != nil {
				return nil, err
			}
			return &conversationOutput{Status: answerStatus(in.DryRun), Body: d}, nil
		})
	})

	op = huma.Operation{OperationID: "stopAiConversation", Method: http.MethodPost, Path: base + "/conversations/{id}/stop", Tags: []string{apiTag}, Security: api.Protected,
		Summary:     "Stop the answer being written",
		Description: "Stops the assistant writing its answer in one of your conversations. What it wrote and did so far stays."}
	api.Describe(&op, api.Info{Operation: "stop-answer", Permission: string(PermChat), Risk: store.RiskLow})
	huma.Register(a, op, func(ctx context.Context, in *stopInput) (*stoppedOutput, error) {
		_, p, err := m.authorizeIn(ctx, svc, PermChat, in.ID)
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "stopAiConversation", in.KeyedParams, func() (*stoppedOutput, error) {
			c, err := m.ownConversation(ctx, p, in.ID)
			if err != nil {
				return nil, err
			}
			out := &stoppedOutput{Status: http.StatusOK}
			if in.DryRun {
				out.Body.Stopped = m.chat.busy(c.ID)
				return out, nil
			}
			out.Body.Stopped = m.chat.stop(c.ID)
			return out, nil
		})
	})
}

// applyTo is a conversation with the change made.
func (u ConversationUpdate) applyTo(c Conversation) Conversation {
	if u.Title != nil {
		c.Title = strings.TrimSpace(*u.Title)
	}
	if u.Mode != nil {
		c.Mode = *u.Mode
	}
	return c
}

// changeConversation renames a conversation or changes its mode. One made
// read-only is held while it changes, as nothing else may be under way in
// it, and what waits for approval in it is refused, as it can't run any
// more: no approval can slip in between.
func (m *Module) changeConversation(ctx context.Context, p party, c Conversation, change ConversationUpdate) (Conversation, error) {
	if change.Mode == nil || *change.Mode != ModeReadOnly || c.Mode == ModeReadOnly {
		c = change.applyTo(c)
		return c, m.records().PutConversation(ctx, c)
	}
	h, err := m.chat.claim(ctx, c.ID, "")
	if err != nil {
		return c, err
	}
	defer h.release()
	// It may have changed since it was read, or be gone.
	if c, err = m.ownConversation(ctx, p, c.ID); err != nil {
		return c, err
	}
	c = change.applyTo(c)
	if err := m.records().PutConversation(ctx, c); err != nil {
		return c, err
	}
	return c, m.denyWaiting(ctx, c.ID, "The person made the conversation read-only, so it didn't run.")
}

// titleFrom names a conversation after its first message.
func titleFrom(text string) string {
	line := strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
	if utf8.RuneCountInString(line) > 80 {
		r := []rune(line)
		line = strings.TrimSpace(string(r[:80])) + "…"
	}
	return line
}

// denyWaiting refuses the calls waiting for approval, as a new message
// moves on from them.
func (m *Module) denyWaiting(ctx context.Context, conv store.ID, why string) error {
	msgs, err := m.records().Messages(ctx, conv)
	if err != nil {
		return err
	}
	for _, id := range waitingCalls(msgs) {
		name := ""
		for _, msg := range msgs {
			if msg.Tool != nil && msg.Tool.CallID == id {
				name = msg.Tool.Name
			}
		}
		denied := Message{Role: RoleTool, Text: why, Created: m.clock(),
			Tool: &ToolResult{CallID: id, Name: name, State: CallDenied, Risk: store.RiskRead}}
		if _, err := m.records().AppendMessage(ctx, conv, denied); err != nil {
			return err
		}
	}
	return nil
}

// decide runs or refuses a call waiting for approval, then has the
// assistant carry on, and answers with the conversation as the decision
// leaves it. Shell commands run only through runAiShellCommand, which
// asks the person to confirm it's them.
//
// The conversation is held from before the call is found waiting until
// the assistant has carried on, so a call approved twice at once, or
// approved and refused at once, is decided once and runs at most once:
// the other decision finds the conversation busy, or, once it is done,
// the call no longer waiting. The call runs in the background, as an
// answer is written, so a request that goes away doesn't stop it halfway
// or lose what it did.
func (m *Module) decide(ctx context.Context, svc *modules.Services, actor *auth.Actor, p party, c Conversation, callID string, approve, dryRun, shell bool) (ConversationDetail, error) {
	var h *hold
	if dryRun {
		if m.chat.busy(c.ID) {
			return ConversationDetail{}, ErrBusy.New()
		}
	} else {
		var err error
		if h, err = m.chat.claim(ctx, c.ID, callID); err != nil {
			return ConversationDetail{}, err
		}
	}
	carrying := false
	defer func() {
		if h != nil && !carrying {
			h.release()
		}
	}()
	// What the conversation and its calls were before it was held may have
	// changed since, or it may be gone.
	c, err := m.ownConversation(ctx, p, c.ID)
	if err != nil {
		return ConversationDetail{}, err
	}
	msgs, err := m.records().Messages(ctx, c.ID)
	if err != nil {
		return ConversationDetail{}, err
	}
	if !slices.Contains(waitingCalls(msgs), callID) {
		return ConversationDetail{}, ErrNoApproval.New()
	}
	// A conversation made read-only since the call waited runs nothing,
	// whatever was proposed in it before.
	if approve && c.Mode == ModeReadOnly {
		return ConversationDetail{}, ErrReadOnly.New()
	}
	var call ToolCall
	for _, msg := range msgs {
		for _, tc := range msg.ToolCalls {
			if tc.ID == callID {
				call = tc
			}
		}
	}
	switch {
	case shell && call.Name != toolShell:
		return ConversationDetail{}, ErrNoApproval.New()
	case approve && !shell && call.Name == toolShell:
		return ConversationDetail{}, ErrShellConfirm.New()
	}
	// The answer carries on with what the person's latest message asked
	// for: its job, its language and the page they were on.
	asked := lastAsked(msgs)
	job := asked.Job
	if job == "" {
		job = JobChat
	}
	model, err := m.resolveModel(ctx, svc, p, job, c.Model)
	if err != nil {
		model, err = m.resolveModel(ctx, svc, p, job, "")
		if err != nil {
			return ConversationDetail{}, err
		}
	}
	if dryRun {
		// A command is checked as the agent would run it, which refuses it
		// until root on the server allows the shell tool.
		if shell {
			if err := checkShell(ctx, svc, call); err != nil {
				return ConversationDetail{}, err
			}
		}
		return m.detail(ctx, c)
	}
	// The answer shows the call running rather than waiting, and the
	// stream sends the rest from its latest event on.
	d, err := m.detail(ctx, c)
	if err != nil {
		return ConversationDetail{}, err
	}
	t := &turn{svc: svc, person: actor, party: p, conv: c, job: job, model: model, language: asked.Language, page: asked.Context}
	carrying = true
	go m.carryOn(h, t, call, approve, msgs)
	return d, nil
}

// checkShell checks a shell command as the agent would run it, without
// running it.
func checkShell(ctx context.Context, svc *modules.Services, call ToolCall) error {
	if svc == nil || svc.Agent == nil {
		return agent.ErrUnreachable.New("reason", "the panel isn't connected to it")
	}
	_, err := RunShell.Call(ctx, svc.Agent, ShellInput{Command: shellCommand(call)}, agent.CallOptions{Check: true})
	return err
}

// carryOn runs or refuses a call the person decided on, keeps its result
// and has the assistant carry on, under the hold decide took, which it
// lets go of once done. Once decided, the call runs to its end and its
// result is kept even if the answer is stopped meanwhile: stopping it
// only keeps the assistant from carrying on.
func (m *Module) carryOn(h *hold, t *turn, call ToolCall, approve bool, msgs []Message) {
	defer h.release()
	ctx, st := context.WithoutCancel(h.ctx), h.st
	// A panic fails the answer, as one while writing it does. A call that
	// panicked before its result was kept is kept as failed, so it doesn't
	// wait to be approved, and run, again.
	decided := false
	defer m.chat.failOnPanic("carrying on after a decision", t, st, func() {
		if !decided {
			m.keepFailed(ctx, st, t.conv.ID, call)
		}
	})
	result := Message{Role: RoleTool, Created: m.clock(), Tool: &ToolResult{CallID: call.ID, Name: call.Name, Risk: store.RiskRead}}
	if approve {
		st.publish(StreamEvent{Type: "state", State: "tool", Tool: call.Name, Model: t.model.Ref})
		result = m.runDecided(ctx, t, call, result)
	} else {
		result.Tool.State, result.Text = CallDenied, "The person refused this, so it didn't run."
	}
	result, kept, err := m.keepDecided(ctx, t.conv.ID, result)
	decided = true
	switch {
	case err != nil:
		st.publish(StreamEvent{Type: "state", State: "failed", Model: t.model.Ref, Error: m.failure(t.conv.ID, err)})
		return
	case !kept:
		return
	}
	st.publish(StreamEvent{Type: "message", Message: &result})
	switch {
	case h.ctx.Err() != nil:
		st.publish(StreamEvent{Type: "state", State: "stopped", Model: t.model.Ref})
		return
	case len(waitingCalls(append(msgs, result))) > 0:
		st.publish(StreamEvent{Type: "state", State: "waiting", Model: t.model.Ref})
		return
	}
	m.chat.run(h.ctx, t, st)
}

// runDecided runs a call the person approved, as the assistant, and
// returns its result message.
func (m *Module) runDecided(ctx context.Context, t *turn, call ToolCall, result Message) Message {
	red := m.chat.redactorOf(t.conv.ID)
	didntRun := func(reason string) Message {
		result.Tool.State, result.Tool.Error = CallFailed, reason
		result.Text = failureText(red, reason)
		return result
	}
	// A call that waited since before placeholders were refused in calls
	// still mustn't write one.
	args := string(call.Arguments)
	if call.Name == toolShell {
		args = shellCommand(call)
	}
	if p := placeholderIn(args); p != "" {
		return didntRun(placeholderRefusal(p))
	}
	actor, _, err := m.assistantActor(ctx, t.svc, t.person, t.party, t.model, t.conv.ID)
	if err != nil {
		return didntRun(err.Error())
	}
	assistant := auth.WithActor(ctx, actor)
	if call.Name == toolShell {
		return m.runShell(assistant, t.svc, t.conv.ID, call, result)
	}
	tool, ok := m.chat.tool(call.Name)
	if !ok {
		result.Tool.State, result.Text = CallFailed, "The tool isn't there any more."
		return result
	}
	var parsed map[string]json.RawMessage
	_ = json.Unmarshal(argumentsOrEmpty(call.Arguments), &parsed)
	out := m.chat.dispatchResult(assistant, tool, parsed, false, red, func(tr ToolResult, text string, cards ...Card) callOutcome {
		tr.CallID, tr.Name = call.ID, call.Name
		return callOutcome{message: Message{Role: RoleTool, Tool: &tr, Text: text, Cards: cards, Created: m.clock()}}
	})
	return out.message
}

// keepDecided keeps the result of a call the person decided on, unless the
// conversation was deleted while the call ran: then nothing of it is
// kept, and kept is false.
func (m *Module) keepDecided(ctx context.Context, conv store.ID, msg Message) (Message, bool, error) {
	rec := m.records()
	if _, err := rec.Conversation(ctx, conv); errors.Is(err, errNoConversation) {
		return msg, false, nil
	} else if err != nil {
		return msg, false, err
	}
	msg, err := rec.AppendMessage(ctx, conv, msg)
	if err != nil {
		return msg, false, err
	}
	// A deletion between the two leaves no message behind.
	if _, err := rec.Conversation(ctx, conv); errors.Is(err, errNoConversation) {
		return msg, false, rec.DeleteConversation(ctx, conv)
	}
	return msg, true, nil
}

// keepFailed keeps a decided call that panicked as failed and sends it on
// the stream. Keeping it may go wrong too, which is logged rather than
// left to end the panel.
func (m *Module) keepFailed(ctx context.Context, st *convStream, conv store.ID, call ToolCall) {
	defer func() {
		if p := recover(); p != nil {
			m.logger().Error("keeping a call that panicked as failed panicked", "conversation", conv, "call", call.ID, "panic", p)
		}
	}()
	reason := i18n.ErrInternal.New().Error()
	msg := Message{Role: RoleTool, Created: m.clock(), Text: failureText(m.chat.redactorOf(conv), reason),
		Tool: &ToolResult{CallID: call.ID, Name: call.Name, Risk: store.RiskRead, State: CallFailed, Error: reason}}
	msg, kept, err := m.keepDecided(ctx, conv, msg)
	switch {
	case err != nil:
		m.logger().Error("keeping a call that panicked as failed", "conversation", conv, "call", call.ID, "error", err)
	case kept:
		st.publish(StreamEvent{Type: "message", Message: &msg})
	}
}

// lastAsked is the person's latest message in a conversation.
func lastAsked(msgs []Message) Message {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == RoleUser {
			return msgs[i]
		}
	}
	return Message{}
}

func (m *Module) registerStream(a huma.API, svc *modules.Services, base string) {
	op := huma.Operation{OperationID: "streamAiConversation", Method: http.MethodGet, Path: base + "/conversations/{id}/stream", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Follow a conversation",
		Description: "Sends what the assistant writes in one of your conversations as it writes it, as Server-Sent Events: its text as it comes, the messages " +
			"it keeps, and where the answer is. The stream ends once no answer is being written; reconnect with Last-Event-ID to carry on.",
		Responses: map[string]*huma.Response{"200": streamResponse[StreamEvent](a, streamEventName, "AiStreamEvent",
			"A stream of Server-Sent Events, one update of the conversation per event", "The update")}}
	api.Describe(&op, api.Info{Operation: "follow-conversation", Permission: string(PermChat), Risk: store.RiskRead, Stream: true})
	huma.Register(a, op, func(ctx context.Context, in *streamInput) (*huma.StreamResponse, error) {
		_, p, err := m.authorizeIn(ctx, svc, PermChat, in.ID)
		if err != nil {
			return nil, err
		}
		c, err := m.ownConversation(ctx, p, in.ID)
		if err != nil {
			return nil, err
		}
		after, _ := strconv.ParseInt(in.LastEventID, 10, 64)
		st := m.chat.streamOf(c.ID)
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			w := startStream(hc)
			ctx, stop := api.Following(hc.Context())
			defer stop()
			ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			if w.comment("connected") != nil {
				return
			}
			beat := time.NewTicker(20 * time.Second)
			defer beat.Stop()
			for {
				events, wake, running := st.after(after)
				for _, ev := range events {
					if w.send(streamEventName, strconv.FormatInt(ev.ID, 10), ev) != nil {
						return
					}
					after = ev.ID
				}
				if !running {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-beat.C:
					if w.comment("keep-alive") != nil {
						return
					}
				case <-wake:
				}
			}
		}}, nil
	})
}

type streamInput struct {
	ID          store.ID `path:"id" doc:"The conversation's ID"`
	LastEventID string   `header:"Last-Event-ID" doc:"The last event you got, to carry on after it"`
}

// streamEventName names the stream's one event.
const streamEventName = "update"

// UsageReport is the assistant's usage this month.
type UsageReport struct {
	Since  time.Time  `json:"since" doc:"When the month began"`
	Rows   []UsageRow `json:"rows" doc:"The tokens used, by person, account and model, the most first"`
	Total  int64      `json:"total" doc:"Every token counted"`
	Budget *int64     `json:"budget,omitempty" doc:"The account's budget for the month, when one account was asked for and it has one"`
}

type usageInput struct {
	Account store.ID `query:"account" doc:"Only this account's people; the server's admins see everyone's when left out"`
	Months  int      `query:"months" minimum:"0" maximum:"24" doc:"How many months before this one to count from; this month alone when 0"`
}

type usageOutput struct{ Body UsageReport }

func (m *Module) registerUsage(a huma.API, svc *modules.Services, base string) {
	op := huma.Operation{OperationID: "getAiUsage", Method: http.MethodGet, Path: base + "/usage", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "See the assistant's usage",
		Description: "Answers with the tokens the assistant read and wrote, by person, account, provider and model, this month or since months before. " +
			"Account owners see their account's; the server's admins see everyone's, or one account's."}
	api.Describe(&op, api.Info{Operation: "usage", Permission: string(PermUsage), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *usageInput) (*usageOutput, error) {
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		// The server's people see everyone's or the account they name;
		// resellers and an account's people see the account they name, or
		// their first.
		p := partyOf(actor, in.Account)
		account := in.Account
		if p.Account != "" {
			account = p.Account
		}
		scope := store.ServerScope()
		if account != "" {
			scope = store.AccountScope(account)
		}
		if err := api.Authorize(ctx, svc.Authorizer, PermUsage, auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		since := monthStart(m.clock()).AddDate(0, -in.Months, 0)
		var filter *store.ID
		if account != "" {
			filter = &account
		}
		rows, err := m.records().Usage(ctx, since, filter)
		if err != nil {
			return nil, err
		}
		out := UsageReport{Since: since, Rows: rows}
		if out.Rows == nil {
			out.Rows = []UsageRow{}
		}
		for _, r := range rows {
			out.Total += r.Input + r.Output
		}
		if account != "" {
			if out.Budget, err = m.budgetOf(ctx, svc, account); err != nil {
				return nil, err
			}
		}
		return &usageOutput{Body: out}, nil
	})
}
