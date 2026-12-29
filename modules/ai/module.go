package ai

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/help"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// Module is the assistant module. It gives the assistant no hints about
// its own kinds, as modules.HintProvider would: none of its operations is
// a tool, so no model would ever read them.
type Module struct {
	modules.Base

	mu sync.Mutex
	// svc are the panel's services, which the module gets when its
	// capabilities or API are set up and when it starts.
	svc *modules.Services
	// api is the panel's API, whose operations are the assistant's tools.
	api huma.API
	// rec keeps conversations and usage, in the database of the store svc
	// has.
	rec    records
	recFor store.Store
	// chat runs the assistant's answers.
	chat *engine
	// terminals are the assistant terminals people have open.
	terminals *terminals
	// docs is the documentation's search index, which the panel's help
	// shares; tests put one of their own pages in its place.
	docs *help.Index
	// chatters makes the client of a provider; tests put scripted ones in
	// its place.
	chatters func(ctx context.Context, p resolvedModel) (Chatter, error)
	stop     context.CancelFunc
	done     chan struct{}
	// now is the module's clock, which tests set.
	now func() time.Time
}

// New returns the module.
func New() *Module {
	m := &Module{Base: modules.NewBase(manifest), now: time.Now, terminals: newTerminals()}
	m.chat = newEngine(m)
	m.docs = help.Docs()
	return m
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

func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// onStick reports whether the server runs from a USB stick.
func (m *Module) onStick() bool {
	svc := m.services()
	return svc != nil && svc.Stick.OnStick()
}

// logger is the panel's log, or one that drops what it's given before the
// module has the panel's services.
func (m *Module) logger() *slog.Logger {
	if svc := m.services(); svc != nil && svc.Log != nil {
		return svc.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (m *Module) humaAPI() huma.API {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.api
}

func (m *Module) clock() time.Time {
	m.mu.Lock()
	now := m.now
	m.mu.Unlock()
	if now == nil {
		return time.Now().UTC()
	}
	return now().UTC()
}

// records returns where conversations and usage are kept: the panel
// database when the store is kept there, memory otherwise.
func (m *Module) records() records {
	m.mu.Lock()
	defer m.mu.Unlock()
	var st store.Store
	if m.svc != nil {
		st = m.svc.Store
	}
	if m.rec != nil && m.recFor == st {
		return m.rec
	}
	if sq, ok := st.(*store.SQLite); ok {
		m.rec = newSQLRecords(sq.DB())
	} else {
		m.rec = newMemoryRecords()
	}
	m.recFor = st
	return m.rec
}

// settings are the module's settings, as its manifest describes them.
type settings struct {
	PermissionMode string  `json:"permissionMode"`
	RetentionDays  int     `json:"retentionDays"`
	DefaultModel   string  `json:"defaultModel"`
	Routing        routing `json:"routing"`
	LocalOnly      bool    `json:"localOnly"`
	MaxToolRounds  int     `json:"maxToolRounds"`
	ShellTool      bool    `json:"shellTool"`
}

// routing is the model of each job.
type routing struct {
	Command     string `json:"command"`
	Chat        string `json:"chat"`
	Diagnosis   string `json:"diagnosis"`
	Automations string `json:"automations"`
}

// Jobs the assistant does, which can each have a model of their own.
const (
	JobCommand     = "command"
	JobChat        = "chat"
	JobDiagnosis   = "diagnosis"
	JobAutomations = "automations"
)

func (r routing) of(job string) string {
	switch job {
	case JobCommand:
		return r.Command
	case JobDiagnosis:
		return r.Diagnosis
	case JobAutomations:
		return r.Automations
	}
	return r.Chat
}

func defaultSettings() settings {
	return settings{PermissionMode: ModeAsk, RetentionDays: 90, MaxToolRounds: 12}
}

// settingsOf reads the module's settings.
func (m *Module) settingsOf(ctx context.Context) settings {
	s := defaultSettings()
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Store == nil {
		return s
	}
	id, ok := svc.Modules.Resource("ai")
	if !ok {
		return s
	}
	mod, err := modules.Kind.Get(ctx, svc.Store, id)
	if err != nil {
		return s
	}
	if raw, err := json.Marshal(mod.Spec.Settings); err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	switch s.PermissionMode {
	case ModeAsk, ModeAuto, ModeReadOnly:
	default:
		s.PermissionMode = ModeAsk
	}
	s.RetentionDays = min(max(s.RetentionDays, 1), 3650)
	s.MaxToolRounds = min(max(s.MaxToolRounds, 1), 32)
	return s
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return kinds }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{
		reconcile.Typed(Provider, &providerReconciler{m: m}),
		reconcile.Typed(Model, &modelReconciler{m: m}),
		reconcile.Typed(Local, &localReconciler{m: m}),
		reconcile.Typed(Access, &accessReconciler{m: m}),
		reconcile.Typed(Terminal, &terminalReconciler{m: m}),
	}
}

// Capabilities implements modules.CapabilityProvider: what monitoring
// watches of the assistant, and the tokens accounts used, which hosting
// plans limit.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{
		capabilities.Monitoring.Provide(&monitor{m: m}),
		capabilities.Usage.Provide(&usageReporter{m: m}),
	}
}

