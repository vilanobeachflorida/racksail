package hosting

import (
	"context"
	_ "embed"
	"encoding/json"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// Module is the hosting business module.
type Module struct {
	modules.Base

	mu  sync.Mutex
	svc *modules.Services
	// usage keeps measurements and where each account stands against its
	// limits; the panel database's tables, or memory in tests.
	usage usageStore
	// ownership expects accounts a reseller is opening through the
	// provisioning API.
	ownership *ownership
	// loop measures usage and acts on it while the module runs, and rounds
	// keeps one round of it from running over another.
	loop   *loop
	rounds sync.Mutex
	// stats are how the rounds went, for monitoring.
	stats roundStats
}

// New returns the module.
func New() *Module {
	m := &Module{Base: modules.NewBase(manifest)}
	m.ownership = newOwnership(m)
	return m
}

func init() {
	modules.Register(New())
}

// use keeps the panel's services for the work the module does later: its
// reconcilers, hooks and background work all reach the panel through them.
func (m *Module) use(svc *modules.Services) {
	// The API document is exported with empty services, which hold nothing
	// to work with.
	if svc == nil || svc.Store == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.svc == svc {
		return
	}
	m.svc = svc
	m.usage = nil
}

// services returns the panel's services, or nil before the module got
// them.
func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// usageStore returns where measurements are kept: the panel database when
// the store is kept there, otherwise memory.
func (m *Module) usageStore() usageStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.usage != nil {
		return m.usage
	}
	if m.svc != nil {
		if sq, ok := m.svc.Store.(*store.SQLite); ok {
			m.usage = newSQLUsage(sq.DB())
			return m.usage
		}
	}
	m.usage = newMemoryUsage()
	return m.usage
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind {
	return []store.Kind{Plan, Customer, Reseller, Notice, EmailTemplate, Billing}
}

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	resellers, notices, billing := &resellerReconciler{m: m}, &noticeReconciler{m: m}, &billingReconciler{m: m}
	return []reconcile.Reconciler{
		reconcile.Typed(Plan, &planReconciler{m: m}),
		reconcile.Typed(Customer, &customerReconciler{m: m}),
		merged(reconcile.Typed(Reseller, resellers), resellers),
		merged(reconcile.Typed(Notice, notices), notices),
		reconcile.Typed(EmailTemplate, storedReconciler[EmailTemplateSpec, EmailTemplateStatus]{}),
		merged(reconcile.Typed(Billing, billing), billing),
	}
}

// Settings are the module's settings, as its manifest's schema describes
// them.
type Settings struct {
	// UsageIntervalMinutes is how often usage is measured.
	UsageIntervalMinutes int `json:"usageIntervalMinutes,omitempty"`
	// RetentionDays is how long a terminated account's data is kept when
	// the termination doesn't say.
	RetentionDays int `json:"retentionDays,omitempty"`
	// BrandName signs the server's own customers' emails when the server's
	// theme names no brand.
	BrandName    string `json:"brandName,omitempty"`
	SupportEmail string `json:"supportEmail,omitempty"`
	SupportURL   string `json:"supportUrl,omitempty"`
	// NoWelcome stops welcome emails to new accounts.
	NoWelcome bool `json:"noWelcome,omitempty"`
}

// Defaults of the settings.
const (
	defaultUsageInterval = 15
	defaultRetentionDays = 30
)

func (s Settings) usageInterval() int {
	if s.UsageIntervalMinutes <= 0 {
		return defaultUsageInterval
	}
	return s.UsageIntervalMinutes
}

func (s Settings) retentionDays() int {
	if s.RetentionDays <= 0 {
		return defaultRetentionDays
	}
	return s.RetentionDays
}

// support is how the server's own customers get help.
func (s Settings) support() string {
	return Branding{SupportEmail: s.SupportEmail, SupportURL: s.SupportURL}.supportLine()
}

// settings reads the module's settings from its core.module resource.
func (m *Module) settings(ctx context.Context) Settings {
	var s Settings
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Store == nil {
		return s
	}
	id, ok := svc.Modules.Resource(m.Manifest().ID)
	if !ok {
		return s
	}
	obj, err := modules.Kind.Get(ctx, svc.Store, id)
	if err != nil || len(obj.Spec.Settings) == 0 {
		return s
	}
	raw, err := json.Marshal(obj.Spec.Settings)
	if err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

// panelURL is where the server's own customers sign in: the panel's host
// name, when it has one people can reach.
func (m *Module) panelURL() string {
	svc := m.services()
	if svc == nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(svc.Config.Panel.Hostname))
	if host == "" || host == "localhost" {
		return ""
	}
	return "https://" + host + "/"
}
