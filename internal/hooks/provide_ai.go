package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// AIProvider is what provide.ai providers implement: a model provider the
// assistant asks, beside the APIs it speaks itself, such as a provider
// with an API of its own. The assistant sends a whole round of a
// conversation, with the tools the model may call, and gets the whole
// answer back.
type AIProvider interface {
	// Chat answers one round of a conversation.
	Chat(ctx context.Context, req AIChatRequest) (AIChatAnswer, error)
}

// AIChatRequest is one round of a conversation, for a model.
type AIChatRequest struct {
	Model     string      `json:"model" doc:"The model, by the name the provider gives it" example:"large-2"`
	System    string      `json:"system,omitempty" doc:"The instructions the model follows"`
	Messages  []AIMessage `json:"messages" doc:"The conversation so far, oldest first"`
	Tools     []AITool    `json:"tools,omitempty" doc:"The tools the model may call"`
	MaxTokens int         `json:"maxTokens" doc:"The most tokens the answer may take"`
}

// AIMessage is one message of a conversation.
type AIMessage struct {
	Role    string `json:"role" enum:"user,assistant,tool" doc:"Who wrote it: the person, the model, or a tool that ran"`
	Content string `json:"content,omitempty" doc:"What it says"`
	// ToolCalls are the tools an assistant message called.
	ToolCalls []AIToolCall `json:"toolCalls,omitempty" doc:"An assistant message's calls of tools"`
	// ToolCallID and Name say which call a tool message answers.
	ToolCallID string `json:"toolCallId,omitempty" doc:"A tool message's call, which it answers"`
	Name       string `json:"name,omitempty" doc:"A tool message's tool"`
}

// AIToolCall is a model's call of a tool.
type AIToolCall struct {
	ID        string          `json:"id" doc:"The call's ID, which its result answers"`
	Name      string          `json:"name" doc:"The tool, one of those the request offered"`
	Arguments json.RawMessage `json:"arguments" doc:"What the tool is given, as a JSON object"`
}

// AITool is a tool a model may call.
type AITool struct {
	Name        string          `json:"name" doc:"What the model calls it by"`
	Description string          `json:"description,omitempty" doc:"What it does"`
	Schema      json.RawMessage `json:"schema" doc:"The JSON Schema of its arguments"`
}

// AIChatAnswer is a model's whole answer to a round.
type AIChatAnswer struct {
	Text      string       `json:"text,omitempty" doc:"What the model wrote"`
	ToolCalls []AIToolCall `json:"toolCalls,omitempty" doc:"The tools it calls"`
	Usage     AIUsage      `json:"usage" doc:"What the round cost"`
	// Stop says why the model stopped, as the provider put it.
	Stop string `json:"stop,omitempty" doc:"Why the model stopped, as the provider puts it" example:"end_turn"`
}

// AIUsage is what a round cost, in tokens.
type AIUsage struct {
	Input  int64 `json:"input" doc:"Tokens the model read"`
	Output int64 `json:"output" doc:"Tokens the model wrote"`
}

// The method of provide.ai, as add-ons answer it at POST /provide/ai/<method>.
const (
	// MethodAIChat takes an AIChatRequest and answers with an AIChatAnswer.
	MethodAIChat = "chat"
)

// Bounds of what a provider answers with: an answer longer than a model
// writes, or more calls than a round makes, is a provider gone wrong.
const (
	maxAIText      = 1 << 20
	maxAIToolCalls = 64
	maxAIArguments = 1 << 20
	maxAIStop      = 64
)

// aiCallIDPattern is what a call's ID may look like: what providers give,
// nothing that breaks a line or a JSON string.
var aiCallIDPattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,199}$`)

// Validate checks a request before it goes to a provider.
func (r AIChatRequest) Validate() error {
	var errs []error
	if strings.TrimSpace(r.Model) == "" || len(r.Model) > 200 || strings.IndexFunc(r.Model, unicode.IsControl) >= 0 {
		errs = append(errs, fmt.Errorf("%q isn't a model's name", r.Model))
	}
	if len(r.Messages) == 0 {
		errs = append(errs, errors.New("a round needs a message"))
	}
	for i, m := range r.Messages {
		if !slices.Contains([]string{"user", "assistant", "tool"}, m.Role) {
			errs = append(errs, fmt.Errorf("message %d has the role %q", i, m.Role))
		}
	}
	if r.MaxTokens <= 0 {
		errs = append(errs, errors.New("a round needs the most tokens its answer may take"))
	}
	return errors.Join(errs...)
}

// check checks an answer to req: calls are of the tools req offered, once
// each, with an object of arguments, and nothing is longer than a model
// writes.
func (a *AIChatAnswer) check(req AIChatRequest) error {
	switch {
	case len(a.Text) > maxAIText:
		return fmt.Errorf("the provider answered with %d bytes of text, more than %d", len(a.Text), maxAIText)
	case len(a.ToolCalls) > maxAIToolCalls:
		return fmt.Errorf("the provider answered with %d calls, more than %d", len(a.ToolCalls), maxAIToolCalls)
	case a.Usage.Input < 0 || a.Usage.Output < 0:
		return errors.New("the provider answered with a negative usage")
	case len(a.Stop) > maxAIStop || strings.IndexFunc(a.Stop, unicode.IsControl) >= 0:
		return fmt.Errorf("the provider stopped for %q, which isn't a reason", a.Stop)
	}
	seen := map[string]bool{}
	for i := range a.ToolCalls {
		c := &a.ToolCalls[i]
		switch {
		case !aiCallIDPattern.MatchString(c.ID):
			return fmt.Errorf("the provider gave a call the ID %q", c.ID)
		case seen[c.ID]:
			return fmt.Errorf("the provider gave two calls the ID %s", c.ID)
		case !slices.ContainsFunc(req.Tools, func(t AITool) bool { return t.Name == c.Name }):
			return fmt.Errorf("the provider called %q, which isn't a tool the round offered", c.Name)
		case len(c.Arguments) > maxAIArguments:
			return fmt.Errorf("the provider called %s with %d bytes of arguments, more than %d", c.Name, len(c.Arguments), maxAIArguments)
		}
		seen[c.ID] = true
		if args := bytes.TrimSpace(c.Arguments); len(args) == 0 || bytes.Equal(args, []byte("null")) {
			c.Arguments = json.RawMessage("{}")
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(c.Arguments, &obj) != nil {
			return fmt.Errorf("the provider called %s with arguments that aren't a JSON object", c.Name)
		}
	}
	return nil
}

// RemoteAIProvider returns a Caller, as an add-on's provider opens to, as
// an AIProvider speaking the method above. It checks the request before
// it goes out and the answer before the assistant reads it.
func RemoteAIProvider(c auth.Caller) AIProvider { return remoteAI{c} }

type remoteAI struct{ c auth.Caller }

func (r remoteAI) Chat(ctx context.Context, req AIChatRequest) (AIChatAnswer, error) {
	if err := req.Validate(); err != nil {
		return AIChatAnswer{}, err
	}
	var out AIChatAnswer
	if err := r.c.Call(ctx, MethodAIChat, req, &out); err != nil {
		return AIChatAnswer{}, err
	}
	if err := out.check(req); err != nil {
		return AIChatAnswer{}, err
	}
	return out, nil
}
