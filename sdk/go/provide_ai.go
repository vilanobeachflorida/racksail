package addon

import (
	"context"
	"encoding/json"
)

// AIChatRequest is one round of a conversation the assistant has, for a
// model: the conversation so far and the tools the model may call.
type AIChatRequest struct {
	// Model is the model, by the name the provider gives it.
	Model string `json:"model"`
	// System is the instructions the model follows.
	System string `json:"system,omitempty"`
	// Messages are the conversation so far, oldest first.
	Messages []AIMessage `json:"messages"`
	Tools    []AITool    `json:"tools,omitempty"`
	// MaxTokens is the most tokens the answer may take.
	MaxTokens int `json:"maxTokens"`
}

// Roles of the messages of a conversation.
const (
	AIRoleUser      = "user"
	AIRoleAssistant = "assistant"
	AIRoleTool      = "tool"
)

// AIMessage is one message of a conversation: the person's, the model's,
// with the tools it called as ToolCalls, or a tool's result, which
// ToolCallID and Name say the call of.
type AIMessage struct {
	Role       string       `json:"role"`
	Content    string       `json:"content,omitempty"`
	ToolCalls  []AIToolCall `json:"toolCalls,omitempty"`
	ToolCallID string       `json:"toolCallId,omitempty"`
	Name       string       `json:"name,omitempty"`
}

// AIToolCall is a model's call of a tool. Arguments are a JSON object.
type AIToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// AITool is a tool a model may call, with the JSON Schema of its
// arguments.
type AITool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"schema"`
}

// AIChatAnswer is a model's whole answer to a round: what it wrote, the
// tools it calls, of those the round offers and each with an ID of its
// own, and what the round cost.
type AIChatAnswer struct {
	Text      string       `json:"text,omitempty"`
	ToolCalls []AIToolCall `json:"toolCalls,omitempty"`
	Usage     AIUsage      `json:"usage"`
	// Stop says why the model stopped, as the provider puts it.
	Stop string `json:"stop,omitempty"`
}

// AIUsage is what a round cost, in tokens.
type AIUsage struct {
	Input  int64 `json:"input"`
	Output int64 `json:"output"`
}

// AIProvider is a model provider the assistant asks.
type AIProvider interface {
	// Chat answers one round of a conversation.
	Chat(ctx context.Context, req AIChatRequest) (AIChatAnswer, error)
}

// ProvideAI provides the ai capability: the assistant sends each round of
// a conversation to the provider open returns. The panel refuses an
// answer that calls a tool the round didn't offer or gives two calls one
// ID, and runs the calls with the permissions of the person asking.
func (a *Addon) ProvideAI(open func(ctx context.Context, settings json.RawMessage) (AIProvider, error)) {
	a.Provide(CapabilityAI, "chat", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		// A round may carry more than this SDK knows of, which the model
		// does without.
		var req AIChatRequest
		if err := json.Unmarshal(input, &req); err != nil {
			return nil, Invalid("the round can't be read: %v", err)
		}
		p, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		answer, err := p.Chat(ctx, req)
		if err != nil {
			return nil, err
		}
		for i := range answer.ToolCalls {
			if len(answer.ToolCalls[i].Arguments) == 0 {
				answer.ToolCalls[i].Arguments = json.RawMessage("{}")
			}
		}
		return answer, nil
	})
}
