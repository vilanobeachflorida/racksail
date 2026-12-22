package mail

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
)

// queueAgent answers that so many messages wait in the deferred queue.
type queueAgent struct {
	agent.Client
	deferred int
}

func (q *queueAgent) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if op != ListQueue.Name() {
		return q.Client.Call(ctx, op, input, opts)
	}
	var out Queue
	for i := range q.deferred {
		out.Messages = append(out.Messages, QueuedMessage{ID: strconv.Itoa(i), Queue: "deferred"})
	}
	return json.Marshal(out)
}

// A backlog in the mail queue is told once, and once when it is gone. The
// home screen shows it once while it lasts, and not after.
func TestQueueBacklog(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	svc := e.mod.services()
	fake := &queueAgent{Client: svc.Agent, deferred: backlog + 5}
	svc.Agent = fake
	t.Cleanup(func() { svc.Agent = fake.Client })
	told := func(typ string) int {
		t.Helper()
		got, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{typ}, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}
	alerts := inbox.Registration{Name: "alerts", Source: inbox.Alerts{Events: e.Events, Types: e.mod.Events, Store: e.Store}}
	shown := func(sources ...inbox.Registration) []string {
		t.Helper()
		res, err := inbox.New(ctx, inbox.Options{Sources: sources}).List(ctx, inbox.Query{All: true}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range res.Items {
			if strings.Contains(it.ID, "backlog") {
				out = append(out, it.ID)
			}
		}
		return out
	}
	all := append([]inbox.Registration{alerts}, e.mod.InboxSources(e.Services)...)

	e.mod.checkQueue(ctx)
	e.mod.checkQueue(ctx)
	if n := told(EventQueueBacklog); n != 1 {
		t.Errorf("told of the backlog %d times", n)
	}
	if got := shown(all...); len(got) != 1 || got[0] != "mail.queue_backlog" {
		t.Errorf("on the home screen: %v", got)
	}

	fake.deferred = 3
	e.mod.checkQueue(ctx)
	e.mod.checkQueue(ctx)
	if n := told(EventQueueCleared); n != 1 {
		t.Errorf("told %d times that the backlog is gone", n)
	}
	if got := shown(all...); len(got) != 0 {
		t.Errorf("once the backlog is gone the home screen shows %v", got)
	}
	if got := shown(alerts); len(got) != 0 {
		t.Errorf("once the backlog is gone its alert shows: %v", got)
	}
}
