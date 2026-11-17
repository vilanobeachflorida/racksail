package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
)

// openAI speaks OpenAI's chat completions, which OpenAI, OpenRouter,
// Mistral, Groq, Ollama, LM Studio, vLLM and llama.cpp's server all
// answer.
type openAI struct {
	name    string
	baseURL string
	apiKey  string
	client  *http.Client
	// usageOption asks for the usage in the stream, which not every
	// compatible server takes.
	usageOption bool
	// completionTokens limits the answer with max_completion_tokens, as
	// OpenAI's own API wants.
	completionTokens bool
}

// openAIHosts are where OpenAI's own API answers.
var openAIHosts = []string{"api.openai.com"}

// officialOpenAI reports whether an endpoint is OpenAI's own API, or
// Azure's, which follows it.
func officialOpenAI(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return slices.Contains(openAIHosts, host) || strings.HasSuffix(host, ".openai.azure.com")
}

type oaMessage struct {
	Role       string       `json:"role"`
	Content    *string      `json:"content"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
	Name       string       `json:"name,omitempty"`
}

type oaToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type oaTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type oaChunk struct {
	Choices []struct {
		Delta struct {
			Content   string       `json:"content"`
			ToolCalls []oaToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (o *openAI) Chat(ctx context.Context, req ChatRequest, onText func(string)) (ChatResult, error) {
	msgs := make([]oaMessage, 0, len(req.Messages)+1)
	if req.System != "" {
		s := req.System
		msgs = append(msgs, oaMessage{Role: "system", Content: &s})
	}
	for _, m := range req.Messages {
		content := m.Content
		om := oaMessage{Role: m.Role, Content: &content, ToolCallID: m.ToolCallID}
		if m.Role == RoleAssistant && len(m.ToolCalls) > 0 {
			if content == "" {
				om.Content = nil
			}
			for _, c := range m.ToolCalls {
				tc := oaToolCall{ID: c.ID, Type: "function"}
				tc.Function.Name = c.Name
				tc.Function.Arguments = string(argumentsOrEmpty(c.Arguments))
				om.ToolCalls = append(om.ToolCalls, tc)
			}
		}
		msgs = append(msgs, om)
	}
	body := map[string]any{
		"model":    req.Model,
		"messages": msgs,
		"stream":   true,
	}
	// OpenAI's own API takes max_completion_tokens, which its reasoning
	// models need; the servers that speak its protocol take max_tokens.
	if o.completionTokens {
		body["max_completion_tokens"] = maxTokens(req)
	} else {
		body["max_tokens"] = maxTokens(req)
	}
	if o.usageOption {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if len(req.Tools) > 0 {
		tools := make([]oaTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			var ot oaTool
			ot.Type = "function"
			ot.Function.Name, ot.Function.Description, ot.Function.Parameters = t.Name, t.Description, schemaOrEmpty(t.Schema)
			tools = append(tools, ot)
		}
		body["tools"] = tools
	}
	header := http.Header{}
	if o.apiKey != "" {
		header.Set("Authorization", "Bearer "+o.apiKey)
	}
	resp, err := postStream(ctx, o.client, o.name, strings.TrimRight(o.baseURL, "/")+"/chat/completions", header, body)
	if err != nil {
		return ChatResult{}, err
	}
	defer resp.Body.Close()

	var res ChatResult
	var text strings.Builder
	calls := map[int]*ToolCall{}
	args := map[int]*strings.Builder{}
	err = readSSE(ctx, resp.Body, func(ev sseEvent) error {
		if string(ev.Data) == "[DONE]" {
			return errStreamDone
		}
		var c oaChunk
		if err := json.Unmarshal(ev.Data, &c); err != nil {
			return nil
		}
		if c.Error != nil {
			return &ProviderError{Provider: o.name, Status: http.StatusBadGateway, Message: c.Error.Message}
		}
		if c.Usage != nil {
			res.Usage = Usage{Input: c.Usage.PromptTokens, Output: c.Usage.CompletionTokens}
		}
		for _, ch := range c.Choices {
			if ch.Delta.Content != "" {
				text.WriteString(ch.Delta.Content)
				if onText != nil {
					onText(ch.Delta.Content)
				}
			}
			for i, tc := range ch.Delta.ToolCalls {
				idx := i
				if tc.Index != nil {
					idx = *tc.Index
				}
				call := calls[idx]
				if call == nil {
					call = &ToolCall{}
					calls[idx], args[idx] = call, &strings.Builder{}
				}
				if tc.ID != "" {
					call.ID = tc.ID
				}
				if tc.Function.Name != "" {
					call.Name += tc.Function.Name
				}
				args[idx].WriteString(tc.Function.Arguments)
			}
			if ch.FinishReason != "" {
				res.Stop = ch.FinishReason
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStreamDone) {
		return ChatResult{}, err
	}
	res.Text = text.String()
	idxs := make([]int, 0, len(calls))
	for i := range calls {
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	for _, i := range idxs {
		c := calls[i]
		c.Arguments = argumentsOrEmpty(json.RawMessage(args[i].String()))
		if c.ID == "" {
			c.ID = callID(len(res.ToolCalls))
		}
		res.ToolCalls = append(res.ToolCalls, *c)
	}
	return res, nil
}

func maxTokens(req ChatRequest) int {
	if req.MaxTokens > 0 {
		return req.MaxTokens
	}
	return defaultMaxTokens
}
