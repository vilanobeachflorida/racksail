package monitoring

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's screens follow what it records over Server-Sent Events
// rather than asking again on a timer: every minute's metrics, a check
// going down or up, an alert firing or resolving and an early warning
// raised or cleared send a pulse, and the screens read what they show
// again. A pulse says only that something new was recorded, so it is the
// same for everyone; what is read again is authorized as always.

// pulseEvent names the stream's one event.
const pulseEvent = "pulse"

// Pulse says that monitoring recorded something new.
type Pulse struct {
	Seq uint64    `json:"seq" doc:"Counts the pulses since the panel started"`
	At  time.Time `json:"at" doc:"When it was recorded"`
}

// pulse wakes the streams that follow the module.
type pulse struct {
	mu   sync.Mutex
	last Pulse
	ch   chan struct{}
}

func newPulse() *pulse { return &pulse{ch: make(chan struct{})} }

// beat tells every stream that something new was recorded.
func (p *pulse) beat(at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last = Pulse{Seq: p.last.Seq + 1, At: at.UTC()}
	close(p.ch)
	p.ch = make(chan struct{})
}

// current returns the latest pulse and a channel closed by the next.
func (p *pulse) current() (Pulse, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last, p.ch
}

type pulseStreamInput struct {
	LastEventID string `header:"Last-Event-ID" maxLength:"32" doc:"The last pulse the client got; a newer one is sent at once"`
}

// registerStream adds following the module.
func (m *Module) registerStream(a huma.API, base string) {
	op := huma.Operation{
		OperationID: "streamMonitoring", Method: http.MethodGet, Path: base + "/stream", Tags: []string{tag}, Security: api.Protected,
		Summary: "Follow what monitoring records",
		Description: "Sends a pulse as Server-Sent Events whenever monitoring records something new: every minute's metrics, a check or a service " +
			"going down or coming back, an alert firing or resolving and an early warning raised or cleared, so screens read what they show " +
			"again. The stream ends after a few minutes; reconnect with Last-Event-ID to carry on.",
		Responses: map[string]*huma.Response{"200": streamResponse[Pulse](a, pulseEvent, "MonitoringPulse",
			"A stream of Server-Sent Events, one pulse per event", "The pulse")},
	}
	api.Describe(&op, api.Info{Operation: "follow", Risk: store.RiskRead, Stream: true})
	huma.Register(a, op, func(ctx context.Context, in *pulseStreamInput) (*huma.StreamResponse, error) {
		seen, _ := strconv.ParseUint(in.LastEventID, 10, 64)
		return &huma.StreamResponse{Body: func(hc huma.Context) {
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
			beat := time.NewTicker(20 * time.Second)
			defer beat.Stop()
			// A client that saw more pulses than there are came from before
			// the panel started again, and gets the latest at once.
			if last, _ := m.pulse.current(); seen > last.Seq {
				seen = 0
			}
			for {
				last, next := m.pulse.current()
				if last.Seq > seen {
					if w.send(pulseEvent, strconv.FormatUint(last.Seq, 10), last) != nil {
						return
					}
					seen = last.Seq
				}
				select {
				case <-ctx.Done():
					return
				case <-beat.C:
					if w.comment("keep-alive") != nil {
						return
					}
				case <-next:
				}
			}
		}}, nil
	})
}
