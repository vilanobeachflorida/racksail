package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// gemini speaks Google's Gemini API.
type gemini struct {
	name    string
	baseURL string
	apiKey  string
	client  *http.Client
}

type gmPart struct {
	Text             string      `json:"text,omitempty"`
	FunctionCall     *gmCall     `json:"functionCall,omitempty"`
	FunctionResponse *gmResponse `json:"functionResponse,omitempty"`
	// ThoughtSignature comes with a thinking model's function calls, and
	// has to go back with them for the model to carry on its reasoning.
	ThoughtSignature string `json:"thoughtSignature,omitempty"`
}

type gmCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type gmResponse struct {
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type gmContent struct {
	Role  string   `json:"role"`
	Parts []gmPart `json:"parts"`
}

type gmChunk struct {
	Candidates []struct {
		Content      gmContent `json:"content"`
		FinishReason string    `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata *struct {
		PromptTokenCount     int64 `json:"promptTokenCount"`
		CandidatesTokenCount int64 `json:"candidatesTokenCount"`
	} `json:"usageMetadata"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// geminiContents turns a conversation into Gemini's contents, whose tool
// results name the function they answer.
func geminiContents(msgs []ChatMessage) []gmContent {
	names := map[string]string{}
	var out []gmContent
	add := func(role string, p gmPart) {
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Parts = append(out[n-1].Parts, p)
			return
		}
		out = append(out, gmContent{Role: role, Parts: []gmPart{p}})
	}
	for _, m := range msgs {
		switch m.Role {
		case RoleAssistant:
			if m.Content != "" {
				add("model", gmPart{Text: m.Content})
			}
			for _, c := range m.ToolCalls {
				names[c.ID] = c.Name
				add("model", gmPart{FunctionCall: &gmCall{Name: c.Name, Args: argumentsOrEmpty(c.Arguments)}, ThoughtSignature: c.Signature})
			}
		case RoleTool:
			name := m.Name
			if name == "" {
				name = names[m.ToolCallID]
			}
			add("user", gmPart{FunctionResponse: &gmResponse{Name: name, Response: map[string]any{"content": m.Content}}})
		default:
			add("user", gmPart{Text: m.Content})
		}
	}
	return out
}

// geminiSchema keeps what Gemini's function declarations take of a JSON
// schema, which is a subset of OpenAPI's.
func geminiSchema(raw json.RawMessage) any {
	var s any
	if err := json.Unmarshal(schemaOrEmpty(raw), &s); err != nil {
		return map[string]any{"type": "object"}
	}
	return geminiClean(s)
}

func geminiClean(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := map[string]any{}
	for k, val := range m {
		switch k {
		case "type":
			if list, ok := val.([]any); ok {
				for _, t := range list {
					if t != "null" {
						out["type"] = t
					} else {
						out["nullable"] = true
					}
				}
				continue
			}
			out[k] = val
		case "description", "enum", "required", "minimum", "maximum", "minItems", "maxItems", "nullable":
			out[k] = val
		case "format":
			if val == "date-time" || val == "enum" {
				out[k] = val
			}
		case "items":
			out[k] = geminiClean(val)
		case "properties":
			props, ok := val.(map[string]any)
			if !ok {
				continue
			}
			clean := map[string]any{}
			for name, p := range props {
				clean[name] = geminiClean(p)
			}
			out[k] = clean
		}
	}
	if out["type"] == "object" {
		if _, ok := out["properties"]; !ok {
			out["properties"] = map[string]any{}
		}
	}
	return out
}

func (g *gemini) Chat(ctx context.Context, req ChatRequest, onText func(string)) (ChatResult, error) {
	body := map[string]any{
		"contents":         geminiContents(req.Messages),
		"generationConfig": map[string]any{"maxOutputTokens": maxTokens(req)},
	}
	if req.System != "" {
		body["systemInstruction"] = gmContent{Role: "user", Parts: []gmPart{{Text: req.System}}}
	}
	if len(req.Tools) > 0 {
		decls := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			decls = append(decls, map[string]any{"name": t.Name, "description": t.Description, "parameters": geminiSchema(t.Schema)})
		}
		body["tools"] = []map[string]any{{"functionDeclarations": decls}}
	}
	header := http.Header{}
	header.Set("x-goog-api-key", g.apiKey)
	endpoint := strings.TrimRight(g.baseURL, "/") + "/v1beta/models/" + url.PathEscape(req.Model) + ":streamGenerateContent?alt=sse"
	resp, err := postStream(ctx, g.client, g.name, endpoint, header, body)
	if err != nil {
		return ChatResult{}, err
	}
	defer resp.Body.Close()

	var res ChatResult
	var text strings.Builder
	err = readSSE(ctx, resp.Body, func(ev sseEvent) error {
		var c gmChunk
		if err := json.Unmarshal(ev.Data, &c); err != nil {
			return nil
		}
		if c.Error != nil {
			return &ProviderError{Provider: g.name, Status: http.StatusBadGateway, Message: c.Error.Message}
		}
		if c.UsageMetadata != nil {
			res.Usage = Usage{Input: c.UsageMetadata.PromptTokenCount, Output: c.UsageMetadata.CandidatesTokenCount}
		}
		for _, cand := range c.Candidates {
			for _, p := range cand.Content.Parts {
				if p.Text != "" {
					text.WriteString(p.Text)
					if onText != nil {
						onText(p.Text)
					}
				}
				if p.FunctionCall != nil {
					id := p.FunctionCall.ID
					if id == "" {
						id = callID(len(res.ToolCalls))
					}
					res.ToolCalls = append(res.ToolCalls, ToolCall{ID: id, Name: p.FunctionCall.Name, Arguments: argumentsOrEmpty(p.FunctionCall.Args),
						Signature: p.ThoughtSignature})
				}
			}
			if cand.FinishReason != "" {
				res.Stop = cand.FinishReason
			}
		}
		return nil
	})
	if err != nil {
		return ChatResult{}, err
	}
	res.Text = text.String()
	return res, nil
}
