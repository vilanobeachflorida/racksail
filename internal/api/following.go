package api

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
)

// followingKey carries what the server's streams follow with every request.
type followingKey struct{}

// A stream asks whether whoever opened it still could every recheckEvery,
// for sessions that expire or go idle, which nothing announces, and
// recheckSettle after the panel's identity announces a change, since those
// come in bursts, such as when a sweep reconciles every user.
var (
	recheckEvery  = heartbeat
	recheckSettle = time.Second
)

// ErrSignInEnded is the cause (context.Cause) of the end of a context
// Following returned once whoever opened the stream couldn't open it
// again, so a connection that says why it closes, as a terminal's
// WebSocket does, can tell them.
var ErrSignInEnded = errors.New("the sign-in the stream was opened with ended or its grants changed")

// following is what every stream of a server follows besides what it
// streams: the server closing, and the sign-in of whoever opened it.
type following struct {
	closing context.Context
	ids     *identity.Service
}

// Following returns the context of a stream an operation serves itself,
// such as a module's own Server-Sent Events, or of a connection it takes
// over, such as a terminal's WebSocket. It ends as the API's own streams
// do: with the request, when the server closes, so shutting down isn't
// held up by clients that stay connected, and once whoever opened it
// couldn't open it again, with ErrSignInEnded as its cause. Clients
// reconnect once the panel is back, or once they're signed in again.
func Following(ctx context.Context) (context.Context, context.CancelFunc) {
	f, _ := ctx.Value(followingKey{}).(*following)
	return f.follow(ctx)
}

// Closing returns a channel that is closed once the server serving ctx's
// request closes, as when the panel stops. A connection an operation took
// over that follows the sign-in of whoever opened it by itself, rather than
// with Following, as the files module's terminals do, ends with it too and
// can say the panel is stopping. Outside a request of the server it is
// never closed.
func Closing(ctx context.Context) <-chan struct{} {
	if f, _ := ctx.Value(followingKey{}).(*following); f != nil {
		return f.closing.Done()
	}
	return nil
}

// follow returns a context that ends with ctx, when the server closes, and
// once whoever ctx is signed in as couldn't open the stream again as they
// did: they signed out, their session ended, expired or went idle, their
// token was revoked, they were turned off, or they would act with other
// grants, which reopening the stream applies. A stream acts for them for as
// long as it lasts, and what it sends was authorized as they were when it
// opened. Asking isn't activity, so a stream left open doesn't keep a
// session from going idle.
func (f *following) follow(ctx context.Context) (context.Context, context.CancelFunc) {
	out, cancel := context.WithCancelCause(ctx)
	if f == nil {
		return out, func() { cancel(nil) }
	}
	stop := context.AfterFunc(f.closing, func() { cancel(nil) })
	done := make(chan struct{})
	if actor, ok := auth.ActorFrom(ctx); ok && f.ids != nil && endable(actor) {
		// The channel of the next change is taken here, before the stream
		// says it is ready, so a change from then on, such as its token
		// being revoked, is seen however late the watch gets going.
		go f.watch(out, cancel, actor, f.ids.Changed(), done)
	} else {
		close(done)
	}
	return out, func() {
		stop()
		cancel(nil)
		<-done
	}
}

// endable reports whether an actor signed in with something that can end:
// a session, or an API token. Others, such as racksail dev's developer,
// have nothing to sign out of.
func endable(actor *auth.Actor) bool {
	return actor.SessionID != "" || actor.Type == auth.ActorToken
}

func (f *following) watch(ctx context.Context, cancel context.CancelCauseFunc, actor *auth.Actor, changed <-chan struct{}, done chan struct{}) {
	defer close(done)
	ticker := time.NewTicker(recheckEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-changed:
			select {
			case <-ctx.Done():
				return
			case <-time.After(recheckSettle):
			}
		}
		// Taken before asking, so a change while asking is seen next.
		changed = f.ids.Changed()
		if !f.holds(ctx, actor) {
			cancel(ErrSignInEnded)
			return
		}
	}
}

// holds reports whether actor could still sign in as it did, with the same
// grants.
func (f *following) holds(ctx context.Context, actor *auth.Actor) bool {
	now, err := f.ids.Current(ctx, actor)
	return err == nil && now != nil && slices.EqualFunc(now.Grants, actor.Grants, auth.Grant.Equal)
}
