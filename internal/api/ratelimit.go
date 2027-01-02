package api

import (
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// RateLimit bounds how many requests a minute callers may make: each
// signed-in user and each API token, and each address without credentials.
// Zero turns a limit off.
type RateLimit struct {
	PerActor   int
	PerAddress int
}

// limiter is a token bucket per caller. A bucket holds a quarter of a
// minute's requests and ten more, so pages that load several things at once
// aren't held up, and refills at the steady rate.
type limiter struct {
	limits RateLimit
	now    func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	// swept is when those of callers that were quiet were last forgotten,
	// and room how many there may be before the next time.
	swept time.Time
	room  int
	// refused counts the requests refused since the panel started.
	refused int64
}

// quota is where a caller stands: how many requests their bucket holds when
// full, how many it holds now, and how long it takes to fill up again.
type quota struct {
	limit, remaining int
	reset            time.Duration
}

type bucket struct {
	tokens float64
	last   time.Time
	// full is when it will hold all it can again, and be like a new one.
	full time.Time
}

// bucketRoom is how many callers are kept before any have to make room.
const bucketRoom = 1000

func newLimiter(limits RateLimit, now func() time.Time) *limiter {
	if now == nil {
		now = time.Now
	}
	return &limiter{limits: limits, now: now, buckets: map[string]*bucket{}, room: bucketRoom}
}

// share is a bucket a request takes a token from, and the limit it has.
type share struct {
	key   string
	limit int
}

// shares names the buckets of a request: its actor's when it has one, or
// those of its address. IPv6 addresses share a bucket per /64, and a larger
// one per /48 (auth.Networks).
func (l *limiter) shares(actor *auth.Actor, ip string) []share {
	if actor != nil {
		who := string(actor.ID)
		if who == "" {
			who = actor.Name
		}
		return []share{{"actor:" + string(actor.Type) + ":" + who, l.limits.PerActor}}
	}
	near, wide := auth.Networks(ip)
	if !near.IsValid() {
		return []share{{"address:" + ip, l.limits.PerAddress}}
	}
	out := []share{{"address:" + near.String(), l.limits.PerAddress}}
	if wide.IsValid() {
		out = append(out, share{"address:" + wide.String(), l.limits.PerAddress * auth.WideShare})
	}
	return out
}

// capacity is how many requests a bucket of a per-minute limit holds.
func capacity(limit int) int { return limit/4 + 10 }

// allow takes a token for the caller and says where they stand, in the
// bucket with the least left. When there is no token it reports how long
// until there will be. A zero quota means the caller isn't limited.
func (l *limiter) allow(actor *auth.Actor, ip string) (ok bool, q quota, wait time.Duration) {
	shares := l.shares(actor, ip)
	if shares[0].limit <= 0 {
		return true, quota{}, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)
	ok = true
	buckets := make([]*bucket, len(shares))
	for i, s := range shares {
		full, rate := float64(capacity(s.limit)), float64(s.limit)/60
		b := l.buckets[s.key]
		if b == nil {
			b = &bucket{tokens: full, last: now}
			l.buckets[s.key] = b
		}
		b.tokens = math.Min(full, b.tokens+now.Sub(b.last).Seconds()*rate)
		b.last = now
		buckets[i] = b
		if b.tokens < 1 {
			ok = false
			wait = max(wait, time.Duration((1-b.tokens)/rate*float64(time.Second)))
		}
	}
	if !ok {
		l.refused++
	}
	for i, s := range shares {
		b := buckets[i]
		if ok {
			b.tokens--
		}
		full, rate := float64(capacity(s.limit)), float64(s.limit)/60
		reset := time.Duration((full - b.tokens) / rate * float64(time.Second))
		b.full = now.Add(reset)
		if i == 0 || int(b.tokens) < q.remaining {
			q = quota{limit: int(full), remaining: int(b.tokens), reset: reset}
		}
	}
	return ok, q, wait
}

// stats returns how many requests were refused since the panel started and
// how many callers have buckets now.
func (l *limiter) stats() (refused int64, callers int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.refused, len(l.buckets)
}

// sweep forgets the buckets of callers that have been quiet long enough for
// them to be full again, so callers that went away don't keep memory: every
// few minutes, and as soon as there are twice as many as it left the last
// time, so that no number of addresses takes much. l.mu must be held.
func (l *limiter) sweep(now time.Time) {
	if now.Sub(l.swept) < 5*time.Minute && len(l.buckets) <= l.room {
		return
	}
	l.swept = now
	for key, b := range l.buckets {
		if !now.Before(b.full) {
			delete(l.buckets, key)
		}
	}
	l.room = max(bucketRoom, 2*len(l.buckets))
}

// retryAfter rounds a wait up to whole seconds, for the Retry-After and
// RateLimit-Reset headers.
func retryAfter(wait time.Duration) string {
	return strconv.Itoa(int(math.Ceil(wait.Seconds())))
}

// crowd bounds how many requests of people who aren't signed in the panel
// works on at once. Each takes some memory until its answer is taken, those
// with large bodies the most, and a client can take its time over that. Once
// there are too many, those the panel waits for the longest end, so whoever
// comes next is answered. People who are signed in get their answers however
// many strangers wait for theirs.
type crowd struct{ any, large *auth.Places }

// A browser asks for some dozens of files at once when it opens the panel,
// and a whole office may share an address. Only webhooks are large, and few
// of them.
const (
	crowdEach, crowdAll           = 256, 2048
	crowdLargeEach, crowdLargeAll = 4, 16
	// largeBody is the length from which a body counts as a large one.
	largeBody = 64 << 10
	// A refusal is small, and there is nothing to lose with it.
	refusedEach, refusedAll = 64, 1024
)

func newCrowd() crowd {
	return crowd{any: auth.NewPlaces(crowdEach, crowdAll), large: auth.NewPlaces(crowdLargeEach, crowdLargeAll)}
}

// guest is what a request in the crowd has of its places. One that isn't
// counted has none.
type guest []*auth.Place

// enter counts a request that starts, or reports false when the panel is
// busy with too many. A length of -1 is one nobody knows yet. Once the panel
// waits for the client and others need the place, end is called, maybe twice.
func (c crowd) enter(ip string, length int64, end func(now bool)) (guest, bool) {
	at, ok := c.any.Take(ip, end)
	if !ok {
		return nil, false
	}
	g := guest{at}
	if length >= 0 && length <= largeBody {
		return g, true
	}
	if at, ok = c.large.Take(ip, end); !ok {
		g.leave()
		return nil, false
	}
	return append(g, at), true
}

// idle says since when the panel waits for the client, and busy that it
// works on the request again.
func (g guest) idle(since time.Time) {
	for _, at := range g {
		at.Idle(since)
	}
}

func (g guest) busy() {
	for _, at := range g {
		at.Busy()
	}
}

func (g guest) leave() {
	for _, at := range g {
		at.Leave()
	}
}
