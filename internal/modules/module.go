package modules

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/hooks/rules"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/ownca"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/stick"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// Module is a bundled module. Only the manifest is required; every other
// capability is an optional interface below.
type Module interface {
	Manifest() *Manifest
}

// Services are the parts of the core a module works with.
type Services struct {
	Config   config.Config
	Store    store.Store
	Kinds    *store.KindRegistry
	Pipeline changeset.Pipeline
	Jobs     jobs.Queue
	Events   events.Bus
	Audit    events.AuditLog
	Agent    agent.Client
	Edge     edge.Router
	Secrets  secrets.Store
	// Hooks runs hook points outside the change pipeline, such as
	// backups.run.before, and its Registry lists providers and extensions.
	Hooks      *hooks.Runner
	Authorizer auth.Authorizer
	// Modules says which modules are on and turns them on and off.
	Modules *Manager
	// Rules runs the panel's CEL rules and tries rules out.
	Rules *rules.Engine
	// Addons runs installed add-ons and keeps safe mode.
	Addons *addons.Runtime
	// Notify sends notifications: alerts through the channels and
	// preferences people set, and messages for one person or address,
	// such as sign-in alerts and customer emails.
	Notify *notify.Service
	// Themes keeps the server's and resellers' themes with their files,
	// which dress emails and the pages visitors of hosted sites see.
	Themes *themes.Service
	// Catalogs fetches and checks catalogs, and Recipes installs,
	// upgrades and uninstalls what they offer.
	Catalogs *recipes.Catalogs
	Recipes  *recipes.Engine
	// Identity answers questions about the panel's users, such as which
	// SSH keys may reach an account's files.
	Identity auth.Directory
	// Capabilities has what modules provide each other, such as DNS
	// records or database provisioning; see internal/capabilities.
	Capabilities *capabilities.Registry
	// Publishing is what the panel does with the edge for modules, which
	// it provides as capabilities.Edge and capabilities.Certificates.
	Publishing Publishing
	// OwnCA is the server's own certificate authority, which signs what no
	// public one certifies.
	OwnCA *ownca.Service
	// Stick looks after the USB stick of a server that runs from one.
	Stick *stick.Service
	// SetUp is closed once the server has what the panel's settings
	// describe. That is so from the start, unless it started from its USB
	// stick or the panel's state came from a backup: then everything is set
	// up first. Nil stands for a server that has it all.
	SetUp <-chan struct{}
	Log   *slog.Logger
}

// IsSetUp reports whether the server has what the panel's settings describe.
func (s *Services) IsSetUp() bool {
	if s.SetUp == nil {
		return true
	}
	select {
	case <-s.SetUp:
		return true
	default:
		return false
	}
}

// Follow subscribes to the events of the given types, keeping up to buffer
// of them until they are read. Modules follow events before their Start
// returns, so that nothing published once they are on goes by unseen. It
// returns nil when there is no event bus.
func (s *Services) Follow(buffer int, types ...string) *events.Subscription {
	if s == nil || s.Events == nil {
		return nil
	}
	return s.Events.Subscribe(events.Filter{Types: types}, buffer)
}

// Publishing is the panel's side of publishing through the edge, which
// internal/edge/publishing implements: the edge's capabilities, and the
// API's route where the browser comes to sign in to a web interface
// published with the panel's sign-in in front.
type Publishing interface {
	capabilities.EdgePublishing
	capabilities.ServiceCertificates
	// SignIn serves GET /api/v1/edge/sign-in.
	SignIn() http.Handler
}

// KindProvider declares a module's kinds. Kind names must start with the
// module id.
type KindProvider interface {
	Kinds() []store.Kind
}

// ReconcilerProvider declares the reconcilers of a module's kinds.
type ReconcilerProvider interface {
	Reconcilers() []reconcile.Reconciler
}

// APIProvider adds API operations beyond the generated kind operations.
// Paths go under /api/v1/<module id>/.
type APIProvider interface {
	RegisterAPI(api huma.API, svc *Services)
}

// HookProvider registers a module's hooks: validate, modify and observe
// hooks on any point, system patches to the configuration of other modules'
// services, and providers of capabilities such as provide.dns.
type HookProvider interface {
	Hooks(svc *Services) []hooks.Registration
}

// EventProvider declares events beyond the generated kind events.
type EventProvider interface {
	Events() []events.Type
}

// MigrationProvider returns the module's database migrations, files named
// NNNN_description.sql.
type MigrationProvider interface {
	Migrations() fs.FS
}

// RecipeProvider returns the recipes a module ships, embedded from
// modules/<id>/recipes/, one <recipe id>.yaml each. The manifest lists their
// ids under recipes. The official catalog's recipes live in catalog/ instead.
type RecipeProvider interface {
	Recipes() fs.FS
}

// Backup says what data belongs to resources of a kind and how to quiesce
// it, for backups, restores, snapshots and the portable account archive.
// The panel offers every module's to the rest as capabilities.Data.
type Backup = capabilities.Backup

