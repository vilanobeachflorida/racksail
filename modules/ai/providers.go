package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Roles of chat messages.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// ChatMessage is one message of a conversation as models get it.
type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content,omitempty"`
	// ToolCalls are the tools an assistant message asks to run.
	ToolCalls []ToolCall `json:"toolCalls,omitempty"`
	// ToolCallID and Name say which call a tool message answers.
	ToolCallID string `json:"toolCallId,omitempty"`
	Name       string `json:"name,omitempty"`
}

// ToolCall is a model's request to run a tool.
type ToolCall struct {
	ID        string          `json:"id" doc:"The call's ID, which its result answers"`
	Name      string          `json:"name" doc:"The tool"`
	Arguments json.RawMessage `json:"arguments" doc:"What the tool was given, as JSON"`
	// Signature is what the provider asks to have sent back with the call
	// in later requests: Gemini's thought signature.
	Signature string `json:"signature,omitempty" doc:"What the provider asks to be sent back with the call in later requests"`
}

// ToolSpec is a tool as a model is offered it.
type ToolSpec struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

// ChatRequest is one round of a conversation sent to a model.
type ChatRequest struct {
	Model     string
	System    string
	Messages  []ChatMessage
	Tools     []ToolSpec
	MaxTokens int
}

// Usage is what a round cost, in tokens.
type Usage struct {
	Input  int64 `json:"input" doc:"Tokens the model read"`
	Output int64 `json:"output" doc:"Tokens the model wrote"`
}

// ChatResult is a model's whole answer to one round.
type ChatResult struct {
	Text      string
	ToolCalls []ToolCall
	Usage     Usage
	// Stop says why the model stopped, as the provider put it.
	Stop string
}

// Chatter is a model provider's API: it streams the text of an answer as
// it comes, through onText, and returns the whole answer.
type Chatter interface {
	Chat(ctx context.Context, req ChatRequest, onText func(string)) (ChatResult, error)
}

// defaultMaxTokens bounds an answer when a request doesn't.
const defaultMaxTokens = 4096

// maxErrorBody is how much of a provider's error the panel reads.
const maxErrorBody = 4 << 10

// providerHTTP is the client provider requests go through: no overall
// timeout, since answers stream for as long as they take, but a bounded
// wait for the first byte.
func providerHTTP() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 2 * time.Minute
	return &http.Client{Transport: tr}
}

// ProviderError is an error a provider answered with.
type ProviderError struct {
	Provider string
	Status   int
	Message  string
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("%s answered %d: %s", e.Provider, e.Status, e.Message)
}

// postStream sends a JSON request and returns the response once it says
// it streams, or the provider's error.
func postStream(ctx context.Context, client *http.Client, provider, url string, header http.Header, body any) (*http.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return nil, &ProviderError{Provider: provider, Status: resp.StatusCode, Message: errorMessage(data)}
	}
	return resp, nil
}

// errorMessage takes the message out of the JSON error bodies providers
// answer with, or the body as it is.
func errorMessage(data []byte) string {
	var e struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(data, &e) == nil {
		var inner struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(e.Error, &inner) == nil && inner.Message != "" {
			return inner.Message
		}
		var s string
		if json.Unmarshal(e.Error, &s) == nil && s != "" {
			return s
		}
		if e.Message != "" {
			return e.Message
		}
	}
	msg := strings.TrimSpace(string(data))
	if msg == "" {
		return "no reason given"
	}
	return msg
}

// sseEvent is one Server-Sent Event.
type sseEvent struct {
	Event string
	Data  []byte
}

// readSSE calls fn for each event of a stream until it ends, fn fails or
// the context does.
func readSSE(ctx context.Context, r io.Reader, fn func(sseEvent) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	var ev sseEvent
	var data [][]byte
	flush := func() error {
		if len(data) == 0 && ev.Event == "" {
			return nil
		}
		ev.Data = bytes.Join(data, []byte("\n"))
		err := fn(ev)
		ev, data = sseEvent{}, nil
		return err
	}
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := sc.Bytes()
		switch {
		case len(line) == 0:
			if err := flush(); err != nil {
				return err
			}
		case line[0] == ':':
		case bytes.HasPrefix(line, []byte("event:")):
			ev.Event = strings.TrimSpace(string(line[len("event:"):]))
		case bytes.HasPrefix(line, []byte("data:")):
			d := line[len("data:"):]
			if len(d) > 0 && d[0] == ' ' {
				d = d[1:]
			}
			data = append(data, bytes.Clone(d))
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return flush()
}

// errStreamDone ends reading a stream that said it was done.
var errStreamDone = errors.New("stream done")

// schemaOrEmpty is a tool's schema, or an object without properties.
func schemaOrEmpty(s json.RawMessage) json.RawMessage {
	if len(s) == 0 {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return s
}

// argumentsOrEmpty is a call's arguments as a JSON object.
func argumentsOrEmpty(a json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(a)) == 0 {
		return json.RawMessage(`{}`)
	}
	return a
}
