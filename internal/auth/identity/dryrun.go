package identity

import "context"

// What people change about how they and others sign in, such as revoking
// a token or forgetting a trusted browser, isn't a change set, but takes a
// dry run as one does: everything the request would do is checked, who may
// make it included, and nothing changes, nothing is sent and nothing is
// recorded.

type dryRunKey struct{}

// WithDryRun marks what the service is asked with ctx as a dry run when
// dry is set.
func WithDryRun(ctx context.Context, dry bool) context.Context {
	if !dry {
		return ctx
	}
	return context.WithValue(ctx, dryRunKey{}, true)
}

// dryRun reports whether ctx asks for a dry run.
func dryRun(ctx context.Context) bool {
	dry, _ := ctx.Value(dryRunKey{}).(bool)
	return dry
}
