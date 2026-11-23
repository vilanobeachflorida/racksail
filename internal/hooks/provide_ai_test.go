package hooks

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestRemoteAIProvider(t *testing.T) {
	ctx := context.Background()
	req := AIChatRequest{
		Model: "large-2", System: "Be brief.", MaxTokens: 512,
		Messages: []AIMessage{{Role: "user", Content: "Is the site up?"}},
		Tools:    []AITool{{Name: "getWebSite", Schema: json.RawMessage(`{"type":"object"}`)}},
	}
	c := &caller{answers: map[string]any{MethodAIChat: AIChatAnswer{
		Text:      "Let me look.",
		ToolCalls: []AIToolCall{{ID: "call_1", Name: "getWebSite", Arguments: json.RawMessage(`{"id":"site_1"}`)}, {ID: "call_2", Name: "getWebSite"}},
		Usage:     AIUsage{Input: 120, Output: 14}, Stop: "tool_use",
	}}}
	p := RemoteAIProvider(c)
	out, err := p.Chat(ctx, req)
	if err != nil || out.Text != "Let me look." || len(out.ToolCalls) != 2 || out.Usage.Output != 14 {
		t.Fatalf("Chat = %+v, %v", out, err)
	}
	if string(out.ToolCalls[1].Arguments) != "{}" {
		t.Errorf("a call without arguments = %s", out.ToolCalls[1].Arguments)
	}
	var sent AIChatRequest
	if err := json.Unmarshal(c.sent[MethodAIChat], &sent); err != nil || sent.Model != "large-2" || sent.Messages[0].Content != "Is the site up?" || sent.Tools[0].Name != "getWebSite" {
		t.Errorf("sent %s", c.sent[MethodAIChat])
	}

	// A request that isn't one never reaches the add-on.
	delete(c.sent, MethodAIChat)
	for _, bad := range []AIChatRequest{
		{Model: "", Messages: req.Messages, MaxTokens: 1},
		{Model: "a\nb", Messages: req.Messages, MaxTokens: 1},
		{Model: "m", MaxTokens: 1},
		{Model: "m", Messages: []AIMessage{{Role: "system", Content: "x"}}, MaxTokens: 1},
		{Model: "m", Messages: req.Messages},
	} {
		if _, err := p.Chat(ctx, bad); err == nil {
			t.Errorf("%+v was sent", bad)
		}
	}
	if _, ok := c.sent[MethodAIChat]; ok {
		t.Error("a bad request reached the add-on")
	}

	// An answer that calls tools the round didn't offer, or isn't what a
	// model writes, never reaches the assistant.
	for _, bad := range []AIChatAnswer{
		{ToolCalls: []AIToolCall{{ID: "call_1", Name: "runShell"}}},
		{ToolCalls: []AIToolCall{{ID: "call_1", Name: "getWebSite"}, {ID: "call_1", Name: "getWebSite"}}},
		{ToolCalls: []AIToolCall{{ID: "call\n1", Name: "getWebSite"}}},
		{ToolCalls: []AIToolCall{{ID: "call_1", Name: "getWebSite", Arguments: json.RawMessage(`["site_1"]`)}}},
		{Text: strings.Repeat("x", maxAIText+1)},
		{Usage: AIUsage{Input: -1}},
		{Stop: "end\nturn"},
	} {
		c.answers[MethodAIChat] = bad
		if out, err := p.Chat(ctx, req); err == nil {
			t.Errorf("Chat took %+v", out)
		}
	}
}
