package identity

import (
	"math"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Sign-in attempts from one address: a burst of 20, then one every six
// seconds. The API's own rate limit is far looser; this one is what makes
// guessing passwords and codes slow, together with lockouts per user.
const (
	attemptBurst = 20
	attemptEvery = 6 * time.Second
)

// attempts limits how often each address may try to sign in, set up the
// first admin, use a sign-in link, confirm it's someone or give a current
// password to change it, and start what those send people to, such as an
// add-on's second step, which may send a code or a push each time.
type attempts struct {
	now func() time.Time
	mu  sync.Mutex
	// buckets are keyed by address, IPv6 by its /64, and by its /48 as well,
	// which has auth.WideShare times as many. Those that are full again are
	// like new ones and make room once there are more than room.
	buckets map[netip.Prefix]*bucket
	room    int
}

// bucketRoom is how many buckets are kept before any have to make room.
const bucketRoom = 1000

type bucket struct {
	tokens float64
	at     time.Time
	share  float64
}

// fill adds what came in since the bucket was last looked at.
func (b *bucket) fill(now time.Time) {
	b.tokens = math.Min(attemptBurst*b.share, b.tokens+now.Sub(b.at).Seconds()/attemptEvery.Seconds()*b.share)
	b.at = now
}

func newAttempts(now func() time.Time) *attempts {
	return &attempts{now: now, buckets: map[netip.Prefix]*bucket{}, room: bucketRoom}
}

// take uses up one attempt for ip, or says how long to wait for the next.
func (l *attempts) take(ip string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.buckets) > l.room {
		l.sweep(now)
	}
	near, wide := auth.Networks(ip)
	from := []*bucket{l.bucket(near, 1, now)}
	if wide.IsValid() {
		from = append(from, l.bucket(wide, auth.WideShare, now))
	}
	wait := 0.0
	for _, b := range from {
		if b.tokens < 1 {
			wait = max(wait, (1-b.tokens)*attemptEvery.Seconds()/b.share)
		}
	}
	if wait > 0 {
		return i18n.ErrRateLimited.New("retryAfter", strconv.Itoa(int(math.Ceil(wait))))
	}
	for _, b := range from {
		b.tokens--
	}
	return nil
}

// bucket returns that of a network, filled up to now; l.mu must be held.
func (l *attempts) bucket(network netip.Prefix, share float64, now time.Time) *bucket {
	b, ok := l.buckets[network]
	if !ok {
		b = &bucket{tokens: attemptBurst * share, at: now, share: share}
		l.buckets[network] = b
	}
	b.fill(now)
	return b
}

// prune forgets addresses whose buckets are full again.
func (l *attempts) prune() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(l.now())
}

// sweep is prune with l.mu held. The next one is due once there are twice
// as many as it left, so that however many addresses come, each costs as
// little as the last.
func (l *attempts) sweep(now time.Time) {
	for k, b := range l.buckets {
		if b.fill(now); b.tokens >= attemptBurst*b.share {
			delete(l.buckets, k)
		}
	}
	l.room = max(bucketRoom, 2*len(l.buckets))
}

// challenge is a step of signing in that waits for the person: the second
// step after a password, or a passkey ceremony. Once kept, only its data
// and failures change, under the lock of the challenges it is in.
type challenge struct {
	user store.ID
	// purpose says what the challenge is for: signin, passkey-signin,
	// passkey-register, passkey-step-up, mfa-enroll, mfa-step-up,
	// provider, provider-link or provider-step-up.
	purpose    string
	method     string
	persistent bool
	expires    time.Time
	// data is what the ceremony keeps between its two halves, such as
	// WebAuthn session data or an add-on's MFA state.
	data []byte
	// device is the trusted-browser cookie a sign-in through a provider's
	// page started with: the browser comes back from another site, so the
	// cookie, which is SameSite=Strict, doesn't come with it.
	device string
	// known is the browser's auth.KnownCookie, which that answer doesn't
	// carry either.
	known string
	// session is the session confirming it's the person through a
	// provider's page steps up, which the way back doesn't carry either.
	session store.ID
	// browser is the one the sign-in is from, when the user signed in with
	// it before: what it tries counts on its own.
	browser string
	// started is when the browser left for a provider's page, and fresh
	// says the provider was asked to have the person sign in again there.
	started time.Time
	fresh   bool
	// failures counts wrong codes, so one challenge can't be used to guess
	// forever.
	failures int
}

