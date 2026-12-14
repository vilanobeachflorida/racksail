package home

import (
	"context"
	_ "embed"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// Permissions the module adds beyond its kinds' operations.
var (
	// PermUseApp lets someone through the sign-in in front of an app.
	PermUseApp = auth.RegisterPermission("home.sso_app.use",
		"Get through the panel's sign-in in front of an app served with single sign-on.", store.ScopeServer)
	// PermSignIn lets someone sign in to an app with OpenID Connect.
	PermSignIn = auth.RegisterPermission("home.oidc_client.use",
		"Sign in to an app with Racksail through OpenID Connect.", store.ScopeServer)
	// PermMeshKeys lets someone make and expire a mesh user's pre-auth
	// keys, and remove devices from the mesh network.
	PermMeshKeys = auth.RegisterPermission("home.mesh_user.keys",
		"Make and expire the pre-auth keys devices join the mesh network with, and remove devices from it.", store.ScopeServer)
	// PermPeerKeys lets someone give a VPN peer new keys, which shows its
	// configuration with its private key once.
	PermPeerKeys = auth.RegisterPermission("home.vpn_peer.keys",
		"Make a VPN peer's keys and see its configuration, private key included, once.", store.ScopeServer)
)

// Module is the home extras module.
type Module struct {
	modules.Base

	mu sync.Mutex
	// svc are the panel's services, which the module gets when its hooks,
	// capabilities or API are set up and when it starts.
	svc *modules.Services
	// watch stops the background work that reads the UPSes, the VPN's
	// peers, the sensors and the public address.
	watch context.CancelFunc
	done  chan struct{}
	// readings are the latest sensor readings, for the API and metrics.
	readings sensorCache
	// oidc is the OpenID Connect provider, made when it is first used.
	oidc *oidcProvider
	// wakeNamesCh has the dynamic DNS names checked at once.
	wakeNamesCh chan struct{}
	// secretMu keeps two callers from making one of the module's secrets
	// at once.
	secretMu sync.Mutex
	// namesMu has dynamic DNS names checked one at a time.
	namesMu sync.Mutex
	// madeMu guards the list of the secrets the module made for clients.
	madeMu sync.Mutex
}

// New returns the module.
func New() *Module { return &Module{Base: modules.NewBase(manifest)} }

func init() {
	modules.Register(registered)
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
	if m.svc != svc {
		m.oidc = nil
	}
	m.svc = svc
}

// services returns the panel's services, or nil before the module was
// given them.
func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return kinds }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	upses, peers, wakes, sensors := &upsReconciler{m: m}, &peerReconciler{m: m}, &wakeReconciler{m: m}, &sensorsReconciler{m: m}
	names := &ddnsReconciler{m: m}
	return []reconcile.Reconciler{
		merged(reconcile.Typed(UPS, upses), upses),
		reconcile.Typed(VPN, &vpnReconciler{m: m}),
		merged(reconcile.Typed(VPNPeer, peers), peers),
		reconcile.Typed(Mesh, &meshReconciler{m: m}),
		reconcile.Typed(MeshUser, &meshUserReconciler{m: m}),
		merged(reconcile.Typed(WakeDevice, wakes), wakes),
		merged(reconcile.Typed(DynamicDNS, names), names),
		merged(reconcile.Typed(Sensors, sensors), sensors),
		reconcile.Typed(SSOApp, &ssoReconciler{m: m}),
		reconcile.Typed(OIDCClient, &clientReconciler{m: m}),
	}
}

// Capabilities implements modules.CapabilityProvider: what runs, for
// monitoring, and the module's own contracts.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{
		capabilities.Monitoring.Provide(&monitoring{m: m}),
		capabilities.VPN.Provide(&vpnProvider{m: m}),
		capabilities.Power.Provide(&power{m: m}),
		capabilities.SingleSignOn.Provide(&singleSignOn{m: m}),
	}
}

// Start implements modules.Starter: it starts the background work that
// reads what the module watches.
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
		m.observe(watchCtx)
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
