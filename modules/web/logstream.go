package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A site's log is followed over Server-Sent Events: new lines are read as
// they arrive and sent as they come. A stream lasts a few minutes and the
// browser opens it again, resuming after the last line it got, so streams
// never hold up the panel stopping for long.

// streamLife is how long one log stream lasts before the client
// reconnects.
const streamLife = 5 * time.Minute

// tailEvery is how often a followed log is read again.
const tailEvery = 2 * time.Second

type logStreamInput struct {
	ID          store.ID  `path:"id" doc:"The site's ID"`
	Source      LogSource `query:"source" enum:"app,php,access,deploy" doc:"Which log to follow"`
	Release     string    `query:"release" doc:"The release whose deploy log to follow"`
	Grep        string    `query:"grep" maxLength:"256" doc:"Keep lines that contain this text, ignoring case"`
	LastEventID string    `header:"Last-Event-ID" doc:"The last event the client got, to resume after it"`
}

// logEvent names the stream's one event.
const logEvent = "line"

// streamResponse documents a stream of Server-Sent Events that sends one
// kind of event, carrying a value of type T.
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

// registerLogStream adds following a site's log.
func (m *Module) registerLogStream(a huma.API, base string) {
	op := huma.Operation{OperationID: "streamWebSiteLogs", Method: http.MethodGet, Path: base + "/sites/{id}/logs/stream", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Follow a site's log",
		Description: "Sends new lines of one of a site's logs as they are written, as Server-Sent Events. The stream ends after a few minutes; reconnect with Last-Event-ID to carry on.",
		Responses: map[string]*huma.Response{"200": streamResponse[LogLine](a, logEvent, "WebLogLine",
			"A stream of Server-Sent Events, one line of the log per event", "The line")}}
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "follow-logs", Permission: permSiteRead, Risk: store.RiskRead, Stream: true})
	huma.Register(a, op, func(ctx context.Context, in *logStreamInput) (*huma.StreamResponse, error) {
		svc := m.svc()
		site, err := m.loadSite(ctx, svc, in.ID, permSiteRead)
		if err != nil {
			return nil, err
		}
		since := time.Now().UTC()
		if t, err := strconv.ParseInt(in.LastEventID, 10, 64); err == nil && t > 0 {
			since = time.Unix(0, t).UTC()
		}
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			w := startStream(hc)
			ctx, stop := api.Following(hc.Context())
			defer stop()
			ctx, cancel := context.WithTimeout(ctx, streamLife)
			defer cancel()
			if w.comment("connected") != nil {
				return
			}
			seen := map[string]bool{}
			ticker := time.NewTicker(tailEvery)
			defer ticker.Stop()
			beat := time.NewTicker(20 * time.Second)
			defer beat.Stop()
			for {
				lines, err := m.readLogs(ctx, svc, site, logsInput{ID: site.ID, Source: in.Source, Release: in.Release, Grep: in.Grep, Since: since, Lines: 500})
				if err == nil {
					for _, l := range lines {
						key := l.Message + l.Cursor + l.Time.String()
						if seen[key] {
							continue
						}
						seen[key] = true
						id := ""
						if !l.Time.IsZero() {
							id = strconv.FormatInt(l.Time.UnixNano(), 10)
							if l.Time.After(since) {
								since = l.Time
							}
						}
						if w.send(logEvent, id, l) != nil {
							return
						}
					}
					if len(seen) > 10000 {
						seen = map[string]bool{}
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-beat.C:
					if w.comment("keep-alive") != nil {
						return
					}
				case <-ticker.C:
				}
			}
		}}, nil
	})
}

// eventWriter writes Server-Sent Events.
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

// flush sends what was written now, through whatever wraps the response.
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
