package marketplace

import (
	"context"
	_ "embed"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
)

//go:embed manifest.yaml
var manifest []byte

// ID is the module's id.
const ID = "marketplace"

// Module is the marketplace module.
type Module struct {
	modules.Base

	mu sync.Mutex
	// svc are the panel's services, which the module gets when its hooks,
	// capabilities or API are set up and when it starts.
	svc *modules.Services
	// watch stops the background work that tells people about upgrades,
	// flagged items and catalogs that can't be fetched.
	watch context.CancelFunc
	done  chan struct{}
}

// New returns the module.
func New() *Module { return &Module{Base: modules.NewBase(manifest)} }

func init() {
	modules.Register(New())
}

// use keeps the panel's services. The API document is exported with
// services that hold nothing, which the module leaves alone; a panel made
// later, as tests make several, takes over from the one before.
func (m *Module) use(svc *modules.Services) {
	if svc == nil || svc.Store == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.svc = svc
}

// services returns the panel's services, or nil before the module was
// given them.
func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// Capabilities implements modules.CapabilityProvider: the marketplace's
// metrics for monitoring.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{capabilities.Monitoring.Provide(&monitoring{m: m})}
}

// Start implements modules.Starter: it starts following installations and
// catalogs, to announce upgrades, items their catalogs flag and catalogs
// that can't be fetched.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.watch != nil {
		return nil
	}
	watchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.watch, m.done = cancel, make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		m.follow(watchCtx)
	}(m.done)
	return nil
}

// Stop implements modules.Stopper.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	cancel, done := m.watch, m.done
	m.watch, m.done = nil, nil
	m.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return nil
}
