package api

import "context"

// closingKey carries the server's closing context with every request.
type closingKey struct{}

// Following returns the context of a stream an operation serves itself,
// such as a module's own Server-Sent Events: it ends with the request, or
// when the server closes, so shutting down isn't held up by clients that
// stay connected. They reconnect once the panel is back, as they do to the
// API's own streams.
func Following(ctx context.Context) (context.Context, context.CancelFunc) {
	out, cancel := context.WithCancel(ctx)
	closing, ok := ctx.Value(closingKey{}).(context.Context)
	if !ok {
		return out, cancel
	}
	stop := context.AfterFunc(closing, cancel)
	return out, func() {
		stop()
		cancel()
	}
}
