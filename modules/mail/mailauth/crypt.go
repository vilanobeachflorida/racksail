package mailauth

import (
	"crypto/md5"
	"crypto/subtle"
	"hash"
	"strconv"
	"strings"
)

// The crypt(3) forms other servers keep mail passwords in that the panel's
// own sign-in doesn't read: SHA-256 crypt and MD5 crypt, as Dovecot,
// Courier and many control panels wrote them.

const cryptAlphabet = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// cryptBase64 appends n characters of the 24 bits b2, b1 and b0, least
// significant first, as crypt(3) encodes.
func cryptBase64(out []byte, b2, b1, b0 byte, n int) []byte {
	w := uint(b2)<<16 | uint(b1)<<8 | uint(b0)
	for ; n > 0; n-- {
		out = append(out, cryptAlphabet[w&0x3f])
		w >>= 6
	}
	return out
}

// Bounds of SHA crypt's rounds, as glibc applies them.
const (
	shaRoundsDefault = 5000
	shaRoundsMin     = 1000
	shaRoundsMax     = 999_999_999
	// shaRoundsAccepted bounds what a stored hash may ask for, so a
	// tampered record can't make one check take minutes.
	shaRoundsAccepted = 1_000_000
)

// verifyShaCrypt checks a $5$ hash, SHA-256 crypt as Ulrich Drepper's
// specification defines it.
func verifyShaCrypt(h, password string, newHash func() hash.Hash, size int) (bool, error) {
	rest, ok := strings.CutPrefix(h, "$5$")
	if !ok || size != 32 {
		return false, ErrUnknownScheme
	}
	rounds, custom := shaRoundsDefault, false
	if r, after, found := strings.Cut(rest, "$"); found && strings.HasPrefix(r, "rounds=") {
		n, err := strconv.Atoi(strings.TrimPrefix(r, "rounds="))
		if err != nil || n > shaRoundsAccepted {
			return false, ErrUnknownScheme
		}
		rounds, custom, rest = min(max(n, shaRoundsMin), shaRoundsMax), true, after
	}
	salt, _, found := strings.Cut(rest, "$")
	if !found {
		return false, ErrUnknownScheme
	}
	if len(salt) > 16 {
		salt = salt[:16]
	}
	want := shaCrypt256([]byte(password), []byte(salt), rounds, custom, newHash)
	return subtle.ConstantTimeCompare([]byte(want), []byte(h)) == 1, nil
}

// shaCrypt256 computes SHA-256 crypt.
func shaCrypt256(password, salt []byte, rounds int, custom bool, newHash func() hash.Hash) string {
	const size = 32
	b := newHash()
	b.Write(password)
	b.Write(salt)
	b.Write(password)
	digestB := b.Sum(nil)

	a := newHash()
	a.Write(password)
	a.Write(salt)
	n := len(password)
	for ; n > size; n -= size {
		a.Write(digestB)
	}
	a.Write(digestB[:n])
	for n := len(password); n > 0; n >>= 1 {
		if n&1 != 0 {
			a.Write(digestB)
		} else {
			a.Write(password)
		}
	}
	digestA := a.Sum(nil)

	dp := newHash()
	for range len(password) {
		dp.Write(password)
	}
	p := repeatTo(dp.Sum(nil), len(password))

	ds := newHash()
	for range 16 + int(digestA[0]) {
		ds.Write(salt)
	}
	s := repeatTo(ds.Sum(nil), len(salt))

	c := digestA
	for i := range rounds {
		r := newHash()
		if i&1 != 0 {
			r.Write(p)
		} else {
			r.Write(c)
		}
		if i%3 != 0 {
			r.Write(s)
		}
		if i%7 != 0 {
			r.Write(p)
		}
		if i&1 != 0 {
			r.Write(c)
		} else {
			r.Write(p)
		}
		c = r.Sum(nil)
	}

	out := []byte("$5$")
	if custom {
		out = append(out, "rounds="+strconv.Itoa(rounds)+"$"...)
	}
	out = append(out, salt...)
	out = append(out, '$')
	for _, g := range [][3]int{{0, 10, 20}, {21, 1, 11}, {12, 22, 2}, {3, 13, 23}, {24, 4, 14}, {15, 25, 5}, {6, 16, 26}, {27, 7, 17}, {18, 28, 8}, {9, 19, 29}} {
		out = cryptBase64(out, c[g[0]], c[g[1]], c[g[2]], 4)
	}
	out = cryptBase64(out, 0, c[31], c[30], 3)
	return string(out)
}

// repeatTo repeats b until it is n bytes long.
func repeatTo(b []byte, n int) []byte {
	out := make([]byte, 0, n)
	for len(out) < n {
		out = append(out, b[:min(len(b), n-len(out))]...)
	}
	return out
}

// verifyMD5Crypt checks a $1$ hash, Poul-Henning Kamp's MD5 crypt.
func verifyMD5Crypt(h, password string) (bool, error) {
	rest, ok := strings.CutPrefix(h, "$1$")
	if !ok {
		return false, ErrUnknownScheme
	}
	salt, _, found := strings.Cut(rest, "$")
	if !found {
		return false, ErrUnknownScheme
	}
	if len(salt) > 8 {
		salt = salt[:8]
	}
	want := md5Crypt([]byte(password), []byte(salt))
	return subtle.ConstantTimeCompare([]byte(want), []byte(h)) == 1, nil
}

// md5Crypt computes MD5 crypt.
func md5Crypt(password, salt []byte) string {
	alt := md5.New()
	alt.Write(password)
	alt.Write(salt)
	alt.Write(password)
	final := alt.Sum(nil)

	ctx := md5.New()
	ctx.Write(password)
	ctx.Write([]byte("$1$"))
	ctx.Write(salt)
	for n := len(password); n > 0; n -= 16 {
		ctx.Write(final[:min(n, 16)])
	}
	for n := len(password); n > 0; n >>= 1 {
		if n&1 != 0 {
			ctx.Write([]byte{0})
		} else {
			ctx.Write(password[:1])
		}
	}
	final = ctx.Sum(nil)

	for i := range 1000 {
		r := md5.New()
		if i&1 != 0 {
			r.Write(password)
		} else {
			r.Write(final)
		}
		if i%3 != 0 {
			r.Write(salt)
		}
		if i%7 != 0 {
			r.Write(password)
		}
		if i&1 != 0 {
			r.Write(final)
		} else {
			r.Write(password)
		}
		final = r.Sum(nil)
	}

	out := []byte("$1$")
	out = append(out, salt...)
	out = append(out, '$')
	for _, g := range [][3]int{{0, 6, 12}, {1, 7, 13}, {2, 8, 14}, {3, 9, 15}, {4, 10, 5}} {
		out = cryptBase64(out, final[g[0]], final[g[1]], final[g[2]], 4)
	}
	out = cryptBase64(out, 0, 0, final[11], 2)
	return string(out)
}
