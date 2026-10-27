package monitoring

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Logs are the journal: the server's own, or an account's namespace, which
// every service of the account logs to. They are searched as journalctl
// searches them and followed live over Server-Sent Events.

// Log levels, by the most verbose syslog priority they keep.
var logLevels = map[string]int{
	"emergency": system.PriorityEmergency, "alert": system.PriorityAlert, "critical": system.PriorityCritical,
	"error": system.PriorityError, "warning": system.PriorityWarning, "notice": system.PriorityNotice,
	"info": system.PriorityInfo, "debug": system.PriorityDebug,
}

// LogLine is one line of a journal.
type LogLine struct {
	Time       time.Time `json:"time" doc:"When it was logged"`
	Unit       string    `json:"unit,omitempty" doc:"The unit that logged it, or that systemd logged it about"`
	Identifier string    `json:"identifier,omitempty" doc:"The program that logged it"`
	PID        int       `json:"pid,omitempty" doc:"The process that logged it"`
	Level      string    `json:"level" enum:"emergency,alert,critical,error,warning,notice,info,debug" doc:"How serious it is"`
	Message    string    `json:"message" doc:"What it says"`
	Cursor     string    `json:"cursor" doc:"Where it is in the journal, to carry on after it"`
}

// levelOf names a syslog priority.
func levelOf(p int) string {
	for name, v := range logLevels {
		if v == p {
			return name
		}
	}
	return "info"
}

// LogPage is one page of a journal.
type LogPage struct {
	Lines []LogLine `json:"lines" doc:"The lines, oldest first, or newest first when asked"`
	// Cursor carries on after the last line.
	Cursor string `json:"cursor,omitempty" doc:"Carries on after the last line of the page"`
	// Namespace is the account's journal namespace, when it is one.
	Namespace string `json:"namespace,omitempty" doc:"The account's journal namespace, when the lines are an account's"`
}

// LogFilter selects journal lines.
type LogFilter struct {
	Account store.ID  `query:"account" doc:"An account whose journal to read; the server's own when left out"`
	Units   []string  `query:"unit" explode:"true" maxItems:"50" doc:"Only these units' lines; repeat it for several"`
	Level   string    `query:"level" enum:",emergency,alert,critical,error,warning,notice,info,debug" doc:"Only lines at least this serious"`
	Grep    string    `query:"grep" maxLength:"256" doc:"Only lines that contain this text, ignoring case"`
	Since   time.Time `query:"since" doc:"Only lines from this time on"`
	Until   time.Time `query:"until" doc:"Only lines before this time"`
}

// journalQuery checks who may read the logs the filter names and turns it
// into the journal's query.
func (m *Module) journalQuery(ctx context.Context, f LogFilter) (system.JournalQuery, error) {
	svc := m.services()
	q := system.JournalQuery{Units: f.Units, Grep: f.Grep, Since: f.Since, Until: f.Until}
	if f.Level != "" {
		p := logLevels[f.Level]
		q.Priority = &p
	}
	if f.Account == "" {
		if err := api.Authorize(ctx, svc.Authorizer, PermServerRead, authServer()); err != nil {
			return q, err
		}
	} else {
		acct, err := account.Kind.Get(ctx, svc.Store, f.Account)
		if err != nil {
			return q, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, acct.Meta); err != nil {
			return q, err
		}
		if !journalNamespace.MatchString(acct.Spec.Slug) {
			return q, ErrNoLogs.New("what", acct.Spec.Name)
		}
		q.Namespace = acct.Spec.Slug
	}
	if err := q.Validate(); err != nil {
		return q, badQuery(err)
	}
	return q, nil
}

// readLogs reads a page of a journal.
func (m *Module) readLogs(ctx context.Context, q system.JournalQuery) (LogPage, error) {
	svc := m.services()
	page, err := agent.ReadJournal.Call(ctx, svc.Agent, agent.ReadJournalInput{Query: q}, agent.CallOptions{})
	if err != nil {
		return LogPage{}, err
	}
	out := LogPage{Lines: make([]LogLine, 0, len(page.Entries)), Cursor: page.Cursor, Namespace: q.Namespace}
	for _, e := range page.Entries {
		out.Lines = append(out.Lines, LogLine{
			Time: e.Time, Unit: e.Unit, Identifier: e.Identifier, PID: e.PID, Level: levelOf(e.Priority), Message: e.Message, Cursor: e.Cursor,
		})
	}
	return out, nil
}

// Following a journal: a stream lasts a few minutes and the browser opens
// it again, resuming after the last line it got, so streams never hold up
// the panel stopping for long.
const (
	streamLife = 5 * time.Minute
	tailEvery  = 2 * time.Second
	lineEvent  = "line"
)

// streamResponse documents a stream of Server-Sent Events of one event.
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

// followLogs streams new lines of a journal as they are written.
func (m *Module) followLogs(q system.JournalQuery, after string) func(hc huma.Context) {
	return func(hc huma.Context) {
		hc.SetHeader("Content-Type", "text/event-stream")
		hc.SetHeader("Cache-Control", "no-store")
		hc.SetHeader("X-Accel-Buffering", "no")
		hc.SetStatus(http.StatusOK)
		w := newEventWriter(hc.BodyWriter())
		ctx, stop := api.Following(hc.Context())
		defer stop()
		ctx, cancel := context.WithTimeout(ctx, streamLife)
		defer cancel()
		if w.comment("connected") != nil {
			return
		}
		q.After, q.Newest, q.Limit = after, false, 500
		if after == "" && q.Since.IsZero() {
			q.Since = m.now()
		}
		ticker := time.NewTicker(tailEvery)
		defer ticker.Stop()
		beat := time.NewTicker(20 * time.Second)
		defer beat.Stop()
		for {
			page, err := m.readLogs(ctx, q)
			if err == nil {
				for _, l := range page.Lines {
					if w.send(lineEvent, l.Cursor, l) != nil {
						return
					}
					q.After = l.Cursor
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
	}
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
