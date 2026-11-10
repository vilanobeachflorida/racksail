package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// sseServer answers every request with the given events, after handing the
// request to check.
func sseServer(t *testing.T, check func(r *http.Request, body map[string]any), events ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("the request isn't JSON: %s", raw)
		}
		if check != nil {
			check(r, body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range events {
			fmt.Fprint(w, ev+"\n\n")
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

var weatherTool = ToolSpec{Name: "getWebSite", Description: "Get a site", Schema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)}

func chatRequest() ChatRequest {
	return ChatRequest{
		Model: "m1", System: "Be brief.",
		Messages: []ChatMessage{
			{Role: RoleUser, Content: "Is the blog up?"},
			{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c0", Name: "listWebSites", Arguments: json.RawMessage(`{}`)}}},
			{Role: RoleTool, ToolCallID: "c0", Name: "listWebSites", Content: "[]"},
		},
		Tools: []ToolSpec{weatherTool},
	}
}

// Every adapter streams the text as it comes, puts the tool calls together
// from their pieces, counts the tokens, and sends the conversation in the
// provider's own shape.
func TestOpenAICompatibleStreamsTextAndToolCalls(t *testing.T) {
	srv := sseServer(t, func(r *http.Request, body map[string]any) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("request = %s %v", r.URL.Path, r.Header)
		}
		msgs := body["messages"].([]any)
		if len(msgs) != 4 || msgs[0].(map[string]any)["role"] != "system" || msgs[3].(map[string]any)["tool_call_id"] != "c0" {
			t.Errorf("messages = %v", msgs)
		}
		if body["stream"] != true || body["tools"] == nil {
			t.Errorf("body = %v", body)
		}
	},
		`data: {"choices":[{"delta":{"content":"Let me "}}]}`,
		`data: {"choices":[{"delta":{"content":"check."}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"getWebSite","arguments":"{\"id\":"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"site_1\"}"}}]},"finish_reason":"tool_calls"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":30}}`,
		`data: [DONE]`,
	)
	o := &openAI{name: "openai", baseURL: srv.URL + "/v1", apiKey: "sk-test", client: srv.Client(), usageOption: true}
	var streamed strings.Builder
	res, err := o.Chat(context.Background(), chatRequest(), func(s string) { streamed.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if streamed.String() != "Let me check." || res.Text != "Let me check." {
		t.Errorf("text = %q, streamed %q", res.Text, streamed.String())
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].ID != "call_1" || res.ToolCalls[0].Name != "getWebSite" || string(res.ToolCalls[0].Arguments) != `{"id":"site_1"}` {
		t.Errorf("calls = %+v", res.ToolCalls)
	}
	if res.Usage != (Usage{Input: 120, Output: 30}) {
		t.Errorf("usage = %+v", res.Usage)
	}
}

func TestAnthropicStreamsTextAndToolUse(t *testing.T) {
	srv := sseServer(t, func(r *http.Request, body map[string]any) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "key" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("request = %s %v", r.URL.Path, r.Header)
		}
		if body["system"] != "Be brief." {
			t.Errorf("system = %v", body["system"])
		}
		msgs := body["messages"].([]any)
		last := msgs[len(msgs)-1].(map[string]any)
		block := last["content"].([]any)[0].(map[string]any)
		if last["role"] != "user" || block["type"] != "tool_result" || block["tool_use_id"] != "c0" {
			t.Errorf("the tool result = %v", last)
		}
	},
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":50,\"output_tokens\":1}}}",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Checking.\"}}",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"getWebSite\",\"input\":{}}}",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"id\\\": \\\"site_1\\\"}\"}}",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":22}}",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}",
	)
	a := &anthropic{name: "anthropic", baseURL: srv.URL, apiKey: "key", client: srv.Client()}
	res, err := a.Chat(context.Background(), chatRequest(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Checking." || len(res.ToolCalls) != 1 || res.ToolCalls[0].ID != "toolu_1" {
		t.Fatalf("result = %+v", res)
	}
	var args map[string]string
	if err := json.Unmarshal(res.ToolCalls[0].Arguments, &args); err != nil || args["id"] != "site_1" {
		t.Errorf("arguments = %s", res.ToolCalls[0].Arguments)
	}
	if res.Usage.Input != 50 || res.Usage.Output != 22 {
		t.Errorf("usage = %+v", res.Usage)
	}
}

func TestGeminiStreamsTextAndFunctionCalls(t *testing.T) {
	srv := sseServer(t, func(r *http.Request, body map[string]any) {
		if r.URL.Path != "/v1beta/models/m1:streamGenerateContent" || r.URL.Query().Get("alt") != "sse" || r.Header.Get("x-goog-api-key") != "gkey" {
			t.Errorf("request = %s %v", r.URL, r.Header)
		}
		if body["systemInstruction"] == nil || body["tools"] == nil {
			t.Errorf("body = %v", body)
		}
	},
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"On it."}]}}]}`,
		`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"getWebSite","args":{"id":"site_1"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":9}}`,
	)
	g := &gemini{name: "gemini", baseURL: srv.URL, apiKey: "gkey", client: srv.Client()}
	res, err := g.Chat(context.Background(), chatRequest(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "On it." || len(res.ToolCalls) != 1 || res.ToolCalls[0].Name != "getWebSite" || res.ToolCalls[0].ID == "" {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage != (Usage{Input: 40, Output: 9}) {
		t.Errorf("usage = %+v", res.Usage)
	}
}

// A provider's error reaches the person with what the provider said.
func TestProviderErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"Incorrect API key provided"}}`)
	}))
	defer srv.Close()
	o := &openAI{name: "openai", baseURL: srv.URL, client: srv.Client()}
	_, err := o.Chat(context.Background(), chatRequest(), nil)
	var pe *ProviderError
	if !errors.As(err, &pe) || pe.Status != http.StatusUnauthorized || pe.Message != "Incorrect API key provided" {
		t.Fatalf("err = %v", err)
	}
	se := streamError(err)
	if se == nil || se.Code != "ai.provider_failed" || se.Params["provider"] != "openai" {
		t.Errorf("stream error = %+v", se)
	}
}

func TestReadSSEJoinsDataLines(t *testing.T) {
	var got []sseEvent
	err := readSSE(context.Background(), strings.NewReader(": comment\nevent: a\ndata: one\ndata: two\n\ndata: three\n\n"), func(ev sseEvent) error {
		got = append(got, ev)
		return nil
	})
	if err != nil || len(got) != 2 || got[0].Event != "a" || string(got[0].Data) != "one\ntwo" || string(got[1].Data) != "three" {
		t.Fatalf("events = %+v, %v", got, err)
	}
}

// Gemini's thought signatures come back with the function calls they came
// with, as thinking models need.
func TestGeminiSendsThoughtSignaturesBack(t *testing.T) {
	var sent []any
	srv := sseServer(t, func(r *http.Request, body map[string]any) {
		sent = body["contents"].([]any)
	},
		`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"getWebSite","args":{"id":"site_1"}},"thoughtSignature":"sig-1"}]},"finishReason":"STOP"}]}`,
	)
	g := &gemini{name: "gemini", baseURL: srv.URL, apiKey: "gkey", client: srv.Client()}
	res, err := g.Chat(context.Background(), chatRequest(), nil)
	if err != nil || len(res.ToolCalls) != 1 || res.ToolCalls[0].Signature != "sig-1" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	req := chatRequest()
	req.Messages[1].ToolCalls[0].Signature = "sig-0"
	if _, err := g.Chat(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	model := sent[1].(map[string]any)["parts"].([]any)[0].(map[string]any)
	if model["thoughtSignature"] != "sig-0" || model["functionCall"] == nil {
		t.Errorf("the call went back as %v", model)
	}
}

// OpenAI's own API gets max_completion_tokens, which its reasoning models
// need; other servers speaking its protocol get max_tokens.
func TestOpenAITokenLimitField(t *testing.T) {
	var body map[string]any
	srv := sseServer(t, func(r *http.Request, b map[string]any) { body = b }, `data: [DONE]`)
	for _, c := range []struct {
		official bool
		field    string
	}{{true, "max_completion_tokens"}, {false, "max_tokens"}} {
		o := &openAI{name: "openai", baseURL: srv.URL + "/v1", client: srv.Client(), completionTokens: c.official}
		if _, err := o.Chat(context.Background(), chatRequest(), nil); err != nil {
			t.Fatal(err)
		}
		other := map[string]string{"max_tokens": "max_completion_tokens", "max_completion_tokens": "max_tokens"}[c.field]
		if body[c.field] == nil || body[other] != nil {
			t.Errorf("official %v: the body has %v", c.official, body)
		}
	}
	for endpoint, want := range map[string]bool{"https://api.openai.com/v1": true, "https://acme.openai.azure.com/openai": true,
		"https://openrouter.ai/api/v1": false, "http://127.0.0.1:11434/v1": false} {
		if officialOpenAI(endpoint) != want {
			t.Errorf("officialOpenAI(%s) = %v", endpoint, !want)
		}
	}
}
