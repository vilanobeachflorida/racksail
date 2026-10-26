package capabilitiestest

import (
	"context"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Suspensions is a fake of hosting.suspensions, where accounts are held
// back as a test says.
type Suspensions struct {
	// Err, when set, is what every call answers.
	Err error

	// Requests lists the accounts asked about, in order.
	Requests []store.ID

	mu   sync.Mutex
	held map[store.ID]capabilities.AccountSuspension
}

var _ capabilities.AccountSuspensions = (*Suspensions)(nil)

// NewSuspensions returns a fake where every account is active.
func NewSuspensions() *Suspensions {
	return &Suspensions{held: map[store.ID]capabilities.AccountSuspension{}}
}

// Suspend holds an account back, as suspended or terminated.
func (s *Suspensions) Suspend(acct store.ID, held capabilities.AccountSuspension) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held[acct] = held
}

// Lift lets an account go again.
func (s *Suspensions) Lift(acct store.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.held, acct)
}

// Suspension implements capabilities.AccountSuspensions.
func (s *Suspensions) Suspension(_ context.Context, _ store.Reader, acct store.ID) (capabilities.AccountSuspension, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Requests = append(s.Requests, acct)
	if s.Err != nil {
		return capabilities.AccountSuspension{}, false, s.Err
	}
	held, ok := s.held[acct]
	return held, ok, nil
}
