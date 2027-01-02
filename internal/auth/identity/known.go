package identity

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// A username is no secret, and whoever knows it can fail to sign in with it
// on purpose, to keep its user locked out. So a browser someone signed in
// with gets a mark, in a cookie of its own, and what is tried there counts
// apart from everyone else's (guesses.go). All a mark is good for is a few
// tries that others can't use up.
const (
	// knownUsers is how many users' marks one browser keeps.
	knownUsers = 5
	// knownSecret is the key a user's marks are signed with. They go with it.
	knownSecret = "known-browsers"
)

// mark is what a browser keeps of a user's sign-in: a random number, when it
// was, and both signed.
type mark [32]byte

const (
	markNumber = 12
	markSigned = markNumber + 4
)

func newMark(key []byte, now time.Time) mark {
	var m mark
	if _, err := rand.Read(m[:markNumber]); err != nil {
		panic("identity: no randomness: " + err.Error())
	}
	binary.BigEndian.PutUint32(m[markNumber:], uint32(now.Unix()))
	copy(m[markSigned:], m.signature(key))
	return m
}

func (m mark) signature(key []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte("known browser\x00"))
	h.Write(m[:markSigned])
	return h.Sum(nil)[:len(m)-markSigned]
}

// of reports whether the mark was made with a user's key.
func (m mark) of(key []byte) bool {
	return len(key) > 0 && hmac.Equal(m[markSigned:], m.signature(key))
}

// counts reports whether the mark is recent enough to.
func (m mark) counts(now time.Time) bool {
	at := time.Unix(int64(binary.BigEndian.Uint32(m[markNumber:])), 0)
	return now.Sub(at) < auth.KnownFor
}

// browser names the browser that has the mark.
func (m mark) browser() string { return base64.RawURLEncoding.EncodeToString(m[:markNumber]) }

// marks are those in a browser's cookie, the latest sign-in's first.
func marks(cookie string) []mark {
	var out []mark
	for part := range strings.SplitSeq(cookie, ".") {
		if len(out) == knownUsers {
			break
		}
		raw, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil || len(raw) != len(mark{}) {
			continue
		}
		out = append(out, mark(raw))
	}
	return out
}

// knownAs says which of the browsers u signed in with before a request comes
// from, or "" when it is none of them.
func (s *Service) knownAs(ctx context.Context, u *User, client auth.Client) string {
	kept := marks(client.Known)
	if u == nil || len(kept) == 0 {
		return ""
	}
	key, err := s.userKey(ctx, u.ID, knownSecret, false)
	if err != nil {
		s.opts.Log.Warn("reading what marks the browsers of a user", "user", u.ID, "error", err)
		return ""
	}
	for _, m := range kept {
		if m.of(key) && m.counts(s.now()) {
			return m.browser()
		}
	}
	return ""
}

// known returns the cookie that marks a browser u just signed in with, which
// keeps the marks other users have in it. Each sign-in makes a new one, so a
// copied cookie shares no tries with the browser it is from for long.
func (s *Service) known(ctx context.Context, u *User, client auth.Client) string {
	key, err := s.userKey(ctx, u.ID, knownSecret, true)
	if err != nil {
		s.opts.Log.Warn("marking a browser as one a user signed in with", "user", u.ID, "error", err)
		return ""
	}
	now := s.now()
	kept := []mark{newMark(key, now)}
	for _, m := range marks(client.Known) {
		if len(kept) < knownUsers && !m.of(key) && m.counts(now) {
			kept = append(kept, m)
		}
	}
	parts := make([]string, len(kept))
	for i, m := range kept {
		parts[i] = base64.RawURLEncoding.EncodeToString(m[:])
	}
	return strings.Join(parts, ".")
}