// BackupProvider declares backup coverage of a module's kinds.
type BackupProvider interface {
	Backups() []Backup
}

// UseProvider says whether something besides the installation that made a
// resource of one of the module's kinds still uses it, as sites use the
// runtime a runtime item installed. Uninstalling the item, or an upgrade
// that drops the resource, then leaves it in place for the module to
// remove once nothing uses it. The recipe engine asks with the reader it
// plans against in ctx.
type UseProvider interface {
	InUse(ctx context.Context, r *store.Resource) (bool, error)
}

// InUseOf asks the module a resource's kind belongs to whether something
// besides its installation still uses it, for the recipe engine
// (recipes.EngineOptions.InUse). Kinds of modules that don't say are used
// by nothing else.
func InUseOf(reg *Registry) func(ctx context.Context, r *store.Resource) (bool, error) {
	return func(ctx context.Context, r *store.Resource) (bool, error) {
		id, _, _ := strings.Cut(r.Kind, ".")
		m, ok := reg.Get(id)
		if !ok {
			return false, nil
		}
		up, ok := m.(UseProvider)
		if !ok {
			return false, nil
		}
		return up.InUse(ctx, r)
	}
}

// PortProvider says which TCP ports of the server a module's resources
// take, those of what is stopped too, such as the ones a stopped app
// publishes. What the panel publishes at a port of the server gets none of
// them.
type PortProvider interface {
	UsedPorts(ctx context.Context, rd store.Reader) ([]int, error)
}

// UsedPortsOf asks every module that says which ports its resources take,
// whether it is on or not, for the panel's publishing
// (publishing.Options.UsedPorts).
func UsedPortsOf(reg *Registry) func(ctx context.Context, rd store.Reader) ([]int, error) {
	return func(ctx context.Context, rd store.Reader) ([]int, error) {
		var out []int
		for _, m := range reg.All() {
			pp, ok := m.(PortProvider)
			if !ok {
				continue
			}
			ports, err := pp.UsedPorts(ctx, rd)
			if err != nil {
				return nil, err
			}
			out = append(out, ports...)
		}
		return out, nil
	}
}

// CapabilityProvider provides capabilities to other modules: an
// implementation of a contract in internal/capabilities for each name the
// manifest lists under capabilities.provides that has one. What it returns
// is available to consumers while the module is on.
type CapabilityProvider interface {
	Capabilities(svc *Services) []capabilities.Provision
}

// HealthCheck checks something a module runs.
type HealthCheck struct {
	// Name is short and unique within the module, such as "knot"; the
	// panel's health report shows it as "<module id>.<name>".
	Name  string
	Check func(ctx context.Context, svc *Services) error
}

// HealthProvider declares health checks. The panel's health report runs
// them while the module is on or active, side by side with the core's own.
type HealthProvider interface {
	HealthChecks() []HealthCheck
}

// OwnershipProvider says which reseller each account belongs to. The
// authorizer asks it when a reseller's grant is checked against one of their
// customers' accounts, so the module that keeps resellers implements it, and
// no other module may.
type OwnershipProvider interface {
	Ownership(svc *Services) auth.Ownership
}

// PanelHostProvider says which host names serve the panel for someone
// other than the server, such as resellers' own names for it, so the
// panel wears their theme and makes passkeys for them there. The module
// that keeps resellers implements it, and no other module may.
type PanelHostProvider interface {
	PanelHosts(svc *Services) auth.PanelHosts
}

// AccountProvider says where each account's add-ons run: in the account's
// slice, within what its plan allows. The module that keeps accounts
// implements it, and no other module may; until one does, accounts'
// add-ons don't run.
type AccountProvider interface {
	Accounts(svc *Services) addons.Accounts
}

// Hint helps the assistant use a module's tools: a short description and
// examples of requests, for a kind or one of its actions.
type Hint struct {
	Kind        string
	Action      string
	Description string
	Examples    []string
}

// HintProvider declares assistant hints.
type HintProvider interface {
	Hints() []Hint
}

// InboxProvider adds what a module finds needs attention to the attention
// inbox on the home screen, such as backups that failed or what a scan
// found. The panel reads its sources while the module is on or active, and
// labels their items with the module's id.
type InboxProvider interface {
	InboxSources(svc *Services) []inbox.Registration
}

// Starter is implemented by modules with work to start: Start runs when the
// module is turned on, and when the panel starts while the module is on or
// active. A module that fails to start stays off when it was being turned
// on, and is reported by the panel's health checks at boot.
type Starter interface {
	Start(ctx context.Context, svc *Services) error
}

// Stopper is implemented by modules with work to stop: Stop runs when the
// module is turned off, and when the panel stops. Turning a module off
// keeps its data and settings, but ends its jobs. Those that wait or run when
// the panel stops are its next start's, and Manager.Enabled still says that
// the module is meant to be on.
type Stopper interface {
	Stop(ctx context.Context) error
}
