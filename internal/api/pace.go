package api

import (
	"io"
	"net/http"
	"time"
)

// strangerBody is the most someone who isn't signed in may send with a
// request, whatever answers it: what a webhook takes, which is the most
// anything open to them does, and a little over it, so that the webhook's
// own limit answers. Operations bound what they read themselves; this holds
// before that, and for the routes that aren't operations as well.
const strangerBody = 4<<20 + 64<<10

// answerPart is the most of an answer that is sent at once. The client has
// to take each part in the time the panel's patience gives it.
const answerPart = 64 << 10

// patience is how long the panel waits for whoever it talks to, so that one
// who stops halfway doesn't keep a request, and the memory it takes, for as
// long as they like.
type patience struct {
	// stranger is how long someone who isn't signed in has to send all of a
	// request's body, and to take each part of the answer.
	stranger time.Duration
	// refused is how long the answer to a request may take to go out that
	// was refused before anything else.
	refused time.Duration
	// pause is how long the next part of a body may take to come from
	// someone who is signed in: an upload takes what their connection needs.
	pause time.Duration
	// take is how long someone who is signed in has to take a part of the
	// answer: a download may pause for a while.
	take time.Duration
	// linger is how long a request that has to go may take for that over
	// HTTP/2, before the panel hangs up and ends all others with it. Its end
	// is one more thing for the client to take, and as long as nothing gets
	// through to them the request stays, with all the memory it has.
	linger time.Duration
}

func defaultPatience() patience {
	return patience{stranger: 30 * time.Second, refused: 250 * time.Millisecond, pause: 30 * time.Second, take: 2 * time.Minute, linger: time.Second}
}

// limitBody bounds the body of a request: how long the panel waits for it,
// and, for someone who isn't signed in, its size. rec is what the request is
// answered through.
func (p patience) limitBody(rec *statusRecorder, r *http.Request, signedIn bool) {
	if r.Body == nil || r.Body == http.NoBody {
		return
	}
	b := &timedBody{ReadCloser: r.Body, rec: rec, begun: time.Now(), pause: p.pause}
	r.Body = b
	if !signedIn {
		b.by = b.begun.Add(p.stranger)
		// The HTTP server's own writer closes the connection of a body that
		// is too large rather than read the rest of it.
		r.Body = http.MaxBytesReader(rec.ResponseWriter, b, strangerBody)
	}
	// It holds for a body nothing reads as well: the HTTP server reads some
	// of what is left of it after the answer, to keep the connection.
	b.wait()
}

// timedBody is a body that has to keep coming: once it doesn't, reading it
// fails, and the connection ends with the request.
type timedBody struct {
	io.ReadCloser
	rec *statusRecorder
	// begun is when the panel began to wait for it, and by when all of it
	// has to be there; zero lets each part take pause.
	begun, by time.Time
	pause     time.Duration
	// got is how much of it came.
	got   int64
	ended bool
}

// steadyBody is how much of a body comes in a second when nobody has to wait
// for it. One that comes more slowly is waited for all the time it takes
// longer, so nobody keeps a place with a byte now and then, and one that
// keeps coming is from its last part on.
const steadyBody = 64 << 10

// since is when the panel began to wait for what comes next.
func (b *timedBody) since(now time.Time) time.Time {
	steady := float64(b.got) / steadyBody
	if steady >= now.Sub(b.begun).Seconds() {
		return now
	}
	return b.begun.Add(time.Duration(steady * float64(time.Second)))
}

func (b *timedBody) wait() {
	until := b.by
	if until.IsZero() {
		until = time.Now().Add(b.pause)
	}
	b.rec.readBy(until)
}

func (b *timedBody) Read(p []byte) (int, error) {
	if !b.ended {
		b.wait()
	}
	b.rec.waits(b.since(time.Now()))
	n, err := b.ReadCloser.Read(p)
	b.rec.works()
	b.got += int64(n)
	if err == io.EOF && !b.ended {
		// From here on the HTTP server only listens for the client to go
		// away, which it would take a deadline left behind for while the
		// request is still being answered.
		b.ended = true
		b.rec.readBy(time.Time{})
	}
	return n, err
}
