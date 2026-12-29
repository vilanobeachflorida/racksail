package capabilities

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// UnderWay is core.under-way: the long work a module has the server do
// beside the panel's jobs, such as a pool's parity being built by a service
// of its own, and what it runs that isn't back by itself after a restart,
// such as a virtual machine that doesn't start with the server. Every module
// with any provides it; the panel asks before it restarts the server or
// shuts it down, so whoever does that knows what it breaks into.
var UnderWay = Define[WorkUnderWay](Info{
	Name: "core.under-way", Title: "Work under way", Many: true,
	Description: "Says which long work goes on beside the panel's jobs, such as a pool's parity being built, and what becomes of it when the server restarts.",
})

// WorkUnderWay says what a module has the server do now.
type WorkUnderWay interface {
	// UnderWay lists the module's work that goes on now, going by its
	// resources as rd has them. The panel's running jobs are known without
	// it: a module lists one only to say better what becomes of it.
	UnderWay(ctx context.Context, rd store.Reader) ([]Work, error)
}

// Work is something that goes on for long.
type Work struct {
	// Title says what it is, the way a job's title does, such as "Build the
	// parity of the pool media".
	Title string
	// After says what becomes of it when the server restarts, as the rest
	// of a sentence that starts with it: "goes on by itself once the server
	// is back".
	After string
	// Job is the running job that follows the work, when one does.
	Job store.ID
}

// What becomes of work that a restart of the server breaks into.
const (
	// WorkGoesOn is for work that starts again by itself, where it was or
	// from the beginning.
	WorkGoesOn = "goes on by itself once the server is back"
	// WorkWaits is for work with a schedule, which picks it up again.
	WorkWaits = "stops, and goes on at its next scheduled time"
	// WorkEnds is for work that someone has to start again.
	WorkEnds = "is cut short, and has to be started again"
	// WorkStaysOff is for what runs now and doesn't start with the server.
	WorkStaysOff = "stays off once the server is back, until someone starts it"
)

// AllUnderWay is what every module has under way.
func AllUnderWay(ctx context.Context, r *Registry, rd store.Reader) ([]Work, error) {
	var out []Work
	for _, p := range UnderWay.All(r) {
		work, err := p.Impl.UnderWay(ctx, rd)
		if err != nil {
			return nil, err
		}
		out = append(out, work...)
	}
	return out, nil
}
