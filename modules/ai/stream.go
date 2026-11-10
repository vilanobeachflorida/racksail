package ai

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sync"

	"github.com/danielgtaylor/huma/v2"
)

// streamResponse documents a stream of Server-Sent Events of one event,
// whose data is T.
func streamResponse[T any](a huma.API, event, schema, description, data string) *huma.Response {
	ref := a.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[T](), true, schema)
	return &huma.Response{
		Description: description,
		Content: map[string]*huma.MediaType{"text/event-stream": {Schema: &huma.Schema{
			Title:       "Server-Sent Events",
			Description: "Each item is one possible event of the stream.",
			Type:        huma.TypeArray,
			Items: &huma.Schema{
				Title: "Event " + event, Type: huma.TypeObject,
				Properties: map[string]*huma.Schema{
					"event": {Type: huma.TypeString, Description: "The event's name", Extensions: map[string]any{"const": event}},
					"id":    {Type: huma.TypeString, Description: "Send it back as Last-Event-ID to resume after this event"},
					"data":  {Ref: ref.Ref, Description: data},
				},
				Required: []string{"event", "data"},
			},
		}}},
	}
}

// startStream starts answering with Server-Sent Events.
func startStream(hc huma.Context) *eventWriter {
	hc.SetHeader("Content-Type", "text/event-stream")
	hc.SetHeader("Cache-Control", "no-store")
	hc.SetHeader("X-Accel-Buffering", "no")
	hc.SetStatus(http.StatusOK)
	return newEventWriter(hc.BodyWriter())
}

// eventWriter writes Server-Sent Events, each sent as soon as it is
// written.
type eventWriter struct {
	mu sync.Mutex
	w  io.Writer
	rc *http.ResponseController
}

func newEventWriter(w io.Writer) *eventWriter {
	e := &eventWriter{w: w}
	if rw, ok := w.(http.ResponseWriter); ok {
		e.rc = http.NewResponseController(rw)
	}
	return e
}

func (e *eventWriter) flush() error {
	if e.rc != nil {
		return e.rc.Flush()
	}
	if f, ok := e.w.(http.Flusher); ok {
		f.Flush()
	}
	return nil
}

func (e *eventWriter) send(event, id string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if id != "" {
		if _, err := fmt.Fprintf(e.w, "id: %s\n", id); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(e.w, "event: %s\ndata: %s\n\n", event, raw); err != nil {
		return err
	}
	return e.flush()
}

func (e *eventWriter) comment(text string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := io.WriteString(e.w, ": "+text+"\n\n"); err != nil {
		return err
	}
	return e.flush()
}
