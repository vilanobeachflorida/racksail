package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// anthropicVersion is the version of Anthropic's Messages API requests
// are written for.
const anthropicVersion = "2023-06-01"

// anthropic speaks Anthropic's Messages API.
type anthropic struct {
	name    string
	baseURL string
	apiKey  string
	client  *http.Client
}

type anBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
}

type anMessage struct {
	Role    string    `json:"role"`
	Content []anBlock `json:"content"`
}

type anEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		Usage struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
	ContentBlock *anBlock `json:"content_block"`
	Delta        *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *struct {
		OutputTokens int64 `json:"output_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// anthropicMessages turns a conversation into Anthropic's messages: tool
// results go back as the user's, and turns of the same role are joined,
// since the API wants them to alternate.
func anthropicMessages(msgs []ChatMessage) []anMessage {
	var out []anMessage
	add := func(role string, b anBlock) {
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, b)
			return
		}
		out = append(out, anMessage{Role: role, Content: []anBlock{b}})
	}
	for _, m := range msgs {
		switch m.Role {
		case RoleAssistant:
			if m.Content != "" {
				add("assistant", anBlock{Type: "text", Text: m.Content})
			}
			for _, c := range m.ToolCalls {
				add("assistant", anBlock{Type: "tool_use", ID: c.ID, Name: c.Name, Input: argumentsOrEmpty(c.Arguments)})
			}
		case RoleTool:
			add("user", anBlock{Type: "tool_result", ToolUseID: m.ToolCallID, Content: m.Content})
		default:
			add("user", anBlock{Type: "text", Text: m.Content})
		}
	}
	return out
}

func (a *anthropic) Chat(ctx context.Context, req ChatRequest, onText func(string)) (ChatResult, error) {
	body := map[string]any{
		"model":      req.Model,
		"max_tokens": maxTokens(req),
		"messages":   anthropicMessages(req.Messages),
		"stream":     true,
	}
	if req.System != "" {
		body["system"] = req.System
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": schemaOrEmpty(t.Schema)})
		}
		body["tools"] = tools
	}
	header := http.Header{}
	header.Set("x-api-key", a.apiKey)
	header.Set("anthropic-version", anthropicVersion)
	resp, err := postStream(ctx, a.client, a.name, strings.TrimRight(a.baseURL, "/")+"/v1/messages", header, body)
	if err != nil {
		return ChatResult{}, err
	}
	defer resp.Body.Close()

	var res ChatResult
	var text strings.Builder
	type block struct {
		call *ToolCall
		args strings.Builder
	}
	blocks := map[int]*block{}
	var order []int
	err = readSSE(ctx, resp.Body, func(ev sseEvent) error {
		var e anEvent
		if err := json.Unmarshal(ev.Data, &e); err != nil {
			return nil
		}
		switch e.Type {
		case "message_start":
			if e.Message != nil {
				res.Usage.Input = e.Message.Usage.InputTokens
				res.Usage.Output = e.Message.Usage.OutputTokens
			}
		case "content_block_start":
			if e.ContentBlock != nil && e.ContentBlock.Type == "tool_use" {
				blocks[e.Index] = &block{call: &ToolCall{ID: e.ContentBlock.ID, Name: e.ContentBlock.Name}}
				order = append(order, e.Index)
			}
		case "content_block_delta":
			if e.Delta == nil {
				return nil
			}
			switch e.Delta.Type {
			case "text_delta":
				text.WriteString(e.Delta.Text)
				if onText != nil {
					onText(e.Delta.Text)
				}
			case "input_json_delta":
				if b := blocks[e.Index]; b != nil {
					b.args.WriteString(e.Delta.PartialJSON)
				}
			}
		case "message_delta":
			if e.Delta != nil && e.Delta.StopReason != "" {
				res.Stop = e.Delta.StopReason
			}
			if e.Usage != nil {
				res.Usage.Output = e.Usage.OutputTokens
			}
		case "message_stop":
			return errStreamDone
		case "error":
			msg := "the stream failed"
			if e.Error != nil {
				msg = e.Error.Message
			}
			return &ProviderError{Provider: a.name, Status: http.StatusBadGateway, Message: msg}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStreamDone) {
		return ChatResult{}, err
	}
	res.Text = text.String()
	for _, i := range order {
		b := blocks[i]
		b.call.Arguments = argumentsOrEmpty(json.RawMessage(b.args.String()))
		res.ToolCalls = append(res.ToolCalls, *b.call)
	}
	return res, nil
}
