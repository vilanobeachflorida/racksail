package installer

import (
	"crypto/rand"
	"errors"
	"fmt"
	"unicode"
	"unicode/utf8"

	"github.com/openwall/yescrypt-go"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// cryptAlphabet is the base64 alphabet of crypt(3) hashes, in the order
// yescrypt decodes it.
const cryptAlphabet = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// yescryptParams are libxcrypt's defaults, which Debian 13's passwd uses:
// N = 4096 and r = 32, 16 MiB of memory a guess.
const yescryptParams = "$y$j9T$"

// cryptBase64 encodes the way crypt(3) does: three bytes at a time, least
// significant bits first.
func cryptBase64(src []byte) []byte {
	out := make([]byte, 0, (len(src)*8+5)/6)
	for i := 0; i < len(src); {
		value, bits := uint32(0), 0
		for ; bits < 24 && i < len(src); bits += 8 {
			value |= uint32(src[i]) << bits
			i++
		}
		for ; bits > 0; bits -= 6 {
			out = append(out, cryptAlphabet[value&0x3f])
			value >>= 6
		}
	}
	return out
}

// HashPassword hashes an admin's password for the installed system's
// /etc/shadow with yescrypt, as Debian's own passwd would, so the answers
// and the installer's log never hold the password itself.
func HashPassword(password string) (string, error) {
	if password == "" {
		return "", errors.New("the password is empty")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	h, err := yescrypt.Hash([]byte(password), append([]byte(yescryptParams), cryptBase64(salt)...))
	if err != nil {
		return "", err
	}
	return string(h), nil
}

// passwordProblems are the catalog's words for the panel's password rules,
// by the names its errors give them.
var passwordProblems = map[string]string{
	"short": "installer.password.short", "long": "installer.password.long", "invalid": "installer.password.invalid",
	"repetitive": "installer.password.repetitive", "username": "installer.password.username", "common": "installer.password.common",
}

// Strength rates a password for the account screen's meter, from 0 for one
// the panel would refuse to 3 for a strong one, with what is wrong with a
// refused one in the words' language. The rules are the panel's own, so a
// password the installer takes is one the panel takes too.
func Strength(w Words, password, username string) (score int, problem string) {
	if err := auth.CheckPasswordStrength(password, username); err != nil {
		var reason string
		if e, ok := errors.AsType[*i18n.Error](err); ok {
			if key, ok := passwordProblems[fmt.Sprint(e.Params["rule"])]; ok {
				return 0, w.T(key, "min", auth.MinPasswordLength, "max", auth.MaxPasswordLength)
			}
			reason, _ = e.Params["reason"].(string)
		}
		if reason == "" {
			reason = err.Error()
		}
		return 0, reason
	}
	classes := 0
	var lower, upper, digit, other bool
	for _, r := range password {
		switch {
		case unicode.IsLower(r):
			lower = true
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsDigit(r):
			digit = true
		default:
			other = true
		}
	}
	for _, has := range []bool{lower, upper, digit, other} {
		if has {
			classes++
		}
	}
	n := utf8.RuneCountInString(password)
	switch {
	case n >= 16 || (n >= 12 && classes >= 3):
		return 3, ""
	case n >= 12 || classes >= 3:
		return 2, ""
	}
	return 1, ""
}
