package capabilitiestest

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// VPN is a fake of home.vpn answering with the networks it holds.
type VPN struct {
	// Err, when set, is what every call answers.
	Err error

	mu       sync.Mutex
	networks []capabilities.VPNNetwork
}

var _ capabilities.VPNNetworks = (*VPN)(nil)

// NewVPN returns a fake with the networks given.
func NewVPN(networks ...capabilities.VPNNetwork) *VPN { return &VPN{networks: networks} }

// Networks implements capabilities.VPNNetworks.
func (v *VPN) Networks(ctx context.Context, rd store.Reader) ([]capabilities.VPNNetwork, error) {
	if v.Err != nil {
		return nil, v.Err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.networks), nil
}

// Power is a fake of home.ups answering with the state Set gives it, on
// line power until then.
type Power struct {
	// Err, when set, is what every call answers.
	Err error

	mu    sync.Mutex
	state capabilities.PowerState
}

var _ capabilities.PowerStatus = (*Power)(nil)

// NewPower returns a fake on line power.
func NewPower() *Power { return &Power{} }

// Set replaces the state Power answers with.
func (p *Power) Set(state capabilities.PowerState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state = state
}

// Power implements capabilities.PowerStatus.
func (p *Power) Power(ctx context.Context, rd store.Reader) (capabilities.PowerState, error) {
	if p.Err != nil {
		return capabilities.PowerState{}, p.Err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state, nil
}

// SignOn is a fake of home.sso keeping the clients asked for as if their
// changes were applied.
type SignOn struct {
	// Err, when set, is what every call answers.
	Err error
	// IssuerURL is what Issuer answers.
	IssuerURL string

	mu      sync.Mutex
	clients map[store.ID]capabilities.SignOnRequest
}

var _ capabilities.SignOnClients = (*SignOn)(nil)

// NewSignOn returns a fake with no clients.
func NewSignOn(issuer string) *SignOn {
	return &SignOn{IssuerURL: issuer, clients: map[store.ID]capabilities.SignOnRequest{}}
}

// Issuer implements capabilities.SignOnClients.
func (s *SignOn) Issuer(ctx context.Context) (string, error) {
	if s.Err != nil {
		return "", s.Err
	}
	return s.IssuerURL, nil
}

// Ensure implements capabilities.SignOnClients.
func (s *SignOn) Ensure(ctx context.Context, rd store.Reader, req capabilities.SignOnRequest) (capabilities.SignOnPlan, error) {
	if s.Err != nil {
		return capabilities.SignOnPlan{}, s.Err
	}
	if err := req.Owner.Validate(); err != nil {
		return capabilities.SignOnPlan{}, err
	}
	if req.Name == "" || len(req.RedirectURIs) == 0 {
		return capabilities.SignOnPlan{}, fmt.Errorf("the client of %s needs a name and where to take people back to", req.Owner.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clients[req.Owner.ID] = req
	id := "client-" + string(req.Owner.ID)
	return capabilities.SignOnPlan{ClientID: id, Secret: string(req.Owner.ID) + "/client-secret", Issuer: s.IssuerURL}, nil
}

// Release implements capabilities.SignOnClients.
func (s *SignOn) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.clients, owner)
	return nil, nil
}

// Client returns what an owner's client was asked as.
func (s *SignOn) Client(owner store.ID) (capabilities.SignOnRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clients[owner]
	return c, ok
}