// The module adds nothing to backups. Everything it keeps besides model
// files and what assistant terminals' programs keep, its resources,
// conversations, usage and speed tests, is in the panel's database, which
// backups of the server keep. The programs' directories hold people's
// sign-ins with the programs' vendors, which stay on this server alone:
// after a restore each person signs in again. A model's file is
// gigabytes that its reconciler downloads again from the address its
// resource names, checked against its checksum, once a restore brings
// the resource back, so copying it into every backup would only take room.

// Event types of the assistant.
const (
	EventTurnFinished   = "ai.turn.finished"
	EventBudgetReached  = "ai.budget.reached"
	EventTerminalOpened = "ai.terminal.opened"
	EventTerminalClosed = "ai.terminal.closed"
)

// TerminalEvent is what the events of an assistant terminal that opened
// or closed say.
type TerminalEvent struct {
	Program string `json:"program" doc:"The program it runs, such as claude-code"`
	Reason  string `json:"reason,omitempty" doc:"Why it closed"`
	Seconds int64  `json:"seconds,omitempty" doc:"How long it was open, in seconds"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventTurnFinished, Description: "The assistant answered a message, with the tokens it used and the tools it called."},
		{Name: EventBudgetReached, Description: "An account used its assistant tokens for the month, so its people can't ask anything more until the next."},
		{Name: EventTerminalOpened, Description: "Someone opened their assistant terminal in the panel.", Severity: events.SeverityInfo, Data: TerminalEvent{}},
		{Name: EventTerminalClosed, Description: "An assistant terminal opened in the panel closed.", Severity: events.SeverityInfo, Data: TerminalEvent{}},
	}
}

// Start implements modules.Starter: conversations older than the
// retention are deleted every hour.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil {
		return nil
	}
	loop, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.stop, m.done = cancel, make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		m.expireLoop(loop)
	}(m.done)
	return nil
}

// Stop implements modules.Stopper: answers being written stop, open
// assistant terminals close, and the expiry ends.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	cancel, done := m.stop, m.done
	m.stop, m.done = nil, nil
	m.mu.Unlock()
	m.chat.stopAll()
	m.terminals.stopAll(reasonModuleOff, msgModuleOff)
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	return nil
}

func (m *Module) expireLoop(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		m.expire(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// expire deletes the conversations without a message within the
// retention.
func (m *Module) expire(ctx context.Context) {
	s := m.settingsOf(ctx)
	cut := m.clock().Add(-time.Duration(s.RetentionDays) * 24 * time.Hour)
	if n, err := m.records().Expire(ctx, cut); err == nil && n > 0 {
		if svc := m.services(); svc != nil && svc.Log != nil {
			svc.Log.Info("deleted old assistant conversations", "count", n)
		}
		m.chat.prune(func(id store.ID) bool {
			_, err := m.records().Conversation(ctx, id)
			return !errors.Is(err, errNoConversation)
		})
	}
}
