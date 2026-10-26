package mailauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Webmail sign-in tokens let someone the panel signed in open a mailbox in
// webmail without its password. The panel signs one for a mailbox and a
// few hours; webmail passes it to Cyrus IMAP and Postfix as the password,
// and the service checks the signature, the mailbox and the time. Nothing
// is stored, so they keep working while the panel is down, and replacing
// the key ends them all.

// TokenPrefix starts every token, which no password Racksail accepts
// otherwise does.
const TokenPrefix = "rswm1."

// MaxTokenLifetime bounds how long a token is accepted.
const MaxTokenLifetime = 12 * time.Hour

// ErrToken says a token isn't valid.
var ErrToken = errors.New("the webmail sign-in token isn't valid")

type tokenClaims struct {
	Address string `json:"a"`
	Expires int64  `json:"e"`
	Nonce   string `json:"n"`
}

// MintToken returns a token for address that is accepted until expires.
func MintToken(key string, address string, expires time.Time) (string, error) {
	if key == "" || !ValidAddress(address) {
		return "", ErrToken
	}
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	payload, err := json.Marshal(tokenClaims{Address: address, Expires: expires.Unix(), Nonce: base64.RawURLEncoding.EncodeToString(nonce)})
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(payload)
	return TokenPrefix + body + "." + tokenMAC(key, body), nil
}

func tokenMAC(key, body string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(TokenPrefix + body))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// VerifyToken checks a token against the keys, and that it is for address
// and still valid at now.
func VerifyToken(keys []string, token, address string, now time.Time) error {
	rest, ok := strings.CutPrefix(token, TokenPrefix)
	if !ok {
		return ErrToken
	}
	body, mac, ok := strings.Cut(rest, ".")
	if !ok || body == "" || mac == "" {
		return ErrToken
	}
	signed := false
	for _, k := range keys {
		if k != "" && hmac.Equal([]byte(tokenMAC(k, body)), []byte(mac)) {
			signed = true
			break
		}
	}
	if !signed {
		return ErrToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return ErrToken
	}
	var c tokenClaims
	if err := json.Unmarshal(raw, &c); err != nil {
		return ErrToken
	}
	expires := time.Unix(c.Expires, 0)
	if !strings.EqualFold(c.Address, address) || now.After(expires) || expires.Sub(now) > MaxTokenLifetime+time.Minute {
		return ErrToken
	}
	return nil
}

// TokenAddress reads the address a token is for, without checking it, as
// webmail does to know whom to sign in.
func TokenAddress(token string) (string, bool) {
	rest, ok := strings.CutPrefix(token, TokenPrefix)
	if !ok {
		return "", false
	}
	body, _, _ := strings.Cut(rest, ".")
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return "", false
	}
	var c tokenClaims
	if json.Unmarshal(raw, &c) != nil || !ValidAddress(c.Address) {
		return "", false
	}
	return c.Address, true
}