const (
	challengeTTL         = 5 * time.Minute
	challengeMaxFailures = 5
	// maxStarted is how many of the sign-ins that anyone can start, with a
	// passkey or at a provider, are kept, the latest. Keeping others from
	// finishing theirs takes as many in the moments they need for it.
	maxStarted = 20000
	// maxCookie is the longest cookie a challenge keeps: longer than any the
	// panel gives out, though a client may send what it likes.
	maxCookie = 512
)

// short returns a cookie for a challenge to keep, or "" when it is too long
// to be one of the panel's.
func short(cookie string) string {
	if len(cookie) > maxCookie {
		return ""
	}
	return cookie
}

// challenges keeps what waits for people, by the hash of the challenge's
// secret, in memory: a sign-in that is half done when the panel restarts
// starts again. Requests only ever get copies, so two arriving together
// for the same challenge never touch it at once.
type challenges struct {
	now func() time.Time
	mu  sync.Mutex
	m   map[string]*challenge
	// started are the keys of the last maxStarted challenges that anyone
	// could start, and oldest is where the first of them is once there are
	// that many.
	started []string
	oldest  int
}

func newChallenges(now func() time.Time) *challenges {
	return &challenges{now: now, m: map[string]*challenge{}}
}

// put keeps c and returns the secret that finds it again.
func (cs *challenges) put(c *challenge) string {
	secret := auth.NewSecret("")
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if c.expires.IsZero() {
		c.expires = cs.now().Add(challengeTTL)
	}
	stored := *c
	stored.data = slices.Clone(c.data)
	key := auth.HashSecret(secret)
	cs.m[key] = &stored
	if c.user == "" && c.session == "" {
		cs.start(key)
	}
	return secret
}

// start notes a challenge that anyone could start, in place of the oldest
// once there are maxStarted. The lock must be held.
func (cs *challenges) start(key string) {
	if len(cs.started) < maxStarted {
		cs.started = append(cs.started, key)
		return
	}
	delete(cs.m, cs.started[cs.oldest])
	cs.started[cs.oldest] = key
	cs.oldest = (cs.oldest + 1) % maxStarted
}

// find returns the challenge of a secret for one purpose; the lock must be
// held.
func (cs *challenges) find(secret, purpose string) (*challenge, error) {
	key := auth.HashSecret(secret)
	c, ok := cs.m[key]
	if !ok || c.purpose != purpose || cs.now().After(c.expires) {
		delete(cs.m, key)
		return nil, auth.ErrChallengeExpired.New()
	}
	return c, nil
}

// get returns a copy of the challenge of a secret, for one purpose.
func (cs *challenges) get(secret, purpose string) (challenge, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	c, err := cs.find(secret, purpose)
	if err != nil {
		return challenge{}, err
	}
	out := *c
	out.data = slices.Clone(c.data)
	return out, nil
}

// purposeOf says what a challenge is for, or "" when there is none.
func (cs *challenges) purposeOf(secret string) string {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	c, ok := cs.m[auth.HashSecret(secret)]
	if !ok || cs.now().After(c.expires) {
		return ""
	}
	return c.purpose
}

// setData keeps what a challenge's ceremony needs between its halves.
func (cs *challenges) setData(secret, purpose string, data []byte) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	c, err := cs.find(secret, purpose)
	if err != nil {
		return err
	}
	c.data = slices.Clone(data)
	return nil
}

// takeData returns what a challenge's ceremony keeps and clears it, so a
// ceremony answers once.
func (cs *challenges) takeData(secret, purpose string) ([]byte, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	c, err := cs.find(secret, purpose)
	if err != nil {
		return nil, err
	}
	data := c.data
	c.data = nil
	if len(data) == 0 {
		return nil, auth.ErrChallengeExpired.New()
	}
	return data, nil
}

// fail counts a wrong answer and drops the challenge after too many.
func (cs *challenges) fail(secret string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	key := auth.HashSecret(secret)
	if c, ok := cs.m[key]; ok {
		c.failures++
		if c.failures >= challengeMaxFailures {
			delete(cs.m, key)
		}
	}
}

// consume removes a challenge and reports whether it was still there, so
// of two requests finishing the same one only the first does.
func (cs *challenges) consume(secret string) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	key := auth.HashSecret(secret)
	_, ok := cs.m[key]
	delete(cs.m, key)
	return ok
}

func (cs *challenges) drop(secret string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	delete(cs.m, auth.HashSecret(secret))
}

func (cs *challenges) dropUser(user store.ID) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for k, c := range cs.m {
		if c.user == user {
			delete(cs.m, k)
		}
	}
}

func (cs *challenges) prune() {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	now := cs.now()
	for k, c := range cs.m {
		if now.After(c.expires) {
			delete(cs.m, k)
		}
	}
}
