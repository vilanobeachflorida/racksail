package ai

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"syscall"
	"testing"
)

// roundTripper answers requests with a function.
type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A question the local model service doesn't answer, as when llama.cpp
// can't start, says the service didn't answer; an error it answers with,
// and a question the person stopped, stay what they are.
func TestALocalModelThatDoesntAnswerSaysSo(t *testing.T) {
	chat := func(rt roundTripper) Chatter {
		return localChatter{&openAI{name: "the local model", baseURL: "http://local/v1", client: &http.Client{Transport: rt}}}
	}
	req := ChatRequest{Model: "qwen3-4b", Messages: []ChatMessage{{Role: RoleUser, Content: "Hello"}}}
	refused := chat(func(r *http.Request) (*http.Response, error) {
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		return nil, syscall.ECONNREFUSED
	})
	if _, err := refused.Chat(context.Background(), req, nil); !errors.Is(err, ErrLocalUnavailable) || !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("a refused connection = %v", err)
	}
	answered := chat(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusInternalServerError, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
	})
	var pe *ProviderError
	if _, err := answered.Chat(context.Background(), req, nil); !errors.As(err, &pe) || errors.Is(err, ErrLocalUnavailable) {
		t.Errorf("an error the service answered with = %v", err)
	}
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := refused.Chat(stopped, req, nil); !errors.Is(err, context.Canceled) || errors.Is(err, ErrLocalUnavailable) {
		t.Errorf("a question the person stopped = %v", err)
	}
}

// failingChat is a provider whose every answer fails with err.
type failingChat struct{ err error }

func (f failingChat) Chat(context.Context, ChatRequest, func(string)) (ChatResult, error) {
	return ChatResult{}, f.err
}

// An answer that fails with an error the person can't act on, which says
// the details are in the server log, logs them; one they can act on says
// what to do in the conversation alone.
func TestAFailedAnswerLogsWhatThePersonCantSee(t *testing.T) {
	te := newTestEnv(t)
	var logged bytes.Buffer
	te.e.Services.Log = slog.New(slog.NewTextHandler(&logged, nil))
	for _, c := range []struct {
		err    error
		code   string
		logged bool
	}{
		{errors.New("a mistake deep down"), "core.internal", true},
		{ErrLocalUnavailable.Wrap(syscall.ECONNREFUSED), string(ErrLocalUnavailable.Code), false},
	} {
		logged.Reset()
		te.m.chatters = func(context.Context, resolvedModel) (Chatter, error) { return failingChat{c.err}, nil }
		conv := te.conversation("admin", ModeAsk)
		if code, body := te.do("admin", http.MethodPost, "/api/v1/ai/conversations/"+string(conv.ID)+"/messages", map[string]any{"text": "Hello"}); code != http.StatusAccepted {
			t.Fatalf("asking = %d %s", code, body)
		}
		te.settle("admin", conv.ID)
		events, _, _ := te.m.chat.streamOf(conv.ID).after(0)
		last := events[len(events)-1]
		if last.State != "failed" || last.Error == nil || last.Error.Code != c.code {
			t.Errorf("%v: the stream ended with %+v", c.err, last)
		}
		if got := strings.Contains(logged.String(), c.err.Error()); got != c.logged {
			t.Errorf("%v: logged %v, want %v:\n%s", c.err, got, c.logged, logged.String())
		}
	}
}
