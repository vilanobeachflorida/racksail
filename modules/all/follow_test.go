package all

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
)

// startBus notes what is subscribed to once a module's Start has returned.
type startBus struct {
	events.Bus
	mu       sync.Mutex
	returned bool
	followed int
	late     []string
}

func (b *startBus) Subscribe(f events.Filter, buffer int) *events.Subscription {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.followed++
	if b.returned {
		b.late = append(b.late, f.Types...)
	}
	return b.Bus.Subscribe(f, buffer)
}

// A module that goes by events follows them before its Start returns.
// Subscribing in its background work, it misses what is published until
// that runs, which a busy server can take a while to get to.
func TestModulesFollowEventsFromTheirStart(t *testing.T) {
	ctx := t.Context()
	var panel []modules.Module
	for _, build := range fresh {
		panel = append(panel, build())
	}
	e := modulestest.New(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{
		capabilities.Core: {capabilities.Edge.Provide(capabilitiestest.NewEdge()), capabilities.Certificates.Provide(capabilitiestest.NewCertificates())},
	}}, panel...)
	followed := 0
	for id, build := range fresh {
		t.Run(id, func(t *testing.T) {
			m := build()
			starter, ok := m.(modules.Starter)
			if !ok {
				return
			}
			// The panel's own module of the same name handles its jobs.
			svc, bus := *e.Services, &startBus{Bus: e.Services.Events}
			svc.Events, svc.Jobs = bus, jobs.NewMemory(ctx, jobs.MemoryOptions{Workers: 1, Log: e.Services.Log})
			if err := starter.Start(ctx, &svc); err != nil {
				t.Fatal(err)
			}
			bus.mu.Lock()
			bus.returned = true
			bus.mu.Unlock()
			// Long enough for the background work to begin.
			time.Sleep(50 * time.Millisecond)
			if s, ok := m.(modules.Stopper); ok {
				if err := s.Stop(ctx); err != nil {
					t.Error(err)
				}
			}
			bus.mu.Lock()
			defer bus.mu.Unlock()
			if len(bus.late) > 0 {
				t.Errorf("%s follows %s only once its Start has returned; have Start call modules.Services.Follow", id, strings.Join(bus.late, ", "))
			}
			followed += bus.followed
		})
	}
	if followed == 0 {
		t.Error("no module follows any event")
	}
}
