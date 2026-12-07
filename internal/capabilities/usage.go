package capabilities

import (
	"context"
	"fmt"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Usage is hosting.usage: what an account uses of what a module offers,
// measured on meters plans set limits on, such as sites, mailboxes, mail
// storage or database size. Every module whose resources plans limit
// provides it; the hosting module accounts usage, enforces plans' limits
// and acts when an account goes over them.
var Usage = Define[UsageReporter](Info{
	Name: "hosting.usage", Title: "Usage for plans", Many: true,
	Description: "Measures what an account uses of what a module offers, on meters plans set limits on.",
})

// UsageReporter measures accounts' usage of one module.
type UsageReporter interface {
	// Meters lists what the module measures.
	Meters() []UsageMeter
	// Usage measures an account's use of every meter the module has.
	Usage(ctx context.Context, rd store.Reader, account store.ID) ([]UsageMeasurement, error)
}

// UsageUnit is what a meter counts in.
type UsageUnit string

// Units of meters.
const (
	// UsageCount counts things, such as sites.
	UsageCount UsageUnit = "count"
	// UsageBytes is space taken, such as mail storage.
	UsageBytes UsageUnit = "bytes"
	// UsageBytesPerMonth is traffic in the calendar month so far.
	UsageBytesPerMonth UsageUnit = "bytes-per-month"
	// UsagePerHour is how many in the last hour, such as messages sent.
	UsagePerHour UsageUnit = "per-hour"
)

// UsageMeter is something a module measures that plans can limit.
type UsageMeter struct {
	// Name is <module id>.<meter>, such as web.sites or mail.storage.
	Name        string    `json:"name" doc:"The meter's name, starting with its module's id" example:"web.sites"`
	Title       string    `json:"title" doc:"What the meter measures, for people" example:"Sites"`
	Description string    `json:"description,omitempty" doc:"More about what counts"`
	Unit        UsageUnit `json:"unit" enum:"count,bytes,bytes-per-month,per-hour" doc:"What the meter counts in"`
	// Kind is the kind whose resources a count meter counts, so a plan's
	// limit can refuse creating one too many.
	Kind string `json:"kind,omitempty" doc:"The kind whose resources the meter counts"`
}

var meterPattern = lazyregexp.New(`^[a-z][a-z0-9]*\.[a-z][a-z0-9_]*$`)

// Validate checks a meter.
func (m UsageMeter) Validate() error {
	switch {
	case !meterPattern.MatchString(m.Name):
		return fmt.Errorf("meter name %q must be <module id>.<meter>", m.Name)
	case m.Title == "":
		return fmt.Errorf("meter %s needs a title", m.Name)
	case m.Unit != UsageCount && m.Unit != UsageBytes && m.Unit != UsageBytesPerMonth && m.Unit != UsagePerHour:
		return fmt.Errorf("meter %s: unit %q", m.Name, m.Unit)
	case m.Kind != "" && m.Unit != UsageCount:
		return fmt.Errorf("meter %s counts resources of %s, so its unit is count", m.Name, m.Kind)
	}
	return nil
}

// UsageMeasurement is an account's usage on one meter.
type UsageMeasurement struct {
	Meter string `json:"meter" doc:"The meter measured" example:"mail.storage"`
	Value int64  `json:"value" doc:"The account's usage, in the meter's unit"`
	// At is when it was measured; usage measured from what the store has
	// is now, and from the server it may be older.
	At time.Time `json:"at" doc:"When it was measured"`
}
