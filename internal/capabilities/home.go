package capabilities

import (
	"context"
	"net/netip"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What the home module offers the rest: the networks people connect to the
// server from through its VPN and mesh network, the power its UPSes report,
// and OpenID Connect clients for apps other modules install.
var (
	// VPN is home.vpn: the networks of the VPN and the mesh network, so a
	// service can let devices connected through them in as it lets in the
	// home network, such as shares or a database server's remote users.
	VPN = Define[VPNNetworks](Info{
		Name: "home.vpn", Title: "VPN networks",
		Description: "Lists the networks devices connected through the WireGuard VPN or the mesh network come from, so services can let them in.",
	})
	// Power is home.ups: whether the server runs on battery, so work that
	// can wait, such as backups, scrubs and builds, holds off until the
	// power is back, and so services can finish in time before a shutdown.
	Power = Define[PowerStatus](Info{
		Name: "home.ups", Title: "UPS power",
		Description: "Says whether the server runs on a UPS's battery, how long the battery lasts and when the server shuts down if the power stays out.",
	})
	// SingleSignOn is home.sso: OpenID Connect clients for apps other
	// modules run, such as a container app that signs people in with
	// their Racksail account.
	SingleSignOn = Define[SignOnClients](Info{
		Name: "home.sso", Title: "Single sign-on for apps",
		Description: "Registers apps as OpenID Connect clients of the panel's provider, so they sign people in with their Racksail account, and says where the provider is.",
	})
)

// VPNNetworks lists the networks of the VPN and the mesh network.
type VPNNetworks interface {
	// Networks lists the networks devices connect through, those of VPNs
	// being set up included.
	Networks(ctx context.Context, rd store.Reader) ([]VPNNetwork, error)
}

// VPNNetwork is a network devices come from through a tunnel.
type VPNNetwork struct {
	// Name says which, such as wg0 or mesh.
	Name string `json:"name" doc:"Which tunnel it is, such as wg0 or mesh" example:"wg0"`
	// Kind is wireguard or mesh.
	Kind     string         `json:"kind" enum:"wireguard,mesh" doc:"A WireGuard VPN or the mesh network"`
	Prefixes []netip.Prefix `json:"prefixes" doc:"The addresses devices have inside the tunnel"`
	// Resource is the VPN or mesh network the network is of.
	Resource store.ID `json:"resource" doc:"The VPN or mesh network"`
}

// PowerStatus says how the server's power stands.
type PowerStatus interface {
	// Power answers with the state of the UPSes that power the server.
	Power(ctx context.Context, rd store.Reader) (PowerState, error)
}

// PowerState is how the server's power stands, from the UPSes that power
// it. With none, the server counts as on line power.
type PowerState struct {
	// OnBattery says a UPS that powers the server runs on its battery.
	OnBattery bool `json:"onBattery" doc:"Whether a UPS that powers the server runs on its battery"`
	// LowBattery says one of them is about to run out.
	LowBattery bool `json:"lowBattery,omitempty" doc:"Whether one of them is about to run out"`
	// Since is when the power went out, while it is out.
	Since time.Time `json:"since,omitzero" doc:"When the power went out, while it is out"`
	// Charge is the lowest charge among them, in percent.
	Charge *float64 `json:"charge,omitempty" doc:"The lowest battery charge among the UPSes that power the server, in percent"`
	// Runtime is the shortest runtime left among them, in seconds.
	Runtime *int `json:"runtime,omitempty" doc:"The shortest runtime left among them, in seconds"`
	// ShutdownAt is when the server shuts down if the power stays out,
	// for UPSes that shut it down a while after the power goes.
	ShutdownAt time.Time `json:"shutdownAt,omitzero" doc:"When the server shuts down if the power stays out"`
	// UPS names the UPSes that power the server.
	UPS []string `json:"ups,omitempty" doc:"The UPSes that power the server"`
}

// SignOnClients registers apps with the panel's OpenID Connect provider.
type SignOnClients interface {
	// Issuer is the provider's issuer URL, which apps find its endpoints
	// from at /.well-known/openid-configuration.
	Issuer(ctx context.Context) (string, error)
	// Ensure returns the changes that make an owner's client what it asks
	// for, replacing what it asked for before. The provider makes the
	// client's secret itself, so the changes carry none and a hook may add
	// them; the plan names it with a reference the owner's reconciler
	// resolves where it writes the app's configuration.
	Ensure(ctx context.Context, rd store.Reader, req SignOnRequest) (SignOnPlan, error)
	// Release returns the changes that remove an owner's client.
	Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error)
}

// SignOnRequest asks for an app's client.
type SignOnRequest struct {
	Owner Owner
	// Name is what the sign-in page calls the app.
	Name string
	// RedirectURIs are where the app takes people back to once they
	// signed in.
	RedirectURIs []string
	// LogoutURIs are where it may send them once they signed out.
	LogoutURIs []string
}

// SignOnPlan is what Ensure answers.
type SignOnPlan struct {
	Changes []changeset.Change
	// ClientID is what the app is set up with.
	ClientID string
	// Secret is a reference to the client's secret.
	Secret string
	// Issuer is the provider's issuer URL.
	Issuer string
}
