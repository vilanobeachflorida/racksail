package reconcile

import (
	"context"
	"sync"
)

// A Contribution is what someone other than a resource's reconciler added
// to its plan, such as a hook's patch to the configuration the plan writes.
// When the plan fails to apply or its checks fail, the runner plans the
// resource again without what was contributed; when that plan applies and
// its checks pass, the contributions broke it, and the runner withdraws
// them, so a patch that breaks a service never stays.
type Contribution interface {
	// Key tells contributions apart: the same contributor at the same
	// point is one contribution, however many documents of the plan it
	// changed.
	Key() string
	// Withdraw keeps the contribution out of the plans that follow;
	// failure is what the checks found with it.
	Withdraw(ctx context.Context, failure error)
}

// contributions are what a plan took from others, and what the plan being
// made leaves out.
type contributions struct {
	mu      sync.Mutex
	taken   []Contribution
	without map[string]bool
}

type contributionsKey struct{}

// anyContribution in what a plan leaves out leaves out every contribution.
const anyContribution = "*"

// withContributions returns a context whose plan records what others add to
// it and leaves out the contributions without names.
func withContributions(ctx context.Context, without map[string]bool) (context.Context, *contributions) {
	cs := &contributions{without: without}
	return context.WithValue(ctx, contributionsKey{}, cs), cs
}

// Contribute records that c added to the plan the context is for. Outside
// a reconcile, as for a preview, it records nothing.
func Contribute(ctx context.Context, c Contribution) {
	cs, ok := ctx.Value(contributionsKey{}).(*contributions)
	if !ok {
		return
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for _, t := range cs.taken {
		if t.Key() == c.Key() {
			return
		}
	}
	cs.taken = append(cs.taken, c)
}

// LeftOut reports whether the plan the context is for leaves out the
// contribution key names, as the runner's second plan of a resource whose
// checks failed with it does.
func LeftOut(ctx context.Context, key string) bool {
	cs, ok := ctx.Value(contributionsKey{}).(*contributions)
	if !ok {
		return false
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.without[key] || cs.without[anyContribution]
}

// list returns what the plan took.
func (cs *contributions) list() []Contribution {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return append([]Contribution(nil), cs.taken...)
}

// brokenBy is a plan failing to apply, or its checks failing, with
// contributions in it, which the runner tries again without.
type brokenBy struct {
	err           error
	contributions []Contribution
}

func (b *brokenBy) Error() string { return b.err.Error() }
func (b *brokenBy) Unwrap() error { return b.err }
