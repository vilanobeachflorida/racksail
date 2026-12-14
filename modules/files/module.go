package files

import (
	"context"
	_ "embed"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// Module is the files and terminal module.
type Module struct {
	modules.Base

	mu sync.Mutex
	// svc are the panel's services, which the module gets when its hooks,
	// capabilities or API are set up and when it starts.
	svc *modules.Services
	// stop ends the background work the module does while it is on.
	stop context.CancelFunc
	done chan struct{}
	// terminals are the terminals open now, and tickets the ones about to
	// open.
	terminals *terminals
	// sessions keeps who opened terminals, and what root terminals showed.
	sessions     sessionStore
	sessionsOnce sync.Once
	// counts are the module's own metrics.
	counts counters
	// started is when this run of the panel began: a terminal the log
	// has open from before then was cut off.
	started time.Time
	// uploadsMu guards what the module keeps in memory of uploads, and is
	// never held while an agent is called. finishing counts the requests
	// putting each upload together now, which is never let go meanwhile,
	// however long that takes; uploads has the rest (see room.go).
	uploadsMu sync.Mutex
	finishing map[string]int
	uploads   uploadBook
}

// New returns the module.
func New() *Module {
	return &Module{Base: modules.NewBase(manifest), terminals: newTerminals(), started: time.Now(), finishing: map[string]int{}, uploads: newUploadBook()}
}

func init() {
	modules.Register(New())
}

// use keeps the panel's services. The API document is exported with
// services that hold nothing, which the module leaves alone.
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

// caps returns what modules provide each other.
func (m *Module) caps() *capabilities.Registry {
	if svc := m.services(); svc != nil {
		return svc.Capabilities
	}
	return nil
}

func (m *Module) log() *slog.Logger {
	if svc := m.services(); svc != nil && svc.Log != nil {
		return svc.Log
	}
	return slog.Default()
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return kinds }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{
		reconcile.Typed(SFTPUser, &sftpReconciler{m: m}),
		reconcile.Typed(Shell, &shellReconciler{m: m}),
	}
}

// Capabilities implements modules.CapabilityProvider: an account's files
// to the rest, its SFTP users in the portable account archive, and what it
// runs to monitoring.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{
		capabilities.Files.Provide(&accountFiles{m: m}),
		capabilities.Archive.Provide(&archive{m: m}),
		capabilities.Monitoring.Provide(&monitoring{m: m}),
	}
}

// Start implements modules.Starter: it closes in the terminal log what the
// panel's last run left open, and empties old trash and forgets old
// uploads and terminal log entries while the module is on.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil {
		return nil
	}
	bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.stop, m.done = cancel, make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		m.closeInterrupted(bg)
		m.housekeep(bg)
	}(m.done)
	return nil
}

// Stop implements modules.Stopper. Terminals open now are closed, since
// nothing of the module's may run while it is off.
func (m *Module) Stop(ctx context.Context) error {
	m.terminals.closeAll("Files and terminal was turned off.")
	m.mu.Lock()
	cancel, done := m.stop, m.done
	m.stop, m.done = nil, nil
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

// settings are the module's settings, as its manifest's schema describes
// them.
type settings struct {
	TerminalIdleMinutes int  `json:"terminalIdleMinutes"`
	RootTerminal        bool `json:"rootTerminal"`
	SessionLogDays      int  `json:"sessionLogDays"`
	TrashDays           int  `json:"trashDays"`
}

// defaultSettings are the settings before anyone changes them.
var defaultSettings = settings{TerminalIdleMinutes: 15, RootTerminal: true, SessionLogDays: 90, TrashDays: 30}

// settingsOf reads the module's settings, with their defaults, which also
// stand in for settings that can't be read.
func (m *Module) settingsOf(ctx context.Context) settings {
	s, err := m.readSettings(ctx)
	if err != nil {
		return defaultSettings
	}
	return s
}

// readSettings reads the module's settings, with their defaults, and
// fails when they can't be read just now rather than taking the defaults
// for them, for what the defaults would decide wrongly, such as closing a
// terminal idle for less than the settings allow.
func (m *Module) readSettings(ctx context.Context) (settings, error) {
	s := defaultSettings
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Store == nil {
		return s, nil
	}
	id, ok := svc.Modules.Resource("files")
	if !ok {
		return s, nil
	}
	mod, err := modules.Kind.Get(ctx, svc.Store, id)
	switch {
	case store.ErrNotFound.Is(err):
		return s, nil
	case err != nil:
		return s, err
	}
	if raw, err := json.Marshal(mod.Spec.Settings); err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	s.TerminalIdleMinutes = min(max(s.TerminalIdleMinutes, 1), 480)
	s.SessionLogDays = min(max(s.SessionLogDays, 1), 3650)
	s.TrashDays = min(max(s.TrashDays, 1), 365)
	return s, nil
}

// idleTimeout is how long a terminal nobody types in stays open.
func (s settings) idleTimeout() time.Duration {
	return time.Duration(s.TerminalIdleMinutes) * time.Minute
}

// The optional interfaces the module implements.
var (
	_ modules.KindProvider       = (*Module)(nil)
	_ modules.ReconcilerProvider = (*Module)(nil)
	_ modules.APIProvider        = (*Module)(nil)
	_ modules.HookProvider       = (*Module)(nil)
	_ modules.EventProvider      = (*Module)(nil)
	_ modules.MigrationProvider  = (*Module)(nil)
	_ modules.BackupProvider     = (*Module)(nil)
	_ modules.CapabilityProvider = (*Module)(nil)
	_ modules.HealthProvider     = (*Module)(nil)
	_ modules.HintProvider       = (*Module)(nil)
	_ modules.Starter            = (*Module)(nil)
	_ modules.Stopper            = (*Module)(nil)
)
