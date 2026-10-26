package capabilities

import (
	"context"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Suspensions is hosting.suspensions: whether the hosting business module
// holds an account back, suspended or terminated. The hosting module
// freezes the account's slice and puts the suspension page in front of its
// sites itself; the modules that let an account's people or its visitors
// in some other way, such as SSH and SFTP, mail, and remote database
// access, ask here and turn them away while it does.
var Suspensions = Define[AccountSuspensions](Info{
	Name: "hosting.suspensions", Title: "Suspended accounts",
	Description: "Says whether an account is suspended or terminated, why and since when, so services reached other than through the edge turn its people away while it is.",
})

// AccountSuspensions says which accounts are held back.
type AccountSuspensions interface {
	// Suspension reports whether an account is suspended or terminated;
	// held is false for an account that is active or has no hosting.
	Suspension(ctx context.Context, rd store.Reader, acct store.ID) (s AccountSuspension, held bool, err error)
}

// AccountSuspension is how and since when an account is held back.
type AccountSuspension struct {
	// State is suspended or terminated.
	State string `json:"state" enum:"suspended,terminated" doc:"Whether the account is suspended or terminated"`
	// Reason is billing, over_limit, abuse, requested or other.
	Reason string `json:"reason,omitempty" doc:"Why the account is suspended"`
	// Since is when the suspension was put in place, zero until it is.
	Since time.Time `json:"since,omitzero" doc:"When the account was suspended or terminated"`
	// RemoveAt is when a terminated account is removed for good.
	RemoveAt *time.Time `json:"removeAt,omitempty" doc:"When a terminated account is removed for good"`
}
