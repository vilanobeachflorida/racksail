package files

import (
	"crypto/rand"
	"crypto/sha512"
	"crypto/subtle"
	"strconv"
	"strings"
)

// SFTP users' passwords are kept in /etc/shadow as SHA-512 crypt hashes,
// the $6$ form of Ulrich Drepper's "Unix crypt using SHA-256 and SHA-512"
// that every PAM module reads. The agent hashes a new password itself and
// keeps a hash that already matches, so applying a change again doesn't
// rewrite it.

const (
	cryptAlphabet     = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	cryptDefaultRound = 5000
	cryptMinRounds    = 1000
	cryptMaxRounds    = 999999999
	cryptSaltLen      = 16
)

// hashPassword returns a $6$ hash of password with a random salt.
func hashPassword(password string) string {
	salt := make([]byte, cryptSaltLen)
	_, _ = rand.Read(salt)
	for i := range salt {
		salt[i] = cryptAlphabet[int(salt[i])%len(cryptAlphabet)]
	}
	return sha512Crypt([]byte(password), salt, cryptDefaultRound, false)
}

// passwordMatches reports whether password matches a $6$ hash; other
// hashes never match, so they are replaced.
func passwordMatches(hash, password string) bool {
	rest, ok := strings.CutPrefix(hash, "$6$")
	if !ok {
		return false
	}
	rounds, custom := cryptDefaultRound, false
	if r, ok := strings.CutPrefix(rest, "rounds="); ok {
		n, after, found := strings.Cut(r, "$")
		v, err := strconv.Atoi(n)
		if !found || err != nil {
			return false
		}
		rounds, custom, rest = min(max(v, cryptMinRounds), cryptMaxRounds), true, after
	}
	salt, _, found := strings.Cut(rest, "$")
	if !found {
		return false
	}
	if len(salt) > cryptSaltLen {
		salt = salt[:cryptSaltLen]
	}
	want := sha512Crypt([]byte(password), []byte(salt), rounds, custom)
	return subtle.ConstantTimeCompare([]byte(want), []byte(hash)) == 1
}

// sha512Crypt computes the whole $6$ string for a password and salt.
func sha512Crypt(password, salt []byte, rounds int, custom bool) string {
	b := sha512.New()
	b.Write(password)
	b.Write(salt)
	b.Write(password)
	sumB := b.Sum(nil)

	a := sha512.New()
	a.Write(password)
	a.Write(salt)
	a.Write(repeatTo(sumB, len(password)))
	for n := len(password); n > 0; n >>= 1 {
		if n&1 != 0 {
			a.Write(sumB)
		} else {
			a.Write(password)
		}
	}
	sumA := a.Sum(nil)

	dp := sha512.New()
	for range len(password) {
		dp.Write(password)
	}
	p := repeatTo(dp.Sum(nil), len(password))

	ds := sha512.New()
	for range 16 + int(sumA[0]) {
		ds.Write(salt)
	}
	s := repeatTo(ds.Sum(nil), len(salt))

	c := sumA
	for i := range rounds {
		h := sha512.New()
		if i&1 != 0 {
			h.Write(p)
		} else {
			h.Write(c)
		}
		if i%3 != 0 {
			h.Write(s)
		}
		if i%7 != 0 {
			h.Write(p)
		}
		if i&1 != 0 {
			h.Write(c)
		} else {
			h.Write(p)
		}
		c = h.Sum(nil)
	}

	var out strings.Builder
	out.WriteString("$6$")
	if custom {
		out.WriteString("rounds=" + strconv.Itoa(rounds) + "$")
	}
	out.Write(salt)
	out.WriteByte('$')
	for _, t := range [][3]int{
		{0, 21, 42}, {22, 43, 1}, {44, 2, 23}, {3, 24, 45}, {25, 46, 4}, {47, 5, 26}, {6, 27, 48},
		{28, 49, 7}, {50, 8, 29}, {9, 30, 51}, {31, 52, 10}, {53, 11, 32}, {12, 33, 54}, {34, 55, 13},
		{56, 14, 35}, {15, 36, 57}, {37, 58, 16}, {59, 17, 38}, {18, 39, 60}, {40, 61, 19}, {62, 20, 41},
	} {
		encode24(&out, c[t[0]], c[t[1]], c[t[2]], 4)
	}
	encode24(&out, 0, 0, c[63], 2)
	return out.String()
}

// repeatTo repeats block until it is n bytes long.
func repeatTo(block []byte, n int) []byte {
	out := make([]byte, 0, n)
	for len(out) < n {
		out = append(out, block[:min(len(block), n-len(out))]...)
	}
	return out
}

// encode24 writes n characters of the crypt alphabet for three bytes.
func encode24(out *strings.Builder, b2, b1, b0 byte, n int) {
	w := uint(b2)<<16 | uint(b1)<<8 | uint(b0)
	for range n {
		out.WriteByte(cryptAlphabet[w&0x3f])
		w >>= 6
	}
}
