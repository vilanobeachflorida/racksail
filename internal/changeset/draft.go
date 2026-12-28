package changeset

import "context"

type draftKey struct{}

// WithDraft returns a context carrying the change set a modify hook works
// on. The state hooks read shows what was asked for, but not yet what the
// hook and those before it added, so whatever gives a resource something
// only one can have, such as a port of the server, looks here too.
func WithDraft(ctx context.Context, cs *ChangeSet) context.Context {
	return context.WithValue(ctx, draftKey{}, cs)
}

// DraftFrom returns the change set WithDraft put in ctx, or nil. It is for
// reading: a hook changes the one it was given.
func DraftFrom(ctx context.Context) *ChangeSet {
	cs, _ := ctx.Value(draftKey{}).(*ChangeSet)
	return cs
}
